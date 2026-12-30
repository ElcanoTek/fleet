package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// Chat schedules (#2049 M5, ADR-0104): the scheduler's half. The chat server
// edits definitions in chat_schedules and delivers each fire as a turn; this
// file is the engine's claim → settle cycle over those rows and their run
// history.
//
// Every fire holds a lease (lease_owner = a per-claim token,
// lease_expires_at) from the claim to the settle, the same model the tasks
// table uses, and names the fire it is for (fire_id, fire_trigger,
// fire_run_number). A claim that dies mid-fire leaves the lease to expire;
// the recovery pass then re-claims the SAME fire — whatever the schedule's
// status or due time — under a new token, and the chat side's idempotency key
// (built from fire_id) turns the repeated delivery into a no-op. So a crash
// never fires a slot twice and never loses one, and a retried Run now never
// mints a second turn for the same run.

// Errors from ClaimChatScheduleNow (defined in models so the chat HTTP layer
// can map them without importing this package).
var (
	ErrChatScheduleNotFound    = models.ErrChatScheduleNotFound
	ErrChatScheduleNotRunnable = models.ErrChatScheduleNotRunnable
	ErrChatScheduleFiring      = models.ErrChatScheduleFiring
)

// chatScheduleBusyRetry is how far a busy one-shot timer moves when its chat
// cannot take the turn yet (a recurring patrol moves to its next slot).
const chatScheduleBusyRetry = 30 * time.Second

// chatScheduleBudgetRetry is how far a timer moves when its person's budget
// is at its limit: it has no next slot to skip to, so it waits, and looks
// again this often (or when the budget's window ends, if that is sooner) in
// case the limit is raised.
const chatScheduleBudgetRetry = 5 * time.Minute

// Backoff for a fire whose delivery failed: the fire keeps its lease, pushed
// out to now + min(base << (failures-1), max), and is re-driven by the
// recovery pass when that expires.
const (
	chatScheduleFailureBackoffBase = 30 * time.Second
	chatScheduleFailureBackoffMax  = 30 * time.Minute
)

// ChatScheduleDeferRetry is how long a deferred fire (the chat server was not
// taking turns) waits before the recovery pass retries it.
const ChatScheduleDeferRetry = 10 * time.Second

// ChatScheduleFailureBackoff is the lease extension after the n-th
// consecutive failed delivery of a schedule's fire (n >= 1).
func ChatScheduleFailureBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := chatScheduleFailureBackoffBase
	for i := 1; i < n && d < chatScheduleFailureBackoffMax; i++ {
		d *= 2
	}
	if d > chatScheduleFailureBackoffMax {
		d = chatScheduleFailureBackoffMax
	}
	return d
}

const chatScheduleFireReturning = `cs.id, cs.conversation_id, cs.user_email, cs.title, cs.prompt, cs.cron_expr,
	cs.timezone, cs.duration_seconds, cs.next_run_at, cs.lease_owner, cs.fire_id,
	cs.fire_trigger, cs.fire_run_number, cs.fire_def_version`

func scanChatScheduleFire(row interface{ Scan(...any) error }, claimedAt time.Time) (models.ChatScheduleFire, error) {
	var (
		f       models.ChatScheduleFire
		trigger string
	)
	if err := row.Scan(&f.ScheduleID, &f.ConversationID, &f.UserEmail, &f.Title, &f.Prompt,
		&f.CronExpr, &f.Timezone, &f.DurationSeconds, &f.DueAt, &f.LeaseToken, &f.FireID,
		&trigger, &f.RunNumber, &f.DefVersion); err != nil {
		return models.ChatScheduleFire{}, err
	}
	f.Trigger = models.ChatScheduleTrigger(trigger)
	f.ClaimedAt = claimedAt
	return f, nil
}

func scanChatScheduleFires(rows *sql.Rows, claimedAt time.Time) ([]models.ChatScheduleFire, error) {
	defer rows.Close()
	var out []models.ChatScheduleFire
	for rows.Next() {
		f, err := scanChatScheduleFire(rows, claimedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// RETURNING order is unspecified; fire soonest-due first.
	sort.Slice(out, func(i, j int) bool {
		if out[i].DueAt != out[j].DueAt {
			return out[i].DueAt < out[j].DueAt
		}
		return out[i].ScheduleID < out[j].ScheduleID
	})
	return out, nil
}

func leaseSeconds(lease time.Duration) float64 {
	if lease < time.Second {
		lease = time.Second
	}
	return lease.Seconds()
}

// ClaimDueChatSchedules starts a fire for up to limit active, unleased
// schedules whose next_run_at is at or before now, soonest first, skipping
// the ids in exclude (rows this pass already attempted). SKIP LOCKED so a
// concurrent claim, edit or settle is passed over rather than waited on. A
// leased row is never claimed here, even with its lease expired: that is a
// fire in flight, and RecoverChatScheduleFires re-drives it as itself.
func (db *Database) ClaimDueChatSchedules(ctx context.Context, now time.Time, lease time.Duration, limit int, exclude []string) ([]models.ChatScheduleFire, error) {
	if limit <= 0 {
		limit = 25
	}
	if exclude == nil {
		exclude = []string{}
	}
	rows, err := db.conn.QueryContext(ctx, `
		WITH due AS (
			SELECT id FROM chat_schedules
			 WHERE status = 'active' AND next_run_at <= $1
			   AND lease_owner IS NULL
			   AND NOT (id = ANY($4::text[]))
			 ORDER BY next_run_at ASC, id ASC
			 LIMIT $2
			 FOR UPDATE SKIP LOCKED
		)
		UPDATE chat_schedules cs
		   SET lease_owner = gen_random_uuid()::text,
		       lease_expires_at = now() + make_interval(secs => $3),
		       fire_id = gen_random_uuid()::text,
		       fire_trigger = 'schedule',
		       fire_run_number = cs.run_count + 1,
		       fire_def_version = cs.def_version
		  FROM due
		 WHERE cs.id = due.id
		RETURNING `+chatScheduleFireReturning,
		now.Unix(), limit, leaseSeconds(lease), exclude)
	if err != nil {
		return nil, err
	}
	return scanChatScheduleFires(rows, now)
}

// RecoverChatScheduleFires re-claims up to limit fires whose lease expired —
// the claimer died before settling, or a failed delivery's backoff ran out —
// under a new token, keeping each fire's id, trigger and run number, whatever
// the schedule's status or due time. The chat side then judges the fire
// against the row as it is now (a paused schedule's scheduled fire is stale;
// a delivered one is found by its key).
func (db *Database) RecoverChatScheduleFires(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]models.ChatScheduleFire, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := db.conn.QueryContext(ctx, `
		WITH stuck AS (
			SELECT id FROM chat_schedules
			 WHERE lease_owner IS NOT NULL AND lease_expires_at < now()
			 ORDER BY lease_expires_at ASC, id ASC
			 LIMIT $1
			 FOR UPDATE SKIP LOCKED
		)
		UPDATE chat_schedules cs
		   SET lease_owner = gen_random_uuid()::text,
		       lease_expires_at = now() + make_interval(secs => $2),
		       fire_id = COALESCE(cs.fire_id, gen_random_uuid()::text),
		       fire_trigger = COALESCE(cs.fire_trigger, 'schedule'),
		       fire_run_number = COALESCE(cs.fire_run_number, cs.run_count + 1),
		       fire_def_version = COALESCE(cs.fire_def_version, cs.def_version)
		  FROM stuck
		 WHERE cs.id = stuck.id
		RETURNING `+chatScheduleFireReturning,
		limit, leaseSeconds(lease))
	if err != nil {
		return nil, err
	}
	return scanChatScheduleFires(rows, now)
}

// ClaimChatScheduleNow starts a manual ("Run now") fire of one active or
// paused schedule, whether or not it is due. A schedule with a fire in flight
// (leased, even past its expiry — the recovery pass owns that one) answers
// ErrChatScheduleFiring.
func (db *Database) ClaimChatScheduleNow(ctx context.Context, scheduleID string, now time.Time, lease time.Duration) (models.ChatScheduleFire, error) {
	f, err := scanChatScheduleFire(db.conn.QueryRowContext(ctx, `
		UPDATE chat_schedules cs
		   SET lease_owner = gen_random_uuid()::text,
		       lease_expires_at = now() + make_interval(secs => $2),
		       fire_id = gen_random_uuid()::text,
		       fire_trigger = 'manual',
		       fire_run_number = cs.run_count + 1,
		       fire_def_version = cs.def_version
		 WHERE cs.id = $1 AND cs.status IN ('active', 'paused') AND cs.lease_owner IS NULL
		RETURNING `+chatScheduleFireReturning,
		scheduleID, leaseSeconds(lease)), now)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return models.ChatScheduleFire{}, err
	}
	var status string
	err = db.conn.QueryRowContext(ctx, `SELECT status FROM chat_schedules WHERE id = $1`, scheduleID).Scan(&status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return models.ChatScheduleFire{}, ErrChatScheduleNotFound
	case err != nil:
		return models.ChatScheduleFire{}, err
	case status != models.ChatScheduleStatusActive && status != models.ChatScheduleStatusPaused:
		return models.ChatScheduleFire{}, fmt.Errorf("%w (it is %s)", ErrChatScheduleNotRunnable, status)
	default:
		return models.ChatScheduleFire{}, ErrChatScheduleFiring
	}
}

// releaseFireSQL ends a fire: no lease, no fire in flight, failures reset.
const releaseFireSQL = `lease_owner = NULL, lease_expires_at = NULL, fire_id = NULL,
	fire_trigger = NULL, fire_run_number = NULL, fire_failures = 0, fire_def_version = NULL`

// FailChatScheduleFire records a delivery that errored. The fire stays in
// flight (its id, so its idempotency key, is kept — the delivery may have
// committed before the error) and its lease is pushed out by
// ChatScheduleFailureBackoff, so the recovery pass retries it then instead of
// every pass claiming it again. Returns false when the lease was lost.
func (db *Database) FailChatScheduleFire(ctx context.Context, fire models.ChatScheduleFire) (bool, time.Duration, error) {
	var failures int
	err := db.conn.QueryRowContext(ctx, `
		UPDATE chat_schedules SET fire_failures = fire_failures + 1
		 WHERE id = $1 AND lease_owner = $2
		RETURNING fire_failures`, fire.ScheduleID, fire.LeaseToken).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	backoff := ChatScheduleFailureBackoff(failures)
	if _, err := db.conn.ExecContext(ctx, `
		UPDATE chat_schedules SET lease_expires_at = now() + make_interval(secs => $3)
		 WHERE id = $1 AND lease_owner = $2`,
		fire.ScheduleID, fire.LeaseToken, backoff.Seconds()); err != nil {
		return false, 0, err
	}
	return true, backoff, nil
}

// SettleChatScheduleFire records what the chat server did with a fire and
// ends it, in one transaction, but only while the row still carries the
// fire's lease token: a fire re-claimed after its lease expired, or revoked
// by a pause or cancel, leaves the row alone. Returns false when the lease
// was lost.
//
//   - queued: run_count and last_run_at advance; a recurring patrol moves to
//     its next slot after now (or completes at max_runs), a timer completes.
//     A schedule cancelled meanwhile keeps that status.
//   - busy: the slot is skipped — a patrol moves to its next slot, a timer
//     retries in chatScheduleBusyRetry (chatScheduleBudgetRetry when a budget
//     holds it, recorded once per wait, not at every look) — so a blocked schedule never sits at
//     the head of the due scan. Its row records the delivery's reason.
//   - gone: the schedule is cancelled.
//   - coalesced, stale, rejected: the definition is left as it is and the
//     fire ends (a rejected Run now is terminal: nothing retries it).
//     Nothing is recorded: a Run now that found a patrol turn in flight did
//     not run.
//   - deferred (the chat server is draining or shutting down): the fire is
//     KEPT — same id, run number and trigger — with its lease pushed out by
//     ChatScheduleDeferRetry, so the recovery pass retries it as itself
//     then (or after a restart). Nothing is recorded or counted, so a fire
//     deferred at shutdown is neither lost nor counted twice, and a manual
//     one on a paused or not-yet-due schedule is not dropped.
//
// queued, busy and gone each add a row to the run history; only queued (a
// counted run) carries a run number — a busy or gone row has none, so it can
// never collide with the number the next counted run takes.
func (db *Database) SettleChatScheduleFire(ctx context.Context, fire models.ChatScheduleFire, d models.ChatScheduleDelivery, now time.Time) (bool, error) {
	tx, err := db.conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		status, cronExpr, tz string
		maxRuns, runCount    int
		nextRunAt            int64
	)
	err = tx.QueryRowContext(ctx, `
		SELECT status, cron_expr, timezone, max_runs, run_count, next_run_at
		  FROM chat_schedules
		 WHERE id = $1 AND lease_owner = $2
		 FOR UPDATE`,
		fire.ScheduleID, fire.LeaseToken,
	).Scan(&status, &cronExpr, &tz, &maxRuns, &runCount, &nextRunAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The definition version guards delivery only (the chat server refuses
	// to deliver a fire claimed under an edited definition: superseded).
	// Once a fire's turn is queued the run has happened, so the settle counts
	// it whatever has been edited since — the slot advances (computed from
	// the definition as it is now, read above) and the run is recorded —
	// rather than leave the old turn running and the slot unadvanced, which
	// would let the edited definition fire that slot again.

	nowUnix := now.Unix()
	live := status == models.ChatScheduleStatusActive || status == models.ChatScheduleStatusPaused
	recordRun := true
	var runNumber any // NULL unless the run counts
	switch d.Outcome {
	case models.ChatScheduleQueued:
		runCount++
		runNumber = runCount
		if live {
			if cronExpr == "" {
				status = models.ChatScheduleStatusCompleted
			} else if maxRuns > 0 && runCount >= maxRuns {
				status = models.ChatScheduleStatusCompleted
			} else if next, nerr := models.NextChatScheduleRun(cronExpr, tz, now); nerr == nil {
				nextRunAt = next.Unix()
			} else {
				status = models.ChatScheduleStatusCancelled
			}
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_schedules
			   SET run_count = $2, last_run_at = $3, next_run_at = $4, status = $5,
			       updated_at = $3, `+releaseFireSQL+`
			 WHERE id = $1`,
			fire.ScheduleID, runCount, nowUnix, nextRunAt, status)
	case models.ChatScheduleBusy:
		if live {
			nextRunAt = nowUnix + int64(chatScheduleBusyRetry/time.Second)
			if d.Reason == models.ChatScheduleBusyBudget {
				nextRunAt = nowUnix + int64(chatScheduleBudgetRetry/time.Second)
				if d.OpensAt > nowUnix && d.OpensAt < nextRunAt {
					nextRunAt = d.OpensAt
				}
			}
			if cronExpr != "" {
				if next, nerr := models.NextChatScheduleRun(cronExpr, tz, now); nerr == nil {
					nextRunAt = next.Unix()
				}
			}
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_schedules
			   SET next_run_at = $2, updated_at = $3, `+releaseFireSQL+`
			 WHERE id = $1`,
			fire.ScheduleID, nextRunAt, nowUnix)
		if err == nil && cronExpr == "" && d.Reason == models.ChatScheduleBusyBudget {
			// A waiting timer is looked at again and again; its history says
			// once that the budget holds it.
			var last string
			lerr := tx.QueryRowContext(ctx, `
				SELECT reason FROM chat_schedule_runs WHERE schedule_id = $1 ORDER BY fired_at DESC, id DESC LIMIT 1`,
				fire.ScheduleID).Scan(&last)
			if lerr != nil && !errors.Is(lerr, sql.ErrNoRows) {
				return false, lerr
			}
			recordRun = last != models.ChatScheduleBusyBudget
		}
	case models.ChatScheduleGone:
		if live {
			status = models.ChatScheduleStatusCancelled
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_schedules
			   SET status = $2, updated_at = $3, `+releaseFireSQL+`
			 WHERE id = $1`,
			fire.ScheduleID, status, nowUnix)
	case models.ChatScheduleDeferred:
		recordRun = false
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_schedules SET lease_expires_at = now() + make_interval(secs => $2)
			 WHERE id = $1`,
			fire.ScheduleID, ChatScheduleDeferRetry.Seconds())
	default: // coalesced, stale, rejected, superseded
		recordRun = false
		_, err = tx.ExecContext(ctx, `UPDATE chat_schedules SET `+releaseFireSQL+` WHERE id = $1`, fire.ScheduleID)
	}
	if err != nil {
		return false, err
	}

	if recordRun {
		var dueAt any
		if fire.Trigger == models.ChatScheduleTriggerSchedule {
			dueAt = fire.DueAt
		}
		// Only a busy run carries a reason (why its slot was skipped).
		reason := ""
		if d.Outcome == models.ChatScheduleBusy {
			reason = d.Reason
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_schedule_runs (schedule_id, run_number, trigger_kind, outcome, reason, input_id, due_at, fired_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT DO NOTHING`,
			fire.ScheduleID, runNumber, string(fire.Trigger), string(d.Outcome), reason, d.InputID, dueAt, now.UTC(),
		); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// NextChatScheduleDueAt is the earliest time after `after` (Unix seconds) at
// which a chat schedule pass has work: an active, unleased schedule's
// next_run_at, or the lease expiry of a fire in flight — a failed delivery's
// backoff or a deferred fire's retry, which the recovery pass re-drives then
// (rounded up, plus one second, so the lease has expired when the pass
// runs). ok is false when there is none. The scheduler arms its wake-up with
// it so work runs on time instead of on the next tick. Only future times
// count: work already due that the last pass could not do waits for the
// tick, so it can never spin the wake-up.
func (db *Database) NextChatScheduleDueAt(ctx context.Context, after int64) (int64, bool, error) {
	var next sql.NullInt64
	if err := db.conn.QueryRowContext(ctx, `
		SELECT min(t) FROM (
			SELECT min(next_run_at) AS t FROM chat_schedules
			 WHERE status = 'active' AND lease_owner IS NULL AND next_run_at > $1
			UNION ALL
			SELECT min(ceil(EXTRACT(EPOCH FROM lease_expires_at))::bigint + 1) FROM chat_schedules
			 WHERE lease_owner IS NOT NULL AND lease_expires_at > to_timestamp($1)
		) due`, after,
	).Scan(&next); err != nil {
		return 0, false, err
	}
	return next.Int64, next.Valid, nil
}

// ChatScheduleDefVersion is a schedule's current definition version.
func (db *Database) ChatScheduleDefVersion(ctx context.Context, scheduleID string) (int64, error) {
	var v int64
	err := db.conn.QueryRowContext(ctx, `SELECT def_version FROM chat_schedules WHERE id = $1`, scheduleID).Scan(&v)
	return v, err
}

// OverdueChatScheduleWork reports whether any chat schedule work is already
// due and unclaimed: an active, unleased schedule whose slot has passed, or a
// fire whose lease has expired. After a pass this means a claim passed it
// over (another transaction held the row; or every worker was busy).
func (db *Database) OverdueChatScheduleWork(ctx context.Context) (bool, error) {
	var overdue bool
	err := db.conn.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM chat_schedules
		                WHERE status = 'active' AND lease_owner IS NULL AND next_run_at <= $1)
		    OR EXISTS (SELECT 1 FROM chat_schedules
		                WHERE lease_owner IS NOT NULL AND lease_expires_at <= now())`,
		time.Now().Unix()).Scan(&overdue)
	return overdue, err
}

// ListChatScheduleRuns returns a schedule's run history, newest first.
func (db *Database) ListChatScheduleRuns(ctx context.Context, scheduleID string, limit int) ([]models.ChatScheduleRun, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.conn.QueryContext(ctx, `
		SELECT schedule_id, run_number, trigger_kind, outcome, reason, input_id, due_at, fired_at
		  FROM chat_schedule_runs
		 WHERE schedule_id = $1
		 ORDER BY fired_at DESC, id DESC
		 LIMIT $2`, scheduleID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.ChatScheduleRun
	for rows.Next() {
		var (
			r         models.ChatScheduleRun
			trigger   string
			outcome   string
			dueAt     sql.NullInt64
			runNumber sql.NullInt64
		)
		if err := rows.Scan(&r.ScheduleID, &runNumber, &trigger, &outcome, &r.Reason, &r.InputID, &dueAt, &r.FiredAt); err != nil {
			return nil, err
		}
		r.RunNumber = int(runNumber.Int64)
		r.Trigger = models.ChatScheduleTrigger(trigger)
		r.Outcome = models.ChatScheduleOutcome(outcome)
		if dueAt.Valid {
			v := dueAt.Int64
			r.DueAt = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CleanupOldChatScheduleRuns prunes chat schedule run history older than
// retentionDays, always keeping each schedule's newest keepPerSchedule rows —
// the same policy CleanupOldRuns applies to task runs, on the same daily
// sweep. retentionDays<=0 disables it. Returns the number of rows deleted.
func (db *Database) CleanupOldChatScheduleRuns(ctx context.Context, retentionDays, keepPerSchedule int) (int, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	if keepPerSchedule < 0 {
		keepPerSchedule = 0
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	res, err := db.conn.ExecContext(ctx, `
		DELETE FROM chat_schedule_runs WHERE id IN (
			SELECT id FROM (
				SELECT id, fired_at,
				       ROW_NUMBER() OVER (PARTITION BY schedule_id ORDER BY fired_at DESC, id DESC) AS rn
				  FROM chat_schedule_runs
			) ranked
			WHERE rn > $1 AND fired_at < $2
		)`, keepPerSchedule, cutoff)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return int(n), err
	}
	// A run's result goes with its row: every result older than the cutoff
	// whose row is gone (or never came), one that never got its end included.
	_, err = db.conn.ExecContext(ctx, `
		DELETE FROM chat_schedule_run_results res
		 WHERE COALESCE(res.finished_at, res.started_at) < $1
		   AND NOT EXISTS (SELECT 1 FROM chat_schedule_runs r
		                    WHERE r.schedule_id = res.schedule_id AND r.input_id = res.input_id)`,
		cutoff.Unix())
	return int(n), err
}
