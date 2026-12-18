package rmtree

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/rmtree/rmtreetest"
)

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

// The tree a sandbox can leave (read-only and unsearchable directories, a
// mode-0000 file, links out of it) is removed whole, at a name in the root
// and at a path below it, and nothing a link led to is touched. A plain
// removal leaves the tree there.
func TestRemoveAllRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	t.Run("a plain removal fails", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		tree := filepath.Join(base, "tree")
		mkdir(t, tree)
		rmtreetest.ReadOnlyTree(t, tree)
		if err := openRoot(t, base).RemoveAll("tree"); err == nil {
			t.Fatal("a plain RemoveAll removed the tree: the test tree proves nothing")
		}
		if _, err := os.Lstat(tree); err != nil {
			t.Fatalf("the tree is gone after a plain RemoveAll failed: %v", err)
		}
	})
	t.Run("a name in the root", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		tree := filepath.Join(base, "tree")
		mkdir(t, tree)
		check := rmtreetest.ReadOnlyTree(t, tree)
		if err := RemoveAll(openRoot(t, base), "tree"); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
	t.Run("a path in the root", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		tree := filepath.Join(base, "participants", "digest")
		mkdir(t, tree)
		check := rmtreetest.ReadOnlyTree(t, tree)
		if err := RemoveAll(openRoot(t, base), filepath.Join("participants", "digest")); err != nil {
			t.Fatal(err)
		}
		check(t)
		if _, err := os.Stat(filepath.Join(base, "participants")); err != nil {
			t.Errorf("the directory above the tree went too: %v", err)
		}
	})
	t.Run("a path", func(t *testing.T) {
		t.Parallel()
		tree := filepath.Join(t.TempDir(), "tree")
		mkdir(t, tree)
		check := rmtreetest.ReadOnlyTree(t, tree)
		if err := RemoveAllPath(tree); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
}

// What is not there is nothing to remove, as for os.RemoveAll.
func TestRemoveAllOfNothing(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	if err := RemoveAll(openRoot(t, base), "missing"); err != nil {
		t.Errorf("a missing name: %v", err)
	}
	if err := RemoveAll(openRoot(t, base), filepath.Join("missing", "below")); err != nil {
		t.Errorf("a name below a missing directory: %v", err)
	}
	if err := RemoveAllPath(filepath.Join(base, "missing", "below")); err != nil {
		t.Errorf("a path whose parent is missing: %v", err)
	}
}

// A symbolic link at the name is removed, never followed: what it points at
// keeps its files and its mode, also when the removal had to repair modes.
func TestRemoveAllRemovesALinkNotItsTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	mkdir(t, filepath.Join(victim, "sub"))
	if err := os.WriteFile(filepath.Join(victim, "sub", "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(victim, "sub"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(victim, "sub"), 0o700) })
	if err := os.Symlink(victim, filepath.Join(base, "tree")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAll(openRoot(t, base), "tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(base, "tree")); !os.IsNotExist(err) {
		t.Errorf("the link is still there (err %v)", err)
	}
	if info, err := os.Stat(filepath.Join(victim, "sub")); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the link's target was changed: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(victim, "sub", "keep.txt")); err != nil {
		t.Errorf("the link's target lost its file: %v", err)
	}
}

// A tree swapped for a symbolic link to a directory outside the root, after
// the first removal failed and its mode was repaired, gets that directory
// neither changed nor removed: the root refuses to resolve a name out of it.
func TestRemoveAllLinkSwappedInCannotLeaveTheRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	base := t.TempDir()
	tree := filepath.Join(base, "tree")
	mkdir(t, filepath.Join(tree, "locked"))
	if err := os.Chmod(filepath.Join(tree, "locked"), 0o500); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	mkdir(t, filepath.Join(victim, "sub"))
	if err := os.WriteFile(filepath.Join(victim, "sub", "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(victim, "sub"), 0o500); err != nil {
		t.Fatal(err)
	}
	moved := tree + ".moved"
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(moved, "locked"), 0o700)
		_ = os.Chmod(filepath.Join(victim, "sub"), 0o700)
	})
	beforeOpen = func(name string) {
		if name != "tree" {
			return
		}
		if err := os.Rename(tree, moved); err != nil {
			t.Errorf("rename: %v", err)
			return
		}
		if err := os.Symlink(victim, tree); err != nil {
			t.Errorf("symlink: %v", err)
		}
	}
	t.Cleanup(func() { beforeOpen = nil })
	_ = RemoveAll(openRoot(t, base), "tree")
	if info, err := os.Stat(filepath.Join(victim, "sub")); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the directory outside the root was changed: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(victim, "sub", "keep.txt")); err != nil {
		t.Errorf("the file outside the root was removed: %v", err)
	}
}

// A tree swapped for a FIFO between its Lstat and its open (the repair pass,
// after a first removal failed) does not hang the removal: opening a FIFO
// with no writer would block forever.
func TestRemoveAllFIFOSwappedInDoesNotHang(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	base := t.TempDir()
	tree := filepath.Join(base, "tree")
	locked := filepath.Join(tree, "locked")
	mkdir(t, locked)
	if err := os.WriteFile(filepath.Join(locked, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A read-only directory makes the first RemoveAll fail, so the repair
	// pass (Lstat, then open) runs.
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	moved := tree + ".moved"
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(moved, "locked"), 0o700) })
	beforeOpen = func(name string) {
		if name != "tree" {
			return
		}
		if err := os.Rename(tree, moved); err != nil {
			t.Errorf("rename: %v", err)
			return
		}
		if err := syscall.Mkfifo(tree, 0o600); err != nil {
			t.Errorf("mkfifo: %v", err)
		}
	}
	t.Cleanup(func() { beforeOpen = nil })
	done := make(chan error, 1)
	go func() { done <- RemoveAll(openRoot(t, base), "tree") }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if w, err := os.OpenFile(tree, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("RemoveAll blocked on a FIFO swapped in for the tree")
	}
}

// What the process may not change is reported: the removal's error says the
// tree is still there, and nothing is claimed removed.
func TestRemoveAllReportsWhatItCannotRemove(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	mkdir(t, filepath.Join(parent, "tree"))
	// The directory holding the tree is not the tree's: it is not repaired,
	// so the tree cannot be unlinked from it.
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	if err := RemoveAll(openRoot(t, base), filepath.Join("parent", "tree")); err == nil {
		t.Fatal("RemoveAll reported success for a tree it could not remove")
	}
	if info, err := os.Stat(parent); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the directory above the tree was changed: %v, %v", info, err)
	}
	if err := RemoveAllPath(filepath.Join(parent, "tree")); err == nil {
		t.Fatal("RemoveAllPath reported success for a tree it could not remove")
	}
}

// swapForLink renames the directory at path aside and puts a symbolic link
// to target in its place; a cleanup gives what was moved its modes back.
func swapForLink(t *testing.T, path, target string) {
	t.Helper()
	moved := path + ".moved"
	if err := os.Rename(path, moved); err != nil {
		t.Errorf("rename: %v", err)
		return
	}
	t.Cleanup(func() { restoreModes(moved) })
	if err := os.Symlink(target, path); err != nil {
		t.Errorf("symlink: %v", err)
	}
}

// restoreModes gives dir and every directory below it owner rwx, so
// t.TempDir can remove it.
func restoreModes(dir string) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	_ = os.Chmod(dir, 0o700)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			restoreModes(filepath.Join(dir, e.Name()))
		}
	}
}

// lockedTree makes base/tree, mode 0500 with a file in it, so the first
// removal fails and the tree's own mode is repaired.
func lockedTree(t *testing.T, base string) string {
	t.Helper()
	tree := filepath.Join(base, "tree")
	mkdir(t, tree)
	if err := os.WriteFile(filepath.Join(tree, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tree, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restoreModes(tree) })
	return tree
}

// readOnlyDir makes dir holding sub/keep.txt, sub and dir made 0500, and
// returns a check that both keep that mode and the file.
func readOnlyDir(t *testing.T, dir string) func(t *testing.T) {
	t.Helper()
	mkdir(t, filepath.Join(dir, "sub"))
	if err := os.WriteFile(filepath.Join(dir, "sub", "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(dir, "sub"), dir} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { restoreModes(dir) })
	return func(t *testing.T) {
		t.Helper()
		for _, d := range []string{dir, filepath.Join(dir, "sub")} {
			info, err := os.Lstat(d)
			if err != nil {
				t.Errorf("%s: %v", d, err)
			} else if info.Mode().Perm() != 0o500 {
				t.Errorf("%s was changed: mode %o, want 500", d, info.Mode().Perm())
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, "sub", "keep.txt")); err != nil {
			t.Errorf("a file the link led to was removed: %v", err)
		}
	}
}

// A tree swapped for a symbolic link to a directory outside the root between
// its Lstat and the Chmod that repairs its mode: the Chmod goes through the
// root, which refuses to resolve the link out of it, so that directory keeps
// its mode, whether the link is absolute or relative.
func TestRemoveAllLinkSwappedInBeforeTheChmodCannotLeaveTheRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	for _, tc := range []struct {
		name   string
		target func(outside string) string
	}{
		{"absolute", func(outside string) string { return outside }},
		{"relative", func(string) string { return filepath.Join("..", "outside") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := t.TempDir()
			base := filepath.Join(top, "base")
			mkdir(t, base)
			outside := filepath.Join(top, "outside")
			check := readOnlyDir(t, outside)
			tree := lockedTree(t, base)
			swapped := false
			beforeChmod = func(name string) {
				if name != "tree" || swapped {
					return
				}
				swapped = true
				swapForLink(t, tree, tc.target(outside))
			}
			t.Cleanup(func() { beforeChmod = nil })
			_ = RemoveAll(openRoot(t, base), "tree")
			if !swapped {
				t.Fatal("the removal never repaired the tree's mode: the test proves nothing")
			}
			check(t)
		})
	}
}

// A tree swapped for a symbolic link to another directory inside the root
// after its mode was repaired, before it is opened: the directory opened is
// not the one the Lstat saw, so nothing below it is repaired. The directory
// the link leads to, and the one inside it, keep their modes.
func TestRemoveAllDirectorySwappedForALinkIsNotWalked(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	base := t.TempDir()
	check := readOnlyDir(t, filepath.Join(base, "sibling"))
	tree := lockedTree(t, base)
	swapped := false
	beforeOpen = func(name string) {
		if name != "tree" || swapped {
			return
		}
		swapped = true
		swapForLink(t, tree, "sibling")
	}
	t.Cleanup(func() { beforeOpen = nil })
	if err := RemoveAll(openRoot(t, base), "tree"); err != nil {
		t.Errorf("removing the link swapped in: %v", err)
	}
	if !swapped {
		t.Fatal("the removal never reached the open: the test proves nothing")
	}
	check(t)
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Errorf("the link swapped in is still there (err %v)", err)
	}
}

// A name that is the root itself, or leaves it, is refused before anything
// is changed: the root's mode and its files stay.
func TestRemoveAllRefusesTheRootItself(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	base := t.TempDir()
	dir := filepath.Join(base, "dir")
	check := readOnlyDir(t, dir)
	root := openRoot(t, dir)
	for _, name := range []string{"", ".", "..", "sub/..", "../dir", dir} {
		err := RemoveAll(root, name)
		if !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("RemoveAll(root, %q) = %v, want it refused", name, err)
		}
	}
	check(t)
}

// The error names the tree by its full path, not just the name inside the
// root: a warning or a log line says which tree is still there.
func TestRemoveAllErrorNamesTheTree(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	mkdir(t, filepath.Join(parent, "tree", "sub"))
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	want := filepath.Join(parent, "tree")
	for name, err := range map[string]error{
		"RemoveAll, a name in the root": RemoveAll(openRoot(t, parent), "tree"),
		"RemoveAll, a path in the root": RemoveAll(openRoot(t, base), filepath.Join("parent", "tree")),
		"RemoveAllPath":                 RemoveAllPath(want),
	} {
		var pe *fs.PathError
		if !errors.As(err, &pe) || pe.Path != want || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one naming %s", name, err, want)
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: error %v lost its cause", name, err)
		}
	}
}
