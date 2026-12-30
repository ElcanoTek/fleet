package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

// A push names the call by its readable card title when there is one, else by
// the tool in the words the web card uses, and never by its arguments.
func TestApprovalPushLabel(t *testing.T) {
	t.Parallel()

	names := func(server string) string { return map[string]string{"pubmatic_mcp": "PubMatic"}[server] }
	for name, tc := range map[string]struct {
		a    store.Approval
		want string
	}{
		"a describer's card": {store.Approval{ToolName: "mcp_deals_create_deal", MCPServer: "deals", CardJSON: `{"title":"Create 24 deals on PubMatic","items":[]}`}, "Create 24 deals on PubMatic"},
		"display name":       {store.Approval{ToolName: "mcp_pubmatic_mcp_update_deal", MCPServer: "pubmatic_mcp"}, "Update deal · PubMatic"},
		"no display name":    {store.Approval{ToolName: "mcp_deal_sheet_next_id", MCPServer: "deal_sheet"}, "Next id · Deal sheet"},
		"a named account":    {store.Approval{ToolName: "mcp_pubmatic_mcp_client_a_update_deal", MCPServer: "pubmatic_mcp", MCPAccount: "client-a"}, "Update deal · PubMatic"},
		"no server on row":   {store.Approval{ToolName: "mcp_deals_create_deal"}, "Deals create deal"},
		"native":             {store.Approval{ToolName: "send_email"}, "Send email"},
		"server differs":     {store.Approval{ToolName: "send_email", MCPServer: "sendgrid"}, "Send email"},
		"only separators":    {store.Approval{ToolName: "__"}, "__"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.a.ArgsJSON = `{"secret_arg":"x"}`
			if got := approvalPushLabel(&tc.a, names); got != tc.want {
				t.Fatalf("label = %q, want %q", got, tc.want)
			}
		})
	}
}

// chatPushTitle against the real store: who may see the name, and when there
// is none worth showing.
func TestChatPushTitle(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	ctx := context.Background()
	st := s.concreteStore(t)
	const owner = "u@x.com"
	seedUsers(t, s, owner, "other@x.com")
	chat := func(title string, lockdown bool) string {
		t.Helper()
		c, err := st.CreateConversation(ctx, owner, title, "victoria", "m", lockdown)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	named := chat("  Dell\n pacing ", false)
	for name, tc := range map[string]struct{ user, id, want string }{
		"named, on one line": {owner, named, "Dell pacing"},
		"cannot open it":     {"other@x.com", named, ""},
		"placeholder":        {owner, chat(defaultConversationTitle, false), ""},
		"lockdown":           {owner, chat("Secret plan", true), ""},
		"gone":               {owner, "00000000-0000-0000-0000-000000000000", ""},
	} {
		if got := s.chatPushTitle(ctx, tc.user, tc.id); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := s.chatPushTitle(ctx, owner, chat(strings.Repeat("é", 300), false)); len([]rune(got)) != approvalAlertTitleMaxRunes {
		t.Errorf("a long title is %d characters, want it cut to %d", len([]rune(got)), approvalAlertTitleMaxRunes)
	}
	// FLEET_LOCKDOWN_ONLY covers a chat made before the switch.
	s.cfg.LockdownOnly = true
	if got := s.chatPushTitle(ctx, owner, named); got != "" {
		t.Errorf("under FLEET_LOCKDOWN_ONLY the push named the chat %q", got)
	}
}

type unreadableStore struct{ chatStore }

func (unreadableStore) Get(context.Context, string, string) (*store.Conversation, error) {
	return nil, errors.New("database is down")
}

// A card that waits for a decision pushes once, even when the chat's title
// cannot be read. A draft on display waits for nobody and pushes nothing.
func TestApprovalStagerFirePushNotification(t *testing.T) {
	t.Parallel()

	(&approvalStager{userEmail: "u@example.com"}).firePushNotification(&store.Approval{ToolName: "send_email"}) // push off

	relay, svc := newPushRelay(t)
	s := &Server{store: unreadableStore{}, push: svc}
	for _, a := range []*approvalStager{
		{userEmail: "u@example.com", conversationID: "c1", push: svc, bg: &s.background, chatPushTitle: s.chatPushTitle, connectorName: s.connectorDisplayName},
		{userEmail: "u@example.com", conversationID: "c1", push: svc, bg: &s.background},
	} {
		a.firePushNotification(&store.Approval{ToolName: "send_email"})
		a.firePushNotification(&store.Approval{ToolName: previewEmailToolName})
		a.firePushNotification(nil)
	}
	s.background.StopAndWait()
	if got := relay.seen(); len(got) != 2 || got[0] != "high" || got[1] != "high" {
		t.Fatalf("pushes = %v, want one high-urgency push from each stager, for send_email", got)
	}
}
