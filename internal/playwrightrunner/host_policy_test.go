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

// The guard proxy checks the run's HostPolicy before it dials a CONNECT
// tunnel, and with a policy set it refuses plain-HTTP requests outright, a
// listed host on port 443 included (the policy sees only host:port, so
// http://<listed>:443/ would otherwise pass as HTTPS). Each refusal is a 403
// or a failed tunnel that names the reason. Without the policy, the browser
// of a run in allowlisted mode reached any public host from the fleet process.
func TestHostPolicyGuardProxyRefusesBeforeDialing(t *testing.T) {
	var dials atomic.Int32
	dial := func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("dial attempted")
	}
	refused := &proxyRefusals{}
	addr, closeProxy, err := startSSRFGuardProxy(context.Background(), dial, refused, onlyHost("portal.example.com:443"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	proxyURL, _ := url.Parse("http://" + addr)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	for _, target := range []string{"http://evil.example.net/x", "http://portal.example.com:443/x", "http://portal.example.com/x"} {
		resp, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "Blocked by Fleet: plain HTTP refused: this run's network allowlist permits HTTPS only") {
			t.Fatalf("plain HTTP %s = %d %q, want a 403 refusing cleartext", target, resp.StatusCode, body)
		}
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
		t.Fatalf("the proxy dialed %d time(s) for refused requests", n)
	}

	// A listed host over HTTPS goes on to the SSRF-guarded dial.
	if resp, err := client.Get("https://portal.example.com/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected the stub dial to fail")
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("listed host: %d dial(s), want 1", n)
	}
}

// Without a policy the proxy forwards plain HTTP as before (open egress).
func TestGuardProxyWithoutPolicyForwardsPlainHTTP(t *testing.T) {
	var dials atomic.Int32
	dial := func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("dial attempted")
	}
	addr, closeProxy, err := startSSRFGuardProxy(context.Background(), dial, &proxyRefusals{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	proxyURL, _ := url.Parse("http://" + addr)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := client.Get("http://anywhere.example.net/x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if dials.Load() != 1 {
		t.Fatalf("open egress: %d dial(s), want the request forwarded", dials.Load())
	}
}
