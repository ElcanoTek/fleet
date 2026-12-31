// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package release

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/ElcanoTek/fleet/internal/plural"
)

// File names inside the install dir. The live binary is always <dir>/fleet so
// the unit's ExecStart never changes; the others sit beside it on the same
// filesystem, which is what makes every swap a rename(2).
const (
	liveName     = "fleet"
	prevName     = "fleet.prev"   // the binary that ran before the last install
	failedName   = "fleet.failed" // a binary that was rolled back, kept to debug
	stagingName  = ".fleet.new"
	rollbackName = ".fleet.rollback"
)

// Restarter restarts the service. Under the shipped Type=notify unit
// `systemctl restart` returns once the new process signalled READY=1, and the
// process runs its database migrations before that (services self-migrate on
// start; the updater never migrates up itself — its one schema change is the
// rollback's down migrations, see Schema and ADR-0123).
type Restarter interface {
	Restart(ctx context.Context, service string) error
}

// StopStarter is a Restarter that can also stop and start the service as two
// steps. Install and Rollback use it when they hand off the update drain
// (InstallOptions.ClearDrain), so the marker comes off between the old
// process exiting and the new one starting.
type StopStarter interface {
	Stop(ctx context.Context, service string) error
	Start(ctx context.Context, service string) error
}

// Prober waits for the service to answer ready.
type Prober interface {
	WaitReady(ctx context.Context, url string, timeout time.Duration) error
}

// InstallOptions configures an install or a rollback.
type InstallOptions struct {
	Binary string // the verified new binary (ignored by Rollback)
	// Source, when set, is the verified binary held OPEN since it was hashed
	// (LoadVerified's BinaryFile): the install copies from this descriptor,
	// never re-opening Binary by name, and SHA256 must match the copy.
	Source        *os.File
	SHA256        string
	InstallDir    string
	Service       string
	HealthURL     string
	HealthTimeout time.Duration
	// NoRollback leaves a failed binary in place for debugging.
	NoRollback bool
	// NoRestart swaps the binary and stops there: no restart, no readiness
	// gate, no automatic rollback. For a box whose fleet is not a systemd
	// unit (a custom supervisor) — its operator restarts it, and rolls back
	// with `fleet release rollback --no-restart` if it does not come up.
	NoRestart bool
	// RollbackTimeout bounds the rollback's restart + readiness wait. The
	// rollback runs under its OWN context, derived from the caller's but not
	// cancelled with it: a SIGINT/SIGTERM that interrupted the health gate must
	// not also abort the restore. Default: HealthTimeout + 7 minutes.
	RollbackTimeout time.Duration
	// ClearDrain, when set, removes the update drain marker (see
	// httpapi.UpdateDrainActive) that the caller — update.sh, inside its
	// idle-wait fence — still holds. It runs at every (re)start, after the old
	// process is stopped and before the new one starts: the marker keeps the
	// old process from admitting new work until it exits, and the new process
	// must not see it, or /readyz answers 503 "draining" until the health gate
	// gives up and rolls back (the v2026.11.07.21 rollout). Its error is
	// reported, never a reason to leave the service stopped.
	ClearDrain func() error
	// Schema, when set, makes a rollback undo the database migrations the
	// newer binary applied before fleet.prev starts (see Schema). Install
	// records the database's versions before the restart and refuses to start
	// without them when a rollback is possible; Rollback uses the versions
	// recorded for fleet.prev. Nil: binaries are swapped and the schema is
	// left as it is.
	Schema Schema
	// MigrateDown lets a manual Rollback undo the migrations above the
	// version fleet.prev ran on (`fleet release rollback --migrate-down`).
	// Without it such a rollback is refused before anything changes
	// (ErrMigrateDownNeeded). The automatic rollback inside Install does not
	// need it.
	MigrateDown bool
	// WithoutSchemaCheck makes a manual Rollback swap the binaries without
	// checking that fleet.prev runs on the database (`fleet release rollback
	// --without-schema-check`): the operator asserts the schema is compatible,
	// or took it down by hand. Without it, a rollback with no record of the
	// versions fleet.prev ran on, or a database it cannot read, is refused
	// before anything changes. It cannot be combined with MigrateDown.
	WithoutSchemaCheck bool
	// Bundle, when set, takes the client bundle back with the binary (see
	// Bundle). BundleBefore is the record of the state before this update,
	// which moved the bundle before it called Install; without one the bundle
	// is left as it is. Rollback uses the record kept with fleet.prev.
	Bundle       Bundle
	BundleBefore []byte
	Restarter    Restarter
	Prober       Prober
	Log          io.Writer
	// atStep, when a test sets it, is told each step of a rollback.
	atStep func(step string)
}

// InstallResult says what happened.
type InstallResult struct {
	Live       string
	Previous   string // empty when there was no binary to keep
	RolledBack bool
	// Unchanged: the live binary already was this exact binary, so nothing
	// was swapped and fleet.prev was left alone.
	Unchanged bool
	// Restarted: the service was restarted and passed its readiness gate.
	Restarted bool
	// UndoneMigrations lists the database migrations a rollback undid so
	// fleet.prev could run on the database, newest first.
	UndoneMigrations []int
	// swapped: the new binary was the live one at some point (it always is
	// when Unchanged). Until then a failed install leaves the running service
	// alone, and only the bundle has to go back.
	swapped bool
	// BundleLeft: the client bundle should have gone back and could not (Log
	// says why), and the live binary was not seen to run on it as it is.
	BundleLeft bool
}

// ErrRolledBack wraps a failed install that was rolled back successfully: the
// box is running the previous binary again.
var ErrRolledBack = errors.New("the new binary did not become ready; rolled back to the previous one")

// ErrBusy is returned when another install or rollback holds the install dir.
var ErrBusy = errors.New("another fleet install or rollback is running on this install dir")

// freeSpaceMargin is kept free on the install filesystem beyond the staged
// copy, so an install never fills the disk the service writes to.
const freeSpaceMargin = 64 << 20

func (o *InstallOptions) logf(format string, a ...any) {
	if o.Log != nil {
		fmt.Fprintf(o.Log, format+"\n", a...)
	}
}

// Install swaps the verified binary in and gates on readiness:
//
//  0. take the install dir's lock (one install or rollback at a time) and
//     check there is room for the staged copy;
//  1. if the live binary already IS this binary (a reinstall), swap nothing
//     and keep fleet.prev — it still names the release before this one;
//  2. copy it to <dir>/.fleet.new (same filesystem) and fsync it;
//  3. keep the running binary as <dir>/fleet.prev (a hard link, so it is the
//     exact inode that was running, not a copy that could differ);
//  4. rename .fleet.new over <dir>/fleet — atomic: the path names the old or
//     the new binary, never a partial one;
//  5. restart the service (which migrates on start) and wait for HealthURL —
//     with ClearDrain set, as stop, clear the update drain marker, start, so
//     the new process never starts draining;
//  6. on a failed restart or health gate — under a fresh context, so an
//     interrupted gate still rolls back — rename fleet.prev's bytes back,
//     restart, and re-check. With Schema set (the versions read before step
//     5 are then required), the service is stopped first, and once fleet.prev
//     is live the migrations the new binary applied are undone before it
//     starts. The box ends on a binary that answered ready, or the error says
//     plainly that neither did. When the migrations cannot be undone,
//     fleet.prev would refuse the database, so the new binary goes back and is
//     restarted instead, and the error wraps ErrKeptNew.
//
// With BundleBefore set, every outcome that leaves the previous binary live
// also puts the client bundle back (ADR-0139): in step 6 after the migrations
// and before fleet.prev starts, and at once when the install stops before step
// 4. A reinstall (step 1) that is not ready gets the old bundle back too, and
// is restarted on it (ErrBundleRolledBack).
//
// Every refusal before step 4 changed nothing and wraps ErrNothingChanged.
func Install(ctx context.Context, o InstallOptions) (InstallResult, error) {
	res, err := o.install(ctx)
	if err != nil && !res.swapped {
		rbCtx, cancel := o.rollbackContext(ctx)
		defer cancel()
		_, ok := o.restoreBundle(rbCtx, o.BundleBefore)
		res.BundleLeft = !ok
	}
	return res, err
}

func (o InstallOptions) install(ctx context.Context) (InstallResult, error) {
	res := InstallResult{Live: filepath.Join(o.InstallDir, liveName)}
	// Every return before the swap below changed nothing.
	unchanged := func(err error) error {
		if errors.Is(err, ErrNothingChanged) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrNothingChanged, err)
	}
	if err := os.MkdirAll(o.InstallDir, 0o755); err != nil { //nolint:gosec // G301: the install dir holds a world-executable binary.
		return res, unchanged(err)
	}
	// Everything below goes through the RESOLVED, validated path: a symlink
	// on the way to the configured one could be retargeted after the check,
	// and only the real directory's ancestors were checked.
	dir, err := checkInstallDir(o.InstallDir)
	if err != nil {
		return res, unchanged(err)
	}
	o.InstallDir = dir
	afterInstallDirCheck()
	live := filepath.Join(o.InstallDir, liveName)
	prev := filepath.Join(o.InstallDir, prevName)
	res.Live = live
	unlock, err := lockDir(o.InstallDir)
	if err != nil {
		return res, unchanged(err)
	}
	defer unlock()

	same, err := o.sameAsLive(live)
	if err != nil {
		return res, unchanged(err)
	}
	if same {
		return o.reinstall(ctx, res, prev)
	}

	if err := checkFreeSpace(o.InstallDir, o.Binary); err != nil {
		return res, unchanged(err)
	}
	_, liveErr := os.Stat(live)
	before, beforeKnown, err := o.schemaBefore(ctx, liveErr == nil)
	if err != nil {
		return res, unchanged(err)
	}
	staging := filepath.Join(o.InstallDir, stagingName)
	if err := o.stage(staging); err != nil {
		_ = os.Remove(staging)
		return res, unchanged(fmt.Errorf("stage the new binary: %w", err))
	}
	// A fleet.failed left by an earlier failed install is not this one's: a
	// rollback below that could not write its own must never find it and put
	// it back as the live binary.
	failed := filepath.Join(o.InstallDir, failedName)
	if err := os.Remove(failed); err == nil {
		o.logf("removed %s, kept from an earlier failed install", failed)
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(staging)
		return res, unchanged(fmt.Errorf("remove the earlier %s: %w", failed, err))
	}
	if liveErr == nil {
		if err := replaceLink(live, prev); err != nil {
			_ = os.Remove(staging)
			return res, unchanged(fmt.Errorf("keep the previous binary: %w", err))
		}
		res.Previous = prev
		o.saveSchemaRecord(before, beforeKnown)
		if o.Bundle != nil {
			o.saveBundleRecord(o.BundleBefore)
		}
	}
	if err := renameIntoLive(staging, live); err != nil {
		_ = os.Remove(staging)
		// Not ErrNothingChanged: fleet.prev (and its record) now name the
		// live binary, which itself is unchanged and still running.
		return res, fmt.Errorf("swap in the new binary: %w (the live binary is unchanged and still running; %s was replaced by a link to it)", err, prev)
	}
	res.swapped = true
	syncDir(o.InstallDir)
	o.logf("installed %s (previous kept as %s)", live, prev)
	if res.Previous != "" {
		o.keepBundle(ctx, o.BundleBefore)
	}
	dropRollbackJournal(o.InstallDir) // this install decides what is live now
	if o.NoRestart {
		return res, nil
	}

	gateErr := restartAndProbe(ctx, o)
	if gateErr == nil {
		res.Restarted = true
		return res, nil
	}
	if o.NoRollback || res.Previous == "" {
		why := "--no-rollback"
		if res.Previous == "" {
			why = "there was no previous binary to restore"
		}
		return res, fmt.Errorf("%w (not rolled back: %s)", gateErr, why)
	}
	o.logf("the new binary failed its gate (%v) — rolling back to %s", gateErr, prev)
	rbCtx, cancel := o.rollbackContext(ctx)
	defer cancel()
	if beforeKnown {
		// The schema changes with fleet stopped, and fleet.prev goes live
		// BEFORE the down migrations run, so nothing that runs the live
		// binary in between (a CLI verb opening a store migrates) can apply
		// the new versions again: fleet.prev refuses them instead.
		if err := o.stopForSchema(rbCtx); err != nil {
			return o.keepNew(rbCtx, res, gateErr, err)
		}
	}
	if err := replaceLink(live, failed); err != nil {
		if beforeKnown {
			// fleet.failed is how the new binary comes back if the down
			// migrations fail; without it, do not swap. Still on the new
			// binary, stopped: keepNew restarts it.
			_ = os.Remove(failed)
			_ = os.Remove(failed + ".tmp") // replaceLink's copy fallback
			return o.keepNew(rbCtx, res, gateErr, fmt.Errorf("keep the new binary as %s: %w", failed, err))
		}
		o.logf("warning: could not keep the failed binary as %s: %v", failed, err)
	}
	if err := restoreFile(o.InstallDir, prevName); err != nil {
		err = fmt.Errorf("restore %s: %w", prev, err)
		if beforeKnown {
			// Stopped above, still on the new binary: bring it back.
			_ = os.Remove(failed)
			return o.keepNew(rbCtx, res, gateErr, err)
		}
		return res, fmt.Errorf("%w; and the rollback could not restore %s: %w", gateErr, prev, err)
	}
	if beforeKnown {
		undone, err := o.undoMigrations(rbCtx, before)
		res.UndoneMigrations = undone
		if err != nil {
			// fleet.prev would refuse this database. The new binary runs on it
			// whatever state it is in (it ships every version applied), so it
			// goes back and is the one that comes up.
			o.logf("cannot take the database back to the schema %s runs on (%v) — putting the new binary back", prev, err)
			if serr := restoreFile(o.InstallDir, failedName); serr != nil {
				rerr := restartAndProbe(rbCtx, o)
				return res, fmt.Errorf("%w; %w; and putting the new binary back failed too (%w), so %s (the previous binary) is live on a database it refuses: "+
					"copy %s over it and start %s (restart: %v)", gateErr, err, serr, live, failed, o.Service, rerr)
			}
			_ = os.Remove(failed)
			return o.keepNew(rbCtx, res, gateErr, err)
		}
	}
	// Last before the start: the migrations are undone, and fleet.prev is the
	// live binary, which is what puts the generic bundle back.
	record := o.BundleBefore
	if _, ok := o.restoreBundle(rbCtx, record); !ok {
		res.BundleLeft = true
	} else if o.Bundle != nil && len(record) > 0 {
		record = o.Bundle.Settled(record, record)
	}
	o.keepBundle(rbCtx, record)
	if err := restartAndProbe(rbCtx, o); err != nil {
		return res, fmt.Errorf("%w; rolled back to %s, but it did not become ready either: %w", gateErr, prev, err)
	}
	res.RolledBack = true
	res.BundleLeft = false // whatever is there now, the previous binary answers ready on it
	return res, fmt.Errorf("%w: %w", ErrRolledBack, gateErr)
}

// keepNew ends a rollback that could not take the database back to the
// schema fleet.prev runs on: the new binary is live, so restart it and say
// whether it answered ready (ErrKeptNew either way).
func (o *InstallOptions) keepNew(ctx context.Context, res InstallResult, gateErr, cause error) (InstallResult, error) {
	o.logf("cannot roll back to %s (%v) — restarting the new binary instead", prevName, cause)
	if rerr := restartAndProbe(ctx, *o); rerr != nil {
		return res, fmt.Errorf("%w: %w; %w; and the new binary, restarted, is not ready either: %w", ErrKeptNew, gateErr, cause, rerr)
	}
	res.Restarted = true
	return res, fmt.Errorf("%w: %w; %w; the new binary was restarted and is ready now", ErrKeptNew, gateErr, cause)
}

// reinstall is Install when the live binary already is the one to install:
// nothing to swap, a restart on what else the update changed.
func (o InstallOptions) reinstall(ctx context.Context, res InstallResult, prev string) (InstallResult, error) {
	if err := o.undoHalfSwap(); err != nil {
		return res, fmt.Errorf("%w: %w", ErrNothingChanged, err)
	}
	res.Unchanged, res.swapped = true, true
	defer dropRollbackJournal(o.InstallDir)
	if _, err := os.Stat(prev); err == nil {
		res.Previous = prev
	}
	o.logf("%s already is this binary — nothing to swap; %s left as it was", res.Live, prev)
	if o.NoRestart {
		o.followBundle(ctx)
		return res, nil
	}
	err := restartAndProbe(ctx, o)
	if err == nil {
		res.Restarted = true
		o.followBundle(ctx)
		return res, nil
	}
	if !o.NoRollback {
		rbCtx, cancel := o.rollbackContext(ctx)
		defer cancel()
		changed, ok := o.restoreBundle(rbCtx, o.BundleBefore)
		if res.BundleLeft = !ok; !ok {
			o.followBundle(rbCtx)
		}
		if changed {
			if rerr := restartAndProbe(rbCtx, o); rerr != nil {
				return res, fmt.Errorf("%w; the client bundle was put back to what it was, but the service is not ready either: %w", err, rerr)
			}
			return res, fmt.Errorf("%w: %w", ErrBundleRolledBack, err)
		}
	}
	return res, fmt.Errorf("%w (the live binary already was this release, so there is nothing to roll back to here — see `fleet release rollback`)", err)
}

// rollbackContext is the bounded context a rollback runs under: it keeps the
// caller's values but not its cancellation (context.WithoutCancel), because
// the usual reason the gate failed early IS that cancellation.
func (o *InstallOptions) rollbackContext(ctx context.Context) (context.Context, context.CancelFunc) {
	budget := o.RollbackTimeout
	if budget <= 0 {
		budget = o.HealthTimeout
		if budget <= 0 {
			budget = 90 * time.Second
		}
		budget += 7 * time.Minute
		if o.Bundle != nil {
			budget += bundleBudget
		}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), budget)
}

// Rollback puts fleet.prev back as the live binary on purpose (`fleet release
// rollback`), restarts and gates on readiness. The binary it replaces becomes
// the new fleet.prev, so a second rollback undoes the first. The restart runs
// under its own bounded context: interrupting the command after the swap must
// not leave the service unrestarted on a binary nobody checked.
//
// With Schema set and versions recorded for fleet.prev (Install writes them),
// a database that gained versions since is first taken back — only with
// MigrateDown and a restart, since it drops what the newer release stored in
// its tables and columns; otherwise the rollback is refused
// (ErrMigrateDownNeeded) before anything changes. With Schema set and no
// record, or a database it cannot read, it is refused (ErrNothingChanged)
// unless WithoutSchemaCheck, which swaps the binaries only. Then, as in Install: stop,
// swap, run the down migrations, start. If the down migrations fail, the swap
// is undone and the newer binary restarted. The replaced binary's record
// becomes the versions the database held before the rollback.
func Rollback(ctx context.Context, o InstallOptions) error {
	unchanged := func(err error) error {
		if errors.Is(err, ErrNothingChanged) || errors.Is(err, ErrMigrateDownNeeded) || errors.Is(err, ErrBusy) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrNothingChanged, err)
	}
	if _, err := os.Stat(filepath.Join(o.InstallDir, prevName)); err != nil {
		return unchanged(fmt.Errorf("no previous binary at %s to roll back to", filepath.Join(o.InstallDir, prevName)))
	}
	// As in Install: only the resolved, validated path from here on.
	dir, err := checkInstallDir(o.InstallDir)
	if err != nil {
		return unchanged(err)
	}
	o.InstallDir = dir
	afterInstallDirCheck()
	prev := filepath.Join(o.InstallDir, prevName)
	unlock, err := lockDir(o.InstallDir)
	if err != nil {
		return err
	}
	defer unlock()
	if err := checkFreeSpace(o.InstallDir, prev); err != nil {
		return unchanged(err)
	}
	rbCtx, cancel := o.rollbackContext(ctx)
	defer cancel()

	rec, hasRec := readSchemaRecord(o.InstallDir)
	bundleThen := readBundleRecord(o.InstallDir)
	j, resumed, err := o.resumeRollback()
	if err != nil {
		return unchanged(err)
	}
	if resumed {
		o.logf("an earlier rollback was cut off: %s already is the previous binary, finishing it (run it once more to return to the release it left)", liveName)
		rec, hasRec, bundleThen = j.TargetSchema, j.TargetKnown, j.TargetBundle
	}
	var cur []int
	curKnown, downTo, needDown := false, 0, false
	switch {
	case o.Schema == nil:
		// No database seam (a caller that wires none): binaries only.
	case o.WithoutSchemaCheck && o.MigrateDown:
		return unchanged(errors.New("--without-schema-check and --migrate-down cannot be combined: --migrate-down needs the check to know what to undo"))
	case o.WithoutSchemaCheck:
		o.logf("swapping the binaries without checking that %s runs on the database (--without-schema-check)", prevName)
		cur, curKnown = o.optionalApplied(ctx)
	case hasRec:
		if cur, err = o.Schema.Applied(ctx); err != nil {
			return unchanged(fmt.Errorf("%s has its database versions recorded, and the database's cannot be read: %w. "+
				"To swap the binaries anyway, run `fleet release rollback --without-schema-check` (%s then refuses the database if the release you are leaving migrated it)",
				prevName, err, prevName))
		}
		curKnown = true
		if downTo, needDown, err = undoTarget(rec, cur); err != nil {
			return unchanged(err)
		}
		if needDown {
			if err := o.migrateDownAllowed(downTo); err != nil {
				return err
			}
		}
	default:
		// Without a record nothing says which versions fleet.prev ships, and
		// swapping blind starts a binary that refuses the database whenever
		// the release being left applied a migration.
		return unchanged(fmt.Errorf("%s has no record of the database versions it ran on (%s is missing: an install by a release before this record, "+
			"or one that could not write it), so this rollback cannot tell whether %s can run on the database. If the release you are leaving applied "+
			"a migration %s does not ship, %s would refuse the database. Either stop fleet, take a backup (fleet backup --db=all), run "+
			"`fleet migrate down --to <the newest version %s ships>` with the live binary (`%s migrate status` lists the versions it does not ship) and then "+
			"`fleet release rollback --without-schema-check`; or, if you know the schema is compatible, run `fleet release rollback --without-schema-check`",
			prevName, filepath.Join(o.InstallDir, schemaRecordName), prevName, prevName, prevName, prevName, prev))
	}

	bundleNow := j.LeavingBundle
	if !resumed && o.Bundle != nil && bundleThen != nil {
		// Before the service stops: it is what a second rollback returns to.
		noteCtx, noted := bundleStep(rbCtx, bundleNoteLimit)
		bundleNow, err = o.Bundle.Capture(noteCtx, bundleThen)
		noted()
		if err != nil {
			o.logf("warning: could not record the client bundle this release ran with, so rolling forward again will leave the bundle alone: %v", err)
		}
	}
	if needDown {
		if err := o.stopForSchema(rbCtx); err != nil {
			if _, ok := o.Restarter.(StopStarter); !ok {
				return unchanged(err)
			}
			return o.restartLive(rbCtx, fmt.Errorf("%w — nothing was swapped", err))
		}
	}
	if !resumed {
		o.startRollbackJournal(rollbackJournal{
			TargetSchema: rec, TargetKnown: hasRec, TargetBundle: bundleThen,
			LeavingSchema: cur, LeavingKnown: curKnown, LeavingBundle: bundleNow, MigrateDown: needDown,
		})
		o.reached("journal")
		if err := o.swapPrev(prevRecord{cur, curKnown, bundleNow}, prevRecord{rec, hasRec, bundleThen}); err != nil {
			dropRollbackJournal(o.InstallDir)
			if needDown {
				return o.restartLive(rbCtx, fmt.Errorf("swap in %s: %w", prevName, err))
			}
			return err
		}
	}
	o.reached("swapped")
	if needDown {
		o.logf("undoing the database migrations above version %d so %s can run on it", downTo, liveName)
		undone, err := o.Schema.DownTo(rbCtx, downTo)
		if err != nil {
			err = fmt.Errorf("undo the migrations above version %d: %w", downTo, err)
			// The binary just swapped in would refuse this database: swap back.
			if serr := o.swapPrev(prevRecord{rec, true, bundleThen}, prevRecord{cur, true, bundleNow}); serr != nil {
				return o.restartLive(rbCtx, fmt.Errorf("%w; and swapping the newer binary back failed too: %w", err, serr))
			}
			dropRollbackJournal(o.InstallDir)
			return o.restartLive(rbCtx, fmt.Errorf("%w — the swap was undone", err))
		}
		o.logf("undid %s %s: the database is at version %d", plural.Word(len(undone), "migration", "migrations"), joinVersions(undone), downTo)
		o.reached("migrated down")
	}
	if !j.Starting {
		o.swapBundle(rbCtx, bundleThen, bundleNow)
		o.noteRollbackStarting()
	}
	// Until the outcome is known: a rollback cut off while the service starts is
	// finished by the next one, not reversed by it.
	o.reached("starting")
	var startErr error
	if !o.NoRestart {
		startErr = restartAndProbe(rbCtx, o)
	}
	o.reached("known")
	dropRollbackJournal(o.InstallDir)
	return startErr
}

// swapBundle is the bundle's part of a manual rollback: then goes back in
// place, and now becomes the record of the new fleet.prev.
func (o *InstallOptions) swapBundle(ctx context.Context, then, now []byte) {
	if o.Bundle == nil {
		return
	}
	if then == nil {
		o.logf("no record of the client bundle %s ran with (%s): the bundle is left as it is", liveName, bundleRecordName)
		return
	}
	if _, ok := o.restoreBundle(ctx, then); ok && len(now) > 0 {
		now = o.Bundle.Settled(now, then)
	}
	o.reached("bundle back")
	o.keepBundle(ctx, now)
}

// migrateDownAllowed refuses, before anything changed, a manual rollback
// whose down migrations were not asked for (MigrateDown) or cannot run here
// (--no-restart: the service it would have to stop is not ours). Unlike the
// automatic rollback, which undoes what a release that never became ready
// wrote within its readiness window, a manual rollback may come days later,
// when the newer tables and columns hold real data.
func (o *InstallOptions) migrateDownAllowed(to int) error {
	switch {
	case o.NoRestart:
		return fmt.Errorf("%w: the database holds migrations above version %d, the newest %s ran on — nothing was changed. "+
			"Stop fleet, take a backup (fleet backup --db=all), run `fleet migrate down --to %d` with the live binary, then run `fleet release rollback --no-restart` again",
			ErrMigrateDownNeeded, to, prevName, to)
	case !o.MigrateDown:
		return fmt.Errorf("%w: the database holds migrations above version %d, the newest %s ran on — nothing was changed. "+
			"Rolling back undoes them, which drops what this release stored in the tables and columns they added. "+
			"Take a backup first (fleet backup --db=all), then run `fleet release rollback --migrate-down`",
			ErrMigrateDownNeeded, to, prevName)
	}
	return nil
}

// restartLive restarts whatever binary is live after a rollback step failed
// with the service stopped, and returns err with how that went.
func (o *InstallOptions) restartLive(ctx context.Context, err error) error {
	if rerr := restartAndProbe(ctx, *o); rerr != nil {
		return fmt.Errorf("%w; restarting %s on the live binary failed too: %w", err, o.Service, rerr)
	}
	return fmt.Errorf("%w; %s was restarted on the live binary", err, o.Service)
}

// prevRecord is what is on file about fleet.prev: the database versions and the
// client bundle it runs on.
type prevRecord struct {
	schema      []int
	schemaKnown bool
	bundle      []byte
}

func (o *InstallOptions) savePrevRecord(r prevRecord) {
	o.saveSchemaRecord(r.schema, r.schemaKnown)
	o.reached("schema recorded")
	if o.Bundle != nil {
		o.saveBundleRecord(r.bundle)
	}
}

// reached lets a test stop at a step, as a power loss does.
func (o *InstallOptions) reached(step string) {
	if o.atStep != nil {
		o.atStep(step)
	}
}

// swapPrev exchanges fleet and fleet.prev: fleet.prev's bytes are staged,
// the live binary is hard-linked as fleet.prev (its record becomes now), and
// the staged copy renamed over fleet. If that rename fails, fleet.prev and its
// record (was) are put back, best effort, so the old binary is not lost.
func (o *InstallOptions) swapPrev(now, was prevRecord) error {
	live := filepath.Join(o.InstallDir, liveName)
	prev := filepath.Join(o.InstallDir, prevName)
	staging := filepath.Join(o.InstallDir, rollbackName)
	if err := copyFileSync(prev, staging); err != nil {
		_ = os.Remove(staging)
		return err
	}
	o.reached("staged")
	liveExists := false
	if _, err := os.Stat(live); err == nil {
		liveExists = true
		if err := replaceLink(live, prev); err != nil {
			_ = os.Remove(staging)
			return err
		}
		o.reached("linked")
		o.savePrevRecord(now)
	}
	o.reached("recorded")
	if err := renameIntoLive(staging, live); err != nil {
		if liveExists && replaceLink(staging, prev) == nil {
			o.savePrevRecord(was)
		}
		_ = os.Remove(staging)
		return err
	}
	syncDir(o.InstallDir)
	return nil
}

// lockDir takes an exclusive, non-blocking flock on <dir>/.fleet.lock. Two
// installs racing on one dir would each keep the other's binary as fleet.prev.
func lockDir(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, ".fleet.lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: a fixed name in the install dir.
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, ErrBusy
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// sameAsLive reports whether the binary to install has the same bytes as
// live: by the verified digest when there is one, else by hashing Binary.
func (o *InstallOptions) sameAsLive(live string) (bool, error) {
	if o.SHA256 == "" {
		return sameFile(o.Binary, live)
	}
	if _, err := os.Stat(live); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	h, err := fileSHA256(live)
	if err != nil {
		return false, err
	}
	return h == o.SHA256, nil
}

// stage writes the new binary to the install dir's staging name: from the
// open verified descriptor when there is one (hashing as it copies, so the
// bytes renamed into place are exactly the bytes that were verified), else
// from Binary by name.
func (o *InstallOptions) stage(staging string) error {
	if o.Source == nil {
		if err := copyFileSync(o.Binary, staging); err != nil {
			return err
		}
		if o.SHA256 != "" {
			got, err := fileSHA256(staging)
			if err != nil {
				return err
			}
			if got != o.SHA256 {
				_ = os.Remove(staging)
				return fmt.Errorf("the staged binary hashes to %s, not the verified %s", got, o.SHA256)
			}
		}
		return nil
	}
	_ = os.Remove(staging)
	if _, err := o.Source.Seek(0, io.SeekStart); err != nil {
		return err
	}
	out, err := os.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755) //nolint:gosec // G302/G304: the install dir's executable.
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), o.Source)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && o.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != o.SHA256 {
		err = fmt.Errorf("the binary changed after it was verified (copy hashes to %s, verified %s) — refusing it", hex.EncodeToString(h.Sum(nil)), o.SHA256)
	}
	if err != nil {
		_ = os.Remove(staging)
		return err
	}
	return os.Chmod(staging, 0o755) //nolint:gosec // G302: an executable
}

// sameFile reports whether a and b exist and have identical bytes.
func sameFile(a, b string) (bool, error) {
	if _, err := os.Stat(b); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	ha, err := fileSHA256(a)
	if err != nil {
		return false, err
	}
	hb, err := fileSHA256(b)
	if err != nil {
		return false, err
	}
	return ha == hb, nil
}

// checkFreeSpace refuses to stage src into dir unless its filesystem has room
// for the copy plus freeSpaceMargin. (fleet.prev is a hard link: free.)
var checkFreeSpace = func(dir, src string) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return fmt.Errorf("free space on %s: %w", dir, err)
	}
	free := st.Bavail * uint64(st.Bsize)
	need := uint64(fi.Size()) + freeSpaceMargin
	if free < need {
		return fmt.Errorf("%s has %d MiB free; staging the binary needs %d MiB — nothing was changed", dir, free>>20, need>>20)
	}
	return nil
}

// restoreFile makes <dir>/<name>'s bytes the live binary: staged as a copy,
// then renamed over fleet.
func restoreFile(dir, name string) error {
	staging := filepath.Join(dir, rollbackName)
	if err := copyFileSync(filepath.Join(dir, name), staging); err != nil {
		return err
	}
	if err := renameIntoLive(staging, filepath.Join(dir, liveName)); err != nil {
		_ = os.Remove(staging)
		return err
	}
	syncDir(dir)
	return nil
}

// renameIntoLive is the rename that puts a staged binary in place; a test
// seam for a swap that fails.
var renameIntoLive = os.Rename

func restartAndProbe(ctx context.Context, o InstallOptions) error {
	drainErr, err := o.restart(ctx)
	if err != nil {
		if drainErr != nil {
			return fmt.Errorf("restart %s: %w (before the start: %w)", o.Service, err, drainErr)
		}
		return fmt.Errorf("restart %s: %w", o.Service, err)
	}
	if o.HealthURL == "" {
		return nil
	}
	timeout := o.HealthTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	if err := o.Prober.WaitReady(ctx, o.HealthURL, timeout); err != nil {
		if drainErr != nil {
			return fmt.Errorf("%s not ready: %w (before the start: %w)", o.HealthURL, err, drainErr)
		}
		return fmt.Errorf("%s not ready: %w", o.HealthURL, err)
	}
	return nil
}

// detachedTimeout caps a detached stop, start or fallback restart (within
// ctx's deadline): well past the shipped unit's TimeoutStopSec (330s), after
// which systemd has killed the process. minStartTimeout is what a step still
// gets when ctx's deadline has already passed — the start must be attempted,
// never skipped.
const (
	detachedTimeout = 7 * time.Minute
	minStartTimeout = 10 * time.Second
)

// detachedBounded returns a context that is not cancelled with ctx but keeps
// a bound: ctx's remaining deadline when it has one (capped at
// detachedTimeout; once it has passed, minStartTimeout), else detachedTimeout.
// A detached step must not be cut short by a SIGINT, nor hang past
// RollbackTimeout or the caller's deadline.
func detachedBounded(ctx context.Context) (context.Context, context.CancelFunc) {
	bound := detachedTimeout
	if dl, ok := ctx.Deadline(); ok {
		bound = min(time.Until(dl), detachedTimeout)
		if bound <= 0 {
			bound = minStartTimeout // the deadline passed: still attempt it, briefly
		}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), bound)
}

// restart (re)starts the service. With ClearDrain set it stops the old
// process, clears the drain marker, then starts the new one.
//
// Once the stop is issued it is not interruptible: it and the start run under
// contexts detached from ctx's cancellation but still bounded by its deadline
// (detachedBounded), so RollbackTimeout holds. Cancelling ctx would kill the
// systemctl client while the stop job it queued still completes, and a skipped
// start then leaves the service down.
//
// The marker is the admission fence: it only comes off once the process it
// fenced is gone. After a clean stop that is right away, before the start.
// A failed stop is different: the old process may still be running (a unit
// that refuses manual stops), and a plain `systemctl start` would then be a
// no-op whose readiness probe the OLD process answers. So the unit is
// RESTARTED, which replaces whatever is running, with the marker still in
// place, and the marker is cleared once the restart returns (before the
// readiness probe; the server reads it per request). If the restart fails
// too, the marker is cleared, one last plain start makes sure fleet runs, and
// the error is returned (Install's failure/rollback path handles it). A
// Restarter that cannot stop and start separately gets the marker cleared
// right after its restart. drainErr carries the stop and ClearDrain failures.
func (o *InstallOptions) restart(ctx context.Context) (drainErr, err error) {
	if o.ClearDrain == nil {
		return nil, o.Restarter.Restart(ctx, o.Service)
	}
	clearDrain := func(when string) {
		if clearErr := o.ClearDrain(); clearErr != nil {
			o.logf("warning: could not clear the update drain marker %s %s: %v", when, o.Service, clearErr)
			drainErr = errors.Join(drainErr, fmt.Errorf("clear the update drain marker: %w", clearErr))
		}
	}
	ss, split := o.Restarter.(StopStarter)
	if !split {
		err = o.Restarter.Restart(ctx, o.Service)
		clearDrain("after restarting")
		return drainErr, err
	}
	stopCtx, stopCancel := detachedBounded(ctx)
	stopErr := ss.Stop(stopCtx, o.Service)
	stopCancel()
	if stopErr == nil {
		clearDrain("before starting")
		// The start's bound begins after the clear (whose lock wait can take
		// a while), so the minimum start attempt is never already spent.
		startCtx, cancel := detachedBounded(ctx)
		defer cancel()
		if err := ss.Start(startCtx, o.Service); err != nil {
			return drainErr, fmt.Errorf("start: %w", err)
		}
		return drainErr, nil
	}
	drainErr = fmt.Errorf("stop %s: %w", o.Service, stopErr)
	o.logf("warning: %v — restarting it instead, with the update drain marker kept until the restart returns", drainErr)
	restartCtx, cancel := detachedBounded(ctx)
	defer cancel()
	rerr := o.Restarter.Restart(restartCtx, o.Service)
	clearDrain("after restarting")
	if rerr != nil {
		// Neither stop nor restart replaced the process. Make sure fleet runs
		// (a no-op if the old one still does), and fail: the new release is
		// not what is serving.
		lastCtx, lastCancel := detachedBounded(ctx)
		defer lastCancel()
		if serr := ss.Start(lastCtx, o.Service); serr != nil {
			rerr = errors.Join(rerr, fmt.Errorf("start: %w", serr))
		}
		return drainErr, fmt.Errorf("restart after the failed stop: %w", rerr)
	}
	return drainErr, nil
}

// replaceLink makes dst a hard link to src, replacing dst. A filesystem that
// cannot link falls back to a synced copy. A var: a test seam for a link (or
// its copy fallback, out of space) that fails.
var replaceLink = func(src, dst string) error {
	tmp := dst + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Link(src, tmp); err != nil {
		if err := copyFileSync(src, tmp); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dst)
}

// copyFileSync copies src to dst as an executable (0755) and fsyncs it.
func copyFileSync(src, dst string) error {
	const mode os.FileMode = 0o755
	in, err := os.Open(src) //nolint:gosec // G304: the verified binary / our own install-dir files.
	if err != nil {
		return err
	}
	defer in.Close()
	_ = os.Remove(dst)
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec // G304: install-dir file we name.
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil { //nolint:gosec // G304: the install dir.
		_ = d.Sync()
		_ = d.Close()
	}
}

// Systemctl restarts units with systemctl.
type Systemctl struct{}

// Restart implements Restarter.
func (Systemctl) Restart(ctx context.Context, service string) error {
	return systemctl(ctx, "restart", service)
}

// Stop implements StopStarter: it returns once the unit's process has exited.
func (Systemctl) Stop(ctx context.Context, service string) error {
	return systemctl(ctx, "stop", service)
}

// Start implements StopStarter. Under the shipped Type=notify unit it returns
// once the new process signalled READY=1.
func (Systemctl) Start(ctx context.Context, service string) error {
	return systemctl(ctx, "start", service)
}

func systemctl(ctx context.Context, verb, service string) error {
	out, err := exec.CommandContext(ctx, "systemctl", verb, service).CombinedOutput() //nolint:gosec // G204: fixed binary and verb; the unit name is operator config.
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// HTTPProber polls a readiness URL until it answers 200 or 207.
//
// fleet's /readyz answers 207 when only a non-critical check (the sandbox
// runtime probe, disk headroom) is degraded: the process is up, its databases
// answer, and it serves. That counts as ready, with the degraded checks
// written to Log as a warning. Refusing it rolled back every install on a box
// shedding on disk, or whose sandbox runtime probe guesses the wrong binary,
// and the previous binary answers 207 there too, so such a box could never
// update. Both checks report the host (its disk, its container runtime
// binary), which a release does not change; a configured OCI runtime that
// cannot be resolved fails boot's sandbox preflight (sandbox.PreflightRuntime)
// before the listener binds, so that release never answers at all. 503 (a
// database down, draining), any other status, and no answer within the
// timeout stay not ready.
type HTTPProber struct {
	Client *http.Client
	// TLS verifies an https readiness URL (see ProbeTLSConfig). Nil uses the
	// default verification: the system roots and the URL's own host name.
	TLS      *tls.Config
	Interval time.Duration
	// Log receives the warning for a 207 answer. Nil drops it.
	Log io.Writer
}

// WaitReady implements Prober.
func (p HTTPProber) WaitReady(ctx context.Context, url string, timeout time.Duration) error {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
		if p.TLS != nil {
			client.Transport = &http.Transport{TLSClientConfig: p.TLS.Clone()}
		}
	}
	interval := p.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req) // #nosec G704 — the operator-configured loopback readiness URL
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusOK:
				return nil
			case http.StatusMultiStatus:
				if p.Log != nil {
					fmt.Fprintf(p.Log, "warning: %s answered 207 (ready, degraded): %s\n", url, degradedChecks(body))
				}
				return nil
			}
			last = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else if last == nil || ctx.Err() == nil {
			// Keep an earlier real answer (e.g. "HTTP 503") when this
			// attempt failed only because the overall deadline cut it off:
			// "context deadline exceeded" says nothing about the server.
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("not ready after %s (last: %w)", timeout, last)
		case <-time.After(interval):
		}
	}
}

// degradedChecks names the checks a /readyz body reports as not ok, each with
// its status and detail, e.g. `disk: degraded (3.1% free on /var/lib/fleet …)`.
func degradedChecks(body []byte) string {
	var r struct {
		Checks map[string]struct {
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "the response did not name its checks"
	}
	names := make([]string, 0, len(r.Checks))
	for name, c := range r.Checks {
		if c.Status != "ok" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "the response named no degraded check"
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		c := r.Checks[name]
		part := printable(name) + ": " + printable(c.Status)
		if c.Detail != "" {
			part += " (" + printable(c.Detail) + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// printable replaces control characters (escape sequences start with one) and
// Unicode format characters (bidirectional overrides such as U+202E reorder
// what follows them), so a server's text can neither rewrite the terminal it
// is printed on nor disguise itself there.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}

// HealthURLFromAddr derives the readiness URL from FLEET_SERVER_ADDR the way
// the server binds it: the chat listener serves /readyz (default
// 127.0.0.1:8080), and an all-interfaces bind is probed on loopback.
func HealthURLFromAddr(addr string) string { return HealthURL(addr, "") }

// HealthURL is HealthURLFromAddr for a chat listener that may terminate TLS
// itself (FLEET_TLS_MODE=manual|auto → https).
func HealthURL(addr, tlsMode string) string {
	scheme := "http"
	if m := strings.ToLower(strings.TrimSpace(tlsMode)); m == "manual" || m == "auto" {
		scheme = "https"
	}
	addr = strings.TrimSpace(addr)
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr + "/readyz"
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/readyz"
}

// loopbackHTTPS reports whether raw is an https URL to a loopback address.
func loopbackHTTPS(raw string) bool {
	u, err := neturl.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ErrProbeServerName is returned when an https readiness probe to a loopback
// address has no domain to verify the certificate against.
var ErrProbeServerName = errors.New("the readiness probe dials the chat listener on loopback over TLS, and its certificate names a domain this command does not know")

// ProbeTLSConfig is how a readiness probe verifies the deployment's own TLS
// listener — fully, never with verification switched off.
//
// The probe dials the listener on a loopback address, but the certificate
// names the public domain (FLEET_TLS_DOMAIN: the ACME domain in auto mode,
// the certificate's name in manual mode). So ServerName is set to that domain
// and the chain is verified against the system roots — which is all an ACME
// certificate needs — plus, in manual mode, the configured certificate file
// itself (FLEET_TLS_CERT_FILE), so a self-signed or internal-CA certificate
// verifies too.
//
// It returns nil for a plain-http URL, and for an https URL to a non-loopback
// host (that URL's own name is what the certificate is checked against). A
// loopback https URL with no serverName is ErrProbeServerName: set
// FLEET_TLS_DOMAIN, or name the domain explicitly.
func ProbeTLSConfig(url, mode, serverName, certFile string) (*tls.Config, error) {
	if !loopbackHTTPS(url) {
		return nil, nil
	}
	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		return nil, ErrProbeServerName
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if strings.EqualFold(strings.TrimSpace(mode), "manual") && certFile != "" {
		pemBytes, err := os.ReadFile(certFile) //nolint:gosec // G304: the operator's FLEET_TLS_CERT_FILE.
		if err != nil {
			return nil, fmt.Errorf("read FLEET_TLS_CERT_FILE %s: %w", certFile, err)
		}
		if !roots.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("FLEET_TLS_CERT_FILE %s holds no PEM certificate", certFile)
		}
	}
	return &tls.Config{ServerName: serverName, RootCAs: roots, MinVersion: tls.VersionTLS12}, nil
}

// afterInstallDirCheck is a test seam: it runs right after the install dir is
// validated, where a test retargets a symlink to prove nothing later follows it.
var afterInstallDirCheck = func() {}

// checkInstallDir requires the install dir — whose fleet and fleet.prev are
// executed as the service — to be writable only by root or this user, and
// reachable only through directories others cannot rename entries in (the
// CheckPrivateDir rule for parents). Unlike a staging dir it may be readable
// (0755): the service user runs the binary from it. It returns the resolved
// directory it checked, which is the only path the caller may use afterwards.
func checkInstallDir(dir string) (string, error) { return CheckTrustedDir(dir) }

// CheckTrustedDir is that rule for any directory root executes files from; it
// also guards where the operator scripts are extracted (internal/deployfiles).
func CheckTrustedDir(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("directory %s: %w", dir, err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || (st.Uid != 0 && int(st.Uid) != os.Geteuid()) || fi.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("directory %s must be a directory owned by root (or uid %d) that no one else can write to (is %v) — refusing it", resolved, os.Geteuid(), fi.Mode())
	}
	for p := filepath.Dir(resolved); ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || (st.Uid != 0 && int(st.Uid) != os.Geteuid()) {
			return "", fmt.Errorf("directory %s sits under %s, owned by another user — refusing it", resolved, p)
		}
		if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return "", fmt.Errorf("directory %s sits under %s (mode %v), which others can write to — refusing it", resolved, p, fi.Mode())
		}
		if p == "/" || p == filepath.Dir(p) {
			return resolved, nil
		}
	}
}
