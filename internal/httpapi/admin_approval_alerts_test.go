package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/store"
)

func approvalAlertsFixture(t *testing.T) (*Server, http.Handler, *alertRecordingBroker) {
	t.Helper()
	s := memberFixture(t, "boss@x.com", "user@x.com")
	setRole(t, s, "boss@x.com", "admin", "")
	broker := &alertRecordingBroker{}
	catalog := []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email"}},
	}
	s.agent = newAlertEngine(broker, catalog)
	s.clientConfig = &clientconfig.Bundle{
		Branding: clientconfig.Branding{AppName: "Acme Fleet"},
		MCPCatalog: []clientconfig.ServerDef{
			{Name: "ses_outbound", DisplayName: "Outbound Email", Tools: []string{"send_email"}},
		},
		RemoteMCPCatalog: []clientconfig.RemoteMCPCatalogEntry{
			{Name: "slack", DisplayName: "Slack"},
		},
		ApprovalAlerts: []clientconfig.ApprovalAlertRule{
			{
				Name:       "slack-channel",
				EnabledEnv: []string{"FLEET_APPROVAL_ALERT_SLACK_CHANNEL"},
				Server:     "slack",
				Source:     clientconfig.ApprovalAlertSourceRemote,
				Tool:       "slack_send_message",
				Audience:   clientconfig.ApprovalAlertAudienceOnce,
				Args: map[string]any{
					"channel_id": "",
					"message":    "Approval waiting in {{.ConversationTitle}}",
				},
			},
			{
				Name:     "email-owner",
				Server:   "ses_outbound",
				Source:   clientconfig.ApprovalAlertSourceBundle,
				Tool:     "send_email",
				Audience: clientconfig.ApprovalAlertAudienceParticipants,
				Args: map[string]any{
					"to_email": "{{.RecipientEmail}}",
					"subject":  "[{{.AppName}}] Approval needed",
					"content":  "Waiting on {{.ToolLabel}}",
					"private":  true,
				},
			},
		},
	}
	s.approvalAlertEnv = func(string) string { return "" }
	return s, s.Routes(), broker
}

func TestAdminApprovalAlerts_AuthAndMethods(t *testing.T) {
	t.Parallel()

	_, h, _ := approvalAlertsFixture(t)
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if w := do(t, h, m, "/admin/approval-alerts", map[string]any{"rules": []any{}}, "user@x.com"); w.Code != http.StatusForbidden {
			t.Fatalf("member %s /admin/approval-alerts: got %d want 403", m, w.Code)
		}
	}
	if w := do(t, h, http.MethodPost, "/admin/approval-alerts/test", map[string]any{}, "user@x.com"); w.Code != http.StatusForbidden {
		t.Fatalf("member POST /admin/approval-alerts/test: got %d want 403", w.Code)
	}
	if w := do(t, h, http.MethodPatch, "/admin/approval-alerts", nil, "boss@x.com"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH /admin/approval-alerts: got %d want 405", w.Code)
	}
	if w := do(t, h, http.MethodGet, "/admin/approval-alerts/test", nil, "boss@x.com"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /admin/approval-alerts/test: got %d want 405", w.Code)
	}
}

func TestAdminApprovalAlerts_CRUDValidationAndLiveDispatch(t *testing.T) {
	t.Parallel()

	s, h, broker := approvalAlertsFixture(t)

	// 1. Initial GET returns manifest defaults, env_gates, and discovered servers.
	w := do(t, h, http.MethodGet, "/admin/approval-alerts", nil, "boss@x.com")
	if w.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", w.Code, w.Body.String())
	}
	var view adminApprovalAlertsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if view.Source != "manifest" {
		t.Fatalf("source = %q, want manifest", view.Source)
	}
	if len(view.Rules) != 2 || len(view.ManifestRules) != 2 {
		t.Fatalf("rules=%d manifest=%d, want 2", len(view.Rules), len(view.ManifestRules))
	}
	if view.EnvGates["slack-channel"] {
		t.Fatalf("expected slack-channel env gate to be false when env var unset")
	}
	if !view.EnvGates["email-owner"] {
		t.Fatalf("expected email-owner env gate to be true")
	}
	if len(view.AvailableServers) < 2 {
		t.Fatalf("expected at least 2 available servers (ses_outbound + slack), got %+v", view.AvailableServers)
	}

	// 2. Validation rejects unknown template variable, bad source, unknown bundle tool.
	badPayloads := []map[string]any{
		{"rules": []map[string]any{{"name": "bad-var", "server": "ses_outbound", "source": "bundle", "tool": "send_email", "args": map[string]any{"to_email": "{{.NoSuchField}}"}}}},
		{"rules": []map[string]any{{"name": "bad-src", "server": "ses_outbound", "source": "bogus", "tool": "send_email", "args": map[string]any{"to_email": "{{.RecipientEmail}}"}}}},
		{"rules": []map[string]any{{"name": "bad-tool", "server": "ses_outbound", "source": "bundle", "tool": "not_allowed", "args": map[string]any{"to_email": "{{.RecipientEmail}}"}}}},
	}
	for i, payload := range badPayloads {
		if bw := do(t, h, http.MethodPut, "/admin/approval-alerts", payload, "boss@x.com"); bw.Code != http.StatusBadRequest {
			t.Fatalf("bad payload %d: got %d want 400 (body: %s)", i, bw.Code, bw.Body.String())
		}
	}

	// 3. PUT saves admin override, even after ScrubConnectorRuntimeDefinitions().
	s.clientConfig.ScrubConnectorRuntimeDefinitions()
	customCooldown := 0
	putBody := map[string]any{
		"rules": []map[string]any{
			{
				"name":             "custom-email",
				"server":           "ses_outbound",
				"source":           "auto",
				"tool":             "send_email",
				"audience":         "actor",
				"cooldown_seconds": customCooldown,
				"args": map[string]any{
					"to_email": "{{.RecipientEmail}}",
					"subject":  "CUSTOM: {{.ToolLabel}}",
					"private":  true,
				},
			},
		},
	}
	pw := do(t, h, http.MethodPut, "/admin/approval-alerts", putBody, "boss@x.com")
	if pw.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", pw.Code, pw.Body.String())
	}
	var saved adminApprovalAlertsResponse
	if err := json.Unmarshal(pw.Body.Bytes(), &saved); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	if saved.Source != "admin" || saved.UpdatedBy != "boss@x.com" || len(saved.Rules) != 1 || saved.Rules[0].Name != "custom-email" {
		t.Fatalf("unexpected saved view: %+v", saved)
	}

	// 4. fireApprovalAlerts uses the admin override live (and resolves source:auto post-scrub).
	s.fireApprovalAlerts(&store.Approval{
		ID:             "ap-1",
		ConversationID: "conv-1",
		UserEmail:      "user@x.com",
		ToolName:       "mcp_pubmatic_update_deal",
		MCPServer:      "pubmatic",
	}, "user@x.com", "Q4 deal")
	s.background.wg.Wait()

	calls := broker.snapshot()
	if len(calls) != 1 {
		t.Fatalf("expected 1 broker call from admin override, got %d", len(calls))
	}
	if calls[0].Args["subject"] != "CUSTOM: update_deal (pubmatic)" {
		t.Fatalf("expected custom subject from admin override, got %v", calls[0].Args["subject"])
	}

	// 5. PUT with empty rules explicitly disables all alerts (does not fall back to manifest).
	ew := do(t, h, http.MethodPut, "/admin/approval-alerts", map[string]any{"rules": []any{}}, "boss@x.com")
	if ew.Code != http.StatusOK {
		t.Fatalf("PUT empty: %d %s", ew.Code, ew.Body.String())
	}
	s.fireApprovalAlerts(&store.Approval{
		ID:             "ap-2",
		ConversationID: "conv-2",
		UserEmail:      "user@x.com",
		ToolName:       "mcp_pubmatic_update_deal",
		MCPServer:      "pubmatic",
	}, "user@x.com", "Q4 deal")
	s.background.wg.Wait()
	if len(broker.snapshot()) != 1 {
		t.Fatalf("expected empty admin override to suppress all alerts, got %d calls", len(broker.snapshot()))
	}

	// 6. DELETE reverts to bundle manifest defaults.
	dw := do(t, h, http.MethodDelete, "/admin/approval-alerts", nil, "boss@x.com")
	if dw.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", dw.Code, dw.Body.String())
	}
	var reverted adminApprovalAlertsResponse
	if err := json.Unmarshal(dw.Body.Bytes(), &reverted); err != nil {
		t.Fatalf("decode DELETE: %v", err)
	}
	if reverted.Source != "manifest" || len(reverted.Rules) != 2 {
		t.Fatalf("expected revert to manifest defaults, got %+v", reverted)
	}
}

func TestAdminApprovalAlerts_TestEndpoint(t *testing.T) {
	t.Parallel()

	_, h, broker := approvalAlertsFixture(t)

	// 1. Successful test delivery (twice in a row — bypasses cooldown).
	rule := map[string]any{
		"name":             "email-test",
		"server":           "ses_outbound",
		"source":           "bundle",
		"tool":             "send_email",
		"cooldown_seconds": 3600,
		"args": map[string]any{
			"to_email": "{{.RecipientEmail}}",
			"subject":  "Test {{.AppName}}",
			"content":  "Tool: {{.ToolLabel}}",
		},
	}
	for attempt := 0; attempt < 2; attempt++ {
		w := do(t, h, http.MethodPost, "/admin/approval-alerts/test", map[string]any{"rule": rule}, "boss@x.com")
		if w.Code != http.StatusOK {
			t.Fatalf("test attempt %d: %d %s", attempt, w.Code, w.Body.String())
		}
		var res adminApprovalAlertTestResponse
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode test response: %v", err)
		}
		if !res.OK || res.Code != "delivered" {
			t.Fatalf("attempt %d: got %+v, want ok/delivered", attempt, res)
		}
	}
	if len(broker.snapshot()) != 2 {
		t.Fatalf("expected 2 live test deliveries bypassing cooldown, got %d", len(broker.snapshot()))
	}
	if broker.snapshot()[0].Args["to_email"] != "boss@x.com" {
		t.Fatalf("expected test alert to target caller boss@x.com, got %v", broker.snapshot()[0].Args["to_email"])
	}

	// 2. Env-gate blocked rule reports env_gate_blocked without calling MCP.
	gatedRule := map[string]any{
		"name":        "gated",
		"enabled_env": []string{"UNSET_VAR"},
		"server":      "slack",
		"source":      "remote",
		"tool":        "slack_send_message",
		"args":        map[string]any{"channel_id": "C123", "message": "hi"},
	}
	gw := do(t, h, http.MethodPost, "/admin/approval-alerts/test", map[string]any{"rule": gatedRule}, "boss@x.com")
	if gw.Code != http.StatusOK {
		t.Fatalf("gated test: %d %s", gw.Code, gw.Body.String())
	}
	var gres adminApprovalAlertTestResponse
	if err := json.Unmarshal(gw.Body.Bytes(), &gres); err != nil {
		t.Fatalf("decode gated: %v", err)
	}
	if gres.OK || !gres.Skipped || gres.Code != "env_gate_blocked" || !strings.Contains(gres.Detail, "UNSET_VAR") {
		t.Fatalf("unexpected gated result: %+v", gres)
	}

	// 3. Inactive remote server reports skipped_inactive.
	darkRule := map[string]any{
		"name":   "dark-slack",
		"server": "slack",
		"source": "remote",
		"tool":   "slack_send_message",
		"args":   map[string]any{"channel_id": "C123", "message": "hi"},
	}
	dw := do(t, h, http.MethodPost, "/admin/approval-alerts/test", map[string]any{"rule": darkRule}, "boss@x.com")
	if dw.Code != http.StatusOK {
		t.Fatalf("dark test: %d %s", dw.Code, dw.Body.String())
	}
	var dres adminApprovalAlertTestResponse
	if err := json.Unmarshal(dw.Body.Bytes(), &dres); err != nil {
		t.Fatalf("decode dark: %v", err)
	}
	if dres.OK || !dres.Skipped || dres.Code != "skipped_inactive" {
		t.Fatalf("unexpected dark result: %+v", dres)
	}

	// 4. Broker error returns call_failed.
	broker.fail = func(string, string) (string, bool, error) {
		return "", false, errors.New("smtp timeout")
	}
	fw := do(t, h, http.MethodPost, "/admin/approval-alerts/test", map[string]any{"rule": rule}, "boss@x.com")
	if fw.Code != http.StatusOK {
		t.Fatalf("fail test: %d %s", fw.Code, fw.Body.String())
	}
	var fres adminApprovalAlertTestResponse
	if err := json.Unmarshal(fw.Body.Bytes(), &fres); err != nil {
		t.Fatalf("decode fail: %v", err)
	}
	if fres.OK || fres.Code != "call_failed" || fres.Detail != "" {
		t.Fatalf("unexpected fail result: %+v", fres)
	}
	_ = time.Second
}

func TestUserApprovalAlertPrefs_APIAndDispatchMute(t *testing.T) {
	t.Parallel()

	s, h, broker := approvalAlertsFixture(t)

	// 1. Member GET returns active rules (email-owner only, since slack-channel env gate is unset).
	gw := do(t, h, http.MethodGet, "/approval-alert-prefs", nil, "user@x.com")
	if gw.Code != http.StatusOK {
		t.Fatalf("GET /approval-alert-prefs: %d %s", gw.Code, gw.Body.String())
	}
	var prefs userApprovalAlertPrefsResponse
	if err := json.Unmarshal(gw.Body.Bytes(), &prefs); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if prefs.Muted || len(prefs.MutedRules) != 0 {
		t.Fatalf("expected unmuted default, got %+v", prefs)
	}
	if len(prefs.Rules) != 1 || prefs.Rules[0].Name != "email-owner" {
		t.Fatalf("expected 1 active rule (email-owner), got %+v", prefs.Rules)
	}

	// 2. Member mutes email-owner specifically; their approval does not fire email-owner.
	pw := do(t, h, http.MethodPut, "/approval-alert-prefs", map[string]any{
		"muted":       false,
		"muted_rules": []string{"email-owner"},
	}, "user@x.com")
	if pw.Code != http.StatusOK {
		t.Fatalf("PUT /approval-alert-prefs: %d %s", pw.Code, pw.Body.String())
	}
	s.fireApprovalAlerts(&store.Approval{
		ID:             "ap-muted",
		ConversationID: "conv-muted",
		UserEmail:      "user@x.com",
		ToolName:       "mcp_pubmatic_update_deal",
		MCPServer:      "pubmatic",
	}, "user@x.com", "Muted chat")
	s.background.wg.Wait()
	if len(broker.snapshot()) != 0 {
		t.Fatalf("expected muted user to receive 0 alerts, got %d", len(broker.snapshot()))
	}

	// 3. Another user (boss@x.com) is unaffected and still receives email-owner.
	s.fireApprovalAlerts(&store.Approval{
		ID:             "ap-unmuted",
		ConversationID: "conv-unmuted",
		UserEmail:      "boss@x.com",
		ToolName:       "mcp_pubmatic_update_deal",
		MCPServer:      "pubmatic",
	}, "boss@x.com", "Boss chat")
	s.background.wg.Wait()
	if len(broker.snapshot()) != 1 {
		t.Fatalf("expected unmuted user to receive 1 alert, got %d", len(broker.snapshot()))
	}
}

// The participants alert end to end, the way the ticket's case reaches it:
// the owner adds people to a Multiplayer chat through its own endpoint, which
// checks each address's shape and nothing else, and then a card in that chat
// fires the default participants email. Only people who can open the chat
// get one; an address with no account and a viewer do not.
func TestApprovalAlerts_ParticipantsEmailSkipsWhoCannotOpenTheChat(t *testing.T) {
	t.Parallel()

	s, h, broker := approvalAlertsFixture(t)
	seedUsers(t, s, "mate@x.com", "viewer@x.com")
	setRole(t, s, "viewer@x.com", "viewer", "")
	convID := createConv(t, h, "user@x.com", "Q4 deal")
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"multiplayer": true}, "user@x.com"); w.Code != http.StatusOK {
		t.Fatalf("turn on Multiplayer: %d %s", w.Code, w.Body.String())
	}
	add := map[string]any{"add": []string{"mate@x.com", "viewer@x.com", "external@outside.com"}}
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", add, "user@x.com"); w.Code != http.StatusOK {
		t.Fatalf("add participants: %d %s", w.Code, w.Body.String())
	}

	s.fireApprovalAlerts(&store.Approval{
		ID:             "ap-mp",
		ConversationID: convID,
		UserEmail:      "user@x.com",
		ToolName:       "mcp_pubmatic_update_deal",
		MCPServer:      "pubmatic",
	}, "user@x.com", "")
	s.background.wg.Wait()

	var got []string
	for _, c := range broker.snapshot() {
		if c.Server == "ses_outbound" {
			got = append(got, c.Args["to_email"].(string))
		}
	}
	if want := []string{"user@x.com", "mate@x.com"}; !slices.Equal(got, want) {
		t.Fatalf("emailed %v, want %v", got, want)
	}
}
