package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/cron"
)

// Chat schedules (#2049 M5, ADR-0104) are in-chat patrols (recurring cron) and
// timers (one-shot) that the scheduler fires into a conversation. The rows
// live in the sched schema (chat_schedules); the chat server edits their
// definitions and delivers each fire as a turn, and the scheduler's one tick
// loop claims, leases, settles and records every fire.

// Chat schedule status values (the chat_schedules CHECK constraint).
const (
	ChatScheduleStatusActive    = "active"
	ChatScheduleStatusPaused    = "paused"
	ChatScheduleStatusCompleted = "completed"
	ChatScheduleStatusCancelled = "cancelled"
)

// Errors from a Run now claim (the scheduler's ClaimChatScheduleNow).
var (
	// ErrChatScheduleNotFound: no schedule with that id.
	ErrChatScheduleNotFound = errors.New("chat schedule not found")
	// ErrChatScheduleNotRunnable: the schedule is completed or cancelled.
	ErrChatScheduleNotRunnable = errors.New("chat schedule is not active or paused")
	// ErrChatScheduleFiring: another fire holds the schedule's lease.
	ErrChatScheduleFiring = errors.New("chat schedule is firing; try again in a moment")
	// ErrChatScheduleQueueFull: Run now found the conversation's input queue
	// full. The run is refused, not deferred: nothing runs it later.
	ErrChatScheduleQueueFull = errors.New("the conversation's input queue is full; try again once it drains")
	// ErrChatScheduleBudget: Run now found the person's budget at its limit
	// (docs/BUDGETS.md). Refused like a full queue; the delivery's OpensAt
	// says when the budget opens.
	ErrChatScheduleBudget = errors.New("the budget has reached its limit, so this did not run")
)

// ChatScheduleTrigger says what fired a run.
type ChatScheduleTrigger string

const (
	// ChatScheduleTriggerSchedule is a fire of a due schedule by the tick.
	ChatScheduleTriggerSchedule ChatScheduleTrigger = "schedule"
	// ChatScheduleTriggerManual is a "Run now" from the chat UI.
	ChatScheduleTriggerManual ChatScheduleTrigger = "manual"
)

// ChatScheduleOutcome is what the chat server did with a fire.
type ChatScheduleOutcome string

const (
	// ChatScheduleQueued: a turn was enqueued (Delivery.InputID). The run counts.
	ChatScheduleQueued ChatScheduleOutcome = "queued"
	// ChatScheduleCoalesced: a manual fire found a patrol turn already queued
	// or running for the schedule's owner (Delivery.InputID names it). The run
	// does not count and is not recorded; Run now answers it as
	// ErrChatScheduleFiring.
	ChatScheduleCoalesced ChatScheduleOutcome = "coalesced"
	// ChatScheduleBusy: a scheduled fire found a patrol in flight, a full
	// input queue or its person's budget at its limit. The slot is skipped; Delivery.Reason (and the run
	// history's reason) says which.
	ChatScheduleBusy ChatScheduleOutcome = "busy"
	// ChatScheduleGone: the conversation was deleted or the owner can no
	// longer use it. The schedule is cancelled.
	ChatScheduleGone ChatScheduleOutcome = "gone"
	// ChatScheduleStale: the fire no longer matches the row (it was paused,
	// cancelled or re-claimed after this claim). Nothing is recorded.
	ChatScheduleStale ChatScheduleOutcome = "stale"
	// ChatScheduleDeferred: the chat server is not taking turns right now
	// (shutting down, update drain). The lease is released untouched and the
	// fire is retried on a later tick. Nothing is recorded.
	ChatScheduleDeferred ChatScheduleOutcome = "deferred"
	// ChatScheduleRejected: the chat server refused a manual fire for a
	// reason a retry would not change on its own (Delivery.Reason: a full
	// queue or a budget at its limit). The fire ends — not counted, not recorded, never retried
	// — and Run now answers it as an error. (A scheduled fire meeting a full
	// queue is busy instead: its slot is skipped, as the chat sweeper did.)
	ChatScheduleRejected ChatScheduleOutcome = "rejected"
	// ChatScheduleSuperseded: the schedule's definition (prompt, cadence,
	// kind) was edited after the fire was claimed and before it was
	// delivered. Nothing is delivered, counted or recorded; the next pass
	// fires the definition as it is now. (An edit after delivery does not
	// supersede: the run happened, and its settle counts it.)
	ChatScheduleSuperseded ChatScheduleOutcome = "superseded"
)

// Why a scheduled fire was busy (ChatScheduleDelivery.Reason, recorded as
// sched.chat_schedule_runs.reason and shown in a patrol's Recent runs).
const (
	// ChatScheduleBusyPatrolInFlight: an earlier patrol turn of the owner's
	// is still queued or running in the conversation.
	ChatScheduleBusyPatrolInFlight = "patrol_in_flight"
	// ChatScheduleBusyApprovalPending: an approval card was waiting on the
	// owner. No delivery returns it any more (ADR-0120: a waiting card does
	// not hold a scheduled run); it stays because run-history rows recorded
	// before that carry it (and 0203's CHECK allows it), and Recent runs
	// still reads them.
	ChatScheduleBusyApprovalPending = "approval_pending"
	// ChatScheduleBusyQueueFull: the conversation's input queue is full. (A
	// manual fire meeting a full queue is rejected with the same reason.)
	ChatScheduleBusyQueueFull = "queue_full"
	// ChatScheduleBusyBudget: the budget of the schedule's person has reached
	// its limit and stops everything (docs/BUDGETS.md). A skipped slot like
	// the others: no run happened, so nothing counts it as a failure. (Run now
	// is rejected with the same reason.)
	ChatScheduleBusyBudget = "budget"
)

// PatrolResult is how a queued run's turn ended (sched.chat_schedule_run_results).
// It is separate from the fire's outcome, which says only whether the run was
// delivered: a run that fails was "queued" all the same.
type PatrolResult string

const (
	// PatrolRunning: the turn is running.
	PatrolRunning PatrolResult = "running"
	// PatrolWaiting: the turn could not start and its input is back in the
	// queue. The run history shows it as one that has not started yet.
	PatrolWaiting PatrolResult = "waiting"
	// PatrolSucceeded: the turn finished. A turn that ends with an approval
	// card waiting has finished too.
	PatrolSucceeded PatrolResult = "succeeded"
	// PatrolProblem: the turn finished, but a connector switched on for the
	// chat was left out because it needs signing in again.
	PatrolProblem PatrolResult = "problem"
	// PatrolFailed: the turn ended in an error, reached its time or cost
	// limit, or could not start.
	PatrolFailed PatrolResult = "failed"
	// PatrolStopped: a person stopped the turn.
	PatrolStopped PatrolResult = "stopped"
	// PatrolInterrupted: the server stopped or restarted under the turn.
	PatrolInterrupted PatrolResult = "interrupted"
)

// Why a run failed or finished with a problem. The set is closed: every
// surface shows a sentence of its own for each, in the reader's language, and
// the provider's own text is never kept here.
const (
	PatrolCauseConnectorSignIn   = "connector_sign_in"
	PatrolCauseModelUnavailable  = "model_unavailable"
	PatrolCauseCredits           = "credits_exhausted"
	PatrolCauseContextTooLarge   = "context_too_large"
	PatrolCauseModelError        = "model_error"
	PatrolCauseModelNotAvailable = "model_not_available"
	PatrolCauseTimeLimit         = "time_limit"
	PatrolCauseCostLimit         = "cost_limit"
	PatrolCauseBlocked           = "blocked"
	PatrolCauseCouldNotStart     = "could_not_start"
	PatrolCauseInternal          = "internal"
)

// PatrolCauses lists every cause, for the tests that hold each surface's
// sentences to the set.
var PatrolCauses = []string{
	PatrolCauseConnectorSignIn, PatrolCauseModelUnavailable, PatrolCauseCredits,
	PatrolCauseContextTooLarge, PatrolCauseModelError, PatrolCauseModelNotAvailable,
	PatrolCauseTimeLimit, PatrolCauseCostLimit, PatrolCauseBlocked,
	PatrolCauseCouldNotStart, PatrolCauseInternal,
}

// PatrolAlertKind is what a run told the schedule's person.
type PatrolAlertKind string

const (
	PatrolAlertProblem PatrolAlertKind = "problem"
	PatrolAlertFailure PatrolAlertKind = "failure"
	PatrolAlertPaused  PatrolAlertKind = "paused"
)

// PatrolPauseFailures is chat_schedules.pause_reason for a patrol fleet
// paused after repeated failures; a person's own pause leaves it empty.
const PatrolPauseFailures = "failures"

// ChatScheduleFire is one claimed fire of a chat schedule: the definition as
// it stood at the claim, the run number it would be, and the lease token that
// guards the settle.
type ChatScheduleFire struct {
	ScheduleID      string
	ConversationID  string
	UserEmail       string
	Title           string
	Prompt          string
	CronExpr        string
	Timezone        string
	DurationSeconds int
	// RunNumber is run_count + 1 at the fire's first claim: the number a
	// queued turn takes.
	RunNumber int
	// DueAt is next_run_at at the claim (Unix seconds).
	DueAt   int64
	Trigger ChatScheduleTrigger
	// LeaseToken is the lease_owner the claim wrote. Delivery and settle act
	// only while the row still carries it.
	LeaseToken string
	// FireID identifies the fire across lease expiries: a fire re-claimed by
	// the recovery pass keeps it (a new LeaseToken, the same FireID), so its
	// delivery's idempotency key is the same.
	FireID string
	// DefVersion is the schedule's def_version at the claim; a fire whose
	// definition has since been edited is superseded.
	DefVersion int64
	// ClaimedAt is the claim time.
	ClaimedAt time.Time
	// BudgetOpensAt is set by the chat server before the delivery when the
	// person's budget holds new work: when its window ends (Unix seconds); 0
	// otherwise. The delivery then queues nothing, unless this fire's turn is
	// queued already.
	BudgetOpensAt int64
}

// ChatScheduleDelivery is the chat server's answer to a fire.
type ChatScheduleDelivery struct {
	Outcome ChatScheduleOutcome
	// Reason says why a fire was rejected or busy (one of the
	// ChatScheduleBusy* reasons).
	Reason string
	// OpensAt goes with ChatScheduleBusyBudget: when the budget's window ends
	// (Unix seconds).
	OpensAt int64
	// InputID is the chat_input_queue row of a queued or coalesced fire.
	InputID string
}

// ChatScheduleRun is one row of a schedule's run history.
type ChatScheduleRun struct {
	ScheduleID string
	// RunNumber is the counted run's number for a queued run, 0 (NULL) for
	// any other outcome.
	RunNumber int
	Trigger   ChatScheduleTrigger
	Outcome   ChatScheduleOutcome
	// Reason is a busy run's ChatScheduleBusy* reason; "" for any other
	// outcome, and for a busy run recorded before reasons were (0203).
	Reason  string
	InputID string
	DueAt   *int64
	FiredAt time.Time
}

// ChatScheduleLocation resolves a schedule's timezone ("" is UTC).
func ChatScheduleLocation(tz string) (string, *time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return "UTC", time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "", nil, err
	}
	return tz, loc, nil
}

// NextChatScheduleRun is the first firing of a chat patrol's cron expression
// strictly after now, in the schedule's timezone. Both the chat server (on an
// edit) and the scheduler (on a settle) compute next_run_at with it.
func NextChatScheduleRun(cronExpr, tz string, now time.Time) (time.Time, error) {
	_, loc, err := ChatScheduleLocation(tz)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	sched, err := cron.ParseStandard(strings.TrimSpace(cronExpr))
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid cron expression %q: %w", cronExpr, err)
	}
	next := sched.Next(now.In(loc))
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron expression %q never fires", cronExpr)
	}
	return next, nil
}
