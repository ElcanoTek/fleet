// Package rmtreetest builds, for the tests of every caller of rmtree, the
// tree a sandboxed process can leave that a plain removal cannot remove.
package rmtreetest

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// ReadOnlyTree fills dir, an existing directory, with what a sandboxed process
// can leave in a tree it writes, and returns the check a test runs once the
// code under test has removed dir:
//
//   - ro/ (0500) holding a file and ro/deep/ (0500) holding another;
//   - none/ (0000) holding a file and an empty directory;
//   - blank, a file with mode 0000;
//   - out and ro/out, symbolic links to a directory outside dir, which is
//     0555 and holds keep.txt;
//   - and dir itself made 0500.
//
// The check fails t unless dir is gone and the directory outside it is
// untouched: still there, its mode and keep.txt's content unchanged. A plain
// RemoveAll fails on this tree (with EACCES) and removes nothing in it. Seed
// dir first: nothing can be added to it after.
//
// Root ignores directory permissions, so ReadOnlyTree skips the test when run as
// root: the tree would prove nothing. A cleanup gives the directories left
// under dir and under the test's temporary directories their owner
// permissions back, so t.TempDir can remove whatever a failing test leaves.
func ReadOnlyTree(t testing.TB, dir string) (check func(t testing.TB)) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop root")
	}
	temp := t.TempDir()
	outside := filepath.Join(temp, "outside")
	mkdir(t, outside)
	write(t, filepath.Join(outside, "keep.txt"), "not the tree's", 0o600)
	chmod(t, outside, 0o555)
	// The code under test may have moved the tree (renamed it aside) before
	// failing: everything under the test's temporary directories is
	// restored, and dir wherever else it is.
	t.Cleanup(func() { restore(filepath.Dir(temp)) })
	t.Cleanup(func() { restore(dir) })

	mkdir(t, filepath.Join(dir, "ro", "deep"))
	write(t, filepath.Join(dir, "ro", "secret.txt"), "the tree's", 0o600)
	write(t, filepath.Join(dir, "ro", "deep", "secret.txt"), "the tree's", 0o600)
	link(t, outside, filepath.Join(dir, "ro", "out"))
	mkdir(t, filepath.Join(dir, "none", "empty"))
	write(t, filepath.Join(dir, "none", "secret.txt"), "the tree's", 0o600)
	write(t, filepath.Join(dir, "blank"), "the tree's", 0o000)
	link(t, outside, filepath.Join(dir, "out"))
	chmod(t, filepath.Join(dir, "ro", "deep"), 0o500)
	chmod(t, filepath.Join(dir, "ro"), 0o500)
	chmod(t, filepath.Join(dir, "none"), 0o000)
	chmod(t, dir, 0o500)

	return func(t testing.TB) {
		t.Helper()
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("%s is still there (Lstat err %v); left in it: %v", dir, err, Left(dir))
		}
		info, err := os.Stat(outside)
		if err != nil || info.Mode().Perm() != 0o555 {
			t.Errorf("the directory a link in the tree led to was changed: %v, %v", info, err)
		}
		if b, err := readFile(outside, "keep.txt"); err != nil || string(b) != "not the tree's" {
			t.Errorf("the file a link in the tree led to was changed: %q, %v", b, err)
		}
	}
}

// Left lists what is under dir, naming a directory that cannot be read
// (with why) instead of its entries, for a failure message.
func Left(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{dir + ": " + err.Error()}
	}
	var out []string
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		out = append(out, path)
		if e.IsDir() {
			out = append(out, Left(path)...)
		}
	}
	return out
}

// readFile reads name in dir through an os.Root, which follows no link out
// of dir.
func readFile(dir, name string) ([]byte, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.ReadFile(name)
}

// restore gives every directory under dir (dir included) owner rwx, so the
// test's temporary directory can be removed.
func restore(dir string) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	_ = os.Chmod(dir, 0o700) //nolint:gosec // a directory: the owner needs search to remove what is in it
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			restore(filepath.Join(dir, e.Name()))
		}
	}
}

func mkdir(t testing.TB, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func write(t testing.TB, path, content string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	chmod(t, path, mode)
}

func link(t testing.TB, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func chmod(t testing.TB, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
