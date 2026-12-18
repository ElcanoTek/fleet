package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// openMoveRoots opens two directories for a move between them.
func openMoveRoots(t *testing.T, srcDir, dstDir string) (src, dst *os.Root) {
	t.Helper()
	src, err := os.OpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	dst, err = os.OpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dst.Close() })
	return src, dst
}

// A rename that fails for any reason but EXDEV fails the move: nothing is
// copied, the source stays as it was (a read-only directory with its own
// mode back), and nothing is left in either directory. Not parallel: it
// replaces moveRename.
func TestPrivateMoveLeavesTheSourceWhenTheRenameFailsOtherwise(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EACCES }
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
	must(os.MkdirAll(filepath.Join(tree, "sub"), 0o750))
	must(os.WriteFile(filepath.Join(tree, "sub", "a.txt"), []byte("a"), 0o640))
	must(os.WriteFile(filepath.Join(srcDir, "f.csv"), []byte("f"), 0o640))
	must(os.Chmod(tree, 0o500))
	before := linkTreeSnapshot(t, srcDir)
	src, dst := openMoveRoots(t, srcDir, dstDir)

	for _, move := range []struct {
		what string
		name string
		run  func(name string) error
	}{
		{"the swap's move", uploadsDir, func(name string) error { return movePrivateDirIfPresent(context.Background(), src, name, dst, name) }},
		{"the transfer's move of a directory", uploadsDir, func(name string) error { return moveAcrossVolumes(context.Background(), src, name, dst, name) }},
		{"the transfer's move of a file", "f.csv", func(name string) error { return moveAcrossVolumes(context.Background(), src, name, dst, name) }},
	} {
		if err := move.run(move.name); !errors.Is(err, syscall.EACCES) {
			t.Fatalf("%s: err = %v, want the rename's EACCES", move.what, err)
		}
		if got := linkTreeSnapshot(t, srcDir); got != before {
			t.Fatalf("%s changed the source:\n%s\nwant\n%s", move.what, got, before)
		}
		if _, err := os.Lstat(filepath.Join(dstDir, move.name)); !os.IsNotExist(err) {
			t.Fatalf("%s left %s in the destination: %v", move.what, move.name, err)
		}
		for _, dir := range []string{srcDir, dstDir} {
			if left := moveLeftovers(t, dir); len(left) > 0 {
				t.Fatalf("%s left %v in %s", move.what, left, dir)
			}
		}
	}
}

// A move never replaces an entry already at its destination, whether the
// rename does the move or the copy that replaces it across filesystems, and
// on a filesystem without a rename that refuses to replace as well: it fails
// with EEXIST, and both entries stay as they were. Not parallel: it replaces
// moveRename and renameatNoReplace.
func TestMoveNeverReplacesAnEntryAtTheDestination(t *testing.T) {
	t.Cleanup(func() { moveRename, renameatNoReplace = renameBetween, renameatNoReplaceSys })
	for _, c := range []struct {
		acrossVolumes, noNoReplace bool
	}{{false, false}, {true, false}, {false, true}, {true, true}} {
		acrossVolumes := c.acrossVolumes
		moveRename, renameatNoReplace = renameBetween, renameatNoReplaceSys
		if acrossVolumes {
			moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
		}
		if c.noNoReplace {
			renameatNoReplace = func(int, string, int, string) error { return errors.ErrUnsupported }
		}
		srcDir, dstDir := t.TempDir(), t.TempDir()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(os.MkdirAll(filepath.Join(srcDir, "d"), 0o750))
		must(os.WriteFile(filepath.Join(srcDir, "d", "x.txt"), []byte("x"), 0o640))
		must(os.WriteFile(filepath.Join(srcDir, "a.csv"), []byte("moved"), 0o640))
		must(os.Mkdir(filepath.Join(dstDir, "d"), 0o750)) // empty: rename(2) would replace it
		must(os.WriteFile(filepath.Join(dstDir, "a.csv"), []byte("theirs"), 0o640))
		srcBefore, dstBefore := linkTreeSnapshot(t, srcDir), linkTreeSnapshot(t, dstDir)
		src, dst := openMoveRoots(t, srcDir, dstDir)
		for _, name := range []string{"d", "a.csv"} {
			if err := moveAcrossVolumes(context.Background(), src, name, dst, name); !errors.Is(err, fs.ErrExist) {
				t.Errorf("%+v: moving %s over an entry: err = %v, want EEXIST", c, name, err)
			}
		}
		if got := linkTreeSnapshot(t, srcDir); got != srcBefore {
			t.Errorf("%+v: the source changed:\n%s\nwant\n%s", c, got, srcBefore)
		}
		if got := linkTreeSnapshot(t, dstDir); got != dstBefore {
			t.Errorf("%+v: the destination changed:\n%s\nwant\n%s", c, got, dstBefore)
		}
	}
}

// A copy across filesystems whose name for the copy in progress is taken
// fails, and leaves the entry there and the source as they were. Not
// parallel: it replaces moveRename and newMoveTempName.
func TestMoveLeavesAnEntryAtItsTempNameAlone(t *testing.T) {
	taken := moveTempPrefix + "0123456789abcdef"
	fresh := newMoveTempName
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	newMoveTempName = func() (string, error) { return taken, nil }
	t.Cleanup(func() { moveRename, newMoveTempName = renameBetween, fresh })
	srcDir, dstDir := t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(srcDir, "d"), 0o750))
	must(os.WriteFile(filepath.Join(srcDir, "d", "x.txt"), []byte("x"), 0o640))
	must(os.WriteFile(filepath.Join(srcDir, "a.csv"), []byte("a"), 0o640))
	must(os.WriteFile(filepath.Join(dstDir, taken), []byte("theirs"), 0o640))
	srcBefore, dstBefore := linkTreeSnapshot(t, srcDir), linkTreeSnapshot(t, dstDir)
	src, dst := openMoveRoots(t, srcDir, dstDir)
	for _, name := range []string{"d", "a.csv"} {
		if err := moveAcrossVolumes(context.Background(), src, name, dst, name); !errors.Is(err, fs.ErrExist) {
			t.Errorf("moving %s: err = %v, want EEXIST", name, err)
		}
	}
	if got := linkTreeSnapshot(t, srcDir); got != srcBefore {
		t.Errorf("the source changed:\n%s\nwant\n%s", got, srcBefore)
	}
	if got := linkTreeSnapshot(t, dstDir); got != dstBefore {
		t.Errorf("the destination changed:\n%s\nwant\n%s", got, dstBefore)
	}
}

// A directory the copy cannot open fails the move rather than being left
// out of the copy: the source stays whole, and no copy or part of one is
// left. Here the chmod that would give the directory owner read does nothing
// (as for one the server does not own). Not parallel: it replaces moveRename
// and chmodForCopy.
func TestPrivateDirCopyFailsWhenADirectoryCannotBeOpened(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	chmodForCopy = func(*os.Root, string, fs.FileMode) error { return nil }
	t.Cleanup(func() {
		moveRename = renameBetween
		chmodForCopy = func(dir *os.Root, name string, mode fs.FileMode) error { return dir.Chmod(name, mode) }
	})
	srcDir, dstDir := t.TempDir(), t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(srcDir, dstDir) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tree := filepath.Join(srcDir, uploadsDir)
	locked := filepath.Join(tree, "locked")
	must(os.MkdirAll(locked, 0o750))
	must(os.WriteFile(filepath.Join(tree, "a.txt"), []byte("a"), 0o640))
	must(os.WriteFile(filepath.Join(locked, "keep.txt"), []byte("k"), 0o640))
	before := linkTreeSnapshot(t, tree)
	must(os.Chmod(locked, 0o000))
	src, dst := openMoveRoots(t, srcDir, dstDir)

	if err := movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir); err == nil {
		t.Fatal("a directory the copy could not open was left out, and the move went on")
	}
	if _, err := os.Lstat(filepath.Join(dstDir, uploadsDir)); !os.IsNotExist(err) {
		t.Fatalf("the failed copy arrived: %v", err)
	}
	for _, dir := range []string{srcDir, dstDir} {
		if left := moveLeftovers(t, dir); len(left) > 0 {
			t.Fatalf("%v was left in %s", left, dir)
		}
	}
	if info, err := os.Lstat(locked); err != nil || info.Mode().Perm() != 0 {
		t.Fatalf("the locked directory: %v %v, want mode 0", info, err)
	}
	must(os.Chmod(locked, 0o750))
	if got := linkTreeSnapshot(t, tree); got != before {
		t.Fatalf("the source changed:\n%s\nwant\n%s", got, before)
	}
}

// When a copy across filesystems fails partway, every source entry it gave
// owner read (and search) gets its own bits back, files and directories
// alike, and the source stays whole. Not parallel: it replaces moveRename
// and chmodForCopy.
func TestPrivateDirCopyPutsTheSourceBitsBackWhenItFails(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	chmodForCopy = func(dir *os.Root, name string, mode fs.FileMode) error {
		if filepath.Base(name) == "z-refused" {
			return errors.New("chmod refused")
		}
		return dir.Chmod(name, mode)
	}
	t.Cleanup(func() {
		moveRename = renameBetween
		chmodForCopy = func(dir *os.Root, name string, mode fs.FileMode) error { return dir.Chmod(name, mode) }
	})
	srcDir, dstDir := t.TempDir(), t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(srcDir, dstDir) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tree := filepath.Join(srcDir, uploadsDir)
	must(os.MkdirAll(filepath.Join(tree, "a-locked"), 0o750))
	for name, mode := range map[string]fs.FileMode{
		filepath.Join("a-locked", "f"): 0o000, "b-secret": 0o200, "z-refused": 0o200,
	} {
		must(os.WriteFile(filepath.Join(tree, name), []byte(name), 0o600))
		must(os.Chmod(filepath.Join(tree, name), mode))
	}
	must(os.Chmod(filepath.Join(tree, "a-locked"), 0o000))
	must(os.Chmod(tree, 0o300))
	src, dst := openMoveRoots(t, srcDir, dstDir)

	if err := movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir); err == nil {
		t.Fatal("the move went on past a chmod that failed")
	}
	if _, err := os.Lstat(filepath.Join(dstDir, uploadsDir)); !os.IsNotExist(err) {
		t.Fatalf("the failed copy arrived: %v", err)
	}
	for _, dir := range []string{srcDir, dstDir} {
		if left := moveLeftovers(t, dir); len(left) > 0 {
			t.Fatalf("%v was left in %s", left, dir)
		}
	}
	want := map[string]string{
		".":                            "d-wx------",
		"a-locked":                     "d---------",
		filepath.Join("a-locked", "f"): "---------- " + filepath.Join("a-locked", "f"),
		"b-secret":                     "--w------- b-secret",
		"z-refused":                    "--w------- z-refused",
	}
	got := unlockedTree(t, tree)
	for rel, w := range want {
		if got[rel] != w {
			t.Errorf("%s = %q, want %q", rel, got[rel], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the source holds %v, want %v", got, want)
	}
}

// A file that shrinks between the copy's first look at it and its open is
// copied at the size it has when opened, not padded out with zeros to the
// size it had. Not parallel: it replaces moveRename and chmodForCopy.
func TestPrivateFileCopyTakesTheSizeOfTheFileItOpens(t *testing.T) {
	srcDir, dstDir := t.TempDir(), t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(srcDir, dstDir) })
	name := filepath.Join(srcDir, uploadsDir, "f.bin")
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	chmodForCopy = func(dir *os.Root, n string, mode fs.FileMode) error {
		if filepath.Base(n) == "f.bin" && mode&0o400 != 0 {
			// Between the copy's Lstat and its open.
			if err := os.Truncate(name, 10); err != nil {
				return err
			}
		}
		return dir.Chmod(n, mode)
	}
	t.Cleanup(func() {
		moveRename = renameBetween
		chmodForCopy = func(dir *os.Root, name string, mode fs.FileMode) error { return dir.Chmod(name, mode) }
	})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Dir(name), 0o750))
	must(os.WriteFile(name, []byte(strings.Repeat("x", 100)), 0o600))
	must(os.Chmod(name, 0o200))
	src, dst := openMoveRoots(t, srcDir, dstDir)

	must(movePrivateDirIfPresent(context.Background(), src, uploadsDir, dst, uploadsDir))
	got := filepath.Join(dstDir, uploadsDir, "f.bin")
	if info, err := os.Lstat(got); err != nil || info.Mode().Perm() != 0o200 {
		t.Fatalf("the copy: %v %v, want mode 0200", info, err)
	}
	must(os.Chmod(got, 0o600))
	if b, err := os.ReadFile(got); err != nil || string(b) != strings.Repeat("x", 10) {
		t.Fatalf("the copy holds %q (%v), want the 10 bytes the file had when opened", b, err)
	}
}

// The recovery of an interrupted swap clears what interrupted moves left in
// the conversation directory and in the owner's stash, even when no
// directory is moved back. And when a move across filesystems stopped
// between its two renames, the owner's attachments are whole in both places:
// the conversation directory's stay, the stashed copy goes, and so the files
// the owner deletes afterwards do not come back. Not parallel: it sets the
// workspace root.
func TestPrivateRecoveryClearsLeftoversAndDropsAStaleWholeCopy(t *testing.T) {
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	s := memberFixture(t, "owner@x.com")
	s.cfg.EmailAttachmentDir = t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(wsRoot, s.cfg.EmailAttachmentDir) })
	conv := &store.Conversation{ID: "conv-stale", UserEmail: "owner@x.com"}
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
	stashDir, err := s.privateWorkspaceStashDir(conv.ID)
	must(err)
	ownerDir := filepath.Join(stashDir, "owner")
	for _, dir := range []string{wsDir, ownerDir} {
		must(os.MkdirAll(filepath.Join(dir, uploadsDir), 0o750))
		must(os.WriteFile(filepath.Join(dir, uploadsDir, "a.txt"), []byte("owner-a"), 0o600))
		left := filepath.Join(dir, moveTempPrefix+"0123456789abcdef")
		must(os.MkdirAll(filepath.Join(left, "ro"), 0o750))
		must(os.WriteFile(filepath.Join(left, "ro", "f"), []byte("f"), 0o600))
		must(os.Chmod(filepath.Join(left, "ro"), 0o500))
	}
	must(os.WriteFile(filepath.Join(stashDir, "swap-phase"), []byte("stashing-owner"), 0o600))

	if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
		t.Fatal("the recovery failed")
	}
	if _, err := os.Lstat(ownerDir); !os.IsNotExist(err) {
		t.Fatalf("the owner's stash was kept (a stale copy, or a leftover in it): %v", err)
	}
	if left := moveLeftovers(t, wsDir); len(left) > 0 {
		t.Fatalf("%v was left in the conversation directory", left)
	}
	if b, err := os.ReadFile(filepath.Join(wsDir, uploadsDir, "a.txt")); err != nil || string(b) != "owner-a" {
		t.Fatalf("the owner's attachment = %q, %v", b, err)
	}

	must(os.RemoveAll(filepath.Join(wsDir, uploadsDir)))
	if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
		t.Fatal("a later check failed")
	}
	if _, err := os.Lstat(filepath.Join(wsDir, uploadsDir)); !os.IsNotExist(err) {
		t.Fatalf("the attachments the owner deleted came back: %v", err)
	}
}

// The chat transfer moves every name in the new owner's stashed attachments
// — those that earlier versions gave a move's copy in progress or its source
// on the way out among them — and leaves the workspace's own names be, across
// filesystems as well. What an interrupted transfer left in either directory
// is cleared first. Not parallel: it sets the workspace root and replaces
// moveRename.
func TestTransferMovesNamesItDidNotMakeAndClearsItsLeftovers(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	t.Cleanup(func() { moveRename = renameBetween })
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	s := memberFixture(t, "owner@x.com", "next@x.com")
	s.cfg.EmailAttachmentDir = t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(wsRoot, s.cfg.EmailAttachmentDir) })
	const convID = "conv-tr"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ws, err := tools.EnsureConversationDir(context.Background(), convID)
	must(err)
	_ = ws.Close()
	wsAtt := filepath.Join(wsRoot, convID, uploadsDir)
	must(os.MkdirAll(wsAtt, 0o755))
	ours := map[string]string{"bar.transfer-tmp": "ws-1", "bar.fleet-removing": "ws-2", "bar.fleet-copying": "ws-3"}
	for name, body := range ours {
		must(os.WriteFile(filepath.Join(wsAtt, name), []byte(body), 0o600))
	}
	stashDir, err := s.privateWorkspaceStashDir(convID)
	must(err)
	theirs := filepath.Join(stashDir, "participants", participantDigest("next@x.com"), uploadsDir)
	must(os.MkdirAll(filepath.Join(theirs, "foo"), 0o750))
	must(os.MkdirAll(filepath.Join(theirs, "foo.transfer-tmp"), 0o750))
	for name, body := range map[string]string{
		filepath.Join("foo", "f.txt"):              "f",
		"foo.fleet-removing":                       "r",
		"foo.fleet-copying":                        "c",
		filepath.Join("foo.transfer-tmp", "g.txt"): "g",
		"bar":                    "b",
		moveTempPrefix + "notes": "n",
	} {
		must(os.WriteFile(filepath.Join(theirs, name), []byte(body), 0o600))
	}
	moved := linkTreeSnapshot(t, theirs)
	for _, left := range []string{filepath.Join(theirs, moveTempPrefix+"0123456789abcdef"), filepath.Join(wsAtt, moveTempPrefix+"fedcba9876543210")} {
		must(os.MkdirAll(filepath.Join(left, "ro"), 0o750))
		must(os.WriteFile(filepath.Join(left, "ro", "f"), []byte("left"), 0o600))
		must(os.Chmod(filepath.Join(left, "ro"), 0o500))
	}

	s.promoteParticipantAttachments(context.Background(), convID, "next@x.com")
	for _, dir := range []string{theirs, wsAtt} {
		for _, name := range moveLeftovers(t, dir) {
			if isMoveTempName(name) {
				t.Errorf("%s was left in %s", name, dir)
			}
		}
	}
	if entries, err := os.ReadDir(theirs); err != nil || len(entries) != 0 {
		t.Fatalf("the stash still holds %v (%v)", entries, err)
	}
	got := map[string]bool{}
	for _, line := range strings.Split(linkTreeSnapshot(t, wsAtt), "\n") {
		got[line] = true
	}
	for _, line := range strings.Split(moved, "\n") {
		if !strings.HasPrefix(line, ". ") && !got[line] {
			t.Errorf("%q did not arrive in the workspace", line)
		}
	}
	for name, body := range ours {
		if b, err := os.ReadFile(filepath.Join(wsAtt, name)); err != nil || string(b) != body {
			t.Errorf("the workspace's %s = %q, %v", name, b, err)
		}
	}
}

// Whatever sits under a name a private workspace move gives what it has in
// transit — at the top of the conversation directory or inside attachments/,
// a real leftover or a name made to look like one — is never served, to the
// owner or to a participant, under its own name or through a link to it, and
// is never listed or taken for an output.
func TestMoveLeftoversAreNeverServedOrListed(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	fakeStore := newFakeChatStore()
	fakeStore.users["alice@reklaim.com"] = &store.User{Email: "alice@reklaim.com", Role: "member", TeamID: "reklaim"}
	fakeStore.users["bob@reklaim.com"] = &store.User{Email: "bob@reklaim.com", Role: "member", TeamID: "reklaim"}
	srv := newDefaultChatServer(t, &fakeEngine{}, fakeStore)
	srv.cfg.EmailAttachmentDir = t.TempDir()
	conv, err := fakeStore.CreateConversation(context.Background(), "alice@reklaim.com", "Shared", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fakeStore.SetConversationMultiplayer(context.Background(), "alice@reklaim.com", conv.ID, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	wsDir, err := tools.EnsureWorkspaceDir(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	leftover := moveTempPrefix + "0123456789abcdef"
	files := []string{
		leftover + "/secret.csv",
		moveTempPrefix + "notes/n.csv",
		uploadsDir + "/" + leftover + "/p.csv",
	}
	for _, f := range append([]string{"report.csv"}, files...) {
		p := filepath.Join(wsDir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(leftover+"/secret.csv", filepath.Join(wsDir, "link.csv")); err != nil {
		t.Fatal(err)
	}

	get := func(path, viewer string) int {
		return doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+conv.ID+"/workspace/"+path, viewer, nil).Code
	}
	if code := get("report.csv", "alice@reklaim.com"); code != http.StatusOK {
		t.Fatalf("the owner's GET of an ordinary file = %d, want 200", code)
	}
	for _, viewer := range []string{"alice@reklaim.com", "bob@reklaim.com"} {
		for _, f := range append([]string{"link.csv"}, files...) {
			if code := get(f, viewer); code != http.StatusNotFound {
				t.Errorf("GET %s as %s = %d, want 404", f, viewer, code)
			}
		}
	}
	for _, f := range files {
		if !isPrivateWorkspacePath(f) || !isPrivateWorkspacePath(strings.SplitN(f, "/", 2)[0]) {
			t.Errorf("%s is not private", f)
		}
	}
	files2, _ := walkWorkspaceFiles(context.Background(), conv.ID, 100)
	for _, f := range files2 {
		if strings.Contains(f.Path, moveTempPrefix) {
			t.Errorf("the file list shows %s", f.Path)
		}
	}
}
