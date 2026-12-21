// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The server's page list is a copy of the SPA's route table: pagePaths and
// helpGuides decide which URLs get index.html with a 200 (servePage) and which
// links may be parked through sign-in (returnRoute). The SPA routes in
// web/src/App.tsx. When the two drifted, Settings → Admin → Task sweep
// (/settings/admin/sweep) rendered when reached from the settings nav, but a
// reload, a bookmark or a direct visit got the not-found page with a 404, and
// a signed-out visit to it lost the page on its way through sign-in.
//
// The tests below read App.tsx itself rather than a list exported from it: a
// route is written there as a path literal and nowhere else, so reading every
// literal in route() and settingsPages finds a new route in whatever shape it
// is written, with nothing to regenerate. If the table changes shape, the
// reader fails loudly instead of finding nothing.

// TestTaskSweepPageServed is that page: served on a direct load and kept
// through sign-in.
func TestTaskSweepPageServed(t *testing.T) {
	const page = "/settings/admin/sweep"
	e := newTestEnv(t, withOrigin(testOrigin))

	t.Run("direct load", func(t *testing.T) {
		res := e.do(signedIn(t, req("GET", page, "")))
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, `<div id="root"></div>`) || bootstrapOf(t, body).NotFound {
			t.Fatalf("%d, notFound=%v", res.StatusCode, bootstrapOf(t, body).NotFound)
		}
	})

	t.Run("kept through sign-in", func(t *testing.T) {
		// Signed out: parked on the way to /login, and the sign-in landing
		// goes on to it.
		if parked := bounce(t, e, page); parked != page {
			t.Fatalf("parked %q, want %q", parked, page)
		}
		landAndFollow(t, e, signedIn(t, req("GET", "/", "")), page, page)

		// /login?return_to= (a page whose session turned out revoked) too.
		q := "/login?" + returnToParam + "=" + url.QueryEscape(page)
		if got, ok := parkedValue(t, e.do(req("GET", q, ""))); !ok || got != page {
			t.Fatalf("return_to signed out: parked %q (%v)", got, ok)
		}
		if res := e.do(signedIn(t, req("GET", q, ""))); res.StatusCode != http.StatusTemporaryRedirect || res.Header.Get("Location") != testOrigin+page {
			t.Fatalf("return_to signed in: %d %q", res.StatusCode, res.Header.Get("Location"))
		}
	})
}

// appRoutes is the SPA's route table as web/src/App.tsx writes it: exact
// paths, prefixes (a literal ending in "/", such as "/shared/"), and the
// /help/{slug} guides.
type appRoutes struct {
	exact, prefixes, guides []string
}

// appSource is web/src/App.tsx, the SPA's router.
var appSource = filepath.Join("..", "..", "web", "src", "App.tsx")

// block returns the text from the line that starts with start to the first
// line after it that is exactly end: one top-level declaration of App.tsx.
func block(t *testing.T, src, start, end string) string {
	t.Helper()
	i := strings.Index(src, "\n"+start)
	if i < 0 {
		t.Fatalf("%s: no %q: the route table moved; point this test at it", appSource, start)
	}
	rest := src[i+1:]
	j := strings.Index(rest, "\n"+end+"\n")
	if j < 0 {
		t.Fatalf("%s: %q does not end with a line %q", appSource, start, end)
	}
	return rest[:j]
}

var (
	// pathLiteral is a quoted absolute path, in any of the three quotes.
	// Imports are "@/…", never "/…".
	pathLiteral = regexp.MustCompile("[\"'`](/[A-Za-z0-9/_.-]*)[\"'`]")
	// pathPattern is a regular expression literal anchored at a path prefix,
	// such as /^\/help\/([^/]+)$/: a prefix route.
	pathPattern = regexp.MustCompile(`/\^((?:\\/[A-Za-z0-9_.-]+)+)\\/`)
	// guideKey is a GUIDE_TITLES key: `chat:` or `"operations-center":`.
	guideKey = regexp.MustCompile(`(?m)^\s*"?([a-z0-9-]+)"?\s*:`)
)

// readAppRoutes reads the route table from App.tsx: every quoted path, and
// every path a regular expression is anchored at, in route() and in the
// settingsPages table it looks paths up in; and the GUIDE_TITLES keys that
// decide which /help/{slug} is a guide. Reading every path literal (not one
// shape of if) means a route added in any form counts.
func readAppRoutes(t *testing.T) appRoutes {
	t.Helper()
	raw, err := os.ReadFile(appSource)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	table := block(t, src, "export function route(", "}") + block(t, src, "const settingsPages", "};")
	seen := map[string]bool{}
	var r appRoutes
	for _, m := range pathLiteral.FindAllStringSubmatch(table, -1) {
		p := m[1]
		if seen[p] {
			continue
		}
		seen[p] = true
		if strings.HasSuffix(p, "/") {
			r.prefixes = append(r.prefixes, p)
		} else {
			r.exact = append(r.exact, p)
		}
	}
	for _, m := range pathPattern.FindAllStringSubmatch(table, -1) {
		if p := strings.ReplaceAll(m[1], `\/`, "/") + "/"; !seen[p] {
			seen[p] = true
			r.prefixes = append(r.prefixes, p)
		}
	}
	for _, m := range guideKey.FindAllStringSubmatch(block(t, src, "const GUIDE_TITLES", "};"), -1) {
		r.guides = append(r.guides, m[1])
	}
	sort.Strings(r.exact)
	sort.Strings(r.prefixes)
	sort.Strings(r.guides)
	// A reading that finds nothing would pass everything below.
	for _, want := range []string{"/chat", "/settings", "/settings/admin"} {
		if !slices.Contains(r.exact, want) {
			t.Fatalf("%s: read no route %s from the route table (got %v); the table changed shape, so update readAppRoutes", appSource, want, r.exact)
		}
	}
	if len(r.guides) == 0 {
		t.Fatalf("%s: read no guide from GUIDE_TITLES", appSource)
	}
	return r
}

// TestServerPagesMatchAppRoutes fails when the server's page list and the
// SPA's route table disagree, naming each route the server is missing (a
// reload of it is a 404, and sign-in drops it) and each page the server still
// serves that the SPA no longer has (a 200 for the SPA's not-found page).
func TestServerPagesMatchAppRoutes(t *testing.T) {
	app := readAppRoutes(t)

	var missing, extra []string
	for _, p := range app.exact {
		if !pagePaths[p] {
			missing = append(missing, p)
		}
	}
	for p := range pagePaths {
		if !slices.Contains(app.exact, p) {
			extra = append(extra, p)
		}
	}
	for _, slug := range app.guides {
		if _, ok := helpGuides[slug]; !ok {
			missing = append(missing, "/help/"+slug)
		}
	}
	for slug := range helpGuides {
		if !slices.Contains(app.guides, slug) {
			extra = append(extra, "/help/"+slug)
		}
	}
	// A prefix route has its own case in servePage, not a pagePaths entry:
	// the shared snapshot is fetched there, and a guide is looked up in
	// helpGuides (checked above).
	served := []string{"/shared/", "/help/"}
	for _, p := range app.prefixes {
		if !slices.Contains(served, p) {
			missing = append(missing, p+"… (a prefix: a case in servePage, then list it in this test)")
		}
	}
	// The routes servePage decides (fullLoadRoutes) are routes of the SPA.
	for _, p := range fullLoadRoutes {
		if !slices.Contains(app.exact, p) && !slices.Contains(app.prefixes, p) {
			extra = append(extra, p+" (fullLoadRoutes)")
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("web/src/App.tsx routes these pages but internal/webui does not serve them (add them to pagePaths or helpGuides in spa.go):\n  %s", strings.Join(missing, "\n  "))
	}
	if len(extra) > 0 {
		t.Errorf("internal/webui serves these pages but web/src/App.tsx no longer routes them (remove them from spa.go):\n  %s", strings.Join(extra, "\n  "))
	}
}

// TestEveryAppRouteServed loads every route of the SPA's table through the
// gateway: index.html with a 200 and no not-found verdict, and — except for
// sign-in's own pages — a link that survives sign-in.
func TestEveryAppRouteServed(t *testing.T) {
	app := readAppRoutes(t)
	e := newTestEnv(t, withOrigin(testOrigin))
	pages := append(make([]string, 0, len(app.exact)+len(app.guides)), app.exact...)
	for _, slug := range app.guides {
		pages = append(pages, "/help/"+slug)
	}
	for _, p := range pages {
		r := signedIn(t, req("GET", p, ""))
		if p == "/login" {
			r = req("GET", p, "") // signed in, /login moves on to /chat
		}
		res := e.do(r)
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, `id="fleet-bootstrap"`) || bootstrapOf(t, body).NotFound {
			t.Errorf("%s: %d, want the SPA's page with a 200", p, res.StatusCode)
		}
		signIn := p == "/login" || p == "/no-access"
		if returnRoute(p) == signIn {
			t.Errorf("%s: kept through sign-in = %v, want %v", p, returnRoute(p), !signIn)
		}
	}
	// The unknown stays unknown: a 404 with the not-found verdict.
	for _, p := range []string{"/nope", "/settings/admin/nope", "/settings/admin/sweep/x", "/help/nope", "/chat/x"} {
		res := e.do(signedIn(t, req("GET", p, "")))
		if res.StatusCode != http.StatusNotFound || !bootstrapOf(t, readBody(t, res)).NotFound {
			t.Errorf("%s: %d, want 404", p, res.StatusCode)
		}
		if returnRoute(p) {
			t.Errorf("%s: kept through sign-in", p)
		}
	}
}

// TestDefaultFullLoadRoutesMatchServer holds the SPA's default bootstrap
// (DEFAULT_BOOTSTRAP in web/src/app/lib/bootstrap.ts, used when a page has no
// server bootstrap) to the list the server sends, so the router hands the
// same routes to the browser either way.
func TestDefaultFullLoadRoutesMatchServer(t *testing.T) {
	const source = "../../web/src/app/lib/bootstrap.ts"
	raw, err := os.ReadFile(filepath.FromSlash(source))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*fullLoadRoutes:\s*\[([^\]]*)\]`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("%s: no fullLoadRoutes: [...] default; point this test at it", source)
	}
	quoted := regexp.MustCompile(`"([^"]*)"`).FindAllSubmatch(m[1], -1)
	client := make([]string, 0, len(quoted))
	for _, q := range quoted {
		client = append(client, string(q[1]))
	}
	if !slices.Equal(client, fullLoadRoutes) {
		t.Fatalf("%s default fullLoadRoutes %q, server sends %q", source, client, fullLoadRoutes)
	}
}
