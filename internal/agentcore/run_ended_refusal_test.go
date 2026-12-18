package agentcore

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/ElcanoTek/fleet/internal/tools"
)

// A run whose context has ended dispatches none of its step's remaining tool
// calls: each gets the NotRunRefusal result instead, flagged not run, before
// any hook, policy gate, journal write or handler sees it
// (runGovernedToolCall). Fantasy runs every call of a step without consulting
// the context and only checks it once the step is done, so before this a Stop
// mid-step still ran the calls after the one in flight. Those that reach the
// sandbox or an MCP server fail on the cancelled context; in-process ones
// (sleep, memory, notes, task tracker, …) did their work. A scheduled run's
// own park ends its context the same way (the runner's wake handler cancels
// the claim).

type notRunTestInput struct{}

type watchInput struct {
	N int `json:"n"`
}

type stepCall struct{ name, input string }

// oneStepModel streams one step that calls each tool in order (ids call-1,
// call-2, …) and finishes with FinishReasonToolCalls, then a plain stop on any
// later stream.
func oneStepModel(calls ...stepCall) *mockModel {
	var streams atomic.Int32
	return &mockModel{streamFunc: func(context.Context, fantasy.Call) (fantasy.StreamResponse, error) {
		n := streams.Add(1)
		return func(yield func(fantasy.StreamPart) bool) {
			if n == 1 {
				for i, c := range calls {
					input := c.input
					if input == "" {
						input = "{}"
					}
					if !yield(fantasy.StreamPart{
						Type:          fantasy.StreamPartTypeToolCall,
						ID:            callID(i),
						ToolCallName:  c.name,
						ToolCallInput: input,
					}) {
						return
					}
				}
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls,
					Usage: fantasy.Usage{InputTokens: 100, OutputTokens: 10}})
				return
			}
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
		}, nil
	}}
}

func callID(i int) string { return "call-" + string(rune('1'+i)) }

// spyPolicy records which calls the wrapped policy was asked about.
type spyPolicy struct {
	inner    Policy
	mu       sync.Mutex
	before   []string
	recorded []string
}

func (p *spyPolicy) BeforeToolCall(name, id, input string) (bool, string) {
	p.mu.Lock()
	p.before = append(p.before, id)
	p.mu.Unlock()
	return p.inner.BeforeToolCall(name, id, input)
}

func (p *spyPolicy) RecordToolResult(name, input, result string, ok bool) {
	p.mu.Lock()
	p.recorded = append(p.recorded, name)
	p.mu.Unlock()
	p.inner.RecordToolResult(name, input, result, ok)
}
func (p *spyPolicy) CanFinish(round int) (bool, []string) { return p.inner.CanFinish(round) }
func (p *spyPolicy) Unwrap() Policy                       { return p.inner }

func (p *spyPolicy) seen() (before, recorded []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.before), slices.Clone(p.recorded)
}

// spyJournal records the call ids the turn journal was written for.
type spyJournal struct {
	mu                sync.Mutex
	intents, outcomes []string
}

func (j *spyJournal) ToolIntent(_ context.Context, callID, _, _ string) error {
	j.mu.Lock()
	j.intents = append(j.intents, callID)
	j.mu.Unlock()
	return nil
}

func (j *spyJournal) ToolOutcome(_ context.Context, callID, _, _ string, _ bool) error {
	j.mu.Lock()
	j.outcomes = append(j.outcomes, callID)
	j.mu.Unlock()
	return nil
}

func (j *spyJournal) seen() (intents, outcomes []string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.intents), slices.Clone(j.outcomes)
}

// resultFrames keeps every tool.result frame the run streamed, by call id.
type resultFrames struct {
	mu     sync.Mutex
	frames map[string][]map[string]any
}

func (o *resultFrames) Observe(eventType string, payload map[string]any) {
	if eventType != "tool.result" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.frames == nil {
		o.frames = map[string][]map[string]any{}
	}
	id, _ := payload[evtFieldID].(string)
	o.frames[id] = append(o.frames[id], payload)
}

func (o *resultFrames) of(id string) []map[string]any {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.frames[id])
}

// assertPairedResults checks every call of the run's transcript has exactly
// one result, and that each id in notRun got the not-run refusal, flagged not
// run: in the transcript, on the stream and, for a scheduled run, in the
// session log. Every other result carries no not-run flag.
func assertPairedResults(t *testing.T, res Result, frames *resultFrames, session *LogSession, notRun ...string) {
	t.Helper()
	results := map[string][]RunEntry{}
	var called []string
	for _, e := range res.Entries {
		switch e.Type {
		case "tool_call":
			called = append(called, e.ToolCallID)
		case "tool_result":
			results[e.ToolCallID] = append(results[e.ToolCallID], e)
		}
	}
	for _, id := range called {
		if n := len(results[id]); n != 1 {
			t.Errorf("%s has %d results in the transcript, want exactly 1", id, n)
		}
	}
	var logged map[string][]LogMessage
	if session != nil {
		logged = map[string][]LogMessage{}
		for _, m := range session.SnapshotMessages() {
			if m.ToolCallID != nil && m.Role == roleTool {
				logged[*m.ToolCallID] = append(logged[*m.ToolCallID], m)
			}
		}
	}
	for _, id := range called {
		if slices.Contains(notRun, id) {
			continue
		}
		if got := results[id]; len(got) == 1 && got[0].NotRun {
			t.Errorf("%s ran, but its result is flagged not run", id)
		}
		for _, f := range frames.of(id) {
			if _, ok := f[evtFieldNotRun]; ok {
				t.Errorf("%s ran, but its tool.result frame carries not_run: %v", id, f)
			}
		}
		for _, m := range logged[id] {
			if m.NotRun {
				t.Errorf("%s ran, but its session-log result is flagged not run", id)
			}
		}
	}
	for _, id := range notRun {
		if !slices.Contains(called, id) {
			t.Errorf("%s is missing from the transcript's tool calls %v", id, called)
			continue
		}
		if got := results[id]; len(got) == 1 && (got[0].Text != NotRunRefusal || !got[0].IsErr || !got[0].NotRun) {
			t.Errorf("%s result = %q (is_err %v, not_run %v), want the not-run refusal as an error result flagged not run",
				id, got[0].Text, got[0].IsErr, got[0].NotRun)
		}
		got := frames.of(id)
		if len(got) != 1 || got[0][evtFieldText] != NotRunRefusal || got[0][evtFieldIsErr] != true || got[0][evtFieldNotRun] != true {
			t.Errorf("%s tool.result frames = %v, want one not-run refusal with is_err and not_run", id, got)
		}
		if session != nil {
			if got := logged[id]; len(got) != 1 || got[0].Content != NotRunRefusal || !got[0].IsError || !got[0].NotRun {
				t.Errorf("%s session-log results = %+v, want one not-run refusal marked as an error and not run", id, got)
			}
		}
	}
}

// TestAStoppedRunRunsNoMoreOfItsStepsToolCalls: the step calls three tools and
// the run is stopped while the first one runs. The other two never reach
// their handler, the policy or the journal, and each still gets a result.
func TestAStoppedRunRunsNoMoreOfItsStepsToolCalls(t *testing.T) {
	for _, mode := range []Mode{ModeInteractive, ModeScheduled} {
		t.Run(mode.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stop := fantasy.NewAgentTool("stop_tool", "stops the run while it runs",
				func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					cancel() // the Stop lands while this call runs
					return fantasy.NewTextResponse("first call done"), nil
				})
			var ran atomic.Int32
			write := func(name string) fantasy.AgentTool {
				return fantasy.NewAgentTool(name, "an in-process write that ignores its context",
					func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
						ran.Add(1)
						return fantasy.NewTextResponse("written"), nil
					})
			}
			session := NewLogSession()
			var inner Policy = NewInteractivePolicy(0, 0, nil, nil)
			if mode == ModeScheduled {
				inner = NewScheduledPolicy(session, 0, 0)
			}
			policy := &spyPolicy{inner: inner}
			journal := &spyJournal{}
			frames := &resultFrames{}
			res, err := Run(ctx, mode, RunConfig{NativeTools: []fantasy.AgentTool{stop, write("write_a"), write("write_b")}}, Deps{
				Input:       stubInput{system: "sys", user: "do three things", label: "stop-mid-step"},
				Policy:      policy,
				Model:       oneStepModel(stepCall{name: "stop_tool"}, stepCall{name: "write_a"}, stepCall{name: "write_b"}),
				LogSession:  session,
				Observer:    frames,
				TurnJournal: journal,
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !res.Cancelled {
				t.Fatal("Result.Cancelled = false, want a cancelled run")
			}
			if n := ran.Load(); n != 0 {
				t.Errorf("%d tool call(s) after the stop ran their handler, want none", n)
			}
			var log *LogSession
			if mode == ModeScheduled {
				log = session
			}
			assertPairedResults(t, res, frames, log, "call-2", "call-3")
			if got := frames.of("call-1"); len(got) != 1 || got[0][evtFieldText] != "first call done" {
				t.Errorf("the call the stop landed in: tool.result frames = %v, want its own result", got)
			}
			// Not run means never seen: no admission, no result record, no
			// journal intent or outcome for the refused calls.
			before, recorded := policy.seen()
			if !slices.Equal(before, []string{"call-1"}) || !slices.Equal(recorded, []string{"stop_tool"}) {
				t.Errorf("policy saw before=%v recorded=%v, want only the first call", before, recorded)
			}
			intents, outcomes := journal.seen()
			if !slices.Equal(intents, []string{"call-1"}) || !slices.Equal(outcomes, []string{"call-1"}) {
				t.Errorf("journal intents=%v outcomes=%v, want only the first call", intents, outcomes)
			}
		})
	}
}

// TestAStoppedRunRunsNoMoreParallelToolCalls covers fantasy's parallel
// dispatch, where each call of a tool marked parallel (a bundle's
// parallel_safe_tools) runs in a goroutine of its own, at most five at once.
func TestAStoppedRunRunsNoMoreParallelToolCalls(t *testing.T) {
	t.Run("dispatched after a sequential call stopped the run", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := fantasy.NewAgentTool("stop_tool", "stops the run while it runs",
			func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
				cancel()
				return fantasy.NewTextResponse("first call done"), nil
			})
		var ran atomic.Int32
		read := func(name string) fantasy.AgentTool {
			return fantasy.NewParallelAgentTool(name, "a parallel-safe read",
				func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					ran.Add(1)
					return fantasy.NewTextResponse("read"), nil
				})
		}
		frames := &resultFrames{}
		res, err := Run(ctx, ModeInteractive, RunConfig{NativeTools: []fantasy.AgentTool{stop, read("read_a"), read("read_b")}}, Deps{
			Input:    stubInput{system: "sys", user: "read twice", label: "stop-before-parallel"},
			Policy:   NewInteractivePolicy(0, 0, nil, nil),
			Model:    oneStepModel(stepCall{name: "stop_tool"}, stepCall{name: "read_a"}, stepCall{name: "read_b"}),
			Observer: frames,
		})
		if err != nil || !res.Cancelled {
			t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
		}
		if n := ran.Load(); n != 0 {
			t.Errorf("%d parallel call(s) after the stop ran their handler, want none", n)
		}
		assertPairedResults(t, res, frames, nil, "call-2", "call-3")
	})

	t.Run("waiting for a parallel slot when the run stopped", func(t *testing.T) {
		// Fantasy runs at most five parallel calls at once (processStepStream's
		// parallelSem): the sixth waits for a slot, which the first five hold
		// until the stop ends them.
		const slots = 5
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan string, slots+1)
		block := fantasy.NewParallelAgentTool("watch", "runs until the run is stopped",
			func(ctx context.Context, _ watchInput, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
				started <- call.ID
				<-ctx.Done()
				return fantasy.NewTextResponse("watched until the stop"), nil
			})
		var timedOut atomic.Bool
		go func() {
			defer cancel()
			for range slots {
				select {
				case <-started:
				case <-time.After(10 * time.Second):
					timedOut.Store(true)
					return
				}
			}
		}()
		// Distinct inputs, so the policy's repeat guard leaves them alone.
		calls := make([]stepCall, slots+1)
		for i := range calls {
			calls[i] = stepCall{name: "watch", input: fmt.Sprintf(`{"n":%d}`, i)}
		}
		frames := &resultFrames{}
		res, err := Run(ctx, ModeInteractive, RunConfig{NativeTools: []fantasy.AgentTool{block}}, Deps{
			Input:    stubInput{system: "sys", user: "watch six things", label: "stop-parallel-slot"},
			Policy:   NewInteractivePolicy(0, 0, nil, nil),
			Model:    oneStepModel(calls...),
			Observer: frames,
		})
		if err != nil || !res.Cancelled {
			t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
		}
		if timedOut.Load() {
			t.Fatalf("fewer than %d parallel calls ran at once; this case needs fantasy's slot limit", slots)
		}
		if n := len(started); n != 0 {
			t.Errorf("%d more call(s) started after the stop (the last %q), want none", n, <-started)
		}
		assertPairedResults(t, res, frames, nil, callID(slots))
	})
}

// TestAStoppedScheduledRunDoesNotPark is the in-process case docs/SELF-WAKE.md
// names: sleep records its park without consulting the run's context, so a
// sleep after a Stop in the same step used to reach the runner's wake handler.
func TestAStoppedScheduledRunDoesNotPark(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var parks atomic.Int32
	ctx = tools.WithWakeHandler(ctx, func(tools.WakeSpec) error {
		parks.Add(1)
		return nil
	})
	stop := fantasy.NewAgentTool("stop_tool", "stops the run while it runs",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			return fantasy.NewTextResponse("first call done"), nil
		})
	session := NewLogSession()
	frames := &resultFrames{}
	res, err := Run(ctx, ModeScheduled, RunConfig{NativeTools: []fantasy.AgentTool{stop, tools.NewSleepTool(time.Now)}}, Deps{
		Input:      stubInput{system: "sys", user: "check, then sleep", label: "stop-then-sleep"},
		Policy:     NewScheduledPolicy(session, 0, 0),
		Model:      oneStepModel(stepCall{name: "stop_tool"}, stepCall{name: "sleep", input: `{"seconds":3600,"note":"check the deploy"}`}),
		LogSession: session,
		Observer:   frames,
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
	}
	if n := parks.Load(); n != 0 {
		t.Errorf("the stopped run's sleep recorded %d park(s), want none", n)
	}
	assertPairedResults(t, res, frames, session, "call-2")
}

// TestAParkedRunRunsNoMoreOfItsStepsToolCalls: a scheduled run's own park ends
// its run. The runner's wake handler cancels the claim's context
// (runner.wakeHandlerFor), so a call after sleep in the same step is not run:
// one park, and the write after it never reaches its handler.
func TestAParkedRunRunsNoMoreOfItsStepsToolCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var parks atomic.Int32
	ctx = tools.WithWakeHandler(ctx, func(tools.WakeSpec) error {
		parks.Add(1)
		cancel() // what the runner's handler does: the park ends the run
		return nil
	})
	var wrote atomic.Int32
	write := fantasy.NewAgentTool("write_a", "an in-process write that ignores its context",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			wrote.Add(1)
			return fantasy.NewTextResponse("written"), nil
		})
	session := NewLogSession()
	frames := &resultFrames{}
	res, err := Run(ctx, ModeScheduled, RunConfig{NativeTools: []fantasy.AgentTool{tools.NewSleepTool(time.Now), write}}, Deps{
		Input:      stubInput{system: "sys", user: "sleep, then write", label: "park-then-write"},
		Policy:     NewScheduledPolicy(session, 0, 0),
		Model:      oneStepModel(stepCall{name: "sleep", input: `{"seconds":3600,"note":"check the deploy"}`}, stepCall{name: "write_a"}),
		LogSession: session,
		Observer:   frames,
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
	}
	if n := parks.Load(); n != 1 {
		t.Errorf("the run parked %d time(s), want once", n)
	}
	if n := wrote.Load(); n != 0 {
		t.Errorf("the write after the park ran its handler %d time(s), want none", n)
	}
	assertPairedResults(t, res, frames, session, "call-2")
}

// TestANotRunCallsSpanIsNotAToolError: the tool.call span of a call the
// framing did not run is marked fleet.tool.not_run and keeps an unset status,
// while the call that ran keeps its own.
func TestANotRunCallsSpanIsNotAToolError(t *testing.T) {
	sr := recordSpans(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := fantasy.NewAgentTool("stop_tool", "stops the run while it runs",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			return fantasy.NewTextResponse("first call done"), nil
		})
	write := fantasy.NewAgentTool("write_a", "an in-process write",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse("written"), nil
		})
	res, err := Run(ctx, ModeInteractive, RunConfig{NativeTools: []fantasy.AgentTool{stop, write}}, Deps{
		Input:  stubInput{system: "sys", user: "two things", label: "stop-span"},
		Policy: NewInteractivePolicy(0, 0, nil, nil),
		Model:  oneStepModel(stepCall{name: "stop_tool"}, stepCall{name: "write_a"}),
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
	}
	spans := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range sr.Ended() {
		if s.Name() != "tool.call" {
			continue
		}
		for _, kv := range s.Attributes() {
			if kv.Key == attrToolCallID {
				spans[kv.Value.AsString()] = s
			}
		}
	}
	notRunAttr := func(s sdktrace.ReadOnlySpan) bool {
		for _, kv := range s.Attributes() {
			if kv.Key == attrToolNotRun {
				return kv.Value.AsBool()
			}
		}
		return false
	}
	refused, ok := spans["call-2"]
	if !ok {
		t.Fatalf("no tool.call span for the refused call; spans by call id: %v", spans)
	}
	if !notRunAttr(refused) || refused.Status().Code == codes.Error {
		t.Errorf("refused call's span: not_run=%v status=%v, want not_run and no error status", notRunAttr(refused), refused.Status())
	}
	if ran, ok := spans["call-1"]; !ok || notRunAttr(ran) {
		t.Errorf("the call that ran: span present=%v, want one without not_run", ok)
	}
}

// TestRunGovernedToolCallRefusesOnceTheRunHasEnded pins the order inside the
// framing: the refusal comes before the pre_tool_use hook, the policy gate,
// validation, the journal, the tool and the post_tool_use hook, and it
// completes output governance so the outer model-output boundary leaves the
// fixed text alone.
func TestRunGovernedToolCallRefusesOnceTheRunHasEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx = ensureOutputGovernanceState(ctx)
	sink := newStreamSink(nil)
	ctx = withToolTiming(ctx, sink)
	state := &toolPanicState{phase: panicPhaseToolExecute}
	ctx = context.WithValue(ctx, toolPanicStateKey{}, state)
	exec := &scriptExecutor{out: `{"decision":"continue"}`}
	hooks := &hookEngine{
		hooks: []LifecycleHook{
			{ID: "pre", Event: HookPreToolUse, Matcher: "*", Command: "pre"},
			{ID: "post", Event: HookPostToolUse, Matcher: "*", Command: "post"},
		},
		exec: exec,
		mode: ModeInteractive.String(),
	}
	policy := &spyPolicy{inner: passPolicy{}}
	journal := &spyJournal{}
	var validated, executed atomic.Bool
	resp, err := runGovernedToolCall(ctx, toolCallFraming{
		name:    "write_a",
		policy:  policy,
		hooks:   hooks,
		journal: journal,
		validate: func() (string, bool) {
			validated.Store(true)
			return "", true
		},
		execute: func(context.Context) toolCallOutcome {
			executed.Store(true)
			return toolCallOutcome{resp: fantasy.NewTextResponse("written")}
		},
	}, fantasy.ToolCall{ID: "call-2", Name: "write_a", Input: "{}"})
	if err != nil {
		t.Fatalf("err = %v, want the refusal as a result, not a Go error", err)
	}
	if resp.Content != NotRunRefusal || !resp.IsError {
		t.Errorf("response = %q (is_err %v), want the not-run refusal", resp.Content, resp.IsError)
	}
	if !outputAlreadyGoverned(ctx) {
		t.Error("the refusal did not complete output governance")
	}
	// Both seams carry the flag: the sink's result record and the span.
	sink.onToolResult("call-2", "write_a", resp.Content, resp.IsError)
	if entries, _ := sink.snapshot(); len(entries) != 1 || !entries[0].NotRun {
		t.Errorf("sink entries = %+v, want the result flagged not run", entries)
	}
	if !state.notRun {
		t.Error("the dispatch state was not flagged not run, so its span would count a tool error")
	}
	if cmds := len(exec.commands); cmds != 0 {
		t.Errorf("%d hook command(s) ran for a call that was not run", cmds)
	}
	before, recorded := policy.seen()
	intents, outcomes := journal.seen()
	if len(before)+len(recorded)+len(intents)+len(outcomes) != 0 || validated.Load() || executed.Load() {
		t.Errorf("a call that was not run reached policy before=%v recorded=%v, journal intents=%v outcomes=%v, validated=%v, executed=%v",
			before, recorded, intents, outcomes, validated.Load(), executed.Load())
	}
}

// stoppingHookExecutor runs a hook command that the run's end lands in: the
// Stop kills it, as it kills a sandbox exec.
type stoppingHookExecutor struct {
	stop context.CancelFunc
	ran  atomic.Int32
}

func (e *stoppingHookExecutor) RunBash(ctx context.Context, _ string) (string, error) {
	e.ran.Add(1)
	e.stop()
	<-ctx.Done()
	return "", ctx.Err()
}

// stoppingPolicy decides as its inner policy does, and the run ends while it
// decides.
type stoppingPolicy struct {
	Policy
	stop     context.CancelFunc
	recorded atomic.Int32
}

func (p *stoppingPolicy) BeforeToolCall(name, id, input string) (bool, string) {
	defer p.stop()
	return p.Policy.BeforeToolCall(name, id, input)
}

func (p *stoppingPolicy) RecordToolResult(name, input, result string, ok bool) {
	p.recorded.Add(1)
	p.Policy.RecordToolResult(name, input, result, ok)
}
func (p *stoppingPolicy) Unwrap() Policy { return p.Policy }

// stoppingJournal writes an intent the run's end lands in, and records each
// outcome as outcomeJournal does.
type stoppingJournal struct {
	outcomeJournal
	stop    context.CancelFunc
	intents atomic.Int32
}

func (j *stoppingJournal) ToolIntent(context.Context, string, string, string) error {
	j.intents.Add(1)
	j.stop()
	return nil
}

// TestACallWhoseRunEndsWhileItsGatesRunIsNotRun: the run ends while a gate
// before the call runs (its pre_tool_use hook, the policy gate, validation or
// the journal intent). The call is not run: its handler never starts, its
// result is the not-run refusal, flagged as such, and no post_tool_use hook
// or policy result record sees it. What the gates it reached saw stays
// consistent: an admission the policy made is handed back, so an identical
// send can go out, and an intent already journaled gets the refusal as its
// outcome, so crash recovery does not read the call as one that may have run.
func TestACallWhoseRunEndsWhileItsGatesRunIsNotRun(t *testing.T) {
	type gates struct {
		hooks    *hookEngine
		policy   Policy
		journal  TurnJournal
		validate func() (string, bool)
		// check runs after the call, with what the test needs to inspect.
		check func(t *testing.T)
	}
	preHook := func(enforce bool) func(stop context.CancelFunc) gates {
		return func(stop context.CancelFunc) gates {
			exec := &stoppingHookExecutor{stop: stop}
			policy := &spyPolicy{inner: passPolicy{}}
			journal := &spyJournal{}
			return gates{
				hooks: &hookEngine{
					hooks: []LifecycleHook{
						{ID: "pre", Event: HookPreToolUse, Matcher: "*", Command: "pre", Enforce: enforce},
						{ID: "post", Event: HookPostToolUse, Matcher: "*", Command: "post"},
					},
					exec: exec,
					mode: ModeInteractive.String(),
				},
				policy:  policy,
				journal: journal,
				check: func(t *testing.T) {
					if n := exec.ran.Load(); n != 1 {
						t.Errorf("%d hook command(s) ran, want the pre_tool_use hook only", n)
					}
					before, recorded := policy.seen()
					intents, outcomes := journal.seen()
					if len(before)+len(recorded)+len(intents)+len(outcomes) != 0 {
						t.Errorf("a call stopped in its pre_tool_use hook reached policy before=%v recorded=%v, journal intents=%v outcomes=%v",
							before, recorded, intents, outcomes)
					}
				},
			}
		}
	}
	// After admission the call's intent is journaled, and the refusal is
	// journaled as its outcome on a live context.
	assertAdmittedNotRun := func(t *testing.T, policy *stoppingPolicy, intents int32, journal *outcomeJournal) {
		t.Helper()
		if n := policy.recorded.Load(); n != 0 {
			t.Errorf("the policy recorded %d result(s) for a call that was not run", n)
		}
		// The admission was handed back: an identical send is not refused
		// as one already running.
		mustAdmit(t, policy.Policy, "identical send after the not-run one")
		journal.mu.Lock()
		outcomes := slices.Clone(journal.outcomes)
		journal.mu.Unlock()
		if intents != 1 || len(outcomes) != 1 || outcomes[0].text != NotRunRefusal || !outcomes[0].isErr || outcomes[0].ctxErr != nil {
			t.Errorf("journal: %d intent(s), outcomes %+v, want one intent and the not-run refusal as its outcome, on a live context", intents, outcomes)
		}
	}
	cases := []struct {
		name  string
		gates func(stop context.CancelFunc) gates
	}{
		{name: "an advisory pre_tool_use hook", gates: preHook(false)},
		{name: "an enforce pre_tool_use hook", gates: preHook(true)},
		{name: "the policy gate", gates: func(stop context.CancelFunc) gates {
			policy := &stoppingPolicy{Policy: NewInteractivePolicy(0, 0, &stubApprovalSink{returnID: PreApprovedSentinel}, nil), stop: stop}
			journal := &stoppingJournal{stop: func() {}}
			return gates{policy: policy, journal: journal, check: func(t *testing.T) {
				assertAdmittedNotRun(t, policy, journal.intents.Load(), &journal.outcomeJournal)
			}}
		}},
		{name: "validation", gates: func(stop context.CancelFunc) gates {
			policy := &stoppingPolicy{Policy: NewInteractivePolicy(0, 0, &stubApprovalSink{returnID: PreApprovedSentinel}, nil), stop: func() {}}
			journal := &stoppingJournal{stop: func() {}}
			return gates{policy: policy, journal: journal,
				validate: func() (string, bool) { stop(); return "", true },
				check: func(t *testing.T) {
					assertAdmittedNotRun(t, policy, journal.intents.Load(), &journal.outcomeJournal)
				}}
		}},
		{name: "the journal intent", gates: func(stop context.CancelFunc) gates {
			policy := &stoppingPolicy{Policy: NewInteractivePolicy(0, 0, &stubApprovalSink{returnID: PreApprovedSentinel}, nil), stop: func() {}}
			journal := &stoppingJournal{stop: stop}
			return gates{policy: policy, journal: journal, check: func(t *testing.T) {
				assertAdmittedNotRun(t, policy, journal.intents.Load(), &journal.outcomeJournal)
			}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			ctx = ensureOutputGovernanceState(ctx)
			sink := newStreamSink(nil)
			ctx = withToolTiming(ctx, sink)
			state := &toolPanicState{phase: panicPhaseToolExecute}
			ctx = context.WithValue(ctx, toolPanicStateKey{}, state)
			g := c.gates(stop)
			var executed atomic.Bool
			resp, err := runGovernedToolCall(ctx, toolCallFraming{
				name:     inflightEmailTool,
				policy:   g.policy,
				hooks:    g.hooks,
				journal:  g.journal,
				validate: g.validate,
				execute: func(context.Context) toolCallOutcome {
					executed.Store(true)
					return toolCallOutcome{resp: fantasy.NewTextResponse(emailAccepted)}
				},
			}, fantasy.ToolCall{ID: "call-1", Name: inflightEmailTool, Input: inflightEmailInput})
			if err != nil {
				t.Fatalf("err = %v, want the refusal as a result, not a Go error", err)
			}
			if executed.Load() {
				t.Error("the call ran on a run that had ended")
			}
			if resp.Content != NotRunRefusal || !resp.IsError {
				t.Errorf("response = %q (is_err %v), want the not-run refusal", resp.Content, resp.IsError)
			}
			sink.onToolResult("call-1", inflightEmailTool, resp.Content, resp.IsError)
			if entries, _ := sink.snapshot(); len(entries) != 1 || !entries[0].NotRun {
				t.Errorf("sink entries = %+v, want the result flagged not run", entries)
			}
			if !state.notRun {
				t.Error("the dispatch state was not flagged not run")
			}
			g.check(t)
		})
	}
}

// A provider may reuse a call id within a step. Each not-run mark flags one
// result, and only the refusal itself: a sibling under the same id that ran
// and failed stays a failure, whichever result is recorded first.
func TestNotRunMarksAreCountedPerOccurrence(t *testing.T) {
	sink := newStreamSink(nil)
	sink.noteToolNotRun("dup")
	sink.noteToolNotRun("dup")
	sink.onToolResult("dup", "bash", "exit status 1", true)
	sink.onToolResult("dup", "write_file", NotRunRefusal, true)
	sink.onToolResult("dup", "write_file", NotRunRefusal, true)
	sink.onToolResult("dup", "write_file", NotRunRefusal, true) // no mark left
	got := make([]bool, 0, len(sink.entries))
	for _, e := range sink.entries {
		got = append(got, e.NotRun)
	}
	if want := []bool{false, true, true, false}; !slices.Equal(got, want) {
		t.Fatalf("not-run flags = %v, want %v", got, want)
	}
	if len(sink.notRun) != 0 {
		t.Fatalf("marks left over: %v", sink.notRun)
	}
}
