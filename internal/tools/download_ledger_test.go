//go:build fleet_host_executor

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// memLedger is an in-memory DownloadLedger for one folder.
type memLedger struct {
	mu      sync.Mutex
	rows    map[string]DownloadRecord
	lookups int
	failAll error
}

func newMemLedger() *memLedger { return &memLedger{rows: map[string]DownloadRecord{}} }

func (m *memLedger) SameContent(_ context.Context, relDir, sum string, size int64) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookups++
	if m.failAll != nil {
		return nil, m.failAll
	}
	var out []string
	for rel, r := range m.rows {
		if path.Dir(rel) == relDir && r.SHA256 == sum && r.SizeBytes == size {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *memLedger) Record(_ context.Context, rec DownloadRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAll != nil {
		return m.failAll
	}
	m.rows[rec.RelPath] = rec
	return nil
}

func (m *memLedger) Forget(_ context.Context, rel string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, rel)
	return nil
}

func (m *memLedger) paths() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.rows))
	for rel := range m.rows {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

func (m *memLedger) get(rel string) (DownloadRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[rel]
	return r, ok
}

// reportCSV is the body every test server here answers with.
const reportCSV = "day,spend\n1,2\n"

// sameBodyServer answers every path with reportCSV.
func sameBodyServer(t *testing.T) *httptest.Server {
	t.Helper()
	const body = reportCSV
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ledgerCtx is downloadCtx with a ledger bound to the conversation folder.
func ledgerCtx(t *testing.T) (context.Context, string, *memLedger) {
	t.Helper()
	ctx, dir := downloadCtx(t)
	ledger := newMemLedger()
	return WithDownloadLedger(ctx, dir, ledger), dir, ledger
}

// regularFiles lists the regular files directly in dir (the workspace also
// holds the seeded supporting-doc links).
func regularFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestDownloadURL_SameContentUnderAnotherURLReusesTheFile(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)

	// Two signed links to one file: the URL strings differ, so the names do.
	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=aaa"})
	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=bbb"})
	// And the same bytes asked for under a different file name altogether.
	third := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/export", Filename: "other-name.csv"})

	if first.Status != "success" || first.Deduplicated || first.Note != "" {
		t.Fatalf("first download must be an ordinary save: %+v", first)
	}
	for _, again := range []downloadURLResult{second, third} {
		if again.Status != "success" || !again.Deduplicated || again.Note != downloadReusedByContentNote {
			t.Fatalf("want a reuse by content, got %+v", again)
		}
		if again.SavedTo != first.SavedTo || again.Filename != first.Filename || again.SHA256 != first.SHA256 || again.SizeBytes != first.SizeBytes {
			t.Fatalf("a reuse must return the existing file: first %+v again %+v", first, again)
		}
	}
	if got := regularFiles(t, dir); len(got) != 1 || got[0] != first.Filename {
		t.Fatalf("want exactly the first file on disk, got %v", got)
	}
	noPartialFiles(t, dir)
	if got := ledger.paths(); len(got) != 1 || got[0] != first.Filename {
		t.Fatalf("want one record, for the kept file; got %v", got)
	}
}

func TestDownloadURL_AnEditedFileIsNotReused(t *testing.T) {
	const body = "day,spend\n1,2\n"
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)

	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=aaa"})
	if first.Status != "success" {
		t.Fatalf("%+v", first)
	}
	// The agent edits the file in place: same length, same name, other bytes.
	// The record still holds the old hash, so only re-hashing can tell.
	edited := strings.Replace(body, "1,2", "9,9", 1)
	if err := os.WriteFile(first.SavedTo, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=bbb"})
	if second.Status != "success" || second.Deduplicated || second.Note != "" || second.SavedTo == first.SavedTo {
		t.Fatalf("an edited file must not be reused: %+v", second)
	}
	if got, err := os.ReadFile(first.SavedTo); err != nil || string(got) != edited {
		t.Fatalf("the edited file must be left as the agent wrote it: %q %v", got, err)
	}
	if got, err := os.ReadFile(second.SavedTo); err != nil || string(got) != body {
		t.Fatalf("the new download must hold the body: %q %v", got, err)
	}
	// The stale record is dropped (the edited file is no longer a download),
	// and the new file is recorded.
	if got := ledger.paths(); len(got) != 1 || got[0] != second.Filename {
		t.Fatalf("want only the new file recorded, got %v", got)
	}
	if got := regularFiles(t, dir); len(got) != 2 {
		t.Fatalf("want 2 files, got %v", got)
	}
}

func TestDownloadURL_ADeletedFileIsNotReusedAndItsRecordIsDropped(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)

	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=aaa"})
	if first.Status != "success" {
		t.Fatalf("%+v", first)
	}
	// Removed by the agent, or expired by the retention sweep.
	if err := os.Remove(first.SavedTo); err != nil {
		t.Fatal(err)
	}
	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=bbb"})
	if second.Status != "success" || second.Deduplicated || second.SavedTo == first.SavedTo {
		t.Fatalf("a missing file cannot be reused; the download must land: %+v", second)
	}
	if _, err := os.Stat(second.SavedTo); err != nil {
		t.Fatalf("the new download must be on disk: %v", err)
	}
	if got := ledger.paths(); len(got) != 1 || got[0] != second.Filename {
		t.Fatalf("the index must not keep pointing at the deleted file: %v", got)
	}
	if got := regularFiles(t, dir); len(got) != 1 {
		t.Fatalf("want 1 file, got %v", got)
	}
}

func TestDownloadURL_ContentReuseStaysInOneDirectory(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)

	top := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=aaa"})
	sub := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=bbb", OutputDir: "sources"})
	if top.Status != "success" || sub.Status != "success" {
		t.Fatalf("top %+v sub %+v", top, sub)
	}
	if sub.Deduplicated || filepath.Dir(sub.SavedTo) != filepath.Join(dir, "sources") {
		t.Fatalf("a file in another directory must not be reused: %+v", sub)
	}
	want := []string{top.Filename, "sources/" + sub.Filename}
	sort.Strings(want)
	if got := ledger.paths(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("records = %v, want %v", got, want)
	}
	// A second download into the subdirectory reuses the copy there.
	again := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=ccc", OutputDir: "sources"})
	if !again.Deduplicated || again.SavedTo != sub.SavedTo {
		t.Fatalf("want the subdirectory's own copy reused: %+v", again)
	}
}

func TestDownloadURL_AnotherFoldersFileIsNeverReused(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)

	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=aaa"})
	if first.Status != "success" {
		t.Fatalf("%+v", first)
	}

	// Another chat's folder, with its own (empty) record: the first chat's
	// file is identical but must not be reused, linked or looked at.
	const otherConv = "conv-download-url-other"
	otherDir, err := EnsureWorkspaceDir(otherConv)
	if err != nil {
		t.Fatal(err)
	}
	otherAbs, _ := filepath.Abs(otherDir)
	otherLedger := newMemLedger()
	otherCtx := WithDownloadLedger(WithConversationID(context.Background(), otherConv), otherAbs, otherLedger)
	second := runDownloadURL(otherCtx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=bbb"})
	if second.Status != "success" || second.Deduplicated || filepath.Dir(second.SavedTo) != otherAbs {
		t.Fatalf("want an independent copy in the other folder: %+v", second)
	}
	a, err := os.Stat(first.SavedTo)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(second.SavedTo)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(a, b) {
		t.Fatal("two folders must never share one inode")
	}

	// A download that lands OUTSIDE the folder a ledger is bound to (the
	// first chat's ledger on the context, the destination in the other
	// chat's folder) is neither recorded there nor matched against it.
	before := len(ledger.paths())
	lookups := ledger.lookups
	stray := runDownloadURL(WithDownloadLedger(WithConversationID(context.Background(), otherConv), dir, ledger), sb,
		DownloadURLParams{URL: srv.URL + "/report.csv?sig=ccc"})
	if stray.Status != "success" || filepath.Dir(stray.SavedTo) != otherAbs {
		t.Fatalf("%+v", stray)
	}
	if len(ledger.paths()) != before || ledger.lookups != lookups {
		t.Fatalf("a ledger must not see a download outside its folder: %v", ledger.paths())
	}
}

func TestDownloadURL_WithoutALedgerNothingChanges(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir := downloadCtx(t)
	sb := fsTestSandbox(t)
	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=aaa"})
	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=bbb"})
	if first.Status != "success" || second.Status != "success" || second.Deduplicated || second.SavedTo == first.SavedTo {
		t.Fatalf("first %+v second %+v", first, second)
	}
	if got := regularFiles(t, dir); len(got) != 2 {
		t.Fatalf("want 2 files, got %v", got)
	}
}

// TestDownloadURL_OrdinaryResultIsUnchanged pins the result of a download
// that reused nothing: the same keys, in the same order, as before the ledger
// existed, with or without one. Transcripts and prompt-cache prefixes hold
// these results verbatim.
func TestDownloadURL_OrdinaryResultIsUnchanged(t *testing.T) {
	srv := sameBodyServer(t)
	for _, withLedger := range []bool{false, true} {
		ctx, _ := downloadCtx(t)
		if withLedger {
			ctx, _, _ = ledgerCtx(t)
		}
		res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/report.csv"})
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		if _, err := dec.Token(); err != nil {
			t.Fatal(err)
		}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, tok.(string))
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				t.Fatal(err)
			}
		}
		const want = "status,url,final_url,filename,saved_to,size_bytes,content_type,http_status,redirect_chain,sha256"
		if got := strings.Join(keys, ","); got != want {
			t.Errorf("ledger=%v: result keys = %s, want %s", withLedger, got, want)
		}
	}
}

func TestDownloadURL_RecordsTheSourceClass(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, _, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)

	plain := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/plain.csv"})
	if plain.Status != "success" {
		t.Fatalf("%+v", plain)
	}
	rec, ok := ledger.get(plain.Filename)
	if !ok || rec.SourceClass != DownloadSourceURL || rec.SourceHost != "127.0.0.1" || rec.SHA256 != plain.SHA256 || rec.SizeBytes != plain.SizeBytes {
		t.Fatalf("plain URL record = %+v (found %v)", rec, ok)
	}

	// A Fast.io handle: Fleet resolved it itself, so the class is known
	// without looking at any host name, and the vaulted URL is not recorded.
	// It is the same body as the plain download, so that file is reused and
	// its record now says the content is in Fast.io storage.
	handle := registerDownloadURLHandle(srv.URL + "/vaulted.csv?token=secret")
	viaHandle := runDownloadURL(ctx, sb, DownloadURLParams{URL: handle})
	if viaHandle.Status != "success" || !viaHandle.Deduplicated || viaHandle.SavedTo != plain.SavedTo {
		t.Fatalf("%+v", viaHandle)
	}
	rec, _ = ledger.get(plain.Filename)
	if rec.SourceClass != DownloadSourceFastIO || rec.SourceHost != "" {
		t.Fatalf("handle record = %+v", rec)
	}
	if raw, _ := json.Marshal(viaHandle); strings.Contains(string(raw), "secret") {
		t.Fatalf("the vaulted URL leaked into the result: %s", raw)
	}

	// Two handles for one file are two different URL strings; the second
	// reuses the first's file.
	other := registerDownloadURLHandle(srv.URL + "/vaulted.csv?token=secret")
	again := runDownloadURL(ctx, sb, DownloadURLParams{URL: other})
	if !again.Deduplicated || again.SavedTo != plain.SavedTo {
		t.Fatalf("a fresh handle to the same file must reuse it: %+v", again)
	}
}

func TestDownloadURL_ALedgerFailureNeverFailsTheDownload(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	ledger.failAll = errors.New("database is down")
	res := runDownloadURL(ctx, fsTestSandbox(t), DownloadURLParams{URL: srv.URL + "/report.csv"})
	if res.Status != "success" || res.Deduplicated {
		t.Fatalf("%+v", res)
	}
	if got := regularFiles(t, dir); len(got) != 1 {
		t.Fatalf("want the file saved, got %v", got)
	}
}

func TestDownloadLedgerAt(t *testing.T) {
	base := t.TempDir()
	folder := filepath.Join(base, "folder")
	if err := os.MkdirAll(filepath.Join(folder, "a", "b"), 0o750); err != nil {
		t.Fatal(err)
	}
	ctx := WithDownloadLedger(context.Background(), folder, newMemLedger())
	for dir, want := range map[string]string{
		folder:                         ".",
		filepath.Join(folder, "a"):     "a",
		filepath.Join(folder, "a/b"):   "a/b",
		base:                           "",
		filepath.Join(base, "folder2"): "",
		filepath.Join(folder, "..", "folder-sibling"): "",
	} {
		got := ""
		if l := downloadLedgerAt(ctx, filepath.Clean(dir)); l != nil {
			got = l.relDir
		}
		if got != want {
			t.Errorf("downloadLedgerAt(%s) = %q, want %q", dir, got, want)
		}
	}
	// A folder reached through a symlinked root: destinations arrive with
	// the link resolved (ValidatePath), the folder as configured.
	link := filepath.Join(base, "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	linked := WithDownloadLedger(context.Background(), link, newMemLedger())
	if l := downloadLedgerAt(linked, filepath.Join(folder, "a")); l == nil || l.relDir != "a" {
		t.Errorf("resolved destination under a linked folder: %+v", l)
	}
	if downloadLedgerAt(context.Background(), folder) != nil {
		t.Error("no ledger on the context must mean no ledger")
	}
	if WithDownloadLedger(context.Background(), folder, nil).Value(downloadLedgerKey{}) != nil {
		t.Error("a nil ledger must not be attached")
	}
}

// A download of the same URL again reuses the earlier file through the
// same-URL path, which hashes the file itself. The ledger must still be asked
// first: its answer marks the record used, and that mark is what stops the
// retention sweep removing the file between that hash and the result.
func TestDownloadURL_SameURLReuseMarksTheRecordUsed(t *testing.T) {
	srv := sameBodyServer(t)
	ctx, dir, ledger := ledgerCtx(t)
	sb := fsTestSandbox(t)
	first := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv"})
	before := ledger.lookups
	second := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv"})
	if second.Status != "success" || !second.Deduplicated || second.SavedTo != first.SavedTo || second.Note != "" {
		t.Fatalf("second %+v", second)
	}
	if ledger.lookups != before+1 {
		t.Fatalf("the ledger was asked %d times for the second download, want once", ledger.lookups-before)
	}
	if got := regularFiles(t, dir); len(got) != 1 {
		t.Fatalf("want 1 file, got %v", got)
	}
}

// stalledLedger answers nothing until its caller gives up: a database that
// accepts the connection and then hangs.
type stalledLedger struct {
	mu       sync.Mutex
	gaveUp   int
	deadline int
}

func (l *stalledLedger) wait(ctx context.Context) error {
	_, has := ctx.Deadline()
	<-ctx.Done()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gaveUp++
	if has {
		l.deadline++
	}
	return ctx.Err()
}

func (l *stalledLedger) SameContent(ctx context.Context, _, _ string, _ int64) ([]string, error) {
	return nil, l.wait(ctx)
}
func (l *stalledLedger) Record(ctx context.Context, _ DownloadRecord) error { return l.wait(ctx) }
func (l *stalledLedger) Forget(ctx context.Context, _ string) error         { return l.wait(ctx) }

// A ledger that hangs costs a download its short ledger deadline and nothing
// else: every call carries one, and the file is saved as if there were no
// ledger. (With no deadline this test would never return.)
func TestDownloadURL_AStalledLedgerNeverHangsTheDownload(t *testing.T) {
	prev := downloadLedgerTimeout
	downloadLedgerTimeout = 20 * time.Millisecond
	t.Cleanup(func() { downloadLedgerTimeout = prev })

	srv := sameBodyServer(t)
	ctx, dir := downloadCtx(t)
	ledger := &stalledLedger{}
	ctx = WithDownloadLedger(ctx, dir, ledger)
	sb := fsTestSandbox(t)
	for _, q := range []string{"aaa", "bbb"} {
		res := runDownloadURL(ctx, sb, DownloadURLParams{URL: srv.URL + "/report.csv?sig=" + q})
		if res.Status != "success" || res.Deduplicated || res.Note != "" {
			t.Fatalf("%+v", res)
		}
	}
	if got := regularFiles(t, dir); len(got) != 2 {
		t.Fatalf("want both files saved as without a ledger, got %v", got)
	}
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	// One lookup and one record per download, each given a deadline.
	if ledger.gaveUp != 4 || ledger.deadline != 4 {
		t.Fatalf("ledger calls = %d, with a deadline = %d; want 4 and 4", ledger.gaveUp, ledger.deadline)
	}
}
