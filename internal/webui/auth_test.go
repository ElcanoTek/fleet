// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/httpmw"
	"github.com/ElcanoTek/fleet/internal/principal"
	"github.com/ElcanoTek/fleet/internal/websession"
)

// Ported from web/src/app/api/auth/{login,logout,elcano-login}/route.test.ts.

func loginBackend(verifyStatus int, verifyOK bool, epoch string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/verify":
			if verifyStatus != http.StatusOK {
				w.WriteHeader(verifyStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": verifyOK})
		case "/auth/session-epoch":
			if epoch == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"session_epoch": epoch})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func loginReq(form string) *http.Request {
	return req("POST", "/api/auth/login", form, "Origin", "https://fleet.example.com", "Content-Type", "application/x-www-form-urlencoded")
}

func TestLoginMintsAnEpochBoundSession(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	e.chat.respond = loginBackend(200, true, "epoch-7")
	res := e.do(loginReq("email=+Bob%40X.com+&password=hunter2"))
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != testOrigin+"/" {
		t.Fatalf("%d %q", res.StatusCode, res.Header.Get("Location"))
	}
	var verify recordedCall
	for _, c := range e.chat.calls {
		if c.Path == "/auth/verify" {
			verify = c
		}
	}
	if verify.Body != `{"email":"bob@x.com","password":"hunter2"}` || !verify.isGateway("bob@x.com") || !verify.noIdentityHeaders() {
		t.Fatalf("verify call %q %v", verify.Body, verify.Header)
	}
	c := setCookies(res)
	for _, want := range []string{"elcano_session=", "HttpOnly", "SameSite=Lax", "Secure", "Path=/", "Max-Age=86400"} {
		if !strings.Contains(c, want) {
			t.Errorf("cookie %q lacks %q", c, want)
		}
	}
	tok := strings.TrimPrefix(strings.SplitN(c, ";", 2)[0], "elcano_session=")
	s := websession.NewHMAC(testSecret).Verify(tok)
	if s == nil || s.Email != "bob@x.com" || s.Epoch != "epoch-7" {
		t.Fatalf("minted %+v", s)
	}
}

func TestLoginErrorCodes(t *testing.T) {
	cases := []struct {
		name     string
		form     string
		backend  func(http.ResponseWriter, *http.Request)
		wantCode string
	}{
		{"missing fields", "email=&password=", loginBackend(200, true, "e"), "missing"},
		{"throttled", "email=a@x.com&password=p", loginBackend(http.StatusTooManyRequests, false, "e"), "throttled"},
		{"server error", "email=a@x.com&password=p", loginBackend(http.StatusInternalServerError, false, "e"), "server"},
		{"invalid", "email=a@x.com&password=p", loginBackend(200, false, "e"), "invalid"},
		{"no epoch", "email=a@x.com&password=p", loginBackend(200, true, ""), "server"},
	}
	for _, c := range cases {
		e := newTestEnv(t, withOrigin(testOrigin))
		e.chat.respond = c.backend
		res := e.do(loginReq(c.form))
		if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != testOrigin+"/login?e="+c.wantCode {
			t.Errorf("%s: %d %q", c.name, res.StatusCode, res.Header.Get("Location"))
		}
		if strings.Contains(setCookies(res), "elcano_session=") {
			t.Errorf("%s: minted a cookie", c.name)
		}
	}
	// CSRF first: a cross-site login is a 403 and never reaches verify.
	e := newTestEnv(t)
	res := e.do(req("POST", "/api/auth/login", "email=a@x.com&password=p", "Origin", "https://evil.example", "Content-Type", "application/x-www-form-urlencoded"))
	if res.StatusCode != 403 || e.chat.count() != 0 {
		t.Fatalf("login CSRF: %d", res.StatusCode)
	}
	// No secret configured: fail closed, no cookie.
	g, _ := New(Config{}, Options{Chat: http.HandlerFunc(loginBackend(200, true, "e")), Bundle: testBundle()})
	rec := newRecorder()
	g.ServeHTTP(rec, loginReq("email=a@x.com&password=p"))
	if !strings.HasSuffix(rec.Header().Get("Location"), "/login?e=server") || strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ""), "elcano_session=e") {
		t.Fatalf("no secret: %q", rec.Header().Get("Location"))
	}
}

func TestLogoutClearsEverythingAndLandsOnManualLogin(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	e.g.cfg.ElcanoCookieDomain = "example.com"
	res := e.do(req("POST", "/api/auth/logout", "", "Origin", testOrigin))
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != testOrigin+"/login?manual=1" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q %q", res.StatusCode, res.Header.Get("Location"), res.Header.Get("Cache-Control"))
	}
	cookies := res.Header.Values("Set-Cookie")
	want := []string{
		"elcano_session=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
		"elcano_auth=; Domain=example.com; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
		"elcano_auth=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
		"fleet_oidc_state=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
		"fleet_oidc_nonce=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
		"fleet_oidc_verifier=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
		"fleet_oidc_language=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure",
	}
	if strings.Join(cookies, "\n") != strings.Join(want, "\n") {
		t.Fatalf("cookies:\n%s", strings.Join(cookies, "\n"))
	}
}

func TestLogoutWithCentralAuthGoesToRPInitiatedLogout(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin), withOIDC(&OIDCConfig{Issuer: "https://auth.example.com/tenant", ClientID: "fleet app", ClientSecret: "s"}))
	res := e.do(req("POST", "/api/auth/logout", "", "Origin", testOrigin))
	if res.Header.Get("Location") != "https://auth.example.com/logout?client_id=fleet+app" {
		t.Fatalf("%q", res.Header.Get("Location"))
	}
	// A malformed issuer must not turn logout into a 500 that keeps the cookies.
	e = newTestEnv(t, withOrigin(testOrigin), withOIDC(&OIDCConfig{Issuer: "::not a url", ClientID: "c", ClientSecret: "s"}))
	res = e.do(req("POST", "/api/auth/logout", "", "Origin", testOrigin))
	if res.Header.Get("Location") != testOrigin+"/login?manual=1" || !strings.Contains(setCookies(res), "elcano_session=;") {
		t.Fatalf("%q", res.Header.Get("Location"))
	}
	// CSRF applies.
	if res := e.do(req("POST", "/api/auth/logout", "", "Origin", "https://evil.example")); res.StatusCode != 403 {
		t.Fatalf("logout CSRF: %d", res.StatusCode)
	}
}

func TestElcanoLoginHandoff(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	res := e.do(req("GET", "/api/auth/elcano-login", ""))
	want := "https://auth.elcanotek.com/?return_to=" + url.QueryEscape(testOrigin+"/")
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != strings.ReplaceAll(want, "+", "%20") {
		t.Fatalf("%d %q", res.StatusCode, res.Header.Get("Location"))
	}
	res = e.do(req("GET", "/api/orchestrator/auth/elcano-login", ""))
	if !strings.HasSuffix(res.Header.Get("Location"), url.QueryEscape(testOrigin+"/orchestrator")) {
		t.Fatalf("%q", res.Header.Get("Location"))
	}
	// AUTH_LOGIN_URL overrides, trailing slashes stripped.
	e.g.cfg.AuthLoginURL = "https://login.example.com//"
	res = e.do(req("GET", "/api/auth/elcano-login", ""))
	if !strings.HasPrefix(res.Header.Get("Location"), "https://login.example.com/?return_to=") {
		t.Fatalf("%q", res.Header.Get("Location"))
	}
	// Without a public key the button must not loop through auth.
	e.g.cfg.ElcanoPubKeyB64 = ""
	res = e.do(req("GET", "/api/auth/elcano-login", ""))
	if res.Header.Get("Location") != testOrigin+"/login?e=elcano_unavailable" {
		t.Fatalf("%q", res.Header.Get("Location"))
	}
}

func TestRedirectURLPrefersCanonicalOriginOverForwardedHeaders(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	r := req("GET", "/chat", "", "X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "http")
	if got := e.g.redirectURL(r, "/login"); got != testOrigin+"/login" {
		t.Fatalf("%q", got)
	}
	if !e.g.secureRequest(r) {
		t.Fatal("canonical https origin not secure")
	}
	// A configured plain-http origin (loopback deploys) is insecure.
	e = newTestEnv(t, withOrigin("http://127.0.0.1:3000"))
	if e.g.secureRequest(req("GET", "/", "", "X-Forwarded-Proto", "https")) {
		t.Fatal("plain-http origin reported secure")
	}
	// No origin: forwarded headers from a proxy we trust (loopback, or
	// FLEET_TRUSTED_PROXIES), then the connection.
	e = newTestEnv(t)
	r = req("GET", "/chat", "", "X-Forwarded-Host", "proxy.example", "X-Forwarded-Proto", "https")
	r.RemoteAddr = "127.0.0.1:41000"
	if got := e.g.redirectURL(r, "/login"); got != "https://proxy.example/login" || !e.g.secureRequest(r) {
		t.Fatalf("%q", got)
	}
	r.RemoteAddr = "[::1]:41000"
	if got := e.g.redirectURL(r, "/login"); got != "https://proxy.example/login" {
		t.Fatalf("[::1] proxy: %q", got)
	}
	// A client that reaches the listener directly cannot pick the redirect
	// host or the Secure decision with forwarded headers.
	r.RemoteAddr = "203.0.113.9:5000"
	if got := e.g.redirectURL(r, "/login"); got != "http://fleet.example.com/login" || e.g.secureRequest(r) {
		t.Fatalf("direct client steered the redirect: %q secure=%v", got, e.g.secureRequest(r))
	}
	// ...unless it is a configured trusted proxy.
	if got := newTestEnv(t, withTrustedProxies("203.0.113.9")).g.redirectURL(r, "/login"); got != "https://proxy.example/login" {
		t.Fatalf("trusted proxy: %q", got)
	}
	if got := e.g.redirectURL(req("GET", "/chat", ""), "/login"); got != "http://fleet.example.com/login" {
		t.Fatalf("%q", got)
	}
	// An unparseable configured origin is treated as unset.
	if parseOrigin("not a url") != nil || parseOrigin("") != nil {
		t.Fatal("bad origin parsed")
	}
}

func TestSessionAndVersionEndpoints(t *testing.T) {
	e := newTestEnv(t)
	res := e.do(signedIn(t, req("GET", "/api/session", "")))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/api/session status %d", res.StatusCode)
	}
	var got struct {
		Email         string `json:"email"`
		ExpiresAt     int64  `json:"expires_at"`
		IdleExpiresAt int64  `json:"idle_expires_at"`
	}
	b := readBody(t, res)
	if err := json.Unmarshal([]byte(b), &got); err != nil {
		t.Fatalf("unmarshal %q: %v", b, err)
	}
	now := time.Now().Unix()
	if got.Email != "alice@example.com" {
		t.Fatalf("email = %q", got.Email)
	}
	if got.ExpiresAt < now+websession.AbsoluteSeconds-10 || got.ExpiresAt > now+websession.AbsoluteSeconds+10 {
		t.Fatalf("expires_at = %d, expected ~%d", got.ExpiresAt, now+websession.AbsoluteSeconds)
	}
	if got.IdleExpiresAt < now+websession.IdleSeconds-10 || got.IdleExpiresAt > now+websession.IdleSeconds+10 {
		t.Fatalf("idle_expires_at = %d, expected ~%d", got.IdleExpiresAt, now+websession.IdleSeconds)
	}

	res = e.do(signedIn(t, req("GET", "/api/version", "")))
	vb, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(vb), `"buildId":"`+testBuildID+`"`) || res.Header.Get(BuildIDHeader) != testBuildID || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%q %v", vb, res.Header)
	}
}

func TestSessionExpiryMetadata(t *testing.T) {
	t.Run("HMAC refresh updates idle_expires_at in both /api/session and bootSession", func(t *testing.T) {
		e := newTestEnv(t)
		mintedAt := time.Now().Add(-5 * time.Minute)
		tok, err := websession.NewHMAC(testSecret).WithClock(func() time.Time { return mintedAt }).Mint("alice@example.com", "epoch-1")
		if err != nil {
			t.Fatal(err)
		}
		wantExp := mintedAt.Unix() + websession.AbsoluteSeconds
		oldIdle := mintedAt.Unix() + websession.IdleSeconds

		res := e.do(withCookie(req("GET", "/api/session", ""), websession.CookieName, tok))
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status %d", res.StatusCode)
		}
		var payload struct {
			Email         string `json:"email"`
			ExpiresAt     int64  `json:"expires_at"`
			IdleExpiresAt int64  `json:"idle_expires_at"`
		}
		if err := json.Unmarshal([]byte(readBody(t, res)), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ExpiresAt != wantExp {
			t.Fatalf("expires_at = %d, want %d", payload.ExpiresAt, wantExp)
		}
		if payload.IdleExpiresAt <= oldIdle {
			t.Fatalf("idle_expires_at = %d, expected refresh past %d", payload.IdleExpiresAt, oldIdle)
		}

		// The initial page bootstrap carries the same metadata.
		page := e.do(withCookie(req("GET", "/chat", ""), websession.CookieName, tok))
		if page.StatusCode != http.StatusOK {
			t.Fatalf("page status %d", page.StatusCode)
		}
		html := readBody(t, page)
		const marker = `<script type="application/json" id="fleet-bootstrap">`
		start := strings.Index(html, marker)
		if start < 0 {
			t.Fatalf("missing bootstrap script in %q", html)
		}
		raw := html[start+len(marker):]
		raw, _, ok := strings.Cut(raw, `</script>`)
		if !ok {
			t.Fatalf("unterminated bootstrap script in %q", html)
		}
		var boot Bootstrap
		if err := json.Unmarshal([]byte(raw), &boot); err != nil {
			t.Fatalf("unmarshal boot: %v", err)
		}
		if boot.Session == nil || boot.Session.ExpiresAt != wantExp || boot.Session.IdleExpiresAt <= oldIdle {
			t.Fatalf("boot.Session = %+v, want exp=%d idle>%d", boot.Session, wantExp, oldIdle)
		}
	})

	t.Run("elcano_auth session exposes expires_at and omits idle_expires_at", func(t *testing.T) {
		e := newTestEnv(t)
		res := e.do(withCookie(req("GET", "/api/session", ""), websession.DefaultElcanoCookieName, e.mintElcano(t, "carol@example.com")))
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status %d", res.StatusCode)
		}
		body := readBody(t, res)
		if strings.Contains(body, `"idle_expires_at"`) {
			t.Fatalf("elcano_auth should omit idle_expires_at, got %s", body)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatal(err)
		}
		exp, ok := payload["expires_at"].(float64)
		if !ok || int64(exp) <= time.Now().Unix() {
			t.Fatalf("expires_at = %v", payload["expires_at"])
		}
	})

	t.Run("expired cookie answers 401 on /api/session", func(t *testing.T) {
		e := newTestEnv(t)
		expiredAt := time.Now().Add(-(websession.AbsoluteSeconds + 60) * time.Second)
		tok, err := websession.NewHMAC(testSecret).WithClock(func() time.Time { return expiredAt }).Mint("alice@example.com", "epoch-1")
		if err != nil {
			t.Fatal(err)
		}
		res := e.do(withCookie(req("GET", "/api/session", ""), websession.CookieName, tok))
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", res.StatusCode)
		}
	})
}

func TestMCPOAuthCallback(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	e.chat.respond = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"name":"Linear"}`) }
	res := e.do(signedIn(t, req("GET", "/api/oauth/mcp/callback?code=c1&state=s1", "")))
	if res.Header.Get("Location") != testOrigin+"/settings/connections?connected=Linear" {
		t.Fatalf("%q", res.Header.Get("Location"))
	}
	if got := e.chat.last(t); got.Method != "POST" || got.Body != `{"code":"c1","state":"s1"}` {
		t.Fatalf("%s %q", got.Method, got.Body)
	}
	// The provider's own code is passed on as it came (the page words the
	// standard ones and shows any other inside a general message); its
	// error_description is not, and neither is an ?error= value that is not
	// shaped like a code (a letter, then letters, digits and underscores, up
	// to 64): a link can put any text there, and the page would show it as
	// the code the provider sent.
	for target, want := range map[string]string{
		"/api/oauth/mcp/callback?error=access_denied":                                   "?error=access_denied",
		"/api/oauth/mcp/callback?error=invalid_scope&error_description=Scope+x+refused": "?error=invalid_scope",
		"/api/oauth/mcp/callback?error=vendor_policy_blocked":                           "?error=vendor_policy_blocked",
		"/api/oauth/mcp/callback?error=OAUTH_APP_BLOCKED":                               "?error=OAUTH_APP_BLOCKED",
		"/api/oauth/mcp/callback?error=visit_https://evil.example/unlock":               "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=call:%2B1-800-555-0100":                          "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=evil.example":                                    "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=1-800-555-0100":                                  "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=Account.locked.call.1-800-555-0100":              "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=x.y-z":                                           "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=_access_denied":                                  "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=Your+account+is+locked":                          "?error=authorization_failed",
		"/api/oauth/mcp/callback?error=" + strings.Repeat("a", 65):                      "?error=authorization_failed",
		"/api/oauth/mcp/callback?code=c1":                                               "?error=missing_code_or_state",
	} {
		if got := e.do(signedIn(t, req("GET", target, ""))).Header.Get("Location"); got != testOrigin+"/settings/connections"+want {
			t.Errorf("%s: %q", target, got)
		}
	}
}

// When chat-server refuses to finish a sign-in, the page gets one of fleet's
// codes (mcpOAuthErrors), each of which it words in the interface language,
// and never chat-server's text: a detail used to go into ?error= as it came
// ("state expired", or remote_mcp_disabled's English sentence naming two
// environment variables), and so did any JSON "error" chat-server answered
// (not_a_member, read_only), which the page showed as bare codes (QA #2102).
func TestMCPOAuthCallbackRefusalCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   mcpOAuthError
	}{
		{"json detail", 400, `{"detail":"state expired"}`, mcpOAuthFailed},
		{"provider code relayed in detail", 400, `{"error":"authorization_failed","detail":"access_denied"}`, mcpOAuthFailed},
		{"hosted connections off", 503, `{"error":"remote_mcp_disabled","detail":"remote MCP OAuth is not configured on this server (set FLEET_MCP_OAUTH_ENCRYPTION_KEY and FLEET_PUBLIC_BASE_URL)"}`, mcpOAuthDisabled},
		{"expired flow", 409, "authorization session expired or already used — start the connection again\n", mcpOAuthFailed},
		{"failed exchange", 400, "exchange authorization code: token endpoint answered 400\n", mcpOAuthFailed},
		{"not a member", 403, `{"error":"not_a_member"}`, mcpOAuthFailed},
		{"viewer", 403, `{"error":"read_only"}`, mcpOAuthFailed},
		{"server error", 500, "internal server error\n", mcpOAuthFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, withOrigin(testOrigin))
			e.chat.respond = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}
			got := e.do(signedIn(t, req("GET", "/api/oauth/mcp/callback?code=c&state=s", ""))).Header.Get("Location")
			if want := testOrigin + "/settings/connections?error=" + string(tc.want); got != want {
				t.Fatalf("Location %q, want %q", got, want)
			}
		})
	}

	t.Run("no chat backend", func(t *testing.T) {
		e := newTestEnv(t, withOrigin(testOrigin))
		e.g.chat = nil
		got := e.do(signedIn(t, req("GET", "/api/oauth/mcp/callback?code=c&state=s", ""))).Header.Get("Location")
		if want := testOrigin + "/settings/connections?error=" + string(mcpOAuthBackendUnreachable); got != want {
			t.Fatalf("Location %q, want %q", got, want)
		}
	})
}

// The password form's body is capped (64 KiB) before it is parsed, in either
// encoding, so an oversized login — multipart especially, which would
// otherwise spill to temp files — is refused without reaching the backend.
func TestLoginBodyIsCapped(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	e.chat.respond = loginBackend(200, true, "epoch-1")
	pad := strings.Repeat("x", 200<<10)

	res := e.do(loginReq("email=bob%40x.com&password=hunter2&pad=" + pad))
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "/login?e=") {
		t.Fatalf("oversized urlencoded login: %d %q", res.StatusCode, loc)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("email", "bob@x.com")
	_ = mw.WriteField("password", "hunter2")
	fw, _ := mw.CreateFormFile("blob", "big.bin")
	_, _ = fw.Write([]byte(pad))
	_ = mw.Close()
	res = e.do(req("POST", "/api/auth/login", body.String(), "Origin", "https://fleet.example.com", "Content-Type", mw.FormDataContentType()))
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "/login?e=") {
		t.Fatalf("oversized multipart login: %d %q", res.StatusCode, loc)
	}
	for _, c := range e.chat.calls {
		if c.Path == "/auth/verify" {
			t.Fatalf("an oversized login reached /auth/verify")
		}
	}

	// A normal multipart login still works.
	body.Reset()
	mw = multipart.NewWriter(&body)
	_ = mw.WriteField("email", "bob@x.com")
	_ = mw.WriteField("password", "hunter2")
	_ = mw.Close()
	res = e.do(req("POST", "/api/auth/login", body.String(), "Origin", "https://fleet.example.com", "Content-Type", mw.FormDataContentType()))
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != testOrigin+"/" {
		t.Fatalf("multipart login: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
}

// Password sign-in is limited per client address before the backend's
// process-wide verify guard is reached, so one address's attempts leave room
// for everyone else's.
func TestLoginIsLimitedPerClientAddress(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	// A backend whose verify guard admits 30 attempts in total.
	verifies := 0
	ok := loginBackend(200, true, "epoch-1")
	e.chat.respond = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/verify" {
			verifies++
			if verifies > 30 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": principal.Email(r.Context()) == "bob@x.com"})
			return
		}
		ok(w, r)
	}
	from := func(addr, form string) string {
		r := loginReq(form)
		r.RemoteAddr = addr
		return e.do(r).Header.Get("Location")
	}
	for i := 0; i < 31; i++ {
		loc := from("203.0.113.40:5000", "email=user"+strconv.Itoa(i)+"%40x.com&password=wrong")
		want := testOrigin + "/login?e=invalid"
		if i >= loginAttemptsPerClientPerMinute {
			want = testOrigin + "/login?e=throttled"
		}
		if loc != want {
			t.Fatalf("attempt %d from one address: %q, want %q", i+1, loc, want)
		}
	}
	if verifies != loginAttemptsPerClientPerMinute {
		t.Fatalf("backend saw %d attempts from one address, want %d", verifies, loginAttemptsPerClientPerMinute)
	}
	if loc := from("198.51.100.7:6000", "email=bob%40x.com&password=right"); loc != testOrigin+"/" {
		t.Fatalf("sign-in from another address: %q, want success", loc)
	}
}

func TestLoginClientKeyGroupsIPv6ByPrefix(t *testing.T) {
	a := loginClientKey(netip.MustParseAddr("2001:db8:1:2::1"))
	b := loginClientKey(netip.MustParseAddr("2001:db8:1:2:ffff::9"))
	c := loginClientKey(netip.MustParseAddr("2001:db8:1:3::1"))
	if a != b || a == c {
		t.Fatalf("IPv6 keys: %q %q %q", a, b, c)
	}
	if got := loginClientKey(netip.MustParseAddr("203.0.113.9")); got != "203.0.113.9" {
		t.Fatalf("IPv4 key %q", got)
	}
}

// loginAttemptsFrom drives password sign-ins through e: n attempts with a wrong
// password (distinct emails), then one valid sign-in, each from remote with
// the given X-Forwarded-For (empty = none). It returns the Location of every
// attempt.
func loginAttemptsFrom(e *testEnv, n int, remote, xffWrong, xffValid string) []string {
	e.chat.respond = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/verify" {
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": principal.Email(r.Context()) == "bob@x.com"})
			return
		}
		loginBackend(200, true, "epoch-1")(w, r)
	}
	var locs []string
	do := func(form, xff string) {
		r := loginReq(form)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		locs = append(locs, e.do(r).Header.Get("Location"))
	}
	for i := 0; i < n; i++ {
		do("email=user"+strconv.Itoa(i)+"%40x.com&password=wrong", xffWrong)
	}
	do("email=bob%40x.com&password=right", xffValid)
	return locs
}

// With no trusted proxy configured, requests from loopback (the usual reverse
// proxy in front of the gateway) cannot be told apart per client, so the
// per-address limit is not applied: 31 failed attempts from 127.0.0.1 do not
// stop a valid sign-in from the same address.
func TestLoginNotLimitedPerAddressBehindUntrustedLoopbackProxy(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	locs := loginAttemptsFrom(e, 31, "127.0.0.1:40000", "", "")
	for i, loc := range locs[:31] {
		if loc != testOrigin+"/login?e=invalid" {
			t.Fatalf("attempt %d: %q, want invalid (not throttled)", i+1, loc)
		}
	}
	if last := locs[31]; last != testOrigin+"/" {
		t.Fatalf("valid sign-in after 31 attempts: %q, want success", last)
	}
	// The same holds for a private-range peer (an ingress controller).
	e = newTestEnv(t, withOrigin(testOrigin))
	if locs := loginAttemptsFrom(e, 31, "10.2.3.4:40000", "", ""); locs[31] != testOrigin+"/" {
		t.Fatalf("private peer: %q", locs[31])
	}
}

// With the proxy trusted, the X-Forwarded-For client is limited per address,
// and another client behind the same proxy is not affected. A request from
// the proxy without the header is not limited per address.
func TestLoginLimitedPerForwardedClientBehindTrustedProxy(t *testing.T) {
	withProxy := func(c *Config, _ *Options) {
		c.TrustedProxies = httpmw.NewTrustedProxies([]net.IP{net.ParseIP("127.0.0.1")})
	}
	e := newTestEnv(t, withOrigin(testOrigin), withProxy)
	locs := loginAttemptsFrom(e, 11, "127.0.0.1:40000", "203.0.113.50", "198.51.100.60")
	if locs[loginAttemptsPerClientPerMinute-1] != testOrigin+"/login?e=invalid" || locs[loginAttemptsPerClientPerMinute] != testOrigin+"/login?e=throttled" {
		t.Fatalf("forwarded client: %v", locs)
	}
	if locs[11] != testOrigin+"/" {
		t.Fatalf("another client behind the proxy: %q, want success", locs[11])
	}

	e = newTestEnv(t, withOrigin(testOrigin), withProxy)
	if locs := loginAttemptsFrom(e, 31, "127.0.0.1:40000", "", ""); locs[30] != testOrigin+"/login?e=invalid" || locs[31] != testOrigin+"/" {
		t.Fatalf("proxy without header: %v", locs[29:])
	}
}
