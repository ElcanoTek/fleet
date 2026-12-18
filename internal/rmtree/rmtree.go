// Package rmtree removes a directory tree a sandboxed process may have
// written, also when that process made parts of it read-only or
// unsearchable.
//
// The sandbox runs as the owner of what it writes (rootless Podman with
// --userns=keep-id, or a pod running as the workspace's owner) and can chmod
// it: `chmod -R a-w`, `chmod 000 dir`, an archive unpacked with read-only
// modes, a Go module cache (its directories are 0555). Removing an entry
// needs write and search permission on the directory holding it, and listing
// a directory needs read, so a plain RemoveAll stops at the first such
// directory and leaves everything below it on disk. When the tree is a
// deleted account's files, those stay behind.
//
// RemoveAll is the one removal every such tree goes through: account
// deletion and its maintenance retries (internal/accountdelete), the
// participant stashes, skills and moves of a multiplayer chat
// (internal/httpapi), the orphan conversation and task workspace sweeps
// (internal/store, internal/sched/storage), a scheduled run's input snapshot
// (internal/scheduledrun), per-run git worktrees (internal/worktree) and the
// staged skills directory (internal/clientconfig).
//
// The removal itself never follows a symbolic link: it is os.Root.RemoveAll,
// which unlinks a link instead of descending it. The permission repair is for
// directories, and adds only owner bits (the server's own user's). It reaches
// each directory through its parent's opened directory: it Lstats the name,
// adds the missing bits with os.Root.Chmod, and opens "<name>/." only if that
// is the very directory the Lstat saw, so a link or a FIFO swapped in is
// neither walked nor waited on. os.Root.Chmod resolves the name again, though:
// a directory swapped for a link between the Lstat and the Chmod has the mode
// meant for the directory (its own plus owner read, write and search) set on
// the link's target instead, when the target is below the same opened
// directory (a target outside it is refused). For a directory below the tree's
// name that opened directory is part of the tree, which is being removed
// anyway; for the tree itself it is the directory holding the tree. Every
// caller holds its trees in a directory no sandbox can write (the upload,
// stash, workspace, run and staged-skills roots), so no link can be swapped in
// there, or in a workspace the sandbox already writes as the same user (a
// conversation's workspace, a run's worktrees), where it could change those
// modes itself.
//
// What the process may not change (another user's directory, an immutable
// file, a mount point) is left and reported by the removal's error, which
// names the tree by its full path.
package rmtree

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// RemoveAll removes name inside root (a path in it) and everything below
// it, like root.RemoveAll: a name that is not there is not an error, and a
// symbolic link is removed, never followed. When the plain removal fails,
// name and every directory below it that lacks owner read, write or search
// permission get them, top down, each through its parent's opened directory
// (a directory is opened only after an Lstat shows a directory, and must be
// that very directory: a link or a FIFO swapped in is neither followed nor
// waited on), and the removal is tried once more. The error is that second
// removal's, naming the tree by root's name joined with name: what is still
// there, and why.
//
// The directories name passes through on the way (all but its last element)
// are resolved by root, which follows no link out of it; they are not
// changed. A name that is the root itself or leaves it ("", ".", "..", an
// absolute path) is refused before anything is changed.
func RemoveAll(root *os.Root, name string) error {
	clean := filepath.Clean(name)
	if clean == "." || !filepath.IsLocal(name) {
		return &fs.PathError{Op: "RemoveAll", Path: filepath.Join(root.Name(), name), Err: fs.ErrInvalid}
	}
	if err := root.RemoveAll(name); err == nil {
		return nil
	}
	parent, base := root, clean
	if dir, file := filepath.Split(clean); dir != "" {
		p, err := root.OpenRoot(dir)
		if err != nil {
			return located(root, root.RemoveAll(name))
		}
		defer p.Close()
		parent, base = p, file
	}
	if dir := openForRepair(parent, base); dir != nil {
		repairBelow(dir)
		_ = dir.Close()
	}
	return located(parent, parent.RemoveAll(base))
}

// located gives a removal error the tree's full name: os.Root.RemoveAll
// names only the name it was given, relative to the root, so a log line or a
// warning would not say which tree is stuck.
func located(root *os.Root, err error) error {
	var pe *fs.PathError
	if !errors.As(err, &pe) || filepath.IsAbs(pe.Path) {
		return err
	}
	return &fs.PathError{Op: pe.Op, Path: filepath.Join(root.Name(), pe.Path), Err: pe.Err}
}

// RemoveAllPath is RemoveAll for the tree at path: its parent directory is
// opened by path (that is the caller's own, trusted part of the path) and
// the last element removed inside it. A parent that is not there has nothing
// to remove.
func RemoveAllPath(path string) error {
	path = filepath.Clean(path)
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()
	return RemoveAll(root, filepath.Base(path))
}

// openForRepair gives the directory name inside parent owner read, write
// and search permission if it lacks any of them, and opens it. Anything else
// at name — a symbolic link, a file — is left alone (nil): the removal
// unlinks it. The open goes through "<name>/.": name is opened as a
// directory, so a FIFO swapped in fails at once instead of blocking, and the
// directory opened must be the one the Lstat saw (os.SameFile), so a link
// swapped in between is not walked.
func openForRepair(parent *os.Root, name string) *os.Root {
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() {
		return nil
	}
	if perm := info.Mode().Perm(); perm&0o700 != 0o700 {
		if beforeChmod != nil {
			beforeChmod(name)
		}
		_ = parent.Chmod(name, perm|0o700) // best effort: what stays in the way is the removal's error
	}
	if beforeOpen != nil {
		beforeOpen(name)
	}
	dir, err := parent.OpenRoot(name + string(filepath.Separator) + ".")
	if err != nil {
		return nil
	}
	if got, err := dir.Stat("."); err != nil || !os.SameFile(info, got) {
		_ = dir.Close()
		return nil
	}
	return dir
}

// repairBelow runs openForRepair on every directory below dir, depth first.
// A directory that cannot be listed is skipped: the removal reports it.
func repairBelow(dir *os.Root) {
	f, err := dir.Open(".")
	if err != nil {
		return
	}
	entries, _ := f.ReadDir(-1) // what was read before an error is still repaired
	_ = f.Close()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if sub := openForRepair(dir, e.Name()); sub != nil {
			repairBelow(sub)
			_ = sub.Close()
		}
	}
}

// Test seams in openForRepair, nil in production: beforeChmod runs between a
// directory's Lstat and its Chmod (only when its mode lacks owner bits),
// beforeOpen between the Chmod and its open.
var beforeChmod, beforeOpen func(name string)
