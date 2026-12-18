package store

import (
	"context"
	"testing"
)

// SetApprovalRecordRefused rewrites only a record of a call that has not
// settled: approved, is_err false, the record text, no result card. The
// refusal becomes its failed outcome, once, under the refused-record prefix,
// so the row is still a record; any other row, another user's included, is
// left as it was.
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
	want := NotifyRecordRefusedPrefix + ". " + refusal
	if got.Status != "approved" || !got.IsErr.Valid || !got.IsErr.Bool || got.ResultText != want || RefusedRecordText(refusal) != want {
		t.Fatalf("row = status %q is_err %+v result %q, want approved, failed, with %q", got.Status, got.IsErr, got.ResultText, want)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, a.ID, "another refusal"); err != nil || ok {
		t.Fatalf("a second write: ok=%v err=%v, want refused", ok, err)
	}
	if ok, err := s.SetApprovalRecordFailed(ctx, user, a.ID); err != nil || ok {
		t.Fatalf("a failure after the refusal: ok=%v err=%v, want refused", ok, err)
	}
	if got, _ := s.GetApproval(ctx, user, a.ID); got == nil || got.ResultText != want {
		t.Fatalf("a second write changed the row: %+v", got)
	}
	// A refused record is never given a result card.
	if ok, err := s.SetApprovalResultCard(ctx, user, a.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || ok {
		t.Fatalf("a card on a refused record: ok=%v err=%v, want refused", ok, err)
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
		if ok, err := s.SetApprovalRecordFailed(ctx, user, id); err != nil || ok {
			t.Fatalf("%s row marked failed: ok=%v err=%v, want refused", name, ok, err)
		}
	}
}

// SetApprovalRecordFailed marks a record whose call ran and failed: is_err
// set, the record text kept (the action did run without asking), once, and
// only on the owner's own unsettled record.
func TestSetApprovalRecordFailed(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	const user = "alice@example.com"
	const record = NotifyRecordResultPrefix + ": this chat is in Autonomous mode. Undo with rollback_page."
	conv, err := s.CreateConversation(ctx, user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	a, err := s.CreateApproval(ctx, conv.ID, user, "mcp_x_deploy_page", "call_1", `{}`, 0, ApprovalSeat{Server: "x"})
	if err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := s.ResolveApproval(ctx, user, a.ID, "approved", record); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	if ok, err := s.SetApprovalRecordFailed(ctx, "bob@example.com", a.ID); err != nil || ok {
		t.Fatalf("another user's write: ok=%v err=%v, want refused", ok, err)
	}
	if ok, err := s.SetApprovalRecordFailed(ctx, user, a.ID); err != nil || !ok {
		t.Fatalf("a record: ok=%v err=%v", ok, err)
	}
	got, err := s.GetApproval(ctx, user, a.ID)
	if err != nil || got == nil {
		t.Fatalf("GetApproval: %v %v", got, err)
	}
	if got.Status != "approved" || !got.IsErr.Valid || !got.IsErr.Bool || got.ResultText != record {
		t.Fatalf("row = status %q is_err %+v result %q, want approved, failed, with the record text", got.Status, got.IsErr, got.ResultText)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, a.ID, "late refusal"); err != nil || ok {
		t.Fatalf("a refusal after the failure: ok=%v err=%v, want refused", ok, err)
	}
	if ok, err := s.SetApprovalResultCard(ctx, user, a.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || ok {
		t.Fatalf("a card on a failed record: ok=%v err=%v, want refused", ok, err)
	}
}

// SetApprovalRecordOutcomeUnknown marks a record whose call ran with an
// outcome that leaves open whether it took effect: is_err NULL (the outcome
// not recorded), and the record prefix becomes the outcome-unknown prefix,
// the rest of the text kept. Once, and only on the owner's own unsettled
// record: a pending card and a declined card are left as they are.
func TestSetApprovalRecordOutcomeUnknown(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	const user = "alice@example.com"
	const reason = ": this chat is in Autonomous mode. Undo with rollback_page."
	conv, err := s.CreateConversation(ctx, user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	a, err := s.CreateApproval(ctx, conv.ID, user, "mcp_x_deploy_page", "call_1", `{}`, 0, ApprovalSeat{Server: "x"})
	if err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := s.ResolveApproval(ctx, user, a.ID, "approved", NotifyRecordResultPrefix+reason); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	if text, ok, err := s.SetApprovalRecordOutcomeUnknown(ctx, "bob@example.com", a.ID); err != nil || ok || text != "" {
		t.Fatalf("another user's write: %q ok=%v err=%v, want refused", text, ok, err)
	}
	text, ok, err := s.SetApprovalRecordOutcomeUnknown(ctx, user, a.ID)
	want := "Ran without asking, outcome unknown" + reason
	if err != nil || !ok || text != want {
		t.Fatalf("a record: %q ok=%v err=%v, want %q", text, ok, err, want)
	}
	got, err := s.GetApproval(ctx, user, a.ID)
	if err != nil || got == nil {
		t.Fatalf("GetApproval: %v %v", got, err)
	}
	if got.Status != "approved" || got.IsErr.Valid || got.ResultText != want {
		t.Fatalf("row = status %q is_err %+v result %q, want approved, no outcome, with %q", got.Status, got.IsErr, got.ResultText, want)
	}
	// Settled once: no failure, refusal, second rewrite or card after it.
	if ok, err := s.SetApprovalRecordFailed(ctx, user, a.ID); err != nil || ok {
		t.Fatalf("a failure after it: ok=%v err=%v, want refused", ok, err)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, a.ID, "late refusal"); err != nil || ok {
		t.Fatalf("a refusal after it: ok=%v err=%v, want refused", ok, err)
	}
	if _, ok, err := s.SetApprovalRecordOutcomeUnknown(ctx, user, a.ID); err != nil || ok {
		t.Fatalf("a second write: ok=%v err=%v, want refused", ok, err)
	}
	if ok, err := s.SetApprovalResultCard(ctx, user, a.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || ok {
		t.Fatalf("a card on it: ok=%v err=%v, want refused", ok, err)
	}

	pending, _ := s.CreateApproval(ctx, conv.ID, user, "mcp_x_deploy_page", "call_2", `{}`, 0, ApprovalSeat{Server: "x"})
	declined, _ := s.CreateApproval(ctx, conv.ID, user, "mcp_x_deploy_page", "call_4", `{}`, 0, ApprovalSeat{Server: "x"})
	_ = s.ResolveApproval(ctx, user, declined.ID, "rejected", "Declined by user.")
	for name, id := range map[string]string{"pending": pending.ID, "declined": declined.ID} {
		if _, ok, err := s.SetApprovalRecordOutcomeUnknown(ctx, user, id); err != nil || ok {
			t.Fatalf("%s row: ok=%v err=%v, want refused", name, ok, err)
		}
	}
}
