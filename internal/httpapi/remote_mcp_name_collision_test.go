package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func collisionTestServer(t *testing.T) (*Server, *memRemoteMCPStore) {
	t.Helper()
	srv := pickerStatusServer(t)
	mem := newMemRemoteMCPStore()
	srv.remoteMCP = remotemcp.NewService(mem, remotemcp.Config{
		PublicBaseURL:     "https://fleet.example.com",
		AllowInsecureHTTP: true,
	})
	return srv, mem
}

func TestRemoteMCPAddRefusesBundledConnectorNames(t *testing.T) {
	srv, mem := collisionTestServer(t)
	const user = "u@x.com"

	cases := []struct {
		label string
		name  string
	}{
		{"bundled optional", "ix"},
		{"case and whitespace", " IX "},
		{"bundled always-on", "email"},
		{"bundled needs_setup", "bq"},
		{"native optional", agent.OptionalNativeImageGenName},
	}

	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			payload, _ := json.Marshal(map[string]any{
				"name": tc.name,
				"url":  "https://mcp.example.com/sse",
				"auth": "open",
			})
			req := httptest.NewRequest(http.MethodPost, "/remote-mcp-servers", strings.NewReader(string(payload)))
			req = req.WithContext(asUser(req.Context(), user))
			w := httptest.NewRecorder()
			srv.remoteMCPServers(w, req)

			if w.Code != http.StatusConflict {
				t.Fatalf("POST /remote-mcp-servers(%q): status = %d, want 409; body = %s", tc.name, w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "built-in connector") {
				t.Errorf("POST /remote-mcp-servers(%q): body = %q, want mention of built-in connector", tc.name, w.Body.String())
			}
		})
	}
	if len(mem.servers) != 0 {
		t.Fatalf("expected 0 stored remote servers, got %d", len(mem.servers))
	}
}

func TestConnectorStudioRefusesBundledConnectorNames(t *testing.T) {
	srv, mem := collisionTestServer(t)
	const user = "u@x.com"
	ctx := context.Background()

	for _, name := range []string{"ix", "EMAIL", "bq"} {
		if _, err := srv.connectorStudioConnectMCP(ctx, user, nil, tools.ConnectorStudioParams{
			Name:     name,
			URL:      "https://mcp.example.com/sse",
			AuthMode: "open",
		}); err == nil || !strings.Contains(err.Error(), "built-in connector") {
			t.Errorf("connectorStudioConnectMCP(%q) err = %v, want built-in connector collision error", name, err)
		}

		if _, err := srv.connectorStudioCreateCustom(ctx, user, nil, tools.ConnectorStudioParams{
			Name:      name,
			URL:       "https://api.example.com",
			Transport: store.RemoteMCPTransportHTTPTools,
			CustomTools: []tools.ConnectorStudioToolSpec{
				{Name: "ping", Method: "GET", URL: "/ping"},
			},
		}); err == nil || !strings.Contains(err.Error(), "built-in connector") {
			t.Errorf("connectorStudioCreateCustom(%q) err = %v, want built-in connector collision error", name, err)
		}
	}
	if len(mem.servers) != 0 {
		t.Fatalf("expected 0 stored remote servers, got %d", len(mem.servers))
	}
}

func TestCatalogAndStateHidePreexistingCollidingHostedConnection(t *testing.T) {
	srv, mem := collisionTestServer(t)
	const user = "u@x.com"
	ctx := context.Background()

	// Seed pre-existing hosted rows that collide with bundled connectors (optional
	// "ix" and always-on "email"), plus one non-colliding hosted connection.
	for _, in := range []store.RemoteMCPServerInput{
		{
			UserEmail: user, Name: "IX", Account: "work",
			URL: "https://ix-hosted.example.com/mcp", Transport: store.RemoteMCPTransportStreamableHTTP,
			Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
		},
		{
			UserEmail: user, Name: "email", Account: "personal",
			URL: "https://email-hosted.example.com/mcp", Transport: store.RemoteMCPTransportStreamableHTTP,
			Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
		},
		{
			UserEmail: user, Name: "github", Account: "work",
			URL: "https://github-hosted.example.com/mcp", Transport: store.RemoteMCPTransportStreamableHTTP,
			Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
		},
	} {
		if _, err := mem.CreateRemoteMCPServer(ctx, in); err != nil {
			t.Fatalf("CreateRemoteMCPServer(%q): %v", in.Name, err)
		}
	}

	assertNoDuplicateBundled := func(t *testing.T, rows []map[string]any) {
		t.Helper()
		counts := map[string]int{}
		for _, r := range rows {
			name, _ := r["name"].(string)
			key := strings.ToLower(name)
			counts[key]++
			if (key == "ix" || key == "email") && r["remote"] == true {
				t.Errorf("colliding hosted row for %q leaked into catalog: %v", name, r)
			}
		}
		if counts["ix"] != 1 {
			t.Errorf("catalog ix count = %d, want 1", counts["ix"])
		}
		if counts["email"] != 1 {
			t.Errorf("catalog email count = %d, want 1", counts["email"])
		}
		if counts["github"] != 1 {
			t.Errorf("catalog github count = %d, want 1", counts["github"])
		}
	}

	// 1. Pre-chat catalog (GET /mcp-servers).
	req := httptest.NewRequest(http.MethodGet, "/mcp-servers", nil)
	req = req.WithContext(asUser(req.Context(), user))
	w := httptest.NewRecorder()
	srv.listMCPServerCatalog(w, req)
	assertNoDuplicateBundled(t, decodeServerCatalog(t, w))

	// 2. Per-conversation catalog (GET /conversations/{id}/mcp-servers).
	conv, err := srv.store.CreateConversation(ctx, user, "t", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/conversations/"+conv.ID+"/mcp-servers", nil)
	req = req.WithContext(asUser(req.Context(), user))
	w = httptest.NewRecorder()
	srv.handleConversationMCPServersGet(w, req, user, conv.ID, conv)
	assertNoDuplicateBundled(t, decodeServerCatalog(t, w))

	// 3. Default optional seed omits colliding hosted rows.
	defaults := srv.defaultEnabledOptionalMCPServers(ctx, user)
	if slices.Contains(defaults, "email") || slices.Contains(defaults, "ix") {
		t.Errorf("defaultEnabledOptionalMCPServers = %v, should not include colliding ix/email", defaults)
	}
	if !slices.Contains(defaults, "github") {
		t.Errorf("defaultEnabledOptionalMCPServers = %v, want github", defaults)
	}

	// 4. Whitelist and remote seat catalog ignore colliding hosted rows.
	wl := srv.optionalServerWhitelist(ctx, user)
	if wl["email"] {
		t.Errorf("optionalServerWhitelist should not include always-on bundled connector email via colliding hosted row")
	}
	if !wl["ix"] || !wl["github"] {
		t.Errorf("optionalServerWhitelist = %v, want ix and github", wl)
	}

	seats := srv.remoteSeatCatalog(ctx, user)
	if _, ok := seats["ix"]; ok {
		t.Errorf("remoteSeatCatalog should omit colliding hosted row ix: %v", seats)
	}
	if _, ok := seats["email"]; ok {
		t.Errorf("remoteSeatCatalog should omit colliding hosted row email: %v", seats)
	}
	if !seats["github"]["work"] {
		t.Errorf("remoteSeatCatalog missing github/work: %v", seats)
	}

	// 5. cleanMCPAccounts validates "ix" against the bundled connector, not the
	// colliding hosted seat, and accepts non-colliding "github"/"work".
	if _, err := srv.cleanMCPAccounts(ctx, user, map[string]mcpAccountChoice{"ix": {"work"}}); err == nil {
		t.Errorf("cleanMCPAccounts accepted colliding hosted seat for bundled connector ix")
	}
	got, err := srv.cleanMCPAccounts(ctx, user, map[string]mcpAccountChoice{"github": {"work"}})
	if err != nil || got["github"] != "work" {
		t.Errorf("cleanMCPAccounts(github/work) = (%v, %v), want (map[github:work], nil)", got, err)
	}
}
