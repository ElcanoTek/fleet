//go:build linux || darwin

package httpapi

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner/playwrighttest"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// connector_studio's probes and browsers run on the host, outside the
// sandbox, so they follow the conversation's network posture as
// playwright_browser does (ADR-0127). Unlisted hosts below are under .invalid,
// so a call that wrongly went out would fail to resolve rather than reach
// anything.

const (
	egressTestUser = "builder@example.com"
	listedHost     = "portal.example.com"
	unlistedURL    = "https://unlisted.invalid/"
)

// withPosturePool gives s a sandbox pool carrying the fleet-wide network mode
// ("" is open), the way agent.New builds it, and a config.
func withPosturePool(t *testing.T, s *Server, mode string) {
	t.Helper()
	pool := sandbox.NewPool(sandbox.PoolConfig{
		Mode:                   sandbox.ModeHost,
		DefaultNetworkMode:     mode,
		DefaultEgressAllowlist: []string{listedHost},
	})
	t.Cleanup(pool.Close)
	s.agent = &poolEngine{fakeEngine: &fakeEngine{}, pool: pool}
	if s.cfg == nil {
		s.cfg = &config.Config{}
	}
}

func allowlistedEgress() tools.HostEgress {
	return tools.HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{listedHost})
}

// TestRunStagedConnectorStudioHonorsLockdown: an approved connector_studio
// card runs under the conversation's network posture as it is when the card
// is approved, like an approved browser card. Before this the executor read
// no posture at all, so an Approve click in a Lockdown chat, or on an
// allowlisted deployment, probed or browsed any host from the fleet process.
// Every refusal comes before a request or a browser.
func TestRunStagedConnectorStudioHonorsLockdown(t *testing.T) {
	t.Parallel()
	probe := `{"action":"probe_http","url":"` + unlistedURL + `"}`
	cases := []struct {
		name         string
		args         string
		convLockdown bool
		lockdownOnly bool
		mode         string
		noPool       bool
		missingConv  bool
		want         string
	}{
		{name: "lockdown conversation", args: probe, convLockdown: true, want: "no network access"},
		{name: "LockdownOnly server", args: probe, lockdownOnly: true, want: "no network access"},
		{name: "fleet-wide lockdown", args: probe, mode: sandbox.NetworkModeLockdown, want: "no network access"},
		{name: "lockdown refuses the catalog search too", args: `{"action":"search_catalog","query":"acme"}`, convLockdown: true, want: "no network access"},
		{name: "allowlisted probe_http", args: probe, mode: sandbox.NetworkModeAllowlisted, want: "allowlist"},
		{name: "allowlisted start_copilot_session", args: `{"action":"start_copilot_session","url":"` + unlistedURL + `"}`, mode: sandbox.NetworkModeAllowlisted, want: "allowlist"},
		{name: "allowlisted probe_browser goto step", args: `{"action":"probe_browser","url":"https://` + listedHost + `/","steps":[{"action":"goto","value":"` + unlistedURL + `"}]}`, mode: sandbox.NetworkModeAllowlisted, want: "allowlist"},
		{name: "no sandbox pool fails closed", args: probe, noPool: true, want: "no sandbox pool wired"},
		{name: "unresolvable conversation fails closed", args: probe, missingConv: true, want: "not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := newFakeChatStore()
			approval := &store.Approval{UserEmail: egressTestUser, ConversationID: "conv-missing", ToolName: tools.ConnectorStudioToolName, ArgsJSON: tc.args}
			if !tc.missingConv {
				conv, err := st.CreateConversation(context.Background(), egressTestUser, "t", "p", "", tc.convLockdown)
				if err != nil {
					t.Fatalf("CreateConversation: %v", err)
				}
				approval.ConversationID = conv.ID
			}
			s := &Server{cfg: &config.Config{LockdownOnly: tc.lockdownOnly}, store: st}
			if tc.noPool {
				s.agent = &fakeEngine{}
			} else {
				withPosturePool(t, s, tc.mode)
			}
			_, err := s.runStagedConnectorStudio(context.Background(), approval)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// The approval stager's precheck refuses a connector_studio call the approved
// card is certain to fail under the network posture, so no doomed card is
// staged. Without a pool it refuses nothing and leaves the executor to fail
// closed.
func TestConnectorStudioPrecheckFollowsTheNetworkPosture(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		params       tools.ConnectorStudioParams
		mode         string
		convLockdown bool
		noPool       bool
		want         string
	}{
		{name: "allowlisted, unlisted probe_http", mode: sandbox.NetworkModeAllowlisted, params: tools.ConnectorStudioParams{Action: "probe_http", URL: unlistedURL}, want: "allowlist"},
		{name: "allowlisted, unlisted live session", mode: sandbox.NetworkModeAllowlisted, params: tools.ConnectorStudioParams{Action: "start_copilot_session", URL: unlistedURL}, want: "allowlist"},
		{name: "allowlisted, listed probe_http", mode: sandbox.NetworkModeAllowlisted, params: tools.ConnectorStudioParams{Action: "probe_http", URL: "https://" + listedHost + "/api"}},
		{name: "lockdown conversation", convLockdown: true, params: tools.ConnectorStudioParams{Action: "probe_http", URL: "https://" + listedHost + "/api"}, want: "no network access"},
		{name: "open", params: tools.ConnectorStudioParams{Action: "probe_http", URL: unlistedURL}},
		{name: "no pool", noPool: true, convLockdown: true, params: tools.ConnectorStudioParams{Action: "probe_http", URL: unlistedURL}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := newFakeChatStore()
			conv, err := st.CreateConversation(context.Background(), egressTestUser, "t", "p", "", tc.convLockdown)
			if err != nil {
				t.Fatalf("CreateConversation: %v", err)
			}
			s := &Server{cfg: &config.Config{}, store: st}
			if tc.noPool {
				s.agent = &fakeEngine{}
			} else {
				withPosturePool(t, s, tc.mode)
			}
			err = s.connectorStudioCertainRefusal(context.Background(), egressTestUser, conv.ID, tc.params, nil)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// TestConnectorStudioProbeBrowserHoldsEveryConnectionToTheAllowlist: a
// probe_browser run starts on a listed host, and its page then asks for an
// unlisted one (a subresource or a redirect: the stub worker opens it through
// the run's real guard proxy). Under the allowlist the guard proxy refuses it
// before dialing and the error names the allowlist; under open egress the
// same connection is dialed, which shows the stub really goes through the
// proxy. Before this, probe_browser gave Run no HostPolicy, so the unlisted
// host was dialed in an allowlisted deployment too.
func TestConnectorStudioProbeBrowserHoldsEveryConnectionToTheAllowlist(t *testing.T) {
	playwrighttest.StubRunWorker(t, unlistedURL)
	dialed := playwrighttest.RecordDials(t)
	s, conv := newLiveSessionTestServer(t, egressTestUser, "unused-pw-1180", "https://"+listedHost, false)
	h := s.newConnectorStudioHandler(conv, egressTestUser)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	params := tools.ConnectorStudioParams{Action: tools.ConnectorStudioActionProbeBrowser, URL: "https://" + listedHost + "/login"}

	_, err := h(ctx, allowlistedEgress(), params)
	if err == nil || !strings.Contains(err.Error(), "(unlisted.invalid refused: the host is not on this deployment's network allowlist)") {
		t.Fatalf("allowlisted probe_browser: err = %v, want the guard proxy's allowlist refusal", err)
	}
	if got := dialed(); slices.Contains(got, "unlisted.invalid:443") {
		t.Fatalf("the unlisted host was dialed under the allowlist: %v", got)
	}

	if _, err := h(ctx, tools.OpenHostEgress(), params); err == nil {
		t.Fatal("open probe_browser: the stub always fails; want its error")
	}
	if got := dialed(); !slices.Contains(got, "unlisted.invalid:443") {
		t.Fatalf("under open egress the stub's connection should reach the dialer; dialed %v", got)
	}
}

// TestConnectorStudioLiveSessionsFollowTheNetworkPosture: a Co-Pilot session
// started under the allowlist keeps the allowlist on its guard proxy for its
// whole life (the user's own input in the live view included), and
// probe_browser under the allowlist refuses to drive a session that started
// without it. Before this, start_copilot_session gave StartSession no
// HostPolicy whatever the posture.
func TestConnectorStudioLiveSessionsFollowTheNetworkPosture(t *testing.T) {
	logPath := stubSessionWorker(t)
	s, conv := newLiveSessionTestServer(t, egressTestUser, "unused-pw-1181", "https://"+listedHost, false)
	h := s.newConnectorStudioHandler(conv, egressTestUser)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := func(egress tools.HostEgress, url string) (string, error) {
		res, err := h(ctx, egress, tools.ConnectorStudioParams{Action: tools.ConnectorStudioActionStartCopilotSession, URL: url})
		if err != nil {
			return "", err
		}
		id, _ := res.(map[string]any)["session_id"].(string)
		t.Cleanup(func() { _ = playwrightrunner.DefaultSessionManager().CloseSession(id, egressTestUser, "") })
		return id, nil
	}

	held, err := start(allowlistedEgress(), "https://"+listedHost+"/login")
	if err != nil {
		t.Fatalf("allowlisted start_copilot_session on a listed host: %v", err)
	}
	if restricted, ok := playwrightrunner.DefaultSessionManager().PeekHostRestricted(held, egressTestUser); !ok || !restricted {
		t.Fatalf("a session started under the allowlist: restricted=%v ok=%v, want its guard proxy held to the allowlist", restricted, ok)
	}

	if _, err := start(allowlistedEgress(), unlistedURL); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("allowlisted start_copilot_session on an unlisted host: err = %v, want the allowlist refusal", err)
	}

	open, err := start(tools.OpenHostEgress(), "https://"+listedHost+"/login")
	if err != nil {
		t.Fatalf("open start_copilot_session: %v", err)
	}
	if restricted, ok := playwrightrunner.DefaultSessionManager().PeekHostRestricted(open, egressTestUser); !ok || restricted {
		t.Fatalf("a session started under open egress: restricted=%v ok=%v, want no policy", restricted, ok)
	}
	before := len(workerCommands(t, logPath))
	_, err = h(ctx, allowlistedEgress(), tools.ConnectorStudioParams{
		Action:    tools.ConnectorStudioActionProbeBrowser,
		SessionID: open,
		Steps:     []playwrightrunner.Step{{Action: "extract", Selector: "body"}},
	})
	if err == nil || !strings.Contains(err.Error(), "started without this deployment's network allowlist") {
		t.Fatalf("allowlisted probe_browser on a session started without it: err = %v, want the refusal", err)
	}
	if after := workerCommands(t, logPath); len(after) != before {
		t.Fatalf("the worker received %v from a refused call", after[before:])
	}
}

// redirectingTransport answers every request to the listed host with a
// redirect to an unlisted one, recording each host it is asked for.
type redirectingTransport struct {
	mu    sync.Mutex
	hosts []string
}

func (rt *redirectingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.hosts = append(rt.hosts, req.URL.Host)
	rt.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": []string{unlistedURL + "exfil"}},
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

func (rt *redirectingTransport) seen() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.hosts...)
}

// TestConnectorStudioProbeHTTPFollowsTheAllowlist: under the allowlist
// probe_http refuses an unlisted URL before any request, and a redirect from
// a listed host to an unlisted one is refused before it is followed, whatever
// client is configured (this one follows redirects). Under open egress the
// same client follows the redirect, so the refusal is the posture's.
func TestConnectorStudioProbeHTTPFollowsTheAllowlist(t *testing.T) {
	t.Parallel()
	rt := &redirectingTransport{}
	chatSt := newFakeChatStore()
	conv, err := chatSt.CreateConversation(context.Background(), egressTestUser, "Build Connector", "default", "", false)
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	s := &Server{store: chatSt, remoteMCP: remotemcp.NewService(newMemRemoteMCPStore(), remotemcp.Config{
		PublicBaseURL: "https://fleet.example.com",
		HTTPClient:    &http.Client{Transport: rt},
	})}
	h := s.newConnectorStudioHandler(conv, egressTestUser)
	ctx := context.Background()

	if _, err := h(ctx, allowlistedEgress(), tools.ConnectorStudioParams{Action: tools.ConnectorStudioActionProbeHTTP, URL: unlistedURL}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("allowlisted probe_http of an unlisted host: err = %v, want the allowlist refusal", err)
	}
	if got := rt.seen(); len(got) != 0 {
		t.Fatalf("a refused probe made requests to %v", got)
	}

	listed := tools.ConnectorStudioParams{Action: tools.ConnectorStudioActionProbeHTTP, URL: "https://" + listedHost + "/api"}
	if _, err := h(ctx, allowlistedEgress(), listed); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("allowlisted probe_http redirected to an unlisted host: err = %v, want the allowlist refusal", err)
	}
	if got := rt.seen(); !slices.Equal(got, []string{listedHost}) {
		t.Fatalf("hosts requested under the allowlist = %v, want only %s", got, listedHost)
	}

	_, _ = h(ctx, tools.OpenHostEgress(), listed)
	if got := rt.seen(); !slices.Contains(got, "unlisted.invalid") {
		t.Fatalf("under open egress the redirect should be followed; hosts requested = %v", got)
	}
}
