package tools

import (
	"context"
	"errors"
	neturl "net/url"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// HostEgressFor maps a run's sandbox posture to the host tools' posture with
// the sandbox's own rule: the run's seal or fleet-wide lockdown seals it,
// allowlisted mode limits it, an unset or open mode leaves it open, and a mode
// it does not know fails closed. The zero value is sealed.
func TestHostEgressFor(t *testing.T) {
	list := []string{"reports.example.com"}
	cases := []struct {
		name            string
		sealed          bool
		mode            string
		wantSealed      bool
		wantRestricted  bool
		wantAllowlisted bool
	}{
		{name: "open mode", mode: sandbox.NetworkModeOpen},
		{name: "unset mode", mode: ""},
		{name: "run sealed in open mode", sealed: true, mode: sandbox.NetworkModeOpen, wantSealed: true, wantRestricted: true},
		{name: "run sealed in allowlisted mode", sealed: true, mode: sandbox.NetworkModeAllowlisted, wantSealed: true, wantRestricted: true},
		{name: "fleet-wide lockdown", mode: sandbox.NetworkModeLockdown, wantSealed: true, wantRestricted: true},
		{name: "allowlisted mode", mode: sandbox.NetworkModeAllowlisted, wantRestricted: true, wantAllowlisted: true},
		{name: "unknown mode fails closed", mode: "wide-open", wantSealed: true, wantRestricted: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := HostEgressFor(tc.sealed, tc.mode, list)
			if e.Sealed() != tc.wantSealed || e.Restricted() != tc.wantRestricted {
				t.Fatalf("Sealed=%v Restricted=%v, want %v %v", e.Sealed(), e.Restricted(), tc.wantSealed, tc.wantRestricted)
			}
			listed, _ := neturl.Parse("https://reports.example.com/r.csv")
			unlisted, _ := neturl.Parse("https://elsewhere.example.net/")
			listedOK := e.CheckURL(listed) == nil
			unlistedOK := e.CheckURL(unlisted) == nil
			switch {
			case tc.wantSealed:
				if listedOK || unlistedOK {
					t.Fatal("a sealed run must refuse every outside URL")
				}
			case tc.wantAllowlisted:
				if !listedOK || unlistedOK {
					t.Fatalf("allowlisted: listed ok=%v unlisted ok=%v, want true false", listedOK, unlistedOK)
				}
			default:
				if !listedOK || !unlistedOK {
					t.Fatal("open egress must admit any URL")
				}
			}
		})
	}
	if !(HostEgress{}).Sealed() {
		t.Fatal("the zero HostEgress must be sealed, so a caller that forgets it fails closed")
	}
}

// The browser's connection check is the egress proxy's rule for a
// connection: port 443 to an allowlisted host. A sealed run refuses every
// connection; open egress installs no check at all.
func TestHostEgressBrowserHostPolicy(t *testing.T) {
	if OpenHostEgress().BrowserHostPolicy() != nil {
		t.Fatal("open egress must not install a browser host policy")
	}
	sealed := HostEgressFor(true, "", nil).BrowserHostPolicy()
	if sealed == nil || sealed("reports.example.com:443") == nil {
		t.Fatal("a sealed run's browser must be refused every connection")
	}
	policy := HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"*.example.com"}).BrowserHostPolicy()
	for hostport, wantOK := range map[string]bool{
		"api.example.com:443":     true,
		"example.com:443":         true,
		"api.example.com:80":      false, // plain HTTP: the egress proxy carries HTTPS on 443 only
		"api.example.com:8443":    false,
		"evil.example.net:443":    false,
		"evilexample.com:443":     false,
		"[2001:db8::1]:443":       false,
		"no-port.example.com":     false,
		"API.EXAMPLE.COM:443":     true,
		"sub.api.example.com:443": true,
	} {
		if err := policy(hostport); (err == nil) != wantOK {
			t.Errorf("policy(%q) = %v, want ok=%v", hostport, err, wantOK)
		}
	}
}

func rosterByName(ts []fantasy.AgentTool) map[string]fantasy.AgentTool {
	out := make(map[string]fantasy.AgentTool, len(ts))
	for _, t := range ts {
		out[t.Info().Name] = t
	}
	return out
}

// A turn's roster follows the turn's network posture (ADR-0126, ADR-0127).
// Sealed (an interactive Lockdown conversation, a scheduled task without
// allow_network, fleet-wide lockdown): no web_fetch, no playwright_browser
// and no connector_studio, while download_url stays for fleet-download
// handles. Allowlisted: all of them present, web_fetch held to the
// allowlist. Before ADR-0126, NewTurnTools took no posture at all; before
// ADR-0127 a sealed turn still got connector_studio, whose probes and
// browsers run on the host.
func TestNewTurnToolsFollowsHostEgress(t *testing.T) {
	sealed := rosterByName(NewTurnTools(nil, nil, HostEgressFor(true, sandbox.NetworkModeOpen, nil)).Tools)
	for _, name := range []string{WebFetchToolName, PlaywrightBrowserToolName, ConnectorStudioToolName} {
		if _, ok := sealed[name]; ok {
			t.Errorf("a sealed turn must not be offered %s", name)
		}
	}
	if _, ok := sealed["download_url"]; !ok {
		t.Error("a sealed turn keeps download_url for fleet-download handles")
	}

	open := rosterByName(NewTurnTools(nil, nil, OpenHostEgress()).Tools)
	for _, name := range []string{WebFetchToolName, PlaywrightBrowserToolName, ConnectorStudioToolName, "download_url"} {
		if _, ok := open[name]; !ok {
			t.Errorf("an open turn must be offered %s", name)
		}
	}
	if len(open)-len(sealed) != 3 {
		t.Errorf("sealed roster differs from open by %d tools, want exactly web_fetch, playwright_browser and connector_studio", len(open)-len(sealed))
	}

	allowlisted := rosterByName(NewTurnTools(nil, nil, HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"reports.example.com"})).Tools)
	fetch, ok := allowlisted[WebFetchToolName]
	if !ok {
		t.Fatal("an allowlisted turn keeps web_fetch")
	}
	resp, err := fetch.Run(context.Background(), fantasy.ToolCall{Input: `{"url":"https://elsewhere.example.net/"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.IsError || !strings.Contains(resp.Content, "allowlist") {
		t.Fatalf("allowlisted web_fetch to an unlisted host = %+v, want an allowlist refusal", resp)
	}
	if _, ok := allowlisted[PlaywrightBrowserToolName]; !ok {
		t.Fatal("an allowlisted turn keeps playwright_browser")
	}
	if _, ok := allowlisted[ConnectorStudioToolName]; !ok {
		t.Fatal("an allowlisted turn keeps connector_studio")
	}
}

// playwright_browser refuses before any browser starts: in a sealed run every
// action but close_session (so an approval staged before the conversation
// was sealed cannot run either), and in an allowlisted run a url or goto step
// to an unlisted host. The guard proxy holds every later connection to the
// same rule (playwrightrunner's TestHostPolicy* tests).
func TestPlaywrightBrowserFollowsHostEgress(t *testing.T) {
	ctx := context.Background()
	sealed := HostEgressFor(true, "", nil)
	for _, params := range []PlaywrightBrowserParams{
		{URL: "https://example.com/"},
		{Action: "start_session", URL: "https://example.com/"},
		{Action: "steps", SessionID: "s1", Steps: []playwrightrunner.Step{{Action: "extract"}}},
		{Action: "snapshot", SessionID: "s1"},
	} {
		_, err := RunPlaywrightBrowserForApproval(ctx, PlaywrightBrowserContext{UserEmail: "a@example.com"}, sealed, params)
		if !errors.Is(err, errEgressSealed) {
			t.Errorf("sealed %q: err = %v, want the no-network refusal", params.Action, err)
		}
	}
	// close_session still reaches the session manager (here: no such session).
	if _, err := RunPlaywrightBrowserForApproval(ctx, PlaywrightBrowserContext{UserEmail: "a@example.com"}, sealed, PlaywrightBrowserParams{Action: "close_session", SessionID: "missing"}); errors.Is(err, errEgressSealed) {
		t.Errorf("close_session must not be refused by the seal: %v", err)
	}

	allowlisted := HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"})
	for name, params := range map[string]PlaywrightBrowserParams{
		"run url":           {URL: "https://evil.example.net/"},
		"run goto step":     {URL: "https://portal.example.com/", Steps: []playwrightrunner.Step{{Action: "goto", Value: "https://evil.example.net/x"}}},
		"session goto step": {Action: "steps", SessionID: "s1", Steps: []playwrightrunner.Step{{Action: "GOTO", Selector: "https://evil.example.net/x"}}},
		"start_session url": {Action: "start_session", URL: "https://evil.example.net/"},
		"plain http":        {URL: "http://portal.example.com/"},
	} {
		_, err := RunPlaywrightBrowserForApproval(ctx, PlaywrightBrowserContext{UserEmail: "a@example.com"}, allowlisted, params)
		if err == nil || !strings.Contains(err.Error(), "allowlist") {
			t.Errorf("allowlisted %s: err = %v, want an allowlist refusal", name, err)
		}
	}
}

// PlaywrightBrowserEgressRefusal checks only what an action opens: url for
// run and start_session, goto steps for those and steps. A url left on
// close_session or snapshot is not opened, so it is not refused; before this,
// a sealed run that passed one could not close its own session. A session
// started without the allowlist is refused for steps and snapshot.
func TestPlaywrightBrowserEgressRefusalChecksWhatTheActionOpens(t *testing.T) {
	sealed := HostEgressFor(true, sandbox.NetworkModeOpen, nil)
	listed := HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"})
	unlisted := "https://evil.example.net/"
	gotoUnlisted := []playwrightrunner.Step{{Action: "goto", Value: unlisted}}
	unrestricted := func(string) (bool, bool) { return false, true }
	restricted := func(string) (bool, bool) { return true, true }

	cases := []struct {
		name    string
		egress  HostEgress
		params  PlaywrightBrowserParams
		session func(string) (bool, bool)
		want    string // "" = no refusal
	}{
		{"sealed close_session with a url", sealed, PlaywrightBrowserParams{Action: "close_session", SessionID: "s", URL: unlisted}, nil, ""},
		{"sealed snapshot", sealed, PlaywrightBrowserParams{Action: "snapshot", SessionID: "s"}, nil, "no network access"},
		{"allowlisted snapshot with a url", listed, PlaywrightBrowserParams{Action: "snapshot", SessionID: "s", URL: unlisted}, restricted, ""},
		{"allowlisted run to an unlisted url", listed, PlaywrightBrowserParams{Action: "run", URL: unlisted}, nil, "allowlist"},
		{"allowlisted start_session to an unlisted url", listed, PlaywrightBrowserParams{Action: "start_session", URL: unlisted}, nil, "allowlist"},
		{"allowlisted steps with an unlisted goto", listed, PlaywrightBrowserParams{Action: "steps", SessionID: "s", Steps: gotoUnlisted}, restricted, "allowlist"},
		{"allowlisted run to a listed url", listed, PlaywrightBrowserParams{Action: "run", URL: "https://portal.example.com/"}, nil, ""},
		{"allowlisted steps on an unrestricted session", listed, PlaywrightBrowserParams{Action: "steps", SessionID: "s"}, unrestricted, "started without"},
		{"allowlisted snapshot on an unrestricted session", listed, PlaywrightBrowserParams{Action: "snapshot", SessionID: "s"}, unrestricted, "started without"},
		{"open steps on an unrestricted session", OpenHostEgress(), PlaywrightBrowserParams{Action: "steps", SessionID: "s"}, unrestricted, ""},
	}
	for _, tc := range cases {
		err := PlaywrightBrowserEgressRefusal(tc.egress, tc.params, tc.session)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: err = %v, want none", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}

// connector_studio's refusal under the run's posture, before any work
// (ADR-0127): sealed refuses every action; allowlisted refuses an unlisted
// probe_http url, an unlisted start or goto target of a browser action, and a
// probe_browser on a live session that started without the allowlist, and
// leaves the brokered actions (connect_mcp, saves, saved-tool tests) alone.
func TestConnectorStudioEgressRefusal(t *testing.T) {
	t.Parallel()
	sealed := HostEgressFor(true, "", nil)
	allowlisted := HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"})
	unrestrictedSession := func(string) (bool, bool) { return false, true }
	restrictedSession := func(string) (bool, bool) { return true, true }
	goUnlisted := []playwrightrunner.Step{{Action: "goto", Value: "https://unlisted.invalid/"}}
	cases := []struct {
		name    string
		egress  HostEgress
		params  ConnectorStudioParams
		session func(string) (bool, bool)
		want    string
	}{
		{name: "sealed catalog search", egress: sealed, params: ConnectorStudioParams{Action: "search_catalog"}, want: "no network access"},
		{name: "sealed connect_mcp", egress: sealed, params: ConnectorStudioParams{Action: "connect_mcp", URL: "https://portal.example.com/mcp"}, want: "no network access"},
		{name: "allowlisted unlisted probe_http", egress: allowlisted, params: ConnectorStudioParams{Action: "probe_http", URL: "https://unlisted.invalid/"}, want: "allowlist"},
		{name: "allowlisted plain-http probe_http", egress: allowlisted, params: ConnectorStudioParams{Action: "probe_http", URL: "http://portal.example.com/"}, want: "HTTPS only"},
		{name: "allowlisted listed probe_http", egress: allowlisted, params: ConnectorStudioParams{Action: "probe_http", URL: "https://portal.example.com/api"}},
		{name: "allowlisted unlisted live session", egress: allowlisted, params: ConnectorStudioParams{Action: "start_copilot_session", URL: "https://unlisted.invalid/"}, want: "allowlist"},
		{name: "allowlisted live session goto", egress: allowlisted, params: ConnectorStudioParams{Action: "live_view", URL: "https://portal.example.com/", Steps: goUnlisted}, want: "allowlist"},
		{name: "allowlisted probe_browser goto", egress: allowlisted, params: ConnectorStudioParams{Action: "probe_browser", URL: "https://portal.example.com/", Steps: goUnlisted}, want: "allowlist"},
		{name: "allowlisted probe on an unrestricted session", egress: allowlisted, params: ConnectorStudioParams{Action: "probe_browser", SessionID: "s1"}, session: unrestrictedSession, want: "started without"},
		{name: "allowlisted probe on a restricted session", egress: allowlisted, params: ConnectorStudioParams{Action: "probe_browser", SessionID: "s1"}, session: restrictedSession},
		{name: "allowlisted connect_mcp is brokered", egress: allowlisted, params: ConnectorStudioParams{Action: "connect_mcp", URL: "https://unlisted.invalid/mcp"}},
		{name: "open", egress: OpenHostEgress(), params: ConnectorStudioParams{Action: "probe_http", URL: "https://unlisted.invalid/"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ConnectorStudioEgressRefusal(tc.egress, tc.params, tc.session)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A connector_studio instance built for a sealed run refuses before it looks
// for its handler, so a mis-wired roster still fails closed; any other
// posture hands the handler the posture it was built with.
func TestConnectorStudioToolHandsItsPostureToTheHandler(t *testing.T) {
	t.Parallel()
	var got []HostEgress
	ctx := WithConnectorStudioHandler(context.Background(), func(_ context.Context, egress HostEgress, _ ConnectorStudioParams) (any, error) {
		got = append(got, egress)
		return map[string]any{"ok": true}, nil
	})
	call := fantasy.ToolCall{Input: `{"action":"search_catalog","query":"acme"}`}

	resp, err := NewConnectorStudioTool(HostEgressFor(true, "", nil)).Run(ctx, call)
	if err != nil || !resp.IsError || !strings.Contains(resp.Content, "no network access") {
		t.Fatalf("sealed connector_studio = (%+v, %v), want the no-network refusal", resp, err)
	}
	if len(got) != 0 {
		t.Fatal("a sealed connector_studio reached its handler")
	}
	allowlisted := HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"})
	if resp, err := NewConnectorStudioTool(allowlisted).Run(ctx, call); err != nil || resp.IsError {
		t.Fatalf("allowlisted connector_studio = (%+v, %v)", resp, err)
	}
	if len(got) != 1 || got[0].Sealed() || !got[0].Restricted() {
		t.Fatalf("handler got posture %+v, want the allowlisted one", got)
	}
}

// Posture is HostEgress as plain data for the MCP broker's wire; it reads back
// unchanged, and an unknown or empty posture is sealed.
func TestHostEgressPostureRoundTrip(t *testing.T) {
	t.Parallel()
	for _, e := range []HostEgress{OpenHostEgress(), HostEgressFor(true, "", nil), HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"*.example.com"})} {
		p, list := e.Posture()
		back := HostEgressFromPosture(p, list)
		if back.Sealed() != e.Sealed() || back.Restricted() != e.Restricted() || !slices.Equal(back.allowlist, e.allowlist) {
			t.Errorf("posture %q %v read back as %+v, want %+v", p, list, back, e)
		}
	}
	for _, p := range []string{"", "lockdown", "Open"} {
		if !HostEgressFromPosture(p, nil).Sealed() {
			t.Errorf("posture %q is not sealed", p)
		}
	}
}
