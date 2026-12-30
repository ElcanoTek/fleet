package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"charm.land/fantasy"
)

// orchestrationState holds the mutable per-run enforcement + usage state that
// tool handlers and stream callbacks close over during a single Run.
//
// This is the UNION of the two front-ends' enforcement state, parameterized so
// one struct serves both modes:
//
//   - Interactive (chat): per-turn email rate-limit/dedup, repeat-call loop
//     guard, human-approval staging (send_email / risky bash / preview_email /
//     suggest_advanced_model), memory-proposal staging, cost/token ceilings.
//   - Scheduled (cutlass): audit gating (critical tools blocked until a
//     confirm_audit passes), batch critical-action commitments + retry budgets,
//     task-tracker finish enforcement.
//
// Fields used by only one mode are inert in the other (nil hooks, zero
// ceilings, empty commitment maps), so the same checkRepeatedCall /
// recordToolResult / updateUsage paths run for both. The genuine divergence —
// the wording of the loop-guard noun and which checks gate finishing — is
// expressed via config fields and the Policy seam (see policy.go), not a fork.
type orchestrationState struct {
	failures            map[string]failureStreak
	calls, wrapperCalls callWindow
	// logger is the run's context logger (its correlation ids: conv, turn,
	// task, run, trace), set by Run; nil logs through the default (#2052).
	logger atomic.Pointer[slog.Logger]
	// runDone is the run's context's Done channel, set by Run
	// (setRunContext); nil outside a run, which then never ends. The gates
	// read it to tell a stage the run's end cut short from a stage that
	// failed (noteStageFailure).
	runDone atomic.Pointer[<-chan struct{}]
	// auditProtocolRef is the workspace-relative path of the bundle's self-audit
	// protocol, named in the finish nudge and the BLOCKED / rejection texts so
	// the model reads it before confirm_audit. "" means the bundle ships no such
	// file (drivers set it from the real filesystem); the texts then ask for
	// the audit without pointing at a file that does not exist — a fallback
	// model that took "read protocols/self-audit.md" literally, found nothing,
	// and aborted a finished report is the case this closes.
	auditProtocolRef string

	mu sync.Mutex

	// ── audit gating (scheduled) ──
	selfAuditRequested     bool
	auditConfirmed         bool
	selfAuditConfirmedOnce bool
	lastSuccessfulAuditFP  string
	auditTerminalFailure   bool
	// auditSummary is the user_visible_summary from the confirm_audit that set
	// auditTerminalFailure. It is the agent's own account of why it aborted —
	// the single most useful sentence about the run — and before #1151 nothing
	// downstream read it, so the task row said "Task completed successfully".
	auditSummary string
	// finishRefusedForAudit records whether the last checkFinishEnforcement
	// refused the round for want of a passed self-audit: the "Before
	// finishing: audit …" request, or "Audit not confirmed". Read through
	// ScheduledPolicy.FinishRefusedForAudit (#1826).
	finishRefusedForAudit    bool
	pendingCriticalActions   []pendingCriticalAction
	completedCriticalActions []string
	// criticalExecutedCount counts every critical call that ran and reported
	// success in this run, whether or not it was first blocked (pending) —
	// completedCriticalActions only ever sees the blocked-then-retried shape,
	// so a run that audited first and executed cleanly leaves it empty.
	criticalExecutedCount int

	// committedCriticalActions counts outstanding critical-tool commitments per
	// tool suffix declared in the most recent successful confirm_audit. Finish
	// is refused while any count is > 0. Counting (not a bool) enables batch
	// flows like multi-record creation.
	committedCriticalActions map[string]int

	// typedCommitments is the full-fidelity ledger of commitments registered
	// from the TYPED critical_actions field, in declaration order (#715).
	// Unlike the suffix-count map above (which several MCP servers can share
	// when their tool names end in the same critical suffix), each entry is
	// keyed by the FULL tool name the audit declared (server + client-variant
	// prefix included) plus its optional record-id binding. While any
	// commitment is outstanding, checkCriticalTool refuses critical calls that
	// match no outstanding commitment, and markCommittedExecuted refuses to
	// discharge across servers/variants/records. Empty when the audit used
	// only the legacy free-text path — those commitments stay suffix-scoped.
	typedCommitments []*typedCommitment

	// typedAuditActive records that the most recent successful confirm_audit
	// supplied the TYPED critical_actions field (as opposed to the legacy
	// free-text path). When set, the commitment-binding gate engages for EVERY
	// critical call regardless of whether the ledger currently holds
	// outstanding commitments — so a typed audit that resolved to zero
	// commitments authorizes NOTHING (fail closed) rather than leaking the
	// legacy one-shot token (#715). A legacy (untyped) audit clears this and
	// keeps the one-shot semantics.
	typedAuditActive bool

	// runCriticalTools maps a server-qualified MCP tool name
	// ("mcp_<server>_<tool>") mounted in THIS run with Tool.Critical=true to its
	// bare tool name ("<tool>"). Scoped per-run so two users with same-named
	// custom connectors cannot overwrite each other's criticality classification.
	runCriticalTools map[string]string

	// ── email-last batch rules (audit_email_last.go) ──

	// emailLastAttempted records that the run declared or attempted a tool in
	// the bundle's email_last_tools / settleable_create_tools. It obligates
	// the batch's summary email on a later abort (abortEmailAllowed,
	// abortNotifyFinishNudge).
	emailLastAttempted bool
	// summaryEmailSent records that a send_email succeeded AFTER email-last
	// work began — the batch's summary email. From then on every email-last
	// call is refused (checkEmailLastOrder), and settled-failed creates no
	// longer block finish (finishOwed).
	summaryEmailSent bool
	// summaryEmailMaybeSent records that a send_email AFTER email-last work
	// began ended with an unknown outcome (callOutcomeUnknown): the batch's
	// summary email may have reached its reader. An aborted run then stops
	// demanding one (abortNotifyFinishNudge), which would push the model
	// towards a second copy.
	summaryEmailMaybeSent bool
	// abortNotifyNudges counts finish refusals issued after an abort to demand
	// the failure-summary email; bounded by maxAbortNotifyNudges.
	abortNotifyNudges int
	// unboundBatchUnits counts, per FULL tool name, the unbound create units
	// the CURRENT batch declared (open, failed or done) — the batch being the
	// span since the commitment ledger was last empty. A re-audit restates
	// against it instead of stacking or replacing (restateUnboundEntry).
	unboundBatchUnits map[string]int
	// namedBatchUnits records, per FULL tool name, the record names the
	// current batch's NAMED create units were declared with (deal_name).
	namedBatchUnits map[string]map[string]bool
	// preparedDealNames maps a prepared_deal_id handle to the record name its
	// prepare step carried, so a create from the handle ties to its record.
	preparedDealNames map[string]string

	// narrowedMCPRoster is the set of MCP tool names a NARROWED run registered
	// (RunConfig.MCPRosterNarrowing, #1603), refreshed on every tool rebuild;
	// nil when the run's roster is not narrowed. While set, confirm_audit
	// refuses a typed critical action outside it: the tool is not callable, so
	// the commitment could never be discharged and would block finish until
	// the run failed.
	narrowedMCPRoster map[string]bool

	// approvedDealIDs / approvedDigest bind a BATCH confirm_audit to the exact
	// record ids (and value-set digest) the audit approved, keyed by
	// critical-tool suffix. When a tool call carries deal_ids (a server-side
	// batch), every id MUST be in approvedDealIDs[suffix]; and when the audit
	// declared a digest, the call's values_sha256 MUST match it. The digest
	// requirement is kept PER RECORD — approvedDigest[suffix][id] is the set
	// of digests the declarations naming that record required ("" = one
	// declared it with no values_digest). One envelope may approve two
	// batches under one key (two batches of the same tool, or one per alias
	// twin, #1604) with different value lists or with a digest on only one of
	// them: a single class-wide slot kept only the last digest and falsely
	// blocked the first batch, and a class-wide set still refused an
	// undigested batch against its twin's digest. The per-commitment digest
	// check in commitmentAuthorizes binds each batch call to ONE declaration's
	// records and digest. Empty/absent => no batch binding, i.e.
	// single-record flows behave exactly as before.
	// This is what stops one audit approval from silently authorizing a batch
	// over records the approver never saw.
	approvedDealIDs map[string]map[string]bool
	approvedDigest  map[string]map[string]map[string]bool

	// dischargedDeals tracks, per critical-tool suffix, the record ids whose
	// commitment has ALREADY been discharged by a successful per-record batch
	// result. Discharge is therefore idempotent across resumes: a re-run where
	// already-done records report success again (idempotent skip) does NOT
	// double-discharge them, so the outstanding count reflects only the
	// records that still genuinely need work. Reset per audit envelope
	// (registerCommitted*). Keyed by alias class (criticalAliasClassOf), then
	// by server/variant prefix + record id (dischargedDealKey): the class key
	// lets one record reported by either twin discharge once, and the server
	// in the inner key keeps two servers' writes of the same record id two
	// actions — without it the second server's success was skipped as an echo
	// and its own commitment stayed owed (#1604).
	dischargedDeals map[string]map[string]bool

	// canarySucceeded records the critical actions (canaryKey: server/variant
	// prefix + alias class + value set and operation shape) proven on ONE
	// record this run; checkBatchCanary refuses a multi-record deal_ids batch
	// until its key is here (batch_canary.go). Lazily allocated.
	canarySucceeded map[string]bool

	// criticalToolFailureAttempts counts unsuccessful executions per
	// (toolName + argsHash) so a deterministically-broken critical call can't
	// loop endlessly under one audit envelope.
	criticalToolFailureAttempts map[string]int

	// ── repeat-call loop guard (both modes) ──
	lastCallKey     string
	lastCallRepeats int
	loopGuardTrips  int
	// The tool_call dispatcher gets its own slot: a successful dispatch
	// re-enters the guard as the real tool, so tracking the wrapper in the
	// SAME slot made the keys alternate and reset the counter every hop. But
	// a tool_call that fails BEFORE dispatch (bad JSON, unknown tool) never
	// reaches the real-tool slot, so the wrapper must still count its own
	// identical repeats or that failure loops until the run's timeout.
	lastWrapperKey     string
	lastWrapperRepeats int
	// Each active job retains its own allowance across interleaved calls.
	asyncPolls map[string]asyncPollState
	// repeatGuardNoun parameterizes the single word that differs between the
	// two front-ends' loop-guard message: chat says "reply to the user", cutlass
	// says "finish the task". See checkRepeatedCall.
	repeatGuardNoun string

	// ── email safety (both modes) ──
	sendEmailSuccessCount int
	// sentEmailFingerprints holds the dedup key (emailDedupKey) of every
	// send_email that SUCCEEDED in this turn or run, and nothing else: it is
	// written only by recordToolResult, for a call that returned cleanly and
	// reported no failure (the same success the critical-action accounting
	// uses, so a server that answers without a status_code counts). An
	// identical payload is refused as "already sent", which the model reads
	// (and repeats to the user) as a fact, and the scheduled guard
	// discharges the send's commitment on it, so it must never hold a send
	// that failed or has not returned yet.
	sentEmailFingerprints map[string]struct{}
	// maybeSentEmailFingerprints holds the dedup key of every send_email
	// whose outcome is unknown: the call failed in a way that leaves open
	// whether the provider took the message (a timeout or transport death
	// after the request went out, a server reporting an unknown outcome, a
	// contained panic). Retrying such a send could deliver the email twice,
	// and "already sent" could be false, so an identical call is refused
	// with its own text (maybeSentEmailRefusal) that says the email may have
	// gone out and how to proceed. Like the other two records it lasts one
	// turn or run.
	maybeSentEmailFingerprints map[string]struct{}
	// inFlightEmailFingerprints holds the dedup key of every send_email the
	// gates have let through whose result has not come back. A second,
	// identical call while the first is out is refused, which is what stops
	// two parallel identical calls (a bundle may list send_email in
	// parallel_safe_tools) from both sending. The key leaves the set when the
	// call's result is recorded, success or failure, or when the call is
	// refused after the gates and never runs (releaseAdmittedToolCall), so a
	// failed send can be retried with the same payload in the same turn.
	inFlightEmailFingerprints map[string]struct{}

	// ── approval / memory staging (interactive) ──
	approvalSink   ApprovalStager
	memoryProposer MemoryProposer

	// stagedCriticalApprovals is every critical tool this turn staged for
	// approval that has not executed yet. A staged card freezes its arguments:
	// the human clicks Approve minutes later and the tool runs with whatever the
	// model wrote at stage time. That makes two staged writes to the same MCP
	// server actively unsafe when the second one's arguments depend on the
	// first's outcome — an optimistic-concurrency token, a record id, a version
	// pointer. A real session lost a Pages deploy exactly this way: patch_page
	// was staged, the model read "Do NOT retry" as "use a different tool",
	// staged deploy_page_upload for the same page with expected_version frozen
	// at the pre-patch version, the human approved both, and the second write
	// died on stale_version after all the work was done. checkCriticalToolApproval
	// refuses the second stage instead. Same tool name is allowed through: that
	// is the batch case (N independent records), which has no such coupling.
	stagedCriticalApprovals []stagedCriticalApproval

	// notifyRecordedCalls are this turn's recorded calls (a notify-mode record,
	// an Autonomous receipt) whose record waits for the call's result: a
	// failure settles it as failed, an outcome the result leaves open as
	// unknown, and a tool in critical_tool_result_cards shows the outcome card
	// its result carries. The framing hands each its result once, by its call
	// id, tool and input, then forgets it (noteAdmissionRecord,
	// handOverRecordResult). A recorded call refused before it runs is
	// forgotten there instead (releaseAdmittedToolCall).
	notifyRecordedCalls []notifyRecordedCall

	// admissionRecords counts, per call (its id, tool and input), the admitted
	// calls whose admission wrote a record saying the action ran without
	// asking (a notify-mode record, an Autonomous receipt: noteAdmissionRecord)
	// and that have neither started nor been refused yet. A refusal after
	// admission tells the record only when its admission wrote one
	// (releaseAdmittedToolCall), and a call that starts takes its count
	// (takeAdmissionRecord). Keyed by the whole call, not its id alone, so a
	// provider that reuses a call id cannot have a later call's refusal
	// rewrite the record of an earlier call that ran, and a parallel call
	// under the same id cannot take another's count.
	admissionRecords map[notifyRecordedCall]int

	// stagesEndedWithRun counts, per tool call id, the calls whose gate could
	// not stage an approval card (or write a notify-mode record) because the
	// run ended while it staged (noteStageFailure). The framing answers such a
	// call with the not-run refusal rather than the gate's stage-failure text
	// (takeStageEndedWithRun).
	stagesEndedWithRun map[string]int

	// noteProposer stages agent-proposed admin-notes edits (BOTH modes), unlike
	// memoryProposer which is interactive-only. Set by the drivers via
	// setNoteProposer. Inert since ADR-0111: nothing wires it (so it is always
	// nil) and no propose_note tool is registered (follow-up FU-42 of #2102).
	noteProposer  NoteProposer
	skillProposer SkillProposer

	// ── task tracker (scheduled finish enforcement) ──
	taskTrackerUsed   bool
	latestTaskTracker taskTrackerSnapshot
	// latestTaskTrackerRendered is the tracker's most recent human-readable
	// plan rendering (the tool's `output` field), bounded to
	// maxTaskTrackerRenderedBytes. It is host-side state that SURVIVES a
	// context compaction, so the engine's compaction paths re-announce it to
	// the model when open items remain — otherwise the plan the finish gate
	// enforces can vanish from the compacted history and the model has to
	// remember to call task_tracker view to rediscover its own plan (#990,
	// borrowed from Prime Agent's post-compaction kernel-state announcement).
	latestTaskTrackerRendered string

	// lastRoundFinishReason is the FinishReason of the round's final step, set
	// by Run immediately before consulting Policy.CanFinish and consumed by
	// checkFinishEnforcement. When a round ended on FinishReasonLength
	// (max_output_tokens), any tool call in that step was truncated and never
	// executed — the model did not choose to finish, so checkFinishEnforcement
	// rejects the finish with a truncation nudge instead of flipping
	// selfAuditRequested and demanding confirm_audit over incomplete work.
	lastRoundFinishReason fantasy.FinishReason

	// ── ceilings (interactive); zero means unlimited ──
	maxCostUSD     float64
	maxTotalTokens int
	// windDownAnnounced dedupes the one-shot fleet.budget_winddown event: the
	// wrap-up notice itself repeats on every provider call past the threshold
	// (spend only grows), but operators get exactly one event.
	windDownAnnounced bool
	// spendCheckpointFired and spendCheckpointPromptTokens latch the one-time
	// chat spend checkpoint (checkSpendCheckpoint): the prompt tokens metered
	// when a call last carried the notice.
	spendCheckpointFired        bool
	spendCheckpointPromptTokens int

	// ── step / usage tracking ──
	logSession *LogSession

	// usage counters (chat surfaced these on orch; scheduled mirrors into
	// logSession). Both are maintained so either Observer can read them.
	PromptTokens        int
	LastStepInputTokens int
	CompletionTokens    int
	CachedTokens        int
	CacheCreationTokens int
	// ReasoningTokens is the hidden-thinking subset of CompletionTokens, never
	// an addition to it; 0 when the provider does not report one.
	ReasoningTokens int
	CostUSD         float64

	// LastServedUpstream is the OpenRouter upstream that served the most recent
	// step ("" when the provider reported none). ServedFallback records that at
	// least one step in the run was served by an upstream OTHER than the one the
	// slug is pinned to — a soft pin is a preference, so this is the only signal
	// that a run silently left its canonical (cache-warm, precision-floored)
	// route. Kept on the run state so an Observer can surface it next to cost.
	LastServedUpstream string
	ServedFallback     bool

	// servedModel is the model route (provider and model) that produced the
	// run's last main-loop step with any usage reported (meterStep). Unlike
	// the engine's active model, which moves to a fallback the moment it is
	// promoted, it moves only once that model has answered, so a fallback
	// that is promoted and then fails before reporting any usage never
	// becomes the model the run's spend is filed under (F-209).
	servedModel fantasy.LanguageModel
}

// pendingCriticalAction tracks a critical tool call blocked by audit gating.
type pendingCriticalAction struct {
	toolName string
	argsHash string
	// record is the blocked call's record binding (pendingRecordKey): its
	// deal_id, or its deal_ids set, "" when it names no record. An aliased
	// success clears the entry only when it wrote the same record (#1604).
	record string
}

// ApprovalStager is the narrow interface the orchestration layer uses to stage
// a critical tool call for user approval (interactive only). The interactive
// driver (P3) wires an implementation that persists to the approvals table and
// emits an SSE event; in scheduled mode the sink is nil and these gates are
// inert.
// SupersedeReporter is implemented by a stager that can say how many older
// pending cards for the same tool a freshly staged card replaced (rejected as
// superseded). The critical gate tells the model, so it never reports a card
// as waiting for the user when it was replaced and will not run.
type SupersedeReporter interface {
	SupersededCount(toolCallID string) int64
}

// TaskZoneReporter is implemented by a stager that knows the time zone a task
// staged by schedule_task will be saved with (the scheduler's default for a
// task created without one, which the card names). The gate tells the model,
// so the "when it runs" it tells the user names the zone the cron is really
// read in instead of leaving it to be read as the user's own.
type TaskZoneReporter interface {
	StagedTaskTimezone() string
}

// TurnCardReplacer is implemented by a stager that can say which cards this
// turn staged a call's card replaced: the same call made again in one turn
// supersedes its earlier card. The critical gate drops those from
// stagedCriticalApprovals, so it never blocks or names a card that was
// rejected. Known as soon as the stager has superseded them, even when it then
// failed to create the new card.
type TurnCardReplacer interface {
	ReplacedTurnCards(toolCallID string) []string
}

// CriticalStager is implemented by a stager that treats the cards the
// critical-tool gate stages as a batch: a later call to the same tool in the
// same turn keeps them pending instead of superseding them. The gate uses it
// when available, so the stager inherits the gate's own classification
// (bundle suffixes, catalog-critical tools, autonomous blocks).
type CriticalStager interface {
	StageCritical(toolName, toolCallID, rawInput string) (approvalID string, err error)
}

type ApprovalStager interface {
	Stage(toolName, toolCallID, rawInput string) (approvalID string, err error)
	StageSuggestion(reason string) (approvalID, msg string, err error)
}

// StageRefusedError is a Stage error that refused the call's INPUT before any
// approval card existed (#1601: a schedule_task/manage_tasks prompt whose
// EXECUTION REQUIREMENTS line is malformed). It is not a staging failure: there
// is nothing for the user to approve, and the model can fix the arguments and
// call again, so the gates report it as a refusal rather than APPROVAL_REQUIRED.
//
// Label, when set, is the word the model's tool result starts with in place of
// the gate's own (connectorStudioStageRefusal): a connector save whose
// test_call was refused reads ARGUMENTS_REFUSED, as any refused argument
// does, not the gate's CONNECTOR_STUDIO_REFUSED.
type StageRefusedError struct {
	Reason string
	Label  string
}

func (e *StageRefusedError) Error() string { return e.Reason }

// label is e.Label, or def when it names none.
func (e *StageRefusedError) label(def string) string {
	if e.Label != "" {
		return e.Label
	}
	return def
}

// ActionRecorder is the OPTIONAL half of ApprovalStager that a `notify`-mode
// critical tool needs (#1153): post a card recording that an action ran, rather
// than one asking whether it may. Kept as a separate, type-asserted interface so
// every existing ApprovalStager implementation compiles unchanged.
//
// A sink that does not implement it makes `notify` unavailable, and the gate
// falls back to blocking on a card. That direction is deliberate: the argument
// for executing without asking is that the user still finds out and can undo it,
// so a deployment that cannot tell them must not skip the question.
type ActionRecorder interface {
	// RecordAction posts the record card. undoHint is the bundle-authored line
	// describing how to reverse this action; it may be empty. It returns
	// ErrRecordDeclined (errors.Is), and records nothing, when this call must
	// be asked even though its tool is notify-mode.
	//
	// The gate calls it, as it calls Stage, holding the orchestration lock,
	// so the turn's other gates and results wait on its writes. Those run on
	// the turn's context and stop at its end; a write that must outlive the
	// turn (the chat stager declining a record row it could not resolve,
	// httpapi's abandonRecord) is bounded instead.
	RecordAction(toolName, toolCallID, rawInput, undoHint string) error
}

// ErrRecordDeclined is the error an ActionRecorder returns when a notify-mode
// call must be asked rather than recorded. `notify` is the bundle's judgment
// about a TOOL; the conversation can still require a card for this CALL (an
// administrator's message, a tool on a server the user connected, the user's
// own session deny), and the stager is what knows those rules. The gate then
// stages the call like any other critical tool, so the rule is applied where
// it is applied for every other critical call. It is a decision, not a
// failure, so the gate does not log it as one.
var ErrRecordDeclined = errors.New("notify-mode record declined: this call must be staged")

// ActionOutcome is the policy's own reading of a call's result
// (classifyActionResult): what recordToolResult accounts the call as, and what
// the record of a recorded call is told (ActionResultRecorder).
type ActionOutcome int

const (
	// ActionSucceeded: the call returned and its result reports no failure.
	ActionSucceeded ActionOutcome = iota
	// ActionFailed: the call did not do its action. Its transport failed
	// before the request reached the server, or the server refused it, or
	// its result reports a failure in its payload ({"success": false} or a
	// top-level "error", #716; an email provider's non-2xx status_code,
	// #1714).
	ActionFailed
	// ActionOutcomeUnknown: the call failed in a way that leaves open whether
	// it took effect (callOutcomeUnknown): a transport failure after the
	// request may have gone out, a provider status of 500 or above, an
	// unknown-outcome marker, a contained panic. Running it again could do
	// it twice.
	ActionOutcomeUnknown
)

// classifyActionResult reads a call's result as the policy accounts it:
// succeeded is the transport's verdict (no Go error, no is-error response),
// and a clean transport can still carry a failure in its payload.
func classifyActionResult(toolName, resultText string, succeeded bool) ActionOutcome {
	if succeeded && !mcpReportedFailure(resultText) && !emailProviderRejected(toolName, resultText) {
		return ActionSucceeded
	}
	if callOutcomeUnknown(toolName, resultText) {
		return ActionOutcomeUnknown
	}
	return ActionFailed
}

// ApprovedMCPCallOutcome is the same reading for an MCP call a person
// approved, which runs outside the loop (httpapi's runStagedTool) and so has
// its broker's own answer rather than the loop's text: callErr is CallMCP's
// error, whose mark says whether the request was sent or refused
// (mcp.RequestNotSent, mcp.RequestRefused); without one, resultText and
// isError are the server's. The server's text is read only for what a server
// says of its own call. Fleet's prefixes ("(not sent)") mean nothing in it,
// so a server that writes one cannot pass for a call that was never sent.
func ApprovedMCPCallOutcome(toolName, resultText string, isError bool, callErr error) ActionOutcome {
	if callErr != nil {
		if mcpCallDeliveryOf(callErr) == mcpCallMaybeSent {
			return ActionOutcomeUnknown
		}
		return ActionFailed
	}
	if !isError && !mcpReportedFailure(resultText) && !emailProviderRejected(toolName, resultText) {
		return ActionSucceeded
	}
	if serverOutcomeUnknown(toolName, resultText) {
		return ActionOutcomeUnknown
	}
	return ActionFailed
}

// ActionResultRecorder is the OPTIONAL half of ActionRecorder: once a recorded
// call (a notify-mode record, an Autonomous receipt) has returned, the record
// is told its result, as the policy reads it (ActionOutcome). A call that
// failed then says it failed, and one whose outcome is unknown says so,
// rather than that it ran; for a tool the bundle lists in
// critical_tool_result_cards (docs/APPROVAL-RESULT-CARDS.md) the record card
// of a call that succeeded can show the outcome card the result carried
// ("Campaign ID ELC07375 allocated") instead of only its arguments. Display
// only: it cannot change the call, its result, or what the model sees, and a
// sink without it records exactly as before.
type ActionResultRecorder interface {
	// RecordActionResult hands over the governed, unbounded result text of
	// the call a record announced, named by its call id, tool and raw input,
	// and the policy's reading of it.
	RecordActionResult(toolName, toolCallID, rawInput, resultText string, outcome ActionOutcome)
}

// ActionRefusalRecorder is the OPTIONAL half of ActionRecorder for a call the
// gates recorded when they admitted it, that is then refused before it runs.
// Two admissions write a record before the call runs: a notify-mode tool's
// (RecordAction), and Stage's RecordedSentinel (Autonomous mode, which wrote a
// resolved approval row and a receipt card). Both say the action ran without
// asking. A call refused after admission never runs: its run ended first
// (runEnded, the result is NotRunRefusal), or the tool's own argument check
// refused it, or the turn journal could not record its intent, or a gate after
// the send gate refused it (runGateChain). The record is then told, with the
// refusal the model reads, so it no longer says the action ran: not run when
// its run ended, failed otherwise. runEnded is false for every refusal but the
// run's end.
//
// The gates count, per call, the admissions that wrote a record
// (noteAdmissionRecord), so the recorder is told only of a call whose own
// admission wrote one, named by its call id, tool and raw input, and a
// recorder changes only a record it wrote for that call. A sink without it
// keeps its record as written.
type ActionRefusalRecorder interface {
	RecordActionRefused(toolName, toolCallID, rawInput, refusal string, runEnded bool)
}

// notifyRecordedCall names a call whose admission wrote a record: its tool,
// raw input and call id. It is the key of the admission ledger
// (admissionRecords) and of the calls whose record waits for a result
// (notifyRecordedCalls). A provider may reuse a call id from one step to the
// next, so the id alone does not name a call; all three do, but for a call
// repeated whole, whose records say the same.
type notifyRecordedCall struct {
	tool, rawInput, toolCallID string
}

// ActionResultRecorder is an optional ApprovalStager extension that attaches a
// structured outcome card (result_card) to an already-recorded notify or
// Autonomous approval row once the tool call completes.
//
// LiveApprovalModeNotifier is an optional ApprovalStager extension that returns
// a concise request-local notice when a conversation's live approval posture is
// downgraded mid-turn (for example from autonomous to auto or manual), or ""
// when unchanged.
type LiveApprovalModeNotifier interface {
	LiveApprovalModeNotice(ctx context.Context) string
}

// Session pre-approval sentinels (#300): instead of a real approval ID, Stage
// may return one of these to signal a session-scoped pre-decision the user made
// earlier ("approve/deny all <tool> in this conversation"). They ride the normal
// (string, error) return so any stager can forward the returned string verbatim
// without a special case. The interactive gates
// interpret them: pre-approved → let the tool run normally (no approval card);
// pre-denied → block with a denial message (no card). An ApprovalStager that has
// no session registry simply never returns them, so the gates fall through to the
// normal stage-a-card path.
const (
	PreApprovedSentinel = "\x00fleet-session-preapproved\x00"
	PreDeniedSentinel   = "\x00fleet-session-predenied\x00"
	// RecordedSentinel signals that Stage authorized the call (e.g. per-chat
	// Autonomous mode on a critical_tool_autonomous tool) AND already wrote a
	// durable audit record + live receipt card, so the gate lets the tool run
	// and hooks ActionResultRecorder if the tool declares a result card.
	RecordedSentinel = "\x00fleet-action-recorded\x00"
)

// MemoryProposer stages a memory proposal for user confirmation (interactive).
// kind classifies the memory (#515: fact/preference/identity/constraint/
// context); implementations normalize unknown values to "fact".
type MemoryProposer interface {
	Propose(content, kind string) (proposalID string, err error)
}

// MemoryProposalSkippedError is what a MemoryProposer returns when it deliberately
// staged nothing: the memory is saved already, its card is already waiting, or
// the turn's proposals are used up. Its text says which. It travels as an error
// but is not one: the gate answers the model with MemoryNotNeededPrefix instead
// of MEMORY_PROPOSAL_FAILED, which would count as a failed call.
type MemoryProposalSkippedError string

func (s MemoryProposalSkippedError) Error() string { return string(s) }

// newOrchestrationState matches cutlass's constructor signature (the one the
// lifted parity tests call). The interactive driver layers on ceilings +
// approval hooks via the setters below. The trailing int param is retained for
// that signature parity only — the real iteration cap flows via the engine
// (RunConfig.MaxIterations), so the value passed here is ignored.
// defaultAuditProtocolRef is the conventional location of a bundle's self-audit
// protocol. Kept as the default so embedders and tests that never call
// setAuditProtocolRef keep today's wording; the drivers override it from the
// filesystem.
const defaultAuditProtocolRef = "protocols/self-audit.md"

// setAuditProtocolRef records the self-audit protocol path the audit texts
// should name; "" when the bundle ships none. Callers hold no lock: set once at
// construction, read under o.mu by the enforcement paths.
func (o *orchestrationState) setAuditProtocolRef(ref string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.auditProtocolRef = strings.TrimSpace(ref)
}

// auditProtocolClause is the " See <ref>." suffix for guidance texts, or ""
// when no protocol file exists. Callers must hold o.mu.
func (o *orchestrationState) auditProtocolClause() string {
	if o.auditProtocolRef == "" {
		return ""
	}
	return " See " + o.auditProtocolRef + "."
}

// auditInstruction is the "read the protocol and audit" imperative used by the
// finish nudge and the BLOCKED text, phrased without a file when none exists.
// Callers must hold o.mu.
func (o *orchestrationState) auditInstruction() string {
	if o.auditProtocolRef == "" {
		return "audit the current state against every requirement of the original task"
	}
	return "read " + o.auditProtocolRef + " and audit the current state against every requirement of the original task"
}

func newOrchestrationState(logSession *LogSession) *orchestrationState {
	return &orchestrationState{
		auditProtocolRef:            defaultAuditProtocolRef,
		sentEmailFingerprints:       make(map[string]struct{}),
		committedCriticalActions:    make(map[string]int),
		approvedDealIDs:             make(map[string]map[string]bool),
		approvedDigest:              make(map[string]map[string]map[string]bool),
		dischargedDeals:             make(map[string]map[string]bool),
		criticalToolFailureAttempts: make(map[string]int),
		logSession:                  logSession,
		repeatGuardNoun:             repeatGuardNounFinishTask,
	}
}

// Loop-guard nouns: the single phrase that differs between the front-ends.
const (
	repeatGuardNounFinishTask  = "finish the task"
	repeatGuardNounReplyToUser = "reply to the user"
)

// setRepeatGuardNoun overrides the loop-guard noun (interactive uses
// repeatGuardNounReplyToUser).
func (o *orchestrationState) setRepeatGuardNoun(noun string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if noun != "" {
		o.repeatGuardNoun = noun
	}
}

// noteRoundFinishReason records the FinishReason of a finished round's last
// step before Policy.CanFinish is consulted. Nil-safe.
func (o *orchestrationState) noteRoundFinishReason(reason fantasy.FinishReason) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lastRoundFinishReason = reason
}

// setNarrowedMCPRoster records a narrowed run's registered MCP tool names
// (recordNarrowedRoster). A narrowed run that registered no MCP tool still
// gets a non-nil, empty set: every typed MCP action is then refused.
func (o *orchestrationState) setNarrowedMCPRoster(names []string) {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.narrowedMCPRoster = set
}

// narrowedStandInFor is the registered tool a narrowed run offers in place of
// tool (narrowedStandIn), for the explanation an out-of-roster call to tool
// gets (#1744); "" when the run is not narrowed or nothing stands in. nil-safe.
func (o *orchestrationState) narrowedStandInFor(tool string) string {
	if o == nil {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.narrowedMCPRoster) == 0 {
		return ""
	}
	return o.narrowedStandIn(tool, criticalSuffixFor(tool), false)
}

// setCeilings configures the per-turn guardrails (interactive).
func (o *orchestrationState) setCeilings(maxCostUSD float64, maxTotalTokens int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.maxCostUSD = maxCostUSD
	o.maxTotalTokens = maxTotalTokens
}

// setApprovalSink wires up the stager for this run (interactive).
func (o *orchestrationState) setApprovalSink(s ApprovalStager) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.approvalSink = s
}

// setMemoryProposer wires up the proposer for this run (interactive).
func (o *orchestrationState) setMemoryProposer(p MemoryProposer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.memoryProposer = p
}

// setNoteProposer wires up the admin-notes proposer for this run (both modes).
func (o *orchestrationState) setNoteProposer(p NoteProposer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.noteProposer = p
}

// setSkillProposer wires up the personal-skill proposer for this run (both
// modes; docs/SKILLS.md phase 3).
func (o *orchestrationState) setSkillProposer(p SkillProposer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.skillProposer = p
}

// checkCeilings returns (blocked, reason). Called at every tool-call boundary so
// runaway turns stop before the next paid step (interactive guardrail; a no-op
// when both ceilings are zero, i.e. scheduled mode).
func (o *orchestrationState) checkCeilings() (bool, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.maxCostUSD > 0 && o.CostUSD >= o.maxCostUSD {
		return true, fmt.Sprintf("COST_CEILING_REACHED: this turn has accumulated %.4f credits which meets or exceeds the configured ceiling of %.2f credits. Stop calling tools and end the turn with what you have.",
			o.CostUSD, o.maxCostUSD)
	}
	if o.maxTotalTokens > 0 {
		total := o.PromptTokens - o.CachedTokens + o.CompletionTokens
		if total >= o.maxTotalTokens {
			return true, fmt.Sprintf("TOKEN_CEILING_REACHED: this turn has processed %d uncached tokens which meets or exceeds the configured ceiling of %d. Stop calling tools and end the turn with what you have.",
				total, o.maxTotalTokens)
		}
	}
	return false, ""
}

// budgetWindDownState reports whether the run's spend has crossed the
// wind-down fraction of either ceiling, with the numbers the notice and the
// one-shot event need. Zero ceilings (unlimited) never wind down.
type budgetWindDownState struct {
	active       bool
	first        bool // true exactly once, on the crossing call
	spentCostUSD float64
	maxCostUSD   float64
	spentTokens  int
	maxTokens    int
}

// lastStepInputTokens reports the prompt size of the most recent provider
// call (0 before the first), the estimate the first-chunk watchdog scales
// its deadline by (#1537). Nil-safe for the interactive path.
func (o *orchestrationState) lastStepInputTokens() int {
	if o == nil {
		return 0
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.LastStepInputTokens
}

// checkBudgetWindDown evaluates the soft budget threshold (#990): once spend
// reaches fraction × ceiling (cost or uncached tokens, the same math as
// checkCeilings), every subsequent provider call gets a request-local wrap-up
// notice — the agent is told to stop starting substantive work while it can
// still finish cleanly, instead of running silently into the hard stop.
// fraction is resolved per call (budgetWindDownFraction) so a live env change
// applies mid-run; fraction >= 1 never fires here because the hard ceiling in
// budgetGuardedStep blocks first.
func (o *orchestrationState) checkBudgetWindDown(fraction float64) budgetWindDownState {
	if fraction <= 0 {
		return budgetWindDownState{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	st := budgetWindDownState{
		spentCostUSD: o.CostUSD,
		maxCostUSD:   o.maxCostUSD,
		spentTokens:  o.PromptTokens - o.CachedTokens + o.CompletionTokens,
		maxTokens:    o.maxTotalTokens,
	}
	costHit := st.maxCostUSD > 0 && st.spentCostUSD >= fraction*st.maxCostUSD
	tokenHit := st.maxTokens > 0 && float64(st.spentTokens) >= fraction*float64(st.maxTokens)
	if !costHit && !tokenHit {
		return st
	}
	st.active = true
	st.first = !o.windDownAnnounced
	o.windDownAnnounced = true
	return st
}

// windDownNotice renders the request-local wrap-up message for an active
// wind-down state. Wording adapted from Prime Agent's goal budget wind-down,
// with one fleet-specific carve-out: outstanding critical actions (the task's
// mandatory send, a recorded commitment) are named as NOT new work. Without
// it a model that crosses the threshold with the deliverable built but not
// yet sent reads "do not start new substantive work" as "skip the send" and
// aborts a run whose only remaining step was the one that mattered (Reklaim
// health scan d0deafce, 2026-09-17: report published, email never sent).
// budgetWindDownNoticePrefix is the exact leading substring of every wind-down
// notice. The prompt-cache step matches on it to keep the notice out of the
// rolling recency breakpoints: the notice is request-local, appended fresh
// each step and carries live spend figures, so its bytes never repeat — a
// breakpoint on it can never hit and would waste one of the two rolling slots
// (docs/PROMPT-CACHE-CONTRACT.md).
const budgetWindDownNoticePrefix = "BUDGET WIND-DOWN:"

// isBudgetWindDownNotice reports whether m is the request-local wind-down
// notice budgetWindDownStep appends.
func isBudgetWindDownNotice(m fantasy.Message) bool {
	return userMessageHasPrefix(m, budgetWindDownNoticePrefix)
}

// isBudgetNotice reports whether m is a request-local notice of the run's end:
// the spend wind-down's, the checkpoint's, or the user's finish request. None is
// in the next call's input, so the prompt-cache step keeps them out of its
// breakpoints.
func isBudgetNotice(m fantasy.Message) bool {
	return isBudgetWindDownNotice(m) || userMessageHasPrefix(m, spendCheckpointNoticePrefix) || isFinishNotice(m)
}

func userMessageHasPrefix(m fantasy.Message, prefix string) bool {
	if m.Role != fantasy.MessageRoleUser || len(m.Content) == 0 {
		return false
	}
	text, ok := fantasy.AsMessagePart[fantasy.TextPart](m.Content[0])
	return ok && strings.HasPrefix(text.Text, prefix)
}

// spendCheckpointNoticePrefix is the exact leading substring of the spend
// checkpoint notice (isBudgetNotice matches on it).
const spendCheckpointNoticePrefix = "SPEND CHECKPOINT:"

// spendCheckpointState is one checkSpendCheckpoint answer: whether this call
// carries the notice, and whether it is the crossing (the event fires once).
type spendCheckpointState struct {
	active       bool
	first        bool
	spentCostUSD float64
}

// checkSpendCheckpoint reports whether the next provider call carries the
// spend checkpoint notice: the first call after spend reaches thresholdUSD,
// and never again once a call that carried it has completed. A call that
// failed before the provider reported usage never delivered the notice (the
// resilience layer rebuilds its input without it), so while no prompt tokens
// have been metered since, the retry carries it again. thresholdUSD <= 0
// disables the checkpoint.
func (o *orchestrationState) checkSpendCheckpoint(thresholdUSD float64) spendCheckpointState {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := spendCheckpointState{spentCostUSD: o.CostUSD}
	if thresholdUSD <= 0 || o.CostUSD < thresholdUSD {
		return st
	}
	if o.spendCheckpointFired && o.PromptTokens != o.spendCheckpointPromptTokens {
		return st
	}
	st.active = true
	st.first = !o.spendCheckpointFired
	o.spendCheckpointFired = true
	o.spendCheckpointPromptTokens = o.PromptTokens
	return st
}

func spendCheckpointNotice(spentCostUSD float64) string {
	return fmt.Sprintf(spendCheckpointNoticePrefix+" this turn has already spent %.2f credits. Pause here: do not start further exploration or new tool work. "+
		"Finish only a step that would leave something half-done. "+
		"Then answer the user now, in their language: summarize the concrete findings and progress so far, say what is still open and what going deeper would involve, "+
		"and ask whether they want you to continue. Their reply starts a new turn with this conversation intact. "+
		"If the work is already complete, just give the final answer.", spentCostUSD)
}

func (st budgetWindDownState) windDownNotice() string {
	var parts []string
	if st.maxCostUSD > 0 {
		parts = append(parts, fmt.Sprintf("%.2f credits of the %.2f-credit cost ceiling", st.spentCostUSD, st.maxCostUSD))
	}
	if st.maxTokens > 0 {
		parts = append(parts, fmt.Sprintf("%d of the %d uncached-token ceiling", st.spentTokens, st.maxTokens))
	}
	return fmt.Sprintf(
		budgetWindDownNoticePrefix+" this run has used %s. Do not start new substantive work. "+
			"Declared critical actions that are still outstanding — the task's mandatory actions and any commitment you recorded in confirm_audit — are NOT new work: "+
			"complete them now, before anything else, because a deliverable that is finished but never delivered is a failed run. "+
			"Then wrap up soon with: progress made, remaining work, blockers, and a concrete next step. "+
			"The run is hard-stopped at the ceiling.",
		strings.Join(parts, " and "))
}

// maxConsecutiveIdenticalCalls is how many times the SAME tool may run with
// byte-identical arguments back-to-back before the loop guard cuts it off.
const maxConsecutiveIdenticalCalls = 3

// checkRepeatedCall is the repeat-call loop guard. Every tool execution routes
// through it BEFORE running, so it both tracks the call sequence and gates
// degenerate repeats. Returns (blocked, msg).
//
// The single divergence between the two front-ends is the closing noun, which
// is read from o.repeatGuardNoun ("finish the task" vs "reply to the user").
func (o *orchestrationState) checkRepeatedCall(toolName, rawInput string) (bool, string) {
	// The deferred-tool dispatcher is tracked in its OWN slot (see the field
	// comment on lastWrapperKey): a successful dispatch re-enters this guard
	// as the real tool, whose slot below does the blocking; but a wrapper
	// that fails before dispatch never reaches it, so identical wrapper
	// repeats must trip on their own.
	name := bridgedToolName(toolName, rawInput)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failures[name].count >= 6 {
		return true, failureBlock(name)
	}
	if toolName == toolNameToolCall {
		key := hashString(rawInput)
		if polled, blocked, msg := o.admitAsyncPoll(toolName, key); polled {
			if !blocked {
				o.lastWrapperKey = key
				o.lastWrapperRepeats = 1
			}
			return blocked, msg
		}
		if o.wrapperCalls.repeated(key, o.lastWrapperKey, o.lastWrapperRepeats) {
			return true, "LOOP_GUARD: four identical calls in the last twelve. Change strategy or inspect the schema."
		}
		if key != o.lastWrapperKey {
			o.lastWrapperKey = key
			o.lastWrapperRepeats = 1
			return false, ""
		}
		o.lastWrapperRepeats++
		if o.lastWrapperRepeats <= maxConsecutiveIdenticalCalls {
			return false, ""
		}
		o.loopGuardTrips++
		o.log().Info("Enforcement: loop guard blocked tool — too many consecutive identical calls", "tool", toolName, "repeats", o.lastWrapperRepeats, "cap", maxConsecutiveIdenticalCalls, "trip", o.loopGuardTrips)
		return true, fmt.Sprintf("LOOP_GUARD (block #%d): this exact tool_call with these exact arguments has now been issued %d times in a row (execution cap: %d). Repeating it cannot produce a different result. Fix the arguments (valid JSON, a tool that exists) or take a different action.",
			o.loopGuardTrips, o.lastWrapperRepeats, maxConsecutiveIdenticalCalls)
	}

	key := toolName + ":" + hashString(rawInput)
	if polled, blocked, msg := o.admitAsyncPoll(toolName, key); polled {
		if !blocked {
			o.lastCallKey = key
			o.lastCallRepeats = 1
		}
		return blocked, msg
	}
	if o.calls.repeated(key, o.lastCallKey, o.lastCallRepeats) {
		return true, "LOOP_GUARD: four identical calls in the last twelve. Change strategy or inspect the schema."
	}
	if key != o.lastCallKey {
		o.lastCallKey = key
		o.lastCallRepeats = 1
		o.loopGuardTrips = 0
		return false, ""
	}
	o.lastCallRepeats++
	if o.lastCallRepeats <= maxConsecutiveIdenticalCalls {
		return false, ""
	}
	o.loopGuardTrips++
	noun := o.repeatGuardNoun
	if noun == "" {
		noun = repeatGuardNounFinishTask
	}
	o.log().Info("Enforcement: loop guard blocked tool — too many consecutive identical calls", "tool", toolName, "repeats", o.lastCallRepeats, "cap", maxConsecutiveIdenticalCalls, "trip", o.loopGuardTrips)
	return true, fmt.Sprintf("LOOP_GUARD (block #%d): this exact %s call with these exact arguments has now been issued %d times in a row (execution cap: %d). Re-running identical code cannot produce new information. Change your approach: print() or inspect intermediate values, write your work to a workspace file, alter the arguments — or %s with what you have.",
		o.loopGuardTrips, toolName, o.lastCallRepeats, maxConsecutiveIdenticalCalls, noun)
}

// maxConsecutiveAsyncPolls bounds how many identical repeats checkRepeatedCall
// admits as polls of an async job (admitAsyncPoll) before it blocks anyway, so
// a server that answers "working" forever still trips the guard.
const maxConsecutiveAsyncPolls = 20

type asyncPollState struct {
	ready bool
	count int
}

// admitAsyncPoll is the async-poll exemption to the repeat-call guard. Some
// tools are asynchronous: the first call starts a job and returns an
// in-progress status (Optable's propose_audiences answers
// {"context":{"id":…,"status":"working"}}), and the caller is meant to poll by
// re-issuing the byte-identical call until the status turns terminal. Such a
// job legitimately takes more than maxConsecutiveIdenticalCalls polls, and a
// poll is not a degenerate loop — the server told the caller to ask again — so
// a repeat whose previous identical call reported in-progress
// (reportsAsyncInProgress, recorded by noteAsyncPollResult) does not count
// toward the cap: it restarts the identical-call run at 1, so once a result is
// terminal the normal cap applies from that call on. Polls are themselves
// capped at maxConsecutiveAsyncPolls per key.
//
// The in-progress flag is consumed here, before the call runs, and only this
// call's own recorded result can set it again — so a poll that never records a
// result (refused by a later gate) does not license the next repeat. A poll
// refused for exceeding the poll cap leaves the flag set so every further
// identical repeat stays refused rather than falling back to a fresh cap-3 run.
//
// handled=false means no poll was pending and the caller applies the normal
// cap. Callers must hold o.mu.
func (o *orchestrationState) admitAsyncPoll(toolName, key string) (handled, blocked bool, msg string) {
	poll := o.asyncPolls[key]
	if !poll.ready {
		return false, false, ""
	}
	if poll.count < maxConsecutiveAsyncPolls {
		poll.count++
		poll.ready = false
		o.asyncPolls[key] = poll
		return true, false, ""
	}
	o.loopGuardTrips++
	noun := o.repeatGuardNoun
	if noun == "" {
		noun = repeatGuardNounFinishTask
	}
	o.log().Info("Enforcement: loop guard blocked tool — async job still in progress after poll cap", "tool", toolName, "polls", poll.count, "cap", maxConsecutiveAsyncPolls, "trip", o.loopGuardTrips)
	return true, true, fmt.Sprintf("LOOP_GUARD (block #%d): this exact %s call has polled an async job %d times and the job still reports it is in progress (poll cap: %d). The async job is still running after %d polls; stop polling it — %s, saying the job had not finished.",
		o.loopGuardTrips, toolName, poll.count, maxConsecutiveAsyncPolls, poll.count, noun)
}

// noteAsyncPollResult credits the key that produced the result, even if
// another job began in the meantime. Wrapper keys are bare hashes, while
// logical tool keys include the tool name, so each has a separate budget.
//
// Critical tools (bundle-wide or this run's manifest-declared ones, the same
// isRunCriticalTool classification the approval and audit gates use) and
// email sends are never polls: their
// identical repeat is a duplicate write, and a payload such as
// {"status":"pending"} or {"status":"queued"} describes the record written,
// not a job to wait on. Callers must hold o.mu.
func (o *orchestrationState) noteAsyncPollResult(toolName, rawInput, resultText string, succeeded bool) {
	key := hashString(rawInput)
	if toolName != toolNameToolCall {
		key = toolName + ":" + key
	}
	if !succeeded || o.isRunCriticalTool(toolName) || isEmailTool(toolName) || !reportsAsyncInProgress(resultText) {
		delete(o.asyncPolls, key)
		return
	}
	if o.asyncPolls == nil {
		o.asyncPolls = make(map[string]asyncPollState)
	}
	poll := o.asyncPolls[key]
	poll.ready = true
	o.asyncPolls[key] = poll
}

// asyncInProgressStates are the status values that mean "the job is not done,
// ask again": A2A's submitted/working TaskStates plus the common synonyms.
// Terminal and interactive states (completed, failed, canceled,
// input-required, …) are deliberately absent.
var asyncInProgressStates = map[string]bool{
	"working":     true,
	"submitted":   true,
	"pending":     true,
	"running":     true,
	"in_progress": true,
	"queued":      true,
}

// reportsAsyncInProgress reports whether a tool result is a JSON object whose
// status says an async job is still in progress. Only these shapes count: a
// top-level "status" or "state" string, the same under "context" (Optable's
// Audience Agent), or "status.state" (an A2A Task). Free text never counts —
// a result merely mentioning "working" is not a poll instruction. Trailing
// text after the object (a post_tool_use hook fragment) is ignored, so the
// failure markers mcpReportedFailure reads ("success": false, a non-empty
// "error") are checked on that same decoded object: with a hook suffix,
// mcpReportedFailure's whole-text parse fails and cannot be relied on here.
func reportsAsyncInProgress(resultText string) bool {
	s := strings.TrimSpace(resultText)
	if s == "" || s[0] != '{' {
		return false
	}
	var top map[string]json.RawMessage
	if err := json.NewDecoder(strings.NewReader(s)).Decode(&top); err != nil {
		return false
	}
	if raw, ok := top["success"]; ok && strings.TrimSpace(string(raw)) == "false" {
		return false
	}
	if e := strings.TrimSpace(string(top["error"])); e != "" && e != "null" && e != `""` {
		return false
	}
	if isInProgressState(top["status"]) || isInProgressState(top["state"]) {
		return true
	}
	var ctx map[string]json.RawMessage
	if raw, ok := top["context"]; ok && json.Unmarshal(raw, &ctx) == nil {
		if isInProgressState(ctx["status"]) || isInProgressState(ctx["state"]) {
			return true
		}
	}
	var status map[string]json.RawMessage
	if raw, ok := top["status"]; ok && json.Unmarshal(raw, &status) == nil {
		return isInProgressState(status["state"])
	}
	return false
}

// isInProgressState reports whether raw is a JSON string naming an
// asyncInProgressStates value (case-insensitive; "in-progress" matches too, as
// do A2A's protocol-prefixed wire spellings TASK_STATE_SUBMITTED /
// TASK_STATE_WORKING, docs/A2A.md).
func isInProgressState(raw json.RawMessage) bool {
	var v string
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return false
	}
	v = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(v)), "-", "_")
	v = strings.TrimPrefix(v, "task_state_")
	return asyncInProgressStates[v]
}

// ── interactive approval / memory gates ──

const maxSendEmailCallsPerTurn = 3

func isEmailSendTool(toolName string) bool {
	return toolName == sendEmailToolSuffix || strings.HasSuffix(toolName, "_"+sendEmailToolSuffix)
}

// checkEmailSafety intercepts send_email calls (interactive): rate-limit, dedup,
// then stage for user approval when a sink is wired. Returns (blocked, reason).
func (o *orchestrationState) checkEmailSafety(toolName, toolCallID, rawInput string, recorded *bool) (bool, string) {
	if !isEmailSendTool(toolName) {
		return false, ""
	}
	if HasUnresolvedToolPlaceholder(rawInput) {
		return true, "send_email argument contains an unresolved ${tool:…} placeholder. The agent runtime does NOT substitute that syntax; paste the actual value into the tool arguments instead."
	}
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.sendEmailSuccessCount >= maxSendEmailCallsPerTurn {
		o.log().Info("Enforcement: blocking tool — per-turn limit reached", "tool", toolName, "limit", maxSendEmailCallsPerTurn)
		// maxSendEmailCallsPerTurn is a constant above 1, so "times" agrees.
		return true, fmt.Sprintf("Safety limit: send_email already executed %d times in this turn. Further sends blocked. Ask the user before sending more.",
			maxSendEmailCallsPerTurn)
	}
	fp := emailDedupKey(rawInput)
	if _, dup := o.sentEmailFingerprints[fp]; dup {
		return true, "Safety guard: identical send_email payload already sent in this turn."
	}
	if _, maybe := o.maybeSentEmailFingerprints[fp]; maybe {
		return true, maybeSentEmailRefusal(false)
	}
	if _, running := o.inFlightEmailFingerprints[fp]; running {
		return true, inFlightEmailRefusal("turn")
	}
	if o.approvalSink != nil {
		id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
		if refused := stageRefusal(err); refused != "" {
			return true, refused
		}
		if err != nil {
			o.noteStageFailure("approval stage failed", toolName, toolCallID, err)
			return true, fmt.Sprintf("APPROVAL_REQUIRED: could not stage send for user approval (%v). Ask the user what to do.%s", err, supersededNote(o.approvalSink, toolCallID))
		}
		switch id {
		case PreApprovedSentinel:
			// Session pre-approval (#300): run the send without a card, while keeping
			// the per-turn limit and dedup checks above active. The payload is
			// held in flight, not marked sent: it is "sent" only once its result
			// says so (recordToolResult), so a send that fails can be retried.
			o.claimEmailSend(fp)
			return false, ""
		case RecordedSentinel:
			// Self-addressed owner email in Autonomous mode: durable receipt was
			// persisted in chat.approvals; let the send proceed (in flight, as
			// above).
			o.claimEmailSend(fp)
			o.noteAdmissionRecord(recorded, id, toolName, toolCallID, rawInput)
			return false, ""
		case PreDeniedSentinel:
			return true, fmt.Sprintf("APPROVAL_DENIED: the user pre-denied %s for this conversation (session policy). Do NOT retry; tell the user it was blocked by their own pre-approval setting.", toolName)
		}
		return true, fmt.Sprintf("APPROVAL_REQUIRED: this send_email call has been staged for explicit user approval "+
			"(approval_id=%s). Do NOT retry. Summarize to the user what you would send and wait for them to click Send.%s", id, supersededNote(o.approvalSink, toolCallID))
	}
	o.claimEmailSend(fp)
	return false, ""
}

// inFlightEmailRefusal is the text for a send_email refused because an
// identical one is still running. scope names the span the guard covers
// ("turn" in chat, "run" for a scheduled run). It says plainly that nothing
// has been sent by THIS call and that a retry is fine once the other one has
// failed with a clear error (an unknown outcome refuses the retry instead,
// maybeSentEmailRefusal), so the model neither reports the email as
// delivered nor gives up on a send that did not happen.
func inFlightEmailRefusal(scope string) string {
	return "Safety guard: an identical send_email is already running in this " + scope +
		", so this call was not sent. Wait for that call's result: if it succeeded the email is sent; if it failed with a clear error, you may send it again."
}

// maybeSentEmailRefusal is the text for a send_email refused because an
// identical one earlier in the turn (or run) ended with an unknown outcome.
// It must not say the email was sent, nor invite a retry — blind, or
// disguised by rewording the content until the fingerprint no longer matches
// — and it names the way forward: in chat the user checks and, if nothing
// arrived, asks again in a new message (the record lasts one turn, so the
// next turn starts clean); a scheduled run cannot ask, so it reports the
// doubt and, if the send is still owed, ends with an abort that says so.
func maybeSentEmailRefusal(scheduled bool) string {
	const head = "Safety guard: an identical send_email earlier in this %s ended without a clear result: it may have been sent, or it may have failed before sending. " +
		"This call was not sent. Do NOT send it again in this %s, and do NOT alter the content to make it look different. "
	if scheduled {
		return fmt.Sprintf(head, "run", "run") +
			"Say in your final answer that this email may or may not have been delivered and should be checked. " +
			"If this send is still owed, call confirm_audit(success=false, user_visible_summary=...) saying so. A new run of the task starts without this record."
	}
	return fmt.Sprintf(head, "turn", "turn") +
		"Tell the user it may have gone out and ask them to check (their inbox, the sent folder or the Outbox). " +
		"If it did not arrive, they can ask for it again in a new message: the next turn starts without this record."
}

// unknownOutcomeCodes are a failed call's codes for an outcome left open: a
// bundle server's `<prefix>_outcome_unknown` and `<prefix>_ambiguous_transport`
// (a transport that died after the request went out), and fleet's restart
// text. They are distinctive, so they are matched anywhere, case-insensitively.
var unknownOutcomeCodes = []string{"outcome_unknown", "ambiguous_transport", "outcome is unknown"}

// unknownOutcomeWords are the timeout and dropped-connection wording of a
// server reporting its own upstream call (botocore's "Read timeout on
// endpoint URL", a reset socket, a gateway's "Gateway Timeout").
var unknownOutcomeWords = []string{
	"timeout", "timed out", "connection reset", "connection aborted", "broken pipe", "remote end closed",
}

// emailUnknownOutcomeMarkers are fragments of a failed send's result that
// leave open whether the provider took the message: the codes and the words
// above. Matched case-insensitively anywhere; a false match only refuses an
// identical retry for the rest of the turn.
var emailUnknownOutcomeMarkers = slices.Concat(unknownOutcomeCodes, unknownOutcomeWords)

// callOutcomeUnknown reports whether a FAILED call's result leaves open
// whether it took effect: for send_email, whether the provider took the
// message. In order:
//
//   - a contained panic (isContainedToolPanicText) is unknown: its result
//     says the call may have committed;
//   - an MCP call fleet knows never reached its server, or that its server
//     received and refused with an HTTP 4xx, is a plain failure: mcpTool says
//     so in the error's prefix ("Error calling <tool> (not sent): …" from
//     mcp.RequestNotSent, "… (refused by the server): …" from
//     mcp.RequestRefused), as it does for a call refused before dispatch
//     ("MCP call not sent: …"). These are fleet's own words at the start of
//     the text, which no server output can reach;
//   - any other transport error ("Error calling <tool>: …") is unknown: the
//     request may have reached the server before the failure;
//   - a provider status_code of 500 or above is unknown: a gateway that timed
//     out (502, 504) or a provider that failed mid-request may have taken the
//     message;
//   - an email tool's unknown-outcome marker (emailUnknownOutcomeMarkers),
//     anywhere in the result, is unknown: the send guard's reading;
//   - for any other tool, anywhere in the result: an unknown-outcome code
//     (unknownOutcomeCodes), whatever field carries it (error, error_code,
//     blockers, message), or what a create's result says when the record may
//     exist (ambiguousCreateOutcome); and an unknown-outcome word
//     (unknownOutcomeWords) that ends a word, so a code that ends with one
//     (upstream_timeout) is unknown while a field that only starts with one
//     (timeout_seconds in an argument error) is not.
//
// Anything else — a 4xx status_code, an error payload or an is-error answer
// with no such marker, an attachment that could not be prepared — is a
// provider or fleet refusal that did nothing: a plain failure, safe to retry.
// For send_email, erring towards "unknown" only refuses a retry in this turn,
// never sends twice, which is the direction this guard must lean; for a
// recorded call it only says "outcome unknown" where "failed" might have been
// true (classifyActionResult), and "failed" where the outcome is open would
// invite a retry that acts twice.
func callOutcomeUnknown(toolName, resultText string) bool {
	switch {
	case isContainedToolPanicText(resultText):
		return true
	case strings.HasPrefix(resultText, mcpCallErrorPrefix(toolName, mcpCallNotSent)),
		strings.HasPrefix(resultText, mcpCallErrorPrefix(toolName, mcpCallRefused)),
		strings.HasPrefix(resultText, mcpCallNotSentPrefix):
		return false
	case strings.HasPrefix(resultText, mcpCallErrorPrefix(toolName, mcpCallMaybeSent)):
		return true
	}
	return serverOutcomeUnknown(toolName, resultText)
}

// serverOutcomeUnknown is callOutcomeUnknown's reading of a failed call's own
// result, the text a server wrote: its status_code, its codes and its words.
func serverOutcomeUnknown(toolName, resultText string) bool {
	if code, ok := resultStatusCode(resultText); ok && code >= 500 {
		return true
	}
	lower := strings.ToLower(resultText)
	if isSummaryEmailTool(toolName) {
		for _, m := range emailUnknownOutcomeMarkers {
			if strings.Contains(lower, m) {
				return true
			}
		}
		return false
	}
	for _, m := range unknownOutcomeCodes {
		if strings.Contains(lower, m) {
			return true
		}
	}
	if ambiguousCreateOutcome(resultText) {
		return true
	}
	for _, m := range unknownOutcomeWords {
		if containsWordEnding(lower, m) {
			return true
		}
	}
	return false
}

// containsWordEnding reports whether word occurs in s with no letter or digit
// before it and no letter, digit or underscore after it: it may end a code
// (upstream_timeout) or stand alone (Gateway Timeout), but not start a longer
// name (timeout_seconds) or sit inside a word.
func containsWordEnding(s, word string) bool {
	for i := 0; i+len(word) <= len(s); {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		if (start == 0 || !isAlnumByte(s[start-1])) && (end == len(s) || !isAlnumByte(s[end]) && s[end] != '_') {
			return true
		}
		i = start + 1
	}
	return false
}

func isAlnumByte(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// inlineHTTPStatus is how an inline HTTP tool opens the result of a non-2xx
// answer (mcp.executeHTTPTool).
var inlineHTTPStatus = regexp.MustCompile(`^status (\d{3}): `)

// resultStatusCode returns the top-level numeric status_code of a JSON
// object result, or the status an inline HTTP tool's failure opens with.
func resultStatusCode(resultText string) (int, bool) {
	trimmed := strings.TrimSpace(resultText)
	if m := inlineHTTPStatus.FindStringSubmatch(trimmed); m != nil {
		code, err := strconv.Atoi(m[1])
		return code, err == nil
	}
	if trimmed == "" || trimmed[0] != '{' {
		return 0, false
	}
	var probe struct {
		StatusCode *float64 `json:"status_code"`
	}
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil || probe.StatusCode == nil {
		return 0, false
	}
	return int(*probe.StatusCode), true
}

// claimEmailSend holds fp in flight for a send_email the gates are letting
// through. It is the last step of an admission, taken under the same o.mu
// hold as the duplicate checks, so of two identical calls racing through the
// gates exactly one is admitted. Callers must hold o.mu.
func (o *orchestrationState) claimEmailSend(fp string) {
	if o.inFlightEmailFingerprints == nil {
		o.inFlightEmailFingerprints = make(map[string]struct{})
	}
	o.inFlightEmailFingerprints[fp] = struct{}{}
}

// releaseAdmittedToolCall undoes what the gates did for a call they let
// through, for a call that is then refused before it runs: the tool's own
// argument check, a failed intent-journal write, or the run's end while the
// gates ran (runGovernedToolCall). Such a call never reaches recordToolResult,
// so:
//
//   - Its send_email payload is no longer held in flight. Without this it
//     stayed in flight for the rest of the turn and refused every identical
//     retry as "already running".
//   - Its record, if an admission wrote one (a notify-mode record, or an
//     Autonomous receipt: ActionRefusalRecorder), is told it did not run, with
//     refusal, the text the model reads. Without this the record said the
//     action ran without asking, a durable approval row and a receipt card
//     included, and a result card's record waited for a result that never
//     came. Its entry in notifyRecordedCalls goes too.
//
// runEnded says the refusal is the run's end (NotRunRefusal). A gate after
// the send gate refusing the call undoes the admission too, through
// releaseGateAdmission, since the chain knows whether a gate recorded it.
func (o *orchestrationState) releaseAdmittedToolCall(toolName, toolCallID, rawInput, refusal string, runEnded bool) {
	o.releaseAdmission(notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID}, refusal, runEnded, true)
}

// releaseGateAdmission is releaseAdmittedToolCall for a call a gate refused
// after an earlier gate admitted it (runGateChain). recorded is whether a
// gate in the chain wrote a record for this call: the gates report it
// (noteAdmissionRecord), so a call no gate recorded corrects no record, even
// one another call with the same id, tool and input has waiting.
func (o *orchestrationState) releaseGateAdmission(toolName, toolCallID, rawInput, refusal string, runEnded, recorded bool) {
	o.releaseAdmission(notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID}, refusal, runEnded, recorded)
}

// releaseAdmission is the shared half of releaseAdmittedToolCall and
// releaseGateAdmission. mayHaveRecord is false when the caller knows no
// admission recorded the call; otherwise the ledger says whether one did.
func (o *orchestrationState) releaseAdmission(call notifyRecordedCall, refusal string, runEnded, mayHaveRecord bool) {
	if o == nil {
		return
	}
	o.mu.Lock()
	if isEmailTool(call.tool) {
		delete(o.inFlightEmailFingerprints, emailDedupKey(call.rawInput))
	}
	recorded := mayHaveRecord && o.takeAdmissionRecordLocked(call)
	if recorded {
		// One waiting entry: another, identical call may still wait for its
		// own result.
		if i := slices.Index(o.notifyRecordedCalls, call); i >= 0 {
			o.notifyRecordedCalls = slices.Delete(o.notifyRecordedCalls, i, i+1)
		}
	}
	sink := o.approvalSink
	o.mu.Unlock()
	// The recorder writes to the store, so it runs outside o.mu, as
	// handOverRecordResult's does.
	if r, ok := sink.(ActionRefusalRecorder); ok && recorded {
		r.RecordActionRefused(call.tool, call.toolCallID, call.rawInput, refusal, runEnded)
	}
}

// releaseUnrunCall settles, as refused, the record of a call that never ran
// because fleet's own checks of it panicked (recordRecoveredToolFailure). Only
// a record this call's own admission wrote is settled: its count is still
// there (the panic came in the gates, the argument check or the intent
// write), or the call took it when it started (taken: admittedCallRuns,
// before a wrapper's own work panicked short of the tool). Another call under
// the same id, tool and input that wrote one and is running keeps it, so its
// own result still reaches it. The policy has already accounted the call (the
// in-flight email payload included), so nothing else is handed back.
func (o *orchestrationState) releaseUnrunCall(toolName, toolCallID, rawInput, refusal string, taken bool) {
	if o == nil {
		return
	}
	call := notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID}
	o.mu.Lock()
	recorded := o.takeAdmissionRecordLocked(call) || taken
	if recorded {
		if i := slices.Index(o.notifyRecordedCalls, call); i >= 0 {
			o.notifyRecordedCalls = slices.Delete(o.notifyRecordedCalls, i, i+1)
		} else {
			recorded = false
		}
	}
	sink := o.approvalSink
	o.mu.Unlock()
	if r, ok := sink.(ActionRefusalRecorder); ok && recorded {
		r.RecordActionRefused(toolName, toolCallID, rawInput, refusal, false)
	}
}

// noteAdmissionRecord notes an admission that wrote a record for the call:
// id is what the stager answered, and only RecordedSentinel (or a notify-mode
// record, which passes it) wrote one; PreApprovedSentinel did not. It counts
// the record, so a refusal after admission can correct it, marks the call as
// waiting for its result (awaitRecordResult), which settles it once the call
// returns, and sets *recorded (when recorded is not nil), so the gate chain
// knows this call's own gate wrote it (runGateChain). Callers hold o.mu.
func (o *orchestrationState) noteAdmissionRecord(recorded *bool, id, toolName, toolCallID, rawInput string) {
	if id != RecordedSentinel {
		return
	}
	call := notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID}
	o.awaitRecordResult(call)
	if o.admissionRecords == nil {
		o.admissionRecords = make(map[notifyRecordedCall]int)
	}
	o.admissionRecords[call]++
	if recorded != nil {
		*recorded = true
	}
}

// takeAdmissionRecord takes, once per occurrence, the call's admission record
// count (noteAdmissionRecord) for a call that is about to run: its record now
// says what happened, and a later refusal of another call is not this call's.
// It reports whether there was one to take.
func (o *orchestrationState) takeAdmissionRecord(toolName, toolCallID, rawInput string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.takeAdmissionRecordLocked(notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID})
}

// takeAdmissionRecordLocked is takeAdmissionRecord for a caller holding o.mu;
// it reports whether the call's admission wrote a record.
func (o *orchestrationState) takeAdmissionRecordLocked(call notifyRecordedCall) bool {
	n := o.admissionRecords[call]
	if n == 0 {
		return false
	}
	if n == 1 {
		delete(o.admissionRecords, call)
	} else {
		o.admissionRecords[call] = n - 1
	}
	return true
}

// setRunContext records the run's context, so the gates can tell a stage the
// run's end cut short from one that failed (noteStageFailure). Set once by
// Run, before any gate runs.
func (o *orchestrationState) setRunContext(ctx context.Context) {
	done := ctx.Done()
	o.runDone.Store(&done)
}

// runHasEnded reports whether the run's context has ended. False outside a
// run (no context recorded).
func (o *orchestrationState) runHasEnded() bool {
	done := o.runDone.Load()
	if done == nil || *done == nil {
		return false
	}
	select {
	case <-*done:
		return true
	default:
		return false
	}
}

// noteStageFailure logs a gate's failure to stage an approval card, a preview
// or a proposal for toolCallID (msg names it, as the gate's log line always
// did) and remembers whether the run's end caused it.
//
// The stager writes on the turn's context, so a Stop (or a time limit, or a
// shutdown) that lands while it writes fails the write on the ended context.
// That is the run's end, not a stage failure: it is logged at info, not as an
// error, and the call is counted in stagesEndedWithRun, so the framing
// answers it with the not-run refusal instead of the gate's text ("Could not
// stage it for user approval (context canceled). Ask the user what to do."),
// which the next turn's model read as a failure to report. A stage that fails
// while the run is live is the error it always was. Callers hold o.mu.
func (o *orchestrationState) noteStageFailure(msg, toolName, toolCallID string, err error) {
	if !o.stageEndedWithRun(msg, toolName, toolCallID, err) {
		o.log().Error(msg, "tool", toolName, "err", err)
	}
}

// stageEndedWithRun is noteStageFailure's run's-end half, for a gate that
// logs nothing of its own on a failed stage (checkProposal): when the run has
// ended it counts the call in stagesEndedWithRun, logs at info, and reports
// true. Callers hold o.mu.
func (o *orchestrationState) stageEndedWithRun(msg, toolName, toolCallID string, err error) bool {
	if !o.runHasEnded() {
		return false
	}
	if o.stagesEndedWithRun == nil {
		o.stagesEndedWithRun = make(map[string]int)
	}
	o.stagesEndedWithRun[toolCallID]++
	o.log().Info(msg+": the run ended while it staged", "tool", toolName, "err", err)
	return true
}

// stageEndedWithRunNoted reports, without taking it, whether a gate refused
// toolCallID because the run ended while it staged (stageEndedWithRun): the
// gate chain tells a record it undoes so, and the framing then takes it.
func (o *orchestrationState) stageEndedWithRunNoted(toolCallID string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stagesEndedWithRun[toolCallID] > 0
}

// takeStageEndedWithRun reports, once per occurrence, whether the gate that
// refused toolCallID did so because the run ended while it staged
// (noteStageFailure). A provider may reuse a call id, so each occurrence is
// counted and taken separately.
func (o *orchestrationState) takeStageEndedWithRun(toolCallID string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	n := o.stagesEndedWithRun[toolCallID]
	if n == 0 {
		return false
	}
	if n == 1 {
		delete(o.stagesEndedWithRun, toolCallID)
	} else {
		o.stagesEndedWithRun[toolCallID] = n - 1
	}
	return true
}

// checkProposal is the one interception path for the propose_* tools
// (propose_memory, propose_note, propose_skill): the staging IS the effect, so
// the tool body never executes and the call always returns blocked with the
// text the model reads. A call to any other tool passes (false, "").
//
// stager runs under o.mu and returns the wired proposer's stage function, or
// nil when the proposer is not wired on this transport (the call is then
// answered with unavailable). o.mu is held from the proposer lookup through the
// stage call, so a concurrent Set*Proposer cannot swap it mid-proposal.
// failPrefix heads the invalid-arguments and stage-failure texts; staged
// renders the success text from the proposal id.
func checkProposal[A any](o *orchestrationState, toolName, toolCallID, rawInput, tool, unavailable, failPrefix string,
	stager func() func(A) (string, error), staged func(id string) string,
) (bool, string) {
	if toolName != tool {
		return false, ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	stage := stager()
	if stage == nil {
		return true, unavailable
	}
	var args A
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		return true, fmt.Sprintf("%s: invalid arguments (%v).", failPrefix, err)
	}
	id, err := stage(args)
	if err != nil {
		o.stageEndedWithRun("proposal stage failed", toolName, toolCallID, err)
		return true, fmt.Sprintf("%s: could not stage proposal (%v).", failPrefix, err)
	}
	return true, staged(id)
}

type memoryProposalArgs struct {
	Content string `json:"content"`
	Kind    string `json:"kind"`
}

// checkMemoryProposal intercepts propose_memory calls (interactive).
func (o *orchestrationState) checkMemoryProposal(toolName, toolCallID, rawInput string) (bool, string) {
	var skipped MemoryProposalSkippedError
	return checkProposal(o, toolName, toolCallID, rawInput, "propose_memory",
		"MEMORY_PROPOSAL_UNAVAILABLE: saving user memories is not enabled on this transport. Do NOT retry — summarize the point for the user instead.",
		"MEMORY_PROPOSAL_FAILED",
		func() func(memoryProposalArgs) (string, error) {
			p := o.memoryProposer
			if p == nil {
				return nil
			}
			return func(a memoryProposalArgs) (string, error) {
				id, err := p.Propose(a.Content, a.Kind)
				if errors.As(err, &skipped) {
					return "", nil
				}
				return id, err
			}
		},
		func(id string) string {
			if skipped != "" {
				return MemoryNotNeededPrefix + " " + string(skipped) + " Do NOT retry the tool."
			}
			return fmt.Sprintf(MemoryProposedPrefix+" this memory has been staged for user confirmation (proposal_id=%s). Summarize what you proposed and ask the user whether to save it. Do NOT retry the tool.", id)
		})
}

type noteProposalArgs struct {
	Slug   string `json:"slug"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Reason string `json:"reason"`
}

// checkNoteProposal intercepts propose_note calls (BOTH modes). Routed from
// the same BeforeToolCall path both Policy bundles use.
func (o *orchestrationState) checkNoteProposal(toolName, toolCallID, rawInput string) (bool, string) {
	return checkProposal(o, toolName, toolCallID, rawInput, "propose_note",
		"NOTE_PROPOSAL_UNAVAILABLE: note proposals are not enabled on this transport. Do NOT retry.",
		"NOTE_PROPOSAL_FAILED",
		func() func(noteProposalArgs) (string, error) {
			p := o.noteProposer
			if p == nil {
				return nil
			}
			return func(a noteProposalArgs) (string, error) { return p.Propose(a.Slug, a.Title, a.Body, a.Reason) }
		},
		func(id string) string {
			return fmt.Sprintf(NoteProposedPrefix+" staged for admin review (proposal_id=%s). "+
				"An admin will publish or reject it; the change is NOT live yet. Do NOT retry the tool.", id)
		})
}

type skillProposalArgs struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body"`
	Reason      string `json:"reason"`
}

// checkSkillProposal intercepts propose_skill calls (BOTH modes).
func (o *orchestrationState) checkSkillProposal(toolName, toolCallID, rawInput string) (bool, string) {
	return checkProposal(o, toolName, toolCallID, rawInput, "propose_skill",
		"SKILL_PROPOSAL_UNAVAILABLE: skill proposals are not enabled on this transport. Do NOT retry.",
		"SKILL_PROPOSAL_FAILED",
		func() func(skillProposalArgs) (string, error) {
			p := o.skillProposer
			if p == nil {
				return nil
			}
			return func(a skillProposalArgs) (string, error) {
				return p.Propose(a.Name, a.Description, a.Body, a.Reason)
			}
		},
		func(id string) string {
			return fmt.Sprintf(SkillProposedPrefix+" staged for the user's review on their Skills page (proposal_id=%s). "+
				"It is NOT active yet and will not exist in later turns unless the user approves it. Do NOT retry the tool.", id)
		})
}

// HasUnresolvedToolPlaceholder detects ${tool:…} binding tokens the model
// occasionally invents; never intentional content.
func HasUnresolvedToolPlaceholder(rawInput string) bool {
	return strings.Contains(rawInput, "${tool:") || strings.Contains(rawInput, "${TOOL:")
}

// ── usage accounting (both modes) ──

// updateUsage records token usage and cost from a fantasy step. Maintains both
// the orch-level counters (chat's UI footer) and the logSession accumulators
// (scheduled captain's-log).
//
// modelSlug is the model that produced this step; it selects a per-model price
// override when the operator configured one (#297). The step's cost is resolved
// through computeCostFromUsage: a matching manifest override prices the step
// locally from the token counts; otherwise the configured fallback applies —
// which, in the shipped default (no overrides), is the OpenRouter-returned cost,
// i.e. byte-identical to the prior behavior.
func (o *orchestrationState) updateUsage(modelSlug string, usage fantasy.Usage, metadata fantasy.ProviderMetadata) {
	o.accumulateUsage(modelSlug, usage, metadata, false)
}

// meterStep records a main-loop step produced by model: its usage and cost
// (updateUsage) and, when the provider reported any usage for it, model as
// the route that served the run (servedModel). A call that reports nothing
// did not serve the run: an attempt that failed before its finish part never
// reaches here, and an empty report bills nothing.
func (o *orchestrationState) meterStep(model fantasy.LanguageModel, usage fantasy.Usage, metadata fantasy.ProviderMetadata) {
	o.updateUsage(slugOf(model), usage, metadata)
	if model == nil || !usageReported(usage, metadata) {
		return
	}
	o.mu.Lock()
	o.servedModel = model
	o.mu.Unlock()
}

// usageReported reports whether a step's report carries any tokens or cost.
func usageReported(usage fantasy.Usage, metadata fantasy.ProviderMetadata) bool {
	if usage.InputTokens != 0 || usage.OutputTokens != 0 || usage.CacheReadTokens != 0 || usage.CacheCreationTokens != 0 {
		return true
	}
	cost := OpenRouterCost(metadata)
	return cost != nil && *cost != 0
}

// updateAuxUsage records an AUXILIARY model call made on behalf of the run
// inside its loop (#1118): the compaction summarizer and the model-calling
// native tools (suggest_*). The call's tokens/cost accumulate into the SAME
// totals checkCeilings / budgetState / Result.Usage read — that is the point —
// but it must NOT touch the LastStep* fields: LastStepInputTokens /
// LastStepPromptTokens are documented as the MAIN loop's per-call input size
// (the context-window-fill signal checkContextPressure and the chat context
// meter read), and an aux call's prompt is not the run's context fill. Without
// this split, a Stop during a proactive compaction reported the summarizer's
// prompt size as the conversation's window fill. Aux calls also skip the
// served-upstream attribution: that signal tracks the RUN's pinned model
// routing, and an aux call (often a different, cheaper model) would flap the
// transition log.
func (o *orchestrationState) updateAuxUsage(modelSlug string, usage fantasy.Usage, metadata fantasy.ProviderMetadata) {
	o.accumulateUsage(modelSlug, usage, metadata, true)
}

// accumulateUsage is the shared body behind updateUsage (main-loop steps) and
// updateAuxUsage (in-loop auxiliary calls). aux gates the per-STEP signals —
// LastStep* and the served-upstream attribution — which belong to the main
// loop only; the cumulative billing/ceiling counters accumulate for both.
func (o *orchestrationState) accumulateUsage(modelSlug string, usage fantasy.Usage, metadata fantasy.ProviderMetadata, aux bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	// Cache-token convention (#587): fantasy normalizes EVERY provider to one
	// convention before usage reaches this seam — InputTokens is the UNCACHED
	// (fresh) prompt input and CacheReadTokens is the cache-read subset. That
	// holds for OpenRouter (which reports prompt_tokens INCLUDING cached;
	// fantasy's openrouter hooks subtract the cached subset) and for the native
	// Anthropic provider (whose input_tokens already exclude cache reads) alike.
	//
	// The counters here follow the LogSession contract instead: PromptTokens is
	// the TOTAL prompt-side input including cache reads (the billing/display
	// number CumulativeCacheHitRate divides by, and the one checkCeilings /
	// subtract CachedTokens from to get uncached spend) — so the
	// cache reads are added back in ONCE, here, at the single accounting seam.
	// Accumulating bare InputTokens (the pre-#587 behavior) made those
	// subtraction sites double-discount the cache: the token ceiling
	// under-counted uncached spend by the cached amount of every step, so a run
	// with a hot cache prefix was governed by a ceiling that fired late.
	totalPrompt := int(usage.InputTokens + usage.CacheReadTokens)
	o.PromptTokens += totalPrompt
	// The per-STEP input size is the context-pressure / window signal, so it too
	// counts cache reads — a cached token still occupies the context window.
	// MAIN-loop steps only: an aux call's prompt is not the run's context fill
	// (see updateAuxUsage).
	if !aux {
		o.LastStepInputTokens = totalPrompt
	}
	o.CompletionTokens += int(usage.OutputTokens)
	o.CachedTokens += int(usage.CacheReadTokens)
	o.CacheCreationTokens += int(usage.CacheCreationTokens)
	o.ReasoningTokens += int(usage.ReasoningTokens)

	cost := ResolveStepCost(modelSlug, usage, OpenRouterCost(metadata))
	o.CostUSD += cost

	// Attribute the step to the upstream that actually served it. A soft pin
	// (Order + AllowFallbacks) routes AWAY from the canonical upstream whenever
	// it is busy, which costs the per-upstream prompt cache and — for a family
	// whose pool mixes serving precisions — can drop below the quantization
	// floor's intent on any endpoint that ignores it. Logged once per transition
	// rather than per step: the signal is the switch, and a per-step line would
	// be noise on a long run. MAIN-loop steps only: an aux call is often a
	// different (cheaper) model whose routing says nothing about the run's pin
	// and would flap the transition detection (see updateAuxUsage).
	if served := openrouterServedProvider(metadata); !aux && served != "" {
		if served != o.LastServedUpstream {
			if preferred := preferredUpstreamFor(modelSlug); preferred != "" && served != preferred {
				o.ServedFallback = true
				o.log().Warn("⚠️ Upstream fallback (prompt cache cold; verify serving precision if output quality is off)", "model", modelSlug, "pinned", preferred, "served", served)
			}
		}
		o.LastServedUpstream = served
	}

	if o.logSession != nil {
		o.logSession.mu.Lock()
		o.logSession.PromptTokens += totalPrompt
		o.logSession.CompletionTokens += int(usage.OutputTokens)
		o.logSession.CachedTokens += int(usage.CacheReadTokens)
		o.logSession.CacheCreationTokens += int(usage.CacheCreationTokens)
		o.logSession.ReasoningTokens += int(usage.ReasoningTokens)
		// The compaction trigger compares this against the model's context
		// window: it is the true size of this call's prompt (fresh + cache-read),
		// NOT fresh + cached added onto an already-inclusive total — fantasy's
		// InputTokens excludes cache reads (above), so this sum counts each
		// prompt token exactly once. MAIN-loop steps only, same invariant as
		// LastStepInputTokens above (see updateAuxUsage).
		if !aux {
			o.logSession.LastStepPromptTokens = totalPrompt
		}
		o.logSession.Cost += cost
		o.logSession.mu.Unlock()
	}
}

// markPendingCriticalDone moves ONE pending critical action for toolName to
// completed. Audited-upfront calls (never blocked) are not in the pending list,
// so this is a no-op for them. Callers must hold o.mu.
//
// An exact (toolName, argsHash) hit wins, so when the retry really is the same
// call the precise entry is the one discharged. Otherwise the OLDEST pending
// entry for that tool is discharged, because an args-hash-only rule strands the
// commitment whenever the successful retry had to differ from the blocked call —
// which is exactly what happens when the first attempt was rejected for bad
// arguments and the agent fixed them.
//
// That stranding was observed end to end: a scheduled run's send_email was
// blocked pre-audit (pending recorded against those args), the retry failed
// tool-argument validation, and the call that finally succeeded therefore
// carried CORRECTED arguments and a different hash. Nothing matched, the
// commitment stayed outstanding, and CanFinish kept answering "Execute pending
// action(s): [mcp_sendgrid_send_email]" at a run that had already sent the
// email. The agent then re-sent, hit the duplicate-send guard, and — to get past
// a guard whose whole job was to stop it — re-rendered the HTML body 110 bytes
// larger so the payload would no longer be identical. It burned ~25 of its 27
// minutes there. A commitment tracker that cannot recognize its own discharge
// turns every safety rail downstream of it into an obstacle to route around.
//
// Discharging one entry per success keeps the count honest: two distinct pending
// calls to the same tool still need two successes, exactly as before.
func (o *orchestrationState) markPendingCriticalDone(toolName, rawInput string) {
	argsHash := hashString(rawInput)
	fallback := -1
	for i, p := range o.pendingCriticalActions {
		if p.toolName != toolName {
			continue
		}
		if p.argsHash == argsHash {
			o.dischargePendingCriticalAt(i)
			return
		}
		if fallback < 0 {
			fallback = i
		}
	}
	if fallback >= 0 {
		o.log().Info("Enforcement: discharging pending call against corrected arguments (blocked-call hash no longer matches)", "tool", toolName)
		o.dischargePendingCriticalAt(fallback)
		return
	}
	// A blocked call's declared alias on the same server is the same action
	// through the other transport (critical_tool_aliases, #1604): an inline
	// write blocked pre-audit and then sent as a staged upload is done, and
	// demanding the inline call afterwards would ask for the write twice.
	//
	// Only for the SAME record, though. The alias makes two names one action,
	// not two records one record: an inline write of record A blocked
	// pre-audit is not done because the upload twin later wrote record B, and
	// clearing it on the names alone would let finish pass (B's commitment
	// exhausted, nothing pending) with A's mutation never made. Server/variant
	// identity is already part of sameAliasedTool.
	//
	// A same-server critical_tool_substitutes target stands in for the
	// blocked call the same way (it already discharges that call's
	// commitment, typedCommitment.nameMatches), under the same record rule;
	// otherwise the stale entry holds an email-last run's summary email back
	// forever (audit_email_last.go).
	record := pendingRecordKey(rawInput)
	for i, p := range o.pendingCriticalActions {
		if sameOrStandInTool(p.toolName, toolName) && p.record == record && record != unbindableRecordKey {
			o.log().Info("Enforcement: discharging pending call via its declared alias or substitute", "pending_tool", p.toolName, "tool", toolName)
			o.dischargePendingCriticalAt(i)
			return
		}
	}
}

// dischargedDealKey is a record's key in its alias class's dischargedDeals
// ledger: the tool's server/variant prefix and the record id.
func dischargedDealKey(toolName, dealID string) string {
	return toolServerPrefix(toolName) + "\x00" + dealID
}

// dischargePendingCriticalAt moves pendingCriticalActions[i] to completed.
// Callers must hold o.mu.
func (o *orchestrationState) dischargePendingCriticalAt(i int) {
	o.completedCriticalActions = append(o.completedCriticalActions, o.pendingCriticalActions[i].toolName)
	o.pendingCriticalActions = append(o.pendingCriticalActions[:i], o.pendingCriticalActions[i+1:]...)
}

// recordToolResult updates tracking state after a tool call completes. Handles
// both interactive email accounting and scheduled critical-action discharge.
func (o *orchestrationState) recordToolResult(toolName, rawInput, resultText string, succeeded bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	// A tool can return with no transport error yet REPORT failure in its
	// payload ({"success": false, ...} or a top-level "error") — e.g. an
	// upstream 400 flattened into a clean MCP response (#716). For a tool that
	// does NOT return a per-record results[] that is a FAILED execution: it
	// must not discharge a commitment and counts against the retry budget.
	// Batch tools that DO return results[] are accounted per-record below
	// (parseDealOutcomes), not via this flag. An email tool whose provider
	// answered with a non-2xx status_code delivered nothing either (#1714).
	// The same reading tells a recorded call's record its outcome
	// (handOverRecordResult).
	outcome := classifyActionResult(toolName, resultText, succeeded)
	effectiveSucceeded := outcome == ActionSucceeded

	// Whether this call's result tells the caller to poll again
	// (checkRepeatedCall's async-poll exemption).
	o.noteAsyncPollResult(toolName, rawInput, resultText, effectiveSucceeded)

	if isEmailTool(toolName) {
		// The call has returned, so its payload is no longer in flight
		// whatever the outcome. A call that returned cleanly and reported no
		// failure becomes "already sent"; one whose outcome is unknown becomes
		// "may have been sent"; a plain failure leaves no marker, and an
		// identical retry goes through the gates afresh.
		fp := emailDedupKey(rawInput)
		delete(o.inFlightEmailFingerprints, fp)
		switch {
		case effectiveSucceeded:
			if o.sentEmailFingerprints == nil {
				o.sentEmailFingerprints = make(map[string]struct{})
			}
			o.sentEmailFingerprints[fp] = struct{}{}
		case outcome == ActionOutcomeUnknown:
			if o.maybeSentEmailFingerprints == nil {
				o.maybeSentEmailFingerprints = make(map[string]struct{})
			}
			o.maybeSentEmailFingerprints[fp] = struct{}{}
			if o.emailLastAttempted && !o.summaryEmailSent {
				o.summaryEmailMaybeSent = true
			}
			o.log().Warn("send_email outcome unknown; an identical send is refused for the rest of the turn", "tool", toolName)
		}
		// The per-turn count and the summary-email bookkeeping keep their
		// stricter rule: a 2xx status_code.
		if succeeded && sendEmailSucceeded(strings.TrimSpace(resultText)) {
			o.sendEmailSuccessCount++
			o.noteSummaryEmailSent()
			o.log().Info("send_email queued successfully", "sent", o.sendEmailSuccessCount, "limit", maxSendEmailCallsPerTask)
		}
	}

	// A successful templated send is a summary email too (audit_email_last.go).
	o.noteTemplateEmailResult(toolName, succeeded && sendEmailSucceeded(resultText))

	// Remember which record each prepared_deal_id handle stands for, so a
	// two-step create ties to its declared deal_name (audit_email_last.go).
	o.recordPreparedDeal(rawInput, resultText, effectiveSucceeded)

	if isCriticalTool(toolName) {
		argsHash := hashString(rawInput)
		key := retryBudgetKey(toolName, argsHash)
		if o.criticalToolFailureAttempts == nil {
			o.criticalToolFailureAttempts = make(map[string]int)
		}

		madeProgress := false
		outcomes, ok := parseDealOutcomes(resultText)
		switch {
		case ok:
			newly, failed := o.recordDealOutcomes(toolName, rawInput, outcomes)
			madeProgress = newly > 0
			// A canary must be a SUCCESSFUL call: a transport error or an
			// isError response is no proof of the operation, even when its
			// body still carries a success row for the requested record.
			if succeeded {
				o.creditBatchCanary(toolName, rawInput, outcomes)
			}
			if newly > 0 {
				o.criticalExecutedCount++
				delete(o.criticalToolFailureAttempts, key)
				o.markPendingCriticalDone(toolName, rawInput)
				if len(o.pendingCriticalActions) == 0 {
					o.selfAuditRequested = true
				}
				// The level is the outcome's: Info when every record
				// succeeded, Warn when some failed (#2052).
				level := slog.LevelInfo
				if failed > 0 {
					level = slog.LevelWarn
				}
				o.log().Log(context.Background(), level, "Critical batch: discharged new records", "tool", toolName, "discharged", newly, "failed", failed)
			} else if failed > 0 {
				o.criticalToolFailureAttempts[key]++
				o.log().Error("Critical batch made no forward progress", "tool", toolName, "failed", failed, "attempt", o.criticalToolFailureAttempts[key], "max_attempts", maxAttemptsPerCriticalAction)
			}
		case failClosedDealOutcomes(rawInput, resultText):
			// A deal_ids batch without usable per-record results, or a
			// per-record results[] that failed validation: fail closed — no
			// discharge, no canary credit, counts against the retry budget.
			// Falling through to the single-call branch would credit the
			// input's records as done and clear the retry budget.
			o.criticalToolFailureAttempts[key]++
			o.log().Error("Critical batch returned malformed per-record results; treating as failed", "tool", toolName, "attempt", o.criticalToolFailureAttempts[key], "max_attempts", maxAttemptsPerCriticalAction)
			// A malformed result proves nothing about what was written: a
			// settleable create's unit is put back to unsettled (as in
			// cutlass), never settled by it (audit_email_last.go).
			o.noteCreateFailure(toolName, rawInput, resultText, argsHash, false)
		case effectiveSucceeded:
			// Single-call critical tool (no per-record results[]).
			madeProgress = true
			o.criticalExecutedCount++
			delete(o.criticalToolFailureAttempts, key)
			o.markPendingCriticalDone(toolName, rawInput)
			if len(o.pendingCriticalActions) == 0 {
				o.selfAuditRequested = true
			}
			o.log().Info("Critical action succeeded", "tool", toolName)
			o.creditSingleRecordCanary(toolName, rawInput)
			o.markCommittedExecuted(toolName, callDealID(rawInput), valuesDigestArg(rawInput), o.attemptIdentity(rawInput))
		default:
			// Ran but reported failure (transport-level, resp.IsError, or a
			// payload-level failure per mcpReportedFailure) → counts against
			// the per-(tool,args) retry budget and discharges NOTHING.
			o.criticalToolFailureAttempts[key]++
			o.log().Error("Critical action failed", "tool", toolName, "attempt_for_args", o.criticalToolFailureAttempts[key], "max_attempts", maxAttemptsPerCriticalAction)
			// A settleable create's definitive failure settles its unit for
			// the summary email; an ambiguous or transport-level one keeps (or
			// puts back) the unit unsettled.
			o.noteCreateFailure(toolName, rawInput, resultText, argsHash, succeeded)
		}

		// Consume the audit token only when no committed work remains. With no
		// commitments registered this matches legacy behavior (consume on the
		// first critical execution); with a batch audit it stays valid until
		// the last committed record is discharged, then auto-locks.
		if o.allCommitmentsExhausted() {
			o.auditConfirmed = false
		}
		// A critical call that made no progress yet spent the token (no
		// commitment holds it open) also forgets the last passed audit's
		// fingerprint. That fingerprint lets confirm_audit answer an identical
		// re-audit with "Audit already confirmed. Finish now" without granting
		// anything — but it was recorded when the token was granted, before
		// the call it unlocked ran. After such a failure the model re-audits
		// to retry, often with the same structured arguments; the shortcut
		// then neither re-granted the token nor let the retry through, and
		// told the model to finish with the action never done. Cleared here,
		// that re-audit takes the full path and grants the token again. While
		// a commitment keeps the token live the retry needs no re-audit, so
		// the fingerprint stays.
		if !madeProgress && !o.auditConfirmed {
			o.lastSuccessfulAuditFP = ""
		}
	}

	if toolName == toolNameTaskTracker {
		o.taskTrackerUsed = true
		o.latestTaskTracker = parseTaskTrackerSnapshot(resultText)
		if rendered := extractTaskTrackerRendered(resultText); rendered != "" {
			o.latestTaskTrackerRendered = rendered
		}
	}
}

// recordDealOutcomes discharges one commitment per SUCCEEDED record in outcomes,
// idempotently. dischargedDeals dedups by record id, so a resume that
// idempotently skips already-done records (reporting them success again) does
// NOT double-discharge — the outstanding count tracks only the records that
// still genuinely need work. Forward progress (>=1 newly discharged record)
// resets the retry budget; an attempt with failures and no new progress counts
// against it. This lets a partial batch resume to completion without wedging
// the budget on the unchanged full-batch args. Keyed by alias class (#1604)
// like the approvals below, so one record reported by either twin discharges
// exactly once. Callers must hold o.mu.
func (o *orchestrationState) recordDealOutcomes(toolName, rawInput string, outcomes []dealOutcome) (newly, failed int) {
	suffix := criticalAliasClassOf(criticalSuffixFor(toolName))
	done := o.dischargedDeals[suffix]
	if done == nil {
		done = make(map[string]bool)
		o.dischargedDeals[suffix] = done
	}
	// When the audit batch-bound an approved record set for this suffix, ONLY a
	// record in that set (or covered by a single-record commitment on a
	// non-batch call) may discharge a commitment. A success reported for an id
	// the audit never approved — a server results[] echoing an unexpected id,
	// or any future path that bypassed the input batch-binding gate — must NOT
	// discharge a DIFFERENT approved record's commitment (which would silently
	// mark an un-done approved record as complete and let the audit auto-lock
	// early). With no approved set (non-batch / legacy audit) behavior is
	// unchanged: discharge per succeeded record by suffix.
	//
	// The approved set is the alias-class UNION (#1604), so it is not enough on
	// its own: one audit may approve two disjoint batches, one per twin, and a
	// response to the first batch's call that reports a record of the SECOND
	// batch would discharge the second commitment though its action never ran.
	// A call that carried deal_ids may therefore discharge only the records it
	// named — the ones the input gate (checkBatchBinding + commitmentAuthorizes)
	// bound to this call's own declaration and digest.
	approved := o.approvedDealIDs[suffix]
	invoked, invokedBatch := batchDealIDs(rawInput)
	singleID := ""
	if !invokedBatch {
		singleID = callDealID(rawInput)
	}
	inCall := make(map[string]bool, len(invoked))
	for _, id := range invoked {
		inCall[id] = true
	}
	callDigest := valuesDigestArg(rawInput)
	for _, oc := range outcomes {
		id := strings.TrimSpace(oc.dealID)
		singleCanaryMatch := !invokedBatch && singleID != "" && id == singleID && o.hasSingleDealCommitment(toolName, id)
		if len(approved) > 0 && oc.success && !approved[id] && !singleCanaryMatch {
			o.log().Warn("Enforcement: ignoring batch result for an unapproved record id (not in the audit's approved set)", "record", oc.dealID, "tool", toolName)
			continue
		}
		if invokedBatch && oc.success && !inCall[id] {
			o.log().Warn("Enforcement: ignoring batch result for a record id not in this call's deal_ids", "record", oc.dealID, "tool", toolName)
			continue
		}
		if !invokedBatch && singleID != "" && oc.success && id != singleID {
			o.log().Warn("Enforcement: ignoring batch result for a record other than this call's record", "record", oc.dealID, "tool", toolName, "call_record", singleID)
			continue
		}
		switch {
		case oc.success && !done[dischargedDealKey(toolName, oc.dealID)]:
			done[dischargedDealKey(toolName, oc.dealID)] = true
			o.markCommittedExecuted(toolName, oc.dealID, callDigest, "")
			newly++
		case !oc.success:
			failed++
		}
	}
	return newly, failed
}

// maxTaskTrackerRenderedBytes bounds the plan rendering kept for the
// post-compaction re-announcement. The tracker output is small in practice
// (a summary line + one line per task); the cap only guards against a
// pathological plan flooding the compacted history it is meant to relieve.
const maxTaskTrackerRenderedBytes = 2048

// extractTaskTrackerRendered pulls the human-readable plan text out of a
// task_tracker result. Mirrors parseTaskTrackerSnapshot's tolerance: the clean
// shape is the tool's JSON envelope (`output` field), but a recorded result
// can stop being one clean JSON document (a truncation envelope) — then fall
// back to the raw text only when it visibly carries the tool's own
// rendering. Empty means "nothing usable".
func extractTaskTrackerRendered(result string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		return ""
	}
	if strings.HasPrefix(result, "{") {
		var structured struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal([]byte(result), &structured); err == nil {
			if out := strings.TrimSpace(structured.Output); strings.Contains(out, "Task List:") {
				return truncate(out, maxTaskTrackerRenderedBytes)
			}
			return ""
		}
	}
	if strings.Contains(result, "Task List:") {
		return truncate(result, maxTaskTrackerRenderedBytes)
	}
	return ""
}

// planStateForReannounce snapshots the tracker plan for the engine's
// post-compaction re-announcement: the bounded rendering plus whether open
// items remain. ok is false when the tracker was never seen, has no open
// items (a completed plan needs no rescue), or produced no usable rendering.
func (o *orchestrationState) planStateForReannounce() (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	snap := o.latestTaskTracker
	if !snap.Seen || (snap.Todo == 0 && snap.InProgress == 0) || o.latestTaskTrackerRendered == "" {
		return "", false
	}
	return o.latestTaskTrackerRendered, true
}

const maxSendEmailCallsPerTask = 3

// parseTaskTrackerSnapshot parses task_tracker output into a snapshot. Minimal
// form sufficient for the unified runtime: the tool's structured JSON, falling
// back to the human "Summary: N total (a todo, b in progress, c done)" line.
// The fallback is not decorative: a recorded result can legitimately stop
// being one clean JSON document — a result cut by the model-output boundary
// is recorded as a truncation envelope that only quotes the original's
// head/tail as a preview (policyRecordText). Returning Seen=false on that
// shape silently disabled the pending-work finish gate
// (checkFinishEnforcement), letting a run finish with open tasks. The Summary
// line survives it verbatim — it contains no JSON-escaped characters, and the
// tool renders it near the head of its output field — so scanning for it
// keeps the gate coupled to what the tool actually said (#1125). The P3
// native tool owns the richer line-level checkpoint summary.
func parseTaskTrackerSnapshot(result string) taskTrackerSnapshot {
	result = strings.TrimSpace(result)
	if result == "" {
		return taskTrackerSnapshot{}
	}
	if strings.HasPrefix(result, "{") {
		var structured struct {
			Output  string `json:"output"`
			Summary struct {
				Total      int `json:"total"`
				Todo       int `json:"todo"`
				InProgress int `json:"in_progress"`
				Done       int `json:"done"`
			} `json:"summary"`
		}
		if err := json.Unmarshal([]byte(result), &structured); err == nil {
			if structured.Summary.Total > 0 {
				return taskTrackerSnapshot{
					Seen:       true,
					Total:      structured.Summary.Total,
					Todo:       structured.Summary.Todo,
					InProgress: structured.Summary.InProgress,
					Done:       structured.Summary.Done,
				}
			}
			if strings.TrimSpace(structured.Output) != "" {
				return parseTaskTrackerSnapshot(structured.Output)
			}
		}
	}
	return parseTaskTrackerSummaryLine(result)
}

// taskTrackerSummaryLine matches the tracker tool's human summary rendering
// (internal/tools/task_tracker.go, viewTasks): the exact format is pinned by
// TestParseTaskTrackerSnapshot_RealToolOutputShapes, which builds its inputs
// from the real tool, so a format change there breaks the test instead of
// silently disabling the finish gate.
var taskTrackerSummaryLine = regexp.MustCompile(`Summary: (\d+) total \((\d+) todo, (\d+) in progress, (\d+) done\)`)

// parseTaskTrackerSummaryLine is parseTaskTrackerSnapshot's fallback for
// result shapes that are no longer one clean JSON document. Only called on
// task_tracker output, so a match is the tool's own summary, not user text.
func parseTaskTrackerSummaryLine(result string) taskTrackerSnapshot {
	m := taskTrackerSummaryLine.FindStringSubmatch(result)
	if m == nil {
		return taskTrackerSnapshot{}
	}
	total, err := strconv.Atoi(m[1])
	if err != nil || total <= 0 {
		// Zero tasks renders no Summary line today; keep the JSON path's
		// total>0 contract regardless so both parsers agree on Seen.
		return taskTrackerSnapshot{}
	}
	todo, _ := strconv.Atoi(m[2])
	inProgress, _ := strconv.Atoi(m[3])
	done, _ := strconv.Atoi(m[4])
	return taskTrackerSnapshot{
		Seen:       true,
		Total:      total,
		Todo:       todo,
		InProgress: inProgress,
		Done:       done,
	}
}

// awaitRecordResult marks a call whose admission wrote a record as waiting for
// its result (notifyRecordedCalls), when the sink can be told it
// (ActionResultRecorder). noteAdmissionRecord calls it. Callers hold o.mu.
func (o *orchestrationState) awaitRecordResult(call notifyRecordedCall) {
	if _, ok := o.approvalSink.(ActionResultRecorder); ok {
		o.notifyRecordedCalls = append(o.notifyRecordedCalls, call)
	}
}

// handOverRecordResult tells the record of a recorded call its result, as the
// policy reads it (classifyActionResult, ActionResultRecorder), for a call a
// gate recorded and marked as waiting (awaitRecordResult). The framing calls
// it with the call's id once the call has returned (recordPolicyToolResult),
// so the result reaches the record of that call and no other, even when
// another recorded call has the same tool and input. Two waiting entries for
// one call id, tool and input are the same call repeated whole, and their
// records say the same: the oldest is handed the first result. The recorder
// runs outside o.mu: it writes to the store.
func (o *orchestrationState) handOverRecordResult(toolName, toolCallID, rawInput, resultText string, succeeded bool) {
	if o == nil {
		return
	}
	call := notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID}
	o.mu.Lock()
	i := slices.Index(o.notifyRecordedCalls, call)
	if i >= 0 {
		o.notifyRecordedCalls = slices.Delete(o.notifyRecordedCalls, i, i+1)
	}
	sink := o.approvalSink
	o.mu.Unlock()
	if i < 0 {
		return
	}
	if rr, ok := sink.(ActionResultRecorder); ok {
		rr.RecordActionResult(toolName, toolCallID, rawInput, resultText, classifyActionResult(toolName, resultText, succeeded))
	}
}
