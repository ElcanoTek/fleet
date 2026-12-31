// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
)

// update.sh and the client bundle (ADR-0140), run for real against the box of
// update_handover_test.go: the new release's stub answers `validate-config
// --boot-bundle` from words in the manifest, `release bundle` is the real verb.

const goodManifest = "sandbox:\n  image: localhost/x:1\n"

func (b *updateBox) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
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
	chown := filepath.Join(filepath.Dir(b.install), "shim", "chown")
	if err := os.WriteFile(chown, []byte("#!/bin/sh\necho \"chown $*\" >> '"+b.log+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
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
	// The fetch wrote to the service user's checkout as root; the run that
	// stopped after it gave the files back.
	if calls := b.calls(t); strings.LastIndex(calls, "chown -R fleet: "+b.client) < strings.LastIndex(calls, " fetch") {
		t.Errorf("the checkout was not given back to the service user\n%s", calls)
	}
	// The commit that repairs it is taken.
	fixed := b.publish(t, goodManifest)
	out, rc := b.update(t, nil)
	if rc != 0 {
		t.Errorf("exit %d\n%s", rc, out)
	}
	b.assertAfter(t, out, fixed, true)
}

// Only a certain no holds a commit. Providers that cannot be built from the
// files may come from the admin UI, a variable from a supervisor this check does
// not see, and a check that did not run says nothing: the commit is taken, with a
// warning — for the providers only on the commit that takes them out.
func TestUpdateTakesACommitTheCheckCannotJudge(t *testing.T) {
	t.Parallel()
	const noProviders = "leaves the LLM providers to the admin UI"
	for name, tc := range map[string]struct {
		was, manifest string
		warns         []string
	}{
		"providers go to the admin UI": {goodManifest, goodManifest + "# PROVIDERS\n", []string{noProviders, "provider has no key"}},
		"providers are there already":  {goodManifest + "# PROVIDERS\n", goodManifest + "# PROVIDERS 2\n", nil},
		"a variable not known here":    {goodManifest, goodManifest + "# UNKNOWN\n", []string{"could not check whether", "ACME_REF is not set"}},
		"the check did not run":        {goodManifest, goodManifest + "# CRASH\n", []string{"could not check whether", "the check itself failed (exit 1)"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUpdateBox(t)
			b.publish(t, tc.was+"# was\n")
			b.git(t, b.client, "pull", "-q")
			next := b.publish(t, tc.manifest)
			out, rc := b.update(t, nil)
			if rc != 0 || strings.Contains(out, "does not start with") && !strings.Contains(out, "could not check") {
				t.Errorf("exit %d\n%s", rc, out)
			}
			for _, want := range tc.warns {
				if !strings.Contains(out, want) {
					t.Errorf("the output lacks %q\n%s", want, out)
				}
			}
			if tc.warns == nil && (strings.Contains(out, noProviders) || strings.Contains(out, "could not check")) {
				t.Errorf("a box that runs this way is warned on every update\n%s", out)
			}
			b.assertAfter(t, out, next, true)
		})
	}
}

// addSubmodule gives the box's bundle the submodule mcp, as git clones it with
// --recurse-submodules.
func (b *updateBox) addSubmodule(t *testing.T, config ...string) (publishMCP func(body string) string, mcpAt func() string) {
	t.Helper()
	b.env = append(b.env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always")
	origin := filepath.Join(filepath.Dir(b.clientOrigin), "mcp-origin")
	if err := os.Mkdir(origin, 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(body string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, "server.py"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		b.git(t, origin, "add", "-A")
		b.git(t, origin, "commit", "-qm", "next")
		return b.git(t, origin, "rev-parse", "HEAD")
	}
	b.git(t, origin, "init", "-q", "-b", "main")
	put("# 1\n")
	b.git(t, b.clientOrigin, "submodule", "--quiet", "add", origin, "mcp")
	b.git(t, b.clientOrigin, "commit", "-qm", "with mcp")
	b.git(t, b.client, "pull", "-q")
	b.git(t, b.client, "submodule", "--quiet", "update", "--init")
	for _, kv := range config {
		b.git(t, b.client, "config", kv, "true")
	}
	publishMCP = func(body string) string {
		t.Helper()
		commit := put(body)
		b.git(t, filepath.Join(b.clientOrigin, "mcp"), "pull", "-q")
		b.git(t, b.clientOrigin, "commit", "-qam", "newer mcp")
		return commit
	}
	return publishMCP, func() string { return b.git(t, filepath.Join(b.client, "mcp"), "rev-parse", "HEAD") }
}

// With submodule.recurse=true `git pull` updates the submodules too, and so does
// an update; the check sees them as they will be.
func TestUpdateFollowsSubmodulesWhereGitPullDoes(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	publishMCP, mcpAt := b.addSubmodule(t, "submodule.recurse")
	good := publishMCP("# 2\n")
	next := b.git(t, b.clientOrigin, "rev-parse", "HEAD")
	out, rc := b.update(t, nil)
	if rc != 0 || mcpAt() != good {
		t.Errorf("exit %d, mcp at %s, want %s\n%s", rc, mcpAt(), good, out)
	}
	b.assertAfter(t, out, next, true)

	publishMCP("# SUBREFUSED\n")
	out, rc = b.update(t, nil, "--tag", fixtureTag)
	if rc != 3 || mcpAt() != good || !strings.Contains(out, "was NOT taken") {
		t.Errorf("exit %d, mcp at %s, want 3 and %s\n%s", rc, mcpAt(), good, out)
	}
	b.assertAfter(t, out, next, true)
	if s := b.git(t, b.client, "status", "--porcelain"); s != "" {
		t.Errorf("status %q\n%s", s, out)
	}
	if strings.Contains(b.calls(t), "live=REFUSED") {
		t.Errorf("the refused submodule commit reached the live folder\n%s", b.calls(t))
	}
}

// Submodules, moved with the bundle or left behind as git does by default, are
// where they were after a rollback.
func TestUpdateRollbackWithSubmodules(t *testing.T) {
	t.Parallel()
	for name, config := range map[string][]string{"left behind": nil, "recurse": {"submodule.recurse"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUpdateBox(t)
			publishMCP, mcpAt := b.addSubmodule(t, config...)
			before, mcp := b.git(t, b.client, "rev-parse", "HEAD"), mcpAt()
			publishMCP("# 2\n")
			out, rc := b.update(t, []string{"STUB_INSTALL_ROLLS_BACK=1"})
			if rc == 0 || mcpAt() != mcp {
				t.Errorf("exit %d, mcp at %s, want %s\n%s", rc, mcpAt(), mcp, out)
			}
			b.assertAfter(t, out, before, false)
			if s := b.git(t, b.client, "status", "--porcelain"); s != "" {
				t.Errorf("status %q\n%s", s, out)
			}
		})
	}
}

// git replaces an ignored file a new commit starts to track without a word; an
// update leaves the operator's file, and the commit, alone.
func TestUpdateKeepsAnIgnoredFile(t *testing.T) {
	t.Parallel()
	for _, pin := range []bool{false, true} {
		b := newUpdateBox(t)
		commit := func(file, body string) string {
			t.Helper()
			if err := os.WriteFile(filepath.Join(b.clientOrigin, file), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			b.git(t, b.clientOrigin, "add", "-f", file)
			b.git(t, b.clientOrigin, "commit", "-qm", file)
			return b.git(t, b.clientOrigin, "rev-parse", "HEAD")
		}
		before := commit(".gitignore", "local.yaml\n")
		b.git(t, b.client, "pull", "-q")
		mine := filepath.Join(b.client, "local.yaml")
		if err := os.WriteFile(mine, []byte("mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		next, args := commit("local.yaml", "from git\n"), []string(nil)
		if pin {
			args = []string{"--pin", next}
		}
		out, rc := b.update(t, nil, args...)
		if !strings.Contains(out, "local.yaml") || !strings.Contains(out, "would be overwritten") || rc != 3 {
			t.Errorf("pin=%v: exit %d\n%s", pin, rc, out)
		}
		if raw, _ := os.ReadFile(mine); string(raw) != "mine\n" {
			t.Errorf("pin=%v: the file now holds %q\n%s", pin, raw, out)
		}
		b.assertAfter(t, out, before, true)
	}
}

// A pin that cannot be checked out is a bundle that did not advance, like a
// refused pull.
func TestUpdateToAPinThatALocalEditBlocks(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	before := b.git(t, b.client, "rev-parse", "HEAD")
	pin := b.publish(t, goodManifest+"# 2\n")
	manifest := filepath.Join(b.client, "manifest.yaml")
	if err := os.WriteFile(manifest, []byte(goodManifest+"# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := b.update(t, nil, "--pin", pin)
	if raw, _ := os.ReadFile(manifest); rc != 3 || !strings.Contains(string(raw), "# mine") {
		t.Errorf("exit %d, manifest %q\n%s", rc, raw, out)
	}
	b.assertAfter(t, out, before, true)
}

// updateWithPID is an update.sh that a stub can signal: its process ID is in
// <log>.pid.
func (b *updateBox) updateWithPID(t *testing.T, extra ...string) (string, error) {
	t.Helper()
	script := filepath.Join(filepath.Dir(b.install), "run.sh")
	if err := os.WriteFile(script, []byte("echo $$ > '"+b.log+".pid'\nexec bash '"+filepath.Join(b.src, "scripts", "update.sh")+"' --yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return b.run(t, script, extra)
}

// The SSH session closes. During the install the update goes on to its end,
// operator files included; before it, it stops and puts the bundle back.
func TestUpdateWhoseTerminalCloses(t *testing.T) {
	t.Parallel()
	// Run where SIGHUP is ignored (nohup), the script would ignore it too: a
	// signal this process handles is back at its default in a child.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(hup) })
	b := newUpdateBox(t)
	next := b.git(t, b.clientOrigin, "rev-parse", "HEAD")
	out, err := b.updateWithPID(t, "STUB_INSTALL_HANGUP=1")
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	b.assertAfter(t, out, next, true)
	if m, _ := os.ReadFile(filepath.Join(b.deploy, ".fleet-deploy")); strings.TrimSpace(string(m)) != strings.TrimPrefix(fixtureTag, "v") {
		t.Errorf("the operator files are %q, want the new release's\n%s", m, out)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.state, "update.log")); !strings.Contains(string(raw), fixtureTag) {
		t.Errorf("update.log holds %q, want the rest of the output", raw)
	}

	b = newUpdateBox(t)
	before := b.git(t, b.client, "rev-parse", "HEAD")
	out, err = b.updateWithPID(t, "STUB_LATE_HANGUP=1")
	if err == nil || !strings.Contains(out, "is back at "+before[:12]) {
		t.Errorf("%v\n%s", err, out)
	}
	b.assertAfter(t, out, before, false)
}

// A commit made by hand while the update waits for the box to go idle is not
// the update's to take back.
func TestUpdateKeepsACommitMadeMeanwhile(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	next := b.git(t, b.clientOrigin, "rev-parse", "HEAD")
	out, rc := b.update(t, []string{"STUB_LATE_COMMIT=1", "STUB_INSTALL_ROLLS_BACK=1"})
	if rc == 0 || !strings.Contains(out, "no longer where the update left it") {
		t.Errorf("exit %d\n%s", rc, out)
	}
	if parent := b.git(t, b.client, "rev-parse", "HEAD^"); parent != next {
		t.Errorf("the commit is gone: HEAD^ is %s, want %s\n%s", parent, next, out)
	}
}

// tar says 1 for a file that changed while it was read: the copy still tells.
func TestUpdateChecksABundleThatIsWrittenTo(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	tar, err := exec.LookPath("tar")
	if err != nil {
		t.Skip("tar not available")
	}
	shim := filepath.Join(filepath.Dir(b.install), "shim", "tar")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\n'"+tar+"' \"$@\" || exit\ncase \" $* \" in *' -cf '*) exit 1 ;; esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := b.git(t, b.client, "rev-parse", "HEAD")
	b.publish(t, goodManifest+"# REFUSED\n")
	out, rc := b.update(t, nil)
	if rc != 3 || !strings.Contains(out, `unknown field "brandng"`) || strings.Contains(b.calls(t), "live=REFUSED") {
		t.Errorf("exit %d\n%s\n%s", rc, out, b.calls(t))
	}
	b.assertAfter(t, out, before, true)
}

// `release install` killed before it swapped anything: the script puts the
// bundle back itself.
func TestUpdateWhoseInstallIsKilled(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	before := b.git(t, b.client, "rev-parse", "HEAD")
	out, rc := b.update(t, []string{"STUB_INSTALL_KILLED=1"})
	if rc == 0 || !strings.Contains(out, "is back at "+before[:12]) {
		t.Errorf("exit %d\n%s", rc, out)
	}
	b.assertAfter(t, out, before, false)
}

// An update killed after it pulled the bundle, and the next one: a rollback of
// that one goes to the bundle from before both.
func TestUpdateAfterAKilledUpdate(t *testing.T) {
	t.Parallel()
	b := newUpdateBox(t)
	before := b.git(t, b.client, "rev-parse", "HEAD")
	next := b.git(t, b.clientOrigin, "rev-parse", "HEAD")
	serviceReadyFor(t, filepath.Join(filepath.Dir(b.install), "shim", "systemctl"), time.Minute)
	out, err := b.updateWithPID(t, "STUB_LATE_KILL=1")
	if err == nil || b.git(t, b.client, "rev-parse", "HEAD") != next {
		t.Fatalf("fixture: want a killed run with the bundle pulled (err %v)\n%s", err, out)
	}
	out, rc := b.update(t, []string{"STUB_INSTALL_ROLLS_BACK=1"})
	if rc == 0 || !strings.Contains(out, "did not finish") || !strings.Contains(out, "is back at "+before[:12]) {
		t.Errorf("exit %d\n%s", rc, out)
	}
	b.assertAfter(t, out, before, false) // and no private copy of either run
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
	if rc == 0 || !strings.Contains(out, "has local edits (M manifest.yaml)") || !strings.Contains(out, "to go back by hand, ") {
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

// bareBox is a box on the generic bundle whose service loads it from dir, as
// before #1655: the next update moves the service to a copy in its state
// directory. loaded is the first line of the manifest the service loads.
func bareBox(t *testing.T, dirOf func(*updateBox) string) (b *updateBox, loaded func() string) {
	t.Helper()
	b = newUpdateBox(t)
	base, dir := filepath.Dir(b.install), dirOf(b)
	manifest := filepath.Join(dir, "manifest.yaml")
	if _, err := os.Stat(manifest); err != nil { // the operator tree, or a copy
		copyTree(t, filepath.Join(b.src, "config", "default"), dir)
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	put := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	put(manifest, "# the previous release's\n"+string(raw), 0o600)
	env := filepath.Join(base, "fleet.env")
	put(env, "FLEET_CLIENT_CONFIG_DIR="+dir+"\nFLEET_SANDBOX_IMAGE=localhost/x:1\n", 0o600)
	if err := os.RemoveAll(b.client); err != nil {
		t.Fatal(err)
	}
	put(filepath.Join(b.src, ".fleet-state", "client-config.dir"), dir+"\n", 0o600)
	// The copy is /var/lib/<StateDirectory>/bundle.
	put(filepath.Join(base, "shim", "systemctl"), "#!/bin/sh\ncase \"$*\" in cat*) ;; *' StateDirectory '*) echo '../..'"+base+"/home ;; *' User '*) id -un ;;\n"+
		"*ActiveEnterTimestampMonotonic*) echo 0 ;; *) exit 1 ;; esac\n", 0o700)
	b.env = append(b.env, "FLEET_SANDBOX_IMAGE=localhost/x:1")
	return b, func() string {
		t.Helper()
		body, err := os.ReadFile(env)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, _ := strings.Cut(string(body), "FLEET_CLIENT_CONFIG_DIR=")
		at, _, _ := strings.Cut(rest, "\n")
		if raw, err = os.ReadFile(filepath.Join(strings.Trim(at, `"'`), "manifest.yaml")); err != nil {
			t.Fatal(err)
		}
		first, _, _ := strings.Cut(string(raw), "\n")
		return first
	}
}

// The update of a bare box changes which directory the service loads. Wherever
// it ends, that directory holds what the binary that is live then ran on.
func TestUpdateThatMovesABareInstallToItsCopy(t *testing.T) {
	t.Parallel()
	const previous = "# the previous release's"
	for name, dirOf := range map[string]func(*updateBox) string{
		"from a source checkout": func(b *updateBox) string { return filepath.Join(b.src, "config", "default") },
		"from the operator tree": func(b *updateBox) string { return filepath.Join(b.deploy, "config", "default") },
		"from a copy elsewhere": func(b *updateBox) string {
			dir := filepath.Join(filepath.Dir(b.install), "elsewhere")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".fleet-staged-from"), []byte(filepath.Join(b.src, "config", "default")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		},
	} {
		for outcome, env := range map[string]string{"good": "", "stopped before the install": "STUB_LATE_FAILURE=1", "rolled back": "STUB_INSTALL_ROLLS_BACK=1", "killed, then rolled back": "STUB_LATE_KILL=1"} {
			t.Run(name+", "+outcome, func(t *testing.T) {
				t.Parallel()
				b, loaded := bareBox(t, dirOf)
				if outcome == "killed, then rolled back" {
					if out, err := b.updateWithPID(t, env); err == nil || loaded() == previous {
						t.Fatalf("fixture: want a killed run with the new copy in place (err %v)\n%s", err, out)
					}
					env = "STUB_INSTALL_ROLLS_BACK=1"
				}
				out, rc := b.update(t, strings.Fields(env))
				if !strings.Contains(out, "default bundle staged") && !strings.Contains(out, "default bundle refreshed") {
					t.Fatalf("fixture: the service was not moved\n%s", out)
				}
				if good := outcome == "good"; good != (rc == 0) || good == (loaded() == previous) {
					t.Errorf("exit %d, and the service loads a bundle that begins %q\n%s", rc, loaded(), out)
				}
			})
		}
	}
}

// loadBundleStub is the new release's `validate-config --boot-bundle` where the
// answer must come from the server's loader: args are the bundle and the folder
// it stands in for (cmd/fleet has the real verb, which does more).
func loadBundleStub(args []string) int {
	data, err := os.MkdirTemp("", "admincli-load-")
	if err != nil {
		return 1
	}
	defer func() { _ = os.RemoveAll(data) }()
	_ = os.Setenv("FLEET_DATA_DIR", data)
	var doubts []string
	if place := args[1]; place == "" {
		_, err = clientconfig.Load(args[0])
	} else {
		placed, perr := clientconfig.PlaceCopy(args[0], place)
		if perr != nil {
			fmt.Println(perr)
			return 1
		}
		_, doubts, err = placed.Load()
	}
	if len(doubts) > 0 {
		fmt.Println(strings.Join(doubts, "\n"))
		return 10
	}
	if err != nil {
		fmt.Println(err)
		return 8
	}
	return 0
}

// A commit is checked in a copy at another path, and must be judged as in the
// checkout: a path that leads into the checkout means the new commit's file, not
// the one that is there now, and one that leaves it is found from there. Each
// good case starts in place and would be held, or each bad one taken, by a check
// that follows such a path from the copy.
func TestUpdateJudgesPathsAsInTheCheckout(t *testing.T) {
	t.Parallel()
	const (
		logo = goodManifest + "branding:\n  logo: logo.svg\n"
		svg  = "<svg/>"
	)
	link := func(to string) string { return "->" + to }
	for name, tc := range map[string]struct {
		was, local, next map[string]string // the commit before, files made by hand in the checkout, the commit
		alias            bool              // the configured path is a symlink
		submodule        bool              // the link and its target come with the submodule mcp
		rc               int
		says             string
	}{
		"absolute link":                       {next: map[string]string{"manifest.yaml": logo, "logo.svg": link("@/a/x.svg"), "a/x.svg": svg}},
		"absolute link, its new target bad":   {was: map[string]string{"a": svg}, next: map[string]string{"manifest.yaml": logo, "logo.svg": link("@/a"), "a": "", "a/x.svg": svg}, rc: 3, says: "not a regular file"},
		"absolute link, its target taken out": {was: map[string]string{"a": svg, "b": "b"}, next: map[string]string{"manifest.yaml": logo, "logo.svg": link("@/a"), "a": ""}, rc: 3, says: "no such file"},
		"the configured path is a symlink":    {alias: true, next: map[string]string{"manifest.yaml": logo, "logo.svg": link("@/x.svg"), "x.svg": svg}},
		"link to a directory":                 {next: map[string]string{"manifest.yaml": logo, "logo.svg": link("d/x.svg"), "d": link("@/a/b"), "a/b/x.svg": svg}},
		"untracked link":                      {local: map[string]string{"logo.svg": link("@/x.svg")}, next: map[string]string{"manifest.yaml": logo, "x.svg": svg}},
		"untracked link, its target bad":      {was: map[string]string{"x": "brand: 1\n"}, local: map[string]string{"logo.svg": link("@/x")}, next: map[string]string{"manifest.yaml": logo, "x": "", "x/y": "y"}, rc: 3, says: "not a regular file"},
		"locally edited link":                 {was: map[string]string{"logo.svg": svg}, local: map[string]string{"logo.svg": link("@/x.svg")}, next: map[string]string{"manifest.yaml": logo, "x.svg": svg}},
		"link in a submodule":                 {submodule: true, was: map[string]string{"manifest.yaml": goodManifest + "branding:\n  logo: mcp/logo.svg\n"}},
		"the manifest is a link":              {was: map[string]string{"m.yaml": goodManifest, "manifest.yaml": link("@/m.yaml")}, next: map[string]string{"m.yaml": "brandng: {}\n"}, rc: 3, says: `unknown field "brandng"`},
		"relative link out of the checkout":   {next: map[string]string{"manifest.yaml": "sandbox:\n  containerfile: s/C\n", "s": link("../shared")}},
		"path out of the checkout":            {next: map[string]string{"manifest.yaml": "sandbox:\n  containerfile: ../shared/C\n"}},
		"a directory outside that leads back": {next: map[string]string{"manifest.yaml": "sandbox:\n  containerfile: s/back/C\n", "s": link("../round"), "C": "FROM x\n"}, says: "could not check whether"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUpdateBox(t)
			configured := b.client
			put := func(dir string, files map[string]string) {
				t.Helper()
				for file, body := range files {
					if body == "" {
						if err := os.RemoveAll(filepath.Join(dir, file)); err != nil {
							t.Fatal(err)
						}
					}
				}
				for file, body := range files {
					if body == "" {
						continue
					}
					path := filepath.Join(dir, file)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					_ = os.Remove(path)
					var err error
					if to, ok := strings.CutPrefix(body, "->"); ok {
						err = os.Symlink(strings.Replace(to, "@", configured, 1), path)
					} else {
						err = os.WriteFile(path, []byte(body), 0o600)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			commit := func(files map[string]string) string {
				t.Helper()
				put(b.clientOrigin, files)
				b.git(t, b.clientOrigin, "add", "-A")
				b.git(t, b.clientOrigin, "commit", "-q", "--allow-empty", "-m", "next")
				return b.git(t, b.clientOrigin, "rev-parse", "HEAD")
			}
			put(filepath.Dir(b.client), map[string]string{"shared/C": "FROM x\n", "round/back": link(b.client)})
			if tc.alias {
				configured = filepath.Join(b.install, "alias")
				if err := os.Symlink(b.client, configured); err != nil {
					t.Fatal(err)
				}
				put(filepath.Dir(b.install), map[string]string{"fleet.env": "FLEET_CLIENT_CONFIG_DIR=" + configured + "\n"})
				put(b.src, map[string]string{".fleet-state/client-config.dir": configured + "\n"})
			}
			var publishMCP func(string) string
			if tc.submodule {
				publishMCP, _ = b.addSubmodule(t, "submodule.recurse")
			}
			before := commit(tc.was)
			b.git(t, b.client, "pull", "-q")
			put(b.client, tc.local)
			var next string
			if tc.submodule {
				mcp := filepath.Join(filepath.Dir(b.clientOrigin), "mcp-origin")
				put(mcp, map[string]string{"logo.svg": link("@/mcp/x.svg"), "x.svg": svg})
				publishMCP("# 2\n")
				next = b.git(t, b.clientOrigin, "rev-parse", "HEAD")
			} else {
				next = commit(tc.next)
			}
			out, rc := b.update(t, []string{"STUB_LOADER=1"})
			if rc != tc.rc || !strings.Contains(out, tc.says) || tc.says == "" && strings.Contains(out, "could not check") {
				t.Errorf("exit %d, want %d with %q\n%s", rc, tc.rc, tc.says, out)
			}
			if tc.rc != 0 {
				next = before
				if strings.Contains(b.calls(t), "merge --ff-only") {
					t.Errorf("the refused commit was in the live folder for a while\n%s", out)
				}
			}
			b.assertAfter(t, out, next, true)
			for file, body := range tc.local {
				if to, ok := strings.CutPrefix(body, "->"); ok {
					if got, _ := os.Readlink(filepath.Join(b.client, file)); got != strings.Replace(to, "@", configured, 1) {
						t.Errorf("the checkout's %s now leads to %q", file, got)
					}
				}
			}
		})
	}
}
