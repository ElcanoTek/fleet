package store

// What a patrol run's end writes (docs/PATROL-ALERTS.md): its result, the
// streak, the one alert per streak and the pause. One test per rule.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

const patrolOwner = "trader@elcanotek.com"

type patrolFixture struct {
	t    *testing.T
	s    *Store
	dsn  string
	ctx  context.Context
	conv string
	id   string
	runs int
	at   time.Time
}

func newPatrolFixture(t *testing.T, in ChatScheduleInput) *patrolFixture {
	t.Helper()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, patrolOwner)
	ctx := context.Background()
	conv, err := s.CreateConversation(ctx, patrolOwner, "Deals", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	in.ConversationID, in.UserEmail = conv.ID, patrolOwner
	if in.Prompt == "" {
		in.Prompt = "check the deals"
	}
	sc, err := s.CreateChatSchedule(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	return &patrolFixture{t: t, s: s, dsn: dsn, ctx: ctx, conv: conv.ID, id: sc.ID, at: time.Unix(1_800_000_000, 0)}
}

func newRecurringPatrol(t *testing.T) *patrolFixture {
	return newPatrolFixture(t, ChatScheduleInput{Title: "Deal sweep", CronExpr: "*/5 * * * *"})
}

// begin queues, claims and starts one run, as the chat server does. stored:
// its user entry was committed (the turn got under way).
func (f *patrolFixture) begin(trigger models.ChatScheduleTrigger, stored bool) (PatrolRunRef, string) {
	f.t.Helper()
	f.runs++
	fire := models.ChatScheduleFire{ScheduleID: f.id, RunNumber: f.runs, Trigger: trigger, FireID: uuid.NewString()}
	ref := PatrolRunRef{InputID: uuid.NewString(), InputKey: ChatScheduleInputKey(fire)}
	if _, _, err := f.s.EnqueueInput(f.ctx, InputQueueRow{
		ID: ref.InputID, ConversationID: f.conv, UserEmail: patrolOwner, ClientInputID: ref.InputKey,
		Message: "run", Attachments: "[]", Mode: InputModePatrol,
	}); err != nil {
		f.t.Fatal(err)
	}
	return ref, f.start(stored)
}

// start launches the queued run at the head of the chat's queue.
func (f *patrolFixture) start(stored bool) string {
	f.t.Helper()
	turnID := uuid.NewString()
	row, err := f.s.ClaimNextQueuedInput(f.ctx, f.conv, ClaimTurnPrefix+turnID)
	if err != nil || row == nil {
		f.t.Fatalf("claim = %+v, %v", row, err)
	}
	if ok, err := f.s.BindInputTurn(f.ctx, row.ID, turnID); err != nil || !ok {
		f.t.Fatalf("bind = %v, %v", ok, err)
	}
	if err := f.s.CreateTurn(f.ctx, turnID, f.conv, f.at.Unix()); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.StartPatrolRun(f.ctx, PatrolRunRef{InputID: row.ID, InputKey: row.ClientInputID}, turnID, f.at); err != nil {
		f.t.Fatal(err)
	}
	if stored {
		if _, err := f.s.CommitUserMessage(f.ctx, f.conv, turnID, userEntry(f.t, "run")); err != nil {
			f.t.Fatal(err)
		}
	}
	return turnID
}

func (f *patrolFixture) finish(ref PatrolRunRef, turnID string, end PatrolTurnEnd) *PatrolAlert {
	f.t.Helper()
	status := TurnStatusError
	if end.Result == models.PatrolSucceeded || end.Result == models.PatrolProblem {
		status = TurnStatusCompleted
	}
	alert, err := f.s.FinishPatrolTurn(f.ctx, ref, turnID, status, f.at.Unix(), false, end)
	if err != nil {
		f.t.Fatalf("FinishPatrolTurn: %v", err)
	}
	if _, _, err := f.s.SettleTurnInputs(f.ctx, turnID, ref.InputID); err != nil {
		f.t.Fatal(err)
	}
	return alert
}

// run is one whole scheduled run, ending as `end`, `after` later.
func (f *patrolFixture) run(end PatrolTurnEnd, after time.Duration) *PatrolAlert {
	f.t.Helper()
	return f.runBy(models.ChatScheduleTriggerSchedule, end, after)
}

func (f *patrolFixture) runBy(trigger models.ChatScheduleTrigger, end PatrolTurnEnd, after time.Duration) *PatrolAlert {
	f.t.Helper()
	f.at = f.at.Add(after)
	ref, turnID := f.begin(trigger, true)
	return f.finish(ref, turnID, end)
}

func (f *patrolFixture) schedule() ChatSchedule {
	f.t.Helper()
	list, err := f.s.ListChatSchedules(f.ctx, patrolOwner, f.conv, true)
	if err != nil || len(list) != 1 {
		f.t.Fatalf("schedules = %+v, %v", list, err)
	}
	return list[0]
}

func (f *patrolFixture) result(inputID string) string {
	f.t.Helper()
	var result string
	if err := f.s.db.QueryRowContext(f.ctx,
		`SELECT result FROM `+patrolResultsTable+` WHERE input_id = $1`, inputID,
	).Scan(&result); err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *patrolFixture) setStatus(status string) {
	f.t.Helper()
	if _, err := f.s.UpdateChatSchedule(f.ctx, patrolOwner, f.conv, f.id, ChatSchedulePatch{Status: &status}); err != nil {
		f.t.Fatal(err)
	}
}

func alertKind(a *PatrolAlert) models.PatrolAlertKind {
	if a == nil {
		return ""
	}
	return a.Kind
}

var (
	runGood      = PatrolTurnEnd{Result: models.PatrolSucceeded}
	runBroken    = PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseModelError}
	runTemporary = PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseModelUnavailable, Temporary: true}
	runSignIn    = PatrolTurnEnd{Result: models.PatrolProblem, Cause: models.PatrolCauseConnectorSignIn, Detail: "Google Ads"}
	runStopped   = PatrolTurnEnd{Result: models.PatrolStopped}
	runCutOff    = PatrolTurnEnd{Result: models.PatrolInterrupted}
)

// Rule 1: a run's result is written with its turn's terminal state, and shows
// in the run history and on the schedule.
func TestPatrolResult_WrittenWithTheTurn(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	// Through the scheduler, so the run has its history row.
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE `+chatSchedulesTable+` SET next_run_at = $1`, f.at.Unix()-1); err != nil {
		t.Fatal(err)
	}
	fired := fireDueChatSchedules(t, f.s, f.dsn, f.at)
	if len(fired) != 1 {
		t.Fatalf("fired = %+v", fired)
	}
	ref := PatrolRunRef{InputID: fired[0].delivery.InputID, InputKey: ChatScheduleInputKey(fired[0].fire)}

	history := func() PatrolRun {
		t.Helper()
		runs, err := f.s.ListPatrolRuns(f.ctx, f.id, 10)
		if err != nil || len(runs) != 1 {
			t.Fatalf("runs = %+v, %v", runs, err)
		}
		return runs[0]
	}
	if r := history(); r.Outcome != "queued" || r.Result != "" {
		t.Fatalf("a run not yet started = %+v, want no result", r)
	}
	turnID := f.start(true)
	if r := history(); r.Result != "running" {
		t.Fatalf("a running run = %+v", r)
	}
	f.finish(ref, turnID, runBroken)
	if r := history(); r.Result != "failed" || r.Cause != models.PatrolCauseModelError {
		t.Fatalf("a failed run = %+v", r)
	}
	var turnStatus string
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT status FROM turns WHERE turn_id = $1`, turnID).Scan(&turnStatus); err != nil || turnStatus != "error" {
		t.Fatalf("turn status = %q, %v", turnStatus, err)
	}
	if sc := f.schedule(); sc.LastResult != "failed" || sc.LastCause != models.PatrolCauseModelError || sc.LastResultAt != f.at.Unix() || sc.FailedRuns != 1 {
		t.Fatalf("schedule = %+v", sc)
	}
	// Ending it twice changes nothing.
	if alert, err := f.s.FinishPatrolTurn(f.ctx, ref, turnID, TurnStatusError, f.at.Unix(), false, runBroken); err != nil || alert != nil {
		t.Fatalf("second end = %+v, %v", alert, err)
	}
	if sc := f.schedule(); sc.FailedRuns != 1 {
		t.Fatalf("the second end counted again: %+v", sc)
	}
}

// Rule 1: a run a restart cut off does not stay running, is not a failure, and
// runs again when its input goes back to the queue.
func TestPatrolResult_RestartIsNotAFailure(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	f.run(runBroken, 0)
	f.run(runBroken, time.Hour)
	ref, _ := f.begin(models.ChatScheduleTriggerSchedule, false)

	if n, err := f.s.InterruptRunningPatrolRuns(f.ctx); err != nil || n != 1 {
		t.Fatalf("interrupted = %d, %v", n, err)
	}
	if res := f.result(ref.InputID); res != "interrupted" {
		t.Fatalf("result after a restart = %q", res)
	}
	if sc := f.schedule(); sc.Status != "active" || sc.FailedRuns != 2 {
		t.Fatalf("a restart changed the streak: %+v", sc)
	}
	if _, _, _, err := f.s.RecoverInputQueue(f.ctx); err != nil {
		t.Fatal(err)
	}
	turnID := f.start(true)
	if res := f.result(ref.InputID); res != "running" {
		t.Fatalf("result of the run started again = %q", res)
	}
	f.finish(ref, turnID, runGood)
	if res := f.result(ref.InputID); res != "succeeded" {
		t.Fatalf("its result = %q", res)
	}
}

// Rule 2: a person's Stop and a shutdown say nothing about the patrol.
func TestPatrolResult_StopAndShutdownAreNeutral(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	f.run(runBroken, 0)
	f.run(runBroken, time.Hour)
	for _, end := range []PatrolTurnEnd{runStopped, runCutOff} {
		if a := f.run(end, time.Hour); a != nil {
			t.Errorf("%s alerted: %+v", end.Result, a)
		}
		if sc := f.schedule(); sc.Status != "active" || sc.FailedRuns != 2 || sc.LastResult != "failed" {
			t.Errorf("after %s the schedule = %+v", end.Result, sc)
		}
	}
	if a := f.run(runBroken, time.Hour); alertKind(a) != models.PatrolAlertPaused {
		t.Errorf("the third failure = %+v, want the pause", a)
	}
}

var (
	runNoStart = PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseCouldNotStart, Temporary: true, RetryStart: true}
	runNoSlot  = PatrolTurnEnd{Result: models.PatrolWaiting}
)

// failStarts fails the run's start again and again, as the retry does, for d,
// and returns the alert of the last try.
func (f *patrolFixture) failStarts(ref PatrolRunRef, turnID string, d time.Duration) *PatrolAlert {
	f.t.Helper()
	a := f.finish(ref, turnID, runNoStart)
	for spent := time.Duration(0); spent < d && a == nil; spent += 9 * time.Second {
		f.at = f.at.Add(9 * time.Second)
		a = f.finish(ref, f.start(false), runNoStart)
	}
	return a
}

func (f *patrolFixture) inputState(ref PatrolRunRef) string {
	f.t.Helper()
	return inputByID(f.t, f.s, f.conv, ref.InputID).State
}

// Rule 2: a turn that cannot start is tried again for a while, then is a
// failed run whose input does not go round for ever.
func TestPatrolResult_CouldNotStart(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, false)
	if a := f.failStarts(ref, turnID, PatrolStartRetryWindow-time.Minute); a != nil || f.inputState(ref) != InputStateQueued {
		t.Fatalf("inside the window: alert %+v, input %s, want it queued again", a, f.inputState(ref))
	}
	if a := f.failStarts(ref, f.start(false), 2*time.Minute); alertKind(a) != models.PatrolAlertFailure || f.inputState(ref) != InputStateCancelled {
		t.Fatalf("after the window: alert %+v, input %s, want a failure and it cancelled", a, f.inputState(ref))
	}
	// A refusal that will not change is not tried again.
	ref, turnID = f.begin(models.ChatScheduleTriggerSchedule, false)
	f.finish(ref, turnID, PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseModelNotAvailable})
	if state := f.inputState(ref); state != InputStateCancelled {
		t.Fatalf("input after a refusal = %s, want it cancelled", state)
	}
}

// Rule 2: a run that waits for a free agent slot waits as long as that takes.
// It never fails, alerts or counts, and shows as not started.
func TestPatrolResult_WaitingForASlotNeverFails(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, false)
	for range 400 {
		if a := f.finish(ref, turnID, runNoSlot); a != nil {
			t.Fatalf("waiting alerted: %+v", a)
		}
		f.at = f.at.Add(5 * time.Second)
		turnID = f.start(false)
	}
	f.finish(ref, turnID, runNoSlot)
	if sc := f.schedule(); f.inputState(ref) != InputStateQueued || sc.LastResult != "" || sc.FailedRuns != 0 || sc.AlertUnseen {
		t.Fatalf("after waiting half an hour: input %s, schedule %+v", f.inputState(ref), sc)
	}
	// Nor does the wait count towards a real failure to start afterwards.
	if a := f.finish(ref, f.start(false), runNoStart); a != nil || f.inputState(ref) != InputStateQueued {
		t.Fatalf("the first failed start: alert %+v, input %s", a, f.inputState(ref))
	}
	f.at = f.at.Add(3 * time.Second)
	if a := f.finish(ref, f.start(true), runGood); a != nil || f.result(ref.InputID) != "succeeded" {
		t.Fatalf("the run in the end = %s, alert %+v", f.result(ref.InputID), a)
	}
}

// Rule 2: only repeated failed starts count, not the time between two of them
// that a long turn in the chat took.
func TestPatrolResult_TimeBehindAnotherTurnIsNotAFailedStart(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, false)
	f.finish(ref, turnID, runNoStart)
	for range 3 {
		f.at = f.at.Add(PatrolStartRetryWindow + time.Minute)
		if a := f.finish(ref, f.start(false), runNoStart); a != nil || f.inputState(ref) != InputStateQueued {
			t.Fatalf("a try after a long turn: alert %+v, input %s", a, f.inputState(ref))
		}
	}
}

// Rule 1: a restart starts the count of failed starts afresh.
func TestPatrolResult_RestartForgetsFailedStarts(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, false)
	f.failStarts(ref, turnID, PatrolStartRetryWindow-time.Minute)
	f.at = f.at.Add(3 * time.Second)
	f.start(false)
	if n, err := f.s.InterruptRunningPatrolRuns(f.ctx); err != nil || n != 1 {
		t.Fatalf("interrupted = %d, %v", n, err)
	}
	if _, _, _, err := f.s.RecoverInputQueue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if a := f.failStarts(ref, f.start(false), 2*time.Minute); a != nil || f.inputState(ref) != InputStateQueued {
		t.Fatalf("two minutes after the restart: alert %+v, input %s", a, f.inputState(ref))
	}
}

// An end written late (it failed and was tried again) does not touch the run
// once it went round again under another turn.
func TestPatrolResult_LateEndOfAnEarlierTurn(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, first := f.begin(models.ChatScheduleTriggerSchedule, false)
	if _, _, err := f.s.SettleTurnInputs(f.ctx, first, ref.InputID); err != nil {
		t.Fatal(err)
	}
	second := f.start(false)
	refused := PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseModelNotAvailable}
	if a, err := f.s.FinishPatrolTurn(f.ctx, ref, first, TurnStatusError, f.at.Unix(), false, refused); a != nil || err != nil {
		t.Fatalf("the late end = %+v, %v", a, err)
	}
	if res, state := f.result(ref.InputID), f.inputState(ref); res != "running" || state != InputStateRunning {
		t.Fatalf("the running turn's run = %s, input %s", res, state)
	}
	f.finish(ref, second, runCutOff)
}

// Rule 3: a problem alerts and never pauses, however often it happens.
func TestPatrolProblem_AlertsAndNeverPauses(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	for i := range 5 {
		a := f.run(runSignIn, 24*time.Hour)
		if want := i == 0; (a != nil) != want {
			t.Fatalf("run %d alert = %+v, want an alert: %v", i+1, a, want)
		}
		if i == 0 && (a.Kind != models.PatrolAlertProblem || a.Detail != "Google Ads" || a.UserEmail != patrolOwner || a.Title != "Deal sweep") {
			t.Fatalf("alert = %+v", a)
		}
	}
	if sc := f.schedule(); sc.Status != "active" || sc.FailedRuns != 0 || sc.LastResult != "problem" || sc.LastDetail != "Google Ads" {
		t.Fatalf("schedule = %+v", sc)
	}
}

// Rule 4: one alert per streak, one more for the pause; a good run resets it
// and a problem streak that turns into a failure streak alerts again.
func TestPatrolAlert_OncePerStreak(t *testing.T) {
	t.Parallel()
	const (
		none    = models.PatrolAlertKind("")
		problem = models.PatrolAlertProblem
		failure = models.PatrolAlertFailure
		paused  = models.PatrolAlertPaused
	)
	steps := func(ends []PatrolTurnEnd, want []models.PatrolAlertKind) func(*testing.T) {
		return func(t *testing.T) {
			t.Parallel()
			f := newRecurringPatrol(t)
			for i, end := range ends {
				if got := alertKind(f.run(end, time.Hour)); got != want[i] {
					t.Fatalf("run %d (%s) alerted %q, want %q", i+1, end.Result, got, want[i])
				}
			}
		}
	}
	t.Run("failures", steps(
		[]PatrolTurnEnd{runGood, runBroken, runBroken, runBroken},
		[]models.PatrolAlertKind{none, failure, none, paused}))
	t.Run("a good run resets", steps(
		[]PatrolTurnEnd{runBroken, runBroken, runGood, runBroken, runBroken, runGood, runSignIn},
		[]models.PatrolAlertKind{failure, none, none, failure, none, none, problem}))
	t.Run("a problem that becomes a failure", steps(
		[]PatrolTurnEnd{runSignIn, runSignIn, runBroken, runSignIn, runBroken},
		[]models.PatrolAlertKind{problem, none, failure, none, none}))
}

// Rule 5: three failed scheduled runs in a row pause a recurring patrol, with
// the reason and cause; Resume clears the streak and the reason.
func TestPatrolPause_AfterThreeFailuresAndResume(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	f.run(runBroken, 0)
	f.run(runBroken, 5*time.Minute)
	if sc := f.schedule(); sc.Status != "active" {
		t.Fatalf("paused after two failures: %+v", sc)
	}
	// A run already waiting when the pause comes does not start.
	f.at = f.at.Add(5 * time.Minute)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, true)
	// So does another fire of it in flight: a Run now the scheduler has claimed
	// but not delivered.
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE `+chatSchedulesTable+`
		SET lease_owner = 'x', lease_expires_at = now() + interval '1 minute', fire_id = 'another', fire_trigger = 'manual', fire_run_number = 9`); err != nil {
		t.Fatal(err)
	}
	waiting, _, err := f.s.EnqueueInput(f.ctx, InputQueueRow{
		ID: uuid.NewString(), ConversationID: f.conv, UserEmail: patrolOwner, Message: "run", Attachments: "[]", Mode: InputModePatrol,
		ClientInputID: ChatScheduleInputKey(models.ChatScheduleFire{ScheduleID: f.id, RunNumber: 9, FireID: "waiting"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	a := f.finish(ref, turnID, runBroken)
	if alertKind(a) != models.PatrolAlertPaused || a.FailedRuns != 3 {
		t.Fatalf("third failure = %+v, want the pause", a)
	}
	if sc := f.schedule(); sc.Status != "paused" || sc.PauseReason != models.PatrolPauseFailures || sc.PauseCause != models.PatrolCauseModelError || !sc.AlertUnseen {
		t.Fatalf("schedule = %+v", sc)
	}
	if row := inputByID(t, f.s, f.conv, waiting.ID); row.State != InputStateCancelled {
		t.Fatalf("the waiting run = %s, want it cancelled", row.State)
	}
	var inFlight bool
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT lease_owner IS NOT NULL OR fire_id IS NOT NULL FROM `+chatSchedulesTable).Scan(&inFlight); err != nil || inFlight {
		t.Fatalf("the fire in flight was not revoked: %v, %v", inFlight, err)
	}

	f.setStatus("active")
	if sc := f.schedule(); sc.Status != "active" || sc.PauseReason != "" || sc.PauseCause != "" || sc.FailedRuns != 0 || sc.AlertUnseen {
		t.Fatalf("after Resume = %+v", sc)
	}
	// The count starts again: two more failures do not pause it, and the
	// first is news.
	if a := f.run(runBroken, time.Hour); alertKind(a) != models.PatrolAlertFailure {
		t.Fatalf("first failure after Resume = %+v", a)
	}
	if a := f.run(runBroken, time.Hour); a != nil || f.schedule().Status != "active" {
		t.Fatalf("second failure after Resume = %+v, %+v", a, f.schedule())
	}
}

// Rule 5: a person's own pause has no reason, so nothing says fleet did it.
func TestPatrolPause_ByAPersonHasNoReason(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	f.run(runBroken, 0)
	f.setStatus("paused")
	if sc := f.schedule(); sc.Status != "paused" || sc.PauseReason != "" {
		t.Fatalf("schedule = %+v", sc)
	}
}

// Rule 5: temporary failures pause a patrol only once they have gone on for
// six hours, so a short outage does not switch off a frequent one.
func TestPatrolPause_TemporaryFailuresNeedSixHours(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	for i := range 6 {
		f.run(runTemporary, 5*time.Minute)
		if sc := f.schedule(); sc.Status != "active" {
			t.Fatalf("paused %d minutes into an outage", 5*i)
		}
	}
	if a := f.run(runTemporary, PatrolTemporaryFailureWindow-26*time.Minute); a != nil {
		t.Fatalf("just under six hours = %+v", a)
	}
	if a := f.run(runTemporary, time.Minute); alertKind(a) != models.PatrolAlertPaused {
		t.Fatalf("six hours in = %+v, want the pause", a)
	}

	// Two lasting failures and a temporary one are not three lasting ones.
	mixed := newRecurringPatrol(t)
	mixed.run(runBroken, 0)
	mixed.run(runBroken, 5*time.Minute)
	if a := mixed.run(runTemporary, 5*time.Minute); a != nil {
		t.Fatalf("a mixed streak paused at once: %+v", a)
	}
	if a := mixed.run(runBroken, 5*time.Minute); alertKind(a) != models.PatrolAlertPaused {
		t.Fatalf("the third lasting failure = %+v, want the pause", a)
	}
}

// Rule 5: a failed Run now alerts but does not count towards the pause.
func TestPatrolPause_RunNowDoesNotCount(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	if a := f.runBy(models.ChatScheduleTriggerManual, runBroken, 0); alertKind(a) != models.PatrolAlertFailure {
		t.Fatalf("a failed Run now = %+v, want one alert", a)
	}
	for range 4 {
		f.runBy(models.ChatScheduleTriggerManual, runBroken, time.Hour)
	}
	if sc := f.schedule(); sc.Status != "active" || sc.FailedRuns != 0 || sc.LastResult != "failed" {
		t.Fatalf("schedule = %+v", sc)
	}
	f.run(runBroken, time.Hour)
	f.run(runBroken, time.Hour)
	if sc := f.schedule(); sc.Status != "active" {
		t.Fatalf("two scheduled failures paused it: %+v", sc)
	}
}

// Rule 5: a timer alerts and has nothing to pause.
func TestPatrolPause_TimerOnlyAlerts(t *testing.T) {
	t.Parallel()
	f := newPatrolFixture(t, ChatScheduleInput{Title: "Later", DurationSeconds: 60})
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE `+chatSchedulesTable+` SET status = 'completed'`); err != nil {
		t.Fatal(err)
	}
	a := f.run(runBroken, 0)
	if alertKind(a) != models.PatrolAlertFailure || !a.Timer {
		t.Fatalf("a failed timer = %+v", a)
	}
	if sc := f.schedule(); sc.Status != "completed" || sc.PauseReason != "" {
		t.Fatalf("schedule = %+v", sc)
	}
	// Not even with as many failures as pause a patrol, on a timer that is
	// still active.
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE `+chatSchedulesTable+` SET status = 'active'`); err != nil {
		t.Fatal(err)
	}
	f.run(runBroken, time.Minute)
	f.run(runBroken, time.Minute)
	if sc := f.schedule(); sc.Status != "active" || sc.PauseReason != "" || sc.FailedRuns != 3 {
		t.Fatalf("three failures paused a timer: %+v", sc)
	}
}

// A patrol its person removed while it ran says nothing.
func TestPatrolAlert_NotForARemovedPatrol(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, true)
	f.setStatus("cancelled")
	if a := f.finish(ref, turnID, runBroken); a != nil {
		t.Fatalf("alert = %+v", a)
	}
}

// Rule 6: the mark stays until its person looks, and only they can take it off.
func TestPatrolAlertSeen(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	f.run(runBroken, 0)
	if !f.schedule().AlertUnseen {
		t.Fatal("a failure left no mark")
	}
	if n, err := f.s.MarkPatrolAlertsSeen(f.ctx, "someone@else.com", []string{f.id}); err != nil || n != 0 {
		t.Fatalf("someone else took the mark off: %d, %v", n, err)
	}
	if n, err := f.s.MarkPatrolAlertsSeen(f.ctx, patrolOwner, []string{f.id}); err != nil || n != 1 {
		t.Fatalf("seen = %d, %v", n, err)
	}
	if f.run(runBroken, time.Hour); f.schedule().AlertUnseen {
		t.Fatal("a second failure in the streak marked it again")
	}
	f.run(runBroken, time.Hour)
	if sc := f.schedule(); sc.Status != "paused" || !sc.AlertUnseen {
		t.Fatalf("the pause left no mark: %+v", sc)
	}
	// A good Run now does not hide that fleet paused it.
	f.runBy(models.ChatScheduleTriggerManual, runGood, time.Hour)
	if sc := f.schedule(); !sc.AlertUnseen || sc.PauseReason == "" {
		t.Fatalf("after a good Run now = %+v", sc)
	}
}

// A teammate reading the patrol sees how it goes, not the names of its
// owner's connectors, nor the owner's mark.
func TestPatrolHealth_ForATeammate(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	f.run(runSignIn, 0)
	mine, err := f.s.GetUserPatrol(f.ctx, patrolOwner, f.id)
	if err != nil || mine.LastDetail != "Google Ads" || !mine.AlertUnseen {
		t.Fatalf("mine = %+v, %v", mine, err)
	}
	theirs, err := f.s.GetUserPatrol(f.ctx, "someone@else.com", f.id)
	if err != nil || theirs.LastResult != "problem" || theirs.LastDetail != "" || theirs.AlertUnseen {
		t.Fatalf("theirs = %+v, %v", theirs, err)
	}
}

// Rule 6: the mute is its own setting beside the approval-alert ones.
func TestPatrolAlertsMuted(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, patrolOwner)
	ctx := context.Background()
	muted := func() bool {
		t.Helper()
		m, err := s.PatrolAlertsMuted(ctx, patrolOwner)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if muted() {
		t.Fatal("muted by default")
	}
	if _, err := s.SetUserApprovalAlertPrefs(ctx, patrolOwner, true, []string{"slack"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPatrolAlertsMuted(ctx, patrolOwner, true); err != nil || !muted() {
		t.Fatalf("mute = %v, %v", muted(), err)
	}
	prefs, err := s.GetUserApprovalAlertPrefs(ctx, patrolOwner)
	if err != nil || !prefs.Muted || fmt.Sprint(prefs.MutedRules) != "[slack]" {
		t.Fatalf("the approval prefs changed: %+v, %v", prefs, err)
	}
	if _, err := s.SetUserApprovalAlertPrefs(ctx, patrolOwner, false, nil); err != nil || !muted() {
		t.Fatalf("saving the approval prefs unmuted patrols: %v", err)
	}
}

// Rule 5: another task, schedule or model starts the count afresh, whoever
// changed it, and the next failure is news again. A new name does not.
func TestPatrolPause_ChangesStartTheCountAfresh(t *testing.T) {
	t.Parallel()
	str := func(v string) *string { return &v }
	patch := func(p ChatSchedulePatch) func(*patrolFixture) error {
		return func(f *patrolFixture) error {
			_, err := f.s.UpdateChatSchedule(f.ctx, patrolOwner, f.conv, f.id, p)
			return err
		}
	}
	for _, c := range []struct {
		name   string
		change func(*patrolFixture) error
		clears bool
	}{
		{"set up again", func(f *patrolFixture) error {
			_, err := f.s.CreateChatSchedule(f.ctx, ChatScheduleInput{ConversationID: f.conv, UserEmail: patrolOwner, Title: "Deal sweep", Prompt: "check", CronExpr: "*/5 * * * *"})
			return err
		}, true},
		{"task", patch(ChatSchedulePatch{Prompt: str("look at something else")}), true},
		{"schedule", patch(ChatSchedulePatch{CronExpr: str("0 9 * * *")}), true},
		{"model", func(f *patrolFixture) error { return f.s.SetModel(f.ctx, patrolOwner, f.conv, "vendor/other") }, true},
		{"model for every chat", func(f *patrolFixture) error {
			_, err := f.s.BulkUpdateConversationModel(f.ctx, "vendor/other", "", false)
			return err
		}, true},
		{"task by an administrator", func(f *patrolFixture) error {
			_, _, err := f.s.AdminSetChatSchedulePrompt(f.ctx, AdminChatSchedulePromptEdit{ID: f.id, Prompt: "another", ExpectSHA256: PromptSHA256("check the deals")})
			return err
		}, true},
		{"name", patch(ChatSchedulePatch{Title: str("Deals, daily"), Prompt: str("check the deals"), CronExpr: str("*/5 * * * *")}), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newRecurringPatrol(t)
			f.run(runBroken, 0)
			f.run(runBroken, time.Hour)
			if err := c.change(f); err != nil {
				t.Fatal(err)
			}
			want, failed, status := models.PatrolAlertFailure, 1, "active"
			if !c.clears {
				want, failed, status = models.PatrolAlertPaused, 3, "paused"
			}
			if a := f.run(runBroken, time.Hour); alertKind(a) != want {
				t.Errorf("the next failure = %+v, want %q", a, want)
			}
			if sc := f.schedule(); sc.FailedRuns != failed || sc.Status != status {
				t.Errorf("schedule = %+v", sc)
			}
		})
	}
	t.Run("a paused patrol keeps its reason", func(t *testing.T) {
		t.Parallel()
		f := newRecurringPatrol(t)
		for range 3 {
			f.run(runBroken, time.Hour)
		}
		if err := patch(ChatSchedulePatch{Prompt: str("look at something else")})(f); err != nil {
			t.Fatal(err)
		}
		if sc := f.schedule(); sc.Status != "paused" || sc.PauseReason != models.PatrolPauseFailures || sc.FailedRuns != 0 {
			t.Fatalf("schedule = %+v", sc)
		}
	})
}

// What the alert can say about the patrol's next run.
func TestPatrolAlert_SaysWhetherItGoesOn(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	if a := f.run(runBroken, 0); a == nil || a.Paused || a.Ended {
		t.Fatalf("a patrol that goes on = %+v", a)
	}
	f = newRecurringPatrol(t)
	f.setStatus("paused")
	if a := f.runBy(models.ChatScheduleTriggerManual, runBroken, 0); a == nil || !a.Paused || a.Ended {
		t.Fatalf("Run now on a paused patrol = %+v", a)
	}
	// The last of three runs, before and after the scheduler has settled it.
	// It ends the patrol, so there is nothing to pause.
	for _, status := range []string{"active", "completed"} {
		f = newPatrolFixture(t, ChatScheduleInput{Title: "Three times", CronExpr: "*/5 * * * *", MaxRuns: 3})
		f.runs = 2
		if _, err := f.s.db.ExecContext(f.ctx, `UPDATE `+chatSchedulesTable+` SET status = $1`, status); err != nil {
			t.Fatal(err)
		}
		if a := f.run(runBroken, 0); alertKind(a) != models.PatrolAlertFailure || !a.Ended {
			t.Fatalf("the last run (%s) = %+v", status, a)
		}
	}
	f = newPatrolFixture(t, ChatScheduleInput{Title: "Three times", CronExpr: "*/5 * * * *", MaxRuns: 3})
	f.run(runBroken, 0)
	f.run(runBroken, time.Hour)
	if a := f.run(runBroken, time.Hour); a != nil || f.schedule().PauseReason != "" {
		t.Fatalf("the last run paused the patrol: %+v", a)
	}
}

// The Patrols page asks again only while a run is waiting or running; one a
// person stopped is over like any other.
func TestUserPatrolRunPending(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	pending := func() bool {
		t.Helper()
		p, err := f.s.GetUserPatrol(f.ctx, patrolOwner, f.id)
		if err != nil {
			t.Fatal(err)
		}
		return p.RunPending
	}
	if pending() {
		t.Fatal("pending before any run")
	}
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, true)
	if !pending() {
		t.Fatal("a running run is not pending")
	}
	if f.finish(ref, turnID, runStopped); pending() {
		t.Fatal("a stopped run is still pending")
	}
	// One still in the queue is pending too.
	next := models.ChatScheduleFire{ScheduleID: f.id, RunNumber: 2, Trigger: models.ChatScheduleTriggerSchedule, FireID: uuid.NewString()}
	if _, _, err := f.s.EnqueueInput(f.ctx, InputQueueRow{
		ID: uuid.NewString(), ConversationID: f.conv, UserEmail: patrolOwner, ClientInputID: ChatScheduleInputKey(next),
		Message: "run", Attachments: "[]", Mode: InputModePatrol,
	}); err != nil {
		t.Fatal(err)
	}
	if !pending() {
		t.Fatal("a queued run is not pending")
	}
}

// A chat given to someone else says nothing to them about how its patrols went
// for the person before: not the streak, not the mark, and not the names of
// that person's connectors, in a run that ends after the transfer either.
func TestPatrolHealth_NotHandedOverWithTheChat(t *testing.T) {
	t.Parallel()
	const next = "next@elcanotek.com"
	f := newRecurringPatrol(t)
	seedAccount(t, f.s, next)
	f.run(runBroken, 0)
	f.at = f.at.Add(time.Hour)
	done, turnID := f.begin(models.ChatScheduleTriggerSchedule, true)
	f.finish(done, turnID, runSignIn)
	late, lateTurn := f.begin(models.ChatScheduleTriggerSchedule, true)
	late.UserEmail = patrolOwner

	if _, err := f.s.TransferConversation(f.ctx, patrolOwner, f.conv, next); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		p, err := f.s.GetUserPatrol(f.ctx, next, f.id)
		if err != nil || p.LastDetail != "" || p.LastResult != "" || p.LastCause != "" || p.AlertUnseen || p.FailedRuns != 0 || p.PauseReason != "" {
			t.Fatalf("%s, the new owner's patrol = %+v, %v", when, p, err)
		}
		var names, level int
		if err := f.s.db.QueryRowContext(f.ctx, `SELECT (SELECT count(*) FROM `+patrolResultsTable+` WHERE detail <> ''), alert_level FROM `+chatSchedulesTable).Scan(&names, &level); err != nil || names != 0 || level != 0 {
			t.Fatalf("%s, %d runs name connectors, alert level %d, %v", when, names, level, err)
		}
	}
	check("after the transfer")
	if a := f.finish(late, lateTurn, runSignIn); a != nil {
		t.Fatalf("the previous owner's run alerted the new one: %+v", a)
	}
	check("after the late end")
}
