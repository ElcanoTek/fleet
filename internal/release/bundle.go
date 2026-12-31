// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package release

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Bundle is the client bundle, and what depends on it (the sandbox image and
// the update's stamps, the connectors' Python packages), as a rollback sees it.
//
// `fleet update` moves the bundle before it installs the binary, so a rollback
// that swaps only the binary starts the previous release on a bundle nobody
// checked it with, and that may be the very reason the new one failed
// (ADR-0140). A record is opaque here: this package decides WHEN the bundle is
// recorded and restored, the implementation (internal/admincli) knows how.
type Bundle interface {
	// Capture records the state now, on the same directories as the record
	// like.
	Capture(ctx context.Context, like []byte) ([]byte, error)
	// Follow returns record after an update of the bundle alone, given the
	// record that update began with: where record left the bundle is where that
	// update left it. If the bundle was not where record had left it, someone
	// moved it in between, and record is returned as it is.
	Follow(record, update []byte) []byte
	// Settled returns record for a bundle that was just put back to at: that is
	// where it is left now. Neither reads the bundle: a commit made by hand in
	// the meantime must not pass for the updater's.
	Settled(record, at []byte) []byte
	// Restore puts back the recorded state. changed says whether anything
	// differed. An error means the bundle was left where it is.
	Restore(ctx context.Context, record []byte) (changed bool, err error)
	// Keep drops what was set aside for records other than this one.
	Keep(ctx context.Context, record []byte)
}

// bundleRecordName holds, beside fleet.prev, the record of the bundle that
// binary ran with: the binary's digest on the first line, then the record. A
// record for another binary than fleet.prev is no record, so it does not matter
// where between two files a power loss hits.
const bundleRecordName = "fleet.prev.bundle"

// What a rollback may spend on the bundle: putting it back (git, an image tag
// and one bounded pip run), and each note of where it is (git, podman).
// bundleBudget is added to the rollback's own budget for it.
const (
	BundleRestoreLimit = 5 * time.Minute
	bundleNoteLimit    = 2 * time.Minute
	bundleBudget       = BundleRestoreLimit + 2*bundleNoteLimit
)

// bundleStep bounds one step on the bundle, and never gives it more than half
// of what is left: a git or podman that hangs must not use up the time the
// previous binary needs to start.
func bundleStep(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)/2)
	}
	return context.WithTimeout(ctx, limit)
}

// ErrBundleRolledBack wraps a failed reinstall of the live binary whose client
// bundle was new: the bundle went back to what it was and the service answered
// ready again.
var ErrBundleRolledBack = errors.New("the release did not become ready with the new client bundle; the bundle was put back")

func readBundleRecord(dir string) []byte {
	b, err := os.ReadFile(filepath.Join(dir, bundleRecordName)) //nolint:gosec // G304: a fixed name in the validated install dir.
	if err != nil {
		return nil
	}
	of, record, _ := bytes.Cut(b, []byte("\n"))
	if sum, err := fileSHA256(filepath.Join(dir, prevName)); err != nil || sum != string(of) {
		return nil
	}
	return record
}

// saveBundleRecord writes record as the one of fleet.prev, or removes the
// record when there is none.
func (o *InstallOptions) saveBundleRecord(record []byte) {
	path := filepath.Join(o.InstallDir, bundleRecordName)
	if len(record) > 0 {
		sum, err := fileSHA256(filepath.Join(o.InstallDir, prevName))
		if err == nil {
			err = WriteFileDurably(path, append([]byte(sum+"\n"), record...))
		}
		if err == nil {
			return
		}
		o.logf("warning: could not record the client bundle %s ran with in %s: %v", prevName, path, err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		o.logf("warning: could not remove the stale %s: %v", path, err)
	}
}

// WriteFileDurably replaces path with content in one step that also holds
// across a power loss: the old file or the whole new one.
func WriteFileDurably(path string, content []byte) error {
	return replaceDurably(path, content, 0o600)
}

func replaceDurably(path string, content []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode) //nolint:gosec // G304: a record beside the files it describes.
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// restoreBundle puts record's state back and says so. It never fails a
// rollback: a previous binary on a bundle that could not be moved may still
// start, and staying down for it would be worse. ok is false when the bundle
// was left where it is.
func (o *InstallOptions) restoreBundle(ctx context.Context, record []byte) (changed, ok bool) {
	if o.Bundle == nil || len(record) == 0 {
		return false, true
	}
	ctx, cancel := bundleStep(ctx, BundleRestoreLimit)
	defer cancel()
	changed, err := o.Bundle.Restore(ctx, record)
	if err != nil {
		o.logf("warning: the client bundle did NOT go back with the binary: %v", err)
	}
	return changed, err == nil
}

// followBundle is the end of a reinstall of the live binary: fleet.prev and
// what its record goes back to stay, but this update may have moved the bundle
// on, so the record learns where it is now.
func (o *InstallOptions) followBundle(ctx context.Context) {
	record := readBundleRecord(o.InstallDir)
	if o.Bundle != nil && len(record) > 0 && len(o.BundleBefore) > 0 {
		record = o.Bundle.Follow(record, o.BundleBefore)
	}
	o.keepBundle(ctx, record)
}

// keepBundle makes record the one of fleet.prev and drops what was set aside
// for others.
func (o *InstallOptions) keepBundle(ctx context.Context, record []byte) {
	if o.Bundle == nil {
		return
	}
	ctx, cancel := bundleStep(ctx, bundleNoteLimit)
	defer cancel()
	o.saveBundleRecord(record)
	o.Bundle.Keep(ctx, record)
}
