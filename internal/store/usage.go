package store

// Usage-analytics read model (#601 part 1), chat side: aggregation over the
// turn_metrics rows RecordTurn already persists (one per completed or
// cancelled turn, and one per turn that failed after billed steps; the cost
// was spent either way). Strictly a read
// model: no new table, no parallel accounting path. Dimensions come from the
// conversation the turn belongs to (model override, project) — turn_metrics
// itself carries only the principal email and the meters.

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

// UsageRow is one aggregated bucket of chat spend for UsageSummary. Key is the
// grouping value (email, project id, model slug, or YYYY-MM-DD bucket start);
// the empty key collects turns without the dimension (no project, the default
// model, or — for group_by=key — every turn, since chat has no API-key
// dimension). Label is the project name when grouping by project.
type UsageRow struct {
	Key              string
	Label            string
	CostUSD          float64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	Turns            int64
}

// UserDayUsage is one per-user-per-day aggregation row for the adoption
// report's chat side: the same meters as UsageRow, but on both the user and
// UTC-day dimensions at once (per-user daily series can't be expressed by the
// one-dimensional UsageSummary grouping). Turns counts that day's
// turn_metrics rows: completed and cancelled turns, and failed turns that
// were billed.
type UserDayUsage struct {
	User             string
	Day              string // YYYY-MM-DD, UTC
	CostUSD          float64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	Turns            int64
}

// UsageByUserDay aggregates turn_metrics over [from, to) grouped by
// (user_email, UTC day of completed_at). No conversation join: every
// dimension lives on the metric row itself, so spend attribution here
// survives conversation deletion with nothing degrading to an empty key.
func (s *Store) UsageByUserDay(ctx context.Context, from, to time.Time) ([]UserDayUsage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			m.user_email,
			`+chatUsageGroupExpr["day"]+` AS bucket_day,
			COALESCE(SUM(m.cost_usd), 0),
			COALESCE(SUM(m.prompt_tokens), 0),
			COALESCE(SUM(m.completion_tokens), 0),
			COALESCE(SUM(m.cached_tokens), 0),
			COUNT(*)
		FROM turn_metrics m
		WHERE m.completed_at >= $1 AND m.completed_at < $2
		GROUP BY 1, 2
		ORDER BY 1, 2`,
		from.UTC().Unix(), to.UTC().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []UserDayUsage
	for rows.Next() {
		var r UserDayUsage
		if err := rows.Scan(&r.User, &r.Day, &r.CostUSD, &r.PromptTokens, &r.CompletionTokens, &r.CachedTokens, &r.Turns); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// chatUsageGroupExpr maps a validated group_by value to its SQL grouping
// expression. Fixed map = injection guard: unknown group_by errors instead of
// interpolating caller input. conversations/projects are LEFT-joined so a
// metric row whose conversation was deleted still counts (under the empty
// key) — spend must never silently disappear from the report.
//
// A turn's model is the one its row recorded (the conversation's model when
// the turn ran, migration 0221), never the conversation's current model:
// switching a chat's model must not move its earlier turns' spend to the new
// model. Only a row with no model of its own (its conversation was gone when
// 0221 ran) falls back to the join, and so to the empty key.
var chatUsageGroupExpr = map[string]string{
	"user":    "m.user_email",
	"key":     "''",
	"project": "COALESCE(c.project_id, '')",
	"model":   "COALESCE(m.model, c.model, '')",
	"day":     "to_char(date_trunc('day', to_timestamp(m.completed_at) AT TIME ZONE 'UTC'), 'YYYY-MM-DD')",
	"week":    "to_char(date_trunc('week', to_timestamp(m.completed_at) AT TIME ZONE 'UTC'), 'YYYY-MM-DD')",
}

// UsageSummary aggregates turn_metrics over [from, to) (on the turn's
// completed_at) grouped by groupBy — one of user|key|project|model|day|week.
// Cancelled turns count: their partial cost/tokens were still consumed.
func (s *Store) UsageSummary(ctx context.Context, from, to time.Time, groupBy string) ([]UsageRow, error) {
	expr, ok := chatUsageGroupExpr[groupBy]
	if !ok {
		return nil, fmt.Errorf("invalid group_by %q", groupBy)
	}
	label := "''"
	if groupBy == "project" {
		label = "COALESCE(MAX(p.name), '')"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			`+expr+` AS bucket_key,
			`+label+` AS bucket_label,
			COALESCE(SUM(m.cost_usd), 0),
			COALESCE(SUM(m.prompt_tokens), 0),
			COALESCE(SUM(m.completion_tokens), 0),
			COALESCE(SUM(m.cached_tokens), 0),
			COUNT(*)
		FROM turn_metrics m
		LEFT JOIN conversations c ON c.id = m.conversation_id
		LEFT JOIN projects p ON p.id = c.project_id
		WHERE m.completed_at >= $1 AND m.completed_at < $2
		GROUP BY 1
		ORDER BY 1`,
		from.UTC().Unix(), to.UTC().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []UsageRow
	for rows.Next() {
		var r UsageRow
		if err := rows.Scan(&r.Key, &r.Label, &r.CostUSD, &r.PromptTokens, &r.CompletionTokens, &r.CachedTokens, &r.Turns); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PrincipalChatSpend is one person's bucket of UsageSummary(group_by=user)
// over [from, to), read by index (0230) instead of by aggregating everyone's
// turns: what a budget reads before every chat message. user is the account's
// email. A row's email is matched as accounts are keyed (pgtext.EmailKey),
// decided here and not only by the index's lower(), which folds some letters
// that name another account.
func (s *Store) PrincipalChatSpend(ctx context.Context, from, to time.Time, user string) (usd float64, tokens int64, err error) {
	key := pgtext.EmailKey(user)
	const spend = `
		SELECT m.user_email,
		       COALESCE(SUM(m.cost_usd), 0),
		       COALESCE(SUM(m.prompt_tokens), 0) + COALESCE(SUM(m.completion_tokens), 0)
		FROM turn_metrics m
		WHERE m.completed_at >= $1 AND m.completed_at < $2`
	query, args := spend+` AND lower(btrim(m.user_email)) = $3 GROUP BY 1`,
		[]any{from.UTC().Unix(), to.UTC().Unix(), key}
	if strings.ContainsFunc(key, func(r rune) bool { return r >= utf8.RuneSelf }) {
		// lower() folds other letters only as the database's locale does,
		// so a row with such a capital could be missed: read them all.
		query, args = spend+` GROUP BY 1`, args[:2]
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			email string
			u     float64
			t     int64
		)
		if err := rows.Scan(&email, &u, &t); err != nil {
			return 0, 0, err
		}
		if pgtext.EmailKey(email) == key {
			usd, tokens = usd+u, tokens+t
		}
	}
	return usd, tokens, rows.Err()
}

// UsageSplitRow is one aggregated (time bucket, model) cell of chat spend for
// UsageSummarySplit: Bucket is the day or week's start (YYYY-MM-DD) and Key
// the model, named as UsageSummary's group_by=model rows name it. Units is
// the cell's turn count. Its fields are those of the sched side's
// models.UsageSplitRow, in order: cmd/fleet converts one into the other, so a
// field added here and not there fails to compile.
type UsageSplitRow struct {
	Bucket           string
	Key              string
	CostUSD          float64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	Units            int64
}

// UsageSummarySplit aggregates turn_metrics over [from, to) on two dimensions
// at once: groupBy, the time bucket (day|week), and split, the value each
// bucket is split by (model) — the Models & Cost chart's model mix per day or
// week. Both are keys of chatUsageGroupExpr, so a bucket starts where
// UsageSummary's day/week bucket starts and a turn's model is the one its
// group_by=model row has (the conversation's model when the turn ran; the
// empty key for the default model). Only those fixed
// expressions reach the query.
func (s *Store) UsageSummarySplit(ctx context.Context, from, to time.Time, groupBy, split string) ([]UsageSplitRow, error) {
	bucketExpr, ok := chatUsageGroupExpr[groupBy]
	if !ok || (groupBy != "day" && groupBy != "week") {
		return nil, fmt.Errorf("invalid group_by %q for a split", groupBy)
	}
	splitExpr, ok := chatUsageGroupExpr[split]
	if !ok || split != "model" {
		return nil, fmt.Errorf("invalid split %q", split)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			`+bucketExpr+` AS bucket_key,
			`+splitExpr+` AS split_key,
			COALESCE(SUM(m.cost_usd), 0),
			COALESCE(SUM(m.prompt_tokens), 0),
			COALESCE(SUM(m.completion_tokens), 0),
			COALESCE(SUM(m.cached_tokens), 0),
			COUNT(*)
		FROM turn_metrics m
		LEFT JOIN conversations c ON c.id = m.conversation_id
		WHERE m.completed_at >= $1 AND m.completed_at < $2
		GROUP BY 1, 2
		ORDER BY 1, 2`,
		from.UTC().Unix(), to.UTC().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []UsageSplitRow
	for rows.Next() {
		var r UsageSplitRow
		if err := rows.Scan(&r.Bucket, &r.Key, &r.CostUSD, &r.PromptTokens, &r.CompletionTokens, &r.CachedTokens, &r.Units); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ConversationOutlierRow is one high-spend, high-token, or high-friction
// conversation surfaced on /analytics.
type ConversationOutlierRow struct {
	ConversationID     string  `json:"conversation_id"`
	Title              string  `json:"title"`
	UserEmail          string  `json:"user_email"`
	Model              string  `json:"model"`
	Turns              int64   `json:"turns"`
	PromptTokens       int64   `json:"prompt_tokens"`
	CompletionTokens   int64   `json:"completion_tokens"`
	CachedTokens       int64   `json:"cached_tokens"`
	CostUSD            float64 `json:"cost_usd"`
	FrustratedMessages int     `json:"frustrated_messages"`
	StruggleSignals    int     `json:"struggle_signals"`
	AdvancedSwitches   int     `json:"advanced_switches"`
	UpdatedAt          int64   `json:"updated_at"`
}

// TopConversations returns the highest-spend, highest-token, and
// highest-friction conversations for the /analytics outliers view.
func (s *Store) TopConversations(ctx context.Context, limit int) ([]ConversationOutlierRow, error) {
	if limit <= 0 {
		limit = 25
	}
	perRank := max(10, limit/2)
	rows, err := s.db.QueryContext(ctx, `
		WITH esc AS (
			SELECT conversation_id,
			       COUNT(*) FILTER (WHERE source = 'classifier') AS frustrated,
			       COUNT(*) FILTER (WHERE source = 'signal') AS struggles
			FROM escalation_events
			GROUP BY conversation_id
		),
		sw AS (
			SELECT conversation_id,
			       COUNT(*) AS switches
			FROM approvals
			WHERE tool_name = 'suggest_advanced_model' AND status = 'approved'
			GROUP BY conversation_id
		),
		tm AS (
			SELECT conversation_id,
			       MAX(user_email) AS user_email,
			       COUNT(*) AS turns,
			       COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens,
			       COALESCE(SUM(completion_tokens), 0) AS completion_tokens,
			       COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			       COALESCE(SUM(cost_usd), 0) AS cost_usd,
			       MAX(completed_at) AS last_turn_at
			FROM turn_metrics
			GROUP BY conversation_id
		),
		base AS (
			SELECT
				tm.conversation_id,
				COALESCE(c.title, '') AS title,
				COALESCE(NULLIF(c.user_email, ''), tm.user_email, '') AS user_email,
				COALESCE(c.model, '') AS model,
				tm.turns,
				tm.prompt_tokens,
				tm.completion_tokens,
				tm.cached_tokens,
				tm.cost_usd,
				COALESCE(esc.frustrated, 0) AS frustrated_messages,
				COALESCE(esc.struggles, 0) AS struggle_signals,
				COALESCE(sw.switches, 0) AS advanced_switches,
				GREATEST(COALESCE(c.updated_at, 0), COALESCE(tm.last_turn_at, 0)) AS updated_at
			FROM tm
			JOIN conversations c ON c.id = tm.conversation_id AND c.deleted_at IS NULL
			LEFT JOIN esc ON esc.conversation_id = tm.conversation_id
			LEFT JOIN sw ON sw.conversation_id = tm.conversation_id
		),
		ranked AS (
			SELECT *,
				ROW_NUMBER() OVER (ORDER BY cost_usd DESC, (prompt_tokens + completion_tokens) DESC) AS rk_cost,
				ROW_NUMBER() OVER (ORDER BY (prompt_tokens + completion_tokens) DESC, turns DESC) AS rk_tokens,
				ROW_NUMBER() OVER (ORDER BY (frustrated_messages + struggle_signals + advanced_switches) DESC, turns DESC) AS rk_friction
			FROM base
		)
		SELECT
			conversation_id, title, user_email, model, turns,
			prompt_tokens, completion_tokens, cached_tokens, cost_usd,
			frustrated_messages, struggle_signals, advanced_switches, updated_at
		FROM ranked
		WHERE rk_cost <= $1 OR rk_tokens <= $1 OR (frustrated_messages + struggle_signals + advanced_switches > 0 AND rk_friction <= $1)
		ORDER BY
			LEAST(rk_cost, rk_tokens, CASE WHEN frustrated_messages + struggle_signals + advanced_switches > 0 THEN rk_friction ELSE 999999 END) ASC,
			cost_usd DESC, (prompt_tokens + completion_tokens) DESC, turns DESC
		LIMIT $2`,
		perRank, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ConversationOutlierRow
	for rows.Next() {
		var r ConversationOutlierRow
		if err := rows.Scan(
			&r.ConversationID,
			&r.Title,
			&r.UserEmail,
			&r.Model,
			&r.Turns,
			&r.PromptTokens,
			&r.CompletionTokens,
			&r.CachedTokens,
			&r.CostUSD,
			&r.FrustratedMessages,
			&r.StruggleSignals,
			&r.AdvancedSwitches,
			&r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
