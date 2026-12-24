//go:build fleet_host_executor

package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// runDownloadURL runs download_url's core under open egress, the posture
// every test here that is not about the network posture runs in.
func runDownloadURL(ctx context.Context, sb *sandbox.Sandbox, params DownloadURLParams) downloadURLResult {
	return runDownloadURLWithEgress(ctx, sb, nil, params)
}

// downloadCtx returns a context carrying a per-conversation workspace
// rooted in a temp dir, so downloads land somewhere t.Cleanup will
// blow away. Mirrors withWorkspace in fastio_upload_test.go but without
// pre-seeding any file.
func downloadCtx(t *testing.T) (context.Context, string) {
	t.Helper()
	prevUsage := downloadDiskUsage
	downloadDiskUsage = func(string) (uint64, uint64, error) { return 1 << 40, 1 << 39, nil }
	t.Cleanup(func() { downloadDiskUsage = prevUsage })
	t.Helper()
	// httptest servers listen on loopback, which the production SSRF guard
	// blocks — substitute an unguarded dialer for the duration of the test.
	prevDial := downloadURLDialContext
	downloadURLDialContext = (&net.Dialer{}).DialContext
	t.Cleanup(func() { downloadURLDialContext = prevDial })
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	const convID = "conv-download-url-test"
	dir, err := EnsureWorkspaceDir(convID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return WithConversationID(context.Background(), convID), abs
}

func TestDownloadURL_SuccessUsesURLPathFilename(t *testing.T) {
	body := []byte("hello,world\n1,2\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); !strings.Contains(got, "Mozilla") {
			t.Errorf("expected browser User-Agent, got %q", got)
		}
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	ctx, dir := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/path/report.csv"})

	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	if !strings.HasPrefix(res.Filename, "report__") || !strings.HasSuffix(res.Filename, ".csv") {
		t.Fatalf("unexpected filename %q (want report__<hash>.csv)", res.Filename)
	}
	if filepath.Dir(res.SavedTo) != dir {
		t.Fatalf("saved outside per-conv workspace: dir=%s saved=%s", dir, res.SavedTo)
	}
	if res.SizeBytes != int64(len(body)) {
		t.Fatalf("size mismatch: want %d got %d", len(body), res.SizeBytes)
	}
	got, err := os.ReadFile(res.SavedTo)
	if err != nil {
		t.Fatalf("read saved: %v", err)
	}
	if string(got) != string(body) {
		t.Fatalf("bytes mismatch: want %q got %q", body, got)
	}
}

func TestDownloadURL_FilenameFromContentDisposition(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="ACME_KOC_ABC.xlsx"`)
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		_, _ = w.Write([]byte("PK\x03\x04"))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/storage/abc/read"})

	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	if !strings.HasPrefix(res.Filename, "ACME_KOC_ABC__") || !strings.HasSuffix(res.Filename, ".xlsx") {
		t.Fatalf("unexpected filename %q", res.Filename)
	}
}

func TestDownloadURL_FilenameFromContentTypeFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4\n"))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	// URL path has no extension and no Content-Disposition → fall back
	// to the content-type-derived `.pdf`.
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/download"})

	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	if !strings.HasSuffix(res.Filename, ".pdf") {
		t.Fatalf("expected .pdf fallback, got %q", res.Filename)
	}
}

func TestDownloadURL_CallerFilenameOverrides(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="from-header.csv"`)
		_, _ = w.Write([]byte("a,b\n1,2\n"))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{
		URL:      srv.URL + "/r",
		Filename: "agent_chose_this.csv",
	})

	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	if !strings.HasPrefix(res.Filename, "agent_chose_this__") {
		t.Fatalf("override ignored: got %q", res.Filename)
	}
}

func TestDownloadURL_RejectsBadScheme(t *testing.T) {
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: "file:///etc/passwd"})
	if res.Status != "error" {
		t.Fatalf("want error for file:// scheme, got %+v", res)
	}
	if !strings.Contains(res.Error, "http") {
		t.Fatalf("error message should mention scheme: %q", res.Error)
	}
}

func TestDownloadURL_RejectsEmptyURL(t *testing.T) {
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: ""})
	if res.Status != "error" || !strings.Contains(res.Error, "url is required") {
		t.Fatalf("want url required error, got %+v", res)
	}
}

func TestDownloadURL_HTTPErrorStatusSurfacesBodyPreview(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("token expired"))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL})
	if res.Status != "error" {
		t.Fatalf("want error status, got %+v", res)
	}
	if res.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("http_status=%d want 401", res.HTTPStatus)
	}
	if !strings.Contains(res.Error, "401") || !strings.Contains(res.Error, "token expired") {
		t.Fatalf("error should preview upstream body, got %q", res.Error)
	}
}

func TestDownloadURL_RedirectChainRecorded(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, srvURL+"/middle", http.StatusFound)
		case "/middle":
			http.Redirect(w, r, srvURL+"/end.csv", http.StatusFound)
		case "/end.csv":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("ok"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/start"})
	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	if len(res.RedirectChain) != 3 {
		t.Fatalf("want 3-entry chain (start → middle → end), got %v", res.RedirectChain)
	}
	if !strings.HasSuffix(res.RedirectChain[0], "/start") ||
		!strings.HasSuffix(res.RedirectChain[1], "/middle") ||
		!strings.HasSuffix(res.RedirectChain[2], "/end.csv") {
		t.Fatalf("chain entries wrong: %v", res.RedirectChain)
	}
	if !strings.HasSuffix(res.FinalURL, "/end.csv") {
		t.Fatalf("final_url should be end.csv, got %q", res.FinalURL)
	}
}

func TestDownloadURL_NoRedirectChainIsSingleEntry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("done"))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/x.txt"})
	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	if len(res.RedirectChain) != 1 || !strings.HasSuffix(res.RedirectChain[0], "/x.txt") {
		t.Fatalf("expected single-entry chain pointing at the URL, got %v", res.RedirectChain)
	}
}

// shrinkDownloadLimits caps downloads at 1 MiB in chunk-byte pieces.
func shrinkDownloadLimits(t *testing.T, chunk int) {
	t.Helper()
	prevMax, prevChunk := downloadURLMaxBytes, downloadURLChunkBytes
	downloadURLMaxBytes, downloadURLChunkBytes = 1<<20, chunk
	t.Cleanup(func() { downloadURLMaxBytes, downloadURLChunkBytes = prevMax, prevChunk })
}

func noPartialFiles(t *testing.T, dir string) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, ".fleet-download-*"))
	if len(matches) > 0 {
		t.Fatalf("partial download left behind: %v", matches)
	}
}

func TestDownloadURL_SizeCapEnforced(t *testing.T) {
	shrinkDownloadLimits(t, 64<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Stream past the cap without a Content-Length, so the cap is hit
		// mid-stream after several chunks have landed.
		chunk := make([]byte, 64<<10)
		for i := 0; i < 20; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()

	ctx, dir := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/big.bin"})
	if res.Status != "error" || !strings.Contains(res.Error, "cap") {
		t.Fatalf("want a cap error, got %+v", res)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) > 0 {
		t.Fatalf("an over-cap download left files: %v", matches)
	}
	noPartialFiles(t, dir)
}

func TestDownloadURL_DeclaredOversizeIsRefusedBeforeWriting(t *testing.T) {
	shrinkDownloadLimits(t, 64<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(2<<20))
		_, _ = w.Write(make([]byte, 2<<20))
	}))
	defer srv.Close()
	ctx, dir := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/big.bin"})
	if res.Status != "error" || !strings.Contains(res.Error, "cap") {
		t.Fatalf("want a cap error, got %+v", res)
	}
	noPartialFiles(t, dir)
}

func TestDownloadURL_StreamsManyChunksIntoOneFile(t *testing.T) {
	shrinkDownloadLimits(t, 4<<10)
	want := make([]byte, 50_000)
	for i := range want {
		want[i] = byte(i % 251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(want)
	}))
	defer srv.Close()
	ctx, dir := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/report.csv"})
	if res.Status != "success" || res.SizeBytes != int64(len(want)) {
		t.Fatalf("%+v", res)
	}
	got, err := os.ReadFile(res.SavedTo)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("saved %d bytes (err %v), want %d identical", len(got), err, len(want))
	}
	noPartialFiles(t, dir)
}

func TestDownloadURL_EmptyBodySavesAnEmptyFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	ctx, dir := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/empty.csv"})
	if res.Status != "success" || res.SizeBytes != 0 {
		t.Fatalf("%+v", res)
	}
	if info, err := os.Stat(res.SavedTo); err != nil || info.Size() != 0 {
		t.Fatalf("%v %v", info, err)
	}
	noPartialFiles(t, dir)
}

func TestDownloadURL_ChangedContentGetsItsOwnName(t *testing.T) {
	var body atomic.Value
	body.Store("same bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer srv.Close()

	ctx, dir := downloadCtx(t)
	url := srv.URL + "/same.txt"

	first := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: url})
	// New content behind the same URL: the second download must keep its own
	// file (an identical body would reuse the first; see
	// TestDownloadURL_AnIdenticalReDownloadReusesTheFile).
	body.Store("new bytes")
	second := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: url})

	if first.Status != "success" || second.Status != "success" {
		t.Fatalf("downloads failed: first=%q second=%q", first.Error, second.Error)
	}
	if first.SavedTo == second.SavedTo {
		t.Fatalf("second download should not have clobbered the first: %s == %s", first.SavedTo, second.SavedTo)
	}
	// Both files should still exist; the second one carries the `_1` suffix.
	if _, err := os.Stat(first.SavedTo); err != nil {
		t.Fatalf("first file vanished: %v", err)
	}
	base := filepath.Base(second.SavedTo)
	if !strings.Contains(base, "_1.") {
		t.Fatalf("expected _1 suffix on duplicate, got %s in dir=%s", base, dir)
	}
}

func TestDownloadURL_AbsoluteOutputDirOutsideAllowedRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("x"))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	// /root is generally NOT inside any allowed dir for the test
	// process (cwd is the chat server dir; temp dir is whitelisted).
	// Pick an outside-allowed absolute path that exists.
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{
		URL:       srv.URL,
		OutputDir: "/etc",
	})
	if res.Status != "error" {
		t.Fatalf("want error for disallowed absolute output_dir, got %+v", res)
	}
	if !strings.Contains(res.Error, "allowed") {
		t.Fatalf("error should mention allowed dirs, got %q", res.Error)
	}
}

func TestDownloadURL_RelativeOutputDirAnchorsToWorkspace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("data"))
	}))
	defer srv.Close()

	ctx, workspaceDir := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{
		URL:       srv.URL + "/r.csv",
		OutputDir: "subdir/nested",
	})
	if res.Status != "success" {
		t.Fatalf("status=%q err=%q", res.Status, res.Error)
	}
	want := filepath.Join(workspaceDir, "subdir", "nested")
	if filepath.Dir(res.SavedTo) != want {
		t.Fatalf("saved under %s, want %s", filepath.Dir(res.SavedTo), want)
	}
}

// TestDownloadURL_RelativeOutputDirTraversalRejected pins the #564 fix: a
// relative output_dir with ".." components must be rejected with a
// PathSecurityError BEFORE anything touches the filesystem — filepath.Join
// collapses "../.." so without the reject it would escape the workspace and
// write attacker-fetched bytes to an arbitrary host path. Covered both with a
// conversation id in context (interactive chat) and without (scheduled runs).
func TestDownloadURL_RelativeOutputDirTraversalRejected(t *testing.T) {
	ctx, _ := downloadCtx(t)
	for name, c := range map[string]context.Context{
		"with conversation id":    ctx,
		"without conversation id": context.Background(),
	} {
		// resolveDownloadDir runs before any dial, so no server is needed —
		// the reject must fire before the fetch.
		res := runDownloadURL(c, fsTestSandbox(t), DownloadURLParams{
			URL:       "http://example.invalid/x",
			OutputDir: "../../../../../../etc",
		})
		if res.Status != downloadStatusError {
			t.Fatalf("%s: want error status for '..' output_dir, got %+v", name, res)
		}
		if !strings.Contains(res.Error, "..") {
			t.Errorf("%s: error should name the '..' violation, got %q", name, res.Error)
		}
		if res.SavedTo != "" {
			t.Errorf("%s: nothing must be written, got saved_to=%q", name, res.SavedTo)
		}
	}

	// The typed error contract: resolveDownloadDir itself returns a
	// *PathSecurityError for the traversal, same as the absolute branch.
	if _, err := resolveDownloadDir(ctx, "../../etc"); err == nil {
		t.Fatal("resolveDownloadDir accepted '../../etc'")
	} else {
		var pse *PathSecurityError
		if !errors.As(err, &pse) {
			t.Errorf("want *PathSecurityError, got %T: %v", err, err)
		}
	}
}

func TestDownloadURL_ResultMarshalsAsJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/api"})
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(b, &roundTrip); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"status", "url", "filename", "saved_to", "size_bytes", "content_type"} {
		if _, ok := roundTrip[key]; !ok {
			t.Errorf("missing %q in marshaled result: %s", key, b)
		}
	}
}

func TestPickDownloadFilename_SanitizesPathTraversal(t *testing.T) {
	got := sanitizeDownloadFilename("../../etc/passwd")
	if strings.ContainsAny(got, `/\`) {
		t.Fatalf("path separators leaked through sanitize: %q", got)
	}
	if got == "" {
		t.Fatalf("expected a sanitized name, got empty")
	}
}

func TestExtensionFromContentType(t *testing.T) {
	cases := map[string]string{
		"text/csv":                ".csv",
		"application/pdf":         ".pdf",
		"text/csv; charset=utf-8": ".csv",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": ".xlsx",
	}
	for ct, want := range cases {
		if got := extensionFromContentType(ct); got != want {
			t.Errorf("extensionFromContentType(%q) = %q, want %q", ct, got, want)
		}
	}
}

func TestDownloadURL_RegisteredInDefaultTools(t *testing.T) {
	found := false
	for _, tool := range DefaultTools() {
		if tool.Info().Name == "download_url" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("download_url is not registered in DefaultTools()")
	}
}

// guards against a regression where the marshaled error payload would
// silently drop the upstream HTTP status, which downstream code keys on.
func TestDownloadURL_ErrorJSONPreservesHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintln(w, "nope")
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL})
	if res.HTTPStatus != http.StatusForbidden {
		t.Fatalf("http_status=%d want 403", res.HTTPStatus)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"http_status":403`) {
		t.Fatalf("http_status field missing from JSON: %s", b)
	}
}

// TestDownloadURL_NilSandboxFailsClosed pins #1083: with no per-turn sandbox
// (the DefaultTools schema-only binding) the tool refuses to fetch or write —
// there is no host-execution fallback.
func TestDownloadURL_NilSandboxFailsClosed(t *testing.T) {
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, nil, DownloadURLParams{URL: "http://example.invalid/x"})
	if res.Status != downloadStatusError || !strings.Contains(res.Error, "sandbox") {
		t.Fatalf("want fail-closed sandbox error, got %+v", res)
	}
}

// Moved from ssrf_test.go with #1083: the tool is now sandbox-bound, so its
// tests live behind the fleet_host_executor tag like the other FileOp tools.
// guard: with the production dialer the loopback server is refused; with
// a plain dialer the same server downloads fine.
func TestDownloadURLSSRFBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "sensitive internal data")
	}))
	defer srv.Close()

	// downloadCtx swaps in a plain dialer; reinstate the production guard
	// for the blocked half so we test the real wiring.
	ctx, _ := downloadCtx(t)

	prev := downloadURLDialContext
	downloadURLDialContext = newSSRFGuardedDialer().DialContext
	blocked := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/secret.txt"})
	downloadURLDialContext = prev // restore the unguarded dialer downloadCtx installed

	if blocked.Status != downloadStatusError {
		t.Fatalf("expected SSRF error status, got %q (saved_to=%s)", blocked.Status, blocked.SavedTo)
	}
	if !strings.Contains(blocked.Error, "access to private IP denied") {
		t.Errorf("expected SSRF denial message, got: %s", blocked.Error)
	}

	// Now with the unguarded dialer (downloadCtx default): same server works.
	allowed := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/secret.txt"})
	if allowed.Status != downloadStatusSuccess {
		t.Fatalf("expected unguarded download to succeed, got status=%q err=%q", allowed.Status, allowed.Error)
	}
}

// TestDownloadURL_ForcedWorkingDirAnchorsOutputDir pins the scheduled-run
// anchoring fix: with a forced per-run working dir in context (what the
// scheduled runner and delegated children set), a relative output_dir must
// land UNDER that dir, an omitted output_dir must be that dir itself, and an
// absolute output_dir outside it must be refused with an error that names the
// worktree. Before the fix a relative output_dir resolved against the process
// cwd and the sandbox probe rejected fleet's own choice.
func TestDownloadURL_ForcedWorkingDirAnchorsOutputDir(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("data"))
	}))
	defer srv.Close()

	base, _ := downloadCtx(t)
	// A per-run worktree inside the whitelisted workspace root, distinct from
	// the per-conversation dir the context also carries — the forced dir must
	// win over the conversation workspace.
	worktree := filepath.Join(os.Getenv("FLEET_WORKSPACE_ROOT"), "runs", "wt-1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := WithForcedWorkingDir(base, worktree)

	t.Run("relative lands under the worktree", func(t *testing.T) {
		res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/a.csv", OutputDir: "sources"})
		if res.Status != "success" {
			t.Fatalf("status=%q err=%q", res.Status, res.Error)
		}
		if want := filepath.Join(worktree, "sources"); filepath.Dir(res.SavedTo) != want {
			t.Fatalf("saved under %s, want %s", filepath.Dir(res.SavedTo), want)
		}
	})
	t.Run("omitted is the worktree itself", func(t *testing.T) {
		res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/b.csv"})
		if res.Status != "success" {
			t.Fatalf("status=%q err=%q", res.Status, res.Error)
		}
		if filepath.Dir(res.SavedTo) != worktree {
			t.Fatalf("saved under %s, want %s", filepath.Dir(res.SavedTo), worktree)
		}
	})
	t.Run("absolute inside the worktree is accepted", func(t *testing.T) {
		res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/c.csv", OutputDir: filepath.Join(worktree, "abs")})
		if res.Status != "success" {
			t.Fatalf("status=%q err=%q", res.Status, res.Error)
		}
	})
	t.Run("absolute outside the worktree is refused before any fetch", func(t *testing.T) {
		outside := filepath.Join(os.Getenv("FLEET_WORKSPACE_ROOT"), "elsewhere")
		res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/d.csv", OutputDir: outside})
		if res.Status != "error" {
			t.Fatalf("want error for absolute output_dir outside the worktree, got %+v", res)
		}
		if !strings.Contains(res.Error, "worktree") || !strings.Contains(res.Error, worktree) {
			t.Fatalf("error should name the worktree, got %q", res.Error)
		}
	})
	t.Run("traversal is still rejected", func(t *testing.T) {
		if _, err := resolveDownloadDir(ctx, "../../etc"); err == nil {
			t.Fatal("resolveDownloadDir accepted '../../etc' under a forced dir")
		}
	})
}

// TestDownloadURL_HTTPErrorPreviewIsRuneSafe: the 200-byte preview of an
// upstream error body is cut on a rune boundary, so a multi-byte body (a
// localized error page) cannot put invalid UTF-8 into the tool result.
func TestDownloadURL_HTTPErrorPreviewIsRuneSafe(t *testing.T) {
	// 199 ASCII bytes then a 2-byte rune straddling the 200-byte cut.
	body := strings.Repeat("x", 199) + "é" + strings.Repeat("y", 50)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL})
	if res.Status != "error" || res.HTTPStatus != http.StatusForbidden {
		t.Fatalf("want 403 error status, got %+v", res)
	}
	if !utf8.ValidString(res.Error) {
		t.Fatalf("error preview is invalid UTF-8: %q", res.Error)
	}
	if !strings.HasPrefix(res.Error, "HTTP 403: "+strings.Repeat("x", 199)+"...\n") {
		t.Fatalf("preview should stop before the straddling rune, got %q", res.Error)
	}
}

func TestDownloadURL_FollowsAnInterstitialToTheFile(t *testing.T) {
	var srvURL, fileQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/track":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<html><head><meta http-equiv="refresh" content="0; url=%s/landing"></head></html>`, srvURL)
		case "/landing":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<p>Your report is ready. <a href="/files/report.csv?sig=a&amp;x=1">Download</a> <a href="/help">Help</a></p>`)
		case "/files/report.csv":
			fileQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "text/csv")
			fmt.Fprint(w, "a,b\n1,2\n")
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/track"})
	if res.Status != "success" || len(res.HTMLChase) != 2 || !strings.HasSuffix(res.Filename, ".csv") || res.Warning != "" {
		t.Fatalf("%+v", res)
	}
	got, _ := os.ReadFile(res.SavedTo)
	sum := sha256.Sum256(got)
	if string(got) != "a,b\n1,2\n" || res.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("saved %q sha %q", got, res.SHA256)
	}
	// The server got the entity-decoded query; the model sees no signature.
	if fileQuery != "sig=a&x=1" || !strings.HasSuffix(res.HTMLChase[1], "?sig=REDACTED&x=1") {
		t.Fatalf("fetched ?%s, reported %v", fileQuery, res.HTMLChase)
	}
}

func TestDownloadURL_SavesAnOrdinaryPageAndWarnsOnHTMLForADataLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<form>Sign in</form><a href="/a.csv">a</a><a href="/b.csv">b</a>`)
	}))
	defer srv.Close()
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/export/report.csv"})
	if res.Status != "success" || len(res.HTMLChase) != 0 || res.Warning == "" {
		t.Fatalf("%+v", res)
	}
	got, _ := os.ReadFile(res.SavedTo)
	if !strings.Contains(string(got), "Sign in") {
		t.Fatalf("page not saved whole: %q", got)
	}
}

func TestInterstitialTarget(t *testing.T) {
	base, _ := url.Parse("https://t.example/c/1")
	for page, want := range map[string]string{
		`<meta content="5;URL='https://f.example/r.xlsx'" http-equiv="refresh">`:         "https://f.example/r.xlsx",
		`<a href="/dl/r.zip">r</a> <a href="/dl/r.zip">again</a>`:                        "https://t.example/dl/r.zip",
		`<a href="/a.csv">a</a><a href="/b.csv">b</a>`:                                   "",
		`<a href="javascript:go()">x.csv</a>`:                                            "",
		`<a href="/about">about</a>`:                                                     "",
		`<p>Your scan is ready: <a href="/att/scan.JPG">scan</a></p>`:                    "https://t.example/att/scan.JPG",
		`<a class=btn href=/files/r.csv>Download</a>`:                                    "https://t.example/files/r.csv",
		`<!-- <a href="/old/r.csv">r</a> --><p>Nothing here</p>`:                         "",
		`<script>var s = '<meta http-equiv="refresh" content="0;url=/x.csv">';</script>`: "",
		`<meta http-equiv="Refresh" content="0; URL=/dl/r.csv?a=1&amp;b=2">`:             "https://t.example/dl/r.csv?a=1&b=2",
	} {
		if got := interstitialTarget([]byte(page), base); got != want {
			t.Errorf("%s: got %q want %q", page, got, want)
		}
	}
}

func TestDownloadURL_ChaseKeepsCookiesAndWarnsOnAnExpiredTarget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/track":
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1", Path: "/"})
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a href="/go/report.csv">Download</a>`)
		case "/go/report.csv":
			if c, err := r.Cookie("s"); err != nil || c.Value != "1" {
				http.Error(w, "no session", http.StatusForbidden)
				return
			}
			http.Redirect(w, r, "/cdn/report.csv", http.StatusFound)
		case "/cdn/report.csv":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<form>Sign in again</form>`)
		}
	}))
	defer srv.Close()
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/track"})
	if res.Status != "success" || len(res.HTMLChase) != 1 {
		t.Fatalf("cookie not carried to the chased target: %+v", res)
	}
	if res.Warning == "" {
		t.Fatalf("HTML from a chased data link must warn: %+v", res)
	}
	if last := res.RedirectChain[len(res.RedirectChain)-1]; !strings.HasSuffix(last, "/cdn/report.csv") {
		t.Fatalf("redirect chain misses the post-chase hop: %v", res.RedirectChain)
	}
}

func TestDownloadURL_WarnsWhenAChasedFileRedirectsToALogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/track":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a href="/report.csv">Download</a>`)
		case "/report.csv":
			http.Redirect(w, r, "/login", http.StatusFound)
		case "/login":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<form>Sign in</form>`)
		}
	}))
	defer srv.Close()
	ctx, _ := downloadCtx(t)
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/track"})
	if res.Status != "success" || res.Warning == "" {
		t.Fatalf("a chased data link that ends on a login page must warn: %+v", res)
	}
}

func TestDownloadURL_KeepsTheDiskReserveFree(t *testing.T) {
	shrinkDownloadLimits(t, 64<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		for i := 0; i < 8; i++ {
			_, _ = w.Write(chunk)
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()
	ctx, dir := downloadCtx(t)
	// 100 GiB disk, reserve 5 GiB; free space drops below it mid-download.
	free := uint64(5<<30) + 200<<10
	downloadDiskUsage = func(string) (uint64, uint64, error) {
		f := free
		free -= 64 << 10
		return 100 << 30, f, nil
	}
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/big.bin"})
	if res.Status != "error" || !strings.Contains(res.Error, "free disk space") {
		t.Fatalf("want a disk-reserve refusal, got %+v", res)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) > 0 {
		t.Fatalf("a refused download left files: %v", matches)
	}
	noPartialFiles(t, dir)
}

func TestDownloadURL_AnIdenticalReDownloadReusesTheFile(t *testing.T) {
	var body atomic.Value
	body.Store("a,b\n1,2\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer srv.Close()
	ctx, dir := downloadCtx(t)
	sb := fsTestSandbox(t)
	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/r.csv"})
	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/r.csv"})
	if first.Status != "success" || second.Status != "success" || second.SavedTo != first.SavedTo || !second.Deduplicated || first.Deduplicated {
		t.Fatalf("first %+v second %+v", first, second)
	}
	body.Store("a,b\n3,4\n")
	third := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/r.csv"})
	if third.Status != "success" || third.SavedTo == first.SavedTo || third.Deduplicated {
		t.Fatalf("changed content must get its own file: %+v", third)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) != 2 {
		t.Fatalf("want 2 files, got %v", matches)
	}
	noPartialFiles(t, dir)
}

func TestDownloadURL_ReuseFindsACopyPastAGap(t *testing.T) {
	var body atomic.Value
	body.Store("first\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer srv.Close()
	ctx, dir := downloadCtx(t)
	sb := fsTestSandbox(t)
	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/r.csv"})
	body.Store("second\n")
	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/r.csv"})
	if first.Status != "success" || second.Status != "success" || second.SavedTo == first.SavedTo {
		t.Fatalf("first %+v second %+v", first, second)
	}
	// Deleting the first copy leaves a gap before the second: a re-download
	// of the second body still finds it rather than refilling the gap.
	if err := os.Remove(filepath.Join(dir, filepath.Base(first.SavedTo))); err != nil {
		t.Fatal(err)
	}
	again := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/r.csv"})
	if again.Status != "success" || !again.Deduplicated || again.SavedTo != second.SavedTo {
		t.Fatalf("want the second copy reused, got %+v", again)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) != 1 {
		t.Fatalf("want 1 file, got %v", matches)
	}
}

func TestDownloadRoom_ConcurrentChunksShareTheFreeSpace(t *testing.T) {
	prev := downloadDiskUsage
	t.Cleanup(func() { downloadDiskUsage = prev })
	// 100 GiB disk, 5 GiB reserve, 10 MiB above it: room for one 8 MiB
	// chunk, not two at once.
	downloadDiskUsage = func(string) (uint64, uint64, error) { return 100 << 30, 5<<30 + 10<<20, nil }
	dir := t.TempDir()
	releaseA, err := downloadRoom(dir, -1)(8 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := downloadRoom(dir, -1)(8 << 20); err == nil {
		t.Fatal("a second concurrent chunk passed against the same free space")
	}
	releaseA()
	releaseA() // idempotent
	releaseB, err := downloadRoom(dir, -1)(8 << 20)
	if err != nil {
		t.Fatalf("released space not reusable: %v", err)
	}
	releaseB()
	if downloadReservations.outstanding != 0 {
		t.Fatalf("reservations leaked: %d", downloadReservations.outstanding)
	}
}
