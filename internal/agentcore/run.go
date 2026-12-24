package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/ElcanoTek/fleet/internal/telemetry"
	"go.opentelemetry.io/otel/trace"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The ONE unified run loop. cutlass's outer enforcement loop is the BASE; chat's
// single pass is the 1-round collapse via an interactive Policy whose CanFinish
// returns true at round 1.
//
//	func Run(ctx, mode, cfg, deps) (Result, error)
//
// Per round: rebuild the fantasy tool list + agent when MCP servers went dirty
// (cutlass mcpServersDirty), stream the round through the resilience layer, then
// ask Policy.CanFinish — when finishing is blocked, inject the enforcement
// messages as the next round's nudges and loop. When CanFinish is true at round
// 0 (interactive), the loop runs exactly one pass.

// maxEnforcementRounds bounds the outer loop (cutlass's value).
const maxEnforcementRounds = 20

// RunConfig is the per-run configuration the loop reads. The DRIVERS build it.
type RunConfig struct {
	// TaskID / ConversationID are opaque run identities used to attribute
	// contained panics in structured operator telemetry and (as a one-way
	// SHA-256 digest) as OpenRouter's sticky-routing session_id. Scheduled
	// drivers set TaskID; interactive drivers set ConversationID. Neither raw
	// ID is sent to the model, tool arguments, or sandbox.
	TaskID         string
	ConversationID string
	// Temperature for the model calls.
	Temperature float64
	// MaxCompletionTokens caps a single completion's output (defaults to
	// DefaultMaxCompletionTokens when zero).
	MaxCompletionTokens int
	// MaxIterations caps the number of agent STEPS (tool-call/model round-trips)
	// within a single round's fantasy stream. 0 = no cap (loop until the model
	// stops on its own, bounded only by the per-turn timeout + cost ceiling).
	// Wired into the stream's StopWhen so a model that never stops calling tools
	// is bounded by the configured budget. Per-round (each enforcement round gets
	// a fresh step budget), matching the legacy chat/cutlass per-turn cap.
	MaxIterations int
	// Allowlist is the per-server tool allowlist (Gate-2).
	Allowlist mcpAllowlist
	// MCPRosterNarrowing, when non-empty, makes Allowlist EXHAUSTIVE and EXACT
	// for this run (#1603): a server is governed only by an entry under its own
	// registered name, with no keying-rule fallback, so one with no entry —
	// including a `<server>_<account>` seat or a prefix-named server loaded
	// mid-run — registers no MCP tools, where an absent entry normally means
	// "allow all". confirm_audit then also refuses a critical action (typed,
	// or legacy by suffix class) naming an MCP tool the run did not register
	// and no registered alias twin or substitute stands in for. The value names the
	// narrowing for the one-time `[roster] <value>: N mcp tools registered`
	// session-log breadcrumb — the scheduled driver sets it to
	// "required_tools_only" from the task's EXECUTION REQUIREMENTS. Native,
	// loader and confirm_audit tools are never affected. Empty = Gate-2 exactly
	// as before.
	MCPRosterNarrowing string
	// OptionalServers is the authoritative catalog of Optional servers.
	OptionalServers mcpOptionalSet
	// Selection is the per-run MCP selection; its server names form the Gate-1
	// opt-in set.
	Selection MCPSelection
	// CredentialAllowlist scopes which (server, account) MCP pairs the run may
	// call (Gate-3, #184). nil = no restriction (inherit global). Only the
	// scheduled driver sets it today; the interactive driver leaves it nil.
	CredentialAllowlist CredentialAllowlist
	// PersonaName is the run's active persona basename (e.g. "code-reviewer"),
	// used only to label persona_tool_blocked audit events. Empty when the run
	// has no persona.
	PersonaName string
	// PersonaPolicy is the per-persona tool allowlist (Gate-4, #294). nil or an
	// empty policy = no narrowing (the persona sees every tool the earlier gates
	// already permitted). When set, it filters the registered tool roster BEFORE
	// the first LLM call so denied tools never appear in the model's tool list,
	// and it equally governs the MCP tools that tool disclosure (#506) defers
	// behind the tool_search/tool_describe/tool_call bridges (#570). It can only
	// SUBTRACT from what the server/credential gates already permitted, never
	// add. The drivers resolve it from the bundle manifest's personas: block.
	PersonaPolicy *PersonaToolPermissions
	// HiddenToolSuffixes are tool-name suffixes (the critical_tools suffix
	// rule) whose MCP tools this run neither offers nor calls: the bundle's
	// agent_policy.interactive_hidden_tools, which the interactive driver
	// sets on a chat turn
	// (interactive_hidden.go). A hidden tool is dropped before the
	// disclosure decision, so it is in neither the tool list nor the
	// tool_search/tool_call registry, and a call to one is refused before
	// the policy gate. Like PersonaPolicy it only SUBTRACTS. Driver-supplied
	// data, not a Mode branch (see TestSeamPurity). nil = no narrowing.
	HiddenToolSuffixes []string
	// MultiAccountNotice asks Run to tell the model when Selection names one
	// server under more than one account (multi_account.go,
	// docs/MULTI-ACCOUNT-CHATS.md): which accounts have tools and how to
	// treat them. The interactive driver sets it; its rules ("ask the user
	// which account") have no one to ask in an unattended run, so the
	// scheduled driver leaves it false and a task that pins several accounts
	// reads the prompt it always did. Driver-supplied data, not a Mode
	// branch (see TestSeamPurity).
	MultiAccountNotice bool
	// IncludeConfirmAudit appends the scheduled confirm_audit tool.
	IncludeConfirmAudit bool
	// RequireCompactionOptIn gates proactive context compaction (#209) behind the
	// FLEET_SCHEDULED_AUTO_COMPACT opt-in. The scheduled driver sets it so an
	// unattended run never silently rewrites its own transcript — without the
	// opt-in it only warns. Interactive leaves it false (compact freely). This is
	// driver-supplied DATA, not a trunk Mode branch (see TestSeamPurity).
	RequireCompactionOptIn bool
	// EnableResendBudget enables cost-aware resend-budget compaction (#1534) for
	// unattended recurring in-chat patrol turns (InputKindChatPatrol) without
	// requiring FLEET_SCHEDULED_AUTO_COMPACT for window compaction. On 1M-window
	// models an in-chat patrol otherwise accumulates 250K–500K tokens of stale
	// history across runs and pays a cold-cache resend on every tick before ever
	// reaching the 90% window threshold.
	EnableResendBudget bool
	// TokenCalibration, when non-nil, scales the size estimate a turn is
	// checked with before its first provider call by the rate measured on the
	// conversation's earlier turns, and measures a fresh one
	// (token_calibration.go). The interactive driver sets it; nil leaves the
	// plain estimate.
	TokenCalibration *TokenCalibration
	// SpendCheckpoint opts the run into the one-time soft spend checkpoint
	// (FLEET_CHAT_TURN_CHECKPOINT_USD, spendCheckpointStep). The notice asks
	// the user a question, so the interactive driver sets it only for a turn a
	// person sent; a patrol, webhook or scheduled run leaves it false and is
	// governed by the wind-down and the ceiling alone.
	SpendCheckpoint bool
	// LiveProgress makes the run emit EventTurnProgress to its Observer after
	// each provider step, tool call and tool result. The chat server sets it
	// for a turn people watch; everything else leaves it off.
	LiveProgress bool
	// LoaderTools are extra always-registered tools (scheduled mcp_list/load).
	LoaderTools []fantasy.AgentTool
	// NativeTools are the mode's native tools (bash/run_python over the run's
	// sandbox, etc.).
	NativeTools []fantasy.AgentTool

	// OutputSchema enables the fail-closed terminal structured-output contract.
	// The ordinary governed agent loop runs first with its full sandboxed tool
	// roster. Once Policy permits finishing, Run performs a bounded terminal
	// phase over the completed transcript with NO ordinary tools available and
	// returns only schema-validated JSON. Empty preserves free-form behavior.
	OutputSchema json.RawMessage

	// ThinkingConfig, when set and Enabled, activates Claude extended thinking
	// (#220) for this run on a thinking-capable Claude slug. nil = off (the
	// default). The drivers resolve it from the per-conversation setting (chat) or
	// the global FLEET_DEFAULT_THINKING_BUDGET_TOKENS default; a non-Claude model
	// silently ignores it (see supportsExtendedThinking).
	ThinkingConfig *ThinkingConfig

	// RuntimeDateInInput reports that the input already carries today's
	// runtime_today note (RuntimeDateMessage), persisted with the user turn that
	// brought it so later turns replay it in place. Run then does not append its own
	// request-local note. The interactive driver sets it; a one-shot run
	// (scheduled) leaves it false and gets the tail, which is
	// cache-stable there because the whole run is one append-only transcript.
	RuntimeDateInInput bool
}

// Deps are the run dependencies: the four seams plus the model handles, MCP
// client, and orchestration. The DRIVERS construct these.
type Deps struct {
	// Input supplies the system prompt + seed messages + label.
	Input InputSource
	// Observer receives run events.
	Observer Observer
	// Policy gates tool calls + finishing.
	Policy Policy
	// Executor runs sandboxed commands: the lifecycle hook engine runs each
	// bundle hook command through it, inside the run's sandbox (hooks.go). The
	// native bash/run_python tools are built over the sandbox by the driver,
	// not through this seam.
	Executor Executor
	// ReadWorkspaceFile binds MCP binary argument references to the active sandbox.
	ReadWorkspaceFile tools.WorkspaceFileReadFunc
	// PrepareEmailAttachments, when set, runs before every email-tool MCP
	// dispatch (HasEmailFileArguments) on that call's arguments: it checks the
	// attachment paths and rewrites them to private copies, returning a cleanup
	// that runs once the dispatch has let go of the arguments. An error refuses
	// the call. The interactive driver binds it to the conversation's
	// workspace (tools.SnapshotEmailAttachments), the same step an approved
	// staged email takes, so a call that runs without a card (session
	// pre-approval, auto-approve, a patrol email) is held to the same rule;
	// the scheduled driver binds it to the run's working directory
	// (tools.SnapshotEmailAttachmentsInDir). nil = no rewrite.
	PrepareEmailAttachments func(args map[string]any) (cleanup func(), err error)
	// MCPRequestMeta, when set, is added to the `_meta` of every MCP tools/call
	// of the run (mcp.WithRequestMeta keeps only fleet/ keys). The scheduled
	// driver sets fleet/private_emails=true for a task set to send privately,
	// so its email never reaches the team Outbox, including email a server
	// sends from inside another tool. nil = nothing added.
	MCPRequestMeta map[string]any

	// Model + FallbackModel are the resolved fantasy language models.
	Model         fantasy.LanguageModel
	FallbackModel fantasy.LanguageModel
	// FallbackModels is an ordered same-model cross-provider chain. An explicit
	// FallbackModel takes precedence and suppresses this chain.
	FallbackModels []fantasy.LanguageModel

	// MCPClient holds the registered (and credential-bound) MCP servers — the
	// merged P1 client. May be nil when a run registers no MCP servers (a fresh
	// empty client is used instead). It is also where the tool CATALOG is
	// discovered (GetAllTools), independent of how calls are run (see MCPBroker).
	MCPClient *mcp.Client

	// MCPBroker, when non-nil, is the seam MCP tool CALLS route through, replacing
	// the default in-process localMCPBroker built over MCPClient. It exists so the
	// credential boundary can move out of process (issue #167): inject an
	// out-of-process broker client here and calls run there. Nil keeps the
	// in-process behavior — calls run directly against MCPClient.
	MCPBroker MCPBroker

	// MCPCatalog, when non-nil, is the tool catalog the loop advertises, replacing
	// MCPClient.GetAllTools(). Paired with MCPBroker it lets the broker be the SOLE
	// owner of the credentialed client — the main process advertises the catalog it
	// fetched from the broker (ListTools) without holding a client of its own, so
	// MCP servers are not double-spawned. Nil = discover from MCPClient as before.
	MCPCatalog []mcp.ServerTool

	// LogSession is the structured session log the scheduled Observer writes
	// (interactive may pass a throwaway). Usage accounting flows into it.
	LogSession *LogSession

	// MCPServersDirty, when non-nil and it returns true at the top of a round,
	// triggers a tool-list + agent rebuild (cutlass mcp_load_servers path). The
	// loop clears the dirty flag via ClearMCPDirty after rebuilding.
	MCPServersDirty func() bool
	ClearMCPDirty   func()

	// Finalize is the interactive-only finalize hook (leaked-tool-call retry /
	// forced final summary). Nil in scheduled mode. See finalize.go.
	Finalize FinalizeHook

	// CompactionSummarizer, when set, produces the summary message inserted in
	// place of the dropped middle during a context-too-large force-compaction
	// (the interactive driver wires chat's head/summary/tail compaction here).
	// Nil falls back to the engine's deterministic placeholder summary.
	// The input carries the run's RecordUsage sink and ceiling probe (#1118)
	// so a summarizer that makes its own model call meters it into the run
	// accounting and degrades to the placeholder once the ceiling is hit —
	// see CompactionSummarizeInput.
	CompactionSummarizer func(ctx context.Context, in CompactionSummarizeInput) fantasy.Message

	// SleepSummarizer, when set, is asked once, when the run has finished
	// normally and its prompt is still cached, for the notes the next run
	// should start from (docs/PATROL-COST-CONTROLS.md). The input is a
	// compaction's, over the whole conversation; its call is metered into the
	// run the same way. It returns "" to write none, and no outcome of it can
	// fail the run. The text comes back as Result.SleepNotes.
	SleepSummarizer func(ctx context.Context, in SleepSummarizeInput) string

	// TurnJournal, when set, is the durable side-effect journal (#798): tool
	// intents commit before dispatch (fail closed) and governed results before
	// the next provider step. The interactive driver persists it to the chat
	// store; scheduled runs leave it nil (the session log is their record).
	// Driver-supplied data, not a Mode branch (see TestSeamPurity).
	TurnJournal TurnJournal

	// SteerSource, when set, is the mid-turn input seam (#785): the loop polls
	// it at every PrepareStep boundary and appends acknowledged user messages
	// between provider steps — never mid-tool. The interactive driver backs it
	// with the conversation's durable input queue; scheduled runs leave it
	// nil. Driver-supplied data, not a Mode branch (see TestSeamPurity).
	SteerSource SteerSource

	// Finish, when set, is the user's "finish with what you have" request
	// (finish_signal.go). nil: the run cannot be asked. Driver-supplied data,
	// not a Mode branch.
	Finish *FinishSignal

	// HealthRegistry, when set, is the cross-run provider circuit-breaker (#267).
	// The interactive Manager owns one long-lived registry and passes it on every
	// run so error accumulation persists across turns; nil disables the breaker.
	HealthRegistry *ProviderHealthRegistry
}

// Result is the run outcome.
type Result struct {
	// FinalText is the model's final user-visible reply.
	FinalText string
	// OutputJSON is the validated terminal value when RunConfig.OutputSchema was
	// set. A successful structured run always returns a non-empty value here;
	// generation, refusal, missing output, and validation exhaustion are errors.
	OutputJSON json.RawMessage
	// Rounds is how many enforcement rounds executed.
	Rounds int
	// SwappedToFallback reports whether the run ended on the fallback model.
	SwappedToFallback bool
	// Label echoes the InputSource's task label.
	Label string

	// Entries is the ordered, neutral history of everything the run streamed:
	// reasoning / text / tool_call / tool_result records, plus any recovered
	// assistant text the finalize hook produced. The interactive driver maps
	// these onto agent.HistoryEntry for persistence; scheduled mode (which
	// persists via the session log) can ignore them.
	Entries []RunEntry

	// ModelSlug is the OpenRouter slug the run actually finished on (the
	// fallback slug after a swap).
	ModelSlug string

	// ServedModel is the model route (provider and model) that produced the
	// run's last main-loop step with any usage reported, or nil when no step
	// reported any. It is the model a run's spend belongs to: unlike
	// ModelSlug it never names a fallback that was promoted but failed
	// before answering, and it keeps the provider, so the same model slug on
	// another provider is told apart (F-209). A run whose steps were split
	// across models is named by its last one.
	ServedModel fantasy.LanguageModel

	// Cancelled is true when the run ended because the caller's ctx was
	// cancelled (Stop button, client disconnect, idle timeout). Partial
	// Entries / FinalText / usage are still returned.
	Cancelled bool

	// StoppedByBudget is true when the run ended because a per-turn cost/token
	// ceiling fired (ErrCostCeilingExceeded), not a caller cancel. It is set
	// alongside Cancelled on the budget path so the driver can tell the user
	// "budget reached" apart from "stopped by user" while still persisting the
	// partial transcript.
	StoppedByBudget bool

	// BudgetStopReason is the budget guard's own stop sentence — which ceiling
	// fired (COST_CEILING_REACHED / TOKEN_CEILING_REACHED) with the spend or
	// token count and the configured limit — with the ErrCostCeilingExceeded
	// sentinel text stripped (the runner's failure class already prints that,
	// and repeating it would read "cost/token ceiling exceeded: cost/token
	// ceiling exceeded: …"). Empty unless StoppedByBudget. A driver reporting
	// the stop should prefer this over reconstructing a cost-only message: a
	// token-ceiling stop otherwise masquerades as a cost message against the
	// deployment ceiling.
	BudgetStopReason string

	// Usage is the accumulated token + cost accounting for the whole run.
	Usage RunUsage

	// Compactions lists the head/summary/tail compactions applied to the message
	// history during this run, in the order they occurred.
	Compactions []CompactionRecord

	// SleepNotes is what Deps.SleepSummarizer wrote, "" when it wrote nothing.
	SleepNotes string
	// TokenRate is the measured token calibration to carry to the next turn on
	// ModelSlug, 0 when none was measured for it (RunConfig.TokenCalibration).
	TokenRate float64

	// AuditAborted is true when the run's last confirm_audit declared
	// success=false. The agent is deliberately ALLOWED to finish after that —
	// an abort is a conclusion, not a crash — so without this field the run is
	// indistinguishable at every layer above from one that did the work (#1151).
	AuditAborted bool
	// AuditSummary is the agent's own user_visible_summary from that audit: why
	// it aborted, in its words. Empty unless AuditAborted.
	AuditSummary string
	// CriticalActionsExecuted counts successful audit-gated tool calls, including
	// calls audited before their first attempt. It does not count effects from
	// tools the bundle did not declare critical or infer their absence.
	CriticalActionsExecuted int
	// CriticalActionsOutstanding lists every declared critical action the run
	// still owed when it ended (typed commitments with their record binding,
	// legacy headroom, audited-but-never-executed calls). Empty when every
	// declared action executed. Stamped on every exit that carries the audit
	// verdict, including a cost/token-ceiling stop (#1532).
	CriticalActionsOutstanding []string
}

// ErrRunCancelled is the driver-facing classification for a run whose Result
// came back Cancelled with a nil error. Run itself deliberately returns nil on
// a cancel so the INTERACTIVE driver can persist the partial turn and render
// "stopped by user" (see streamErrorResult); a headless driver has no user
// reading that nuance — a nil error there was recorded as task SUCCESS
// (#1105) — so it re-surfaces the outcome wrapped in this sentinel. The
// scheduled runner's stop/pause/interrupt attribution still takes precedence
// over the error; the sentinel exists so its Sentry gate can recognize a
// surfaced cancel as an interruption rather than an application failure.
var ErrRunCancelled = errors.New("run cancelled before completion")

// ErrAuditAborted is the driver-facing classification for a run whose agent
// ended it by calling confirm_audit(success=false). Like ErrRunCancelled it
// exists because Run deliberately returns nil there — the enforcement gate lets
// an aborting agent finish rather than trapping it in a retry loop — and a
// headless driver has no user reading the transcript, so the nil was recorded
// as task SUCCESS (#1151). Callers must treat it as DETERMINISTIC: the run
// reached its own conclusion, so retrying only spends another window to reach
// the same one.
var ErrAuditAborted = errors.New("run aborted by its own self-audit")

// ErrMaxEnforcementRounds classifies round-cap exhaustion: the finish gates
// (audit → verifier) never cleared within
// maxEnforcementRounds, so the run is a hard failure. It exists so a driver can
// recognize THAT failure structurally instead of matching the error text,
// because it is the one hard-error path whose Result carries real work — the
// accumulated transcript and usage of every capped round (#1125) — that the
// driver must persist before returning the error (#1271).
//
// Deliberately NOT added to the runner's classifyFailure switch: round-cap
// exhaustion stays in the default FailureTerminal class it has always had, so
// retry and notification behaviour is unchanged by the sentinel's existence.
// The wrapped message is unchanged too ("max enforcement rounds (N) exceeded
// without task completion") — operators and log greps still match it.
var ErrMaxEnforcementRounds = errors.New("max enforcement rounds")

// ErrCompletionUnverified means the bounded completion checks exhausted their
// repair reviews. It is a failure, even if some external actions succeeded.
var ErrCompletionUnverified = errors.New("completion verification unresolved")

// MessageTypeCompletionUnverifiedVerifierError marks the session-log warning a
// scheduled run leaves when its end-of-run verifier could not return a verdict
// (twice) after an audit that passed with no failed critical call (#1602). The
// run is a success carrying that flag — it is NOT ErrCompletionUnverified,
// which stays reserved for a verifier that answered with missing actions (or
// errored on a run the audit did not clear cleanly). The runner reads it to
// flag the task's terminal message. Descriptive metadata, never an
// authorization or classification signal for anything else.
const MessageTypeCompletionUnverifiedVerifierError = "completion_unverified_verifier_error"

// RunUsage is the accumulated token + cost accounting for a run. It follows the
// LogSession token convention: PromptTokens INCLUDES cache reads, CachedTokens
// is that cached subset (so uncached spend is PromptTokens - CachedTokens, the
// checkCeilings math), and LastStepInputTokens is the final step's total input
// size (fresh + cache-read — the context-window-fill signal).
type RunUsage struct {
	PromptTokens        int
	LastStepInputTokens int
	CompletionTokens    int
	CachedTokens        int
	CacheCreationTokens int
	// ReasoningTokens is the subset of CompletionTokens spent on hidden
	// thinking, as the provider reports it (0 when it does not).
	ReasoningTokens int
	CostUSD         float64
}

// handRoundFinalText gives a policy that gates on the run's answer the closing
// assistant text of the round that just ended. Called only from inside
// callPolicyCanFinish's panic boundary, so a panicking setter is contained
// exactly like a panicking CanFinish.
func handRoundFinalText(policy Policy, text string) {
	if receiver, ok := policy.(RoundFinalTextReceiver); ok {
		receiver.SetRoundFinalText(text)
	}
}

// runAnswer returns the text a run that the policy just let finish completes
// with: the policy's composed answer when it is a RunAnswerProvider, else the
// final round's own closing text. Called only from inside callPolicyCanFinish's
// panic boundary, like handRoundFinalText.
func runAnswer(policy Policy, roundText string) string {
	if provider, ok := policy.(RunAnswerProvider); ok {
		return provider.RunAnswer(roundText)
	}
	return roundText
}

// endRunSpan ends Run's agentcore.run span with the run's final error. It is
// deferred before the panic backstop, so it reads err after the backstop set
// it; span is nil when Run panicked before starting it.
func endRunSpan(span *trace.Span, err *error) {
	if *span != nil {
		telemetry.End(*span, *err)
	}
}

// Run drives a single agent run to completion. It is the shared body both modes
// use; Mode + the seams are the only divergence axes.
func Run(ctx context.Context, mode Mode, cfg RunConfig, deps Deps) (result Result, err error) {
	panicAttribution := panicAttribution{
		runMode:        mode.String(),
		taskID:         cfg.TaskID,
		conversationID: cfg.ConversationID,
		ctx:            ctx,
	}
	// The run span ends LAST (deferred first, so it unwinds after the panic
	// backstop): a contained panic has set err to ErrRunBoundaryPanic by then,
	// so the span records the failure instead of a nil-error success.
	var runSpan trace.Span
	defer endRunSpan(&runSpan, &err)
	// Every exit carries the usage the run was billed for — completed,
	// cancelled, failed, or contained by the panic backstop — and the model
	// that served it, because the drivers record spend from Result.Usage
	// whatever the error. Deferred before the backstop so it runs after it:
	// the backstop clears the result of a panicked run, and this puts the
	// usage back.
	var (
		usageOrch *orchestrationState
		eng       *engine
	)
	defer stampRunUsage(&result, &usageOrch, &eng)
	defer recoverSynchronousRunPanic(panicAttribution, &result, &err)

	// Correlation (#2052): the run's ids ride the context, so every log line
	// below (logging.From(ctx)) and in the tools, sandbox and broker calls the
	// loop makes carries them; and the run is one span, the parent of every
	// model.* and tool.call span it makes (telemetry.go).
	ctx = logging.WithAttrs(ctx,
		slog.String(logging.KeyTaskID, cfg.TaskID),
		slog.String(logging.KeyConvID, cfg.ConversationID))
	ctx, runSpan = telemetry.Start(ctx, "agentcore.run", trace.WithAttributes(
		telemetry.AttrRunMode.String(mode.String()),
		telemetry.AttrConvID.String(cfg.ConversationID),
		telemetry.AttrTaskID.String(cfg.TaskID),
		telemetry.AttrTurnID.String(logging.Value(ctx, logging.KeyTurnID)),
		telemetry.AttrRunID.String(logging.Value(ctx, logging.KeyRunID)),
	))

	if deps.Model == nil {
		return Result{}, fmt.Errorf("no language model configured")
	}
	if deps.Input == nil || deps.Policy == nil {
		return Result{}, fmt.Errorf("run requires an InputSource and a Policy")
	}
	// usageOrch is the run's single orchestration state: the resilience layer's
	// per-step usage accounting, the ceiling checks, the confirm_audit binding,
	// and the final Result.Usage snapshot all read the SAME counters. Every
	// production Policy embeds one (InteractivePolicy/ScheduledPolicy, or a
	// wrapper exposing them via Unwrap). A Policy that exposes none is a
	// programming error refused up front — the old fallback silently minted a
	// fresh throwaway state per round, so the run proceeded while its usage
	// accumulated into objects nobody read: Result.Usage reported zero and the
	// cost/token ceilings never fired (#1125).
	var ok bool
	usageOrch, ok = policyOrchestration(deps.Policy)
	if !ok {
		return Result{}, fmt.Errorf("policy %T does not expose an orchestration state (embed InteractivePolicy/ScheduledPolicy or expose the inner policy via Unwrap)", deps.Policy)
	}
	// The orchestration state's enforcement lines carry this run's
	// correlation ids, so a retry of the same task is told apart by run_id.
	usageOrch.setLogger(logging.From(ctx))
	// The gates tell a stage the run's end cut short from a stage that failed
	// by this run's context (noteStageFailure).
	usageOrch.setRunContext(ctx)
	ctx = withFinishSignal(ctx, deps.Finish)
	// Fail before the first provider/tool side effect if a direct caller or a
	// legacy database row bypassed the enqueue-time schema gate.
	if err := validateDeclaredOutputSchema(cfg.OutputSchema); err != nil {
		return Result{}, err
	}

	// Observer callbacks can originate inside Fantasy's coordinator and parallel
	// tool goroutines. Wrap the seam once for the whole run, then pass only that
	// contained observer to every roster/filter/sink/finalize path.
	observerBoundary := containObserver(deps.Observer, panicAttribution)
	deps.Observer = observerBoundary.Observer()

	logSession := deps.LogSession
	if logSession == nil {
		logSession = NewLogSession()
	}
	// The persisted run log names the run and its trace, so an operator can go
	// from a run in the admin view to its log lines and its trace (#2052).
	logSession.SetCorrelation(telemetry.TraceID(ctx), logging.Value(ctx, logging.KeyRunID), logging.Value(ctx, logging.KeyTurnID))

	eng = newRunEngine(ctx, cfg, deps, logSession)
	eng.logger = logging.From(ctx)
	defer func() {
		result.Compactions = eng.compactionsSnapshot()
		result.TokenRate = eng.tokenCalibrationFor(result.ModelSlug)
	}()

	// basePrompt is the driver's system prompt as authored (persona, protocols,
	// skills, notes). The live-registry section is appended below, once the
	// tool roster exists — see live_registry.go for why it cannot be written
	// earlier.
	basePrompt, messages, label, err := deps.Input.Prompt(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("input source: %w", err)
	}
	// Host-enforced ingress guardrail (#702): screen variable user/task content
	// before the first provider call. The system prefix is deliberately excluded
	// to preserve the prompt-cache contract and because it is operator-trusted.
	if err := screenSeedMessages(ctx, messages); err != nil {
		return runStartFailed(label, err)
	}

	// Lifecycle hooks (#788): one per-run engine, nil (zero-overhead no-op) when
	// the bundle declares none. Hooks execute inside the sandbox via deps.Executor.
	seedLen := len(messages)
	hooks := newHookEngine(mode, deps.Executor, deps.Observer, label)
	messages, err = applyUserPromptSubmitHooks(ctx, hooks, messages)
	if err != nil {
		return runStartFailed(label, err)
	}
	messages = appendRunTailMessages(ctx, cfg, messages)
	eng.markRunLocalMessages(messages[seedLen:]...)
	// The request this run answers, so a compaction that summarizes it away
	// can restate it (turn_request_restate.go). Read from the seed: hook output
	// and the engine tail are context, not the request.
	eng.noteTurnRequest(messages[:seedLen])

	maxTokens := runMaxCompletionTokens(cfg)
	eng.maxCompletionTokens = int(maxTokens)

	optIn := cfg.Selection.OptInSet()
	toolCfg := toolBuildConfig{
		includeConfirmAudit: cfg.IncludeConfirmAudit,
		loaderTools:         cfg.LoaderTools,
		// Gate-4 (#294) rides into the tool build itself so the persona
		// allowlist also governs the deferrable MCP set BEFORE the disclosure
		// decision (#570) — the roster-level pass in buildTools below cannot see
		// a tool that deferred behind the tool_search/tool_call bridges.
		personaName:       cfg.PersonaName,
		personaPolicy:     cfg.PersonaPolicy,
		hiddenSuffixes:    cfg.HiddenToolSuffixes,
		observer:          deps.Observer,
		panicAttribution:  panicAttribution,
		hooks:             hooks,
		journal:           deps.TurnJournal,
		readWorkspaceFile: deps.ReadWorkspaceFile,
		prepareEmail:      deps.PrepareEmailAttachments,
		requestMeta:       deps.MCPRequestMeta,
	}
	// A narrowed roster (#1603) makes Gate-2 exhaustive for this run.
	toolCfg.exclusiveAllowlist = cfg.MCPRosterNarrowing != ""

	mcpClient := deps.MCPClient
	if mcpClient == nil {
		mcpClient = mcp.NewClient()
	}
	// Calls route through a broker seam; discovery (the catalog) comes from
	// mcpClient. Default = the in-process localMCPBroker over the credentialed
	// client. An injected deps.MCPBroker (e.g. an out-of-process broker, #167)
	// takes over calls without changing the loop.
	broker := deps.MCPBroker
	if broker == nil {
		broker = NewLocalMCPBroker(mcpClient)
	}
	// Gate-3 (#184): scope MCP calls to the task's permitted (server, account)
	// pairs. nil allowlist = inherit global (no-op wrap). Applied at the broker
	// seam — the single path every MCP call routes through — so the in-process
	// loop and any out-of-process broker (#167) enforce it identically.
	broker = GateMCPBrokerWithAllowlist(broker, cfg.CredentialAllowlist)
	// The catalog is data, sourced either from an injected list (broker mode) or
	// the local client. Decoupling it from the client lets the broker own the
	// client without the main process double-spawning servers just to discover.
	// Resolved INSIDE buildTools: the mid-run MCP-dirty rebuild re-invokes it,
	// and re-reading the local client is what makes newly loaded servers'
	// tools actually register (a snapshot taken here made that rebuild re-use
	// the pre-load catalog — mcp_load appeared to succeed and changed
	// nothing). An injected deps.MCPCatalog stays static by design: the
	// injector owns its lifecycle.
	eng.outOfRoster = newOutOfRoster(cfg.PersonaName, usageOrch, mcpGates{
		allow: cfg.Allowlist, exclusive: toolCfg.exclusiveAllowlist, optional: cfg.OptionalServers, optIn: optIn,
	})
	buildTools := func() ([]fantasy.AgentTool, toolRoster, error) {
		catalog := deps.MCPCatalog
		if catalog == nil {
			catalog = mcpClient.GetAllTools()
		}
		tools, roster, err := buildFantasyTools(ctx, cfg.NativeTools, catalog, broker, cfg.Allowlist, deps.Policy, cfg.OptionalServers, optIn, toolCfg)
		if err != nil {
			return nil, toolRoster{}, err
		}
		// Gate-4 (#294): NARROW the registered roster to the persona's tool
		// allowlist BEFORE the agent (and thus the first LLM call) sees it, so a
		// denied tool never enters the model's tool list. Applied after
		// buildFantasyTools — over the slice that already survived Gates 1-3 — so
		// the persona policy can only SUBTRACT, never widen. This roster pass
		// covers the native/loader tools; the deferrable MCP set is
		// persona-filtered INSIDE buildFantasyTools before the disclosure
		// decision (#570), because a tool hidden behind the disclosure bridges
		// never appears in this roster — the bridges themselves survive an
		// allow-list here (see resolvePersonaTools) precisely because everything
		// reachable through them was already filtered. A nil/empty policy is
		// a zero-overhead passthrough (current behavior). Re-applied on every
		// rebuild (the mcp_load_servers dirty path) via this closure.
		if cfg.PersonaPolicy != nil {
			tools = resolvePersonaRoster(ctx, cfg.PersonaName, *cfg.PersonaPolicy, tools, &roster, deps.Observer)
		}
		// A narrowed run's audit gate reads the live roster (#1603).
		recordNarrowedRoster(deps.Policy, cfg.MCPRosterNarrowing, roster)
		// So does out-of-roster recovery (#1744), on every build: the first
		// and each mid-run MCP rebuild.
		roster.parallel = parallelToolNames(tools)
		eng.outOfRoster.setRoster(roster)
		return tools, roster, observerBoundary.Err()
	}

	fantasyTools, roster, err := buildTools()
	if err != nil {
		return Result{}, fmt.Errorf("build tools: %w", err)
	}

	// One breadcrumb for a narrowed roster (#1603), at the first build only: a
	// mid-run MCP rebuild re-applies the same exhaustive allowlist but does not
	// repeat the line.
	noteRosterNarrowing(logSession, cfg.MCPRosterNarrowing, roster)
	// The prompt the model sees = the driver's base + what this roster makes
	// callable. Every later consumer of systemPrompt (the agent, the context
	// prefix accounting, the finalize seam, terminal structured output) uses
	// this augmented form, so what the model was told and what it was offered
	// never diverge.
	systemPrompt := withRosterSections(basePrompt, roster, cfg)
	eng.setModelContextPrefix(systemPrompt, fantasyTools)
	eng.seedTokenCalibration(cfg.TokenCalibration)

	buildAgent := func(m fantasy.LanguageModel) fantasy.Agent {
		return fantasy.NewAgent(withModelTracing(m),
			fantasy.WithSystemPrompt(systemPrompt),
			fantasy.WithTools(fantasyTools...),
		)
	}

	activeModel := deps.Model
	agent := buildAgent(activeModel)
	swappedToFallback := false

	// One run-wide streamSink forwards every round's text / reasoning / tool
	// events to the Observer and accumulates the run history. Shared across
	// rounds so a multi-round scheduled run builds one coherent transcript.
	sink := newStreamSink(deps.Observer, panicAttribution)
	sink.logSession = logSession
	sink.outOfRoster = eng.outOfRoster
	sink.classifyCriticalBy(usageOrch)
	sink.progress = newTurnProgress(cfg, sink, usageOrch)
	// Auxiliary model-call metering (#1118). Two seams, both capability
	// closures over usageOrch (the state itself never escapes Run), so every
	// model call an aux path makes on behalf of this run lands in the SAME
	// accounting checkCeilings and Result.Usage read:
	//   - bindRunUsage arms the compaction-summarizer seam (the engine hands
	//     the driver's summarizer a RecordUsage sink + ceiling probe); and
	//   - the context-carried tools.UsageRecorder meters native tools that make
	//     their own model calls (the #191 suggest_* git-metadata tools). The
	//     recorder rides ctx because those tools are constructed by the driver
	//     before this run (and its policy) exists, the same context seam the
	//     sleep/wake_on_event handler and the artifact collector use. Tool
	//     calls inherit this ctx through the stream, so spend is always
	//     attributed to the run that paid.
	// Both route through updateAuxUsage, not updateUsage: aux calls accumulate
	// into the ceiling/billing totals but must not overwrite the LastStep*
	// per-call input-size signals, which belong to the MAIN loop's steps.
	eng.bindRunUsage(usageOrch)
	// show_ui by reference (show_ui_source.go): the tool results the model
	// can see — this turn's seed history plus the run's own — and where a
	// resolved card goes, for the sink to attach to its result as display
	// data. Read-only over what the run already holds.
	ctx = withShowUISeam(ctx, sink, messages)
	ctx = tools.WithUsageRecorder(ctx, func(modelSlug string, u fantasy.Usage, md fantasy.ProviderMetadata) {
		usageOrch.updateAuxUsage(modelSlug, u, md)
	})

	var finalResult *fantasy.AgentResult

	// pressureWarned dedupes the context-pressure warning across rounds (#209):
	// a multi-round run hovering above the warn threshold should surface ONE
	// banner, not one per round. A successful proactive compaction relieves the
	// pressure and resets it, so a later climb warns again.
	pressureWarned := false
	// redriven records that the finalize hook already had its one re-drive
	// round (FinalizeInput.Redrive).
	redriven := false

	for round := 0; round < maxEnforcementRounds; round++ {
		if ctx.Err() != nil {
			// Caller cancelled (Stop / disconnect / timeout): return the partial
			// transcript + usage rather than erroring, so the driver can persist
			// what the model produced before the cancel. The interactive driver
			// uses Cancelled to emit turn.cancelled instead of turn.error.
			return cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, round), nil
		}

		// Rebuild on MCP-server dirty (cutlass mcp_load_servers path).
		if deps.MCPServersDirty != nil && deps.MCPServersDirty() {
			fantasyTools, roster, err = buildTools()
			if err != nil {
				return Result{}, fmt.Errorf("rebuild tools: %w", err)
			}
			// The roster changed, so the section describing it is re-derived
			// from the base — never appended a second time.
			systemPrompt = withRosterSections(basePrompt, roster, cfg)
			eng.setModelContextPrefix(systemPrompt, fantasyTools)
			agent = buildAgent(activeModel)
			if deps.ClearMCPDirty != nil {
				deps.ClearMCPDirty()
			}
			logging.From(ctx).Info("🔌 MCP loaded-server set changed; fantasy agent rebuilt", "round", round+1)
		}

		// Context-window pressure check (#209): warn — and, above the higher
		// threshold, proactively compact — before the provider can reject an
		// oversized prompt. The opt-in gate is carried as RunConfig data, so the
		// trunk stays free of Mode branches. See engine.checkContextPressure.
		// Summaries follow the model that will serve THIS round: if the primary's
		// circuit is open the resilience loop swaps to the fallback before its
		// first attempt, so a compaction bought here must not be bought from the
		// primary (it would fail into the placeholder and lose the history the
		// compaction exists to keep).
		eng.noteActiveModel(eng.previewRoundModel(activeModel, swappedToFallback))
		pressure := eng.checkContextPressure(ctx, messages, activeModel, sink, pressureWarned)
		messages = pressure.messages
		pressureWarned = pressure.warned

		// Mark the sink's committed tool events at the round's start so the
		// finalize hook can tell whether THIS round executed a tool. The mark
		// survives the resilience layer's attempt rollbacks by construction:
		// rollbackTo only ever unwinds events past an attempt mark taken at or
		// after this one, and a committed side effect suppresses rollback
		// entirely (ADR-0035).
		roundMark := sink.mark()
		roundToolMark := roundMark.toolEvents
		outcome, serr := eng.streamRoundWithResilience(
			ctx, usageOrch, sink, maxTokens, messages, agent, activeModel, swappedToFallback, buildAgent,
		)
		// Fantasy waits for its coordinator + all parallel tool goroutines before
		// streamRoundWithResilience returns. Only now convert an observer panic to
		// an ordinary run error, after every sibling has settled and paired.
		serr = observerBoundary.prefer(serr)
		if serr != nil {
			return streamErrorResult(ctx, serr, cfg, sink, usageOrch, label, activeModel, swappedToFallback, round)
		}
		finalResult = outcome.result
		messages = outcome.messages
		agent = outcome.agent
		activeModel = outcome.activeModel
		swappedToFallback = outcome.swappedToFallback
		eng.activeModel = activeModel

		// Resend-budget checkpoint: the tool loop stopped because a step's prompt
		// reached FLEET_CONTEXT_RESEND_BUDGET_TOKENS, not because the model
		// finished. Carry the round's transcript and go straight back to the top
		// of the loop, where checkContextPressure compacts the history before
		// the next call — no policy verdict (nothing finished), no enforcement
		// message, and no enforcement round consumed. A pause is not an
		// enforcement round. After maxResendCheckpoints pauses the checkpoint
		// goes inert and the loop runs on under the cost/token ceilings alone.
		// When the prompt floor crowds the budget the pause fires at the floor
		// rule's threshold instead, and the breadcrumb and event say so (#1600,
		// see engine.effectiveResendBudget).
		//
		// An interactive engine — or a scheduled one whose operator chose
		// "compact only near the limit" (engine.windowCheckpointActive) — pauses
		// the same way at the window-compaction threshold instead
		// (engine.checkpointThreshold): the breadcrumb says so, and no
		// checkpoint event is streamed; clients hear about the pause through the
		// fleet.context_compacted event that follows.
		if eng.consumeResendCheckpoint(finalResult, outcome.completedSteps+len(finalResult.Steps), messages, activeModel) {
			messages = append(messages, eng.roundCarry(finalResult)...)
			resent := lastStepPromptTokens(finalResult)
			steps := outcome.completedSteps + len(finalResult.Steps)
			if !eng.windowCheckpointActive() {
				budget := eng.resendBudget()
				eng.logSession.AddMessage(roleUser, fmt.Sprintf(
					"[context_checkpoint] resent prompt %d tokens reached %s; the tool loop paused after %s so the history can be compacted before the next call (checkpoint %d)",
					resent, eng.resendCheckpointReached(budget), plural.Count(steps, "step", "steps"), eng.resendCheckpoints), nil, nil)
				sink.emit(evtContextCheckpoint, eng.withResendFloorFields(map[string]any{
					evtFieldUsedTokens:   resent,
					evtFieldResendBudget: budget,
					evtFieldTrigger:      "resend_budget",
					"checkpoint":         eng.resendCheckpoints,
				}, budget))
			} else {
				eng.logSession.AddMessage(roleUser, fmt.Sprintf(
					"[context_checkpoint] prompt %d tokens reached the window-compaction threshold (%d of a %d-token window); the tool loop paused after %s so the history can be compacted before the next call (checkpoint %d)",
					resent, eng.checkpointThreshold(activeModel), contextWindowForActiveModel(activeModel), plural.Count(steps, "step", "steps"), eng.resendCheckpoints), nil, nil)
			}
			// The emit is an observer boundary like every other: an observer
			// that failed on it has already doomed the run, so stop here rather
			// than buy a summary and execute another tool step first.
			if observerErr := observerBoundary.Err(); observerErr != nil {
				return streamErrorResult(ctx, observerErr, cfg, sink, usageOrch, label, activeModel, swappedToFallback, round)
			}
			round--
			continue
		}
		eng.roundEndedOnItsOwn()

		// Prefer the final completed response. The sink spans enforcement rounds:
		// concatenating it here repeats an answer drafted before the completion
		// audit with the answer produced after that audit. Keep streamed text as
		// the fallback for providers that do not return completed text content,
		// but only from THIS round. Attempt rollbacks cannot precede roundMark.
		_, accumulatedText := sink.snapshot()
		finalText := strings.TrimSpace(accumulatedText[roundMark.finalText:])
		if finalResult != nil {
			if text := completedResponseText(finalResult.Response.Content); text != "" {
				finalText = text
			}
		}
		// Policies gating on the run's answer (the scheduled end-of-run
		// verifier) read the closing message of the round that
		// just ended. It is not in the transcript yet — drivers persist the
		// completed response only after Run returns — so it is handed over inside
		// the finish-gate consultation below, including "" for a textless round:
		// the core never combines an earlier round's draft with the current
		// round's evidence on its own. A policy whose gates sent an answered
		// round back for repair keeps that round's text in the answer it judged
		// (RunAnswerProvider); the consultation returns that composed answer
		// when it grants completion, so what the gates approved is exactly what
		// the result carries, the driver persists and live clients are shown.
		usageOrch.noteRoundFinishReason(lastStepFinishReason(finalResult))
		canFinish, enforcementMsgs, answer, policyErr := callPolicyCanFinish(deps.Policy, round, finalText, panicAttribution)
		if policyErr != nil {
			res := cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, round+1)
			res.Cancelled = false
			return withAuditVerdict(res, usageOrch), policyErr
		}
		if canFinish {
			finalText = answer
			// Interactive-only finalize hook (leaked-tool-call / forced summary).
			// Stubbed unless the driver supplies an impl. The hook streams its
			// own follow-up text deltas through the Observer; recovered text
			// replaces the loop's text and is appended as an assistant entry so
			// it persists. The hook's recovery calls must see the conversation
			// as it stands NOW: the round's input plus its completed tool
			// transcript. The input slice alone lacks the round's tool
			// calls/results (they live in finalResult.Steps), so a forced
			// summary built from it fabricated an answer from stale context
			// — never the tool results it was summarizing (#1117). Same
			// carry as the enforcement loop and the terminal structured-
			// output phase; copied so the loop's own slice stays the round
			// input (completeRun appends the carry itself).
			finInput := finalizeInputFor(
				mode, finalText, append(append([]fantasy.Message(nil), messages...), eng.roundCarry(finalResult)...),
				sink.toolEventCount()-roundToolMark,
				fantasyTools, deps.Observer, systemPrompt, sink, panicAttribution, usageOrch, activeModel, cfg.MaxIterations,
				eng.outOfRoster,
			)
			finInput.StablePrefixTokens = eng.modelContextPrefix.toolTokens
			finalText, enforcementMsgs, err = finalizeRound(ctx, deps.Finalize, finInput, observerBoundary, sink, &redriven)
			if err != nil {
				sink.replaceFinalTextFrom(roundMark.finalText, finalText)
				return streamErrorResult(ctx, err, cfg, sink, usageOrch, label, activeModel, swappedToFallback, round+1)
			}
			// A re-drive is a blocked finish: its nudge opens the next round.
			canFinish = len(enforcementMsgs) == 0
		}
		if canFinish {
			// Before completeRun, whose usage snapshot must hold its cost.
			sleepNotes := eng.sleepNotes(ctx, deps.SleepSummarizer, messages, finalResult, finalText)
			res, cerr := completeRun(ctx, runCompletion{
				engine:            eng,
				config:            cfg,
				activeModel:       activeModel,
				systemPrompt:      systemPrompt,
				messages:          messages,
				finalResult:       finalResult,
				finalText:         finalText,
				sink:              sink,
				orchestration:     usageOrch,
				maxTokens:         maxTokens,
				rounds:            round + 1,
				swappedToFallback: swappedToFallback,
				label:             label,
			})
			res.SleepNotes = sleepNotes
			if cerr != nil {
				return res, cerr
			}
			// Live clients appended every round's text.delta. Emit the
			// replacement AFTER completeRun so structured-output tasks
			// replace with the validated JSON (or emit nothing on a
			// terminal-format error), matching Result.FinalText.
			sink.replaceVisibleText(res.FinalText)
			// Replacement is an observer boundary too. Do not let a lost final
			// answer become a successful turn or run completion hooks after it.
			if observerErr := observerBoundary.Err(); observerErr != nil {
				return res, observerErr
			}
			// turn_end hooks (#788): observational only — a completed turn is not
			// undone, so the decision is audited but not enforced. Fired only on
			// normal completion (not cancel/budget, where ctx is dead and a
			// sandbox exec cannot run), and AFTER the terminal structured-output
			// phase so the audited text is the run's true final output.
			hooks.turnEnd(ctx, res.FinalText, round+1)
			return res, nil
		}

		// Finish blocked: carry this round's transcript into the next round's
		// input, then inject the enforcement nudges and loop. The fallback-swap
		// state carries forward (cutlass nextRoundMessages). The transcript
		// carry is what lets the next round CONTINUE the work instead of
		// restarting it — see carryRoundMessages. Live clients still hold
		// this round's text.delta events; completeRun emits text.replace with
		// the authoritative final answer so they drop the superseded draft
		// without discarding abort-path transcripts.
		messages = append(messages, eng.roundCarry(finalResult)...)
		beforeEnforceLen := len(messages)
		messages, err = appendEnforcementMessages(messages, enforcementMsgs, deps.Observer, observerBoundary)
		if err != nil {
			return Result{}, err
		}
		eng.markRunLocalMessages(messages[beforeEnforceLen:]...)
	}

	return roundCapResult(ctx, sink, usageOrch, label, activeModel, swappedToFallback)
}

// roundCapResult is Run's end once every enforcement round's finish was
// refused.
//
// Round-cap exhaustion is a hard error, but the rounds it burned are paid
// for: return the accumulated transcript + usage ALONGSIDE the error (the
// same partial-result-with-error contract as the ErrCommittedSideEffects
// path in streamErrorResult) instead of an empty Result that dropped up to
// 20 rounds of billed work from every layer above (#1125). The scheduled
// driver — the only mode that can reach this cap — keys off
// ErrMaxEnforcementRounds to persist that carried transcript into the session
// log, marked as round-cap-truncated, before it returns the error (#1271).
//
// A run whose context ended is cancelled instead, as at the top of every
// other round: the last round's finish gate was cut short by the run's end (a
// verifier stopped mid-judgement refuses the finish), and that refusal is not
// a round the run used up.
func roundCapResult(ctx context.Context, sink *streamSink, usageOrch *orchestrationState, label string, activeModel fantasy.LanguageModel, swappedToFallback bool) (Result, error) {
	if ctx.Err() != nil {
		//nolint:nilerr // deliberate: a cancel is a clean stop — partial transcript, no error.
		return cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, maxEnforcementRounds), nil
	}
	res := cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, maxEnforcementRounds)
	res.Cancelled = false
	return withAuditVerdict(res, usageOrch), fmt.Errorf("%w (%d) exceeded without task completion", ErrMaxEnforcementRounds, maxEnforcementRounds)
}

// finalizeRound runs the driver's finalize hook on a round the policy let
// finish, and returns the run's final text. A nil hook keeps in.FinalText.
//
// A round that produced nothing may be run again, once per run, as an ordinary
// governed round: the hook asks through FinalizeInput.Redrive, and the nudge
// comes back as redrive for the loop to inject like an enforcement message.
// It is offered only while the run has committed no tool event, so the round
// cannot repeat an executed call (ADR-0035). redriven records the use.
func finalizeRound(ctx context.Context, hook FinalizeHook, in FinalizeInput, observer *panicContainedObserver, sink *streamSink, redriven *bool) (finalText string, redrive []string, err error) {
	if hook == nil {
		return in.FinalText, nil, nil
	}
	if !*redriven && sink.toolEventCount() == 0 {
		in.Redrive = func(nudge string) bool {
			if nudge == "" || len(redrive) > 0 {
				return false
			}
			redrive = []string{nudge}
			return true
		}
	}
	finalText, err = finalizeWithPanicBoundary(ctx, hook, in, observer)
	if err != nil {
		return finalText, nil, err
	}
	*redriven = *redriven || len(redrive) > 0
	return finalText, redrive, nil
}

// runCompletion carries the last ordinary round into the single terminal
// completion seam. Keeping result assembly here leaves Run focused on its
// governed control loop and makes the structured/free-form finish paths share
// exactly the same transcript and usage snapshot behavior.
// streamErrorResult maps a round's stream error to its terminal Result.
// A ctx-cancellation surfaced as a stream error is still a clean cancel: the
// partial transcript returns without a hard error so the interactive Stop path
// persists partial work. A cost/token ceiling hit is a clean STOP, not a
// failure — the budget-guarded PrepareStep aborted before the next paid
// completion — EXCEPT under a declared output contract: that branch occurs
// before the finish/audit gates and the strict/tool terminal phase, so
// accepting schema-looking ordinary text would bypass the contract entirely.
// Everything else is a hard error.
func streamErrorResult(ctx context.Context, serr error, cfg RunConfig, sink *streamSink, usageOrch *orchestrationState, label string, activeModel fantasy.LanguageModel, swappedToFallback bool, round int) (Result, error) {
	if ctx.Err() != nil {
		//nolint:nilerr // deliberate: a cancel is a clean stop — partial transcript, no error.
		return cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, round), nil
	}
	if errors.Is(serr, ErrCostCeilingExceeded) {
		// The budget stop pre-empts the finish gates, so the verdict is the
		// only record of what the run left behind: stamp it (#1532) — the
		// scheduled driver's dead-letter reason reads it, and the interactive
		// driver ignores it on this path.
		res := withAuditVerdict(cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, round), usageOrch)
		res.StoppedByBudget = true
		// Carry the guard's sentence (which ceiling, the count, the limit) so
		// the terminal report never has to reconstruct it. budgetGuardedStep
		// joins it as "%w: %s", so trimming the sentinel text is exact.
		res.BudgetStopReason = strings.TrimPrefix(serr.Error(), ErrCostCeilingExceeded.Error()+": ")
		if len(cfg.OutputSchema) > 0 {
			return res, serr
		}
		return res, nil
	}
	if errors.Is(serr, ErrCommittedSideEffects) || sink.toolEventCount() > 0 {
		// A tool EXECUTED in the run (either in the failing attempt, ADR-0035,
		// or in an earlier completed step before a later step failed, ADR-0065):
		// the run must still fail — the whole-task RetryPolicy / the user owns
		// the re-run — but the executed call's records must not vanish with the
		// error. Discarding them here left the side effect visible only in the
		// turn journal, never in canonical history, so the next attempt re-issued
		// the call blind (#798's exact hazard). Return the partial transcript
		// alongside the error for the driver to persist.
		res := cancelledResult(sink, usageOrch, label, activeModel, swappedToFallback, round)
		res.Cancelled = false
		return res, serr
	}
	return Result{}, serr
}

type runCompletion struct {
	engine            *engine
	config            RunConfig
	activeModel       fantasy.LanguageModel
	systemPrompt      string
	messages          []fantasy.Message
	finalResult       *fantasy.AgentResult
	finalText         string
	sink              *streamSink
	orchestration     *orchestrationState
	maxTokens         int64
	rounds            int
	swappedToFallback bool
	label             string
}

func completeRun(ctx context.Context, in runCompletion) (Result, error) {
	var outputJSON json.RawMessage
	if len(in.config.OutputSchema) > 0 {
		// messages is the input to the last ordinary round. Carry its completed
		// assistant/tool transcript so terminal formatting uses work already done.
		terminalMessages := append([]fantasy.Message(nil), in.messages...)
		terminalMessages = append(terminalMessages, in.engine.roundCarry(in.finalResult)...)
		var err error
		outputJSON, err = in.engine.generateTerminalStructuredOutput(
			ctx, in.activeModel, in.systemPrompt, terminalMessages,
			in.config.OutputSchema, in.maxTokens, in.orchestration,
		)
		if err != nil {
			entries, _ := in.sink.snapshot()
			return withAuditVerdict(Result{
				FinalText:         in.finalText,
				Rounds:            in.rounds,
				SwappedToFallback: in.swappedToFallback,
				Label:             in.label,
				Entries:           entries,
				ModelSlug:         slugOf(in.activeModel),
				Usage:             usageSnapshot(in.orchestration),
			}, in.orchestration), err
		}
		in.finalText = string(outputJSON)
	}

	entries, _ := in.sink.snapshot()
	if in.finalText != "" {
		entries = append(entries, RunEntry{Role: roleAssistant, Type: "text", Text: in.finalText})
	}
	return withAuditVerdict(Result{
		FinalText:         in.finalText,
		OutputJSON:        outputJSON,
		Rounds:            in.rounds,
		SwappedToFallback: in.swappedToFallback,
		Label:             in.label,
		Entries:           entries,
		ModelSlug:         slugOf(in.activeModel),
		Usage:             usageSnapshot(in.orchestration),
	}, in.orchestration), nil
}

// withAuditVerdict stamps completed and verification/round-cap failure results
// with the audit verdict and successful critical-call count. Every completeRun
// exit applies it too: a run can abort AND fail its output contract, and the
// audit abort is the more informative of the two.
func withAuditVerdict(res Result, orch *orchestrationState) Result {
	res.AuditAborted, res.AuditSummary, res.CriticalActionsExecuted = orch.auditVerdict()
	res.CriticalActionsOutstanding = orch.outstandingCriticalActions()
	return res
}

func runFallbackModels(deps Deps) []fantasy.LanguageModel {
	if deps.FallbackModel != nil {
		return []fantasy.LanguageModel{deps.FallbackModel}
	}
	return append([]fantasy.LanguageModel(nil), deps.FallbackModels...)
}

// appendRunTailMessages adds the per-run, engine-authored context that follows
// the input (after hooks, so append-only):
//
//   - runtime_today (#1026). The system prompt already carries a day-granular
//     date, but multi-day chats still reused yesterday's mailbox bounds;
//     restating it here makes the current UTC date harder to ignore without
//     touching the cached prefix. A multi-turn driver that persists the note
//     with the user turn (RuntimeDateInInput) has already placed it, and a
//     second, request-local copy would break the next turn's prefix.
//   - The forced working directory. Scheduled runs and delegated children
//     carry one but no conversation id, so the system prompt's "## Working
//     directory" section (interactive turns only) never reaches them — see
//     WorkingDirTurnSuffix for what that cost.
func appendRunTailMessages(ctx context.Context, cfg RunConfig, messages []fantasy.Message) []fantasy.Message {
	if !cfg.RuntimeDateInInput {
		messages = appendRuntimeDateMessage(messages, runtimeNow())
	}
	if forced := tools.ForcedWorkingDirFromContext(ctx); forced != "" {
		messages = appendWorkingDirMessage(messages, forced)
	}
	return messages
}

// runMaxCompletionTokens resolves the per-completion output cap: the
// configured value, or DefaultMaxCompletionTokens when unset.
func runMaxCompletionTokens(cfg RunConfig) int64 {
	if cfg.MaxCompletionTokens > 0 {
		return int64(cfg.MaxCompletionTokens)
	}
	return int64(DefaultMaxCompletionTokens)
}

func newRunEngine(ctx context.Context, cfg RunConfig, deps Deps, logSession *LogSession) *engine {
	fallbackModels := runFallbackModels(deps)
	eng := &engine{
		conversationID:         cfg.ConversationID,
		taskID:                 cfg.TaskID,
		model:                  deps.Model,
		fallbackModels:         fallbackModels,
		resilience:             loadResilienceConfig(ctx),
		logSession:             logSession,
		onRetry:                newRetryLogger(ctx, logSession),
		temperature:            cfg.Temperature,
		compactionSummarizer:   deps.CompactionSummarizer,
		steerSource:            steersUntilFinish(deps.SteerSource, deps.Finish),
		finish:                 deps.Finish,
		maxIterations:          cfg.MaxIterations,
		healthRegistry:         deps.HealthRegistry,
		requireCompactionOptIn: cfg.RequireCompactionOptIn,
		enableResendBudget:     cfg.EnableResendBudget,
		spendCheckpoint:        cfg.SpendCheckpoint,
		thinkingConfig:         cfg.ThinkingConfig,
	}
	if len(fallbackModels) > 0 {
		eng.fallbackModel = fallbackModels[0]
	}
	return eng
}

// errRunEnded is what a step before the run's first model call returns when
// the run's context ended while it ran, so that what the end cut short is not
// read as that step's own failure: the ingress guardrail's detector
// (screenSeedMessages) and the user_prompt_submit hooks
// (applyUserPromptSubmitHooks). Run never returns it: it returns
// cancelledBeforeStart instead (runStartFailed).
var errRunEnded = errors.New("the run ended")

// runStartFailed is Run's return for a step before the first model call that
// refused to start the run: the cancel, with no error, when the run's end is
// what stopped it (errRunEnded), and the step's own error otherwise (a
// guardrail block, a hook block).
func runStartFailed(label string, err error) (Result, error) {
	if errors.Is(err, errRunEnded) {
		return cancelledBeforeStart(label), nil
	}
	return Result{}, err
}

// cancelledBeforeStart is the Result of a run whose context ended before its
// first model call: a Stop, a time limit, a lost lease, a shutdown. It is the
// cancel every other end of the run returns (cancelledResult), with nothing to
// carry: no model call was made and no tool ran. Run returns it with a nil
// error, as it returns every cancel, so the interactive driver ends the turn
// as stopped (turn.cancelled) and the scheduled driver reports ErrRunCancelled,
// whose stop, interrupt or wall-timeout attribution the runner writes; and
// stampRunUsage fills in its usage and model.
func cancelledBeforeStart(label string) Result {
	return Result{Label: label, Cancelled: true}
}

// cancelledResult builds the partial Result returned when the run's ctx was
// cancelled mid-flight. It carries whatever transcript + usage accumulated so
// the driver can persist the partial work (chat's Stop semantics).
func cancelledResult(sink *streamSink, orch *orchestrationState, label string, activeModel fantasy.LanguageModel, swapped bool, round int) Result {
	entries, text := sink.snapshot()
	final := strings.TrimSpace(text)
	if final != "" {
		entries = append(entries, RunEntry{Role: roleAssistant, Type: "text", Text: final})
	}
	return Result{
		FinalText:         final,
		Rounds:            round,
		SwappedToFallback: swapped,
		Label:             label,
		Entries:           entries,
		ModelSlug:         slugOf(activeModel),
		Cancelled:         true,
		Usage:             usageSnapshot(orch),
	}
}

// stampRunUsage sets result.Usage and result.ServedModel from the run's orchestration state, if Run
// got as far as resolving one (an earlier exit made no provider call), and
// result.ModelSlug from the model the engine was last driving. The engine
// notes every fallback swap, including one inside a round that then failed,
// which the loop's own copy of the active model only learns from a round that
// returns: a run that failed after a swap is attributed to the model that
// served it, not the configured one. On every other exit the two agree.
func stampRunUsage(result *Result, orch **orchestrationState, eng **engine) {
	if *orch != nil {
		result.Usage = usageSnapshot(*orch)
		(*orch).mu.Lock()
		result.ServedModel = (*orch).servedModel
		(*orch).mu.Unlock()
	}
	if *eng != nil {
		if slug := slugOf((*eng).currentModel()); slug != "" {
			result.ModelSlug = slug
		}
	}
}

// usageSnapshot copies an orchestration state's accumulated usage counters.
func usageSnapshot(orch *orchestrationState) RunUsage {
	if orch == nil {
		return RunUsage{}
	}
	orch.mu.Lock()
	defer orch.mu.Unlock()
	return RunUsage{
		PromptTokens:        orch.PromptTokens,
		LastStepInputTokens: orch.LastStepInputTokens,
		CompletionTokens:    orch.CompletionTokens,
		CachedTokens:        orch.CachedTokens,
		CacheCreationTokens: orch.CacheCreationTokens,
		ReasoningTokens:     orch.ReasoningTokens,
		CostUSD:             orch.CostUSD,
	}
}

// slugOf returns a model's OpenRouter slug, or "" when nil.
func slugOf(m fantasy.LanguageModel) string {
	if m == nil {
		return ""
	}
	return m.Model()
}

// policyOrchestration extracts the orchestrationState a Policy embeds (so the
// resilience layer's usage accounting flows into the same state). A driver may
// WRAP a built-in Policy (e.g. the scheduled driver layers an end-of-run
// verifier onto ScheduledPolicy); such a wrapper exposes the inner policy via
// Unwrap so the orchestration is still found. ok=false when nothing in the
// chain exposes one — Run refuses that up front rather than minting a
// throwaway state whose accounting nobody would ever read (#1125).
func policyOrchestration(p Policy) (*orchestrationState, bool) {
	for p != nil {
		if op, ok := p.(interface{ orchestration() *orchestrationState }); ok {
			if o := op.orchestration(); o != nil {
				return o, true
			}
		}
		w, ok := p.(PolicyUnwrapper)
		if !ok {
			break
		}
		p = w.Unwrap()
	}
	return nil, false
}

// PolicyUnwrapper is implemented by a wrapping Policy that delegates to an inner
// Policy. The loop unwraps to find the orchestration state and the confirm_audit
// binding, so a driver can layer extra finish gates (the scheduled verifier)
// onto a built-in Policy without forking the loop.
type PolicyUnwrapper interface {
	Unwrap() Policy
}

// lastStepPromptTokens is the prompt size (fresh + cache-read input) of a
// round's last step, the number the resend-budget checkpoint compared.
func lastStepPromptTokens(result *fantasy.AgentResult) int {
	if result == nil || len(result.Steps) == 0 {
		return 0
	}
	u := result.Steps[len(result.Steps)-1].Usage
	return int(u.InputTokens + u.CacheReadTokens)
}

// lastStepFinishReason returns the FinishReason of a round's final step, or ""
// when the round produced no steps.
func lastStepFinishReason(result *fantasy.AgentResult) fantasy.FinishReason {
	if result == nil || len(result.Steps) == 0 {
		return ""
	}
	return result.Steps[len(result.Steps)-1].FinishReason
}

// finalizeInputFor assembles the interactive finalize hook's input. The hook's
// recovery calls must see the conversation as it stands NOW: the round's input
// plus its completed tool transcript (the caller passes that carry as messages;
// the input slice alone lacked the round's tool calls/results and a forced
// summary built from it fabricated an answer from stale context, #1117).
// roundToolEvents > 0 means a tool event committed during this round, so a blind
// re-drive could repeat its side effects and the hook degrades to its tool-less
// path (ADR-0035's gate, extended to the finalize seam). The retry streams under
// the run's own ceilings (budget guard + step cap) and its usage is metered into
// the SAME run accounting so the cost chip is not undercounted. Capability
// closures over usageOrch: the state never escapes Run.
func finalizeInputFor(mode Mode, finalText string, messages []fantasy.Message, roundToolEvents int,
	fantasyTools []fantasy.AgentTool, observer Observer, systemPrompt string, sink *streamSink,
	panicAttribution panicAttribution, usageOrch *orchestrationState, activeModel fantasy.LanguageModel, maxIterations int,
	outOfRoster *outOfRoster,
) FinalizeInput {
	return FinalizeInput{
		Mode:      mode,
		FinalText: finalText,
		// Each recovery call asks with a user message of its own, which starts
		// a new Gemini turn, and the hook may call a model other than the
		// run's: no request here needs a Gemini signature.
		Messages:        withoutGeminiSignatures(messages),
		RoundToolEvents: roundToolEvents,
		RunToolEvents:   sink.toolEventCount(),
		CarryResult: func(r *fantasy.AgentResult) []fantasy.Message {
			return withoutGeminiSignatures(outOfRoster.explain(carryRoundMessages(r)))
		},
		Tools:        fantasyTools,
		Observer:     observer,
		SystemPrompt: systemPrompt,
		Model:        activeModel,
		OnToolCall:   finalizeToolCallCallback(sink, panicAttribution),
		OnToolResult: finalizeToolResultCallback(sink, panicAttribution),
		GuardStep: func(inner fantasy.PrepareStepFunction) fantasy.PrepareStepFunction {
			// Refused out-of-roster calls are explained before the retry's own
			// steps (context budget, cache markers) see the history (#1744).
			step := chainPrepareStepFunctions(outOfRoster.explainStep, inner)
			if usageOrch == nil {
				return step
			}
			return budgetGuardedStep(usageOrch, step)
		},
		RepairToolCall: func(modelSlug string) fantasy.RepairToolCallFunction {
			return outOfRoster.repair(modelSlug, sink)
		},
		StopWhen: stepStopConditions(maxIterations),
		RecordUsage: func(u fantasy.Usage, md fantasy.ProviderMetadata) {
			if usageOrch != nil {
				usageOrch.meterStep(activeModel, u, md)
			}
		},
	}
}
