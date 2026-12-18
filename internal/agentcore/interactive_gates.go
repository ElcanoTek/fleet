package agentcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ElcanoTek/fleet/internal/cronzone"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Interactive-only native approval gates: risky bash, preview_email, and
// suggest_advanced_model. These mirror chat's agent-package orchestration gates
// (ported here so the unified InteractivePolicy enforces them through the SAME
// BeforeToolCall path as send_email / propose_memory). They are inert in
// scheduled mode (the ScheduledPolicy never calls them).
//
// The tool-name constants are inlined (not imported from internal/tools) to keep
// agentcore dependency-free of the driver tool package.

const (
	toolNameBash                 = "bash"
	toolNameRunPython            = "run_python"
	toolNamePlaywrightBrowser    = "playwright_browser"
	toolNameConnectorStudio      = "connector_studio"
	toolNamePreviewEmail         = "preview_email"
	toolNameSuggestAdvancedModel = "suggest_advanced_model"
	toolNameScheduleTask         = "schedule_task"
	toolNameManageTasks          = "manage_tasks"
)

// stagedCriticalApproval is one critical tool call this turn parked on an
// approval card. See orchestrationState.stagedCriticalApprovals for why the set
// is tracked rather than just counted.
type stagedCriticalApproval struct {
	tool       string
	approvalID string
}

// checkBashSafety stages risky bash commands (git push, system package-manager
// actions) for user approval. Non-risky bash passes through. Inert when no
// approval sink is wired (scheduled mode).
func (o *orchestrationState) checkBashSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != toolNameBash {
		return false, ""
	}
	risky, reason := classifyRiskyBash(rawInput)
	if !risky {
		return false, ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return false, ""
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	if err != nil {
		o.noteStageFailure("approval stage failed (bash)", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: %s. Could not stage for user approval (%v).%s", reason, err, supersededNote(o.approvalSink, toolCallID))
	}
	switch id {
	case PreApprovedSentinel, RecordedSentinel:
		// Session pre-approval or recorded autonomous action: run without a blocking card.
		o.noteAdmissionRecord(id, toolCallID)
		return false, ""
	case PreDeniedSentinel:
		return true, fmt.Sprintf("APPROVAL_DENIED: %s - the user pre-denied bash for this conversation (session policy). Do NOT retry.", reason)
	}
	return true, fmt.Sprintf("APPROVAL_REQUIRED: %s - staged for user approval (approval_id=%s). Do NOT retry. Summarize intent and wait for the user to click Approve.%s", reason, id, supersededNote(o.approvalSink, toolCallID))
}

// checkPythonSafety refuses git push attempts routed through run_python so the
// agent runs git push via bash (which stages a real user approval card). The
// kernel bootstrap in python_bridge.py enforces the same boundary at runtime
// for dynamically constructed subprocess/shell calls.
func (o *orchestrationState) checkPythonSafety(toolName, rawInput string) (bool, string) {
	if toolName != toolNameRunPython {
		return false, ""
	}
	if !IsGitPushPython(rawInput) {
		return false, ""
	}
	return true, "REFUSED: git push is disabled inside run_python; run git push via the bash tool so Fleet can stage an approval card."
}

// BrowserCallKind says what a playwright_browser or connector_studio browser
// call does. The approval gate stages the ones with mutating steps, and the
// approval card describes them by kind, so both read it from here.
type BrowserCallKind string

const (
	// BrowserCallStartSession opens a new live session at the call's url.
	BrowserCallStartSession BrowserCallKind = "start_session"
	// BrowserCallSessionSteps runs steps in the existing live session
	// session_id.
	BrowserCallSessionSteps BrowserCallKind = "session_steps"
	// BrowserCallOneShot runs steps in a new headless browser at the url.
	BrowserCallOneShot BrowserCallKind = "one_shot"
)

// ClassifyBrowserCall returns what a browser call with this action does, or
// "" when toolName/action is not a browser call. Actions are matched trimmed
// and case-insensitively, aliases included. sessionID decides between a
// one-shot run and steps in a live session for connector_studio's probe.
func ClassifyBrowserCall(toolName, action, sessionID string) BrowserCallKind {
	act := strings.ToLower(strings.TrimSpace(action))
	switch toolName {
	case toolNameConnectorStudio:
		switch act {
		case "probe_browser", "browser_probe", "inspect_browser", "playwright_probe":
			if strings.TrimSpace(sessionID) != "" {
				return BrowserCallSessionSteps
			}
			return BrowserCallOneShot
		case "start_copilot_session", "start_session", "copilot_session", "live_view", "live_browser", "open_live_browser":
			return BrowserCallStartSession
		}
	case toolNamePlaywrightBrowser:
		switch act {
		case "", "run", "probe", "navigate", "browse":
			return BrowserCallOneShot
		case "start_session", "copilot", "live", "open_session":
			return BrowserCallStartSession
		case "steps", "step", "run_steps", "act":
			return BrowserCallSessionSteps
		}
	}
	return ""
}

func classifyRiskyBrowser(toolName, rawInput string) (bool, string) {
	if toolName != toolNamePlaywrightBrowser && toolName != toolNameConnectorStudio {
		return false, ""
	}
	var payload struct {
		Action string `json:"action"`
		Steps  []struct {
			Action string `json:"action"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(rawInput), &payload); err != nil {
		return false, ""
	}
	if ClassifyBrowserCall(toolName, payload.Action, "") == "" {
		return false, ""
	}
	for _, st := range payload.Steps {
		switch strings.ToLower(strings.TrimSpace(st.Action)) {
		case "fill", "click", "press", "select":
			return true, fmt.Sprintf("%s contains mutating browser step %q", toolName, strings.ToLower(strings.TrimSpace(st.Action)))
		}
	}
	return false, ""
}

// checkBrowserSafety stages native playwright_browser and connector_studio calls
// that execute mutating browser steps (fill, click, press, select) for explicit
// user approval in interactive mode. Read-only browser calls (goto, wait_for,
// sleep, extract, snapshot) pass through un-gated.
func (o *orchestrationState) checkBrowserSafety(toolName, toolCallID, rawInput string) (bool, string) {
	risky, reason := classifyRiskyBrowser(toolName, rawInput)
	if !risky {
		return false, ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return false, ""
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	if refused := connectorStudioStageRefusal(toolName, err); refused != "" {
		return true, refused
	}
	if refused := playwrightBrowserStageRefusal(toolName, err); refused != "" {
		return true, refused
	}
	if err != nil {
		o.noteStageFailure("approval stage failed", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: %s. Could not stage for user approval (%v).%s", reason, err, supersededNote(o.approvalSink, toolCallID))
	}
	switch id {
	case PreApprovedSentinel, RecordedSentinel:
		o.noteAdmissionRecord(id, toolCallID)
		return false, ""
	case PreDeniedSentinel:
		return true, fmt.Sprintf("APPROVAL_DENIED: %s - the user pre-denied %s for this conversation (session policy). Do NOT retry.", reason, toolName)
	}
	return true, fmt.Sprintf("APPROVAL_REQUIRED: %s - staged for user approval (approval_id=%s). Do NOT retry. Summarize intent and wait for the user to click Approve.%s", reason, id, supersededNote(o.approvalSink, toolCallID))
}

// checkConnectorStudioSafety stages non-search connector_studio actions
// (connect_mcp, create_custom_connector, update_custom_connector, probe_http,
// test_custom_tool, and browser/copilot session actions not already handled by
// checkBrowserSafety) for explicit user approval even in Autonomous mode.
func (o *orchestrationState) checkConnectorStudioSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != toolNameConnectorStudio {
		return false, ""
	}
	if risky, _ := classifyRiskyBrowser(toolName, rawInput); risky {
		// Already evaluated by checkBrowserSafety immediately prior in BeforeToolCall.
		return false, ""
	}
	if !IsGatedConnectorStudioCall(rawInput) {
		return false, ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return false, ""
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	if refused := connectorStudioStageRefusal(toolName, err); refused != "" {
		return true, refused
	}
	if err != nil {
		o.noteStageFailure("approval stage failed (connector_studio)", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: connector_studio requires user approval. Could not stage (%v).%s", err, supersededNote(o.approvalSink, toolCallID))
	}
	switch id {
	case PreApprovedSentinel, RecordedSentinel:
		o.noteAdmissionRecord(id, toolCallID)
		return false, ""
	case PreDeniedSentinel:
		return true, "APPROVAL_DENIED: the user pre-denied connector_studio for this conversation (session policy). Do NOT retry."
	}
	return true, fmt.Sprintf("APPROVAL_REQUIRED: connector_studio action has been staged for explicit user approval (approval_id=%s). Do NOT retry. Summarize the connector action and wait for the user to click Approve.%s", id, supersededNote(o.approvalSink, toolCallID))
}

// connectorStudioStageRefusal is the tool result for a connector_studio call
// the stager refused before any card existed (StageRefusedError: a call the
// handler is certain to refuse, such as test_custom_tool for a tool that
// types or clicks), or "" for any other outcome and any other tool. Nothing
// waits on the user, so it must not read as APPROVAL_REQUIRED: the reason says
// what to do instead. A refusal that names its own Label (a save's test_call
// the stager refused, ADR-0124: ARGUMENTS_REFUSED) keeps it.
func connectorStudioStageRefusal(toolName string, err error) string {
	var refused *StageRefusedError
	if toolName != toolNameConnectorStudio || !errors.As(err, &refused) {
		return ""
	}
	return refused.label("CONNECTOR_STUDIO_REFUSED") + ": " + refused.Reason
}

// playwrightBrowserStageRefusal is connectorStudioStageRefusal for
// playwright_browser: a run the stager refused before any card existed (a
// credential the executor would not resolve for the run's site), reported as
// PLAYWRIGHT_BROWSER_REFUSED rather than APPROVAL_REQUIRED.
func playwrightBrowserStageRefusal(toolName string, err error) string {
	var refused *StageRefusedError
	if toolName != toolNamePlaywrightBrowser || !errors.As(err, &refused) {
		return ""
	}
	return refused.label("PLAYWRIGHT_BROWSER_REFUSED") + ": " + refused.Reason
}

// checkChatPatrolSafety stages chat_patrol 'create' and 'update' calls for
// explicit user approval so recurring patrol schedules and prompts cannot be
// installed or rewritten without human confirmation, even in Autonomous mode.
// Read and lifecycle actions ('list', 'pause', 'resume', 'cancel') pass through.
func (o *orchestrationState) checkChatPatrolSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != tools.ChatPatrolToolName {
		return false, ""
	}
	if !IsGatedChatPatrolCall(rawInput) {
		return false, ""
	}
	if hasUnresolvedToolPlaceholder(rawInput) {
		return true, "chat_patrol argument contains an unresolved ${tool:...} placeholder. The agent runtime does NOT substitute that syntax; paste the actual value into the tool arguments instead."
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return false, ""
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	var refused *StageRefusedError
	if errors.As(err, &refused) {
		return true, "CHAT_PATROL_REFUSED: " + refused.Reason
	}
	if err != nil {
		o.noteStageFailure("approval stage failed (chat_patrol)", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: could not stage chat_patrol for user approval (%v). Ask the user what to do.%s", err, supersededNote(o.approvalSink, toolCallID))
	}
	switch id {
	case PreApprovedSentinel, RecordedSentinel:
		o.noteAdmissionRecord(id, toolCallID)
		return false, ""
	case PreDeniedSentinel:
		return true, "APPROVAL_DENIED: the user pre-denied chat_patrol for this conversation (session policy). Do NOT retry."
	}
	return true, fmt.Sprintf("APPROVAL_REQUIRED: the patrol schedule change has been staged for explicit user approval (approval_id=%s). Do NOT retry. Summarize the patrol schedule and prompt you proposed and wait for the user to click Approve.%s", id, supersededNote(o.approvalSink, toolCallID))
}

// checkCriticalToolApproval stages bundle-declared critical tools (the
// manifest's agent_policy.critical_tools suffixes, e.g. SSP deal-creation and
// deal-mutation tools) for explicit user approval in INTERACTIVE mode. It is
// the interactive counterpart of the scheduled confirm_audit gate
// (checkCriticalTool): scheduled runs self-audit because no human is present;
// interactive turns have a human, so the same suffixes route through the
// approval-card UX that already gates send_email and risky bash. Without this
// gate a suffix a bundle marked critical would execute un-gated in chat —
// contradicting the manifest contract ("critical tools require audit gating
// before execution") and leaving agent_policy.critical_tool_timeouts dead for
// those tools.
//
// Exemptions keep single ownership of the tailored flows that run EARLIER in
// the interactive gate chain: outbound-email tools stay with checkEmailSafety
// (rate-limit + dedup + staging), and the natively-gated tool names keep their
// dedicated gates. Inert when no approval sink is wired (mirrors
// checkBashSafety: a transport with no approval UI cannot stage a card, and
// hard-blocking would brick those tools without offering a decision path).
func (o *orchestrationState) checkCriticalToolApproval(toolName, toolCallID, rawInput string) (bool, string) {
	hardBlocked := IsAutonomousHardBlocked(toolName, rawInput)
	if !o.isRunCriticalTool(toolName) && !AutonomousBlocked(toolName) && !hardBlocked {
		return false, ""
	}
	if isEmailSendTool(toolName) {
		return false, "" // checkEmailSafety owns send_email end-to-end
	}
	switch toolName {
	case toolNameBash, toolNamePlaywrightBrowser, toolNameConnectorStudio, tools.ChatPatrolToolName, toolNamePreviewEmail, toolNameScheduleTask, toolNameManageTasks, toolNameSuggestAdvancedModel:
		// Dedicated gates own these. manage_tasks: checkManageTasksSafety
		// stages every write itself, and a read-only show staged here would
		// reach an executor that (rightly) refuses to approve a show.
		return false, ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return false, ""
	}
	// Per-tool approval mode (#1153). `notify` runs the tool now and posts a
	// card recording what happened, for operations whose undo is cheap and
	// complete (never for hard-blocked or autonomous-blocked tools).
	if approvalPolicy, undoHint := ApprovalModeForTool(toolName); approvalPolicy == ApprovalModeNotify && !hardBlocked && !AutonomousBlocked(toolName) {
		if recorder, ok := o.approvalSink.(ActionRecorder); ok {
			err := recorder.RecordAction(toolName, toolCallID, rawInput, undoHint)
			if refused := stageRefusal(err); refused != "" {
				return true, refused
			}
			switch {
			case errors.Is(err, ErrRecordDeclined):
				// This call must be asked (an administrator's message, a
				// user-connected server, a session deny): stage it below, where
				// that rule is applied.
			case err != nil:
				// The run's end, not a failed record: nothing to fall back
				// to, since a card could not be staged either. The framing
				// answers the call as not run.
				if o.stageEndedWithRun("notify-mode record failed", toolName, toolCallID, err) {
					return true, NotRunRefusal
				}
				o.log().Warn("notify-mode record failed — falling back to a blocking approval", "tool", toolName, "err", err)
			default:
				o.noteAdmissionRecord(RecordedSentinel, toolCallID)
				// A tool in critical_tool_result_cards: its record waits for the
				// call's result, to show the outcome card it carries
				// (recordToolResult hands it over). Display only.
				if _, ok := o.approvalSink.(ActionResultRecorder); ok && ApprovalResultCard(toolName) {
					o.notifyRecordedCalls = append(o.notifyRecordedCalls, notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID})
				}
				return false, ""
			}
		} else {
			o.log().Warn("notify-mode configured but this transport cannot record actions — falling back to a blocking approval", "tool", toolName)
		}
	}
	if pending, ok := o.pendingApprovalOnSameServer(toolName); ok {
		return true, fmt.Sprintf(
			"APPROVAL_BLOCKED: %s already has a critical action awaiting the user's approval in this turn (%s, approval_id=%s), "+
				"and its arguments are frozen until the user clicks Approve. A second write staged now would be computed against "+
				"state that pending action is about to change, so it would land wrong or be rejected outright. Do NOT stage it and "+
				"do NOT look for another tool that does the same thing. Stop here, summarize what is waiting, and let the user approve it first.",
			toolName, pending.tool, pending.approvalID)
	}
	stage := o.approvalSink.Stage
	if batch, ok := o.approvalSink.(CriticalStager); ok {
		stage = batch.StageCritical
	}
	id, err := stage(toolName, toolCallID, rawInput)
	o.forgetReplacedCriticalCards(toolCallID)
	if refused := stageRefusal(err); refused != "" {
		return true, refused
	}
	if err != nil {
		o.noteStageFailure("approval stage failed", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: %s is a critical action. Could not stage it for user approval (%v). Ask the user what to do.%s", toolName, err, supersededNote(o.approvalSink, toolCallID))
	}
	switch id {
	case PreApprovedSentinel:
		// Session pre-approval (#300): run the tool without a card.
		return false, ""
	case RecordedSentinel:
		// Autonomous mode: recorded in chat.approvals with a receipt card; attach
		// the tool's outcome result_card once the call returns.
		o.noteAdmissionRecord(id, toolCallID)
		if _, ok := o.approvalSink.(ActionResultRecorder); ok && ApprovalResultCard(toolName) {
			o.notifyRecordedCalls = append(o.notifyRecordedCalls, notifyRecordedCall{tool: toolName, rawInput: rawInput, toolCallID: toolCallID})
		}
		return false, ""
	case PreDeniedSentinel:
		return true, fmt.Sprintf("APPROVAL_DENIED: the user pre-denied %s for this conversation (session policy). Do NOT retry; tell the user it was blocked by their own pre-approval setting.", toolName)
	}
	o.stagedCriticalApprovals = append(o.stagedCriticalApprovals, stagedCriticalApproval{tool: toolName, approvalID: id})
	// "Do NOT retry" was read by at least one production model as a rule about
	// this tool name only, so it went and staged a second, competing write
	// through a different tool. Name the loophole.
	return true, fmt.Sprintf(
		"APPROVAL_REQUIRED: %s is a critical action and has been staged for explicit user approval (approval_id=%s). "+
			"Do NOT retry, and do NOT attempt the same change through a different tool — every write you stage now is frozen "+
			"with the arguments it has and cannot see what this one does. Summarize what the action would do and wait for the "+
			"user to click Approve.%s", toolName, id, supersededNote(o.approvalSink, toolCallID))
}

// supersededNote tells the model that staging this card replaced older pending
// cards for the same tool (from an earlier turn, or the same call made earlier
// in this turn, or for send_email any earlier card): those were rejected and will
// not run, so the summary must not present them as waiting for the user.
// Caller holds o.mu.
func supersededNote(sink ApprovalStager, toolCallID string) string {
	reporter, ok := sink.(SupersedeReporter)
	if !ok {
		return ""
	}
	n := reporter.SupersededCount(toolCallID)
	if n <= 0 {
		return ""
	}
	if n == 1 {
		return " This call REPLACED 1 older pending card for this same tool (from an earlier turn, or from earlier in this turn): it was " +
			"rejected as superseded and will NOT run. Tell the user it is gone; never describe it as waiting for approval."
	}
	return fmt.Sprintf(" This call REPLACED %d older pending cards for this same tool (from an earlier turn, or from earlier in this turn): those were "+
		"rejected as superseded and will NOT run. Tell the user they are gone; never describe them as waiting for approval.", n)
}

// forgetReplacedCriticalCards drops from stagedCriticalApprovals the cards
// this turn staged that toolCallID's card replaced (TurnCardReplacer): they
// were rejected, so they must not block the next write or be named as
// waiting. Caller holds o.mu.
func (o *orchestrationState) forgetReplacedCriticalCards(toolCallID string) {
	replacer, ok := o.approvalSink.(TurnCardReplacer)
	if !ok {
		return
	}
	replaced := replacer.ReplacedTurnCards(toolCallID)
	if len(replaced) == 0 {
		return
	}
	kept := o.stagedCriticalApprovals[:0]
	for _, staged := range o.stagedCriticalApprovals {
		if !slices.Contains(replaced, staged.approvalID) {
			kept = append(kept, staged)
		}
	}
	o.stagedCriticalApprovals = kept
}

// pendingApprovalOnSameServer reports an already-staged critical action from the
// same MCP server (and client variant) as toolName, excluding toolName itself so
// batch flows over one tool keep working. Caller holds o.mu.
func (o *orchestrationState) pendingApprovalOnSameServer(toolName string) (stagedCriticalApproval, bool) {
	for _, staged := range o.stagedCriticalApprovals {
		if staged.tool == toolName {
			continue
		}
		if sameToolServer(staged.tool, toolName) {
			return staged, true
		}
	}
	return stagedCriticalApproval{}, false
}

// checkPreviewEmailSafety always stages a preview_email call for display (the
// approval card is the feature; the tool has no execution path).
func (o *orchestrationState) checkPreviewEmailSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != toolNamePreviewEmail {
		return false, ""
	}
	if hasUnresolvedToolPlaceholder(rawInput) {
		return true, "preview_email argument contains an unresolved ${tool:…} placeholder. The agent runtime does NOT substitute that syntax; paste the actual value into the tool arguments instead."
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return true, "PREVIEW_UNAVAILABLE: email preview is not enabled on this transport. Do NOT retry — describe the draft in your reply instead."
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	if err != nil {
		o.noteStageFailure("preview stage failed (preview_email)", toolName, toolCallID, err)
		return true, fmt.Sprintf("PREVIEW_FAILED: could not render preview for display (%v).", err)
	}
	return true, fmt.Sprintf(PreviewDisplayedPrefix+" the user is now viewing your draft in an inbox-style preview card (preview_id=%s). Nothing was sent and no approval is needed. The card has a Dismiss button ONLY — there is no Send button. Do NOT tell the user to \"click Send\" or \"approve\" the card. Instead, describe what you drafted in your reply and wait for the user's next instruction. If they want changes, revise and call preview_email again. If they say \"send it\", call mcp_sendgrid_send_email.", id)
}

// checkScheduleTaskSafety intercepts schedule_task (interactive, #239): it always
// stages the call for explicit user approval. Like preview_email, the tool has no
// execution path of its own — its Run is a guarded error and the actual
// orchestrator task creation happens in the approval-resolution handler when the
// user clicks Approve. Inert (unavailable, never an infinite stage loop) when no
// approval sink is wired; schedule_task is registered only in the interactive
// tool set, so the no-sink branch is a defensive backstop, not a normal path.
//
// Unlike send_email/bash, this gate does NOT handle the pre-approve/pre-deny
// session sentinels: the HTTP stager excludes handler-only tools from registry
// matching. Terminal session decisions instead resolve each real approval row.
// A sentinel would be meaningless here — the work runs handler-side, not in the
// tool's (error-only) Run.
func (o *orchestrationState) checkScheduleTaskSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != toolNameScheduleTask {
		return false, ""
	}
	if hasUnresolvedToolPlaceholder(rawInput) {
		return true, "schedule_task argument contains an unresolved ${tool:…} placeholder. The agent runtime does NOT substitute that syntax; paste the actual value into the tool arguments instead."
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return true, "SCHEDULE_TASK_UNAVAILABLE: creating scheduled tasks from chat requires an approval-enabled interactive session. Do NOT retry — tell the user to create the task from the Background tasks page instead."
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	var refused *StageRefusedError
	if errors.As(err, &refused) {
		return true, "SCHEDULE_TASK_REFUSED: " + refused.Reason
	}
	if err != nil {
		o.noteStageFailure("approval stage failed (schedule_task)", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: could not stage schedule_task for user approval (%v). Ask the user what to do.", err)
	}
	return true, fmt.Sprintf("APPROVAL_REQUIRED: the scheduled task has been staged for explicit user approval (approval_id=%s). Do NOT retry. Summarize the task you would create (name, what it does, when it runs) and wait for the user to click Approve.%s", id, scheduleTaskZoneNote(o.approvalSink, rawInput))
}

// scheduleTaskZoneNote tells the model which zone a staged recurring task's
// cron is read in (TaskZoneReporter), so its summary names it: "every day at
// 9:00" is a different moment in every zone, and the person may not be in the
// workspace's. It names the zone exactly when the card does (cronzone.Named):
// nothing for a one-time or immediate task (a moment, not a clock time), for
// an interval such as every 30 minutes (the same everywhere), for a cron with
// an inline CRON_TZ=/TZ= prefix (which names its own zone), or for a stager
// that does not know the zone.
func scheduleTaskZoneNote(sink ApprovalStager, rawInput string) string {
	reporter, ok := sink.(TaskZoneReporter)
	if !ok {
		return ""
	}
	var args struct {
		Cron string `json:"cron"`
	}
	_ = json.Unmarshal([]byte(rawInput), &args)
	zone := cronzone.Named(args.Cron, reporter.StagedTaskTimezone())
	if zone == "" {
		return ""
	}
	return fmt.Sprintf(" Its cron is read in the time zone %s, the zone the task is saved with (the card names it too): say that zone when you tell the user when it runs.", zone)
}

// checkManageTasksSafety intercepts manage_tasks (#1152), the sibling of
// schedule_task for tasks that already exist. Same shape and same reason: the
// tool has no execution path of its own, and the card the human reads IS the
// safety mechanism — one call can rewrite the schedule on a dozen jobs or stop
// a recurring one for good, and neither is something to discover afterwards.
//
// The one exception is action="show", which only reads: it passes through to
// the tool's Run, which serves nothing but that read (every other action there
// is a tripwire), so letting it by cannot let a write by. Without it the model
// had no way to see a stored prompt and rebuilt "slight adjustments" from its
// memory of the conversation, dropping whatever it did not remember.
func (o *orchestrationState) checkManageTasksSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != toolNameManageTasks {
		return false, ""
	}
	if hasUnresolvedToolPlaceholder(rawInput) {
		return true, "manage_tasks argument contains an unresolved ${tool:…} placeholder. The agent runtime does NOT substitute that syntax; paste the actual value into the tool arguments instead."
	}
	if tools.IsManageTasksShow(rawInput) {
		return false, ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return true, "MANAGE_TASKS_UNAVAILABLE: changing scheduled tasks from chat requires an approval-enabled interactive session. Do NOT retry — tell the user to edit the task on the Background tasks page instead."
	}
	id, err := o.approvalSink.Stage(toolName, toolCallID, rawInput)
	var refused *StageRefusedError
	if errors.As(err, &refused) {
		return true, "MANAGE_TASKS_REFUSED: " + refused.Reason
	}
	if err != nil {
		o.noteStageFailure("approval stage failed (manage_tasks)", toolName, toolCallID, err)
		return true, fmt.Sprintf("APPROVAL_REQUIRED: could not stage manage_tasks for user approval (%v). Ask the user what to do.%s", err, supersededNote(o.approvalSink, toolCallID))
	}
	return true, fmt.Sprintf("APPROVAL_REQUIRED: the change has been staged for explicit user approval (approval_id=%s). Do NOT retry. Say plainly which tasks you are about to change and what changes, then wait for the user to click Approve.%s", id, supersededNote(o.approvalSink, toolCallID))
}

// checkSuggestAdvancedSafety intercepts suggest_advanced_model — the staged
// approval card IS the feature (mirrors preview_email). The stager owns the
// per-conversation gate (already-on-advanced, prior-approved, cooldown).
func (o *orchestrationState) checkSuggestAdvancedSafety(toolName, toolCallID, rawInput string) (bool, string) {
	if toolName != toolNameSuggestAdvancedModel {
		return false, ""
	}
	var args struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		return true, "suggest_advanced_model: could not parse arguments. Pass {\"reason\": \"<one-line user-facing rationale>\"}."
	}
	args.Reason = strings.TrimSpace(args.Reason)
	if args.Reason == "" {
		return true, "suggest_advanced_model: reason is required and must be non-empty. Pass a one-line user-facing rationale."
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.approvalSink == nil {
		return true, "SUGGESTION_UNAVAILABLE: model-switch suggestions are not surfaced on this transport. Do NOT retry — proceed with the current model."
	}
	id, msg, err := o.approvalSink.StageSuggestion(args.Reason)
	if err != nil {
		o.noteStageFailure("suggestion stage failed", toolName, toolCallID, err)
		return true, fmt.Sprintf("SUGGESTION_FAILED: could not stage suggestion (%v).", err)
	}
	// id == "" means the gate suppressed the suggestion; msg explains why.
	_ = id
	return true, msg
}

// classifyRiskyBash returns (risky, reason) for a bash tool input. Reason is
// shown to the user in the approval card. Ported verbatim from chat's
// orchestration.go.
func classifyRiskyBash(rawInput string) (bool, string) {
	if IsGitPushBash(rawInput) {
		return true, "git push to a remote"
	}
	var args struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		return false, ""
	}
	c := strings.ToLower(args.Command)

	pkgOps := []string{
		"dnf install", "dnf remove", "dnf erase", "dnf update", "dnf upgrade",
		"dnf autoremove", "dnf downgrade", "dnf reinstall",
		"yum install", "yum remove", "yum update", "yum upgrade",
		"apt install", "apt remove", "apt upgrade", "apt full-upgrade",
		"apt-get install", "apt-get remove", "apt-get upgrade", "apt-get dist-upgrade",
		"pacman -s", "pacman -r", "pacman -u",
		"zypper install", "zypper remove", "zypper update",
		"snap install", "snap remove",
		"flatpak install", "flatpak uninstall",
	}
	for _, op := range pkgOps {
		if strings.Contains(c, op) {
			return true, "system package-manager action (" + op + ")"
		}
	}
	return false, ""
}

// stageRefusal is the tool result for a Stage error that refused the call's
// arguments before any card existed (StageRefusedError), or "" for any other
// outcome. Nothing waits on the user, so it must not read as APPROVAL_REQUIRED:
// the model is told what is wrong and can call again.
func stageRefusal(err error) string {
	var refused *StageRefusedError
	if errors.As(err, &refused) {
		return "ARGUMENTS_REFUSED: " + refused.Reason
	}
	return ""
}
