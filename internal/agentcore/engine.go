package agentcore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openrouter"

	"github.com/ElcanoTek/fleet/internal/observability"
	"github.com/ElcanoTek/fleet/internal/plural"
)

// engine holds the per-run model + resilience state the enforcement loop and
// the resilience layer close over. It is the focused agentcore analogue of
// cutlass's much larger Agent struct: only the fields the SHARED run loop +
// resilience need live here. The interactive/scheduled DRIVERS (P3) construct
// an engine, wire the seams, and call Run.
//
// Compaction is parameterized: the heavy head/summary/tail machinery is a
// driver concern (it depends on captain's-log pinning, an LLM summarizer, and
// overflow files), so the engine takes an optional summarizer hook. When none
// is set, forceCompactMessageHistory falls back to a deterministic placeholder
// summary so the context-too-large recovery path is still structurally sound.
type engine struct {
	// logger is the run's context logger (its correlation ids), set by Run;
	// nil logs through the default (#2052).
	logger         *slog.Logger
	conversationID string
	taskID         string
	model          fantasy.LanguageModel
	fallbackModel  fantasy.LanguageModel
	fallbackModels []fantasy.LanguageModel

	// outOfRoster recovers the model's calls to names not in its tool list
	// (#1744): the stream's RepairToolCall and the explainStep below. nil in
	// the lifted parity tests that build an engine directly (nil-safe).
	outOfRoster *outOfRoster

	resilience resilienceConfig
	logSession *LogSession
	onRetry    fantasy.OnRetryCallback

	// healthRegistry tracks per-model circuit state across runs (#267). When the
	// primary model's circuit is open the round skips straight to the fallback
	// instead of burning attempts on a known-bad model. nil = disabled (no-op).
	healthRegistry *ProviderHealthRegistry

	// thinkingConfig, when set and Enabled, activates Claude extended thinking
	// (#220) by adding a `thinking` extra-body parameter to the request — but only
	// for slugs that supportExtendedThinking. nil / disabled leaves the request
	// untouched. Wired from RunConfig.ThinkingConfig.
	thinkingConfig *ThinkingConfig

	// temperature + maxRetries plumbing for the round stream.
	temperature float64

	// maxIterations caps the agent steps within a single round's stream (0 = no
	// cap). Wired into AgentStreamCall.StopWhen via stepStopConditions so a model
	// that never stops calling tools is bounded by the configured budget rather
	// than only the per-turn timeout + cost ceiling.
	maxIterations int

	// compactionSummarizer, when set, produces the summary message for a
	// force-compaction. When nil a deterministic placeholder is used.
	compactionSummarizer func(ctx context.Context, in CompactionSummarizeInput) fantasy.Message

	// runOrch is the run's orchestration state — the SAME accounting
	// checkCeilings and Result.Usage read — bound once by Run (bindRunUsage)
	// before the first round. The compaction seam closes over it so a driver
	// summarizer's own model call is metered into the run and can pre-check the
	// run's ceilings (#1118). nil (engines built directly by tests) hands the
	// summarizer a zero CompactionSummarizeInput capability set: no metering, no
	// ceiling information — the pre-#1118 behavior.
	runOrch *orchestrationState

	// stepMessages is the latest step's history as sent, reasoning blocks
	// included, ahead of the request-local notices and reducers. sleepNotes
	// repeats it to stay behind the cached prompt.
	stepMessages []fantasy.Message

	// consecutiveCompactions counts CONSECUTIVE ROUNDS that needed a
	// force-compaction. It increments (at most once per round) when
	// forceCompactMessageHistory actually compacts, is reset only by a round
	// that completes WITHOUT a force-compaction (or by a proactive compaction,
	// which is a clean pressure relief, not a recovery), and so survives a
	// round that recovered VIA compaction. The resilience pre-flight surfaces
	// ErrContextBudgetExhausted once the cap is reached — the runaway case
	// where the history re-overflows every round no matter how much is
	// summarized away.
	consecutiveCompactions int

	// requireCompactionOptIn, when set by the driver, gates proactive context
	// compaction (#209) behind the FLEET_SCHEDULED_AUTO_COMPACT env var. It is
	// driver-supplied data (scheduled sets it true), never a trunk Mode branch.
	requireCompactionOptIn bool
	// enableResendBudget opts an unattended recurring in-chat patrol turn into
	// the cost-aware resend-budget compaction (#1534) so long-running patrols on
	// 1M-window models compact into durable CompactionRecords at the resend budget
	// instead of growing unbounded across ticks.
	enableResendBudget bool

	// spendCheckpoint is RunConfig.SpendCheckpoint (spendCheckpointStep).
	spendCheckpoint bool
	// finish is Deps.Finish. finishSteps counts the completed provider steps
	// that carried the finish notice, and finishStepOpen says the step in
	// progress does (finishStep). Only fantasy's stream goroutine and the run
	// loop between streams touch the two.
	finish         *FinishSignal
	finishSteps    int
	finishStepOpen bool
	// resendCheckpoints counts the resend-budget pauses this run has taken
	// (see resendBudgetCheckpoint); at maxResendCheckpoints the checkpoint
	// stop condition goes inert so the loop cannot end every round after one
	// step forever.
	resendCheckpoints int
	// checkpointSteps counts the tool steps consumed by the checkpoint-ended
	// rounds of the CURRENT logical round, so maxIterations keeps bounding the
	// whole tool loop across checkpoints instead of restarting per pause. Reset
	// when a round ends on its own (finish or enforcement).
	checkpointSteps int
	// windowCompactionStalled is set when a window-pressure compaction found
	// nothing to summarize, or next to nothing (windowCompactionFutile), and
	// cleared by the next one that succeeds. While it
	// is set the interactive window checkpoint stays inert, so the tool loop is
	// not paused again and again for a compaction that cannot happen.
	windowCompactionStalled bool
	// lastForcedCompaction is what the latest overflow (reactive) compaction
	// removed, so the recovery can tell live clients the history was
	// summarized (see forcedCompactionStats).
	lastForcedCompaction forcedCompactionStats
	// compactions accumulates every head/summary/tail compaction applied during
	// the run so interactive drivers can persist and replay the compacted
	// boundary on subsequent turns instead of re-sending and re-summarizing the
	// dropped middle on every turn.
	compactions []CompactionRecord
	// runLocalParts tracks the first-part pointer of every transient run-local
	// message injected into the live message slice (user_prompt_submit hook
	// output, per-run working-dir/date tail, post-compaction plan reannouncement,
	// enforcement nudges) that is never projected into Result.Entries, so
	// CompactionRecord offsets match the persistable message sequence.
	runLocalParts map[*fantasy.MessagePart]bool
	// turnRequest is the text of the request this run answers, noted at run
	// start (noteTurnRequest) so a compaction that summarizes it away can
	// restate it verbatim (turn_request_restate.go). Empty for engines built
	// directly in tests.
	turnRequest string
	// resendFloor, resendPrefix, resendFloorStale and resendFloorNoted carry
	// the checkpoint's floor rule (#1600, see effectiveResendBudget).
	// resendFloor is the resent size measured at the latest floor point: the
	// run's first step (no history yet) or the first step after a compaction.
	// resendPrefix is the smallest floor measured so far — the part of every
	// call no compaction can shed (system prompt, tool schemas, pinned head).
	// It is a minimum on purpose: a post-compaction measurement carries the
	// summary and the kept recent half, so letting it replace the prefix would
	// ratchet a small-prefix run into the floor rule on the strength of its
	// own history. resendFloorStale asks the next step to re-measure (every
	// compaction sets it); resendFloorNoted dedupes the one-time
	// [context_checkpoint_floor] breadcrumb.
	resendFloor      int
	resendPrefix     int
	resendFloorStale bool
	resendFloorNoted bool
	// elidedCallKeys holds the identity (callKey) of every call whose result
	// an elision stubbed, and summarizedCallKeys of every call whose bulky
	// result a resend-budget summary dropped (noteSummarizedCalls).
	// pressureCheckedLen is the length of the history the last
	// context-pressure check handed back: the calls past it are, almost
	// always, the ones the run made since (noteReruns says when not). One of
	// those with an elided identity is a re-run, and sets elisionStopped for
	// the rest of the run; one with a summarized identity sets summaryRerun.
	// Either raises its resend budget (resendBudget); raisedBy names the kind
	// that did (rerunElided, rerunSummarized).
	elidedCallKeys     map[string]bool
	summarizedCallKeys map[string]bool
	pressureCheckedLen int
	elisionStopped     bool
	summaryRerun       bool
	raisedBy           string
	// activeModel is the model the run loop is currently driving — the primary,
	// or the fallback after a resilience swap. Compaction summaries follow it
	// (a swapped run must not keep summarizing on a model that just failed or
	// is circuit-open). nil until Run sets it; readers fall back to model.
	activeModel fantasy.LanguageModel
	// maxCompletionTokens is the run's per-call completion allowance, which the
	// in-round context guard reserves out of the window; the resend checkpoint's
	// window cap reserves the same (#1600). 0 means the default allowance.
	maxCompletionTokens int

	// steerSource is the #785 mid-turn input seam (nil = no steering); its
	// accepted-message state lives on the engine so injections survive
	// enforcement rounds and resilience re-drives within one run.
	steerSource SteerSource
	steerState  steerState

	// modelContextPrefix holds exact-ish token reserves for the run's system
	// prompt and currently registered tool schemas. roundState combines it with
	// the active model window, completion allowance, provider headroom, and the
	// live inner-step messages before every Fantasy provider call (#793).
	modelContextPrefix modelContextPrefixBudget

	// systemPrompt and tools are what every call of the run is sent before its
	// history (setModelContextPrefix), kept so a summary can be asked for
	// behind the same cached prefix (CompactionSummarizeInput.SystemPrompt).
	systemPrompt string
	tools        []fantasy.AgentTool
	// calibration is the run's token calibration (token_calibration.go), nil
	// when the driver did not ask for one. sentHistoryTokens is the estimated
	// size of the history the step in flight was sent.
	calibration       *TokenCalibration
	sentHistoryTokens int
}

// ErrContextBudgetExhausted is returned when a force-compaction has fired on
// maxConsecutiveCompactions rounds in a row without a compaction-free round in
// between.
var ErrContextBudgetExhausted = errors.New("context budget exhausted after repeated compaction")

const (
	// maxConsecutiveCompactions caps how many CONSECUTIVE rounds may each need
	// a force-compaction before the resilience pre-flight surfaces
	// ErrContextBudgetExhausted instead of starting another round.
	maxConsecutiveCompactions = 3
	// compactionKeepTail is how many trailing messages to preserve verbatim.
	compactionKeepTail = 20
)

// providerOptions builds OpenRouter options for the active model slug.
// Reasoning is suppressed for `~`-alias slugs (fantasy drops their thinking
// signatures). The 1M-context beta header is attached when the active slug is
// a long-context Claude.
func (e *engine) providerOptions(modelSlug string) fantasy.ProviderOptions {
	opts := &openrouter.ProviderOptions{}

	// Gated on the ACTIVE slug — same rule as thinking below — so a fallback
	// step to a non-long-context model doesn't carry a stray anthropic_beta
	// extra-body field. (Previously keyed on primary-or-fallback, which
	// attached the header to whichever model was active as long as either
	// configured slug was long-context.)
	if anthropicLongContextSlug(modelSlug) {
		if opts.ExtraBody == nil {
			opts.ExtraBody = make(map[string]any)
		}
		opts.ExtraBody["anthropic_beta"] = []string{"context-1m-2025-08-07"}
	}
	// Extended thinking (#220): activate Claude's internal chain-of-thought when
	// the run opted in AND the ACTIVE slug is a thinking-capable Claude model.
	// Gated on the active modelSlug (not primary/fallback) so a fallback to a
	// non-Claude model in the same run doesn't carry a stray thinking param. The
	// budget is clamped into Claude's accepted window. Thinking blocks stream back
	// through the existing reasoning callbacks; they are never replayed to the
	// model across turns (replayHistory drops reasoning entries) and fantasy
	// preserves the in-turn thinking signature for tool-use continuation.
	if e.thinkingConfig != nil && e.thinkingConfig.Enabled && supportsExtendedThinking(modelSlug) {
		if opts.ExtraBody == nil {
			opts.ExtraBody = make(map[string]any)
		}
		opts.ExtraBody["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": ClampThinkingBudget(e.thinkingConfig.BudgetTokens),
		}
	}
	if sid := openRouterSessionID(e.conversationID, e.taskID); sid != "" {
		if opts.ExtraBody == nil {
			opts.ExtraBody = make(map[string]any)
		}
		opts.ExtraBody["session_id"] = sid
	}
	opts.Provider = upstreamPinFor(modelSlug)
	return fantasy.ProviderOptions{openrouter.Name: opts}
}

// openRouterSessionID derives an opaque, deterministic OpenRouter sticky-routing
// session_id (<=256 chars) from the active conversation or task id. Hashing with
// SHA-256 keeps raw internal Fleet UUIDs off the wire while letting OpenRouter
// activate sticky upstream routing on the very first request of a multi-turn
// conversation or scheduled run instead of waiting for an initial cache hit.
func openRouterSessionID(conversationID, taskID string) string {
	switch {
	case strings.TrimSpace(conversationID) != "":
		sum := sha256.Sum256([]byte("chat:" + strings.TrimSpace(conversationID)))
		return "chat-" + hex.EncodeToString(sum[:16])
	case strings.TrimSpace(taskID) != "":
		sum := sha256.Sum256([]byte("task:" + strings.TrimSpace(taskID)))
		return "task-" + hex.EncodeToString(sum[:16])
	default:
		return ""
	}
}

// compactionHeadLen returns how many leading messages to preserve verbatim
// during compaction (the system prompt + initial task framing).
func compactionHeadLen(messages []fantasy.Message) int {
	if len(messages) == 0 {
		return 0
	}
	// Keep the first user/system framing message.
	return 1
}

// snapCutForward returns the nearest index >= idx at which messages can be
// split without separating an assistant message's ToolCallParts from their
// tool-role results. fantasy keeps a call's results in the tool-role messages
// immediately following the assistant message that issued it, so a cut is safe
// exactly when it does not land ON a tool-role message: advancing past any
// tool messages keeps the whole exchange on the earlier side. Providers reject
// a history whose tool results lost their call (or vice versa) with a 400 that
// classifyStreamError treats as fatal, so an unsafe cut in a compaction kills
// the very run compaction was rescuing (#1106). Shared by both compaction
// paths and the #785 steering re-injection (steeringStep), which needs the
// same boundary rule for a mid-slice insert.
func snapCutForward(messages []fantasy.Message, idx int) int {
	for idx < len(messages) && messages[idx].Role == fantasy.MessageRoleTool {
		idx++
	}
	return idx
}

// snapCutBackward is snapCutForward's mirror: the nearest safe cut at or
// before idx. Retreating off a tool-role message stops on the assistant
// message carrying the calls, so the whole exchange lands on the LATER side
// of the cut — the direction to prefer when the later side is the verbatim
// kept slice, because it widens what survives instead of dropping fresh
// results.
func snapCutBackward(messages []fantasy.Message, idx int) int {
	for idx > 0 && idx < len(messages) && messages[idx].Role == fantasy.MessageRoleTool {
		idx--
	}
	return idx
}

// CompactionSummarizeInput is what the engine hands the driver's compaction
// summarizer (Deps.CompactionSummarizer). Beyond the droppable middle it
// carries the run-scoped metering capabilities (#1118): the summarizer makes
// its own model call, and before this seam existed that call was invisible to
// the run's accounting — it fired with no RecordUsage and no ceiling check,
// exactly when a run was already huge/expensive.
type CompactionSummarizeInput struct {
	// Droppable is the middle slice being summarized away.
	Droppable []fantasy.Message
	// Model is the model the run is currently driving (the fallback after a
	// resilience swap). A driver summarizer should prefer it over the model it
	// was configured with, so the summary is not bought from a model that just
	// failed or is circuit-open. Nil when the engine has none (direct tests).
	Model fantasy.LanguageModel
	// RecordUsage meters the summarizer's own model call into the SAME run
	// accounting the main loop uses (the counters checkCeilings and
	// Result.Usage read) — the same capability-closure contract as
	// FinalizeInput.RecordUsage: the orchestration state never escapes Run.
	// Nil when the engine has no bound run state (direct-engine tests).
	RecordUsage UsageSink
	// OverCeiling reports whether the run's cost/token ceiling is already met.
	// A driver summarizer MUST degrade to its deterministic placeholder (the
	// truncation path) instead of buying another model call when it returns
	// true: aborting the summary is safe — compaction still inserts a
	// structurally-sound placeholder — whereas an unmetered call past the
	// ceiling is exactly the leak #1118 closes. Nil means "no ceiling
	// information" (direct-engine tests): call freely.
	OverCeiling func() bool
	// CurrentRequest is the request this run answers (noteTurnRequest). In a
	// chat it is the user's latest message, which usually sits outside
	// Droppable — in the kept tail, or restated after the summary — so a
	// summarizer shown only the dropped middle would otherwise take an earlier
	// turn's task (a previous patrol run, an older question) for the goal in
	// progress. Empty when the run noted none.
	CurrentRequest string

	// Prefix, SystemPrompt, Tools, ProviderOptions, MaxCompletionTokens and
	// Temperature are the request the run has been sending, up to and including
	// the messages to summarize: the pinned head and Droppable exactly as they
	// were sent (Droppable itself has signatures and re-attached skill text
	// taken out). A summary asked for as one more user message after Prefix
	// reads it from the provider's prompt cache instead of paying the full
	// input price for it again. Tools carries the governed tools; a summarizer
	// must offer them only through DeclareOnlyTools, which refuses to run any.
	// Prefix is nil when the engine does not know the run's prompt (engines
	// built directly in tests).
	Prefix              []fantasy.Message
	SystemPrompt        string
	Tools               []fantasy.AgentTool
	ProviderOptions     fantasy.ProviderOptions
	MaxCompletionTokens int64
	Temperature         float64
}

// bindRunUsage gives the engine the run's orchestration state so the
// compaction-summarizer seam can meter the summarizer's model call into the
// SAME run accounting and pre-check the same ceilings (#1118). Called once by
// Run before the first round; engines built directly (tests) leave it nil and
// get the zero-capability CompactionSummarizeInput.
func (e *engine) bindRunUsage(orch *orchestrationState) { e.runOrch = orch }

// compactionSummarizeInput assembles the summarizer seam input for droppable,
// closing over the bound run state when present. The usage is attributed to
// the engine's primary model slug — the model the interactive summarizer
// calls (tc.Model) — which is what selects a per-model price override (#297).
//
// prefix is the history as sent up to the end of droppable (see
// CompactionSummarizeInput.Prefix).
func (e *engine) compactionSummarizeInput(prefix, droppable []fantasy.Message) CompactionSummarizeInput {
	// The summary is asked for in a user message of its own, so no Gemini
	// signature is needed, and the summarizer may be another model.
	//
	// Skill text an earlier summary carried is attached again after this one
	// (withSkillsReattached), so the summarizer sees only a line naming it:
	// it neither pays for the text nor restates it.
	in := CompactionSummarizeInput{Droppable: withoutSkillReattachBlocks(withoutGeminiSignatures(droppable)), Model: e.currentModel(), CurrentRequest: e.turnRequest}
	if e.systemPrompt != "" {
		slug := slugOf(e.currentModel())
		in.Prefix = slices.Clone(prefix)
		in.SystemPrompt = e.systemPrompt
		in.Tools = e.tools
		in.ProviderOptions = e.providerOptions(slug)
		in.MaxCompletionTokens = completionTokensForModel(slug, int64(e.maxCompletionTokens))
		in.Temperature = e.temperature
	}
	orch := e.runOrch
	if orch == nil {
		return in
	}
	modelSlug := slugOf(e.currentModel())
	// updateAuxUsage, not updateUsage: the summarizer's spend counts toward the
	// ceilings/totals but its prompt size is not the run's context fill, so the
	// LastStep* signals (context pressure, chat context meter) stay untouched.
	in.RecordUsage = func(u fantasy.Usage, md fantasy.ProviderMetadata) {
		orch.updateAuxUsage(modelSlug, u, md)
	}
	in.OverCeiling = func() bool {
		blocked, _ := orch.checkCeilings()
		return blocked
	}
	return in
}

// noteActiveModel records the model the run is driving from this point on.
// Called at a round's start and at every in-round swap, so a reactive
// compaction inside streamRoundWithResilience (a fallback that then returns
// context_length_exceeded) already summarizes on the fallback, not on the
// primary that just failed or is circuit-open.
func (e *engine) noteActiveModel(m fantasy.LanguageModel) {
	if e == nil || m == nil {
		return
	}
	e.activeModel = m
}

// previewRoundModel returns the model the NEXT round will actually start on:
// the fallback when the primary's circuit is open and a swap is possible (the
// same fast path streamRoundWithResilience takes first thing), else active.
// The run loop notes it BEFORE the pre-round context-pressure check, so a
// compaction summary bought there is bought from the model that will serve
// the round — not from a primary whose circuit is open and would fail the
// summary into the placeholder. Read-only: the swap itself still happens in
// the resilience loop.
func (e *engine) previewRoundModel(active fantasy.LanguageModel, swappedToFallback bool) fantasy.LanguageModel {
	if e == nil || active == nil {
		return active
	}
	if !swappedToFallback && e.healthRegistry != nil && e.fallbackModel != nil &&
		e.healthRegistry.State(active.Model()) == CircuitOpen && canSwapFallback(e, active, swappedToFallback) {
		return e.fallbackModel
	}
	return active
}

// currentModel is the model the run is driving right now: the fallback after a
// swap, else the configured primary.
func (e *engine) currentModel() fantasy.LanguageModel {
	if e.activeModel != nil {
		return e.activeModel
	}
	return e.model
}

// forceCompactMessageHistory runs a head/summary/tail compaction unconditionally
// (the context-too-large recovery path: the provider already rejected the size).
// Uses the engine's compactionSummarizer when set, else a deterministic
// placeholder summary tagged with compactionSummaryPrefix.
func (e *engine) forceCompactMessageHistory(ctx context.Context, messages []fantasy.Message) []fantasy.Message {
	e.lastForcedCompaction = forcedCompactionStats{}
	keepHead := compactionHeadLen(messages)
	if len(messages) <= keepHead+compactionKeepTail+1 {
		return messages
	}
	head := append([]fantasy.Message{}, messages[:keepHead]...)
	// The raw N-from-the-end boundary can land inside a tool exchange, leaving
	// the kept tail starting with orphaned tool results (#1106). Snap BACKWARD
	// first — compactionKeepTail means "at least the recent N messages", so
	// expanding the tail to include the paired tool call preserves that intent
	// where shrinking it would drop the freshest results. Only when the whole
	// middle is tool-role (backward snapping reaches the head — a degenerate,
	// already-invalid history) fall forward so the summary still relieves the
	// pressure that got the prompt rejected.
	tailStart := snapCutBackward(messages, len(messages)-compactionKeepTail)
	if tailStart <= keepHead {
		tailStart = snapCutForward(messages, len(messages)-compactionKeepTail)
	}
	tail := append([]fantasy.Message{}, messages[tailStart:]...)
	middle := messages[keepHead:tailStart]
	if len(middle) == 0 {
		return messages
	}

	summary := e.compactionSummary(ctx, messages[:tailStart], middle, tail,
		"dropped to fit the model's context window after the provider rejected the prompt size.")

	e.logCompactionSummary(summary)
	out, record := e.spliceCompaction(head, middle, tail, summary)
	e.consecutiveCompactions++
	e.lastForcedCompaction = forcedCompactionStats{removed: len(middle), summaryTokens: estimateMessageTokens(summary), keptSkills: record.Skills}
	e.compactions = append(e.compactions, record)
	// The next step re-measures the resend-checkpoint floor (#1600).
	e.resendFloorStale = true
	return out
}

// compactionSummary is the message that stands in for dropped: the engine's
// compactionSummarizer when set, else a deterministic placeholder tagged with
// compactionSummaryPrefix that counts the dropped messages and gives reason
// (the rest of the sentence after "N earlier messages were"). Either way it ends
// with the full text of the skill files dropped read or carried and kept no
// longer shows (skill_reattach.go), so a skill's instructions outlive the
// messages that read them.
//
// prefix is the history as sent up to the end of dropped, for a summarizer
// that asks behind the run's cached prompt.
func (e *engine) compactionSummary(ctx context.Context, prefix, dropped, kept []fantasy.Message, reason string) fantasy.Message {
	var summary fantasy.Message
	if e.compactionSummarizer != nil {
		summary = e.compactionSummarizer(ctx, e.compactionSummarizeInput(prefix, dropped))
	} else {
		summary = fantasy.NewUserMessage(fmt.Sprintf("%s] %s %s %s",
			compactionSummaryPrefix, plural.Count(len(dropped), "earlier message", "earlier messages"), plural.Word(len(dropped), "was", "were"), reason))
	}
	return withSkillsReattached(summary, dropped, kept, skillReattachBudget(e.currentModel()))
}

// spliceCompaction is the head + summary + kept splice both compaction paths
// (forceCompactMessageHistory, proactiveCompactKeeping) share once each has
// chosen its own boundary. It returns head, summary, a fresh task-plan
// re-announcement (when the plan has open items; marked run-local so it is
// never persisted) and kept with any earlier re-announcement dropped, plus the
// CompactionRecord a later turn replays. The record counts head and dropped
// without run-local messages and names the first persistable kept message's
// tool call, so a replay finds the same cut. The caller appends the record and
// updates its own counters; spliceCompaction writes no engine state beyond
// marking the plan message run-local.
func (e *engine) spliceCompaction(head, dropped, kept []fantasy.Message, summary fantasy.Message) ([]fantasy.Message, CompactionRecord) {
	planText := planReannounceText(e.runOrch)
	kept = dropPlanReannounceMessages(kept)
	kept = dropTurnRequestRestateMessages(kept)
	requestText := e.turnRequestRestateText(head, kept)
	persistableKept := e.dropRunLocalMessages(kept)
	firstKeptCallID := ""
	if len(persistableKept) > 0 {
		firstKeptCallID = firstToolCallID(persistableKept[0])
	}
	out := make([]fantasy.Message, 0, len(head)+3+len(kept))
	out = append(out, head...)
	out = append(out, summary)
	if planText != "" {
		planMsg := fantasy.NewUserMessage(planText)
		e.markRunLocalMessages(planMsg)
		out = append(out, planMsg)
	}
	// The run's own request, when the summary just took its last verbatim
	// copy: the pinned head is the conversation's first message, not this
	// turn's (turn_request_restate.go).
	if requestText != "" {
		requestMsg := fantasy.NewUserMessage(requestText)
		e.markRunLocalMessages(requestMsg)
		out = append(out, requestMsg)
	}
	out = append(out, kept...)
	return out, CompactionRecord{
		Head:                len(e.dropRunLocalMessages(head)),
		Removed:             len(e.dropRunLocalMessages(dropped)),
		FirstKeptToolCallID: firstKeptCallID,
		Summary:             messageText(summary),
		Skills:              keptSkillPaths(messageText(summary)),
	}
}

// CompactionRecord describes one head/summary/tail compaction applied to a
// run's message history (proactiveCompactKeeping or forceCompactMessageHistory).
// Interactive drivers persist these on the turn's TurnSummaryContent so
// replayHistory on subsequent turns reconstructs the exact post-compaction
// prefix instead of re-sending (and re-summarizing) the dropped middle on every
// turn.
type CompactionRecord struct {
	Head                int    `json:"head"`
	Removed             int    `json:"removed"`
	FirstKeptToolCallID string `json:"first_kept_tool_call_id,omitempty"`
	Summary             string `json:"summary"`
	// Skills names the skill files whose full text Summary carries
	// (skill_reattach.go). Informational: the replay uses Summary alone; the
	// chat reads Skills to say which skills a compaction kept.
	Skills []string `json:"skills,omitempty"`
}

func (e *engine) compactionsSnapshot() []CompactionRecord {
	if e == nil || len(e.compactions) == 0 {
		return nil
	}
	return append([]CompactionRecord(nil), e.compactions...)
}

func firstToolCallID(m fantasy.Message) string {
	for _, part := range m.Content {
		if tc, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](part); ok && tc.ToolCallID != "" {
			return tc.ToolCallID
		}
	}
	return ""
}

// ApplyCompactionRecords replays persisted CompactionRecord transformations
// against a reconstructed message history, producing the same head + summary +
// kept-tail structure that proactiveCompactKeeping / forceCompactMessageHistory
// built during the originating turn.
func ApplyCompactionRecords(messages []fantasy.Message, compactions []CompactionRecord) []fantasy.Message {
	out := messages
	for _, c := range compactions {
		out = applyCompactionRecord(out, c)
	}
	return out
}

func applyCompactionRecord(messages []fantasy.Message, c CompactionRecord) []fantasy.Message {
	if c.Head < 0 || c.Head >= len(messages)-1 || c.Removed <= 0 || strings.TrimSpace(c.Summary) == "" {
		return messages
	}
	prefix := messages[:c.Head]
	active := messages[c.Head:]
	if c.Removed >= len(active) && c.FirstKeptToolCallID == "" {
		return messages
	}
	relRemoved := min(c.Removed, len(active))
	cutIdx := len(prefix) + relRemoved
	if c.FirstKeptToolCallID != "" {
		if cutIdx >= len(messages) || firstToolCallID(messages[cutIdx]) != c.FirstKeptToolCallID {
			for i := len(prefix) + 1; i < len(messages); i++ {
				if firstToolCallID(messages[i]) == c.FirstKeptToolCallID {
					cutIdx = i
					break
				}
			}
		}
	}
	if cutIdx >= len(messages) {
		return messages
	}
	// Never split a tool exchange: mirror snapCutBackward / snapCutForward on
	// messages[c.Head:] so the kept tail never starts with an orphaned tool
	// result (#1106).
	relCut := snapCutBackward(active, cutIdx-len(prefix))
	if relCut < 1 {
		relCut = snapCutForward(active, cutIdx-len(prefix))
	}
	if relCut < 1 || len(active)-relCut < 1 {
		return messages
	}
	cutIdx = len(prefix) + relCut
	keep := dropPlanReannounceMessages(messages[cutIdx:])
	out := make([]fantasy.Message, 0, len(prefix)+1+len(keep))
	out = append(out, prefix...)
	out = append(out, fantasy.NewUserMessage(c.Summary))
	out = append(out, keep...)
	return out
}

// forcedCompactionStats describes the latest forceCompactMessageHistory call
// for the fleet.context_compacted event the overflow recovery emits; zero when
// that call found nothing to summarize.
type forcedCompactionStats struct {
	removed       int
	summaryTokens int
	keptSkills    []string
}

// planReannouncePrefix tags the post-compaction plan-state message so a later
// compaction can drop a stale copy before inserting a fresh one.
const planReannouncePrefix = "[plan state after compaction"

// planReannounceText renders the post-compaction task-tracker plan-state
// message (#990, borrowed from Prime Agent's post-compaction kernel-state
// announcement). The plan is HOST-side state — it survives the compaction that
// just rewrote the history — but the summarizer may not have preserved it, and
// the finish gate (checkFinishEnforcement) still enforces it; without this the
// model has to remember to call task_tracker view to rediscover the plan it is
// being held to. Empty when no orchestration state is bound (direct-engine
// tests) or the plan has no open items.
func planReannounceText(orch *orchestrationState) string {
	if orch == nil {
		return ""
	}
	rendered, ok := orch.planStateForReannounce()
	if !ok {
		return ""
	}
	return fmt.Sprintf(
		"%s] Your task plan below is host-side state and survived the compaction above. Continue from it; update it with task_tracker as you make progress.\n\n%s",
		planReannouncePrefix, rendered)
}

// dropPlanReannounceMessages filters out earlier plan re-announcements from a
// kept slice so repeated compactions leave at most ONE live plan message (the
// fresh one inserted after the new summary). Only exact user-role messages
// carrying the tag are dropped — they are standalone injected messages, never
// part of a tool exchange, so removal cannot orphan a tool result. Copies
// rather than filtering in place: the proactive path hands this a VIEW into
// the caller's live history slice, which must stay intact if compaction is
// abandoned.
func dropPlanReannounceMessages(messages []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(messages))
	for _, m := range messages {
		if isPlanReannounceMessage(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func isPlanReannounceMessage(m fantasy.Message) bool {
	if m.Role != fantasy.MessageRoleUser {
		return false
	}
	tp, ok := fantasy.AsMessagePart[fantasy.TextPart](firstPart(m))
	return ok && strings.HasPrefix(tp.Text, planReannouncePrefix)
}

func (e *engine) markRunLocalMessages(msgs ...fantasy.Message) {
	if e == nil || len(msgs) == 0 {
		return
	}
	if e.runLocalParts == nil {
		e.runLocalParts = make(map[*fantasy.MessagePart]bool, len(msgs))
	}
	for i := range msgs {
		if len(msgs[i].Content) > 0 {
			e.runLocalParts[&msgs[i].Content[0]] = true
		}
	}
}

func (e *engine) isRunLocalMessage(m fantasy.Message) bool {
	if isPlanReannounceMessage(m) || isTurnRequestRestateMessage(m) {
		return true
	}
	if e == nil || len(e.runLocalParts) == 0 || len(m.Content) == 0 {
		return false
	}
	return e.runLocalParts[&m.Content[0]]
}

func (e *engine) dropRunLocalMessages(messages []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(messages))
	for _, m := range messages {
		if e.isRunLocalMessage(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// firstPart returns a message's first content part (nil-safe).
func firstPart(m fantasy.Message) fantasy.MessagePart {
	if len(m.Content) == 0 {
		return nil
	}
	return m.Content[0]
}

// proactiveCompactResult reports what proactiveCompactKeeping did, so the run
// loop can emit a fleet.context_compacted event with the right metadata.
type proactiveCompactResult struct {
	messages      []fantasy.Message
	removedTurns  int               // how many old messages were summarized away
	summaryTokens int               // estimated token size of the inserted summary
	keptSkills    []string          // skill files whose text the summary carries
	summary       fantasy.Message   // the inserted summary, for the session log
	compacted     bool              // false when there was nothing worth compacting
	dropped       []fantasy.Message // the messages summarized away
}

// proactiveCompactKeeping summarizes the OLDEST HALF of the conversation
// history BEFORE the provider rejects an oversized prompt (#209), preserving
// the pinned head and the recent half verbatim. It mirrors forceCompactMessageHistory's
// head + summary + kept structure but, instead of reacting to a rejection with a
// fixed 20-message tail, it drops the oldest 50% of the messages after the head.
//
// It uses the engine's compactionSummarizer when set, else the deterministic
// placeholder (tagged with compactionSummaryPrefix, so the cache layer treats it
// identically to a reactive summary). A clean proactive compaction RESETS
// consecutiveCompactions: it is not a reactive resilience compaction and must not
// count toward the ErrContextBudgetExhausted cap.
//
// It summarizes source but keeps kept's copy of the head and the recent half.
// The two are the same history message for message, kept with its stale tool
// results elided (#1742): the
// summary is written from the full results, whose identifiers a stub's
// preview may have cut, while the stubs carry on in what is kept.
func (e *engine) proactiveCompactKeeping(ctx context.Context, source, kept []fantasy.Message) proactiveCompactResult {
	if len(kept) != len(source) {
		source = kept
	}
	messages := kept
	head, midpoint, ok := proactiveSplit(source)
	if !ok {
		return proactiveCompactResult{messages: messages}
	}
	droppable := source[head : head+midpoint]
	keep := messages[head+midpoint:]

	summary := e.compactionSummary(ctx, source[:head+midpoint], droppable, keep,
		"summarized to relieve context-window pressure before the prompt overflowed.")

	out, record := e.spliceCompaction(messages[:head], droppable, keep, summary)

	// Proactive compaction is a clean reduction, not a reactive resilience
	// compaction — reset the consecutive counter so it never trips
	// ErrContextBudgetExhausted.
	e.consecutiveCompactions = 0
	// The history just shrank: the next step's resent size is the new floor.
	e.resendFloorStale = true
	e.compactions = append(e.compactions, record)

	return proactiveCompactResult{
		messages:      out,
		removedTurns:  len(droppable),
		summaryTokens: estimateMessageTokens(summary),
		keptSkills:    record.Skills,
		summary:       summary,
		compacted:     true,
		dropped:       droppable,
	}
}

// proactiveSplit is where proactiveCompactKeeping cuts a history: the pinned
// head's length and the count of messages after it that are summarized away.
// ok is false when no safe cut drops a message and keeps one.
//
// The raw midpoint follows the same #1106 boundary rule as
// forceCompactMessageHistory: never split a tool exchange, or the kept half
// starts with tool results whose call was summarized away and the provider
// rejects the compacted prompt. Snap backward first (widening the kept half,
// mirroring the force path's preference for the verbatim side); if that leaves
// nothing droppable, snap forward instead — either direction keeps the
// invariant.
func proactiveSplit(source []fantasy.Message) (head, midpoint int, ok bool) {
	head = compactionHeadLen(source)
	active := source[head:]
	midpoint = snapCutBackward(active, len(active)/2)
	if midpoint < 1 {
		midpoint = snapCutForward(active, len(active)/2)
	}
	return head, midpoint, midpoint >= 1 && len(active)-midpoint >= 1
}

// windowCompactionMinGainFraction is the least share of the history after the
// head that a window compaction must be able to summarize away to be bought.
const windowCompactionMinGainFraction = 0.05

// windowCompactionFutile reports whether a window compaction of messages would
// free next to nothing: what it would summarize away is under
// windowCompactionMinGainFraction of the history after the head. It happens
// inside a turn of few, large tool steps: the cut may not split a tool
// exchange, so the "oldest half" is one short message — typically the summary
// an earlier compaction left. A production patrol turn bought sixteen
// summaries of that summary in twelve minutes, each pause dropping one message
// and none relieving the pressure, before a later cut reached the turn's own
// work. Such a compaction is not bought; the caller treats it as stalled.
//
// skillBudget is the bytes of skill text the summary may carry
// (skillReattachBudget for the run's model).
func windowCompactionFutile(messages []fantasy.Message, skillBudget int, modelSlug ...string) bool {
	slug := ""
	if len(modelSlug) > 0 {
		slug = modelSlug[0]
	}
	head, midpoint, ok := proactiveSplit(messages)
	if !ok {
		return false
	}
	// Sized as the provider is sent it (wireTokens): an oversized stored
	// payload goes out as a small envelope, and counting what is stored would
	// misjudge either side of the cut.
	sent := cloneFantasyMessages(messages[head:])
	reduceHistoricalPayloadsToHardCap(sent, toolNamesByCallID(sent))
	total := estimateModelMessagesTokensForModel(sent, slug)
	if total <= 0 {
		return false
	}
	// The skill text the new summary would carry (skill_reattach.go) comes
	// straight back, so dropping it frees nothing: without this, a summary
	// carrying a long skill would look worth compacting forever. Only the text
	// it would really carry counts, so a copy the kept part makes redundant
	// still counts as gain.
	gain := estimateModelMessagesTokensForModel(sent[:midpoint], slug) - skillReattachTokens(sent[:midpoint], sent[midpoint:], skillBudget)
	return float64(gain) < windowCompactionMinGainFraction*float64(total)
}

// compactionSummaryMessageType tags the session-log copy of a compaction
// summary. The summary stands in for history the model no longer sees, so a
// stored transcript without it cannot explain what the run continued from:
// TWC task b50b6d78 refused a send over "unconfirmed recipients" that no tool
// output mentioned, and only the unlogged summary could have said so.
const compactionSummaryMessageType = "compaction_summary"

// logCompactionSummary appends the summary the model will continue from to the
// session log, after the compaction breadcrumb (when the path writes one).
// Nil-safe through AddMessageWithMetadata, like every other log write here.
func (e *engine) logCompactionSummary(summary fantasy.Message) {
	text := strings.TrimSpace(messageText(summary))
	if text == "" {
		return
	}
	mt := compactionSummaryMessageType
	e.logSession.AddMessageWithMetadata(roleUser, text, nil, nil, &mt, nil, nil, "")
}

// estimateMessageTokens gives a rough token count for a message by summing its
// text-part lengths and dividing by 4 (the usual ~4-chars-per-token heuristic).
// Used only for the fleet.context_compacted event metadata, never for billing
// or for the pressure check (see estimateRequestTokens).
func estimateMessageTokens(m fantasy.Message) int {
	chars := 0
	for _, part := range m.Content {
		if tp, ok := fantasy.AsMessagePart[fantasy.TextPart](part); ok {
			chars += len(tp.Text)
		}
	}
	return chars / 4
}

// estimateRequestTokens is the pre-first-step fallback for the context-pressure
// check (#209): at the top of a turn's first round no provider-reported
// per-call input size exists yet (LastStepPromptTokens is 0), so a chat turn
// that STARTS near the window would otherwise never be checked. It counts what
// the provider will be sent: every model-visible part of the history — tool
// calls and tool results included, which dominate a data-heavy chat — plus the
// system prompt and tool schemas. A text-only count once let a conversation
// carrying ~850K tokens of tool results look small enough to skip, until every
// model rejected it as over-window.
func (e *engine) estimateRequestTokens(messages []fantasy.Message) int {
	return e.estimateRequestTokensForSlug(messages, slugOf(e.currentModel()))
}

func (e *engine) estimateRequestTokensForSlug(messages []fantasy.Message, modelSlug string) int {
	prefix := e.modelContextPrefix
	reserved := prefix.systemTokens + prefix.toolTokens
	plain := estimateBudgetMessagesTokensForModel(messages, prefix, modelSlug) + reserved
	rate := e.calibratedRate(modelSlug)
	if rate <= minTokenCalibration {
		return plain
	}
	// Scaled from the size the messages are sent at, which is what the rate
	// was measured on.
	return max(plain, reserved+int(rate*float64(EstimateHistoryTokens(messages, modelSlug))))
}

// contextPressureResult carries a pre-round context-pressure check's outcome
// back to the run loop: the possibly-compacted history and the updated
// warn-dedupe flag.
type contextPressureResult struct {
	messages []fantasy.Message
	warned   bool
}

// checkContextPressure runs the #209 pre-round context-window pressure check:
// it warns as the prompt nears the active model's window and, above the
// compaction threshold, proactively summarizes the oldest history — BEFORE the
// provider can reject an oversized request.
//
// The size signal is LastStepPromptTokens (the per-CALL input size, overwritten
// each step), never the cumulative PromptTokens, which only grows and would
// ratchet the trigger into a compaction spiral (see the session_log
// token-semantics doc). Before a turn's first step it is 0, so we fall back to
// estimateRequestTokens: that is what makes the check fire on a chat turn that
// STARTS near the window, not only on multi-round runs where a prior step
// reported real usage. Within a round, the window checkpoint
// (compactionCheckpoint) brings the loop back here once a step's real size
// crosses the compaction threshold.
//
// A driver may gate compaction behind an opt-in (requireCompactionOptIn): an
// unattended scheduled run must not silently rewrite its own transcript, so the
// scheduled driver sets that flag and compaction only fires when
// FLEET_SCHEDULED_AUTO_COMPACT is also set — otherwise the run only warns (event
// + a session-log breadcrumb). This is driver-supplied data, NOT a trunk Mode
// branch (see TestSeamPurity_NoModeBranchInTrunk). The `warned` in/out flag
// dedupes the warning across rounds; a successful compaction relieves the
// pressure and resets it.
func (e *engine) checkContextPressure(ctx context.Context, messages []fantasy.Message, activeModel fantasy.LanguageModel, sink *streamSink, warned bool) contextPressureResult {
	out := contextPressureResult{messages: messages, warned: warned}
	e.noteReruns(messages)
	defer func() { e.pressureCheckedLen = len(out.messages) }()
	if activeModel == nil || e.logSession == nil {
		return out
	}
	used := e.logSession.LastStepPromptTokens
	if used <= 0 {
		// The run's orchestration tracks the same per-step size whether or not
		// its policy carries a session; the interactive policy does not, so in
		// chat this is the only provider-reported signal (e.g. after a window
		// checkpoint paused the tool loop mid-turn).
		used = e.runOrch.lastStepInputTokens()
	}
	// A provider-measured size is the last call's input, in the provider's
	// tokens; an estimate counts the whole history in the estimator's. An
	// elision sizes itself differently for each (elideBeforeSummary).
	measured := used > 0
	if used <= 0 {
		used = e.estimateRequestTokensForSlug(messages, slugOf(activeModel))
	}
	if used <= 0 {
		return out
	}
	// summarize is the history a summary after an elision is written from:
	// the one before the stubs (proactiveCompactKeeping).
	summarize := messages

	// Cost-aware trigger (#1534), SCHEDULED runs only (the driver-supplied
	// requireCompactionOptIn is what marks a scheduled engine): the prompt a
	// run resends on every call is compacted once it exceeds the resend budget,
	// whatever the model's window. It is a cost control, not a safety valve, so
	// it is NOT behind the SCHEDULED_AUTO_COMPACT opt-in — that opt-in guards
	// the window-pressure path, which a large-window model never reaches while
	// every call still pays for the whole transcript. Interactive runs keep the
	// window-pressure rule only: a chat's history is the user's to keep.
	//
	// The threshold is the checkpoint's (effectiveResendBudget): once the floor
	// rule applies, compacting at the plain budget would summarize the history
	// at every round start however little of it there is (#1600).
	if e.resendBudgetEnabled() {
		if budget := e.resendBudget(); budget > 0 && used >= e.effectiveResendBudget(budget) {
			pressure := e.withResendFloorFields(map[string]any{evtFieldUsedTokens: used, evtFieldResendBudget: budget, evtFieldTrigger: "resend_budget"}, budget)
			// Stale bulky tool results are replaced with stubs first (#1742);
			// the summary is bought only if that did not free enough.
			if el, ok := e.elideBeforeSummary(messages, used, measured, e.effectiveResendBudget(budget), budget); ok {
				messages = el.messages
				out.messages = messages
				out.warned = false
				e.noteElision(sink, el, used, "resend_budget",
					fmt.Sprintf("budget=%d%s", budget, e.resendFloorCrumb(budget)),
					e.withResendFloorFields(map[string]any{evtFieldResendBudget: budget}, budget))
				if el.enough {
					return out
				}
			}
			if res := e.proactiveCompactKeeping(ctx, summarize, messages); res.compacted {
				out.messages = res.messages
				out.warned = false
				e.noteSummarizedCalls(res.dropped, res.messages)
				e.logSession.AddMessage(roleUser, fmt.Sprintf(
					"[context_compacted] trigger=resend_budget used=%d budget=%d%s removed_turns=%d — the resent prompt exceeded %s; the oldest half of the history was summarized to cut per-call cost",
					used, budget, e.resendFloorCrumb(budget), res.removedTurns, e.resendBudgetName()), nil, nil)
				e.logCompactionSummary(res.summary)
				sink.emit(evtContextCompacted, withKeptSkills(e.withResendFloorFields(map[string]any{
					evtFieldRemovedTurns:  res.removedTurns,
					evtFieldSummaryTokens: res.summaryTokens,
					evtFieldTrigger:       "resend_budget",
					evtFieldUsedTokens:    used,
					evtFieldResendBudget:  budget,
				}, budget), res.keptSkills))
				return out
			} else if !out.warned {
				sink.emit(evtContextPressure, pressure)
				out.warned = true
			}
		}
	}

	window := contextWindowForActiveModel(activeModel)
	if window <= 0 {
		return out
	}

	pct := float64(used) / float64(window)
	pressure := map[string]any{evtFieldUsedTokens: used, evtFieldWindowSize: window, evtFieldPct: pct}
	// An interactive engine compacts where its mid-turn checkpoint pauses: on
	// a smaller window the in-round guard's input allowance sits below the
	// plain threshold, and a pause that found nothing to compact would only
	// pause again on the next step.
	compactAt := e.windowCompactionTokens(window, slugOf(activeModel))
	if e.windowCheckpointActive() {
		if limit := e.windowCheckpointLimit(activeModel); limit > 0 && limit < compactAt {
			compactAt = limit
		}
	}

	switch {
	case used >= compactAt:
		if e.requireCompactionOptIn && !fleetEnv.lookupBool("SCHEDULED_AUTO_COMPACT") {
			if !out.warned {
				sink.emit(evtContextPressure, pressure)
				e.logSession.AddMessage(roleUser, fmt.Sprintf(
					"[context_pressure] used=%d window=%d pct=%.2f — set %s_SCHEDULED_AUTO_COMPACT=1 to enable proactive compaction",
					used, window, pct, CanonicalEnvPrefix), nil, nil)
				out.warned = true
			}
			return out
		}
		// A scheduled run that opted into window compaction elides first too
		// (#1742), with the compaction point as its budget; an interactive
		// engine never does (elideBeforeSummary).
		if el, ok := e.elideBeforeSummary(messages, used, measured, compactAt, compactAt); ok {
			messages = el.messages
			out.messages = messages
			out.warned = false
			e.windowCompactionStalled = false
			e.noteElision(sink, el, used, "window", fmt.Sprintf("window=%d", window),
				map[string]any{evtFieldWindowSize: window})
			if el.enough {
				return out
			}
		}
		res := proactiveCompactResult{messages: messages}
		if !windowCompactionFutile(messages, skillReattachBudget(e.currentModel()), slugOf(activeModel)) {
			res = e.proactiveCompactKeeping(ctx, summarize, messages)
		}
		if res.compacted {
			out.messages = res.messages
			out.warned = false
			e.windowCompactionStalled = false
			e.logCompactionSummary(res.summary)
			sink.emit(evtContextCompacted, withKeptSkills(map[string]any{
				evtFieldRemovedTurns:  res.removedTurns,
				evtFieldSummaryTokens: res.summaryTokens,
				evtFieldTrigger:       "window",
			}, res.keptSkills))
		} else {
			// Nothing compactible (e.g. one enormous message: head + a single
			// active turn — proactiveCompactKeeping's documented no-op), or
			// nothing worth a summary (windowCompactionFutile). Stop pausing
			// the tool loop for a compaction that cannot relieve it, and still
			// surface the pressure so the worst case isn't silent; the reactive
			// overflow path is the only backstop left.
			e.windowCompactionStalled = true
			if !out.warned {
				sink.emit(evtContextPressure, pressure)
				out.warned = true
			}
		}
	case e.atWindowPressureWarn(used, window, slugOf(activeModel)):
		if !out.warned {
			sink.emit(evtContextPressure, pressure)
			out.warned = true
		}
	}
	return out
}

// carryRoundMessages flattens a finished round's step transcript — the
// assistant text/tool-call messages and their tool results, in provider form —
// so the enforcement loop can append it to the NEXT round's input. Reasoning
// parts are dropped, the same rule as the interactive replay path (reasoning
// is UI-only: several providers reject re-sent reasoning blocks and they only
// burn prompt tokens), except for a Gemini thought signature
// (geminiSignatureOnly).
//
// Without this carry, a blocked finish fed the next round ONLY the original
// input plus the nudges: the model saw no record of the tool work it had just
// completed, so it would rationally start the whole task over — observed as a
// 31-minute scheduled run re-downloading and re-computing its entire analysis
// after the audit-confirmation nudge (task 401172db).
func carryRoundMessages(result *fantasy.AgentResult) []fantasy.Message {
	if result == nil {
		return nil
	}
	var out []fantasy.Message
	for _, step := range result.Steps {
		out = append(out, messagesForReplay(step.Messages)...)
	}
	return out
}

// roundCarry is carryRoundMessages with the run's out-of-roster explanations
// in place of fantasy's "tool not found" (#1744). Every consumer of a round's
// transcript (the next round, the finalize hook, the terminal structured
// output, compaction) takes it from here, so each later model call is sent the
// text the model was first sent, and the cached prefix holds.
func (e *engine) roundCarry(result *fantasy.AgentResult) []fantasy.Message {
	return e.outOfRoster.explain(carryRoundMessages(result))
}

// Replay keeps tool evidence while dropping provider-specific reasoning blocks
// (all but a Gemini thought signature, geminiSignatureOnly) and any unexecuted
// ToolCallParts (e.g. a step terminated by FinishReasonLength
// before fantasy dispatched the call, which would otherwise leave an orphaned
// tool_use in the next round's prompt that providers reject with HTTP 400).
// Copy content slices so a later reducer cannot mutate the original transcript.
func messagesForReplay(messages []fantasy.Message) []fantasy.Message {
	var answered map[string]struct{}
	for _, msg := range messages {
		if msg.Role != fantasy.MessageRoleTool {
			continue
		}
		for _, part := range msg.Content {
			if tr, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok && tr.ToolCallID != "" {
				if answered == nil {
					answered = make(map[string]struct{})
				}
				answered[tr.ToolCallID] = struct{}{}
			}
		}
	}
	out := make([]fantasy.Message, 0, len(messages))
	for _, msg := range messages {
		parts := make([]fantasy.MessagePart, 0, len(msg.Content))
		signatures := 0
		for _, part := range msg.Content {
			if _, isReasoning := part.(fantasy.ReasoningPart); isReasoning && msg.Role == fantasy.MessageRoleAssistant {
				if sig, ok := geminiSignatureOnly(part); ok {
					parts = append(parts, sig)
					signatures++
				}
				continue
			}
			if msg.Role == fantasy.MessageRoleAssistant {
				if tc, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](part); ok {
					if _, hasResult := answered[tc.ToolCallID]; !hasResult {
						continue
					}
				}
			}
			parts = append(parts, part)
		}
		// A signature belongs to the call or text after it: with neither left,
		// the message is as empty as one with no parts.
		if msg.Role == fantasy.MessageRoleAssistant && len(parts) == signatures {
			continue
		}
		msg.Content = parts
		out = append(out, msg)
	}
	return out
}

// geminiSignatureOnly returns the Gemini thought signature a reasoning part
// carries, as a reasoning part with the thought text dropped. Replay keeps it
// because Gemini wants a tool call's signature back on later requests of the
// same turn, and newer Gemini models reject a call without it, while a context
// checkpoint and a stream-error resume re-send the turn's calls with no user
// message after them. fantasy keeps the signature in the part's google
// options, and its OpenRouter provider sends it back from there to google/
// models. A model that is not Gemini is shown none (geminiSignatureStep).
func geminiSignatureOnly(part fantasy.MessagePart) (fantasy.ReasoningPart, bool) {
	md := google.GetReasoningMetadata(part.Options())
	if md == nil || md.Signature == "" {
		return fantasy.ReasoningPart{}, false
	}
	return fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{google.Name: md}}, true
}

// isGeminiModel reports whether model is a direct/non-OpenRouter Gemini route
// that expects upstream-minted thought signatures echoed back: a google/gemini
// id on fantasy's Vercel provider, or a gemini model of fantasy's own google
// provider. OpenRouter's google/gemini routes soft-pin across both "Google"
// (Vertex AI) and "Google AI Studio", which encrypt thought signatures with
// incompatible keys (causing HTTP 400 "Corrupted thought signature" on mid-turn
// failover if echoed); when reasoning.encrypted is omitted on OpenRouter,
// OpenRouter's Gemini adapter injects the cross-provider validator bypass
// automatically. Gemma shares the google/ namespace but has no thought
// signatures (see unpinnedOpenWeightsPrefixes), so it is shown none.
func isGeminiModel(model fantasy.LanguageModel) bool {
	if model == nil || model.Provider() == openrouter.Name {
		return false
	}
	id := model.Model()
	if strings.HasPrefix(id, "google/") {
		return strings.HasPrefix(id, "google/gemini")
	}
	return model.Provider() == google.Name && strings.HasPrefix(strings.TrimPrefix(id, "models/"), "gemini")
}

func isGeminiSignature(part fantasy.MessagePart) bool {
	r, ok := fantasy.AsMessagePart[fantasy.ReasoningPart](part)
	return ok && google.GetReasoningMetadata(r.Options()) != nil
}

func hasGeminiSignature(msg fantasy.Message) bool {
	return msg.Role == fantasy.MessageRoleAssistant && slices.ContainsFunc(msg.Content, isGeminiSignature)
}

// withoutGeminiSignatures is messages without the signatures replay kept, for
// a request that has no use for them. Not every route skips such a part:
// OpenRouter sends its other routes an empty reasoning detail of unknown
// format, and its openai/ and xai/ routes "<thoughts></thoughts>" text.
func withoutGeminiSignatures(messages []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(messages))
	for _, msg := range messages {
		if hasGeminiSignature(msg) {
			msg.Content = slices.DeleteFunc(slices.Clone(msg.Content), isGeminiSignature)
			if len(msg.Content) == 0 {
				continue
			}
		}
		out = append(out, msg)
	}
	return out
}

// geminiSignatureStep shows the replayed signatures only to a Gemini model, so
// a fallback that is not Gemini, taken after a Gemini model failed, gets the
// replay it got before they were kept. Request-local, like the reducers after
// it: the run's own history keeps them for a later Gemini step.
func geminiSignatureStep(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	if isGeminiModel(opts.Model) || !slices.ContainsFunc(opts.Messages, hasGeminiSignature) {
		return ctx, fantasy.PrepareStepResult{}, nil
	}
	return ctx, fantasy.PrepareStepResult{Messages: withoutGeminiSignatures(opts.Messages)}, nil
}

// dropTrailingAssistant strips the final message when it is an assistant
// message, so a fallback model doesn't see a half-finished/errored response as
// its own last turn.
func dropTrailingAssistant(messages []fantasy.Message) []fantasy.Message {
	if len(messages) == 0 {
		return messages
	}
	last := messages[len(messages)-1]
	if last.Role != fantasy.MessageRoleAssistant {
		return messages
	}
	return messages[:len(messages)-1]
}

// canSwapFallback reports whether the fallback model is a meaningful alternative
// to the currently active model. Provider identity participates so the same
// model slug on a different configured backend is a valid #703 failover.
func canSwapFallback(e *engine, activeModel fantasy.LanguageModel, alreadySwapped bool) bool {
	_ = alreadySwapped // retained for call-site compatibility; the queue is authoritative.
	if e == nil || e.fallbackModel == nil || activeModel == nil {
		return false
	}
	return e.fallbackModel.Model() != activeModel.Model() ||
		fleetProviderName(e.fallbackModel) != fleetProviderName(activeModel)
}

func (e *engine) takeFallback() fantasy.LanguageModel {
	if e == nil || e.fallbackModel == nil {
		return nil
	}
	next := e.fallbackModel
	if len(e.fallbackModels) > 0 {
		e.fallbackModels = e.fallbackModels[1:]
	}
	if len(e.fallbackModels) > 0 {
		e.fallbackModel = e.fallbackModels[0]
	} else {
		e.fallbackModel = nil
	}
	return next
}

// roundState carries the per-round streaming accumulators. Lean compared to
// cutlass's roundState: the SHARED loop needs text capture + usage accounting;
// the rich live-log / reasoning rendering flows through the run-wide streamSink
// (the Observer + history bridge), which is shared across rounds.
type roundState struct {
	engine    *engine
	orch      *orchestrationState
	maxTokens int64

	// sink forwards this round's streamed events to the Observer and
	// accumulates the run history. Shared across rounds so a multi-round
	// scheduled run builds one coherent transcript. nil is tolerated (the
	// callbacks become no-ops) so the lifted parity tests that build a
	// roundState directly keep working.
	sink *streamSink

	// activeModelSlug is the model this round actually streams with (differs
	// from engine.model after a fallback swap).
	activeModelSlug string
	// Captured before a provider step, after steering. Earlier tool steps are
	// complete at this point; any new tool event invalidates this checkpoint.
	recoveryMessages []fantasy.Message
	recoveryMark     sinkMark
	recoverySteps    int
	priorSteps       int
	systemPrefix     int
}

func (r *roundState) checkpointStep(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	r.recoveryMessages = messagesForReplay(opts.Messages[r.systemPrefix:])
	if r.engine != nil {
		r.engine.stepMessages = slices.Clone(opts.Messages[r.systemPrefix:])
	}
	r.recoveryMark = r.sink.mark()
	r.recoverySteps = opts.StepNumber
	return ctx, fantasy.PrepareStepResult{}, nil
}

func (r *roundState) canResume(class streamErrorClass, attempt sinkMark) bool {
	if r.recoverySteps == 0 || r.recoveryMark.toolEvents != r.sink.toolEventCount() ||
		r.recoveryMark.panickedToolResults != attempt.panickedToolResults {
		return false
	}
	// Contained tool panics can represent a partially executed mutation at an
	// abnormal crash boundary. Ordinary tool error responses in already-completed
	// steps are recorded in recoveryMessages and are not re-executed on resume.
	return class == streamErrorRetryExhausted || class == streamErrorStreamBlip ||
		class == streamErrorContextTooLarge || class == streamErrorProviderRejected ||
		class == streamErrorFatal
}

func newRoundState(e *engine, orch *orchestrationState, maxTokens int64) *roundState {
	return &roundState{engine: e, orch: orch, maxTokens: maxTokens}
}

// ErrCostCeilingExceeded is returned by the budget-guarded PrepareStep to abort
// the stream BEFORE the next paid LLM completion once the run's cost/token
// ceiling is met. The run loop catches it and finishes GRACEFULLY with the
// transcript accumulated so far (it is a clean stop, not a failure) — the same
// way a ctx-cancellation is handled. This is the hard backstop behind the
// soft BeforeToolCall nudge: a model that ignores the nudge (or emits prose with
// no tool call) is still bounded by the budget, matching cutlass's prepareStep
// checkBudget. Sentinel so the loop can errors.Is it.
var ErrCostCeilingExceeded = errors.New("cost/token ceiling exceeded")

// budgetGuardedStep wraps a PrepareStep with a pre-completion ceiling check.
// When the orchestration's ceiling is already met it returns ErrCostCeilingExceeded
// so fantasy aborts before the next completion; otherwise it defers to inner.
func budgetGuardedStep(orch *orchestrationState, inner fantasy.PrepareStepFunction) fantasy.PrepareStepFunction {
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		if orch != nil {
			if blocked, msg := orch.checkCeilings(); blocked {
				return ctx, fantasy.PrepareStepResult{}, fmt.Errorf("%w: %s", ErrCostCeilingExceeded, msg)
			}
		}
		return inner(ctx, opts)
	}
}

// budgetWindDownStep is the soft counterpart of budgetGuardedStep (#990,
// borrowed from Prime Agent's goal budget wind-down): once the run's spend
// crosses budgetWindDownFraction of a configured ceiling, every provider call
// gets a REQUEST-LOCAL wrap-up notice appended to its message tail — the
// model is told to stop starting substantive work while it can still finish
// cleanly, instead of running silently into the hard stop. Request-local by
// design: fantasy rebuilds each step's input, so the notice never enters the
// persisted history, the carried round transcript, or the compaction input.
// A one-shot fleet.budget_winddown event marks the crossing for operators.
// nil-safe on orch (direct-engine tests) and sink.
func budgetWindDownStep(orch *orchestrationState, sink *streamSink) fantasy.PrepareStepFunction {
	if orch == nil {
		return nil
	}
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		if endsWithFinishNotice(opts.Messages) {
			return ctx, fantasy.PrepareStepResult{}, nil
		}
		st := orch.checkBudgetWindDown(budgetWindDownFraction())
		if !st.active {
			return ctx, fantasy.PrepareStepResult{}, nil
		}
		if st.first && sink != nil {
			sink.emit(evtBudgetWindDown, map[string]any{
				evtFieldSpentCostUSD: st.spentCostUSD,
				evtFieldMaxCostUSD:   st.maxCostUSD,
				evtFieldSpentTokens:  st.spentTokens,
				evtFieldMaxTokens:    st.maxTokens,
			})
		}
		messages := append(append([]fantasy.Message(nil), opts.Messages...), fantasy.NewUserMessage(st.windDownNotice()))
		return ctx, fantasy.PrepareStepResult{Messages: messages}, nil
	}
}

// spendCheckpointStep is the one-time soft checkpoint of an attended chat turn
// (RunConfig.SpendCheckpoint): on the first provider call after the turn's
// spend crosses FLEET_CHAT_TURN_CHECKPOINT_USD it appends a request-local
// notice telling the model to stop exploring, report what it has and ask the
// user whether to go on. Unlike the wind-down it does not repeat: a model that
// carries on anyway is bounded by the wind-down and the ceiling as before.
// It yields to the wind-down notice (budgetWindDownStep, which must run
// first): past that point the turn is already being told to finish.
// nil when the run is not opted in; nil-safe on orch and sink.
func spendCheckpointStep(orch *orchestrationState, enabled bool, sink *streamSink) fantasy.PrepareStepFunction {
	if orch == nil || !enabled {
		return nil
	}
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		if n := len(opts.Messages); n > 0 && (isBudgetWindDownNotice(opts.Messages[n-1]) || isFinishNotice(opts.Messages[n-1])) {
			return ctx, fantasy.PrepareStepResult{}, nil
		}
		threshold := chatTurnCheckpointUSD()
		st := orch.checkSpendCheckpoint(threshold)
		if !st.active {
			return ctx, fantasy.PrepareStepResult{}, nil
		}
		if st.first && sink != nil {
			sink.emit(evtSpendCheckpoint, map[string]any{
				evtFieldSpentCostUSD:  st.spentCostUSD,
				evtFieldCheckpointUSD: threshold,
			})
		}
		messages := append(append([]fantasy.Message(nil), opts.Messages...), fantasy.NewUserMessage(spendCheckpointNotice(st.spentCostUSD)))
		return ctx, fantasy.PrepareStepResult{Messages: messages}, nil
	}
}

func approvalModeNoticeStep(orch *orchestrationState) fantasy.PrepareStepFunction {
	if orch == nil {
		return nil
	}
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		orch.mu.Lock()
		sink := orch.approvalSink
		orch.mu.Unlock()
		notifier, ok := sink.(LiveApprovalModeNotifier)
		if !ok || notifier == nil {
			return ctx, fantasy.PrepareStepResult{}, nil
		}
		notice := strings.TrimSpace(notifier.LiveApprovalModeNotice(ctx))
		if notice == "" {
			return ctx, fantasy.PrepareStepResult{}, nil
		}
		messages := append(append([]fantasy.Message(nil), opts.Messages...), fantasy.NewUserMessage(notice))
		return ctx, fantasy.PrepareStepResult{Messages: messages}, nil
	}
}

// stepStopConditions turns the configured per-round step cap into a fantasy
// stop condition. Zero (or negative) means "no cap" — loop until the model
// stops on its own (bounded by the per-turn timeout + cost ceiling). This is
// what wires FLEET_MAX_ITERATIONS / a task's max_iterations into the loop; before
// it, the value was read into config but never applied, so a model that never
// stopped calling tools ran unbounded within a round.
func stepStopConditions(maxIterations int) []fantasy.StopCondition {
	if maxIterations <= 0 {
		return nil
	}
	return []fantasy.StopCondition{fantasy.StepCountIs(maxIterations)}
}

// maxResendCheckpoints bounds how many times one run may pause its tool loop
// for a resend-budget compaction. Each checkpoint costs one summarizer call and
// a cold prompt cache on the next step, so a run that keeps re-filling the
// budget is capped; past the cap the loop simply runs on, governed by the
// cost/token ceilings exactly as before this feature.
const maxResendCheckpoints = 40

// checkpointThreshold is the per-call prompt size (fresh + cache-read input) at
// which the round's tool loop pauses so the run loop can compact before the
// next call, or 0 when no checkpoint applies:
//   - SCHEDULED engine: the resend budget (effectiveResendBudget), a cost
//     control (#1534); 0 when the budget is disabled.
//   - INTERACTIVE engine: the window-compaction threshold of the active
//     model's context window, clamped to the in-round guard's input
//     allowance (windowCheckpointLimit). A chat turn is a single round, so without this
//     its pre-round pressure check runs once while dozens of tool steps grow
//     the prompt past the window inside the round. Inert after a window
//     compaction found nothing to summarize (windowCompactionStalled).
func (e *engine) checkpointThreshold(activeModel fantasy.LanguageModel) int {
	if !e.windowCheckpointActive() {
		budget := e.resendBudget()
		if budget <= 0 {
			return 0
		}
		return e.effectiveResendBudget(budget)
	}
	if activeModel == nil || e.windowCompactionStalled {
		return 0
	}
	return e.windowCheckpointLimit(activeModel)
}

// windowCheckpointActive reports whether the round's checkpoint is the
// window-pressure one rather than the resend budget: always for an interactive
// engine, and for a scheduled engine whose operator turned the resend budget
// off (FLEET_CONTEXT_RESEND_BUDGET_TOKENS=0) and opted into proactive
// compaction (FLEET_SCHEDULED_AUTO_COMPACT=1) — "compact only near the
// model's limit". A scheduled run is one round of many tool steps, so without
// this its window compaction would be checked only at round start and a long
// run could grow past the window before the next one.
func (e *engine) resendBudgetEnabled() bool {
	return e != nil && (e.requireCompactionOptIn || e.enableResendBudget)
}

func (e *engine) windowCheckpointActive() bool {
	if !e.resendBudgetEnabled() {
		return true
	}
	return contextResendBudgetTokens() <= 0 && (!e.requireCompactionOptIn || fleetEnv.lookupBool("SCHEDULED_AUTO_COMPACT"))
}

// compactionCheckpoint returns the StopCondition that pauses a round's tool
// loop at checkpointThreshold, or nil when no checkpoint applies.
func (e *engine) compactionCheckpoint(input []fantasy.Message, activeModel fantasy.LanguageModel) fantasy.StopCondition {
	if e.windowCheckpointActive() {
		if e.checkpointThreshold(activeModel) <= 0 {
			return nil
		}
		inputHistory := historyAfterHead(input)
		return func(steps []fantasy.StepResult) bool {
			if e.resendCheckpoints >= maxResendCheckpoints {
				return false
			}
			return stepAtResendBudget(steps, e.checkpointThreshold(activeModel), inputHistory)
		}
	}
	return e.resendBudgetCheckpoint(input)
}

// resendBudgetCheckpoint returns the StopCondition that pauses a SCHEDULED
// run's tool loop once a step's prompt (fresh + cache-read input) reaches the
// resend budget, or nil when the checkpoint does not apply (interactive engine,
// budget disabled). The interactive engine's window checkpoint is the other
// branch of compactionCheckpoint.
//
// Why a stop condition: the cost-aware compaction (#1534) runs in
// checkContextPressure BEFORE a round, but a scheduled run is one fantasy round
// of a hundred-plus tool steps until the policy rejects the finish — so it
// compacted at most once per verifier round while the per-call prompt grew
// unbounded in between (a prod page refresh: one compaction at step 55, then 78
// steps at ~150K tokens each, $8, dead-lettered on the token ceiling). Stopping
// the round at the budget hands control back to the run loop, which compacts
// and resumes the SAME conversation (see run.go's checkpoint branch), so the
// budget bounds every call's size rather than the first call after a round.
//
// Only a tool-calls finish qualifies: a step that produced the final answer
// ends the round on its own and must not be re-driven. The size it compares
// against is effectiveResendBudget, not the raw budget (#1600), and input is
// the round's input history, which the minResendCheckpointHistory guard counts.
func (e *engine) resendBudgetCheckpoint(input []fantasy.Message) fantasy.StopCondition {
	if !e.resendBudgetEnabled() {
		return nil
	}
	budget := e.resendBudget()
	if budget <= 0 {
		return nil
	}
	inputHistory := historyAfterHead(input)
	return func(steps []fantasy.StepResult) bool {
		if e.resendCheckpoints >= maxResendCheckpoints {
			return false
		}
		return stepAtResendBudget(steps, e.effectiveResendBudget(budget), inputHistory)
	}
}

// resendBudgetRerunFactor is how much resendBudget grows a run's resend
// budget once the run re-runs a call whose result an elision stubbed or a
// resend-budget summary dropped, and
// resendRaiseWindowMargin is how far, as a share of the configured budget, the
// raised budget stays below the active model's input limit.
const (
	resendBudgetRerunFactor = 3
	resendRaiseWindowMargin = 0.3
)

// resendBudget is the run's resend budget: FLEET_CONTEXT_RESEND_BUDGET_TOKENS
// (0 when the operator turned it off), times resendBudgetRerunFactor for the
// rest of a run that re-ran a call whose result an elision had stubbed or a
// resend-budget summary had dropped (elisionStopped or summaryRerun, set by
// noteReruns).
//
// Such a re-run is a sign the run needs more of its data at once than the
// budget holds. On a recurring task whose model fetched twelve ~25 KB reports
// to build one table (docs/SCHEDULED-COMPACTION-CHECKPOINTS.md), the re-fetch
// put the prompt over the budget again, and the next pause's summary dropped
// other reports, which the model fetched again in turn. Stopping elision alone
// did not end that loop, because the summaries kept it going: up to 19
// summaries and 40 re-fetches in one run. The twelve reports together came to
// about 158K tokens resent, so twice the default budget would pause again just
// as the last one arrived; three times holds them with room for the answer and
// its audit.
//
// The raise stops short of the active model's input limit (resendWindowLimit)
// by resendRaiseWindowMargin of the budget. Past the limit the in-round guard
// trims or refuses a call before the checkpoint could see it, and at the limit
// itself a call the guard has just trimmed can land under it; the margin
// leaves room for a call that grows by less than it to reach the pause first.
// With the default budget, on a 200K window the raise is to about 150K, and on
// a 1M window the cap does not bind. A raise of less than that same margin is
// not made: on a window with no more room than that (128K, say) the run keeps
// the budget it had. A 1M window alone would be no bound, which is why the
// raise is a multiple of the budget.
func (e *engine) resendBudget() int {
	budget := contextResendBudgetTokens()
	if (!e.elisionStopped && !e.summaryRerun) || budget <= 0 {
		return budget
	}
	raised := budget * resendBudgetRerunFactor
	if limit := e.resendWindowLimit(); limit > 0 {
		raised = min(raised, raisedThresholdCap(budget, limit))
	}
	if raised < budget+int(float64(budget)*resendRaiseWindowMargin) {
		return budget // no room on this window for a raise worth making
	}
	return raised
}

// raisedThresholdCap is the highest point a raised budget lets a run pause
// at: the active model's input limit less resendRaiseWindowMargin of the
// configured budget (resendBudget).
func raisedThresholdCap(configured, limit int) int {
	return limit - int(float64(configured)*resendRaiseWindowMargin)
}

// minResendCheckpointHistory is the fewest non-head messages a checkpoint
// needs (#1600). Below it the compaction the pause exists for has next to
// nothing to summarize — proactiveCompactKeeping would trade one exchange for a
// summarizer call and a cold cache — so the loop runs on instead.
const minResendCheckpointHistory = 4

// historyAfterHead counts the messages a compaction may summarize: everything
// after the pinned head (compactionHeadLen).
func historyAfterHead(messages []fantasy.Message) int {
	return len(messages) - compactionHeadLen(messages)
}

// stepAtResendBudget is the checkpoint predicate over a round's steps so far:
// the last step finished with tool calls, its resent prompt (fresh +
// cache-read input) reached threshold, and the history — the round's input
// after the head (inputHistory) plus every step's own messages — holds at
// least minResendCheckpointHistory messages.
func stepAtResendBudget(steps []fantasy.StepResult, threshold, inputHistory int) bool {
	if len(steps) == 0 || threshold <= 0 {
		return false
	}
	last := steps[len(steps)-1]
	if last.FinishReason != fantasy.FinishReasonToolCalls {
		return false
	}
	if int(last.Usage.InputTokens+last.Usage.CacheReadTokens) < threshold {
		return false
	}
	history := inputHistory
	for _, step := range steps {
		history += len(step.Messages)
	}
	return history >= minResendCheckpointHistory
}

// effectiveResendBudget is the resent size at which the checkpoint — and the
// pre-round resend-budget compaction in checkContextPressure — fires (#1600).
//
// The budget is compared with the WHOLE request, yet part of every request is
// not history at all: the system prompt, the tool schemas and the pinned task
// prompt, which no compaction can shed. While that prefix leaves at least half
// the budget for history the threshold is the budget itself, exactly as
// before. Past that, summarizing cannot get a call back under the budget:
// after a compaction the call still carries the prefix, the summary and the
// kept recent half, so the next checkpoint comes after roughly
// (budget − prefix)/2 − summary tokens of growth — a quarter of the budget at
// a half-budget prefix, one step as the prefix nears the budget, and every
// step beyond it. That is what prod saw: a Pages refresh resends ~140K before
// any history exists against the 80K default, and paused on every tool step
// until the 40-pause cap, each pause one summarizer call (~7K completion
// tokens) and a cold cache. The budget then applies to the history alone: the
// checkpoint fires once the resent size has grown by a full budget over the
// floor measured at the latest floor point (the run's first step, or the first
// step after a compaction — see noteResendFloor), so every pause buys a
// budget's worth of history.
//
// The floor rule never lifts the threshold past the active model's
// window-pressure point (window × the compaction threshold): on a smaller
// window, floor + budget can exceed the largest prompt the model accepts, and
// the in-round context guard would fail the run before the checkpoint it waits
// for is reachable. Capped there, and never below the plain budget, so a
// small-window run keeps the pre-#1600 threshold rather than an unreachable one.
// The plain budget is the configured one; a raised budget is capped further
// below the limit (raisedThresholdCap).
func (e *engine) effectiveResendBudget(budget int) int {
	if !e.resendFloorCrowdsBudget() {
		return budget
	}
	configured := contextResendBudgetTokens()
	limit := e.resendWindowLimit()
	threshold := e.resendFloor + min(budget, configured)
	if limit > 0 && threshold > limit {
		threshold = max(configured, limit)
	}
	if budget <= configured {
		return threshold
	}
	// A raised budget (resendBudget) stops short of the limit by the same
	// margin as the raise itself, but never below where the configured budget
	// pauses: once the floor alone is near the limit, that is the limit, as
	// before the raise.
	raised := e.resendFloor + budget
	if limit > 0 {
		raised = min(raised, raisedThresholdCap(configured, limit))
	}
	return max(threshold, raised)
}

// resendWindowLimit is the largest resent size the checkpoint may wait for on
// the active model, or 0 when the window is unknown: the lower of the
// window-pressure point and the input allowance the in-round context guard
// (modelContextBudgetStep) enforces — the window minus the SAME completion and
// provider reserves contextAccounting takes. Past either, the round is reduced
// or refused before StopWhen could observe the threshold.
func (e *engine) resendWindowLimit() int {
	return e.windowCheckpointLimit(e.currentModel())
}

// windowCheckpointLimit is resendWindowLimit for a given model: the lower of
// the window-compaction point and the input allowance modelContextBudgetStep
// enforces. On a window below roughly 320K tokens the allowance is the lower
// one (a 200K window leaves ~173K after the completion and provider
// reserves), so a checkpoint or compaction waiting for the plain 90% would
// never see the step the guard refuses first.
func (e *engine) windowCheckpointLimit(active fantasy.LanguageModel) int {
	window := contextWindowForActiveModel(active)
	if window <= 0 {
		return 0
	}
	limit := e.windowCompactionTokens(window, slugOf(active))
	completion := int64(e.maxCompletionTokens)
	if active != nil {
		completion = completionTokensForModel(active.Model(), completion)
	}
	acct := contextAccounting(modelContextPrefixBudget{}, int(completion), window)
	if allowance := window - acct.completionTokens - acct.providerTokens; allowance < limit {
		limit = allowance
	}
	return limit
}

// chatWindowCaps reports whether the large-window default caps (150K warn,
// 200K compact, lower on a model with a price step: interactiveContextCaps) apply to this engine: an interactive engine, and an in-chat
// patrol turn (enableResendBudget) whose resend budget the operator turned off
// (FLEET_CONTEXT_RESEND_BUDGET_TOKENS=0). A patrol's history is the chat's: it
// is replayed on every tick, so with the budget off and no cap it grew to the
// plain 90% of a 1M window and every tick resent 700K–950K tokens. A scheduled
// engine never qualifies: its history lasts one run, and "compact only near
// the model's limit" is what its operator chose.
func (e *engine) chatWindowCaps() bool {
	if e == nil || e.requireCompactionOptIn {
		return false
	}
	return !e.enableResendBudget || contextResendBudgetTokens() <= 0
}

// windowCompactionTokens returns the window-compaction point for the model slug
// with the given context window: window × contextCompactionThreshold, capped at
// the model's interactive compaction cap (interactiveContextCaps: 200K, 90K on
// Haiku 5.5) for chat engines (chatWindowCaps) unless the operator explicitly
// set FLEET_CONTEXT_COMPACTION_THRESHOLD.
func (e *engine) windowCompactionTokens(window int, slug string) int {
	limit := int(float64(window) * contextCompactionThreshold())
	if e.chatWindowCaps() && !fleetEnv.hasExplicitFraction("CONTEXT_COMPACTION_THRESHOLD") {
		_, maxTokens := interactiveContextCaps(slug)
		return min(limit, maxTokens)
	}
	return limit
}

// atWindowPressureWarn reports whether used tokens reached the context-pressure
// warning threshold for window: window × contextPressureWarnThreshold, or the
// model's interactive warning cap (interactiveContextCaps: 150K, 70K on Haiku
// 5.5) on chat engines (chatWindowCaps) when
// FLEET_CONTEXT_PRESSURE_WARN_THRESHOLD is not explicitly overridden.
func (e *engine) atWindowPressureWarn(used, window int, slug string) bool {
	if window <= 0 {
		return false
	}
	if e.chatWindowCaps() && !fleetEnv.hasExplicitFraction("CONTEXT_PRESSURE_WARN_THRESHOLD") {
		if warnAt, _ := interactiveContextCaps(slug); used >= warnAt {
			return true
		}
	}
	return float64(used)/float64(window) >= contextPressureWarnThreshold()
}

// resendFloorCrowdsBudget reports whether the floor rule applies: the stable
// prefix (resendPrefix) takes more than half the budget. It is decided on the
// prefix, never on a post-compaction floor, so a small-prefix run whose kept
// half happens to be large keeps the plain budget (and the behaviour it had
// before #1600) for its whole life. The budget is the configured one, never
// the one a re-run raised (resendBudget): judged against the raised budget, a
// run under the floor rule could leave it for a plain threshold below the one
// it had, and a raise must never lower the point a run pauses at.
func (e *engine) resendFloorCrowdsBudget() bool {
	budget := contextResendBudgetTokens()
	return budget > 0 && e.resendPrefix > 0 && 2*e.resendPrefix > budget
}

// noteResendFloor records a floor point for the checkpoint's floor rule — the
// run's first measured step, and the first step after every compaction — and,
// the first time the stable prefix crowds the budget, writes ONE
// [context_checkpoint_floor] breadcrumb saying what the floor is and what the
// checkpoint now fires at (where the pre-#1600 loop said it with a
// checkpoint/compaction pair on every step). Called from the stream's
// OnStepFinish, which fantasy runs before it evaluates StopWhen, so a floor
// step is judged against the floor it just set and never pauses on its own
// size. Scheduled engines only: nothing else reads the floor.
func (e *engine) noteResendFloor(usage fantasy.Usage) {
	if !e.resendBudgetEnabled() || (e.resendPrefix > 0 && !e.resendFloorStale) {
		return
	}
	resent := int(usage.InputTokens + usage.CacheReadTokens)
	if resent <= 0 {
		// No usage reported: leave the point open for the next measured step.
		return
	}
	e.resendFloorStale = false
	e.resendFloor = resent
	if e.resendPrefix == 0 || resent < e.resendPrefix {
		e.resendPrefix = resent
	}
	budget := contextResendBudgetTokens()
	if e.resendFloorNoted || !e.resendFloorCrowdsBudget() {
		return
	}
	e.resendFloorNoted = true
	e.logSession.AddMessage(roleUser, fmt.Sprintf(
		"[context_checkpoint_floor] floor=%d budget=%d effective_budget=%d — what this run resends before any history (system prompt, tool schemas, task prompt) takes more than half of %s_CONTEXT_RESEND_BUDGET_TOKENS, so summarizing cannot bring a call under the budget; the resend-budget checkpoint now fires once the history has grown by a full budget over the floor, re-measured after each compaction",
		e.resendFloor, budget, e.effectiveResendBudget(e.resendBudget()), CanonicalEnvPrefix), nil, nil)
}

// withResendFloorFields adds the floor rule's fields to a resend-budget event
// payload while the rule applies: the floor the threshold is measured from and
// the threshold itself. Under the plain budget the payload is left exactly as
// it was before #1600.
func (e *engine) withResendFloorFields(payload map[string]any, budget int) map[string]any {
	if e.resendFloorCrowdsBudget() {
		payload[evtFieldResendFloor] = e.resendFloor
		payload[evtFieldEffectiveBudget] = e.effectiveResendBudget(budget)
	}
	return payload
}

// resendFloorCrumb is withResendFloorFields for a session-log breadcrumb: ""
// under the plain budget, else " floor=… effective_budget=…".
func (e *engine) resendFloorCrumb(budget int) string {
	if !e.resendFloorCrowdsBudget() {
		return ""
	}
	return fmt.Sprintf(" floor=%d effective_budget=%d", e.resendFloor, e.effectiveResendBudget(budget))
}

// resendBudgetName names the budget for a resend-budget breadcrumb: the knob,
// or the raised budget once a re-run of an elided or summarized call raised it
// (resendBudget).
func (e *engine) resendBudgetName() string {
	name := CanonicalEnvPrefix + "_CONTEXT_RESEND_BUDGET_TOKENS"
	if raised := e.resendBudget(); raised > contextResendBudgetTokens() {
		return fmt.Sprintf("the run's resend budget (%d, raised from %s after it re-ran %s call)", raised, name, cmp.Or(e.raisedBy, rerunElided))
	}
	return name
}

// resendCheckpointReached names what a checkpoint's resent prompt reached, for
// the run loop's [context_checkpoint] breadcrumb: the budget (resendBudgetName),
// plus the floor and effective budget while the floor rule applies.
func (e *engine) resendCheckpointReached(budget int) string {
	reached := e.resendBudgetName()
	if !e.resendFloorCrowdsBudget() {
		return reached
	}
	return fmt.Sprintf("%s over the prompt floor (floor=%d effective_budget=%d)", reached, e.resendFloor, e.effectiveResendBudget(budget))
}

// consumeResendCheckpoint reports whether a finished round stopped at the
// resend-budget checkpoint rather than on its own — the same predicate the
// StopCondition used, evaluated on the result the loop now holds — and, when
// it did, counts the pause against maxResendCheckpoints. Past the cap it
// returns false and the StopCondition is already inert, so the round falls
// through to the ordinary finish/enforcement path.
//
// The step cap wins a tie: when the round's last step also reached
// maxIterations (counted across this logical round's checkpoints), the pause
// is refused so the round falls through to the cap's ordinary handling — a
// checkpoint must never turn the step cap into a per-pause allowance.
//
// roundSteps is the round's TOTAL step count — the final attempt's steps plus
// any a resilience recovery resumed past (streamRoundOutcome.completedSteps).
// result.Steps alone undercounts a recovered round, which would hand the next
// stream nearly the whole cap again. input is the final attempt's input
// history (streamRoundOutcome.messages), the same slice its StopCondition
// counted.
func (e *engine) consumeResendCheckpoint(result *fantasy.AgentResult, roundSteps int, input []fantasy.Message, activeModel fantasy.LanguageModel) bool {
	if result == nil || e.resendCheckpoints >= maxResendCheckpoints {
		return false
	}
	// So does the finish request's allowance: a pause must not buy a run that
	// has had its finishing steps another round.
	if e.finishExhausted() {
		return false
	}
	threshold := e.checkpointThreshold(activeModel)
	if threshold <= 0 {
		return false
	}
	if roundSteps < len(result.Steps) {
		roundSteps = len(result.Steps)
	}
	if e.maxIterations > 0 && e.checkpointSteps+roundSteps >= e.maxIterations {
		return false
	}
	if !stepAtResendBudget(result.Steps, threshold, historyAfterHead(input)) {
		return false
	}
	e.resendCheckpoints++
	e.checkpointSteps += roundSteps
	return true
}

// roundEndedOnItsOwn resets the checkpoint step accounting: the logical round
// is over (the model finished, or the policy is about to open an enforcement
// round), so the next round starts with the full step budget as before.
func (e *engine) roundEndedOnItsOwn() {
	e.checkpointSteps = 0
}

// roundStopConditions is the round's StopWhen: the step cap (a model that
// never stops calling tools) plus the compaction checkpoint — the resend budget
// for a scheduled engine, the window threshold for an interactive one (see
// checkpointThreshold). fantasy stops on the FIRST condition that holds. input
// is the round's input history (see resendBudgetCheckpoint).
func (e *engine) roundStopConditions(stepLimit int, input []fantasy.Message, activeModel fantasy.LanguageModel) []fantasy.StopCondition {
	stops := e.finishAwareStop(stepStopConditions(stepLimit))
	if cp := e.compactionCheckpoint(input, activeModel); cp != nil {
		stops = append(stops, cp)
	}
	return stops
}

// estimatePromptTokens returns the best available prompt-token estimate for
// scaling the round's first-chunk watchdog: the previous step's provider-
// reported input size when available, or estimateRequestTokens(messages) on
// step 0 of a turn when no step has completed yet.
func (r *roundState) estimatePromptTokens(messages []fantasy.Message) int {
	if r == nil {
		return 0
	}
	promptTokens := 0
	if r.orch != nil {
		promptTokens = r.orch.lastStepInputTokens()
	}
	if promptTokens <= 0 && r.engine != nil {
		switch {
		case r.engine.logSession != nil && r.engine.logSession.LastStepPromptTokens > 0:
			promptTokens = r.engine.logSession.LastStepPromptTokens
		case r.activeModelSlug != "":
			promptTokens = r.engine.estimateRequestTokensForSlug(messages, r.activeModelSlug)
		default:
			promptTokens = r.engine.estimateRequestTokens(messages)
		}
	}
	return promptTokens
}

// reportedUsage is one completion's usage as its finish part reported it.
type reportedUsage struct {
	usage    fantasy.Usage
	metadata fantasy.ProviderMetadata
}

// stream drives one fantasy stream call for the round, wiring the resilience
// retry budget, usage accounting, the prompt-cache prepare step, AND the full
// streaming bridge: text / reasoning / tool-call / tool-result callbacks forward
// to the run's Observer and accumulate into the run history (the part chat's
// session.go::RunTurn owned, now shared by both modes through streamSink).
func (r *roundState) stream(ctx context.Context, ag fantasy.Agent, activeModel fantasy.LanguageModel, messages []fantasy.Message) (*fantasy.AgentResult, error) {
	maxRetries := r.engine.resilience.maxAttempts
	temp := r.engine.temperature
	modelSlug := ""
	if activeModel != nil {
		modelSlug = activeModel.Model()
	}
	r.activeModelSlug = modelSlug
	// The per-call output allowance for THIS model: the run's cap, raised to the
	// model's floor (completionTokensForModel). Sent as MaxOutputTokens and
	// reserved by modelContextBudgetStep below — one value for both.
	maxOutputTokens := completionTokensForModel(modelSlug, r.maxTokens)
	sink := r.sink
	// Usage the provider reported (a completion's finish part) that is not
	// metered yet. A completion is metered when its step closes
	// (OnStepFinish), after its own tool calls ran: those calls are checked
	// against the cost/token ceilings as they stood before the completion,
	// and the next step's budget guard sees it. A step fantasy discards
	// without closing it — the run's context was cancelled (Stop, the turn
	// time limit) while its tools ran — is metered when this round's stream
	// returns, so the cancelled or failed run still accounts for the
	// completion it was billed for. Only fantasy's stream goroutine touches
	// the list (both callbacks run on it, and Stream has returned before the
	// deferred flush).
	var pendingUsage []reportedUsage
	meterPending := func() {
		for _, u := range pendingUsage {
			r.orch.meterStep(activeModel, u.usage, u.metadata)
		}
		pendingUsage = pendingUsage[:0]
	}
	defer meterPending()
	// A provider that accepts the request but never produces a semantic event
	// must not monopolize the run deadline. Once the first event arrives the timer
	// is disarmed and the original context remains authoritative.
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	streamCtx = withToolTiming(streamCtx, sink)
	// The step's calls start in the order the model made them, and only
	// parallel-safe ones overlap (tool_order.go).
	order := &toolOrder{safe: func(name, input string) bool {
		return r.engine.outOfRoster.parallelSafe(r.orch, name, input)
	}}
	streamCtx = withToolOrder(streamCtx, order)
	// The deadline scales with the prompt (#1537): the previous step's input
	// token count is the best available estimate of this call's prompt size; on
	// step 0 of a turn (no prior step in r.orch yet, including multi-turn chat
	// history replay and post-approval resume turns), estimatePromptTokens falls
	// back to the session's last step size or estimateRequestTokens(messages) so
	// a 300K–400K-token conversation is not held to the 0-token 75 s base.
	promptTokens := r.estimatePromptTokens(messages)
	firstChunkTimeout := firstChunkTimeoutFor(promptTokens)
	watchdog := newFirstChunkWatchdog(firstChunkTimeout, cancelStream)
	defer watchdog.stop()
	markFirst := watchdog.markFirst
	var creditsExhaustedRetry atomic.Pointer[fantasy.ProviderError]
	stepLimit := r.engine.maxIterations
	if stepLimit > 0 {
		// The cap spans the resilience attempts of this round AND the
		// checkpoint-ended rounds before it (see engine.checkpointSteps); a run
		// that has spent its whole budget still gets exactly one more step so
		// the cap fires instead of vanishing (stepStopConditions treats <= 0
		// as "no cap").
		stepLimit -= r.priorSteps + r.engine.checkpointSteps
		if stepLimit < 1 {
			stepLimit = 1
		}
	}
	// Sentry breadcrumb (#193): the LLM request trail so a captured exception's
	// event shows which model the agent was driving immediately before the
	// crash. The prompt itself is NEVER attached — only the model slug. No-op
	// when FLEET_SENTRY_DSN is unset (the SDK checks internally).
	observability.AddBreadcrumb(ctx, "llm", "llm request: "+modelSlug, nil)
	if sink != nil {
		sink.progress.noteModel(activeModel)
	}
	result, err := ag.Stream(streamCtx, fantasy.AgentStreamCall{
		Messages:        messages,
		MaxOutputTokens: &maxOutputTokens,
		Temperature:     &temp,
		ProviderOptions: r.engine.providerOptions(modelSlug),
		MaxRetries:      &maxRetries,
		StopWhen:        r.engine.roundStopConditions(stepLimit, messages, activeModel),
		// Set on the call, not the agent: Stream reads the call's repair
		// function only (#1744).
		RepairToolCall: r.engine.outOfRoster.repair(modelSlug, sink),
		// Fantasy's inner backoff-and-retry, surfaced two ways: turn.retry to
		// the Observer (the web client's inline "retrying" badge; journal
		// recovery resets accumulated text on it) and the engine's session-log
		// mirror (newRetryLogger).
		OnRetry: func(providerErr *fantasy.ProviderError, delay time.Duration) {
			if isCreditsExhausted(providerErr) {
				// Credit/quota exhaustion on a retryable status (e.g. HTTP 429
				// insufficient_quota) will not recover during Fantasy's inner
				// backoff: cancel the stream immediately so the round surfaces
				// the exhausted error (or promotes a cross-provider fallback)
				// without sending doomed retries or waiting out the watchdog.
				creditsExhaustedRetry.Store(providerErr)
				cancelStream()
				return
			}
			// The provider ANSWERED — with an error. That is a different
			// story from a model that never starts, and the inner retry
			// backoff (5+10+20+40 s) can outlast the watchdog deadline, so
			// without this the rate-limit / provider-failure card would be
			// replaced by "the model did not start responding" (#1585).
			//
			// The window OPENS here and closes on the way out, because the
			// observers below are synchronous and may block for longer than
			// the backoff they announce. A record bounded by the announced
			// delay up front would expire inside them, and a watchdog firing
			// in that gap would find nothing: the provider's error lost, and
			// a silent-model card with status_code 0 in its place.
			//
			// Deferred rather than written after the calls, so the real
			// deadline lands even if an observer panics — an open-ended
			// record left behind would go on explaining a silence the
			// provider had nothing to do with. It is measured from the
			// closing call because fantasy begins its sleep only once these
			// return, which keeps the observers' own execution time from
			// being charged to the backoff.
			watchdog.noteProviderErrorSeen(providerErr)
			defer watchdog.closeProviderErrorWindow(delay)
			emitTurnRetry(sink, providerErr, delay, nil)
			if cb := r.engine.onRetry; cb != nil {
				cb(providerErr, delay)
			}
		},
		OnTextDelta: func(_, text string) error {
			markFirst()
			if sink != nil {
				sink.onTextDelta(text)
			}
			return nil
		},
		OnReasoningStart: func(id string, content fantasy.ReasoningContent) error {
			markFirst()
			if sink != nil {
				sink.onReasoningStart(id, content.Text)
			}
			return nil
		},
		OnReasoningDelta: func(id, text string) error {
			if sink != nil {
				sink.onReasoningDelta(id, text)
			}
			return nil
		},
		OnReasoningEnd: func(id string, content fantasy.ReasoningContent) error {
			if sink != nil {
				sink.onReasoningEnd(id, content.Text)
			}
			return nil
		},
		OnToolCall: func(tc fantasy.ToolCallContent) error {
			markFirst()
			order.issue(tc)
			if sink != nil {
				sink.onToolCall(tc.ToolCallID, tc.ToolName, tc.Input)
			}
			return nil
		},
		OnToolResult: func(tr fantasy.ToolResultContent) error {
			markFirst()
			order.noteResult(tr.ToolCallID, tr.ToolName)
			if sink != nil {
				text, isErr := safeToolResultText(tr, sink.attribution)
				sink.onToolResult(tr.ToolCallID, tr.ToolName, text, isErr)
			}
			return nil
		},
		// The provider reports a completion's usage in its finish part. It is
		// recorded here and metered when the step closes (OnStepFinish), or —
		// for a step fantasy abandons with ctx.Err() because a Stop or the
		// turn time limit landed while its tools ran, so OnStepFinish never
		// fires — when the stream returns (pendingUsage above). Each finish
		// part is metered exactly once either way.
		OnStreamFinish: func(usage fantasy.Usage, _ fantasy.FinishReason, metadata fantasy.ProviderMetadata) error {
			pendingUsage = append(pendingUsage, reportedUsage{usage: usage, metadata: metadata})
			return nil
		},
		OnStepFinish: func(step fantasy.StepResult) error {
			order.reset()
			sink.onStepFinish()
			meterPending()
			r.engine.noteFinishStep()
			if sink != nil {
				sink.progress.emit()
			}
			r.engine.noteResendFloor(step.Usage)
			r.engine.noteTokenCalibration(modelSlug, step.Usage)
			return nil
		},
		PrepareStep: budgetGuardedStep(r.orch, chainPrepareStepFunctions(
			func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
				// Fantasy prepends its system message on each Agent.Stream call.
				// Strip only that added prefix when resuming, never caller history.
				if opts.StepNumber == 0 && len(opts.Messages) == len(messages)+1 && opts.Messages[0].Role == fantasy.MessageRoleSystem {
					r.systemPrefix = 1
				}
				return ctx, fantasy.PrepareStepResult{}, nil
			},
			// A refused out-of-roster call's result says which gate removed
			// the tool (#1744). Ahead of the recovery checkpoint, the
			// reducers and the cache markers, so they all see the explained
			// history.
			r.engine.outOfRoster.explainStep,
			// Steering (#785) runs before the reducers so an injected user
			// message is budget-accounted and cache-marked like any other
			// history — and never observed by a provider before its durable
			// queued->injected flip landed. nil-safe (nil when no source).
			steeringStep(r.engine.steerSource, &r.engine.steerState, sink),
			r.checkpointStep,
			// The user's finish request (finish_signal.go), ahead of the spend
			// notices, which yield to it.
			r.engine.finishStep,
			// Budget wind-down (#990) appends its request-local wrap-up notice
			// after steering (so a steer lands before it) and before the
			// reducers + cache markers, which must see the final slice. The
			// hard ceiling in budgetGuardedStep above still blocks first once
			// the budget is fully spent.
			budgetWindDownStep(r.orch, sink),
			// The attended chat turn's one-time spend checkpoint; after the
			// wind-down, which it yields to.
			spendCheckpointStep(r.orch, r.engine.spendCheckpoint, sink),
			approvalModeNoticeStep(r.orch),
			// Tool-call inputs that are not JSON objects are normalized before
			// any provider sees them (a raw one 400s the whole request on
			// Anthropic/Bedrock); before the reducers, which size the final slice.
			ToolCallInputSanitizeStep(),
			// After the recovery checkpoint, so a resume keeps the signatures
			// for a Gemini model even when this one is not.
			geminiSignatureStep,
			// Prompt-cache markers must be attached to the reduced message
			// slice, and no provider call may observe the pre-reduction
			// history. opts.Model makes fallback swaps use their own window.
			modelContextBudgetStep(r.engine.modelContextPrefix, int(maxOutputTokens), sink),
			PromptCachingStep(modelSlug,
				// The shared loop is where compaction summaries live (the engine's
				// compaction paths insert them into this history), so the optional
				// 4th breakpoint anchors the summary as a stable boundary between
				// the cached head and the evolving tail. nil = default prefix
				// matcher (isCompactionSummaryMessage).
				WithCompactionSummaryBreakpoint(nil),
				// Gemini weighs the marked prefix against the rest of the
				// prompt; the tool definitions are cached with the prefix.
				WithStablePrefixTokens(r.engine.modelContextPrefix.toolTokens),
			),
			// Last, so it sizes exactly what is sent.
			r.engine.calibrationProbeStep(modelSlug),
		)),
	})
	if exhaustedErr := creditsExhaustedRetry.Load(); exhaustedErr != nil && ctx.Err() == nil {
		return nil, exhaustedErr
	}
	if err != nil && watchdog.timedOut() && ctx.Err() == nil {
		providerErrAtExpiry, providerStatusAtExpiry, creditsExhaustedAtExpiry := watchdog.providerErrorStateAtExpiry()
		return nil, &firstChunkTimeoutError{
			timeout:          firstChunkTimeout,
			promptTokens:     promptTokens,
			cause:            err,
			providerErr:      providerErrAtExpiry,
			providerStatus:   providerStatusAtExpiry,
			creditsExhausted: creditsExhaustedAtExpiry,
		}
	}
	return result, err
}

// firstChunkWatchdog cancels a stream whose provider accepted the request but
// produced no semantic event within the timeout. The first event and the
// timer race for ONE atomic decision (settled): whichever wins owns the
// outcome. Before this, markFirst only called timer.Stop, which returns false
// when the callback has already started — so a timer firing in the same
// instant as the first delta would cancel a stream that had, in fact, started
// producing, and misreport it as a first-chunk timeout.
// providerErrRecord is one indivisible answer to "is the current silence the
// provider's fault, and what did it say": the interval over which the record
// applies, and the status that came with it.
//
// Both ends are needed. `until` is the obvious one — the record covers the
// backoff the error bought and not a moment more. `from` is the subtle one:
// the timer reads the clock before it takes the lock, so an OnRetry that
// starts after the deadline can still win the mutex first, and without a
// start instant its brand-new record would be read as having been live at a
// deadline it postdates. A model that was silent for the whole allowed
// interval would then be reported as rate-limited.
type providerErrRecord struct {
	from             int64 // unix nanos: when the provider error was seen
	until            int64 // unix nanos: when the backoff it bought ends
	status           int
	creditsExhausted bool
}

type firstChunkWatchdog struct {
	// One lock, not a set of atomics, because the verdict and the evidence
	// for it are a single fact. Claiming the decision and reading the
	// provider record under separate atomics let the timer goroutine be
	// descheduled between them: the record could lapse, or a later OnRetry
	// could publish a different one, and the card would then describe state
	// from after the watchdog won rather than state at the deadline.
	mu       sync.Mutex
	settled  bool // true once either the first chunk or the timer claimed the decision
	fired    bool // true only when the TIMER won
	timer    *time.Timer
	onExpire func()

	// A provider error seen before the first chunk, valid only for the BACKOFF
	// it bought. It does not disarm the watchdog — a provider that errors once
	// and then hangs must still be cut off — but while the retry loop is
	// sleeping it records that the silence is not a model thinking, so the run
	// reports what really happened instead of the watchdog's sentinel (#1585).
	//
	// Tied to the backoff rather than the round: fantasy announces a retry and
	// the delay it will sleep, but nothing when the next attempt begins. Two
	// quick 429s followed by an attempt that reasons silently past the
	// deadline must be reported as a silent model, not as rate limiting — so
	// the record expires with the sleep that justified it.
	// ONE publish. Two fields could be read apart: expire() could see a new
	// live interval carrying the previous callback's status, or a status of 0
	// before the new one landed, and report the wrong provider failure.
	providerErr *providerErrRecord
	// Captured at the instant the timer WINS, under the same lock that claims
	// the decision, because that is the only moment the answer is knowable.
	// Reading the live record afterwards — the caller reads it once ag.Stream
	// has unwound the cancelled request — can miss a record that lapsed in
	// between, and two separate reads can disagree with each other, either of
	// which puts "the model never started" on a card for a provider that was
	// throttling us.
	expiredProviderErr *providerErrRecord

	// now is the watchdog's clock: time.Now, replaced only by tests that
	// must place the deadline and the record's window exactly instead of
	// racing a real timer against the scheduler.
	now func() time.Time
}

func newFirstChunkWatchdog(timeout time.Duration, onExpire func()) *firstChunkWatchdog {
	w := &firstChunkWatchdog{onExpire: onExpire, now: time.Now}
	w.timer = time.AfterFunc(timeout, w.expire)
	return w
}

// expire is the timer callback: it cancels only if no chunk has settled the
// decision first.
func (w *firstChunkWatchdog) expire() {
	// Read the clock BEFORE the lock. The deadline instant is when the timer
	// callback began, not when it won a contended mutex; judging the record
	// against a later clock is how a provider error that was still live at
	// the deadline gets reported as a silent model.
	at := w.now().UnixNano()
	w.mu.Lock()
	if w.settled {
		w.mu.Unlock()
		return
	}
	w.settled = true
	w.fired = true
	// The verdict and its evidence are formed in the same critical section,
	// so no concurrent publishProviderErr can slip a different record between
	// them.
	if rec := w.providerErr; rec != nil && rec.from <= at && at < rec.until {
		w.expiredProviderErr = rec
	}
	w.mu.Unlock()
	// Outside the lock: onExpire cancels the request, and publishProviderErr
	// must never block behind it.
	w.onExpire()
}

// markFirst records that the first semantic event arrived. Idempotent; a call
// after the timer has already won is a no-op (the cancel stands).
func (w *firstChunkWatchdog) markFirst() {
	w.mu.Lock()
	claimed := !w.settled
	w.settled = true
	w.mu.Unlock()
	if claimed {
		w.timer.Stop()
	}
}

// reportableProviderStatus is the status THIS provider error reports, and no
// earlier one: fantasy passes nil for a retryable transport failure (DNS, TCP,
// HTTP/2), and carrying a previous 429 forward would have the card call a
// connection reset a rate limit. An HTTP status is three digits; anything
// else is not a status worth reporting.
func reportableProviderStatus(providerErr *fantasy.ProviderError) int {
	if providerErr == nil {
		return 0
	}
	if code := providerErr.StatusCode; code > 0 && code <= 599 {
		return code
	}
	return 0
}

// publishProviderErr swaps in a record. One publish, one immutable value, so
// no reader can pair a new interval with an old status.
func (w *firstChunkWatchdog) publishProviderErr(rec *providerErrRecord) {
	w.mu.Lock()
	w.providerErr = rec
	w.mu.Unlock()
}

func (w *firstChunkWatchdog) noteProviderErrorSeen(providerErr *fantasy.ProviderError) {
	w.publishProviderErr(&providerErrRecord{
		from:             w.now().UnixNano(),
		until:            math.MaxInt64,
		status:           reportableProviderStatus(providerErr),
		creditsExhausted: isCreditsExhausted(providerErr),
	})
}

func (w *firstChunkWatchdog) closeProviderErrorWindow(delay time.Duration) {
	if delay < 0 {
		delay = 0
	}
	until := w.now().Add(delay + providerErrorGrace).UnixNano()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.providerErr == nil {
		return
	}
	w.providerErr = &providerErrRecord{
		from:             w.providerErr.from,
		until:            until,
		status:           w.providerErr.status,
		creditsExhausted: w.providerErr.creditsExhausted,
	}
}

func (w *firstChunkWatchdog) providerErrorStateAtExpiry() (seen bool, status int, creditsExhausted bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.expiredProviderErr == nil {
		return false, 0, false
	}
	return true, w.expiredProviderErr.status, w.expiredProviderErr.creditsExhausted
}

// timedOut reports whether the timer won the decision.
func (w *firstChunkWatchdog) timedOut() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fired
}

func (w *firstChunkWatchdog) stop() { w.timer.Stop() }
