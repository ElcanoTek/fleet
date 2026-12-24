// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ElcanoTek/fleet/internal/websession"
)

// The SPA serving contract (ADR-0091): hashed assets immutable, other public
// files revalidated, index.html never cached and rendered per request with
// the page's metadata and bootstrap; client routes fall back to index.html;
// an unknown route is the SPA's not-found page with a 404 status; the
// server-side work the Next server components did happens before the page.

func bootstrapOf(t *testing.T, body string) Bootstrap {
	t.Helper()
	m := regexp.MustCompile(`<script type="application/json" id="fleet-bootstrap">(.*?)</script>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no bootstrap in %q", body)
	}
	var b Bootstrap
	if err := json.Unmarshal([]byte(m[1]), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStaticAssetCaching(t *testing.T) {
	e := newTestEnv(t)
	res := e.do(req("GET", "/assets/index-abc123.js", ""))
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || readBody(t, res) != testAssetJS {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	if !strings.Contains(res.Header.Get("Content-Type"), "javascript") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%v", res.Header)
	}
	// Non-hashed public files revalidate by ETag (a deploy must be picked up),
	// and need no session.
	res = e.do(req("GET", "/sw.js", ""))
	etag := res.Header.Get("ETag")
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-cache" || etag == "" {
		t.Fatalf("sw.js: %d %v", res.StatusCode, res.Header)
	}
	if res := e.do(req("GET", "/sw.js", "", "If-None-Match", etag)); res.StatusCode != http.StatusNotModified {
		t.Fatalf("revalidation: %d", res.StatusCode)
	}
	// A missing hashed asset is a plain 404, never index.html (a stale tab
	// would try to run it as a module).
	res = e.do(req("GET", "/assets/gone-123.js", ""))
	if body := readBody(t, res); res.StatusCode != 404 || strings.Contains(body, "<html") {
		t.Fatalf("missing asset: %d %q", res.StatusCode, body)
	}
	// index.html and build-id.txt are not static files.
	for _, p := range []string{"/index.html", "/build-id.txt"} {
		if res := e.do(req("GET", p, "")); res.StatusCode == 200 && res.Header.Get("Cache-Control") == "no-cache" {
			t.Errorf("%s served as a static file", p)
		}
	}
	// Mutating a static path is refused.
	if res := e.do(req("POST", "/sw.js", "")); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST static: %d", res.StatusCode)
	}
}

// Static lookups are rooted and cleaned before they reach the bundle FS, so a
// dot-dot path — literal, percent-encoded, or with an encoded slash — can
// neither climb out of the bundle nor reach a hidden file (build-id.txt,
// index.html) by a back door.
func TestStaticPathTraversal(t *testing.T) {
	e := newTestEnv(t)
	for _, target := range []string{
		"/../../etc/passwd",
		"/assets/../../../etc/passwd",
		"/%2e%2e/%2e%2e/etc/passwd",
		"/assets/%2e%2e/%2e%2e/etc/passwd",
		"/assets/..%2f..%2fetc%2fpasswd",
		"/..%2fbuild-id.txt",
		"/assets/..%2fbuild-id.txt",
		"/x/%2e%2e/build-id.txt",
		"//build-id.txt",
		"/assets/..%5c..%5cbuild-id.txt",
	} {
		res := e.do(req("GET", target, ""))
		body := readBody(t, res)
		if cc := res.Header.Get("Cache-Control"); res.StatusCode == http.StatusOK && (cc == "no-cache" || strings.Contains(cc, "immutable")) {
			t.Errorf("%s served a static file: %d %q", target, res.StatusCode, body)
		}
		if strings.Contains(body, testBuildID) && !strings.Contains(body, "<html") {
			t.Errorf("%s leaked build-id.txt: %q", target, body)
		}
	}
	// A dot-dot that stays inside the bundle still resolves to the real file.
	if res := e.do(req("GET", "/assets/../sw.js", "")); res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("in-bundle dot-dot: %d %v", res.StatusCode, res.Header)
	}
}

func TestIndexRenderedPerRequest(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	e.chat.respond = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/brand/meta" {
			if !gatewayOnly(r) {
				t.Errorf("/brand/meta must carry only the gateway's principal: %v", r.Header)
			}
			_, _ = io.WriteString(w, `{"app_name":"Reklaim","login_title":"Reklaim it.","share_title":"","share_description":"<desc>","background_dark":"#0A0908","share_image_url":"https://evil.example/x.png"}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}
	res := e.do(signedIn(t, req("GET", "/settings/admin", "")))
	body := readBody(t, res)
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store, must-revalidate" || res.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	for _, want := range []string{
		"<title>Reklaim</title>",
		`<meta name="description" content="&lt;desc&gt;">`,
		`<meta property="og:title" content="Reklaim">`,
		`<meta property="og:image" content="` + testOrigin + `/share.png">`,
		`<meta property="og:image:width" content="1280">`,
		`<meta name="theme-color" media="(prefers-color-scheme: dark)" content="#0A0908">`,
		`<meta name="theme-color" media="(prefers-color-scheme: light)" content="#f4f6fb">`,
		`<meta name="robots" content="noindex, nofollow">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, "evil.example") {
		t.Error("an absolute share_image_url reached the page")
	}
	b := bootstrapOf(t, body)
	if b.BuildID != testBuildID || b.Branding.AppName != "Reklaim" || b.Branding.LoginTitle != "Reklaim it." || b.Session == nil || b.Session.Email != "alice@example.com" {
		t.Fatalf("%+v", b)
	}
	// The bootstrap is HTML-safe JSON: a branding value cannot close the script.
	e.chat.respond = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"app_name":"</script><script>alert(1)</script>"}`)
	}
	e.g.branding = newBrandingCache(e.g)
	body = readBody(t, e.do(signedIn(t, req("GET", "/chat", ""))))
	if strings.Contains(body, "</script><script>alert(1)") {
		t.Fatal("bootstrap/title not escaped")
	}
}

func TestClientRoutesAndNotFound(t *testing.T) {
	e := newTestEnv(t)
	for _, p := range []string{"/chat", "/patrols", "/orchestrator", "/settings", "/settings/connections", "/settings/personas", "/settings/memories", "/settings/prompts", "/settings/admin/users", "/help", "/help/chat", "/no-access"} {
		res := e.do(signedIn(t, req("GET", p, "")))
		body := readBody(t, res)
		if res.StatusCode != 200 || !strings.Contains(body, `id="fleet-bootstrap"`) || bootstrapOf(t, body).NotFound {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	for _, p := range []string{"/nope", "/help/not-a-guide", "/settings/nope"} {
		res := e.do(signedIn(t, req("GET", p, "")))
		if res.StatusCode != 404 || !bootstrapOf(t, readBody(t, res)).NotFound {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	// The Patrols page carries its own title.
	if body := readBody(t, e.do(signedIn(t, req("GET", "/patrols", "")))); !strings.Contains(body, "<title>Patrols — Fleet</title>") {
		t.Fatal("patrols title")
	}
	// Help pages carry their own titles.
	body := readBody(t, e.do(signedIn(t, req("GET", "/help/operations-center", ""))))
	if !strings.Contains(body, "<title>Background tasks guide — Fleet</title>") {
		t.Fatal("guide title")
	}
	if !strings.Contains(readBody(t, e.do(signedIn(t, req("GET", "/help", "")))), "<title>Guides — Fleet</title>") {
		t.Fatal("guides title")
	}
}

func TestServerSideRedirects(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	cases := []struct {
		path   string
		status int
		loc    string
	}{
		{"/", 307, "/chat"},
		{"/admin", 308, "/settings/admin"},
		{"/settings/admin/notifications", 308, "/settings/admin"},
		{"/orchestrator/tasks/abc%20def", 307, "/orchestrator?task=abc%20def"},
		{"/orchestrator/tasks/99999999-9999-9999-9999-999999999999", 307, "/orchestrator?task=99999999-9999-9999-9999-999999999999"},
	}
	for _, c := range cases {
		res := e.do(signedIn(t, req("GET", c.path, "")))
		if res.StatusCode != c.status || res.Header.Get("Location") != testOrigin+c.loc {
			t.Errorf("%s: %d %q", c.path, res.StatusCode, res.Header.Get("Location"))
		}
	}
}

// Ported from web/src/app/chat/page.test.tsx: the membership entry gate.
func TestChatMembershipGate(t *testing.T) {
	membership := func(status int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/auth/membership" {
				w.WriteHeader(status)
				return
			}
			_, _ = io.WriteString(w, `{}`)
		}
	}
	oidcTok, _ := websession.NewHMAC(testSecret).MintOIDC("x@omc.com", "e", "https://auth", "s")
	for _, source := range []string{"oidc", "elcano"} {
		e := newTestEnv(t, withOrigin(testOrigin))
		mk := func() *http.Request {
			if source == "oidc" {
				return withCookie(req("GET", "/chat", ""), websession.CookieName, oidcTok)
			}
			return withCookie(req("GET", "/chat", ""), "elcano_auth", e.mintElcano(t, "x@omc.com"))
		}
		e.chat.respond = membership(403)
		res := e.do(mk())
		if res.StatusCode != 307 || res.Header.Get("Location") != testOrigin+"/no-access" {
			t.Errorf("%s non-member: %d %q", source, res.StatusCode, res.Header.Get("Location"))
		}
		var probe recordedCall
		for _, c := range e.chat.calls {
			if c.Path == "/auth/membership" {
				probe = c
			}
		}
		if !probe.isSession("x@omc.com") {
			t.Errorf("%s: membership probe %v", source, probe.Header)
		}
		e.chat.respond = membership(200)
		if res := e.do(mk()); res.StatusCode != 200 {
			t.Errorf("%s member: %d", source, res.StatusCode)
		}
		// A failing backend must not trap the user on no-access.
		e.chat.respond = membership(500)
		if res := e.do(mk()); res.StatusCode != 200 {
			t.Errorf("%s backend error: %d", source, res.StatusCode)
		}
	}
	// Password sessions are members by construction: no probe.
	e := newTestEnv(t)
	e.do(signedIn(t, req("GET", "/chat", "")))
	for _, c := range e.chat.calls {
		if c.Path == "/auth/membership" {
			t.Fatal("password session probed membership")
		}
	}
}

// A Fleet whose only sign-in is SSO (central Auth, passwords off, no Elcano
// email links) never shows a card with just an SSO button: /login goes
// straight to Auth's sign-in page. A login error or ?manual=1 still renders
// the card, so a failed attempt cannot loop.
func TestSSOOnlyLoginGoesStraightToAuth(t *testing.T) {
	idp := &OIDCConfig{Issuer: "https://auth.example.com", ClientID: "c", ClientSecret: "s"}
	e := newTestEnv(t, withOrigin(testOrigin), withOIDC(idp))
	e.g.cfg.PasswordLoginDisabled = true
	e.g.cfg.ElcanoPubKeyB64 = ""
	for _, auto := range []bool{false, true} {
		idp.AutoStart = auto
		for _, q := range []string{"", "?sso=none", "?team_link=1"} {
			res := e.do(req("GET", "/login"+q, ""))
			if res.StatusCode != 307 || res.Header.Get("Location") != testOrigin+"/api/auth/oidc/start" {
				t.Errorf("auto-start=%v /login%s: %d %q", auto, q, res.StatusCode, res.Header.Get("Location"))
			}
		}
		for _, q := range []string{"?e=oidc_denied", "?e=oidc_error", "?manual=1"} {
			res := e.do(req("GET", "/login"+q, ""))
			if b := bootstrapOf(t, readBody(t, res)); res.StatusCode != 200 || !b.Login.OIDCEnabled || b.Login.PasswordLoginEnabled {
				t.Errorf("auto-start=%v /login%s: %d %+v", auto, q, res.StatusCode, b.Login)
			}
		}
	}
	res := e.do(req("GET", "/login?lang=pt", ""))
	if loc, _ := url.Parse(res.Header.Get("Location")); loc == nil || loc.Path != "/api/auth/oidc/start" || loc.Query().Get("lang") != "pt" || loc.Query().Has("silent") {
		t.Errorf("language lost on the way to Auth: %q", res.Header.Get("Location"))
	}
	// Another way in keeps the card: a password break-glass or email links.
	idp.AutoStart = false
	e.g.cfg.PasswordLoginDisabled = false
	if res := e.do(req("GET", "/login", "")); res.StatusCode != 200 {
		t.Errorf("break-glass passwords: %d", res.StatusCode)
	}
	e.g.cfg.PasswordLoginDisabled, e.g.cfg.ElcanoPubKeyB64 = true, e.pubB64
	if res := e.do(req("GET", "/login", "")); res.StatusCode != 200 {
		t.Errorf("email links on: %d", res.StatusCode)
	}
}

// Ported from the server half of web/src/app/login/login-card.test.tsx.
func TestLoginPageServerWiring(t *testing.T) {
	idp := &OIDCConfig{Issuer: "https://idp.example.com", ClientID: "c", ClientSecret: "s", ButtonLabel: "Sign in with Okta", AutoStart: true}
	e := newTestEnv(t, withOrigin(testOrigin), withOIDC(idp))
	res := e.do(req("GET", "/login", ""))
	if res.StatusCode != 307 || res.Header.Get("Location") != testOrigin+"/api/auth/oidc/start?silent=1" {
		t.Fatalf("auto-start: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	for _, q := range []string{"?sso=none", "?manual=1", "?e=invalid"} {
		res := e.do(req("GET", "/login"+q, ""))
		b := bootstrapOf(t, readBody(t, res))
		if res.StatusCode != 200 || !b.Login.OIDCEnabled || b.Login.OIDCLabel != "Sign in with Okta" || !b.Login.MagicLinkLoginEnabled {
			t.Errorf("%s: %d %+v", q, res.StatusCode, b.Login)
		}
	}
	idp.AutoStart = false
	if res := e.do(req("GET", "/login", "")); res.StatusCode != 200 {
		t.Fatalf("auto-start off: %d", res.StatusCode)
	}
	e.g.cfg.ElcanoPubKeyB64 = ""
	if b := bootstrapOf(t, readBody(t, e.do(req("GET", "/login", "")))); b.Login.MagicLinkLoginEnabled {
		t.Fatal("magic link enabled without AUTH_SIGNING_PUBKEY")
	}
	// Team link: the query or a parked cookie.
	if b := bootstrapOf(t, readBody(t, e.do(req("GET", "/login?team_link=1", "")))); !b.Login.TeamLink {
		t.Fatal("team_link query")
	}
	if b := bootstrapOf(t, readBody(t, e.do(withCookie(req("GET", "/login?e=invalid", ""), "fleet_team_link", testTeamLinkID)))); !b.Login.TeamLink {
		t.Fatal("parked cookie")
	}
	if b := bootstrapOf(t, readBody(t, e.do(req("GET", "/login", "")))); b.Login.TeamLink || b.Session != nil {
		t.Fatalf("%+v", b)
	}
	// The login page still renders with no backend at all.
	g, _ := New(Config{}, Options{Bundle: testBundle()})
	rec := newRecorder()
	g.ServeHTTP(rec, req("GET", "/login", ""))
	if rec.Code != 200 || bootstrapOf(t, rec.Body.String()).Branding.LoginTitle != "Welcome aboard." {
		t.Fatalf("no backend: %d", rec.Code)
	}
}

func TestSharedSnapshot(t *testing.T) {
	e := newTestEnv(t)
	e.chat.respond = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/shared/") {
			if !gatewayOnly(r) {
				t.Errorf("shared fetch must carry only the gateway's principal: %v", r.Header)
			}
			if r.RequestURI != "/shared/tok%201" {
				w.WriteHeader(404)
				return
			}
			_, _ = io.WriteString(w, `{"title":"T","messages":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}
	res := e.do(req("GET", "/shared/tok%201", ""))
	b := bootstrapOf(t, readBody(t, res))
	if res.StatusCode != 200 || !strings.Contains(string(b.Shared), `"title":"T"`) {
		t.Fatalf("%d %s", res.StatusCode, b.Shared)
	}
	res = e.do(req("GET", "/shared/revoked", ""))
	if b := bootstrapOf(t, readBody(t, res)); res.StatusCode != 404 || !b.NotFound || b.Shared != nil {
		t.Fatalf("revoked: %d", res.StatusCode)
	}
	// A long shared conversation is embedded whole, not truncated into a 404.
	big := strings.Repeat("y", 3<<20)
	e.chat.respond = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"title":"Long","messages":[{"role":"assistant","content":"`+big+`"}]}`)
	}
	res = e.do(req("GET", "/shared/long", ""))
	if b := bootstrapOf(t, readBody(t, res)); res.StatusCode != 200 || len(b.Shared) < 3<<20 {
		t.Fatalf("large snapshot: %d (%d bytes)", res.StatusCode, len(b.Shared))
	}
}

func TestNoBundleAnswers503ForPagesOnly(t *testing.T) {
	e := newTestEnv(t, withBundle(fstest.MapFS{}))
	if e.g.BundlePresent() || e.g.BuildID() != "dev" {
		t.Fatal("empty bundle reported present")
	}
	res := e.do(signedIn(t, req("GET", "/chat", "")))
	if res.StatusCode != 503 || !strings.Contains(readBody(t, res), "make build") {
		t.Fatalf("%d", res.StatusCode)
	}
	if res := e.do(signedIn(t, req("GET", "/api/personas", ""))); res.StatusCode != 200 {
		t.Fatalf("API without a bundle: %d", res.StatusCode)
	}
}

func TestIndexWithoutMarkersIsRejected(t *testing.T) {
	_, err := New(Config{}, Options{Bundle: fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}})
	if err == nil {
		t.Fatal("an index.html without the markers was accepted")
	}
}

func TestBuildIDFallsBackToIndexHash(t *testing.T) {
	b := testBundle()
	delete(b, "build-id.txt")
	e := newTestEnv(t, withBundle(b))
	if id := e.g.BuildID(); len(id) != 12 || id == testBuildID {
		t.Fatalf("%q", id)
	}
}

// The release check: the real embedded bundle (built by `make web` before
// `make bins`) is what EmbeddedBuildID reports. Without one it is "" — the
// release workflow fails on that.
func TestEmbeddedBuildIDMatchesPresence(t *testing.T) {
	id := EmbeddedBuildID()
	g, err := New(Config{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if g.BundlePresent() != (id != "") {
		t.Fatalf("present=%v id=%q", g.BundlePresent(), id)
	}
}

// A trailing slash on a page redirects (308) to the slash-less form with the
// query kept, as Next did — and the Location is always a same-origin path.
func TestTrailingSlashRedirect(t *testing.T) {
	e := newTestEnv(t)
	for target, want := range map[string]string{
		"/chat/":                  "/chat",
		"/settings/":              "/settings",
		"/help/chat/":             "/help/chat",
		"/shared/tok%201/":        "/shared/tok%201",
		"/chat/?c=abc&x=1":        "/chat?c=abc&x=1",
		"//evil.example/":         "/evil.example",
		"///evil.example//":       "/evil.example",
		"/%5Cevil.example/":       "/%5Cevil.example",
		"/settings//connections/": "/settings//connections",
	} {
		for _, m := range []string{"GET", "HEAD"} {
			res := e.do(signedIn(t, req(m, target, "")))
			loc := res.Header.Get("Location")
			if res.StatusCode != http.StatusPermanentRedirect || loc != want {
				t.Errorf("%s %s: %d %q, want 308 %q", m, target, res.StatusCode, loc, want)
			}
			if strings.HasPrefix(loc, "//") || strings.HasPrefix(loc, `/\`) || strings.Contains(loc, "://") {
				t.Errorf("%s: %q is not a same-origin path", target, loc)
			}
		}
	}
	// Not for the API, and not for a mutating method.
	if res := e.do(signedIn(t, req("GET", "/api/personas/", ""))); res.StatusCode == http.StatusPermanentRedirect {
		t.Errorf("/api redirected")
	}
	if res := e.do(signedIn(t, req("POST", "/chat/", "", "Origin", "http://fleet.example.com"))); res.StatusCode == http.StatusPermanentRedirect {
		t.Errorf("POST redirected")
	}
}

// The SPA's router reads the server-decided routes from the bootstrap, so the
// list cannot drift from servePage: every route here must be one servePage
// treats specially, and the membership gate's outcome page is in it.
func TestBootstrapCarriesFullLoadRoutes(t *testing.T) {
	e := newTestEnv(t)
	b := bootstrapOf(t, readBody(t, e.do(req("GET", "/login", ""))))
	got := strings.Join(b.FullLoadRoutes, ",")
	for _, want := range []string{"/login", "/no-access", "/shared/"} {
		if !strings.Contains(got, want) {
			t.Errorf("bootstrap fullLoadRoutes %q lacks %s", got, want)
		}
	}
}

// The caching contract (AGENTS.md "Caching"): only content-hashed /assets/*
// are long-cached; every other non-HTML file revalidates (no-cache + ETag);
// HTML is never stored; and no error answer on an asset URL ever carries the
// immutable header, so a cache can never pin an error.
func TestCachingPolicy(t *testing.T) {
	e := newTestEnv(t)
	const immutable = "public, max-age=31536000, immutable"
	cc := func(m, p string, headers ...string) (int, string, string) {
		res := e.do(req(m, p, "", headers...))
		return res.StatusCode, res.Header.Get("Cache-Control"), res.Header.Get("ETag")
	}
	if st, c, _ := cc("GET", "/assets/index-abc123.js"); st != 200 || c != immutable {
		t.Errorf("hashed asset: %d %q", st, c)
	}
	for _, p := range []string{"/sw.js", "/theme-init.js", "/icons/core-icons.svg"} {
		st, c, etag := cc("GET", p)
		if st == 404 {
			continue // not in the test bundle
		}
		if c != "no-cache" || etag == "" {
			t.Errorf("%s: %d %q etag %q, want no-cache + ETag", p, st, c, etag)
		}
	}
	if st, c, etag := cc("GET", "/api/theme"); st != 200 || c != "no-cache" || etag == "" {
		t.Errorf("/api/theme: %d %q %q", st, c, etag)
	}
	e.chat.respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = io.WriteString(w, "<svg/>")
	}
	if st, c, _ := cc("GET", "/api/brand/logo"); st != 200 || c != "no-cache" {
		t.Errorf("/api/brand/logo: %d %q", st, c)
	}
	res := e.do(signedIn(t, req("GET", "/api/brand/loading-logo", "")))
	if c, etag := res.Header.Get("Cache-Control"), res.Header.Get("ETag"); res.StatusCode != 200 || c != "no-cache" || etag == "" {
		t.Errorf("/api/brand/loading-logo: %d %q etag %q, want no-cache + ETag", res.StatusCode, c, etag)
	}
	for _, p := range []string{"/login", "/chat", "/no-such-page"} {
		if _, c, _ := cc("GET", p); strings.Contains(c, "max-age") || !strings.Contains(c, "no-store") {
			t.Errorf("%s (HTML): Cache-Control %q", p, c)
		}
	}
	// Errors on asset URLs: never immutable.
	for _, c := range []struct{ m, p string }{
		{"GET", "/assets/missing-999.js"},
		{"POST", "/assets/index-abc123.js"},
		{"DELETE", "/sw.js"},
	} {
		if st, got, _ := cc(c.m, c.p); st < 400 || strings.Contains(got, "immutable") {
			t.Errorf("%s %s: %d %q — an error must not be immutable", c.m, c.p, st, got)
		}
	}
}
