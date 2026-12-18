package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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
// the conversation directory and in the owner's stash, and brings the
// owner's stashed attachments back over whatever the conversation directory
// holds at their name: the same files (a move across filesystems stopped
// between its two renames), or what the sandbox made there — a directory, a
// file, a symbolic link, which is removed and never followed. The stash
// is then gone, so the files the owner deletes afterwards do not come back.
// Not parallel: it sets the workspace root.
func TestPrivateRecoveryClearsLeftoversAndBringsTheStashedCopyBack(t *testing.T) {
	cases := []struct {
		name string
		put  func(att, outside string) error // what the conversation directory holds at attachments/
	}{
		{"the same files", func(att, _ string) error {
			if err := os.Mkdir(att, 0o750); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(att, "a.txt"), []byte("owner-a"), 0o600)
		}},
		{"a directory of the sandbox's", func(att, _ string) error {
			if err := os.Mkdir(att, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(att, "s.txt"), []byte("sandbox"), 0o644)
		}},
		{"a file", func(att, _ string) error { return os.WriteFile(att, []byte("sandbox"), 0o644) }},
		{"a symbolic link", func(att, outside string) error { return os.Symlink(outside, att) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
			att := filepath.Join(wsDir, uploadsDir)
			stashDir, err := s.privateWorkspaceStashDir(conv.ID)
			must(err)
			ownerDir := filepath.Join(stashDir, "owner")
			must(os.MkdirAll(filepath.Join(ownerDir, uploadsDir), 0o750))
			must(os.WriteFile(filepath.Join(ownerDir, uploadsDir, "a.txt"), []byte("owner-a"), 0o600))
			ownerAtt := linkTreeSnapshot(t, filepath.Join(ownerDir, uploadsDir))
			outside := t.TempDir()
			must(os.WriteFile(filepath.Join(outside, "x.txt"), []byte("x"), 0o600))
			must(tc.put(att, outside))
			for _, dir := range []string{wsDir, ownerDir} {
				left := filepath.Join(dir, moveTempPrefix+"0123456789abcdef")
				must(os.MkdirAll(filepath.Join(left, "ro"), 0o750))
				must(os.WriteFile(filepath.Join(left, "ro", "f"), []byte("f"), 0o600))
				must(os.Chmod(filepath.Join(left, "ro"), 0o500))
			}
			must(os.WriteFile(filepath.Join(stashDir, "swap-phase"), []byte("restoring-owner"), 0o600))

			if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
				t.Fatal("the recovery failed")
			}
			if got := linkTreeSnapshot(t, att); got != ownerAtt {
				t.Fatalf("the owner's attachments after recovery:\n%s\nwant the stashed ones\n%s", got, ownerAtt)
			}
			if _, err := os.Lstat(ownerDir); !os.IsNotExist(err) {
				t.Fatalf("the owner's stash was kept: %v", err)
			}
			if left := moveLeftovers(t, wsDir); len(left) > 0 {
				t.Fatalf("%v was left in the conversation directory", left)
			}
			if b, err := os.ReadFile(filepath.Join(outside, "x.txt")); err != nil || string(b) != "x" {
				t.Fatalf("the link's target was touched: %q, %v", b, err)
			}

			must(os.RemoveAll(att))
			if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
				t.Fatal("a later check failed")
			}
			if _, err := os.Lstat(att); !os.IsNotExist(err) {
				t.Fatalf("the attachments the owner deleted came back: %v", err)
			}
		})
	}
}

// sameDir reports whether the open directory root is the directory at path.
func sameDir(t *testing.T, root *os.Root, path string) bool {
	t.Helper()
	a, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(path)
	return err == nil && os.SameFile(a, b)
}

// A sandbox process can outlive the participant's turn (the persistent REPL
// keeps one across turns, and a pod can still run briefly after it is
// deleted) and make an attachments/ of its own in the conversation directory
// after the participant's has left it and before the owner's is back. The
// owner's stashed attachments come back over it, and are still the owner's
// after the next participant turn, on one filesystem and across two. Not
// parallel: it sets the workspace root and replaces moveRename and
// removeMovedSource.
func TestPrivateRestoreBringsTheOwnersFilesBackOverWhatTheSandboxMade(t *testing.T) {
	t.Cleanup(func() { moveRename, removeMovedSource = renameBetween, removePrivateTree })
	makes := []struct {
		name string
		make func(att string) error
	}{
		{"an empty directory", func(att string) error { return os.Mkdir(att, 0o755) }},
		{"a directory with a file", func(att string) error {
			if err := os.Mkdir(att, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(att, "s.txt"), []byte("sandbox"), 0o644)
		}},
		{"a file", func(att string) error { return os.WriteFile(att, []byte("sandbox"), 0o644) }},
	}
	for _, across := range []bool{false, true} {
		for _, mk := range makes {
			t.Run(fmt.Sprintf("across=%v/%s", across, mk.name), func(t *testing.T) {
				plain := renameBetween
				if across {
					plain = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
				}
				moveRename, removeMovedSource = plain, removePrivateTree
				wsRoot := t.TempDir()
				t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
				s := memberFixture(t, "owner@x.com", "part@x.com")
				s.cfg.EmailAttachmentDir = t.TempDir()
				t.Cleanup(func() { chmodTreeWritable(wsRoot, s.cfg.EmailAttachmentDir) })
				conv := &store.Conversation{ID: "conv-sandbox", UserEmail: "owner@x.com"}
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
				att := filepath.Join(wsDir, uploadsDir)
				must(os.MkdirAll(filepath.Join(att, "ro"), 0o750))
				must(os.WriteFile(filepath.Join(att, "a.txt"), []byte("owner-a"), 0o600))
				must(os.WriteFile(filepath.Join(att, "ro", "b.txt"), []byte("owner-b"), 0o600))
				must(os.Chmod(filepath.Join(att, "ro"), 0o500))
				ownerAtt := linkTreeSnapshot(t, att)
				stashDir, err := s.privateWorkspaceStashDir(conv.ID)
				must(err)
				ownerDir := filepath.Join(stashDir, "owner")
				partAttDir := filepath.Join(stashDir, "participants", participantDigest("part@x.com"), uploadsDir)

				must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
				must(os.MkdirAll(att, 0o755))
				must(os.WriteFile(filepath.Join(att, "p.txt"), []byte("part-p"), 0o600))
				partAtt := linkTreeSnapshot(t, att)

				// The sandbox makes its entry as soon as the participant's
				// attachments have left the conversation directory: after the
				// rename on one filesystem, after the source's removal across.
				made := false
				sandbox := func(root *os.Root) {
					if !made && sameDir(t, root, wsDir) {
						made = true
						must(mk.make(att))
					}
				}
				if across {
					removeMovedSource = func(root *os.Root, name string) error {
						err := removePrivateTree(root, name)
						sandbox(root)
						return err
					}
				} else {
					moveRename = func(src *os.Root, srcName string, dst *os.Root, dstName string) error {
						err := renameBetween(src, srcName, dst, dstName)
						if err == nil && srcName == uploadsDir {
							sandbox(src)
						}
						return err
					}
				}
				s.restoreTurnPrivateWorkspace(conv, "part@x.com")
				moveRename, removeMovedSource = plain, removePrivateTree
				if !made {
					t.Fatal("the sandbox made nothing: the restore moved no attachments out")
				}
				check := func(when string) {
					t.Helper()
					if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
						t.Fatalf("%s: the owner's files count as swapped out", when)
					}
					if got := linkTreeSnapshot(t, att); got != ownerAtt {
						t.Fatalf("%s: the owner's attachments:\n%s\nwant\n%s", when, got, ownerAtt)
					}
					if _, err := os.Lstat(ownerDir); !os.IsNotExist(err) {
						t.Fatalf("%s: the owner's stash is still there: %v", when, err)
					}
					if got := linkTreeSnapshot(t, partAttDir); got != partAtt {
						t.Fatalf("%s: the participant's stashed attachments:\n%s\nwant\n%s", when, got, partAtt)
					}
				}
				check("after the turn")
				must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
				s.restoreTurnPrivateWorkspace(conv, "part@x.com")
				check("after the next participant turn")
			})
		}
	}
}

// A swap reads each directory it moves through for an earlier move's
// leftovers once (clearMoveLeftovers), not once per move: the start of a
// participant's turn, and its end. Not parallel: it sets the workspace root
// and replaces clearMoveLeftovers.
func TestPrivateSwapClearsEachDirectoryOnce(t *testing.T) {
	t.Cleanup(func() { clearMoveLeftovers = removeMoveLeftovers })
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	s := memberFixture(t, "owner@x.com", "part@x.com")
	s.cfg.EmailAttachmentDir = t.TempDir()
	conv := &store.Conversation{ID: "conv-clear", UserEmail: "owner@x.com"}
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
	for _, d := range privateWorkspaceDirs {
		must(os.MkdirAll(filepath.Join(wsDir, d), 0o750))
		must(os.WriteFile(filepath.Join(wsDir, d, "f"), []byte("owner"), 0o600))
	}
	stashDir, err := s.privateWorkspaceStashDir(conv.ID)
	must(err)
	dirs := map[string]string{
		"the conversation directory": wsDir,
		"the owner's stash":          filepath.Join(stashDir, "owner"),
		"the participant's stash":    filepath.Join(stashDir, "participants", participantDigest("part@x.com")),
	}
	// A first turn, so the participant has attachments stashed to bring back.
	must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
	must(os.MkdirAll(filepath.Join(wsDir, uploadsDir), 0o755))
	must(os.WriteFile(filepath.Join(wsDir, uploadsDir, "p"), []byte("part"), 0o600))
	s.restoreTurnPrivateWorkspace(conv, "part@x.com")

	counts := map[string]int{}
	clearMoveLeftovers = func(root *os.Root) error {
		which := "another directory"
		for name, path := range dirs {
			if sameDir(t, root, path) {
				which = name
			}
		}
		counts[which]++
		return removeMoveLeftovers(root)
	}
	want := map[string]int{"the conversation directory": 1, "the owner's stash": 1, "the participant's stash": 1}
	for _, step := range []struct {
		name string
		run  func()
	}{
		{"the turn's start", func() { must(s.activateTurnPrivateWorkspace(conv, "part@x.com")) }},
		{"the turn's end", func() { s.restoreTurnPrivateWorkspace(conv, "part@x.com") }},
	} {
		clear(counts)
		step.run()
		if !maps.Equal(counts, want) {
			t.Errorf("%s cleared %v, want each directory once: %v", step.name, counts, want)
		}
	}
}

// moveStop is what a hook panics with to stop a swap at one of its steps,
// the way a process that stops there leaves it.
type moveStop struct{ at string }

// moveStopper counts the steps of a swap — each rename, each removal of a
// moved source and each name a move takes — and stops the swap at the
// target-th by panicking with moveStop.
type moveStopper struct {
	n, target int
}

func (h *moveStopper) step(what string) {
	h.n++
	if h.n == h.target {
		panic(moveStop{what})
	}
}

// install puts the stopper's hooks in place; on one filesystem a rename is
// a step before it runs and after, across two it fails with EXDEV.
func (h *moveStopper) install(across bool) {
	moveRename = func(src *os.Root, srcName string, dst *os.Root, dstName string) error {
		h.step("rename " + srcName)
		if across {
			return syscall.EXDEV
		}
		err := renameBetween(src, srcName, dst, dstName)
		h.step("after rename " + srcName)
		return err
	}
	renameatNoReplace = func(a int, aName string, b int, bName string) error {
		h.step("rename " + aName + " to " + bName)
		err := renameatNoReplaceSys(a, aName, b, bName)
		h.step("after rename " + aName + " to " + bName)
		return err
	}
	removeMovedSource = func(root *os.Root, name string) error {
		h.step("remove " + name)
		if f, err := root.Open(name); err == nil {
			names, _ := f.Readdirnames(-1)
			_ = f.Close()
			if len(names) > 0 {
				_ = removePrivateTree(root, filepath.Join(name, names[0]))
				h.step("halfway through removing " + name)
			}
		}
		return removePrivateTree(root, name)
	}
	newMoveTempName = func() (string, error) {
		h.step("a temp name")
		return freshMoveTempName()
	}
}

// freshMoveTempName is the newMoveTempName the package starts with.
var freshMoveTempName = newMoveTempName

// stopsAt runs f and returns the step a moveStop stopped it at, or "" when
// it ran to the end.
func stopsAt(f func()) (at string) {
	defer func() {
		if r := recover(); r != nil {
			stop, ok := r.(moveStop)
			if !ok {
				panic(r)
			}
			at = stop.at
		}
	}()
	f()
	return ""
}

// A participant's turn, its start and its end, stopped at every step of its
// moves in turn (a process stopping there), then recovered as a restarted
// process does: the owner's attachments and skills are whole in the
// conversation directory with their modes, the participant's attachments are
// whole in their stash, nothing is left at a name of a move's, and the next
// turn runs clean — on one filesystem and across two. Not parallel: it sets
// the workspace root and replaces the move's hooks.
func TestPrivateSwapRecoversFromAStopAtEveryStep(t *testing.T) {
	t.Cleanup(func() {
		moveRename, renameatNoReplace, removeMovedSource, newMoveTempName = renameBetween, renameatNoReplaceSys, removePrivateTree, freshMoveTempName
	})
	for _, across := range []bool{false, true} {
		plain := renameBetween
		if across {
			plain = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
		}
		unhook := func() {
			moveRename, renameatNoReplace, removeMovedSource, newMoveTempName = plain, renameatNoReplaceSys, removePrivateTree, freshMoveTempName
		}
		// One server for every step: its database is the slow part of the
		// fixture, and each step has a conversation and directories of its own.
		s := memberFixture(t, "owner@x.com", "part@x.com")
		for k := 1; ; k++ {
			stopped := true
			t.Run(fmt.Sprintf("across=%v/step=%d", across, k), func(t *testing.T) {
				unhook()
				wsRoot := t.TempDir()
				t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
				s.cfg.EmailAttachmentDir = t.TempDir()
				t.Cleanup(func() { chmodTreeWritable(wsRoot, s.cfg.EmailAttachmentDir) })
				conv := &store.Conversation{ID: fmt.Sprintf("conv-stop-%v-%d", across, k), UserEmail: "owner@x.com"}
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
				att := filepath.Join(wsDir, uploadsDir)
				skills := filepath.Join(wsDir, userSkillsRoot)
				must(os.MkdirAll(filepath.Join(att, "ro"), 0o750))
				must(os.WriteFile(filepath.Join(att, "a.txt"), []byte("owner-a"), 0o600))
				must(os.WriteFile(filepath.Join(att, "ro", "b.txt"), []byte("owner-b"), 0o600))
				must(os.Chmod(filepath.Join(att, "ro"), 0o500))
				must(os.MkdirAll(filepath.Join(skills, "s1"), 0o750))
				must(os.WriteFile(filepath.Join(skills, "s1", "SKILL.md"), []byte("owner-skill"), 0o600))
				ownerAtt, ownerSkills := linkTreeSnapshot(t, att), linkTreeSnapshot(t, skills)
				stashDir, err := s.privateWorkspaceStashDir(conv.ID)
				must(err)
				partDir := filepath.Join(stashDir, "participants", participantDigest("part@x.com"))

				// A first turn, clean: the participant has p1 stashed.
				must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
				must(os.MkdirAll(att, 0o755))
				must(os.WriteFile(filepath.Join(att, "p1.txt"), []byte("part-p1"), 0o600))
				s.restoreTurnPrivateWorkspace(conv, "part@x.com")

				// The turn stopped at step k: its start, or its end once the
				// participant has written p2.
				h := &moveStopper{target: k}
				h.install(across)
				at := stopsAt(func() { must(s.activateLockedPrivateWorkspace(conv, "part@x.com", func() {})) })
				wroteP2 := false
				if at == "" {
					must(os.MkdirAll(att, 0o755))
					must(os.WriteFile(filepath.Join(att, "p2.txt"), []byte("part-p2"), 0o600))
					wroteP2 = true
					at = stopsAt(func() { s.restoreTurnPrivateWorkspace(conv, "part@x.com") })
				}
				unhook()
				if at == "" {
					stopped = false
					return // past the last step
				}
				// The process stops: what it held in memory is gone.
				s.clearParticipantWorkspaceActive(conv.ID)
				check := func(when string) {
					t.Helper()
					if s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail) {
						t.Fatalf("stopped at %q: %s: the recovery failed", at, when)
					}
					if got := linkTreeSnapshot(t, att); got != ownerAtt {
						t.Errorf("stopped at %q: %s: the owner's attachments:\n%s\nwant\n%s", at, when, got, ownerAtt)
					}
					if got := linkTreeSnapshot(t, skills); got != ownerSkills {
						t.Errorf("stopped at %q: %s: the owner's skills:\n%s\nwant\n%s", at, when, got, ownerSkills)
					}
					wantPart := map[string]string{"p1.txt": "part-p1"}
					if wroteP2 {
						wantPart["p2.txt"] = "part-p2"
					}
					for name, content := range wantPart {
						if b, err := os.ReadFile(filepath.Join(partDir, uploadsDir, name)); err != nil || string(b) != content {
							t.Errorf("stopped at %q: %s: the participant's %s in their stash = %q, %v", at, when, name, b, err)
						}
					}
					for _, dir := range []string{wsDir, filepath.Join(stashDir, "owner"), partDir} {
						if left := moveLeftovers(t, dir); len(left) > 0 {
							t.Errorf("stopped at %q: %s: %v left in %s", at, when, left, dir)
						}
					}
				}
				check("after the recovery")
				must(s.activateTurnPrivateWorkspace(conv, "part@x.com"))
				s.restoreTurnPrivateWorkspace(conv, "part@x.com")
				check("after the next turn")
			})
			if !stopped {
				t.Logf("across=%v: stopped at each of %d steps", across, k-1)
				if k < 10 {
					t.Fatalf("across=%v: the turn ran to its end after %d steps; the hooks are not on its path", across, k-1)
				}
				break
			}
			if k > 500 {
				t.Fatalf("across=%v: the turn never ran to its end", across)
			}
		}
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
