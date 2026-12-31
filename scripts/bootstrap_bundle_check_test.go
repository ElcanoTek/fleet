// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Re-running bootstrap on a box that has a client checkout must not move it to
// a commit the release does not start with (ADR-0140). It runs bootstrap.sh's
// own fleet_bootstrap_may_take with the real binary, and pins that both ways
// the checkout moves ask it first.
func TestBootstrapHoldsACommitTheReleaseDoesNotStartWith(t *testing.T) {
	bin := buildFleet(t)
	root := repoRoot(t)
	boot := readFile(t, root, "scripts/bootstrap.sh")
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("cp", "-r", filepath.Join(root, "config", "default")+"/.", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	manifest := readFile(t, dir, "manifest.yaml")
	commit := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-qm", name)
		git("tag", name)
	}
	git("init", "-q", "-b", "main")
	commit("now", manifest)
	commit("good", manifest+"# a comment\n")
	commit("bad", manifest+"brandng: {}\n")
	// Checked in a copy, a link into the checkout means the commit's own file.
	put := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "linked.yaml"), filepath.Join(dir, "sandbox", "linked")); err != nil {
		t.Fatal(err)
	}
	put("linked.yaml", "FROM x\n")
	commit("link", "sandbox:\n  containerfile: sandbox/linked\n")
	if err := os.Remove(filepath.Join(dir, "linked.yaml")); err != nil {
		t.Fatal(err)
	}
	commit("badlink", "sandbox:\n  containerfile: sandbox/linked\n")
	git("reset", "-q", "--hard", "now")
	env := filepath.Join(t.TempDir(), "fleet.env")
	if err := os.WriteFile(env, []byte("OPENROUTER_API_KEY=sk-or-placeholder-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	take := func(ref string) (string, error) {
		cmd := exec.Command("bash", "-c", `set -euo pipefail
. "$ROOT/scripts/lib/retired-bundle.sh"; . "$ROOT/scripts/lib/bundle-check.sh"
warn() { printf '%s\n' "$*" >&2; }
FLEET_RELEASE_BIN="$BIN" ENV_FILE="$E" RELEASE_TAG=v2026.12.30.1
`+shellFunc(t, boot, "fleet_bootstrap_may_take")+`
fleet_bootstrap_may_take "$DIR" "$REF"`)
		cmd.Env = append(os.Environ(), "ROOT="+root, "BIN="+bin, "E="+env, "DIR="+dir, "REF="+ref)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, ref := range []string{"now", "good", "link", "no-such-ref"} {
		if out, err := take(ref); err != nil {
			t.Errorf("%s was refused: %v\n%s", ref, err, out)
		}
	}
	if out, err := take("badlink"); err == nil || !strings.Contains(out, "linked: ") {
		t.Errorf("a link whose file the commit takes out: err=%v\n%s", err, out)
	}
	out, err := take("bad")
	if err == nil || !strings.Contains(out, "was NOT taken") || !strings.Contains(out, "brandng") {
		t.Errorf("err=%v\n%s", err, out)
	}
	if git("rev-parse", "HEAD") != git("rev-parse", "now") || git("status", "--porcelain") != "" {
		t.Error("the check changed the checkout")
	}
	for _, move := range []string{"git -C \"$CHECKOUT\" checkout --quiet --no-overwrite-ignore \"$CLIENT_CONFIG_REF\"", "fleet_bundle_advance \"$CHECKOUT\""} {
		ask, at := strings.Index(boot, "fleet_bootstrap_may_take \"$CHECKOUT\""), strings.Index(boot, move)
		if ask < 0 || at < ask {
			t.Errorf("bootstrap.sh must ask before %q", move)
		}
	}
}
