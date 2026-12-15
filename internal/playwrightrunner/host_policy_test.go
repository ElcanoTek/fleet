package playwrightrunner

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// onlyHost admits connections to one host:port.
func onlyHost(allowed string) HostPolicy {
	return func(hostport string) error {
		if hostport != allowed {
			return errors.New(hostport + " refused: the host is not on this deployment's network allowlist")
		}
		return nil
	}
}

// The guard proxy checks the run's HostPolicy before it dials anything, on a
// CONNECT tunnel and on a plain-HTTP request alike, and answers a refusal
// with a 403 that names the reason. Without the gate, the browser of a run in
// allowlisted mode reached any public host from the fleet process.
func TestHostPolicyGuardProxyRefusesBeforeDialing(t *testing.T) {
	var dials atomic.Int32
	dial := func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("dial attempted")
	}
	refused := &proxyRefusals{}
	addr, closeProxy, err := startSSRFGuardProxy(context.Background(), newHostPolicyGate(onlyHost("portal.example.com:443")).dial(dial), refused)
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	proxyURL, _ := url.Parse("http://" + addr)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	// Plain HTTP: the proxy forwards it itself, so it is checked as host:80.
	resp, err := client.Get("http://evil.example.net/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "Blocked by Fleet: evil.example.net:80 refused: the host is not on this deployment's network allowlist") {
		t.Fatalf("plain HTTP to an unlisted host = %d %q, want a 403 naming the allowlist", resp.StatusCode, body)
	}

	// HTTPS: a CONNECT tunnel the proxy refuses; the client sees a failed
	// tunnel, and the refusal is recorded for the browser's error message.
	if resp, err := client.Get("https://evil.example.net/x"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("CONNECT to an unlisted host succeeded")
	}
	msg := refused.explain("Page.goto: net::ERR_TUNNEL_CONNECTION_FAILED at https://evil.example.net/x", 0)
	if !strings.Contains(msg, "(evil.example.net:443 refused: the host is not on this deployment's network allowlist)") {
		t.Fatalf("explained error = %q, want the policy's reason", msg)
	}

	if n := dials.Load(); n != 0 {
		t.Fatalf("the proxy dialed %d time(s) for refused hosts", n)
	}

	// A listed host goes on to the SSRF-guarded dial.
	if resp, err := client.Get("https://portal.example.com/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected the stub dial to fail")
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("listed host: %d dial(s), want 1", n)
	}
}

// A live session's gate can be tightened after it started, so a call made
// under a restricted posture holds a session someone started under another
// (connector_studio, say); a nil policy never loosens it.
func TestHostPolicyGateRestrictsLater(t *testing.T) {
	var dials atomic.Int32
	dial := func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("dial attempted")
	}
	gate := newHostPolicyGate(nil)
	sess := &LiveSession{hosts: gate}
	guarded := gate.dial(dial)

	_, _ = guarded(context.Background(), "tcp", "evil.example.net:443")
	if dials.Load() != 1 {
		t.Fatal("an unrestricted gate must dial")
	}
	sess.RestrictHosts(onlyHost("portal.example.com:443"))
	sess.RestrictHosts(nil)
	_, err := guarded(context.Background(), "tcp", "evil.example.net:443")
	if hostPolicyRefusal(err) == "" {
		t.Fatalf("after RestrictHosts: err = %v, want a policy refusal", err)
	}
	if dials.Load() != 1 {
		t.Fatal("a restricted gate dialed an unlisted host")
	}
	(&LiveSession{}).RestrictHosts(onlyHost("x:443")) // a session without a gate must not panic
}
