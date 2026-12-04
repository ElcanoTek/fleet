package remotemcp

import (
	"context"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

// TestAddCustomConnectorReportsUpdate pins the fact the save returns: a save
// under the name and account of the caller's own custom connector replaces it
// and says so (updated), and any other save adds a connector (#1928 QA round:
// the rebuilt the_internet was reported as created). fakeStore has no
// UpdateCustomConnector, so this also covers the replace-by-recreate path;
// the in-place path is covered through the chat handler in httpapi.
func TestAddCustomConnectorReportsUpdate(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice@example.com", "bob@example.com"
	svc := NewService(newFakeStore(), Config{PublicBaseURL: "https://fleet.example.com"})
	save := func(t *testing.T, email, name, account string) bool {
		t.Helper()
		_, updated, err := svc.AddCustomConnector(context.Background(), AddCustomConnectorInput{
			Email: email, Name: name, Account: account, BaseURL: "https://api.example.com",
			Transport:   store.RemoteMCPTransportHTTPTools,
			CustomTools: []store.CustomConnectorTool{{Name: "get_status", Method: "GET", URL: "https://api.example.com/status"}},
		})
		if err != nil {
			t.Fatalf("save %s/%s for %s: %v", name, account, email, err)
		}
		return updated
	}

	if save(t, alice, "the_internet", "") {
		t.Error("the first save of the_internet reported an update")
	}
	if !save(t, alice, "The_Internet", "") {
		t.Error("a second save of the_internet (any case) did not report an update")
	}
	if save(t, alice, "the_internet", "work") {
		t.Error("a save under another account label reported an update of the unlabeled seat")
	}
	if save(t, bob, "the_internet", "") {
		t.Error("bob's save under alice's connector name reported an update")
	}
	if save(t, alice, "the_internet_api", "") {
		t.Error("a save under a new name reported an update")
	}
}
