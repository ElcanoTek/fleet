package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// personaLabel normalizes a scheduled persona reference (which may be a
// personas/<name>.yaml filename) to its bare basename for the
// persona_tool_blocked audit-event label (#294). It is cosmetic; the actual
// policy was already resolved against the manifest by the driver.
func personaLabel(persona string) string {
	base := filepath.Base(strings.TrimSpace(persona))
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// The SCHEDULED driver: one-shot run-to-completion over the unified
// agentcore.Run loop. cutlass's Execute is reconstructed here as a Mode=Scheduled
// call into agentcore.Run, supplying:
//
//   - an InputSource over a one-shot task + persona (no live history);
//   - an Observer that writes the JSON session log;
//   - a ScheduledPolicy (confirm_audit gating + finish enforcement + verifier),
//     which loops until the audit clears AND the end-of-run verifier reports no
//     missing deliverables — the verifier gate is layered onto the policy's
//     CanFinish;
//   - the SINGLE sandbox Executor;
//   - load-on-demand MCP loader tools whose dirty-rebuild is driven through
//     agentcore.Run's MCPServersDirty/ClearMCPDirty hooks.
//
// The shared enforcement loop, resilience, cache, orchestration, audit, and MCP
// wrapping all live in agentcore and are REUSED — this file only assembles the
// scheduled seams.

// Agent is the scheduled driver handle. It owns the per-run model handles, the
// MCP client, the native tools, and the session log; Execute drives one task to
// completion through agentcore.Run.
type Agent struct {
	config           *config.Config
	model            fantasy.LanguageModel
	fallbackModel    fantasy.LanguageModel
	fallbackModels   []fantasy.LanguageModel
	mcpClient        *mcp.Client
	mcpBroker        agentcore.MCPBroker
	mcpCatalog       []mcp.ServerTool
	mcpToolAllowlist agentcore.MCPAllowlist
	overlay          *RemoteMCPOverlay
	nativeTools      []fantasy.AgentTool
	systemPrompt     string
	// runPromptSections is Options.RunPromptSections.
	runPromptSections string
	persona           string
	maxIterations     int
	logSession        *LogSession
	sb                *sandbox.Sandbox
	notesProvider     agentcore.NotesProvider
	noteProposer      agentcore.NoteProposer
	skillProposer     agentcore.SkillProposer

	// mcpRosterNarrowing is Options.MCPRosterNarrowing ("" = none).
	mcpRosterNarrowing string
	taskID             uuid.UUID

	// verifierModel is the operator's dedicated end-of-run verifier
	// (FLEET_VERIFIER_MODEL), nil when unset. The verifier then judges with
	// the run's own model; see endOfRunVerifierModel.
	verifierModel fantasy.LanguageModel
	// completionAnySucceeded is Options.CompletionAnySucceeded as a set; empty
	// means no deterministic completion predicate.
	completionAnySucceeded map[string]bool
	// completionBlocked is Options.CompletionBlockedWhen as sets; nil means no
	// blocked rule (completion_blocked.go).
	completionBlocked *completionBlockedRule

	// costCeilingOverride / tokenCeilingOverride, when set (>0), are the task's
	// own per-run ceilings (#1533) and replace the config defaults. Zero leaves
	// the config-derived ceiling in place.
	costCeilingOverride  float64
	tokenCeilingOverride int

	// loadedServers is the set of MCP servers whose tools are currently
	// registered. mcpServersDirty signals the loop to rebuild the tool list after a
	// mcp_load_servers call registered new servers.
	mu              sync.Mutex
	loadedServers   map[string]bool
	mcpServersDirty bool

	// logFile is where the session log is persisted at run end ("" = default).
	logFile string

	// credentialAllowlist scopes which (server, account) MCP pairs this task may
	// call (Gate-3, #184). nil = inherit global; threaded into RunConfig.
	credentialAllowlist agentcore.CredentialAllowlist

	// thinkingBudget is the per-task extended-thinking override (#220): nil =
	// inherit the global FLEET_DEFAULT_THINKING_BUDGET_TOKENS, else this task's
	// budget (0 = off, N = clamped on). Resolved in scheduledThinkingConfig.
	thinkingBudget *int

	// personaPolicy is the per-persona tool allowlist (Gate-4, #294). nil = no
	// narrowing (the persona sees every tool the earlier gates permit); threaded
	// into RunConfig so denied tools never enter the model's tool list.
	personaPolicy *agentcore.PersonaToolPermissions

	// prepareEmailAttachments is Options.PrepareEmailAttachments.
	prepareEmailAttachments func(args map[string]any) (cleanup func(), err error)
	// mcpRequestMeta is Options.MCPRequestMeta.
	mcpRequestMeta map[string]any

	// auditProtocolRef names the bundle's self-audit protocol in the audit
	// guidance ("protocols/self-audit.md"), or "" when the bundle ships none.
	auditProtocolRef string

	// outputSchema is the task's required terminal machine-output contract. It
	// is passed into the one agentcore.Run; the driver never implements a second
	// generation loop of its own.
	outputSchema json.RawMessage
	// fellBackTo is the model the last Execute fell back to and finished on
	// (FellBackTo); "" when the run's own model served it.
	fellBackTo string
}

// Options configure a scheduled Agent.
type Options struct {
	Config         *config.Config
	Model          fantasy.LanguageModel
	FallbackModel  fantasy.LanguageModel
	FallbackModels []fantasy.LanguageModel
	MCPClient      *mcp.Client
	// MCPBroker/MCPCatalog replace local-client calls and discovery for a
	// broker-owned scheduled scope. Nil preserves the concrete client path.
	MCPBroker  agentcore.MCPBroker
	MCPCatalog []mcp.ServerTool
	// MCPToolAllowlist is the per-server tool allowlist (Gate-2), keyed by
	// manifest server name. Production broker mode scrubs Config.MCPServers
	// after broker boot (the parent retains no connector state), so the DRIVER
	// injects the public allowlist here; nil derives the gate from
	// Config.MCPServers (the local compatibility path).
	MCPToolAllowlist agentcore.MCPAllowlist
	NativeTools      []fantasy.AgentTool
	// SystemPrompt is the static base: the same for every task on one persona.
	SystemPrompt string
	// RunPromptSections is what belongs to this one run (a previous run's
	// output, the output schema, the owner's skills, the shared files). It is
	// sent after SystemPrompt and the Agent Notes, never before them.
	RunPromptSections string
	Persona           string
	MaxIterations     int
	// MaxCostUSD / MaxTotalTokens are the TASK's own per-run ceilings (#1533):
	// 0 = inherit the deployment ceiling; >0 replaces it for this run through
	// the same checkCeilings path the deployment ceiling uses.
	MaxCostUSD     float64
	MaxTotalTokens int
	Sandbox        *sandbox.Sandbox
	LogFile        string
	OutputSchema   json.RawMessage

	// MCPRosterNarrowing, when non-empty, declares MCPToolAllowlist exhaustive
	// and exact for the run (agentcore.RunConfig.MCPRosterNarrowing, #1603): a
	// server with no entry of its own registers no MCP tools. scheduledrun sets it to
	// "required_tools_only" with an allowlist narrowed to the task's
	// EXECUTION REQUIREMENTS required_tools. "" = Gate-2 as before.
	MCPRosterNarrowing string

	// NotesProvider supplies the admin-curated knowledge base appended to the
	// system prompt at run start (both modes inject the same notes). Nil = none.
	NotesProvider agentcore.NotesProvider
	// NoteProposer stages agent-proposed note edits (propose_note). It and
	// NotesProvider are inert since ADR-0111: nothing wires them and no
	// propose_note tool is registered (follow-up FU-42 of #2102).
	NoteProposer agentcore.NoteProposer

	// SkillProposer stages agent-drafted personal skills (propose_skill) for
	// the TASK OWNER's review (docs/SKILLS.md phase 3). The runner binds it
	// per run to the owner resolved from task.CreatedBy; nil (owner
	// unresolvable, or a runner without the seam) leaves the tool
	// unregistered and the interceptor answering "unavailable".
	SkillProposer agentcore.SkillProposer

	// TaskID is the scheduled task this run belongs to (RunConfig.TaskID).
	TaskID uuid.UUID

	// CredentialAllowlist scopes which (server, account) MCP pairs this task may
	// call (Gate-3, #184). nil = inherit global. Threaded into RunConfig so the
	// run loop denies any pair not on the list before the call is dispatched.
	CredentialAllowlist agentcore.CredentialAllowlist

	// ThinkingBudget is the per-task extended-thinking override (#220): nil =
	// inherit the global default. The DRIVER (scheduledrun) sets it from the
	// task's ThinkingBudgetTokens column.
	ThinkingBudget *int

	// PersonaPolicy is the per-persona tool allowlist (Gate-4, #294) for this
	// task's resolved persona. nil = no narrowing (current behavior). The DRIVER
	// (scheduledrun) resolves it from the bundle manifest's personas: block for
	// the task's effective persona and threads it into RunConfig.
	PersonaPolicy *agentcore.PersonaToolPermissions
	// PrepareEmailAttachments is agentcore.Deps.PrepareEmailAttachments. The
	// scheduled driver binds it to the run's working directory. nil = no
	// rewrite.
	PrepareEmailAttachments func(args map[string]any) (cleanup func(), err error)
	// MCPRequestMeta is agentcore.Deps.MCPRequestMeta: `_meta` entries every
	// MCP call of the run carries. nil = none.
	MCPRequestMeta map[string]any
	// AuditProtocolRef is the workspace-relative self-audit protocol path the
	// audit guidance names, from AuditProtocolRef(protocolsDir); "" when the
	// bundle ships none, so the model is never sent after a missing file.
	AuditProtocolRef string

	// Overlay is the per-user remote-MCP overlay (#443): the task owner's
	// OAuth-connected hosted servers, wired via the same compositeBroker the
	// interactive path uses. nil = no overlay. The DRIVER (scheduledrun) builds
	// and closes it.
	Overlay *RemoteMCPOverlay

	// VerifierModel is the resolved FLEET_VERIFIER_MODEL, the dedicated
	// end-of-run verifier. Nil (the default) means the run's own Model judges
	// its completeness; the fallback model is used only to retry a verifier
	// call that produced no verdict.
	VerifierModel fantasy.LanguageModel

	// CompletionAnySucceeded is the task's deterministic completion predicate
	// (#1602): full roster tool names (mcp_<server>_<tool> or native), resolved
	// by the driver from the EXECUTION REQUIREMENTS completion.any_succeeded
	// clause. When a listed tool has a successful execution by the time the
	// audit/finish enforcement clears, the run is complete without the
	// end-of-run verifier. nil = no predicate: every finish is verified
	// exactly as before.
	CompletionAnySucceeded []string
	// CompletionBlockedWhen is the completion clause's optional blocked rule
	// (EXECUTION REQUIREMENTS completion.blocked_when), resolved by the driver:
	// a predicate-completed run whose recording call carried a declared
	// blocked value finishes as success with run outcome "blocked". nil = no
	// rule.
	CompletionBlockedWhen *CompletionBlockedWhen
}

// NewAgent builds a scheduled driver from options. The session log is fresh.
func NewAgent(opts Options) *Agent {
	maxIter := opts.MaxIterations
	if maxIter <= 0 && opts.Config != nil {
		maxIter = opts.Config.LiveMaxIterations()
	}
	if maxIter <= 0 {
		maxIter = 500
	}
	a := &Agent{
		config:                  opts.Config,
		model:                   opts.Model,
		fallbackModel:           opts.FallbackModel,
		fallbackModels:          append([]fantasy.LanguageModel(nil), opts.FallbackModels...),
		mcpClient:               opts.MCPClient,
		mcpBroker:               opts.MCPBroker,
		mcpCatalog:              cloneMCPCatalog(opts.MCPCatalog),
		mcpToolAllowlist:        opts.MCPToolAllowlist,
		mcpRosterNarrowing:      opts.MCPRosterNarrowing,
		overlay:                 opts.Overlay,
		nativeTools:             opts.NativeTools,
		systemPrompt:            opts.SystemPrompt,
		runPromptSections:       opts.RunPromptSections,
		persona:                 opts.Persona,
		maxIterations:           maxIter,
		costCeilingOverride:     opts.MaxCostUSD,
		tokenCeilingOverride:    opts.MaxTotalTokens,
		logSession:              NewLogSession(),
		sb:                      opts.Sandbox,
		loadedServers:           make(map[string]bool),
		logFile:                 opts.LogFile,
		notesProvider:           opts.NotesProvider,
		noteProposer:            opts.NoteProposer,
		skillProposer:           opts.SkillProposer,
		taskID:                  opts.TaskID,
		credentialAllowlist:     opts.CredentialAllowlist,
		thinkingBudget:          opts.ThinkingBudget,
		personaPolicy:           opts.PersonaPolicy,
		prepareEmailAttachments: opts.PrepareEmailAttachments,
		mcpRequestMeta:          opts.MCPRequestMeta,
		auditProtocolRef:        opts.AuditProtocolRef,
		outputSchema:            append(json.RawMessage(nil), opts.OutputSchema...),
		verifierModel:           opts.VerifierModel,
	}
	if len(opts.CompletionAnySucceeded) > 0 {
		a.completionAnySucceeded = make(map[string]bool, len(opts.CompletionAnySucceeded))
		for _, name := range opts.CompletionAnySucceeded {
			a.completionAnySucceeded[name] = true
		}
		a.completionBlocked = newCompletionBlockedRule(opts.CompletionBlockedWhen)
	}
	return a
}

// LogSession exposes the run's session log.
func (a *Agent) LogSession() *LogSession { return a.logSession }

// FellBackTo names the model the last Execute fell back to and finished on
// (the task's fallback model, a provider failover to another model), or ""
// when the run's own model served it or the run made no model call. The
// runner files the run's spend under it, since that model billed it (F-209),
// the way a chat turn files a fallback's spend (TurnResult.FellBack). A
// failover to the same model on another provider is not a fallback.
func (a *Agent) FellBackTo() string { return a.fellBackTo }

// scheduledInput is the one-shot InputSource: the task text + persona-derived
// system prompt, no live history.
type scheduledInput struct {
	systemPrompt string
	task         string
	label        string
}

func (s scheduledInput) Prompt(_ context.Context) (string, []fantasy.Message, string, error) {
	return s.systemPrompt, []fantasy.Message{fantasy.NewUserMessage(s.task)}, s.label, nil
}

// scheduledObserver writes run events into the JSON session log. Text
// deltas accumulate into the assistant message at round end. The core writes
// complete tool records directly; this observer only sees their UI previews.
type scheduledObserver struct {
	session *LogSession
}

func (o *scheduledObserver) Observe(eventType string, payload map[string]any) {
	if o.session == nil {
		return
	}
	switch eventType {
	case "enforcement":
		if msg, ok := payload["message"].(string); ok {
			t := "system_enforcement"
			o.session.AddMessageWithMetadata(roleUser, msg, nil, nil, &t, nil, nil, "")
		}
	case "text":
		if msg, ok := payload["text"].(string); ok && msg != "" {
			o.session.AddMessage(roleAssistant, msg, nil, nil)
		}
	}
}

// multiObserver fans a single Observe to every wrapped Observer in order. It is
// the seam that lets a scheduled run's events reach BOTH the captain's-log writer
// (scheduledObserver) AND an optional live SSE buffer attached by the worker pool
// via agentcore.WithStreamObserver (#200) — the live stream consumes the exact
// same event stream the persisted log does, with no second governance path. A
// nil member is skipped so callers can compose without nil-checking.
type multiObserver []agentcore.Observer

func (m multiObserver) Observe(eventType string, payload map[string]any) {
	for _, o := range m {
		if o != nil {
			o.Observe(eventType, payload)
		}
	}
}

// composeObserver builds the run's Observer: always the captain's-log writer,
// plus the optional context-carried stream sink (#200). When no stream sink is
// present it returns the bare scheduledObserver so the common path is unchanged.
func composeObserver(ctx context.Context, base agentcore.Observer) agentcore.Observer {
	if stream := agentcore.StreamObserverFromContext(ctx); stream != nil {
		return multiObserver{base, stream}
	}
	return base
}

// scheduledPolicy layers a bounded completion verifier and optional one-time
// quality review onto the shared audit/finish enforcement. Failed verification
// permits repair rounds but never grants completion merely by exhausting checks.
type scheduledPolicy struct {
	inner                *agentcore.ScheduledPolicy
	agent                *Agent
	task                 string
	verified             bool
	verificationAttempts int
	terminalErr          error
	// roundFinalText is the closing assistant text of the round that just
	// ended, handed over by the core (RoundFinalTextReceiver) immediately
	// before each CanFinish. It is provably tied to the round boundary — a
	// textless repair round yields "" — and the session cannot supply it: the
	// driver persists the completed response only after agentcore.Run returns.
	roundFinalText string
	// judgedAnswer is the run's answer as it stood when the model finish gate
	// (the end-of-run verifier) last judged it and sent the run back for
	// repair. The repair round's closing text is APPENDED
	// to it: a repair asked for what was missing, and in production the model
	// answered with exactly that — a short supplement — which the verifier,
	// judging the supplement alone, declared a missing report on every check
	// until the run dead-lettered while the text it left behind held every
	// requested item. RunAnswer hands the same composition back to the core as
	// the run's final text, so the gates judge the answer the user receives.
	// Rounds the audit/finish enforcement refused for want of a passed
	// self-audit enter it too: their closing texts are the answer the model
	// gave before its audit, and any correction it wrote while auditing
	// (keepAnswerBeforeAudit, #1826). Every other refused round is superseded
	// by the next round's text, as before.
	judgedAnswer string
	// answerBeforeAudit is set while judgedAnswer holds only text kept before
	// the audit, no model gate having sent the run back yet. An aborted audit
	// drops it (the abort is the run's last word on whether that answer
	// stands). A gate that sends the run back for repair clears the flag
	// (keepJudgedAnswer): the repair round composes with the answer as it then
	// stood, kept text included, and that holds for a verifier that returned
	// no valid verdict too, since its repair composes the same way (#1675).
	answerBeforeAudit bool
	// replaceJudged is set when keepJudgedAnswer found a structured JSON
	// answer on an output-schema task: the repair round's text is then the
	// whole corrected answer, so it replaces the judged text instead of being
	// appended after it (a textless repair round keeps the judged text).
	replaceJudged bool
	// runCtx is the run's context, captured at build time so the end-of-run
	// verifier's model calls honor the run's deadline/cancellation (CanFinish
	// itself takes no ctx). Falls back to context.Background() if unset.
	runCtx context.Context
	// observer is the run's Observer (set by Execute once composed), through
	// which the completion predicate announces itself. nil-safe.
	observer agentcore.Observer
	// verifierWarning is set when Gate 1 failed open on a verifier that could
	// not return a verdict after a clean audit (#1602): the reason, persisted
	// as the completion_unverified_verifier_error warning once the run has
	// actually succeeded. A later verdict clears it.
	verifierWarning string
	// blockedDetail is set when the completion predicate completed the run and
	// the task's blocked rule matched the recording call
	// (evaluateBlockedOutcome): the detail persisted as run outcome "blocked"
	// once the run has actually succeeded.
	blockedDetail string
}

// verifierRetryDelay is the pause before the one retry of a verifier call that
// errored (#1602). A variable so tests do not sleep.
var verifierRetryDelay = 5 * time.Second

// SetRoundFinalText records the round's closing assistant text for the finish
// gates. Called by agentcore.Run before every CanFinish consultation.
func (p *scheduledPolicy) SetRoundFinalText(text string) {
	p.roundFinalText = text
}

// latestRunText returns the run's answer for the finish gates: the answer a
// gate last sent back for repair (judgedAnswer), followed by the closing
// message of the round that just ended — the same text RunAnswer makes the
// run's result. A run that has produced no text at all yields "", which the
// verifier surfaces as the explicit "(no final response text)" marker; prose
// from a round the audit/finish enforcement refused is included only when it
// refused the round for want of a passed self-audit (keepAnswerBeforeAudit),
// because the result includes only those rounds too.
func (p *scheduledPolicy) latestRunText() string {
	return composeRunAnswer(p.judgedAnswer, p.roundFinalText, p.replaceJudged)
}

// RunAnswer is the run's final text once CanFinish has granted completion:
// the judged answer composed with the final round's closing text, i.e.
// exactly what the finish gates approved.
func (p *scheduledPolicy) RunAnswer(roundText string) string {
	return composeRunAnswer(p.judgedAnswer, roundText, p.replaceJudged)
}

// keepJudgedAnswer records that a model finish gate judged the current answer
// and sent the run back for repair: the repair round's text is composed with
// it (composeRunAnswer) rather than replacing it — except when the task has an
// output schema AND the judged answer is a structured JSON value or draft. A
// supplement appended to JSON makes two values (or leaves broken JSON in front
// of the corrected value), which the verifier rejects as "not exactly one JSON
// object" on every remaining check until the run dead-letters, so there the
// repair round's text replaces the judged answer (a textless repair round
// still keeps it). A prose answer on a schema task keeps the append: its JSON
// is produced afterwards by completeRun.
func (p *scheduledPolicy) keepJudgedAnswer() {
	p.judgedAnswer = p.latestRunText()
	p.replaceJudged = p.agent != nil && len(p.agent.outputSchema) > 0 && isStructuredAnswerDraft(p.judgedAnswer)
	p.answerBeforeAudit = false
}

// keepAnswerBeforeAudit runs when the audit/finish enforcement has just
// refused the round for want of a passed self-audit (#1826): the "Before
// finishing: audit …" request, or "Audit not confirmed" while the model has
// not had a confirm_audit accepted. The round's closing text is an answer the
// model gave before its audit, and the round that ends the audit often closes
// with only a pointer back to it ("the table is in my previous message").
// Superseding the answer with that pointer stored a success with no
// deliverable. So the text composes into the judged answer, which the
// post-audit closing text composes with in turn (composeRunAnswer: appended,
// kept once if restated, replaced on a schema task whose answer is one JSON
// value), and the refusal tells the model so, as a verifier repair's does.
// Every such round composes, not only the first: a correction the model
// writes in a later refused round (it audited, fixed a value, and has not
// called confirm_audit yet) must follow the answer it corrects rather than
// be dropped under a closing text that calls the kept answer corrected. No
// model gate runs before the audit passes, so the judged answer here holds
// only text this method kept. A textless round adds nothing and no note.
func (p *scheduledPolicy) keepAnswerBeforeAudit(msgs []string) []string {
	if strings.TrimSpace(p.roundFinalText) == "" || len(msgs) == 0 {
		return msgs
	}
	p.keepJudgedAnswer()
	p.answerBeforeAudit = true
	note := auditAnswerNote
	if p.replaceJudged {
		note = auditReplaceNote
	}
	msgs = append([]string(nil), msgs...)
	msgs[len(msgs)-1] += " " + note
	return msgs
}

// stripOptionalCodeFence trims whitespace and unwraps at most one Markdown
// code fence, reporting whether the opening fence explicitly declared a JSON
// language tag (for example ```json). An unclosed ```json fence still unwraps
// its body so a truncated fenced draft is recognized as structured output.
func stripOptionalCodeFence(text string) (body string, jsonFence bool) {
	text = strings.TrimSpace(text)
	rest, ok := strings.CutPrefix(text, "```")
	if !ok {
		return text, false
	}
	nl := strings.IndexByte(rest, '\n')
	if nl < 0 {
		return "", isJSONFenceTag(rest)
	}
	jsonFence = isJSONFenceTag(rest[:nl])
	inner := rest[nl+1:]
	if trimmed, closed := strings.CutSuffix(strings.TrimSpace(inner), "```"); closed {
		return strings.TrimSpace(trimmed), jsonFence
	}
	return strings.TrimSpace(inner), jsonFence
}

func isJSONFenceTag(tag string) bool {
	lang := strings.ToLower(strings.TrimSpace(tag))
	return lang == "json" || lang == "jsonc" || lang == "jsonl" || strings.HasPrefix(lang, "json ")
}

// isSingleJSONValue reports whether text is exactly one JSON value (object,
// array or scalar — a scalar output schema asks for one), optionally inside
// one Markdown code fence.
func isSingleJSONValue(text string) bool {
	text = strings.TrimSpace(text)
	if body, ok := strings.CutPrefix(text, "```"); ok {
		if nl := strings.IndexByte(body, '\n'); nl >= 0 {
			body = body[nl+1:]
		}
		if inner, ok := strings.CutSuffix(strings.TrimSpace(body), "```"); ok {
			text = strings.TrimSpace(inner)
		}
	}
	if text == "" {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(text))
	var v json.RawMessage
	if dec.Decode(&v) != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}

// isStructuredAnswerDraft reports whether text on an output-schema task looks
// syntactically like a JSON answer or JSON draft rather than prose. Every valid
// single JSON value qualifies (isSingleJSONValue), as do explicit ```json /
// ```jsonc / ```jsonl fenced blocks and syntactically recognizable malformed or
// truncated object, array, and scalar JSON drafts (including leading or
// trailing // and /* */ comments): appending a repair round to a broken JSON
// draft leaves the broken JSON in front of the repaired value, so no later
// repair round can produce one valid JSON value.
//
// Because prose answers on output-schema tasks must still compose by appending
// (completeRun generates the schema-compliant JSON afterward), inputs that
// cannot be distinguished from prose stay false: prose with a trailing JSON
// snippet ("Report: {...}"), unquoted words other than boolean/null keywords
// ("Done"), quoted phrases followed by prose ("\"Promo\" refreshed"),
// single-line brace placeholders without colons or quotes ("{see note above}",
// "{{placeholder}}"), and single-line bracketed prose prefixes or Markdown
// links ("[OK] ...", "[2026-11-11] ...", "[1] ...", "[Label](url)").
func isStructuredAnswerDraft(text string) bool {
	if isSingleJSONValue(text) {
		return true
	}
	body, jsonFence := stripOptionalCodeFence(text)
	if jsonFence {
		return true
	}
	body, hadLeadingComment := stripLeadingJSONComments(body)
	if body == "" {
		return hadLeadingComment
	}
	if hadLeadingComment && isSingleJSONValue(body) {
		return true
	}
	switch body[0] {
	case '{':
		return isJSONObjectDraft(body)
	case '[':
		return isJSONArrayDraft(strings.TrimLeft(body[1:], " \t\r\n"))
	default:
		return isJSONScalarDraft(body)
	}
}

func stripLeadingJSONComments(s string) (rest string, hadComment bool) {
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "//") {
			hadComment = true
			nl := strings.IndexByte(s, '\n')
			if nl < 0 {
				return "", true
			}
			s = s[nl+1:]
			continue
		}
		if strings.HasPrefix(s, "/*") {
			hadComment = true
			end := strings.Index(s[2:], "*/")
			if end < 0 {
				return "", true
			}
			s = s[2+end+2:]
			continue
		}
		return s, hadComment
	}
}

func hasJSONCommentPrefix(s string) bool {
	return strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/*")
}

// isJSONScalarDraft reports whether body looks syntactically like a malformed
// or truncated scalar JSON value (string, number, boolean, or null) rather than
// prose.
func isJSONScalarDraft(body string) bool {
	if body[0] == '"' {
		dec := json.NewDecoder(strings.NewReader(body))
		var first string
		if dec.Decode(&first) != nil {
			return true
		}
		after := strings.TrimLeft(body[dec.InputOffset():], " \t\r\n")
		if after == "" || hasJSONCommentPrefix(after) {
			return true
		}
		switch after[0] {
		case '"', ',', '}', ']', '[', '{', ':':
			return true
		default:
			return false
		}
	}
	if body[0] == '-' || (body[0] >= '0' && body[0] <= '9') {
		return isMalformedJSONNumberDraft(body)
	}
	return isJSONKeywordDraft(body)
}

func isMalformedJSONNumberDraft(body string) bool {
	if idx := strings.Index(body, "//"); idx >= 0 {
		body = strings.TrimSpace(body[:idx])
	} else if idx := strings.Index(body, "/*"); idx >= 0 {
		body = strings.TrimSpace(body[:idx])
	}
	if body == "" {
		return false
	}
	if body == "-" {
		return true
	}
	if body[0] == '-' && (len(body) < 2 || body[1] < '0' || body[1] > '9') {
		return false
	}
	for i := 0; i < len(body); i++ {
		b := body[i]
		switch {
		case b >= '0' && b <= '9':
		case b == '+' || b == '-' || b == '.' || b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == ',' || b == '}' || b == ']':
		case b == 'e' || b == 'E':
			if i == 0 || body[i-1] < '0' || body[i-1] > '9' {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func isJSONKeywordDraft(body string) bool {
	n := 0
	for n < len(body) && ((body[n] >= 'a' && body[n] <= 'z') || (body[n] >= 'A' && body[n] <= 'Z')) {
		n++
	}
	if n == 0 {
		return false
	}
	word := body[:n]
	after := strings.TrimLeft(body[n:], " \t\r\n")
	if after == "" {
		for _, kw := range [...]string{"true", "false", "null"} {
			if strings.HasPrefix(kw, word) {
				return true
			}
		}
		switch word {
		case "True", "False", "Null", "None", "TRUE", "FALSE", "NULL", "undefined", "NaN":
			return true
		default:
			return false
		}
	}
	switch word {
	case "true", "false", "null", "True", "False", "Null", "None":
	default:
		return false
	}
	if hasJSONCommentPrefix(after) {
		return true
	}
	switch after[0] {
	case ',', '}', ']':
		return true
	}
	switch after {
	case "true", "false", "null", "True", "False", "Null", "None":
		return true
	default:
		return false
	}
}

// isJSONObjectDraft reports whether body (starting with '{') looks like a
// malformed or truncated JSON object rather than brace-wrapped prose or
// template placeholders such as "{see note above}", "{placeholder}", or
// "{{placeholder}}".
func isJSONObjectDraft(body string) bool {
	trimmedOpen := strings.TrimLeft(body, "{ \t\r\n")
	if trimmedOpen == "" {
		return true
	}
	closeIdx := strings.IndexByte(trimmedOpen, '}')
	if closeIdx < 0 {
		return true
	}
	inside := strings.TrimSpace(trimmedOpen[:closeIdx])
	if inside == "" || strings.ContainsAny(inside, ":\"',[{]\r\n") {
		return true
	}
	after := strings.TrimLeft(trimmedOpen[closeIdx+1:], "} \t\r\n")
	if after == "" {
		return false
	}
	if hasJSONCommentPrefix(after) {
		return true
	}
	switch after[0] {
	case ',', '{', '[', ':':
		return true
	default:
		return false
	}
}

// isJSONArrayDraft reports whether rest (the bytes after a leading '[' and
// whitespace) looks like a malformed or truncated JSON array (including
// unquoted element drafts such as "[foo, bar]" or "[draft,") rather than a
// bracketed prose prefix ("[OK] ...", "[2026-11-11] ...", "[1] ...", "[ ] ...")
// or a Markdown link ("[Label](url)").
func isJSONArrayDraft(rest string) bool {
	if rest == "" {
		return true
	}
	switch rest[0] {
	case '{', '[', '"', '\'', ',':
		return true
	}
	closeIdx := strings.IndexByte(rest, ']')
	if closeIdx < 0 {
		return true
	}
	inside := rest[:closeIdx]
	if strings.ContainsAny(inside, "\r\n{[") {
		return true
	}
	rawAfter := rest[closeIdx+1:]
	if strings.HasPrefix(rawAfter, "(") && strings.Contains(rawAfter, ")") && !strings.ContainsAny(inside, "\"'") {
		return false
	}
	if strings.ContainsAny(inside, ",\"'") {
		return true
	}
	after := strings.TrimLeft(rawAfter, " \t\r\n")
	if after == "" || hasJSONCommentPrefix(after) {
		return true
	}
	switch after[0] {
	case ',', ']', '[', '{', '}':
		return true
	default:
		return false
	}
}

// verifierRepairAnswerNote is the note the verifier's repair nudge carries:
// repairAnswerNote, or the whole-answer note when keepJudgedAnswer chose to
// replace.
func (p *scheduledPolicy) verifierRepairAnswerNote() string {
	if p.replaceJudged {
		return replaceRepairAnswerNote
	}
	return repairAnswerNote
}

// composeRunAnswer combines the answer judged so far with a round's closing
// text:
//   - a textless round keeps the judged answer, and with nothing judged the
//     round's text is the answer;
//   - replace (a structured JSON answer, keepJudgedAnswer) makes the round's
//     text the answer;
//   - when one text already contains the other — compared with whitespace
//     collapsed, so equal texts count — only the longer is kept: a model that
//     restated its whole report in the repair round would otherwise persist
//     it twice;
//   - otherwise the round's text is a true supplement, appended after a blank
//     line.
func composeRunAnswer(judged, round string, replace bool) string {
	judged, round = strings.TrimSpace(judged), strings.TrimSpace(round)
	switch {
	case round == "":
		return judged
	case judged == "" || replace:
		return round
	}
	normJudged, normRound := strings.Join(strings.Fields(judged), " "), strings.Join(strings.Fields(round), " ")
	switch {
	case strings.Contains(normRound, normJudged):
		return round
	case strings.Contains(normJudged, normRound):
		return judged
	}
	return judged + "\n\n" + round
}

// repairAnswerNote tells the model how a verifier repair round composes with
// the answer it already gave, so the supplement it writes reads as one answer
// instead of restating the report a second time.
const repairAnswerNote = "Your closing text so far stays part of this run's final answer and your next closing text is appended to it, so write only what was missing or needs correcting — do not restate the rest."

// replaceRepairAnswerNote is repairAnswerNote's counterpart for a verifier
// repair on a structured-output task whose answer is one JSON value: the
// repair round's text replaces the judged answer, so it must be the whole
// corrected answer. (It was the phone-a-friend reviewer's note until ADR-0111
// removed the reviewer.)
const replaceRepairAnswerNote = "Your next closing text replaces your previous answer, so write the complete corrected answer."

// auditAnswerNote is the audit refusal's counterpart of repairAnswerNote: the
// answer the model gave before the audit stays, and what it writes after the
// audit is appended (keepAnswerBeforeAudit). auditReplaceNote is the
// counterpart of replaceRepairAnswerNote for a schema task whose answer is
// one JSON value: the next closing text replaces it, whether it comes after
// the audit or in another refused round before it, and nothing has been
// judged wrong, so it asks for the complete answer, not a corrected one.
const (
	auditAnswerNote  = "Your reply above stays part of this run's final answer and your closing text after the audit is appended to it, so write only what the audit changed or adds — do not restate the answer."
	auditReplaceNote = "Your next closing text replaces your reply above, so write the complete answer."
)

// The core hands the policy each round's closing text before consulting
// CanFinish, and takes the composed answer back once the run may finish; these
// are the seams the finish gates read, and the result carries, the run's
// answer through.
var (
	_ agentcore.RoundFinalTextReceiver = (*scheduledPolicy)(nil)
	_ agentcore.RunAnswerProvider      = (*scheduledPolicy)(nil)
)

func (p *scheduledPolicy) BeforeToolCall(toolName, toolCallID, rawInput string) (bool, string) {
	return p.inner.BeforeToolCall(toolName, toolCallID, rawInput)
}

func (p *scheduledPolicy) RecordToolResult(toolName, rawInput, resultText string, succeeded bool) {
	p.inner.RecordToolResult(toolName, rawInput, resultText, succeeded)
}

// CanFinish first defers to the audit/finish enforcement, keeping the answer
// of a round it refused for want of a passed self-audit
// (keepAnswerBeforeAudit). When that clears, a task-declared completion
// predicate that is satisfied finishes the run with no model gate (#1602).
// Otherwise it runs the end-of-run verifier until a clean
// verdict or the bounded review cap (missing actions become repair rounds). A
// verifier that cannot answer is retried once and, after a clean audit, fails
// open with a recorded warning instead of spending a check. The verifier is
// skipped when it has no model (endOfRunVerifierEnabled).
func (p *scheduledPolicy) CanFinish(round int) (bool, []string) {
	if p.terminalErr != nil {
		return false, nil
	}
	if ok, msgs := p.inner.CanFinish(round); !ok {
		if p.inner.FinishRefusedForAudit() {
			msgs = p.keepAnswerBeforeAudit(msgs)
		}
		return false, msgs
	}
	if p.inner.AuditAborted() {
		if p.answerBeforeAudit {
			p.judgedAnswer, p.replaceJudged, p.answerBeforeAudit = "", false, false
		}
		return true, nil
	}
	ctx := p.runCtx
	if ctx == nil {
		ctx = context.Background()
	}

	// Deterministic completion predicate (#1602). The task's producer declared
	// the tools whose success IS completion (EXECUTION REQUIREMENTS
	// completion.any_succeeded); a successful execution of any of them — the
	// same records and success classification the verifier reads — completes
	// the run without either model gate. It replaces only those gates: the
	// audit/finish enforcement above has already cleared, so an outstanding
	// declared commitment still blocks. No success of a listed tool falls
	// through to the verifier exactly as before.
	if tool := p.completionPredicateTool(); tool != "" {
		// A warning left by an earlier fail-open (a verifier outage) no
		// longer describes how this run finished: the predicate, not an
		// unverified pass, completed it.
		p.verifierWarning = ""
		p.recordCompletionPredicate(tool)
		p.evaluateBlockedOutcome()
		return true, nil
	}

	// Gate 1: end-of-run verifier (completeness re-check).
	if !p.verified && p.agent != nil && p.agent.endOfRunVerifierEnabled() {
		// The three-call cap counts EVERY verification. A spent cap must not
		// buy a fourth call — exhaustion never grants success. No path reaches
		// this today: the check that spends the cap either ends the run
		// (verificationFailed) or sets verified. It stays so that anything
		// which re-opens verification later (as the phone-a-friend reviewer's
		// repair did until ADR-0111) ends the run through the same exhaustion
		// path instead of buying another call.
		if p.verificationAttempts >= maxCompletionVerifications {
			return p.verificationFailed("a repair could not be re-verified within the cap", buildToolExecSummary(p.agent.logSession))
		}
		records := buildToolExecSummary(p.agent.logSession)
		missing, err := p.agent.runEndOfRunVerifier(ctx, p.task, p.latestRunText(), records)
		// twoOutages records that BOTH attempts ran and both were outages: the
		// fail-open is for a verifier that is down, not for a run whose own
		// deadline expired mid-check (the retry never ran), nor for a malformed
		// first verdict followed by a transport error.
		twoOutages := false
		if err != nil && ctx.Err() == nil {
			// A verifier call that produced no verdict is retried once before
			// anything else is decided (#1602) — on the fallback model when the
			// run has a different one, so an outage of the judging model does
			// not decide the run (endOfRunVerifierRetryModel).
			retryModel := p.agent.endOfRunVerifierRetryModel()
			logging.From(ctx).Warn("verifier failed, retrying once", "retry_in", verifierRetryDelay, "model", retryModel.Model(), "err", err)
			firstOutage := !errors.Is(err, errVerifierMalformedVerdict) && ctx.Err() == nil
			if sleepCtx(ctx, verifierRetryDelay) {
				missing, err = p.agent.runEndOfRunVerifierWith(ctx, retryModel, p.task, p.latestRunText(), records)
				twoOutages = firstOutage && err != nil && ctx.Err() == nil
			}
		}
		// The run ended while the verifier judged it (a Stop, the task's time
		// limit, a lost lease, a shutdown): its call failed on the ended
		// context. That is neither a verdict nor an outage, so it spends no
		// check and is not logged as a failure. It used to be both: the check
		// was spent, "verifier failed" was logged as an error, and with the
		// checks used up the run failed as unverified, so a stopped run's
		// transcript said it had failed verification. Finishing is refused
		// with nothing to add, and the loop ends the run as cancelled.
		if err != nil && ctx.Err() != nil {
			logging.From(ctx).Info("verifier stopped: the run ended", "err", err)
			return false, nil
		}
		switch {
		case err != nil && twoOutages && p.verifierOutageMayFailOpen(err, records):
			// Still no verdict, from an OUTAGE (transport, timeout), after this
			// run's own audit passed and its critical work landed with no
			// unresolved failed critical call: fail OPEN with a recorded warning instead of dead-lettering
			// audited work on the verifier's own outage.
			logging.From(ctx).Warn("verifier unavailable twice; the audit passed with no unresolved failed critical call, finishing unverified", "err", err)
			p.verifierWarning = err.Error()
			p.verified = true
		case err != nil:
			// A malformed or empty verdict (the verifier answered, but not with
			// a verdict), a run whose audit never actually passed, a run with no
			// critical call that landed, or a failed critical call on the
			// record: the pre-#1602 semantics — the check is spent.
			p.verificationAttempts++
			logging.From(ctx).Error("verifier failed", "err", err)
			p.keepJudgedAnswer()
			return p.verificationFailed("Completion verification could not produce a valid verdict: "+err.Error(), records)
		case len(missing) > 0:
			p.verificationAttempts++
			p.verifierWarning = ""
			p.keepJudgedAnswer()
			return p.verificationFailed(fmt.Sprintf("End-of-run verification found unresolved required actions: %v", missing), records)
		default:
			p.verificationAttempts++
			p.verifierWarning = ""
			p.verified = true
		}
	}

	return true, nil
}

// completionPredicateTool returns the first listed completion tool with a
// successful execution in the run's tool records, or "" when the task declared
// no predicate or none of its tools has succeeded (#1602).
func (p *scheduledPolicy) completionPredicateTool() string {
	if p.agent == nil || len(p.agent.completionAnySucceeded) == 0 {
		return ""
	}
	for _, r := range buildToolExecSummary(p.agent.logSession) {
		if r.Succeeded && p.agent.completionAnySucceeded[r.Name] {
			return r.Name
		}
	}
	return ""
}

// recordCompletionPredicate writes the [completion_predicate] breadcrumb and
// the fleet.completion_predicate event for the tool that satisfied the
// predicate.
func (p *scheduledPolicy) recordCompletionPredicate(tool string) {
	logging.From(p.runCtx).Info("Completion predicate satisfied; skipping the end-of-run verifier", "tool", tool)
	t := messageTypeCompletionPredicate
	p.agent.logSession.AddMessageWithMetadata(roleUser, fmt.Sprintf(
		"[completion_predicate] satisfied by %s — the task's EXECUTION REQUIREMENTS completion clause lists it and it executed successfully, so the end-of-run verifier was skipped",
		tool), nil, nil, &t, nil, nil, "")
	if p.observer != nil {
		p.observer.Observe(evtCompletionPredicate, map[string]any{"tool": tool, "clause": "any_succeeded"})
	}
}

// persistVerifierWarning records the completion_unverified_verifier_error
// warning for a run that finished after Gate 1 failed open (#1602). Called only
// once the run has returned success, so a run that fails later for another
// reason never carries it. The runner flags the task's terminal message from it.
func (p *scheduledPolicy) persistVerifierWarning() {
	if p == nil || p.verifierWarning == "" || p.agent == nil {
		return
	}
	t := agentcore.MessageTypeCompletionUnverifiedVerifierError
	p.agent.logSession.AddMessageWithMetadata(roleUser, fmt.Sprintf(
		"[%s] WARNING: the end-of-run verifier could not return a verdict (twice: %s). The run's audit passed and its critical work landed with no unresolved failed critical call, so it finished WITHOUT model verification — review the result before relying on it.",
		agentcore.MessageTypeCompletionUnverifiedVerifierError, agentcore.RedactSecrets(p.verifierWarning)), nil, nil, &t, nil, nil, "")
}

// verifierOutageMayFailOpen reports whether a verifier that still has no
// verdict after its retry may let the run finish unverified (#1602). All four
// must hold:
//   - it was an outage, not a malformed verdict (errVerifierMalformedVerdict);
//   - this run's OWN audit passed (ScheduledPolicy.AuditConfirmed), not merely
//     finish enforcement;
//   - no critical tool's last execution failed (failedCriticalCalls);
//   - at least one critical tool executed successfully. The audit alone proves
//     nothing here: finish enforcement already demands it of every run, and
//     confirm_audit(success=true, critical_actions=[]) is the model grading
//     itself. A run that never attempted its audited work — a refresh that
//     wrongly decided there was nothing to do — has no failed critical call
//     either, so without a landed one it keeps the spend-a-check path.
func (p *scheduledPolicy) verifierOutageMayFailOpen(err error, records []toolExecRecord) bool {
	if errors.Is(err, errVerifierMalformedVerdict) || p.inner == nil || !p.inner.AuditConfirmed() {
		return false
	}
	return len(failedCriticalCalls(records)) == 0 && succeededCriticalCall(records)
}

// succeededCriticalCall reports whether any critical action executed
// successfully in the run (same records, success classification and
// agentcore.CriticalActionKey classification as failedCriticalCalls).
func succeededCriticalCall(records []toolExecRecord) bool {
	for _, r := range records {
		if !r.Succeeded {
			continue
		}
		if _, critical := agentcore.CriticalActionKey(r.Name); critical {
			return true
		}
	}
	return false
}

// failedCriticalCalls names the critical tools with a failed attempt that
// later SUCCESSES did not resolve (same records and success classification as
// the verifier), each name once. A failure is resolved by later successes of
// the same action (agentcore.CriticalActionKey: the same tool, or its alias
// twin on the same server, critical_tool_aliases #1604) that wrote every
// record it targeted, one call or several (supersedes). A success that wrote
// another record resolves nothing: an upload that landed deal B says nothing
// about the failed write to deal A. A twin on another server or client variant
// is another action and resolves nothing.
func failedCriticalCalls(records []toolExecRecord) []string {
	type attempt struct {
		key    agentcore.CriticalAction
		record toolExecRecord
		// remaining is the failed attempt's record set (deal_id / deal_ids)
		// not yet written by a later success; nil when it names no record.
		remaining  map[string]bool
		superseded bool
	}
	var attempts []attempt
	for _, r := range records {
		key, critical := agentcore.CriticalActionKey(r.Name)
		if !critical {
			continue
		}
		if r.Succeeded {
			for i := range attempts {
				if prior := &attempts[i]; !prior.superseded && prior.key == key && !prior.record.Succeeded {
					prior.superseded = supersedes(prior.record, prior.remaining, r)
				}
			}
		}
		a := attempt{key: key, record: r}
		if !r.Succeeded {
			if ids := bindingRecords(recordBinding(r)); len(ids) > 0 {
				a.remaining = make(map[string]bool, len(ids))
				for _, id := range ids {
					a.remaining[id] = true
				}
			}
		}
		attempts = append(attempts, a)
	}
	var failed []string
	reported := make(map[string]bool)
	for _, a := range attempts {
		if !a.superseded && !a.record.Succeeded && !reported[a.record.Name] {
			reported[a.record.Name] = true
			failed = append(failed, a.record.Name)
		}
	}
	return failed
}

// supersedes applies a later SUCCESS (only a success supersedes: a failed
// attempt proves nothing landed, and letting it supersede would bridge
// lineages) to a failed attempt of the same action, and reports whether the
// failure is now resolved. remaining is the failed attempt's outstanding
// record set, which it consumes as successes write those records, so a batch
// retried piecewise ([a,b] failed, then [a] and [b] landed) resolves once
// every record has landed.
//   - The same tool: a retry that names no record, or of a failure that named
//     none (a page by slug, a stale-version retry), supersedes as a retry
//     always has. Otherwise it resolves the records it wrote.
//   - An alias twin (another spelling of the action on the same server) must
//     prove its target: both argument projections complete (the verifier's
//     evidence dropped nothing) and a non-empty record binding
//     (agentcore.CallRecordBinding — deal_id, or a deal_ids set). Agreeing on
//     other arguments proves nothing — a shared dry_run flag, the same page
//     slug — so a twin that names no record never resolves anything, and the
//     outage spends a check, as it did before twins superseded.
func supersedes(failed toolExecRecord, remaining map[string]bool, success toolExecRecord) bool {
	wrote := bindingRecords(recordBinding(success))
	if failed.Name == success.Name {
		if remaining == nil || len(wrote) == 0 {
			return true
		}
	} else if failed.ArgumentsOmitted || success.ArgumentsOmitted || remaining == nil || len(wrote) == 0 {
		return false
	}
	for _, id := range wrote {
		delete(remaining, id)
	}
	return len(remaining) == 0
}

// bindingRecords splits a CallRecordBinding into its record ids.
func bindingRecords(binding string) []string {
	if id, ok := strings.CutPrefix(binding, "id:"); ok {
		return []string{id}
	}
	if ids, ok := strings.CutPrefix(binding, "ids:"); ok {
		return strings.Split(ids, "\x00")
	}
	return nil
}

// recordBinding rebuilds a record's top-level projected arguments (JSON
// Pointer "/key" paths) into a JSON object and reads its record binding.
func recordBinding(r toolExecRecord) string {
	top := make(map[string]any, len(r.Arguments))
	for path, v := range r.Arguments {
		if key, ok := strings.CutPrefix(path, "/"); ok && !strings.Contains(key, "/") {
			top[key] = v
		}
	}
	raw, err := json.Marshal(top)
	if err != nil {
		return ""
	}
	return agentcore.CallRecordBinding(string(raw))
}

// sleepCtx waits d or until ctx is done, reporting whether the full wait
// elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *scheduledPolicy) verificationFailed(detail string, records []toolExecRecord) (bool, []string) {
	if p.verificationAttempts >= maxCompletionVerifications {
		// This is a host verification failure, not a model audit abort. In
		// particular, an exhausted review must not loop against the audit guard
		// that refuses aborts after all committed actions have executed. The
		// dead-letter reason names the connector calls that DID succeed, so an
		// operator reading it knows what already went out before rerunning —
		// the verifier's own list may still ask for one of them again.
		p.terminalErr = fmt.Errorf("%w after %d checks: %s. Completed external actions have not been rolled back; inspect their results before rerunning. %s",
			agentcore.ErrCompletionUnverified, p.verificationAttempts, detail, successfulConnectorCalls(records))
		return false, nil
	}
	return false, []string{detail + " Check the existing tool evidence and complete genuinely missing work. Do not repeat successful external actions merely to supply evidence; use read-only verification instead. " + p.verifierRepairAnswerNote() + " Completion will be checked again."}
}

// successfulConnectorCalls renders the connector (mcp_*) calls that succeeded
// this run, with counts, for the exhausted-verification reason. Bounded to a
// handful of names; the transcript keeps the full record.
func successfulConnectorCalls(records []toolExecRecord) string {
	const maxNames = 8
	counts := make(map[string]int)
	for _, r := range records {
		if r.Succeeded && strings.HasPrefix(r.Name, "mcp_") {
			counts[r.Name]++
		}
	}
	if len(counts) == 0 {
		return "No connector call succeeded this run."
	}
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for i, name := range names {
		if i == maxNames {
			parts = append(parts, fmt.Sprintf("and %d more", len(names)-maxNames))
			break
		}
		parts = append(parts, fmt.Sprintf("%s ×%d", name, counts[name]))
	}
	return "Successful connector calls this run: " + strings.Join(parts, ", ") + "."
}

func (p *scheduledPolicy) TerminalError() error { return p.terminalErr }

// Unwrap exposes the inner ScheduledPolicy so agentcore's loop can reach the
// orchestration state (usage accounting) and bind the confirm_audit tool —
// without the wrapper having to expose agentcore's unexported state type.
func (p *scheduledPolicy) Unwrap() agentcore.Policy { return p.inner }

// Execute drives one scheduled task to completion through agentcore.Run. The
// session log is persisted on every exit path.
func (a *Agent) Execute(ctx context.Context, task string) (retErr error) {
	defer writeLogFile(ctx, a.logSession, a.logFile)
	defer func() {
		// A surfaced cancel (#1105) is attribution, not a fault: the runner's
		// stop/pause/interrupt paths write their own transcript line ("Task
		// stopped by …", "Paused awaiting human input: …"), so a "[fatal]"
		// entry here would mislabel every ask-pause and operator stop.
		if retErr == nil || errors.Is(retErr, agentcore.ErrRunCancelled) {
			return
		}
		// Scrub before both sinks. RedactSecrets already guards tool output,
		// the stream sink, hooks and the session log; run-error strings were
		// the one path that skipped it, and the transcript write below is
		// persisted and operator-visible, so it is the larger half.
		msg := agentcore.RedactSecrets(retErr.Error())
		if ctx.Err() != nil {
			// The run's end (a Stop, the time limit, a lost lease, a
			// shutdown) cut short whatever step returned the error, and the
			// runner attributes the run to it, as chat's failedTurnResult
			// does a turn: the error is still returned, but it is not the
			// run's fault to write as one.
			logging.From(ctx).Info("Execute returning error: the run ended", "err", msg)
			return
		}
		t := "error"
		a.logSession.AddMessageWithMetadata(roleUser, "[fatal] "+msg, nil, nil, &t, nil, nil, "")
		logging.From(ctx).Error("Execute returning error", "err", msg)
	}()

	a.logSession.AddMessage(roleUser, task, nil, nil)

	// The native loop drives the LLM through fleet's resolved OpenRouter model;
	// without one there is nothing to run.
	if a.model == nil {
		return fmt.Errorf("no language model configured — set OPENROUTER_API_KEY")
	}

	// Inject the admin-curated knowledge base into the system prompt (both modes
	// inject the same notes). They go after the static base prompt and before
	// the sections of this one run, so runs of different tasks and owners share
	// the longest prefix (docs/PROMPT-CACHE-CONTRACT.md). Failure to read notes is non-fatal — the run proceeds without
	// the notes section rather than aborting.
	var notes []agentcore.Note
	if a.notesProvider != nil {
		var err error
		if notes, err = a.notesProvider.PublishedNotes(ctx); err != nil {
			logging.From(ctx).Warn("agent notes unavailable; running without notes section", "err", err)
			notes = nil
		}
	}
	systemPrompt := scheduledSystemPrompt(a.systemPrompt, notes, a.runPromptSections)

	// Scheduled policy: audit gating + finish enforcement (agentcore) + verifier.
	var maxCostUSD float64
	var maxTotalTokens int
	if a.config != nil {
		maxCostUSD = a.config.LiveMaxCostUSD()
		maxTotalTokens = a.config.LiveMaxTotalTokens()
	}
	// A task's own max_cost_usd / max_total_tokens (#1533) REPLACE the config
	// ceiling, enforced through the same checkCeilings path and nothing else.
	if a.costCeilingOverride > 0 {
		maxCostUSD = a.costCeilingOverride
	}
	if a.tokenCeilingOverride > 0 {
		maxTotalTokens = a.tokenCeilingOverride
	}
	inner := agentcore.NewScheduledPolicy(a.logSession, maxCostUSD, maxTotalTokens)
	inner.SetAuditProtocolRef(a.auditProtocolRef)
	if a.noteProposer != nil {
		inner.SetNoteProposer(a.noteProposer)
	}
	if a.skillProposer != nil {
		inner.SetSkillProposer(a.skillProposer)
	}
	policy := &scheduledPolicy{inner: inner, agent: a, task: task, runCtx: ctx}

	nativeTools := a.nativeTools
	// propose_skill under the lockstep rule (docs/SKILLS.md phase 3).
	if a.skillProposer != nil {
		nativeTools = append(append([]fantasy.AgentTool{}, nativeTools...), tools.NewProposeSkillTool())
	}

	// Loader tools (mcp_list_servers / mcp_load_servers) drive the in-loop tool
	// rebuild via the agentcore MCPServersDirty hook. See loaderToolsForRun for
	// the two cases that get none.
	loaderTools := a.loaderToolsForRun()

	maxTokens := agentcore.DefaultMaxCompletionTokens
	if a.config != nil && a.config.LLMMaxTokens > 0 {
		maxTokens = a.config.LLMMaxTokens
	}
	temp := 0.3
	if a.config != nil {
		temp = a.config.LiveTemperature()
	}

	allow := a.mcpAllowlist()
	taskID := ""
	if a.taskID != uuid.Nil {
		taskID = a.taskID.String()
	}

	// Observer is the captain's-log writer, tee'd to a live SSE buffer when the
	// worker pool attached one via agentcore.WithStreamObserver (#200) so an
	// in-progress task's run log can be tailed without forking the event path.
	observer := composeObserver(ctx, agentcore.Observer(&scheduledObserver{session: a.logSession}))
	policy.observer = observer

	deps := agentcore.Deps{
		Input:             scheduledInput{systemPrompt: systemPrompt, task: task, label: a.logSession.Title},
		Observer:          observer,
		Policy:            inner, // inner policy exposes orchestration() for confirm_audit + usage
		Executor:          NewSandboxExecutor(a.sb),
		ReadWorkspaceFile: tools.WorkspaceFileReader(a.sb),
		// The run's own (scheduledrun binds it to the job's working directory).
		PrepareEmailAttachments: a.prepareEmailAttachments,
		MCPRequestMeta:          a.mcpRequestMeta,
		Model:                   a.model,
		FallbackModel:           a.fallbackModel,
		FallbackModels:          a.fallbackModels,
		MCPClient:               a.mcpClient,
		MCPBroker:               a.mcpBroker,
		MCPCatalog:              a.mcpCatalog,
		LogSession:              a.logSession,
		MCPServersDirty:         a.mcpDirty,
		ClearMCPDirty:           a.clearMCPDirty,
		// A real summary for compaction (window pressure, the resend budget and
		// its checkpoints, reactive recovery): without it the run kept a
		// one-line placeholder in place of everything it had learned.
		CompactionSummarizer: buildScheduledCompactionSummarizer(a.model),
	}
	// Per-user remote-MCP overlay (#443): wire the task owner's OAuth-connected
	// hosted servers via the SAME compositeBroker the interactive path uses, so a
	// headless run reaches them without mutating the shared/per-run bundle client.
	ApplyMCPOverlayWithBase(&deps, a.mcpClient, a.mcpBroker, a.mcpCatalog, a.overlay)
	// The verifier gate wraps the inner policy. We must drive CanFinish through
	// the wrapper while keeping the inner policy as Deps.Policy so agentcore's
	// confirm_audit tool + usage accounting bind to the same orchestration. We
	// achieve that by giving the wrapper the same orchestration: agentcore reads
	// CanFinish off Deps.Policy, so we instead set Deps.Policy to the wrapper and
	// rely on the wrapper delegating BeforeToolCall/RecordToolResult to inner.
	deps.Policy = policy

	cfg := agentcore.RunConfig{
		TaskID:              taskID,
		Temperature:         temp,
		MaxCompletionTokens: maxTokens,
		MaxIterations:       a.maxIterations,
		Allowlist:           allow,
		MCPRosterNarrowing:  a.mcpRosterNarrowing,
		Selection:           a.selection(),
		IncludeConfirmAudit: true,
		// Unattended runs gate proactive context compaction behind
		// FLEET_SCHEDULED_AUTO_COMPACT (#209): without it, pressure only warns
		// rather than silently rewriting the transcript.
		RequireCompactionOptIn: true,
		// Per-task credential allowlist (#184): scope which (server, account) MCP
		// pairs this task may call. nil = inherit global.
		CredentialAllowlist: a.credentialAllowlist,
		// Per-persona tool allowlist (#294): NARROW the registered roster to the
		// task persona's permitted tools. nil = no narrowing.
		PersonaName:   personaLabel(a.persona),
		PersonaPolicy: a.personaPolicy,
		LoaderTools:   loaderTools,
		NativeTools:   nativeTools,
		OutputSchema:  a.outputSchema,
		// Extended thinking (#220): the per-task override (a.thinkingBudget) wins
		// when set, else the GLOBAL default (FLEET_DEFAULT_THINKING_BUDGET_TOKENS).
		// nil config (some test setups) with no override → thinking off.
		ThinkingConfig: scheduledThinkingConfig(a.config, a.thinkingBudget),
	}

	res, err := agentcore.Run(ctx, agentcore.ModeScheduled, cfg, deps)
	// Before any outcome check: a run that fails or is cut short after the
	// fallback served it was still billed by the fallback.
	a.fellBackTo = ""
	if served := strings.TrimSpace(res.ModelSlug); served != "" && served != a.model.Model() {
		a.fellBackTo = served
	}
	if err != nil {
		// Completion/round-cap failures carry accumulated partial work. Tool
		// results and usage are already logged live; preserve the assistant
		// text too, explicitly marked unverified, without changing the error.
		if errors.Is(err, agentcore.ErrMaxEnforcementRounds) {
			persistRoundCapPartial(a.logSession, res)
		} else if errors.Is(err, agentcore.ErrCompletionUnverified) {
			persistUnverifiedPartial(a.logSession, res)
		}
		return err
	}
	// Persist the partial-or-final text BEFORE classifying the outcome below,
	// so a budget-stopped or cancelled run keeps its transcript exactly as it
	// always has.
	if res.FinalText != "" {
		a.logSession.AddMessage(roleAssistant, res.FinalText, nil, nil)
	}
	// Hand the runner the exact validated terminal bytes (#797). The final
	// message text above is redacted for display; re-parsing it would let
	// redaction corrupt or fail an already-validated contract.
	if len(res.OutputJSON) > 0 {
		a.logSession.SetOutputJSON(string(res.OutputJSON))
	}
	if err := scheduledTerminalError(ctx, res); err != nil {
		return err
	}
	policy.persistVerifierWarning()
	policy.persistBlockedOutcome()
	return nil
}

// messageTypeRoundCapTruncated marks the session-log records a round-cap
// exhausted run leaves behind: the notice line and the partial assistant text
// agentcore carried back with the error. It is a session-log message_type like
// "system_enforcement" / "error" — descriptive metadata for log readers and
// replay, not an authorization or classification signal.
const messageTypeRoundCapTruncated = "round_cap_truncated"

// messageTypeCompletionPredicate marks the [completion_predicate] breadcrumb a
// run leaves when its declared completion predicate replaced the model finish
// gates (#1602); evtCompletionPredicate is the matching observer event, which
// the scheduler SSE forwards as a completion_predicate frame.
const (
	messageTypeCompletionPredicate = "completion_predicate"
	evtCompletionPredicate         = "fleet.completion_predicate"
)

func persistUnverifiedPartial(session *LogSession, res agentcore.Result) {
	if session == nil {
		return
	}
	t := "completion_unverified"
	session.AddMessageWithMetadata(roleUser, fmt.Sprintf(
		"[unverified] Completion checks exhausted after %d rounds; the run failed verification. %s completed. External effects have not been rolled back. Any assistant text below is partial work, not a verified completion.",
		res.Rounds, plural.Count(res.CriticalActionsExecuted, "critical action", "critical actions")), nil, nil, &t, nil, nil, "")
	if text := strings.TrimSpace(res.FinalText); text != "" {
		session.AddMessageWithMetadata(roleAssistant, text, nil, nil, &t, nil, nil, "")
	}
}

// persistRoundCapPartial writes a round-cap-exhausted run's carried partial
// work into the session log. Two records, in reading order:
//
//   - a notice naming the cap, the rounds burned and the spend, so the log says
//     plainly that what follows is truncated work and not a finished answer
//     (the deferred "[fatal]" line lands after both and names the error);
//   - the partial assistant text itself, stamped with the same message_type so
//     a log reader / replay can tell it from a completed run's final answer.
//     Absent when the capped rounds produced only tool work and no prose — the
//     notice then says so rather than pointing at text that is not there.
//
// Both carry messageTypeRoundCapTruncated. The token/cost counters need no
// write here: agentcore's orchestration accounting already accumulates them
// into this same LogSession as each round streams, so the run's spend is in the
// persisted log whether or not it finished.
func persistRoundCapPartial(session *LogSession, res agentcore.Result) {
	if session == nil {
		return
	}
	text := strings.TrimSpace(res.FinalText)
	tail := "The partial work below is what those rounds produced; the run FAILED. Completed external actions have not been rolled back."
	if text == "" {
		tail = "Those rounds produced no assistant text (tool work only); the run FAILED. Completed external actions have not been rolled back."
	}
	t := messageTypeRoundCapTruncated
	session.AddMessageWithMetadata(roleUser, fmt.Sprintf(
		"[truncated] Run stopped at the enforcement round cap after %d rounds without the agent "+
			"finishing the task (%d prompt / %d completion tokens, %.4f credits spent). %s",
		res.Rounds, res.Usage.PromptTokens, res.Usage.CompletionTokens, res.Usage.CostUSD, tail,
	), nil, nil, &t, nil, nil, "")
	if text != "" {
		session.AddMessageWithMetadata(roleAssistant, text, nil, nil, &t, nil, nil, "")
	}
}

// scheduledTerminalError converts a nil-error agentcore Result that did NOT
// actually finish into the run error a headless driver must report (#1105).
// agentcore deliberately returns nil for a budget stop / caller cancel so the
// INTERACTIVE driver can persist the partial turn and tell the user "budget
// reached" / "stopped" (manager.go cancelledTurnResult). A scheduled run has no
// user on the loop: a nil error here was recorded as task SUCCESS — success
// notification, email reply-back — and none of the finish gates (CanFinish,
// verifier) ever ran on the budget path. So, after the partial
// transcript is persisted above, the driver re-surfaces the stop:
//
//   - StoppedByBudget wraps ErrCostCeilingExceeded, so the runner's existing
//     cost_ceiling failure class fires for free-form tasks exactly as it
//     already does for structured-output ones. (With a declared OutputSchema
//     agentcore returns the sentinel itself and Execute errors before reaching
//     here — no double handling.) The message prefers the guard's own
//     sentence (BudgetStopReason — which ceiling fired, the count, the limit)
//     over a cost-only reconstruction, and carries the audit facts
//     (budgetStopFacts, #1532): a ceiling that fired after every declared
//     critical action executed is a deliverable that most likely landed with
//     its finish checks skipped, and the DLQ must not describe it as a run
//     that never finished its work.
//   - A bare cancel wraps ErrRunCancelled plus the ctx cause when one exists;
//     the runner's stop/pause/wake/interrupt attribution still takes
//     precedence over the error — this only closes the no-marker path that
//     previously fell through to success.
//   - An agent that ended its own run with confirm_audit(success=false) wraps
//     ErrAuditAborted and carries the agent's summary as the message (#1151).
//     The same shape and the same reason: the enforcement gate deliberately
//     LETS an aborting agent finish, so agentcore returns nil, and a nil here
//     was recorded as success. A production run printed ABORTED_WITH_FLAGS,
//     named four quality flags, published nothing, and landed as
//     "Task completed successfully".
//
// Checked in this order because the budget path sets Cancelled too, and because
// a run that was cancelled mid-flight never reached its own audit — attributing
// the interruption is more truthful than attributing an abort it never made.
func scheduledTerminalError(ctx context.Context, res agentcore.Result) error {
	switch {
	case res.StoppedByBudget:
		// Prefer the guard's own sentence — it names WHICH ceiling fired and
		// the numbers — over a cost-only reconstruction, which made a
		// token-ceiling stop read as a cost message against the deployment
		// ceiling. Results from before the field existed (and any path that
		// left it empty) keep the historic wording.
		reason := strings.TrimSpace(res.BudgetStopReason)
		if reason == "" {
			reason = fmt.Sprintf("run stopped after %.4f credits spent, before it finished.", res.Usage.CostUSD)
		}
		return fmt.Errorf("%w: %s %s", agentcore.ErrCostCeilingExceeded, reason, budgetStopFacts(res))
	case res.Cancelled:
		if cause := context.Cause(ctx); cause != nil {
			return fmt.Errorf("%w: %w", agentcore.ErrRunCancelled, cause)
		}
		return agentcore.ErrRunCancelled
	case res.AuditAborted:
		if summary := strings.TrimSpace(res.AuditSummary); summary != "" {
			return fmt.Errorf("%w: %s", agentcore.ErrAuditAborted, summary)
		}
		return agentcore.ErrAuditAborted
	default:
		return nil
	}
}

// budgetStopFacts tells an operator reading the dead-letter queue what a
// cost/token-ceiling stop actually left behind (#1532): how many declared
// critical actions ran, which are still owed, and whether the agent had already
// written its summary. "Every declared action completed" is a run whose
// deliverable most likely landed — the ceiling only pre-empted the finish
// checks — and must read differently from one that spent the money and
// produced nothing. It never claims verification: those checks did not run.
func budgetStopFacts(res agentcore.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s completed", plural.Count(res.CriticalActionsExecuted, "critical action", "critical actions"))
	switch {
	case len(res.CriticalActionsOutstanding) > 0:
		fmt.Fprintf(&b, "; still outstanding: %s", strings.Join(res.CriticalActionsOutstanding, ", "))
	case res.CriticalActionsExecuted > 0:
		b.WriteString("; no declared critical action is outstanding, so the deliverable most likely landed")
	}
	if strings.TrimSpace(res.FinalText) != "" {
		b.WriteString("; the agent had written its final summary")
	}
	b.WriteString(". The end-of-run checks did not run and external effects have not been rolled back.")
	return b.String()
}

// scheduledThinkingConfig resolves the extended-thinking config for a scheduled
// run (#220): the per-task override wins when set (nil = inherit), else the
// global default. A resolved budget <=0 means thinking off; a positive budget
// is clamped to the provider bounds by ThinkingConfigForBudget. The
// override>global precedence mirrors the interactive path's resolveThinkingConfig.
func scheduledThinkingConfig(cfg *config.Config, override *int) *agentcore.ThinkingConfig {
	if override != nil {
		return agentcore.ThinkingConfigForBudget(*override)
	}
	if cfg == nil {
		return nil
	}
	return agentcore.ThinkingConfigForBudget(cfg.DefaultThinkingBudgetTokens)
}

func (a *Agent) mcpDirty() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mcpServersDirty
}

func (a *Agent) clearMCPDirty() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mcpServersDirty = false
}

// mcpAllowlist derives the per-server tool allowlist (Gate-2) for the run. A
// driver-injected allowlist (Options.MCPToolAllowlist) wins when set:
// production broker mode scrubs the parent's config.MCPServers after broker
// boot, so only the injected public specs still carry ToolAllowlist. With no
// injected allowlist the gate falls back to the scheduled config's MCPServers
// catalog. Servers with a non-empty ToolAllowlist constrain which tools
// register.
func (a *Agent) mcpAllowlist() agentcore.MCPAllowlist {
	allow := agentcore.MCPAllowlist{}
	if a.mcpToolAllowlist != nil {
		for name, list := range a.mcpToolAllowlist {
			if len(list) > 0 {
				allow[name] = list
			}
		}
		return allow
	}
	if a.config == nil {
		return allow
	}
	for name, sc := range a.config.MCPServers {
		if len(sc.ToolAllowlist) > 0 {
			allow[name] = sc.ToolAllowlist
		}
	}
	return allow
}

// selection returns the per-run MCP selection. For the scheduled driver this is
// derived from the loaded-server set; the caller binds the actual subprocesses
// via agentcore.BindMCPSelection before Execute.
func (a *Agent) selection() agentcore.MCPSelection {
	a.mu.Lock()
	defer a.mu.Unlock()
	sel := make(agentcore.MCPSelection, 0, len(a.loadedServers))
	for name := range a.loadedServers {
		sel = append(sel, agentcore.MCPChoice{Server: name})
	}
	return sel
}

// scheduledSystemPrompt joins a scheduled run's prompt, most static part first:
// the base prompt, the admin notes, then the run's own sections
// (Options.RunPromptSections).
func scheduledSystemPrompt(base string, notes []agentcore.Note, runSections string) string {
	if len(notes) == 0 {
		return base + runSections
	}
	return strings.TrimRight(appendScheduledAgentNotes(base, notes), "\n") + "\n" + runSections
}

// appendScheduledAgentNotes appends the admin-notes section to the scheduled
// base prompt, reusing the SAME helper the interactive prompt uses (so both
// modes inject identical text). Scheduled runs have no user-memories block.
func appendScheduledAgentNotes(base string, notes []agentcore.Note) string {
	var sb strings.Builder
	sb.WriteString(base)
	if !strings.HasSuffix(base, "\n\n") {
		sb.WriteString("\n\n")
	}
	appendAgentNotes(&sb, notes)
	return sb.String()
}

// markServerLoaded records a server as loaded and flags a rebuild.
func (a *Agent) markServerLoaded(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.loadedServers[name] {
		a.loadedServers[name] = true
		a.mcpServersDirty = true
	}
}
