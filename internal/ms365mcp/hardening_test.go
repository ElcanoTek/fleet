package ms365mcp

import (
	"fmt"
	"io"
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
