package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/tools"
)

// downloadFixture is a workspace root with one scope folder and the store's
// download record for it.
type downloadFixture struct {
	t      *testing.T
	s      *Store
	root   string
	scope  string
	folder string
}

func newDownloadFixture(t *testing.T, s *Store, root, scope string) *downloadFixture {
	t.Helper()
	folder := filepath.Join(root, filepath.FromSlash(scope))
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	return &downloadFixture{t: t, s: s, root: root, scope: scope, folder: folder}
}

// write puts body at rel inside the folder without recording it.
func (f *downloadFixture) write(rel, body string) string {
	f.t.Helper()
	p := filepath.Join(f.folder, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// download writes body at rel and records it as download_url would, last
// used `age` ago.
func (f *downloadFixture) download(rel, body, class, host string, age time.Duration) string {
	f.t.Helper()
	p := f.write(rel, body)
	f.record(rel, body, class, host, age)
	return p
}

// record writes only the row.
func (f *downloadFixture) record(rel, body, class, host string, age time.Duration) {
	f.t.Helper()
	ctx := context.Background()
	if err := f.s.DownloadLedger(f.scope).Record(ctx, tools.DownloadRecord{
		RelPath: rel, SizeBytes: int64(len(body)), SHA256: sha256Hex(body), SourceClass: class, SourceHost: host,
	}); err != nil {
		f.t.Fatalf("record %s: %v", rel, err)
	}
	f.age(rel, age)
}

// age backdates a row's last use.
func (f *downloadFixture) age(rel string, age time.Duration) {
	f.t.Helper()
	if _, err := f.s.db.Exec(`UPDATE workspace_downloads SET last_used_at = $1, saved_at = $1 WHERE scope = $2 AND rel_path = $3`,
		time.Now().Add(-age).Unix(), f.scope, rel); err != nil {
		f.t.Fatal(err)
	}
}

// settle backdates the modification time of the folder and every directory
// in it past the sweep's grace, as if no run had touched them for hours.
func (f *downloadFixture) settle() {
	f.t.Helper()
	settleTree(f.t, f.folder)
}

func settleTree(t *testing.T, dir string) {
	t.Helper()
	old := time.Now().Add(-3 * time.Hour)
	var dirs []string
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *downloadFixture) has(rel string) bool {
	f.t.Helper()
	var n int
	if err := f.s.db.QueryRow(`SELECT count(*) FROM workspace_downloads WHERE scope = $1 AND rel_path = $2`, f.scope, rel).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n == 1
}

func exists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func sweepDownloads(t *testing.T, s *Store, root string, policy DownloadRetention) DownloadSweepResult {
	t.Helper()
	res, err := s.SweepWorkspaceDownloads(context.Background(), root, policy)
	if err != nil {
		t.Fatalf("SweepWorkspaceDownloads: %v", err)
	}
	return res
}

const (
	day        = 24 * time.Hour
	twoWeeks   = 14 * day
	longAgo    = 30 * day
	reportBody = "day,spend\n1,2\n3,4\n"
)

var fastioOnly = DownloadRetention{MaxAge: twoWeeks}

func TestSweepWorkspaceDownloads_ExpiresOnlyWhatItMay(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	root := t.TempDir()
	policy := DownloadRetention{MaxAge: twoWeeks, RefetchableHosts: []string{"archive.example.com", "*.reports.example.com"}}

	for _, scope := range []string{ConversationDownloadScope(uuid.NewString()), TaskDownloadScope(uuid.NewString())} {
		f := newDownloadFixture(t, s, root, scope)
		oldFastIO := f.download("old-fastio.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
		nested := f.download("sources/2026/old-nested.csv", "nested\n", tools.DownloadSourceFastIO, "", longAgo)
		archived := f.download("old-archive.csv", "archive\n", tools.DownloadSourceURL, "archive.example.com", longAgo)
		wildcard := f.download("old-wildcard.csv", "wildcard\n", tools.DownloadSourceURL, "eu.reports.example.com", longAgo)

		recent := f.download("recent-fastio.csv", "recent\n", tools.DownloadSourceFastIO, "", 2*day)
		unknownHost := f.download("old-unknown.csv", "unknown\n", tools.DownloadSourceURL, "cdn.example.org", longAgo)
		bareSuffix := f.download("old-bare-suffix.csv", "bare\n", tools.DownloadSourceURL, "reports.example.com", longAgo)
		unrecorded := f.write("agent-output.csv", reportBody)

		// Edited in place: same length, other bytes, and the old timestamps
		// put back, as a script can do. Only the hash can tell.
		edited := f.download("old-edited.csv", "aaaa\n", tools.DownloadSourceFastIO, "", longAgo)
		info, err := os.Stat(edited)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(edited, []byte("bbbb\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(edited, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		appended := f.download("old-appended.csv", "head\n", tools.DownloadSourceFastIO, "", longAgo)
		if err := os.WriteFile(appended, []byte("head\nmore\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Recorded, then removed by the agent before the sweep got to it.
		f.record("old-missing.csv", "gone\n", tools.DownloadSourceFastIO, "", longAgo)
		f.settle()

		res := sweepDownloads(t, s, root, policy)

		for _, p := range []string{oldFastIO, nested, archived, wildcard} {
			if exists(t, p) {
				t.Errorf("%s: an old, unmodified, re-fetchable download must be removed", p)
			}
		}
		for _, p := range []string{recent, unknownHost, bareSuffix, unrecorded, edited, appended} {
			if !exists(t, p) {
				t.Errorf("%s: must be kept", p)
			}
		}
		if got, _ := os.ReadFile(edited); string(got) != "bbbb\n" {
			t.Errorf("edited file content = %q", got)
		}
		wantFreed := int64(len(reportBody) + len("nested\n") + len("archive\n") + len("wildcard\n"))
		if res.RemovedFiles != 4 || res.FreedBytes != wantFreed {
			t.Errorf("%s: result = %+v, want 4 files and %d bytes", scope, res, wantFreed)
		}
		// Removed files, the edited ones and the missing one lose their rows
		// (so nothing points at them again); kept downloads keep theirs.
		if res.ForgottenRecords != 3 {
			t.Errorf("%s: forgotten = %d, want 3 (edited, appended, missing)", scope, res.ForgottenRecords)
		}
		for rel, want := range map[string]bool{
			"old-fastio.csv": false, "sources/2026/old-nested.csv": false, "old-archive.csv": false, "old-wildcard.csv": false,
			"old-edited.csv": false, "old-appended.csv": false, "old-missing.csv": false,
			"recent-fastio.csv": true, "old-unknown.csv": true, "old-bare-suffix.csv": true,
		} {
			if f.has(rel) != want {
				t.Errorf("%s: record of %s present = %v, want %v", scope, rel, !want, want)
			}
		}
		// The now-empty directories stay: only recorded files are removed.
		if !exists(t, filepath.Join(f.folder, "sources", "2026")) {
			t.Error("directories are never removed")
		}
		// A second pass has nothing left to do.
		if again := sweepDownloads(t, s, root, policy); again != (DownloadSweepResult{}) {
			t.Errorf("second pass = %+v, want nothing", again)
		}
	}
}

func TestSweepWorkspaceDownloads_OffSwitchRemovesNothing(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	root := t.TempDir()
	f := newDownloadFixture(t, s, root, uuid.NewString())
	p := f.download("old-fastio.csv", reportBody, tools.DownloadSourceFastIO, "", 365*day)
	f.settle()

	for _, policy := range []DownloadRetention{{}, {MaxAge: -time.Hour}, {RefetchableHosts: []string{"archive.example.com"}}} {
		if res := sweepDownloads(t, s, root, policy); res != (DownloadSweepResult{}) {
			t.Errorf("policy %+v: result = %+v, want nothing", policy, res)
		}
	}
	if !exists(t, p) || !f.has("old-fastio.csv") {
		t.Fatal("with the sweep off the file and its record must stay")
	}
}

func TestSweepWorkspaceDownloads_LeavesARecentlyModifiedFolderAlone(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	root := t.TempDir()
	f := newDownloadFixture(t, s, root, TaskDownloadScope(uuid.NewString()))
	top := f.download("old-top.csv", "top\n", tools.DownloadSourceFastIO, "", longAgo)
	nested := f.download("sources/old-nested.csv", "nested\n", tools.DownloadSourceFastIO, "", longAgo)

	// The folder itself was written to a moment ago (a run is working in it).
	if res := sweepDownloads(t, s, root, fastioOnly); res != (DownloadSweepResult{}) {
		t.Fatalf("a folder modified within the grace must be left alone: %+v", res)
	}
	// The folder is quiet but the directory holding one file is not.
	f.settle()
	now := time.Now()
	if err := os.Chtimes(filepath.Join(f.folder, "sources"), now, now); err != nil {
		t.Fatal(err)
	}
	res := sweepDownloads(t, s, root, fastioOnly)
	if res.RemovedFiles != 1 || exists(t, top) || !exists(t, nested) || !f.has("sources/old-nested.csv") {
		t.Fatalf("only the file in the quiet directory goes: %+v", res)
	}
	f.settle()
	if res := sweepDownloads(t, s, root, fastioOnly); res.RemovedFiles != 1 || exists(t, nested) {
		t.Fatalf("a later pass removes it: %+v", res)
	}
}

func TestSweepWorkspaceDownloads_NeverFollowsALink(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.csv")
	if err := os.WriteFile(victim, []byte(reportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	victimInDir := filepath.Join(outside, "dir", "report.csv")
	if err := os.WriteFile(victimInDir, []byte(reportBody), 0o600); err != nil {
		t.Fatal(err)
	}

	f := newDownloadFixture(t, s, root, uuid.NewString())
	// The recorded file itself replaced by a link to an identical file.
	leaf := f.download("leaf.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
	if err := os.Remove(leaf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, leaf); err != nil {
		t.Fatal(err)
	}
	// A directory on the way replaced by a link to a directory holding an
	// identical file under the same name.
	f.download("sub/report.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
	if err := os.RemoveAll(filepath.Join(f.folder, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dir"), filepath.Join(f.folder, "sub")); err != nil {
		t.Fatal(err)
	}
	// A link that stays INSIDE the folder is not followed either: the file it
	// reaches was not recorded under that name.
	inside := f.write("kept/real.csv", reportBody)
	f.record("alias/real.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
	if err := os.Symlink(filepath.Join(f.folder, "kept"), filepath.Join(f.folder, "alias")); err != nil {
		t.Fatal(err)
	}
	f.settle()

	// A whole folder replaced by a link to another directory.
	linked := newDownloadFixture(t, s, root, uuid.NewString())
	linked.record("report.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
	if err := os.Remove(linked.folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dir"), linked.folder); err != nil {
		t.Fatal(err)
	}
	settleTree(t, outside)

	res := sweepDownloads(t, s, root, fastioOnly)
	if res.RemovedFiles != 0 || res.FreedBytes != 0 {
		t.Fatalf("nothing behind a link may be removed: %+v", res)
	}
	for _, p := range []string{victim, victimInDir, inside, leaf} {
		if !exists(t, p) {
			t.Errorf("%s must survive", p)
		}
	}
	// The rows that led through a link no longer describe a download.
	for _, rel := range []string{"leaf.csv", "sub/report.csv", "alias/real.csv"} {
		if f.has(rel) {
			t.Errorf("record of %s must be dropped", rel)
		}
	}
	// The linked folder's row stays: the folder is not gone, it is refused.
	if !linked.has("report.csv") {
		t.Error("a refused folder's records are left for an operator to see")
	}
}

func TestSweepWorkspaceDownloads_AHostileRowCannotReachOutsideItsFolder(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	scope := uuid.NewString()
	other := uuid.NewString()
	f := newDownloadFixture(t, s, root, scope)
	neighbour := newDownloadFixture(t, s, root, other)

	// Identical, old, "re-fetchable" files everywhere a bad path could lead:
	// above the root, at the root, in another chat's folder, in a job folder,
	// and a directory under the root that is no chat's.
	victims := []string{
		filepath.Join(base, "victim.csv"),
		filepath.Join(root, "victim.csv"),
		neighbour.write("victim.csv", reportBody),
		filepath.Join(root, "mcp-runs", "victim.csv"),
		filepath.Join(root, "tasks", "victim.csv"),
	}
	for _, v := range victims {
		if err := os.MkdirAll(filepath.Dir(v), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(v, []byte(reportBody), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	abs := filepath.Join(base, "victim.csv")

	// The ledger refuses to write such a path at all.
	for _, rel := range []string{"../victim.csv", "../../victim.csv", "../" + other + "/victim.csv", abs, "a/../../victim.csv", "./x.csv", "a//b.csv", "", `a\..\b.csv`, "a/./b.csv", "x.csv/"} {
		if err := s.DownloadLedger(scope).Record(context.Background(), tools.DownloadRecord{
			RelPath: rel, SizeBytes: int64(len(reportBody)), SHA256: sha256Hex(reportBody), SourceClass: tools.DownloadSourceFastIO,
		}); err == nil {
			t.Errorf("Record accepted %q", rel)
		}
	}
	// A scope that is not a chat's or a job's folder gets no ledger.
	for _, bad := range []string{"", ".", "..", "mcp-runs", "tasks", "shared", "tasks/..", "tasks/" + other + "/x", "../" + other, other + "/sub", "tasks/not-a-uuid"} {
		if s.DownloadLedger(bad) != nil {
			t.Errorf("DownloadLedger(%q) must be nil", bad)
		}
	}

	// Rows written behind the ledger's back, as if the table had been
	// tampered with: every one names a file that exists and matches.
	old := time.Now().Add(-longAgo).Unix()
	insert := func(scope, rel string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO workspace_downloads
			(scope, rel_path, dir, size_bytes, sha256, source_class, source_host, saved_at, last_used_at)
			VALUES ($1, $2, '.', $3, $4, 'fastio', '', $5, $5)`,
			scope, rel, len(reportBody), sha256Hex(reportBody), old); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"../victim.csv", "../../victim.csv", "../" + other + "/victim.csv", abs, "a/../../victim.csv", "../mcp-runs/victim.csv"} {
		insert(scope, rel)
	}
	for _, bad := range []string{"..", ".", "mcp-runs", "tasks", "../" + filepath.Base(base), scope + "/..", "tasks/..", scope + "/../" + other} {
		insert(bad, "victim.csv")
	}
	settleTree(t, base)

	res := sweepDownloads(t, s, root, fastioOnly)
	if res.RemovedFiles != 0 || res.FreedBytes != 0 {
		t.Fatalf("a hostile row removed something: %+v", res)
	}
	for _, v := range victims {
		if !exists(t, v) {
			t.Errorf("%s was removed", v)
		}
	}
	if n, err := s.CountWorkspaceDownloads(context.Background()); err != nil || n != 0 {
		t.Errorf("hostile rows left = %d (%v), want all dropped", n, err)
	}
	_ = f
}

func TestSweepWorkspaceDownloads_AFileSwappedAfterTheHashIsNotRemoved(t *testing.T) {
	// Not parallel: sets the package-level test seam.
	s := newTestStore(t)
	root := t.TempDir()
	f := newDownloadFixture(t, s, root, uuid.NewString())
	p := f.download("report.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
	f.settle()

	beforeDownloadRemove = func(string) {
		// A run moves another file into the name between the hash and the
		// removal. Directory times are put back so only the identity check
		// stands between the new file and the sweep.
		if err := os.Remove(p); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(p, []byte("the agent's own file\n"), 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeDownloadRemove = nil })

	res := sweepDownloads(t, s, root, fastioOnly)
	if res.RemovedFiles != 0 {
		t.Fatalf("%+v", res)
	}
	if got, err := os.ReadFile(p); err != nil || string(got) != "the agent's own file\n" {
		t.Fatalf("the swapped-in file must survive: %q %v", got, err)
	}
}

// A download that reuses a file marks its record used before it looks at the
// file. A sweep that had already picked the row from its scan, and hashed
// the file, must then leave both alone: the tool's result names that file.
func TestSweepWorkspaceDownloads_AFileReusedDuringTheSweepIsKept(t *testing.T) {
	// Not parallel: sets the package-level test seam.
	s := newTestStore(t)
	root := t.TempDir()
	f := newDownloadFixture(t, s, root, TaskDownloadScope(uuid.NewString()))
	p := f.download("report.csv", reportBody, tools.DownloadSourceFastIO, "", longAgo)
	missing := "gone.csv"
	f.record(missing, "gone\n", tools.DownloadSourceFastIO, "", longAgo)
	f.settle()

	beforeDownloadRemove = func(string) {
		names, err := s.DownloadLedger(f.scope).SameContent(context.Background(), ".", sha256Hex(reportBody), int64(len(reportBody)))
		if err != nil || len(names) != 1 || names[0] != "report.csv" {
			t.Errorf("SameContent = %v, %v", names, err)
		}
	}
	t.Cleanup(func() { beforeDownloadRemove = nil })

	res := sweepDownloads(t, s, root, fastioOnly)
	if res.RemovedFiles != 0 || !exists(t, p) || !f.has("report.csv") {
		t.Fatalf("a file a download just reused must stay, with its record: %+v", res)
	}
	// It is no longer old: the next pass has no reason to look at it.
	beforeDownloadRemove = func(string) { t.Error("the reused file was picked up again") }
	if res := sweepDownloads(t, s, root, fastioOnly); res.RemovedFiles != 0 || !exists(t, p) {
		t.Fatalf("%+v", res)
	}
	beforeDownloadRemove = nil

	// The record of a missing file is dropped only while it is still the old
	// record: one written anew in the meantime stays.
	f.record(missing, "gone\n", tools.DownloadSourceFastIO, "", 0)
	if dropped, err := s.forgetExpiring(context.Background(), s.db, expiringDownload{
		scope: f.scope, rel: missing, sha: sha256Hex("gone\n"), size: int64(len("gone\n")),
	}, time.Now().Add(-twoWeeks).Unix()); err != nil || dropped || !f.has(missing) {
		t.Fatalf("a fresh record must not be dropped: %v %v", dropped, err)
	}
}

// One pass empties a directory of everything that may go: the sweep's own
// first removal modifies the directory and must not read as a run at work.
func TestSweepWorkspaceDownloads_ClearsADirectoryInOnePass(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	root := t.TempDir()
	f := newDownloadFixture(t, s, root, TaskDownloadScope(uuid.NewString()))
	names := []string{"a.csv", "b.csv", "c.csv", "d.csv"}
	paths := make([]string, 0, 2*len(names))
	for _, name := range names {
		paths = append(paths, f.download("sources/"+name, name+" body\n", tools.DownloadSourceFastIO, "", longAgo))
		paths = append(paths, f.download(name, name+" top\n", tools.DownloadSourceFastIO, "", longAgo))
	}
	f.settle()
	res := sweepDownloads(t, s, root, fastioOnly)
	if res.RemovedFiles != len(paths) {
		t.Fatalf("removed %d of %d in one pass", res.RemovedFiles, len(paths))
	}
	for _, p := range paths {
		if exists(t, p) {
			t.Errorf("%s left behind", p)
		}
	}
	if n, err := s.CountWorkspaceDownloads(context.Background()); err != nil || n != 0 {
		t.Errorf("rows left = %d (%v)", n, err)
	}
}

func TestSweepWorkspaceDownloads_ForgetsFoldersThatAreGone(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	root := t.TempDir()
	gone := newDownloadFixture(t, s, root, uuid.NewString())
	gone.download("a.csv", "a\n", tools.DownloadSourceURL, "cdn.example.org", day)
	gone.download("b.csv", "b\n", tools.DownloadSourceFastIO, "", day)
	kept := newDownloadFixture(t, s, root, TaskDownloadScope(uuid.NewString()))
	kept.download("c.csv", "c\n", tools.DownloadSourceFastIO, "", day)

	// A root that is not there (an unmounted volume) proves nothing.
	if res := sweepDownloads(t, s, filepath.Join(root, "not-mounted"), fastioOnly); res != (DownloadSweepResult{}) {
		t.Fatalf("%+v", res)
	}
	if n, _ := s.CountWorkspaceDownloads(context.Background()); n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}

	if err := os.RemoveAll(gone.folder); err != nil {
		t.Fatal(err)
	}
	// Runs with the sweep off too: it removes no file.
	res := sweepDownloads(t, s, root, DownloadRetention{})
	if res.ForgottenRecords != 2 || res.RemovedFiles != 0 {
		t.Fatalf("%+v", res)
	}
	if gone.has("a.csv") || gone.has("b.csv") || !kept.has("c.csv") {
		t.Fatal("only the vanished folder's rows go")
	}
}

func TestDownloadLedger_RecordAndLookup(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	scope := uuid.NewString()
	ledger := s.DownloadLedger(scope)
	other := s.DownloadLedger(uuid.NewString())
	sum, size := sha256Hex(reportBody), int64(len(reportBody))

	rec := func(l tools.DownloadLedger, rel, body, class, host string) {
		t.Helper()
		if err := l.Record(ctx, tools.DownloadRecord{RelPath: rel, SizeBytes: int64(len(body)), SHA256: sha256Hex(body), SourceClass: class, SourceHost: host}); err != nil {
			t.Fatal(err)
		}
	}
	rec(ledger, "report__aaaa.csv", reportBody, tools.DownloadSourceURL, "CDN.Example.org")
	rec(ledger, "sources/report__bbbb.csv", reportBody, tools.DownloadSourceURL, "cdn.example.org")
	rec(ledger, "other.csv", "something else\n", tools.DownloadSourceURL, "cdn.example.org")
	rec(other, "report__cccc.csv", reportBody, tools.DownloadSourceURL, "cdn.example.org")

	same := func(l tools.DownloadLedger, dir string, size int64) string {
		t.Helper()
		got, err := l.SameContent(ctx, dir, sum, size)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, ",")
	}
	if got := same(ledger, ".", size); got != "report__aaaa.csv" {
		t.Errorf("top directory: %q", got)
	}
	if got := same(ledger, "sources", size); got != "sources/report__bbbb.csv" {
		t.Errorf("subdirectory: %q", got)
	}
	if got := same(ledger, ".", size+1); got != "" {
		t.Errorf("another size must not match: %q", got)
	}
	if got := same(other, ".", size); got != "report__cccc.csv" {
		t.Errorf("another folder sees only its own rows: %q", got)
	}

	read := func(rel string) (class, host string, saved, used int64) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT source_class, source_host, saved_at, last_used_at FROM workspace_downloads WHERE scope = $1 AND rel_path = $2`,
			scope, rel).Scan(&class, &host, &saved, &used); err != nil {
			t.Fatal(err)
		}
		return
	}
	if class, host, _, _ := read("report__aaaa.csv"); class != tools.DownloadSourceURL || host != "cdn.example.org" {
		t.Errorf("host is stored lower-case: %s %s", class, host)
	}
	// Used again a month later: the first saved time stays, the last use
	// moves, and a plain URL does not overwrite the first source.
	old := time.Now().Add(-longAgo).Unix()
	if _, err := s.db.Exec(`UPDATE workspace_downloads SET saved_at = $1, last_used_at = $1 WHERE scope = $2`, old, scope); err != nil {
		t.Fatal(err)
	}
	rec(ledger, "report__aaaa.csv", reportBody, tools.DownloadSourceURL, "mirror.example.net")
	if class, host, saved, used := read("report__aaaa.csv"); class != tools.DownloadSourceURL || host != "cdn.example.org" || saved != old || used <= old {
		t.Errorf("re-use: %s %s saved=%d used=%d (old=%d)", class, host, saved, used, old)
	}
	// The same bytes through a Fast.io handle: now known to be in Fast.io.
	rec(ledger, "report__aaaa.csv", reportBody, tools.DownloadSourceFastIO, "")
	if class, host, saved, _ := read("report__aaaa.csv"); class != tools.DownloadSourceFastIO || host != "" || saved != old {
		t.Errorf("fast.io upgrade: %s %q saved=%d", class, host, saved)
	}
	// And it stays Fast.io when a plain URL serves the same bytes later.
	rec(ledger, "report__aaaa.csv", reportBody, tools.DownloadSourceURL, "cdn.example.org")
	if class, _, _, _ := read("report__aaaa.csv"); class != tools.DownloadSourceFastIO {
		t.Errorf("class after a later plain URL = %s", class)
	}
	// Different content under the same name is a new download altogether.
	rec(ledger, "report__aaaa.csv", "new body\n", tools.DownloadSourceURL, "cdn.example.org")
	if class, host, saved, _ := read("report__aaaa.csv"); class != tools.DownloadSourceURL || host != "cdn.example.org" || saved == old {
		t.Errorf("new content: %s %s saved=%d", class, host, saved)
	}

	if err := ledger.Forget(ctx, "sources/report__bbbb.csv"); err != nil {
		t.Fatal(err)
	}
	if got := same(ledger, "sources", size); got != "" {
		t.Errorf("forgotten row still listed: %q", got)
	}
	for _, bad := range []tools.DownloadRecord{
		{RelPath: "x.csv", SizeBytes: -1, SHA256: sum, SourceClass: tools.DownloadSourceURL},
		{RelPath: "x.csv", SizeBytes: 1, SHA256: "abc", SourceClass: tools.DownloadSourceURL},
		{RelPath: "x.csv", SizeBytes: 1, SHA256: strings.ToUpper(sum), SourceClass: tools.DownloadSourceURL},
		{RelPath: "x.csv", SizeBytes: 1, SHA256: sum, SourceClass: "anything"},
	} {
		if err := ledger.Record(ctx, bad); err == nil {
			t.Errorf("Record accepted %+v", bad)
		}
	}
}

func TestDownloadHostMatches(t *testing.T) {
	t.Parallel()
	patterns := []string{"archive.example.com", "*.reports.example.com"}
	for host, want := range map[string]bool{
		"archive.example.com":        true,
		"ARCHIVE.example.com":        true,
		"eu.reports.example.com":     true,
		"a.b.reports.example.com":    true,
		"reports.example.com":        false,
		"evilreports.example.com":    false,
		"archive.example.com.evil":   false,
		"notarchive.example.com":     false,
		"sub.archive.example.com":    false,
		"":                           false,
		"example.com":                false,
		"x.reports.example.com.evil": false,
	} {
		if got := DownloadHostMatches(patterns, host); got != want {
			t.Errorf("DownloadHostMatches(%q) = %v, want %v", host, got, want)
		}
	}
	if DownloadHostMatches(nil, "archive.example.com") || DownloadHostMatches([]string{"*", "*.", ""}, "archive.example.com") {
		t.Error("no pattern, or a bare wildcard, must match nothing")
	}
	if (DownloadRetention{RefetchableHosts: []string{"archive.example.com"}}).refetchable("something-new", "archive.example.com") {
		t.Error("an unknown source class is never re-fetchable")
	}
}
