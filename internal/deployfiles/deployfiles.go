// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

// Package deployfiles puts the operator files embedded in this binary
// (scripts, systemd units, the generic client bundle) on disk, and checks a
// tree extracted earlier against them.
//
// A production box has no fleet source checkout (ADR-0132): what root runs
// there as `fleet update`, `fleet doctor` and `fleet bootstrap` comes out of
// the binary whose release signature was verified, into Dir. So the extraction
// is written for a root caller: it refuses a destination another user could
// redirect or replace, never follows a symlink, and swaps the whole tree in
// with one rename so no reader sees half of one release and half of another.
package deployfiles

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/ElcanoTek/fleet"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/release"
	"github.com/ElcanoTek/fleet/internal/version"
)

// DefaultDir is where a box keeps the extracted tree.
const DefaultDir = "/usr/local/lib/fleet"

// markerName is the file an extracted tree carries. Extract replaces an
// existing directory only when it is there, so a mistyped destination (the
// client bundle, a home directory) is refused instead of swapped away.
const markerName = ".fleet-deploy"

// Dir is the box's operator tree: FLEET_DEPLOY_DIR, else DefaultDir.
func Dir() string {
	if v := strings.TrimSpace(envreg.Get("FLEET_DEPLOY_DIR")); v != "" {
		return v
	}
	return DefaultDir
}

// Extract writes the embedded tree to dst and returns the resolved path.
func Extract(dst string) (string, error) { return extract(fleet.OperatorFiles, dst) }

// Check compares the tree at dst with the embedded one and names the first
// difference ("" when they match). It writes nothing.
func Check(dst string) (string, error) { return check(fleet.OperatorFiles, dst) }

// resolveDst returns dst with its PARENT's symlinks resolved. dst itself must
// not be a symlink, and a ".." in the path as given is refused rather than
// cleaned: root is about to replace a directory, so the caller has to say
// plainly which one.
func resolveDst(dst string) (string, error) {
	if strings.TrimSpace(dst) == "" {
		return "", errors.New("a destination directory is required")
	}
	for _, part := range strings.Split(filepath.ToSlash(dst), "/") {
		if part == ".." {
			return "", fmt.Errorf("%s: refusing a destination with \"..\" in it", dst)
		}
	}
	abs, err := filepath.Abs(dst)
	if err != nil {
		return "", err
	}
	if abs == "/" {
		return "", errors.New("refusing to extract over /")
	}
	if fi, err := os.Lstat(abs); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink — refusing to follow it", abs)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return abs, nil
}

// replaceable reports whether dst may be swapped away: absent, an empty
// directory, or a tree this package wrote.
func replaceable(dst string) (exists bool, err error) {
	fi, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s exists and is not a directory — refusing to replace it", dst)
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		return true, nil
	}
	if m, err := os.Lstat(filepath.Join(dst, markerName)); err != nil || !m.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not empty and was not written by `fleet extract-deploy` (no %s) — refusing to replace it", dst, markerName)
	}
	return true, nil
}

func extract(src fs.FS, dst string) (string, error) {
	dst, err := resolveDst(dst)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // G301: a system directory other users read.
		return "", err
	}
	// The same rule as the install dir: root executes what lands here, so no
	// other user may be able to replace it, through any parent.
	parent, err := release.CheckTrustedDir(filepath.Dir(dst))
	if err != nil {
		return "", err
	}
	dst = filepath.Join(parent, filepath.Base(dst))
	exists, err := replaceable(dst)
	if err != nil {
		return "", err
	}
	// Staged beside dst: the same filesystem, so the swap is a rename. The
	// staging dir is 0700 until it is complete.
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(dst)+".new-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	if err := writeTree(src, staging); err != nil {
		return "", err
	}
	if err := swapIn(staging, dst, exists); err != nil {
		return "", err
	}
	syncDir(parent)
	return dst, nil
}

// writeTree writes every file of src under dir through an os.Root, which
// cannot be led out of dir by a name or a link.
func writeTree(src fs.FS, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	err = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == ".":
			return nil
		case !fs.ValidPath(p) || p == markerName:
			return fmt.Errorf("refusing the file name %q", p)
		case d.IsDir():
			if err := root.Mkdir(p, 0o755); err != nil {
				return err
			}
			return root.Chmod(p, 0o755) // whatever the caller's umask
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file (%v) — refusing it", p, d.Type())
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		return writeFile(root, p, data, fileMode(p))
	})
	if err != nil {
		return err
	}
	// Last, so a tree with a marker is a complete one.
	if err := writeFile(root, markerName, []byte("fleet "+version.Version()+"\n"), 0o644); err != nil {
		return err
	}
	return root.Chmod(".", 0o755)
}

func writeFile(root *os.Root, name string, data []byte, mode fs.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode), f.Sync())
	return errors.Join(err, f.Close())
}

// fileMode restores the one mode bit go:embed drops: scripts/*.sh are run
// directly. Everything else, the sourced scripts/lib/*.sh included, is data.
func fileMode(p string) fs.FileMode {
	if filepath.Dir(p) == "scripts" && strings.HasSuffix(p, ".sh") {
		return 0o755
	}
	return 0o644
}

// exchange atomically swaps two paths. A var so a test can take the fallback.
var exchange = func(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}

// swapIn makes staging live at dst. A script still running from the old tree
// keeps its open file; the caller removes the old tree, which ends up at
// staging.
func swapIn(staging, dst string, exists bool) error {
	if !exists {
		return os.Rename(staging, dst)
	}
	err := exchange(staging, dst)
	if err == nil {
		return nil
	}
	if !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOSYS) && !errors.Is(err, syscall.EOPNOTSUPP) {
		return fmt.Errorf("swap in %s: %w", dst, err)
	}
	// A filesystem without RENAME_EXCHANGE: two renames, with the old tree
	// put back if the second fails.
	old := staging + ".old"
	if err := os.Rename(dst, old); err != nil {
		return err
	}
	if err := os.Rename(staging, dst); err != nil {
		return errors.Join(err, os.Rename(old, dst))
	}
	return os.RemoveAll(old)
}

func check(src fs.FS, dst string) (string, error) {
	dst, err := resolveDst(dst)
	if err != nil {
		return "", err
	}
	dst, err = release.CheckTrustedDir(dst)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return "", err
	}
	defer root.Close()
	seen := map[string]bool{".": true, markerName: true}
	errDiff := errors.New("differs")
	diff := ""
	differs := func(p, why string) error { diff = p + ": " + why; return errDiff }
	err = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		seen[p] = true
		fi, err := root.Lstat(p)
		if err != nil {
			return differs(p, "missing or unreadable")
		}
		want := fs.FileMode(0o755) | fs.ModeDir
		if !d.IsDir() {
			want = fileMode(p)
		}
		if fi.Mode() != want {
			return differs(p, fmt.Sprintf("is %v, not %v", fi.Mode(), want))
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || (st.Uid != 0 && int(st.Uid) != os.Geteuid()) {
			return differs(p, "is owned by another user")
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		if !sameBytes(root, p, data) {
			return differs(p, "has other content")
		}
		return nil
	})
	if err == nil {
		err = fs.WalkDir(root.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !seen[p] {
				return differs(p, "is not part of this release")
			}
			return nil
		})
	}
	if errors.Is(err, errDiff) {
		return diff, nil
	}
	return "", err
}

func sameBytes(root *os.Root, name string, want []byte) bool {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	got, err := io.ReadAll(io.LimitReader(f, int64(len(want))+1))
	return err == nil && bytes.Equal(got, want)
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil { //nolint:gosec // G304: the directory just written to.
		_ = d.Sync()
		_ = d.Close()
	}
}
