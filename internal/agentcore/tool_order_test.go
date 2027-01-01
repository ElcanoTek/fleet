package agentcore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/mcp"
)

type orderCall struct{ id, name, input string }

// orderModel makes calls in one step, then finishes with text.
func orderModel(calls []orderCall) *mockModel {
	var streams atomic.Int32
	return &mockModel{streamFunc: func(context.Context, fantasy.Call) (fantasy.StreamResponse, error) {
		first := streams.Add(1) == 1
		return func(yield func(fantasy.StreamPart) bool) {
			if !first {
				_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, Delta: "done"}) &&
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				return
			}
			for _, c := range calls {
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: c.id, ToolCallName: c.name, ToolCallInput: c.input}) {
					return
				}
			}
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls})
		}, nil
	}}
}

// orderLog records when each call was inside its tool.
type orderLog struct {
	mu     sync.Mutex
	events []string
	inside int
	peak   int
	grew   chan struct{} // closed and replaced whenever inside grows
}

func newOrderLog() *orderLog { return &orderLog{grew: make(chan struct{})} }

// run logs one call. overlap > 1 makes it wait until that many calls are
// inside at once, so a test of overlap never depends on a sleep.
func (l *orderLog) run(t *testing.T, name string, overlap int) {
	l.mu.Lock()
	l.events = append(l.events, "+"+name)
	l.inside++
	l.peak = max(l.peak, l.inside)
	close(l.grew)
	l.grew = make(chan struct{})
	for deadline := time.After(10 * time.Second); l.peak < overlap; {
		grew := l.grew
		l.mu.Unlock()
		select {
		case <-grew:
		case <-deadline:
			t.Errorf("%s: %d calls never overlapped", name, overlap)
			overlap = 0
		}
		l.mu.Lock()
	}
	l.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, "-"+name)
	l.inside--
	if l.inside == 0 {
		l.peak = 0
	}
}

func (l *orderLog) index(t *testing.T, event string) int {
	t.Helper()
	i := slices.Index(l.events, event)
	if i < 0 {
		t.Fatalf("no %q in %v", event, l.events)
	}
	return i
}

// before fails unless every call in first ended before every call in then
// started.
func (l *orderLog) before(t *testing.T, first, then []string) {
	t.Helper()
	for _, a := range first {
		for _, b := range then {
			if l.index(t, "-"+a) > l.index(t, "+"+b) {
				t.Errorf("%s started before %s ended: %v", b, a, l.events)
			}
		}
	}
}

type orderBroker struct {
	t   *testing.T
	log *orderLog
}

func (b orderBroker) CallMCP(_ context.Context, _, tool string, args map[string]any) (string, bool, error) {
	overlap := 1
	if strings.HasPrefix(tool, "read") {
		overlap = 2
	}
	b.log.run(b.t, args["n"].(string), overlap)
	return "ok", false, nil
}

func runOrdered(t *testing.T, calls []orderCall, native []fantasy.AgentTool, deps Deps) *toolResultObserver {
	t.Helper()
	obs := &toolResultObserver{}
	deps.Input = stubInput{system: "sys", user: "go", label: "order"}
	deps.Observer, deps.Policy, deps.Model = obs, passPolicy{}, orderModel(calls)
	done := make(chan error, 1)
	go func() {
		_, err := Run(context.Background(), ModeInteractive, RunConfig{ConversationID: "conv-order", NativeTools: native}, deps)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the step deadlocked")
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.results) != len(calls) {
		t.Fatalf("got %d results for %d calls", len(obs.results), len(calls))
	}
	return obs
}

// TestToolCall_ReadsOverlapWritesKeepOrder is the point of the dispatcher:
// deferred reads overlap, a deferred write overlaps nothing, and writes run in
// the order the model made them. It also checks the timing the ledger is
// built from shows exactly that.
func TestToolCall_ReadsOverlapWritesKeepOrder(t *testing.T) {
	ConfigureAgentPolicy(AgentPolicy{ParallelSafeTools: []string{"mcp_srv_read_row"}})
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	SetToolDisclosureThreshold(1)
	t.Cleanup(func() { SetToolDisclosureThreshold(0) })

	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "string"}}}
	catalog := []mcp.ServerTool{
		{ServerName: "srv", Tool: mcp.Tool{Name: "read_row", InputSchema: schema}},
		{ServerName: "srv", Tool: mcp.Tool{Name: "write_row", InputSchema: schema}},
		{ServerName: "srv", Tool: mcp.Tool{Name: "other", InputSchema: schema}},
	}
	calls := make([]orderCall, 0, 6)
	for _, n := range []string{"r1", "r2", "w1", "w2", "r3", "r4"} {
		tool := "mcp_srv_read_row"
		if n[0] == 'w' {
			tool = "mcp_srv_write_row"
		}
		calls = append(calls, orderCall{n, "tool_call", fmt.Sprintf(`{"name":%q,"arguments":{"n":%q}}`, tool, n)})
	}
	log := newOrderLog()
	obs := runOrdered(t, calls, discNative(1), Deps{MCPBroker: orderBroker{t, log}, MCPCatalog: catalog})

	log.before(t, []string{"r1", "r2"}, []string{"w1"})
	log.before(t, []string{"w1"}, []string{"w2"})
	log.before(t, []string{"w2"}, []string{"r3", "r4"})

	type span struct{ start, end, wait int64 }
	spans := map[string]span{}
	for _, r := range obs.results {
		id := r[evtFieldID].(string)
		start := r[evtFieldStartedAtMS].(int64)
		wait, _ := r[evtFieldQueueWaitMS].(int64)
		spans[id] = span{start, start + r[evtFieldDurationMS].(int64), wait}
		want := "mcp_srv_read_row"
		if id[0] == 'w' {
			want = "mcp_srv_write_row"
		}
		if r[evtFieldInnerToolName] != want {
			t.Errorf("%s inner tool = %v, want %s", id, r[evtFieldInnerToolName], want)
		}
	}
	if a, b := spans["r1"], spans["r2"]; a.start > b.end || b.start > a.end {
		t.Errorf("r1 %+v and r2 %+v overlapped, but their timing does not", a, b)
	}
	// Starts only: a call's end is stamped after it has let the next one go, so
	// on a busy machine it can read later than the next start. Every call runs
	// for 5 ms or more; milliseconds are truncated, so allow one of slack.
	if spans["w1"].start < spans["r1"].start+4 || spans["w1"].start < spans["r2"].start+4 || spans["w2"].start < spans["w1"].start+4 {
		t.Errorf("timing shows a write overlapping an earlier call: %+v", spans)
	}
	if spans["w2"].wait < 5 || spans["r3"].wait < spans["w2"].wait {
		t.Errorf("queue waits do not show the ordering: %+v", spans)
	}
}

func orderTool(t *testing.T, log *orderLog, name string, parallel bool, overlap int) fantasy.AgentTool {
	run := func(_ context.Context, _ panicTestInput, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
		log.run(t, call.ID, overlap)
		return fantasy.NewTextResponse("ok"), nil
	}
	if parallel {
		return fantasy.NewParallelAgentTool(name, name, run)
	}
	return fantasy.NewAgentTool(name, name, run)
}

// TestToolOrder_LargeBatchWithAnUnsafeCallInTheMiddle runs more parallel calls
// than fantasy has workers on both sides of a serial one, an unknown tool, an
// id used twice, and a serial call that panics.
func TestToolOrder_LargeBatchWithAnUnsafeCallInTheMiddle(t *testing.T) {
	capturePanicEvents(t)
	log := newOrderLog()
	calls := make([]orderCall, 0, 30)
	first, last := make([]string, 0, 12), make([]string, 0, 12)
	for i := range 12 {
		id := fmt.Sprintf("a%d", i)
		first = append(first, id)
		calls = append(calls, orderCall{id, "read", "{}"})
	}
	calls = append(calls,
		orderCall{"w1", "write", "{}"},
		orderCall{"ghost", "no_such_tool", "{}"},
		orderCall{"boom", "boom", "{}"},
		orderCall{"twin", "read", "{}"}, orderCall{"twin", "read", "{}"},
		orderCall{"w2", "write", "{}"})
	for i := range 12 {
		id := fmt.Sprintf("b%d", i)
		last = append(last, id)
		calls = append(calls, orderCall{id, "read", "{}"})
	}
	runOrdered(t, calls, []fantasy.AgentTool{
		orderTool(t, log, "read", true, 2), orderTool(t, log, "write", false, 1),
		newPanickingTool("boom", "raw panic"),
	}, Deps{})
	log.before(t, first, []string{"w1"})
	log.before(t, []string{"w1"}, []string{"twin", "w2"})
	log.before(t, []string{"twin", "w2"}, last)
}

func issueAll(o *toolOrder, names ...string) {
	for _, n := range names {
		o.issue(fantasy.ToolCallContent{ToolCallID: n, ToolName: n})
	}
}

func safeByPrefix(name, _ string) bool { return strings.HasPrefix(name, "r") }

// TestToolOrder_CancelledWhileQueued checks a queued call stops waiting when
// its context ends, and that giving up frees the calls behind it.
func TestToolOrder_CancelledWhileQueued(t *testing.T) {
	o := &toolOrder{safe: safeByPrefix}
	issueAll(o, "w1", "w2", "r3")
	base := withToolOrder(context.Background(), o)
	_, _, release1 := awaitToolTurn(base, fantasy.ToolCall{ID: "w1", Name: "w1"})

	cancelled, cancel := context.WithCancel(base)
	gaveUp := make(chan struct{})
	go func() {
		defer close(gaveUp)
		ctx, _, release := awaitToolTurn(cancelled, fantasy.ToolCall{ID: "w2", Name: "w2"})
		defer release()
		if ctx.Err() == nil {
			t.Error("w2 ran while w1 was still running")
		}
	}()
	admitted := make(chan struct{})
	go func() {
		defer close(admitted)
		_, _, release := awaitToolTurn(base, fantasy.ToolCall{ID: "r3", Name: "r3"})
		release()
	}()
	cancel()
	<-gaveUp
	select {
	case <-admitted:
		t.Fatal("r3 started although w1 is still running")
	case <-time.After(30 * time.Millisecond):
	}
	release1()
	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("r3 is stuck behind a cancelled call")
	}
}

// TestToolOrder_Tickets covers the calls that hold no place: invalid and
// provider-executed ones, and a call answered without its tool running; and
// that a nested dispatch under a held ticket does not wait for itself.
func TestToolOrder_Tickets(t *testing.T) {
	o := &toolOrder{safe: safeByPrefix}
	o.issue(fantasy.ToolCallContent{ToolName: "w-invalid", Invalid: true})
	o.issue(fantasy.ToolCallContent{ToolName: "w-provider", ProviderExecuted: true})
	issueAll(o, "w-answered", "w1")
	o.noteResult("w-answered", "w-answered")

	ctx, cancel := context.WithTimeout(withToolOrder(context.Background(), o), 5*time.Second)
	defer cancel()
	held, _, release := awaitToolTurn(ctx, fantasy.ToolCall{ID: "w1", Name: "w1"})
	if _, waited, _ := awaitToolTurn(held, fantasy.ToolCall{ID: "w1", Name: "inner"}); waited != 0 {
		t.Error("a nested dispatch waited")
	}
	if ctx.Err() != nil {
		t.Fatal("w1 waited for a call that never ran")
	}
	release()
	o.noteResult("w1", "w1")
	o.reset()
	if len(o.tickets) != 0 {
		t.Errorf("reset left %d tickets", len(o.tickets))
	}
}

// TestParallelSafe_ResolvesTheInnerTool pins who may overlap: only a call
// whose real tool is declared parallel-safe, and never a critical, approval
// or email tool, or one that does not resolve.
func TestParallelSafe_ResolvesTheInnerTool(t *testing.T) {
	names := []string{"read", "delete_deal", "send_email", "hard_stop", "write"}
	safe := []string{"mcp_srv_read", "mcp_srv_delete_deal", "mcp_srv_send_email", "mcp_srv_hard_stop"}
	ConfigureAgentPolicy(AgentPolicy{
		ParallelSafeTools:             safe,
		CriticalToolSuffixes:          []string{"delete_deal", "hard_stop"},
		CriticalToolAutonomousBlocked: []string{"hard_stop"},
	})
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })

	reg := &deferredToolRegistry{byName: map[string]fantasy.AgentTool{}, native: map[string]fantasy.AgentTool{}, critical: map[string]bool{}}
	log := newOrderLog()
	for _, n := range names {
		name := "mcp_srv_" + n
		reg.byName[name] = orderTool(t, log, name, isParallelSafeTool(name), 1)
	}
	reg.native["view_file"] = orderTool(t, log, "view_file", true, 1)
	reg.native["run_python"] = orderTool(t, log, "run_python", false, 1)
	o := &outOfRoster{roster: toolRoster{registry: reg, parallel: map[string]bool{"view_file": true, "tool_call": true}}}
	orch := newOrchestrationState(nil)

	for input, want := range map[string]bool{
		`{"name":"mcp_srv_read","arguments":{}}`:        true,
		`{"name":" read ","arguments":{}}`:              true, // resolved by suffix, as the bridge does
		`{"name":"view_file","arguments":{}}`:           true,
		`{"name":"run_python","arguments":{}}`:          false,
		`{"name":"mcp_srv_write","arguments":{}}`:       false,
		`{"name":"mcp_srv_delete_deal","arguments":{}}`: false,
		`{"name":"mcp_srv_send_email","arguments":{}}`:  false,
		`{"name":"mcp_srv_hard_stop","arguments":{}}`:   false,
		`{"name":"mcp_srv_unknown","arguments":{}}`:     false,
		`{"arguments":{}}`:                              false,
		`not json`:                                      false,
	} {
		if got := o.parallelSafe(orch, "tool_call", input); got != want {
			t.Errorf("tool_call %s: safe = %v, want %v", input, got, want)
		}
	}
	if !o.parallelSafe(orch, "view_file", "{}") || o.parallelSafe(orch, "run_python", "{}") {
		t.Error("a direct call must follow the tool's own Parallel flag")
	}
	// Critical by its catalog entry alone, not by name.
	reg.critical["mcp_srv_read"] = true
	if o.parallelSafe(orch, "tool_call", `{"name":"mcp_srv_read","arguments":{}}`) {
		t.Error("a catalog-critical tool was called parallel-safe")
	}
}
