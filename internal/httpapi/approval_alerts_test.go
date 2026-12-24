package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

type alertRecordingBroker struct {
	mu    sync.Mutex
	calls []alertBrokerCall
	fail  func(server, tool string) (string, bool, error)
}

type alertBrokerCall struct {
	Server string
	Tool   string
	Args   map[string]any
}

func (b *alertRecordingBroker) CallMCP(_ context.Context, server, tool string, args map[string]any) (string, bool, error) {
	b.mu.Lock()
	b.calls = append(b.calls, alertBrokerCall{Server: server, Tool: tool, Args: args})
	fail := b.fail
	b.mu.Unlock()
	if fail != nil {
		return fail(server, tool)
	}
	return `{"status":"queued"}`, false, nil
}

func (b *alertRecordingBroker) snapshot() []alertBrokerCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]alertBrokerCall(nil), b.calls...)
}

type alertFakeEngine struct {
	*fakeEngine
	broker      agentcore.MCPBroker
	catalog     []mcp.ServerTool
	remoteScope func(ctx context.Context, userEmail, server, account string, egress tools.HostEgress) (*agent.RemoteMCPOverlay, error)
	bundleScope func(ctx context.Context, sel agentcore.MCPSelection, workspace string, user agentcore.MCPUserIdentity) (*agent.MCPScope, error)
}

func (e *alertFakeEngine) MCPBroker() agentcore.MCPBroker { return e.broker }
func (e *alertFakeEngine) MCPCatalog() []mcp.ServerTool   { return e.catalog }
func (e *alertFakeEngine) OpenApprovalRemoteMCPScope(ctx context.Context, userEmail, server, account string, egress tools.HostEgress) (*agent.RemoteMCPOverlay, error) {
	if e.remoteScope != nil {
		return e.remoteScope(ctx, userEmail, server, account, egress)
	}
	return nil, nil
}
func (e *alertFakeEngine) OpenApprovalMCPScope(ctx context.Context, sel agentcore.MCPSelection, workspace string, user agentcore.MCPUserIdentity) (*agent.MCPScope, error) {
	if e.bundleScope != nil {
		return e.bundleScope(ctx, sel, workspace, user)
	}
	return nil, nil
}

func newAlertEngine(broker agentcore.MCPBroker, catalog []mcp.ServerTool) *alertFakeEngine {
	return &alertFakeEngine{fakeEngine: &fakeEngine{}, broker: broker, catalog: catalog}
}

func TestApprovalAlerts_BundleMCPDirectDispatchAndCooldown(t *testing.T) {
	t.Parallel()

	broker := &alertRecordingBroker{}
	catalog := []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}},
	}
	mgr := newAlertEngine(broker, catalog)

	now := time.Date(2026, 12, 17, 17, 0, 0, 0, time.UTC)
	cooldownSec := 60
	srv := &Server{
		cfg: &config.Config{PublicBaseURL: "https://fleet.example.com"},
		clientConfig: &clientconfig.Bundle{
			Branding: clientconfig.Branding{AppName: "Northwind"},
			MCPCatalog: []clientconfig.ServerDef{
				{Name: "ses_outbound", Tools: []string{"send_email"}},
			},
			ApprovalAlerts: []clientconfig.ApprovalAlertRule{
				{
					Name:            "email-owner",
					Server:          "ses_outbound",
					Source:          clientconfig.ApprovalAlertSourceBundle,
					Tool:            "send_email",
					CooldownSeconds: &cooldownSec,
					Args: map[string]any{
						"to_email":     "{{.UserEmail}}",
						"subject":      "[{{.AppName}}] Action needed",
						"content":      "Conversation: {{.ConversationTitle}}\nAction: {{.ToolLabel}}\nLink: {{.ChatURL}}",
						"content_type": "text/plain",
						"private":      true,
					},
				},
			},
		},
		agent: mgr,
	}
	srv.approvalAlertCooldown.nowFunc = func() time.Time { return now }

	ap1 := &store.Approval{
		ID:             "ap-1",
		ConversationID: "conv-42",
		UserEmail:      "alice@example.com",
		ToolName:       "mcp_pubmatic_mcp_update_deal",
		MCPServer:      "pubmatic_mcp",
	}
	srv.dispatchApprovalAlerts(context.Background(), srv.clientConfig.ApprovalAlerts, ApprovalAlertContext{
		UserEmail:         ap1.UserEmail,
		OwnerEmail:        ap1.UserEmail,
		ConversationID:    ap1.ConversationID,
		ConversationTitle: formatApprovalAlertTitle("Q4 Deal Review"),
		ChatURL:           srv.approvalAlertChatURL(ap1.ConversationID),
		ToolName:          ap1.ToolName,
		ToolLabel:         formatApprovalAlertToolLabel(ap1.ToolName, ap1.MCPServer),
		ApprovalID:        ap1.ID,
		AppName:           srv.approvalAlertAppName(),
	}, nil, tools.HostEgress{})

	// Second card within cooldown window must be suppressed.
	srv.dispatchApprovalAlerts(context.Background(), srv.clientConfig.ApprovalAlerts, ApprovalAlertContext{
		UserEmail:         ap1.UserEmail,
		OwnerEmail:        ap1.UserEmail,
		ConversationID:    ap1.ConversationID,
		ConversationTitle: formatApprovalAlertTitle("Q4 Deal Review"),
		ChatURL:           srv.approvalAlertChatURL(ap1.ConversationID),
		ToolName:          ap1.ToolName,
		ToolLabel:         formatApprovalAlertToolLabel(ap1.ToolName, ap1.MCPServer),
		ApprovalID:        "ap-2",
		AppName:           srv.approvalAlertAppName(),
	}, nil, tools.HostEgress{})

	calls := broker.snapshot()
	if len(calls) != 1 {
		t.Fatalf("got %d broker calls, want 1 (cooldown should suppress burst)", len(calls))
	}
	c := calls[0]
	if c.Server != "ses_outbound" || c.Tool != "send_email" {
		t.Fatalf("call = %s/%s, want ses_outbound/send_email", c.Server, c.Tool)
	}
	if c.Args["to_email"] != "alice@example.com" {
		t.Errorf("to_email = %v, want alice@example.com", c.Args["to_email"])
	}
	if c.Args["subject"] != "[Northwind] Action needed" {
		t.Errorf("subject = %v, want [Northwind] Action needed", c.Args["subject"])
	}
	content, _ := c.Args["content"].(string)
	for _, want := range []string{"Q4 Deal Review", "update_deal (pubmatic_mcp)", "https://fleet.example.com/chat?c=conv-42"} {
		if !strings.Contains(content, want) {
			t.Errorf("content = %q, missing %q", content, want)
		}
	}
	if priv, ok := c.Args["private"].(bool); !ok || !priv {
		t.Errorf("private = %#v, want bool true", c.Args["private"])
	}

	// After cooldown expires, a fresh approval alert fires again.
	now = now.Add(61 * time.Second)
	srv.dispatchApprovalAlerts(context.Background(), srv.clientConfig.ApprovalAlerts, ApprovalAlertContext{
		UserEmail:         ap1.UserEmail,
		OwnerEmail:        ap1.UserEmail,
		ConversationID:    ap1.ConversationID,
		ConversationTitle: formatApprovalAlertTitle("Q4 Deal Review"),
		ChatURL:           srv.approvalAlertChatURL(ap1.ConversationID),
		ToolName:          ap1.ToolName,
		ToolLabel:         formatApprovalAlertToolLabel(ap1.ToolName, ap1.MCPServer),
		ApprovalID:        "ap-3",
		AppName:           srv.approvalAlertAppName(),
	}, nil, tools.HostEgress{})
	if got := len(broker.snapshot()); got != 2 {
		t.Fatalf("after cooldown got %d broker calls, want 2", got)
	}
}

func TestApprovalAlerts_StopOnSuccessAndFallbackChain(t *testing.T) {
	t.Parallel()

	// Spin up a fake remote MCP server (e.g. Slack) over HTTP JSON-RPC.
	var mu sync.Mutex
	var remoteCalls []map[string]any
	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req struct {
			JSONRPC string         `json:"jsonrpc"`
			ID      any            `json:"id"`
			Method  string         `json:"method"`
			Params  map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "slack", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "slack_send_message", "description": "Send message", "inputSchema": map[string]any{"type": "object"}},
					},
				},
			})
		case "tools/call":
			mu.Lock()
			remoteCalls = append(remoteCalls, req.Params)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": `{"ok":true}`}},
				},
			})
		}
	}))
	defer slackSrv.Close()

	memStore := newMemRemoteMCPStore()
	rmcp := remotemcp.NewService(memStore, remotemcp.Config{
		PublicBaseURL:     "https://fleet.example.com",
		AllowInsecureHTTP: true,
		HTTPClient:        slackSrv.Client(),
	})
	// Connect Slack for alice, NOT for bob.
	if _, err := memStore.CreateRemoteMCPServer(context.Background(), store.RemoteMCPServerInput{
		UserEmail: "alice@example.com",
		Name:      "slack",
		URL:       slackSrv.URL,
		Status:    store.RemoteMCPStatusConnected,
		AuthKind:  store.RemoteMCPAuthOpen,
	}); err != nil {
		t.Fatalf("CreateRemoteMCPServer slack: %v", err)
	}

	broker := &alertRecordingBroker{}
	mgr := newAlertEngine(broker, []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}},
	})
	mgr.remoteScope = func(ctx context.Context, userEmail, server, account string, egress tools.HostEgress) (*agent.RemoteMCPOverlay, error) {
		var accounts map[string]string
		if account != "" {
			accounts = map[string]string{server: account}
		}
		sel := agent.RemoteMCPEnabledOnly([]string{server}, accounts)
		sel.Egress = egress
		return agent.BuildRemoteMCPOverlay(ctx, rmcp, userEmail, nil, sel)
	}
	zero := 0
	rules := []clientconfig.ApprovalAlertRule{
		{
			Name:            "slack-channel",
			EnabledEnv:      []string{"FLEET_APPROVAL_ALERT_SLACK_CHANNEL"},
			Server:          "slack",
			Source:          clientconfig.ApprovalAlertSourceRemote,
			Tool:            "slack_send_message",
			CooldownSeconds: &zero,
			StopOnSuccess:   true,
			Args: map[string]any{
				"channel_id": "C01234567",
				"message":    "Needs action: {{.ChatURL}}",
			},
		},
		{
			Name:            "email-owner",
			Server:          "ses_outbound",
			Source:          clientconfig.ApprovalAlertSourceBundle,
			Tool:            "send_email",
			CooldownSeconds: &zero,
			Args: map[string]any{
				"to_email":     "{{.UserEmail}}",
				"subject":      "Action needed",
				"content":      "Open {{.ChatURL}}",
				"content_type": "text/plain",
				"private":      true,
			},
		},
	}

	srv := &Server{
		cfg: &config.Config{PublicBaseURL: "https://fleet.example.com"},
		clientConfig: &clientconfig.Bundle{
			MCPCatalog:     []clientconfig.ServerDef{{Name: "ses_outbound", Tools: []string{"send_email"}}},
			ApprovalAlerts: rules,
		},
		agent:     mgr,
		remoteMCP: rmcp,
		approvalAlertEnv: func(k string) string {
			if k == "FLEET_APPROVAL_ALERT_SLACK_CHANNEL" {
				return "C01234567"
			}
			return ""
		},
	}

	// 1) Alice has Slack connected -> Slack fires, stop_on_success skips email!
	srv.dispatchApprovalAlerts(context.Background(), rules, ApprovalAlertContext{
		UserEmail:      "alice@example.com",
		ConversationID: "c-alice",
		ChatURL:        "https://fleet.example.com/chat?c=c-alice",
	}, nil, tools.HostEgress{})
	mu.Lock()
	gotSlack := len(remoteCalls)
	mu.Unlock()
	if gotSlack != 1 {
		t.Fatalf("alice Slack calls = %d, want 1", gotSlack)
	}
	if gotEmail := len(broker.snapshot()); gotEmail != 0 {
		t.Fatalf("alice email calls = %d, want 0 (stop_on_success should stop after Slack)", gotEmail)
	}

	// 2) Bob has NO Slack connected -> Slack skips cleanly, falls back to email!
	srv.dispatchApprovalAlerts(context.Background(), rules, ApprovalAlertContext{
		UserEmail:      "bob@example.com",
		ConversationID: "c-bob",
		ChatURL:        "https://fleet.example.com/chat?c=c-bob",
	}, nil, tools.HostEgress{})
	if gotEmail := len(broker.snapshot()); gotEmail != 1 {
		t.Fatalf("bob email calls = %d, want 1 (fallback when Slack is not connected)", gotEmail)
	}
	if broker.snapshot()[0].Args["to_email"] != "bob@example.com" {
		t.Errorf("bob to_email = %v, want bob@example.com", broker.snapshot()[0].Args["to_email"])
	}
}

func TestApprovalAlerts_FailureReleasesCooldownForRetry(t *testing.T) {
	t.Parallel()

	failOnce := true
	broker := &alertRecordingBroker{
		fail: func(_, _ string) (string, bool, error) {
			if failOnce {
				failOnce = false
				return "", false, errors.New("temporary network error")
			}
			return `{"status":"queued"}`, false, nil
		},
	}
	mgr := newAlertEngine(broker, []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}},
	})
	cooldown := 60
	rules := []clientconfig.ApprovalAlertRule{
		{
			Name:            "email-owner",
			Server:          "ses_outbound",
			Source:          clientconfig.ApprovalAlertSourceBundle,
			Tool:            "send_email",
			CooldownSeconds: &cooldown,
			Args: map[string]any{
				"to_email": "{{.UserEmail}}",
				"subject":  "Action needed",
				"content":  "Open {{.ChatURL}}",
			},
		},
	}
	srv := &Server{
		cfg:          &config.Config{PublicBaseURL: "https://fleet.example.com"},
		clientConfig: &clientconfig.Bundle{ApprovalAlerts: rules},
		agent:        mgr,
	}
	data := ApprovalAlertContext{
		UserEmail:      "alice@example.com",
		ConversationID: "c1",
		ChatURL:        "https://fleet.example.com/chat?c=c1",
	}
	// First attempt fails -> cooldown must be released so second attempt runs.
	srv.dispatchApprovalAlerts(context.Background(), rules, data, nil, tools.HostEgress{})
	srv.dispatchApprovalAlerts(context.Background(), rules, data, nil, tools.HostEgress{})
	if got := len(broker.snapshot()); got != 2 {
		t.Fatalf("calls = %d, want 2 (failure should release cooldown)", got)
	}
}

func TestApprovalAlerts_MultiplayerParticipantsAndChannelOnce(t *testing.T) {
	t.Parallel()

	broker := &alertRecordingBroker{}
	mgr := newAlertEngine(broker, []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}},
	})
	zero := 0
	rules := []clientconfig.ApprovalAlertRule{
		{
			Name:            "email-participants",
			Server:          "ses_outbound",
			Source:          clientconfig.ApprovalAlertSourceBundle,
			Tool:            "send_email",
			Audience:        clientconfig.ApprovalAlertAudienceParticipants,
			CooldownSeconds: &zero,
			Args: map[string]any{
				"to_email": "{{.RecipientEmail}}",
				"subject":  "Action needed ({{.Participants}})",
				"content":  "Open {{.ChatURL}}",
			},
		},
	}
	srv := &Server{
		cfg:          &config.Config{PublicBaseURL: "https://fleet.example.com"},
		clientConfig: &clientconfig.Bundle{ApprovalAlerts: rules},
		agent:        mgr,
	}
	participants := mergeAlertParticipants("owner@example.com", "alice@example.com", []string{"bob@example.com", "alice@example.com"})
	data := ApprovalAlertContext{
		UserEmail:      "alice@example.com",
		OwnerEmail:     "owner@example.com",
		Participants:   strings.Join(participants, ", "),
		ConversationID: "mp-1",
		ChatURL:        "https://fleet.example.com/chat?c=mp-1",
	}
	srv.dispatchApprovalAlerts(context.Background(), rules, data, participants, tools.HostEgress{})

	calls := broker.snapshot()
	if len(calls) != 3 {
		t.Fatalf("got %d calls, want 3 (owner + alice + bob, deduplicated)", len(calls))
	}
	gotTo := []string{calls[0].Args["to_email"].(string), calls[1].Args["to_email"].(string), calls[2].Args["to_email"].(string)}
	wantTo := []string{"owner@example.com", "alice@example.com", "bob@example.com"}
	for i := range wantTo {
		if gotTo[i] != wantTo[i] {
			t.Errorf("recipient[%d] = %q, want %q", i, gotTo[i], wantTo[i])
		}
	}
}

func TestActiveMultiplayerParticipants_FiltersPrivateLockdownAndExcluded(t *testing.T) {
	t.Parallel()

	// Private chat never expands.
	if got := activeMultiplayerParticipants(&store.Conversation{
		Multiplayer:             false,
		MultiplayerParticipants: []string{"outsider@example.com"},
	}); len(got) != 0 {
		t.Errorf("private chat participants = %v, want empty", got)
	}
	// Lockdown chat never expands.
	if got := activeMultiplayerParticipants(&store.Conversation{
		Multiplayer:             true,
		Lockdown:                true,
		MultiplayerParticipants: []string{"bob@example.com"},
	}); len(got) != 0 {
		t.Errorf("lockdown chat participants = %v, want empty", got)
	}
	// Multiplayer chat includes active participants and excludes MultiplayerExcluded.
	got := activeMultiplayerParticipants(&store.Conversation{
		Multiplayer:             true,
		MultiplayerParticipants: []string{"bob@example.com", "removed@example.com"},
		MultiplayerExcluded:     []string{"REMOVED@example.com"},
	})
	if len(got) != 1 || got[0] != "bob@example.com" {
		t.Errorf("multiplayer participants = %v, want [bob@example.com]", got)
	}
}

// An approval alert addressed to a Multiplayer chat's participants goes only
// to people who can open that chat right now, decided by the same check that
// lets a participant in (store.GetMultiplayerConversation). The participant
// list is what the owner typed, so it can name an address with no account,
// an account disabled since, or a read-only viewer: none of them can open
// the chat, so none of them is sent its title, link and roster.
func TestResolveApprovalAlertMetadata_OnlyParticipantsWhoCanOpenTheChat(t *testing.T) {
	t.Parallel()

	const (
		owner    = "owner@x.com"
		mate     = "mate@x.com"
		peer     = "peer@x.com"
		disabled = "gone@x.com"
		viewer   = "viewer@x.com"
		outsider = "outsider@outside.com" // never provisioned
	)
	db := fleetdb.New(t)
	s := serverFixtureOn(t, db)
	seedUsers(t, s, owner, mate, peer, disabled, viewer)
	st := s.concreteStore(t)
	ctx := context.Background()

	// The chat is stamped to the owner's team; mate, added by name, is on
	// another team and is alerted all the same (the guide says so).
	setRole(t, s, owner, "member", "alpha")
	setRole(t, s, mate, "member", "beta")
	conv, err := st.CreateConversation(ctx, owner, "Q4 plan", "default", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{mate, peer, disabled, viewer, outsider}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	var stamped string
	if err := rawChatDB(t, db).QueryRowContext(ctx, `SELECT COALESCE(team_shared_with, '') FROM conversations WHERE id = $1`, conv.ID).Scan(&stamped); err != nil || stamped != "alpha" {
		t.Fatalf("chat's team = %q, %v; want alpha", stamped, err)
	}
	role := "viewer"
	if _, err := st.SetUserAccess(ctx, viewer, &role, nil, nil); err != nil {
		t.Fatalf("demote %s to viewer: %v", viewer, err)
	}
	if _, err := rawChatDB(t, db).ExecContext(ctx, `UPDATE core.users SET enabled = FALSE WHERE email = $1`, disabled); err != nil {
		t.Fatalf("disable %s: %v", disabled, err)
	}

	title, got := s.resolveApprovalAlertMetadata(ctx, owner, owner, conv.ID, "")
	if title != "Q4 plan" {
		t.Errorf("title = %q, want %q", title, "Q4 plan")
	}
	if want := []string{owner, mate, peer}; !slices.Equal(got, want) {
		t.Fatalf("participants = %v, want %v (no disabled, viewer or unprovisioned address)", got, want)
	}

	// FLEET_LOCKDOWN_ONLY makes every chat a Lockdown chat, this one too
	// though its own flag predates the switch: it never expands past the
	// owner and the person whose card it is: peer, who could open it, is
	// not alerted.
	s.cfg.LockdownOnly = true
	if _, got := s.resolveApprovalAlertMetadata(ctx, owner, mate, conv.ID, ""); !slices.Equal(got, []string{owner, mate}) {
		t.Fatalf("participants under FLEET_LOCKDOWN_ONLY = %v, want [%s %s]", got, owner, mate)
	}
	s.cfg.LockdownOnly = false
	if _, got := s.resolveApprovalAlertMetadata(ctx, owner, mate, conv.ID, ""); !slices.Equal(got, []string{owner, mate, peer}) {
		t.Fatalf("participants with the switch off again = %v, want [%s %s %s]", got, owner, mate, peer)
	}
}

// A Multiplayer chat stays open to its participants after its owner's
// account is disabled, so a participant can still stage a card there. The
// owner can no longer sign in to open it, so no audience emails them: not
// participants, which always adds the owner, and not owner, which names
// only them. The participant whose card it is still gets theirs.
func TestApprovalAlerts_DisabledOwnerIsNotAlerted(t *testing.T) {
	t.Parallel()

	const (
		owner = "owner@x.com"
		mate  = "mate@x.com"
	)
	db := fleetdb.New(t)
	s := serverFixtureOn(t, db)
	seedUsers(t, s, owner, mate)
	st := s.concreteStore(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, owner, "Q4 plan", "default", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{mate}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if _, err := rawChatDB(t, db).ExecContext(ctx, `UPDATE core.users SET enabled = FALSE WHERE email = $1`, owner); err != nil {
		t.Fatalf("disable %s: %v", owner, err)
	}
	if mc, err := st.GetMultiplayerConversation(ctx, mate, conv.ID); err != nil || mc == nil {
		t.Fatalf("the participant lost the chat with its owner: %v, %v", mc, err)
	}

	broker := &alertRecordingBroker{}
	s.agent = newAlertEngine(broker, []mcp.ServerTool{{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}}})
	zero := 0
	rule := func(name, audience string) clientconfig.ApprovalAlertRule {
		return clientconfig.ApprovalAlertRule{
			Name: name, Server: "ses_outbound", Source: clientconfig.ApprovalAlertSourceBundle, Tool: "send_email",
			Audience: audience, CooldownSeconds: &zero,
			Args: map[string]any{"to_email": "{{.RecipientEmail}}", "subject": name},
		}
	}
	s.clientConfig = &clientconfig.Bundle{ApprovalAlerts: []clientconfig.ApprovalAlertRule{
		rule("email-participants", clientconfig.ApprovalAlertAudienceParticipants),
		rule("email-owner", clientconfig.ApprovalAlertAudienceOwner),
	}}
	s.approvalAlertEnv = func(string) string { return "" }

	s.fireApprovalAlerts(&store.Approval{
		ID: "ap-owner-gone", ConversationID: conv.ID, UserEmail: mate, ToolName: "mcp_pubmatic_update_deal", MCPServer: "pubmatic",
	}, owner, "")
	s.background.wg.Wait()

	calls := broker.snapshot()
	got := make([]string, 0, len(calls))
	for _, c := range calls {
		got = append(got, c.Args["subject"].(string)+" -> "+c.Args["to_email"].(string))
	}
	if want := []string{"email-participants -> " + mate}; !slices.Equal(got, want) {
		t.Fatalf("sent %v, want %v (nothing to the disabled owner)", got, want)
	}
}
