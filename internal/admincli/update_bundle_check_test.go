// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// update.sh and the client bundle (ADR-0139), run for real against the box of
// update_handover_test.go: the new release's stub answers `validate-config
// --boot-bundle` from words in the manifest, `release bundle` is the real verb.

const goodManifest = "sandbox:\n  image: localhost/x:1\n"

func (b *updateBox) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // a fixture repository
	cmd.Dir, cmd.Env = dir, b.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// publish commits manifest to the bundle's origin and returns the commit.
func (b *updateBox) publish(t *testing.T, manifest string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(b.clientOrigin, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	b.git(t, b.clientOrigin, "commit", "-aqm", "next")
	return b.git(t, b.clientOrigin, "rev-parse", "HEAD")
}

func (b *updateBox) update(t *testing.T, extra []string, args ...string) (string, int) {
	t.Helper()
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), extra, append([]string{"--yes"}, args...)...)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out, 0
	case errors.As(err, &exit):
		return out, exit.ExitCode()
	}
	t.Fatal(err)
	return "", 0
}

func (b *updateBox) calls(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(b.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// assertAfter checks where the bundle and the binary ended up.
func (b *updateBox) assertAfter(t *testing.T, out, commit string, installed bool) {
	t.Helper()
	if got := b.git(t, b.client, "rev-parse", "HEAD"); got != commit {
		t.Errorf("the bundle is at %s, want %s\n%s", got, commit, out)
	}
	if got := "v"+b.version(t) == fixtureTag; got != installed {
		t.Errorf("new release installed = %v, want %v\n%s", got, installed, out)
	}
	if left, _ := filepath.Glob(filepath.Join(b.cache, "bundle-check.*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestUpdateHoldsACommitTheReleaseDoesNotStartWith(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		manifest, why string
		pin           bool
	}{
		"unknown key":      {goodManifest + "# REFUSED\n", `unknown field "brandng"`, false},
		"pinned":           {goodManifest + "# REFUSED\n", `unknown field "brandng"`, true},
		"removed variable": {goodManifest + "# RETIRED\n", "uses CHAT_X", false},
		"providers":        {goodManifest + "# PROVIDERS\n", "provider has no key", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUpdateBox(t)
			before := b.git(t, b.client, "rev-parse", "HEAD")
			bad := b.publish(t, tc.manifest)
			var args []string
			if tc.pin {
				args = []string{"--pin", bad}
			}
			out, rc := b.update(t, nil, args...)
			if rc != 3 {
				t.Errorf("exit %d, want 3 (the bundle did not advance)\n%s", rc, out)
			}
			b.assertAfter(t, out, before, true)
			for _, want := range []string{bad[:12] + " was NOT taken", tc.why, "stays at " + before[:12]} {
				if !strings.Contains(out, want) {
					t.Errorf("the output lacks %q\n%s", want, out)
				}
			}
			if strings.Contains(out, "bundle-check.") {
				t.Errorf("the output names the private copy instead of the checkout\n%s", out)
			}
			// The service re-reads the live folder: it never held the commit.
			if strings.Contains(b.calls(t), "live=REFUSED") {
				t.Errorf("the refused commit reached the live folder\n%s", b.calls(t))
			}
		})
	}
}

func TestUpdateRefusesWhenTheBundleInPlaceDoesNotStart(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	b.publish(t, goodManifest+"# REFUSED\n")
	b.git(t, b.client, "pull", "-q")
	before := b.git(t, b.client, "rev-parse", "HEAD")
	for _, args := range [][]string{{"--no-pull", "--tag", fixtureTag}, nil} {
		out, rc := b.update(t, nil, args...)
		if rc == 0 || rc == 3 || !strings.Contains(out, "nothing was installed") || !strings.Contains(out, `unknown field "brandng"`) {
			t.Errorf("%v: exit %d\n%s", args, rc, out)
		}
		b.assertAfter(t, out, before, false)
	}
	if strings.Contains(b.calls(t), "release install") {
		t.Error("the install ran")
	}
	// The commit that repairs it is taken.
	fixed := b.publish(t, goodManifest)
	out, rc := b.update(t, nil)
	if rc != 0 {
		t.Errorf("exit %d\n%s", rc, out)
	}
	b.assertAfter(t, out, fixed, true)
}

// Providers that cannot be built from the files may come from the admin UI; a
// box that already runs that way keeps getting its bundle commits.
func TestUpdateTakesACommitWithTheProviderGapTheBoxHas(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	b.publish(t, goodManifest+"# PROVIDERS\n")
	b.git(t, b.client, "pull", "-q")
	next := b.publish(t, goodManifest+"# PROVIDERS 2\n")
	out, rc := b.update(t, nil)
	if rc != 0 || !strings.Contains(out, "configured in the admin UI") {
		t.Errorf("exit %d\n%s", rc, out)
	}
	b.assertAfter(t, out, next, true)
}

// Whatever stops the run between the pull and the install, and an install that
// rolls back, leaves the bundle where the update found it.
func TestUpdateThatDoesNotInstallPutsTheBundleBack(t *testing.T) {
	t.Parallel()
	for name, env := range map[string]string{"stopped before the install": "STUB_LATE_FAILURE=1", "rolled back": "STUB_INSTALL_ROLLS_BACK=1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUpdateBox(t)
			before := b.git(t, b.client, "rev-parse", "HEAD")
			out, rc := b.update(t, []string{env})
			if rc == 0 || !strings.Contains(out, "is back at "+before[:12]) {
				t.Errorf("exit %d\n%s", rc, out)
			}
			b.assertAfter(t, out, before, false)
			if branch := b.git(t, b.client, "symbolic-ref", "--short", "HEAD"); branch != "main" {
				t.Errorf("on %q, want main", branch)
			}
		})
	}
}

// Local edits in the checkout: checked together with the new commit, and
// still there afterwards, also when the bundle would have to go back.
func TestUpdateKeepsLocalBundleEdits(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	manifest := filepath.Join(b.client, "manifest.yaml")
	edited := goodManifest + "# mine\n"
	if err := os.WriteFile(manifest, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	next := b.git(t, b.clientOrigin, "rev-parse", "HEAD")
	out, rc := b.update(t, []string{"STUB_INSTALL_ROLLS_BACK=1"})
	if rc == 0 || !strings.Contains(out, "has local edits (M manifest.yaml)") || !strings.Contains(out, "to go back by hand: git -C "+b.client) {
		t.Errorf("exit %d\n%s", rc, out)
	}
	if raw, _ := os.ReadFile(manifest); string(raw) != edited {
		t.Errorf("the edit is gone: %q", raw)
	}
	b.assertAfter(t, out, next, false)
}

// A release from before the check and the record installs as it always did.
func TestUpdateToAReleaseWithoutTheBundleCheck(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	next := b.git(t, b.clientOrigin, "rev-parse", "HEAD")
	out, rc := b.update(t, []string{"STUB_NO_BUNDLE_VERBS=1", "STUB_NO_EXTRACT=1"})
	if rc != 0 || !strings.Contains(out, "predates the client bundle check") || !strings.Contains(out, "will not put it back") {
		t.Errorf("exit %d\n%s", rc, out)
	}
	b.assertAfter(t, out, next, true)
	if strings.Contains(b.calls(t), "--bundle-record") {
		t.Error("a release that does not know --bundle-record was given it")
	}
}
