//go:build fleet_host_executor

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/netguard"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// countingServer serves body and counts the requests it gets.
func countingServer(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func runDownloadTool(ctx context.Context, t *testing.T, tool fantasy.AgentTool, rawURL string) fantasy.ToolResponse {
	t.Helper()
	resp, err := tool.Run(ctx, fantasy.ToolCall{Input: fmt.Sprintf(`{"url":%q}`, rawURL)})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// In a sealed run (an interactive Lockdown conversation, a scheduled task
// without allow_network, fleet-wide lockdown) download_url refuses an outside
// URL without contacting it, but still resolves a fleet-download handle: a
// connector's brokered download, which is how a sealed run receives a
// connector's file. Before this, download_url fetched any public URL from the
// host whatever the run's seal.
func TestDownloadURL_SealedRefusesOutsideURLsButResolvesHandles(t *testing.T) {
	ctx, _ := downloadCtx(t)
	srv, hits := countingServer(t, "a,b\n1,2\n")
	// Taken from the turn roster, so the test also pins that NewTurnTools
	// hands the posture to download_url. (Not its Cleanup: fsTestSandbox
	// owns the sandbox.)
	var tool fantasy.AgentTool
	for _, tt := range NewTurnTools(fsTestSandbox(t), nil, HostEgressFor(true, sandbox.NetworkModeOpen, nil)).Tools {
		if tt.Info().Name == "download_url" {
			tool = tt
		}
	}
	if tool == nil {
		t.Fatal("a sealed roster keeps download_url")
	}

	resp := runDownloadTool(ctx, t, tool, srv.URL+"/report.csv")
	if !resp.IsError || !strings.Contains(resp.Content, "no network access") {
		t.Fatalf("sealed download of an outside URL = %+v, want the no-network refusal", resp)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the outside host was contacted %d time(s) from a sealed run", n)
	}

	resp = runDownloadTool(ctx, t, tool, registerDownloadURLHandle(srv.URL+"/report.csv"))
	if resp.IsError {
		t.Fatalf("sealed download of a fleet-download handle = %s, want it saved", resp.Content)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("handle download made %d request(s), want 1", n)
	}
}

// In allowlisted mode the policy holds the first URL, every redirect and
// every interstitial hop. The loopback test servers speak plain HTTP on
// random ports, so the policy here checks the host only (as in
// TestWebFetchHonorsEgressAllowlist); the real policy's HTTPS/443 rule is
// pinned by TestEgressURLPolicy and, through the public tool, below.
func TestDownloadURL_AllowlistHoldsEveryHop(t *testing.T) {
	ctx, _ := downloadCtx(t)
	sb := fsTestSandbox(t)

	unlisted, unlistedHits := countingServer(t, "secret\n")
	// "localhost" is a different HOST from "127.0.0.1" for the allowlist.
	unlistedURL := strings.Replace(unlisted.URL, "127.0.0.1", "localhost", 1)
	listed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bounce.csv":
			http.Redirect(w, r, unlistedURL+"/x.csv", http.StatusFound)
		case "/interstitial.csv":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><head><meta http-equiv="refresh" content="0; url=%s/x.csv"></head></html>`, unlistedURL)
		default:
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("ok\n"))
		}
	}))
	t.Cleanup(listed.Close)

	allow := []string{"127.0.0.1"}
	policy := func(u *url.URL) error {
		if !sandbox.DomainAllowed(u.Hostname(), allow) {
			return fmt.Errorf("%s refused: the host is not on this run's egress allowlist", u.Hostname())
		}
		return nil
	}

	if res := runDownloadURLWithEgress(ctx, sb, policy, DownloadURLParams{URL: unlistedURL + "/x.csv"}); res.Status != downloadStatusError || !strings.Contains(res.Error, "allowlist") {
		t.Fatalf("unlisted host = %+v, want an allowlist refusal", res)
	}
	if res := runDownloadURLWithEgress(ctx, sb, policy, DownloadURLParams{URL: listed.URL + "/ok.csv"}); res.Status != downloadStatusSuccess {
		t.Fatalf("listed host = %+v, want success", res)
	}
	if res := runDownloadURLWithEgress(ctx, sb, policy, DownloadURLParams{URL: listed.URL + "/bounce.csv"}); res.Status != downloadStatusError || !strings.Contains(res.Error, "allowlist") {
		t.Fatalf("redirect to an unlisted host = %+v, want an allowlist refusal", res)
	}
	// An interstitial whose target is refused is saved as the page it is, as
	// for any target that fails; the unlisted host is never asked.
	res := runDownloadURLWithEgress(ctx, sb, policy, DownloadURLParams{URL: listed.URL + "/interstitial.csv"})
	if len(res.HTMLChase) != 0 {
		t.Fatalf("interstitial to an unlisted host was followed: %+v", res)
	}
	if n := unlistedHits.Load(); n != 0 {
		t.Fatalf("the unlisted host was contacted %d time(s)", n)
	}

	// The public tool installs the real allowlisted policy: plain HTTP to a
	// listed host is refused like the egress proxy refuses it.
	tool := NewDownloadURLTool(sb, HostEgressFor(false, sandbox.NetworkModeAllowlisted, allow))
	resp := runDownloadTool(ctx, t, tool, listed.URL+"/ok.csv")
	if !resp.IsError || !strings.Contains(resp.Content, "HTTPS only") {
		t.Fatalf("allowlisted tool over plain HTTP = %+v, want the HTTPS-only refusal", resp)
	}
}

// A URL fleet serves in process (the Microsoft 365 connector's single-use
// attachment URL on fleet's own host) still downloads in a sealed or
// allowlisted run: the request never leaves the process, and the file is the
// connector's brokered fetch. Before this, the hop check refused it, so a
// Lockdown chat or a sealed scheduled task could no longer save an email
// attachment. A redirect from such a URL to an outside host is still refused.
func TestDownloadURL_InProcessURLsSkipTheEgressCheck(t *testing.T) {
	ctx, _ := downloadCtx(t)
	sb := fsTestSandbox(t)
	outside, outsideHits := countingServer(t, "secret\n")
	const host = "fleet-self.f120.test"
	netguard.RegisterInProcessHandler("f120-test", func(u *url.URL) bool { return u.Hostname() == host },
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/bounce" {
				http.Redirect(w, r, outside.URL+"/x.csv", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("attachment,1\n"))
		}))
	t.Cleanup(func() { netguard.RegisterInProcessHandler("f120-test", nil, nil) })

	for _, egress := range []HostEgress{
		HostEgressFor(true, sandbox.NetworkModeOpen, nil),
		HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"}),
	} {
		tool := NewDownloadURLTool(sb, egress)
		if resp := runDownloadTool(ctx, t, tool, "https://"+host+"/attachment?t=ticket"); resp.IsError || !strings.Contains(resp.Content, `"status":"success"`) {
			t.Fatalf("in-process attachment URL under %+v = %+v, want it saved", egress, resp)
		}
		if resp := runDownloadTool(ctx, t, tool, "https://"+host+"/bounce"); !resp.IsError {
			t.Fatalf("redirect from an in-process URL to an outside host under %+v = %+v, want a refusal", egress, resp)
		}
	}
	if n := outsideHits.Load(); n != 0 {
		t.Fatalf("the outside host was contacted %d time(s)", n)
	}
}

type recordingDownloadLedger struct {
	records []DownloadRecord
}

func (l *recordingDownloadLedger) SameContent(context.Context, string, string, int64) ([]string, error) {
	return nil, nil
}

func (l *recordingDownloadLedger) Record(_ context.Context, rec DownloadRecord) error {
	l.records = append(l.records, rec)
	return nil
}

func (l *recordingDownloadLedger) Forget(context.Context, string) error {
	return nil
}

// Single-hop house connector handles (Explorer attachment/cached downloads,
// Pages data exports, Lens job outputs) resolve in sealed scheduled runs
// (allow_network=false) and Lockdown chats, record DownloadSourceURL with the
// connector's host in the workspace download ledger (so retention follows
// RefetchableHosts rather than treating them as Fast.io storage), and still
// refuse any redirect to an outside host.
func TestDownloadURL_SingleHopConnectorHandlesWorkSealedAndRefuseRedirects(t *testing.T) {
	ctx, wsDir := downloadCtx(t)
	ledger := &recordingDownloadLedger{}
	ctx = WithDownloadLedger(ctx, wsDir, ledger)
	sb := fsTestSandbox(t)

	outside, outsideHits := countingServer(t, "outside-secret\n")
	house := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/download":
			if r.URL.Query().Get("ticket") == "redirect" {
				http.Redirect(w, r, outside.URL+"/leak.csv", http.StatusFound)
				return
			}
			w.Header().Set("Content-Disposition", `attachment; filename="openx.csv"`)
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("day,spend\n2026-12-16,42\n"))
		case "/export/tok1/schema.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"type":"object"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(house.Close)

	sealedTool := NewDownloadURLTool(sb, HostEgressFor(true, sandbox.NetworkModeOpen, nil))

	explorerOut := ProtectConnectorDownloadURLs(ctx, "explorer", "get_download_link",
		fmt.Sprintf(`{"source":"cached","download_url":%q}`, house.URL+"/api/v1/download?ticket=ok"))
	explorerHandle := downloadHandleTokenRe.FindString(explorerOut)
	if explorerHandle == "" {
		t.Fatalf("expected explorer handle in %s", explorerOut)
	}
	if resp := runDownloadTool(ctx, t, sealedTool, explorerHandle); resp.IsError {
		t.Fatalf("sealed explorer handle download failed: %s", resp.Content)
	}

	pagesOut := ProtectConnectorDownloadURLs(ctx, "pages", "get_page_data",
		fmt.Sprintf(`{"detail":"export","exports":{"schema_url":%q}}`, house.URL+"/export/tok1/schema.json"))
	pagesHandle := downloadHandleTokenRe.FindString(pagesOut)
	if pagesHandle == "" {
		t.Fatalf("expected pages handle in %s", pagesOut)
	}
	if resp := runDownloadTool(ctx, t, sealedTool, pagesHandle); resp.IsError {
		t.Fatalf("sealed pages export handle download failed: %s", resp.Content)
	}

	if len(ledger.records) != 2 {
		t.Fatalf("ledger recorded %d downloads, want 2: %+v", len(ledger.records), ledger.records)
	}
	for _, rec := range ledger.records {
		if rec.SourceClass != DownloadSourceURL || rec.SourceHost != "127.0.0.1" {
			t.Fatalf("connector handle ledger record = %+v, want SourceClass=%q SourceHost=127.0.0.1", rec, DownloadSourceURL)
		}
	}

	redirectOut := ProtectConnectorDownloadURLs(ctx, "explorer", "get_download_link",
		fmt.Sprintf(`{"source":"attachment","download_url":%q}`, house.URL+"/api/v1/download?ticket=redirect"))
	redirectHandle := downloadHandleTokenRe.FindString(redirectOut)
	if resp := runDownloadTool(ctx, t, sealedTool, redirectHandle); !resp.IsError {
		t.Fatalf("redirect from single-hop connector handle in sealed run succeeded, want refusal: %s", resp.Content)
	}
	if n := outsideHits.Load(); n != 0 {
		t.Fatalf("redirect target contacted %d time(s) from sealed run", n)
	}
}
