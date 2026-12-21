package store

import (
	"context"
	"testing"
)

// runningRecord creates a record row of user's in conv whose call has not
// returned: approved, text, its outcome not recorded
// (ResolveApprovalAsRunningRecord), as the stager writes it before the call
// runs.
func runningRecord(t *testing.T, s *Store, user, convID, callID, text string) *Approval {
	t.Helper()
	ctx := context.Background()
	a, err := s.CreateApproval(ctx, convID, user, "mcp_x_execute_plan", callID, `{}`, 0, ApprovalSeat{Server: "x"})
	if err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := s.ResolveApprovalAsRunningRecord(ctx, user, a.ID, text); err != nil {
		t.Fatalf("ResolveApprovalAsRunningRecord: %v", err)
	}
	got, err := s.GetApproval(ctx, user, a.ID)
	if err != nil || got == nil || got.Status != "approved" || got.IsErr.Valid || got.ResultText != text {
		t.Fatalf("running record = %+v, %v; want approved, no outcome, %q", got, err, text)
	}
	return got
}

// SetApprovalRecordRefused rewrites only a record of a call that has not
// settled: approved, is_err NULL, the running-record text, no result card.
// The refusal becomes its failed outcome, once, under the refused-record
// prefix, so the row is still a record; any other row, another user's
// included, is left as it was.
func TestSetApprovalRecordRefused(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	const user, refusal = "alice@example.com", "Not run: the run ended before this call started, so it did nothing."
	const record = NotifyRecordRunningPrefix + ": Autonomous mode is on for this chat."
	conv, err := s.CreateConversation(ctx, user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	newRecord := func(callID string) *Approval {
		t.Helper()
		return runningRecord(t, s, user, conv.ID, callID, record)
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
	if _, ok, err := s.SetApprovalRecordFailed(ctx, user, a.ID); err != nil || ok {
		t.Fatalf("a failure after the refusal: ok=%v err=%v, want refused", ok, err)
	}
	if _, ok, err := s.SetApprovalRecordRan(ctx, user, a.ID); err != nil || ok {
		t.Fatalf("a success after the refusal: ok=%v err=%v, want refused", ok, err)
	}
	if got, _ := s.GetApproval(ctx, user, a.ID); got == nil || got.ResultText != want {
		t.Fatalf("a second write changed the row: %+v", got)
	}
	// A refused record is never given a result card.
	if ok, err := s.SetApprovalResultCard(ctx, user, a.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || ok {
		t.Fatalf("a card on a refused record: ok=%v err=%v, want refused", ok, err)
	}

	// A record whose call's result already settled it, and stored its card,
	// is not rewritten: the call ran. A running record takes no card: its
	// call has no result yet.
	b := newRecord("call_2")
	if ok, err := s.SetApprovalResultCard(ctx, user, b.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || ok {
		t.Fatalf("a card on a running record: ok=%v err=%v, want refused", ok, err)
	}
	if _, ok, err := s.SetApprovalRecordRan(ctx, user, b.ID); err != nil || !ok {
		t.Fatalf("SetApprovalRecordRan: %v %v", ok, err)
	}
	if ok, err := s.SetApprovalResultCard(ctx, user, b.ID, `{"outcome":"done","title":"Done","items":[]}`); err != nil || !ok {
		t.Fatalf("SetApprovalResultCard: %v %v", ok, err)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, user, b.ID, refusal); err != nil || ok {
		t.Fatalf("a record with its result card: ok=%v err=%v, want refused", ok, err)
	}

	settlesNoNonRecord(t, s, user, conv.ID, refusal)
}

// settlesNoNonRecord checks that no record settle writes a pending card, an
// approved call's outcome or a declined card: none of them is a record.
func settlesNoNonRecord(t *testing.T, s *Store, user, convID, refusal string) {
	t.Helper()
	ctx := context.Background()
	pending, _ := s.CreateApproval(ctx, convID, user, "mcp_x_execute_plan", "call_3", `{}`, 0, ApprovalSeat{Server: "x"})
	ran, _ := s.CreateApproval(ctx, convID, user, "mcp_x_execute_plan", "call_4", `{}`, 0, ApprovalSeat{Server: "x"})
	_, _ = s.ClaimApproval(ctx, user, ran.ID, "approved", ApprovalExecutingSentinel)
	_ = s.SetApprovalResult(ctx, user, ran.ID, "done", false)
	declined, _ := s.CreateApproval(ctx, convID, user, "mcp_x_execute_plan", "call_5", `{}`, 0, ApprovalSeat{Server: "x"})
	_ = s.ResolveApproval(ctx, user, declined.ID, "rejected", "Declined by user.")
	for name, id := range map[string]string{"pending": pending.ID, "ran": ran.ID, "declined": declined.ID} {
		if ok, err := s.SetApprovalRecordRefused(ctx, user, id, refusal); err != nil || ok {
			t.Fatalf("%s row: ok=%v err=%v, want refused", name, ok, err)
		}
		if _, ok, err := s.SetApprovalRecordFailed(ctx, user, id); err != nil || ok {
			t.Fatalf("%s row marked failed: ok=%v err=%v, want refused", name, ok, err)
		}
		if _, ok, err := s.SetApprovalRecordRan(ctx, user, id); err != nil || ok {
			t.Fatalf("%s row marked ran: ok=%v err=%v, want refused", name, ok, err)
		}
	}
}

// SetApprovalRecordRan and SetApprovalRecordFailed settle a running record
// whose call ran: the text says it ran without asking (the running prefix
// gives way to the record prefix, the rest kept), and is_err says whether it
// succeeded. Once, and only on the owner's own running record.
func TestSetApprovalRecordRanAndFailed(t *testing.T) {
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
	for _, tc := range []struct {
		name   string
		settle func(id string) (string, bool, error)
		isErr  bool
	}{
		{"ran", func(id string) (string, bool, error) { return s.SetApprovalRecordRan(ctx, user, id) }, false},
		{"failed", func(id string) (string, bool, error) { return s.SetApprovalRecordFailed(ctx, user, id) }, true},
	} {
		a := runningRecord(t, s, user, conv.ID, "call_"+tc.name, NotifyRecordRunningPrefix+reason)
		if _, ok, err := s.SetApprovalRecordRan(ctx, "bob@example.com", a.ID); err != nil || ok {
			t.Fatalf("%s: another user's write: ok=%v err=%v, want refused", tc.name, ok, err)
		}
		if _, ok, err := s.SetApprovalRecordFailed(ctx, "bob@example.com", a.ID); err != nil || ok {
			t.Fatalf("%s: another user's failure: ok=%v err=%v, want refused", tc.name, ok, err)
		}
		text, ok, err := tc.settle(a.ID)
		want := "Ran without asking" + reason
		if err != nil || !ok || text != want {
			t.Fatalf("%s: settle = %q ok=%v err=%v, want %q", tc.name, text, ok, err, want)
		}
		got, err := s.GetApproval(ctx, user, a.ID)
		if err != nil || got == nil {
			t.Fatalf("GetApproval: %v %v", got, err)
		}
		if got.Status != "approved" || !got.IsErr.Valid || got.IsErr.Bool != tc.isErr || got.ResultText != want {
			t.Fatalf("%s: row = status %q is_err %+v result %q, want approved, is_err %v, with %q", tc.name, got.Status, got.IsErr, got.ResultText, tc.isErr, want)
		}
		// Settled once: no other outcome after it.
		if _, ok, err := s.SetApprovalRecordRan(ctx, user, a.ID); err != nil || ok {
			t.Fatalf("%s: a success after it: ok=%v err=%v, want refused", tc.name, ok, err)
		}
		if _, ok, err := s.SetApprovalRecordFailed(ctx, user, a.ID); err != nil || ok {
			t.Fatalf("%s: a failure after it: ok=%v err=%v, want refused", tc.name, ok, err)
		}
		if _, ok, err := s.SetApprovalRecordOutcomeUnknown(ctx, user, a.ID); err != nil || ok {
			t.Fatalf("%s: an unknown outcome after it: ok=%v err=%v, want refused", tc.name, ok, err)
		}
		if ok, err := s.SetApprovalRecordRefused(ctx, user, a.ID, "late refusal"); err != nil || ok {
			t.Fatalf("%s: a refusal after it: ok=%v err=%v, want refused", tc.name, ok, err)
		}
		// Only a success takes its result card.
		ok, err = s.SetApprovalResultCard(ctx, user, a.ID, `{"outcome":"done","title":"Done","items":[]}`)
		if err != nil || ok != !tc.isErr {
			t.Fatalf("%s: a card on it: ok=%v err=%v, want %v", tc.name, ok, err, !tc.isErr)
		}
	}

	// A record's text must say it is running: a write that would make a
	// record read as having run before its call returned is refused.
	b, err := s.CreateApproval(ctx, conv.ID, user, "mcp_x_execute_plan", "call_b", `{}`, 0, ApprovalSeat{Server: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveApprovalAsRunningRecord(ctx, user, b.ID, NotifyRecordResultPrefix+reason); err == nil {
		t.Fatal("a running record written with the ran prefix")
	}
	if got, _ := s.GetApproval(ctx, user, b.ID); got == nil || got.Status != "pending" {
		t.Fatalf("row = %+v, want it still pending", got)
	}
}

// SetApprovalRecordOutcomeUnknown marks a record whose call ran with an
// outcome that leaves open whether it took effect: is_err NULL (the outcome
// not recorded), and the running-record prefix becomes the outcome-unknown
// prefix, the rest of the text kept. Once, and only on the owner's own unsettled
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
	a := runningRecord(t, s, user, conv.ID, "call_1", NotifyRecordRunningPrefix+reason)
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
	// Settled once: no success, failure, refusal, second rewrite or card after it.
	if _, ok, err := s.SetApprovalRecordRan(ctx, user, a.ID); err != nil || ok {
		t.Fatalf("a success after it: ok=%v err=%v, want refused", ok, err)
	}
	if _, ok, err := s.SetApprovalRecordFailed(ctx, user, a.ID); err != nil || ok {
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
