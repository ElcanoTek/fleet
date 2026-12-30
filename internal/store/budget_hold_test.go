package store

import (
	"context"
	"testing"
	"time"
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
	if q, _, err := s.BudgetHolding(ctx, user); err != nil || q != 3 {
		t.Errorf("holding %d queued (%v), want 3", q, err)
	}
	if err := s.ExtendBudgetHold(ctx, user, until+60); err != nil {
		t.Fatal(err)
	}
	holds, err := s.BudgetHeldInputs(ctx)
	if err != nil || len(holds) != 2 || holds[0].ConversationID != a || holds[0].Until != until+60 || holds[1].ConversationID != b {
		t.Fatalf("holds = %+v, %v; want chat a then b, both until %d", holds, err, until+60)
	}
	if n, err := s.ReleaseBudgetHold(ctx, user, a); err != nil || n != 2 {
		t.Fatalf("release = %d, %v; want 2", n, err)
	}
	for _, want := range []string{"first", "second"} {
		if row, err := s.ClaimNextQueuedInput(ctx, a, "turn-"+want); err != nil || row == nil || row.Message != want {
			t.Fatalf("after release claimed %+v, %v; want %q", row, err, want)
		}
	}
	if row, err := s.ClaimNextQueuedInput(ctx, b, "turn-e"); err != nil || row != nil {
		t.Fatalf("the other chat was released too: %+v, %v", row, err)
	}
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
