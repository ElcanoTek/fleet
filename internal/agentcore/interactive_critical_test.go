package agentcore

import (
	"fmt"
	"strings"
	"testing"
)

// stagerFake records Stage calls and returns a canned id, so the tests can
// assert what the interactive critical-tool gate stages without a real
// approvals table/SSE sink.
type stagerFake struct {
	staged []string
	ret    string // approval id or a Pre*Sentinel
	err    error
}

func (s *stagerFake) Stage(toolName, _, _ string) (string, error) {
	s.staged = append(s.staged, toolName)
	if s.err != nil {
		return "", s.err
	}
	if s.ret == "" {
		return "appr-1", nil
	}
	return s.ret, nil
}

func (s *stagerFake) StageSuggestion(string) (string, string, error) { return "", "", nil }

// TestInteractiveCriticalToolApproval pins the interactive counterpart of the
// scheduled confirm_audit gate: a bundle-declared critical suffix
// (agent_policy.critical_tools) routes through the approval-card UX before
// execution in interactive mode — staged, blocked with APPROVAL_REQUIRED, and
// honoring the session pre-approval sentinels — while non-critical tools and
// the tools owned by dedicated gates pass through untouched.
func TestInteractiveCriticalToolApproval(t *testing.T) {
	// Restore the package-wide fixture policy (TestMain) after the override.
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"create_deal"}})

	newPolicy := func(sink ApprovalStager) *InteractivePolicy {
		return NewInteractivePolicy(0, 0, sink, nil)
	}

	t.Run("critical MCP tool is staged and blocked", func(t *testing.T) {
		sink := &stagerFake{}
		p := newPolicy(sink)
		blocked, msg := p.BeforeToolCall("mcp_pubmatic_mcp_create_deal", "tc-1", `{"deal":"x"}`)
		if !blocked {
			t.Fatal("bundle-critical tool must be blocked pending approval")
		}
		if !strings.Contains(msg, "APPROVAL_REQUIRED") || !strings.Contains(msg, "appr-1") {
			t.Errorf("message should carry APPROVAL_REQUIRED + the approval id, got: %s", msg)
		}
		if len(sink.staged) != 1 || sink.staged[0] != "mcp_pubmatic_mcp_create_deal" {
			t.Errorf("staged = %v, want the critical tool", sink.staged)
		}
	})

	t.Run("account-variant tool name still matches the suffix", func(t *testing.T) {
		sink := &stagerFake{}
		p := newPolicy(sink)
		if blocked, _ := p.BeforeToolCall("mcp_pubmatic_mcp_acme_create_deal", "tc-2", `{}`); !blocked {
			t.Error("variant-registered critical tool must be gated too")
		}
	})

	t.Run("non-critical tool passes", func(t *testing.T) {
		sink := &stagerFake{}
		p := newPolicy(sink)
		if blocked, msg := p.BeforeToolCall("mcp_pubmatic_mcp_list_deals", "tc-3", `{}`); blocked {
			t.Errorf("non-critical tool must not be gated: %s", msg)
		}
		if len(sink.staged) != 0 {
			t.Errorf("nothing should be staged, got %v", sink.staged)
		}
	})

	t.Run("send_email stays owned by the email gate", func(t *testing.T) {
		sink := &stagerFake{}
		p := newPolicy(sink)
		blocked, msg := p.BeforeToolCall("mcp_sendgrid_send_email", "tc-4", `{"to":"a@b.c","content":"hi"}`)
		if !blocked {
			t.Fatal("send_email must still be staged (by checkEmailSafety)")
		}
		// One stage only — the critical gate must not double-stage it.
		if len(sink.staged) != 1 {
			t.Errorf("send_email staged %d times, want exactly 1 (email gate only): %v", len(sink.staged), sink.staged)
		}
		if !strings.Contains(msg, "send_email") {
			t.Errorf("unexpected message: %s", msg)
		}
	})

	t.Run("session pre-approval runs without a card", func(t *testing.T) {
		sink := &stagerFake{ret: PreApprovedSentinel}
		p := newPolicy(sink)
		if blocked, msg := p.BeforeToolCall("mcp_pubmatic_mcp_create_deal", "tc-5", `{}`); blocked {
			t.Errorf("pre-approved critical tool must run: %s", msg)
		}
	})

	t.Run("session pre-denial blocks without a card", func(t *testing.T) {
		sink := &stagerFake{ret: PreDeniedSentinel}
		p := newPolicy(sink)
		blocked, msg := p.BeforeToolCall("mcp_pubmatic_mcp_create_deal", "tc-6", `{}`)
		if !blocked || !strings.Contains(msg, "APPROVAL_DENIED") {
			t.Errorf("pre-denied critical tool must be blocked with APPROVAL_DENIED, got blocked=%v msg=%s", blocked, msg)
		}
	})

	t.Run("no approval sink is inert", func(t *testing.T) {
		p := newPolicy(nil)
		if blocked, msg := p.BeforeToolCall("mcp_pubmatic_mcp_create_deal", "tc-7", `{}`); blocked {
			t.Errorf("without a sink the gate mirrors checkBashSafety (inert): %s", msg)
		}
	})

	t.Run("base send_template_email suffix is gated", func(t *testing.T) {
		// send_template_email is a BASE critical suffix that is NOT matched by
		// isEmailSendTool — before this gate it executed un-staged interactively.
		sink := &stagerFake{}
		p := newPolicy(sink)
		if blocked, _ := p.BeforeToolCall("mcp_sendgrid_send_template_email", "tc-8", `{}`); !blocked {
			t.Error("send_template_email must be staged by the critical gate")
		}
		if len(sink.staged) != 1 {
			t.Errorf("expected exactly one stage, got %v", sink.staged)
		}
	})
}

// TestOneStagedWritePerServer pins the fix for a production data loss: an agent
// staged mcp_pages_patch_page for approval, read the "Do NOT retry" in the
// result as a rule about that tool name, rebuilt the same change as a full-file
// upload, and staged mcp_pages_deploy_page_upload for the SAME page. Both cards
// carried frozen arguments; the human approved both; the patch landed as version
// 145 and the upload — still carrying expected_version 143 from before the patch
// existed — was rejected as stale after every expensive step was already paid
// for. A second write to the same server must be refused at stage time.
func TestOneStagedWritePerServer(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{
		"patch_page", "deploy_page_upload", "create_datastream", "create_deal",
	}})

	t.Run("a different write on the same server is refused, not staged", func(t *testing.T) {
		sink := &stagerFake{}
		p := NewInteractivePolicy(0, 0, sink, nil)

		blocked, msg := p.BeforeToolCall("mcp_pages_patch_page", "tc-1", `{"slug":"energizer-weather-kpi"}`)
		if !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("first write should stage: blocked=%v msg=%s", blocked, msg)
		}
		// The message must close the loophole the model actually walked through.
		if !strings.Contains(msg, "different tool") {
			t.Errorf("staging message must forbid re-routing through another tool, got: %s", msg)
		}

		blocked, msg = p.BeforeToolCall("mcp_pages_deploy_page_upload", "tc-2", `{"expected_version":"143"}`)
		if !blocked {
			t.Fatal("a second competing write must be blocked")
		}
		if !strings.Contains(msg, "APPROVAL_BLOCKED") {
			t.Errorf("want APPROVAL_BLOCKED, got: %s", msg)
		}
		if !strings.Contains(msg, "mcp_pages_patch_page") || !strings.Contains(msg, "appr-1") {
			t.Errorf("message must name the pending action and its approval id, got: %s", msg)
		}
		if len(sink.staged) != 1 {
			t.Errorf("the second write must never reach the sink, staged = %v", sink.staged)
		}
	})

	t.Run("repeating the same tool stays allowed for batch flows", func(t *testing.T) {
		sink := &stagerFake{}
		p := NewInteractivePolicy(0, 0, sink, nil)
		p.BeforeToolCall("mcp_pubmatic_mcp_create_deal", "tc-1", `{"id":"1"}`)
		if blocked, msg := p.BeforeToolCall("mcp_pubmatic_mcp_create_deal", "tc-2", `{"id":"2"}`); !blocked ||
			!strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("N independent records on one tool must each stage: blocked=%v msg=%s", blocked, msg)
		}
		if len(sink.staged) != 2 {
			t.Errorf("both batch records should stage, got %v", sink.staged)
		}
	})

	t.Run("a write on a different server stays allowed", func(t *testing.T) {
		sink := &stagerFake{}
		p := NewInteractivePolicy(0, 0, sink, nil)
		p.BeforeToolCall("mcp_pages_patch_page", "tc-1", `{}`)
		if blocked, msg := p.BeforeToolCall("mcp_keel_create_datastream", "tc-2", `{}`); !blocked ||
			!strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("unrelated server must still stage: blocked=%v msg=%s", blocked, msg)
		}
		if len(sink.staged) != 2 {
			t.Errorf("staged = %v, want one per server", sink.staged)
		}
	})

	t.Run("pre-approved and pre-denied calls do not reserve the server", func(t *testing.T) {
		// Neither leaves a card pending, so neither can be overtaken by a later
		// write. Recording them would block legitimate follow-up work.
		for _, sentinel := range []string{PreApprovedSentinel, PreDeniedSentinel} {
			sink := &stagerFake{ret: sentinel}
			p := NewInteractivePolicy(0, 0, sink, nil)
			p.BeforeToolCall("mcp_pages_patch_page", "tc-1", `{}`)
			sink.ret = ""
			blocked, msg := p.BeforeToolCall("mcp_pages_deploy_page_upload", "tc-2", `{}`)
			if !blocked || strings.Contains(msg, "APPROVAL_BLOCKED") {
				t.Errorf("%s must not reserve the server, got blocked=%v msg=%s", sentinel, blocked, msg)
			}
		}
	})
}

// A stager that refuses the call's INPUT before any card exists (#1601: a
// malformed EXECUTION REQUIREMENTS prompt) is a refusal, not a staging failure:
// the gate must not tell the model to wait on or ask about an approval.
func TestTaskGatesReportAStageRefusalAsARefusal(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		check func(*orchestrationState, string, string, string) (bool, string)
		label string
	}{
		{"schedule_task", (*orchestrationState).checkScheduleTaskSafety, "SCHEDULE_TASK_REFUSED: "},
		{"manage_tasks", (*orchestrationState).checkManageTasksSafety, "MANAGE_TASKS_REFUSED: "},
	} {
		o := newOrchestrationState(nil)
		o.approvalSink = &stagerFake{err: fmt.Errorf("stage: %w", &StageRefusedError{Reason: "bad line. Nothing was staged for approval"})}
		blocked, msg := tc.check(o, tc.tool, "call-1", `{"prompt":"x"}`)
		if !blocked || !strings.HasPrefix(msg, tc.label) || !strings.Contains(msg, "Nothing was staged") {
			t.Fatalf("%s: blocked=%v msg=%q, want a %s refusal", tc.tool, blocked, msg, tc.label)
		}
		if strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("%s: a refused input was reported as awaiting approval: %q", tc.tool, msg)
		}
	}
}

// The same for a bundle critical tool whose arguments the stager refused (an
// `action` the MCP tool's schema does not list): the model is told what is
// wrong, not to wait on a card that does not exist or to ask the user.
func TestCriticalToolGateReportsAStageRefusalAsARefusal(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"patch_page"}})
	sink := &stagerFake{err: fmt.Errorf("stage: %w", &StageRefusedError{Reason: `"nope" is not a valid action. Nothing was staged for approval`})}
	p := NewInteractivePolicy(0, 0, sink, nil)
	blocked, msg := p.BeforeToolCall("mcp_pages_patch_page", "tc-1", `{"action":"nope"}`)
	if !blocked || !strings.HasPrefix(msg, "ARGUMENTS_REFUSED: ") || !strings.Contains(msg, "Nothing was staged") {
		t.Fatalf("blocked=%v msg=%q, want an ARGUMENTS_REFUSED refusal", blocked, msg)
	}
	if strings.Contains(msg, "APPROVAL_REQUIRED") || strings.Contains(msg, "Ask the user") {
		t.Fatalf("a refused input was reported as awaiting approval: %q", msg)
	}
	// Nothing is pending on the server, so a corrected call is not blocked
	// behind the refused one.
	sink.err = nil
	if blocked, msg := p.BeforeToolCall("mcp_pages_patch_page", "tc-2", `{}`); !blocked || strings.Contains(msg, "APPROVAL_BLOCKED") {
		t.Fatalf("the corrected call was blocked behind the refused one: blocked=%v msg=%q", blocked, msg)
	}
}

// And for connector_studio, through both gates that stage it: a call its
// handler is certain to refuse (test_custom_tool for a tool that clicks, a
// probe_browser with an unusable url) reaches the model as a refusal that
// says what to do, never as a card to wait on.
func TestConnectorStudioGatesReportAStageRefusalAsARefusal(t *testing.T) {
	reason := `test_custom_tool only runs read-only tools, and "login" is a mutating/critical tool, so it will not run here. Do not call test_custom_tool for it again: call mcp_acme_login directly; that call goes through its own approval check. Nothing was staged for approval and nothing ran.`
	for _, raw := range []string{
		`{"action":"test_custom_tool","name":"acme","tool_name":"login"}`,         // checkConnectorStudioSafety
		`{"action":"probe_browser","url":"ftp://x","steps":[{"action":"click"}]}`, // checkBrowserSafety
	} {
		sink := &stagerFake{err: fmt.Errorf("stage: %w", &StageRefusedError{Reason: reason})}
		p := NewInteractivePolicy(0, 0, sink, nil)
		blocked, msg := p.BeforeToolCall("connector_studio", "tc-1", raw)
		if !blocked || msg != "CONNECTOR_STUDIO_REFUSED: "+reason {
			t.Fatalf("%s: blocked=%v msg=%q, want the CONNECTOR_STUDIO_REFUSED refusal", raw, blocked, msg)
		}
		if len(sink.staged) != 1 {
			t.Fatalf("%s: staged %d times, want the one refused attempt", raw, len(sink.staged))
		}
		// A call the stager accepts still waits on its card.
		sink.err = nil
		if blocked, msg := p.BeforeToolCall("connector_studio", "tc-2", raw); !blocked || !strings.HasPrefix(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("%s: an accepted call did not stage: blocked=%v msg=%q", raw, blocked, msg)
		}
	}
	// Another tool's stage failure keeps its own wording.
	if got := connectorStudioStageRefusal("playwright_browser", &StageRefusedError{Reason: "x"}); got != "" {
		t.Fatalf("a playwright_browser refusal was worded as connector_studio's: %q", got)
	}
}

// And for playwright_browser, whose run the stager refuses when the executor
// would not resolve its credential for the run's site: a refusal that says
// what to do, under the tool's own label, never a card to wait on.
func TestPlaywrightBrowserGateReportsAStageRefusalAsARefusal(t *testing.T) {
	reason := `the vaulted secret from the "password" field is not authorized for host "https://x.example": a credential goes only to a site the user named in the same show_ui form or in a chat message after submitting it. Nothing was staged for approval and nothing ran.`
	raw := `{"url":"https://x.example/login","password_ref":"$secret:password","steps":[{"action":"fill","selector":"#pw","value":"{{PASSWORD}}"}]}`
	sink := &stagerFake{err: fmt.Errorf("stage: %w", &StageRefusedError{Reason: reason})}
	p := NewInteractivePolicy(0, 0, sink, nil)
	blocked, msg := p.BeforeToolCall("playwright_browser", "tc-1", raw)
	if !blocked || msg != "PLAYWRIGHT_BROWSER_REFUSED: "+reason {
		t.Fatalf("blocked=%v msg=%q, want the PLAYWRIGHT_BROWSER_REFUSED refusal", blocked, msg)
	}
	sink.err = nil
	if blocked, msg := p.BeforeToolCall("playwright_browser", "tc-2", raw); !blocked || !strings.HasPrefix(msg, "APPROVAL_REQUIRED") {
		t.Fatalf("an accepted run did not stage: blocked=%v msg=%q", blocked, msg)
	}
	if got := playwrightBrowserStageRefusal("connector_studio", &StageRefusedError{Reason: "x"}); got != "" {
		t.Fatalf("a connector_studio refusal was worded as playwright_browser's: %q", got)
	}
}

// And for an outbound email tool, which the email gate owns.
func TestEmailGateReportsAStageRefusalAsARefusal(t *testing.T) {
	o := newOrchestrationState(nil)
	o.approvalSink = &stagerFake{err: &StageRefusedError{Reason: `"loud" is not a valid priority. Nothing was staged for approval and nothing ran`}}
	blocked, msg := o.checkEmailSafety("mcp_sendgrid_send_email", "call-1", `{"to":"a@b.com","priority":"loud"}`, nil)
	if !blocked || !strings.HasPrefix(msg, "ARGUMENTS_REFUSED: ") {
		t.Fatalf("blocked=%v msg=%q, want an ARGUMENTS_REFUSED refusal", blocked, msg)
	}
	if strings.Contains(msg, "APPROVAL_REQUIRED") || strings.Contains(msg, "Ask the user") {
		t.Fatalf("a refused input was reported as awaiting approval: %q", msg)
	}
}

// manage_tasks action="show" only reads, so it runs without a card — the model
// has to be able to see a stored prompt before it edits one. Every write action
// still stages, through the full interactive policy, not just the one gate.
func TestManageTasksShowPassesTheGateAndWritesStillStage(t *testing.T) {
	sink := &stagerFake{}
	p := NewInteractivePolicy(0, 0, sink, nil)

	if blocked, msg := p.BeforeToolCall("manage_tasks", "tc-1", `{"action":"show","match":{"query":"daily email"}}`); blocked {
		t.Fatalf("show was blocked: %s", msg)
	}
	if len(sink.staged) != 0 {
		t.Fatalf("show staged a card: %v", sink.staged)
	}

	for i, raw := range []string{
		`{"action":"update","task_ids":["a"],"prompt_edits":[{"old":"x","new":"y"}]}`,
		`{"action":"update","task_ids":["a"],"prompt":"all new"}`,
		`{"action":"stop","task_ids":["a"]}`,
		`{"action":"show ","prompt":"smuggled"}`, // still show: Run refuses the change field; nothing can write
		`{not json`,
	} {
		blocked, msg := p.BeforeToolCall("manage_tasks", fmt.Sprintf("tc-w%d", i), raw)
		show := strings.Contains(raw, `"show `)
		if show {
			if blocked {
				t.Errorf("%s: blocked=%v msg=%q; a show goes to the tool, whose Run refuses the change field", raw, blocked, msg)
			}
			continue
		}
		if !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Errorf("%s: blocked=%v msg=%q, want it staged for approval", raw, blocked, msg)
		}
	}
	if len(sink.staged) != 4 {
		t.Fatalf("staged %d write calls, want 4: %v", len(sink.staged), sink.staged)
	}
}

// A bundle that lists manage_tasks (or a suffix it matches) as critical must
// not turn a read-only show into a generic card: the dedicated gate owns the
// tool, and it still stages every write.
func TestManageTasksShowIsNotStagedByABundleCriticalList(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"manage_tasks", "tasks"}})

	sink := &stagerFake{}
	p := NewInteractivePolicy(0, 0, sink, nil)
	if blocked, msg := p.BeforeToolCall("manage_tasks", "tc-1", `{"action":"show","task_ids":["a"]}`); blocked {
		t.Fatalf("show was blocked under a critical list: %s", msg)
	}
	if blocked, msg := p.BeforeToolCall("manage_tasks", "tc-2", `{"action":"update","task_ids":["a"],"prompt_append":"x"}`); !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
		t.Fatalf("update: blocked=%v msg=%q, want it staged", blocked, msg)
	}
	if len(sink.staged) != 1 {
		t.Fatalf("staged = %v, want exactly the update", sink.staged)
	}
}

// A save whose test_call the stager refused (ADR-0124), through either
// connector_studio gate, keeps the ARGUMENTS_REFUSED label the stager gives
// it: a refusal the model can fix, not a card to wait on.
func TestConnectorStudioGatesKeepATestCallRefusalsLabel(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		check       func(o *orchestrationState, tool, call, input string, recorded *bool) (bool, string)
	}{
		{"save", `{"action":"create_custom_connector","test_call":{"tool_name":"nope"}}`, (*orchestrationState).checkConnectorStudioSafety},
		{"browser", `{"action":"probe_browser","steps":[{"action":"click","selector":"#go"}],"test_call":{"tool_name":"nope"}}`, (*orchestrationState).checkBrowserSafety},
	} {
		o := newOrchestrationState(nil)
		o.approvalSink = &stagerFake{err: &StageRefusedError{Label: "ARGUMENTS_REFUSED", Reason: `test_call.tool_name "nope" is not one of the tools. Nothing was staged for approval and nothing ran`}}
		blocked, msg := tc.check(o, "connector_studio", "call-1", tc.input, nil)
		if !blocked || !strings.HasPrefix(msg, "ARGUMENTS_REFUSED: ") || !strings.Contains(msg, "Nothing was staged") {
			t.Fatalf("%s: blocked=%v msg=%q, want an ARGUMENTS_REFUSED refusal", tc.name, blocked, msg)
		}
		if strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("%s: a refused input was reported as awaiting approval: %q", tc.name, msg)
		}
	}
}
