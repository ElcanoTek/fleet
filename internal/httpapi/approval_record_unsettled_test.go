package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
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

// panicOnEventSink panics when the event `on` is emitted: anything that goes
// wrong after a record is written and before its writer hands it to the gate.
type panicOnEventSink struct {
	eventSink
	on string
}

func (p *panicOnEventSink) Emit(name string, payload any) {
	if name == p.on {
		panic("announce failed")
	}
	p.eventSink.Emit(name, payload)
}

// interruptedRecord is one record writer, and the event a panic interrupts
// it at.
type interruptedRecord struct {
	name, tool, input, panicOn string
	write                      func(a *approvalStager) error
}

func interruptedRecords() []interruptedRecord {
	const page, plan = `{"slug":"s"}`, `{"plan_id":"p1"}`
	notify := func(a *approvalStager) error { return a.RecordAction("mcp_pages_deploy_page", "call-1", page, "") }
	autonomous := func(a *approvalStager) error {
		a.convApprovalMode = store.ConversationApprovalAutonomous
		a.liveApprovalMode = func(context.Context) string { return store.ConversationApprovalAutonomous }
		return a.recordAutonomousAction("mcp_deals_execute_plan", "call-1", plan, plan)
	}
	return []interruptedRecord{
		{name: "a notify-mode record", tool: "mcp_pages_deploy_page", input: page, panicOn: "tool.action_recorded", write: notify},
		{name: "an Autonomous receipt", tool: "mcp_deals_execute_plan", input: plan, panicOn: "tool.action_recorded", write: autonomous},
		// The receipt's auto_resolved is the writer's last step before the
		// hand-over (recordAutonomousAction), so it is covered too.
		{name: "an Autonomous receipt at its auto_resolved", tool: "mcp_deals_execute_plan", input: plan, panicOn: "tool.auto_resolved", write: autonomous},
	}
}

// writeInterrupted runs the writer and returns what it panicked with.
func writeInterrupted(a *approvalStager, write func(a *approvalStager) error) (recovered any) {
	defer func() { recovered = recover() }()
	_ = write(a)
	return nil
}

// A panic after a record is written and before it reaches the gate keeps its
// call from running (agentcore answers it as fleet's own check failing) and
// from ever settling the record: the stager settles it then, as not run for
// that reason, and lets the panic go on. When that write fails too, the
// record is noted, and reads as outcome unknown. Both writers: a notify-mode
// record (RecordAction) and an Autonomous receipt (recordAutonomousAction).
func TestARecordInterruptedBeforeItsCallIsSettled(t *testing.T) {
	useResultCardPolicy(t)
	for _, tc := range interruptedRecords() {
		t.Run(tc.name, func(t *testing.T) {
			checkInterruptedRecordSettled(t, tc)
			checkInterruptedRecordUnsettled(t, tc)
		})
	}
}

func checkInterruptedRecordSettled(t *testing.T, tc interruptedRecord) {
	t.Helper()
	st := &refusedRecordStore{}
	sink := &panicOnEventSink{on: tc.panicOn}
	srv := &Server{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: sink,
		persistenceFailures: &srv.approvalPersistenceFailures}
	if r := writeInterrupted(a, tc.write); r != "announce failed" {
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
	a.RecordActionResult(tc.tool, "call-1", tc.input, `{"ok":true}`, agentcore.ActionSucceeded)
	if len(st.ran) != 0 {
		t.Fatalf("a result settled the record again: %v", st.ran)
	}
}

func checkInterruptedRecordUnsettled(t *testing.T, tc interruptedRecord) {
	t.Helper()
	srv := &Server{}
	failing := &panicOnEventSink{on: tc.panicOn}
	b := &approvalStager{ctx: context.Background(), store: &unsettledRecordStore{}, conversationID: "c1", userEmail: "u@e.com", sink: failing,
		persistenceFailures: &srv.approvalPersistenceFailures}
	if r := writeInterrupted(b, tc.write); r != "announce failed" {
		t.Fatalf("recovered %v, want the panic to go on", r)
	}
	if _, noted := srv.approvalPersistenceFailures.Load("ap-new"); !noted {
		t.Fatal("a record whose settle failed is not noted")
	}
	if ev := eventNamed(&failing.eventSink, "tool.action_record_settled"); ev == nil || ev["execution_unknown"] != true {
		t.Fatalf("live event = %v, want an unknown outcome", ev)
	}
}

// A turn's stager notes a record whose settle failed in its server's set, the
// one a reload reads (Server.outcomeWriteFailed): a stager wired to any other
// set, or none, leaves that record reading as running.
func TestTheTurnStagerNotesUnsettledRecordsInItsServer(t *testing.T) {
	ctx := context.Background()
	fs := newEnableMCPTestStore()
	srv := New(&config.Config{}, &fakeEngine{}, fs)
	defer srv.StopBackground()
	const user = "ana@example.com"
	conv, err := fs.CreateConversation(ctx, user, "deploys", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	a := srv.newTurnStager(ctx, conv, user, newTurnBuffer(conv.ID, "turn-1"))
	if a.persistenceFailures != &srv.approvalPersistenceFailures {
		t.Fatalf("the turn's stager notes failures in %p, want its server's set %p", a.persistenceFailures, &srv.approvalPersistenceFailures)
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
