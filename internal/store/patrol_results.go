package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// How a patrol's runs end, and what follows from it (docs/PATROL-ALERTS.md):
// each run's result, the streak of failed runs, the alert the streak raises
// once, and the pause after repeated failures. The scheduler records that a
// run was delivered; only the chat side knows how its turn ended, so it writes
// this half, in the transaction that ends the turn.

// patrolResultsTable holds one row per run whose turn started.
const patrolResultsTable = config.SchedSchema + ".chat_schedule_run_results"

const (
	// PatrolPauseAfterFailures is how many failed scheduled runs in a row
	// pause a recurring patrol.
	PatrolPauseAfterFailures = 3
	// PatrolTemporaryFailureWindow is how long the failures must have lasted
	// when temporary ones (the provider did not answer) are needed to make up
	// that number: a short outage does not switch off a frequent patrol.
	PatrolTemporaryFailureWindow = 6 * time.Hour
	// PatrolStartRetryWindow is how long a run may go on failing to start (its
	// sandbox is not there), going back to the queue to try again, before it
	// counts as failed. Waiting for a free agent slot is not failing.
	PatrolStartRetryWindow = 15 * time.Minute
	// patrolStartRetryGap is the longest time between two tries that is still
	// the retry's own delay (three seconds) and not a wait for something else.
	patrolStartRetryGap = 10 * time.Second
	// maxPatrolDetail bounds the stored connector names.
	maxPatrolDetail = 200
)

// Alert levels: what the schedule's person has been told in this streak.
const (
	patrolAlertedNothing = iota
	patrolAlertedProblem
	patrolAlertedFailure
	patrolAlertedPause
)

// PatrolHealth is how a schedule is doing, as the browser shows it.
type PatrolHealth struct {
	// LastResult is how the last run that says something ended: succeeded,
	// problem or failed ("" before the first one). A run a person stopped or
	// a restart cut off leaves it as it was.
	LastResult   string `json:"last_result,omitempty"`
	LastCause    string `json:"last_cause,omitempty"`
	LastDetail   string `json:"last_detail,omitempty"`
	LastResultAt int64  `json:"last_result_at,omitempty"`
	// FailedRuns counts the failed scheduled runs in a row.
	FailedRuns int `json:"failed_runs,omitempty"`
	// PauseReason is models.PatrolPauseFailures when fleet paused the
	// schedule, "" when a person did; PauseCause is why the last run failed.
	PauseReason string `json:"pause_reason,omitempty"`
	PauseCause  string `json:"pause_cause,omitempty"`
	// AlertUnseen: something went wrong since its person last looked.
	AlertUnseen bool `json:"alert_unseen,omitempty"`
}

const patrolHealthCols = `last_result, last_cause, last_detail, last_result_at,
	failure_streak, pause_reason, pause_cause, alert_unseen`

// clearPatrolCountSQL starts the count of failures afresh: something about the
// patrol was changed, so what failed before says nothing about it now. A pause
// stays, with its reason, and so does a mark its person has not seen.
const clearPatrolCountSQL = `failure_streak = 0, failure_streak_lasting = 0, failure_streak_since = NULL,
	alert_level = 0`

// clearPatrolStreakSQL also forgets the pause the streak led to, and the mark.
const clearPatrolStreakSQL = clearPatrolCountSQL + `, alert_unseen = FALSE, pause_reason = '', pause_cause = ''`

// clearPatrolCountsForModelTx is clearPatrolCountSQL for the patrols of chats
// that moved to another model.
func clearPatrolCountsForModelTx(ctx context.Context, tx *sql.Tx, convIDs ...string) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+` SET `+clearPatrolCountSQL+`
		  WHERE conversation_id = ANY($1::text[]) AND status IN ('active', 'paused')
		    AND (failure_streak <> 0 OR alert_level <> 0)`, convIDs)
	return err
}

// PatrolRunRef names the run a turn carries: its input-queue row and that
// row's idempotency key (ChatScheduleInputKey).
type PatrolRunRef struct {
	InputID  string
	InputKey string
	// UserEmail is whom the turn runs as. A run whose patrol has been given to
	// someone else since says nothing to them.
	UserEmail string
}

// PatrolTurnEnd is how a run's turn ended, as the chat server read it.
type PatrolTurnEnd struct {
	Result models.PatrolResult
	// Cause is one of models.PatrolCause*, Detail the names of the
	// connectors a problem is about.
	Cause  string
	Detail string
	// Temporary: the failure is one that passes on its own.
	Temporary bool
	// RetryStart: when nothing of the turn was stored, it may go back to the
	// queue and try again for PatrolStartRetryWindow. A Result of
	// models.PatrolWaiting goes back without an end: every agent slot was
	// taken, which says nothing about the patrol.
	RetryStart bool
}

// PatrolAlert is what a run's end is to tell the schedule's person.
type PatrolAlert struct {
	Kind           models.PatrolAlertKind
	Cause          string
	Detail         string
	ScheduleID     string
	ConversationID string
	UserEmail      string
	Title          string
	// Timer: a one-shot timer, not a recurring patrol.
	Timer bool
	// FailedRuns is the failed scheduled runs in a row, for a pause.
	FailedRuns int
	// Paused: its person has it paused. Ended: this was its last run. With
	// neither, it goes on with its schedule.
	Paused bool
	Ended  bool
}

// parseChatScheduleFire reads the run number, trigger and fire id out of an
// input key.
func parseChatScheduleFire(key string) (scheduleID string, run int, trigger models.ChatScheduleTrigger, fireID string, ok bool) {
	scheduleID, run, ok = parseChatScheduleInputKey(key)
	if !ok {
		return "", 0, "", "", false
	}
	parts := strings.SplitN(strings.TrimPrefix(key, ChatPatrolInputKeyPrefix), ":", 3)
	trigger = models.ChatScheduleTriggerSchedule
	if len(parts) == 3 {
		kind, id, _ := strings.Cut(parts[2], "-")
		fireID = id
		if kind == "m" {
			trigger = models.ChatScheduleTriggerManual
		}
	}
	return scheduleID, run, trigger, fireID, true
}

// StartPatrolRun records that a run's turn is running. A run that goes round
// again (its turn could not start, or a restart cut it off before anything of
// it was stored) takes its row back. The time since a failed start is added to
// what the run has spent failing to start, unless it is longer than a retry
// takes: the run was then waiting for something else, a free slot or another
// turn in its chat, and that is not a failure. A try a restart cut off starts
// the count afresh.
func (s *Store) StartPatrolRun(ctx context.Context, ref PatrolRunRef, turnID string, now time.Time) error {
	schedID, _, trigger, _, ok := parseChatScheduleFire(ref.InputKey)
	if !ok || ref.InputID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO `+patrolResultsTable+` AS res (input_id, schedule_id, trigger_kind, turn_id, result, started_at)
		 SELECT $1, id, $3, $4, 'running', $5 FROM `+chatSchedulesTable+` WHERE id = $2
		 ON CONFLICT (input_id) DO UPDATE
		    SET turn_id = EXCLUDED.turn_id, result = 'running', cause = '', detail = '',
		        started_at = EXCLUDED.started_at, finished_at = NULL,
		        start_failed_seconds = CASE
		          WHEN res.result <> 'waiting' THEN 0
		          WHEN EXCLUDED.started_at - res.finished_at BETWEEN 0 AND $6
		            THEN res.start_failed_seconds + EXCLUDED.started_at - res.finished_at
		          ELSE res.start_failed_seconds END`,
		ref.InputID, schedID, string(trigger), turnID, now.Unix(), int64(patrolStartRetryGap/time.Second))
	return err
}

// FinishPatrolTurn ends a run's turn: the turn's own terminal state (what
// FinishTurn writes), the run's result, and what follows from it for the
// schedule, in one transaction. It returns the alert the run raises, nil for
// none. Calling it again for a run that has its result changes nothing.
func (s *Store) FinishPatrolTurn(ctx context.Context, ref PatrolRunRef, turnID string, status TurnStatus, finishedAt int64, lossy bool, end PatrolTurnEnd) (*PatrolAlert, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, finishTurnSQL,
		string(status), finishedAt, lossy, turnID); err != nil {
		return nil, err
	}
	alert, err := s.finishPatrolRunTx(ctx, tx, ref, turnID, finishedAt, end)
	if err != nil {
		return nil, err
	}
	return alert, tx.Commit()
}

// patrolScheduleState is what a run's end reads of its schedule, locked.
type patrolScheduleState struct {
	convID, userEmail, title, cronExpr, status, pauseReason, fireID string

	streak, lasting, alertLevel, maxRuns int

	since sql.NullInt64
	// ended: the run that finished is the schedule's last one, whether or not
	// the scheduler has settled its fire yet.
	ended bool
}

func (s *Store) finishPatrolRunTx(ctx context.Context, tx *sql.Tx, ref PatrolRunRef, turnID string, finishedAt int64, end PatrolTurnEnd) (*PatrolAlert, error) {
	schedID, run, trigger, fireID, ok := parseChatScheduleFire(ref.InputKey)
	if !ok || ref.InputID == "" {
		return nil, nil
	}
	// The schedule's lock first, as every other writer of it takes it before
	// the queue rows.
	var st patrolScheduleState
	err := tx.QueryRowContext(ctx,
		`SELECT conversation_id, user_email, title, cron_expr, status, pause_reason, COALESCE(fire_id, ''),
		        failure_streak, failure_streak_lasting, alert_level, max_runs, failure_streak_since
		   FROM `+chatSchedulesTable+` WHERE id = $1 FOR UPDATE`, schedID,
	).Scan(&st.convID, &st.userEmail, &st.title, &st.cronExpr, &st.status, &st.pauseReason, &st.fireID,
		&st.streak, &st.lasting, &st.alertLevel, &st.maxRuns, &st.since)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // removed with its history
	}
	if err != nil {
		return nil, err
	}
	st.ended = st.status == ChatScheduleStatusCompleted || (st.maxRuns > 0 && run >= st.maxRuns)

	var row patrolResultRow
	err = tx.QueryRowContext(ctx,
		`SELECT turn_id, result, started_at, start_failed_seconds FROM `+patrolResultsTable+` WHERE input_id = $1`, ref.InputID,
	).Scan(&row.turnID, &row.result, &row.startedAt, &row.startFailed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if row.settled(turnID) {
		return nil, nil
	}

	if row.turnID != turnID {
		row.startedAt = finishedAt // this turn's start was not recorded
	}

	handedOver := ref.UserEmail != "" && !pgtext.SameEmail(ref.UserEmail, st.userEmail)
	if handedOver {
		end.Detail = "" // the names of someone else's connectors
	}
	if end.Result == models.PatrolWaiting || end.Result == models.PatrolFailed {
		waiting, err := settleUnstartedPatrolRunTx(ctx, tx, ref, turnID, row, finishedAt, end)
		if err != nil || waiting {
			return nil, err
		}
	}

	if r := []rune(end.Detail); len(r) > maxPatrolDetail {
		end.Detail = string(r[:maxPatrolDetail])
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO `+patrolResultsTable+`
		        (input_id, schedule_id, trigger_kind, turn_id, result, cause, detail, started_at, finished_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		 ON CONFLICT (input_id) DO UPDATE
		    SET turn_id = EXCLUDED.turn_id, result = EXCLUDED.result, cause = EXCLUDED.cause,
		        detail = EXCLUDED.detail, finished_at = EXCLUDED.finished_at`,
		ref.InputID, schedID, string(trigger), turnID, string(end.Result), end.Cause, end.Detail, finishedAt); err != nil {
		return nil, err
	}
	if handedOver {
		return nil, nil
	}

	next := nextPatrolState(st, trigger, end, finishedAt)
	if next == nil {
		return nil, nil // stopped or interrupted: says nothing about the patrol
	}
	if err := writePatrolStateTx(ctx, tx, schedID, st, *next, end, finishedAt, fireID); err != nil {
		return nil, err
	}
	if next.alert == "" {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+patrolResultsTable+` SET alert = $2 WHERE input_id = $1`, ref.InputID, string(next.alert)); err != nil {
		return nil, err
	}
	return &PatrolAlert{
		Kind: next.alert, Cause: end.Cause, Detail: end.Detail,
		ScheduleID: schedID, ConversationID: st.convID, UserEmail: st.userEmail, Title: st.title,
		Timer: st.cronExpr == "", FailedRuns: next.streak,
		Paused: st.status == ChatScheduleStatusPaused, Ended: st.ended,
	}, nil
}

// patrolResultRow is what a run's end reads of its result row.
type patrolResultRow struct {
	turnID, result         string
	startedAt, startFailed int64
}

// settled: this turn's end is already recorded, or no longer the run's to
// record. A write tried again in the background can come after the run went
// round again under another turn.
func (r patrolResultRow) settled(turnID string) bool {
	switch models.PatrolResult(r.result) {
	case models.PatrolSucceeded, models.PatrolProblem, models.PatrolFailed, models.PatrolStopped:
		return true
	case models.PatrolRunning:
		return r.turnID != turnID
	case models.PatrolWaiting:
		return r.turnID == turnID
	default:
		return false
	}
}

// settleUnstartedPatrolRunTx handles a turn that stored nothing, and reports
// whether the run is waiting to go round again: the settlement that follows
// puts its input back in the queue. One that waits for a slot may do so for as
// long as it takes. One that could not start may for PatrolStartRetryWindow;
// after that its input is cancelled, so it does not go round for ever.
func settleUnstartedPatrolRunTx(ctx context.Context, tx *sql.Tx, ref PatrolRunRef, turnID string, row patrolResultRow, finishedAt int64, end PatrolTurnEnd) (waiting bool, err error) {
	if end.Result == models.PatrolWaiting {
		// No finished_at: the time to the next try is not a failed start's.
		_, err := tx.ExecContext(ctx,
			`UPDATE `+patrolResultsTable+` SET result = 'waiting', finished_at = NULL WHERE input_id = $1`, ref.InputID)
		return true, err
	}
	var stored bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM messages WHERE turn_id = $1 AND turn_seq = 1)`, turnID).Scan(&stored); err != nil || stored {
		return false, err
	}
	if failed := row.startFailed + max(0, finishedAt-row.startedAt); end.RetryStart && failed < int64(PatrolStartRetryWindow/time.Second) {
		_, err := tx.ExecContext(ctx,
			`UPDATE `+patrolResultsTable+` SET result = 'waiting', start_failed_seconds = $2, finished_at = $3 WHERE input_id = $1`,
			ref.InputID, failed, finishedAt)
		return true, err
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE chat_input_queue SET state = 'cancelled', updated_at = $2 WHERE id = $1 AND state = 'running'`,
		ref.InputID, finishedAt)
	return false, err
}

// nextPatrolStateResult is the schedule's state after a run.
type nextPatrolStateResult struct {
	streak, lasting, alertLevel int
	since                       sql.NullInt64
	// alert is what the run tells its person; "" when they already know.
	alert models.PatrolAlertKind
	pause bool
	// good: the run went well, so there is nothing left to look at.
	good bool
}

// nextPatrolState applies the rules of docs/PATROL-ALERTS.md to one run's end.
// nil means the run says nothing about the patrol.
func nextPatrolState(st patrolScheduleState, trigger models.ChatScheduleTrigger, end PatrolTurnEnd, finishedAt int64) *nextPatrolStateResult {
	next := nextPatrolStateResult{alertLevel: st.alertLevel}
	switch end.Result {
	case models.PatrolSucceeded:
		// A good run ends the streak; the next failure is news again.
		next.alertLevel = patrolAlertedNothing
		next.good = true
		return &next
	case models.PatrolProblem:
		// The turn finished, so it is not a failed run: it never counts
		// towards the pause.
		if st.alertLevel < patrolAlertedProblem {
			next.alertLevel = patrolAlertedProblem
			next.alert = models.PatrolAlertProblem
		}
	case models.PatrolFailed:
		next.streak, next.lasting, next.since = st.streak, st.lasting, st.since
		if trigger == models.ChatScheduleTriggerSchedule {
			next.streak++
			if !end.Temporary {
				next.lasting++
			}
			if !next.since.Valid {
				next.since = sql.NullInt64{Int64: finishedAt, Valid: true}
			}
			next.pause = st.cronExpr != "" && st.status == ChatScheduleStatusActive && !st.ended &&
				failuresPausePatrol(next.streak, next.lasting, finishedAt-next.since.Int64)
		}
		switch {
		case next.pause:
			next.alertLevel = patrolAlertedPause
			next.alert = models.PatrolAlertPaused
		case st.alertLevel < patrolAlertedFailure:
			next.alertLevel = patrolAlertedFailure
			next.alert = models.PatrolAlertFailure
		}
	default:
		return nil
	}
	if st.status == ChatScheduleStatusCancelled {
		// Its person removed it while the run was going.
		next.alert = ""
	}
	return &next
}

// failuresPausePatrol: enough failed scheduled runs in a row pause a patrol,
// at once when that many were lasting ones, and otherwise only when the
// failures have gone on for the whole window.
func failuresPausePatrol(streak, lasting int, seconds int64) bool {
	if lasting >= PatrolPauseAfterFailures {
		return true
	}
	return streak >= PatrolPauseAfterFailures && seconds >= int64(PatrolTemporaryFailureWindow/time.Second)
}

func writePatrolStateTx(ctx context.Context, tx *sql.Tx, schedID string, st patrolScheduleState, next nextPatrolStateResult, end PatrolTurnEnd, now int64, fireID string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+`
		    SET last_result = $2, last_cause = $3, last_detail = $4, last_result_at = $5,
		        failure_streak = $6, failure_streak_lasting = $7, failure_streak_since = $8,
		        alert_level = $9,
		        alert_unseen = CASE WHEN $10 THEN TRUE
		                            WHEN $11 AND pause_reason = '' THEN FALSE
		                            ELSE alert_unseen END
		  WHERE id = $1`,
		schedID, string(end.Result), end.Cause, end.Detail, now,
		next.streak, next.lasting, next.since, next.alertLevel, next.alert != "", next.good); err != nil {
		return err
	}
	if !next.pause {
		return nil
	}
	// The same effects as a person's pause (updateLockedChatScheduleTx): a
	// fire in flight is revoked and runs not yet started are cancelled. Only
	// this run's own fire is left alone, if the scheduler has yet to settle
	// it: it ran, and the settle is what counts it.
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+`
		    SET status = 'paused', pause_reason = $2, pause_cause = $3, updated_at = $4
		  WHERE id = $1`,
		schedID, models.PatrolPauseFailures, end.Cause, now); err != nil {
		return err
	}
	if st.fireID != "" && st.fireID != fireID {
		if _, err := tx.ExecContext(ctx,
			`UPDATE `+chatSchedulesTable+`
			    SET lease_owner = NULL, lease_expires_at = NULL, fire_id = NULL,
			        fire_trigger = NULL, fire_run_number = NULL, fire_failures = 0
			  WHERE id = $1`, schedID); err != nil {
			return err
		}
	}
	return cancelUnstartedPatrolRunsTx(ctx, tx, st.convID, ChatPatrolInputKeyPrefix+schedID+":%", now)
}

// InterruptRunningPatrolRuns closes the runs the last process left running. It
// runs at boot, before any turn starts. An interrupted run is not a failure;
// one whose input goes back to the queue is running again once its turn is.
func (s *Store) InterruptRunningPatrolRuns(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE `+patrolResultsTable+` SET result = 'interrupted', finished_at = $1 WHERE result = 'running'`,
		time.Now().Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// MarkPatrolAlertsSeen takes the "something went wrong" mark off the given
// schedules of userEmail's own. It returns how many had it.
func (s *Store) MarkPatrolAlertsSeen(ctx context.Context, userEmail string, scheduleIDs []string) (int, error) {
	if len(scheduleIDs) == 0 {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+` SET alert_unseen = FALSE
		  WHERE user_email = $1 AND id = ANY($2::text[]) AND alert_unseen`,
		userEmail, scheduleIDs)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// PatrolAlertsMuted reports whether userEmail turned the browser and email
// alerts about their patrols off (Settings → General → Patrol alerts).
func (s *Store) PatrolAlertsMuted(ctx context.Context, userEmail string) (bool, error) {
	var muted bool
	err := s.db.QueryRowContext(ctx,
		`SELECT patrol_alerts_muted FROM chat.user_approval_alert_prefs WHERE user_email = $1`,
		normalizeEmail(userEmail)).Scan(&muted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return muted, err
}

// SetPatrolAlertsMuted saves that choice, beside the approval-alert ones and
// without touching them.
func (s *Store) SetPatrolAlertsMuted(ctx context.Context, userEmail string, muted bool) error {
	email := normalizeEmail(userEmail)
	if email == "" {
		return errors.New("patrol alert prefs: user_email is required")
	}
	return s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO chat.user_approval_alert_prefs (user_email, muted, muted_rules, updated_at, patrol_alerts_muted)
			 VALUES ($1, FALSE, '[]'::jsonb, $2, $3)
			 ON CONFLICT (user_email) DO UPDATE
			    SET patrol_alerts_muted = EXCLUDED.patrol_alerts_muted, updated_at = EXCLUDED.updated_at`,
			email, time.Now().Unix(), muted)
		return err
	})
}
