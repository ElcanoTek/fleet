package webui

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// The one route that shows a workspace document inside the app: what it serves
// is confined by its own headers (docs/adr/0139).
func TestPreviewConfinesDocuments(t *testing.T) {
	e := newTestEnv(t)
	upstreamType, status := "text/html; charset=utf-8", http.StatusOK
	e.chat.respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", upstreamType)
		w.Header().Set("Content-Disposition", "attachment")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "data")
	}
	get := func(path string, headers ...string) *response {
		return e.do(signedIn(t, req("GET", "/api/conversations/c1/preview/"+path, "", headers...)))
	}

	res := get("out/re%20port.html", "Sec-Fetch-Dest", "iframe")
	csp := res.Header.Values("Content-Security-Policy")
	if res.StatusCode != 200 || len(csp) != 1 || res.Header.Get("Content-Type") != "text/html; charset=utf-8" ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("X-Frame-Options") != "" ||
		res.Header.Get("Content-Disposition") != "" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("html: %d %v", res.StatusCode, res.Header)
	}
	directives := map[string]string{}
	for _, d := range strings.Split(csp[0], ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(d), " ")
		directives[name] = value
	}
	for name, want := range map[string]string{
		"sandbox": "allow-scripts", "default-src": "'none'", "form-action": "'none'",
		"base-uri": "'none'", "frame-ancestors": "'self'",
	} {
		if directives[name] != want {
			t.Errorf("%s is %q, want %q", name, directives[name], want)
		}
	}
	// Nothing may name a place to load from: only what is in the file.
	for name, value := range directives {
		if strings.HasSuffix(name, "-src") && (strings.Contains(value, "'self'") || strings.Contains(value, "http") || strings.Contains(value, "*")) {
			t.Errorf("%s %s lets the file load from outside itself", name, value)
		}
	}
	if got := e.chat.last(t).URI; got != "/conversations/c1/workspace/out/re%20port.html" {
		t.Errorf("asked upstream for %q", got)
	}

	// The type is the name's: a document called .pdf is a broken PDF.
	res = get("report.PDF", "Sec-Fetch-Dest", "iframe")
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/pdf" || res.Header.Get("X-Frame-Options") != "" ||
		!strings.Contains(cspOf(res), "default-src 'none'") || !strings.Contains(cspOf(res), "frame-ancestors 'self'") {
		t.Errorf("pdf: %d %v", res.StatusCode, res.Header)
	}

	calls := e.chat.count()
	for _, c := range []struct {
		path, dest string
		want       int
	}{
		{"report.html", "document", http.StatusForbidden},
		{"report.html", "embed", http.StatusForbidden},
		{"report.html", "script", http.StatusForbidden},
		{"feed.xml", "iframe", http.StatusUnsupportedMediaType},
		{"chart.svg", "iframe", http.StatusUnsupportedMediaType},
		{"page.html/notes", "iframe", http.StatusUnsupportedMediaType},
	} {
		if res := get(c.path, "Sec-Fetch-Dest", c.dest); res.StatusCode != c.want || res.Header.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s as %s: %d %v, want %d", c.path, c.dest, res.StatusCode, res.Header, c.want)
		}
	}
	if res := e.do(req("GET", "/api/conversations/c1/preview/report.html", "")); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed out: %d", res.StatusCode)
	}
	if n := e.chat.count(); n != calls {
		t.Errorf("%d refused requests reached the chat server", n-calls)
	}

	// A file the reader may not have is refused by the chat server, and that
	// answer keeps the app's own headers.
	status = http.StatusNotFound
	if res := get("gone.html", "Sec-Fetch-Dest", "iframe"); res.StatusCode != 404 || res.Header.Get("X-Frame-Options") != "DENY" ||
		strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Errorf("missing file: %d %v", res.StatusCode, res.Header)
	}
}

// The page around a previewed file keeps that file's frame on this origin.
func TestPagePolicyKeepsFramesHere(t *testing.T) {
	e := newTestEnv(t)
	res := e.do(signedIn(t, req("GET", "/chat", "")))
	if !strings.Contains(cspOf(res), "frame-src 'self';") {
		t.Fatalf("page policy: %s", cspOf(res))
	}
}
