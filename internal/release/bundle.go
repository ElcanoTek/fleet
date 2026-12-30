// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package release

import (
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
// (ADR-0139). A record is opaque here: this package decides WHEN the bundle is
// recorded and restored, the implementation (internal/admincli) knows how.
type Bundle interface {
	// Capture records the state now, on the same directories as the record
	// like.
	Capture(ctx context.Context, like []byte) ([]byte, error)
	// Left returns record with where the bundle is now noted as the place this
	// update left it. Restore refuses to move a bundle found anywhere else.
	// start, when set, is the record this update began with: if the bundle was
	// not where record had left it then, someone moved it in between, and
	// record is returned as it is.
	Left(ctx context.Context, record, start []byte) []byte
	// Restore puts back the recorded state. changed says whether anything
	// differed. An error means the bundle was left where it is.
	Restore(ctx context.Context, record []byte) (changed bool, err error)
	// Keep drops what was set aside for records other than this one.
	Keep(ctx context.Context, record []byte)
}

// bundleRecordName holds, beside fleet.prev, the record of the bundle that
// binary ran with. Like schemaRecordName it describes fleet.prev, so every step
// that replaces fleet.prev rewrites or removes it.
const bundleRecordName = "fleet.prev.bundle"

// What a rollback may spend on the bundle: putting it back (git, an image tag
// and one bounded pip run), and each note of where it is (git, podman).
// bundleBudget is added to the rollback's own budget for it.
const (
	bundleRestoreLimit = 5 * time.Minute
	bundleNoteLimit    = 2 * time.Minute
	bundleBudget       = bundleRestoreLimit + 2*bundleNoteLimit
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
	return b
}

// saveBundleRecord writes record as the one of fleet.prev, or removes the
// record when there is none: a stale one would describe another binary.
func (o *InstallOptions) saveBundleRecord(record []byte) {
	path := filepath.Join(o.InstallDir, bundleRecordName)
	var err error
	if len(record) > 0 {
		tmp := path + ".tmp"
		if err = os.WriteFile(tmp, record, 0o600); err == nil {
			err = os.Rename(tmp, path)
		}
		if err == nil {
			return
		}
		_ = os.Remove(tmp)
		o.logf("warning: could not record the client bundle %s ran with in %s: %v", prevName, path, err)
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		o.logf("warning: could not remove the stale %s: %v", path, err)
	}
}

// restoreBundle puts record's state back and says so. It never fails a
// rollback: a previous binary on a bundle that could not be moved may still
// start, and staying down for it would be worse.
func (o *InstallOptions) restoreBundle(ctx context.Context, record []byte) (changed bool) {
	if o.Bundle == nil || len(record) == 0 {
		return false
	}
	ctx, cancel := bundleStep(ctx, bundleRestoreLimit)
	defer cancel()
	changed, err := o.Bundle.Restore(ctx, record)
	if err != nil {
		o.logf("warning: the client bundle did NOT go back with the binary: %v", err)
	}
	return changed
}

// keepBundleRecord is the end of a reinstall of the live binary: fleet.prev and
// what its record goes back to stay, but this update may have moved the bundle
// on, so the record learns where it is now.
func (o *InstallOptions) keepBundleRecord(ctx context.Context) {
	ctx, cancel := bundleStep(ctx, bundleNoteLimit)
	defer cancel()
	record := readBundleRecord(o.InstallDir)
	if o.Bundle != nil && len(record) > 0 && len(o.BundleBefore) > 0 {
		record = o.Bundle.Left(ctx, record, o.BundleBefore)
	}
	o.saveAndKeep(ctx, record)
}

// settleBundle ends an install: record describes fleet.prev from now on.
func (o *InstallOptions) settleBundle(ctx context.Context, record []byte) {
	ctx, cancel := bundleStep(ctx, bundleNoteLimit)
	defer cancel()
	if o.Bundle != nil && len(record) > 0 {
		record = o.Bundle.Left(ctx, record, nil)
	}
	o.saveAndKeep(ctx, record)
}

func (o *InstallOptions) saveAndKeep(ctx context.Context, record []byte) {
	if o.Bundle != nil {
		o.saveBundleRecord(record)
		o.Bundle.Keep(ctx, record)
	}
}
