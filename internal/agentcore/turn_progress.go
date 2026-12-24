package agentcore

import (
	"sync"

	"charm.land/fantasy"
)

// EventTurnProgress is the live running-turn snapshot (docs/LIVE-TURN-BAR.md):
// what the turn has done and spent so far. Each one replaces the last, so a
// transport keeps only the newest and never stores them. It is built from
// counters the run already holds; no model call is made for it.
const EventTurnProgress = "turn.progress"

// TurnProgress payload fields. context_* describe ONE provider call (how full
// the model's window is); cumulative_* add up every call of the turn, so on a
// long turn they are many times larger.
const (
	evtFieldToolCalls        = "tool_calls"
	evtFieldToolErrors       = "tool_errors"
	evtFieldRetries          = "retries"
	evtFieldCurrentActivity  = "current_activity"
	evtFieldContextTokens    = "context_tokens"
	evtFieldContextLimit     = "context_limit"
	evtFieldCumulativeInput  = "cumulative_input_tokens"
	evtFieldCumulativeOutput = "cumulative_output_tokens"
	evtFieldCachedTokens     = "cached_tokens" //nolint:gosec // G101: a token count's field name, not a credential
	evtFieldCostUSD          = "cost_usd"
	evtFieldBudgetUSD        = "budget_usd"
	evtFieldSoftBudgetUSD    = "soft_budget_usd"
)

// turnProgress emits EventTurnProgress for a run whose driver asked for it
// (RunConfig.LiveProgress). nil otherwise; every method is nil-safe.
type turnProgress struct {
	sink *streamSink
	orch *orchestrationState
	// softBudget says the run has the one-time spend checkpoint
	// (RunConfig.SpendCheckpoint), whose threshold is then reported.
	softBudget bool

	// mu is held across the snapshot AND its emit: tool results arrive from
	// parallel goroutines, and an older snapshot must not be sent after a newer
	// one. Observers do not call back into the run, so nothing waits on it.
	mu           sync.Mutex
	retries      int
	contextLimit int
}

func newTurnProgress(cfg RunConfig, sink *streamSink, orch *orchestrationState) *turnProgress {
	if !cfg.LiveProgress {
		return nil
	}
	return &turnProgress{sink: sink, orch: orch, softBudget: cfg.SpendCheckpoint}
}

// noteModel records the window of the model about to be called.
func (p *turnProgress) noteModel(model fantasy.LanguageModel) {
	if p == nil {
		return
	}
	limit := contextWindowForActiveModel(model)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.contextLimit = limit
	p.emitLocked()
}

// noteRetry counts one retried model call.
func (p *turnProgress) noteRetry() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.retries++
	p.emitLocked()
}

// emit sends a snapshot of the run as it stands.
func (p *turnProgress) emit() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.emitLocked()
}

func (p *turnProgress) emitLocked() {
	calls, failed, activity := p.sink.toolProgress()
	payload := map[string]any{
		evtFieldToolCalls:       calls,
		evtFieldToolErrors:      failed,
		evtFieldRetries:         p.retries,
		evtFieldCurrentActivity: activity,
		evtFieldContextLimit:    p.contextLimit,
	}
	p.orch.addSpendProgress(payload)
	if p.softBudget {
		if soft := chatTurnCheckpointUSD(); soft > 0 {
			payload[evtFieldSoftBudgetUSD] = soft
		}
	}
	p.sink.emit(EventTurnProgress, payload)
}

// addSpendProgress writes the run's metered usage and hard ceiling to payload.
func (o *orchestrationState) addSpendProgress(payload map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	payload[evtFieldContextTokens] = o.LastStepInputTokens
	payload[evtFieldCumulativeInput] = o.PromptTokens
	payload[evtFieldCumulativeOutput] = o.CompletionTokens
	payload[evtFieldCachedTokens] = o.CachedTokens
	payload[evtFieldCostUSD] = o.CostUSD
	if o.maxCostUSD > 0 {
		payload[evtFieldBudgetUSD] = o.maxCostUSD
	}
}

// toolProgress counts the run's tool calls and the ones that failed (a call
// fleet did not run is not a failure), and names the newest call still waiting
// for its result, "" while the model is working. It reads the transcript, not
// counters of its own, so an attempt that was rolled back is not counted twice.
func (s *streamSink) toolProgress() (calls, failed int, activity string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answered := make(map[string]int)
	for i := len(s.entries) - 1; i >= 0; i-- {
		switch e := s.entries[i]; e.Type {
		case "tool_result":
			answered[e.ToolCallID]++
			if e.IsErr && !e.NotRun {
				failed++
			}
		case "tool_call":
			calls++
			if answered[e.ToolCallID] > 0 {
				answered[e.ToolCallID]--
			} else if activity == "" {
				activity = bridgedToolName(e.ToolName, e.ToolInput)
			}
		}
	}
	return calls, failed, activity
}
