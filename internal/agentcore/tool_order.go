package agentcore

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/mcp"
)

// Ordered parallel dispatch (docs/TOOL-ORDERING.md).
//
// Fantasy runs a step's Parallel tools on goroutines, but it does not make a
// later serial tool wait for them: a parallel read followed by run_python can
// overlap it, and if tool_call were simply marked Parallel, two writes through
// it could swap places. toolOrder puts the missing order back. Every call of
// a step takes a ticket in the order the model made it (OnToolCall, which
// fantasy fires for the whole step before it dispatches anything), and the
// outermost dispatch wrapper waits its turn before the tool starts:
//
//   - a parallel-safe call waits for the earlier UNSAFE calls only, so a run
//     of reads overlaps;
//   - an unsafe call waits for EVERY earlier call, and every later call waits
//     for it.
//
// It cannot deadlock on fantasy's five-worker cap: fantasy dispatches in
// ticket order, so the lowest unfinished ticket always has its worker, and
// that ticket has nothing left to wait for.
type toolOrder struct {
	// safe decides a call's side. nil means nothing is safe.
	safe func(name, input string) bool

	mu      sync.Mutex
	tickets []*toolTicket
}

// toolTicket is one call's place in its step. The mutable fields are guarded
// by toolOrder.mu.
type toolTicket struct {
	id, name, input string
	safe            bool
	issued          time.Time
	claimed         bool // its dispatch began
	answered        bool // its result was reported
	released        bool
	done            chan struct{} // closed when released
}

// issue gives the next ticket to a call. Calls that never reach a tool's Run
// (an invalid call, one the provider executed itself) must not take one: they
// would hold back everything behind them until their result arrives.
func (o *toolOrder) issue(call fantasy.ToolCallContent) {
	if o == nil || call.Invalid || call.ProviderExecuted {
		return
	}
	t := &toolTicket{
		id: call.ToolCallID, name: call.ToolName, input: call.Input,
		safe:   o.safe != nil && o.safe(call.ToolName, call.Input),
		issued: time.Now(), done: make(chan struct{}),
	}
	o.mu.Lock()
	o.tickets = append(o.tickets, t)
	o.mu.Unlock()
}

// claim finds the ticket of the call being dispatched and the tickets it has
// to wait for. The name and input are part of the match because a provider
// may reuse or omit call ids; two calls equal in all three are
// interchangeable, and are matched first come, first served.
func (o *toolOrder) claim(call fantasy.ToolCall) (*toolTicket, []*toolTicket) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, t := range o.tickets {
		if t.claimed || t.released || t.id != call.ID || t.name != call.Name || t.input != call.Input {
			continue
		}
		t.claimed = true
		var before []*toolTicket
		for _, e := range o.tickets[:i] {
			if !e.released && (!t.safe || !e.safe) {
				before = append(before, e)
			}
		}
		return t, before
	}
	return nil, nil
}

func (o *toolOrder) releaseLocked(t *toolTicket) {
	if !t.released {
		t.released = true
		close(t.done)
	}
}

func (o *toolOrder) release(t *toolTicket) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.releaseLocked(t)
}

// noteResult is the backstop for a ticket whose call was answered without its
// tool ever running, which no dispatch wrapper would release.
func (o *toolOrder) noteResult(id, name string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var unclaimed *toolTicket
	for _, t := range o.tickets {
		if t.answered || t.id != id || t.name != name {
			continue
		}
		if t.claimed {
			t.answered = true // released by its dispatch
			return
		}
		if unclaimed == nil {
			unclaimed = t
		}
	}
	if unclaimed != nil {
		unclaimed.answered = true
		o.releaseLocked(unclaimed)
	}
}

// reset ends a step: its calls are done, or were never dispatched (fantasy
// dispatches only when the completion finished with tool calls).
func (o *toolOrder) reset() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, t := range o.tickets {
		o.releaseLocked(t)
	}
	o.tickets = nil
}

type (
	toolOrderKey     struct{}
	toolOrderHeldKey struct{}
)

func withToolOrder(ctx context.Context, o *toolOrder) context.Context {
	return context.WithValue(ctx, toolOrderKey{}, o)
}

// awaitToolTurn blocks until call may start, and returns the context to run
// it under and the release its dispatch must defer (deferred, so a panicking
// tool frees its place too). waited is the time from the call's ticket to its
// start.
//
// A call whose context ends while it waits stops waiting and goes on to its
// tool wrapper, whose first gate refuses it as not run (refuseAfterRunEnded):
// it touches nothing, so it needs no place in the order.
//
// The tool_call bridge dispatches its inner tool under the ticket it already
// holds: the marker on ctx names the dispatcher, so only a nested dispatch of
// the SAME step skips the wait.
func awaitToolTurn(ctx context.Context, call fantasy.ToolCall) (_ context.Context, waited time.Duration, release func()) {
	o, _ := ctx.Value(toolOrderKey{}).(*toolOrder)
	if o == nil {
		return ctx, 0, func() {}
	}
	if held, _ := ctx.Value(toolOrderHeldKey{}).(*toolOrder); held == o {
		return ctx, 0, func() {}
	}
	t, before := o.claim(call)
	if t == nil {
		return ctx, 0, func() {}
	}
	for _, e := range before {
		select {
		case <-e.done:
			continue
		case <-ctx.Done():
		}
		break
	}
	return context.WithValue(ctx, toolOrderHeldKey{}, o), time.Since(t.issued), func() { o.release(t) }
}

// parallelSafe reports whether a call may overlap other parallel-safe calls:
// the tool it really runs must say so (agent_policy.parallel_safe_tools for an
// MCP tool, the Parallel flag of a native one), and must be neither critical
// nor able to stop at an approval. Anything that does not resolve to a known
// tool is unsafe.
func (o *outOfRoster) parallelSafe(orch *orchestrationState, name, input string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	parallel, registry := o.roster.parallel[name], o.roster.registry
	o.mu.Unlock()
	if name == toolNameToolCall && registry != nil {
		var p bridgeCallParams
		if json.Unmarshal([]byte(input), &p) != nil {
			return false
		}
		target, tool, _ := registry.resolve(strings.TrimSpace(p.Name), string(p.Arguments))
		if tool == nil || registry.critical[target] {
			return false
		}
		name, input, parallel = target, string(p.Arguments), tool.Info().Parallel
	}
	return parallel && !orch.isRunCriticalTool(name) && !isEmailTool(name) &&
		!AutonomousBlocked(name) && !IsAutonomousHardBlocked(name, input)
}

// parallelToolNames is the subset of a roster fantasy may run in parallel.
func parallelToolNames(tools []fantasy.AgentTool) map[string]bool {
	out := map[string]bool{}
	for _, t := range tools {
		if info := t.Info(); info.Parallel {
			out[info.Name] = true
		}
	}
	return out
}

// withToolQueueWait reports the time call spends waiting its turn on its MCP
// server to the round's sink, on top of the ordering wait.
func withToolQueueWait(ctx context.Context, callID string) context.Context {
	s, ok := ctx.Value(toolTimingKey{}).(*streamSink)
	if !ok {
		return ctx
	}
	return mcp.WithQueueWait(ctx, func(d time.Duration) { s.noteToolQueueWait(callID, d) })
}
