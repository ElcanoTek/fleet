package httpapi

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

const (
	mpConnOwner = "owner@x.com"
	mpConnMate  = "mate@x.com"
	mpConnOther = "other@x.com"
)

// mpConnectorChat is a Multiplayer chat on the real store with gamma and jira
// on, a seat of the owner's and one of each participant's, and a Connector
// Builder that saves custom connectors.
type mpConnectorChat struct {
	t    *testing.T
	s    *Server
	st   *store.Store
	conv *store.Conversation
}

func newMPConnectorChat(t *testing.T) *mpConnectorChat {
	t.Helper()
	s := serverFixtureOn(t, fleetdb.New(t))
	seedUsers(t, s, mpConnOwner, mpConnMate, mpConnOther)
	st := s.concreteStore(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, mpConnOwner, "Shared", "default", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, mpConnOwner, conv.ID, true, []string{mpConnMate, mpConnOther}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if err := st.SetOptionalMCPServers(ctx, mpConnOwner, conv.ID, []string{"gamma", "jira"}); err != nil {
		t.Fatalf("SetOptionalMCPServers: %v", err)
	}
	if err := st.SetConversationMCPAccounts(ctx, mpConnOwner, conv.ID, mpConnStartSeats()); err != nil {
		t.Fatalf("SetConversationMCPAccounts: %v", err)
	}
	s.remoteMCP = remotemcp.NewService(newMemRemoteMCPStore(), remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})
	return &mpConnectorChat{t: t, s: s, st: st, conv: conv}
}

func mpConnStartSeats() map[string]string {
	return map[string]string{
		"gamma": "work",
		store.MultiplayerMCPAccountPrefix(mpConnMate) + "jira":   "mate-jira",
		store.MultiplayerMCPAccountPrefix(mpConnOther) + "gamma": "other-gamma",
	}
}

// view loads user's view of the chat the way the approval path does.
func (c *mpConnectorChat) view(user string) *store.Conversation {
	c.t.Helper()
	v, err := c.s.getOwnedOrMultiplayerConversation(context.Background(), user, c.conv.ID)
	if err != nil || v == nil {
		c.t.Fatalf("load %s's view of the chat: %v, %v", user, v, err)
	}
	return v
}

// save runs an approved create_custom_connector as user on view.
func (c *mpConnectorChat) save(view *store.Conversation, user, name, account string) {
	c.t.Helper()
	if _, err := c.s.newConnectorStudioHandler(view, user)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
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
		c.t.Fatalf("create_custom_connector as %s: %v", user, err)
	}
}

// stored is the chat's row as stored, seen by its owner, with every seat.
func (c *mpConnectorChat) stored() *store.Conversation {
	c.t.Helper()
	got, err := c.st.Get(context.Background(), mpConnOwner, c.conv.ID)
	if err != nil || got == nil {
		c.t.Fatalf("Get: %v, %v", got, err)
	}
	return got
}

func (c *mpConnectorChat) wantStored(when string, enabled []string, seats map[string]string) {
	c.t.Helper()
	got := c.stored()
	if !slices.Equal(got.OptionalMCPServersEnabled, enabled) {
		c.t.Fatalf("connectors %s = %v, want %v", when, got.OptionalMCPServersEnabled, enabled)
	}
	if !maps.Equal(got.RawMCPAccounts, seats) {
		c.t.Fatalf("seats %s = %v, want %v", when, got.RawMCPAccounts, seats)
	}
}

// A connector saved from a multiplayer chat is added to the chat's connectors
// and its account becomes the saver's own seat for it. Nothing else changes:
// the connectors already on, the owner's seats and every participant's seats
// are kept. The caller's view of the chat hides part of the stored row (a
// participant sees no enabled list and only their own seats; the owner sees
// no participant's seats), so a save that wrote that view back would drop
// what the view hides.
func TestConnectorStudioSaveKeepsMultiplayerConnectorsAndSeats(t *testing.T) {
	t.Parallel()
	c := newMPConnectorChat(t)

	// A participant saves one.
	mateView := c.view(mpConnMate)
	c.save(mateView, mpConnMate, "acme_ads", "team")
	seats := mpConnStartSeats()
	seats[store.MultiplayerMCPAccountPrefix(mpConnMate)+"acme_ads"] = "team"
	c.wantStored("after a participant's save", []string{"acme_ads", "gamma", "jira"}, seats)
	// The rest of the participant's turn sees the connector on and its seat,
	// in the participant's own view of the chat.
	if want := []string{"acme_ads", "gamma", "jira"}; len(mateView.OptionalMCPServersEnabled) != 0 || !slices.Equal(mateView.ParticipantOptionalMCPServers, want) {
		t.Fatalf("participant's view after the save: enabled %v, participant list %v; want none and %v",
			mateView.OptionalMCPServersEnabled, mateView.ParticipantOptionalMCPServers, want)
	}
	if want := map[string]string{"jira": "mate-jira", "acme_ads": "team"}; !maps.Equal(mateView.MCPAccounts, want) {
		t.Fatalf("participant's view seats after the save = %v, want %v", mateView.MCPAccounts, want)
	}

	// A participant saves one the chat already has on, from a view loaded
	// before acme_ads was turned on: only their seat is added, and their view
	// takes the stored list.
	staleView := c.view(mpConnMate)
	staleView.ParticipantOptionalMCPServers = []string{"gamma", "jira"}
	c.save(staleView, mpConnMate, "gamma", "mate_gamma")
	seats[store.MultiplayerMCPAccountPrefix(mpConnMate)+"gamma"] = "mate_gamma"
	c.wantStored("after a participant's save of a connector already on", []string{"acme_ads", "gamma", "jira"}, seats)
	if want := []string{"acme_ads", "gamma", "jira"}; !slices.Equal(staleView.ParticipantOptionalMCPServers, want) {
		t.Fatalf("participant's view after saving a connector already on = %v, want %v", staleView.ParticipantOptionalMCPServers, want)
	}

	// The owner saves one.
	ownerView := c.view(mpConnOwner)
	c.save(ownerView, mpConnOwner, "beta_ads", "main")
	seats["beta_ads"] = "main"
	c.wantStored("after the owner's save", []string{"acme_ads", "beta_ads", "gamma", "jira"}, seats)
	if want := []string{"acme_ads", "beta_ads", "gamma", "jira"}; !slices.Equal(ownerView.OptionalMCPServersEnabled, want) {
		t.Fatalf("owner's view connectors after the save = %v, want %v", ownerView.OptionalMCPServersEnabled, want)
	}
	if want := map[string]string{"gamma": "work", "beta_ads": "main"}; !maps.Equal(ownerView.MCPAccounts, want) {
		t.Fatalf("owner's view seats after the save = %v, want %v", ownerView.MCPAccounts, want)
	}
}

// A participant removed from the chat after their turn loaded it saves a
// connector: the connector is saved to their own connections, but the chat is
// not changed. The chat is merged from a fresh read made as the caller, never
// from the copy the turn started with.
func TestConnectorStudioSaveByARemovedParticipantLeavesTheChat(t *testing.T) {
	t.Parallel()
	c := newMPConnectorChat(t)

	mateView := c.view(mpConnMate)
	if _, err := c.st.UpdateConversationMultiplayerAccess(context.Background(), mpConnOwner, c.conv.ID, nil, []string{mpConnMate}); err != nil {
		t.Fatalf("remove the participant: %v", err)
	}
	c.save(mateView, mpConnMate, "acme_ads", "team")
	c.wantStored("after a removed participant's save", []string{"gamma", "jira"}, mpConnStartSeats())
	if slices.Contains(mateView.ParticipantOptionalMCPServers, "acme_ads") || mateView.MCPAccounts["acme_ads"] != "" {
		t.Fatalf("removed participant's view = %v, %v; want it unchanged", mateView.ParticipantOptionalMCPServers, mateView.MCPAccounts)
	}
}

// removedAfterReadStore is the real store that removes a participant from the
// chat right after it reads the chat for them: the owner's removal lands
// between the save's read and its writes.
type removedAfterReadStore struct {
	*store.Store
	once   sync.Once
	remove func()
}

func (s *removedAfterReadStore) GetMultiplayerConversation(ctx context.Context, callerEmail, convID string) (*store.Conversation, error) {
	c, err := s.Store.GetMultiplayerConversation(ctx, callerEmail, convID)
	s.once.Do(s.remove)
	return c, err
}

// A participant removed between the save's read and its writes changes
// nothing: the writes are authorized as the caller, whom the store now
// refuses, not as the owner.
func TestConnectorStudioSaveWritesAsTheCaller(t *testing.T) {
	t.Parallel()
	c := newMPConnectorChat(t)

	mateView := c.view(mpConnMate)
	c.s.store = &removedAfterReadStore{Store: c.st, remove: func() {
		if _, err := c.st.UpdateConversationMultiplayerAccess(context.Background(), mpConnOwner, c.conv.ID, nil, []string{mpConnMate}); err != nil {
			t.Errorf("remove the participant: %v", err)
		}
	}}
	c.save(mateView, mpConnMate, "acme_ads", "team")
	c.wantStored("after a save by a participant removed mid-save", []string{"gamma", "jira"}, mpConnStartSeats())
}

// failingSeatStore is the real store whose seat writes fail.
type failingSeatStore struct{ *store.Store }

func (failingSeatStore) SetConversationMCPAccounts(context.Context, string, string, map[string]string) error {
	return errors.New("injected: seat write failed")
}

// When the saver's seat cannot be stored, the connector is not turned on: on,
// without its seat, it would run on another of the saver's accounts.
func TestConnectorStudioSaveWithAFailedSeatWriteLeavesTheConnectorOff(t *testing.T) {
	t.Parallel()
	c := newMPConnectorChat(t)
	c.s.store = failingSeatStore{c.st}

	mateView := c.view(mpConnMate)
	c.save(mateView, mpConnMate, "acme_ads", "team")
	c.wantStored("after a save whose seat write failed", []string{"gamma", "jira"}, mpConnStartSeats())
	if slices.Contains(mateView.ParticipantOptionalMCPServers, "acme_ads") || mateView.MCPAccounts["acme_ads"] != "" {
		t.Fatalf("participant's view = %v, %v; want acme_ads neither on nor seated", mateView.ParticipantOptionalMCPServers, mateView.MCPAccounts)
	}
}

// A connector name inside the multiplayer seat keyspace (connect_mcp accepts
// any name) is not turned on: its seat key would be another person's.
func TestEnableConnectorNeverWritesAnotherPersonsSeat(t *testing.T) {
	t.Parallel()
	c := newMPConnectorChat(t)

	name := " MP-User:" + mpConnMate + ":jira "
	ownerView := c.view(mpConnOwner)
	c.s.enableConnectorOnConversation(context.Background(), mpConnOwner, ownerView, name, "work")
	c.wantStored("after the owner enabled "+name, []string{"gamma", "jira"}, mpConnStartSeats())
	if want := []string{"gamma", "jira"}; !slices.Equal(ownerView.OptionalMCPServersEnabled, want) || len(ownerView.MCPAccounts) != 1 {
		t.Fatalf("owner's view = %v, %v; want it unchanged", ownerView.OptionalMCPServersEnabled, ownerView.MCPAccounts)
	}
}
