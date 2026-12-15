// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ElcanoTek/fleet/internal/httpmw"
	"github.com/ElcanoTek/fleet/internal/principal"
	"github.com/ElcanoTek/fleet/internal/websession"
)

const (
	testSecret     = "test-session-secret-0123456789abcdef"
	testIndexHTML  = `<!doctype html><html><head><script src="/theme-init.js"></script>` + headMarker + `<link rel="stylesheet" href="/api/theme"></head><body><div id="root"></div>` + bootstrapMarker + `<script type="module" src="/assets/index-abc123.js"></script></body></html>`
	testBuildID    = "build-123"
	testAssetJS    = "console.log('fleet')"
	testOrigin     = "https://fleet.example.com"
	testTeamLinkID = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

// testBundle is a minimal built SPA.
func testBundle() fstest.MapFS {
	return fstest.MapFS{
		"index.html":             {Data: []byte(testIndexHTML)},
		"build-id.txt":           {Data: []byte(testBuildID + "\n")},
		"assets/index-abc123.js": {Data: []byte(testAssetJS)},
		"theme-init.js":          {Data: []byte("/* theme */")},
		"sw.js":                  {Data: []byte("/* sw */")},
		"icons/core-icons.svg":   {Data: []byte("<svg/>")},
	}
}

// recordedCall is one request a fake backend received.
type recordedCall struct {
	Method     string
	URI        string
	Path       string
	RawPath    string
	Header     http.Header
	Body       string
	RemoteAddr string
	// Who is the principal the call carried; HasWho whether it carried one.
	Who    principal.Principal
	HasWho bool
}

// fakeBackend records requests and answers with respond (default: 200 {}).
type fakeBackend struct {
	mu      sync.Mutex
	calls   []recordedCall
	respond func(w http.ResponseWriter, r *http.Request)
}

func (f *fakeBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	who, hasWho := principal.From(r.Context())
	f.calls = append(f.calls, recordedCall{r.Method, r.RequestURI, r.URL.Path, r.URL.RawPath, r.Header.Clone(), string(body), r.RemoteAddr, who, hasWho})
	f.mu.Unlock()
	if f.respond != nil {
		f.respond(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{}`)
}

// fakeOrchestrator is a fakeBackend that routes like the orchestrator: the
// mount asks it which routes exist (chi's Find), and it registers the routes
// the browser has always reached (orchQueryPolicy's keys) plus the two the
// gateway serves with its own response shape.
type fakeOrchestrator struct {
	*fakeBackend
	routes *chi.Mux
}

func newFakeOrchestrator(b *fakeBackend) *fakeOrchestrator {
	mux := chi.NewRouter()
	keys := append(OrchestratorQueryPolicyRoutes(), "GET /tasks/{task_id}/stream", "GET /tasks/{task_id}/workspace/*")
	for _, k := range keys {
		method, pattern, _ := strings.Cut(k, " ")
		mux.Method(method, pattern, b)
	}
	return &fakeOrchestrator{fakeBackend: b, routes: mux}
}

func (f *fakeOrchestrator) Find(rctx *chi.Context, method, path string) string {
	return f.routes.Find(rctx, method, path)
}

func (f *fakeBackend) last(t *testing.T) recordedCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("backend was not called")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeBackend) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type testEnv struct {
	g      *Gateway
	chat   *fakeBackend
	orch   *fakeBackend
	priv   ed25519.PrivateKey
	pubB64 string
}

type envOpt func(*Config, *Options)

func withOrigin(o string) envOpt {
	return func(c *Config, _ *Options) { c.PublicOrigin = parseOrigin(o) }
}

// withTrustedProxies sets FLEET_TRUSTED_PROXIES.
func withTrustedProxies(ips ...string) envOpt {
	return func(c *Config, _ *Options) {
		parsed := make([]net.IP, 0, len(ips))
		for _, ip := range ips {
			parsed = append(parsed, net.ParseIP(ip))
		}
		c.TrustedProxies = httpmw.NewTrustedProxies(parsed)
	}
}

func withOIDC(o *OIDCConfig) envOpt { return func(c *Config, _ *Options) { c.OIDC = o } }

func withBundle(b BundleFS) envOpt { return func(_ *Config, opts *Options) { opts.Bundle = b } }

func newTestEnv(t *testing.T, opts ...envOpt) *testEnv {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{chat: &fakeBackend{}, orch: &fakeBackend{}, priv: priv, pubB64: base64.StdEncoding.EncodeToString(pub)}
	cfg := Config{
		SessionSecret:   testSecret,
		ElcanoPubKeyB64: e.pubB64,
	}
	o := Options{Chat: e.chat, Orchestrator: newFakeOrchestrator(e.orch), Bundle: testBundle()}
	for _, fn := range opts {
		fn(&cfg, &o)
	}
	g, err := New(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	e.g = g
	return e
}

// response is what the gateway wrote, captured by a recorder: an in-memory
// body with nothing to close (which is also why it is not an *http.Response —
// bodyclose would want every one of them closed).
type response struct {
	StatusCode int
	Header     http.Header
	Body       *bytes.Reader
}

// Cookies parses the Set-Cookie headers like http.Response.Cookies.
func (r *response) Cookies() []*http.Cookie {
	return (&http.Response{Header: r.Header}).Cookies()
}

func (e *testEnv) do(r *http.Request) *response {
	rec := httptest.NewRecorder()
	e.g.ServeHTTP(rec, r)
	return &response{StatusCode: rec.Code, Header: rec.Header(), Body: bytes.NewReader(rec.Body.Bytes())}
}

func mintHMAC(t *testing.T, email string) string {
	t.Helper()
	tok, err := websession.NewHMAC(testSecret).Mint(email, "epoch-1")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (e *testEnv) mintElcano(t *testing.T, email string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"email": email, "tenant": "", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()})
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(e.priv, []byte(body)))
}

func req(method, target string, body string, headers ...string) *http.Request {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	r.Host = "fleet.example.com"
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	return r
}

func withCookie(r *http.Request, name, value string) *http.Request {
	r.AddCookie(&http.Cookie{Name: name, Value: value})
	return r
}

func signedIn(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	return withCookie(r, websession.CookieName, mintHMAC(t, "alice@example.com"))
}

func readBody(t *testing.T, res *response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func setCookies(res *response) string {
	return strings.Join(res.Header.Values("Set-Cookie"), "\n")
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

// isGateway reports whether c carried the gateway's own principal for email.
func (c recordedCall) isGateway(email string) bool {
	return c.HasWho && c.Who.AuthMethod == principal.MethodGateway && c.Who.Email == email
}

// isSession reports whether c carried a session principal for email.
func (c recordedCall) isSession(email string) bool {
	return c.HasWho && c.Who.AuthMethod == principal.MethodSession && c.Who.Email == email
}

// noIdentityHeaders reports whether c carried none of the retired identity
// or service-token headers.
func (c recordedCall) noIdentityHeaders() bool {
	for _, h := range []string{"X-User-Email", "X-User-Session-Epoch", "X-User-Session-Source", "X-External-Issuer", "X-External-Subject", "X-Chat-Server-Token", "X-Orchestrator-Server-Token"} {
		if c.Header.Get(h) != "" {
			return false
		}
	}
	return true
}

// gatewayOnly reports whether r carries the gateway's identity-less
// principal and no identity or service-token header.
func gatewayOnly(r *http.Request) bool {
	p, ok := principal.From(r.Context())
	return ok && p.AuthMethod == principal.MethodGateway && p.Email == "" &&
		(recordedCall{Header: r.Header}).noIdentityHeaders()
}
