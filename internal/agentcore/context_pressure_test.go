package agentcore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
)

// roundsPolicy is a minimal Policy that finishes only at/after `finishAt`, so a
// test can drive a precise number of enforcement rounds without the scheduled
// audit dance. Its orchestration carries the run's LogSession, so per-step usage
// (and thus LastStepPromptTokens) flows exactly as in production.
type roundsPolicy struct {
	orch     *orchestrationState
	finishAt int
}

func newRoundsPolicy(session *LogSession, finishAt int) *roundsPolicy {
	return &roundsPolicy{orch: newOrchestrationState(session), finishAt: finishAt}
}

func (p *roundsPolicy) BeforeToolCall(string, string, string) (bool, string) { return false, "" }
func (p *roundsPolicy) RecordToolResult(string, string, string, bool)        {}
func (p *roundsPolicy) CanFinish(round int) (bool, []string) {
	if round < p.finishAt {
		return false, []string{"keep going"}
	}
	return true, nil
}
func (p *roundsPolicy) orchestration() *orchestrationState { return p.orch }

// capturingModel records the message slice handed to each Stream call and
// reports a caller-specified per-call input-token count, so a multi-round test
// can (a) drive the real LastStepPromptTokens signal and (b) assert which
// history actually reached the model after a proactive compaction.
type capturingModel struct {
	mockModel
	slug        string
	inputByCall []int

	recMu sync.Mutex
	seen  [][]fantasy.Message
}

func (m *capturingModel) Model() string { return m.slug }

func (m *capturingModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.recMu.Lock()
	idx := len(m.seen)
	// call.Prompt is the message slice (type Prompt = []Message) handed to this
	// stream — the post-compaction history on the round after a compaction.
	m.seen = append(m.seen, append([]fantasy.Message(nil), call.Prompt...))
	var input int64
	if idx < len(m.inputByCall) {
		input = int64(m.inputByCall[idx])
	}
	m.recMu.Unlock()
	return func(yield func(fantasy.StreamPart) bool) {
		yield(fantasy.StreamPart{
			Type:         fantasy.StreamPartTypeFinish,
			FinishReason: fantasy.FinishReasonStop,
			Usage:        fantasy.Usage{InputTokens: input, OutputTokens: 5},
		})
	}, nil
}

func (m *capturingModel) call(i int) []fantasy.Message {
	m.recMu.Lock()
	defer m.recMu.Unlock()
	return m.seen[i]
}

func (m *capturingModel) callCountSeen() int {
	m.recMu.Lock()
	defer m.recMu.Unlock()
	return len(m.seen)
}

// Tests for proactive context-window pressure detection (#209): the
// engine.proactiveCompact method, the env-driven thresholds, the token
// estimate, and the run-loop wiring that warns before — and compacts before —
// the provider ever rejects an oversized prompt.

// historyInput supplies a fixed system prompt + an arbitrary pre-built message
// history, so a test can drive the run loop with a conversation that is already
// near the model's context window.
type historyInput struct {
	system string
	msgs   []fantasy.Message
	label  string
}

func (h historyInput) Prompt(_ context.Context) (string, []fantasy.Message, string, error) {
	return h.system, h.msgs, h.label, nil
}

// fillerMessages builds n user messages of `chars` bytes each. With the
// ~4-chars-per-token estimate, each message counts as chars/4 tokens, so the
// whole history estimates to n*(chars/4) tokens — letting a test land a precise
// fraction of a (small, test-controlled) context window.
func fillerMessages(n, chars int) []fantasy.Message {
	filler := strings.Repeat("x", chars)
	msgs := make([]fantasy.Message, 0, n)
	for i := 0; i < n; i++ {
		msgs = append(msgs, fantasy.NewUserMessage(filler))
	}
	return msgs
}

// msgText extracts the concatenated text of a message's text parts (Message
// holds []MessagePart, which has no Text() accessor of its own).
func msgText(m fantasy.Message) string {
	var b strings.Builder
	for _, part := range m.Content {
		if tp, ok := fantasy.AsMessagePart[fantasy.TextPart](part); ok {
			b.WriteString(tp.Text)
		}
	}
	return b.String()
}

func hasEvent(events []string, want string) bool {
	for _, e := range events {
		if e == want {
			return true
		}
	}
	return false
}

// ── engine.proactiveCompact ──

func TestProactiveCompact_DropsOldestHalf(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	// A clean proactive compaction must NOT count toward the reactive cap.
	e.consecutiveCompactions = 2

	// head(1) + 6 active messages → midpoint 3: drop the oldest 3, keep the
	// newest 3, splice one summary between the head and the kept tail.
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("HEAD"),
		fantasy.NewUserMessage("a"), fantasy.NewUserMessage("b"), fantasy.NewUserMessage("c"),
		fantasy.NewUserMessage("d"), fantasy.NewUserMessage("e"), fantasy.NewUserMessage("f"),
	}
	res := e.proactiveCompact(context.Background(), msgs)

	if !res.compacted {
		t.Fatal("expected compaction to happen")
	}
	if res.removedTurns != 3 {
		t.Errorf("removedTurns = %d, want 3", res.removedTurns)
	}
	// head + summary + 3 kept = 5.
	if len(res.messages) != 5 {
		t.Fatalf("len(messages) = %d, want 5", len(res.messages))
	}
	if got := msgText(res.messages[0]); got != "HEAD" {
		t.Errorf("head not preserved: %q", got)
	}
	if !strings.Contains(msgText(res.messages[1]), compactionSummaryPrefix) {
		t.Errorf("summary marker missing: %q", msgText(res.messages[1]))
	}
	if got := msgText(res.messages[len(res.messages)-1]); got != "f" {
		t.Errorf("recent tail not preserved: %q", got)
	}
	if e.consecutiveCompactions != 0 {
		t.Errorf("consecutiveCompactions = %d, want 0 (proactive compaction must reset it)", e.consecutiveCompactions)
	}
}

func TestProactiveCompact_TooSmallIsNoop(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	// head(1) + 1 active → midpoint 0 → nothing droppable.
	msgs := []fantasy.Message{fantasy.NewUserMessage("HEAD"), fantasy.NewUserMessage("only")}
	res := e.proactiveCompact(context.Background(), msgs)
	if res.compacted {
		t.Error("expected no compaction for a tiny history")
	}
	if len(res.messages) != 2 {
		t.Errorf("messages should be unchanged, got len %d", len(res.messages))
	}
}

func TestProactiveCompact_UsesSummarizerWhenSet(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	e.compactionSummarizer = func(_ context.Context, _ CompactionSummarizeInput) fantasy.Message {
		return fantasy.NewUserMessage("LLM-SUMMARY")
	}
	msgs := fillerMessages(6, 8)
	res := e.proactiveCompact(context.Background(), msgs)
	if !res.compacted {
		t.Fatal("expected compaction")
	}
	if got := msgText(res.messages[1]); got != "LLM-SUMMARY" {
		t.Errorf("summarizer hook not used, summary = %q", got)
	}
}

// ── thresholds ──

func TestContextThresholds_Defaults(t *testing.T) {
	if got := contextPressureWarnThreshold(); got != defaultContextPressureWarnThreshold {
		t.Errorf("warn default = %v, want %v", got, defaultContextPressureWarnThreshold)
	}
	if got := contextCompactionThreshold(); got != defaultContextCompactionThreshold {
		t.Errorf("compaction default = %v, want %v", got, defaultContextCompactionThreshold)
	}
}

func TestContextThresholds_OverrideIgnoresRemovedAlias(t *testing.T) {
	t.Setenv("FLEET_CONTEXT_PRESSURE_WARN_THRESHOLD", "0.6")
	if got := contextPressureWarnThreshold(); got != 0.6 {
		t.Errorf("warn override = %v, want 0.6", got)
	}
	// The removed CHAT_ spelling (ADR-0106) is not read.
	t.Setenv("CHAT_CONTEXT_COMPACTION_THRESHOLD", "0.8")
	if got := contextCompactionThreshold(); got != defaultContextCompactionThreshold {
		t.Errorf("compaction via the removed CHAT_ spelling = %v, want the default %v", got, defaultContextCompactionThreshold)
	}
}

func TestContextThresholds_ClampsOutOfRange(t *testing.T) {
	for _, bad := range []string{"0", "-0.2", "1.5", "nonsense"} {
		t.Setenv("FLEET_CONTEXT_COMPACTION_THRESHOLD", bad)
		if got := contextCompactionThreshold(); got != defaultContextCompactionThreshold {
			t.Errorf("threshold %q = %v, want fallback %v", bad, got, defaultContextCompactionThreshold)
		}
	}
}

// The turn-start estimate must count what the provider is sent — tool calls
// and tool results included — not only text parts. A data-heavy chat carries
// almost all of its size in tool results; a text-only count once let a
// conversation at ~850K tokens look small and skip compaction entirely.
func TestEstimateRequestTokens_CountsToolPayloads(t *testing.T) {
	e := &engine{}
	payload := strings.Repeat("x", 40_000) // ≈10K tokens at 4 chars/token
	history := []fantasy.Message{
		fantasy.NewUserMessage("pull the deal report"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "c1", ToolName: "run_python", Input: `{"code":"print(1)"}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "c1", Output: fantasy.ToolResultOutputContentText{Text: payload}},
		}},
	}
	got := e.estimateRequestTokens(history)
	if got < 10_000 {
		t.Fatalf("estimate = %d, want >= 10000: the tool result must be counted", got)
	}
	if got > 10_200 {
		t.Fatalf("estimate = %d, want roughly the payload plus framing", got)
	}
	if e.estimateRequestTokens(nil) != 0 {
		t.Errorf("estimate of an empty request with no prefix should be 0")
	}
	e.modelContextPrefix = modelContextPrefixBudget{systemTokens: 300, toolTokens: 700}
	if withPrefix := e.estimateRequestTokens(history); withPrefix != got+1000 {
		t.Errorf("estimate with prefix = %d, want %d (system prompt + tool schemas are sent too)", withPrefix, got+1000)
	}
}

// ── run-loop integration ──

// testContextWindow is the fixed window the run-loop pressure tests pin for
// their mock model's slug. It must be large enough for the production completion
// and provider-framing reserves enforced before every call (#793), while the
// token estimates still land at precise fractions.
const testContextWindow = 100_000

// newStopModel builds a named mock whose stream finishes immediately, and pins a
// test-controlled context window for its slug so the pressure ratios are
// deterministic (the observed cache is consulted before any network path).
func newStopModel(slug string) *namedMockModel {
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, testContextWindow)
	return &namedMockModel{
		mockModel: mockModel{
			streamFunc: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
				return streamStop()(nil, call)
			},
		},
		name: slug,
	}
}

// Interactive turns are single-round and never populate LastStepPromptTokens, so
// the estimate fallback is the sole signal: a turn that STARTS at ~78% of the
// window warns, but does not compact.
func TestRun_ContextPressure_InteractiveWarns(t *testing.T) {
	model := newStopModel("ctx209-inter-warn")
	obs := &captureObserver{}
	// 6 × 52K chars = 6 × 13K = 78K tokens → 0.78: warn band
	// [0.75,0.90), and just below the reserved inner-call target.
	_, err := Run(context.Background(), ModeInteractive, RunConfig{}, Deps{
		Input:    historyInput{system: "s", msgs: fillerMessages(6, 52_000), label: "warn"},
		Observer: obs,
		Policy:   NewInteractivePolicy(0, 0, nil, nil),
		Executor: &stubExecutor{},
		Model:    model,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextPressure) {
		t.Errorf("expected %s, got %v", evtContextPressure, obs.events)
	}
	if hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("did not expect compaction in the warn band, got %v", obs.events)
	}
}

// At ~96% the interactive turn compacts proactively before the (single) model
// call rather than just warning.
func TestRun_ContextPressure_InteractiveCompacts(t *testing.T) {
	model := newStopModel("ctx209-inter-compact")
	obs := &captureObserver{}
	// 6 × 64K chars = 96K tokens → 0.96: compaction band.
	_, err := Run(context.Background(), ModeInteractive, RunConfig{}, Deps{
		Input:    historyInput{system: "s", msgs: fillerMessages(6, 64_000), label: "compact"},
		Observer: obs,
		Policy:   NewInteractivePolicy(0, 0, nil, nil),
		Executor: &stubExecutor{},
		Model:    model,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("expected %s, got %v", evtContextCompacted, obs.events)
	}
}

// finishableScheduledPolicy returns a scheduled policy whose audit gate is
// pre-satisfied so the loop terminates in one round.
func finishableScheduledPolicy(session *LogSession) *ScheduledPolicy {
	p := NewScheduledPolicy(session, 0, 0)
	p.orch.mu.Lock()
	p.orch.selfAuditRequested = true
	p.orch.selfAuditConfirmedOnce = true
	p.orch.mu.Unlock()
	return p
}

// A scheduled run at high pressure must NOT silently rewrite its transcript: it
// warns (event + a session-log breadcrumb) and leaves the history intact unless
// the operator opts in.
func TestRun_ContextPressure_ScheduledWarnsOnlyWithoutFlag(t *testing.T) {
	// This pins the WINDOW-pressure contract. The cost-aware resend-budget
	// trigger (#1534) is default-on for scheduled runs and would compact this
	// ~96K-token history on its own; disable it so the assertion stays about
	// the opt-in. Its own behaviour is pinned in resend_budget_compaction_test.go.
	t.Setenv("FLEET_CONTEXT_RESEND_BUDGET_TOKENS", "0")
	model := newStopModel("ctx209-sched-warn")
	obs := &captureObserver{}
	session := NewLogSession()
	_, err := Run(context.Background(), ModeScheduled, RunConfig{RequireCompactionOptIn: true}, Deps{
		Input:      historyInput{system: "s", msgs: fillerMessages(6, 64_000), label: "sched"},
		Observer:   obs,
		Policy:     finishableScheduledPolicy(session),
		Model:      model,
		LogSession: session,
	})
	if !errors.Is(err, ErrInnerContextBudgetExceeded) {
		t.Fatalf("Run error = %v, want fail-closed %v after warning without compaction", err, ErrInnerContextBudgetExceeded)
	}
	if !hasEvent(obs.events, evtContextPressure) {
		t.Errorf("expected %s, got %v", evtContextPressure, obs.events)
	}
	if hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("scheduled run must not auto-compact without the opt-in flag, got %v", obs.events)
	}
	var sawBreadcrumb bool
	for _, m := range session.Messages {
		if strings.Contains(m.Content, "[context_pressure]") {
			sawBreadcrumb = true
		}
	}
	if !sawBreadcrumb {
		t.Error("expected a [context_pressure] breadcrumb in the session log")
	}
}

// With FLEET_SCHEDULED_AUTO_COMPACT=1 the operator has opted in, so the
// scheduled run compacts like interactive.
func TestRun_ContextPressure_ScheduledCompactsWithFlag(t *testing.T) {
	t.Setenv("FLEET_SCHEDULED_AUTO_COMPACT", "1")
	model := newStopModel("ctx209-sched-compact")
	obs := &captureObserver{}
	session := NewLogSession()
	_, err := Run(context.Background(), ModeScheduled, RunConfig{RequireCompactionOptIn: true}, Deps{
		Input:      historyInput{system: "s", msgs: fillerMessages(6, 64_000), label: "sched"},
		Observer:   obs,
		Policy:     finishableScheduledPolicy(session),
		Model:      model,
		LogSession: session,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("expected %s with the opt-in flag, got %v", evtContextCompacted, obs.events)
	}
}

// TestCheckContextPressure_DrivenByLastStepNotCumulative is the direct guard for
// the load-bearing signal choice: the per-call LastStepPromptTokens drives the
// trigger, and the CUMULATIVE PromptTokens must NOT — using the latter is the
// documented "compaction spiral" regression. The run-loop tests above only ever
// exercise the estimate fallback (single round, LastStepPromptTokens still 0),
// so this calls checkContextPressure directly with the counters preset.
func TestCheckContextPressure_DrivenByLastStepNotCumulative(t *testing.T) {
	slug := "ctx209-groundtruth"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, testContextWindow)
	model := &namedMockModel{name: slug}
	e := newMockEngine(t, model)
	obs := &captureObserver{}
	sink := newStreamSink(obs)

	// Tiny history: the estimate fallback alone is far below any threshold.
	msgs := fillerMessages(4, 20)

	// A large CUMULATIVE total with a zero per-call size must stay silent.
	e.logSession.PromptTokens = 50_000
	e.logSession.LastStepPromptTokens = 0
	if res := e.checkContextPressure(context.Background(), msgs, model, sink, false); res.warned || len(obs.events) != 0 {
		t.Fatalf("cumulative PromptTokens must not drive the check (spiral guard); events=%v warned=%v", obs.events, res.warned)
	}

	// A real per-call input size near the window DOES drive compaction.
	e.logSession.LastStepPromptTokens = 95_000 // 0.95 of the window
	e.checkContextPressure(context.Background(), msgs, model, sink, false)
	if !hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("ground-truth LastStepPromptTokens should drive compaction, got %v", obs.events)
	}
}

// TestRun_ContextPressure_MultiRoundCompactsFromGroundTruthAndFeedsForward drives
// two rounds: round 0's estimate is trivially small, round 1 reads the real
// 95K-token LastStepPromptTokens reported by round 0's stream and compacts. It
// asserts the compacted, summary-spliced history is what actually REACHED the
// model on round 1 (not just that the event fired) — i.e. that the run loop
// wires `messages = pressure.messages` forward.
func TestRun_ContextPressure_MultiRoundCompactsFromGroundTruthAndFeedsForward(t *testing.T) {
	slug := "ctx209-multiround-compact"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, testContextWindow)
	session := NewLogSession()
	model := &capturingModel{slug: slug, inputByCall: []int{95_000, 95_000}}
	obs := &captureObserver{}
	_, err := Run(context.Background(), ModeInteractive, RunConfig{}, Deps{
		Input:      historyInput{system: "s", msgs: fillerMessages(10, 20), label: "mr"}, // ~0.05 estimate at round 0
		Observer:   obs,
		Policy:     newRoundsPolicy(session, 1), // round 0 cannot finish, round 1 can → exactly 2 rounds
		Executor:   &stubExecutor{},
		Model:      model,
		LogSession: session,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextCompacted) {
		t.Fatalf("expected compaction off the round-1 ground-truth tokens, got %v", obs.events)
	}
	if model.callCountSeen() < 2 {
		t.Fatalf("expected >= 2 model calls, got %d", model.callCountSeen())
	}
	// The summary marker only appears in round 1's prompt if the compacted slice
	// was actually fed forward (a banner-without-wiring regression would send the
	// un-compacted history with no marker).
	var sawSummary bool
	for _, m := range model.call(1) {
		if strings.Contains(msgText(m), compactionSummaryPrefix) {
			sawSummary = true
		}
	}
	if !sawSummary {
		t.Error("round-1 prompt to the model should contain the compaction summary marker")
	}
}

// TestRun_ContextPressure_MultiRoundWarnDedupAndReset pins the cross-round warn
// contract: a hovering run surfaces ONE banner, and a compaction RESETS the
// dedup so a later climb warns again. Round 0 warns off the estimate; round 1's
// real 95K tokens compact (resetting the flag); round 2's real 77K tokens warn
// again. Exactly two warn events ⇒ both the dedup (no third) and the reset (the
// second) hold; without the reset the second warn would be suppressed.
func TestRun_ContextPressure_MultiRoundWarnDedupAndReset(t *testing.T) {
	slug := "ctx209-multiround-warn"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, testContextWindow)
	session := NewLogSession()
	model := &capturingModel{slug: slug, inputByCall: []int{95_000, 77_000, 77_000}}
	obs := &captureObserver{}
	_, err := Run(context.Background(), ModeInteractive, RunConfig{}, Deps{
		Input:      historyInput{system: "s", msgs: fillerMessages(8, 38_000), label: "warn"}, // 76K tokens → 0.76 estimate, inside the reserved target
		Observer:   obs,
		Policy:     newRoundsPolicy(session, 2), // rounds 0, 1, 2
		Executor:   &stubExecutor{},
		Model:      model,
		LogSession: session,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("expected a compaction on round 1, got %v", obs.events)
	}
	pressureCount := 0
	for _, e := range obs.events {
		if e == evtContextPressure {
			pressureCount++
		}
	}
	if pressureCount != 2 {
		t.Errorf("expected exactly 2 warn events (round 0, and round 2 after the compaction reset), got %d in %v", pressureCount, obs.events)
	}
}

// TestRun_ContextPressure_UnsplittableHistoryStillWarns guards the worst-case
// corner: a single over-limit message can't be compacted (proactiveCompact's
// documented no-op), and the run must still WARN rather than going silent at the
// moment pressure is highest.
func TestRun_ContextPressure_UnsplittableHistoryStillWarns(t *testing.T) {
	model := newStopModel("ctx209-unsplittable")
	obs := &captureObserver{}
	_, err := Run(context.Background(), ModeInteractive, RunConfig{}, Deps{
		Input:    historyInput{system: "s", msgs: fillerMessages(1, 800_000), label: "huge"}, // 200K tokens vs 100K window
		Observer: obs,
		Policy:   NewInteractivePolicy(0, 0, nil, nil),
		Executor: &stubExecutor{},
		Model:    model,
	})
	if !errors.Is(err, ErrInnerContextBudgetExceeded) {
		t.Fatalf("Run error = %v, want fail-closed %v for unsplittable history", err, ErrInnerContextBudgetExceeded)
	}
	if !hasEvent(obs.events, evtContextPressure) {
		t.Errorf("an un-splittable over-limit history must still warn, got %v", obs.events)
	}
	if hasEvent(obs.events, evtContextCompacted) {
		t.Errorf("a single message cannot be compacted, got %v", obs.events)
	}
}

func TestRun_CompactionRecordsReplayIdenticallyAndExcludePlanReannounce(t *testing.T) {
	slug := "ctx209-replayable-compaction"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, testContextWindow)
	initialMsgs := fillerMessages(10, 38_000) // ~95K tokens -> triggers round-0 compaction
	model := &capturingModel{slug: slug, inputByCall: []int{40_000}}
	obs := &captureObserver{}
	res, err := Run(context.Background(), ModeInteractive, RunConfig{
		RuntimeDateInInput: true,
	}, Deps{
		Input:    historyInput{system: "s", msgs: initialMsgs, label: "seed"},
		Observer: obs,
		Policy:   NewInteractivePolicy(0, 0, nil, nil),
		Executor: &stubExecutor{},
		Model:    model,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextCompacted) {
		t.Fatalf("expected round-0 compaction, got %v", obs.events)
	}
	if len(res.Compactions) != 1 {
		t.Fatalf("expected 1 recorded CompactionRecord on Result, got %d", len(res.Compactions))
	}
	// call.Prompt[0] is the system message; call.Prompt[1:] is the compacted messages slice.
	sentRound0 := model.call(0)[1:]
	replayed := ApplyCompactionRecords(initialMsgs, res.Compactions)
	if len(replayed) != len(sentRound0) {
		t.Fatalf("ApplyCompactionRecords len = %d, want %d (exact match with round-0 prompt)", len(replayed), len(sentRound0))
	}
	for i := range replayed {
		if msgText(replayed[i]) != msgText(sentRound0[i]) {
			t.Errorf("message[%d] mismatch after ApplyCompactionRecords:\n got: %q\nwant: %q", i, msgText(replayed[i]), msgText(sentRound0[i]))
		}
	}

	// Verify that run-local transient messages (plan reannouncement +
	// user_prompt_submit hook / enforcement nudge) do not shift the persisted
	// offsets of a subsequent compaction.
	hookMsg := fantasy.NewUserMessage("[hook:user_prompt_submit] transient context")
	eng := &engine{logSession: NewLogSession()}
	eng.markRunLocalMessages(hookMsg)
	liveWithPlan := make([]fantasy.Message, 0, len(sentRound0)+6)
	liveWithPlan = append(liveWithPlan, sentRound0[:2]...)
	liveWithPlan = append(liveWithPlan, fantasy.NewUserMessage(planReannouncePrefix+"] Open plan item"))
	liveWithPlan = append(liveWithPlan, hookMsg)
	liveWithPlan = append(liveWithPlan, sentRound0[2:]...)
	liveWithPlan = append(liveWithPlan,
		fantasy.NewUserMessage("extra 1"),
		fantasy.NewUserMessage("extra 2"),
		fantasy.NewUserMessage("extra 3"),
		fantasy.NewUserMessage("extra 4"),
	)
	second := eng.proactiveCompactKeeping(context.Background(), liveWithPlan, liveWithPlan)
	if !second.compacted || len(eng.compactions) != 1 {
		t.Fatalf("expected second compaction to record 1 CompactionRecord, got compacted=%v len=%d", second.compacted, len(eng.compactions))
	}
	planFreeBeforeSecond := append(append([]fantasy.Message(nil), replayed...),
		fantasy.NewUserMessage("extra 1"),
		fantasy.NewUserMessage("extra 2"),
		fantasy.NewUserMessage("extra 3"),
		fantasy.NewUserMessage("extra 4"),
	)
	replayedAfterSecond := ApplyCompactionRecords(planFreeBeforeSecond, eng.compactions)
	wantPlanFree := eng.dropRunLocalMessages(second.messages)
	if len(replayedAfterSecond) != len(wantPlanFree) {
		t.Fatalf("second compaction replay len = %d, want %d", len(replayedAfterSecond), len(wantPlanFree))
	}
	for i := range replayedAfterSecond {
		if msgText(replayedAfterSecond[i]) != msgText(wantPlanFree[i]) {
			t.Errorf("second compaction message[%d] mismatch:\n got: %q\nwant: %q", i, msgText(replayedAfterSecond[i]), msgText(wantPlanFree[i]))
		}
	}
}

func TestCheckContextPressure_LargeWindowInteractiveDefaultCapsAndOverrides(t *testing.T) {
	const slug = "ctx-1m-interactive-defaults"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, 1_000_000)
	model := &namedMockModel{name: slug}
	e := newMockEngine(t, model)
	msgs := fillerMessages(8, 200)

	if got := e.windowCheckpointLimit(model); got != defaultInteractiveContextCompactionMaxTokens {
		t.Fatalf("interactive 1M windowCheckpointLimit = %d, want %d", got, defaultInteractiveContextCompactionMaxTokens)
	}
	if defaultInteractiveContextPressureWarnMaxTokens != 150_000 || defaultInteractiveContextCompactionMaxTokens != 200_000 {
		t.Fatalf("default caps = %d/%d, want 150000/200000", defaultInteractiveContextPressureWarnMaxTokens, defaultInteractiveContextCompactionMaxTokens)
	}

	// Below 150K tokens on a 1M model: no warning or compaction.
	obs := &captureObserver{}
	e.logSession.LastStepPromptTokens = 140_000
	if res := e.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false); res.warned || len(obs.events) != 0 {
		t.Fatalf("140K on 1M window must stay silent, events=%v warned=%v", obs.events, res.warned)
	}

	// At 160K tokens on a 1M model: emits fleet.context_pressure without compacting.
	obs = &captureObserver{}
	e.logSession.LastStepPromptTokens = 160_000
	res := e.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false)
	if !res.warned || !hasEvent(obs.events, evtContextPressure) || hasEvent(obs.events, evtContextCompacted) {
		t.Fatalf("160K on 1M window must warn without compacting, events=%v warned=%v", obs.events, res.warned)
	}

	// At 210K tokens on a 1M model: proactively compacts.
	obs = &captureObserver{}
	e.logSession.LastStepPromptTokens = 210_000
	res = e.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false)
	if !hasEvent(obs.events, evtContextCompacted) || len(res.messages) >= len(msgs) {
		t.Fatalf("210K on 1M window must compact, events=%v len=%d", obs.events, len(res.messages))
	}

	// Explicit fractional env vars override the default interactive token caps.
	t.Setenv("FLEET_CONTEXT_PRESSURE_WARN_THRESHOLD", "0.60")
	t.Setenv("FLEET_CONTEXT_COMPACTION_THRESHOLD", "0.80")
	if got := e.windowCheckpointLimit(model); got != 800_000 {
		t.Fatalf("explicit 0.80 override on 1M windowCheckpointLimit = %d, want 800000", got)
	}
	obs = &captureObserver{}
	e.logSession.LastStepPromptTokens = 400_000
	if res := e.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false); res.warned || len(obs.events) != 0 {
		t.Fatalf("400K with explicit 0.60/0.80 thresholds on 1M window must stay silent, events=%v", obs.events)
	}
}

// A chat patrol turn (enableResendBudget) whose operator turned the resend
// budget off has nothing else bounding the chat history it replays on every
// tick, so it takes the interactive large-window caps. With the budget on, the
// budget bounds it and the window limit stays the plain fraction; a scheduled
// engine never takes the caps.
func TestCheckContextPressure_PatrolWithResendBudgetOffTakesInteractiveCaps(t *testing.T) {
	const slug = "ctx-1m-patrol-budget-off"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, 1_000_000)
	model := &namedMockModel{name: slug}
	msgs := fillerMessages(8, 200)

	t.Setenv("FLEET_CONTEXT_RESEND_BUDGET_TOKENS", "0")
	patrol := newMockEngine(t, model)
	patrol.enableResendBudget = true
	if got := patrol.windowCheckpointLimit(model); got != defaultInteractiveContextCompactionMaxTokens {
		t.Fatalf("patrol, budget off: 1M windowCheckpointLimit = %d, want %d", got, defaultInteractiveContextCompactionMaxTokens)
	}
	if got := patrol.checkpointThreshold(model); got != defaultInteractiveContextCompactionMaxTokens {
		t.Fatalf("patrol, budget off: checkpointThreshold = %d, want %d", got, defaultInteractiveContextCompactionMaxTokens)
	}

	obs := &captureObserver{}
	patrol.logSession.LastStepPromptTokens = 160_000
	res := patrol.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false)
	if !res.warned || !hasEvent(obs.events, evtContextPressure) || hasEvent(obs.events, evtContextCompacted) {
		t.Fatalf("patrol, budget off: 160K on 1M window must warn without compacting, events=%v warned=%v", obs.events, res.warned)
	}

	obs = &captureObserver{}
	patrol.logSession.LastStepPromptTokens = 210_000
	res = patrol.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false)
	if !hasEvent(obs.events, evtContextCompacted) || len(res.messages) >= len(msgs) {
		t.Fatalf("patrol, budget off: 210K on 1M window must compact, events=%v len=%d", obs.events, len(res.messages))
	}

	scheduled := newMockEngine(t, model)
	scheduled.requireCompactionOptIn = true
	if got := scheduled.windowCompactionTokens(1_000_000, slug); got != 900_000 {
		t.Fatalf("scheduled, budget off: windowCompactionTokens = %d, want 900000", got)
	}

	t.Setenv("FLEET_CONTEXT_RESEND_BUDGET_TOKENS", "80000")
	if got := patrol.windowCompactionTokens(1_000_000, slug); got != 900_000 {
		t.Fatalf("patrol, budget on: windowCompactionTokens = %d, want 900000", got)
	}
}

// Haiku 5.5 costs 5x from 100K prompt tokens, so a chat on it warns at 70K and
// compacts at 90K, below the price step; an explicit operator threshold still
// wins, and an engine that takes no chat caps is not affected.
func TestCheckContextPressure_Haiku55CompactsBelowItsPriceStep(t *testing.T) {
	const slug = "anthropic/claude-haiku-5.5"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, 1_000_000)
	model := &namedMockModel{name: slug}
	e := newMockEngine(t, model)
	msgs := fillerMessages(8, 200)

	if got := e.windowCheckpointLimit(model); got != 90_000 {
		t.Fatalf("windowCheckpointLimit = %d, want 90000", got)
	}
	for _, tc := range []struct {
		used               int
		warned, compaction bool
	}{{69_000, false, false}, {71_000, true, false}, {91_000, false, true}} {
		obs := &captureObserver{}
		e.logSession.LastStepPromptTokens = tc.used
		res := e.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false)
		if res.warned != tc.warned || hasEvent(obs.events, evtContextCompacted) != tc.compaction {
			t.Errorf("used=%d: warned=%v events=%v, want warned=%v compaction=%v", tc.used, res.warned, obs.events, tc.warned, tc.compaction)
		}
	}

	scheduled := newMockEngine(t, model)
	scheduled.requireCompactionOptIn = true
	if got := scheduled.windowCompactionTokens(1_000_000, slug); got != 900_000 {
		t.Errorf("scheduled windowCompactionTokens = %d, want 900000", got)
	}

	t.Setenv("FLEET_CONTEXT_PRESSURE_WARN_THRESHOLD", "0.20")
	t.Setenv("FLEET_CONTEXT_COMPACTION_THRESHOLD", "0.30")
	if got := e.windowCheckpointLimit(model); got != 300_000 {
		t.Errorf("explicit 0.30: windowCheckpointLimit = %d, want 300000", got)
	}
	if e.atWindowPressureWarn(199_000, 1_000_000, slug) || !e.atWindowPressureWarn(200_000, 1_000_000, slug) {
		t.Error("explicit 0.20 warning threshold must replace the 70K cap")
	}
}

func TestInteractiveContextCaps(t *testing.T) {
	for slug, want := range map[string][2]int{
		"anthropic/claude-haiku-5.5":            {70_000, 90_000},
		"openrouter/Anthropic/Claude-Haiku-5.5": {70_000, 90_000},
		"anthropic/claude-haiku-5.5:nitro":      {70_000, 90_000},
		"anthropic/claude-haiku-4.5":            {150_000, 200_000},
		"google/gemini-helium":                  {150_000, 200_000},
		"":                                      {150_000, 200_000},
	} {
		if warn, compact := interactiveContextCaps(slug); warn != want[0] || compact != want[1] {
			t.Errorf("%q: caps = %d/%d, want %d/%d", slug, warn, compact, want[0], want[1])
		}
	}
	// A window smaller than the cap keeps its own fraction.
	e := newMockEngine(t, &namedMockModel{name: "small"})
	if got := e.windowCompactionTokens(100_000, "small"); got != 90_000 {
		t.Errorf("100K window: windowCompactionTokens = %d, want 90000", got)
	}
}

// Inside a turn of few, large tool steps the "oldest half" a window compaction
// may cut is one short message: the cut cannot split a tool exchange, so it
// falls back to the summary an earlier compaction left. Summarizing that frees
// nothing. A production patrol turn bought sixteen such summaries in twelve
// minutes. The compaction is not bought, and the checkpoint goes inert like it
// does when nothing is compactible at all.
func TestCheckContextPressure_FutileWindowCompactionIsNotBought(t *testing.T) {
	const slug = "ctx-1m-futile-compaction"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, 1_000_000)
	model := &namedMockModel{name: slug}
	e := newMockEngine(t, model)
	summaries := 0
	e.compactionSummarizer = func(_ context.Context, _ CompactionSummarizeInput) fantasy.Message {
		summaries++
		return fantasy.NewUserMessage(compactionSummaryPrefix + "] summary")
	}
	// One step: an assistant message with four parallel calls and their four
	// results, each under the hard cap a stored result is sent at.
	toolResult := func(id string, chars int) fantasy.Message {
		return fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: id, Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("r", chars)}},
		}}
	}
	toolStep := func(id string) []fantasy.Message {
		step := make([]fantasy.Message, 0, 5)
		calls := make([]fantasy.MessagePart, 0, 4)
		for i := 0; i < 4; i++ {
			calls = append(calls, fantasy.ToolCallPart{ToolCallID: fmt.Sprintf("%s-%d", id, i), ToolName: "report", Input: `{}`})
		}
		step = append(step, fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: calls})
		for i := 0; i < 4; i++ {
			step = append(step, toolResult(fmt.Sprintf("%s-%d", id, i), 100_000))
		}
		return step
	}
	msgs := make([]fantasy.Message, 0, 13)
	msgs = append(msgs,
		fantasy.NewUserMessage("first message of the chat"),
		fantasy.NewUserMessage(compactionSummaryPrefix+"] what the earlier ticks did"),
		fantasy.NewUserMessage("run the patrol"),
	)
	msgs = append(msgs, toolStep("c1")...)
	msgs = append(msgs, toolStep("c2")...)
	if !windowCompactionFutile(msgs, maxReattachedSkillsBytes) {
		t.Fatal("a cut that drops only the earlier summary and the instruction must be futile")
	}

	obs := &captureObserver{}
	e.logSession.LastStepPromptTokens = 360_000
	res := e.checkContextPressure(context.Background(), msgs, model, newStreamSink(obs), false)
	if summaries != 0 || hasEvent(obs.events, evtContextCompacted) || len(res.messages) != len(msgs) {
		t.Fatalf("futile compaction was bought: summaries=%d events=%v len=%d want %d", summaries, obs.events, len(res.messages), len(msgs))
	}
	if !e.windowCompactionStalled || !res.warned || !hasEvent(obs.events, evtContextPressure) {
		t.Fatalf("futile compaction must stall the checkpoint and warn: stalled=%t warned=%t events=%v", e.windowCompactionStalled, res.warned, obs.events)
	}
	if e.checkpointThreshold(model) != 0 {
		t.Fatalf("checkpointThreshold = %d while stalled, want 0 (no more pauses)", e.checkpointThreshold(model))
	}

	// What the cut would drop is sized as the provider is sent it: a stored
	// result over the hard cap goes out as a small envelope, so dropping it
	// frees next to nothing however large it is on disk.
	oversized := make([]fantasy.Message, 0, 14)
	oversized = append(oversized,
		msgs[0],
		fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "old", ToolName: "report", Input: `{}`},
		}},
		toolResult("old", 4*HardMaxToolOutputBytes),
	)
	oversized = append(oversized, msgs[2:]...)
	if !windowCompactionFutile(oversized, maxReattachedSkillsBytes) {
		t.Fatal("a cut that drops only an oversized stored result, sent as an envelope, must be futile")
	}

	// Older history worth summarizing is still compacted.
	e.windowCompactionStalled = false
	older := append([]fantasy.Message{msgs[0]}, fillerMessages(12, 100_000)...)
	older = append(older, msgs[1:]...)
	if windowCompactionFutile(older, maxReattachedSkillsBytes) {
		t.Fatal("a cut that drops real history must not be futile")
	}
	obs = &captureObserver{}
	res = e.checkContextPressure(context.Background(), older, model, newStreamSink(obs), false)
	if summaries != 1 || !hasEvent(obs.events, evtContextCompacted) || len(res.messages) >= len(older) || e.windowCompactionStalled {
		t.Fatalf("worthwhile compaction skipped: summaries=%d events=%v len=%d stalled=%t", summaries, obs.events, len(res.messages), e.windowCompactionStalled)
	}
}
