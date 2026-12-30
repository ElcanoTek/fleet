package store

import (
	"context"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// Holding puts the claimed row back in its place with everything else its
// sender has queued there, the drain passes over them for another sender's,
// and releasing one chat gives that chat's rows back in order.
func TestBudgetHold_KeepsPlaceAndReleasesPerChat(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const user = "u@example.com"
	a, b := seedConvAndTurn(t, s, "t1"), seedConvAndTurn(t, s, "t2")
	enqueue(t, s, a, "a1", "first", InputModeQueued)
	enqueue(t, s, a, "a2", "second", InputModeQueued)
	enqueue(t, s, b, "b1", "elsewhere", InputModeQueued)
	seedAccount(t, s, "other@example.com")
	if _, _, err := s.EnqueueInput(ctx, InputQueueRow{ID: "iq-o1", ConversationID: a, UserEmail: "other@example.com", ClientInputID: "o1", Message: "theirs", Attachments: "[]", Mode: InputModeQueued}); err != nil {
		t.Fatal(err)
	}

	until := time.Now().Add(time.Hour).Unix()
	for conv, turn := range map[string]string{a: "turn-a", b: "turn-b"} {
		row, err := s.ClaimNextQueuedInput(ctx, conv, turn)
		if err != nil || row == nil {
			t.Fatalf("claim %s: %+v, %v", conv, row, err)
		}
		if err := s.HoldInputsForBudget(ctx, *row, until); err != nil {
			t.Fatal(err)
		}
	}
	row, err := s.ClaimNextQueuedInput(ctx, a, "turn-c")
	if err != nil || row == nil || row.Message != "theirs" {
		t.Fatalf("claim past the hold = %+v, %v; want the other sender's", row, err)
	}
	if row, err := s.ClaimNextQueuedInput(ctx, a, "turn-d"); err != nil || row != nil {
		t.Fatalf("a held row was claimed: %+v, %v", row, err)
	}
	// Nor is a later one of the same sender, though nothing marks it: it may
	// not overtake.
	enqueue(t, s, a, "a3", "third", InputModeQueued)
	if row, err := s.ClaimNextQueuedInput(ctx, a, "turn-d"); err != nil || row != nil {
		t.Fatalf("a later input overtook the held ones: %+v, %v", row, err)
	}
	if behind, err := s.HasBudgetHeldInput(ctx, user, a); err != nil || !behind {
		t.Errorf("held input in a = %v, %v", behind, err)
	}
	if behind, err := s.HasBudgetHeldInput(ctx, "other@example.com", a); err != nil || behind {
		t.Errorf("the other sender has nothing held: %v, %v", behind, err)
	}
	if q, _, err := s.BudgetHolding(ctx, user, time.Now()); err != nil || q != 3 {
		t.Errorf("holding %d queued (%v), want 3", q, err)
	}
	if err := s.ExtendBudgetHold(ctx, user, until+60); err != nil {
		t.Fatal(err)
	}
	holds, err := s.BudgetHeldInputs(ctx)
	if err != nil || len(holds) != 2 || holds[0].ConversationID != a || holds[0].Until != until+60 || holds[1].ConversationID != b {
		t.Fatalf("holds = %+v, %v; want chat a then b, both until %d", holds, err, until+60)
	}
	releaseOneChat(t, s, user, a, b)
}

// releaseOneChat releases a of the two chats with held inputs and claims them
// in order; b stays held.
func releaseOneChat(t *testing.T, s *Store, user, a, b string) {
	t.Helper()
	ctx := context.Background()
	if n, err := s.ReleaseBudgetHold(ctx, user, a); err != nil || n != 2 {
		t.Fatalf("release = %d, %v; want 2", n, err)
	}
	// Released and not run yet: listed first, no longer counted as held.
	if holds, err := s.BudgetHeldInputs(ctx); err != nil || len(holds) != 2 || holds[0].ConversationID != a || holds[0].Until != 0 {
		t.Errorf("after the release: %+v, %v", holds, err)
	}
	if q, _, err := s.BudgetHolding(ctx, user, time.Now()); err != nil || q != 1 {
		t.Errorf("holding %d queued after the release (%v), want 1", q, err)
	}
	for _, want := range []string{"first", "second", "third"} {
		if row, err := s.ClaimNextQueuedInput(ctx, a, "turn-"+want); err != nil || row == nil || row.Message != want {
			t.Fatalf("after release claimed %+v, %v; want %q", row, err, want)
		}
	}
	if row, err := s.ClaimNextQueuedInput(ctx, b, "turn-e"); err != nil || row != nil {
		t.Fatalf("the other chat was released too: %+v, %v", row, err)
	}
}

// The budgets page counts the patrols and timers that miss a run before the
// budget opens, not every active one.
func TestBudgetHolding_CountsPatrolsDueBeforeItOpens(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	next := time.Unix(f.schedule().NextRunAt, 0)
	for opens, want := range map[time.Time]int{next.Add(time.Minute): 1, next: 0, next.Add(-time.Minute): 0} {
		if _, n, err := f.s.BudgetHolding(f.ctx, patrolOwner, opens); err != nil || n != want {
			t.Errorf("opens %v from its next run: %d patrols (%v), want %d", opens.Sub(next), n, err, want)
		}
	}
}

// A timer the budget keeps waiting looks again at the opening itself. It is
// still counted then; one that is due at that time anyway misses nothing.
func TestBudgetHolding_CountsATimerWaitingForTheOpening(t *testing.T) {
	t.Parallel()
	f := newPatrolFixture(t, ChatScheduleInput{Title: "Once", DurationSeconds: 3600})
	opens := time.Unix(f.schedule().NextRunAt, 0)
	count := func(when string, want int) {
		t.Helper()
		if _, n, err := f.s.BudgetHolding(f.ctx, patrolOwner, opens); err != nil || n != want {
			t.Errorf("%s: %d (%v), want %d", when, n, err, want)
		}
	}
	count("due at the opening", 0)
	if _, err := f.s.db.Exec(`INSERT INTO sched.chat_schedule_runs (schedule_id, run_number, trigger_kind, outcome, reason)
		VALUES ($1, 1, 'schedule', 'busy', 'budget')`, f.id); err != nil {
		t.Fatal(err)
	}
	count("waiting for the opening", 1)
}

// A check's chat half is one account's row of the Usage report, by index: the
// same sums, however the meter's rows are capitalised.
func TestPrincipalChatSpendMatchesUsageSummary(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com", "bob@example.com")
	seedChatUsage(t, s)
	ctx := context.Background()
	rows, err := s.UsageSummary(ctx, chatUsageFrom, chatUsageTo, "user")
	if err != nil {
		t.Fatal(err)
	}
	m := usageRowMap(rows)
	if _, err := s.db.Exec(`UPDATE turn_metrics SET user_email = ' Alice@Example.COM ' WHERE cost_usd = 2`); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"alice@example.com", "bob@example.com", "nobody@example.com"} {
		usd, tokens, err := s.PrincipalChatSpend(ctx, chatUsageFrom, chatUsageTo, who)
		if err != nil || !usageAlmostEqual(usd, m[who].CostUSD) || tokens != m[who].PromptTokens+m[who].CompletionTokens {
			t.Errorf("%s = %v credits, %d tokens (%v); the report says %+v", who, usd, tokens, err, m[who])
		}
	}
}

// A patrol run that was already queued when its person's budget ran out waits
// like any queued input. That is neither a failure nor a failed start, however
// long it lasts, also for a run that had failed to start before.
func TestBudgetHold_APatrolRunIsNotFailing(t *testing.T) {
	t.Parallel()
	f := newRecurringPatrol(t)
	ref, turnID := f.begin(models.ChatScheduleTriggerSchedule, false)
	f.finish(ref, turnID, runNoStart)
	for range 3 {
		row, err := f.s.ClaimNextQueuedInput(f.ctx, f.conv, ClaimTurnPrefix+"held")
		if err != nil || row == nil {
			t.Fatalf("claim = %+v, %v", row, err)
		}
		if err := f.s.HoldInputsForBudget(f.ctx, *row, f.at.Add(PatrolStartRetryWindow).Unix()); err != nil {
			t.Fatal(err)
		}
		if sc := f.schedule(); f.inputState(ref) != InputStateQueued || sc.LastResult != "" || sc.FailedRuns != 0 || sc.AlertUnseen {
			t.Fatalf("held: input %s, schedule %+v", f.inputState(ref), sc)
		}
		f.at = f.at.Add(PatrolStartRetryWindow + time.Minute)
		if n, err := f.s.ReleaseBudgetHold(f.ctx, patrolOwner, f.conv); err != nil || n != 1 {
			t.Fatalf("release = %d, %v", n, err)
		}
		if a := f.finish(ref, f.start(false), runNoStart); a != nil || f.inputState(ref) != InputStateQueued {
			t.Fatalf("a try after the hold: alert %+v, input %s", a, f.inputState(ref))
		}
	}
	if a := f.finish(ref, f.start(true), runGood); a != nil || f.result(ref.InputID) != "succeeded" {
		t.Fatalf("the run in the end = %s, alert %+v", f.result(ref.InputID), a)
	}
}
