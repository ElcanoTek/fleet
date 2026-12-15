package tools

import (
	"context"
	"errors"
	neturl "net/url"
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
	if OpenHostEgress().browserHostPolicy() != nil {
		t.Fatal("open egress must not install a browser host policy")
	}
	sealed := HostEgressFor(true, "", nil).browserHostPolicy()
	if sealed == nil || sealed("reports.example.com:443") == nil {
		t.Fatal("a sealed run's browser must be refused every connection")
	}
	policy := HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"*.example.com"}).browserHostPolicy()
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

// A turn's roster follows the turn's network posture (ADR-0126). Sealed (an
// interactive Lockdown conversation, a scheduled task without allow_network,
// fleet-wide lockdown): no web_fetch and no playwright_browser, while
// download_url stays for fleet-download handles. Allowlisted: all three
// present, web_fetch held to the allowlist. Before this, NewTurnTools took no
// posture at all, so every turn got all three with unrestricted host egress.
func TestNewTurnToolsFollowsHostEgress(t *testing.T) {
	sealed := rosterByName(NewTurnTools(nil, nil, HostEgressFor(true, sandbox.NetworkModeOpen, nil)).Tools)
	for _, name := range []string{WebFetchToolName, PlaywrightBrowserToolName} {
		if _, ok := sealed[name]; ok {
			t.Errorf("a sealed turn must not be offered %s", name)
		}
	}
	if _, ok := sealed["download_url"]; !ok {
		t.Error("a sealed turn keeps download_url for fleet-download handles")
	}

	open := rosterByName(NewTurnTools(nil, nil, OpenHostEgress()).Tools)
	for _, name := range []string{WebFetchToolName, PlaywrightBrowserToolName, "download_url"} {
		if _, ok := open[name]; !ok {
			t.Errorf("an open turn must be offered %s", name)
		}
	}
	if len(open)-len(sealed) != 2 {
		t.Errorf("sealed roster differs from open by %d tools, want exactly web_fetch and playwright_browser", len(open)-len(sealed))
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
