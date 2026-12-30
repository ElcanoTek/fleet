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

func (f *patrolFixture) result(inputID string) (result, cause, alert string) {
	f.t.Helper()
	if err := f.s.db.QueryRowContext(f.ctx,
		`SELECT result, cause, alert FROM `+patrolResultsTable+` WHERE input_id = $1`, inputID,
	).Scan(&result, &cause, &alert); err != nil {
		f.t.Fatal(err)
	}
	return result, cause, alert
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
	if res, _, _ := f.result(ref.InputID); res != "interrupted" {
		t.Fatalf("result after a restart = %q", res)
	}
	if sc := f.schedule(); sc.Status != "active" || sc.FailedRuns != 2 {
		t.Fatalf("a restart changed the streak: %+v", sc)
	}
	if _, _, _, err := f.s.RecoverInputQueue(f.ctx); err != nil {
		t.Fatal(err)
	}
	turnID := f.start(true)
	if res, _, _ := f.result(ref.InputID); res != "running" {
		t.Fatalf("result of the run started again = %q", res)
	}
	f.finish(ref, turnID, runGood)
	if res, _, _ := f.result(ref.InputID); res != "succeeded" {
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

// Rule 2: a turn that cannot start is tried again for a while, then is a
// failed run whose input does not go round for ever.
func TestPatrolResult_CouldNotStart(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	noStart := PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseCouldNotStart, Temporary: true, RetryStart: true}
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, false)
	if a := f.finish(ref, turnID, noStart); a != nil {
		t.Fatalf("the first try alerted: %+v", a)
	}
	if row := inputByID(t, f.s, f.conv, ref.InputID); row.State != InputStateQueued {
		t.Fatalf("input after the first try = %s, want it queued again", row.State)
	}
	f.at = f.at.Add(PatrolStartRetryWindow / 2)
	if a := f.finish(ref, f.start(false), noStart); a != nil {
		t.Fatalf("a try inside the window alerted: %+v", a)
	}
	f.at = f.at.Add(PatrolStartRetryWindow / 2)
	if a := f.finish(ref, f.start(false), noStart); alertKind(a) != models.PatrolAlertFailure {
		t.Fatalf("the try after the window = %+v, want a failure", a)
	}
	if row := inputByID(t, f.s, f.conv, ref.InputID); row.State != InputStateCancelled {
		t.Fatalf("input after the last try = %s, want it cancelled", row.State)
	}
	// A refusal that will not change is not tried again.
	ref, turnID = f.begin(models.ChatScheduleTriggerSchedule, false)
	f.finish(ref, turnID, PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseModelNotAvailable})
	if row := inputByID(t, f.s, f.conv, ref.InputID); row.State != InputStateCancelled {
		t.Fatalf("input after a refusal = %s, want it cancelled", row.State)
	}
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
