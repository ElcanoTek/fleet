package agent

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The INTERACTIVE driver: a live chat turn over the unified agentcore.Run loop.
// chat's single pass is the 1-round collapse of the shared loop via an
// InteractivePolicy whose CanFinish returns true at round 0. This file assembles
// the interactive seams and COMPLETES the two interactive items P2 stubbed:
//
//   - the finalize hook (leaked-tool-call retry + forced final summary) wired
//     through agentcore.Run's Deps.Finalize; and
//   - chat's head/summary/tail compaction wired through agentcore.Run's
//     Deps.CompactionSummarizer. The shared model-aware PrepareStep independently
//     bounds replay and inner-loop tool context before every provider request.
//
// The interactive turn-loop's SSE streaming, store persistence, and approval
// staging belong to the httpapi/store layers (P6); here we provide the loop
// wiring + the finalize/compaction hooks the unified runtime needs.

// TurnConfig carries the per-turn inputs the interactive driver needs to build
// an agentcore.Run call. The HTTP layer (P6) resolves the model + history and
// supplies an EventSink-backed Observer.
type TurnConfig struct {
	SystemPrompt string
	// Messages is the replayed conversation history + the new user message
	// (built by replayHistory from the stored HistoryEntry rows).
	Messages []fantasy.Message
	// RuntimeDateInMessages reports that Messages already carries today's
	// runtime_today note, persisted with the user entry that brought it
	// (assembleTurnMessages); it becomes agentcore.RunConfig.RuntimeDateInInput.
	// False for callers that build Messages themselves: Run appends the note.
	RuntimeDateInMessages bool
	// EnableResendBudget opts an unattended recurring patrol turn into
	// cost-aware resend-budget compaction (#1534).
	EnableResendBudget bool
	// TokenCalibration and SleepSummarizer are agentcore.RunConfig's and
	// agentcore.Deps' fields of the same names.
	TokenCalibration *agentcore.TokenCalibration
	SleepSummarizer  func(context.Context, agentcore.SleepSummarizeInput) string
	// SpendCheckpoint is agentcore.RunConfig.SpendCheckpoint: a person sent
	// this turn and can answer the question the checkpoint asks.
	SpendCheckpoint bool
	Label           string
	// ConversationID is operator-only panic attribution for the governed run.
	// It is never added to the model prompt or tool arguments.
	ConversationID string

	Model          fantasy.LanguageModel
	FallbackModel  fantasy.LanguageModel
	FallbackModels []fantasy.LanguageModel
	Temperature    float64
	MaxTokens      int
	// HealthRegistry is the cross-turn provider circuit breaker (#267), owned by
	// the Manager and passed on every turn so error frequency accumulates. nil
	// disables the breaker (tests).
	HealthRegistry *agentcore.ProviderHealthRegistry
	// MaxIterations caps the agent steps in the turn's stream (0 = no cap).
	// Wired into agentcore.RunConfig.MaxIterations → the stream's StopWhen.
	MaxIterations int

	// NativeTools are the RAW per-turn native tools (tools.NewTurnTools(sb).Tools).
	// agentcore.Run wraps each in the InteractivePolicy gate; do NOT pre-wrap.
	NativeTools []fantasy.AgentTool
	Sandbox     *sandbox.Sandbox

	// MCP wiring: the local shared client (default) or injected broker/catalog,
	// plus the per-conversation opt-in selection and catalog gates.
	// agentcore.buildFantasyTools registers the MCP tools through the SAME
	// InteractivePolicy gate as the native tools, so MCP calls get
	// cost/repeat/email/approval enforcement in interactive mode too.
	MCPClient *mcp.Client
	// MCPBroker + MCPCatalog replace the local client's call and discovery sides
	// when bundle MCP runs in the out-of-process broker. Nil preserves the local
	// client default. The governed loop and policy wrapping remain identical.
	MCPBroker       agentcore.MCPBroker
	MCPCatalog      []mcp.ServerTool
	Allowlist       agentcore.MCPAllowlist
	OptionalServers agentcore.MCPOptionalSet
	Selection       agentcore.MCPSelection

	// Overlay is the per-user remote-MCP overlay (#443). When Active, the run
	// advertises the base catalog merged with the overlay's and dispatches via a
	// compositeBroker that routes the overlay's servers (this user's
	// OAuth-connected servers) to the per-run overlay client and bundle servers to
	// the local client or injected broker. nil = no overlay (behavior identical to
	// before the feature). The Manager owns its lifecycle.
	Overlay *RemoteMCPOverlay

	// Persona is the turn's active persona basename (e.g. "assistant"), used to
	// label persona_tool_blocked audit events. PersonaPolicy is the per-persona
	// tool allowlist (Gate-4, #294): nil keeps current behavior (the persona sees
	// every tool the server/credential gates already permit). When set it NARROWS
	// the registered tool roster before the first LLM call. The Manager resolves
	// it from the bundle manifest's personas: block for the turn's persona.
	Persona       string
	PersonaPolicy *agentcore.PersonaToolPermissions
	// HiddenToolSuffixes is agent_policy.interactive_hidden_tools: MCP tools
	// this turn neither offers nor calls. The
	// Manager sets it from agentcore.InteractiveHiddenTools(); nil = none.
	HiddenToolSuffixes []string
	// PrepareEmailAttachments is agentcore.Deps.PrepareEmailAttachments for
	// this turn. The Manager binds it to the
	// conversation's workspace (tools.SnapshotEmailAttachments).
	PrepareEmailAttachments func(args map[string]any) (cleanup func(), err error)

	MaxCostUSD     float64
	MaxTotalTokens int

	// ApprovalStager / MemoryProposer stage critical tool calls + memory
	// proposals for user confirmation (interactive). Wired onto the
	// InteractivePolicy's orchestration so send_email / risky bash /
	// preview_email / suggest_advanced_model / propose_memory route through the
	// approvals + memory tables.
	ApprovalStager agentcore.ApprovalStager
	MemoryProposer agentcore.MemoryProposer

	// NoteProposer stages agent-proposed admin-notes edits (propose_note) in
	// interactive mode too. It is inert since ADR-0111: nothing wires it and no
	// propose_note tool is registered (follow-up FU-42 of #2102).
	NoteProposer agentcore.NoteProposer
	// AuditProtocolRef is the workspace-relative self-audit protocol path the
	// audit guidance names (AuditProtocolRef(protocolsDir)); "" when the bundle
	// ships none.
	AuditProtocolRef string

	// SkillProposer stages agent-drafted personal skills (propose_skill) for
	// the turn's user to review (docs/SKILLS.md phase 3). Registered in
	// lockstep with the propose_skill tool.
	SkillProposer agentcore.SkillProposer

	// ThinkingConfig, when set and Enabled, activates Claude extended thinking
	// (#220) for the turn. nil = off. Resolved by the Manager from the
	// per-conversation override or the global default.
	ThinkingConfig *agentcore.ThinkingConfig

	// TurnJournal is the durable side-effect journal (#798): tool intents
	// commit before dispatch, governed results before the next provider step.
	// nil (tests) = no journaling.
	TurnJournal agentcore.TurnJournal

	// SteerSource is the mid-turn input seam (#785): acknowledged messages
	// inject at PrepareStep boundaries. nil = no steering.
	SteerSource agentcore.SteerSource

	// Finish is agentcore.Deps.Finish: the user's "finish with what you have"
	// request. nil = the turn cannot be asked.
	Finish *agentcore.FinishSignal
	// LiveProgress is agentcore.RunConfig.LiveProgress.
	LiveProgress bool
}

// messagesInput adapts a pre-built message slice to agentcore.InputSource.
type messagesInput struct {
	system   string
	messages []fantasy.Message
	label    string
}

func (m messagesInput) Prompt(_ context.Context) (string, []fantasy.Message, string, error) {
	return m.system, m.messages, m.label, nil
}

// RunInteractiveTurn drives one live chat turn through the SHARED loop with an
// InteractivePolicy (CanFinish true at round 0 → single pass), the interactive
// finalize hook, and chat's compaction summarizer. obs receives the run events.
//
// MCP tools are registered by agentcore.buildFantasyTools from the injected
// catalog or tc.MCPClient plus the opt-in Selection, wrapped in the SAME
// InteractivePolicy gate as the native tools, so cost/repeat/email/approval
// enforcement covers both surfaces.
func RunInteractiveTurn(ctx context.Context, tc TurnConfig, obs agentcore.Observer) (agentcore.Result, error) {
	policy := agentcore.NewInteractivePolicy(tc.MaxCostUSD, tc.MaxTotalTokens, tc.ApprovalStager, tc.MemoryProposer)
	policy.SetAuditProtocolRef(tc.AuditProtocolRef)
	nativeTools := tc.NativeTools
	if tc.NoteProposer != nil {
		policy.SetNoteProposer(tc.NoteProposer)
	}
	// propose_skill under the same lockstep guarantee (docs/SKILLS.md phase 3).
	if tc.SkillProposer != nil {
		policy.SetSkillProposer(tc.SkillProposer)
		nativeTools = append(append([]fantasy.AgentTool{}, nativeTools...), tools.NewProposeSkillTool())
	}

	deps := agentcore.Deps{
		Input:             messagesInput{system: tc.SystemPrompt, messages: tc.Messages, label: tc.Label},
		Observer:          obs,
		Policy:            policy,
		Executor:          NewSandboxExecutor(tc.Sandbox),
		ReadWorkspaceFile: tools.WorkspaceFileReader(tc.Sandbox),
		// Email attachments are checked and copied before every email
		// dispatch, carded or not.
		PrepareEmailAttachments: tc.PrepareEmailAttachments,
		Model:                   tc.Model,
		FallbackModel:           tc.FallbackModel,
		FallbackModels:          tc.FallbackModels,
		MCPClient:               tc.MCPClient,
		MCPBroker:               tc.MCPBroker,
		MCPCatalog:              tc.MCPCatalog,
		Finalize:                buildInteractiveFinalize(tc),
		CompactionSummarizer:    buildInteractiveCompactionSummarizer(tc),
		SleepSummarizer:         tc.SleepSummarizer,
		HealthRegistry:          tc.HealthRegistry,
		TurnJournal:             tc.TurnJournal,
		SteerSource:             tc.SteerSource,
		Finish:                  tc.Finish,
	}

	// Per-user remote-MCP overlay (#443): advertise the shared catalog merged
	// with the overlay's, and dispatch via a compositeBroker so the user's
	// OAuth-connected servers route to the per-run overlay client (holding their
	// bearer) while bundle servers stay on the shared client. The overlay never
	// mutates the shared client, so concurrent users can't cross-contaminate.
	ApplyMCPOverlayWithBase(&deps, tc.MCPClient, tc.MCPBroker, tc.MCPCatalog, tc.Overlay)

	cfg := agentcore.RunConfig{
		ConversationID:      tc.ConversationID,
		Temperature:         tc.Temperature,
		MaxCompletionTokens: tc.MaxTokens,
		MaxIterations:       tc.MaxIterations,
		NativeTools:         nativeTools,
		Allowlist:           tc.Allowlist,
		OptionalServers:     tc.OptionalServers,
		Selection:           tc.Selection,
		PersonaName:         tc.Persona,
		PersonaPolicy:       tc.PersonaPolicy,
		HiddenToolSuffixes:  tc.HiddenToolSuffixes,
		// A chat that runs a connector as several accounts is told which
		// accounts have tools (agentcore/multi_account.go). A selection
		// with one account per server adds nothing to the prompt.
		MultiAccountNotice: true,
		ThinkingConfig:     tc.ThinkingConfig,
		RuntimeDateInInput: tc.RuntimeDateInMessages,
		EnableResendBudget: tc.EnableResendBudget,
		TokenCalibration:   tc.TokenCalibration,
		SpendCheckpoint:    tc.SpendCheckpoint,
		LiveProgress:       tc.LiveProgress,
	}
	return agentcore.Run(ctx, agentcore.ModeInteractive, cfg, deps)
}

// buildInteractiveFinalize returns the agentcore finalize hook implementing
// chat's two recovery paths:
//
//  1. with-tools retry: when the turn produced no surviving user-visible text
//     (either a leaked `call:...{...}` narration that stripped to empty, or a
//     completely empty response after silent thinking / an aborted tool call)
//     AND the run committed no tool event in any round, ask the loop to run
//     one more round WITH tools and the matching nudge
//     (agentcore.FinalizeInput.Redrive) so the intended work actually
//     executes. The hook makes no model call for it: a retry streamed from
//     here had no compaction and no stream-error recovery, and a prompt that
//     outgrew the window in its second step ended the turn. After any
//     committed tool event in the run, the re-drive is suppressed (ADR-0035)
//     and the turn degrades to path 2;
//  2. forced final summary: when the turn executed tool calls and ended with
//     no user-visible text, make one tool-less call with the force-summary
//     nudge to coax out a written answer from those tool results.
//
// The hook captures the model + temp + maxTokens so it can stream the summary
// call. Returns recovered final text (empty keeps the loop's text).
func buildInteractiveFinalize(tc TurnConfig) agentcore.FinalizeHook {
	return func(ctx context.Context, in agentcore.FinalizeInput) (string, error) {
		cleaned := stripLeakedToolCalls(strings.TrimSpace(in.FinalText))
		if cleaned != "" {
			// Real text after stripping any stray leaked fragment: keep it.
			if cleaned != strings.TrimSpace(in.FinalText) {
				return cleaned, nil
			}
			return "", nil
		}

		// No user-visible text. When the run committed NO tool event at all
		// (neither in the finishing round nor in an earlier FinishReasonLength
		// continuation round) and tools are available (or a leaked call was
		// stripped), there is no executed tool work to summarize: jumping
		// straight to the tool-less streamForceFinalSummary strips every tool
		// and instructs the model "Do not call any tools", turning an empty
		// reasoning step into a "tool calls disabled for this turn" failure.
		// The round is run once more WITH tools instead.
		//
		// Once ANY tool event has committed in the run, there is no re-drive:
		// a round that starts over from the turn's instruction could re-issue
		// an executed MCP write and repeat its side effect, the hazard
		// ADR-0035's mark gate suppresses in streamRoundWithResilience. The
		// loop does not offer one then (in.Redrive is nil), and the hook
		// degrades to the tool-less summary below, which sees the executed
		// work in in.Messages and writes it up safely. Like ADR-0035's own
		// mark, the count is deliberately coarse: read-only and staged
		// (never-executed) tool events also suppress the re-drive.
		committedTools := max(in.RoundToolEvents, in.RunToolEvents)
		hasLeakedCall := strings.Contains(in.FinalText, "call:")
		if committedTools == 0 && (hasLeakedCall || len(in.Tools) > 0) {
			nudge := interactiveEmptyTurnRetryNudge
			if hasLeakedCall {
				nudge = interactiveLeakedToolCallNudge
			}
			// The loop runs the retry as one more round of its own, so it has
			// what every round has: compaction when the prompt nears the
			// window, recovery from a provider error, the fallback model.
			if in.Redrive != nil && in.Redrive(nudge) {
				return "", nil
			}
			// The loop has no re-drive left: the retry round ended like this
			// one, and no tool ran in either. Do not ask for a summary of
			// "the work you already did above" when there is none; only a
			// leaked call still gets the tool-less call, which can answer in
			// words what the model tried to do with a tool.
			if !hasLeakedCall {
				return "", nil
			}
		}

		// Otherwise force a tool-less written answer from the work already done.
		return streamBestEffortForceSummary(ctx, tc, in, committedTools > 0)
	}
}

func isFatalFinalizeError(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, agentcore.ErrCostCeilingExceeded)
}

func streamBestEffortForceSummary(
	ctx context.Context,
	tc TurnConfig,
	in agentcore.FinalizeInput,
	completedToolWork bool,
) (string, error) {
	summary, err := streamForceFinalSummary(ctx, tc, in)
	if err != nil {
		if completedToolWork && !isFatalFinalizeError(ctx, err) {
			logging.From(ctx).Error("finalize summary error", "err", err)
			return "", nil
		}
		return summary, err
	}
	return summary, nil
}

// finalizeModel picks the model a finalize recovery call runs on: the model
// the finishing round actually drove (in.Model is the fallback after a
// resilience swap), else the one the turn was configured with.
func finalizeModel(in agentcore.FinalizeInput, configured fantasy.LanguageModel) fantasy.LanguageModel {
	if in.Model != nil {
		return in.Model
	}
	return configured
}

// streamForceFinalSummary makes one tool-less call with the force-summary nudge
// to coax out a written answer. The nudge is appended to in.Messages — the
// conversation as the loop just finished it, carrying the current user message
// AND the round's tool transcript (see agentcore.FinalizeInput.Messages) — so
// the summary is grounded in the question asked and the results the model is
// being told to write up. (One known gap, pre-existing: #785 mid-turn steered
// user messages are injected per-step via PrepareStep and never enter the
// loop's message slice, so recovery calls don't see steer text.) (An earlier PriorHistory/TurnHistory replay lived
// here, but production never populated TurnHistory, so this recovery saw prior
// turns only and fabricated from stale context — #1117. The loop's own message
// slice is the single source of truth; TurnConfig no longer duplicates it.)
// NO in.GuardStep HERE, AND THAT IS DELIBERATE — unlike the with-tools retry,
// which the loop runs as a round under its own guard. Recording the reasoning
// because the asymmetry looks like an oversight and was flagged as one during
// the enterprise security audit:
//
//   - The retry runs WITH tools and can therefore buy an unbounded number of
//     paid completions, so it has to be held to the run's ceilings.
//   - This one is a SINGLE tool-less completion, bounded by tc.MaxTokens
//     (raised to the model's output floor, as each of the loop's steps is),
//     and it is still metered (RecordUsage), so it lands in the ledger like
//     any other call. It also only runs on the canFinish path: a run stopped by
//     ErrCostCeilingExceeded never reaches Finalize (agentcore/run.go), so this
//     cannot be reached after a ceiling has already tripped mid-run.
//
// The worst case is therefore one bounded, accounted completion of overshoot
// when a ceiling is reached on the final step — which is the price of returning
// a usable answer instead of a truncated one. If this ever grows tools or a
// loop, it needs the guard.
func streamForceFinalSummary(ctx context.Context, tc TurnConfig, in agentcore.FinalizeInput) (string, error) {
	model := finalizeModel(in, tc.Model)
	convo := append(append([]fantasy.Message{}, in.Messages...), fantasy.NewUserMessage(interactiveForceFinalSummaryNudge))
	// The turn's cap raised to the model's output floor, as the loop's own
	// steps are: one value for the reserve and the request.
	maxTokens := agentcore.CompletionTokensForModel(model.Model(), int64(tc.MaxTokens))
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt(in.SystemPrompt),
		fantasy.WithPrepareStep(chainPrepareSteps(
			agentcore.ToolCallInputSanitizeStep(),
			agentcore.ModelContextBudgetStep(in.SystemPrompt, nil, int(maxTokens)),
			agentcore.PromptCachingStep(model.Model(), agentcore.WithCompactionSummaryBreakpoint(nil)),
		)),
	)
	temp := tc.Temperature
	var sb strings.Builder
	_, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Messages:        convo,
		MaxOutputTokens: &maxTokens,
		Temperature:     &temp,
		ProviderOptions: agentcore.RoutingProviderOptions(model.Model()),
		OnTextDelta: func(_, text string) error {
			sb.WriteString(text)
			if in.Observer != nil {
				in.Observer.Observe("text.delta", map[string]any{"text": text})
			}
			return nil
		},
		// Meter this recovery call into the run's accounting so its tokens/cost
		// are not invisible to the cost chip (#83). Nil-safe. Metered at the
		// finish part, where the provider reports the usage — the call runs no
		// tools, so no ceiling check sits between the two — so a Stop after
		// the completion arrived still counts it.
		OnStreamFinish: func(usage fantasy.Usage, _ fantasy.FinishReason, metadata fantasy.ProviderMetadata) error {
			if in.RecordUsage != nil {
				in.RecordUsage(usage, metadata)
			}
			return nil
		},
	})
	cleaned := stripLeakedToolCalls(strings.TrimSpace(sb.String()))
	if err != nil {
		return cleaned, err
	}
	return cleaned, nil
}

// interactiveLeakedToolCallNudge / interactiveForceFinalSummaryNudge mirror the
// agent-package finalize.go consts (kept distinct names to avoid colliding with
// the package-level leakedToolCallNudge/forceFinalSummaryNudge that the ported
// finalize.go already defines).
const interactiveLeakedToolCallNudge = leakedToolCallNudge
const interactiveEmptyTurnRetryNudge = emptyTurnRetryNudge
const interactiveForceFinalSummaryNudge = forceFinalSummaryNudge

// buildInteractiveCompactionSummarizer wires chat's head/summary/tail compaction
// into agentcore's compactionSummarizer hook. When the provider rejects the
// prompt as too large, agentcore drops the middle and inserts this summary —
// here a single tool-less model call condensing the droppable middle into a
// brief, tagged so the cache layer treats it as a stable boundary.
func buildInteractiveCompactionSummarizer(tc TurnConfig) func(context.Context, agentcore.CompactionSummarizeInput) fantasy.Message {
	return func(ctx context.Context, in agentcore.CompactionSummarizeInput) fantasy.Message {
		model := summarizerModel(in, tc.Model)
		addendum := chatCompactionCurrentRequestAddendum(in.CurrentRequest)
		// Behind the run's own cached prompt first; the isolated call below
		// pays the full input price for the same messages.
		request := cachedCompactionRequest + addendum
		if containsPriorCompactionSummary(in.Droppable) {
			request += compactionSummarizeUpdateAddendum
		}
		summary := summarizeBehindCachedPrompt(ctx, model, in, request)
		if summary == "" {
			summary = summarizeDroppedMiddleWith(ctx, model, in, addendum)
		}
		// Tag with the compaction prefix so PromptCachingStep's optional
		// compaction-summary breakpoint can find it.
		return fantasy.NewUserMessage(compactionSummaryPrefix + "] " + summary)
	}
}

// summarizerModel picks the model a compaction summary is bought from: the
// model the run is driving right now (agentcore sets in.Model to the fallback
// after a resilience swap), else the one the driver was configured with. A
// summary must not be bought from a model that just failed or is circuit-open.
func summarizerModel(in agentcore.CompactionSummarizeInput, configured fantasy.LanguageModel) fantasy.LanguageModel {
	if in.Model != nil {
		return in.Model
	}
	return configured
}

// compactionSummaryPrefix matches agentcore's compaction-summary marker so the
// inserted message is recognized as a compaction boundary.
const compactionSummaryPrefix = "[context compaction"

// summarizeDroppedMiddle runs one tool-less call to condense the dropped middle.
// On any failure it returns a deterministic placeholder so compaction always
// produces a structurally-sound summary (matching agentcore's fallback).
//
// The summarizer fires exactly when a run is already huge/expensive, so it is
// governed like the finalize recovery calls (#1118):
//   - ceiling pre-check: when the run's cost/token ceiling is already met
//     (in.OverCeiling), it degrades to the deterministic placeholder — the
//     existing truncation path — instead of buying another model call.
//     Aborting the summary is safe here: compaction still drops the middle and
//     inserts a structurally-sound placeholder, so the pressure is relieved
//     either way; only the summary's quality degrades.
//   - metering: a successful call's tokens/cost are recorded into the SAME run
//     accounting the main loop uses (in.RecordUsage), so the cost chip and the
//     ceilings see the summarizer's spend.
func summarizeDroppedMiddle(ctx context.Context, tc TurnConfig, in agentcore.CompactionSummarizeInput) string {
	return summarizeDroppedMiddleWith(ctx, tc.Model, in, "")
}

// buildScheduledCompactionSummarizer is the scheduled driver's counterpart of
// buildInteractiveCompactionSummarizer: the same governed LLM summary (metered
// into the run through RecordUsage), with an addendum for unattended work. It
// exists because scheduled runs wired no summarizer at all, so every
// compaction — reactive or cost-aware — replaced the oldest half of a run's
// history with a one-line placeholder that carried none of its findings: a page
// refresh that compacted at step 55 then re-derived what it had already
// established for 78 more steps.
func buildScheduledCompactionSummarizer(model fantasy.LanguageModel) func(context.Context, agentcore.CompactionSummarizeInput) fantasy.Message {
	return func(ctx context.Context, in agentcore.CompactionSummarizeInput) fantasy.Message {
		summary := summarizeDroppedMiddleWith(ctx, summarizerModel(in, model), in, compactionSummarizeScheduledAddendum)
		return fantasy.NewUserMessage(compactionSummaryPrefix + "] " + scheduledSummaryPreamble + "\n\n" + summary)
	}
}

// scheduledSummaryPreamble ranks the summary below the task prompt. A
// scheduled run has exactly one instruction — the pinned task prompt — while
// the summary is a lossy note written by a call that never saw that prompt.
// Without this line a model read the summary as "the explicit run context":
// TWC task b50b6d78 (2026-10-08) built and validated its report, then refused
// the mandatory send because a summary said its recipients were unconfirmed,
// though the task prompt lists them. Scheduled-only: in chat a later user turn
// can legitimately override the first one.
const scheduledSummaryPreamble = "Notes on this run's earlier steps, written without sight of the task prompt. The task prompt above still governs: where these notes conflict with it, or call something in it missing or unconfirmed, follow the task prompt."

// summarizeDroppedMiddleWith produces the compaction summary for the dropped
// messages with model, appending extraPrompt (may be empty) to the summarizer's
// system prompt. A nil model, an empty droppable set, an over-ceiling run or a
// failed call all yield the deterministic placeholder.
func summarizeDroppedMiddleWith(ctx context.Context, model fantasy.LanguageModel, in agentcore.CompactionSummarizeInput, extraPrompt string) string {
	droppable := in.Droppable
	if model == nil || len(droppable) == 0 {
		return placeholderCompactionSummary(len(droppable))
	}
	if in.OverCeiling != nil && in.OverCeiling() {
		return placeholderCompactionSummary(len(droppable))
	}
	systemPrompt := compactionSummarizePromptFor(droppable) + extraPrompt
	// Raised to the model's output floor: Gemini 4 spends a smaller cap on
	// thinking, and an empty answer here is the placeholder after a billed call.
	maxTokens := agentcore.CompletionTokensForModel(model.Model(), compactionSummaryMaxOutputTokens)
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt(systemPrompt),
		fantasy.WithPrepareStep(agentcore.ModelContextBudgetStep(systemPrompt, nil, int(maxTokens))),
	)
	convo := append(append([]fantasy.Message{}, droppable...), fantasy.NewUserMessage("Produce the summary as instructed above."))
	out, err := agent.Generate(ctx, fantasy.AgentCall{
		Messages:        convo,
		MaxOutputTokens: &maxTokens,
		// Same upstream routing as the run's own calls, so the summary is not
		// served below a slug's precision floor or outside its allow-list.
		ProviderOptions: agentcore.RoutingProviderOptions(model.Model()),
	})
	if err != nil {
		return placeholderCompactionSummary(len(droppable))
	}
	// Meter the summarizer's call into the run accounting so its tokens/cost
	// are not invisible to the cost chip or the ceilings (#1118). Nil-safe.
	if in.RecordUsage != nil {
		in.RecordUsage(out.TotalUsage, out.Response.ProviderMetadata)
	}
	text := strings.TrimSpace(out.Response.Content.Text())
	if text == "" {
		return placeholderCompactionSummary(len(droppable))
	}
	return text
}

// compactionSummaryMaxOutputTokens is the compaction summary's output cap
// before the model's floor (agentcore.CompletionTokensForModel) is applied.
const compactionSummaryMaxOutputTokens int64 = 4096

func placeholderCompactionSummary(n int) string {
	return strings.TrimSpace(
		"earlier messages were dropped to fit the model's context window after the provider rejected the prompt size.",
	) + " (" + strconv.Itoa(n) + " messages compacted)"
}

// compactionSummarizePromptFor selects the compaction summary system prompt:
// the structured initial template, or the iterative UPDATE variant when the
// droppable middle already contains a previous compaction summary (identified
// by compactionSummaryPrefix — proactive compaction inserts each summary right
// after the pinned head, so the next compaction's droppable half carries it).
// The update variant exists because re-summarizing a summary with the generic
// prompt quietly sheds detail each round; treating the previous summary as a
// baseline to update, with explicit preservation rules, keeps early facts
// (file paths, decisions, error messages) alive across repeated compactions.
// (Prompt structure borrowed from Prime Agent's compaction machinery — see
// docs/PRIME-AGENT-COMPARISON.md and issue #990.)
func compactionSummarizePromptFor(droppable []fantasy.Message) string {
	if containsPriorCompactionSummary(droppable) {
		return compactionSummarizeSystemPrompt + compactionSummarizeUpdateAddendum
	}
	return compactionSummarizeSystemPrompt
}

// containsPriorCompactionSummary reports whether any user-role message in the
// slice is a previous compaction summary (its text starts with
// compactionSummaryPrefix — both agentcore's placeholder and the summarizer
// wrapper in buildInteractiveCompactionSummarizer tag summaries that way).
func containsPriorCompactionSummary(messages []fantasy.Message) bool {
	for _, m := range messages {
		if m.Role != fantasy.MessageRoleUser {
			continue
		}
		for _, part := range m.Content {
			if tp, ok := fantasy.AsMessagePart[fantasy.TextPart](part); ok &&
				strings.HasPrefix(tp.Text, compactionSummaryPrefix) {
				return true
			}
		}
	}
	return false
}

// compactionSummarizeSystemPrompt drives the compaction summary call. The
// fixed section structure keeps repeated compactions from drifting into
// freeform prose, and the Critical Context section is what lets the agent
// keep using workspace files whose creating messages are gone.
const compactionSummarizeSystemPrompt = `You are condensing a chat between a user and an AI agent so the conversation can continue with a smaller context.

` + compactionSummarySections + `

` + compactionMiddleOnlyRule + `

` + compactionSummaryRules

// compactionSummarySections is the summary's fixed outline, shared by the
// isolated summarizer and the one that asks behind the run's cached prompt.
const compactionSummarySections = `Produce a structured plain-text summary with these sections (omit a section only when it has no content):

## Goal
What the user is trying to accomplish, in their own terms.

## Constraints & Preferences
Requirements, style choices, and boundaries the user stated.

## Progress
### Done
### In Progress
### Blocked

## Key Decisions
Decisions made and why, including alternatives that were rejected.

## Next Steps
Concrete follow-ups, in order.

## Critical Context
Exact file paths, function names, identifiers, URLs, error messages, and numbers needed to continue. The agent's sandbox workspace (files it wrote) and any persistent Python session keep their state through this summarization — the messages that created them will no longer be visible, so record the paths and variable names worth remembering.`

// compactionMiddleOnlyRule is for a summarizer that is shown the dropped
// messages alone.
const compactionMiddleOnlyRule = `You are shown only the middle of the conversation. Its opening message — the user's original request — stays in front of the agent verbatim, ahead of your summary, and you are not shown it. Summarize what these messages show and nothing about that request: never write that an input, recipient, approval, permission or instruction is missing, unknown, unconfirmed or unauthorized just because it does not appear here. The agent treats your summary as fact, so a guess about the request becomes a false constraint.`

const compactionSummaryRules = `Skill files (skills/<name>/SKILL.md or user-skills/<name>/SKILL.md) are instructions the agent is following. When these messages read one, name the skill and say where the work stands against it, but do not copy, paraphrase or condense its rules: the platform attaches each skill file's full text after your summary. A line "(Skill files attached again after the new summary: …)" marks skill text that is attached again the same way; leave it out of your summary.

Be specific and do not speculate. Preserve exact file paths, function names, and error messages verbatim. Aim for 300–800 words. Do NOT continue the conversation — return only the summary text, no preamble.`

// chatCompactionCurrentRequestAddendum tells a chat's compaction summarizer
// which request the turn is answering. A chat's dropped middle is often an
// EARLIER turn's work — in a chat that runs a patrol, a whole patrol run —
// while the user's latest message sits in the kept tail. Shown only that
// middle, the summarizer wrote the earlier task under "## Goal" with its open
// steps under Next Steps, and the agent then ran the patrol's checks in a
// turn that had asked for a one-off report. Empty when the run noted no
// request, so the summary prompt is unchanged.
func chatCompactionCurrentRequestAddendum(request string) string {
	request = strings.TrimSpace(request)
	if request == "" {
		return ""
	}
	if len(request) > maxSummarizerRequestBytes {
		request = strings.ToValidUTF8(request[:maxSummarizerRequestBytes], "") + "\n…[request truncated]"
	}
	return chatCompactionCurrentRequestPrompt + request + "\n>>>"
}

// maxSummarizerRequestBytes bounds the request quoted to the summarizer. The
// user's own words come first; the cut mostly trims the server-injected blocks
// (workspace inventory, shared files) a chat message carries after them.
const maxSummarizerRequestBytes = 4 * 1024

const chatCompactionCurrentRequestPrompt = `

This is a chat, so these messages can span several earlier turns: separate requests the agent already answered, some of them runs of a scheduled patrol (a user message that begins "[Scheduled patrol:"). The request the agent is working on NOW is the user's latest message, quoted below; the agent still sees it verbatim after your summary. Under "## Goal" state that request. Record an earlier turn's request and its work — an earlier patrol run's checks included — under "### Done" as finished history: never present it as the Goal, as In Progress or as a Next Step unless the latest message asks for it. This holds when a previous summary in these messages names another goal: move that goal under "### Done".

Latest user message:
<<<
`

// compactionSummarizeUpdateAddendum is appended for repeat compactions: the
// droppable middle contains the previous summary, and the call must UPDATE it
// rather than re-summarize from scratch (which sheds a little more early
// detail on every round).
// compactionSummarizeScheduledAddendum tunes the summary for an unattended
// scheduled run: there is no user to re-ask, and the run resumes from the
// summary plus its workspace, so completed steps and their concrete results
// must survive verbatim or the agent redoes (and re-pays for) them.
const compactionSummarizeScheduledAddendum = `

This conversation is an UNATTENDED scheduled task: no user will answer questions, and the agent continues from this summary plus the files in its workspace. Under "Progress / Done" list every completed step WITH its concrete result (numbers computed, files written and their paths, page versions or message ids returned, checks that passed) so nothing is redone. Under "Critical Context" keep every identifier the task still needs that these messages produced: slugs, deal ids, dates and date ranges, expected_version values, upload ids, SHA-256 hashes, recipient addresses a tool looked up, and the exact wording of any error still unresolved. The task prompt itself — its recipients, targets and required actions — is the unseen opening message: it still governs the run, so do not restate, doubt or mark any part of it as pending confirmation. Record which tool calls succeeded so the agent does not repeat a write.`

const compactionSummarizeUpdateAddendum = `

One or more messages beginning with "` + compactionSummaryPrefix + `" are PREVIOUS compaction summaries of still-older history. Treat the newest of them as the baseline and UPDATE it against the messages that follow it:
- PRESERVE all baseline information the newer messages do not supersede.
- Move items between Done / In Progress / Blocked as the newer messages show progress.
- Add new decisions, next steps, and critical context from the newer messages.
- PRESERVE exact file paths, function names, and error messages from the baseline.`
