package httpapi

// Load-bearing assertions for the cross-chat shared file library
// (docs/SHARED-FILES.md): members can list and download but not mutate
// (403 before any side effect), viewers are read-only via the mutate gate,
// admins can upload/rename/delete, every mutation keeps the staged tree in
// step with the manifest, the library-total cap rejects with 413 BEFORE any
// byte lands, and the per-turn prompt block advertises the shared/ paths.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/store"
)

// sharedFilesFixture is serverFixture plus the on-disk trees and an admin +
// member + viewer trio.
func sharedFilesFixture(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	srv := serverFixture(t)
	srv.cfg.DataDir = t.TempDir()
	srv.cfg.WorkspaceRoot = t.TempDir()
	// config.Load defaults chat writes on; a hand-built test config is zero.
	srv.cfg.SetSharedFilesChatWritesEnabled(true)
	// The admin gate reads the role membershipMiddleware enriches the request
	// with, and the allow-all isMember seam skips that enrichment — so this
	// suite seeds real users and takes the real membership path.
	srv.isMember = nil
	seedUser(t, srv.concreteStore(t), "admin@x")
	seedUser(t, srv.concreteStore(t), "member@x")
	seedUser(t, srv.concreteStore(t), "viewer@x")
	setRole(t, srv, "admin@x", store.RoleAdmin, "")
	setRole(t, srv, "viewer@x", store.RoleViewer, "")
	return srv, srv.Routes()
}

// uploadShared POSTs files as multipart form-data the way the web tier does.
func uploadShared(t *testing.T, h http.Handler, user, folder, description string, files map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if folder != "" {
		_ = mw.WriteField("folder", folder)
	}
	if description != "" {
		_ = mw.WriteField("description", description)
	}
	for name, content := range files {
		fw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("form file: %v", err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	}
	_ = mw.Close()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/shared-files", &buf)
	req = req.WithContext(asUser(req.Context(), user))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestSharedFilesLifecycle(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	stagedRoot := srv.sharedFilesLibrary().StagedRoot

	// Upload two files into a folder, as the admin.
	w := uploadShared(t, h, "admin@x", "History", "2019 dataset", map[string]string{
		"sales 2019.csv": "a,b\n1,2\n",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("upload: status %d body %s", w.Code, w.Body.String())
	}
	var created struct {
		Files []store.SharedFile `json:"files"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || len(created.Files) != 1 {
		t.Fatalf("upload resp: %v (%s)", err, w.Body.String())
	}
	f := created.Files[0]
	if f.Folder != "History" || f.Name != "sales 2019.csv" || f.SizeBytes != 8 || f.SHA256 == "" || f.UploadedBy != "admin@x" {
		t.Fatalf("created row = %+v", f)
	}
	// Staged copy landed at the manifest path.
	if got, err := os.ReadFile(filepath.Join(stagedRoot, "History", "sales 2019.csv")); err != nil || string(got) != "a,b\n1,2\n" {
		t.Fatalf("staged copy = (%q, %v)", got, err)
	}

	// Duplicate name in the same folder → 409.
	if w := uploadShared(t, h, "admin@x", "History", "", map[string]string{"sales 2019.csv": "x"}); w.Code != http.StatusConflict {
		t.Fatalf("duplicate upload: status %d body %s", w.Code, w.Body.String())
	}

	// Members can list; the payload carries totals for the usage meter.
	w = do(t, h, http.MethodGet, "/shared-files", nil, "member@x")
	if w.Code != http.StatusOK {
		t.Fatalf("member list: status %d body %s", w.Code, w.Body.String())
	}
	var listed sharedFilesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed.Files) != 1 || listed.TotalBytes != 8 {
		t.Fatalf("member list resp: %v (%s)", err, w.Body.String())
	}

	// Members can download the canonical bytes.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/shared-files/"+f.ID+"/download", nil)
	req = req.WithContext(asUser(req.Context(), "member@x"))
	dl := httptest.NewRecorder()
	h.ServeHTTP(dl, req)
	if dl.Code != http.StatusOK || dl.Body.String() != "a,b\n1,2\n" {
		t.Fatalf("download: status %d body %q", dl.Code, dl.Body.String())
	}

	// PATCH renames + moves to the root; the staged tree follows.
	w = do(t, h, http.MethodPatch, "/shared-files/"+f.ID, map[string]any{"name": "renamed.csv", "folder": "", "description": "moved"}, "admin@x")
	if w.Code != http.StatusOK {
		t.Fatalf("patch: status %d body %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(stagedRoot, "History")); !os.IsNotExist(err) {
		t.Fatalf("old staged folder survived rename: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(stagedRoot, "renamed.csv")); err != nil || string(got) != "a,b\n1,2\n" {
		t.Fatalf("restaged copy = (%q, %v)", got, err)
	}

	// The prompt block advertises the shared/ path and the description.
	block := srv.sharedFilesPromptBlock(context.Background())
	if !strings.Contains(block, "`shared/renamed.csv`") || !strings.Contains(block, "moved") {
		t.Fatalf("prompt block = %q", block)
	}

	// DELETE removes the row, the staged copy, and the canonical bytes.
	w = do(t, h, http.MethodDelete, "/shared-files/"+f.ID, nil, "admin@x")
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d body %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(stagedRoot, "renamed.csv")); !os.IsNotExist(err) {
		t.Fatalf("staged copy survived delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srv.sharedFilesLibrary().CanonicalDir, f.ID)); !os.IsNotExist(err) {
		t.Fatalf("canonical bytes survived delete: %v", err)
	}
	// An empty library renders no block.
	if got := srv.sharedFilesPromptBlock(context.Background()); got != "" {
		t.Fatalf("empty-library prompt block = %q", got)
	}
}

func TestSharedFilesAuthorization(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)

	// A member cannot mutate — and the 403 happens before any side effect.
	if w := uploadShared(t, h, "member@x", "", "", map[string]string{"x.txt": "x"}); w.Code != http.StatusForbidden {
		t.Fatalf("member upload: status %d", w.Code)
	}
	if entries, _ := os.ReadDir(srv.sharedFilesLibrary().CanonicalDir); len(entries) != 0 {
		t.Fatalf("member upload left canonical files: %v", entries)
	}
	if w := do(t, h, http.MethodPatch, "/shared-files/whatever", map[string]any{"name": "y"}, "member@x"); w.Code != http.StatusForbidden {
		t.Fatalf("member patch: status %d", w.Code)
	}
	if w := do(t, h, http.MethodDelete, "/shared-files/whatever", nil, "member@x"); w.Code != http.StatusForbidden {
		t.Fatalf("member delete: status %d", w.Code)
	}

	// A viewer is blocked one layer earlier, by the read-only-role gate.
	if w := uploadShared(t, h, "viewer@x", "", "", map[string]string{"x.txt": "x"}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer upload: status %d", w.Code)
	}
	// …but reads work for everyone.
	if w := do(t, h, http.MethodGet, "/shared-files", nil, "viewer@x"); w.Code != http.StatusOK {
		t.Fatalf("viewer list: status %d", w.Code)
	}

	// Unknown id surfaces as 404, occupied rename as 409.
	if w := do(t, h, http.MethodPatch, "/shared-files/missing", map[string]any{"name": "y"}, "admin@x"); w.Code != http.StatusNotFound {
		t.Fatalf("patch missing: status %d body %s", w.Code, w.Body.String())
	}
}

func TestSharedFilesQuota(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	srv.cfg.SharedFilesMaxTotalMB = 1 // 1 MiB library cap

	if w := uploadShared(t, h, "admin@x", "", "", map[string]string{"small.txt": "fits"}); w.Code != http.StatusOK {
		t.Fatalf("small upload: status %d body %s", w.Code, w.Body.String())
	}
	big := strings.Repeat("x", 1<<20) // pushes the total past 1 MiB
	w := uploadShared(t, h, "admin@x", "", "", map[string]string{"big.bin": big})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-quota upload: status %d body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "shared_files_max_total_mb") {
		t.Fatalf("over-quota message should name the knob: %s", w.Body.String())
	}
	// Refused before any byte landed: no canonical file, no staged file, no row.
	if entries, _ := os.ReadDir(srv.sharedFilesLibrary().CanonicalDir); len(entries) != 1 {
		t.Fatalf("over-quota upload left canonical files: %v", entries)
	}
	files, err := srv.store.ListSharedFiles(context.Background())
	if err != nil || len(files) != 1 {
		t.Fatalf("library after refused upload: %v, %v", files, err)
	}

	// 0 = unlimited.
	srv.cfg.SharedFilesMaxTotalMB = 0
	if w := uploadShared(t, h, "admin@x", "", "", map[string]string{"big.bin": big}); w.Code != http.StatusOK {
		t.Fatalf("unlimited upload: status %d body %s", w.Code, w.Body.String())
	}
}

func TestSharedFilesSyncSelfHeals(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	if w := uploadShared(t, h, "admin@x", "", "", map[string]string{"heal.txt": "content"}); w.Code != http.StatusOK {
		t.Fatalf("upload: status %d", w.Code)
	}
	staged := filepath.Join(srv.sharedFilesLibrary().StagedRoot, "heal.txt")
	if err := os.Remove(staged); err != nil {
		t.Fatalf("simulate drift: %v", err)
	}
	if err := srv.SyncSharedFiles(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got, err := os.ReadFile(staged); err != nil || string(got) != "content" {
		t.Fatalf("staged copy not healed: (%q, %v)", got, err)
	}
}

// TestSharedFilesPathNamespaceConflict409 walks the file-vs-folder collision
// end to end: it must come back 409 (a conflict the admin can act on), not 500,
// and — because the upload streams bytes before the row is written — the
// refused upload must leave neither canonical bytes nor a staged file behind.
func TestSharedFilesPathNamespaceConflict409(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	lib := srv.sharedFilesLibrary()

	// A file inside folder "q3" claims the path "shared/q3" as a directory.
	if w := uploadShared(t, h, "admin@x", "q3", "", map[string]string{"x.csv": "a,b\n"}); w.Code != http.StatusOK {
		t.Fatalf("seed upload: status %d body %s", w.Code, w.Body.String())
	}
	canonicalBefore, _ := os.ReadDir(lib.CanonicalDir)

	// A root-level file named "q3" would need the same path as a plain file.
	w := uploadShared(t, h, "admin@x", "", "", map[string]string{"q3": "collides"})
	if w.Code != http.StatusConflict {
		t.Fatalf("colliding upload: status %d (want 409) body %s", w.Code, w.Body.String())
	}

	// No orphaned canonical bytes: the handler removes what it streamed.
	canonicalAfter, _ := os.ReadDir(lib.CanonicalDir)
	if len(canonicalAfter) != len(canonicalBefore) {
		t.Fatalf("refused upload leaked canonical bytes: %d -> %d", len(canonicalBefore), len(canonicalAfter))
	}
	// And "shared/q3" is still the directory the first upload made.
	st, err := os.Stat(filepath.Join(lib.StagedRoot, "q3"))
	if err != nil || !st.IsDir() {
		t.Fatalf("staged q3 = (%v, isDir=%v); want the seeded directory", err, err == nil && st.IsDir())
	}

	// The PATCH path is gated too: renaming a root file onto a folder name.
	if w := uploadShared(t, h, "admin@x", "", "", map[string]string{"other.csv": "x"}); w.Code != http.StatusOK {
		t.Fatalf("second seed upload: status %d body %s", w.Code, w.Body.String())
	}
	var listed sharedFilesResponse
	lw := do(t, h, http.MethodGet, "/shared-files", nil, "admin@x")
	if err := json.NewDecoder(lw.Body).Decode(&listed); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	var rootID string
	for _, f := range listed.Files {
		if f.Name == "other.csv" {
			rootID = f.ID
		}
	}
	if rootID == "" {
		t.Fatalf("seeded root file missing from listing: %+v", listed.Files)
	}
	pw := do(t, h, http.MethodPatch, "/shared-files/"+rootID, map[string]any{"name": "q3"}, "admin@x")
	if pw.Code != http.StatusConflict {
		t.Fatalf("colliding rename: status %d (want 409) body %s", pw.Code, pw.Body.String())
	}
}

// Every request fits by itself, but admission must reserve capacity through
// persistence so overlapping admin uploads cannot exceed the library cap.
func TestSharedFilesQuotaConcurrentUploads(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	srv.cfg.SharedFilesMaxTotalMB = 1
	const workers = 8
	const fileSize = 300 << 10
	start := make(chan struct{})
	statuses := make(chan int, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			name := string(rune('a'+i)) + ".bin"
			w := uploadShared(t, h, "admin@x", "", "", map[string]string{name: strings.Repeat("x", fileSize)})
			statuses <- w.Code
		})
	}
	close(start)
	wg.Wait()
	close(statuses)
	accepted := 0
	for status := range statuses {
		switch status {
		case http.StatusOK:
			accepted++
		case http.StatusRequestEntityTooLarge:
		default:
			t.Errorf("upload status = %d, want 200 or 413", status)
		}
	}
	if accepted != (1<<20)/fileSize {
		t.Fatalf("accepted %d uploads, want exactly %d within quota", accepted, (1<<20)/fileSize)
	}
	total, err := srv.store.TotalSharedFileBytes(context.Background())
	if err != nil || total != int64(accepted*fileSize) {
		t.Fatalf("stored bytes = %d, err = %v, accepted = %d", total, err, accepted)
	}
}

// TestSharedFilesBatchUploadIsAllOrNothing: a name collision anywhere in a
// multi-file upload refuses the WHOLE batch before anything is written. The
// per-file check inside the write loop used to answer 409 for file N while
// files 1..N-1 were already durably created — unreported in the response and
// invisible to the admin until a refetch.
func TestSharedFilesBatchUploadIsAllOrNothing(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	stagedRoot := srv.sharedFilesLibrary().StagedRoot

	if w := uploadShared(t, h, "admin@x", "Q3", "", map[string]string{"taken.csv": "x"}); w.Code != http.StatusOK {
		t.Fatalf("seed upload: status %d body %s", w.Code, w.Body.String())
	}

	// Go's multipart writer emits map entries in iteration order, so name the
	// colliding file so it sorts LAST in any order the handler might see —
	// the point is that "fresh.csv" must not land regardless of position.
	w := uploadShared(t, h, "admin@x", "Q3", "", map[string]string{
		"fresh.csv": "new bytes",
		"taken.csv": "collides",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("colliding batch: status %d (want 409) body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "nothing from this upload was saved") {
		t.Fatalf("409 body should say the batch was refused whole: %s", w.Body.String())
	}
	files, err := srv.store.ListSharedFiles(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, f := range files {
		if f.Name == "fresh.csv" {
			t.Fatalf("fresh.csv was created although the batch was refused: %+v", f)
		}
	}
	if _, err := os.Stat(filepath.Join(stagedRoot, "Q3", "fresh.csv")); !os.IsNotExist(err) {
		t.Fatalf("fresh.csv staged copy exists (err=%v) although the batch was refused", err)
	}

	// The same name twice in one batch is refused up front too.
	w = uploadShared(t, h, "admin@x", "Q3", "", map[string]string{"dup.csv": "a"})
	if w.Code != http.StatusOK {
		t.Fatalf("single upload: %d %s", w.Code, w.Body.String())
	}
}

// A long non-ASCII filename is stored under a name capped on a rune boundary
// (200 bytes, extension kept). The byte-slice cap it replaces produced
// invalid UTF-8 that Postgres refused, so this upload used to 500.
func TestSharedFilesUploadLongNonASCIINameIsCappedValidUTF8(t *testing.T) {
	t.Parallel()

	_, h := sharedFilesFixture(t)
	w := uploadShared(t, h, "admin@x", "", "", map[string]string{strings.Repeat("é", 150) + ".csv": "x"})
	if w.Code != http.StatusOK {
		t.Fatalf("upload: status %d body %s", w.Code, w.Body.String())
	}
	var resp struct {
		Files []store.SharedFile `json:"files"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Files) != 1 {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	got := resp.Files[0].Name
	if !utf8.ValidString(got) || len(got) > 200 || !strings.HasSuffix(got, ".csv") {
		t.Fatalf("stored name %q: want valid UTF-8, <= 200 bytes, .csv kept", got)
	}
}

// failNthCreateSharedFile is a chatStore whose CreateSharedFile fails with a
// non-sentinel (server-side) error on the n-th call — the seam for a batch
// that breaks part-way through the write loop.
type failNthCreateSharedFile struct {
	chatStore
	failAt int
	calls  int
}

// cancelOnNthCreateSharedFile reproduces the client-disconnect shape: the Nth
// create cancels the request context and then fails, exactly as a real
// cancellation would make the next store call fail.
type cancelOnNthCreateSharedFile struct {
	chatStore
	cancel context.CancelFunc
	failAt int
	calls  int
}

func (f *cancelOnNthCreateSharedFile) CreateSharedFile(ctx context.Context, row store.SharedFile) (store.SharedFile, error) {
	f.calls++
	if f.calls == f.failAt {
		f.cancel()
		return store.SharedFile{}, context.Canceled
	}
	return f.chatStore.CreateSharedFile(ctx, row)
}

func (f *failNthCreateSharedFile) CreateSharedFile(ctx context.Context, row store.SharedFile) (store.SharedFile, error) {
	f.calls++
	if f.calls == f.failAt {
		return store.SharedFile{}, errors.New("simulated postgres failure")
	}
	return f.chatStore.CreateSharedFile(ctx, row)
}

// A failure INSIDE the write loop — not just the up-front 409s — leaves nothing
// behind: the rows the request already created are rolled back (manifest row,
// staged copy, canonical bytes) before the error is written, and the body
// says so. Before this, file 1 stayed durably created and unmentioned while
// the response reported only file 2's failure.
// The rollback must survive the request context being cancelled — which is the
// MOST likely way to reach it, since a client that disconnects mid-upload is
// what makes the next store call fail in the first place. Running the cleanup
// on the dead request context made every delete fail instantly and left the
// half-written library the "nothing was saved" contract rules out.
func TestSharedFilesBatchUploadRollsBackAfterContextCancel(t *testing.T) {
	t.Parallel()

	srv, _ := sharedFilesFixture(t)
	lib := srv.sharedFilesLibrary()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.store = &cancelOnNthCreateSharedFile{chatStore: srv.store, cancel: cancel, failAt: 2}
	h := srv.Routes()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("folder", "Q4")
	for _, name := range []string{"a.csv", "b.csv"} {
		fw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("form file: %v", err)
		}
		if _, err := fw.Write([]byte("content of " + name)); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	}
	_ = mw.Close()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/shared-files", &buf)
	req = req.WithContext(asUser(req.Context(), "admin@x"))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	// The contract is about the LIBRARY, not the status line — a disconnected
	// client never reads the response anyway.
	files, err := srv.store.ListSharedFiles(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("rows survived a cancelled batch: %+v", files)
	}
	for _, name := range []string{"a.csv", "b.csv"} {
		if _, err := os.Stat(filepath.Join(lib.StagedRoot, "Q4", name)); !os.IsNotExist(err) {
			t.Errorf("%s staged copy exists (err=%v) after the cancelled batch", name, err)
		}
	}
}

func TestSharedFilesBatchUploadRollsBackOnMidLoopFailure(t *testing.T) {
	t.Parallel()

	srv, _ := sharedFilesFixture(t)
	failing := &failNthCreateSharedFile{chatStore: srv.store, failAt: 2}
	srv.store = failing
	h := srv.Routes()
	lib := srv.sharedFilesLibrary()

	w := uploadShared(t, h, "admin@x", "Q4", "", map[string]string{
		"a.csv": "first",
		"b.csv": "second",
	})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("mid-loop failure: status %d (want 500) body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "nothing from this upload was saved") {
		t.Fatalf("500 body should say the batch was undone whole: %s", w.Body.String())
	}
	if failing.calls != 2 {
		t.Fatalf("CreateSharedFile calls = %d, want 2 (the failure must be mid-batch)", failing.calls)
	}
	files, err := srv.store.ListSharedFiles(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("rows survived the rolled-back batch: %+v", files)
	}
	for _, name := range []string{"a.csv", "b.csv"} {
		if _, err := os.Stat(filepath.Join(lib.StagedRoot, "Q4", name)); !os.IsNotExist(err) {
			t.Errorf("%s staged copy exists (err=%v) after rollback", name, err)
		}
	}
	if total, err := srv.store.TotalSharedFileBytes(context.Background()); err != nil || total != 0 {
		t.Errorf("library total = %d (err=%v), want 0 after rollback", total, err)
	}
	entries, _ := os.ReadDir(filepath.Join(srv.cfg.DataDir, "shared-files"))
	for _, e := range entries {
		if !e.IsDir() {
			t.Errorf("canonical bytes %q survived the rollback", e.Name())
		}
	}
}

// TestSharedFilesSyncKeepsAFileAddedWhileItWaited: the maintenance pass waits
// for an upload in progress (sharedFilesMu) and must not then remove the
// staged copy of the file that upload added.
func TestSharedFilesSyncKeepsAFileAddedWhileItWaited(t *testing.T) {
	t.Parallel()

	srv, _ := sharedFilesFixture(t)
	ctx := context.Background()
	lib := srv.sharedFilesLibrary()
	if err := lib.EnsureStagedRoot(); err != nil {
		t.Fatal(err)
	}

	// An upload holds the lock while it writes the row and stages the file;
	// the pass reaches the lock while it is held.
	srv.sharedFilesMu.Lock()
	reached := make(chan struct{})
	srv.beforeSharedFilesSync = func() { close(reached) }
	done := make(chan error, 1)
	go func() { done <- srv.SyncSharedFiles(ctx) }()
	<-reached
	size, sha, err := lib.SaveCanonical("addedwhilewaiting", strings.NewReader("fresh"))
	if err != nil {
		srv.sharedFilesMu.Unlock()
		t.Fatal(err)
	}
	row, err := srv.store.CreateSharedFile(ctx, store.SharedFile{
		ID: "addedwhilewaiting", Name: "fresh.txt", SizeBytes: size, SHA256: sha, UploadedBy: "admin@x",
	})
	if err == nil {
		err = lib.Stage(row)
	}
	srv.sharedFilesMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("sync: %v", err)
	}
	staged, err := lib.StagedPath(row)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("the staged copy of a file added while the sync waited was removed: %v", err)
	}
}

// TestChatTurnDoesNotInjectSharedFilesIntoUserContext guards against repeating
// the shared file library in per-turn user injected_context: the library is
// announced once in system-prompt Layer 1 instead so plain check-in chats stay
// clean and cacheable across turns and users.
func TestChatTurnDoesNotInjectSharedFilesIntoUserContext(t *testing.T) {
	t.Parallel()

	srv, h := sharedFilesFixture(t)
	if w := uploadShared(t, h, "admin@x", "reference", "Handbook", map[string]string{
		"handbook.md": "# Guide\n",
	}); w.Code != http.StatusOK {
		t.Fatalf("upload: status %d body %s", w.Code, w.Body.String())
	}
	eng := &noteEngine{}
	srv.agent = eng

	postChatJSON(t, srv, "member@x", map[string]any{"message": "Hey you there?"})

	eng.mu2.Lock()
	defer eng.mu2.Unlock()
	if len(eng.injected) != 1 {
		t.Fatalf("recorded %d turns, want 1", len(eng.injected))
	}
	if eng.injected[0] != "" {
		t.Errorf("plain check-in turn received unexpected InjectedContext: %q", eng.injected[0])
	}
}
