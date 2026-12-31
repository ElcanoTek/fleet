// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// bundleWorld is a schemaWorld whose service also loads a client bundle: a
// binary is ready only on a bundle it loads (loads[bin] lists them; a binary
// not listed loads any). It is the Bundle too, with the bundle's name as the
// record ("from" + ">" + where the update left it).
type bundleWorld struct {
	*schemaWorld
	at         string
	loads      map[string]string
	started    []string // bin@bundle, per start
	restoreErr error
	hangs      bool // from the first start on, a step on the bundle waits for its context
	kept       []string
}

func newBundleWorld(t *testing.T) (*bundleWorld, string) {
	t.Helper()
	w, bin := newSchemaWorld(t)
	// The update moved the bundle from b1 to b2 before the install; the old
	// release does not load b2.
	return &bundleWorld{schemaWorld: w, at: "b2", loads: map[string]string{"OLD": "b1", "NEW": "b1 b2"}}, bin
}

func (w *bundleWorld) Start(ctx context.Context, svc string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := w.schemaWorld.Start(ctx, svc)
	w.started = append(w.started, w.live()+"@"+w.at)
	return err
}

func (w *bundleWorld) Restart(ctx context.Context, svc string) error {
	_ = w.Stop(ctx, svc)
	return w.Start(ctx, svc)
}

func (w *bundleWorld) WaitReady(ctx context.Context, url string, d time.Duration) error {
	if len(w.started) > 0 {
		bin, bundle, _ := strings.Cut(w.started[len(w.started)-1], "@")
		if l, ok := w.loads[bin]; ok && !strings.Contains(l, bundle) {
			return errors.New("connection refused (the bundle does not load)")
		}
	}
	return w.schemaWorld.WaitReady(ctx, url, d)
}

func (w *bundleWorld) Capture(context.Context, []byte) ([]byte, error) {
	return []byte(w.at + ">" + w.at), nil
}

func (w *bundleWorld) Follow(record, update []byte) []byte {
	from, left, _ := strings.Cut(string(record), ">")
	if began, now, _ := strings.Cut(string(update), ">"); began == left {
		return []byte(from + ">" + now)
	}
	return record
}

func (w *bundleWorld) Settled(record, at []byte) []byte {
	from, _, _ := strings.Cut(string(record), ">")
	now, _, _ := strings.Cut(string(at), ">")
	return []byte(from + ">" + now)
}

func (w *bundleWorld) Restore(ctx context.Context, record []byte) (bool, error) {
	if w.hangs && len(w.started) > 0 {
		<-ctx.Done()
		return false, ctx.Err()
	}
	if w.restoreErr != nil {
		return false, w.restoreErr
	}
	from, left, _ := strings.Cut(string(record), ">")
	if from == w.at {
		return false, nil
	}
	if left != w.at {
		return false, errors.New("moved since")
	}
	w.at = from
	return true, nil
}

func (w *bundleWorld) Keep(ctx context.Context, record []byte) {
	if w.hangs && len(w.started) > 0 {
		<-ctx.Done()
	}
	w.kept = append(w.kept, string(record))
}

func (w *bundleWorld) options(bin string) InstallOptions {
	o := w.opts(bin)
	o.Restarter, o.Prober = w, w
	o.Bundle, o.BundleBefore = w, []byte("b1>b2")
	return o
}

func (w *bundleWorld) prevBundle() string { return string(readBundleRecord(w.dir)) }

// The reported failure: the new release does not come up, and the previous one
// has to start on the bundle it ran with, not on the one the update pulled.
func TestInstallRollbackPutsTheBundleBack(t *testing.T) {
	w, bin := newBundleWorld(t)
	res, err := Install(context.Background(), w.options(bin))
	if !errors.Is(err, ErrRolledBack) || !res.RolledBack {
		t.Fatalf("Install = %+v, %v; want a rollback that came up", res, err)
	}
	if want := []string{"NEW@b2", "OLD@b1"}; !reflect.DeepEqual(w.started, want) {
		t.Fatalf("started %v, want %v: the bundle goes back before the previous binary starts", w.started, want)
	}
	if got := w.prevBundle(); got != "b1>b1" {
		t.Fatalf("fleet.prev.bundle = %q, want b1 as the bundle and where it is", got)
	}
}

// When the new binary has to stay (its migrations cannot be undone), so does
// the bundle it was checked with.
func TestInstallKeptNewKeepsItsBundle(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.downErr = errors.New("irreversible")
	if _, err := Install(context.Background(), w.options(bin)); !errors.Is(err, ErrKeptNew) {
		t.Fatalf("err = %v, want ErrKeptNew", err)
	}
	if w.at != "b2" {
		t.Fatalf("bundle at %s under the new binary, want b2", w.at)
	}
}

// A bundle that cannot go back does not stop the previous binary from
// starting, and the reason is printed.
func TestInstallRollbackGoesOnWithoutTheBundle(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.restoreErr = errors.New("it has local edits (M manifest.yaml)")
	w.loads["OLD"] = "b1 b2"
	var log strings.Builder
	o := w.options(bin)
	o.Log = &log
	res, err := Install(context.Background(), o)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v, want ErrRolledBack", err)
	}
	if !strings.Contains(log.String(), "did NOT go back with the binary: it has local edits (M manifest.yaml)") {
		t.Fatalf("log:\n%s", log.String())
	}
	// It runs on b2 now: the next update must not take b1 for the bundle from
	// before it. Unless it did not come up on b2.
	if res.BundleLeft {
		t.Fatal("BundleLeft, although the previous binary is ready on the bundle")
	}
	w2, bin := newBundleWorld(t)
	w2.restoreErr = w.restoreErr
	if res, err = Install(context.Background(), w2.options(bin)); err == nil || res.RolledBack || !res.BundleLeft {
		t.Fatalf("Install = %+v, %v; want a failed rollback with BundleLeft", res, err)
	}
	if got := w.prevBundle(); got != "b1>b2" {
		t.Fatalf("fleet.prev.bundle = %q, want b1 with the bundle left at b2", got)
	}
}

// A git or podman that hangs does not use up the time the previous binary
// needs to start.
func TestInstallRollbackStartsAfterABundleStepThatHangs(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.hangs = true
	w.loads["OLD"] = "b1 b2"
	o := w.options(bin)
	o.RollbackTimeout = 2 * time.Second
	if _, err := Install(context.Background(), o); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v, want ErrRolledBack", err)
	}
	if got := w.started[len(w.started)-1]; got != "OLD@b2" {
		t.Fatalf("last start = %s, want OLD@b2", got)
	}
}

// An install refused before the swap leaves the old process running: the
// bundle under it goes back at once.
func TestInstallRefusedPutsTheBundleBack(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.versionErrs = []error{errors.New("no database")}
	if _, err := Install(context.Background(), w.options(bin)); !errors.Is(err, ErrNothingChanged) {
		t.Fatalf("err = %v, want ErrNothingChanged", err)
	}
	if w.at != "b1" || len(w.started) != 0 {
		t.Fatalf("bundle %s, starts %v; want b1 and no restart", w.at, w.started)
	}
}

// Reinstalling the live release (a nightly update with only a new bundle
// commit): there is no other binary to go back to, but there is a bundle.
func TestReinstallNotReadyGetsTheOldBundle(t *testing.T) {
	w, _ := newBundleWorld(t)
	same := filepath.Join(t.TempDir(), "fleet")
	if err := os.WriteFile(same, []byte("OLD"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Install(context.Background(), w.options(same))
	if !errors.Is(err, ErrBundleRolledBack) {
		t.Fatalf("err = %v, want ErrBundleRolledBack", err)
	}
	if want := []string{"OLD@b2", "OLD@b1"}; !reflect.DeepEqual(w.started, want) {
		t.Fatalf("started %v, want %v", w.started, want)
	}

	// Nothing to put back: the failure is reported as before, one start.
	w, _ = newBundleWorld(t)
	w.at, w.ready["OLD"] = "b1", false
	if _, err = Install(context.Background(), w.options(same)); err == nil || errors.Is(err, ErrBundleRolledBack) || len(w.started) != 1 {
		t.Fatalf("err = %v, starts %v; want the plain failure after one start", err, w.started)
	}
}

// `fleet release rollback` takes the bundle back with fleet.prev, and a second
// one returns to where the box was.
func TestRollbackTwiceReturnsBundleAndBinary(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.ready["NEW"] = true
	w.ships["NEW"] = w.ships["OLD"] // no migration in the way
	o := w.options(bin)
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if got := w.prevBundle(); got != "b1>b2" {
		t.Fatalf("after the install fleet.prev.bundle = %q, want b1>b2", got)
	}
	o.BundleBefore = nil
	for i, want := range []string{"OLD@b1", "NEW@b2", "OLD@b1"} {
		if err := Rollback(context.Background(), o); err != nil {
			t.Fatalf("rollback %d: %v", i+1, err)
		}
		if got := w.started[len(w.started)-1]; got != want {
			t.Fatalf("rollback %d started %s, want %s", i+1, got, want)
		}
	}
	if last := w.kept[len(w.kept)-1]; last != w.prevBundle() {
		t.Fatalf("kept %q, want what fleet.prev.bundle names (%q)", last, w.prevBundle())
	}
}

// A later update of the bundle alone keeps fleet.prev and its bundle, and the
// rollback after it still knows where the bundle is.
func TestRollbackAfterABundleOnlyUpdate(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.ready["NEW"] = true
	w.ships["NEW"] = w.ships["OLD"]
	w.loads["NEW"] = "b1 b2 b3"
	if _, err := Install(context.Background(), w.options(bin)); err != nil {
		t.Fatal(err)
	}
	o := w.options(bin)
	o.BundleBefore = []byte("b2>b3")
	w.at = "b3"
	if res, err := Install(context.Background(), o); err != nil || !res.Unchanged {
		t.Fatalf("reinstall = %+v, %v", res, err)
	}
	if got := w.prevBundle(); got != "b1>b3" {
		t.Fatalf("fleet.prev.bundle = %q, want b1>b3", got)
	}
	// Someone moved the bundle by hand before the next one: their commit is not
	// this updater's to leave behind.
	o.BundleBefore = []byte("hand>b2")
	w.at = "b2"
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if got := w.prevBundle(); got != "b1>b3" {
		t.Fatalf("fleet.prev.bundle = %q, want it untouched (b1>b3)", got)
	}
}

// An install that was handed no record must not leave the one of an older
// fleet.prev behind.
func TestInstallWithoutABundleRecordDropsTheStaleOne(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.ready["NEW"] = true
	sum, err := fileSHA256(filepath.Join(w.dir, liveName)) // what fleet.prev becomes
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, bundleRecordName), []byte(sum+"\nb0>b1"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := w.options(bin)
	o.BundleBefore = nil
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if got := w.prevBundle(); got != "" {
		t.Fatalf("fleet.prev.bundle = %q, want none", got)
	}
}

// A commit someone made by hand between the update's pull and the install is
// not the update's: it stays, and the output says so.
func TestInstallRollbackKeepsACommitMadeMeanwhile(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.at = "hand"
	w.loads = nil
	var log strings.Builder
	o := w.options(bin)
	o.Log = &log
	res, err := Install(context.Background(), o)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Install = %+v, %v; want a rollback", res, err)
	}
	if w.at != "hand" || !strings.Contains(log.String(), "did NOT go back") {
		t.Fatalf("bundle at %s; log:\n%s", w.at, log.String())
	}
}

// The machine goes down in the middle of `fleet release rollback`, at any step,
// and the operator runs it again: the box ends where the first one was going,
// each binary on file with its own bundle and schema, and one more rollback
// returns to where it began.
func TestRollbackCutOffAtAnyStepIsFinishedByTheNext(t *testing.T) {
	type powerLoss struct{}
	for _, migrated := range []bool{false, true} {
		steps := []string{"journal", "staged", "linked", "schema recorded", "recorded", "swapped", "bundle back", "starting", "known"}
		if migrated {
			steps = append(steps, "migrated down")
		}
		for _, stop := range steps {
			t.Run(fmt.Sprintf("%s migrated=%v", stop, migrated), func(t *testing.T) {
				w, bin := newBundleWorld(t)
				w.ready["NEW"] = true
				if !migrated {
					w.ships["NEW"] = w.ships["OLD"]
				}
				o := w.options(bin)
				o.MigrateDown = true
				if _, err := Install(context.Background(), o); err != nil {
					t.Fatal(err)
				}
				o.BundleBefore = nil
				o.atStep = func(step string) {
					if step == stop {
						panic(powerLoss{})
					}
				}
				func() {
					defer func() {
						if r := recover(); r != (powerLoss{}) {
							t.Fatalf("the rollback never got to %q (%v)", stop, r)
						}
					}()
					_ = Rollback(context.Background(), o)
				}()
				_ = w.Stop(context.Background(), "")
				_ = w.Start(context.Background(), "") // the box comes up again

				o.atStep = nil
				if err := Rollback(context.Background(), o); err != nil {
					t.Fatalf("the second rollback: %v", err)
				}
				check := func(live, prevBundle string, prevSchema int) {
					t.Helper()
					if got := w.started[len(w.started)-1]; got != live || w.refused {
						t.Fatalf("runs %s (refused by the database: %v), want %s", got, w.refused, live)
					}
					if from, _, _ := strings.Cut(w.prevBundle(), ">"); from != prevBundle {
						t.Fatalf("fleet.prev goes with %q, want %s", w.prevBundle(), prevBundle)
					}
					if got := w.record(); got != strconv.Itoa(prevSchema) {
						t.Fatalf("fleet.prev.schema = %s, want %d", got, prevSchema)
					}
					if _, err := os.Stat(filepath.Join(w.dir, rollbackJournalName)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("the journal is still there (%v)", err)
					}
				}
				check("OLD@b1", "b2", w.ships["NEW"])
				if err := Rollback(context.Background(), o); err != nil {
					t.Fatalf("the third rollback: %v", err)
				}
				check("NEW@b2", "b1", w.ships["OLD"])
			})
		}
	}
}

// An update after a rollback that was cut off goes on from the bundle that
// belongs to the binary the rollback put back.
func TestInterruptedRollbackBundle(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.ready["NEW"], w.ships["NEW"] = true, w.ships["OLD"]
	o := w.options(bin)
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	stopAt := func(stop string) {
		defer func() { _ = recover() }()
		o.atStep = func(step string) {
			if step == stop {
				panic(stop)
			}
		}
		_ = Rollback(context.Background(), o)
	}
	stopAt("recorded") // the binary did not go back yet
	if got, _ := InterruptedRollbackBundle(w.dir); got != nil {
		t.Fatalf("record %q while the newer binary is live, want none", got)
	}
	stopAt("swapped")
	if got, at := InterruptedRollbackBundle(w.dir); string(got) != "b1>b2" || time.Since(at).Abs() > time.Minute {
		t.Fatalf("record %q of %v, want b1>b2 of now", got, at)
	}
	stopAt("starting") // the bundle is back: there is nothing to go on with
	if got, _ := InterruptedRollbackBundle(w.dir); got != nil {
		t.Fatalf("record %q with the bundle back, want none", got)
	}
	o.atStep = nil
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if got, _ := InterruptedRollbackBundle(w.dir); got != nil {
		t.Fatalf("record %q after an install, want none", got)
	}
}

// cutOff runs a rollback that loses power at step.
func (w *bundleWorld) cutOff(o InstallOptions, step string) {
	w.t.Helper()
	defer func() {
		if r := recover(); r != step {
			w.t.Fatalf("the rollback never got to %q (%v)", step, r)
		}
	}()
	o.atStep = func(at string) {
		if at == step {
			panic(step)
		}
	}
	_ = Rollback(context.Background(), o)
}

// A rollback that ended, badly, is over: the next one returns to the release it
// left.
func TestRollbackThatDidNotComeUpIsReversedByTheNext(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.ready["NEW"], w.ships["NEW"] = true, w.ships["OLD"]
	o := w.options(bin)
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	w.ready["OLD"] = false
	if err := Rollback(context.Background(), o); err == nil {
		t.Fatal("the previous binary is not ready, and the rollback says nothing")
	}
	if err := Rollback(context.Background(), o); err != nil || w.started[len(w.started)-1] != "NEW@b2" {
		t.Fatalf("second rollback: %v, started %v", err, w.started)
	}
}

// Power fails after `rollback --migrate-down` swapped the binaries and before
// it undid the migrations. An update that follows keeps the previous binary,
// and has to know the versions that one runs on, not those it found.
func TestUpdateAfterAMigrateDownThatWasCutOff(t *testing.T) {
	for _, newerReady := range []bool{true, false} {
		t.Run(fmt.Sprintf("ready=%v", newerReady), func(t *testing.T) {
			w, bin := newBundleWorld(t)
			w.ready["NEW"] = true
			o := w.options(bin)
			o.MigrateDown = true
			if _, err := Install(context.Background(), o); err != nil {
				t.Fatal(err)
			}
			w.cutOff(o, "swapped")
			_ = w.Restart(context.Background(), "")
			if !w.refused {
				t.Fatal("fixture: the previous binary should refuse the database")
			}
			newer := filepath.Join(t.TempDir(), "fleet")
			if err := os.WriteFile(newer, []byte("NEWER"), 0o700); err != nil {
				t.Fatal(err)
			}
			w.ships["NEWER"], w.ready["NEWER"], w.downShips = 217, newerReady, 217
			o.Binary, o.BundleBefore = newer, []byte("b1>b2")
			_, err := Install(context.Background(), o)
			if newerReady {
				if err != nil || w.record() != "214" {
					t.Fatalf("Install: %v; fleet.prev.schema %s, want 214", err, w.record())
				}
				err = Rollback(context.Background(), o)
			} else if errors.Is(err, ErrRolledBack) {
				err = nil
			}
			if err != nil || w.live() != "OLD" || w.refused || w.db != 214 {
				t.Fatalf("back on %s (refused %v, database %d): %v", w.live(), w.refused, w.db, err)
			}
		})
	}
}

// Power fails between the two renames of a rollback, and the release that is
// still live is installed again: the previous one is not lost.
func TestReinstallAfterARollbackCutOffBetweenTheRenames(t *testing.T) {
	w, bin := newBundleWorld(t)
	w.ready["NEW"] = true
	o := w.options(bin)
	o.MigrateDown = true
	if _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	w.cutOff(o, "recorded")
	o.BundleBefore = []byte("b2>b2")
	if res, err := Install(context.Background(), o); err != nil || !res.Unchanged {
		t.Fatalf("Install = %+v, %v", res, err)
	}
	if prev, _ := os.ReadFile(filepath.Join(w.dir, prevName)); string(prev) != "OLD" || w.record() != "214" || w.prevBundle() != "b1>b2" {
		t.Fatalf("fleet.prev is %s on schema %s with bundle %q, want OLD, 214 and b1>b2", prev, w.record(), w.prevBundle())
	}
	if err := Rollback(context.Background(), o); err != nil || w.started[len(w.started)-1] != "OLD@b1" {
		t.Fatalf("Rollback: %v, started %v", err, w.started)
	}
}
