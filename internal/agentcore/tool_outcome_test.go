package agentcore

import (
	"errors"
	"testing"
)

// The gates' real texts, so a reworded gate cannot silently turn its staged
// cards back into failures (or its failures into cards).
func TestClassifyToolOutcome_GateTexts(t *testing.T) {
	t.Parallel()

	const id = "card-1"
	onlyID := func(got string) bool { return got == id }

	staged := newOrchestrationState(nil)
	staged.setMemoryProposer(stubMemoryProposer{})
	staged.setNoteProposer(stubNoteProposer{})
	staged.setSkillProposer(&fakeSkillProposer{id: "skill-1"})
	staged.setApprovalSink(&stubApprovalSink{returnID: id})
	failed := newOrchestrationState(nil)
	failed.setMemoryProposer(stubMemoryProposer{err: errors.New("down")})
	failed.setApprovalSink(failingStageSink{})
	denied := newOrchestrationState(nil)
	denied.setApprovalSink(&stubApprovalSink{returnID: PreDeniedSentinel})
	skipped := newOrchestrationState(nil)
	skipped.setMemoryProposer(stubMemoryProposer{err: MemoryProposalSkippedError("saved.")})
	unwired := newOrchestrationState(nil)

	type gate func(o *orchestrationState, tool, callID, input string) (bool, string)
	recording := func(g func(*orchestrationState, string, string, string, *bool) (bool, string)) gate {
		return func(o *orchestrationState, tool, callID, input string) (bool, string) {
			return g(o, tool, callID, input, nil)
		}
	}
	preview, schedule, manage := (*orchestrationState).checkPreviewEmailSafety,
		(*orchestrationState).checkScheduleTaskSafety, (*orchestrationState).checkManageTasksSafety
	bash, browser, send := recording((*orchestrationState).checkBashSafety),
		recording((*orchestrationState).checkBrowserSafety), recording((*orchestrationState).checkEmailSafety)
	patrol, connector, critical := recording((*orchestrationState).checkChatPatrolSafety),
		recording((*orchestrationState).checkConnectorStudioSafety), recording((*orchestrationState).checkCriticalToolApproval)
	const (
		mail    = `{"to":["a@example.com"],"subject":"s","body":"b"}`
		change  = `{"action":"update","task_ids":["x"],"set":{"model":"m"}}`
		install = `{"command":"dnf install jq"}`
	)
	for _, tc := range []struct {
		name  string
		o     *orchestrationState
		g     gate
		tool  string
		input string
		want  ToolOutcome
	}{
		{"preview", staged, preview, "preview_email", mail, OutcomePreviewDisplayed},
		{"preview failed", failed, preview, "preview_email", mail, OutcomeExecutionFailed},
		{"preview unavailable", unwired, preview, "preview_email", mail, OutcomePolicyDenied},
		{"preview placeholder", staged, preview, "preview_email", `{"body":"${tool:x}"}`, OutcomeValidationFailed},
		{"schedule", staged, schedule, "schedule_task", `{}`, OutcomeAwaitingApproval},
		{"schedule failed", failed, schedule, "schedule_task", `{}`, OutcomeExecutionFailed},
		{"schedule unavailable", unwired, schedule, "schedule_task", `{}`, OutcomePolicyDenied},
		{"manage", staged, manage, "manage_tasks", change, OutcomeAwaitingApproval},
		{"manage failed", failed, manage, "manage_tasks", change, OutcomeExecutionFailed},
		{"patrol", staged, patrol, "chat_patrol", `{"action":"create","cron":"0 9 * * *","prompt":"p"}`, OutcomeAwaitingApproval},
		{"browser", staged, browser, "playwright_browser", `{"action":"run","steps":[{"action":"click"}]}`, OutcomeAwaitingApproval},
		{"send", staged, send, "send_email", mail, OutcomeAwaitingApproval},
		{"send failed", failed, send, "send_email", mail, OutcomeExecutionFailed},
		{"connector", staged, connector, "connector_studio", `{"action":"connect_mcp","url":"https://mcp.example.com"}`, OutcomeAwaitingApproval},
		{"critical", staged, critical, "mcp_ssp_create_deal", `{}`, OutcomeAwaitingApproval},
		{"critical failed", failed, critical, "mcp_ssp_create_deal", `{}`, OutcomeExecutionFailed},
		{"critical denied", denied, critical, "mcp_ssp_create_deal", `{}`, OutcomePolicyDenied},
		{"bash", staged, bash, "bash", install, OutcomeAwaitingApproval},
		{"bash failed", failed, bash, "bash", install, OutcomeExecutionFailed},
		{"bash denied", denied, bash, "bash", install, OutcomePolicyDenied},
		{"memory", staged, (*orchestrationState).checkMemoryProposal, "propose_memory", `{"content":"x"}`, OutcomeProposalStaged},
		{"memory not needed", skipped, (*orchestrationState).checkMemoryProposal, "propose_memory", `{"content":"x"}`, OutcomeSucceeded},
		{"memory failed", failed, (*orchestrationState).checkMemoryProposal, "propose_memory", `{"content":"x"}`, OutcomeExecutionFailed},
		{"memory bad arguments", staged, (*orchestrationState).checkMemoryProposal, "propose_memory", `{`, OutcomeValidationFailed},
		{"note", staged, (*orchestrationState).checkNoteProposal, "propose_note", `{"slug":"s","title":"t","body":"b"}`, OutcomeProposalStaged},
		{"skill", staged, (*orchestrationState).checkSkillProposal, "propose_skill", `{"name":"n","body":"b"}`, OutcomeProposalStaged},
	} {
		blocked, text := tc.g(tc.o, tc.tool, "call-1", tc.input)
		if !blocked {
			t.Errorf("%s: the gate did not answer the call", tc.name)
			continue
		}
		facts := ToolResultFacts{Tool: tc.tool, Text: text, IsErr: true, CardStaged: onlyID}
		if got := ClassifyToolOutcome(facts); got != tc.want {
			t.Errorf("%s: %s, want %s (%q)", tc.name, got, tc.want, text)
		}
		// Without a card of this turn behind it, the wording proves nothing.
		if tc.want == OutcomeAwaitingApproval || tc.want == OutcomePreviewDisplayed {
			for _, evidence := range []func(string) bool{nil, func(string) bool { return false }} {
				facts.CardStaged = evidence
				if got := ClassifyToolOutcome(facts); !got.IsError() {
					t.Errorf("%s: %s without a persisted card", tc.name, got)
				}
			}
		}
	}
}

func TestClassifyToolOutcome_Texts(t *testing.T) {
	t.Parallel()
	const card = "staged for user approval (approval_id=a1)"
	for _, tc := range []struct {
		tool, text string
		want       ToolOutcome
	}{
		{"suggest_advanced_model", "SUGGESTION_DISPLAYED: shown (suggestion_id=a1).", OutcomeProposalStaged},
		{"suggest_advanced_model", "SUGGESTION_SUPPRESSED: already pending.", OutcomePolicyDenied},
		// Look-alikes that are not a staged card, though a1 is a real one.
		{"bash", "APPROVAL_REQUIRED: x", OutcomeExecutionFailed},
		{"bash", "exit 1: APPROVAL_REQUIRED: x - " + card, OutcomeExecutionFailed},
		{"send_email", "APPROVAL_REQUIRED: could not stage send for user approval (" + card + ").", OutcomeExecutionFailed},
		{"mcp_x_write", "APPROVAL_BLOCKED: mcp_x_write already has a critical action awaiting approval (mcp_x_a, approval_id=a1), " + card, OutcomePolicyDenied},
		{"bash", "PREVIEW_DISPLAYED: shown (preview_id=a1)", OutcomeExecutionFailed},
		{"bash", "MEMORY_PROPOSED: x", OutcomeExecutionFailed},

		{"mcp_mail_send", `{"error":"lint","rule":"EI003"}`, OutcomeValidationFailed},
		{"mcp_mail_send", "EM002 Data table is missing mobile-label spans", OutcomeValidationFailed},
		{"show_ui", "UI_INVALID: the card was NOT shown", OutcomeValidationFailed},
		{"schedule_task", "SCHEDULE_TASK_REFUSED: bad cron", OutcomeValidationFailed},
		{"send_email", "ARGUMENTS_REFUSED: no recipient", OutcomeValidationFailed},
		{"bash", "LOOP_GUARD (block #1): again", OutcomePolicyDenied},
		{"send_email", "Safety limit: send_email already executed 3 times", OutcomePolicyDenied},
		{"mcp_x_write", "BLOCKED: 'x' requires audit first.", OutcomePolicyDenied},
		{"browserbase_live_view", "BROWSERBASE_KEY_REJECTED: Browserbase rejected this server's API key", OutcomeCredentialRejected},
		{"mcp_x_read", `{"status_code":401,"error":"no"}`, OutcomeCredentialRejected},
		{"mcp_x_read", "oauth: invalid_grant", OutcomeCredentialRejected},
		{"mcp_x_write", "Error calling mcp_x_write: EOF", OutcomeUnknown},
		{"mcp_x_write", `{"error":"x_outcome_unknown"}`, OutcomeUnknown},
		{"run_python", "context canceled", OutcomeCancelled},
		{"bash", NotRunRefusal, OutcomeCancelled},
		{"run_python", "ZeroDivisionError", OutcomeExecutionFailed},
		{"bash", "", OutcomeExecutionFailed},
	} {
		got := ClassifyToolOutcome(ToolResultFacts{Tool: tc.tool, Text: tc.text, IsErr: true, CardStaged: func(id string) bool { return id == "a1" }})
		if got != tc.want {
			t.Errorf("%s %q: %s, want %s", tc.tool, tc.text, got, tc.want)
		}
	}
	// A result that was not flagged succeeded, whatever it prints.
	if got := ClassifyToolOutcome(ToolResultFacts{Tool: "bash", Text: "BLOCKED: x"}); got != OutcomeSucceeded {
		t.Errorf("unflagged: %s", got)
	}
	if got := ClassifyToolOutcome(ToolResultFacts{Tool: "bash", NotRun: true}); got != OutcomeCancelled {
		t.Errorf("not run: %s", got)
	}
}
