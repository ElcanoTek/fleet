package agentcore

import (
	"errors"
	"strings"
	"testing"
)

// supersedingStager stages a card and reports that it replaced older ones.
type supersedingStager struct {
	sentinelStager
	replaced map[string]int64
}

func (s supersedingStager) SupersededCount(toolCallID string) int64 { return s.replaced[toolCallID] }

// A card that replaced older pending cards for the same tool says so, so the
// agent never tells the user those cards are still waiting (live 2026-11-23:
// "All 4 RTB rule updates have been staged" when three had been superseded).
func TestCriticalGateNamesSupersededCards(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"update_rtb_rule"}})

	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(supersedingStager{sentinelStager: sentinelStager{ret: "appr-9"}, replaced: map[string]int64{"call-2": 3}})
	blocked, msg := o.checkCriticalToolApproval("mcp_mg_update_rtb_rule", "call-2", `{"deal_id":1}`, nil)
	if !blocked || !strings.Contains(msg, "approval_id=appr-9") {
		t.Fatalf("blocked=%v msg=%q, want the staged card", blocked, msg)
	}
	if !strings.Contains(msg, "REPLACED 3 older pending cards") || !strings.Contains(msg, "will NOT run") {
		t.Fatalf("msg = %q, want the superseded cards named", msg)
	}

	// Nothing replaced (or a stager that cannot tell): the message is unchanged.
	o2 := newOrchestrationState(NewLogSession())
	o2.setApprovalSink(supersedingStager{sentinelStager: sentinelStager{ret: "appr-10"}})
	if _, msg := o2.checkCriticalToolApproval("mcp_mg_update_rtb_rule", "call-3", `{}`, nil); strings.Contains(msg, "REPLACED") {
		t.Fatalf("msg = %q, want no superseded note", msg)
	}
	o3 := newOrchestrationState(NewLogSession())
	o3.setApprovalSink(sentinelStager{ret: "appr-11"})
	if _, msg := o3.checkCriticalToolApproval("mcp_mg_update_rtb_rule", "call-4", `{}`, nil); strings.Contains(msg, "REPLACED") {
		t.Fatalf("msg = %q, want no superseded note", msg)
	}
}

// batchStager records which staging entry point the gate used.
type batchStager struct {
	sentinelStager
	critical []string
	plain    []string
}

func (s *batchStager) Stage(toolName, _, _ string) (string, error) {
	s.plain = append(s.plain, toolName)
	return s.ret, nil
}

func (s *batchStager) StageCritical(toolName, _, _ string) (string, error) {
	s.critical = append(s.critical, toolName)
	return s.ret, nil
}

// The gate stages every critical call through StageCritical when the stager
// offers it, including a tool that is critical only because its MCP catalog
// entry says so (runCriticalTools, not a bundle suffix): the stager then keeps
// the turn's batch for it too (Codex P1 on #2231).
func TestCriticalGateStagesThroughStageCritical(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"update_rtb_rule"}})

	sink := &batchStager{sentinelStager: sentinelStager{ret: "appr-1"}}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)
	o.runCriticalTools = map[string]string{"mcp_custom_post_thing": "post_thing"}

	for _, tool := range []string{"mcp_mg_update_rtb_rule", "mcp_custom_post_thing"} {
		if blocked, msg := o.checkCriticalToolApproval(tool, "call-"+tool, `{}`, nil); !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("%s: blocked=%v msg=%q, want a staged card", tool, blocked, msg)
		}
	}
	if len(sink.plain) != 0 || len(sink.critical) != 2 {
		t.Fatalf("StageCritical=%v Stage=%v; want both critical calls through StageCritical", sink.critical, sink.plain)
	}
}

// fleet's own gated tools say so too when their card replaced older ones
// (from an earlier turn, or the same call earlier in this turn), so the model
// never tells the user a replaced card is still waiting.
func TestGatedToolsNameSupersededCards(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(o *orchestrationState, call string) (bool, string)
	}{
		{"bash", func(o *orchestrationState, call string) (bool, string) {
			return o.checkBashSafety("bash", call, `{"command":"git push origin main"}`, nil)
		}},
		{"playwright_browser", func(o *orchestrationState, call string) (bool, string) {
			return o.checkBrowserSafety("playwright_browser", call, `{"action":"run","url":"https://example.com","steps":[{"action":"click","selector":"#a"}]}`, nil)
		}},
		{"connector_studio", func(o *orchestrationState, call string) (bool, string) {
			return o.checkConnectorStudioSafety("connector_studio", call, `{"action":"probe_http","url":"https://example.com"}`, nil)
		}},
		{"chat_patrol", func(o *orchestrationState, call string) (bool, string) {
			return o.checkChatPatrolSafety("chat_patrol", call, `{"action":"create","name":"Daily","prompt":"Check","schedule":"0 9 * * *"}`, nil)
		}},
		{"manage_tasks", func(o *orchestrationState, call string) (bool, string) {
			return o.checkManageTasksSafety("manage_tasks", call, `{"action":"pause","task_ids":["t1"]}`)
		}},
		// send_email keeps superseding even within a turn, so it says so too.
		{"send_email", func(o *orchestrationState, call string) (bool, string) {
			return o.checkEmailSafety("mcp_sendgrid_send_email", call, `{"to":"a@example.com","subject":"Hi","content":"Hello `+call+`"}`, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOrchestrationState(NewLogSession())
			o.setApprovalSink(supersedingStager{sentinelStager: sentinelStager{ret: "appr-9"}, replaced: map[string]int64{"call-2": 2}})
			blocked, msg := tc.check(o, "call-2")
			if !blocked || !strings.Contains(msg, "approval_id=appr-9") {
				t.Fatalf("blocked=%v msg=%q, want the staged card", blocked, msg)
			}
			if !strings.Contains(msg, "REPLACED 2 older pending cards") || !strings.Contains(msg, "will NOT run") {
				t.Fatalf("msg = %q, want the superseded cards named", msg)
			}
			if _, msg := tc.check(o, "call-3"); strings.Contains(msg, "REPLACED") {
				t.Fatalf("msg = %q, want no note when nothing was replaced", msg)
			}
		})
	}
}

// replacingStager stages critical calls in order (ids from ids, or an error)
// and says which of this turn's cards each call replaced.
type replacingStager struct {
	sentinelStager
	ids      []string
	errs     map[string]error
	replaced map[string][]string
	n        int
}

func (s *replacingStager) StageCritical(_, call, _ string) (string, error) {
	if err := s.errs[call]; err != nil {
		return "", err
	}
	s.n++
	return s.ids[s.n-1], nil
}

func (s *replacingStager) ReplacedTurnCards(call string) []string { return s.replaced[call] }

// A card the same call replaced in this turn was rejected, so the gate forgets
// it: it no longer blocks another write to the same server under its id, and
// when the replacement card could not be created nothing blocks at all
// (Codex P2 on #2261).
func TestCriticalGateForgetsReplacedTurnCards(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"update_rtb_rule", "delete_rtb_rule"}})
	const update, del = "mcp_mg_update_rtb_rule", "mcp_mg_delete_rtb_rule"

	sink := &replacingStager{ids: []string{"a1", "a2"}, replaced: map[string][]string{"call-2": {"a1"}}}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)
	for _, call := range []string{"call-1", "call-2"} {
		if blocked, msg := o.checkCriticalToolApproval(update, call, `{"deal_id":1}`, nil); !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
			t.Fatalf("%s: blocked=%v msg=%q, want a staged card", call, blocked, msg)
		}
	}
	blocked, msg := o.checkCriticalToolApproval(del, "call-3", `{"deal_id":1}`, nil)
	if !blocked || !strings.Contains(msg, "APPROVAL_BLOCKED") || !strings.Contains(msg, "approval_id=a2") || strings.Contains(msg, "a1") {
		t.Fatalf("msg = %q, want the same-server write blocked by the live card a2, never the replaced a1", msg)
	}

	// The repeat replaced a1 but its own card failed: nothing is pending.
	failing := &replacingStager{ids: []string{"b1", "b3"}, errs: map[string]error{"call-2": errors.New("db down")}, replaced: map[string][]string{"call-2": {"b1"}}}
	o2 := newOrchestrationState(NewLogSession())
	o2.setApprovalSink(failing)
	if _, msg := o2.checkCriticalToolApproval(update, "call-1", `{"deal_id":1}`, nil); !strings.Contains(msg, "APPROVAL_REQUIRED") {
		t.Fatalf("msg = %q", msg)
	}
	if _, msg := o2.checkCriticalToolApproval(update, "call-2", `{"deal_id":1}`, nil); !strings.Contains(msg, "Could not stage") {
		t.Fatalf("msg = %q, want the staging failure", msg)
	}
	if _, msg := o2.checkCriticalToolApproval(del, "call-3", `{"deal_id":1}`, nil); strings.Contains(msg, "APPROVAL_BLOCKED") {
		t.Fatalf("msg = %q, want no block: the only card this turn staged was replaced", msg)
	}
}

// failingSupersedingStager superseded older cards and then failed to create
// the new one.
type failingSupersedingStager struct {
	sentinelStager
	replaced map[string]int64
}

func (s failingSupersedingStager) Stage(_, _, _ string) (string, error) {
	return "", errors.New("insert failed")
}

func (s failingSupersedingStager) SupersededCount(call string) int64 { return s.replaced[call] }

// When the new card could not be created after older ones were rejected, the
// failure message still says those cards are gone, so the model does not send
// the user to approve one that no longer exists (Codex P2 on #2261).
func TestStagingFailureNamesSupersededCards(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"update_rtb_rule"}})
	sink := failingSupersedingStager{replaced: map[string]int64{"call-1": 1}}
	for name, check := range map[string]func(o *orchestrationState) (bool, string){
		"critical": func(o *orchestrationState) (bool, string) {
			return o.checkCriticalToolApproval("mcp_mg_update_rtb_rule", "call-1", `{"deal_id":1}`, nil)
		},
		"bash": func(o *orchestrationState) (bool, string) {
			return o.checkBashSafety("bash", "call-1", `{"command":"git push origin main"}`, nil)
		},
		"connector_studio": func(o *orchestrationState) (bool, string) {
			return o.checkConnectorStudioSafety("connector_studio", "call-1", `{"action":"probe_http","url":"https://example.com"}`, nil)
		},
		"manage_tasks": func(o *orchestrationState) (bool, string) {
			return o.checkManageTasksSafety("manage_tasks", "call-1", `{"action":"pause","task_ids":["t1"]}`)
		},
	} {
		o := newOrchestrationState(NewLogSession())
		o.setApprovalSink(sink)
		blocked, msg := check(o)
		if !blocked || !strings.Contains(msg, "insert failed") || !strings.Contains(msg, "REPLACED 1 older pending card for") {
			t.Errorf("%s: blocked=%v msg=%q, want the failure and the replaced card named", name, blocked, msg)
		}
	}
}
