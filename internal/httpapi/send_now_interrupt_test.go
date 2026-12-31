package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
)

// Send now (docs/INPUT-QUEUE.md, "Send now interrupts"): a queued input's
// Send now stops the running turn and runs that input next, but waits for a
// critical (audit-gated) call the turn is running to return first, so a write
// is never cut off mid-flight.

// writingEngine is gatedEngine whose first turn, for a message starting with
// "write", emits a critical tool.call, holds it open until writeDone, then
// emits its tool.result. It records whether the turn was cancelled while the
// write was still open.
type writingEngine struct {
	gatedEngine
	writeOpen       chan struct{}
	writeDone       chan struct{}
	cancelledInCall atomic.Bool
	criticalName    string
}

func (f *writingEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	if !strings.HasPrefix(in.UserMessage, "write") {
		return f.gatedEngine.RunTurn(ctx, in, sink)
	}
	f.turns.Add(1)
	select {
	case f.started <- struct{}{}:
	default:
	}
	user := agent.HistoryEntry{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"` + in.UserMessage + `"}`)}
	if in.CommitUser != nil {
		if err := in.CommitUser(ctx, user); err != nil {
			return nil, err
		}
	}
	sink.Emit("turn.started", map[string]any{"persona": in.Persona})
	sink.Emit("tool.call", map[string]any{"id": "call_w1", "name": f.criticalName, "input": `{}`})
	close(f.writeOpen)
	// The write ignores the turn's context, as an in-flight vendor call
	// would; record if the turn was cancelled before it returned.
	<-f.writeDone
	if ctx.Err() != nil {
		f.cancelledInCall.Store(true)
	}
	sink.Emit("tool.result", map[string]any{"id": "call_w1", "name": f.criticalName, "text": "ok", "is_err": false})
	select {
	case <-f.release:
	case <-ctx.Done():
		f.cancelled.Add(1)
	}
	if in.CommitTerminal != nil {
		_ = in.CommitTerminal(nil, ctx.Err() != nil)
	}
	sink.Emit("turn.completed", map[string]any{"model": in.Model})
	return &TurnResult{FinalText: "done", Cancelled: ctx.Err() != nil}, nil
}

func sendNow(t *testing.T, s *Server, user, convID, inputID string) (int, string) {
	t.Helper()
	w := do(t, s.Routes(), http.MethodPost, "/conversations/"+convID+"/queue/"+inputID+"/send-now", nil, user)
	var body struct {
		Interrupt string `json:"interrupt"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body.Interrupt
}

func queuedRowID(t *testing.T, s *Server, user, convID, key string) string {
	t.Helper()
	var id string
	waitFor(t, "row "+key+" queued", func() bool {
		items, _ := s.store.ListQueuedInputs(context.Background(), user, convID)
		for _, it := range items {
			if it.ClientInputID == key {
				id = it.ID
				return true
			}
		}
		return false
	})
	return id
}

func TestSendNow_InterruptsTheRunningTurnAndRunsTheInputNext(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "bob@x.com")
	const user = "bob@x.com"
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	s.agent = eng

	go postChatJSON(t, s, user, map[string]any{"message": "long report", "conversation_id": conv.ID})
	<-eng.started

	w := postChatJSON(t, s, user, map[string]any{"message": "actually do X", "conversation_id": conv.ID, "mode": "queue", "input_id": "q-1"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("queue submit: %d %s", w.Code, w.Body.String())
	}
	rowID := queuedRowID(t, s, user, conv.ID, "q-1")

	code, interrupt := sendNow(t, s, user, conv.ID, rowID)
	if code != http.StatusOK || interrupt != sendNowInterrupted {
		t.Fatalf("send now: %d %q, want 200 %q", code, interrupt, sendNowInterrupted)
	}
	// The first turn stops without being released, and the promoted input
	// runs as the next turn.
	waitFor(t, "first turn cancelled", func() bool { return eng.cancelled.Load() == 1 })
	<-eng.started
	if got := eng.turns.Load(); got != 2 {
		t.Fatalf("turns = %d, want 2 (the promoted input ran)", got)
	}
	eng.release <- struct{}{}
	waitFor(t, "queue empty", func() bool {
		items, _ := s.store.ListQueuedInputs(context.Background(), user, conv.ID)
		return len(items) == 0
	})
}

func TestSendNow_WaitsForARunningWriteBeforeItStopsTheTurn(t *testing.T) {
	// Not parallel: it installs a critical_tools policy, which is global.
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}})
	prevPoll := sendNowWritePoll
	sendNowWritePoll = 5 * time.Millisecond
	t.Cleanup(func() { sendNowWritePoll = prevPoll })

	s := serverFixture(t)
	seedUsers(t, s, "carol@x.com")
	const user = "carol@x.com"
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &writingEngine{
		gatedEngine:  gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)},
		writeOpen:    make(chan struct{}),
		writeDone:    make(chan struct{}),
		criticalName: "mcp_deals_mcp_execute_plan",
	}
	s.agent = eng

	go postChatJSON(t, s, user, map[string]any{"message": "write the floors", "conversation_id": conv.ID})
	<-eng.started
	<-eng.writeOpen

	w := postChatJSON(t, s, user, map[string]any{"message": "stop, use 13", "conversation_id": conv.ID, "mode": "queue", "input_id": "q-2"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("queue submit: %d %s", w.Code, w.Body.String())
	}
	rowID := queuedRowID(t, s, user, conv.ID, "q-2")

	code, interrupt := sendNow(t, s, user, conv.ID, rowID)
	if code != http.StatusOK || interrupt != sendNowAfterWrite {
		t.Fatalf("send now: %d %q, want 200 %q", code, interrupt, sendNowAfterWrite)
	}
	// While the write is open the turn is not stopped.
	time.Sleep(50 * time.Millisecond)
	if eng.cancelled.Load() != 0 {
		t.Fatal("the turn was stopped while its write was still running")
	}
	close(eng.writeDone)

	waitFor(t, "turn stopped after the write", func() bool { return eng.cancelled.Load() == 1 })
	if eng.cancelledInCall.Load() {
		t.Fatal("the turn's context was cancelled before the write returned")
	}
	<-eng.started // the promoted input runs next
	eng.release <- struct{}{}
	waitFor(t, "queue empty", func() bool {
		items, _ := s.store.ListQueuedInputs(context.Background(), user, conv.ID)
		return len(items) == 0
	})
}

func TestSendNow_IdleConversationJustRunsTheInput(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "dan@x.com")
	const user = "dan@x.com"
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	code, interrupt := sendNow(t, s, user, conv.ID, "no-such-row")
	if code != http.StatusConflict {
		t.Fatalf("send now of a missing row: %d %q, want 409", code, interrupt)
	}
}

func TestMayInterruptTurn(t *testing.T) {
	t.Parallel()

	owner := &store.Conversation{UserEmail: "owner@x.com"}
	mine := inflightEntry{steer: &steerMailbox{user: "guest@x.com"}}
	other := inflightEntry{steer: &steerMailbox{user: "someone@x.com"}}
	if !mayInterruptTurn(owner, other, "owner@x.com") {
		t.Fatal("the owner may interrupt any turn")
	}
	if !mayInterruptTurn(owner, mine, "guest@x.com") {
		t.Fatal("a participant may interrupt their own turn")
	}
	if mayInterruptTurn(owner, other, "guest@x.com") {
		t.Fatal("a participant may not interrupt another participant's turn")
	}
}

func TestCriticalCallInFlight_SeesABridgedWrite(t *testing.T) {
	// Not parallel: it installs a critical_tools policy, which is global.
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}})

	buf := newTurnBuffer("c1", "t1")
	// A deferred tool reached through the tool_call bridge: the frame names
	// "tool_call", the real (critical) tool is in the input.
	buf.Emit("tool.call", map[string]any{"id": "b1", "name": "tool_call", "input": `{"name":"mcp_deals_mcp_execute_plan","arguments":{}}`})
	if !buf.criticalCallInFlight() {
		t.Fatal("a bridged critical call is in flight")
	}
	buf.Emit("tool.call", map[string]any{"id": "r1", "name": "mcp_deals_mcp_run_report", "input": `{}`})
	buf.Emit("tool.result", map[string]any{"id": "b1", "name": "tool_call", "text": "ok"})
	if buf.criticalCallInFlight() {
		t.Fatal("a read call is not a write; none is in flight once the write returned")
	}
}

func TestSteerMailbox_StopAcceptingRefusesInjection(t *testing.T) {
	t.Parallel()

	// No store: a stopping mailbox must refuse before it ever writes.
	m := newSteerMailbox(nil, "a@x.com", "c1", "t1", nil)
	m.offer(context.Background(), "row-1", "use 13", "", true)
	m.stopAccepting()
	if _, ok := m.Poll(); ok {
		t.Fatal("a pending offer is dropped once the turn stops taking steers")
	}
	if err := m.Acknowledge(context.Background(), "row-1"); err == nil {
		t.Fatal("a stopping turn refuses to inject a steer it already polled")
	}
}

func TestSendNow_DoesNotStopATurnThatAlreadyTookTheRow(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "erin@x.com")
	const user = "erin@x.com"
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	s.agent = eng

	go postChatJSON(t, s, user, map[string]any{"message": "long report", "conversation_id": conv.ID})
	<-eng.started

	w := postChatJSON(t, s, user, map[string]any{"message": "also add Q4", "conversation_id": conv.ID, "mode": "queue", "input_id": "q-inj"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("queue submit: %d %s", w.Code, w.Body.String())
	}
	rowID := queuedRowID(t, s, user, conv.ID, "q-inj")
	entry, ok := s.getInflight(conv.ID)
	if !ok {
		t.Fatal("no running turn")
	}
	// The turn takes the row in before Send now acts.
	if ok, err := s.store.MarkInputInjected(t.Context(), rowID, entry.turnID); err != nil || !ok {
		t.Fatalf("inject: %v %v", ok, err)
	}
	if got := s.interruptForSendNow(t.Context(), user, conv.ID, rowID, entry); got != sendNowNoInterrupt {
		t.Fatalf("interrupt = %q, want %q: the turn is answering the row", got, sendNowNoInterrupt)
	}
	time.Sleep(30 * time.Millisecond)
	if eng.cancelled.Load() != 0 {
		t.Fatal("the turn that took the row in was stopped")
	}
	// The turn keeps running, so it takes steers again.
	entry.steer.offer(context.Background(), "later", "one more thing", "", true)
	if _, ok := entry.steer.Poll(); !ok {
		t.Fatal("a turn Send now left running takes steers again")
	}
	eng.release <- struct{}{}
}

func TestCriticalCallInFlight_TrustsTheEnginesStamp(t *testing.T) {
	t.Parallel()

	buf := newTurnBuffer("c1", "t1")
	// A connector write marked critical for this run only: not in any global
	// suffix list, stamped by the engine.
	buf.Emit("tool.call", map[string]any{"id": "w1", "name": "mcp_custom_write_floor", "input": `{}`, "critical": true})
	if !buf.criticalCallInFlight() {
		t.Fatal("a call the engine stamped critical is in flight")
	}
	buf.Emit("tool.result", map[string]any{"id": "w1", "name": "mcp_custom_write_floor", "text": "ok"})
	buf.Emit("tool.call", map[string]any{"id": "r1", "name": "mcp_custom_read", "input": `{}`, "critical": false})
	if buf.criticalCallInFlight() {
		t.Fatal("a call stamped non-critical is not a write")
	}
}

func TestCancelUnlessCriticalCall_NeverCancelsDuringAWrite(t *testing.T) {
	t.Parallel()

	buf := newTurnBuffer("c1", "t1")
	var cancelled atomic.Int32
	cancel := func() { cancelled.Add(1) }

	buf.Emit("tool.call", map[string]any{"id": "w1", "name": "x", "input": `{}`, "critical": true})
	if buf.cancelUnlessCriticalCall(cancel) || cancelled.Load() != 0 {
		t.Fatal("the turn was cancelled while its write was running")
	}
	buf.Emit("tool.result", map[string]any{"id": "w1", "name": "x", "text": "ok"})
	if !buf.cancelUnlessCriticalCall(cancel) || cancelled.Load() != 1 {
		t.Fatal("with no write running the turn is cancelled")
	}
}

func TestSteerMailbox_ResumesWhenNoSendNowHoldsTheTurn(t *testing.T) {
	t.Parallel()

	m := newSteerMailbox(nil, "a@x.com", "c1", "t1", nil)
	m.stopAccepting() // Send now A
	m.stopAccepting() // Send now B
	m.resumeAccepting()
	m.offer(context.Background(), "row-2", "fix the date", "", true)
	if _, ok := m.Poll(); ok {
		t.Fatal("B still holds the turn: no steer is taken")
	}
	m.resumeAccepting()
	// The row offered while the turn was held is still waiting (still
	// queued): with no Send now holding the turn, it is taken now.
	if msg, ok := m.Poll(); !ok || msg.ID != "row-2" {
		t.Fatalf("with no Send now holding the turn, steering resumes: %v %v", msg, ok)
	}
}
