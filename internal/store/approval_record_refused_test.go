package store

import (
	"context"
	"testing"
)

// SetApprovalRecordRefused rewrites only a record of a call that has not
// settled: approved, is_err false, the record text, no result card. The
// refusal becomes its failed outcome, once; any other row, another user's
// included, is left as it was.
func TestSetApprovalRecordRefused(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	const user, refusal = "alice@example.com", "Not run: the run ended before this call started, so it did nothing."
	const record = NotifyRecordResultPrefix + ": Autonomous mode is on for this chat."
	conv, err := s.CreateConversation(ctx, user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	newRecord := func(callID string) *Approval {
		t.Helper()
		a, err := s.CreateApproval(ctx, conv.ID, user, "mcp_x_execute_plan", callID, `{}`, 0, ApprovalSeat{Server: "x"})
		if err != nil {
			t.Fatalf("CreateApproval: %v", err)
		}
		if err := s.ResolveApproval(ctx, user, a.ID, "approved", record); err != nil {
			t.Fatalf("ResolveApproval: %v", err)
		}
		return a
	}

	a := newRecord("call_1")
	if ok, err := s.SetApprovalRecordRefused(ctx, "bob@example.com", a.ID, refusal); err != nil || ok {
		t.Fatalf("another user's write: ok=%v err=%v, want refused", ok, err)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, a.ID, refusal); err != nil || !ok {
		t.Fatalf("a record: ok=%v err=%v", ok, err)
	}
	got, err := s.GetApproval(ctx, user, a.ID)
	if err != nil || got == nil {
		t.Fatalf("GetApproval: %v %v", got, err)
	}
	if got.Status != "approved" || !got.IsErr.Valid || !got.IsErr.Bool || got.ResultText != refusal {
		t.Fatalf("row = status %q is_err %+v result %q, want approved, failed, with the refusal", got.Status, got.IsErr, got.ResultText)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, a.ID, "another refusal"); err != nil || ok {
		t.Fatalf("a second write: ok=%v err=%v, want refused", ok, err)
	}
	if got, _ := s.GetApproval(ctx, user, a.ID); got == nil || got.ResultText != refusal {
		t.Fatalf("a second write changed the row: %+v", got)
	}

	// A record whose call's result already settled its card is not
	// rewritten: the call ran.
	b := newRecord("call_2")
	if ok, err := s.SetApprovalResultCard(ctx, user, b.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || !ok {
		t.Fatalf("SetApprovalResultCard: %v %v", ok, err)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, b.ID, refusal); err != nil || ok {
		t.Fatalf("a record with its result card: ok=%v err=%v, want refused", ok, err)
	}

	// A pending card, an approved call's outcome and a declined card are not
	// records.
	pending, _ := s.CreateApproval(ctx, conv.ID, user, "mcp_x_execute_plan", "call_3", `{}`, 0, ApprovalSeat{Server: "x"})
	ran, _ := s.CreateApproval(ctx, conv.ID, user, "mcp_x_execute_plan", "call_4", `{}`, 0, ApprovalSeat{Server: "x"})
	_, _ = s.ClaimApproval(ctx, user, ran.ID, "approved", ApprovalExecutingSentinel)
	_ = s.SetApprovalResult(ctx, user, ran.ID, "done", false)
	declined, _ := s.CreateApproval(ctx, conv.ID, user, "mcp_x_execute_plan", "call_5", `{}`, 0, ApprovalSeat{Server: "x"})
	_ = s.ResolveApproval(ctx, user, declined.ID, "rejected", "Declined by user.")
	for name, id := range map[string]string{"pending": pending.ID, "ran": ran.ID, "declined": declined.ID} {
		if ok, err := s.SetApprovalRecordRefused(ctx, user, id, refusal); err != nil || ok {
			t.Fatalf("%s row: ok=%v err=%v, want refused", name, ok, err)
		}
	}
}
