package ms365mcp

import (
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// attachmentCase is one upstream Graph/SharePoint answer to an attachment
// $value fetch for a ticket minted without a probed filename or type.
type attachmentCase struct {
	name     string
	upstream map[string]string // upstream response headers
	wantCT   string
	wantCD   string
}

var unprobedAttachmentCases = []attachmentCase{
	{
		name:     "inline HTML",
		upstream: map[string]string{"Content-Type": "text/html; charset=utf-8", "Content-Disposition": "inline"},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="a1"`,
	},
	{
		name:     "inline SVG with filename",
		upstream: map[string]string{"Content-Type": "image/svg+xml", "Content-Disposition": `inline; filename="logo.svg"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="logo.svg"`,
	},
	{
		name:     "XHTML",
		upstream: map[string]string{"Content-Type": "application/xhtml+xml", "Content-Disposition": `inline; filename="page.xhtml"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="page.xhtml"`,
	},
	{
		name:     "text/xml",
		upstream: map[string]string{"Content-Type": "text/xml", "Content-Disposition": `inline; filename="a.xml"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="a.xml"`,
	},
	{
		name:     "application/xml",
		upstream: map[string]string{"Content-Type": "application/xml", "Content-Disposition": `inline; filename="a.xml"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="a.xml"`,
	},
	{
		name:     "RSS (any +xml)",
		upstream: map[string]string{"Content-Type": "application/rss+xml", "Content-Disposition": `inline; filename="feed.rss"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="feed.rss"`,
	},
	{
		name:     "JavaScript",
		upstream: map[string]string{"Content-Type": "text/javascript", "Content-Disposition": `inline; filename="x.js"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="x.js"`,
	},
	{
		name:     "application/javascript",
		upstream: map[string]string{"Content-Type": "application/javascript", "Content-Disposition": `inline; filename="x.js"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="x.js"`,
	},
	{
		name:     "unparseable type",
		upstream: map[string]string{"Content-Type": "text/html;;;", "Content-Disposition": `inline; filename="x.html"`},
		wantCT:   "application/octet-stream",
		wantCD:   `attachment; filename="x.html"`,
	},
	{
		name:     "passive image keeps its type",
		upstream: map[string]string{"Content-Type": "image/png", "Content-Disposition": `inline; filename="photo.png"`},
		wantCT:   "image/png",
		wantCD:   `attachment; filename="photo.png"`,
	},
	{
		name:     "quote in upstream filename is neutralised",
		upstream: map[string]string{"Content-Type": "text/plain", "Content-Disposition": `inline; filename*=UTF-8''a%22b.txt`},
		wantCT:   "text/plain",
		wantCD:   `attachment; filename="a_b.txt"`,
	},
}

func newUpstreamAttachmentServer(t *testing.T, headers map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		_, _ = io.WriteString(w, "<svg xmlns='http://www.w3.org/2000/svg' onload='alert(document.domain)'/>")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func assertAttachmentHeaders(t *testing.T, h http.Header, wantCT, wantCD string) {
	t.Helper()
	if got := h.Get("Content-Security-Policy"); got != "default-src 'none'; sandbox; frame-ancestors 'none'" {
		t.Errorf("Content-Security-Policy = %q", got)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := h.Get("Content-Type"); got != wantCT {
		t.Errorf("Content-Type = %q, want %q", got, wantCT)
	}
	if got := h.Get("Content-Disposition"); got != wantCD {
		t.Errorf("Content-Disposition = %q, want %q", got, wantCD)
	}
}

func TestAttachmentDownloadIsNeverRenderedOnTheFleetOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range unprobedAttachmentCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := newUpstreamAttachmentServer(t, tc.upstream)
			h := NewHandler(Config{
				ClientID:     "client-123",
				PublicURL:    "https://fleet.example.com",
				GraphBaseURL: upstream.URL + "/v1.0",
				HTTPClient:   upstream.Client(),
			})
			// An unprobed ticket: no filename, no content type.
			id, err := h.tickets.Issue("graph-token", "/me/messages/m1/attachments/a1/$value", 60, "", "")
			if err != nil {
				t.Fatalf("Issue: %v", err)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t="+id, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
			assertAttachmentHeaders(t, rec.Header(), tc.wantCT, tc.wantCD)
		})
	}
}

func TestAttachmentProbedActiveContentTypeIsDowngraded(t *testing.T) {
	t.Parallel()
	upstream := newUpstreamAttachmentServer(t, map[string]string{"Content-Type": "application/octet-stream"})
	h := NewHandler(Config{
		ClientID:     "client-123",
		PublicURL:    "https://fleet.example.com",
		GraphBaseURL: upstream.URL + "/v1.0",
		HTTPClient:   upstream.Client(),
	})
	// The probed type comes from attachment metadata a mail sender controls.
	id, err := h.tickets.Issue("graph-token", "/me/messages/m1/attachments/a1/$value", 60, "invoice.html", "text/html")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t="+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	assertAttachmentHeaders(t, rec.Header(), "application/octet-stream", `attachment; filename="invoice.html"`)
}

func TestAttachmentErrorResponsesCarryTheSandboxCSP(t *testing.T) {
	t.Parallel()
	h := NewHandler(Config{ClientID: "client-123", PublicURL: "https://fleet.example.com"})
	for _, target := range []string{"/attachment", "/attachment?t=unknown"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com"+target, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d", target, rec.Code)
		}
		if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "sandbox") {
			t.Errorf("%s Content-Security-Policy = %q, want sandbox", target, got)
		}
	}
}

// TestBrokerProxiedAttachmentIsHardenedByTheParent drives the split
// deployment: the broker child fetches from Graph, the parent web process
// answers the browser through NewUnixSocketAttachmentProxy. The parent must
// emit the policy itself, so a broker child that sent inline HTML (an older
// build, a bug) still cannot get it rendered on the Fleet origin.
func TestBrokerProxiedAttachmentIsHardenedByTheParent(t *testing.T) {
	t.Parallel()
	// A stand-in broker child that answers like the pre-fix handler did.
	sockPath := filepath.Join(t.TempDir(), "attachment.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix: %v", err)
	}
	brokerSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Content-Disposition", `inline; filename="logo.svg"`)
		_, _ = io.WriteString(w, "<svg/>")
	})}
	t.Cleanup(func() { _ = brokerSrv.Close() })
	go func() { _ = brokerSrv.Serve(ln) }()

	parent := NewHandler(Config{
		ClientID:                "client-123",
		PublicURL:               "https://fleet.example.com",
		DisableAuthenticatedMCP: true,
		AttachmentProxy:         NewUnixSocketAttachmentProxy(sockPath),
	})
	rec := httptest.NewRecorder()
	parent.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t=any", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	assertAttachmentHeaders(t, rec.Header(), "application/octet-stream", `attachment; filename="logo.svg"`)
}

func TestPKCEClientKeyBucketsIPv6By64(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"2001:db8:1:2::1":               "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:ffff:ffff:1": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":               "2001:db8:1:3::/64",
		"fe80::1%eth0":                  "fe80::/64",
		"198.51.100.7":                  "198.51.100.7",
		"::ffff:198.51.100.7":           "198.51.100.7",
		"":                              "",
		"not-an-ip":                     "not-an-ip",
	}
	for in, want := range cases {
		if got := pkceClientKey(in); got != want {
			t.Errorf("pkceClientKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPKCEStoreIPv6AddressRotationSharesOneQuota(t *testing.T) {
	t.Parallel()
	var p pkceStore
	// Every flow from a different address inside one /64.
	for i := range pkceStoreMaxPerIP {
		ip := fmt.Sprintf("2001:db8:aa:bb::%x", i+1)
		if !p.put(ip, "", fmt.Sprintf("chal-%d", i), "srv", "Mail.Read") {
			t.Fatalf("put %d under the per-client cap was refused", i)
		}
	}
	if p.put("2001:db8:aa:bb:dead:beef:0:1", "", "chal-over", "srv", "Mail.Read") {
		t.Fatal("a fresh address in the same /64 got a new quota; the /64 must share one")
	}
	if !p.put("2001:db8:aa:bc::1", "", "chal-other-64", "srv", "Mail.Read") {
		t.Fatal("a different /64 must have its own quota")
	}
}

func TestPKCEStoreFloodAcrossSubnetsCannotLockOutSignIn(t *testing.T) {
	t.Parallel()
	var p pkceStore
	legitVerifier := "legit-verifier-value-1234567890"
	if !p.put("198.51.100.10", "legit", computeS256Challenge(legitVerifier), "srv-legit", "Mail.Read") {
		t.Fatal("legitimate put refused on an empty store")
	}
	// Fill and keep overfilling the global cap from many /64s, each at its
	// per-client cap.
	subnets := pkceStoreMaxEntries/pkceStoreMaxPerIP + 8
	for s := range subnets {
		for i := range pkceStoreMaxPerIP {
			ip := fmt.Sprintf("2001:db8:%x::%x", s+1, i+1)
			_ = p.put(ip, "", fmt.Sprintf("flood-%d-%d", s, i), "srv-flood", "Mail.Read")
		}
	}
	if n := len(p.entries); n > pkceStoreMaxEntries {
		t.Fatalf("store holds %d entries, cap is %d", n, pkceStoreMaxEntries)
	}
	if got, _, ok := p.lookupMatchingVerifier(legitVerifier); !ok || got != "srv-legit" {
		t.Fatalf("a pending legitimate sign-in was evicted by the flood: ok=%v got=%q", ok, got)
	}
	newcomer := "newcomer-verifier-value-1234567890"
	if !p.put("192.0.2.44", "new", computeS256Challenge(newcomer), "srv-new", "Mail.Read") {
		t.Fatal("a new sign-in was refused while the store was full of flood flows")
	}
	if got, _, ok := p.lookupMatchingVerifier(newcomer); !ok || got != "srv-new" {
		t.Fatalf("newcomer flow not stored: ok=%v got=%q", ok, got)
	}
}

// TestBuildContentDispositionRoundTrips pins that the header Fleet builds is
// one a standards parser (mime, and so the browser and download_url) reads
// back to the same filename: tspecials such as ':' '@' '=' in a non-ASCII
// name must be percent-encoded in filename*, or the whole header is invalid.
func TestBuildContentDispositionRoundTrips(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"plain.pdf",
		"RE: Café.eml",
		"a=b ü@c.txt",
		"Q3 & Q4 + $ ü (final).pdf",
		"日本語.docx",
		"semi;colon ü,comma.txt",
		"quote\" é.txt",
	} {
		cd := buildContentDisposition(name)
		disp, params, err := mime.ParseMediaType(cd)
		if err != nil {
			t.Errorf("buildContentDisposition(%q) = %q does not parse: %v", name, cd, err)
			continue
		}
		want := strings.ReplaceAll(name, `"`, "_")
		if disp != "attachment" || params["filename"] != want {
			t.Errorf("buildContentDisposition(%q) = %q parses to %q filename=%q, want attachment filename=%q", name, cd, disp, params["filename"], want)
		}
	}
}

func TestAttachmentNonASCIIFilenameWithTSpecialsSurvives(t *testing.T) {
	t.Parallel()
	upstream := newUpstreamAttachmentServer(t, map[string]string{"Content-Type": "message/rfc822"})
	h := NewHandler(Config{
		ClientID:     "client-123",
		PublicURL:    "https://fleet.example.com",
		GraphBaseURL: upstream.URL + "/v1.0",
		HTTPClient:   upstream.Client(),
	})
	id, err := h.tickets.Issue("graph-token", "/me/messages/m1/attachments/a1/$value", 60, "RE: Café.eml", "message/rfc822")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t="+id, nil))
	_, params, err := mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
	if err != nil || params["filename"] != "RE: Café.eml" {
		t.Fatalf("Content-Disposition = %q (err %v), want filename RE: Café.eml", rec.Header().Get("Content-Disposition"), err)
	}
}

// TestEveryWHATWGJavaScriptTypeIsDowngraded covers the full list of
// JavaScript MIME type essences browsers execute from <script src> under
// nosniff (https://mimesniff.spec.whatwg.org/#javascript-mime-type).
func TestEveryWHATWGJavaScriptTypeIsDowngraded(t *testing.T) {
	t.Parallel()
	for _, ct := range []string{
		"application/ecmascript", "application/javascript", "application/x-ecmascript",
		"application/x-javascript", "text/ecmascript", "text/javascript",
		"text/javascript1.0", "text/javascript1.1", "text/javascript1.2", "text/javascript1.3",
		"text/javascript1.4", "text/javascript1.5", "text/jscript", "text/livescript",
		"text/x-ecmascript", "text/x-javascript", "TEXT/X-JavaScript; charset=utf-8",
	} {
		if !isActiveBrowserContentType(ct) {
			t.Errorf("isActiveBrowserContentType(%q) = false, want true", ct)
		}
	}
	for _, ct := range []string{"application/pdf", "image/png", "text/plain", "text/csv", "application/json"} {
		if isActiveBrowserContentType(ct) {
			t.Errorf("isActiveBrowserContentType(%q) = true, want false", ct)
		}
	}
	// End to end: the probed type is the sender-controlled path.
	upstream := newUpstreamAttachmentServer(t, map[string]string{"Content-Type": "application/octet-stream"})
	h := NewHandler(Config{
		ClientID:     "client-123",
		PublicURL:    "https://fleet.example.com",
		GraphBaseURL: upstream.URL + "/v1.0",
		HTTPClient:   upstream.Client(),
	})
	id, err := h.tickets.Issue("graph-token", "/me/messages/m1/attachments/a1/$value", 60, "x.js", "text/x-javascript")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t="+id, nil))
	assertAttachmentHeaders(t, rec.Header(), "application/octet-stream", `attachment; filename="x.js"`)
}

// TestBrokerProxiedAttachmentWithoutHeadersIsStillADownload: a broker child
// that answers 200 with neither Content-Type nor Content-Disposition must not
// leave the parent serving a sniffed type inline.
func TestBrokerProxiedAttachmentWithoutHeadersIsStillADownload(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "attachment.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix: %v", err)
	}
	brokerSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "bad" {
			// An error answer keeps its type and is not turned into a download.
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_ticket"})
			return
		}
		w.Header()["Content-Type"] = nil // stop net/http sniffing one on the child side
		_, _ = io.WriteString(w, "<html><script>alert(1)</script></html>")
	})}
	t.Cleanup(func() { _ = brokerSrv.Close() })
	go func() { _ = brokerSrv.Serve(ln) }()

	parent := NewHandler(Config{
		ClientID:                "client-123",
		PublicURL:               "https://fleet.example.com",
		DisableAuthenticatedMCP: true,
		AttachmentProxy:         NewUnixSocketAttachmentProxy(sockPath),
	})
	rec := httptest.NewRecorder()
	parent.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t=any", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	assertAttachmentHeaders(t, rec.Header(), "application/octet-stream", "attachment")

	errRec := httptest.NewRecorder()
	parent.ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, "https://fleet.example.com/attachment?t=bad", nil))
	if errRec.Code != http.StatusUnauthorized {
		t.Fatalf("error status = %d", errRec.Code)
	}
	if got := errRec.Header().Get("Content-Disposition"); got != "" {
		t.Errorf("error response Content-Disposition = %q, want none", got)
	}
	if got := errRec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("error response Content-Type = %q, want application/json", got)
	}
	if got := errRec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "sandbox") {
		t.Errorf("error response Content-Security-Policy = %q, want sandbox", got)
	}
}
