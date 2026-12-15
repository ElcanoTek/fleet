// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Ported from web/src/app/lib/csrf.test.ts.

func csrfReq(host, origin, xfh string) *http.Request {
	r := httptest.NewRequest("POST", "http://"+host+"/api/foo", nil)
	r.Host = host
	// The local reverse proxy (Caddy on the box, Vite in `make dev`) is the
	// peer, so forwarded headers are honoured where no origin is configured.
	r.RemoteAddr = "127.0.0.1:41000"
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if xfh != "" {
		r.Header.Set("X-Forwarded-Host", xfh)
	}
	return r
}

func TestVerifyOriginWithoutCanonicalOrigin(t *testing.T) {
	g := newTestEnv(t).g
	cases := []struct {
		name              string
		host, origin, xfh string
		ok                bool
	}{
		{"same origin", "chat.example.com", "http://chat.example.com", "", true},
		{"missing Origin", "chat.example.com", "", "", false},
		{"cross origin", "chat.example.com", "http://evil.example.net", "", false},
		{"malformed Origin", "chat.example.com", "not-a-url", "", false},
		{"x-forwarded-host ahead of host", "127.0.0.1:3000", "https://chat.example.com", "chat.example.com", true},
		{"mismatching origin, matching host", "chat.example.com", "https://attacker.example", "", false},
		{"port-specific localhost dev", "localhost:3000", "http://localhost:3000", "", true},
	}
	for _, c := range cases {
		if got := g.originRejection(csrfReq(c.host, c.origin, c.xfh)) == ""; got != c.ok {
			t.Errorf("%s: ok=%v want %v", c.name, got, c.ok)
		}
	}
}

func TestVerifyOriginWithCanonicalOrigin(t *testing.T) {
	g := newTestEnv(t, withOrigin("https://fleet.example.com")).g
	cases := []struct {
		name              string
		host, origin, xfh string
		ok                bool
	}{
		{"origin matching only a spoofed x-forwarded-host", "fleet.example.com", "https://evil.example.net", "evil.example.net", false},
		{"canonical origin despite spoofed x-forwarded-host", "fleet.example.com", "https://fleet.example.com", "evil.example.net", true},
		{"loopback tunnel localhost", "localhost:3000", "http://localhost:3000", "", true},
		{"loopback tunnel 127.0.0.1", "127.0.0.1:3000", "http://127.0.0.1:3000", "", true},
		{"loopback tunnel [::1]", "[::1]:3000", "http://[::1]:3000", "", true},
		{"loopback origin, other port", "localhost:3000", "http://localhost:8080", "", false},
		{"loopback origin, real deployment host", "fleet.example.com", "http://localhost:3000", "", false},
		{"x-forwarded-host ignored for the loopback exception", "fleet.example.com", "http://localhost:3000", "localhost:3000", false},
		{"lookalike loopback subdomain", "localhost.evil.example:3000", "http://localhost.evil.example:3000", "", false},
		{"non-loopback cross origin", "fleet.example.com", "https://evil.example.net", "", false},
		{"plain-http origin on the https deployment host", "fleet.example.com", "http://fleet.example.com", "", false},
		{"plain-http origin, explicit port", "fleet.example.com", "http://fleet.example.com:443", "", false},
	}
	for _, c := range cases {
		if got := g.originRejection(csrfReq(c.host, c.origin, c.xfh)) == ""; got != c.ok {
			t.Errorf("%s: ok=%v want %v", c.name, got, c.ok)
		}
	}
}

// An https deployment refuses a plain-http Origin naming its own host: that
// page was served over plain HTTP, where a network attacker can write it.
// Without a configured origin the expected scheme is the request's own, read
// from X-Forwarded-Proto only when a trusted proxy (or loopback) sent it.
func TestVerifyOriginRequiresHTTPSOriginOnHTTPSDeployment(t *testing.T) {
	g := newTestEnv(t).g

	viaProxy := csrfReq("chat.example.com", "http://chat.example.com", "")
	viaProxy.Header.Set("X-Forwarded-Proto", "https")
	if g.originRejection(viaProxy) == "" {
		t.Error("http Origin accepted on a request the proxy says arrived over https")
	}
	viaProxy.Header.Set("Origin", "https://chat.example.com")
	if reason := g.originRejection(viaProxy); reason != "" {
		t.Errorf("https Origin on an https request: %s", reason)
	}

	tlsDirect := csrfReq("chat.example.com", "http://chat.example.com", "")
	tlsDirect.RemoteAddr = "203.0.113.9:5000"
	tlsDirect.TLS = &tls.ConnectionState{}
	if g.originRejection(tlsDirect) == "" {
		t.Error("http Origin accepted on a TLS connection")
	}

	// A direct client cannot claim https to make its http Origin look wrong,
	// nor (more to the point) is its X-Forwarded-Proto read at all.
	plain := csrfReq("chat.example.com", "http://chat.example.com", "")
	plain.RemoteAddr = "203.0.113.9:5000"
	plain.Header.Set("X-Forwarded-Proto", "https")
	if reason := g.originRejection(plain); reason != "" {
		t.Errorf("plain-http request with a spoofed X-Forwarded-Proto: %s", reason)
	}
}

// X-Forwarded-Host picks the expected host only when the peer is a proxy we
// trust: loopback or FLEET_TRUSTED_PROXIES. A client that reaches the
// listener directly cannot name the host its forged Origin should match.
func TestVerifyOriginIgnoresForwardedHostFromUntrustedPeer(t *testing.T) {
	g := newTestEnv(t).g
	r := csrfReq("chat.example.com", "https://evil.example.net", "evil.example.net")
	r.RemoteAddr = "203.0.113.9:5000"
	if g.originRejection(r) == "" {
		t.Fatal("Origin matched a spoofed X-Forwarded-Host from a direct client")
	}

	trusted := newTestEnv(t, withTrustedProxies("203.0.113.9")).g
	r = csrfReq("10.0.0.5:3000", "https://chat.example.com", "chat.example.com")
	r.RemoteAddr = "203.0.113.9:5000"
	if reason := trusted.originRejection(r); reason != "" {
		t.Fatalf("X-Forwarded-Host from a trusted proxy: %s", reason)
	}
}

func TestCSRFRejectionShapeAndOrder(t *testing.T) {
	e := newTestEnv(t)
	// The gate's 401 comes first for an unauthenticated mutating request.
	if res := e.do(req("POST", "/api/conversations", "{}", "Origin", "https://evil.example")); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", res.StatusCode)
	}
	// Signed in, a cross-site POST is a 403 {"error":"forbidden"} that never
	// reaches the backend; the reason is not leaked.
	res := e.do(signedIn(t, req("POST", "/api/conversations", "{}", "Origin", "https://evil.example")))
	body := readBody(t, res)
	if res.StatusCode != http.StatusForbidden || strings.TrimSpace(body) != `{"error":"forbidden"}` {
		t.Fatalf("%d %q", res.StatusCode, body)
	}
	if e.chat.count() != 0 {
		t.Fatal("a CSRF-rejected request reached the backend")
	}
	// GETs are not origin-checked.
	if res := e.do(signedIn(t, req("GET", "/api/conversations", ""))); res.StatusCode != http.StatusOK {
		t.Fatalf("GET: %d", res.StatusCode)
	}
	// Every mutating verb on every registered mutating route is checked:
	// a cross-site request reaches no backend.
	for _, rt := range readNextRoutes(t) {
		if !isMutating(rt.method) || rt.path == "/api/auth/backchannel-logout" {
			continue
		}
		before := e.chat.count() + e.orch.count()
		res := e.do(signedIn(t, req(rt.method, samplePath(rt.path), "{}", "Origin", "https://evil.example")))
		if res.StatusCode != http.StatusForbidden || e.chat.count()+e.orch.count() != before {
			t.Errorf("%s %s: %d without a CSRF rejection", rt.method, rt.path, res.StatusCode)
		}
	}
}
