package httpapi

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Not parallel: installs a process-wide agent policy.
func TestConnectorAccess(t *testing.T) {
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"execute_plan"},
		ParallelSafeTools:    []string{"mcp_dsp_list_deals", "mcp_dsp_get_deal"},
	})
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })

	for name, tc := range map[string]struct {
		tools, mutating, hidden []string
		account                 string
		want                    string
	}{
		"every tool declared read-only":      {tools: []string{"list_deals", "get_deal"}, want: connectorAccessReadOnly},
		"a named account reads the same":     {tools: []string{"list_deals"}, account: "seat2", want: connectorAccessReadOnly},
		"critical beside read-only":          {tools: []string{"list_deals", "execute_plan"}, want: connectorAccessMixed},
		"critical only":                      {tools: []string{"execute_plan"}, want: connectorAccessWrite},
		"the server says it mutates":         {tools: []string{"rename"}, mutating: []string{"rename"}, want: connectorAccessWrite},
		"one undeclared tool: not read-only": {tools: []string{"list_deals", "sync"}, want: connectorAccessUndeclared},
		"a hidden write tool is not granted": {tools: []string{"list_deals", "execute_plan"}, hidden: []string{"mcp_dsp_execute_plan"}, want: connectorAccessReadOnly},
	} {
		t.Run(name, func(t *testing.T) {
			info := agent.OptionalServerInfo{Name: "dsp", Tools: tc.tools, MutatingTools: tc.mutating, SelectedAccount: tc.account}
			if got := connectorAccess(info, tc.hidden, nil); got != tc.want {
				t.Errorf("connectorAccess = %q, want %q", got, tc.want)
			}
		})
	}
}

// The card says what each connector can do, that it is for this conversation,
// and which of the requested connectors were on already (not asked for again).
func TestEnableMCPConnectorsCard_AccessScopeAndAlreadyEnabled(t *testing.T) {
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"post_message"},
		ParallelSafeTools:    []string{"mcp_slack_list_channels", "mcp_hubspot_get_contact"},
	})
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })

	st := newEnableMCPTestStore()
	conv, _ := st.CreateConversation(context.Background(), "alice@example.com", "Test", "victoria", "m", false)
	conv.OptionalMCPServersEnabled = []string{"drive"}
	srv := &Server{
		cfg: &config.Config{},
		agent: &enableMCPTestEngine{
			fakeEngine: &fakeEngine{},
			catalog: []agent.OptionalServerInfo{
				{Name: "slack", DisplayName: "Slack", ToolCount: 2, Tools: []string{"list_channels", "post_message"}},
				{Name: "hubspot", DisplayName: "HubSpot CRM", ToolCount: 1, Tools: []string{"get_contact"}},
				{Name: "drive", DisplayName: "Google Drive", ToolCount: 1, Tools: []string{"search"}},
			},
			alwaysOn: []agent.AlwaysOnServerInfo{{Name: "pages", DisplayName: "Pages", Available: true}},
		},
		store:    st,
		inflight: make(map[string]inflightEntry),
	}
	buf := newTurnBuffer(conv.ID, "turn-1")
	stager := &approvalStager{ctx: context.Background(), store: st, conversationID: conv.ID, userEmail: "alice@example.com", sink: buf}
	handler := srv.newEnableMCPConnectorsHandler(conv, "alice@example.com", buf, stager)
	stage := func(connectors ...string) map[string]any {
		t.Helper()
		res, err := handler(context.Background(), "call", tools.EnableMCPConnectorsParams{Connectors: connectors})
		if err != nil || res.Status != "approval_required" {
			t.Fatalf("handler(%v) = %+v, %v", connectors, res, err)
		}
		appr, _ := st.GetApproval(context.Background(), "alice@example.com", res.ApprovalID)
		return summarizeEnableMCPConnectorsInput(appr.ToolName, appr.ArgsJSON)
	}

	got := stage("slack", "drive", "pages")
	for key, want := range map[string]any{
		"connectors":             []string{"slack"},
		"labels":                 []string{"slack"},
		"access":                 []string{connectorAccessMixed},
		"scope":                  "conversation",
		"already_enabled_labels": []string{"pages", "Google Drive (drive)"},
	} {
		if !reflect.DeepEqual(got[key], want) {
			t.Errorf("summary[%q] = %#v, want %#v", key, got[key], want)
		}
	}

	// A card that replaces it keeps each connector's own access level.
	got = stage("hubspot")
	if !reflect.DeepEqual(got["access"], []string{connectorAccessMixed, connectorAccessReadOnly}) {
		t.Errorf("merged access = %v for %v", got["access"], got["labels"])
	}
}

// A connector turned on in the Tools picker after an older card asked for it
// is not asked for again by the card that replaces it.
func TestMergeStagedConnectors_DropsOnesEnabledSince(t *testing.T) {
	t.Parallel()
	older, _ := json.Marshal(stagedEnableMCPConnectorsArgs{Connectors: []string{"slack"}, DisplayNames: map[string]string{"slack": "Slack"}})
	var got stagedEnableMCPConnectorsArgs
	raw := mergeStagedEnableMCPConnectorsArgs(stagedEnableMCPConnectorsArgs{Connectors: []string{"hubspot"}}, []string{string(older)}, map[string]bool{"slack": true})
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Connectors, []string{"hubspot"}) || !slices.Equal(got.AlreadyEnabled, []string{"slack"}) {
		t.Fatalf("merged = %+v", got)
	}
}
