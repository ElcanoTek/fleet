// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"io/fs"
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
// Two nets hold the copy to the app, reading the web sources directly (no
// exported list to regenerate):
//
//   - TestServerPagesMatchAppRoutes reads App.tsx's route table: the quoted
//     paths and the paths a regular expression is anchored at inside route(),
//     the quoted keys of settingsPages, and the keys of GUIDE_TITLES (App.tsx
//     states this as the rule for writing a route). A route written another
//     way (a helper, a second table, a computed key) is not seen by it; a
//     table that changes shape fails the reader loudly.
//   - TestPageLinksServed reads every page link written in web/src (the
//     settings nav, the settings search, dialogs, the guides) and requires the
//     server to serve it. That catches a page the first net cannot see as soon
//     as anything links to it: the settings nav's link to the sweep page would
//     have, whatever shape App.tsx took.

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
// paths, prefixes (a path ending in "/", such as "/shared/"), and the
// /help/{slug} guides.
type appRoutes struct {
	exact, prefixes, guides []string
}

var (
	// webSrc is the web app's source tree; appSource its router.
	webSrc    = filepath.Join("..", "..", "web", "src")
	appSource = filepath.Join(webSrc, "App.tsx")
)

func readSource(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// block returns the text of file from the line that starts with start to the
// first line after it that is exactly end: one top-level declaration.
func block(t *testing.T, file, src, start, end string) string {
	t.Helper()
	i := strings.Index(src, "\n"+start)
	if i < 0 {
		t.Fatalf("%s: no %q: the declaration moved; point this test at it", file, start)
	}
	rest := src[i+1:]
	j := strings.Index(rest, "\n"+end+"\n")
	if j < 0 {
		t.Fatalf("%s: %q does not end with a line %q", file, start, end)
	}
	return rest[:j]
}

var (
	// pathLiteral is a quoted absolute path, in any of the three quotes.
	// Imports are "@/…", never "/…".
	pathLiteral = regexp.MustCompile("[\"'`](/[A-Za-z0-9/_.-]*)[\"'`]")
	// pathPattern is a regular expression literal anchored at a path: a
	// prefix (/^\/help\/([^/]+)$/) or a whole path (/^\/x$/).
	pathPattern = regexp.MustCompile(`/\^((?:\\/[A-Za-z0-9_.-]+)+)(\\/|\$)`)
	// objectKey is a plain object key on its own line: `chat:`,
	// `"operations-center":` or `'release_notes':`.
	objectKey = regexp.MustCompile(`(?m)^\s*["']?([A-Za-z0-9_-]+)["']?\s*:`)
	// guideSlug is a GUIDES entry's slug (help/guideContent.ts).
	guideSlug = regexp.MustCompile(`(?m)^\s*slug:\s*["']([^"']+)["']`)
)

// pathsIn returns the exact paths and the prefixes text names: its quoted
// paths (one ending in "/", other than / itself, is a prefix) and the paths
// its regular expressions are anchored at. Both are sorted and without duplicates.
func pathsIn(text string) (exact, prefixes []string) {
	seen := map[string]bool{}
	add := func(p string) {
		if seen[p] {
			return
		}
		seen[p] = true
		if p != "/" && strings.HasSuffix(p, "/") {
			prefixes = append(prefixes, p)
		} else {
			exact = append(exact, p)
		}
	}
	for _, m := range pathLiteral.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, m := range pathPattern.FindAllStringSubmatch(text, -1) {
		p := strings.ReplaceAll(m[1], `\/`, "/")
		if m[2] != "$" {
			p += "/"
		}
		add(p)
	}
	sort.Strings(exact)
	sort.Strings(prefixes)
	return exact, prefixes
}

// readAppRoutes reads the route table from App.tsx, as far as the rule
// App.tsx states: the quoted paths and anchored regular expressions inside
// route(), the quoted keys of settingsPages, and the keys of GUIDE_TITLES.
func readAppRoutes(t *testing.T) appRoutes {
	t.Helper()
	src := readSource(t, appSource)
	table := block(t, appSource, src, "export function route(", "}") + block(t, appSource, src, "const settingsPages", "};")
	var r appRoutes
	r.exact, r.prefixes = pathsIn(table)
	for _, m := range objectKey.FindAllStringSubmatch(block(t, appSource, src, "const GUIDE_TITLES", "};"), -1) {
		r.guides = append(r.guides, m[1])
	}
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

// guideSlugs are the guides the /help index and the guide nav link to
// (GUIDES in web/src/app/help/guideContent.ts).
func guideSlugs(t *testing.T) []string {
	t.Helper()
	file := filepath.Join(webSrc, "app", "help", "guideContent.ts")
	src := readSource(t, file)
	found := guideSlug.FindAllStringSubmatch(block(t, file, src, "export const GUIDES", "] as const;"), -1)
	slugs := make([]string, 0, len(found))
	for _, m := range found {
		slugs = append(slugs, m[1])
	}
	if len(slugs) == 0 {
		t.Fatalf("%s: read no slug from GUIDES", file)
	}
	sort.Strings(slugs)
	return slugs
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
	// The guides: the router's GUIDE_TITLES, and GUIDES, which the /help
	// index and the guide nav link to.
	for list, slugs := range map[string][]string{"GUIDE_TITLES": app.guides, "GUIDES": guideSlugs(t)} {
		for _, slug := range slugs {
			if _, ok := helpGuides[slug]; !ok {
				missing = append(missing, "/help/"+slug+" ("+list+")")
			}
		}
		for slug := range helpGuides {
			if !slices.Contains(slugs, slug) {
				extra = append(extra, "/help/"+slug+" (not in "+list+")")
			}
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
		t.Errorf("web/src routes these pages but internal/webui does not serve them (add them to pagePaths or helpGuides in spa.go):\n  %s", strings.Join(missing, "\n  "))
	}
	if len(extra) > 0 {
		t.Errorf("internal/webui serves these pages but web/src no longer routes them (remove them from spa.go):\n  %s", strings.Join(extra, "\n  "))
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
	for _, p := range []string{"/nope", "/settings/admin/nope", "/settings/admin/sweep/x", "/help/nope", "/help/constructor", "/chat/x"} {
		res := e.do(signedIn(t, req("GET", p, "")))
		if res.StatusCode != http.StatusNotFound || !bootstrapOf(t, readBody(t, res)).NotFound {
			t.Errorf("%s: %d, want 404", p, res.StatusCode)
		}
		if returnRoute(p) {
			t.Errorf("%s: kept through sign-in", p)
		}
	}
}

// TestClientAliasesServed holds the aliases the SPA's router resolves on its
// own (resolveAlias in web/src/app/lib/navigation.tsx) to the server's: a
// link to one is a full load whenever it is opened from outside the app, so
// every path it names must be one the server answers, by a redirect of its
// own (/, adminAlias, a task link) or as a page.
func TestClientAliasesServed(t *testing.T) {
	file := filepath.Join(webSrc, "app", "lib", "navigation.tsx")
	exact, prefixes := pathsIn(block(t, file, readSource(t, file), "export function resolveAlias(", "}"))
	if !slices.Contains(exact, "/admin") {
		t.Fatalf("%s: read no /admin alias from resolveAlias (got %v); update this test", file, exact)
	}
	for _, p := range exact {
		if p != "/" && !adminAlias(p) && !pagePaths[p] {
			t.Errorf("%s: resolveAlias names %s, which the server neither redirects nor serves (a link to it is a 404 on a full load)", file, p)
		}
	}
	for _, p := range prefixes {
		if p != "/orchestrator/tasks/" {
			t.Errorf("%s: resolveAlias names the prefix %s, which the server does not redirect (servePage handles /orchestrator/tasks/ only)", file, p)
		}
	}
}

var (
	// pageLink is a path into the app written in web/src: a quoted path, or
	// a Markdown link's target. A path that runs into ${…} is read up to
	// there; a path ending in "/" is the front of a link built at run time
	// and is skipped.
	pageLink = regexp.MustCompile("[\"'`(](/[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*)(/?)")
	// webSourceFile is a file the links are read from; tests are not (they
	// write made-up paths on purpose).
	webSourceFile, webTestFile = regexp.MustCompile(`\.(tsx?|md)$`), regexp.MustCompile(`[._]test\.|\.spec\.`)
)

// TestPageLinksServed is the second net: every link into the app written in
// web/src (components, helpers, the guides and design notes; not tests) is
// served by the server, through the server's own redirects, and is kept
// through sign-in. A link counts when its first segment is one of the app's
// areas (the first segments of App.tsx's routes); /api/… and the like are not
// pages.
func TestPageLinksServed(t *testing.T) {
	app := readAppRoutes(t)
	areas := map[string]bool{}
	for _, p := range append(slices.Clone(app.exact), app.prefixes...) {
		areas[strings.SplitN(p, "/", 3)[1]] = true
	}
	links := map[string][]string{} // path → files
	err := filepath.WalkDir(webSrc, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == "node_modules" || name == "generated" {
				return filepath.SkipDir
			}
			return nil
		}
		if !webSourceFile.MatchString(name) || webTestFile.MatchString(name) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(webSrc, path)
		for _, m := range pageLink.FindAllStringSubmatch(string(raw), -1) {
			p := m[1]
			if m[2] == "/" || !areas[strings.SplitN(p, "/", 3)[1]] {
				continue
			}
			if !slices.Contains(links[p], rel) {
				links[p] = append(links[p], rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(links["/settings/admin/sweep"], filepath.Join("app", "settings", "SetNav.tsx")) {
		t.Fatalf("the scan did not read the settings nav's link to /settings/admin/sweep (got %v)", links["/settings/admin/sweep"])
	}

	e := newTestEnv(t, withOrigin(testOrigin))
	var bad []string
	for p, files := range links {
		target := p
		res := e.do(signedIn(t, req("GET", target, "")))
		for hops := 0; hops < 3 && (res.StatusCode == http.StatusTemporaryRedirect || res.StatusCode == http.StatusPermanentRedirect); hops++ {
			u, err := url.Parse(res.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			target = u.RequestURI()
			res = e.do(signedIn(t, req("GET", target, "")))
		}
		body := readBody(t, res)
		switch {
		case res.StatusCode != http.StatusOK || !strings.Contains(body, `id="fleet-bootstrap"`) || bootstrapOf(t, body).NotFound:
			bad = append(bad, p+": "+http.StatusText(res.StatusCode)+" (linked from "+strings.Join(files, ", ")+")")
		case p != "/login" && p != "/no-access" && !strings.HasPrefix(p, "/shared/") && !returnRoute(p):
			bad = append(bad, p+": dropped on the way through sign-in (linked from "+strings.Join(files, ", ")+")")
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("web/src links to pages the server does not serve (add them to pagePaths or helpGuides in spa.go, or fix the link):\n  %s", strings.Join(bad, "\n  "))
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
