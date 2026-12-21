package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
)

// unsettledRecordStore writes records as running and fails every write that
// would settle one, as a database that went away mid-turn does.
type unsettledRecordStore struct {
	refusedRecordStore
}

var errSettleWrite = errors.New("store: connection refused")

func (s *unsettledRecordStore) SetApprovalRecordRan(context.Context, string, string) (string, bool, error) {
	return "", false, errSettleWrite
}

func (s *unsettledRecordStore) SetApprovalRecordFailed(context.Context, string, string) (string, bool, error) {
	return "", false, errSettleWrite
}

func (s *unsettledRecordStore) SetApprovalRecordOutcomeUnknown(context.Context, string, string) (string, bool, error) {
	return "", false, errSettleWrite
}

func (s *unsettledRecordStore) SetApprovalRecordRefused(context.Context, string, string, string) (bool, error) {
	return false, errSettleWrite
}

// A record whose settling write fails stays running in the database until the
// next boot settles it as outcome unknown (store.RecoverStrandedApprovals).
// Meanwhile it does not read as running: this process notes it, so a reload
// reads it as outcome unknown, in the words the row will have, and the live
// card is told the same. Whatever became of the call: a success, a failure,
// an unknown outcome, or a refusal before it ran.
func TestARecordWhoseSettleFailsReadsAsOutcomeUnknown(t *testing.T) {
	useResultCardPolicy(t)
	const tool, input = "mcp_pages_deploy_page", `{"slug":"s"}`
	const running = "Running without asking: this tool is declared notify-mode in the client bundle."
	const unknown = "Ran without asking, outcome unknown: this tool is declared notify-mode in the client bundle."
	for _, tc := range []struct {
		name   string
		settle func(a *approvalStager)
	}{
		{name: "it ran and succeeded", settle: func(a *approvalStager) {
			a.RecordActionResult(tool, "call-1", input, `{"ok":true}`, agentcore.ActionSucceeded)
		}},
		{name: "it ran and failed", settle: func(a *approvalStager) {
			a.RecordActionResult(tool, "call-1", input, `{"success":false}`, agentcore.ActionFailed)
		}},
		{name: "its outcome is unknown", settle: func(a *approvalStager) {
			a.RecordActionResult(tool, "call-1", input, "Error calling it: connection reset", agentcore.ActionOutcomeUnknown)
		}},
		{name: "it was refused before it ran", settle: func(a *approvalStager) {
			a.RecordActionRefused(tool, "call-1", input, agentcore.NotRunRefusal, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &Server{}
			sink := &eventSink{}
			a := &approvalStager{ctx: context.Background(), store: &unsettledRecordStore{}, conversationID: "c1", userEmail: "u@e.com",
				sink: sink, persistenceFailures: &srv.approvalPersistenceFailures}
			if err := a.RecordAction(tool, "call-1", input, ""); err != nil {
				t.Fatal(err)
			}
			row := store.Approval{ID: "ap-new", Status: "approved", ResultText: running}
			if state := srv.approvalClientState(&row); state["record_running"] != true || state["execution_unknown"] != nil {
				t.Fatalf("before its settle, the record reloads as %v, want running", state)
			}
			tc.settle(a)

			if _, noted := srv.approvalPersistenceFailures.Load("ap-new"); !noted {
				t.Fatal("a record whose settle failed is not noted")
			}
			if eventNamed(sink, "tool.action_record_ran") != nil || eventNamed(sink, "tool.action_record_card") != nil {
				t.Fatalf("live events = %v, want no success", sink.names)
			}
			ev := eventNamed(sink, "tool.action_record_settled")
			if ev == nil || ev["approval_id"] != "ap-new" || ev["execution_unknown"] != true || ev["is_err"] != nil || ev["not_run"] != nil || ev["result_text"] != unknown {
				t.Fatalf("live event = %v, want an unknown outcome with %q", ev, unknown)
			}
			state := srv.approvalClientState(&row)
			if state["execution_unknown"] != true || state["record_running"] != nil || state["is_err"] != nil || state["result_text"] != unknown {
				t.Fatalf("the record reloads as %v, want an unknown outcome with %q", state, unknown)
			}
			// Only that row: another running record, and a settled one with
			// the same id's text, read as they are.
			other := store.Approval{ID: "ap-other", Status: "approved", ResultText: running}
			if state := srv.approvalClientState(&other); state["record_running"] != true {
				t.Fatalf("another running record reloads as %v", state)
			}
			settled := row
			settled.ResultText = unknown
			if state := srv.approvalClientState(&settled); state["execution_unknown"] != true || state["result_text"] != unknown {
				t.Fatalf("the row once settled reloads as %v", state)
			}
		})
	}
}

// panicOnRecordedSink panics when the record is announced: anything that
// goes wrong after a record is written and before it is handed to the gate.
type panicOnRecordedSink struct{ eventSink }

func (p *panicOnRecordedSink) Emit(name string, payload any) {
	if name == "tool.action_recorded" {
		panic("announce failed")
	}
	p.eventSink.Emit(name, payload)
}

// A panic after a record is written and before it reaches the gate keeps its
// call from running (agentcore answers it as fleet's own check failing) and
// from ever settling the record: the stager settles it then, as not run for
// that reason, and lets the panic go on. When that write fails too, the
// record is noted, and reads as outcome unknown.
func TestARecordInterruptedBeforeItsCallIsSettled(t *testing.T) {
	useResultCardPolicy(t)
	const tool, input = "mcp_pages_deploy_page", `{"slug":"s"}`
	record := func(a *approvalStager) (recovered any) {
		defer func() { recovered = recover() }()
		_ = a.RecordAction(tool, "call-1", input, "")
		return nil
	}

	st := &refusedRecordStore{}
	sink := &panicOnRecordedSink{}
	srv := &Server{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: sink,
		persistenceFailures: &srv.approvalPersistenceFailures}
	if r := record(a); r != "announce failed" {
		t.Fatalf("recovered %v, want the panic to go on", r)
	}
	if st.refused["ap-new"] != agentcore.NotRunCheckFailedRefusal || len(a.recordIDs) != 0 {
		t.Fatalf("refused = %v, tracked = %v; want the record settled as not run, and not tracked", st.refused, a.recordIDs)
	}
	ev := eventNamed(&sink.eventSink, "tool.action_record_settled")
	if ev == nil || ev["not_run"] != true || ev["result_text"] != store.RefusedRecordText(agentcore.NotRunCheckFailedRefusal) {
		t.Fatalf("live event = %v, want the record not run", ev)
	}
	if _, noted := srv.approvalPersistenceFailures.Load("ap-new"); noted {
		t.Fatal("a record that was settled is noted as unsettled")
	}
	// A result for the call afterwards finds no record.
	a.RecordActionResult(tool, "call-1", input, `{"ok":true}`, agentcore.ActionSucceeded)
	if len(st.ran) != 0 {
		t.Fatalf("a result settled the record again: %v", st.ran)
	}

	failing := &panicOnRecordedSink{}
	b := &approvalStager{ctx: context.Background(), store: &unsettledRecordStore{}, conversationID: "c1", userEmail: "u@e.com", sink: failing,
		persistenceFailures: &srv.approvalPersistenceFailures}
	if r := record(b); r != "announce failed" {
		t.Fatalf("recovered %v, want the panic to go on", r)
	}
	if _, noted := srv.approvalPersistenceFailures.Load("ap-new"); !noted {
		t.Fatal("a record whose settle failed is not noted")
	}
	if ev := eventNamed(&failing.eventSink, "tool.action_record_settled"); ev == nil || ev["execution_unknown"] != true {
		t.Fatalf("live event = %v, want an unknown outcome", ev)
	}
}

// failedAbandonStore fails to write a record, then fails both writes that
// would settle its row.
type failedAbandonStore struct {
	unsettledRecordStore
}

func (s *failedAbandonStore) ResolveApprovalAsRunningRecord(context.Context, string, string, string) error {
	return errSettleWrite
}

func (s *failedAbandonStore) ResolveApproval(context.Context, string, string, string, string) error {
	return errSettleWrite
}

// A record that could not be written, whose row could then be neither
// declined nor rewritten, is noted: if the record's own write had committed,
// its row says it is running, and a reload reads it as outcome unknown.
func TestARecordRowThatCouldNotBeSettledIsNoted(t *testing.T) {
	useResultCardPolicy(t)
	srv := &Server{}
	a := &approvalStager{ctx: context.Background(), store: &failedAbandonStore{}, conversationID: "c1", userEmail: "u@e.com",
		sink: &eventSink{}, persistenceFailures: &srv.approvalPersistenceFailures}
	if err := a.RecordAction("mcp_pages_deploy_page", "call-1", `{"slug":"s"}`, ""); err == nil {
		t.Fatal("RecordAction succeeded, want its write's error")
	}
	if _, noted := srv.approvalPersistenceFailures.Load("ap-new"); !noted {
		t.Fatal("a record row that could not be settled is not noted")
	}
	row := store.Approval{ID: "ap-new", Status: "approved", ResultText: "Running without asking: this tool is declared notify-mode in the client bundle."}
	if state := srv.approvalClientState(&row); state["execution_unknown"] != true {
		t.Fatalf("the row reloads as %v, want an unknown outcome", state)
	}
}
