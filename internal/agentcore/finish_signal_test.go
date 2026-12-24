package agentcore

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
)

// finishCall is what one provider call looked like: whether it carried the
// finish notice, and its tool choice.
type finishCall struct {
	notice bool
	choice fantasy.ToolChoice
}

// finishHarness runs an interactive run whose model keeps calling the "work"
// tool until it is told to finish (or forever, when stubborn).
type finishHarness struct {
	stubborn bool
	maxIter  int
	// onWork runs inside the n-th execution of the tool.
	onWork func(n int, f *FinishSignal)
	budget float64

	mu       sync.Mutex
	calls    []finishCall
	executed int
	journal  spyJournal
	policy   *spyPolicy
	obs      captureObserver
	signal   FinishSignal
}

func (h *finishHarness) run(t *testing.T, steers SteerSource) Result {
	t.Helper()
	model := &mockModel{streamFunc: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
		var c finishCall
		for _, m := range call.Prompt {
			c.notice = c.notice || isFinishNotice(m)
		}
		if call.ToolChoice != nil {
			c.choice = *call.ToolChoice
		}
		h.mu.Lock()
		h.calls = append(h.calls, c)
		n := len(h.calls)
		h.mu.Unlock()
		return func(yield func(fantasy.StreamPart) bool) {
			usage := fantasy.Usage{InputTokens: 100, OutputTokens: 10}
			if c.notice && !h.stubborn {
				_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t"}) &&
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "what I have"}) &&
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t"}) &&
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: usage})
				return
			}
			for i := range 2 {
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: "s" + string(rune('0'+n)) + callID(i), ToolCallName: "work", ToolCallInput: "{}"}) {
					return
				}
			}
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls, Usage: usage})
		}, nil
	}}
	tool := fantasy.NewAgentTool("work", "has a side effect",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			h.mu.Lock()
			h.executed++
			n := h.executed
			h.mu.Unlock()
			if h.onWork != nil {
				h.onWork(n, &h.signal)
			}
			return fantasy.NewTextResponse("done"), nil
		})
	h.policy = &spyPolicy{inner: NewInteractivePolicy(h.budget, 0, nil, nil)}
	res, err := Run(context.Background(), ModeInteractive,
		RunConfig{NativeTools: []fantasy.AgentTool{tool}, MaxIterations: h.maxIter, LiveProgress: true},
		Deps{
			Input: stubInput{system: "sys", user: "dig in", label: "finish"}, Policy: h.policy,
			Observer: &h.obs, Model: model, TurnJournal: &h.journal, Finish: &h.signal, SteerSource: steers,
		})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// A finish request that lands while a step's first call runs lets that call
// finish, dispatches nothing after it, and ends in the model's answer.
func TestFinishHaltsDispatchAndAnswers(t *testing.T) {
	h := &finishHarness{onWork: func(n int, f *FinishSignal) {
		if n == 3 { // the first call of the second step
			f.Request()
		}
	}}
	res := h.run(t, nil)

	if h.executed != 3 {
		t.Fatalf("tool ran %d times, want 3: nothing after the request", h.executed)
	}
	if res.Cancelled || res.FinalText != "what I have" {
		t.Fatalf("result = %+v, want the finished answer", res)
	}
	refused := 0
	for _, e := range res.Entries {
		if e.Type != "tool_result" {
			continue
		}
		if e.ToolCallID == "s2call-2" {
			refused++
			if e.Text != FinishRefusal || !e.IsErr || !e.NotRun {
				t.Errorf("refused call's entry = %+v", e)
			}
		} else if e.IsErr || e.NotRun {
			t.Errorf("a call that ran is marked otherwise: %+v", e)
		}
	}
	if refused != 1 {
		t.Errorf("%d results for the refused call, want 1", refused)
	}
	// Neither the policy (budgets, approvals) nor the journal saw the refused call.
	before, recorded := h.policy.seen()
	intents, outcomes := h.journal.seen()
	if slices.Contains(before, "s2call-2") || len(recorded) != 3 || len(intents) != 3 || len(outcomes) != 3 {
		t.Errorf("refused call reached a gate: policy %v/%v journal %v/%v", before, recorded, intents, outcomes)
	}
	// Only the last call carries the notice, and keeps the cached prefix usable
	// by leaving tool choice alone.
	want := []finishCall{{choice: fantasy.ToolChoiceAuto}, {choice: fantasy.ToolChoiceAuto}, {notice: true, choice: fantasy.ToolChoiceAuto}}
	if !slices.Equal(h.calls, want) {
		t.Errorf("provider calls = %+v, want %+v", h.calls, want)
	}
	for _, e := range res.Entries {
		if strings.Contains(e.Text, finishNoticePrefix) {
			t.Errorf("the notice was recorded: %+v", e)
		}
	}
}

// A request on the last allowed step still gets its answer.
func TestFinishAnswersPastTheStepCap(t *testing.T) {
	h := &finishHarness{maxIter: 1, onWork: func(_ int, f *FinishSignal) { f.Request() }}
	if res := h.run(t, nil); res.FinalText != "what I have" || h.executed != 1 {
		t.Fatalf("text %q after %d tool runs, want the answer after 1", res.FinalText, h.executed)
	}
}

// A model that ignores the notice is denied tools on its next step and then
// stopped: the request bounds the run, whatever the step cap.
func TestFinishBoundsAStubbornModel(t *testing.T) {
	h := &finishHarness{stubborn: true, maxIter: 50, onWork: func(_ int, f *FinishSignal) { f.Request() }}
	h.run(t, nil)
	if h.executed != 1 {
		t.Errorf("tool ran %d times, want 1", h.executed)
	}
	want := []finishCall{{choice: fantasy.ToolChoiceAuto}, {notice: true, choice: fantasy.ToolChoiceAuto}, {notice: true, choice: fantasy.ToolChoiceNone}}
	if !slices.Equal(h.calls, want) {
		t.Errorf("provider calls = %+v, want %+v", h.calls, want)
	}
}

type offeringSteers struct{ acked int }

func (s *offeringSteers) Poll() (SteerMessage, bool) {
	return SteerMessage{ID: "steer", Text: "look here too"}, true
}
func (s *offeringSteers) Acknowledge(context.Context, string) error { s.acked++; return nil }

// A message offered once the run is finishing stays queued.
func TestFinishTakesNoMoreSteers(t *testing.T) {
	src := &offeringSteers{}
	h := &finishHarness{onWork: func(_ int, f *FinishSignal) { f.Request() }}
	h.run(t, src)
	if src.acked != 1 {
		t.Errorf("%d steers injected, want only the one before the request", src.acked)
	}
}

// gateFinishPolicy asks the run to finish while it is admitting a call.
type gateFinishPolicy struct {
	Policy
	f *FinishSignal
}

func (p gateFinishPolicy) BeforeToolCall(name, id, input string) (bool, string) {
	defer p.f.Request()
	return p.Policy.BeforeToolCall(name, id, input)
}
func (p gateFinishPolicy) Unwrap() Policy { return p.Policy }

// A request that lands while the gates run undoes the admission: the call does
// not run, and its journaled intent is settled as not run.
func TestFinishDuringGatesRunsNothing(t *testing.T) {
	var f FinishSignal
	j := &spyJournal{}
	ran := false
	resp, err := runGovernedToolCall(withFinishSignal(context.Background(), &f), toolCallFraming{
		name: "work", journal: j, policy: gateFinishPolicy{NewInteractivePolicy(0, 0, nil, nil), &f},
		execute: func(context.Context) toolCallOutcome { ran = true; return toolCallOutcome{} },
	}, fantasy.ToolCall{ID: "c1", Name: "work", Input: "{}"})
	if err != nil || ran || !resp.IsError || resp.Content != FinishRefusal {
		t.Fatalf("resp %+v err %v ran %v", resp, err, ran)
	}
	if _, outcomes := j.seen(); !slices.Equal(outcomes, []string{"c1"}) {
		t.Errorf("journal outcomes = %v, want the refusal for c1", outcomes)
	}
}

func TestFinishNoticeSilencesSpendNotices(t *testing.T) {
	orch := newOrchestrationState(nil)
	orch.maxCostUSD, orch.CostUSD = 10, 9
	msgs := []fantasy.Message{fantasy.NewUserMessage(finishNotice)}
	for name, step := range map[string]fantasy.PrepareStepFunction{
		"wind-down": budgetWindDownStep(orch, nil), "checkpoint": spendCheckpointStep(orch, true, nil),
	} {
		_, res, err := step(context.Background(), fantasy.PrepareStepFunctionOptions{Messages: msgs})
		if err != nil || res.Messages != nil {
			t.Errorf("%s added a notice (err %v)", name, err)
		}
	}
	if !isBudgetNotice(msgs[0]) {
		t.Error("the finish notice would take a cache breakpoint")
	}
}

func TestFinishSignalIsIdempotentAndNilSafe(t *testing.T) {
	var f FinishSignal
	if !f.Request() || f.Request() || !f.Requested() {
		t.Error("only the first request should report true")
	}
	var none *FinishSignal
	if none.Request() || none.Requested() {
		t.Error("a nil signal cannot be asked")
	}
}

type progressObserver struct {
	mu    sync.Mutex
	snaps []map[string]any
}

func (o *progressObserver) Observe(event string, payload map[string]any) {
	if event == EventTurnProgress {
		o.mu.Lock()
		o.snaps = append(o.snaps, payload)
		o.mu.Unlock()
	}
}

func TestLiveProgressSnapshots(t *testing.T) {
	runWith := func(live bool) []map[string]any {
		var n int
		model := &mockModel{streamFunc: func(context.Context, fantasy.Call) (fantasy.StreamResponse, error) {
			n++
			step := n
			return func(yield func(fantasy.StreamPart) bool) {
				usage := fantasy.Usage{InputTokens: 100, CacheReadTokens: 900, OutputTokens: 10}
				if step == 1 {
					_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: "a", ToolCallName: "ok", ToolCallInput: "{}"}) &&
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: "b", ToolCallName: "bad", ToolCallInput: "{}"}) &&
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls, Usage: usage})
					return
				}
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: usage})
			}, nil
		}}
		mk := func(name string, resp fantasy.ToolResponse) fantasy.AgentTool {
			return fantasy.NewAgentTool(name, name, func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
				return resp, nil
			})
		}
		obs := &progressObserver{}
		if _, err := Run(context.Background(), ModeInteractive,
			RunConfig{LiveProgress: live, SpendCheckpoint: true, NativeTools: []fantasy.AgentTool{
				mk("ok", fantasy.NewTextResponse("ok")), mk("bad", fantasy.NewTextErrorResponse("boom")),
			}},
			Deps{Input: stubInput{system: "s", user: "u", label: "p"}, Policy: NewInteractivePolicy(50, 0, nil, nil), Observer: obs, Model: model}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		return obs.snaps
	}

	if snaps := runWith(false); len(snaps) != 0 {
		t.Errorf("a run that did not ask got %d snapshots", len(snaps))
	}
	snaps := runWith(true)
	if len(snaps) == 0 {
		t.Fatal("no snapshots")
	}
	activities := make([]string, 0, len(snaps))
	for _, s := range snaps {
		activities = append(activities, s["current_activity"].(string))
	}
	if !slices.Contains(activities, "bad") || activities[len(activities)-1] != "" {
		t.Errorf("activities = %q, want the running tool named and none at the end", activities)
	}
	last := snaps[len(snaps)-1]
	for field, want := range map[string]any{
		"tool_calls": 2, "tool_errors": 1, "retries": 0,
		"context_tokens": 1000, "cumulative_input_tokens": 2000, "cached_tokens": 1800, "cumulative_output_tokens": 20,
		"budget_usd": 50.0, "soft_budget_usd": defaultChatTurnCheckpointUSD,
	} {
		if last[field] != want {
			t.Errorf("%s = %v, want %v", field, last[field], want)
		}
	}
	if limit, _ := last["context_limit"].(int); limit <= 0 {
		t.Errorf("context_limit = %v", last["context_limit"])
	}
}

// Counts follow the transcript: a call fleet did not run is no error, and a
// rolled-back attempt is not counted.
func TestToolProgressReadsTheTranscript(t *testing.T) {
	s := newStreamSink(nil)
	s.onToolCall("a", "bash", "{}")
	mark := s.mark()
	s.onToolCall("b", toolNameToolCall, `{"name":"mcp_x_report"}`)
	if calls, _, activity := s.toolProgress(); calls != 2 || activity != "mcp_x_report" {
		t.Errorf("calls %d activity %q", calls, activity)
	}
	s.rollbackTo(mark)
	s.noteToolNotRun("a")
	s.onToolResult("a", "bash", FinishRefusal, true)
	if calls, failed, activity := s.toolProgress(); calls != 1 || failed != 0 || activity != "" {
		t.Errorf("after rollback: calls %d failed %d activity %q", calls, failed, activity)
	}
}
