package httpapi

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// TestConnectorBuilderOffersTheExistingConnection keeps the guidance on
// existing_connections in step with what search_catalog returns and what a
// same-name create_custom_connector does. search_catalog listed the user's
// the_internet_login connector for the very site they asked for, and the model
// built a second one, the_internet, for the same site (#1928 QA round). So the
// connector-builder skill, the connector_studio description and the
// search_catalog tier_guidance tell the model to tell the user and ask (use it,
// update it under the same name, or create a separate one), and the facts they
// state hold: a connection is found by its URL's host and says how it is
// shared, a same-name save updates the user's own connector in place (keeping
// its credential and dropping its shares unless share_scope is "everyone"),
// and a save never changes a connector someone else owns (the user's own of
// that name takes its place in their chats).
func TestConnectorBuilderOffersTheExistingConnection(t *testing.T) {
	t.Parallel()

	checkExistingConnectionGuidance(t)

	const (
		alice   = "alice@example.com"
		bob     = "bob@example.com"
		siteURL = "https://the-internet.herokuapp.com/login"
		cred    = "existing-key-5151"
	)
	memStore := newMemRemoteMCPStore()
	memStore.servers["srv-the_internet_login"] = &store.RemoteMCPServer{
		ID: "srv-the_internet_login", UserEmail: alice, Name: "the_internet_login",
		URL: siteURL, Transport: store.RemoteMCPTransportHTTPTools, Status: store.RemoteMCPStatusConnected,
		AuthKind: store.RemoteMCPAuthAPIKey, APIKeyHeader: "Authorization", CustomTools: []store.CustomConnectorTool{{Name: "get_status", Method: "GET", URL: "https://the-internet.herokuapp.com/status"}},
	}
	memStore.apiKeys["srv-the_internet_login"] = cred
	memStore.shares["srv-the_internet_login"] = []string{store.GranteeEveryone, "carol@example.com"}
	memStore.servers["srv-the_internet_api"] = &store.RemoteMCPServer{
		ID: "srv-the_internet_api", UserEmail: alice, Name: "the_internet_api",
		URL: "https://the-internet.herokuapp.com/api", Transport: store.RemoteMCPTransportHTTPTools,
		Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
	}
	memStore.shares["srv-the_internet_api"] = []string{"carol@example.com", "dave@example.com"}
	memStore.servers["srv-bob-1"] = &store.RemoteMCPServer{
		ID: "srv-bob-1", UserEmail: bob, Name: "herokuapp_portal",
		URL: "https://the-internet.herokuapp.com", Transport: store.RemoteMCPTransportHTTPTools,
		Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthAPIKey, APIKeyHeader: "Authorization",
	}
	memStore.apiKeys["srv-bob-1"] = "bob-key-6262"
	memStore.shares["srv-bob-1"] = []string{store.GranteeEveryone}
	rmcp := remotemcp.NewService(memStore, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})
	chatSt := newFakeChatStore()
	conv, _ := chatSt.CreateConversation(context.Background(), alice, "Connect the-internet", "default", "", false)
	s := &Server{store: chatSt, remoteMCP: rmcp}

	res, err := s.newConnectorStudioHandler(conv, alice)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
		Action: tools.ConnectorStudioActionSearchCatalog,
		Query:  "the-internet.herokuapp.com",
	})
	if err != nil {
		t.Fatalf("search_catalog: %v", err)
	}
	out, _ := res.(map[string]any)
	checkExistingConnectionsResult(t, out, bob)

	save := func(t *testing.T, name, scope string) *store.RemoteMCPServer {
		t.Helper()
		srv, _, err := rmcp.AddCustomConnector(context.Background(), remotemcp.AddCustomConnectorInput{
			Email: alice, Name: name, BaseURL: siteURL, Transport: store.RemoteMCPTransportHTTPTools, ShareScope: scope,
			CustomTools: []store.CustomConnectorTool{{Name: "get_page", Method: "GET", URL: "https://the-internet.herokuapp.com/secure"}},
		})
		if err != nil {
			t.Fatalf("save %s: %v", name, err)
		}
		return srv
	}

	t.Run("a same-name save updates the connector in place", func(t *testing.T) {
		srv := save(t, "the_internet_login", "everyone")
		own, _ := rmcp.ListServers(context.Background(), alice)
		if srv.ID != "srv-the_internet_login" || len(own) != 2 {
			t.Fatalf("same-name save made %s, alice now has %d connectors; want the existing one updated", srv.ID, len(own))
		}
		if got := memStore.servers[srv.ID].CustomTools; len(got) != 1 || got[0].Name != "get_page" {
			t.Errorf("the save did not replace the tool list: %#v", got)
		}
		if memStore.apiKeys[srv.ID] != cred {
			t.Error("a save with no credentials on the same origin dropped the stored credential")
		}
		if g := memStore.shares[srv.ID]; !slices.Contains(g, store.GranteeEveryone) || !slices.Contains(g, "carol@example.com") {
			t.Errorf(`share_scope "everyone" did not keep the shares with everyone and carol: %v`, g)
		}
		save(t, "the_internet_login", "personal")
		if len(memStore.shares[srv.ID]) != 0 {
			t.Errorf("a personal save kept shares %v", memStore.shares[srv.ID])
		}
		if _, _, err := rmcp.AddCustomConnector(context.Background(), remotemcp.AddCustomConnectorInput{
			Email: alice, Name: "the_internet_login", BaseURL: "https://the-internet.example.com", Transport: store.RemoteMCPTransportHTTPTools,
			CustomTools: []store.CustomConnectorTool{{Name: "get_page", Method: "GET", URL: "https://the-internet.example.com/secure"}},
		}); err != nil {
			t.Fatalf("save to another host: %v", err)
		}
		if memStore.apiKeys[srv.ID] != "" {
			t.Error("a save with no credentials to another host kept the stored credential")
		}
	})

	t.Run("a save never changes someone else's connector", func(t *testing.T) {
		srv := save(t, "herokuapp_portal", "personal")
		if srv.ID == "srv-bob-1" || srv.UserEmail != alice {
			t.Fatalf("alice's save under bob's connector name changed bob's (%s, owner %s)", srv.ID, srv.UserEmail)
		}
		if memStore.apiKeys[srv.ID] != "" || srv.AuthKind != store.RemoteMCPAuthOpen {
			t.Errorf("alice's copy of bob's connector got a credential (auth %s)", srv.AuthKind)
		}
		if bobs := memStore.servers["srv-bob-1"]; bobs.UserEmail != bob || len(bobs.CustomTools) != 0 || !slices.Contains(memStore.shares["srv-bob-1"], store.GranteeEveryone) {
			t.Errorf("bob's connector changed: %#v, shares %v", bobs, memStore.shares["srv-bob-1"])
		}
		// Alice's own connector of that name takes the shared one's place.
		conns, err := rmcp.ConnectedServersForUser(context.Background(), alice)
		if err != nil {
			t.Fatalf("connected servers: %v", err)
		}
		var seats []string
		for _, c := range conns {
			if c.Name == "herokuapp_portal" {
				seats = append(seats, c.ID)
			}
		}
		if !slices.Equal(seats, []string{srv.ID}) {
			t.Errorf("alice's chats mount herokuapp_portal as %v, want only her own %s", seats, srv.ID)
		}
		// ...and search_catalog says so on bob's row, only while alice's own
		// is the one mounted.
		bobsHidden := func(t *testing.T) any {
			t.Helper()
			res, err := s.newConnectorStudioHandler(conv, alice)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
				Action: tools.ConnectorStudioActionSearchCatalog,
				Query:  "herokuapp_portal",
			})
			if err != nil {
				t.Fatalf("search_catalog: %v", err)
			}
			for _, e := range res.(map[string]any)["existing_connections"].([]map[string]any) {
				if e["scope"] == "shared" {
					return e["hidden_by"]
				}
			}
			t.Fatal("search_catalog lost bob's herokuapp_portal")
			return nil
		}
		if got := bobsHidden(t); got != "own" {
			t.Errorf("bob's herokuapp_portal, hidden by alice's own, has hidden_by %v", got)
		}
		checkHiddenSharedRowHasNoHint(t, s, conv, memStore, alice)
		memStore.servers[srv.ID].Status = store.RemoteMCPStatusError
		if got := bobsHidden(t); got != nil {
			t.Errorf("bob's herokuapp_portal is mounted while alice's own is in error, but has hidden_by %v", got)
		}
	})

	t.Run("a save that changes the transport drops the credential", func(t *testing.T) {
		memStore.servers["srv-the_internet_pw"] = &store.RemoteMCPServer{
			ID: "srv-the_internet_pw", UserEmail: alice, Name: "the_internet_pw",
			URL: siteURL, Transport: store.RemoteMCPTransportPlaywright, Status: store.RemoteMCPStatusConnected,
			AuthKind: store.RemoteMCPAuthAPIKey,
		}
		memStore.apiKeys["srv-the_internet_pw"] = `{"username":"tomsmith","password":"pw-bundle-7373"}`
		srv := save(t, "the_internet_pw", "personal")
		if srv.ID != "srv-the_internet_pw" {
			t.Fatalf("the save made %s, want srv-the_internet_pw updated", srv.ID)
		}
		if memStore.apiKeys[srv.ID] != "" || srv.AuthKind != store.RemoteMCPAuthOpen {
			t.Errorf("an http_tools save of a playwright connector kept its credential bundle as the key (auth %s)", srv.AuthKind)
		}
	})

	t.Run("of two shared connections with one name, the one not in use is marked", func(t *testing.T) {
		checkDuplicateSharedConnections(t, s, conv, memStore, alice)
	})

	t.Run("unreadable shares leave scope out", func(t *testing.T) {
		checkUnreadableShares(t, chatSt, conv, memStore, alice)
	})
}

// sharesErrStore is a memRemoteMCPStore whose share list cannot be read.
type sharesErrStore struct{ *memRemoteMCPStore }

func (sharesErrStore) ListRemoteMCPSharesByOwner(context.Context, string) (map[string][]string, error) {
	return nil, errors.New("shares unreadable")
}

// checkExistingConnectionGuidance checks that the skill's Step 1 and the
// connector_studio description say what to do with an existing connection.
func checkExistingConnectionGuidance(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("../clientconfig/builtin_skills/connector-builder/SKILL.md")
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	_, step1, ok := strings.Cut(string(raw), "### Step 1")
	if !ok {
		t.Fatal("connector-builder SKILL.md lost its Step 1 heading")
	}
	step1, _, _ = strings.Cut(step1, "### Step 2")
	_, rule, ok := strings.Cut(step1, "**Check `existing_connections` before you build anything.**")
	if !ok {
		t.Fatal("connector-builder SKILL.md Step 1 lost its \"Check `existing_connections` before you build anything\" rule")
	}
	rule, _, _ = strings.Cut(rule, "\n3. ")
	for _, want := range []string{
		"the site's host", "`personal`", "`people`", "`everyone`", "`shared`", "`owner`", "`shared_with_people`",
		"do not build another one silently", "`name` and `scope`",
		"**Use it as it is**", "No new connector and no credentials form", "**Tools** menu",
		"**Update it**", "same `name` and `account`", "in place", "whole `custom_tools` list",
		"transport stays the same", "same scheme, host and port", "when its `status` is `connected`", "`needs_reauth`", "changes the transport", "`session_id`", "`hidden_by`", "replaces all the stored credentials",
		`share_scope="everyone"`, "or none, makes it personal", "removes every share", "**Settings → Connections**",
		"**Create a separate one**", "new `name`", "can only be changed by its owner", "takes the shared one's place", "none of the owner's credentials", "drops them",
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("Step 1 existing-connection rule does not say %q", want)
		}
	}

	desc := tools.NewConnectorStudioTool(tools.OpenHostEgress()).Info().Description
	for _, want := range []string{
		"existing_connections", "do not build another one silently", "use it as is",
		"same 'name' and 'account'", "in place", "share_scope='everyone' keeps or makes it shared", "none of the owner's credentials", "a change of transport, scheme, host or port drops them", "'hidden_by'", "when its status is 'connected'", "'needs_reauth'",
		"or none, makes it personal", "'people'", "Settings → Connections",
		"new 'name'", "only be changed by its owner", "takes its place",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("connector_studio description does not say %q", want)
		}
	}
}

// checkExistingConnectionsResult checks search_catalog's tier_guidance and the
// scope of each connection the fixture holds for the site.
func checkExistingConnectionsResult(t *testing.T, out map[string]any, bob string) {
	t.Helper()
	g, _ := out["tier_guidance"].(string)
	for _, want := range []string{"do not build another one silently", "'people'", "same name and account", "or none, removes every share", "none of the owner's credentials", "takes its place", "hidden_by", "only when its status is 'connected'"} {
		if !strings.Contains(g, want) {
			t.Errorf("tier_guidance does not say %q", want)
		}
	}
	existing, _ := out["existing_connections"].([]map[string]any)
	byName := map[string]map[string]any{}
	for _, e := range existing {
		byName[e["name"].(string)] = e
	}
	if len(existing) != 3 {
		t.Fatalf("search by the site's host found %d connections, want alice's two and bob's shared one: %#v", len(existing), existing)
	}
	if own := byName["the_internet_login"]; own["scope"] != "everyone" || own["shared_with_people"] != 1 {
		t.Errorf("alice's own connection shared with everyone and carol: scope %v, shared_with_people %v", own["scope"], own["shared_with_people"])
	}
	if people := byName["the_internet_api"]; people["scope"] != "people" || people["shared_with_people"] != 2 {
		t.Errorf("alice's own connection shared with carol and dave: scope %v, shared_with_people %v", people["scope"], people["shared_with_people"])
	}
	if theirs := byName["herokuapp_portal"]; theirs["scope"] != "shared" || theirs["owner"] != bob || theirs["hidden_by"] != nil {
		t.Errorf("bob's connection shared with alice: scope %v, owner %v, hidden_by %v", theirs["scope"], theirs["owner"], theirs["hidden_by"])
	}
}

// checkDuplicateSharedConnections shares two connections of one name with
// alice: the resolver mounts one, and search_catalog marks the other with the
// owner of the one in use.
func checkDuplicateSharedConnections(t *testing.T, s *Server, conv *store.Conversation, memStore *memRemoteMCPStore, alice string) {
	for _, owner := range []string{"erin@example.com", "frank@example.com"} {
		id := "srv-dup-" + owner
		memStore.servers[id] = &store.RemoteMCPServer{
			ID: id, UserEmail: owner, Name: "dup_portal", URL: "https://dup.example.com",
			Transport: store.RemoteMCPTransportHTTPTools, Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
		}
		memStore.shares[id] = []string{store.GranteeEveryone}
	}
	res, err := s.newConnectorStudioHandler(conv, alice)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
		Action: tools.ConnectorStudioActionSearchCatalog,
		Query:  "dup_portal",
	})
	if err != nil {
		t.Fatalf("search_catalog: %v", err)
	}
	rows := res.(map[string]any)["existing_connections"].([]map[string]any)
	if len(rows) != 2 {
		t.Fatalf("want erin's and frank's dup_portal, got %#v", rows)
	}
	var hidden, inUse []map[string]any
	for _, e := range rows {
		if e["hidden_by"] != nil {
			hidden = append(hidden, e)
		} else {
			inUse = append(inUse, e)
		}
	}
	if len(hidden) != 1 || len(inUse) != 1 || hidden[0]["hidden_by"] != inUse[0]["owner"] {
		t.Errorf("want one row marked hidden_by the other's owner, got %#v", rows)
	}
}

// checkUnreadableShares leaves scope out of alice's own rows when her shares
// cannot be read.
func checkUnreadableShares(t *testing.T, chatSt *fakeChatStore, conv *store.Conversation, memStore *memRemoteMCPStore, alice string) {
	s := &Server{store: chatSt, remoteMCP: remotemcp.NewService(sharesErrStore{memStore}, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})}
	res, err := s.newConnectorStudioHandler(conv, alice)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
		Action: tools.ConnectorStudioActionSearchCatalog,
		Query:  "the_internet_api",
	})
	if err != nil {
		t.Fatalf("search_catalog: %v", err)
	}
	existing, _ := res.(map[string]any)["existing_connections"].([]map[string]any)
	if len(existing) != 1 {
		t.Fatalf("want alice's the_internet_api, got %#v", existing)
	}
	if scope, ok := existing[0]["scope"]; ok {
		t.Errorf("scope %v reported for a connection whose shares could not be read", scope)
	}
}

// checkHiddenSharedRowHasNoHint puts bob's hidden herokuapp_portal into
// login_required: it is not the one alice's chats use, so search_catalog gives
// it no reauth hint.
func checkHiddenSharedRowHasNoHint(t *testing.T, s *Server, conv *store.Conversation, memStore *memRemoteMCPStore, alice string) {
	t.Helper()
	// A hidden row's sign-in state is not alice's to act on: no hint.
	memStore.servers["srv-bob-1"].Status = store.RemoteMCPStatusLoginRequired
	res, err := s.newConnectorStudioHandler(conv, alice)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
		Action: tools.ConnectorStudioActionSearchCatalog,
		Query:  "herokuapp_portal",
	})
	if err != nil {
		t.Fatalf("search_catalog: %v", err)
	}
	if top, ok := res.(map[string]any)["reauth_required_hint"]; ok {
		t.Errorf("a hidden shared row raised a reauth hint: %v", top)
	}
	for _, e := range res.(map[string]any)["existing_connections"].([]map[string]any) {
		if e["scope"] == "shared" && (e["hidden_by"] != "own" || e["hint"] != nil) {
			t.Errorf("hidden shared row that needs a sign-in: hidden_by %v, hint %v", e["hidden_by"], e["hint"])
		}
	}
	memStore.servers["srv-bob-1"].Status = store.RemoteMCPStatusConnected
}
