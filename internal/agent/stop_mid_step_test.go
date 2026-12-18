package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// TestManagerRunTurn_StopMidStepKeepsWhatDidNotRun drives a real chat turn
// whose one step calls three tools and is stopped after the first. The two
// calls after the stop are not run, and the turn's saved transcript, which is
// what the chat shows after a reload and what the next turn sends the model,
// still pairs every call with one result: the first call's own, then the
// not-run refusal for the other two.
func TestManagerRunTurn_StopMidStepKeepsWhatDidNotRun(t *testing.T) {
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(
			fakellm.ToolCall{ID: "call_first", Name: "bash", Arguments: `{"command":"echo STOP_MID_STEP_FIRST"}`},
			fakellm.ToolCall{ID: "call_second", Name: "write_file", Arguments: `{"path":"not-run.txt","content":"never written"}`},
			fakellm.ToolCall{ID: "call_third", Name: "bash", Arguments: `{"command":"echo STOP_MID_STEP_THIRD"}`},
		),
		fakellm.TextStep("never sent"),
	}})
	mgr := newFakeLLMManager(t, fake)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sink := &recordingSink{onEmit: func(event string, payload any) {
		// The Stop lands once the first call is done and before the next one
		// of the step starts.
		if p, ok := payload.(map[string]any); ok && event == "tool.result" && p["id"] == "call_first" {
			cancel()
		}
	}}
	res, err := mgr.RunTurn(ctx, TurnInput{UserMessage: "do three things", Model: "anthropic/claude-opus-4.8"}, sink)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !res.Cancelled || !sink.has("turn.cancelled") {
		t.Fatalf("cancelled=%v events=%v, want a cancelled turn", res.Cancelled, sink.names())
	}

	calls := map[string]int{}
	results := map[string][]ToolResultContent{}
	for _, h := range res.NewHistory {
		switch h.Type {
		case "tool_call":
			var c struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(h.Content, &c); err != nil {
				t.Fatalf("tool_call entry: %v", err)
			}
			calls[c.ID]++
		case "tool_result":
			var r ToolResultContent
			if err := json.Unmarshal(h.Content, &r); err != nil {
				t.Fatalf("tool_result entry: %v", err)
			}
			results[r.ID] = append(results[r.ID], r)
		}
	}
	for _, id := range []string{"call_first", "call_second", "call_third"} {
		if calls[id] != 1 || len(results[id]) != 1 {
			t.Fatalf("%s: %d call(s) and %d result(s) in the saved transcript, want one each (history %d entries)",
				id, calls[id], len(results[id]), len(res.NewHistory))
		}
	}
	if first := results["call_first"][0]; first.IsErr || first.NotRun || !containsProbe(first.Text, "STOP_MID_STEP_FIRST") {
		t.Errorf("the call the stop followed: result %q (is_err %v, not_run %v), want its own output", first.Text, first.IsErr, first.NotRun)
	}
	// The saved rows carry the not-run flag the web draws the chip from.
	for _, id := range []string{"call_second", "call_third"} {
		if r := results[id][0]; r.Text != agentcore.NotRunRefusal || !r.IsErr || !r.NotRun {
			t.Errorf("%s: result %q (is_err %v, not_run %v), want the not-run refusal flagged not run", id, r.Text, r.IsErr, r.NotRun)
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, e := range sink.events {
		if e.name == "tool.result" && containsProbe(e.payload, "STOP_MID_STEP_THIRD") {
			t.Errorf("the third call ran after the stop: its output was streamed (%v)", e.payload)
		}
	}
}

type stopMidStepInput struct{}

// TestExecute_StopMidStepParksNothing is the scheduled side, through the
// scheduled driver: the step checks something, then sleeps, and the task is
// stopped while the check runs. The sleep is not run, so it records no park
// (the runner's wake handler is never called), and the run's session log
// carries the not-run refusal as the sleep's result.
func TestExecute_StopMidStepParksNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var parks atomic.Int32
	ctx = tools.WithWakeHandler(ctx, func(tools.WakeSpec) error {
		parks.Add(1)
		return nil
	})
	check := fantasy.NewAgentTool("check_deploy", "checks the deploy",
		func(context.Context, stopMidStepInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel() // the operator's Stop lands while the check runs
			return fantasy.NewTextResponse("deploy still rolling out"), nil
		})
	var streams atomic.Int32
	model := &itMockModel{streamFunc: func(context.Context, fantasy.Call) (fantasy.StreamResponse, error) {
		first := streams.Add(1) == 1
		return func(yield func(fantasy.StreamPart) bool) {
			if first {
				for _, c := range []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeToolCall, ID: "call-check", ToolCallName: "check_deploy", ToolCallInput: "{}"},
					{Type: fantasy.StreamPartTypeToolCall, ID: "call-sleep", ToolCallName: "sleep", ToolCallInput: `{"seconds":3600,"note":"check the deploy again"}`},
				} {
					if !yield(c) {
						return
					}
				}
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls})
				return
			}
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
		}, nil
	}}
	t.Setenv("FLEET_LOG_FILE", t.TempDir()+"/session.json")
	a := NewAgent(Options{
		Config:        &config.Config{MaxIterations: 50, LLMMaxTokens: 4096, MCPServers: map[string]config.MCPServerConfig{}},
		Model:         model,
		SystemPrompt:  "you are a scheduled agent",
		MaxIterations: 50,
		NativeTools:   []fantasy.AgentTool{check, tools.NewSleepTool(time.Now)},
	})

	err := a.Execute(ctx, "check the deploy, then sleep")
	if !errors.Is(err, agentcore.ErrRunCancelled) {
		t.Fatalf("Execute = %v, want a cancelled run", err)
	}
	if n := parks.Load(); n != 0 {
		t.Errorf("the stopped run's sleep recorded %d park(s), want none", n)
	}
	var sleepResults []LogMessage
	for _, m := range a.LogSession().SnapshotMessages() {
		if m.ToolCallID != nil && *m.ToolCallID == "call-sleep" && m.Role == "tool" {
			sleepResults = append(sleepResults, m)
		}
	}
	if len(sleepResults) != 1 || sleepResults[0].Content != agentcore.NotRunRefusal || !sleepResults[0].IsError || !sleepResults[0].NotRun {
		t.Errorf("the sleep's results in the session log = %+v, want one not-run refusal flagged not run", sleepResults)
	}
}
