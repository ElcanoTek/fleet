// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// rollbackJournalName holds, while a rollback runs, what it is doing: a
// rollback swaps two binaries, their records, the database and the client
// bundle, and a power loss can hit between any two of them. The next
// `fleet release rollback` finishes it from here instead of pairing a binary
// with the other one's bundle.
const rollbackJournalName = "fleet.rollback.pending"

// rollbackJournal is one rollback from Leaving (the live binary, which becomes
// fleet.prev) to Target (fleet.prev, which becomes live), by digest, with the
// database versions and the client bundle that belong to each.
type rollbackJournal struct {
	Target       string `json:"target"`
	TargetSchema []int  `json:"target_schema,omitempty"`
	TargetKnown  bool   `json:"target_schema_known,omitempty"`
	TargetBundle []byte `json:"target_bundle,omitempty"`

	Leaving       string `json:"leaving"`
	LeavingSchema []int  `json:"leaving_schema,omitempty"`
	LeavingKnown  bool   `json:"leaving_schema_known,omitempty"`
	LeavingBundle []byte `json:"leaving_bundle,omitempty"`

	// MigrateDown: the operator let this rollback undo the migrations above
	// TargetSchema, and there were some.
	MigrateDown bool `json:"migrate_down,omitempty"`
	// Starting: all of it is in place, and what is left is to start Target and
	// see that it becomes ready.
	Starting bool `json:"starting,omitempty"`
}

// startRollbackJournal notes what is about to be swapped. Failing to is no
// reason to refuse the rollback, only to say what is lost.
func (o *InstallOptions) startRollbackJournal(j rollbackJournal) {
	var err error
	if j.Target, err = fileSHA256(filepath.Join(o.InstallDir, prevName)); err == nil {
		j.Leaving, err = fileSHA256(filepath.Join(o.InstallDir, liveName))
	}
	if errors.Is(err, os.ErrNotExist) {
		return // no live binary: nothing to pair it with
	}
	if err == nil {
		err = writeRollbackJournal(o.InstallDir, j)
	}
	if err != nil {
		o.logf("warning: could not write %s, so a rollback cut off from here on cannot be finished by running it again: %v", rollbackJournalName, err)
	}
}

func writeRollbackJournal(dir string, j rollbackJournal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return WriteFileDurably(filepath.Join(dir, rollbackJournalName), b)
}

// noteRollbackStarting: from here on running the rollback again only starts the
// binary it put back.
func (o *InstallOptions) noteRollbackStarting() {
	j, ok := readRollbackJournal(o.InstallDir)
	if !ok {
		return
	}
	j.Starting = true
	if err := writeRollbackJournal(o.InstallDir, j); err != nil {
		o.logf("warning: could not update %s: %v", rollbackJournalName, err)
	}
}

func readRollbackJournal(dir string) (rollbackJournal, bool) {
	var j rollbackJournal
	b, err := os.ReadFile(filepath.Join(dir, rollbackJournalName)) //nolint:gosec // G304: a fixed name in the install dir.
	if err != nil || json.Unmarshal(b, &j) != nil || j.Target == "" || j.Leaving == "" {
		return j, false
	}
	return j, true
}

func dropRollbackJournal(dir string) {
	if os.Remove(filepath.Join(dir, rollbackJournalName)) == nil {
		syncDir(dir)
	}
}

// InterruptedRollbackBundle is the record of the client bundle that belongs to
// the live binary when a rollback was cut off after it put that binary back and
// maybe before it put the bundle back, and when that was; nil otherwise.
func InterruptedRollbackBundle(dir string) (record []byte, at time.Time) {
	j, ok := liveIsTarget(dir)
	if !ok || j.Starting {
		return nil, at
	}
	info, err := os.Stat(filepath.Join(dir, rollbackJournalName))
	if err != nil {
		return nil, at
	}
	return j.TargetBundle, info.ModTime()
}

// liveIsTarget is the journal of a rollback that was cut off with the previous
// binary live already.
func liveIsTarget(dir string) (rollbackJournal, bool) {
	j, ok := readRollbackJournal(dir)
	if !ok {
		return j, false
	}
	live, err := fileSHA256(filepath.Join(dir, liveName))
	return j, err == nil && live == j.Target
}

// undoHalfSwap is for an install of the release that is live, after a rollback
// was cut off between its two renames: fleet.prev already is the live binary,
// and the previous one only in the staged copy. It goes back to fleet.prev,
// with its records, or it would be lost.
func (o *InstallOptions) undoHalfSwap() error {
	j, ok := readRollbackJournal(o.InstallDir)
	prev, staging := filepath.Join(o.InstallDir, prevName), filepath.Join(o.InstallDir, rollbackName)
	if !ok || !hasDigest(filepath.Join(o.InstallDir, liveName), j.Leaving) || hasDigest(prev, j.Target) || !hasDigest(staging, j.Target) {
		return nil
	}
	if err := os.Rename(staging, prev); err != nil {
		return fmt.Errorf("put %s back after a rollback that was cut off: %w", prevName, err)
	}
	syncDir(o.InstallDir)
	o.saveTarget(j)
	o.logf("an earlier rollback was cut off: %s is the previous binary again", prev)
	return nil
}

// saveTarget records what goes with fleet.prev while it still is j's Target.
func (o *InstallOptions) saveTarget(j rollbackJournal) {
	o.saveSchemaRecord(j.TargetSchema, j.TargetKnown)
	o.saveBundleRecord(j.TargetBundle)
}

func hasDigest(path, sum string) bool {
	got, err := fileSHA256(path)
	return err == nil && got == sum
}

// resumeRollback finishes the swap of a rollback that was cut off, wherever the
// two binaries are, and reports whether there was one to finish. When nothing
// had been swapped yet the journal goes, and the rollback starts afresh.
func (o *InstallOptions) resumeRollback() (rollbackJournal, bool, error) {
	j, ok := readRollbackJournal(o.InstallDir)
	if !ok {
		return j, false, nil
	}
	live, prev, staging := filepath.Join(o.InstallDir, liveName), filepath.Join(o.InstallDir, prevName), filepath.Join(o.InstallDir, rollbackName)
	liveSum, err := fileSHA256(live)
	if err != nil {
		return j, false, err
	}
	switch {
	case liveSum == j.Target:
	case liveSum == j.Leaving && hasDigest(staging, j.Target) && !hasDigest(prev, j.Target):
		// Cut off between the two renames: the previous binary is only in the
		// staged copy.
		if err := renameIntoLive(staging, live); err != nil {
			return j, false, fmt.Errorf("finish the swap of the rollback that was cut off: %w", err)
		}
	default:
		if liveSum == j.Leaving && hasDigest(prev, j.Target) {
			o.saveTarget(j) // the cut-off run may have replaced them
		}
		dropRollbackJournal(o.InstallDir)
		return j, false, nil
	}
	if !j.Starting && hasDigest(prev, j.Leaving) {
		o.saveSchemaRecord(j.LeavingSchema, j.LeavingKnown)
		o.saveBundleRecord(j.LeavingBundle)
	}
	syncDir(o.InstallDir)
	return j, true, nil
}
