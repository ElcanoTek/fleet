package agentcore

import (
	"context"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
)

// The streaming bridge: forwards a round's fantasy streaming callbacks into the
// Observer (SSE for interactive, session log for scheduled) AND accumulates a
// neutral, mode-agnostic record of every reasoning / text / tool_call /
// tool_result the round produced.
//
// This is the part chat's session.go::RunTurn owned — wiring fantasy's
// OnTextDelta / OnReasoning* / OnToolCall / OnToolResult to an EventSink while
// building the persisted history. P6a deferred it; this file restores it INSIDE
// the unified loop so BOTH modes get live event forwarding and an accumulated
// history with no per-driver fork.
//
// The accumulated entries use a neutral RunEntry type (not agent.HistoryEntry)
// so agentcore stays import-cycle-free; the interactive driver maps RunEntry →
// agent.HistoryEntry at the boundary.

// RunEntry is one neutral history/event record accumulated during a run. It
// mirrors the agent.HistoryEntry shape (role/type/typed content) but lives in
// agentcore so the loop can build it without importing the driver package.
//
// Type is one of: "reasoning", "text", "tool_call", "tool_result". The driver
// maps these onto its own persisted HistoryEntry types verbatim.
type RunEntry struct {
	Role string // "user" | "assistant" | "tool"
	Type string // "reasoning" | "text" | "tool_call" | "tool_result"

	// Text carries the body for reasoning / text / tool_result entries.
	Text string

	// Tool-call / tool-result fields (empty for reasoning/text).
	ToolCallID string
	ToolName   string
	ToolInput  string // raw JSON the model emitted (tool_call only)
	IsErr      bool   // tool_result only
	// NotRun marks a tool_result for a call that was not run because its run
	// had already ended (refuseAfterRunEnded, NotRunRefusal) or had been asked
	// to finish (FinishRefusal). tool_result only;
	// always an error result.
	NotRun bool
	// Card is the validated spec of a card show_ui drew by reference
	// (from_result, show_ui_source.go): display data on that show_ui
	// result's entry, persisted so a reload redraws the card. Never sent to
	// the model. Empty for every other entry.
	Card string

	// SteerID marks a mid-turn injected user message (#785, Type "user_text");
	// the sink dedupes on it across resilience re-drives.
	SteerID string
	// Injected is SteerMessage.Injected, stored beside Text. "user_text" only.
	Injected string
}

// SSE event-payload field keys, matching the names the chat frontend reads off
// each event (kept in sync with the tool.call / tool.result / text.delta /
// reasoning.* handlers in chat-experience.tsx).
const (
	evtFieldID    = "id"
	evtFieldName  = "name"
	evtFieldInput = "input"
	evtFieldText  = "text"
	evtFieldIsErr = "is_err"
	// evtFieldNotRun rides tool.result, true only, for a call that was not run
	// because its run had already ended (RunEntry.NotRun).
	evtFieldNotRun = "not_run"
	// evtFieldCard rides tool.result for a show_ui card drawn by reference:
	// the validated spec, as JSON text (RunEntry.Card).
	evtFieldCard = "card"
	// evtFieldDurationMS rides tool.result: wall-clock milliseconds from the
	// tool's dispatch (the outermost Run wrapper) to its result. Absent when
	// the call never reached dispatch (invalid / not-found / provider-executed).
	evtFieldDurationMS = "duration_ms"
	// The rest of a dispatched call's timing (docs/TOOL-TIMING.md), beside
	// duration_ms on tool.result: when the tool really started (unix ms), how
	// long the call queued before that, and, for a tool_call, the tool it ran.
	evtFieldStartedAtMS   = "started_at_ms"
	evtFieldQueueWaitMS   = "queue_wait_ms"
	evtFieldInnerToolName = "inner_tool_name"

	// Context-pressure event payload fields (#209).
	evtFieldUsedTokens    = "used_tokens"
	evtFieldWindowSize    = "window_size"
	evtFieldPct           = "pct"
	evtFieldRemovedTurns  = "removed_turns"
	evtFieldSummaryTokens = "summary_tokens"
	// evtFieldTrigger names why a compaction fired: "window" (context-window
	// pressure), "resend_budget" (the cost-aware per-call prompt budget,
	// #1534) or "overflow" (the provider rejected the prompt size), or that it
	// was an "elision" of stale tool results (#1742);
	// evtFieldResendBudget carries that budget in tokens.
	evtFieldTrigger      = "trigger"
	evtFieldResendBudget = "resend_budget_tokens"
	// evtFieldResendFloor and evtFieldEffectiveBudget ride the resend-budget
	// events (checkpoint, compaction, pressure) only while the checkpoint's
	// floor rule applies (#1600): the resent size measured at the latest floor
	// point, and the size the checkpoint fires at (floor + budget). Absent
	// under the plain budget, so those payloads are unchanged.
	evtFieldResendFloor     = "resend_floor_tokens"
	evtFieldEffectiveBudget = "effective_budget_tokens"
	// The elision fields ride the fleet.context_compacted event whose trigger
	// is "elision" (#1742): what fired it ("resend_budget" or "window"), the
	// tool results replaced with stubs, the output bytes that removed, the
	// estimated resent size after it, and the provider tokens per estimated
	// token it was sized at (historyTokenRate).
	evtFieldElisionTrigger   = "elision_trigger"
	evtFieldHistoryTokenRate = "history_token_rate"
	evtFieldElidedResults    = "elided_results"
	evtFieldElidedBytes      = "elided_bytes"
	evtFieldEstimatedAfter   = "estimated_tokens_after"
	// evtFieldKeptSkills rides a summarizing fleet.context_compacted event when
	// the summary carries the full text of skill files (skill_reattach.go):
	// their workspace paths, so the chat can say which skills were kept.
	evtFieldKeptSkills = "kept_skills"
)

// withKeptSkills adds evtFieldKeptSkills to a compaction event's payload when
// the summary kept any skill files; the payload is unchanged otherwise.
func withKeptSkills(payload map[string]any, skills []string) map[string]any {
	if len(skills) > 0 {
		payload[evtFieldKeptSkills] = skills
	}
	return payload
}

// Context-window pressure SSE event names (#209). Emitted from the enforcement
// loop before a round's stream — a warning as the prompt nears the model's
// context window, and an informational marker when older history is proactively
// summarized to make room. The chat frontend renders each as a non-blocking
// banner (see chat-experience.tsx).
const (
	evtContextPressure  = "fleet.context_pressure"
	evtContextCompacted = "fleet.context_compacted"
	// evtContextCheckpoint marks a scheduled tool loop paused at a resend-budget
	// checkpoint so the next round starts with a compacted history (#1534 follow-up).
	evtContextCheckpoint = "fleet.context_checkpoint"
)

// evtBudgetWindDown is emitted once per run when spend first crosses the
// wind-down fraction of the cost/token ceiling (#990): from then on every
// provider call carries a request-local wrap-up notice (budgetWindDownStep).
// Informational — the hard stop is still budgetGuardedStep at the ceiling.
const evtBudgetWindDown = "fleet.budget_winddown"

// evtSpendCheckpoint is emitted once, when an attended chat turn's spend
// crosses FLEET_CHAT_TURN_CHECKPOINT_USD and the model is told to pause and ask
// the user (spendCheckpointStep). Informational: nothing is stopped.
const evtSpendCheckpoint = "fleet.spend_checkpoint"

// evtTextReplace tells live clients that the assistant's visible text is now
// exactly payload["text"]. Enforcement rounds stream every draft via
// text.delta; completeRun persists only the last completed response, and
// emits this so the live stream matches a reload. Abort/round-cap paths do
// not emit it, so the partial transcript stays.
const evtTextReplace = "text.replace"

// Budget wind-down event payload fields.
const (
	evtFieldSpentCostUSD  = "spent_cost_usd"
	evtFieldMaxCostUSD    = "max_cost_usd"
	evtFieldCheckpointUSD = "checkpoint_usd"
	evtFieldSpentTokens   = "spent_tokens"
	evtFieldMaxTokens     = "max_tokens"
)

// toolResultMaxStreamBytes bounds the tool-result text forwarded to the
// Observer (the full untruncated text is still accumulated for persistence).
const toolResultMaxStreamBytes = 4000

// streamSink owns the per-run accumulation of streamed events. It is safe for
// concurrent calls from fantasy's callback goroutines: the callbacks fire from
// the streaming reader while tool execution may run in parallel.
//
// It forwards each event to the Observer (when one is wired) AND appends a
// neutral RunEntry, so the loop ends with both a live-streamed UI and a
// persistable history of the round's reasoning/text/tool work.
type streamSink struct {
	observer    Observer
	attribution panicAttribution
	// The durable tool transcript is written before the UI preview is truncated.
	// Verifiers must never reconstruct evidence from a display fragment.
	logSession *LogSession
	// outOfRoster supplies a refused out-of-roster call's explanation (#1744).
	// nil when unset (nil-safe).
	outOfRoster *outOfRoster
	// isCritical is the run's own audit-gate classification (the bundle's
	// critical_tools plus connector tools marked critical for this run,
	// orchestrationState.isRunCriticalTool). A critical call's tool.call frame
	// carries "critical": true, so a Send now never cuts off a write the turn
	// is running (docs/INPUT-QUEUE.md, "Send now interrupts").
	isCritical func(toolName string) bool
	// progress emits the live running-turn snapshot after each tool call and
	// result. nil unless the driver asked for it (RunConfig.LiveProgress).
	progress *turnProgress

	mu sync.Mutex
	// entries is the ordered accumulation of this run's reasoning / text /
	// tool_call / tool_result records.
	entries []RunEntry
	// finalText accumulates the assistant's user-visible text across the run so
	// the loop can recover it for the finalize hook + the Result.
	finalText strings.Builder
	// stepEnded is set when a model step finishes after text was streamed; the
	// next step's first text chunk then carries a paragraph break
	// (StepTextSeparator) so separate steps never run together.
	stepEnded bool
	// reasoningBufs buffers reasoning deltas per id; committed on End.
	reasoningBufs map[string]*strings.Builder
	// toolEvents counts observable tool side effects (tool_call/tool_result).
	// The resilience layer compares it against a per-attempt mark to decide
	// whether a failed stream attempt may be re-driven: text/reasoning output is
	// regenerable, an executed tool is not (re-driving the round could repeat
	// its side effect). See streamRoundWithResilience.
	toolEvents          int
	failedToolResults   int
	panickedToolResults int
	// toolStarts holds the dispatch time of each in-flight tool call, keyed by
	// call id, so onToolResult can report how long the tool itself took. The
	// provider's streaming time is excluded: fantasy dispatches a step's tools
	// only after that step's stream has ended.
	toolStarts map[string]time.Time
	// toolWaits and toolInner hold, like toolStarts, how long each in-flight
	// call queued and the tool a tool_call ran.
	toolWaits map[string]time.Duration
	toolInner map[string]string
	// shownCards holds, per show_ui call id, the validated specs by-reference
	// cards resolved to until their results are recorded, one per occurrence
	// of the id (show_ui_source.go).
	shownCards map[string][]shownCard
	// fullToolOutputs retains a bounded ring of pre-truncation governed tool
	// outputs from this turn so show_ui(from_result=...) can still resolve a
	// card whose tool output exceeded the model-visible truncation ceiling.
	fullToolOutputs []fullToolOutput
	// notRun counts, per call id, the calls refuseAfterRunEnded answered whose
	// results are not recorded yet: those results carry the not-run flag
	// (markNotRun). A provider may reuse a call id, so each occurrence is
	// counted, and only a result with the refusal's own text takes one: a
	// sibling under the same id that ran and failed is not flagged.
	notRun map[string]int
}

func newStreamSink(obs Observer, attribution ...panicAttribution) *streamSink {
	sink := &streamSink{
		observer:      obs,
		reasoningBufs: make(map[string]*strings.Builder),
		toolStarts:    make(map[string]time.Time),
		toolWaits:     make(map[string]time.Duration),
		toolInner:     make(map[string]string),
	}
	if len(attribution) > 0 {
		sink.attribution = attribution[0]
	}
	return sink
}

// emit forwards an event to the Observer when one is wired (nil-safe). Run
// installs one panicContainedObserver around the seam before constructing a
// streamSink, including non-stream persona/enforcement callbacks.
func (s *streamSink) emit(eventType string, payload map[string]any) {
	if s.observer != nil {
		s.observer.Observe(eventType, payload)
	}
}

// onUserInjected records a steered mid-turn user message (#785) exactly once
// per steer id: the entry rides Result.Entries into the terminal history
// commit (persisted once, like every other entry), and the event tells live +
// replayed streams to render the user bubble mid-turn. Idempotent by SteerID
// so a resilience rollback + re-drive cannot double-record it.
func (s *streamSink) onUserInjected(id, text, injected string) {
	s.mu.Lock()
	for _, e := range s.entries {
		if e.Type == "user_text" && e.SteerID == id {
			s.mu.Unlock()
			return
		}
	}
	s.entries = append(s.entries, RunEntry{Role: "user", Type: "user_text", Text: text, SteerID: id, Injected: injected})
	s.mu.Unlock()
	s.emit("user.message", map[string]any{evtFieldText: text, "steered": true, "input_id": id})
}

// onTextDelta forwards a text chunk to the Observer and accumulates it. The
// first chunk after a finished step is prefixed with the paragraph break that
// separates it from the previous step's text, in the event itself, so every
// consumer of the stream (web, TUI, ACP, the turn journal) gets the same
// readable string instead of each re-deriving step boundaries it cannot see.
func (s *streamSink) onTextDelta(text string) {
	s.mu.Lock()
	if s.stepEnded && text != "" {
		text = StepTextSeparator(s.finalText.String(), text) + text
		s.stepEnded = false
	}
	s.finalText.WriteString(text)
	s.mu.Unlock()
	s.emit("text.delta", map[string]any{evtFieldText: text})
}

// onStepFinish marks a model-step boundary for onTextDelta. Nil-safe.
func (s *streamSink) onStepFinish() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stepEnded = s.finalText.Len() > 0
	s.mu.Unlock()
}

// onReasoningStart begins a reasoning block; some providers ship the whole
// block on the start event (Gemini), others stream deltas — capture both.
func (s *streamSink) onReasoningStart(id, text string) {
	s.mu.Lock()
	b := &strings.Builder{}
	if text != "" {
		b.WriteString(text)
	}
	s.reasoningBufs[id] = b
	s.mu.Unlock()
	s.emit("reasoning.start", map[string]any{evtFieldID: id, evtFieldText: text})
}

func (s *streamSink) onReasoningDelta(id, text string) {
	s.mu.Lock()
	if b := s.reasoningBufs[id]; b != nil {
		b.WriteString(text)
	}
	s.mu.Unlock()
	s.emit("reasoning.delta", map[string]any{evtFieldID: id, evtFieldText: text})
}

// onReasoningEnd commits the reasoning block as a RunEntry. Prefers fantasy's
// accumulated content (start + deltas), falling back to our local buffer.
func (s *streamSink) onReasoningEnd(id, content string) {
	reasoning := strings.TrimSpace(content)
	s.mu.Lock()
	if reasoning == "" {
		if b, ok := s.reasoningBufs[id]; ok {
			reasoning = strings.TrimSpace(b.String())
		}
	}
	delete(s.reasoningBufs, id)
	if reasoning != "" {
		s.entries = append(s.entries, RunEntry{Role: roleAssistant, Type: "reasoning", Text: reasoning})
	}
	s.mu.Unlock()
	s.emit("reasoning.end", map[string]any{evtFieldID: id, evtFieldText: reasoning})
}

// onToolCall forwards + records an assistant tool call.
func (s *streamSink) onToolCall(id, name, input string) {
	input = toolRedactor().Redact(input)
	s.mu.Lock()
	s.toolEvents++
	s.entries = append(s.entries, RunEntry{
		Role: roleAssistant, Type: "tool_call",
		ToolCallID: id, ToolName: name, ToolInput: input,
	})
	s.mu.Unlock()
	if s.logSession != nil {
		s.logSession.AddToolCall(id, name, input)
	}
	payload := map[string]any{evtFieldID: id, evtFieldName: name, evtFieldInput: input}
	// Only a critical call carries the field, so every other frame (and the
	// chat stream contract) is unchanged. A deferred tool reached through the
	// tool_call bridge is classified by the tool it runs.
	if s.isCritical != nil && s.isCritical(bridgedToolName(name, input)) {
		payload["critical"] = true
	}
	s.emit("tool.call", payload)
	s.progress.emit()
}

// classifyCriticalBy makes tool.call frames carry the run's own critical
// classification (o.isRunCriticalTool); a nil o leaves frames unstamped.
func (s *streamSink) classifyCriticalBy(o *orchestrationState) {
	if o != nil {
		s.isCritical = o.isRunCriticalTool
	}
}

// onToolResult forwards (truncated) + records (full) a tool result.
func (s *streamSink) onToolResult(id, name, text string, isErr bool) {
	// A refused out-of-roster call is recorded with the gate's explanation,
	// not fantasy's "tool not found" (#1744); explainStep sends the model the
	// same text.
	if isErr {
		if note, ok := s.outOfRoster.note(id, name, text); ok {
			text = note
		}
	}
	// Every externally sourced result crosses its secret/PII/output boundary
	// before the ToolResponse reaches Fantasy; disclosure-bridge corrections are
	// Fleet-generated. Reapply only the deterministic secret scrubber as a final
	// backstop for Fantasy-generated validation/not-found errors. Configurable PII
	// and guardrail passes stay at the governed tool boundary, so a panic in one
	// cannot recur here and drop the outer boundary's safe incident response.
	text = toolRedactor().Redact(text)
	s.mu.Lock()
	s.toolEvents++
	if isErr {
		s.failedToolResults++
		if isContainedToolPanicText(text) {
			s.panickedToolResults++
		}
	}
	card := s.takeShownCard(id, name, text, isErr)
	notRun := isErr && IsNotRunRefusal(text) && s.notRun[id] > 0
	if notRun {
		if s.notRun[id]--; s.notRun[id] == 0 {
			delete(s.notRun, id)
		}
	}
	s.entries = append(s.entries, RunEntry{
		Role: roleTool, Type: "tool_result",
		ToolCallID: id, ToolName: name, Text: text, IsErr: isErr, Card: card, NotRun: notRun,
	})
	started, timed := s.toolStarts[id]
	waited, inner := s.toolWaits[id], s.toolInner[id]
	delete(s.toolStarts, id)
	delete(s.toolWaits, id)
	delete(s.toolInner, id)
	s.mu.Unlock()
	if s.logSession != nil {
		s.logSession.AddToolResult(id, name, text, isErr, notRun)
	}
	payload := map[string]any{
		evtFieldID:    id,
		evtFieldName:  name,
		evtFieldText:  truncate(text, toolResultMaxStreamBytes),
		evtFieldIsErr: isErr,
	}
	if timed {
		payload[evtFieldDurationMS] = time.Since(started).Milliseconds()
		payload[evtFieldStartedAtMS] = started.UnixMilli()
		payload[evtFieldQueueWaitMS] = waited.Milliseconds()
		if inner != "" {
			payload[evtFieldInnerToolName] = inner
		}
	}
	if card != "" {
		// Whole, unlike text: the browser draws the card from it.
		payload[evtFieldCard] = card
	}
	if notRun {
		payload[evtFieldNotRun] = true
	}
	s.emit("tool.result", payload)
	s.progress.emit()
}

// noteToolStart stamps a tool call's dispatch time. The first stamp wins: the
// deferred-MCP bridge dispatches its inner tool under the same call id, and
// the outer dispatch is the one the user waited on. Nil-safe.
func (s *streamSink) noteToolStart(id string) {
	if s == nil || id == "" {
		return
	}
	s.mu.Lock()
	if _, ok := s.toolStarts[id]; !ok {
		s.toolStarts[id] = time.Now()
	}
	s.mu.Unlock()
}

// noteToolQueueWait adds time an already started call spent waiting its turn
// on its MCP server: that is queueing, not work, so it moves the call's start
// forward by the same amount.
func (s *streamSink) noteToolQueueWait(id string, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if started, ok := s.toolStarts[id]; ok {
		s.toolStarts[id] = started.Add(d)
		s.toolWaits[id] += d
	}
}

// noteToolNotRun flags a call whose result is the not-run refusal
// (markNotRun). Nil-safe.
func (s *streamSink) noteToolNotRun(id string) {
	if s == nil || id == "" {
		return
	}
	s.mu.Lock()
	if s.notRun == nil {
		s.notRun = make(map[string]int)
	}
	s.notRun[id]++
	s.mu.Unlock()
}

// toolTimingKey carries the round's streamSink on the stream context, so the
// tool dispatch wrapper (built before the sink exists) can stamp start times
// and the framing can flag calls it did not run (markNotRun).
type toolTimingKey struct{}

func withToolTiming(ctx context.Context, s *streamSink) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, toolTimingKey{}, s)
}

func noteToolStart(ctx context.Context, id string) {
	if s, ok := ctx.Value(toolTimingKey{}).(*streamSink); ok {
		s.noteToolStart(id)
	}
}

// noteToolOrderWait records how long a call waited for its turn in its step,
// before it started (noteToolStart).
func noteToolOrderWait(ctx context.Context, id string, d time.Duration) {
	if s, ok := ctx.Value(toolTimingKey{}).(*streamSink); ok {
		s.mu.Lock()
		s.toolWaits[id] += d
		s.mu.Unlock()
	}
}

// noteInnerTool records the tool a tool_call dispatched.
func noteInnerTool(ctx context.Context, id, name string) {
	if s, ok := ctx.Value(toolTimingKey{}).(*streamSink); ok {
		s.mu.Lock()
		s.toolInner[id] = name
		s.mu.Unlock()
	}
}

// markNotRun flags a call refuseAfterRunEnded answered, through the two seams
// the dispatch context carries: the round's sink records its result as not run
// (RunEntry.NotRun, "not_run" on the tool.result frame, LogMessage.NotRun), and
// the dispatch's panic-containment state keeps its tool span from counting as
// a tool error (endToolSpan). Either seam may be absent (a direct call in a
// test); the refusal is the same.
func markNotRun(ctx context.Context, callID string) {
	if s, ok := ctx.Value(toolTimingKey{}).(*streamSink); ok {
		s.noteToolNotRun(callID)
	}
	if state, ok := ctx.Value(toolPanicStateKey{}).(*toolPanicState); ok && state != nil {
		state.notRun = true
	}
}

// toolEventCount is nil-safe (0): the resilience loop tolerates a nil sink
// (the lifted parity tests build rounds without one).
func (s *streamSink) toolEventCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolEvents
}

// sinkMark captures the sink's accumulation point at the start of a stream
// attempt so a failed attempt's partial output can be rolled back before the
// attempt is re-driven (in-place stream-blip retry or fallback swap). The
// re-driven attempt regenerates the round from scratch — without the rollback
// its output would be appended AFTER the failed attempt's partial text,
// duplicating it in both the persisted history and the final answer.
type sinkMark struct {
	entries             int
	finalText           int
	toolEvents          int
	failedToolResults   int
	panickedToolResults int
}

// mark snapshots the current accumulation point. Nil-safe (zero mark).
func (s *streamSink) mark() sinkMark {
	if s == nil {
		return sinkMark{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return sinkMark{
		entries:             len(s.entries),
		finalText:           s.finalText.Len(),
		toolEvents:          s.toolEvents,
		failedToolResults:   s.failedToolResults,
		panickedToolResults: s.panickedToolResults,
	}
}

// rollbackTo discards everything accumulated after the mark: partial entries,
// partial final text, and any in-flight (uncommitted) reasoning buffers. Only
// called on a failed attempt that produced NO tool events past the mark — the
// resilience layer suppresses recovery otherwise — so no tool_call/tool_result
// entries are ever dropped, and no tool execution can be racing the rollback.
// Events already forwarded to the Observer cannot be recalled; the observer
// stream shows the abandoned partial followed by the retry note, while the
// accumulated history (what persists) stays clean. Nil-safe (no-op).
func (s *streamSink) rollbackTo(m sinkMark) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) > m.entries {
		s.entries = s.entries[:m.entries]
	}
	if s.finalText.Len() > m.finalText {
		kept := s.finalText.String()[:m.finalText]
		s.finalText.Reset()
		s.finalText.WriteString(kept)
	}
	s.toolEvents = m.toolEvents
	s.failedToolResults = m.failedToolResults
	s.panickedToolResults = m.panickedToolResults
	// A mark sits at a step boundary, so the re-driven attempt's first text
	// is a new step's and needs the same break the abandoned one carried.
	s.stepEnded = s.finalText.Len() > 0
	clear(s.reasoningBufs)
}

// replaceVisibleText tells live clients the assistant's visible text is now
// exactly `text`. Enforcement rounds stream every draft via text.delta; the
// finish path persists only the last completed response, so this event keeps
// the Observer/SSE view aligned with a reload. The sink's own accumulator is
// left alone so abort/round-cap paths still return the partial transcript.
func (s *streamSink) replaceVisibleText(text string) {
	if s == nil {
		return
	}
	// Finalize hooks also stream directly to the observer, outside this sink.
	// Always replace on normal completion, including empty answers, so no
	// abandoned retry/finalize draft survives in the live view.
	s.emit(evtTextReplace, map[string]any{evtFieldText: text})
}

// replaceFinalTextFrom overwrites s.finalText from offset onward with text.
// Used when a finalize hook stops on cancellation, budget ceiling, or error:
// finalize streams directly to the observer rather than through s.finalText,
// and the finishing round's s.finalText may hold a stripped leaked call or be
// empty while the finalize retry streamed partial prose before stopping.
func (s *streamSink) replaceFinalTextFrom(offset int, text string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := s.finalText.String()
	if offset < 0 {
		offset = 0
	}
	if offset < len(prefix) {
		prefix = prefix[:offset]
	}
	s.finalText.Reset()
	s.finalText.WriteString(prefix)
	s.finalText.WriteString(text)
}

// snapshot returns a copy of the accumulated entries plus the accumulated final
// text. Safe to call after the run completes.
func (s *streamSink) snapshot() ([]RunEntry, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RunEntry, len(s.entries))
	copy(out, s.entries)
	return out, s.finalText.String()
}

// toolResultText flattens a fantasy ToolResultContent into the (text, isErr)
// pair we forward + persist. Shared with the finalize hook.
func toolResultText(tr fantasy.ToolResultContent) (string, bool) {
	if tr.Result == nil {
		return "", false
	}
	if txt, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](tr.Result); ok {
		return txt.Text, false
	}
	if errv, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](tr.Result); ok {
		if errv.Error != nil {
			return errv.Error.Error(), true
		}
		return "", true
	}
	return "", false
}
