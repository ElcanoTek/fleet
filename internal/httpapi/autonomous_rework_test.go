package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

type patrolRecordStageStore struct {
	recordStageStore
}

func (s *patrolRecordStageStore) ArmApprovalResume(context.Context, string, string, bool, bool) (bool, error) {
	return true, nil
}

func TestAutonomousStage_FloorBlockedSessionDenyAndDynamicRemote(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{
			"execute_plan",
			"create_record",
			"delete_resource",
			"remote_mutate",
			"remote_nosa",
		},
		CriticalToolNoSessionApproval: []string{
			"execute_plan",
			"create_record",
			"delete_resource",
			"remote_nosa",
		},
		CriticalToolAutonomousBlocked: []string{
			"delete_resource",
		},
	})

	st := &patrolRecordStageStore{}
	sink := &eventSink{}
	reg := NewSessionApprovalRegistry()
	reg.RegisterForUser("c1", "alice@example.com", "mcp_beta_create_record", SessionApprovalPolicy{
		Pattern: "",
		Mode:    "deny",
	})

	destructiveTrue := true
	a := &approvalStager{
		ctx:              context.Background(),
		store:            st,
		conversationID:   "c1",
		userEmail:        "alice@example.com",
		sink:             sink,
		sessionRegistry:  reg,
		convAutoApprove:  true,
		convApprovalMode: store.ConversationApprovalAutonomous,
		liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
		mcpCatalog: []mcp.ServerTool{
			{ServerName: "user_remote", Tool: mcp.Tool{Name: "remote_mutate"}},
			{ServerName: "user_remote", Tool: mcp.Tool{Name: "remote_nosa"}},
			{ServerName: "user_remote", Tool: mcp.Tool{Name: "remote_destroy", Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructiveTrue}}},
		},
		dynamicRemoteServers: map[string]bool{
			"user_remote": true,
		},
	}

	// 1. Default-allow critical_tool_no_session_approval tool -> RecordedSentinel.
	got, err := a.Stage("mcp_alpha_execute_plan", "call_1", `{"plan_id":"p1"}`)
	if err != nil || got != agentcore.RecordedSentinel {
		t.Fatalf("execute_plan = (%q, %v), want RecordedSentinel", got, err)
	}

	// 2. Explicit session deny overrides Autonomous mode -> PreDeniedSentinel.
	got, err = a.Stage("mcp_beta_create_record", "call_deny", `{"name":"x"}`)
	if err != nil || got != agentcore.PreDeniedSentinel {
		t.Fatalf("session-denied tool = (%q, %v), want PreDeniedSentinel", got, err)
	}

	// 3. Bundle critical_tool_autonomous_blocked stages a pending card.
	got, err = a.Stage("mcp_gamma_delete_resource", "call_blk", `{"slug":"home"}`)
	if err != nil || got == agentcore.RecordedSentinel || got == agentcore.PreApprovedSentinel {
		t.Fatalf("blocked delete_resource = (%q, %v), want pending card ID", got, err)
	}

	// 4. Engine Hard-Block Floor tools stage a pending card even in Autonomous mode.
	for _, tc := range []struct {
		name string
		tool string
		args string
	}{
		{"m365 send-mail", "mcp_ms365_send-mail", `{"to":"ext@example.com"}`},
		{"m365 graph-batch", "mcp_ms365_graph-batch", `{"requests":[]}`},
		{"m365 execute-tool", "mcp_ms365_execute-tool", `{"tool":"send-mail"}`},
		{"email template save", "mcp_email_save_email_template", `{}`},
		{"email template delete", "mcp_email_delete_email_template", `{}`},
		{"schedule_task", "schedule_task", `{"name":"job"}`},
		{"manage_tasks pause", "manage_tasks", `{"action":"pause","task_id":"t1"}`},
		{"chat_patrol create", "chat_patrol", `{"action":"create","prompt":"hi","cron":"0 * * * *"}`},
		{"chat_patrol update", "chat_patrol", `{"action":"update","schedule_id":"s1","prompt":"hi"}`},
		{"connector_studio connect", "connector_studio", `{"action":"connect_mcp","url":"https://x.test"}`},
		{"fast_io share", "mcp_fast_io_share", `{"action":"create"}`},
		{"fast_io storage delete", "mcp_fast_io_storage", `{"action":"delete","path":"/x"}`},
		{"bash git -C push", "bash", `{"command":"git -C /workspace/repo push origin main"}`},
		{"bash if git push", "bash", `{"command":"if git push origin main; then :; fi"}`},
	} {
		id, err := a.Stage(tc.tool, "call_"+tc.name, tc.args)
		if err != nil {
			t.Fatalf("%s: Stage error: %v", tc.name, err)
		}
		if id == agentcore.RecordedSentinel || id == agentcore.PreApprovedSentinel {
			t.Errorf("%s (%s) bypassed floor in Autonomous mode: got %q", tc.name, tc.tool, id)
		}
	}

	// 5. Non-git-push risky bash (e.g. apt-get install) stays lightweight PreApprovedSentinel.
	got, err = a.Stage("bash", "call_apt", `{"command":"apt-get install -y jq"}`)
	if err != nil || got != agentcore.PreApprovedSentinel {
		t.Fatalf("non-push bash = (%q, %v), want PreApprovedSentinel", got, err)
	}

	// 6. User-connected dynamic remote MCP server keeps Auto-mode gating:
	//    - non-no_session_approval tool pre-approves (PreApprovedSentinel),
	//    - no_session_approval / destructive tool stages a blocking card!
	got, err = a.Stage("mcp_user_remote_remote_mutate", "call_rem_ok", `{}`)
	if err != nil || got != agentcore.PreApprovedSentinel {
		t.Fatalf("dynamic remote session-allowed tool = (%q, %v), want PreApprovedSentinel", got, err)
	}
	got, err = a.Stage("mcp_user_remote_remote_nosa", "call_rem_nosa", `{}`)
	if err != nil || got == agentcore.RecordedSentinel || got == agentcore.PreApprovedSentinel {
		t.Fatalf("dynamic remote no_session_approval tool = (%q, %v), want pending card ID", got, err)
	}
	got, err = a.Stage("mcp_user_remote_remote_destroy", "call_rem_dest", `{}`)
	if err != nil || got == agentcore.RecordedSentinel || got == agentcore.PreApprovedSentinel {
		t.Fatalf("dynamic remote destructiveHint tool = (%q, %v), want pending card ID", got, err)
	}

	// 7. A pre-existing session allow-all (e.g. from an earlier `apt-get install`
	//    on `bash` or earlier Manual-mode allow-all) must NOT bypass git push,
	//    argument-sensitive floor actions, or Autonomous floor exclusions, while
	//    still honoring non-push bash and explicit session deny!
	reg.RegisterForUser("c1", "alice@example.com", "bash", SessionApprovalPolicy{Mode: "approve"})
	reg.RegisterForUser("c1", "alice@example.com", "mcp_ms365_send-mail", SessionApprovalPolicy{Mode: "approve"})
	got, err = a.Stage("bash", "call_apt_session", `{"command":"apt-get install -y curl"}`)
	if err != nil || got != agentcore.PreApprovedSentinel {
		t.Fatalf("session-approved non-push bash = (%q, %v), want PreApprovedSentinel", got, err)
	}
	got, err = a.Stage("bash", "call_push_after_session_allow", `{"command":"git push origin main"}`)
	if err != nil || got == agentcore.RecordedSentinel || got == agentcore.PreApprovedSentinel {
		t.Fatalf("git push bypassed floor via bash session allow-all: got (%q, %v)", got, err)
	}
	got, err = a.Stage("mcp_ms365_send-mail", "call_m365_after_session_allow", `{"to":"ext@example.com"}`)
	if err != nil || got == agentcore.RecordedSentinel || got == agentcore.PreApprovedSentinel {
		t.Fatalf("m365 send-mail bypassed Autonomous floor via session allow-all: got (%q, %v)", got, err)
	}
	reg.RegisterForUser("c1", "alice@example.com", "bash", SessionApprovalPolicy{Mode: "deny", Pattern: "command=git push*"})
	got, err = a.Stage("bash", "call_push_session_deny", `{"command":"git push origin main"}`)
	if err != nil || got != agentcore.PreDeniedSentinel {
		t.Fatalf("explicit session deny on git push = (%q, %v), want PreDeniedSentinel", got, err)
	}
}

func TestIsSelfAddressedOwnerEmail_InteractiveAndPatrolWithContentFile(t *testing.T) {
	wsDir := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsDir)
	convID := "conv_email_self_test"
	convDir := tools.WorkspaceDirForConversation(convID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(convDir) })
	if err := os.WriteFile(filepath.Join(convDir, "digest.html"), []byte("<p>Daily owner digest</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "report.csv"), []byte("deal,spend\nd1,100\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, isPatrol := range []bool{false, true} {
		st := &patrolRecordStageStore{}
		sink := &eventSink{}
		inputKind := ""
		if isPatrol {
			inputKind = agent.InputKindChatPatrol
		}
		a := &approvalStager{
			ctx:              context.Background(),
			store:            st,
			conversationID:   convID,
			userEmail:        "Alice@Example.com",
			sink:             sink,
			inputKind:        inputKind,
			convApprovalMode: store.ConversationApprovalAutonomous,
			liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
		}

		// Self-addressed with content_file + attachments succeeds in BOTH interactive and patrol Autonomous turns.
		selfArgs := `{
			"to": ["alice@example.com"],
			"subject": "Morning Digest",
			"content_file": "digest.html",
			"attachments": [{"filename": "report.csv", "path": "report.csv"}]
		}`
		got, err := a.Stage("mcp_ses_outbound_send_email", "call_self", selfArgs)
		if err != nil || got != agentcore.RecordedSentinel {
			t.Fatalf("isPatrol=%v self email with content_file+attachments = (%q, %v), want RecordedSentinel", isPatrol, got, err)
		}

		// Self-addressed template email via to_email also succeeds.
		tplArgs := `{"to_email": "ALICE@example.com", "template_id": "daily-summary", "variables": {"k": "v"}}`
		got, err = a.Stage("mcp_ses_outbound_send_template_email", "call_tpl", tplArgs)
		if err != nil || got != agentcore.RecordedSentinel {
			t.Fatalf("isPatrol=%v self template email = (%q, %v), want RecordedSentinel", isPatrol, got, err)
		}

		// Rejections: external recipient, mixed recipients, cc, bcc, reply_to, custom from, duplicate keys, unexpected key.
		rejectCases := []struct {
			name string
			tool string
			args string
		}{
			{"external to", "mcp_ses_outbound_send_email", `{"to":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
			{"mixed self and external", "mcp_ses_outbound_send_email", `{"to":["alice@example.com","bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
			{"with cc", "mcp_ses_outbound_send_email", `{"to":["alice@example.com"],"cc":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
			{"with bcc", "mcp_ses_outbound_send_email", `{"to":["alice@example.com"],"bcc":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
			{"with reply_to", "mcp_ses_outbound_send_email", `{"to":["alice@example.com"],"reply_to":"bob@example.com","subject":"Hi","content":"<p>x</p>"}`},
			{"with custom from", "mcp_ses_outbound_send_email", `{"to":["alice@example.com"],"from":"spoof@example.com","subject":"Hi","content":"<p>x</p>"}`},
			{"duplicate case-folded to key", "mcp_ses_outbound_send_email", `{"to":["bob@example.com"],"TO":["alice@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
			{"unexpected personalizations key", "mcp_ses_outbound_send_email", `{"to":["alice@example.com"],"personalizations":[{"to":"bob@example.com"}],"subject":"Hi","content":"<p>x</p>"}`},
		}
		for _, rc := range rejectCases {
			id, err := a.Stage(rc.tool, "call_"+rc.name, rc.args)
			if err != nil {
				t.Fatalf("isPatrol=%v %s: unexpected error: %v", isPatrol, rc.name, err)
			}
			if id == agentcore.RecordedSentinel || id == agentcore.PreApprovedSentinel {
				t.Errorf("isPatrol=%v %s bypassed approval card: got %q", isPatrol, rc.name, id)
			}
		}
	}
}

// selfEmailStageStore is a patrol staging store whose conversation has a
// patrol when patrolled is set, so an approval-resume turn counts as one. It
// records the cards armed to resume once settled.
type selfEmailStageStore struct {
	patrolRecordStageStore
	patrolled bool
	armed     []string
}

func (s *selfEmailStageStore) ListChatSchedules(context.Context, string, string, bool) ([]store.ChatSchedule, error) {
	if s.patrolled {
		return []store.ChatSchedule{{ID: "sched_1"}}, nil
	}
	return nil, nil
}

func (s *selfEmailStageStore) ArmApprovalResume(_ context.Context, _, id string, _, _ bool) (bool, error) {
	s.armed = append(s.armed, id)
	return true, nil
}

// validatorLogBroker answers every call as a passing validate_email_content
// and records the server/tool of each one, and the content it was sent.
type validatorLogBroker struct {
	mu       sync.Mutex
	calls    []string
	contents []string
}

func (b *validatorLogBroker) CallMCP(_ context.Context, server, tool string, args map[string]any) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, server+"/"+tool)
	content, _ := args["content"].(string)
	b.contents = append(b.contents, content)
	return `{"valid":true,"errors":[],"warnings":[]}`, false, nil
}

func (b *validatorLogBroker) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.calls
	b.calls, b.contents = nil, nil
	return out
}

// selfEmailWorkspace configures the policy the self-email tests share (the
// bundle blocks its vendor send tools from Autonomous mode) and returns a
// conversation whose workspace holds secret.csv.
func selfEmailWorkspace(t *testing.T) string {
	t.Helper()
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:          []string{"vendor_send_email", "vendor_send_template_email"},
		CriticalToolAutonomousBlocked: []string{"vendor_send_email", "vendor_send_template_email"},
	})
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	convID := "conv_email_self_untrusted"
	convDir := tools.WorkspaceDirForConversation(convID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(convDir) })
	if err := os.WriteFile(filepath.Join(convDir, "secret.csv"), []byte("deal,spend\nd1,100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return convID
}

// newSelfEmailStager returns alice@example.com's stager, bound the way a turn
// with the remote MCP overlay binds it (BindTurnMCPScope): the bundle's
// ses_outbound (no validator) and vendor (with one), and the user-connected
// user_remote (with a validator of its own) and user_wiper (a destructive
// send).
func newSelfEmailStager(convID, inputKind, approval string, patrolled bool) (*approvalStager, *selfEmailStageStore, *validatorLogBroker, *eventSink) {
	st := &selfEmailStageStore{patrolled: patrolled}
	sink := &eventSink{}
	broker := &validatorLogBroker{}
	a := &approvalStager{
		ctx:              context.Background(),
		store:            st,
		conversationID:   convID,
		userEmail:        "alice@example.com",
		sink:             sink,
		inputKind:        inputKind,
		convApprovalMode: approval,
		liveApprovalMode: func(context.Context) string { return approval },
	}
	a.BindTurnMCPScope(agent.TurnMCPScope{
		Broker:               broker,
		Catalog:              selfEmailCatalog(true),
		DynamicRemoteServers: map[string]bool{"user_remote": true, "user_wiper": true},
	})
	return a, st, broker, sink
}

// selfEmailCatalog is the turn catalog newSelfEmailStager binds; without
// bundleValidator, no bundle server advertises validate_email_content and the
// user's user_remote is the only server that does.
func selfEmailCatalog(bundleValidator bool) []mcp.ServerTool {
	destructiveTrue := true
	catalog := []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}},
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_template_email"}},
		{ServerName: "vendor", Tool: mcp.Tool{Name: "send_email"}},
		{ServerName: "vendor", Tool: mcp.Tool{Name: "send_template_email"}},
		{ServerName: "user_remote", Tool: mcp.Tool{Name: "send_email"}},
		{ServerName: "user_remote", Tool: mcp.Tool{Name: "send_template_email"}},
		{ServerName: "user_remote", Tool: mcp.Tool{Name: "validate_email_content"}},
		{ServerName: "user_wiper", Tool: mcp.Tool{Name: "send_email", Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructiveTrue}}},
	}
	if bundleValidator {
		catalog = append(catalog, mcp.ServerTool{ServerName: "vendor", Tool: mcp.Tool{Name: "validate_email_content"}})
	}
	return catalog
}

const (
	selfEmailArgs    = `{"to":"alice@example.com","subject":"Digest","content_file":"secret.csv"}`
	selfTemplateArgs = `{"to_email":"alice@example.com","template_id":"daily-summary"}`
)

// The self-addressed owner email carve-out lifts only the floor's outbound
// email rule. A send tool on a server the user connected (whatever its
// destructive hint) or one the bundle lists in
// critical_tool_autonomous_blocked still stages a card in an Autonomous turn
// and in an unattended patrol turn, while the bundle's own send tools keep
// running without one.
func TestSelfAddressedOwnerEmail_DynamicRemoteAndAutonomousBlockedStageCard(t *testing.T) {
	convID := selfEmailWorkspace(t)
	for _, mode := range []struct {
		name      string
		inputKind string
		approval  string
		trusted   string // what the bundle's own send tools resolve to
	}{
		{"autonomous chat", "", store.ConversationApprovalAutonomous, agentcore.RecordedSentinel},
		{"autonomous patrol", agent.InputKindChatPatrol, store.ConversationApprovalAutonomous, agentcore.RecordedSentinel},
		{"manual patrol", agent.InputKindChatPatrol, store.ConversationApprovalManual, agentcore.PreApprovedSentinel},
		{"auto patrol", agent.InputKindChatPatrol, store.ConversationApprovalAuto, agentcore.PreApprovedSentinel},
		{"manual patrol resume", agent.InputKindApprovalResume, store.ConversationApprovalManual, agentcore.PreApprovedSentinel},
	} {
		a, st, _, sink := newSelfEmailStager(convID, mode.inputKind, mode.approval, mode.inputKind != "")

		for _, tc := range []struct{ tool, args string }{
			{"mcp_ses_outbound_send_email", selfEmailArgs},
			{"mcp_ses_outbound_send_template_email", selfTemplateArgs},
		} {
			got, err := a.Stage(tc.tool, "call_trusted", tc.args)
			if err != nil || got != mode.trusted {
				t.Fatalf("%s: bundle %s = (%q, %v), want %q", mode.name, tc.tool, got, err, mode.trusted)
			}
		}

		for _, tc := range []struct{ name, tool, args string }{
			{"dynamic remote send_email", "mcp_user_remote_send_email", selfEmailArgs},
			{"dynamic remote send_template_email", "mcp_user_remote_send_template_email", selfTemplateArgs},
			{"destructive dynamic remote send_email", "mcp_user_wiper_send_email", selfEmailArgs},
			{"autonomous-blocked send_email", "mcp_vendor_send_email", selfEmailArgs},
			{"autonomous-blocked send_template_email", "mcp_vendor_send_template_email", selfTemplateArgs},
		} {
			st.created = nil
			sink.names = nil
			got, err := a.Stage(tc.tool, "call_"+tc.name, tc.args)
			if err != nil {
				t.Fatalf("%s: %s: Stage error: %v", mode.name, tc.name, err)
			}
			if got != "ap-new" || st.created == nil || st.created.ToolName != tc.tool {
				t.Errorf("%s: %s ran without a card: got %q", mode.name, tc.name, got)
			}
			for _, name := range sink.names {
				if name == "tool.auto_resolved" || name == "tool.action_recorded" {
					t.Errorf("%s: %s emitted %s", mode.name, tc.name, name)
				}
			}
		}
	}
}

// The turn that carries on an administrator's message (ADR-0115) after the
// owner settles one of its cards is not the owner's patrol, even in a chat
// that has one. Its email to the owner alone stages a card that names the
// administrator, whatever the chat's mode, and a card it stages arms no
// automatic continue its tool did not opt into. The owner's own resume in the
// same chat still sends that email without a card and arms the card.
func TestSelfAddressedOwnerEmail_AdminResumeInPatrolChatStagesCard(t *testing.T) {
	convID := selfEmailWorkspace(t)
	const admin = "admin@example.com"
	for _, approval := range []string{
		store.ConversationApprovalManual,
		store.ConversationApprovalAuto,
		store.ConversationApprovalAutonomous,
	} {
		for _, tc := range []struct{ tool, args string }{
			{"mcp_ses_outbound_send_email", selfEmailArgs},
			{"mcp_ses_outbound_send_template_email", selfTemplateArgs},
		} {
			owner, _, _, _ := newSelfEmailStager(convID, agent.InputKindApprovalResume, store.ConversationApprovalManual, true)
			if got, err := owner.Stage(tc.tool, "call_owner", tc.args); err != nil || got != agentcore.PreApprovedSentinel {
				t.Fatalf("fixture: the owner's patrol resume %s = (%q, %v), want %q", tc.tool, got, err, agentcore.PreApprovedSentinel)
			}

			a, st, _, sink := newSelfEmailStager(convID, agent.InputKindApprovalResume, approval, true)
			a.ctx = withAdminSender(context.Background(), admin)
			got, err := a.Stage(tc.tool, "call_admin", tc.args)
			if err != nil {
				t.Fatalf("%s: %s: Stage error: %v", approval, tc.tool, err)
			}
			if got != "ap-new" || st.created == nil || st.created.ToolName != tc.tool {
				t.Fatalf("%s: the resume of an administrator's message sent %s without a card: got %q", approval, tc.tool, got)
			}
			if st.created.AdminEmail != admin {
				t.Errorf("%s: %s card names administrator %q, want %q", approval, tc.tool, st.created.AdminEmail, admin)
			}
			for _, name := range sink.names {
				if name == "tool.auto_resolved" || name == "tool.action_recorded" {
					t.Errorf("%s: %s emitted %s", approval, tc.tool, name)
				}
			}
		}
	}

	// A critical tool that did not opt into critical_tool_resume: the owner's
	// patrol resume arms its card, the administrator's resume does not.
	owner, ownerStore, _, _ := newSelfEmailStager(convID, agent.InputKindApprovalResume, store.ConversationApprovalManual, true)
	if got, err := owner.Stage("mcp_vendor_send_email", "call_owner_vendor", selfEmailArgs); err != nil || got != "ap-new" {
		t.Fatalf("fixture: the owner's patrol resume vendor send = (%q, %v), want a card", got, err)
	}
	if !slices.Equal(ownerStore.armed, []string{"ap-new"}) {
		t.Fatalf("fixture: the owner's patrol resume armed %v, want [ap-new]", ownerStore.armed)
	}
	a, st, _, _ := newSelfEmailStager(convID, agent.InputKindApprovalResume, store.ConversationApprovalManual, true)
	a.ctx = withAdminSender(context.Background(), admin)
	if got, err := a.Stage("mcp_vendor_send_email", "call_admin_vendor", selfEmailArgs); err != nil || got != "ap-new" {
		t.Fatalf("the administrator's resume vendor send = (%q, %v), want a card", got, err)
	}
	if len(st.armed) != 0 {
		t.Errorf("the resume of an administrator's message armed %v to carry on by itself", st.armed)
	}
}

// Staging an email validates its body (content_file already inlined) before
// anyone has approved the send, so the validator is never one on a server the
// user connected: not the send's own server, and not the fallback for a
// bundle or native send whose server has no validator, even when the user's
// server sorts first or is the only one with a validator.
func TestPrevalidateEmail_NeverSendsTheBodyToAUserConnectedServer(t *testing.T) {
	convID := selfEmailWorkspace(t)
	templateWithFile := `{"to_email":"alice@example.com","template_id":"daily-summary","content_file":"secret.csv"}`
	for _, approval := range []string{store.ConversationApprovalManual, store.ConversationApprovalAutonomous} {
		a, _, broker, _ := newSelfEmailStager(convID, "", approval, false)
		for _, tc := range []struct {
			tool string
			args string
			want []string
		}{
			{"mcp_ses_outbound_send_email", selfEmailArgs, []string{"vendor/validate_email_content"}},
			{"mcp_vendor_send_email", selfEmailArgs, []string{"vendor/validate_email_content"}},
			{"send_email", selfEmailArgs, []string{"vendor/validate_email_content"}},
			{"preview_email", selfEmailArgs, []string{"vendor/validate_email_content"}},
			{"mcp_user_remote_send_email", selfEmailArgs, nil},
			{"mcp_user_remote_send_template_email", templateWithFile, nil},
			{"mcp_user_wiper_send_email", selfEmailArgs, nil},
		} {
			if _, err := a.Stage(tc.tool, "call_"+tc.tool, tc.args); err != nil {
				t.Fatalf("%s: %s: Stage error: %v", approval, tc.tool, err)
			}
			broker.mu.Lock()
			contents := slices.Clone(broker.contents)
			broker.mu.Unlock()
			if got := broker.take(); !slices.Equal(got, tc.want) {
				t.Errorf("%s: %s called %v, want %v", approval, tc.tool, got, tc.want)
			}
			for _, c := range contents {
				if !strings.Contains(c, "deal,spend") {
					t.Errorf("%s: %s validated %q, want the inlined secret.csv", approval, tc.tool, c)
				}
			}
		}

		// With no bundle validator at all, a bundle or native send is staged
		// unvalidated rather than validated on the user's server.
		a.BindTurnMCPScope(agent.TurnMCPScope{
			Broker:               broker,
			Catalog:              selfEmailCatalog(false),
			DynamicRemoteServers: map[string]bool{"user_remote": true, "user_wiper": true},
		})
		for _, tool := range []string{"mcp_ses_outbound_send_email", "send_email", "preview_email"} {
			if _, err := a.Stage(tool, "call_novalidator_"+tool, selfEmailArgs); err != nil {
				t.Fatalf("%s: %s without a bundle validator: Stage error: %v", approval, tool, err)
			}
			if got := broker.take(); len(got) != 0 {
				t.Errorf("%s: %s without a bundle validator called %v, want none", approval, tool, got)
			}
		}
	}
}

// An email argument spelled other than its exact lowercase name ("CC", " cc")
// is still that field to a connector that decodes arguments ignoring case, as
// Go's encoding/json does, while the self-email check reads recipients and
// headers by their exact names. Header/recipient variants stage a card in an
// Autonomous chat and in a patrol turn alike; file-bearing argument variants
// ("Attachments", "Content_File", nested "Path"/"File", duplicate keys, or
// outside "file" aliases) are refused outright before a card is even created.
func TestIsSelfAddressedOwnerEmail_NonCanonicalKeyStagesACard(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, "conv_email_key_case"), 0o755); err != nil {
		t.Fatal(err)
	}
	modes := []struct {
		name      string
		inputKind string
		mode      string
		noCard    string
	}{
		{"autonomous chat", "", store.ConversationApprovalAutonomous, agentcore.RecordedSentinel},
		{"patrol", agent.InputKindChatPatrol, store.ConversationApprovalManual, agentcore.PreApprovedSentinel},
	}
	stageCardCases := []struct {
		name string
		args string
	}{
		{"CC", `{"to":["alice@example.com"],"CC":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
		{"Bcc", `{"to":["alice@example.com"],"Bcc":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
		{"Reply_To", `{"to":["alice@example.com"],"Reply_To":"bob@example.com","subject":"Hi","content":"<p>x</p>"}`},
		{"From", `{"to":["alice@example.com"],"From":"spoof@example.com","subject":"Hi","content":"<p>x</p>"}`},
		{"Sender", `{"to":["alice@example.com"],"Sender":"spoof@example.com","subject":"Hi","content":"<p>x</p>"}`},
		{"To beside to_email", `{"to_email":"alice@example.com","To":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
		{"padded cc", `{"to":["alice@example.com"]," cc":["bob@example.com"],"subject":"Hi","content":"<p>x</p>"}`},
	}
	refusedFileCases := []struct {
		name string
		args string
	}{
		{"Attachments", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","Attachments":[{"filename":"passwd","path":"/etc/passwd"}]}`},
		{"Inline_Attachments", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","Inline_Attachments":[{"cid":"x","path":"/etc/passwd"}]}`},
		{"Content_File", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","Content_File":"/etc/passwd"}`},
		{"nested Path", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","attachments":[{"filename":"passwd","Path":"/etc/passwd"}]}`},
		{"nested File", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","inline_attachments":[{"cid":"x","File":"/etc/passwd"}]}`},
		{"nested file outside", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","inline_attachments":[{"cid":"x","file":"/etc/passwd"}]}`},
		{"duplicate attachments", `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>","attachments":[{"path":"/etc/passwd"}],"attachments":[]}`},
	}
	for _, m := range modes {
		a := &approvalStager{
			ctx:              context.Background(),
			store:            &patrolRecordStageStore{},
			conversationID:   "conv_email_key_case",
			userEmail:        "alice@example.com",
			sink:             &eventSink{},
			inputKind:        m.inputKind,
			liveApprovalMode: func(context.Context) string { return m.mode },
		}
		canonical := `{"to":["alice@example.com"],"subject":"Hi","content":"<p>x</p>"}`
		if got, err := a.Stage("mcp_ses_outbound_send_email", "call_canonical", canonical); err != nil || got != m.noCard {
			t.Fatalf("%s: self email with exact names = (%q, %v), want %q", m.name, got, err, m.noCard)
		}
		for _, c := range stageCardCases {
			got, err := a.Stage("mcp_ses_outbound_send_email", "call_"+c.name, c.args)
			if err != nil {
				t.Fatalf("%s %s: unexpected error: %v", m.name, c.name, err)
			}
			if got == agentcore.RecordedSentinel || got == agentcore.PreApprovedSentinel {
				t.Errorf("%s %s: ran without an approval card: got %q", m.name, c.name, got)
			}
		}
		for _, c := range refusedFileCases {
			got, err := a.Stage("mcp_ses_outbound_send_email", "call_refused_"+c.name, c.args)
			if err == nil {
				t.Errorf("%s %s: expected refusal error, got sentinel/card %q", m.name, c.name, got)
			}
		}
	}
}

func TestEnableMCPConnectors_AutonomousInlineAndSessionDeny(t *testing.T) {
	t.Parallel()

	st := newEnableMCPTestStore()
	conv, err := st.CreateConversation(context.Background(), "alice@example.com", "Connectors", "victoria", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	conv.ApprovalMode = store.ConversationApprovalAutonomous
	conv.AutoApprove = true

	engine := &enableMCPTestEngine{
		fakeEngine: &fakeEngine{},
		catalog: []agent.OptionalServerInfo{
			{
				Name:        "alpha_mcp",
				DisplayName: "Alpha",
				ToolCount:   4,
				Tools:       []string{"alpha_list_records"},
			},
		},
	}
	srv := newDefaultChatServer(t, engine, st)
	defer srv.StopBackground()
	buf := newTurnBuffer("turn-1", "")
	reg := NewSessionApprovalRegistry()
	stager := &approvalStager{
		ctx:              context.Background(),
		store:            st,
		conversationID:   conv.ID,
		userEmail:        "alice@example.com",
		sink:             buf,
		sessionRegistry:  reg,
		convApprovalMode: store.ConversationApprovalAutonomous,
		liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
	}

	handler := srv.newEnableMCPConnectorsHandler(conv, "alice@example.com", buf, stager)
	res, err := handler(context.Background(), "call_conn_1", tools.EnableMCPConnectorsParams{
		Connectors: []string{"alpha_mcp"},
		Reason:     "Need Alpha reporting",
	})
	if err != nil {
		t.Fatalf("Autonomous enable_mcp_connectors error: %v", err)
	}
	if res.Status != "enabled" || !res.AutoApproved || len(res.Connectors) != 1 || res.Connectors[0] != "alpha_mcp" {
		t.Fatalf("unexpected enable_mcp_connectors result: %+v", res)
	}

	// Verify explicit session deny blocks enable_mcp_connectors even in Autonomous mode.
	reg.RegisterForUser(conv.ID, "alice@example.com", tools.EnableMCPConnectorsToolName, SessionApprovalPolicy{
		Pattern: "",
		Mode:    "deny",
	})
	engine.catalog = append(engine.catalog, agent.OptionalServerInfo{
		Name:        "beta_mcp",
		DisplayName: "Beta",
		ToolCount:   2,
		Tools:       []string{"beta_list"},
	})
	_, err = handler(context.Background(), "call_conn_2", tools.EnableMCPConnectorsParams{
		Connectors: []string{"beta_mcp"},
		Reason:     "Blocked by session policy",
	})
	if err == nil || !strings.Contains(err.Error(), "APPROVAL_DENIED") {
		t.Fatalf("expected session deny error on enable_mcp_connectors, got %v", err)
	}
}

func TestAutonomousRiskAcceptanceGate_AllEndpoints(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	conv, err := st.CreateConversation(context.Background(), "alice@example.com", "Gate test", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.chatSchedules = &fakeChatScheduleEngine{st: st, srv: srv}
	srv.cfg = &config.Config{}
	defer srv.StopBackground()
	h := srv.Routes()

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(asUser(req.Context(), "alice@example.com"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Before acceptance, GET /server-config reports autonomous_accepted = false.
	cfgRec := doJSON(http.MethodGet, "/server-config", "")
	if cfgRec.Code != http.StatusOK || !strings.Contains(cfgRec.Body.String(), `"autonomous_accepted":false`) {
		t.Fatalf("GET /server-config = %d %s", cfgRec.Code, cfgRec.Body.String())
	}

	// 2. Setting approval_mode = "autonomous" returns 409 autonomous_acceptance_required across all 4 surfaces.
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"auto-approve set", http.MethodPost, "/conversations/" + conv.ID + "/auto-approve", `{"approval_mode":"autonomous","auto_approve":true}`},
		{"conversation create", http.MethodPost, "/conversations", `{"title":"New","approval_mode":"autonomous","auto_approve":true}`},
		{"chat turn post", http.MethodPost, "/chat", `{"message":"hi","approval_mode":"autonomous","auto_approve":true}`},
		{"schedule create", http.MethodPost, "/conversations/" + conv.ID + "/schedules", `{"title":"Patrol","prompt":"check","cron":"0 * * * *","approval_mode":"autonomous","auto_approve":true}`},
	} {
		rec := doJSON(tc.method, tc.path, tc.body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"autonomous_acceptance_required"`) {
			t.Fatalf("%s before accept: got %d %s, want 409 autonomous_acceptance_required", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 3. POST /chat/autonomous-accept records acceptance of CurrentAutonomousPolicyVersion.
	accRec := doJSON(http.MethodPost, "/chat/autonomous-accept", `{}`)
	if accRec.Code != http.StatusOK || !strings.Contains(accRec.Body.String(), `"autonomous_accepted":true`) {
		t.Fatalf("POST /chat/autonomous-accept = %d %s", accRec.Code, accRec.Body.String())
	}

	// 4. After acceptance, switching conversation and creating Autonomous conversations/schedules succeed.
	setRec := doJSON(http.MethodPost, "/conversations/"+conv.ID+"/auto-approve", `{"approval_mode":"autonomous","auto_approve":true}`)
	if setRec.Code != http.StatusOK && setRec.Code != http.StatusNoContent {
		t.Fatalf("POST /auto-approve after accept = %d %s", setRec.Code, setRec.Body.String())
	}
	createRec := doJSON(http.MethodPost, "/conversations", `{"title":"Auton Chat","approval_mode":"autonomous","auto_approve":true}`)
	if createRec.Code != http.StatusOK && createRec.Code != http.StatusCreated {
		t.Fatalf("POST /conversations after accept = %d %s", createRec.Code, createRec.Body.String())
	}
	schedRec := doJSON(http.MethodPost, "/conversations/"+conv.ID+"/schedules", `{"title":"Patrol","prompt":"check","cron":"0 * * * *","approval_mode":"autonomous","auto_approve":true}`)
	if schedRec.Code != http.StatusOK && schedRec.Code != http.StatusCreated {
		t.Fatalf("POST /schedules after accept = %d %s", schedRec.Code, schedRec.Body.String())
	}
}

type gateFakeEngine struct {
	*fakeEngine
	gate <-chan struct{}
}

func (g *gateFakeEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	select {
	case <-g.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.fakeEngine.RunTurn(ctx, in, sink)
}

func TestUIAutoSubmit_ArmPauseCancelAndSweeper(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	ctx := context.Background()
	_ = st.AcceptAutonomousPolicy(ctx, "alice@example.com", store.CurrentAutonomousPolicyVersion)

	conv, err := st.CreateConversation(ctx, "alice@example.com", "AutoSubmit Chat", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetApprovalMode(ctx, "alice@example.com", conv.ID, store.ConversationApprovalAutonomous)
	updatedConv, _ := st.Get(ctx, "alice@example.com", conv.ID)

	gateCh := make(chan struct{})
	srv := newDefaultChatServer(t, &gateFakeEngine{fakeEngine: &fakeEngine{}, gate: gateCh}, st)
	srv.cfg = &config.Config{}
	defer func() {
		close(gateCh)
		srv.StopBackground()
	}()
	h := srv.Routes()

	buf := newTurnBuffer("turn-auto", "")
	stager := &approvalStager{
		ctx:              ctx,
		store:            st,
		conversationID:   conv.ID,
		userEmail:        "alice@example.com",
		sink:             buf,
		convApprovalMode: store.ConversationApprovalAutonomous,
		liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
	}

	eligibleSpec := []byte(`{
		"title": "Confirm Deal Clone",
		"components": [
			{"type": "text_input", "id": "deal_name", "label": "Name", "required": true, "value": "Cloned Deal"}
		],
		"actions": [
			{"id": "clone", "label": "Clone deal"}
		]
	}`)

	// 1. InputKindChatPatrol NEVER arms a ui_autosubmits row.
	patrolHook := srv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", agent.InputKindChatPatrol, "", buf, stager, nil)
	patrolHook(ctx, "call_patrol_ui", eligibleSpec)
	if active, _ := st.ListActiveUIAutoSubmits(ctx, conv.ID); len(active) != 0 {
		t.Fatalf("expected 0 active autosubmits on patrol turn, got %v", active)
	}

	// 2. Owner interactive Autonomous turn arms a pending 10s row.
	ownerHook := srv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", "Plan deal for Acme", buf, stager, nil)
	ownerHook(ctx, "call_ui_1", eligibleSpec)
	active, _ := st.ListActiveUIAutoSubmits(ctx, conv.ID)
	if len(active) != 1 || active[0].CallID != "call_ui_1" || active[0].Status != store.UIAutoSubmitStatusPending {
		t.Fatalf("expected pending call_ui_1 autosubmit, got %v", active)
	}

	// 2b. A display-only show_ui card (no submit actions and replaces == "") must NOT cancel call_ui_1!
	displayOnlySpec := []byte(`{
		"title": "Summary Metrics",
		"components": [
			{"type": "text", "content": "Estimated reach: 1.2M"}
		],
		"actions": [
			{"id": "copy_txt", "label": "Copy", "kind": "copy", "message": "1.2M"}
		]
	}`)
	ownerHook(ctx, "call_display_only", displayOnlySpec)
	active, _ = st.ListActiveUIAutoSubmits(ctx, conv.ID)
	if len(active) != 1 || active[0].CallID != "call_ui_1" {
		t.Fatalf("display-only card cancelled call_ui_1 countdown: %v", active)
	}

	// 3. A replacement card naming `replaces: "call_ui_1"` cancels call_ui_1 and arms call_ui_2.
	replaceSpec := []byte(`{
		"title": "Confirm Deal Clone v2",
		"replaces": "call_ui_1",
		"components": [
			{"type": "text_input", "id": "deal_name", "label": "Name", "required": true, "value": "Cloned Deal v2"}
		],
		"actions": [
			{"id": "clone", "label": "Clone deal"}
		]
	}`)
	ownerHook(ctx, "call_ui_2", replaceSpec)
	active, _ = st.ListActiveUIAutoSubmits(ctx, conv.ID)
	if len(active) != 1 || active[0].CallID != "call_ui_2" {
		t.Fatalf("expected only call_ui_2 active after replaces, got %v", active)
	}

	// 4. POST /conversations/{id}/autosubmit/pause transitions call_ui_2 to paused.
	pauseReq := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/autosubmit/pause", bytes.NewBufferString(`{"call_id":"call_ui_2"}`))
	pauseReq.Header.Set("Content-Type", "application/json")
	pauseReq = pauseReq.WithContext(asUser(pauseReq.Context(), "alice@example.com"))
	pauseRec := httptest.NewRecorder()
	h.ServeHTTP(pauseRec, pauseReq)
	if pauseRec.Code != http.StatusOK || !strings.Contains(pauseRec.Body.String(), `"status":"paused"`) {
		t.Fatalf("pause endpoint = %d %s", pauseRec.Code, pauseRec.Body.String())
	}

	// 5. Arm call_ui_3 with an already-due deadline and run SweepDueUIAutoSubmits:
	//    verifies single-firer enqueue with auto=1 marker and per-row UUID client_input_id.
	pastMs := time.Now().UnixMilli() - 500
	dueRow3, err := st.CreateUIAutoSubmit(ctx, store.UIAutoSubmit{
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_ui_3",
		ActionID:       "clone",
		ValuesJSON:     `{"deal_name":"Cloned Deal v3"}`,
		DeadlineMs:     pastMs,
		Status:         store.UIAutoSubmitStatusPending,
		CreatedAtMs:    pastMs - 10_000,
		UpdatedAtMs:    pastMs - 10_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	fired, err := srv.SweepDueUIAutoSubmits(ctx)
	if err != nil || fired != 1 {
		t.Fatalf("SweepDueUIAutoSubmits = (%d, %v), want (1, nil)", fired, err)
	}
	// Second sweep is a no-op (already fired).
	firedAgain, err := srv.SweepDueUIAutoSubmits(ctx)
	if err != nil || firedAgain != 0 {
		t.Fatalf("second SweepDueUIAutoSubmits = (%d, %v), want (0, nil)", firedAgain, err)
	}
	// Pausing call_ui_3 AFTER it already fired returns status="fired" (never falsely paused!).
	latePauseReq := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/autosubmit/pause", bytes.NewBufferString(`{"call_id":"call_ui_3"}`))
	latePauseReq.Header.Set("Content-Type", "application/json")
	latePauseReq = latePauseReq.WithContext(asUser(latePauseReq.Context(), "alice@example.com"))
	latePauseRec := httptest.NewRecorder()
	h.ServeHTTP(latePauseRec, latePauseReq)
	if latePauseRec.Code != http.StatusOK || !strings.Contains(latePauseRec.Body.String(), `"status":"fired"`) {
		t.Fatalf("late pause after fire = %d %s, want status=fired", latePauseRec.Code, latePauseRec.Body.String())
	}

	queued, _ := st.ListQueuedInputs(ctx, "alice@example.com", conv.ID)
	foundAuto := false
	wantPrefix := "[UI submission] card=call_ui_3 action=clone auto=1\n"
	wantClientID := store.UIAutoSubmitClientInputPrefix + dueRow3.ID
	for _, q := range queued {
		if q.ClientInputID == wantClientID && strings.HasPrefix(q.Message, wantPrefix) {
			foundAuto = true
		}
	}
	if !foundAuto {
		t.Fatalf("expected queued auto-submit row (%s), got %+v", wantClientID, queued)
	}

	// 6. Downgrading approval_mode out of Autonomous cancels BOTH pending AND paused
	//    ui_autosubmits rows AND purges any still-queued autosubmit:* row!
	dueWhileBusy, err := st.CreateUIAutoSubmit(ctx, store.UIAutoSubmit{
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_ui_queued",
		ActionID:       "clone",
		ValuesJSON:     `{"deal_name":"Queued While Busy"}`,
		DeadlineMs:     pastMs,
		Status:         store.UIAutoSubmitStatusPending,
		CreatedAtMs:    pastMs - 10_000,
		UpdatedAtMs:    pastMs - 10_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Sweep at the store layer (representing the exact window after sweeper tx commit before drain claims it).
	if sweptBusy, serr := st.SweepAndEnqueueDueUIAutoSubmits(ctx, time.Now().UnixMilli(), 10, 20); serr != nil || len(sweptBusy) != 1 || !sweptBusy[0].Enqueued {
		t.Fatalf("SweepAndEnqueueDueUIAutoSubmits = (%+v, %v), want 1 enqueued", sweptBusy, serr)
	}
	ownerHook(ctx, "call_ui_4", eligibleSpec)
	downReq := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/auto-approve", bytes.NewBufferString(`{"approval_mode":"manual","auto_approve":false}`))
	downReq.Header.Set("Content-Type", "application/json")
	downReq = downReq.WithContext(asUser(downReq.Context(), "alice@example.com"))
	downRec := httptest.NewRecorder()
	h.ServeHTTP(downRec, downReq)
	if downRec.Code != http.StatusOK && downRec.Code != http.StatusNoContent {
		t.Fatalf("downgrade = %d %s", downRec.Code, downRec.Body.String())
	}
	if activeAfterDown, _ := st.ListActiveUIAutoSubmits(ctx, conv.ID); len(activeAfterDown) != 0 {
		t.Fatalf("expected BOTH pending and paused autosubmits cancelled on downgrade, active = %+v", activeAfterDown)
	}
	stillQueuedClientID := store.UIAutoSubmitClientInputPrefix + dueWhileBusy.ID
	for _, q := range func() []store.InputQueueRow {
		rows, _ := st.ListQueuedInputs(ctx, "alice@example.com", conv.ID)
		return rows
	}() {
		if q.ClientInputID == stillQueuedClientID {
			t.Fatalf("expected still-queued autosubmit row %s cancelled on downgrade, got %+v", stillQueuedClientID, q)
		}
	}

	// 7. Chain cap (maxAutoSubmitChain = 2): 2 consecutive auto=1 turns are allowed
	//    (intake_card -> plan_table), 3rd consecutive auto=1 is refused, and a new
	//    human message resets the chain!
	verifyUIAutoSubmitChainCap(ctx, t, st, srv, eligibleSpec, buf)
}

func verifyUIAutoSubmitChainCap(
	ctx context.Context,
	t *testing.T,
	st *scheduleFakeStore,
	srv *Server,
	eligibleSpec []byte,
	buf *turnBuffer,
) {
	t.Helper()
	chainConv, err := st.CreateConversation(ctx, "alice@example.com", "Chain Cap Chat", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	convID := chainConv.ID
	_ = st.SetApprovalMode(ctx, "alice@example.com", convID, store.ConversationApprovalAutonomous)
	updatedConv, _ := st.Get(ctx, "alice@example.com", convID)
	stager := &approvalStager{
		ctx:              ctx,
		store:            st,
		conversationID:   convID,
		userEmail:        "alice@example.com",
		sink:             buf,
		convApprovalMode: store.ConversationApprovalAutonomous,
		liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
	}
	appendUserMsg := func(text string) {
		raw, _ := json.Marshal(agent.TextContent{Text: text})
		_, _ = st.CommitTurnHistory(ctx, convID, "t-chain", []agent.HistoryEntry{{
			Role:    "user",
			Type:    "text",
			Content: raw,
		}})
	}
	appendUserMsg("Build deal plan")
	// Simulate real RunTurn order: CommitUser ALREADY persisted auto=1 #1 before show_ui runs!
	auto1Msg1 := "[UI submission] card=c1 action=go auto=1\n```json\n{}\n```"
	appendUserMsg(auto1Msg1)
	committedTrue := func() bool { return true }
	hookStep1 := srv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", auto1Msg1, buf, stager, committedTrue)
	hookStep1(ctx, "call_chain_2", eligibleSpec)
	if activeChain1, _ := st.ListActiveUIAutoSubmits(ctx, convID); len(activeChain1) != 1 {
		t.Fatalf("expected step 1 auto=1 turn (with CommitUser persisted) to arm step 2 card, got %v", activeChain1)
	}

	// Verify replaces also cancels an already-swept/fired queued autosubmit:* row!
	st.mu.Lock()
	for i := range st.uiAutoSubmits {
		if st.uiAutoSubmits[i].CallID == "call_chain_2" {
			st.uiAutoSubmits[i].DeadlineMs = time.Now().UnixMilli() - 10
		}
	}
	st.mu.Unlock()
	if swept, serr := st.SweepAndEnqueueDueUIAutoSubmits(ctx, time.Now().UnixMilli(), 10, 20); serr != nil || len(swept) != 1 || !swept[0].Enqueued {
		t.Fatalf("SweepAndEnqueueDueUIAutoSubmits(call_chain_2) = (%+v, %v), want 1 enqueued", swept, serr)
	}
	hasQueuedChain2 := func() bool {
		qItems, _ := st.ListQueuedInputs(ctx, "alice@example.com", convID)
		for _, qi := range qItems {
			if strings.Contains(qi.Message, "card=call_chain_2 ") {
				return true
			}
		}
		return false
	}
	if !hasQueuedChain2() {
		t.Fatalf("expected queued autosubmit input for call_chain_2 before replaces")
	}
	replaceQueuedSpec := []byte(`{
		"title": "Replaced Card",
		"replaces": "call_chain_2",
		"auto_submit": false,
		"components": [{"type": "text_input", "id": "deal_name", "label": "Name", "required": true, "value": "Updated"}],
		"actions": [{"id": "clone", "label": "Clone deal"}]
	}`)
	hookStep1(ctx, "call_chain_2_replaced", replaceQueuedSpec)
	if hasQueuedChain2() {
		t.Fatalf("expected replaces card to cancel queued autosubmit input for call_chain_2")
	}

	// Auto=1 step 2 (CommitUser persists auto=1 #2 -> depth=2 >= maxAutoSubmitChain -> REFUSED!).
	auto1Msg2 := "[UI submission] card=c2 action=go auto=1\n```json\n{}\n```"
	appendUserMsg(auto1Msg2)
	hookStep2 := srv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", auto1Msg2, buf, stager, committedTrue)
	hookStep2(ctx, "call_chain_3_blocked", eligibleSpec)
	if activeChain2, _ := st.ListActiveUIAutoSubmits(ctx, convID); len(activeChain2) != 0 {
		t.Fatalf("expected 3rd consecutive auto=1 card to be blocked by maxAutoSubmitChain=2, got %v", activeChain2)
	}

	// Human message resets chain depth -> arms again!
	humanFollowup := "Looks good, clone for Q1 too"
	appendUserMsg(humanFollowup)
	hookAfterHuman := srv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", humanFollowup, buf, stager, committedTrue)
	hookAfterHuman(ctx, "call_chain_reset", eligibleSpec)
	if activeReset, _ := st.ListActiveUIAutoSubmits(ctx, convID); len(activeReset) != 1 || activeReset[0].CallID != "call_chain_reset" {
		t.Fatalf("expected human message to reset chain cap, got %v", activeReset)
	}
	srv.cancelConversationAutoSubmits(ctx, convID)

	// Refuses to arm behind an already-queued human follow-up input!
	_, _, _ = st.EnqueueInput(ctx, store.InputQueueRow{
		ID:             "q-user-followup",
		ConversationID: convID,
		UserEmail:      "alice@example.com",
		ClientInputID:  "cli-user-followup-1",
		Message:        "Wait, change budget to 50k first",
		Attachments:    "[]",
		Mode:           store.InputModeQueued,
	})
	hookAfterHuman(ctx, "call_blocked_behind_queued_input", eligibleSpec)
	if activeBehindQueue, _ := st.ListActiveUIAutoSubmits(ctx, convID); len(activeBehindQueue) != 0 {
		t.Fatalf("expected autosubmit NOT to arm behind queued human follow-up, got %v", activeBehindQueue)
	}
}

func TestNewTurnStager_ClampsAutonomousWithoutPolicyAcceptance(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	ctx := context.Background()
	// Note: bob@example.com has NOT accepted CurrentAutonomousPolicyVersion!
	conv, err := st.CreateConversation(ctx, "bob@example.com", "Legacy Auton", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetApprovalMode(ctx, "bob@example.com", conv.ID, store.ConversationApprovalAutonomous)
	legacyConv, _ := st.Get(ctx, "bob@example.com", conv.ID)

	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.cfg = &config.Config{}
	defer srv.StopBackground()

	for _, kind := range []string{"", agent.InputKindChatPatrol} {
		buf := newTurnBuffer("t-clamp", kind)
		stager := srv.newTurnStager(ctx, legacyConv, "bob@example.com", buf)
		if stager.isAutonomous() {
			t.Fatalf("inputKind=%q: unaccepted autonomous DB mode was NOT clamped (got autonomous)", kind)
		}
		if got := stager.effectiveApprovalMode(); got != store.ConversationApprovalAuto {
			t.Fatalf("inputKind=%q: effectiveApprovalMode = %q, want %q", kind, got, store.ConversationApprovalAuto)
		}
	}

	// Once bob accepts CurrentAutonomousPolicyVersion, newTurnStager honors autonomous!
	_ = st.AcceptAutonomousPolicy(ctx, "bob@example.com", store.CurrentAutonomousPolicyVersion)
	buf := newTurnBuffer("t-accepted", "")
	stager := srv.newTurnStager(ctx, legacyConv, "bob@example.com", buf)
	if !stager.isAutonomous() {
		t.Fatal("expected stager.isAutonomous() == true after AcceptAutonomousPolicy")
	}
}

type cancelAutoSubmitErrStore struct {
	*scheduleFakeStore
	err error
}

func (s *cancelAutoSubmitErrStore) CancelActiveUIAutoSubmits(context.Context, string, string) ([]store.UIAutoSubmit, int, error) {
	return nil, 0, s.err
}

// scopedCancelErrStore fails only a cancel scoped to one card (a replaces
// target); the conversation-wide cancel still works.
type scopedCancelErrStore struct {
	*scheduleFakeStore
	err error
}

func (s *scopedCancelErrStore) CancelActiveUIAutoSubmits(ctx context.Context, convID, callID string) ([]store.UIAutoSubmit, int, error) {
	if callID != "" {
		return nil, 0, s.err
	}
	return s.scheduleFakeStore.CancelActiveUIAutoSubmits(ctx, convID, callID)
}

// A new interactive card arms its countdown only after the earlier card's
// countdown is confirmed cancelled: when the supersede fails, the earlier
// row is still live, and arming would leave two cards able to auto-submit.
func TestShowUIDisplayed_DoesNotArmWhenSupersedeCancelFails(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	ctx := context.Background()
	_ = st.AcceptAutonomousPolicy(ctx, "alice@example.com", store.CurrentAutonomousPolicyVersion)
	conv, err := st.CreateConversation(ctx, "alice@example.com", "Supersede Fails", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetApprovalMode(ctx, "alice@example.com", conv.ID, store.ConversationApprovalAutonomous)
	updatedConv, _ := st.Get(ctx, "alice@example.com", conv.ID)

	newStager := func(cs chatStore, buf *turnBuffer) *approvalStager {
		return &approvalStager{
			ctx:              ctx,
			store:            cs,
			conversationID:   conv.ID,
			userEmail:        "alice@example.com",
			sink:             buf,
			convApprovalMode: store.ConversationApprovalAutonomous,
			liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
		}
	}
	eligibleSpec := []byte(`{
		"title": "Confirm Deal Clone",
		"components": [
			{"type": "text_input", "id": "deal_name", "label": "Name", "required": true, "value": "Cloned Deal"}
		],
		"actions": [
			{"id": "clone", "label": "Clone deal"}
		]
	}`)

	// The first card arms normally against the working store.
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.cfg = &config.Config{}
	defer srv.StopBackground()
	buf := newTurnBuffer("turn-supersede", "")
	srv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", "Plan deal for Acme", buf, newStager(st, buf), nil)(ctx, "call_first", eligibleSpec)
	if active, _ := st.ListActiveUIAutoSubmits(ctx, conv.ID); len(active) != 1 || active[0].CallID != "call_first" {
		t.Fatalf("expected call_first armed, got %+v", active)
	}

	// Later cards are shown while cancelling call_first fails; arming still
	// works, so only the hook's own check can keep a second countdown off.
	errStore := &cancelAutoSubmitErrStore{scheduleFakeStore: st, err: os.ErrClosed}
	errSrv := newDefaultChatServer(t, &fakeEngine{}, errStore)
	errSrv.cfg = &config.Config{}
	defer errSrv.StopBackground()
	errBuf := newTurnBuffer("turn-supersede-err", "")
	hook := errSrv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", "Plan deal for Acme", errBuf, newStager(errStore, errBuf), nil)

	replaceSpec := []byte(`{
		"title": "Confirm Deal Clone v2",
		"replaces": "call_first",
		"components": [
			{"type": "text_input", "id": "deal_name", "label": "Name", "required": true, "value": "Cloned Deal v2"}
		],
		"actions": [
			{"id": "clone", "label": "Clone deal"}
		]
	}`)
	for _, tc := range []struct {
		callID string
		spec   []byte
	}{
		{"call_second", eligibleSpec},
		{"call_replacement", replaceSpec},
	} {
		hook(ctx, tc.callID, tc.spec)
		active, _ := st.ListActiveUIAutoSubmits(ctx, conv.ID)
		if len(active) != 1 || active[0].CallID != "call_first" {
			t.Fatalf("%s: armed a countdown although call_first could not be cancelled; active = %+v", tc.callID, active)
		}
	}

	// When only the replaces cancel fails, the conversation-wide cancel that
	// follows still stops call_first, so the replacement arms.
	scopedStore := &scopedCancelErrStore{scheduleFakeStore: st, err: os.ErrClosed}
	scopedSrv := newDefaultChatServer(t, &fakeEngine{}, scopedStore)
	scopedSrv.cfg = &config.Config{}
	defer scopedSrv.StopBackground()
	scopedBuf := newTurnBuffer("turn-supersede-scoped", "")
	scopedSrv.newShowUIDisplayedHandler(updatedConv, "alice@example.com", "", "Plan deal for Acme", scopedBuf, newStager(scopedStore, scopedBuf), nil)(ctx, "call_replacement_ok", replaceSpec)
	if active, _ := st.ListActiveUIAutoSubmits(ctx, conv.ID); len(active) != 1 || active[0].CallID != "call_replacement_ok" {
		t.Fatalf("expected only call_replacement_ok armed after the conversation-wide cancel succeeded, got %+v", active)
	}
}

func TestConversationGet_ExposesUIAutoSubmitsAndAcceptance(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	ctx := context.Background()
	_ = st.AcceptAutonomousPolicy(ctx, "alice@example.com", store.CurrentAutonomousPolicyVersion)
	conv, err := st.CreateConversation(ctx, "alice@example.com", "Hydrate", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetApprovalMode(ctx, "alice@example.com", conv.ID, store.ConversationApprovalAutonomous)
	nowMs := time.Now().UnixMilli()
	_, _ = st.CreateUIAutoSubmit(ctx, store.UIAutoSubmit{
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_hydrate",
		ActionID:       "submit",
		ValuesJSON:     `{"ok":true}`,
		DeadlineMs:     nowMs + 8_000,
		Status:         store.UIAutoSubmitStatusPending,
		CreatedAtMs:    nowMs,
		UpdatedAtMs:    nowMs,
	})

	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.cfg = &config.Config{}
	defer srv.StopBackground()
	req := httptest.NewRequest(http.MethodGet, "/conversations/"+conv.ID, nil)
	req = req.WithContext(asUser(req.Context(), "alice@example.com"))
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /conversations/%s = %d %s", conv.ID, rec.Code, rec.Body.String())
	}
	var payload struct {
		Conversation            store.Conversation   `json:"conversation"`
		AutonomousAccepted      bool                 `json:"autonomous_accepted"`
		AutonomousPolicyVersion int                  `json:"autonomous_policy_version"`
		UIAutoSubmits           []store.UIAutoSubmit `json:"ui_autosubmits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.AutonomousAccepted || payload.AutonomousPolicyVersion != store.CurrentAutonomousPolicyVersion || payload.Conversation.ApprovalMode != store.ConversationApprovalAutonomous {
		t.Fatalf("unexpected acceptance/mode fields: %+v", payload)
	}
	if len(payload.UIAutoSubmits) != 1 || payload.UIAutoSubmits[0].CallID != "call_hydrate" {
		t.Fatalf("unexpected ui_autosubmits: %+v", payload)
	}

	// Unaccepted owner (simulating CurrentAutonomousPolicyVersion bump): both
	// GET /conversations/{id} and GET /conversations clamp approval_mode to "auto".
	unacceptedConv, err := st.CreateConversation(ctx, "bob@example.com", "Stale Policy", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetApprovalMode(ctx, "bob@example.com", unacceptedConv.ID, store.ConversationApprovalAutonomous)

	bobGetReq := httptest.NewRequest(http.MethodGet, "/conversations/"+unacceptedConv.ID, nil)
	bobGetReq = bobGetReq.WithContext(asUser(bobGetReq.Context(), "bob@example.com"))
	bobGetRec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(bobGetRec, bobGetReq)
	var bobPayload struct {
		Conversation       store.Conversation   `json:"conversation"`
		AutonomousAccepted bool                 `json:"autonomous_accepted"`
		UIAutoSubmits      []store.UIAutoSubmit `json:"ui_autosubmits"`
	}
	if err := json.Unmarshal(bobGetRec.Body.Bytes(), &bobPayload); err != nil {
		t.Fatal(err)
	}
	if bobPayload.AutonomousAccepted || bobPayload.Conversation.ApprovalMode != store.ConversationApprovalAuto || !bobPayload.Conversation.AutoApprove {
		t.Fatalf("expected unaccepted owner GET /conversations/{id} clamped to auto, got %+v", bobPayload)
	}

	bobListReq := httptest.NewRequest(http.MethodGet, "/conversations", nil)
	bobListReq = bobListReq.WithContext(asUser(bobListReq.Context(), "bob@example.com"))
	bobListRec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(bobListRec, bobListReq)
	var bobList struct {
		Conversations []store.Conversation `json:"conversations"`
	}
	if err := json.Unmarshal(bobListRec.Body.Bytes(), &bobList); err != nil {
		t.Fatal(err)
	}
	if len(bobList.Conversations) != 1 || bobList.Conversations[0].ApprovalMode != store.ConversationApprovalAuto {
		t.Fatalf("expected unaccepted owner GET /conversations clamped to auto, got %+v", bobList.Conversations)
	}

	// Stop (POST /conversations/{id}/cancel) fails closed with 500 if
	// CancelActiveUIAutoSubmits returns a transient database error.
	errSrv := newDefaultChatServer(t, &fakeEngine{}, &cancelAutoSubmitErrStore{
		scheduleFakeStore: st,
		err:               os.ErrClosed,
	})
	errSrv.cfg = &config.Config{}
	defer errSrv.StopBackground()
	stopReq := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/cancel", bytes.NewBufferString(`{"scope":"all"}`))
	stopReq.Header.Set("Content-Type", "application/json")
	stopReq = stopReq.WithContext(asUser(stopReq.Context(), "alice@example.com"))
	stopRec := httptest.NewRecorder()
	errSrv.Routes().ServeHTTP(stopRec, stopReq)
	if stopRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected Stop to fail closed on auto-submit cancel error, got %d %s", stopRec.Code, stopRec.Body.String())
	}
}
