package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/config"

	"github.com/ElcanoTek/fleet/internal/tools"
)

func TestSplitAttachmentsByKind(t *testing.T) {
	t.Parallel()

	atts := []chatAttachment{
		{Name: "a.png", Path: "/uploads/a.png", Size: 100, MIME: "image/png"},
		{Name: "b.jpg", Path: "/uploads/b.jpg", Size: 100, MIME: ""}, // ext fallback
		{Name: "c.csv", Path: "/uploads/c.csv", Size: 50, MIME: "text/csv"},
		{Name: "d.svg", Path: "/uploads/d.svg", Size: 50, MIME: "image/svg+xml"}, // SVG excluded
	}
	images, others := splitAttachmentsByKind(atts)
	if len(images) != 2 {
		t.Fatalf("expected 2 images, got %d (%+v)", len(images), images)
	}
	if images[0].Name != "a.png" || images[1].Name != "b.jpg" {
		t.Errorf("unexpected image order: %+v", images)
	}
	if images[1].MIME != "image/jpeg" {
		t.Errorf("ext-fallback MIME not applied: %+v", images[1])
	}
	if len(others) != 2 {
		t.Errorf("expected 2 others (csv + svg), got %d", len(others))
	}
}

func TestToAgentImageAttachments(t *testing.T) {
	t.Parallel()

	in := []chatAttachment{
		{Name: "x.png", Path: "/p/x.png", Size: 1, MIME: "image/png"},
		{Name: "y.JPG", Path: "/p/y.JPG", Size: 1, MIME: ""},
	}
	out := toAgentImageAttachments(in)
	if len(out) != 2 {
		t.Fatalf("got %d", len(out))
	}
	if out[0].MediaType != "image/png" {
		t.Errorf("[0] media = %q", out[0].MediaType)
	}
	if out[1].MediaType != "image/jpeg" {
		t.Errorf("[1] media = %q (extension fallback)", out[1].MediaType)
	}
}

// TestValidateAttachments_ConfinesToUploadsRoot pins that validateAttachments
// only accepts regular files that live under THE CALLER'S uploads subtree
// (<EmailAttachmentDir>/uploads/<user>): an absolute path or a ".." escape
// pointing outside it is dropped, so a hostile client can't smuggle a host
// file (e.g. a secret) into a turn's attachment set. This is the confinement
// the filepath.Rel + filepath.IsLocal gate enforces.
func TestValidateAttachments_ConfinesToUploadsRoot(t *testing.T) {
	t.Parallel()

	const owner = "alice@example.com"
	base := t.TempDir()
	uploads := filepath.Join(userUploadsRoot(base, owner), "tok")
	if err := os.MkdirAll(uploads, 0o755); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(uploads, "chart.png")
	if err := os.WriteFile(good, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A secret OUTSIDE the uploads root that a traversal / absolute path targets.
	secret := filepath.Join(base, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Server{cfg: &config.Config{EmailAttachmentDir: base}}

	got := s.validateAttachments(context.Background(), owner, []chatAttachment{
		{Name: "chart.png", Path: good},                                            // legit, under the caller's uploads root
		{Name: "escape", Path: secret},                                             // absolute, outside uploads root
		{Name: "traverse", Path: filepath.Join(uploads, "..", "..", "secret.txt")}, // ".." escape
	})

	if len(got) != 1 {
		t.Fatalf("want exactly 1 accepted attachment (the confined file), got %d: %#v", len(got), got)
	}
	if filepath.Clean(got[0].Path) != filepath.Clean(good) {
		t.Errorf("accepted path = %q; want the confined file %q", got[0].Path, good)
	}
}

// TestValidateAttachments_RefusesAnotherUsersUpload is the host-side half of
// ADR-0058's answer to "any user who learns a path can read any upload".
//
// Learning the path is the easy part — before migration 056 it sat inside the
// user message text, so it rode along into every export and every branched
// transcript. What must not follow is a read: naming another user's upload in
// your OWN /chat request has to be a rejection, both for the sandbox (the
// entry would otherwise be staged into your conversation) and for vision input
// (agent.loadImageAttachments reads a validated path host-side with no further
// ownership check — its documented caller contract).
func TestValidateAttachments_RefusesAnotherUsersUpload(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	const owner, other = "alice@example.com", "bob@example.com"

	ownerDir := filepath.Join(userUploadsRoot(base, owner), "fq6xyz")
	if err := os.MkdirAll(ownerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ownersFile := filepath.Join(ownerDir, "fleet-team-share-test.csv")
	if err := os.WriteFile(ownersFile, []byte("row,MARKER-ZEBRA-7741\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ownersImage := filepath.Join(ownerDir, "private.png")
	if err := os.WriteFile(ownersImage, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Server{cfg: &config.Config{EmailAttachmentDir: base}}

	// Bob knows both paths exactly and claims them as his attachments.
	if got := s.validateAttachments(context.Background(), other, []chatAttachment{
		{Name: "fleet-team-share-test.csv", Path: ownersFile},
		{Name: "private.png", Path: ownersImage, MIME: "image/png"},
	}); len(got) != 0 {
		t.Fatalf("another user's uploads were accepted: %#v", got)
	}
	// The owner still reaches her own files (the gate is ownership, not a ban).
	if got := s.validateAttachments(context.Background(), owner, []chatAttachment{{Name: "c.csv", Path: ownersFile}}); len(got) != 1 {
		t.Fatalf("owner's own upload was rejected: %#v", got)
	}
	// The flat pre-ADR-0058 layout validates for nobody — it carries no
	// ownership, so it cannot be attributed to a caller.
	legacy := filepath.Join(base, "uploads", "tok", "legacy.csv")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{owner, other} {
		if got := s.validateAttachments(context.Background(), who, []chatAttachment{{Name: "legacy.csv", Path: legacy}}); len(got) != 0 {
			t.Errorf("legacy flat upload accepted for %s: %#v", who, got)
		}
	}
}

// TestPostAttachments_ScopesPathsPerUser: two callers uploading the same
// filename land in disjoint subtrees, and neither can validate the other's
// path. The segment is derived from the authenticated identity, so it is not
// something a request body can choose.
func TestPostAttachments_ScopesPathsPerUser(t *testing.T) {
	t.Parallel()

	s := attachmentServerFixture(t, 1<<20)
	const alice, bob = "alice@example.com", "bob@example.com"

	upload := func(user string) uploadedAttachment {
		t.Helper()
		body, ct := multipartBody(t, map[string][]byte{"report.csv": []byte("a,b\n1,2\n")})
		req := httptest.NewRequestWithContext(
			asUser(context.Background(), user),
			http.MethodPost, "/attachments", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		s.postAttachments(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Attachments []uploadedAttachment `json:"attachments"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Attachments) != 1 {
			t.Fatalf("attachments = %d, want 1", len(resp.Attachments))
		}
		return resp.Attachments[0]
	}

	aliceFile, bobFile := upload(alice), upload(bob)
	if aliceFile.Path == bobFile.Path {
		t.Fatalf("both users got the same path %q", aliceFile.Path)
	}
	for user, root := range map[string]string{alice: userUploadsRoot(s.cfg.EmailAttachmentDir, alice), bob: userUploadsRoot(s.cfg.EmailAttachmentDir, bob)} {
		path := aliceFile.Path
		if user == bob {
			path = bobFile.Path
		}
		if !strings.HasPrefix(filepath.FromSlash(path), filepath.Clean(root)+string(filepath.Separator)) {
			t.Errorf("%s uploaded to %q, want it under %q", user, path, root)
		}
	}
	// Cross-claims are refused in both directions.
	if got := s.validateAttachments(context.Background(), bob, []chatAttachment{{Name: "report.csv", Path: aliceFile.Path}}); len(got) != 0 {
		t.Errorf("bob validated alice's upload: %#v", got)
	}
	if got := s.validateAttachments(context.Background(), alice, []chatAttachment{{Name: "report.csv", Path: bobFile.Path}}); len(got) != 0 {
		t.Errorf("alice validated bob's upload: %#v", got)
	}
}

// TestStagedAttachmentsAreScopedPerConversation: the staged copy the agent
// actually reads lands under the SENDING conversation's workspace, so one
// chat's turn is never handed a path in another chat's directory — and a
// conversation cannot pull in another conversation's staged copy by naming it,
// because a workspace path is not under any uploads root.
func TestStagedAttachmentsAreScopedPerConversation(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	base := t.TempDir()
	const owner = "alice@example.com"
	uploads := userUploadsRoot(base, owner)
	src := filepath.Join(uploads, "tok", "spend.csv")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("row,MARKER-ZEBRA-7741\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stagedA := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-a",
		[]chatAttachment{{Name: "spend.csv", Path: src, Size: 22}})
	wantA := filepath.Join(tools.WorkspaceDirForConversation("conv-a"), "attachments",
		uploadSlug(uploads, src), "spend.csv")
	if len(stagedA) != 1 || filepath.Clean(stagedA[0].Path) != filepath.Clean(wantA) {
		t.Fatalf("staged = %#v, want the copy at %q", stagedA, wantA)
	}

	// conv-b never receives conv-a's path from the server; if a client claims
	// it anyway, validation refuses it — a workspace path is under no uploads
	// root, so it cannot be re-staged into another conversation.
	s := &Server{cfg: &config.Config{EmailAttachmentDir: base}}
	if got := s.validateAttachments(context.Background(), owner, []chatAttachment{{Name: "spend.csv", Path: stagedA[0].Path}}); len(got) != 0 {
		t.Errorf("a staged workspace path validated as an attachment: %#v", got)
	}
	convB := filepath.Join(tools.WorkspaceDirForConversation("conv-b"), "attachments")
	if entries, _ := os.ReadDir(convB); len(entries) != 0 {
		t.Errorf("conv-b's attachments dir is not empty: %v", entries)
	}
}

func TestAppendAttachmentsBlock_ImagesAndOthers(t *testing.T) {
	t.Parallel()

	images := []chatAttachment{{Name: "shot.png", Size: 100}}
	others := []chatAttachment{{Name: "data.csv", Path: "/uploads/abc/data.csv", Size: 1024}}
	got := appendAttachmentsBlock("hi", images, others)
	if !strings.Contains(got, "User attached images") {
		t.Errorf("missing image header in:\n%s", got)
	}
	if !strings.Contains(got, "vision input") {
		t.Errorf("missing vision-input note in:\n%s", got)
	}
	if !strings.Contains(got, "do NOT call view_file") {
		t.Errorf("missing view_file warning in:\n%s", got)
	}
	if !strings.Contains(got, "User attached files") {
		t.Errorf("missing files header for non-image attachments in:\n%s", got)
	}
	if !strings.Contains(got, "/uploads/abc/data.csv") {
		t.Errorf("non-image attachment path missing in:\n%s", got)
	}
}

func TestAppendAttachmentsBlock_NoAttachmentsIsNoOp(t *testing.T) {
	t.Parallel()

	got := appendAttachmentsBlock("hello", nil, nil)
	if got != "hello" {
		t.Errorf("expected unchanged, got %q", got)
	}
}

func TestAppendWorkspaceInventory_EmptyDirIsNoOp(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got := appendWorkspaceInventoryBlock("hi", dir)
	if got != "hi" {
		t.Errorf("expected unchanged for empty dir, got:\n%s", got)
	}
}

func TestAppendWorkspaceInventory_MissingDirIsNoOp(t *testing.T) {
	t.Parallel()

	// First turn of a new conv: the workspace dir doesn't exist yet.
	got := appendWorkspaceInventoryBlock("hi", filepath.Join(t.TempDir(), "does-not-exist"))
	if got != "hi" {
		t.Errorf("expected unchanged when dir is missing, got:\n%s", got)
	}
}

func TestAppendWorkspaceInventory_BlankWorkspaceDirIsNoOp(t *testing.T) {
	t.Parallel()

	got := appendWorkspaceInventoryBlock("hi", "")
	if got != "hi" {
		t.Errorf("expected unchanged when workspaceDir is blank, got:\n%s", got)
	}
}

func TestAppendWorkspaceInventory_ListsRegularFilesNewestFirst(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// Older file first, then newer — write order shouldn't matter.
	if err := os.WriteFile(filepath.Join(dir, "older.csv"), []byte("a,b\n1,2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "older.csv"), older, older); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "newer.xlsx"), []byte("xlsx-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := appendWorkspaceInventoryBlock("question?", dir)
	if !strings.Contains(got, "Workspace files persisted from earlier turns") {
		t.Fatalf("missing inventory header in:\n%s", got)
	}
	newerIdx := strings.Index(got, "newer.xlsx")
	olderIdx := strings.Index(got, "older.csv")
	if newerIdx < 0 || olderIdx < 0 {
		t.Fatalf("missing entries in:\n%s", got)
	}
	if newerIdx > olderIdx {
		t.Errorf("expected newer file listed before older; got:\n%s", got)
	}
}

func TestAppendWorkspaceInventory_SkipsSymlinksAndDotfilesAndEmptyFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// Symlink targeting an external dir — the protocols/personas/system_prompts
	// symlinks EnsureWorkspaceDir installs should never be surfaced as state.
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, "protocols")); err != nil {
		t.Skipf("symlink not supported on this platform: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.csv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real.csv"), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := appendWorkspaceInventoryBlock("hi", dir)
	if strings.Contains(got, "protocols") {
		t.Errorf("inventory must skip symlinks, got:\n%s", got)
	}
	if strings.Contains(got, ".hidden") {
		t.Errorf("inventory must skip dotfiles, got:\n%s", got)
	}
	if strings.Contains(got, "empty.csv") {
		t.Errorf("inventory must skip zero-byte files, got:\n%s", got)
	}
	if !strings.Contains(got, "real.csv") {
		t.Errorf("missing real.csv in:\n%s", got)
	}
}

func TestAppendWorkspaceInventory_CapsLongListings(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for i := 0; i < maxWorkspaceInventoryEntries+5; i++ {
		name := filepath.Join(dir, "file-"+strings.Repeat("x", i+1)+".csv")
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := appendWorkspaceInventoryBlock("hi", dir)
	if !strings.Contains(got, "and 5 more") {
		t.Errorf("expected overflow marker for 5 truncated entries, got:\n%s", got)
	}
}

func TestAppendWorkspaceInventoryIfChanged_DedupsUnchangedAndReemitsOnChangeOrCompaction(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.csv"), []byte("a,b\n1,2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Turn 2 (first time workspace has files): emits the inventory block.
	turn2 := appendWorkspaceInventoryBlockIfChanged("", dir, "", nil)
	if !strings.Contains(turn2, "`report.csv`") {
		t.Fatalf("turn 2 missing report.csv: %q", turn2)
	}

	// Turn 3 (no file changes): skips duplicate inventory block.
	hist := make([]agent.HistoryEntry, 0, 8)
	hist = append(hist,
		agent.HistoryEntry{Role: "user", Type: "text", InjectedContext: turn2 + "\n\n[Multiplayer chat: message sent by a@x]"},
		agent.HistoryEntry{Role: "assistant", Type: "text"},
	)
	if turn3 := appendWorkspaceInventoryBlockIfChanged("", dir, "", hist); turn3 != "" {
		t.Fatalf("turn 3 should skip unchanged inventory, got: %q", turn3)
	}

	// Patrol wake always re-announces even when history carries the same inventory.
	if patrol := appendWorkspaceInventoryBlockIfChanged("", dir, agent.InputKindChatPatrol, hist); !strings.Contains(patrol, "`report.csv`") {
		t.Fatalf("patrol wake should re-announce workspace inventory, got: %q", patrol)
	}

	// Turn 4 (new file written): re-emits updated inventory.
	if err := os.WriteFile(filepath.Join(dir, "chart.png"), []byte("pngdata"), 0o600); err != nil {
		t.Fatal(err)
	}
	turn4 := appendWorkspaceInventoryBlockIfChanged("", dir, "", hist)
	if !strings.Contains(turn4, "`chart.png`") || !strings.Contains(turn4, "`report.csv`") {
		t.Fatalf("turn 4 should re-emit updated inventory, got: %q", turn4)
	}

	// Turn 5 (file removed, returning to Turn 2's state): compares against MOST
	// RECENT inventory (Turn 4), sees a difference, and re-emits.
	hist = append(hist, agent.HistoryEntry{Role: "user", Type: "text", InjectedContext: turn4})
	if err := os.Remove(filepath.Join(dir, "chart.png")); err != nil {
		t.Fatal(err)
	}
	turn5 := appendWorkspaceInventoryBlockIfChanged("", dir, "", hist)
	if !strings.Contains(turn5, "`report.csv`") || strings.Contains(turn5, "chart.png") {
		t.Fatalf("turn 5 should re-emit after removal, got: %q", turn5)
	}

	// Turn 6 (automatic context compaction recorded on turn_summary): stops at
	// the compacted turn_summary and re-emits.
	hist = append(hist,
		agent.HistoryEntry{Role: "user", Type: "text", InjectedContext: turn5},
		agent.HistoryEntry{Role: "assistant", Type: "turn_summary", Content: json.RawMessage(`{"compactions":[{"before_index":1,"summary_text":"compacted"}]}`)},
	)
	if turn6 := appendWorkspaceInventoryBlockIfChanged("", dir, "", hist); !strings.Contains(turn6, "`report.csv`") {
		t.Fatalf("turn 6 should re-emit after turn_summary compaction, got: %q", turn6)
	}

	// Turn 7 (manual compaction summary after Turn 5): stops at summary and re-emits.
	hist = append(hist,
		agent.HistoryEntry{Role: "user", Type: "text", InjectedContext: turn5},
		agent.HistoryEntry{Role: "assistant", Type: "summary"},
	)
	if turn7 := appendWorkspaceInventoryBlockIfChanged("", dir, "", hist); !strings.Contains(turn7, "`report.csv`") {
		t.Fatalf("turn 7 should re-emit after compaction summary, got: %q", turn7)
	}
}

// ── postAttachments HTTP-level tests ─────────────────────────────────────
//
// The handler only reads s.cfg, so a bare Server with a temp attachment
// dir exercises the full multipart → size-check → save path without
// Postgres.

func attachmentServerFixture(t *testing.T, maxBytes int64) *Server {
	t.Helper()
	return &Server{
		cfg: &config.Config{
			EmailAttachmentDir: t.TempDir(),
			UploadMaxBytes:     maxBytes,
		},
	}
}

func multipartBody(t *testing.T, files map[string][]byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for name, content := range files {
		part, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatalf("write part: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

func countUploadedFiles(t *testing.T, s *Server) int {
	t.Helper()
	return duTree(context.Background(), filepath.Join(s.cfg.EmailAttachmentDir, "uploads")).Files
}

func TestPostAttachments_SavesFilesUnderLimit(t *testing.T) {
	t.Parallel()

	s := attachmentServerFixture(t, 1024)
	body, ct := multipartBody(t, map[string][]byte{
		"report.csv": []byte("a,b\n1,2\n"),
		"notes.txt":  []byte("hello"),
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/attachments", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	s.postAttachments(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Attachments []uploadedAttachment `json:"attachments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Attachments) != 2 {
		t.Fatalf("attachments = %d, want 2", len(resp.Attachments))
	}
	for _, a := range resp.Attachments {
		if _, err := os.Stat(filepath.FromSlash(a.Path)); err != nil {
			t.Errorf("saved file missing: %s: %v", a.Path, err)
		}
	}
}

func TestPostAttachments_OversizeIs413WithReadableMessage(t *testing.T) {
	t.Parallel()

	// Cap 1 KiB → request cap 2 KiB. A 1.5 KiB file clears the request
	// cap (with multipart overhead) but trips the per-file check.
	s := attachmentServerFixture(t, 1024)
	body, ct := multipartBody(t, map[string][]byte{
		"big.bin": bytes.Repeat([]byte("x"), 1500),
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/attachments", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	s.postAttachments(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body: %s", rec.Code, rec.Body.String())
	}
	msg := rec.Body.String()
	if !strings.Contains(msg, `"big.bin"`) || !strings.Contains(msg, "upload limit") {
		t.Errorf("413 body should name the file and the limit, got: %s", msg)
	}
}

func TestPostAttachments_OversizeBatchSavesNothing(t *testing.T) {
	t.Parallel()

	// An oversize file anywhere in the batch must reject the whole
	// request BEFORE any file is written, so no orphans wait on the
	// TTL sweep.
	s := attachmentServerFixture(t, 1024)
	body, ct := multipartBody(t, map[string][]byte{
		"ok.txt":  []byte("tiny"),
		"big.bin": bytes.Repeat([]byte("x"), 1500),
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/attachments", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	s.postAttachments(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body: %s", rec.Code, rec.Body.String())
	}
	if got := countUploadedFiles(t, s); got != 0 {
		t.Errorf("files on disk after rejected batch = %d, want 0", got)
	}
}

func TestPostAttachments_RequestCapIs413NotOpaque400(t *testing.T) {
	t.Parallel()

	// A batch whose combined size trips http.MaxBytesReader used to
	// surface as `400 parse multipart: ... request body too large`.
	// It must come back as a 413 with actionable copy.
	s := attachmentServerFixture(t, 1024)
	body, ct := multipartBody(t, map[string][]byte{
		"a.bin": bytes.Repeat([]byte("x"), 1000),
		"b.bin": bytes.Repeat([]byte("x"), 1000),
		"c.bin": bytes.Repeat([]byte("x"), 1000),
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/attachments", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	s.postAttachments(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "combined request limit") {
		t.Errorf("413 body should explain the combined limit, got: %s", rec.Body.String())
	}
	if got := countUploadedFiles(t, s); got != 0 {
		t.Errorf("files on disk after rejected batch = %d, want 0", got)
	}
}

func TestPostAttachments_ZeroConfigFallsBackToDefault(t *testing.T) {
	t.Parallel()

	// A zero-value config (old deployments, tests) must fall back to
	// defaultMaxUploadBytes rather than rejecting everything.
	s := attachmentServerFixture(t, 0)
	body, ct := multipartBody(t, map[string][]byte{"a.txt": []byte("hi")})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/attachments", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	s.postAttachments(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
}

// ── kubernetes attachment staging (docs/DEPLOYMENT-KUBERNETES.md) ──
//
// Load-bearing assertions: staging copies a validated attachment into the
// conversation workspace's attachments/ dir and rewrites Path to the staged
// copy; re-staging the same metadata (the queue-drain echo) reuses the copy
// instead of duplicating; a same-name different-size attachment gets a
// numbered variant rather than clobbering; a per-entry failure keeps that
// entry's uploads path instead of failing the turn; and the staged-variant
// prompt trailer replaces the uploads-TTL wording.

func TestStageAttachmentsIntoWorkspace(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	uploads := t.TempDir()
	src := filepath.Join(uploads, "tok1", "data.csv")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("a,b\n1,2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	atts := []chatAttachment{{Name: "data.csv", Path: src, Size: 8}}

	staged := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-stage", atts)
	if len(staged) != 1 {
		t.Fatalf("staged = %v", staged)
	}
	want := filepath.Join(tools.WorkspaceDirForConversation("conv-stage"), "attachments",
		uploadSlug(uploads, src), "data.csv")
	if filepath.Clean(staged[0].Path) != filepath.Clean(want) {
		t.Fatalf("staged path = %q, want %q", staged[0].Path, want)
	}
	if got, err := os.ReadFile(staged[0].Path); err != nil || string(got) != "a,b\n1,2\n" {
		t.Fatalf("staged content = (%q, %v)", got, err)
	}

	// Queue-drain echo: the same upload resolves to the same copy.
	again := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-stage", atts)
	if again[0].Path != staged[0].Path {
		t.Fatalf("re-stage path = %q, want the reused %q", again[0].Path, staged[0].Path)
	}
	entries, _ := os.ReadDir(filepath.Dir(want))
	if len(entries) != 1 {
		t.Fatalf("re-stage duplicated the file: %v", entries)
	}

	// A NEW upload reusing the filename gets its own directory, so neither
	// copy clobbers or shadows the other.
	src2 := filepath.Join(uploads, "tok2", "data.csv")
	if err := os.MkdirAll(filepath.Dir(src2), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("different bytes!"), 0o600); err != nil {
		t.Fatal(err)
	}
	variant := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-stage", []chatAttachment{{Name: "data.csv", Path: src2, Size: 16}})
	if variant[0].Path == staged[0].Path {
		t.Fatalf("a different upload reused the first upload's staged path %q", variant[0].Path)
	}
	if got := filepath.Base(variant[0].Path); got != "data.csv" {
		t.Fatalf("variant name = %q — the name is kept; the DIRECTORY separates uploads", got)
	}
	if got, err := os.ReadFile(filepath.Clean(variant[0].Path)); err != nil || string(got) != "different bytes!" {
		t.Fatalf("variant content = (%q, %v)", got, err)
	}
	if got, err := os.ReadFile(staged[0].Path); err != nil || string(got) != "a,b\n1,2\n" {
		t.Fatalf("original staged copy was clobbered: (%q, %v)", got, err)
	}
}

// A corrected re-upload that keeps the filename AND the byte count must reach
// the agent as its own bytes.
//
// Reuse was keyed on name + size, so an edited value or a swapped column — the
// common shape of a fix-and-resend — landed on the "already staged" branch and
// handed back the PREVIOUS file. The prompt named the new attachment and the
// model silently analyzed the old one, with nothing anywhere reporting a
// mismatch. Two uploads are two tokens, so they can no longer collide however
// alike their bytes.
func TestStageAttachmentsIntoWorkspace_SameNameSameSizeIsNotTheSameFile(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	uploads := t.TempDir()
	write := func(token, body string) string {
		p := filepath.Join(uploads, token, "spend.csv")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Identical length, different content — the case the old key could not see.
	const before = "channel,spend\nsearch,100\n"
	const after = "channel,spend\nsearch,900\n"
	if len(before) != len(after) {
		t.Fatalf("fixture must keep the byte count identical")
	}
	first := write("tok-first", before)
	second := write("tok-second", after)

	staged := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-resend",
		[]chatAttachment{{Name: "spend.csv", Path: first, Size: int64(len(before))}})
	restaged := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-resend",
		[]chatAttachment{{Name: "spend.csv", Path: second, Size: int64(len(after))}})

	if restaged[0].Path == staged[0].Path {
		t.Fatalf("the corrected upload reused the first upload's staged copy at %q", restaged[0].Path)
	}
	got, err := os.ReadFile(filepath.Clean(restaged[0].Path))
	if err != nil || string(got) != after {
		t.Fatalf("staged content = (%q, %v), want the corrected bytes %q", got, err, after)
	}
	// And the first copy is untouched — a turn already reading it keeps
	// reading what it was given.
	if got, err := os.ReadFile(staged[0].Path); err != nil || string(got) != before {
		t.Fatalf("first staged copy = (%q, %v), want %q", got, err, before)
	}
}

func TestStageAttachmentsIntoWorkspace_FailureKeepsUploadsPath(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	uploads := t.TempDir()
	atts := []chatAttachment{{Name: "gone.bin", Path: filepath.Join(uploads, "missing"), Size: 4}}
	out := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-stage-fail", atts)
	if len(out) != 1 || out[0].Path != atts[0].Path {
		t.Fatalf("failed staging should keep the uploads path, got %v", out)
	}
}

func TestStageAttachmentsIntoWorkspace_RefusesEscapedSource(t *testing.T) {
	// The stager must not trust its caller: a Path outside the uploads root —
	// a flow that skipped validateAttachments — is kept unstaged, never opened
	// relative to anything.
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	uploads := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-escape", []chatAttachment{{Name: "secret.txt", Path: outside, Size: 6}})
	if len(out) != 1 || out[0].Path != outside {
		t.Fatalf("escaped source should stay unstaged, got %v", out)
	}
	convAtt := filepath.Join(tools.WorkspaceDirForConversation("conv-escape"), "attachments")
	if entries, _ := os.ReadDir(convAtt); len(entries) != 0 {
		t.Fatalf("escaped source was staged: %v", entries)
	}
}

func TestAppendAttachmentsBlock_StagedTrailer(t *testing.T) {
	t.Parallel()

	others := []chatAttachment{{Name: "d.csv", Path: "/ws/conv/attachments/d.csv", Size: 8}}
	got := appendAttachmentsBlock("hi", nil, others)
	if !strings.Contains(got, "conversation's workspace") {
		t.Errorf("staged trailer missing in:\n%s", got)
	}
	if strings.Contains(got, "temporary uploads area") {
		t.Errorf("uploads-TTL trailer should not appear for staged attachments:\n%s", got)
	}
}

// Workspace directories and files are agent-controlled. A previous turn can
// plant a symlink at any staging component; the host must never follow it to
// create files outside this conversation, or accept it as an existing copy.
func TestStageAttachmentsIntoWorkspace_RefusesDestinationSymlinks(t *testing.T) {
	for _, component := range []string{"attachments", "upload", "file"} {
		t.Run(component, func(t *testing.T) {
			t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
			uploads := t.TempDir()
			src := filepath.Join(uploads, "data.csv")
			if err := os.WriteFile(src, []byte("uploaded bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			convDir, err := tools.EnsureWorkspaceDir("conv-symlink")
			if err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			link := filepath.Join(convDir, "attachments")
			target := outside
			if component != "attachments" {
				link = filepath.Join(link, uploadSlug(uploads, src))
			}
			if component == "file" {
				link = filepath.Join(link, "data.csv")
				target = filepath.Join(outside, "secret.csv")
				if err := os.WriteFile(target, []byte("host bytes"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			atts := []chatAttachment{{Name: "data.csv", Path: src}}
			out := stageAttachmentsIntoWorkspace(context.Background(), uploads, "conv-symlink", atts)
			if len(out) != 1 || out[0].Path != src {
				t.Fatalf("symlink destination must remain unstaged, got %v", out)
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if component == "file" {
				data, err := os.ReadFile(target)
				if err != nil || string(data) != "host bytes" || len(entries) != 1 {
					t.Fatalf("host target changed: entries=%v bytes=%q err=%v", entries, data, err)
				}
			} else if len(entries) != 0 {
				t.Fatalf("staging wrote outside the conversation: %v", entries)
			}
		})
	}
}

// A long non-ASCII upload name is capped at a rune boundary, extension kept:
// the byte slice it replaces produced invalid UTF-8 that Postgres refused
// when the attachment path was persisted.
func TestSanitizeFilename_CapsAtRuneBoundary(t *testing.T) {
	t.Parallel()

	got := sanitizeFilename(strings.Repeat("é", 150) + ".pdf")
	if !utf8.ValidString(got) {
		t.Fatalf("sanitizeFilename produced invalid UTF-8: %q", got)
	}
	if len(got) > 200 || !strings.HasSuffix(got, ".pdf") {
		t.Errorf("got %d bytes ending %q, want <= 200 bytes with .pdf kept", len(got), got[len(got)-4:])
	}
}
