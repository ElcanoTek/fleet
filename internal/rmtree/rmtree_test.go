package rmtree

import (
	"os"
	"path/filepath"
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
		rmtreetest.Hostile(t, tree)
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
		check := rmtreetest.Hostile(t, tree)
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
		check := rmtreetest.Hostile(t, tree)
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
		check := rmtreetest.Hostile(t, tree)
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

// A sandbox that swaps a tree for a symbolic link to a directory outside the
// root, after the first removal failed, gets that directory neither changed
// nor removed: the root refuses to resolve a name out of it.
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
	afterLstat = func(name string) {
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
	t.Cleanup(func() { afterLstat = nil })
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
	afterLstat = func(name string) {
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
	t.Cleanup(func() { afterLstat = nil })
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
