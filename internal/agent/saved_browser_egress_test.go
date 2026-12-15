//go:build linux || darwin

package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner/playwrighttest"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// savedBrowserResolver serves one saved browser ("playwright") connector
// whose read-only tool starts on a listed host.
func savedBrowserResolver() *fakeResolver {
	return &fakeResolver{conns: []RemoteMCPConn{{
		ID: "portal-id", Name: "portal", URL: "https://portal.example.com/", Transport: "playwright",
		CustomTools: []RemoteMCPCustomTool{{Name: "read_page", Steps: []RemoteMCPCustomStep{{Action: "extract", Selector: "body"}}}},
	}}}
}

// callSavedBrowserTool mounts the saved connector under egress, the way a
// turn, a scheduled run or an approval does, and calls its tool.
func callSavedBrowserTool(t *testing.T, egress tools.HostEgress) (text string, isError bool) {
	t.Helper()
	sel := RemoteMCPEnabledOnly([]string{"portal"}, nil)
	sel.Egress = egress
	ov, err := BuildRemoteMCPOverlay(context.Background(), savedBrowserResolver(), "alice@example.com", nil, sel)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	if ov == nil || !ov.Servers["portal"] {
		t.Fatalf("the saved browser connector was not mounted: %+v", ov)
	}
	defer ov.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := ov.Client.CallToolOn(ctx, "portal", "read_page", map[string]any{})
	if err != nil {
		t.Fatalf("CallToolOn: %v", err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String(), res.IsError
}

// TestSavedBrowserConnectorFollowsTheRunsNetworkPosture: a saved browser
// connector drives a host-side Chromium, outside the sandbox, so its tools
// follow the run's network posture as playwright_browser does (ADR-0127).
// Sealed: refused before any browser starts. Allowlisted: the page starts on
// a listed host and then asks for an unlisted one (the stub worker opens it
// through the run's real guard proxy, as a subresource or redirect would);
// the guard proxy refuses it before dialing. Open: the same connection is
// dialed. Before this, saved browser tools ran with no posture at all.
func TestSavedBrowserConnectorFollowsTheRunsNetworkPosture(t *testing.T) {
	playwrighttest.StubRunWorker(t, "https://unlisted.invalid/")
	dialed := playwrighttest.RecordDials(t)

	text, isError := callSavedBrowserTool(t, tools.HostEgress{})
	if !isError || !strings.Contains(text, "no network access") {
		t.Fatalf("sealed: (%q, %v), want the no-network refusal", text, isError)
	}
	if got := dialed(); len(got) != 0 {
		t.Fatalf("sealed: the browser's proxy dialed %v", got)
	}

	text, isError = callSavedBrowserTool(t, tools.HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"}))
	if !isError || !strings.Contains(text, "unlisted.invalid refused: the host is not on this deployment's network allowlist") {
		t.Fatalf("allowlisted: (%q, %v), want the guard proxy's allowlist refusal", text, isError)
	}
	if got := dialed(); slices.Contains(got, "unlisted.invalid:443") {
		t.Fatalf("allowlisted: the unlisted host was dialed: %v", got)
	}

	_, _ = callSavedBrowserTool(t, tools.OpenHostEgress())
	if got := dialed(); !slices.Contains(got, "unlisted.invalid:443") {
		t.Fatalf("open: the stub's connection should reach the dialer; dialed %v", got)
	}
}

// An approved hosted-connection call reopens its seat under the posture the
// approval path computed (the staging conversation's), so a saved browser
// connector approved in a Lockdown chat stays sealed.
func TestOpenApprovalRemoteMCPScopeCarriesThePosture(t *testing.T) {
	t.Parallel()
	var got RemoteMCPSelection
	m := &Manager{openRemoteMCPOverlay: func(_ context.Context, _ string, _ map[string]bool, sel RemoteMCPSelection) (*RemoteMCPOverlay, error) {
		got = sel
		return &RemoteMCPOverlay{}, nil
	}}
	allowlisted := tools.HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"})
	_, _ = m.OpenApprovalRemoteMCPScope(context.Background(), "alice@example.com", "portal", "", allowlisted)
	if !got.Egress.Restricted() || got.Egress.Sealed() || got.Egress.BrowserHostPolicy()("other.example.com:443") == nil {
		t.Fatalf("approval scope posture = %+v, want the allowlisted posture passed in", got.Egress)
	}
	_, _ = m.OpenApprovalRemoteMCPScope(context.Background(), "alice@example.com", "portal", "", tools.HostEgress{})
	if !got.Egress.Sealed() {
		t.Fatalf("approval scope posture = %+v, want sealed", got.Egress)
	}
}
