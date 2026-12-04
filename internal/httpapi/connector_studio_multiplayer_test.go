package httpapi

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// A connector saved from a multiplayer chat is added to the chat's connectors
// and its account becomes the saver's own seat for it. Nothing else changes:
// the connectors already on, the owner's seats and every participant's seats
// are kept. The caller's view of the chat hides part of the stored row (a
// participant sees no enabled list and only their own seats; the owner sees
// no participant's seats), so a save that wrote that view back would drop
// what the view hides.
func TestConnectorStudioSaveKeepsMultiplayerConnectorsAndSeats(t *testing.T) {
	t.Parallel()

	const (
		owner = "owner@x.com"
		mate  = "mate@x.com"
		other = "other@x.com"
	)
	s := serverFixtureOn(t, fleetdb.New(t))
	seedUsers(t, s, owner, mate, other)
	st := s.concreteStore(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, owner, "Shared", "default", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{mate, other}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if err := st.SetOptionalMCPServers(ctx, owner, conv.ID, []string{"gamma", "jira"}); err != nil {
		t.Fatalf("SetOptionalMCPServers: %v", err)
	}
	if err := st.SetConversationMCPAccounts(ctx, owner, conv.ID, map[string]string{
		"gamma": "work",
		store.MultiplayerMCPAccountPrefix(mate) + "jira":   "mate-jira",
		store.MultiplayerMCPAccountPrefix(other) + "gamma": "other-gamma",
	}); err != nil {
		t.Fatalf("SetConversationMCPAccounts: %v", err)
	}

	s.remoteMCP = remotemcp.NewService(newMemRemoteMCPStore(), remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})

	// save runs an approved create_custom_connector as user, on the view of
	// the chat the approval path loads for them, and returns that view.
	save := func(user, name, account string) *store.Conversation {
		t.Helper()
		view, err := s.getOwnedOrMultiplayerConversation(ctx, user, conv.ID)
		if err != nil || view == nil {
			t.Fatalf("load %s's view of the chat: %v, %v", user, view, err)
		}
		if _, err := s.newConnectorStudioHandler(view, user)(ctx, tools.ConnectorStudioParams{
			Action:    tools.ConnectorStudioActionCreateCustom,
			Name:      name,
			Account:   account,
			URL:       "https://" + name + ".example.com",
			Transport: "http_tools",
			CustomTools: []tools.ConnectorStudioToolSpec{{
				Name:        "list_items",
				Description: "List items.",
				Method:      "GET",
				URL:         "https://" + name + ".example.com/v1/items",
			}},
		}); err != nil {
			t.Fatalf("create_custom_connector as %s: %v", user, err)
		}
		return view
	}
	stored := func() *store.Conversation {
		t.Helper()
		c, err := st.Get(ctx, owner, conv.ID)
		if err != nil || c == nil {
			t.Fatalf("Get: %v, %v", c, err)
		}
		return c
	}

	// A participant saves one.
	mateView := save(mate, "acme_ads", "team")
	got := stored()
	if want := []string{"acme_ads", "gamma", "jira"}; !slices.Equal(got.OptionalMCPServersEnabled, want) {
		t.Fatalf("connectors after a participant's save = %v, want %v", got.OptionalMCPServersEnabled, want)
	}
	wantSeats := map[string]string{
		"gamma": "work",
		store.MultiplayerMCPAccountPrefix(mate) + "jira":     "mate-jira",
		store.MultiplayerMCPAccountPrefix(mate) + "acme_ads": "team",
		store.MultiplayerMCPAccountPrefix(other) + "gamma":   "other-gamma",
	}
	if !maps.Equal(got.RawMCPAccounts, wantSeats) {
		t.Fatalf("seats after a participant's save = %v, want %v", got.RawMCPAccounts, wantSeats)
	}
	// The rest of the participant's turn sees the connector on and its seat,
	// in the participant's own view of the chat.
	if len(mateView.OptionalMCPServersEnabled) != 0 || !slices.Contains(mateView.ParticipantOptionalMCPServers, "acme_ads") {
		t.Fatalf("participant's view after the save: enabled %v, participant list %v; want acme_ads in the participant list only",
			mateView.OptionalMCPServersEnabled, mateView.ParticipantOptionalMCPServers)
	}
	if want := map[string]string{"jira": "mate-jira", "acme_ads": "team"}; !maps.Equal(mateView.MCPAccounts, want) {
		t.Fatalf("participant's view seats after the save = %v, want %v", mateView.MCPAccounts, want)
	}

	// The owner saves one.
	ownerView := save(owner, "beta_ads", "main")
	got = stored()
	if want := []string{"acme_ads", "beta_ads", "gamma", "jira"}; !slices.Equal(got.OptionalMCPServersEnabled, want) {
		t.Fatalf("connectors after the owner's save = %v, want %v", got.OptionalMCPServersEnabled, want)
	}
	wantSeats["beta_ads"] = "main"
	if !maps.Equal(got.RawMCPAccounts, wantSeats) {
		t.Fatalf("seats after the owner's save = %v, want %v", got.RawMCPAccounts, wantSeats)
	}
	if want := map[string]string{"gamma": "work", "beta_ads": "main"}; !maps.Equal(ownerView.MCPAccounts, want) {
		t.Fatalf("owner's view seats after the save = %v, want %v", ownerView.MCPAccounts, want)
	}
}
