package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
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

// A conversation's stash that exists but cannot be opened (here its base is
// not searchable) may hold a half-done swap, so the owner's private files
// count as swapped out: isParticipantWorkspaceActive answers true, as it
// does when a recovery fails, rather than serving the conversation directory
// as the owner's.
func TestPrivateStashThatCannotBeOpenedCountsAsSwapped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	t.Parallel()
	attach := t.TempDir()
	s := &Server{cfg: &config.Config{EmailAttachmentDir: attach}}
	if s.isParticipantWorkspaceActive("conv-1", "owner@x.com") {
		t.Fatal("a conversation that never stashed anything counts as swapped")
	}
	stash, err := s.openConversationStash("conv-1", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = stash.Close()
	base := filepath.Join(attach, store.AttachmentPrivateStashDir)
	if err := os.Chmod(base, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o750) })
	if !s.isParticipantWorkspaceActive("conv-1", "owner@x.com") {
		t.Fatal("a stash that cannot be opened counts as holding no swap")
	}
}

// A participant swap, end to end, over an owner workspace with internal and
// outward symbolic links and a stash base reached through a symbolic link:
// the owner's trees leave the conversation directory and come back link for
// link, a participant's files are kept between their turns, a crash in the
// middle of a turn and one while the owner's files were being stashed are
// both recovered, a participant whose account was removed during their turn
// loses only their own stashed tree, the transfer's skill purge reaches the
// owner's stashed copy, and removing the conversation removes its stash and
// nothing above it.
//
// It runs twice: with the stash and the conversation directory on one
// filesystem, where every move is a rename, and as if they were on two (the
// Helm chart keeps them on separate claims), where every rename fails with
// EXDEV and the tree is copied instead. Both must keep the same trees: every
// symbolic link — relative, absolute, to a directory, dangling — as a link
// with the same target, hard links as one file, and every file and directory
// with its mode, except that the copy drops setuid, setgid and sticky bits.
// Directories the sandbox made read-only, at the top of attachments/ and
// below it and in user-skills/, neither stop a move nor lose a file. Not
// parallel: it sets the workspace root and replaces moveRename.
func TestPrivateWorkspaceSwapRoundTrip(t *testing.T) {
	t.Run("one filesystem", func(t *testing.T) { privateWorkspaceSwapRoundTrip(t, false) })
	t.Run("two filesystems", func(t *testing.T) { privateWorkspaceSwapRoundTrip(t, true) })
}

func privateWorkspaceSwapRoundTrip(t *testing.T, acrossVolumes bool) {
	copies := 0
	if acrossVolumes {
		moveRename = func(*os.Root, string, *os.Root, string) error {
			copies++
			return syscall.EXDEV
		}
		t.Cleanup(func() { moveRename = renameBetween })
	}
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	s := memberFixture(t, "owner@x.com", "part@x.com", "other@x.com")
	realAttach := t.TempDir()
	attachLink := filepath.Join(t.TempDir(), "attach-link")
	if err := os.Symlink(realAttach, attachLink); err != nil {
		t.Fatal(err)
	}
	s.cfg.EmailAttachmentDir = attachLink
	t.Cleanup(func() { chmodTreeWritable(wsRoot, realAttach) })
	conv := &store.Conversation{ID: "conv-rt", UserEmail: "owner@x.com"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ws, err := tools.EnsureConversationDir(context.Background(), conv.ID)
	must(err)
	_ = ws.Close()
	wsDir := filepath.Join(wsRoot, conv.ID)
	must(os.MkdirAll(filepath.Join(wsDir, uploadsDir, "sub"), 0o750))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "a.txt"), []byte("owner-a"), 0o600))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "sub", "b.txt"), []byte("owner-b"), 0o640))
	must(os.Symlink("a.txt", filepath.Join(wsDir, uploadsDir, "rel-link")))
	must(os.Symlink("/etc/hostname", filepath.Join(wsDir, uploadsDir, "abs-link")))
	must(os.Symlink("sub", filepath.Join(wsDir, uploadsDir, "dir-link")))
	must(os.Symlink("missing.txt", filepath.Join(wsDir, uploadsDir, "gone-rel")))
	must(os.Symlink("/nonexistent-fleet-test/gone", filepath.Join(wsDir, uploadsDir, "gone-abs")))
	must(os.Symlink("../a.txt", filepath.Join(wsDir, uploadsDir, "sub", "up")))
	must(os.Symlink("../no-such-dir/", filepath.Join(wsDir, uploadsDir, "sub", "gone-dir")))
	must(os.MkdirAll(filepath.Join(wsDir, userSkillsRoot, "s1"), 0o750))
	must(os.WriteFile(filepath.Join(wsDir, userSkillsRoot, "s1", "SKILL.md"), []byte("skill"), 0o644))
	must(os.WriteFile(filepath.Join(wsDir, userSkillsRoot, "s1", "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	must(os.Symlink("../../"+uploadsDir+"/a.txt", filepath.Join(wsDir, userSkillsRoot, "s1", "link")))
	must(os.Symlink("../../"+uploadsDir+"/sub", filepath.Join(wsDir, userSkillsRoot, "s1", "refs")))
	must(os.Symlink("../missing-skill", filepath.Join(wsDir, userSkillsRoot, "s1", "gone")))
	must(os.Symlink("/etc", filepath.Join(wsDir, userSkillsRoot, "abs-dir")))
	// Hard links, setuid and sticky bits, and directories the sandbox made
	// read-only: one below attachments/, one in user-skills/, and attachments/
	// itself.
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "hl-a"), []byte("one file, two names"), 0o640))
	must(os.Link(filepath.Join(wsDir, uploadsDir, "hl-a"), filepath.Join(wsDir, uploadsDir, "sub", "hl-b")))
	suid := filepath.Join(wsDir, uploadsDir, "suid")
	must(os.WriteFile(suid, []byte("#!/bin/sh\n"), 0o755))
	must(os.Chmod(suid, os.ModeSetuid|0o755))
	sticky := filepath.Join(wsDir, uploadsDir, "shared")
	must(os.Mkdir(sticky, 0o755))
	must(os.Chmod(sticky, os.ModeSticky|0o777))
	for _, ro := range []string{filepath.Join(uploadsDir, "ro"), filepath.Join(userSkillsRoot, "s2")} {
		must(os.MkdirAll(filepath.Join(wsDir, ro), 0o750))
		must(os.WriteFile(filepath.Join(wsDir, ro, "f.txt"), []byte(ro), 0o644))
		must(os.Chmod(filepath.Join(wsDir, ro), 0o500))
	}
	must(os.Chmod(filepath.Join(wsDir, uploadsDir), 0o500))
	// Files of the chat beside the private trees, under the names earlier
	// versions gave a move's copy in progress: every move leaves them be.
	besides := writeFilesNamedAsContent(t, wsDir, ".fleet-copying", ".fleet-removing", ".tmp")
	// The trees every step must give back: across filesystems, without the
	// setuid and sticky bits the copy drops.
	if acrossVolumes {
		must(os.Chmod(suid, 0o755))
		must(os.Chmod(sticky, 0o777))
	}
	ownerAtt := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir))
	ownerSk := linkTreeSnapshot(t, filepath.Join(wsDir, userSkillsRoot))
	if acrossVolumes {
		must(os.Chmod(suid, os.ModeSetuid|0o755))
		must(os.Chmod(sticky, os.ModeSticky|0o777))
	}
	hardLinked := func(step, dir string) {
		t.Helper()
		a, err := os.Lstat(filepath.Join(dir, "hl-a"))
		must(err)
		b, err := os.Lstat(filepath.Join(dir, "sub", "hl-b"))
		must(err)
		if !os.SameFile(a, b) {
			t.Fatalf("%s: hl-a and sub/hl-b in %s are no longer one file", step, dir)
		}
	}
	stashDir, err := s.privateWorkspaceStashDir(conv.ID)
	must(err)
	ownerBack := func(step string) {
		t.Helper()
		if got := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir)); got != ownerAtt {
			t.Fatalf("%s: the owner's attachments differ:\n%s\nwant\n%s", step, got, ownerAtt)
		}
		if got := linkTreeSnapshot(t, filepath.Join(wsDir, userSkillsRoot)); got != ownerSk {
			t.Fatalf("%s: the owner's skills differ:\n%s\nwant\n%s", step, got, ownerSk)
		}
		hardLinked(step, filepath.Join(wsDir, uploadsDir))
		expectFilesNamedAsContent(t, step, wsDir, besides)
		expectNoMoveLeftovers(t, step, wsDir, filepath.Join(stashDir, "owner"))
	}
	partTree := filepath.Join(stashDir, "participants", participantDigest("part@x.com"))

	// 1. A participant's turn starts: the owner's trees move to the stash whole.
	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	if _, err := os.Lstat(filepath.Join(wsDir, uploadsDir)); !os.IsNotExist(err) {
		t.Fatalf("the owner's attachments stayed in the conversation directory: %v", err)
	}
	if got := linkTreeSnapshot(t, filepath.Join(stashDir, "owner", uploadsDir)); got != ownerAtt {
		t.Fatalf("the stashed owner attachments differ:\n%s\nwant\n%s", got, ownerAtt)
	}
	if got := linkTreeSnapshot(t, filepath.Join(stashDir, "owner", userSkillsRoot)); got != ownerSk {
		t.Fatalf("the stashed owner skills differ:\n%s\nwant\n%s", got, ownerSk)
	}
	hardLinked("stash", filepath.Join(stashDir, "owner", uploadsDir))
	// The participant's sandbox writes files and makes a directory of each
	// tree read-only.
	must(os.MkdirAll(filepath.Join(wsDir, uploadsDir, "pdir"), 0o750))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "p.txt"), []byte("part"), 0o600))
	must(os.Symlink("p.txt", filepath.Join(wsDir, uploadsDir, "plink")))
	must(os.Symlink("/nonexistent-fleet-test/p", filepath.Join(wsDir, uploadsDir, "pgone")))
	must(os.Symlink("..", filepath.Join(wsDir, uploadsDir, "pdir", "back")))
	for _, ro := range []string{filepath.Join(uploadsDir, "pro"), filepath.Join(userSkillsRoot, "ps")} {
		must(os.MkdirAll(filepath.Join(wsDir, ro), 0o750))
		must(os.WriteFile(filepath.Join(wsDir, ro, "f.txt"), []byte(ro), 0o644))
		must(os.Chmod(filepath.Join(wsDir, ro), 0o500))
	}
	partAtt := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir))

	// 2. The turn ends: the owner's trees are back, the participant's files are
	// kept in their stash, and no marker is left.
	s.restoreTurnPrivateWorkspace(conv, "part@x.com")
	ownerBack("turn end")
	if got := linkTreeSnapshot(t, filepath.Join(partTree, uploadsDir)); got != partAtt {
		t.Fatalf("the participant's stash differs:\n%s\nwant\n%s", got, partAtt)
	}
	for _, n := range []string{"owner", "active-participant", "swap-phase"} {
		if _, err := os.Lstat(filepath.Join(stashDir, n)); !os.IsNotExist(err) {
			t.Fatalf("%s was left in the stash: %v", n, err)
		}
	}

	// 3. Their next turn gets their files back.
	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	if got := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir)); got != partAtt {
		t.Fatalf("the participant's files did not come back:\n%s\nwant\n%s", got, partAtt)
	}

	// 4. The process stops mid-turn (the in-memory state is lost, the markers
	// stay): the next check recovers the owner's files and keeps the
	// participant's.
	s.clearParticipantWorkspaceActive(conv.ID)
	if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
		t.Fatal("the recovery of an interrupted turn failed")
	}
	ownerBack("crash recovery")
	if got := linkTreeSnapshot(t, filepath.Join(partTree, uploadsDir)); got != partAtt {
		t.Fatalf("the participant's stash after recovery differs:\n%s\nwant\n%s", got, partAtt)
	}

	// 5. The process stopped while the owner's files were being stashed. (The
	// read-only attachments/ needs owner write to change parent.)
	must(os.MkdirAll(filepath.Join(stashDir, "owner"), 0o750))
	must(os.Chmod(filepath.Join(wsDir, uploadsDir), 0o700))
	must(os.Rename(filepath.Join(wsDir, uploadsDir), filepath.Join(stashDir, "owner", uploadsDir)))
	must(os.Chmod(filepath.Join(stashDir, "owner", uploadsDir), 0o500))
	must(os.WriteFile(filepath.Join(stashDir, "swap-phase"), []byte("stashing-owner"), 0o600))
	if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
		t.Fatal("the recovery of an interrupted stash failed")
	}
	ownerBack("phase recovery")

	// 6. Another participant's turn leaves their files in their own tree; then
	// part@x.com's account is removed during their turn: their tree goes, and
	// the other participant's and the owner's files stay.
	must(s.activateTurnPrivateWorkspace(conv, "other@x.com"))
	must(os.MkdirAll(filepath.Join(wsDir, uploadsDir), 0o750))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "o.txt"), []byte("other"), 0o600))
	s.restoreTurnPrivateWorkspace(conv, "other@x.com")
	otherTree := filepath.Join(stashDir, "participants", participantDigest("other@x.com"))
	otherBefore := linkTreeSnapshot(t, otherTree)
	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	s.markParticipantWorkspacePurged(conv.ID, "part@x.com")
	s.restoreTurnPrivateWorkspace(conv, "part@x.com")
	if _, err := os.Lstat(partTree); !os.IsNotExist(err) {
		t.Fatalf("the removed account's stash tree was kept: %v", err)
	}
	if got := linkTreeSnapshot(t, otherTree); got != otherBefore {
		t.Fatalf("another participant's stash changed:\n%s\nwant\n%s", got, otherBefore)
	}
	ownerBack("purge")

	// 7. The transfer's skill purge reaches the owner's copy in the stash.
	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	must(s.purgeOwnerSkills(context.Background(), conv.ID))
	if _, err := os.Lstat(filepath.Join(stashDir, "owner", userSkillsRoot)); !os.IsNotExist(err) {
		t.Fatalf("the owner's stashed skills were kept: %v", err)
	}
	s.restoreTurnPrivateWorkspace(conv, "part@x.com")
	if got := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir)); got != ownerAtt {
		t.Fatalf("the owner's attachments after the skill purge differ:\n%s\nwant\n%s", got, ownerAtt)
	}

	// 8. Removing the conversation removes its stash; the stash base, the link
	// to it and the directory it points at stay. What the stash made is not
	// open to other users.
	base := filepath.Join(realAttach, store.AttachmentPrivateStashDir)
	fi, err := os.Stat(base)
	must(err)
	if fi.Mode().Perm()&0o007 != 0 {
		t.Errorf("the stash base is open to other users: %v", fi.Mode())
	}
	s.removeConversationPrivateStash(conv.ID)
	if _, err := os.Lstat(stashDir); !os.IsNotExist(err) {
		t.Fatalf("the conversation's stash was kept: %v", err)
	}
	if fi, err := os.Lstat(attachLink); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link to the attachment directory changed: %v %v", fi, err)
	}
	if _, err := os.Stat(base); err != nil {
		t.Fatalf("the stash base was removed: %v", err)
	}
	if acrossVolumes && copies == 0 {
		t.Fatal("no move went through the copy that replaces a rename across filesystems")
	}
}

// The copy that replaces a rename across filesystems does not recreate a
// FIFO (it holds no data): the FIFOs are left out with one warning that
// counts and names them, and the rest of the tree arrives as it was. Not
// parallel: it replaces moveRename and the default logger.
func TestPrivateDirCopyAcrossVolumesLogsWhatItLeavesOut(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	t.Cleanup(func() { moveRename = renameBetween })
	var logs lockedLogBuf
	prev := slog.Default()
	slog.SetDefault(slog.New(logging.NewHandler("json", &logs, slog.LevelDebug)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	srcDir, dstDir := t.TempDir(), t.TempDir()
	tree := filepath.Join(srcDir, uploadsDir)
	must(os.MkdirAll(filepath.Join(tree, "sub"), 0o750))
	must(os.WriteFile(filepath.Join(tree, "sub", "a.txt"), []byte("a"), 0o640))
	must(os.Symlink("a.txt", filepath.Join(tree, "sub", "link")))
	pipes := []string{"pipe", filepath.Join("sub", "pipe")}
	for _, p := range pipes {
		must(syscall.Mkfifo(filepath.Join(tree, p), 0o600))
	}
	var want []string
	for _, line := range strings.Split(linkTreeSnapshot(t, tree), "\n") {
		if !strings.HasPrefix(line, pipes[0]+" ") && !strings.HasPrefix(line, pipes[1]+" ") {
			want = append(want, line)
		}
	}
	src, err := os.OpenRoot(srcDir)
	must(err)
	defer src.Close()
	dst, err := os.OpenRoot(dstDir)
	must(err)
	defer dst.Close()

	must(movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir))
	if got := linkTreeSnapshot(t, filepath.Join(dstDir, uploadsDir)); got != strings.Join(want, "\n") {
		t.Fatalf("the copied tree differs:\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("the source tree was kept after the move: %v", err)
	}
	var warnings []map[string]any
	for _, rec := range logs.records(t) {
		if rec["level"] == "WARN" {
			warnings = append(warnings, rec)
		}
	}
	if len(warnings) != 1 {
		t.Fatalf("want one warning for the copy, got %v", logs.records(t))
	}
	w := warnings[0]
	names, _ := w["names"].(string)
	if w["count"] != float64(2) || !strings.Contains(names, pipes[0]) || !strings.Contains(names, pipes[1]) || w["dir"] != tree {
		t.Fatalf("the warning does not count and name the FIFOs it left out of %s: %v", tree, w)
	}
}

// A move across filesystems that is cut short while it removes its source
// loses nothing. Here the end of a participant's turn copies their
// attachments (one directory of them read-only) into their stash, and the
// removal of the workspace copy stops after one file. The next check
// recovers: the owner's files are back, the participant's stashed files are
// whole, nothing the move left behind stays in either place, and the
// participant's next turn gets their files back and ends cleanly. Not
// parallel: it sets the workspace root and replaces moveRename and
// removeMovedSource.
func TestPrivateSwapRecoversAMoveCutShortWhileRemovingItsSource(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	t.Cleanup(func() { moveRename = renameBetween; removeMovedSource = removePrivateTree })
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	s := memberFixture(t, "owner@x.com", "part@x.com")
	s.cfg.EmailAttachmentDir = t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(wsRoot, s.cfg.EmailAttachmentDir) })
	conv := &store.Conversation{ID: "conv-cut", UserEmail: "owner@x.com"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ws, err := tools.EnsureConversationDir(context.Background(), conv.ID)
	must(err)
	_ = ws.Close()
	wsDir := filepath.Join(wsRoot, conv.ID)
	must(os.MkdirAll(filepath.Join(wsDir, uploadsDir), 0o750))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "a.txt"), []byte("owner-a"), 0o600))
	ownerAtt := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir))
	stashDir, err := s.privateWorkspaceStashDir(conv.ID)
	must(err)
	partTree := filepath.Join(stashDir, "participants", participantDigest("part@x.com"))

	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	must(os.MkdirAll(filepath.Join(wsDir, uploadsDir, "ro"), 0o750))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "p1.txt"), []byte("p1"), 0o600))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "ro", "f"), []byte("f"), 0o600))
	must(os.Chmod(filepath.Join(wsDir, uploadsDir, "ro"), 0o500))
	partAtt := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir))

	cut := 0
	removeMovedSource = func(root *os.Root, name string) error {
		cut++
		_ = root.Remove(filepath.Join(name, "p1.txt"))
		return errors.New("removal cut short")
	}
	s.restoreTurnPrivateWorkspace(conv, "part@x.com")
	removeMovedSource = removePrivateTree
	if cut == 0 {
		t.Fatal("the turn's end removed no moved source")
	}

	// The process stops here: its in-memory state is lost, and the next check
	// recovers from what is on disk.
	s.clearParticipantWorkspaceActive(conv.ID)
	if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
		t.Fatal("the recovery after the cut-short move failed")
	}
	if got := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir)); got != ownerAtt {
		t.Fatalf("the owner's attachments differ after recovery:\n%s\nwant\n%s", got, ownerAtt)
	}
	if got := linkTreeSnapshot(t, filepath.Join(partTree, uploadsDir)); got != partAtt {
		t.Fatalf("the participant's stashed files differ after recovery:\n%s\nwant\n%s", got, partAtt)
	}
	for _, dir := range []string{wsDir, partTree, filepath.Join(stashDir, "owner")} {
		if left := moveLeftovers(t, dir); len(left) > 0 {
			t.Errorf("%v was left in %s", left, dir)
		}
	}

	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	if got := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir)); got != partAtt {
		t.Fatalf("the participant's files did not come back:\n%s\nwant\n%s", got, partAtt)
	}
	s.restoreTurnPrivateWorkspace(conv, "part@x.com")
	if got := linkTreeSnapshot(t, filepath.Join(wsDir, uploadsDir)); got != ownerAtt {
		t.Fatalf("the owner's attachments differ after the next turn:\n%s\nwant\n%s", got, ownerAtt)
	}
	if got := linkTreeSnapshot(t, filepath.Join(partTree, uploadsDir)); got != partAtt {
		t.Fatalf("the participant's stashed files differ after the next turn:\n%s\nwant\n%s", got, partAtt)
	}
}

// A sparse file copied across filesystems keeps its holes: its size and data
// arrive, and the holes are not written out as zeros. The copy goes to
// another filesystem when one is at hand (/dev/shm, tmpfs on Linux): within
// one filesystem the kernel's own copy can keep holes by itself (btrfs, tmpfs
// do), which would hide a copy that writes them out. Not parallel: it
// replaces moveRename.
func TestPrivateDirCopyAcrossVolumesKeepsHoles(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	t.Cleanup(func() { moveRename = renameBetween })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const size, middle = 64 << 20, 32 << 20
	allocated := func(path string) int64 {
		t.Helper()
		info, err := os.Stat(path)
		must(err)
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Skip("no block count on this platform")
		}
		return st.Blocks * 512
	}
	srcDir, dstDir := t.TempDir(), t.TempDir()
	if shm, err := os.MkdirTemp("/dev/shm", "fleet-test-"); err == nil {
		t.Cleanup(func() { _ = os.RemoveAll(shm) })
		if device(t, srcDir) != device(t, shm) {
			dstDir = shm
		}
	}
	must(os.MkdirAll(filepath.Join(srcDir, uploadsDir), 0o750))
	name := filepath.Join(srcDir, uploadsDir, "sparse.bin")
	f, err := os.Create(name)
	must(err)
	must(f.Truncate(size))
	_, err = f.WriteAt([]byte("head"), 0)
	must(err)
	_, err = f.WriteAt([]byte("middle"), middle)
	must(err)
	must(f.Close())
	if allocated(name) > 1<<20 {
		t.Skip("this filesystem does not keep holes")
	}
	src, err := os.OpenRoot(srcDir)
	must(err)
	defer src.Close()
	dst, err := os.OpenRoot(dstDir)
	must(err)
	defer dst.Close()

	must(movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir))
	got := filepath.Join(dstDir, uploadsDir, "sparse.bin")
	info, err := os.Stat(got)
	must(err)
	if info.Size() != size {
		t.Fatalf("size = %d, want %d", info.Size(), size)
	}
	if n := allocated(got); n > 1<<20 {
		t.Fatalf("the copy takes %d bytes on disk: its holes were written out", n)
	}
	g, err := os.Open(got)
	must(err)
	defer g.Close()
	for off, want := range map[int64]string{0: "head", middle: "middle", middle / 2: "\x00\x00\x00\x00", size - 4: "\x00\x00\x00\x00"} {
		buf := make([]byte, len(want))
		if _, err := g.ReadAt(buf, off); err != nil || string(buf) != want {
			t.Errorf("at %d: %q (%v), want %q", off, buf, err, want)
		}
	}
}

// A tree with entries its owner cannot read — the sandbox can chmod its own
// files — moves across filesystems as a rename would move it: every file
// arrives with its content and its bits, and the source goes. Not parallel:
// it replaces moveRename.
func TestPrivateDirCopyAcrossVolumesReadsUnreadableEntries(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	t.Cleanup(func() { moveRename = renameBetween })
	srcDir, dstDir := t.TempDir(), t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(srcDir, dstDir) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tree := filepath.Join(srcDir, uploadsDir)
	for _, d := range []string{"locked", "write-only"} {
		must(os.MkdirAll(filepath.Join(tree, d), 0o750))
	}
	want := map[string]string{
		".":                                  "d-wx------",
		"plain.txt":                          "-rw-r----- plain",
		"locked":                             "d---------",
		filepath.Join("locked", "f.txt"):     "---------- locked",
		"write-only":                         "d-wx------",
		filepath.Join("write-only", "g.txt"): "--w------- write-only",
		filepath.Join("write-only", "no-read.sh"): "---x------ #!/bin/sh",
	}
	for rel, mc := range want {
		mode, content, _ := strings.Cut(mc, " ")
		if mode[0] == '-' {
			must(os.WriteFile(filepath.Join(tree, rel), []byte(content), 0o600))
		}
	}
	// Narrow the bits last, the deepest first.
	for _, rel := range []string{
		filepath.Join("locked", "f.txt"), filepath.Join("write-only", "g.txt"),
		filepath.Join("write-only", "no-read.sh"), "plain.txt", "locked", "write-only", ".",
	} {
		mode := fs.FileMode(0)
		for i, c := range want[rel][1:10] {
			if c != '-' {
				mode |= 1 << (8 - i)
			}
		}
		must(os.Chmod(filepath.Join(tree, rel), mode))
	}
	src, err := os.OpenRoot(srcDir)
	must(err)
	defer src.Close()
	dst, err := os.OpenRoot(dstDir)
	must(err)
	defer dst.Close()

	must(movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir))
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("the source tree was kept after the move: %v", err)
	}
	got := unlockedTree(t, filepath.Join(dstDir, uploadsDir))
	for rel, w := range want {
		if got[rel] != w {
			t.Errorf("%s = %q, want %q", rel, got[rel], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the copied tree holds %v, want %v", got, want)
	}
}

// unlockedTree gives every directory under dir owner rwx and every file owner
// read, the top first, and returns each entry's mode as it was before (and a
// file's content after a space), by its path relative to dir.
func unlockedTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		got[rel] = info.Mode().String()
		if d.IsDir() {
			return os.Chmod(p, info.Mode().Perm()|0o700)
		}
		if err := os.Chmod(p, info.Mode().Perm()|0o400); err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		got[rel] += " " + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// What an interrupted move left in either directory — a partial copy, the
// rest of a removed source — is cleared before the move, even when a
// directory in it was made read-only. Names a person gave, the ones earlier
// versions used for those among them, are left alone.
func TestPrivateMoveClearsReadOnlyLeftovers(t *testing.T) {
	srcDir, dstDir := t.TempDir(), t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(srcDir, dstDir) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(srcDir, uploadsDir), 0o750))
	must(os.WriteFile(filepath.Join(srcDir, uploadsDir, "a.txt"), []byte("a"), 0o600))
	theirs := []string{
		uploadsDir + ".fleet-copying", uploadsDir + ".fleet-removing", uploadsDir + ".tmp",
		moveTempPrefix + "notes", moveTempPrefix + "0123456789ABCDEF", moveTempPrefix + "0123456789abcdef0",
	}
	for _, dir := range []string{srcDir, dstDir} {
		for _, name := range []string{moveTempPrefix + "0123456789abcdef", moveTempPrefix + "fedcba9876543210"} {
			left := filepath.Join(dir, name)
			must(os.MkdirAll(filepath.Join(left, "ro"), 0o750))
			must(os.WriteFile(filepath.Join(left, "ro", "f"), []byte("f"), 0o600))
			must(os.Chmod(filepath.Join(left, "ro"), 0o500))
			must(os.Chmod(left, 0o500))
		}
		for _, name := range theirs {
			must(os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600))
		}
	}
	src, err := os.OpenRoot(srcDir)
	must(err)
	defer src.Close()
	dst, err := os.OpenRoot(dstDir)
	must(err)
	defer dst.Close()

	must(movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir))
	if b, err := os.ReadFile(filepath.Join(dstDir, uploadsDir, "a.txt")); err != nil || string(b) != "a" {
		t.Fatalf("the moved file = %q, %v", b, err)
	}
	for _, dir := range []string{srcDir, dstDir} {
		for _, name := range []string{moveTempPrefix + "0123456789abcdef", moveTempPrefix + "fedcba9876543210"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Errorf("%s was left in %s: %v", name, dir, err)
			}
		}
		for _, name := range theirs {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != name {
				t.Errorf("%s in %s = %q, %v: a name the move did not make was touched", name, dir, b, err)
			}
		}
	}
}

// writeFilesNamedAsContent writes, in dir, one file for each private
// workspace directory and suffix, named the directory and the suffix and
// holding its own name, and returns the names.
func writeFilesNamedAsContent(t *testing.T, dir string, suffixes ...string) []string {
	t.Helper()
	names := make([]string, 0, len(privateWorkspaceDirs)*len(suffixes))
	for _, d := range privateWorkspaceDirs {
		for _, suffix := range suffixes {
			names = append(names, d+suffix)
			if err := os.WriteFile(filepath.Join(dir, d+suffix), []byte(d+suffix), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return names
}

// expectFilesNamedAsContent fails the test unless each of names in dir
// still holds its own name (writeFilesNamedAsContent).
func expectFilesNamedAsContent(t *testing.T, step, dir string, names []string) {
	t.Helper()
	for _, name := range names {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != name {
			t.Fatalf("%s: the chat's %s = %q, %v", step, name, b, err)
		}
	}
}

// expectNoMoveLeftovers fails the test if any of dirs holds a name that
// begins with moveTempPrefix.
func expectNoMoveLeftovers(t *testing.T, step string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if left := moveLeftovers(t, dir); len(left) > 0 {
			t.Fatalf("%s: %v was left in %s", step, left, dir)
		}
	}
}

// moveLeftovers lists the names in dir that begin with moveTempPrefix (none
// when dir is gone).
func moveLeftovers(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), moveTempPrefix) {
			left = append(left, e.Name())
		}
	}
	return left
}

// device is the filesystem dir is on.
func device(t *testing.T, dir string) uint64 {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("no device number on this platform")
	}
	return uint64(st.Dev) //nolint:unconvert // Dev is uint64 on Linux, int32 on macOS
}

// chmodTreeWritable gives every directory under dirs owner rwx, so a test
// that made some read-only can have its temporary directories removed.
func chmodTreeWritable(dirs ...string) {
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				if info, ierr := d.Info(); ierr == nil {
					_ = os.Chmod(p, info.Mode().Perm()|0o700)
				}
			}
			return nil
		})
	}
}
