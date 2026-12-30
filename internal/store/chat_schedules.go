package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/cron"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// Chat schedules are rows of the scheduler (#2049 M5, ADR-0104): the table is
// sched.chat_schedules, created and owned by the sched migrations (076, rows moved by 077), and
// the scheduler's one tick loop claims, leases, settles and records every
// fire (internal/sched/db/chat_schedules.go). The chat store keeps the half
// that belongs to a conversation, in the same database: editing a schedule's
// definition in the transaction that locks and checks its conversation, and
// delivering a fire as a queued turn (DeliverChatScheduleFire).
const chatSchedulesTable = config.SchedSchema + ".chat_schedules"

// chatScheduleRunsTable is the schedules' run history (sched-owned; the chat
// store only reads it, for a patrol's Recent runs: ListPatrolRuns).
const chatScheduleRunsTable = config.SchedSchema + ".chat_schedule_runs"

// deleteUserChatSchedulesTx erases a user's chat schedules (and, by sched's
// cascade, their run history). The scheduler's table may not exist yet when a
// chat-only CLI verb (fleet chat user del, fleet admin rm) runs before the
// first boot has migrated the sched schema; then there is nothing to erase.
//
// The legacy table matters too: on a database from the previous release that
// a chat-only verb opened (the chat store migrates, the scheduler does not),
// a user's schedules are still in chat.chat_schedules — some of them in other
// people's conversations, which the conversation cascade does not reach — and
// sched migration 077 would later move them under the erased identity. So
// whichever of the two tables exists is cleaned; both, when both do.
func deleteUserChatSchedulesTx(ctx context.Context, tx *sql.Tx, email string) error {
	for _, t := range []struct{ table, del string }{
		{chatSchedulesTable, `DELETE FROM ` + chatSchedulesTable + ` WHERE user_email = $1`},
		{legacyChatSchedulesTable, `DELETE FROM ` + legacyChatSchedulesTable + ` WHERE user_email = $1`},
	} {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, t.table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, err := tx.ExecContext(ctx, t.del, email); err != nil {
			return err
		}
	}
	return nil
}

// legacyChatSchedulesTable is where chat schedules lived before sched
// migration 077 moved them (chat migrations 086 + 096).
const legacyChatSchedulesTable = config.ChatSchema + ".chat_schedules"

// ChatSchedule status values (the sched.chat_schedules CHECK constraint).
const (
	ChatScheduleStatusActive    = models.ChatScheduleStatusActive
	ChatScheduleStatusPaused    = models.ChatScheduleStatusPaused
	ChatScheduleStatusCompleted = models.ChatScheduleStatusCompleted
	ChatScheduleStatusCancelled = models.ChatScheduleStatusCancelled
)

// ChatScheduleKind values derived from CronExpr vs DurationSeconds.
const (
	ChatScheduleKindPatrol = "patrol"
	ChatScheduleKindTimer  = "timer"
)

// ChatPatrolInputKeyPrefix prefixes client_input_id on every chat_input_queue
// row enqueued by a chat schedule (patrol or timer), so launchQueuedTurn marks
// the resulting turn with agent.InputKindChatPatrol.
const ChatPatrolInputKeyPrefix = "chat-patrol:"

// ChatPatrolInputPrefix is the human-readable header prefix on the turn text
// generated for a scheduled patrol or timer turn.
const ChatPatrolInputPrefix = "[Scheduled "

// MaxActiveSchedulesPerConversation bounds how many active or paused schedules
// a single conversation can hold at once.
const MaxActiveSchedulesPerConversation = 5

// Validation bounds for recurring patrols and one-shot timers. Vars so tests
// can tighten or relax them without sleeping.
var (
	MinChatPatrolCronInterval   = 5 * time.Minute
	MinChatTimerDurationSeconds = 10
	MaxChatTimerDurationSeconds = 30 * 24 * 3600
)

// chatPatrolCadenceWindow is how many gaps after a patrol's next firing
// validateAndComputeNextCron compares with MinChatPatrolCronInterval. The web
// forms run the same check (web/src/app/shared/lib/patrolScheduleRules.ts);
// TestPatrolScheduleRulesContract records this value for them.
const chatPatrolCadenceWindow = 48

// NoticeArchivePausedSchedules is the UI-only notice written into a chat whose
// patrols were paused because it was archived.
const NoticeArchivePausedSchedules = "archive_paused_schedules"

func archivePausedNotice(n int) string {
	if n == 1 {
		return "Archiving this chat paused its schedule (a patrol or timer). Resume it from the Patrol bar after unarchiving."
	}
	return fmt.Sprintf("Archiving this chat paused its %d patrols and timers. Resume them from the Patrol bar after unarchiving.", n)
}

// ErrScheduleInArchivedChat refuses starting a schedule in an archived chat.
// It wraps ErrInvalidChatSchedule; the HTTP layer answers it with a sentence
// of its own so the browser's error catalog can translate it.
var ErrScheduleInArchivedChat = fmt.Errorf("%w: this chat is archived; unarchive it before starting a patrol or timer", ErrInvalidChatSchedule)

// conversationArchivedTx reports whether the chat is archived.
func conversationArchivedTx(ctx context.Context, tx *sql.Tx, convID string) (bool, error) {
	var archived bool
	err := tx.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM conversations WHERE id = $1`, convID).Scan(&archived)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return archived, err
}

// cancelUnstartedPatrolRunsTx cancels a chat's patrol runs that have not
// started, for a pause, a cancel or an archive; runsLike narrows them to one
// schedule's runs (a LIKE pattern on the input key), or is "%" for every
// schedule in the chat. A run has not started while it waits in the queue,
// nor after a drain has claimed it (ClaimNextQueuedInput: 'running' under a
// ClaimTurnPrefix placeholder) until the launch binds it to its turn
// (BindInputTurn). The claim takes neither the chat's nor the schedule's
// lock, so cancelling only 'queued' rows passed over a run claimed a moment
// before (or one whose claim this statement waited on, as it re-checks the
// claimed row), and the drain launched it after the pause or archive had
// succeeded. Cancelled here, the claimed row makes the bind find it no longer
// running, and the launch is refused, as for a Stop by key
// (CancelUnlaunchedInput). A run bound to its turn has started and is left to
// finish, as a pause has always left it.
func cancelUnstartedPatrolRunsTx(ctx context.Context, tx *sql.Tx, convID, runsLike string, nowUnix int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE chat_input_queue SET state = 'cancelled', updated_at = $1
		  WHERE conversation_id = $2 AND mode = 'patrol' AND client_input_id LIKE $3
		    AND (state = 'queued' OR (state = 'running' AND turn_id LIKE $4))`,
		nowUnix, convID, runsLike, ClaimTurnPrefix+"%")
	return err
}

// pauseConversationSchedulesTx pauses every active schedule in a chat, whoever
// owns it, with the same effects as an owner's pause (UpdateChatSchedule): a
// fire in flight is revoked and the schedules' runs not yet started are
// cancelled (cancelUnstartedPatrolRunsTx). An archive (SetArchived) and a move
// to the recycle bin (AdminMoveChatToBin) both stop a chat's schedules with
// it. The caller holds the conversation's row lock. It returns how many it
// paused.
func pauseConversationSchedulesTx(ctx context.Context, tx *sql.Tx, convID string, nowUnix int64) (int, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+`
		    SET status = 'paused', updated_at = $2
		  WHERE conversation_id = $1 AND status = 'active'`, convID, nowUnix)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	// Fires are revoked on every schedule in the chat, not only the ones just
	// paused: a Run now on an already-paused patrol holds a fire too, and its
	// delivery, or its retry after a deferral or a failure, would otherwise
	// queue a turn in the archived chat, and its settle would count a turn
	// the recycle bin cancelled (or, the chat gone, cancel the schedule).
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+`
		    SET lease_owner = NULL, lease_expires_at = NULL, fire_id = NULL,
		        fire_trigger = NULL, fire_run_number = NULL, fire_failures = 0
		  WHERE conversation_id = $1 AND lease_owner IS NOT NULL`, convID); err != nil {
		return 0, err
	}
	// Patrol runs not yet started are cancelled even when nothing was active:
	// a Run now on a paused patrol, or a timer that completed after queueing
	// its turn, leaves one behind.
	if err := cancelUnstartedPatrolRunsTx(ctx, tx, convID, "%", nowUnix); err != nil {
		return 0, err
	}
	return int(n), nil
}

// Sentinel errors returned by chat schedule store operations.
var (
	ErrChatScheduleNotFound = errors.New("chat schedule not found")
	ErrInvalidChatSchedule  = errors.New("invalid chat schedule")
)

// ChatSchedule is a recurring patrol or one-shot timer bound to a conversation.
type ChatSchedule struct {
	ID              string `json:"id"`
	ConversationID  string `json:"conversation_id"`
	UserEmail       string `json:"user_email"`
	Title           string `json:"title"`
	Prompt          string `json:"prompt"`
	Kind            string `json:"kind"`
	CronExpr        string `json:"cron,omitempty"`
	Timezone        string `json:"timezone"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	Status          string `json:"status"`
	NextRunAt       int64  `json:"next_run_at"`
	LastRunAt       *int64 `json:"last_run_at,omitempty"`
	RunCount        int    `json:"run_count"`
	MaxRuns         int    `json:"max_runs,omitempty"`
	// FullHistory opts the patrol out of cheaper wakes: every run is sent the
	// whole conversation (docs/PATROL-COST-CONTROLS.md).
	FullHistory bool  `json:"full_history,omitempty"`
	CreatedAt   int64 `json:"created_at"`
	UpdatedAt   int64 `json:"updated_at"`
	PatrolHealth
}

// ChatScheduleInput is the creation payload for CreateChatSchedule.
type ChatScheduleInput struct {
	ConversationID  string
	UserEmail       string
	Title           string
	Prompt          string
	CronExpr        string
	Timezone        string
	DurationSeconds int
	MaxRuns         int
	// AllowMultiple, when false (default), updates an existing active/paused
	// recurring patrol in the same conversation instead of creating a second
	// overlapping recurring patrol.
	AllowMultiple bool
	// FullHistory sets ChatSchedule.FullHistory. nil leaves it off on a new
	// schedule and as it is on a patrol updated in place.
	FullHistory *bool
}

// ChatSchedulePatch describes a partial update to an existing ChatSchedule.
type ChatSchedulePatch struct {
	Title           *string
	Prompt          *string
	CronExpr        *string
	Timezone        *string
	DurationSeconds *int
	MaxRuns         *int
	Status          *string
	FullHistory     *bool
}

const chatScheduleSelectCols = `
	id, conversation_id, user_email, title, prompt, cron_expr, timezone,
	duration_seconds, status, next_run_at, last_run_at, run_count, max_runs,
	created_at, updated_at, full_history, ` + patrolHealthCols

func scanChatSchedule(row interface{ Scan(dest ...any) error }) (ChatSchedule, error) {
	var (
		s            ChatSchedule
		lastRunAt    sql.NullInt64
		lastResultAt sql.NullInt64
	)
	err := row.Scan(
		&s.ID, &s.ConversationID, &s.UserEmail, &s.Title, &s.Prompt,
		&s.CronExpr, &s.Timezone, &s.DurationSeconds, &s.Status,
		&s.NextRunAt, &lastRunAt, &s.RunCount, &s.MaxRuns,
		&s.CreatedAt, &s.UpdatedAt, &s.FullHistory,
		&s.LastResult, &s.LastCause, &s.LastDetail, &lastResultAt,
		&s.FailedRuns, &s.PauseReason, &s.PauseCause, &s.AlertUnseen,
	)
	if err != nil {
		return ChatSchedule{}, err
	}
	if lastRunAt.Valid {
		v := lastRunAt.Int64
		s.LastRunAt = &v
	}
	s.LastResultAt = lastResultAt.Int64
	if s.CronExpr != "" {
		s.Kind = ChatScheduleKindPatrol
	} else {
		s.Kind = ChatScheduleKindTimer
	}
	return s, nil
}

// normalizeTimezone validates tz (defaulting empty to "UTC") and returns the
// canonical location name and *time.Location.
func normalizeTimezone(tz string) (string, *time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return "UTC", time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		// The zone name alone: LoadLocation's own error only repeats it
		// ("unknown time zone X"), in English the browser cannot translate.
		return "", nil, fmt.Errorf("%w: invalid timezone %q", ErrInvalidChatSchedule, tz)
	}
	return tz, loc, nil
}

// splitCronTZ separates an inline CRON_TZ=/TZ= prefix from a cron spec: the
// bare spec and the zone the prefix named ("" without one). ok is false for a
// malformed prefix.
func splitCronTZ(spec string) (bare, zone string, ok bool) {
	spec = strings.TrimSpace(spec)
	if !strings.HasPrefix(spec, "TZ=") && !strings.HasPrefix(spec, "CRON_TZ=") {
		return spec, "", true
	}
	i := strings.Index(spec, " ")
	eq := strings.Index(spec, "=")
	if i < 0 || eq < 0 || eq+1 >= i {
		return spec, "", false
	}
	return strings.TrimSpace(spec[i+1:]), spec[eq+1 : i], true
}

// CronSpecWithoutZone is the cadence an edit of an existing schedule stores
// for spec. An edit keeps the schedule's own zone (applyChatSchedulePatch:
// cleanCronExpr is given the stored zone, which is never empty, so an inline
// CRON_TZ=/TZ= prefix only comes off); the zone changes only through the
// edit's own timezone. A malformed prefix is returned as written, since the
// edit refuses it. The approval card for a chat_patrol update reads its
// cadence through this, so it shows what the edit will store.
func CronSpecWithoutZone(spec string) string {
	if bare, _, ok := splitCronTZ(spec); ok {
		return bare
	}
	return strings.TrimSpace(spec)
}

// cleanCronExpr strips any inline CRON_TZ=/TZ= prefix if the caller passed one
// and returns the bare cron spec and extracted timezone (if any). The prefix's
// zone is used only when tz is empty.
func cleanCronExpr(spec, tz string) (string, string, *time.Location, error) {
	spec, inline, ok := splitCronTZ(spec)
	if !ok {
		return "", "", nil, fmt.Errorf("%w: invalid CRON_TZ prefix in %q", ErrInvalidChatSchedule, spec)
	}
	if strings.TrimSpace(tz) == "" {
		tz = inline
	}
	normTZ, loc, err := normalizeTimezone(tz)
	if err != nil {
		return "", "", nil, err
	}
	return spec, normTZ, loc, nil
}

// cronParseRefusal is the refusal of a cron expression internal/cron did not
// parse, in fleet's words: a whole sentence for each problem, and for each
// field, so the browser's catalog knows every one (TestBackendErrorCatalog)
// and shows it in the person's language. The parser's own text is never
// sent: it is English only, and can carry the standard library's
// ("strconv.Atoi: parsing …"). The words follow the forms' own check
// (describePatrolScheduleProblem in patrolScheduleRules.ts), so a schedule
// reads the same whichever side refuses it. A persona's suggested patrol
// puts these inside its own refusal ("invalid persona: patrol %q: …").
func cronParseRefusal(spec string, err error) error {
	var refused *cron.ParseError
	if !errors.As(err, &refused) {
		return fmt.Errorf("%w: invalid cron expression %q", ErrInvalidChatSchedule, spec)
	}
	switch refused.Problem {
	case cron.ProblemEmpty:
		return fmt.Errorf("%w: cron expression cannot be empty", ErrInvalidChatSchedule)
	case cron.ProblemLocation:
		// A second CRON_TZ= prefix: cleanCronExpr took the first one off.
		return fmt.Errorf("%w: invalid timezone %q", ErrInvalidChatSchedule, refused.Text)
	case cron.ProblemNoSchedule:
		return fmt.Errorf("%w: invalid CRON_TZ prefix in %q", ErrInvalidChatSchedule, spec)
	case cron.ProblemDescriptor:
		return fmt.Errorf("%w: invalid cron expression %q: it isn't a schedule the server knows; use 5 fields, or @hourly, @daily, @weekly, @monthly, @yearly, or @every with a duration such as @every 30m", ErrInvalidChatSchedule, spec)
	case cron.ProblemFieldCount:
		return fmt.Errorf("%w: invalid cron expression %q: a cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has %d", ErrInvalidChatSchedule, spec, refused.Value)
	case cron.ProblemRange:
		switch refused.Field {
		case cron.Minute:
			return fmt.Errorf("%w: invalid cron expression %q: the minute field allows %d to %d; %d is out of range", ErrInvalidChatSchedule, spec, refused.Min, refused.Max, refused.Value)
		case cron.Hour:
			return fmt.Errorf("%w: invalid cron expression %q: the hour field allows %d to %d; %d is out of range", ErrInvalidChatSchedule, spec, refused.Min, refused.Max, refused.Value)
		case cron.Dom:
			return fmt.Errorf("%w: invalid cron expression %q: the day-of-month field allows %d to %d; %d is out of range", ErrInvalidChatSchedule, spec, refused.Min, refused.Max, refused.Value)
		case cron.Month:
			return fmt.Errorf("%w: invalid cron expression %q: the month field allows %d to %d; %d is out of range", ErrInvalidChatSchedule, spec, refused.Min, refused.Max, refused.Value)
		case cron.Dow:
			return fmt.Errorf("%w: invalid cron expression %q: the day-of-week field allows %d to %d; %d is out of range", ErrInvalidChatSchedule, spec, refused.Min, refused.Max, refused.Value)
		default: // seconds: a 5-field expression has none
		}
	case cron.ProblemValue:
		switch refused.Field {
		case cron.Minute:
			return fmt.Errorf("%w: invalid cron expression %q: the minute field has a value the scheduler can't read: %q", ErrInvalidChatSchedule, spec, refused.Text)
		case cron.Hour:
			return fmt.Errorf("%w: invalid cron expression %q: the hour field has a value the scheduler can't read: %q", ErrInvalidChatSchedule, spec, refused.Text)
		case cron.Dom:
			return fmt.Errorf("%w: invalid cron expression %q: the day-of-month field has a value the scheduler can't read: %q", ErrInvalidChatSchedule, spec, refused.Text)
		case cron.Month:
			return fmt.Errorf("%w: invalid cron expression %q: the month field has a value the scheduler can't read: %q", ErrInvalidChatSchedule, spec, refused.Text)
		case cron.Dow:
			return fmt.Errorf("%w: invalid cron expression %q: the day-of-week field has a value the scheduler can't read: %q", ErrInvalidChatSchedule, spec, refused.Text)
		default: // seconds: a 5-field expression has none
		}
	}
	// A field a 5-field expression does not have.
	return fmt.Errorf("%w: invalid cron expression %q", ErrInvalidChatSchedule, spec)
}

// validateAndComputeNextCron parses a 5-field cron expression (or @descriptor),
// enforces MinChatPatrolCronInterval between consecutive firings, and returns
// the next firing Unix timestamp after now.
//
// The web forms run these same checks, in this order, before anything is
// created (web/src/app/shared/lib/patrolScheduleRules.ts). A changed rule or
// a new refusal here needs a case in TestPatrolScheduleRulesContract, a rule
// name in its patrolScheduleRule, and the port updated: the web contract test
// fails until it agrees.
func validateAndComputeNextCron(cronExpr, tz string, now time.Time) (string, string, int64, error) {
	cleanSpec, normTZ, loc, err := cleanCronExpr(cronExpr, tz)
	if err != nil {
		return "", "", 0, err
	}
	if cleanSpec == "" {
		return "", "", 0, fmt.Errorf("%w: cron expression cannot be empty", ErrInvalidChatSchedule)
	}
	sched, err := cron.ParseStandard(cleanSpec)
	if err != nil {
		return "", "", 0, cronParseRefusal(cleanSpec, err)
	}
	base := now.In(loc)
	next1 := sched.Next(base)
	if next1.IsZero() {
		return "", "", 0, fmt.Errorf("%w: cron expression %q never fires", ErrInvalidChatSchedule, cleanSpec)
	}
	if MinChatPatrolCronInterval > 0 {
		cur := next1
		for i := 0; i < chatPatrolCadenceWindow; i++ {
			nxt := sched.Next(cur)
			if nxt.IsZero() {
				break
			}
			if nxt.Sub(cur) < MinChatPatrolCronInterval {
				return "", "", 0, fmt.Errorf("%w: patrol cadence must be at least %s between runs", ErrInvalidChatSchedule, MinChatPatrolCronInterval)
			}
			cur = nxt
		}
	}
	return cleanSpec, normTZ, next1.Unix(), nil
}

// PreviewChatScheduleCron validates a recurring patrol's cadence exactly as
// an edit does (validateAndComputeNextCron: the cron parser, the timezone and
// MinChatPatrolCronInterval) and returns its canonical form and its next n
// firings after now, as Unix seconds. The administrator's schedule edit shows
// these before it is applied.
func PreviewChatScheduleCron(cronExpr, tz string, now time.Time, n int) (spec, zone string, runs []int64, err error) {
	spec, zone, first, err := validateAndComputeNextCron(cronExpr, tz, now)
	if err != nil {
		return "", "", nil, err
	}
	runs = []int64{first}
	if n <= 1 {
		return spec, zone, runs, nil
	}
	sched, err := cron.ParseStandard(spec)
	if err != nil {
		return "", "", nil, cronParseRefusal(spec, err)
	}
	_, loc, err := normalizeTimezone(zone)
	if err != nil {
		return "", "", nil, err
	}
	at := time.Unix(first, 0).In(loc)
	for len(runs) < n {
		at = sched.Next(at)
		if at.IsZero() {
			break
		}
		runs = append(runs, at.Unix())
	}
	return spec, zone, runs, nil
}

// CreateChatSchedule creates a recurring patrol or one-shot timer on a
// conversation owned by in.UserEmail. When in.CronExpr is set and
// !in.AllowMultiple, an existing active or paused recurring patrol on the same
// conversation is updated in place so changing a patrol's cadence or prompt
// never leaves duplicate patrols running.
//
// The schedule's person is stored as accounts are keyed (normalizeEmail),
// whatever form the caller passes, and the chat's owner as the chat stores
// its owner: its runs are that person's turns, spend and patrols list.
func (s *Store) CreateChatSchedule(ctx context.Context, in ChatScheduleInput) (*ChatSchedule, error) {
	in.UserEmail = normalizeEmail(in.UserEmail)
	now := time.Now()
	nowUnix := now.Unix()

	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("%w: prompt is required", ErrInvalidChatSchedule)
	}
	cronSpec := strings.TrimSpace(in.CronExpr)
	if (cronSpec == "" && in.DurationSeconds <= 0) || (cronSpec != "" && in.DurationSeconds > 0) {
		return nil, fmt.Errorf("%w: specify either cron (for a recurring patrol) or duration_seconds (for a one-shot timer), not both", ErrInvalidChatSchedule)
	}

	var (
		normTZ    string
		nextRunAt int64
		maxRuns   = in.MaxRuns
		err       error
	)
	if cronSpec != "" {
		cronSpec, normTZ, nextRunAt, err = validateAndComputeNextCron(cronSpec, in.Timezone, now)
		if err != nil {
			return nil, err
		}
		if maxRuns < 0 {
			maxRuns = 0
		}
	} else {
		if in.DurationSeconds < MinChatTimerDurationSeconds || in.DurationSeconds > MaxChatTimerDurationSeconds {
			return nil, fmt.Errorf("%w: duration_seconds must be between %d and %d", ErrInvalidChatSchedule, MinChatTimerDurationSeconds, MaxChatTimerDurationSeconds)
		}
		normTZ, _, err = normalizeTimezone(in.Timezone)
		if err != nil {
			return nil, err
		}
		nextRunAt = nowUnix + int64(in.DurationSeconds)
		maxRuns = 1
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		if cronSpec != "" {
			title = "Chat Patrol"
		} else {
			title = "Scheduled Timer"
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	owner, err := s.lockAndVerifyOwnedOrMultiplayerTx(ctx, tx, in.UserEmail, in.ConversationID)
	if err != nil {
		return nil, err
	}
	// The owner's schedule names the owner as the chat stores it. That is the
	// account's key for every chat except one migration 0218 left in the form
	// a webhook bundle wrote (an owner with a non-ASCII character, or with no
	// account older than the chat); there a turn runs as that form and the
	// chat's other rows carry it too, the patrol updated in place below is
	// found by it, and the patrol is not listed for an account the chat is
	// not given to.
	if normalizeEmail(owner) == in.UserEmail {
		in.UserEmail = owner
	}
	if archived, err := conversationArchivedTx(ctx, tx, in.ConversationID); err != nil {
		return nil, err
	} else if archived {
		return nil, ErrScheduleInArchivedChat
	}

	// If creating a recurring patrol and AllowMultiple is false, update the
	// conversation's existing active/paused recurring patrol in place.
	if cronSpec != "" && !in.AllowMultiple {
		var existingID string
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM `+chatSchedulesTable+`
			  WHERE conversation_id = $1 AND user_email = $2
			    AND status IN ('active', 'paused') AND cron_expr <> ''
			  ORDER BY created_at DESC, id DESC LIMIT 1
			  FOR UPDATE`,
			in.ConversationID, in.UserEmail,
		).Scan(&existingID)
		if err == nil && existingID != "" {
			sched, err := scanChatSchedule(tx.QueryRowContext(ctx,
				`UPDATE `+chatSchedulesTable+`
				    SET title = $1, prompt = $2, cron_expr = $3, timezone = $4,
				        duration_seconds = 0, status = 'active', next_run_at = $5,
				        max_runs = $6, updated_at = $7, def_version = def_version + 1,
				        full_history = COALESCE($9, full_history),
				        `+clearPatrolStreakSQL+`
				  WHERE id = $8
				  RETURNING `+chatScheduleSelectCols,
				title, prompt, cronSpec, normTZ, nextRunAt, maxRuns, nowUnix, existingID, in.FullHistory,
			))
			if err != nil {
				return nil, err
			}
			if err := tx.Commit(); err != nil {
				return nil, err
			}
			return &sched, nil
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	var activeCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM `+chatSchedulesTable+`
		  WHERE conversation_id = $1 AND status IN ('active', 'paused')`,
		in.ConversationID,
	).Scan(&activeCount); err != nil {
		return nil, err
	}
	if activeCount >= MaxActiveSchedulesPerConversation {
		return nil, fmt.Errorf("%w: conversation already has %d active/paused schedules (max %d)",
			ErrInvalidChatSchedule, activeCount, MaxActiveSchedulesPerConversation)
	}

	id := uuid.NewString()
	sched, err := scanChatSchedule(tx.QueryRowContext(ctx,
		`INSERT INTO `+chatSchedulesTable+` (
			id, conversation_id, user_email, title, prompt, cron_expr, timezone,
			duration_seconds, status, next_run_at, run_count, max_runs,
			created_at, updated_at, full_history
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active', $9, 0, $10, $11, $11, COALESCE($12, FALSE))
		RETURNING `+chatScheduleSelectCols,
		id, in.ConversationID, in.UserEmail, title, prompt, cronSpec, normTZ,
		in.DurationSeconds, nextRunAt, maxRuns, nowUnix, in.FullHistory,
	))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &sched, nil
}

// ListChatSchedules lists schedules for a conversation owned by userEmail.
// When includeTerminal is false, only active and paused schedules are returned.
func (s *Store) ListChatSchedules(ctx context.Context, userEmail, convID string, includeTerminal bool) ([]ChatSchedule, error) {
	if s == nil || s.db == nil {
		return []ChatSchedule{}, nil
	}
	query := `SELECT ` + chatScheduleSelectCols + `
		FROM ` + chatSchedulesTable + `
		WHERE conversation_id = $1 AND ($2 = '' OR user_email = $2)`
	if !includeTerminal {
		query += ` AND status IN ('active', 'paused')`
	}
	query += ` ORDER BY created_at ASC, id ASC`

	rows, err := s.db.QueryContext(ctx, query, convID, userEmail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ChatSchedule{}
	for rows.Next() {
		item, err := scanChatSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// UserPatrol is one recurring patrol as the Patrols page and the sidebar list
// it (docs/SIDEBAR.md, docs/PATROL-LAUNCHPAD.md): what a row shows and links
// to. The listings leave the prompt out — it has no length bound and no row
// reads it; GetUserPatrol fills it for the patrol's own creator.
// ConversationOwner is not serialised: the HTTP layer uses it to re-check
// access to chats the caller does not own.
type UserPatrol struct {
	ID                string `json:"id"`
	ConversationID    string `json:"conversation_id"`
	Title             string `json:"title"`
	ConversationTitle string `json:"conversation_title"`
	CronExpr          string `json:"cron"`
	Timezone          string `json:"timezone"`
	Status            string `json:"status"`
	NextRunAt         int64  `json:"next_run_at"`
	LastRunAt         *int64 `json:"last_run_at,omitempty"`
	RunCount          int    `json:"run_count"`
	// ApprovalMode is the patrol's chat's approval mode ("manual", "auto" or
	// "autonomous"): how much a run may do without stopping for a card.
	ApprovalMode string `json:"approval_mode"`
	// Mine is true for a patrol the caller set up (they can run, pause, edit
	// and remove it). False is a teammate's patrol in a chat the caller can
	// open: listed to read, and OwnerEmail says whose it is.
	Mine       bool   `json:"mine"`
	OwnerEmail string `json:"owner_email,omitempty"`
	// OwnsChat is true when the patrol's chat is the caller's own. The
	// approval mode is the chat's, and only its owner may change it
	// (SetApprovalMode), so a patrol the caller set up in a teammate's
	// Multiplayer chat is Mine with OwnsChat false.
	OwnsChat bool `json:"owns_chat"`
	// Multiplayer and TeamVisible say how the patrol's chat is shared, so a
	// teammate's row links to the page that opens for them: the chat itself
	// (Multiplayer) or its read-only team view.
	Multiplayer bool `json:"multiplayer,omitempty"`
	TeamVisible bool `json:"team_visible,omitempty"`
	// RunPending: a run is waiting in the chat's queue or running, so its
	// result is still to come.
	RunPending bool `json:"run_pending,omitempty"`
	// PatrolHealth is how the patrol is doing. A teammate's patrol comes
	// without the connectors' names and without the owner's unseen mark.
	PatrolHealth
	// Prompt is what each run is asked to do. Only GetUserPatrol sets it,
	// and only for the patrol's own creator.
	Prompt            string `json:"prompt,omitempty"`
	ConversationOwner string `json:"-"`
}

// userPatrolCols selects a UserPatrol row from chat schedules cs joined to
// their conversation c. The approval mode is the conversation's, reconciled
// the way Conversation.EffectiveApprovalMode does for a row written before
// approval_mode existed.
const userPatrolCols = `cs.id, cs.conversation_id, cs.title, c.title, cs.cron_expr, cs.timezone,
	cs.status, cs.next_run_at, cs.last_run_at, cs.run_count,
	CASE WHEN COALESCE(c.approval_mode, '') IN ('auto', 'autonomous') THEN c.approval_mode
	     WHEN c.auto_approve THEN 'auto' ELSE 'manual' END,
	cs.user_email, c.user_email, c.multiplayer, c.team_visible,
	cs.last_result, cs.last_cause, cs.last_detail, cs.last_result_at,
	cs.failure_streak, cs.pause_reason, cs.pause_cause, cs.alert_unseen,
	EXISTS (SELECT 1 FROM chat_input_queue q
	         WHERE q.conversation_id = cs.conversation_id AND q.state IN ('queued', 'running')
	           AND starts_with(q.client_input_id, '` + ChatPatrolInputKeyPrefix + `' || cs.id || ':'))`

func scanUserPatrol(row rowScanner, caller string) (UserPatrol, error) {
	var (
		p            UserPatrol
		lastRun      sql.NullInt64
		lastResultAt sql.NullInt64
		creator      string
	)
	if err := row.Scan(&p.ID, &p.ConversationID, &p.Title, &p.ConversationTitle, &p.CronExpr,
		&p.Timezone, &p.Status, &p.NextRunAt, &lastRun, &p.RunCount, &p.ApprovalMode,
		&creator, &p.ConversationOwner, &p.Multiplayer, &p.TeamVisible,
		&p.LastResult, &p.LastCause, &p.LastDetail, &lastResultAt,
		&p.FailedRuns, &p.PauseReason, &p.PauseCause, &p.AlertUnseen, &p.RunPending); err != nil {
		return UserPatrol{}, err
	}
	if lastRun.Valid {
		p.LastRunAt = &lastRun.Int64
	}
	p.Mine = pgtext.SameEmail(creator, caller)
	p.OwnsChat = pgtext.SameEmail(p.ConversationOwner, caller)
	p.LastResultAt = lastResultAt.Int64
	if !p.Mine {
		p.OwnerEmail = creator
		p.LastDetail = ""
		p.AlertUnseen = false
	}
	return p, nil
}

// ListUserPatrols returns the active and paused recurring patrols (not
// one-shot timers) that userEmail created, in any non-deleted conversation —
// their own, or a teammate's multiplayer chat they took part in — active ones
// first and each group soonest-next-run first. It does NOT check access to a
// conversation the user does not own; the caller must (multiplayer access can
// be revoked after the patrol was made), so it pages with limit/offset rather
// than capping: rows the caller then drops must not crowd out ones it keeps.
func (s *Store) ListUserPatrols(ctx context.Context, userEmail string, limit, offset int) ([]UserPatrol, error) {
	if s == nil || s.db == nil {
		return []UserPatrol{}, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userPatrolCols+`
		   FROM `+chatSchedulesTable+` cs
		   JOIN conversations c ON c.id = cs.conversation_id
		  WHERE cs.user_email = $1
		    AND c.deleted_at IS NULL
		    AND cs.cron_expr <> ''
		    AND cs.status IN ('active', 'paused')
		  ORDER BY (cs.status = 'active') DESC, cs.next_run_at ASC, cs.id ASC
		  LIMIT $2 OFFSET $3`,
		userEmail, limit, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []UserPatrol{}
	for rows.Next() {
		p, err := scanUserPatrol(rows, userEmail)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListSharedPatrols returns the active and paused recurring patrols that
// OTHER people run in chats userEmail can open: a teammate's chat shared
// with their team or in Multiplayer (the set
// ListSharedAndMultiplayerConversations gives, so the rule for "can open" is
// that one rule), and their own chats where a participant set a patrol up.
// Active first, soonest next run first, at most limit rows. These are for
// reading: only its creator can run, pause, edit or remove a patrol.
func (s *Store) ListSharedPatrols(ctx context.Context, userEmail string, limit int) ([]UserPatrol, error) {
	if s == nil || s.db == nil || strings.TrimSpace(userEmail) == "" {
		return []UserPatrol{}, nil
	}
	shared, err := s.ListSharedAndMultiplayerConversations(ctx, userEmail)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(shared))
	sharedByID := make(map[string]*Conversation, len(shared))
	for i := range shared {
		ids = append(ids, shared[i].ID)
		sharedByID[shared[i].ID] = &shared[i]
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userPatrolCols+`
		   FROM `+chatSchedulesTable+` cs
		   JOIN conversations c ON c.id = cs.conversation_id
		  WHERE cs.user_email <> $1
		    AND (c.id = ANY($2::text[]) OR c.user_email = $1)
		    AND c.deleted_at IS NULL
		    AND c.archived_at IS NULL
		    AND cs.cron_expr <> ''
		    AND cs.status IN ('active', 'paused')
		  ORDER BY (cs.status = 'active') DESC, cs.next_run_at ASC, cs.id ASC
		  LIMIT $3`,
		userEmail, ids, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []UserPatrol{}
	for rows.Next() {
		p, err := scanUserPatrol(rows, userEmail)
		if err != nil {
			return nil, err
		}
		// How the caller reaches a teammate's chat is the shared list's
		// answer, not the chat's raw flags: a Multiplayer chat the caller is
		// excluded from but can read as a team chat is listed there with
		// Multiplayer false, and its patrol must link to the team view.
		if c, ok := sharedByID[p.ConversationID]; ok {
			p.Multiplayer = c.Multiplayer
			p.TeamVisible = c.TeamVisible
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetUserPatrol returns one active or paused recurring patrol by ID, or nil
// when there is none. It does NOT check that userEmail may see it (the HTTP
// layer does, with the same rules as the listings); it only decides whose it
// is, and carries the prompt for its creator alone.
func (s *Store) GetUserPatrol(ctx context.Context, userEmail, scheduleID string) (*UserPatrol, error) {
	if s == nil || s.db == nil || scheduleID == "" {
		return nil, nil
	}
	var prompt string
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userPatrolCols+`, cs.prompt
		   FROM `+chatSchedulesTable+` cs
		   JOIN conversations c ON c.id = cs.conversation_id
		  WHERE cs.id = $1
		    AND c.deleted_at IS NULL
		    AND cs.cron_expr <> ''
		    AND cs.status IN ('active', 'paused')`,
		scheduleID,
	)
	p, err := scanUserPatrol(patrolWithPrompt{row, &prompt}, userEmail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if p.Mine {
		p.Prompt = prompt
	}
	return &p, nil
}

// patrolWithPrompt scans userPatrolCols plus one trailing prompt column.
type patrolWithPrompt struct {
	row    rowScanner
	prompt *string
}

func (r patrolWithPrompt) Scan(dest ...any) error {
	return r.row.Scan(append(dest, r.prompt)...)
}

// PatrolRun is one entry of a patrol's run history, newest first: a run that
// was queued into the chat, or a slot that was turned away and why.
type PatrolRun struct {
	// At is when the scheduler fired it (Unix seconds); DueAt the slot it
	// was for, when recorded.
	At    int64 `json:"at"`
	DueAt int64 `json:"due_at,omitempty"`
	// Trigger is "schedule" (the cadence) or "manual" (Run now).
	Trigger string `json:"trigger"`
	// Outcome is "queued" (a turn ran in the chat), "busy" (the slot was
	// skipped; Reason says why) or "gone" (the chat was no longer there).
	// Reason is one of the models.ChatScheduleBusy* values, including
	// "approval_pending" on a row recorded before ADR-0120, when a waiting
	// approval card still held a scheduled run.
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
	RunNumber int    `json:"run_number,omitempty"`
	// Result is how a queued run's turn ended (models.PatrolResult), "" for
	// a run from before results were recorded or one not yet started, still
	// waiting for a slot or for another try included. Cause
	// is one of models.PatrolCause*; Detail names the connectors a problem
	// is about.
	Result string `json:"result,omitempty"`
	Cause  string `json:"cause,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// MaxPatrolRuns bounds one read of a patrol's run history.
const MaxPatrolRuns = 20

// ListPatrolRuns returns the newest limit entries of a patrol's run history
// (sched.chat_schedule_runs, which the scheduler writes and prunes with the
// tasks' history). It checks no access; the caller has.
func (s *Store) ListPatrolRuns(ctx context.Context, scheduleID string, limit int) ([]PatrolRun, error) {
	if s == nil || s.db == nil || scheduleID == "" {
		return []PatrolRun{}, nil
	}
	if limit <= 0 || limit > MaxPatrolRuns {
		limit = MaxPatrolRuns
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT floor(EXTRACT(EPOCH FROM r.fired_at))::bigint, COALESCE(r.due_at, 0), r.trigger_kind, r.outcome,
		        r.reason, COALESCE(r.run_number, 0),
		        COALESCE(NULLIF(res.result, 'waiting'), ''), COALESCE(res.cause, ''), COALESCE(res.detail, '')
		   FROM `+chatScheduleRunsTable+` r
		   LEFT JOIN `+patrolResultsTable+` res ON r.outcome = 'queued' AND res.input_id = r.input_id
		  WHERE r.schedule_id = $1
		  ORDER BY r.id DESC
		  LIMIT $2`,
		scheduleID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PatrolRun{}
	for rows.Next() {
		var r PatrolRun
		if err := rows.Scan(&r.At, &r.DueAt, &r.Trigger, &r.Outcome, &r.Reason, &r.RunNumber, &r.Result, &r.Cause, &r.Detail); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateChatSchedule applies a partial update (pause, resume, or cadence/prompt
// edit) to an existing schedule owned by userEmail in convID.
func (s *Store) UpdateChatSchedule(ctx context.Context, userEmail, convID, scheduleID string, patch ChatSchedulePatch) (*ChatSchedule, error) {
	now := time.Now()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanChatSchedule(tx.QueryRowContext(ctx,
		`SELECT `+chatScheduleSelectCols+`
		   FROM `+chatSchedulesTable+`
		  WHERE id = $1 AND conversation_id = $2 AND user_email = $3
		  FOR UPDATE`,
		scheduleID, convID, userEmail,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrChatScheduleNotFound
	}
	if err != nil {
		return nil, err
	}
	if cur.Status == ChatScheduleStatusCancelled || cur.Status == ChatScheduleStatusCompleted {
		if isNoOpTerminalSchedulePatch(cur.Status, patch) {
			_ = tx.Commit()
			return &cur, nil
		}
		return nil, fmt.Errorf("%w: cannot modify a %s schedule", ErrInvalidChatSchedule, cur.Status)
	}

	updated, err := updateLockedChatScheduleTx(ctx, tx, cur, patch, now)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &updated, nil
}

// updateLockedChatScheduleTx applies patch to cur, a live schedule row the
// caller has already locked FOR UPDATE inside tx, and writes it: the one
// write path of a schedule edit, shared by the owner (UpdateChatSchedule) and
// an administrator (AdminSetChatScheduleCron), so both validate the same way
// (applyChatSchedulePatch), bump def_version the same way (a definition edit
// supersedes a fire claimed under the old definition), recompute the next run
// the same way, and revoke a fire in flight on a pause or cancel.
func updateLockedChatScheduleTx(ctx context.Context, tx *sql.Tx, cur ChatSchedule, patch ChatSchedulePatch, now time.Time) (ChatSchedule, error) {
	nowUnix := now.Unix()
	before := cur
	wasActive := cur.Status == ChatScheduleStatusActive
	clearStreak := ""
	if err := applyChatSchedulePatch(&cur, patch, now); err != nil {
		return ChatSchedule{}, err
	}
	if !wasActive && cur.Status == ChatScheduleStatusActive {
		// Resuming: an archived chat's schedules stay off (SetArchived paused
		// them so a filed-away chat stops spending).
		if archived, err := conversationArchivedTx(ctx, tx, cur.ConversationID); err != nil {
			return ChatSchedule{}, err
		} else if archived {
			return ChatSchedule{}, ErrScheduleInArchivedChat
		}
		// Resume starts afresh: the failures before it neither count towards
		// the next pause nor keep the next failure quiet.
		clearStreak = ", " + clearPatrolStreakSQL
	} else if cur.Prompt != before.Prompt || cur.CronExpr != before.CronExpr || cur.Timezone != before.Timezone ||
		cur.DurationSeconds != before.DurationSeconds || cur.FullHistory != before.FullHistory {
		// Another task or schedule: the failures were the old one's.
		clearStreak = ", " + clearPatrolCountSQL
	}

	updated, err := scanChatSchedule(tx.QueryRowContext(ctx,
		`UPDATE `+chatSchedulesTable+`
		    SET title = $1, prompt = $2, cron_expr = $3, timezone = $4,
		        duration_seconds = $5, status = $6, next_run_at = $7,
		        max_runs = $8, updated_at = $9,
		        def_version = def_version + CASE WHEN $11 THEN 1 ELSE 0 END,
		        full_history = $12`+clearStreak+`
		  WHERE id = $10
		  RETURNING `+chatScheduleSelectCols,
		cur.Title, cur.Prompt, cur.CronExpr, cur.Timezone,
		cur.DurationSeconds, cur.Status, cur.NextRunAt,
		cur.MaxRuns, nowUnix, cur.ID, patch.editsDefinition(), cur.FullHistory,
	))
	if err != nil {
		return ChatSchedule{}, err
	}

	if updated.Status == ChatScheduleStatusCancelled || updated.Status == ChatScheduleStatusPaused {
		// Revoke any fire in flight, under the row lock its settle needs: a
		// fire not yet delivered is then stale, and one already delivered —
		// whose run, unless started, is cancelled just below — settles to
		// nothing, so a turn the user stopped is never counted as a run and a
		// paused one-shot is never completed behind their back.
		if _, err := tx.ExecContext(ctx,
			`UPDATE `+chatSchedulesTable+`
			    SET lease_owner = NULL, lease_expires_at = NULL, fire_id = NULL,
			        fire_trigger = NULL, fire_run_number = NULL, fire_failures = 0
			  WHERE id = $1 AND lease_owner IS NOT NULL`, cur.ID); err != nil {
			return ChatSchedule{}, err
		}
		if err := cancelUnstartedPatrolRunsTx(ctx, tx, cur.ConversationID, ChatPatrolInputKeyPrefix+cur.ID+":%", nowUnix); err != nil {
			return ChatSchedule{}, err
		}
	}

	return updated, nil
}

// RefreshClaimedPatrolInput gives row, a patrol run the drain has claimed
// (ClaimNextQueuedInput) and is about to launch, the text of its schedule's
// definition as it is now, and stores that text on the row. A run waits in
// the chat's queue with the text it was delivered with, and an edit's
// def_version bump only supersedes a fire not yet delivered; refreshing at
// launch is what lets an edit made while the run waited (or after a claim
// that was put back) reach it. An edit never writes the queue rows itself:
// it would hold their locks until it committed, and the drain's claim (FOR
// UPDATE SKIP LOCKED) would then pass over a patrol at the head of the queue.
//
// The schedule is read FOR SHARE, so an edit still committing is waited for
// and the run starts with the edited text (the scheduler's due claim passes
// over the row for that moment, as it does an edit, and takes it on its next
// pass). Once the refresh has read it, the run has started: a later edit
// reaches the next run, not this one. A row that is not a patrol run, or
// whose schedule is gone, keeps its text.
func (s *Store) RefreshClaimedPatrolInput(ctx context.Context, row *InputQueueRow) error {
	if s == nil || s.db == nil || row == nil || row.Mode != InputModePatrol {
		return nil
	}
	schedID, run, ok := parseChatScheduleInputKey(row.ClientInputID)
	if !ok {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	sched, err := scanChatSchedule(tx.QueryRowContext(ctx,
		`SELECT `+chatScheduleSelectCols+`
		   FROM `+chatSchedulesTable+`
		  WHERE id = $1 AND conversation_id = $2
		  FOR SHARE`,
		schedID, row.ConversationID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	row.PatrolFullHistory = sched.FullHistory
	text := ChatPatrolInputText(sched, run)
	if text == row.Message {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE chat_input_queue SET message = $1, updated_at = $2
		  WHERE id = $3 AND state = 'running' AND turn_id = $4`,
		text, time.Now().Unix(), row.ID, row.TurnID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	row.Message = text
	return nil
}

// parseChatScheduleInputKey reads the schedule id and run number out of a
// patrol run's input key (ChatScheduleInputKey).
func parseChatScheduleInputKey(key string) (scheduleID string, run int, ok bool) {
	rest, found := strings.CutPrefix(key, ChatPatrolInputKeyPrefix)
	if !found {
		return "", 0, false
	}
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) < 2 || parts[0] == "" {
		return "", 0, false
	}
	run, err := strconv.Atoi(parts[1])
	if err != nil {
		return "", 0, false
	}
	return parts[0], run, true
}

// editsDefinition reports whether the patch edits the schedule's definition
// (what a fire delivers or how the next slot is computed) rather than only
// its status. Such an edit bumps def_version, superseding any fire claimed
// under the old definition.
func (p ChatSchedulePatch) editsDefinition() bool {
	return p.Title != nil || p.Prompt != nil || p.CronExpr != nil || p.Timezone != nil ||
		p.DurationSeconds != nil || p.MaxRuns != nil || p.FullHistory != nil
}

func isNoOpTerminalSchedulePatch(curStatus string, patch ChatSchedulePatch) bool {
	return patch.Status != nil && strings.TrimSpace(*patch.Status) == curStatus &&
		patch.Title == nil && patch.Prompt == nil && patch.CronExpr == nil &&
		patch.Timezone == nil && patch.DurationSeconds == nil && patch.MaxRuns == nil &&
		patch.FullHistory == nil
}

func applyChatSchedulePatch(cur *ChatSchedule, patch ChatSchedulePatch, now time.Time) error {
	recomputeNext := false
	if patch.Title != nil {
		if t := strings.TrimSpace(*patch.Title); t != "" {
			cur.Title = t
		}
	}
	if patch.Prompt != nil {
		p := strings.TrimSpace(*patch.Prompt)
		if p == "" {
			return fmt.Errorf("%w: prompt cannot be empty", ErrInvalidChatSchedule)
		}
		cur.Prompt = p
	}
	if patch.Timezone != nil {
		normTZ, _, err := normalizeTimezone(*patch.Timezone)
		if err != nil {
			return err
		}
		cur.Timezone = normTZ
		recomputeNext = true
	}
	if patch.CronExpr != nil {
		if spec := strings.TrimSpace(*patch.CronExpr); spec != "" {
			if cur.CronExpr == "" && patch.MaxRuns == nil {
				cur.MaxRuns = 0
			}
			cur.CronExpr = spec
			cur.DurationSeconds = 0
			recomputeNext = true
		}
	}
	if patch.DurationSeconds != nil && *patch.DurationSeconds > 0 {
		if *patch.DurationSeconds < MinChatTimerDurationSeconds || *patch.DurationSeconds > MaxChatTimerDurationSeconds {
			return fmt.Errorf("%w: duration_seconds must be between %d and %d", ErrInvalidChatSchedule, MinChatTimerDurationSeconds, MaxChatTimerDurationSeconds)
		}
		cur.DurationSeconds = *patch.DurationSeconds
		cur.CronExpr = ""
		cur.MaxRuns = 1
		recomputeNext = true
	}
	if patch.MaxRuns != nil && cur.CronExpr != "" && *patch.MaxRuns >= 0 {
		cur.MaxRuns = *patch.MaxRuns
	}
	if patch.FullHistory != nil {
		cur.FullHistory = *patch.FullHistory
	}
	if patch.Status != nil {
		st := strings.TrimSpace(*patch.Status)
		switch st {
		case ChatScheduleStatusActive:
			if cur.Status != ChatScheduleStatusActive {
				recomputeNext = true
			}
			cur.Status = ChatScheduleStatusActive
		case ChatScheduleStatusPaused, ChatScheduleStatusCancelled:
			cur.Status = st
		default:
			return fmt.Errorf("%w: unsupported status %q", ErrInvalidChatSchedule, st)
		}
	}
	if !recomputeNext {
		return nil
	}
	// A new cadence or timezone on a recurring schedule is validated (and
	// stored in its canonical form) whether the schedule is running or
	// paused: a paused patrol given a cron that cannot run would otherwise
	// be refused only when someone tries to resume it. Only a running
	// schedule's next run moves now; a resume computes a paused one's.
	if cur.CronExpr != "" && cur.Status != ChatScheduleStatusCancelled {
		cleanSpec, normTZ, nextAt, err := validateAndComputeNextCron(cur.CronExpr, cur.Timezone, now)
		if err != nil {
			return err
		}
		cur.CronExpr = cleanSpec
		cur.Timezone = normTZ
		if cur.Status == ChatScheduleStatusActive {
			cur.NextRunAt = nextAt
		}
	} else if cur.DurationSeconds > 0 && cur.Status == ChatScheduleStatusActive {
		cur.NextRunAt = now.Unix() + int64(cur.DurationSeconds)
	}
	return nil
}

// CancelChatSchedule marks a schedule cancelled and cancels any still-queued
// patrol input rows it enqueued.
func (s *Store) CancelChatSchedule(ctx context.Context, userEmail, convID, scheduleID string) (*ChatSchedule, error) {
	status := ChatScheduleStatusCancelled
	return s.UpdateChatSchedule(ctx, userEmail, convID, scheduleID, ChatSchedulePatch{Status: &status})
}

// ChatScheduleInputKey is the chat_input_queue idempotency key of a fire's
// turn: chat-patrol:<schedule>:<run>:<s|m>-<fire id> — s for a scheduled
// fire, m for Run now, so the key says which it was (sched migration 077's
// run-history backfill reads it, on a re-upgrade after a rollback too). The fire id survives the
// lease's expiry (the scheduler's recovery pass re-claims the same fire), so
// a fire delivered twice — its claimer died, or a Run now's caller went away,
// before it settled — finds its own row instead of queueing a second turn;
// and a fire that was revoked (a pause or cancel) never lends its key to a
// later fire of the same run number.
func ChatScheduleInputKey(fire models.ChatScheduleFire) string {
	kind := "s"
	if fire.Trigger == models.ChatScheduleTriggerManual {
		kind = "m"
	}
	return fmt.Sprintf("%s%s:%d:%s-%s", ChatPatrolInputKeyPrefix, fire.ScheduleID, fire.RunNumber, kind, fire.FireID)
}

// heldByBudget settles a fire whose person's budget holds new work
// (docs/BUDGETS.md): a scheduled slot is skipped, Run now is refused.
func heldByBudget(fire models.ChatScheduleFire) models.ChatScheduleDelivery {
	d := models.ChatScheduleDelivery{
		Outcome: models.ChatScheduleBusy, Reason: models.ChatScheduleBusyBudget, OpensAt: fire.BudgetOpensAt,
	}
	if fire.Trigger == models.ChatScheduleTriggerManual {
		d.Outcome = models.ChatScheduleRejected
	}
	return d
}

// DeliverChatScheduleFire is the chat side of a chat schedule fire claimed by
// the scheduler: it enqueues the patrol or timer turn into the conversation's
// input queue, in one transaction that locks the conversation (the same lock
// order as insertInputTx and ClaimApprovalResume) and then the schedule row,
// and re-checks under those locks that the fire is still current.
//
// Outcomes:
//   - gone: the conversation was deleted, or the schedule's owner can no
//     longer use it. The scheduler cancels the schedule.
//   - stale: the schedule left the state the fire was claimed in (paused or
//     cancelled since, or re-claimed after this claim's lease expired), or
//     a Run now found its chat archived.
//   - queued: the turn was enqueued, or had already been by an earlier
//     delivery of this same fire (InputID either way).
//   - coalesced (Run now): a patrol turn of the owner's is already queued or
//     running in this chat; InputID names it and the run does not count.
//   - busy (scheduled): a patrol turn of the owner's is in flight, the input
//     queue holds maxPending rows, or the owner's budget is at its limit
//     (fire.BudgetOpensAt). The slot is skipped, so patrols never
//     pile up behind one another.
//   - rejected (Run now): the input queue holds maxPending rows, or the
//     owner's budget is at its limit. The user is told and the fire ends;
//     nothing runs it later.
//
// Errors are only for what a retry may fix (the database).
func (s *Store) DeliverChatScheduleFire(ctx context.Context, fire models.ChatScheduleFire, maxPending int) (models.ChatScheduleDelivery, error) {
	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return models.ChatScheduleDelivery{}, err
	}
	defer func() { _ = tx.Rollback() }()

	gone := models.ChatScheduleDelivery{Outcome: models.ChatScheduleGone}
	if _, err := s.lockAndVerifyOwnedOrMultiplayerTx(ctx, tx, fire.UserEmail, fire.ConversationID); err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return gone, nil
		}
		return models.ChatScheduleDelivery{}, err
	}
	archived, err := conversationArchivedTx(ctx, tx, fire.ConversationID)
	if err != nil {
		return models.ChatScheduleDelivery{}, err
	}

	var (
		status     string
		lease      sql.NullString
		defVersion int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT status, lease_owner, def_version FROM `+chatSchedulesTable+` WHERE id = $1 FOR UPDATE`,
		fire.ScheduleID,
	).Scan(&status, &lease, &defVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return gone, nil
	}
	if err != nil {
		return models.ChatScheduleDelivery{}, err
	}
	stale := models.ChatScheduleDelivery{Outcome: models.ChatScheduleStale}
	if !lease.Valid || lease.String != fire.LeaseToken {
		return stale, nil
	}
	manual := fire.Trigger == models.ChatScheduleTriggerManual
	if status != ChatScheduleStatusActive && (!manual || status != ChatScheduleStatusPaused) {
		return stale, nil
	}
	// No Run now in an archived chat. The Run now handler refuses one, but
	// it reads the chat before the claim, so an archive can commit in
	// between; the archive revokes only the fires it finds. Under the
	// conversation lock taken above, this is the check the archive cannot
	// slip past.
	if manual && archived {
		return stale, nil
	}
	if defVersion != fire.DefVersion {
		// The definition was edited after the claim (a new prompt, cadence or
		// kind): this fire's snapshot is out of date. Queue nothing and end
		// the fire; the scheduler records nothing and its next pass fires the
		// definition as it is now.
		if _, err := tx.ExecContext(ctx,
			`UPDATE `+chatSchedulesTable+`
			    SET lease_owner = NULL, lease_expires_at = NULL, fire_id = NULL, fire_trigger = NULL,
			        fire_run_number = NULL, fire_failures = 0, fire_def_version = NULL
			  WHERE id = $1`, fire.ScheduleID); err != nil {
			return models.ChatScheduleDelivery{}, err
		}
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleSuperseded}, tx.Commit()
	}

	// Patrol provenance is the server-owned mode, never the caller-supplied
	// client_input_id alone: a user input that borrows a chat-patrol: key is
	// not this fire's turn.
	key := ChatScheduleInputKey(fire)
	if row, err := scanInputRow(tx.QueryRowContext(ctx,
		inputQueueSelect+` WHERE conversation_id = $1 AND client_input_id = $2 AND mode = 'patrol'`,
		fire.ConversationID, key)); err == nil {
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleQueued, InputID: row.ID}, tx.Commit()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return models.ChatScheduleDelivery{}, err
	}

	// An earlier patrol turn of this owner's still queued or running.
	inFlight, err := scanInputRow(tx.QueryRowContext(ctx,
		inputQueueSelect+`
		  WHERE conversation_id = $1
		    AND user_email = $2
		    AND state IN ('queued', 'running')
		    AND mode = 'patrol'
		  ORDER BY position ASC LIMIT 1`,
		fire.ConversationID, fire.UserEmail,
	))
	hasInFlight := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return models.ChatScheduleDelivery{}, err
	}
	if manual && hasInFlight {
		// Coalesce repeated Run-now clicks while a patrol turn is queued or
		// running, so they neither stack turns nor spend max_runs.
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleCoalesced, InputID: inFlight.ID}, tx.Commit()
	}

	if fire.BudgetOpensAt > 0 {
		// Before the checks below, so the slot says the reason that decides
		// it: a patrol turn the same budget holds in the queue would
		// otherwise be given as the reason.
		return heldByBudget(fire), tx.Commit()
	}

	busy := func(reason string) models.ChatScheduleDelivery {
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleBusy, Reason: reason}
	}
	if hasInFlight {
		return busy(models.ChatScheduleBusyPatrolInFlight), tx.Commit()
	}
	// An approval card waiting on the owner does NOT turn the fire away
	// (ADR-0120). It did until 2026-11-24 (busy, reason approval_pending), and
	// one unanswered card then cost a daily patrol its whole run. The card is
	// not touched here: it stays pending with its own expiry and resolves as
	// it would have, and the turn this queues is told it is waiting (the chat
	// server's appendWaitingApprovalsBlock).
	if maxPending > 0 {
		var pending int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM chat_input_queue WHERE conversation_id = $1 AND state = 'queued'`,
			fire.ConversationID,
		).Scan(&pending); err != nil {
			return models.ChatScheduleDelivery{}, err
		}
		if pending >= maxPending {
			if manual {
				// Refused for good, not an error to retry: a retry would run
				// the turn later, unasked, once the queue drained.
				return models.ChatScheduleDelivery{Outcome: models.ChatScheduleRejected, Reason: models.ChatScheduleBusyQueueFull}, tx.Commit()
			}
			return busy(models.ChatScheduleBusyQueueFull), tx.Commit()
		}
	}

	if !manual {
		if err := supersedePendingModelSuggestionsTx(ctx, tx, fire.ConversationID, nowUnix); err != nil {
			return models.ChatScheduleDelivery{}, err
		}
	}
	// Record, with the delivered turn, the slot this fire moves a patrol to.
	// The settle computes it again; this copy is for 077's down migration,
	// which must count a delivered-but-unsettled fire the way the old engine
	// would (it cannot evaluate cron in SQL).
	if strings.TrimSpace(fire.CronExpr) != "" {
		if next, nerr := models.NextChatScheduleRun(fire.CronExpr, fire.Timezone, time.Now()); nerr == nil {
			if _, err := tx.ExecContext(ctx,
				`UPDATE `+chatSchedulesTable+` SET fire_next_run_at = $2 WHERE id = $1`,
				fire.ScheduleID, next.Unix()); err != nil {
				return models.ChatScheduleDelivery{}, err
			}
		}
	}
	row, _, err := s.insertInputTx(ctx, tx, InputQueueRow{
		ID:             uuid.NewString(),
		ConversationID: fire.ConversationID,
		UserEmail:      fire.UserEmail,
		ClientInputID:  key,
		Message: ChatPatrolInputText(ChatSchedule{
			ID:              fire.ScheduleID,
			Title:           fire.Title,
			Prompt:          fire.Prompt,
			CronExpr:        fire.CronExpr,
			DurationSeconds: fire.DurationSeconds,
		}, fire.RunNumber),
		Attachments: "[]",
		Mode:        InputModePatrol,
		State:       InputStateQueued,
	})
	if err != nil {
		return models.ChatScheduleDelivery{}, err
	}
	if err := tx.Commit(); err != nil {
		return models.ChatScheduleDelivery{}, err
	}
	return models.ChatScheduleDelivery{Outcome: models.ChatScheduleQueued, InputID: row.ID}, nil
}

// ChatPatrolInputText formats the synthetic input message for a scheduled
// patrol or timer turn. The turn is persisted with InputKindChatPatrol so the
// web UI renders it as a PatrolNotice card rather than a user speech bubble.
//
// The footer names the schedule once, by its kind ("this conversation's patrol
// (schedule id=…)"): it used to lower-case the header's label and add
// "schedule", which read "scheduled patrol schedule" (QA #2102). Its opening
// words stay as they are: ExtractChatPatrolPrompt finds the footer by them.
//
// It also says what the run may not be shown (docs/PATROL-COST-CONTROLS.md):
// told it had "full access to prior messages", a run started from a
// carry-forward record would read a missing message as one never sent.
func ChatPatrolInputText(sched ChatSchedule, runNumber int) string {
	kindLabel, kind := "Scheduled patrol", "patrol"
	if sched.DurationSeconds > 0 && sched.CronExpr == "" {
		kindLabel, kind = "Scheduled timer", "timer"
	}
	title := strings.TrimSpace(sched.Title)
	header := fmt.Sprintf("[%s #%d]", kindLabel, runNumber)
	if title != "" {
		header = fmt.Sprintf("[%s: %s (run #%d)]", kindLabel, title, runNumber)
	}
	history := "You are continuing in the same chat conversation, with its workspace files and enabled connectors. " +
		"If the chat was idle for more than an hour, its earlier messages may be replaced above by a carry-forward record the last run left, or its older tool results shortened; " +
		"people in the chat still see the whole conversation. When something you need is not shown, read it again from its source or a workspace file, or say that you cannot see it. " +
		"To have every run sent the whole conversation instead, a person can ask for it here (chat_patrol update with full_history=true)."
	if sched.FullHistory {
		history = "You are continuing in the same chat conversation with full access to prior messages, workspace files, enabled connectors, and conversation context."
	}
	return fmt.Sprintf(
		"%s\n%s\n\n(Triggered automatically by this conversation's %s (schedule id=%s). %s Carry out the %s instructions thoroughly, take any needed actions or updates, and write a clear summary of what you checked and changed.)",
		header,
		strings.TrimSpace(sched.Prompt),
		kind,
		sched.ID,
		history,
		kind,
	)
}

// ListQueuedPatrolConversations returns conversations that currently have a
// queued patrol or admin-message input row in chat_input_queue (for example,
// a row returned to 'queued' by RecoverInputQueue on daemon restart) so the
// periodic schedule sweep can kick their queue drain. Neither kind has a
// client waiting to submit again, which is what would otherwise kick it. A row
// a budget holds is not one of them: BudgetHeldInputs lists those.
func (s *Store) ListQueuedPatrolConversations(ctx context.Context) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT conversation_id
		   FROM chat_input_queue
		  WHERE state = 'queued'
		    AND mode IN ('patrol', 'admin')
		    AND COALESCE(budget_held_until, 0) = 0
		  ORDER BY conversation_id ASC
		  LIMIT 25`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var convID string
		if err := rows.Scan(&convID); err != nil {
			return nil, err
		}
		out = append(out, convID)
	}
	return out, rows.Err()
}

// ExtractChatPatrolPrompt strips the Fleet-generated "[Scheduled ...]" header
// line and "(Triggered automatically by ...)" footer from a ChatPatrolInputText
// entry so promoted tasks and saved workflows preserve the user's patrol
// instructions without synthetic wrapper text.
func ExtractChatPatrolPrompt(text string) string {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "[Scheduled ") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = strings.TrimSpace(s[nl+1:])
		}
	}
	if idx := strings.LastIndex(s, "\n\n(Triggered automatically by this conversation's "); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}
