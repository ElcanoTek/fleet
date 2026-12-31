package main

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/mcpbroker"
)

// TestBrokerToolCatalog_CarriesTheSeatsCatalogServer pins that a
// named-account seat's catalog entry crosses the broker wire: the parent's
// agent loop keys bundled-connector handling (fleet-download:// vaulting of
// signed download links) on it, so a seat registered as pages_acct2 must
// still arrive as the catalog's "pages" (F-242).
func TestBrokerToolCatalog_CarriesTheSeatsCatalogServer(t *testing.T) {
	t.Parallel()

	wire, err := json.Marshal([]mcpbroker.ToolDescriptor{
		{Server: "pages_acct2", CatalogServer: "pages", Tool: "get_page_data"},
		{Server: "explorer", CatalogServer: "explorer", Tool: "get_download_link"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var descriptors []mcpbroker.ToolDescriptor
	if err := json.Unmarshal(wire, &descriptors); err != nil {
		t.Fatal(err)
	}

	catalog := brokerToolCatalog(descriptors)
	if len(catalog) != 2 {
		t.Fatalf("catalog = %+v, want 2 tools", catalog)
	}
	if got := catalog[0]; got.ServerName != "pages_acct2" || got.CatalogServer != "pages" {
		t.Fatalf("seat tool = {ServerName:%q CatalogServer:%q}, want {pages_acct2 pages}", got.ServerName, got.CatalogServer)
	}
	if got := catalog[1]; got.ServerName != "explorer" || got.CatalogServer != "explorer" {
		t.Fatalf("default seat tool = {ServerName:%q CatalogServer:%q}, want {explorer explorer}", got.ServerName, got.CatalogServer)
	}
}

// TestBrokerScope_SeatToolsReportTheirCatalogServer opens a real broker
// scope (the credential-owning child's side) on a named-account seat, with
// and without warm-process leasing, and checks the catalog it hands the
// parent names the seat's catalog entry, so the parent's agent loop
// recognizes a bundled connector's seat (F-242).
func TestBrokerScope_SeatToolsReportTheirCatalogServer(t *testing.T) {
	for _, leased := range []bool{false, true} {
		name := "fresh process"
		if leased {
			name = "leased process"
		}
		t.Run(name, func(t *testing.T) {
			b := newBrokerBackendForScopeTest(t)
			if leased {
				b.leases = newMCPLeasePool(time.Minute, 4)
			}
			t.Cleanup(func() { _ = b.Close() })
			t.Setenv("TEST_SCOPE_TOKEN_CLIENT_A", "account-a-token")

			spec := mcpbroker.ScopeSpec{
				ConversationID: "conv-1",
				User:           &mcpbroker.ScopeUser{Email: "user@example.test"},
				Selection:      []mcpbroker.ScopeChoice{{Server: "acct"}, {Server: "acct", Account: "client_a"}},
			}
			id, tools, skipped, err := b.OpenScope(t.Context(), spec)
			if err != nil || len(skipped) != 0 {
				t.Fatalf("OpenScope: skipped=%v err=%v", skipped, err)
			}
			t.Cleanup(func() { _ = b.CloseScope(context.Background(), id) })

			got := map[string]string{}
			for _, st := range brokerToolCatalog(tools) {
				got[st.ServerName] = st.CatalogServer
			}
			want := map[string]string{"acct": "acct", "acct_client_a": "acct"}
			if !maps.Equal(got, want) {
				t.Fatalf("server -> catalog server = %v, want %v", got, want)
			}
		})
	}
}
