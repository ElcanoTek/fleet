// Usage-analytics read model (#601 part 1): aggregation over the metering the
// run loop ALREADY persists — task_iterations (cost_usd, prompt_tokens,
// completion_tokens per iteration), which also carries the provenance the
// report groups by (created_by, created_by_key_id, model: copied from the task
// when the iteration is written, migration 0210). This is strictly a read
// model: no second accounting path, and nothing here can drift from what the
// governed core recorded.
//
// The spend aggregations (TaskUsage, TaskUsageByUserDay — and through them
// the budgets) read task_iterations alone and never join tasks: an iteration
// outlives its task (no foreign key since 0210), so spend recorded for a task
// counts after the task is deleted or pruned by retention, under the same
// creator, key and model. TopTaskOutliers lists only tasks that still exist,
// like the chat side's top conversations, but labels each with the same
// iteration attribution.

package db

import (
	"context"
	"fmt"
	"time"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// taskUsageGroupExpr maps a validated group_by value to the SQL grouping
// expression for the task_iterations aggregation. The map is the
// injection guard: only these fixed expressions ever reach the query, and an
// unknown group_by errors instead of interpolating caller input.
//
// Dimensional coverage is honest, not padded: tasks carry no project, so
// group_by=project rolls every task row into the empty key (chat is the only
// project-aware meter today); group_by=user resolves created_by → username via
// a LEFT JOIN so deleted users degrade to their UUID rather than vanishing
// from the spend report. Day/week bucket on the iteration's started_at in UTC
// and key the bucket by its start date (ISO weeks for 'week'). Every
// expression reads the iteration's own columns (ti) or the account (u), never
// tasks: see the file comment.
var taskUsageGroupExpr = map[string]string{
	"user":    "COALESCE(u.email, COALESCE(ti.created_by::text, ''))",
	"key":     "COALESCE(ti.created_by_key_id, '')",
	"project": "''",
	"model":   "COALESCE(ti.model, '')",
	"day":     "to_char(date_trunc('day', ti.started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD')",
	"week":    "to_char(date_trunc('week', ti.started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD')",
}

// TaskUsageByUserDay aggregates the same per-iteration metering as TaskUsage
// over [from, to) on BOTH the user and UTC-day dimensions at once — the
// adoption report needs per-user daily series (active days, sparklines), which
// the one-dimensional TaskUsage grouping can't express. Same provenance rules:
// created_by resolves to the username with a UUID fallback for deleted users,
// every iteration counts (failed/cancelled cost was still spent, and so was a
// deleted task's), and the grouping expressions are fixed strings so no caller
// input reaches SQL.
func (db *Database) TaskUsageByUserDay(ctx context.Context, from, to time.Time) ([]models.UserDayUsage, error) {
	rows, err := db.conn.QueryContext(ctx, `
		SELECT
			`+taskUsageGroupExpr["user"]+` AS bucket_user,
			`+taskUsageGroupExpr["day"]+` AS bucket_day,
			COALESCE(SUM(ti.cost_usd), 0)::float8,
			COALESCE(SUM(ti.prompt_tokens), 0),
			COALESCE(SUM(ti.completion_tokens), 0),
			COUNT(*)
		FROM task_iterations ti
		LEFT JOIN core.users u ON u.id = ti.created_by
		WHERE ti.started_at >= $1 AND ti.started_at < $2
		GROUP BY 1, 2
		ORDER BY 1, 2`,
		from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.UserDayUsage
	for rows.Next() {
		var r models.UserDayUsage
		if err := rows.Scan(&r.User, &r.Day, &r.CostUSD, &r.PromptTokens, &r.CompletionTokens, &r.Units); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TaskUsage aggregates the persisted per-iteration metering over [from, to)
// (filtered on the iteration's started_at) grouped by groupBy — one of
// user|key|project|model|day|week. Every iteration in range counts, including
// failed/cancelled ones and those of deleted or pruned tasks: their cost was
// still spent. NULL metering columns (older rows) sum as 0.
func (db *Database) TaskUsage(ctx context.Context, from, to time.Time, groupBy string) ([]models.UsageBucket, error) {
	expr, ok := taskUsageGroupExpr[groupBy]
	if !ok {
		return nil, fmt.Errorf("invalid group_by %q", groupBy)
	}
	rows, err := db.conn.QueryContext(ctx, `
		SELECT
			`+expr+` AS bucket_key,
			COALESCE(SUM(ti.cost_usd), 0)::float8,
			COALESCE(SUM(ti.prompt_tokens), 0),
			COALESCE(SUM(ti.completion_tokens), 0),
			COUNT(*)
		FROM task_iterations ti
		LEFT JOIN core.users u ON u.id = ti.created_by
		WHERE ti.started_at >= $1 AND ti.started_at < $2
		GROUP BY 1
		ORDER BY 1`,
		from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.UsageBucket
	for rows.Next() {
		var b models.UsageBucket
		if err := rows.Scan(&b.Key, &b.TaskCostUSD, &b.PromptTokens, &b.CompletionTokens, &b.TaskIterations); err != nil {
			return nil, err
		}
		b.CostUSD = b.TaskCostUSD
		out = append(out, b)
	}
	return out, rows.Err()
}

// PrincipalTaskSpend is one principal's bucket of TaskUsage over [from, to)
// (groupBy "user", an account's email, or "key", a key_id), read by index
// instead of by aggregating everyone's: the same rows and sums, for the check
// a budget runs before every chat message. TestPrincipalSpendMatchesUsage
// holds the two together.
func (db *Database) PrincipalTaskSpend(ctx context.Context, from, to time.Time, groupBy, principal string) (usd float64, tokens int64, err error) {
	var where string
	switch groupBy {
	case "user":
		where = `ti.created_by IN (SELECT id FROM core.users WHERE email = $3)`
	case "key":
		where = `ti.created_by_key_id = $3`
	default:
		return 0, 0, fmt.Errorf("invalid group_by %q for one principal", groupBy)
	}
	err = db.conn.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(ti.cost_usd), 0)::float8,
		       COALESCE(SUM(ti.prompt_tokens), 0) + COALESCE(SUM(ti.completion_tokens), 0)
		FROM task_iterations ti
		WHERE ti.started_at >= $1 AND ti.started_at < $2 AND `+where,
		from.UTC(), to.UTC(), principal).Scan(&usd, &tokens)
	return usd, tokens, err
}

// TaskUsageSplit aggregates the same per-iteration metering as TaskUsage over
// [from, to) on two dimensions at once: groupBy, the time bucket (day|week),
// and split, the value each bucket is split by (model) — the Models & Cost
// chart's model mix per day or week. Both are keys of taskUsageGroupExpr, so
// a bucket starts where TaskUsage's day/week bucket starts and a model is
// named as its group_by=model bucket is; only those fixed expressions reach
// the query. Every iteration in range counts, as in TaskUsage.
func (db *Database) TaskUsageSplit(ctx context.Context, from, to time.Time, groupBy, split string) ([]models.UsageSplitRow, error) {
	bucketExpr, ok := taskUsageGroupExpr[groupBy]
	if !ok || (groupBy != "day" && groupBy != "week") {
		return nil, fmt.Errorf("invalid group_by %q for a split", groupBy)
	}
	splitExpr, ok := taskUsageGroupExpr[split]
	if !ok || split != "model" {
		return nil, fmt.Errorf("invalid split %q", split)
	}
	rows, err := db.conn.QueryContext(ctx, `
		SELECT
			`+bucketExpr+` AS bucket_key,
			`+splitExpr+` AS split_key,
			COALESCE(SUM(ti.cost_usd), 0)::float8,
			COALESCE(SUM(ti.prompt_tokens), 0),
			COALESCE(SUM(ti.completion_tokens), 0),
			COUNT(*)
		FROM task_iterations ti
		WHERE ti.started_at >= $1 AND ti.started_at < $2
		GROUP BY 1, 2
		ORDER BY 1, 2`,
		from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.UsageSplitRow
	for rows.Next() {
		var r models.UsageSplitRow
		if err := rows.Scan(&r.Bucket, &r.Key, &r.CostUSD, &r.PromptTokens, &r.CompletionTokens, &r.Units); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TaskOutlierRow summarizes one high-spend, high-token, high-iteration, or
// failing background task for /analytics.
type TaskOutlierRow struct {
	TaskID     string `json:"task_id"`
	Title      string `json:"title"`
	OwnerEmail string `json:"owner_email"`
	// OwnerDeleted: no account has the task's creator id now — normally a
	// deleted account (docs/USAGE-ANALYTICS.md names the import and
	// identity-merge exceptions) — so OwnerEmail is empty although the task
	// had an owner. An
	// empty OwnerEmail without it is a task with no account (created with an
	// API key).
	OwnerDeleted bool   `json:"owner_deleted,omitempty"`
	Status       string `json:"status"`
	Model        string `json:"model"`
	Recurrence   string `json:"recurrence,omitempty"`
	// Timezone is the task's own zone, the one Recurrence fires in (unless
	// the cron carries an inline CRON_TZ= prefix). /analytics names it beside
	// a recurrence that fires at a set time of day.
	Timezone         string  `json:"timezone,omitempty"`
	Iterations       int64   `json:"iterations"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	ErrorMessage     string  `json:"error_message,omitempty"`
}

// TopTaskOutliers returns top background tasks ranked across cost, token
// volume, iteration count, and failure states over the last 30 days. It lists
// tasks that still exist — each row links to the task — so a deleted task's
// iterations are left out here while TaskUsage keeps counting them (the chat
// side's top conversations likewise list live chats only). A row's owner and
// model are those its spend is attributed to in TaskUsage — the latest
// iteration's copy — and the task row's own only for a task with no iteration
// in the window (a failure that never ran). An owner whose account was
// deleted has no email to show and is marked OwnerDeleted, so it does not
// read as a task created with an API key.
func (db *Database) TopTaskOutliers(ctx context.Context, limit int) ([]TaskOutlierRow, error) {
	if limit <= 0 {
		limit = 25
	}
	perRank := max(10, limit/2)
	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	rows, err := db.conn.QueryContext(ctx, `
		WITH ti_agg AS (
			SELECT task_id,
			       COUNT(*) AS iterations,
			       COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens,
			       COALESCE(SUM(completion_tokens), 0) AS completion_tokens,
			       COALESCE(SUM(cost_usd), 0)::float8 AS cost_usd,
			       (array_agg(created_by ORDER BY started_at DESC))[1] AS created_by,
			       (array_agg(model ORDER BY started_at DESC))[1] AS model
			FROM task_iterations
			WHERE started_at >= $1
			GROUP BY task_id
		),
		base AS (
			SELECT
				t.id::text AS task_id,
				COALESCE(NULLIF(BTRIM(t.title), ''), LEFT(BTRIM(t.prompt), 80)) AS title,
				COALESCE(u.email, '') AS owner_email,
				(CASE WHEN ti_agg.task_id IS NOT NULL THEN ti_agg.created_by ELSE t.created_by END) IS NOT NULL
					AND u.id IS NULL AS owner_deleted,
				t.status::text AS status,
				COALESCE(CASE WHEN ti_agg.task_id IS NOT NULL THEN ti_agg.model ELSE t.model END, '') AS model,
				COALESCE(t.recurrence, '') AS recurrence,
				COALESCE(NULLIF(BTRIM(t.timezone), ''), 'UTC') AS timezone,
				COALESCE(ti_agg.iterations, 0) AS iterations,
				COALESCE(ti_agg.prompt_tokens, 0) AS prompt_tokens,
				COALESCE(ti_agg.completion_tokens, 0) AS completion_tokens,
				COALESCE(ti_agg.cost_usd, 0)::float8 AS cost_usd,
				COALESCE(t.error_message, COALESCE(t.dead_letter_reason, '')) AS error_message
			FROM tasks t
			LEFT JOIN ti_agg ON ti_agg.task_id = t.id
			LEFT JOIN core.users u
			       ON u.id = CASE WHEN ti_agg.task_id IS NOT NULL THEN ti_agg.created_by ELSE t.created_by END
			WHERE ti_agg.task_id IS NOT NULL
			   OR (COALESCE(t.completed_at, t.dead_lettered_at, t.created_at) >= $1 AND t.status IN ('error', 'dead_lettered'))
		),
		ranked AS (
			SELECT *,
				ROW_NUMBER() OVER (ORDER BY cost_usd DESC, (prompt_tokens + completion_tokens) DESC) AS rk_cost,
				ROW_NUMBER() OVER (ORDER BY (prompt_tokens + completion_tokens) DESC, iterations DESC) AS rk_tokens,
				ROW_NUMBER() OVER (ORDER BY iterations DESC, (prompt_tokens + completion_tokens) DESC) AS rk_iters,
				ROW_NUMBER() OVER (ORDER BY CASE WHEN status IN ('error', 'dead_lettered') THEN 1 ELSE 0 END DESC, cost_usd DESC) AS rk_fail
			FROM base
		)
		SELECT
			task_id, title, owner_email, owner_deleted, status, model, recurrence, timezone,
			iterations, prompt_tokens, completion_tokens, cost_usd, error_message
		FROM ranked
		WHERE rk_cost <= $2 OR rk_tokens <= $2 OR rk_iters <= $2 OR (status IN ('error', 'dead_lettered') AND rk_fail <= $2)
		ORDER BY
			LEAST(rk_cost, rk_tokens, rk_iters, CASE WHEN status IN ('error', 'dead_lettered') THEN rk_fail ELSE 999999 END) ASC,
			cost_usd DESC, (prompt_tokens + completion_tokens) DESC, iterations DESC
		LIMIT $3`,
		cutoff, perRank, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TaskOutlierRow
	for rows.Next() {
		var r TaskOutlierRow
		if err := rows.Scan(
			&r.TaskID,
			&r.Title,
			&r.OwnerEmail,
			&r.OwnerDeleted,
			&r.Status,
			&r.Model,
			&r.Recurrence,
			&r.Timezone,
			&r.Iterations,
			&r.PromptTokens,
			&r.CompletionTokens,
			&r.CostUSD,
			&r.ErrorMessage,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
