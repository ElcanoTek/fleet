package agentcore

import (
	"context"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy"
)

func TestChatTurnCheckpointUSD(t *testing.T) {
	for raw, want := range map[string]float64{
		"": 5, "0": 0, "2.5": 2.5, "-1": 5, "NaN": 5, "lots": 5,
	} {
		t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", raw)
		if got := chatTurnCheckpointUSD(); got != want {
			t.Errorf("FLEET_CHAT_TURN_CHECKPOINT_USD=%q: %v, want %v", raw, got, want)
		}
	}
}

// spendCheckpointCall runs one PrepareStep and reports whether the notice was
// appended.
func spendCheckpointCall(t *testing.T, step fantasy.PrepareStepFunction, msgs ...fantasy.Message) bool {
	t.Helper()
	_, res, err := step(context.Background(), fantasy.PrepareStepFunctionOptions{Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages == nil {
		return false
	}
	last := res.Messages[len(res.Messages)-1]
	if len(res.Messages) != len(msgs)+1 || !strings.HasPrefix(msgText(last), spendCheckpointNoticePrefix) {
		t.Fatalf("unexpected messages: %+v", res.Messages)
	}
	if !isBudgetNotice(last) {
		t.Fatal("the prompt-cache step would put a breakpoint on the notice")
	}
	return true
}

func TestSpendCheckpointStepFiresOnce(t *testing.T) {
	t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", "")
	orch := newOrchestrationState(nil)
	orch.setCeilings(50, 0)
	obs := &captureObserver{}
	step := spendCheckpointStep(orch, true, newStreamSink(obs))
	user := fantasy.NewUserMessage("analyse it")

	orch.CostUSD, orch.PromptTokens = 4.99, 1000
	if spendCheckpointCall(t, step, user) {
		t.Fatal("fired below the default of 5")
	}
	orch.CostUSD = 5
	if !spendCheckpointCall(t, step, user) {
		t.Fatal("did not fire at 5")
	}
	// The call failed before any usage was metered: the notice never arrived.
	if !spendCheckpointCall(t, step, user) {
		t.Fatal("the retry of an undelivered call lost the notice")
	}
	// The call completed; nothing repeats however far spend goes.
	for range 3 {
		orch.CostUSD += 10
		orch.PromptTokens += 1000
		if spendCheckpointCall(t, step, user) {
			t.Fatal("fired twice in one turn")
		}
	}
	if want := []string{evtSpendCheckpoint}; !slices.Equal(obs.events, want) {
		t.Fatalf("events = %v, want %v", obs.events, want)
	}
}

func TestSpendCheckpointStepDisabledAndCustom(t *testing.T) {
	user := fantasy.NewUserMessage("analyse it")
	if spendCheckpointStep(newOrchestrationState(nil), false, nil) != nil || spendCheckpointStep(nil, true, nil) != nil {
		t.Fatal("a run that did not opt in must get no step")
	}
	orch := newOrchestrationState(nil)
	orch.CostUSD = 49
	step := spendCheckpointStep(orch, true, nil)
	t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", "0")
	if spendCheckpointCall(t, step, user) {
		t.Fatal("0 must disable the checkpoint")
	}
	orch.CostUSD = 1.5
	t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", "2")
	if spendCheckpointCall(t, step, user) {
		t.Fatal("fired below the custom threshold")
	}
	orch.CostUSD = 2
	if !spendCheckpointCall(t, step, user) {
		t.Fatal("did not fire at the custom threshold")
	}
}

// Past the wind-down point the turn is already told to finish; a second,
// different instruction would only compete with it.
func TestSpendCheckpointYieldsToWindDown(t *testing.T) {
	t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", "5")
	orch := newOrchestrationState(nil)
	orch.setCeilings(6, 0)
	orch.CostUSD = 5.5
	step := chainPrepareStepFunctions(budgetWindDownStep(orch, nil), spendCheckpointStep(orch, true, nil))
	_, res, err := step(context.Background(), fantasy.PrepareStepFunctionOptions{Messages: []fantasy.Message{fantasy.NewUserMessage("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 || !isBudgetWindDownNotice(res.Messages[1]) {
		t.Fatalf("want the wind-down notice alone, got %+v", res.Messages)
	}
}

// TestRunSpendCheckpoint drives the governed loop: three tool steps, each
// billed past the threshold. An opted-in run sees the notice in exactly one
// provider call; a run that did not opt in (patrol, webhook, scheduled) in none.
func TestRunSpendCheckpoint(t *testing.T) {
	const slug = "checkpoint/priced"
	ConfigurePricing(PricingConfig{Overrides: []PricingOverride{{Model: slug, InputCostPerMillionTokens: 1000}}})
	t.Cleanup(func() { ConfigurePricing(PricingConfig{}) })
	t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", "1.5")

	for _, optedIn := range []bool{true, false} {
		var notices []int
		calls := 0
		model := &pricedMockModel{slug: slug, mockModel: mockModel{streamFunc: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			calls++
			for _, m := range call.Prompt {
				if strings.HasPrefix(msgText(m), spendCheckpointNoticePrefix) {
					notices = append(notices, calls)
				}
			}
			n := calls
			return func(yield func(fantasy.StreamPart) bool) {
				usage := fantasy.Usage{InputTokens: 1000, OutputTokens: 50, ReasoningTokens: 30} // 1 credit
				if n <= 4 {
					if yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: "c" + string(rune('0'+n)), ToolCallName: "noop", ToolCallInput: "{}"}) {
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls, Usage: usage})
					}
					return
				}
				if yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t"}) &&
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "done"}) &&
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t"}) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: usage})
				}
			}, nil
		}}}
		tool := fantasy.NewAgentTool("noop", "does nothing",
			func(context.Context, blockToolInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
				return fantasy.NewTextResponse("ok"), nil
			})
		obs := &captureObserver{}
		res, err := Run(context.Background(), ModeInteractive, RunConfig{NativeTools: []fantasy.AgentTool{tool}, SpendCheckpoint: optedIn}, Deps{
			Input:    stubInput{system: "sys", user: "look into it", label: "checkpoint"},
			Policy:   NewInteractivePolicy(50, 0, nil, nil),
			Observer: obs,
			Model:    model,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		var want []int
		if optedIn {
			want = []int{3} // two billed calls reach 2 credits
		}
		if !slices.Equal(notices, want) {
			t.Errorf("optedIn=%v: calls carrying the notice = %v, want %v", optedIn, notices, want)
		}
		if hasEvent(obs.events, evtSpendCheckpoint) != optedIn {
			t.Errorf("optedIn=%v: events = %v", optedIn, obs.events)
		}
		if res.Usage.ReasoningTokens != 30*calls || res.Usage.CompletionTokens != 50*calls {
			t.Errorf("usage = %+v over %d calls, want 30 reasoning of 50 completion tokens each", res.Usage, calls)
		}
	}
}

type pricedMockModel struct {
	mockModel
	slug string
}

func (m *pricedMockModel) Model() string { return m.slug }

func TestReasoningTokensAccumulateIntoSessionLog(t *testing.T) {
	session := NewLogSession()
	orch := newOrchestrationState(session)
	usage := fantasy.Usage{InputTokens: 100, OutputTokens: 80, ReasoningTokens: 60}
	orch.updateUsage("m", usage, nil)
	orch.updateAuxUsage("m", usage, nil)
	if got := usageSnapshot(orch); got.ReasoningTokens != 120 || got.CompletionTokens != 160 {
		t.Errorf("run usage = %+v, want 120 reasoning of 160 completion", got)
	}
	if session.ReasoningTokens != 120 || session.CompletionTokens != 160 {
		t.Errorf("session log = %d of %d, want 120 of 160", session.ReasoningTokens, session.CompletionTokens)
	}
}
