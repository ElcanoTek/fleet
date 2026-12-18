package httpapi

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/store"
)

// TestWorkspaceFile_HappyPath: a file written into the per-conversation
// workspace dir (the way run_python writes a chart) is reachable via
// GET /conversations/{id}/workspace/<file> with the right Content-Type.
func TestWorkspaceFile_HappyPath(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()

	// Create a conversation owned by the user so the auth check passes.
	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var createResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	convID := createResp.ID
	if convID == "" {
		t.Fatalf("conversation id missing in %q", w.Body.String())
	}

	// Drop a file into the conv's workspace, the way run_python would.
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	convDir := filepath.Join(wsRoot, convID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatalf("mkdir convDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "chart.png"), []byte("\x89PNG\r\n\x1a\nfake"), 0o644); err != nil {
		t.Fatalf("write chart: %v", err)
	}

	w = do(t, h, http.MethodGet, "/conversations/"+convID+"/workspace/chart.png", nil, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "image/png") {
		t.Errorf("Content-Type = %q, want image/png", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Errorf("Cache-Control = %q, want private revalidation for mutable files", got)
	}
	if !strings.HasPrefix(w.Body.String(), "\x89PNG") {
		t.Errorf("body did not start with PNG signature: %q", w.Body.String()[:min(20, w.Body.Len())])
	}
}

// TestWorkspaceFile_PathTraversal: every flavor of `..` and absolute
// path is rejected before the file system is touched. Mirrors the
// security contract the chat-experience img rewriter relies on (a
// hostile agent message that emits `![](../../etc/passwd)` should not
// be able to read host files).
func TestWorkspaceFile_PathTraversal(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()

	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var createResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createResp)
	convID := createResp.ID
	if convID == "" {
		t.Fatalf("conversation id missing in %q", w.Body.String())
	}

	// Workspace exists and is empty — but a real file at /etc/passwd is
	// readable by the chat-server process. The handler must NOT serve it.
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	if err := os.MkdirAll(filepath.Join(wsRoot, convID), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	cases := []string{
		"../../../etc/passwd",
		"foo/../../../etc/passwd",
		"/etc/passwd",
		"%2e%2e/%2e%2e/etc/passwd", // url-encoded traversal
	}
	for _, p := range cases {
		t.Run(p, func(t *testing.T) {
			w := do(t, h, http.MethodGet,
				"/conversations/"+convID+"/workspace/"+p, nil, "owner@example.com")
			// Either Bad Request (rejected by the explicit check) or Not
			// Found (rejected by EvalSymlinks because the resolved path
			// doesn't exist under the workspace) is acceptable. What's
			// NOT acceptable is 200 + body of /etc/passwd.
			if w.Code == http.StatusOK {
				t.Fatalf("traversal succeeded with body=%q", w.Body.String())
			}
		})
	}
}

// TestWorkspaceFile_AuthRequired: another user can't read this user's
// workspace files. Conversations are user-scoped on Get(), so a wrong
// user id resolves to 404 the same as a non-existent conv.
func TestWorkspaceFile_AuthRequired(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()

	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "alice@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d", w.Code)
	}
	var createResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createResp)
	convID := createResp.ID
	if convID == "" {
		t.Fatalf("conversation id missing in %q", w.Body.String())
	}

	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	convDir := filepath.Join(wsRoot, convID)
	_ = os.MkdirAll(convDir, 0o755)
	_ = os.WriteFile(filepath.Join(convDir, "secret.png"), []byte("\x89PNG"), 0o644)

	// Bob can't read Alice's workspace.
	w = do(t, h, http.MethodGet,
		"/conversations/"+convID+"/workspace/secret.png", nil, "bob@example.com")
	if w.Code == http.StatusOK {
		t.Fatalf("cross-user read succeeded: %d %q", w.Code, w.Body.String())
	}
}

// TestWorkspaceFile_SymlinkEscape: a symlink pointing outside the
// workspace must not be followed. Even though chat-server itself can
// read the target, exposing it via this endpoint would let any agent
// turn that wrote a symlink later read host files.
func TestWorkspaceFile_SymlinkEscape(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()

	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d", w.Code)
	}
	var createResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createResp)
	convID := createResp.ID
	if convID == "" {
		t.Fatalf("conversation id missing in %q", w.Body.String())
	}

	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	convDir := filepath.Join(wsRoot, convID)
	_ = os.MkdirAll(convDir, 0o755)

	// Stage a real file outside the workspace and a symlink to it inside.
	outside := filepath.Join(t.TempDir(), "host-secret.txt")
	if err := os.WriteFile(outside, []byte("HOST SECRET"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(convDir, "escape.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	w = do(t, h, http.MethodGet,
		"/conversations/"+convID+"/workspace/escape.txt", nil, "owner@example.com")
	if w.Code == http.StatusOK && strings.Contains(w.Body.String(), "HOST SECRET") {
		t.Fatalf("symlink escape succeeded: %d %q", w.Code, w.Body.String())
	}
}

// TestWorkspaceFile_NotFound: missing files return 404, not a 500.
func TestWorkspaceFile_NotFound(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()

	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d", w.Code)
	}
	var createResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createResp)
	convID := createResp.ID
	if convID == "" {
		t.Fatalf("conversation id missing in %q", w.Body.String())
	}

	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	_ = os.MkdirAll(filepath.Join(wsRoot, convID), 0o755)

	w = do(t, h, http.MethodGet,
		"/conversations/"+convID+"/workspace/does-not-exist.png", nil, "owner@example.com")
	if w.Code != http.StatusNotFound {
		t.Errorf("missing file: %d (want 404), body=%q", w.Code, w.Body.String())
	}
}

// TestWorkspaceFile_PercentInName: a filename containing a literal `%` is
// served. net/http decodes r.URL.Path once; the handler used to decode it a
// SECOND time, so `100%.png` was a "bad path encoding" 400 and
// `rate%20final.csv` was looked up as `rate final.csv` (404). The web proxy
// encodes each segment exactly once, so one decode is the contract.
func TestWorkspaceFile_PercentInName(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()

	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var createResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	convID := createResp.ID

	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	convDir := filepath.Join(wsRoot, convID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatalf("mkdir convDir: %v", err)
	}
	for _, name := range []string{"100%.txt", "rate%20final.csv", "with space.txt"} {
		if err := os.WriteFile(filepath.Join(convDir, name), []byte("body of "+name), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		// One encode on the wire, as the proxy does.
		w = do(t, h, http.MethodGet, "/conversations/"+convID+"/workspace/"+url.PathEscape(name), nil, "owner@example.com")
		if w.Code != http.StatusOK {
			t.Fatalf("get %q: %d %s", name, w.Code, w.Body.String())
		}
		if w.Body.String() != "body of "+name {
			t.Fatalf("get %q: served wrong file: %q", name, w.Body.String())
		}
	}
}

// TestWorkspaceFile_AfterTransfer: once a chat has changed owner, the file
// route decides access again under the workspace swap lock
// (docs/CHAT-TRANSFER.md), so the new owner is served and the previous one
// is not.
func TestWorkspaceFile_AfterTransfer(t *testing.T) {
	s := serverFixture(t)
	h := s.Routes()
	w := do(t, h, http.MethodPost, "/conversations",
		map[string]any{"persona": "victoria"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode create: %v (%q)", err, w.Body.String())
	}
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	convDir := filepath.Join(wsRoot, created.ID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "report.csv"), []byte("a,b\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	st, ok := s.store.(*store.Store)
	if !ok {
		t.Fatalf("serverFixture store is %T, want *store.Store", s.store)
	}
	if _, err := st.CreateUser(t.Context(), "next@example.com", "correct horse battery staple"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	w = do(t, h, http.MethodPost, "/conversations/"+created.ID+"/transfer",
		map[string]any{"to_email": "next@example.com"}, "owner@example.com")
	if w.Code != http.StatusOK {
		t.Fatalf("transfer: %d %s", w.Code, w.Body.String())
	}
	if s.currentOwnershipEpoch(created.ID) == 0 {
		t.Fatal("a transfer did not advance the chat's ownership epoch")
	}
	path := "/conversations/" + created.ID + "/workspace/report.csv"
	if w = do(t, h, http.MethodGet, path, nil, "next@example.com"); w.Code != http.StatusOK {
		t.Errorf("new owner GET = %d, want 200: %s", w.Code, w.Body.String())
	}
	if w = do(t, h, http.MethodGet, path, nil, "owner@example.com"); w.Code != http.StatusNotFound {
		t.Errorf("previous owner GET = %d, want 404", w.Code)
	}
}

// A conversation's private stash is opened as a directory every swap step
// works inside (openConversationStash): an id that is not one local name is
// refused before anything is made, a name inside the stash that leads out of
// it (`..`, an absolute path) is refused, and nothing is created outside the
// stash. A stash that was never made opens as nil: nothing to recover.
func TestPrivateStashRefusesNamesOutsideIt(t *testing.T) {
	t.Parallel()
	attach := t.TempDir()
	s := &Server{cfg: &config.Config{EmailAttachmentDir: attach}}
	escaped := filepath.Join(attach, "escaped")

	if stash, err := s.openConversationStash("conv-1", false); err != nil || stash != nil {
		t.Fatalf("a stash never made: %v %v, want nil and no error", stash, err)
	}
	for _, id := range []string{"", "..", "../escaped", escaped, "a/b", `a\b`} {
		for _, create := range []bool{false, true} {
			if stash, err := s.openConversationStash(id, create); err == nil {
				if stash != nil {
					_ = stash.Close()
				}
				t.Errorf("conversation id %q (create %v) was accepted", id, create)
			}
		}
	}

	stash, err := s.openConversationStash("conv-1", true)
	if err != nil {
		t.Fatal(err)
	}
	defer stash.Close()
	for _, name := range []string{"../escaped", "../../escaped", filepath.Join("participants", "..", "..", "escaped"), escaped} {
		if r, err := openStashDir(stash, name); err == nil {
			_ = r.Close()
			t.Errorf("openStashDir(%q) was accepted", name)
		}
		if r, err := openStashDirIfPresent(stash, name); err == nil {
			if r != nil {
				_ = r.Close()
			}
			t.Errorf("openStashDirIfPresent(%q) = %v, want an error", name, r)
		}
	}

	var made []string
	if err := filepath.WalkDir(attach, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(attach, p)
		made = append(made, filepath.ToSlash(rel))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{".", store.AttachmentPrivateStashDir, store.AttachmentPrivateStashDir + "/conv-1"}
	if strings.Join(made, " ") != strings.Join(want, " ") {
		t.Fatalf("made %q, want only %q", made, want)
	}
}

// Every swap step works inside the opened stash, so an owner/ there that is a
// symbolic link to a directory outside the stash is not followed: the files
// it points at are neither moved into the conversation directory nor changed,
// and the rollback reports that it could not finish.
func TestPrivateStashDoesNotFollowALinkOutOfIt(t *testing.T) {
	t.Parallel()
	stashDir := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, uploadsDir, "u1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, uploadsDir, "u1", "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(stashDir, "owner")); err != nil {
		t.Fatal(err)
	}
	wsDir := t.TempDir()
	before := linkTreeSnapshot(t, outside)

	if err := rollbackOwnerStash(openTestStash(t, wsDir), openTestStash(t, stashDir)); err == nil {
		t.Error("the rollback reported success through a link out of the stash")
	}
	if after := linkTreeSnapshot(t, outside); after != before {
		t.Fatalf("the rollback changed the directory the link points at:\nbefore\n%s\nafter\n%s", before, after)
	}
	if _, err := os.Lstat(filepath.Join(wsDir, uploadsDir)); !os.IsNotExist(err) {
		t.Fatalf("files from outside the stash reached the conversation directory: %v", err)
	}
}
