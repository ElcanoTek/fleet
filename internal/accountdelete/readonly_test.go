// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package accountdelete

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ElcanoTek/fleet/internal/rmtree/rmtreetest"
)

// A private workspace tree holds what the sandbox wrote into the chat's
// workspace, with the modes it gave it: these tests put a directory the
// sandbox made read-only (and an unsearchable one, a mode-0000 file and a
// link out of the tree) into the deleted account's trees, and expect nothing
// of them on disk afterwards.

// sandboxTree makes dir and fills it with rmtreetest.ReadOnlyTree.
func sandboxTree(t *testing.T, dir string) func(testing.TB) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return rmtreetest.ReadOnlyTree(t, dir)
}

// assertNothingLeft fails t if anything but a directory is left under att,
// or a tree set aside or held.
func assertNothingLeft(t *testing.T, att string) {
	t.Helper()
	_ = filepath.WalkDir(att, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			t.Errorf("%s cannot be read: %v", path, err)
		case IsAside(d.Name()) || IsHeld(d.Name()):
			t.Errorf("%s is left aside or held", path)
		case !d.IsDir():
			t.Errorf("%s is left on disk", path)
		}
		return nil
	})
}

// Deleting an account whose private workspace tree holds what the sandbox
// made read-only leaves nothing of the account on disk, and reports no
// problem. Its uploads the same.
func TestDeleteRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	att := t.TempDir()
	seedFiles(t, att, "gone@x.com")
	digest := Digest("gone@x.com")
	checks := []func(testing.TB){
		sandboxTree(t, filepath.Join(PrivateWorkspaceRoot(att), "conv-1", "participants", digest, "attachments", "unpacked")),
		sandboxTree(t, filepath.Join(PrivateWorkspaceRoot(att), "conv-2", "participants", digest, "attachments")),
		sandboxTree(t, filepath.Join(UploadsDir(att, "gone@x.com"), "tok", "unpacked")),
	}
	res, err := Delete(context.Background(), &fakeStore{}, "gone@x.com", Options{Keys: &fakeKeys{}, AttachmentDir: att})
	if err != nil || len(res.Problems) != 0 {
		t.Fatalf("Delete = %+v, %v; want no problem", res, err)
	}
	for _, check := range checks {
		check(t)
	}
	assertNothingLeft(t, att)
}

// A deletion that lost the race to another deletion of the account removes
// the trees it moved aside, read-only directories and all.
func TestDeleteThatLostARaceRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	att := t.TempDir()
	seedFiles(t, att, "gone@x.com")
	check := sandboxTree(t, filepath.Join(PrivateWorkspaceRoot(att), "conv-1", "participants", Digest("gone@x.com"), "attachments", "unpacked"))
	notFound := errors.New("user not found")
	st := &racedStore{fakeStore: fakeStore{err: notFound}, afterErr: notFound}
	_, err := Delete(context.Background(), st, "gone@x.com", Options{Keys: &fakeKeys{}, AttachmentDir: att,
		ServerSetAside: func(email string) ([]AsideTree, func(), error) {
			aside, err := setAsidePrivateWorkspaces(PrivateWorkspaceRoot(att), email)
			return aside, func() {}, err
		}})
	if err == nil || err.Error() != notFound.Error() {
		t.Fatalf("err = %v, want only the database's %v", err, notFound)
	}
	check(t)
	assertNothingLeft(t, att)
}

// The maintenance pass's removal of an orphan tree: renamed aside, then
// removed whole.
func TestRemoveOrphanTreeRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	att := t.TempDir()
	digest := Digest("gone@x.com")
	participants := filepath.Join(PrivateWorkspaceRoot(att), "conv-1", "participants")
	check := sandboxTree(t, filepath.Join(participants, digest))
	gone, err := RemoveOrphanTree(filepath.Join(participants, digest), digest, func(string) (bool, error) { return false, nil })
	if err != nil || !gone {
		t.Fatalf("RemoveOrphanTree = %v, %v; want removed", gone, err)
	}
	check(t)
	assertNothingLeft(t, att)
}

// asideName is a set-aside name for digest, as SetAside and RemoveOrphanTree
// make one.
func asideName(digest string) string {
	return asidePrefix + digest + "-" + hex.EncodeToString([]byte("8 bytes!"))
}

// The maintenance pass's removal of a tree a deletion or a removal left set
// aside.
func TestRemoveAsideRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	att := t.TempDir()
	participants := filepath.Join(PrivateWorkspaceRoot(att), "conv-1", "participants")
	aside := filepath.Join(participants, asideName(Digest("gone@x.com")))
	check := sandboxTree(t, aside)
	settledLongAgo(t, aside)
	if err := RemoveAside(participants); err != nil {
		t.Fatal(err)
	}
	check(t)
	assertNothingLeft(t, att)
}

// The maintenance pass's removal of a held tree whose account is gone.
func TestResolveHeldInRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	held := filepath.Join(dir, heldPrefix+Digest(heldEmail)+"-"+hex.EncodeToString([]byte(heldID))+"-0011223344556677")
	check := sandboxTree(t, held)
	budget := 10
	st, err := ResolveHeldIn(dir, func(string, func(string) error) (bool, error) { return false, nil }, &budget)
	if err != nil || st != (HeldStats{Removed: 1}) {
		t.Fatalf("stats %+v, err %v; want one removed", st, err)
	}
	check(t)
	assertNothingLeft(t, dir)
}

// A tree whose removal still fails after the deletion committed (an I/O
// error) is reported, and stays under its set-aside name, where the
// maintenance pass removes it, read-only directories and all. Not parallel:
// it replaces removeTree.
func TestDeleteReportsATreeItCouldNotRemoveAndThePassRemovesIt(t *testing.T) {
	att := t.TempDir()
	seedFiles(t, att, "gone@x.com")
	participants := filepath.Join(PrivateWorkspaceRoot(att), "conv-1", "participants")
	digest := Digest("gone@x.com")
	sandboxTree(t, filepath.Join(participants, digest, "attachments", "unpacked"))
	remove := removeTree
	t.Cleanup(func() { removeTree = remove })
	removeTree = func(path string) error {
		if strings.HasPrefix(path, participants+string(filepath.Separator)) {
			return &fs.PathError{Op: "unlinkat", Path: path, Err: syscall.EIO}
		}
		return remove(path)
	}
	res, err := Delete(context.Background(), &fakeStore{}, "gone@x.com", Options{Keys: &fakeKeys{}, AttachmentDir: att})
	removeTree = remove
	if err != nil || len(res.Problems) != 1 || res.Problems[0].Kind != PrivateWorkspacesFailed ||
		!strings.Contains(res.Problems[0].String(), "input/output error") || !strings.Contains(res.Problems[0].String(), "maintenance pass tries again") {
		t.Fatalf("Delete = %+v, %v; want the private workspace failure reported", res, err)
	}
	entries, err := os.ReadDir(participants)
	if err != nil || len(entries) != 1 || !IsAside(entries[0].Name()) {
		t.Fatalf("participants hold %v (err %v), want the tree under its set-aside name", entries, err)
	}
	aside := filepath.Join(participants, entries[0].Name())
	settledLongAgo(t, aside)
	if err := RemoveAside(participants); err != nil {
		t.Fatalf("the maintenance pass could not remove the tree: %v", err)
	}
	assertNothingLeft(t, att)
}
