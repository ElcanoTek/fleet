package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestRedactURLForModel(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://h.example/a/b.csv?id=7&page=2":                                                                 "https://h.example/a/b.csv?id=7&page=2",
		"https://h.example/a.csv?id=7&token=s3c&x=1":                                                            "https://h.example/a.csv?id=7&token=REDACTED&x=1",
		"https://h.example/a?Signature=x&Key-Pair-Id=y&Policy=z":                                                "https://h.example/a?Signature=REDACTED&Key-Pair-Id=y&Policy=REDACTED",
		"https://h.example/a?X-Amz-Credential=A%2F1&X-Amz-Expires=60&X-Amz-Signature=ab&X-Amz-Security-Token=c": "https://h.example/a?X-Amz-Credential=REDACTED&X-Amz-Expires=60&X-Amz-Signature=REDACTED&X-Amz-Security-Token=REDACTED",
		"https://h.example/a?sv=2024&sig=q%2B":                                                                  "https://h.example/a?sv=2024&sig=REDACTED",
		"https://h.example/a?auth=1&key=2&session=3":                                                            "https://h.example/a?auth=REDACTED&key=REDACTED&session=REDACTED",
		"https://h.example/a?API_KEY=1&%74oken=2":                                                               "https://h.example/a?API_KEY=REDACTED&%74oken=REDACTED",
		"https://user:pw@h.example/a@b":                                                                         "https://REDACTED@h.example/a@b",
		"https://h.example/cb#access_token=1&x=2":                                                               "https://h.example/cb#access_token=REDACTED&x=2",
		"https://h.example/a?token=&flag#section":                                                               "https://h.example/a?token=&flag#section",
		"report-download?id=9&ticket=abc":                                                                       "report-download?id=9&ticket=REDACTED",
		"https://h.example/a?author=ann&monkey=1":                                                               "https://h.example/a?author=ann&monkey=1",
		"fleet-download://abc?token=x":                                                                          "fleet-download://abc?token=x",
		"https://t.example/c?u=" + url.QueryEscape("https://h.example/a?sig=s3c&x=1"):                           "https://t.example/c?u=" + url.QueryEscape("https://h.example/a?sig=REDACTED&x=1"),
	} {
		if got := redactURLForModel(in); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
	const msg = `Get "https://h.example/a?token=s3c&id=1": Location "/next?sig=s3c&amp;key=s3c" refused; x=1`
	if got, want := redactURLsInText(msg), `Get "https://h.example/a?token=REDACTED&id=1": Location "/next?sig=REDACTED&amp;key=REDACTED" refused; x=1`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// No field of any result carries a secret, however the call ends; hosts, paths
// and the status stay, and the server still gets the real values.
func TestDownloadURL_ResultsCarryNoURLSecrets(t *testing.T) {
	const secret = "s3cr3tvalue"
	var mu sync.Mutex // the client may retry a reset request while a handler is still ending
	var fetched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fetched = append(fetched, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case "/hop":
			http.Redirect(w, r, "/file.csv?sig="+secret, http.StatusFound)
		case "/hop-denied":
			http.Redirect(w, r, "/denied?token="+secret, http.StatusFound)
		case "/hop-blocked":
			http.Redirect(w, r, "/blocked?token="+secret, http.StatusFound)
		case "/hop-reset":
			http.Redirect(w, r, "/reset?token="+secret, http.StatusFound)
		case "/reset":
			panic(http.ErrAbortHandler)
		case "/denied":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, "%s expired: https://h.example/x?signature=%s", strings.Repeat("y", 120), secret)
		default:
			fmt.Fprint(w, "a,b\n")
		}
	}))
	defer srv.Close()
	ctx, _ := downloadCtx(t)
	sb := fsTestSandbox(t)
	allow := func(u *url.URL) error {
		if u.Path == "/blocked" {
			return errors.New("host not allowed")
		}
		return nil
	}
	for _, tc := range []struct{ path, status, want string }{
		{"/hop?token=" + secret, downloadStatusSuccess, "/file.csv?sig=REDACTED"},
		{"/hop-denied", downloadStatusError, "HTTP 403"},
		{"/hop-blocked", downloadStatusError, "/blocked?token=REDACTED"},
		{"/hop-reset", downloadStatusError, "/reset?token=REDACTED"},
	} {
		res := runDownloadURLWithEgress(ctx, sb, allow, DownloadURLParams{URL: srv.URL + tc.path})
		body, _ := json.Marshal(res)
		var plain any
		_ = json.Unmarshal(body, &plain)
		if text := fmt.Sprint(plain); res.Status != tc.status || strings.Contains(text, secret) || !strings.Contains(text, tc.want) {
			t.Errorf("%s: %s", tc.path, body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(fetched, " "), "/file.csv?sig="+secret) {
		t.Errorf("the server got %v", fetched)
	}
}

func TestDownloadURL_RelativeURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/reports/report-download?id=7":
			if r.Header.Get("Authorization") != "" {
				t.Error("the base page's userinfo was sent with the link")
			}
			w.Header().Set("Content-Type", "text/csv")
			fmt.Fprint(w, "a,b\n")
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/login":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><head><title>Sign in to Reports</title></head></html>`)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<title>Home</title>`)
		}
	}))
	defer srv.Close()
	ctx, _ := downloadCtx(t)
	sb := fsTestSandbox(t)
	base := strings.Replace(srv.URL, "http://", "http://me:pw@", 1) + "/reports/list?page=2"

	res := runDownloadURL(ctx, sb, DownloadURLParams{URL: "report-download?id=7", BaseURL: base})
	if res.Status != downloadStatusSuccess || res.URL != srv.URL+"/reports/report-download?id=7" {
		t.Fatalf("%+v", res)
	}
	// The same file by its full URL gets the same name: nothing piles up.
	if again := runDownloadURL(ctx, sb, DownloadURLParams{URL: res.URL, BaseURL: "ignored"}); !again.Deduplicated || again.SavedTo != res.SavedTo {
		t.Errorf("absolute re-download: %+v", again)
	}

	for name, tc := range map[string]struct{ url, base, want string }{
		"no base":        {"report-download?id=7&token=s3c", "", "base_url"},
		"host-like":      {"reports.example.com/a.csv", "", "relative"},
		"relative base":  {"a.csv", "/reports/", "full http(s) address"},
		"handle as base": {"a.csv", downloadURLHandlePrefix + "abc", "full http(s) address"},
		"file base":      {"a.csv", "file:///etc/", "full http(s) address"},
		"gone":           {"/gone", srv.URL, "check that base_url"},
	} {
		res := runDownloadURL(ctx, sb, DownloadURLParams{URL: tc.url, BaseURL: tc.base})
		if res.Status != downloadStatusError || !strings.Contains(res.Error, tc.want) || strings.Contains(res.Error+res.URL, "s3c") {
			t.Errorf("%s: %+v", name, res)
		}
	}
	for ref, want := range map[string]string{"/login": "a sign-in page", "/other": "check that base_url"} {
		res := runDownloadURL(ctx, sb, DownloadURLParams{URL: ref, BaseURL: srv.URL})
		if res.Status != downloadStatusSuccess || !strings.Contains(res.Warning, want) {
			t.Errorf("%s: %+v", ref, res)
		}
	}
}

// A resolved URL is any other URL to the network checks: the run's egress
// policy sees its host before a request is made, and the SSRF dialer holds.
func TestDownloadURL_RelativeURLIsStillChecked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a refused URL was fetched")
	}))
	defer srv.Close()
	ctx, _ := downloadCtx(t)
	sb := fsTestSandbox(t)
	var asked string
	deny := func(u *url.URL) error { asked = u.Host; return errors.New("host not allowed") }
	// "//host/…" takes only the scheme from the base.
	target := strings.TrimPrefix(srv.URL, "http:") + "/x.csv"
	res := runDownloadURLWithEgress(ctx, sb, deny, DownloadURLParams{URL: target, BaseURL: "http://reports.example.com/"})
	if res.Status != downloadStatusError || !strings.Contains(res.Error, "not allowed") || "http://"+asked != srv.URL {
		t.Errorf("egress asked about %q: %+v", asked, res)
	}

	saved := downloadURLDialContext
	downloadURLDialContext = newSSRFGuardedDialer().DialContext
	defer func() { downloadURLDialContext = saved }()
	if res := runDownloadURL(ctx, sb, DownloadURLParams{URL: "x.csv", BaseURL: srv.URL}); res.Status != downloadStatusError {
		t.Errorf("SSRF guard: %+v", res)
	}
}

func TestInterstitialKind(t *testing.T) {
	t.Parallel()
	for page, want := range map[string]string{
		`<title>Log in | Reports</title>`:        "a sign-in page",
		`<TITLE>Sign-In</TITLE>`:                 "a sign-in page",
		`<title>This link has expired</title>`:   "an expired-link page",
		`<title>Quarterly blog index</title>`:    "",
		`<!-- <title>Log in</title> --><p>x</p>`: "",
		`<title></title><p>Log in</p>`:           "",
		``:                                       "",
	} {
		if got := interstitialKind([]byte(page)); got != want {
			t.Errorf("%s: %q, want %q", page, got, want)
		}
	}
}
