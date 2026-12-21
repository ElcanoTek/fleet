package store

import (
	"context"
	"testing"
)

// A record is written before its call runs, so it says the call is running
// until the call settles it. A record the dead process left running (its call
// never reported back) is settled at startup as outcome unknown, the way
// SetApprovalRecordOutcomeUnknown writes it, and never as ran: the call may or
// may not have taken effect. Recovery leaves alone a record in a conversation
// whose turn is still running, every settled record, a record written before
// records said they were running (approved, the ran prefix, is_err false, or
// NULL from before is_err existed), and every row a person decided, while the
// person's call cut off mid-run gets its own recovery as before. A settle and
// the recovery cannot both write one row: each writes only a row still running.
func TestRecoverStrandedApprovals_SettlesARunningRecordAsOutcomeUnknown(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	const user = "u@example.com"
	const reason = ": this chat is in Autonomous mode. Undo with rollback_page."
	busyConv := seedConvAndTurn(t, s, "turn-still-running")
	conv, err := s.CreateConversation(ctx, user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	running := runningRecord(t, s, user, conv.ID, "call_running", NotifyRecordRunningPrefix+reason)
	busy := runningRecord(t, s, user, busyConv, "call_busy", NotifyRecordRunningPrefix+reason)
	untouched := append([]string{busy.ID}, settledRecords(t, s, user, conv.ID, reason)...)
	untouched = append(untouched, oldRecords(t, s, user, conv.ID, reason)...)
	cutOff, finished := personsCalls(t, s, user, conv.ID)
	untouched = append(untouched, finished.ID)
	historyBefore, err := s.LoadHistory(ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotApprovals(t, s, user, untouched)

	// The running record and the person's cut-off call.
	if n, err := s.RecoverStrandedApprovals(ctx); err != nil || n != 2 {
		t.Fatalf("RecoverStrandedApprovals = %d, %v; want 2", n, err)
	}
	got, err := s.GetApproval(ctx, user, running.ID)
	if err != nil || got == nil {
		t.Fatalf("GetApproval: %v %v", got, err)
	}
	if want := NotifyRecordUnknownPrefix + reason; got.Status != "approved" || got.IsErr.Valid || got.ResultText != want {
		t.Fatalf("running record after recovery = status %q is_err %+v %q, want approved, no outcome, %q", got.Status, got.IsErr, got.ResultText, want)
	}
	if cut, _ := s.GetApproval(ctx, user, cutOff.ID); cut == nil || cut.ResultText != ApprovalRecoveryOutcome || cut.IsErr.Valid {
		t.Fatalf("a person's cut-off call = %+v, want the recovery outcome", cut)
	}
	for id, was := range before {
		now := snapshotApprovals(t, s, user, []string{id})[id]
		if now.Status != was.Status || now.IsErr != was.IsErr || now.ResultText != was.ResultText {
			t.Errorf("row %s changed: %q %+v %q, was %q %+v %q", id, now.Status, now.IsErr, now.ResultText, was.Status, was.IsErr, was.ResultText)
		}
	}
	// One tool result, for the person's cut-off call: none for a record,
	// whose call's own turn carries its result.
	history, err := s.LoadHistory(ctx, conv.ID)
	if err != nil || len(history) != len(historyBefore)+1 {
		t.Fatalf("history = %d entries, %v; want %d, one more for the person's cut-off call", len(history), err, len(historyBefore)+1)
	}

	// The recovered record is settled: a late result changes nothing, and a
	// second recovery finds nothing.
	if _, ok, err := s.SetApprovalRecordRan(ctx, user, running.ID); err != nil || ok {
		t.Fatalf("a result after recovery: ok=%v err=%v, want refused", ok, err)
	}
	if n, err := s.RecoverStrandedApprovals(ctx); err != nil || n != 0 {
		t.Fatalf("second RecoverStrandedApprovals = %d, %v; want 0", n, err)
	}
}

// settledRecords writes three records in convID and settles them as ran,
// failed and refused, returning their ids.
func settledRecords(t *testing.T, s *Store, user, convID, reason string) []string {
	t.Helper()
	ctx := context.Background()
	ran := runningRecord(t, s, user, convID, "call_ran", NotifyRecordRunningPrefix+reason)
	if _, ok, err := s.SetApprovalRecordRan(ctx, user, ran.ID); err != nil || !ok {
		t.Fatalf("SetApprovalRecordRan: %v %v", ok, err)
	}
	failed := runningRecord(t, s, user, convID, "call_failed", NotifyRecordRunningPrefix+reason)
	if _, ok, err := s.SetApprovalRecordFailed(ctx, user, failed.ID); err != nil || !ok {
		t.Fatalf("SetApprovalRecordFailed: %v %v", ok, err)
	}
	refused := runningRecord(t, s, user, convID, "call_refused", NotifyRecordRunningPrefix+reason)
	if ok, err := s.SetApprovalRecordRefused(ctx, user, refused.ID, "Not run: the run ended before this call started, so it did nothing."); err != nil || !ok {
		t.Fatalf("SetApprovalRecordRefused: %v %v", ok, err)
	}
	return []string{ran.ID, failed.ID, refused.ID}
}

// oldRecords writes two records the way fleet wrote them before records said
// they were running: approved with the ran prefix from the start, is_err false
// (ResolveApproval), and one with is_err NULL, as on a row from before is_err
// existed. It returns their ids.
func oldRecords(t *testing.T, s *Store, user, convID, reason string) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, 0, 2)
	for _, nullOutcome := range []bool{false, true} {
		a, err := s.CreateApproval(ctx, convID, user, "mcp_x_execute_plan", "call_old", `{}`, 0, ApprovalSeat{Server: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ResolveApproval(ctx, user, a.ID, "approved", NotifyRecordResultPrefix+reason); err != nil {
			t.Fatal(err)
		}
		if nullOutcome {
			if _, err := s.db.ExecContext(ctx, `UPDATE approvals SET is_err = NULL WHERE id = $1`, a.ID); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, a.ID)
	}
	return ids
}

// personsCalls writes two calls a person approved: one cut off mid-run (the
// executing sentinel) and one that finished with output that happens to open
// with the running prefix.
func personsCalls(t *testing.T, s *Store, user, convID string) (cutOff, finished *Approval) {
	t.Helper()
	ctx := context.Background()
	claim := func(callID string) *Approval {
		a, err := s.CreateApproval(ctx, convID, user, "mcp_x_execute_plan", callID, `{}`, 0, ApprovalSeat{Server: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.ClaimApproval(ctx, user, a.ID, "approved", ApprovalExecutingSentinel); err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		return a
	}
	cutOff, finished = claim("call_cut_off"), claim("call_finished")
	if err := s.SetApprovalResult(ctx, user, finished.ID, NotifyRecordRunningPrefix+": the tool's own output.", false); err != nil {
		t.Fatal(err)
	}
	return cutOff, finished
}

// snapshotApprovals reads the user's approvals by id.
func snapshotApprovals(t *testing.T, s *Store, user string, ids []string) map[string]*Approval {
	t.Helper()
	out := map[string]*Approval{}
	for _, id := range ids {
		a, err := s.GetApproval(context.Background(), user, id)
		if err != nil || a == nil {
			t.Fatalf("GetApproval(%s): %v %v", id, a, err)
		}
		out[id] = a
	}
	return out
}
