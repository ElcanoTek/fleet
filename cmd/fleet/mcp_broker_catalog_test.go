package main

import (
	"encoding/json"
	"testing"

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
