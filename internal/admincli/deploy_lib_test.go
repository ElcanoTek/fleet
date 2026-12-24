// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deployLib is a bash prelude with scripts/lib/deploy.sh and what it needs.
func deployLib(t *testing.T) string {
	t.Helper()
	root := repoRootFromTest(t)
	return `set -euo pipefail
info() { echo "INFO $*"; }; warn() { echo "WARN $*"; }; pass() { echo "OK $*"; }; advise() { echo "ADVISE $*"; }
env_get() { sed -n "s/^$1=//p" "$2" 2>/dev/null || true; }
. '` + root + `/scripts/lib/bundle.sh'
. '` + root + `/scripts/lib/deploy.sh'
`
}

// TestDoctorBinaryOnlyCheck runs doctor's own block (the script as a whole
// needs root): clean boxes pass, a leftover checkout is advice with the exact
// command, one still in use is not called removable, and the client bundle
// beside it is never named.
func TestDoctorBinaryOnlyCheck(t *testing.T) {
	t.Parallel()

	if _, err := os.Stat("/usr/local/go/bin/go"); err == nil {
		t.Skip("this host has a Go toolchain where the check looks for one")
	}
	body, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	block := sliceBetween(t, string(body), "# A production box holds a signed binary", "# ── summary")
	for name, c := range map[string]struct {
		src, tools, treeOK, bundle string
		want                       []string
		not                        []string
	}{
		"clean":     {treeOK: "1", want: []string{"OK binary-only box"}, not: []string{"ADVISE"}},
		"leftover":  {src: "yes", treeOK: "1", want: []string{"remove it: sudo rm -rf INSTALL/src"}, not: []string{"OK "}},
		"no tree":   {src: "yes", treeOK: "0", want: []string{"keep it until"}, not: []string{"rm -rf"}},
		"in use":    {src: "yes", treeOK: "1", bundle: "INSTALL/src/config/default", want: []string{"still points into it"}, not: []string{"rm -rf"}},
		"toolchain": {tools: "node", treeOK: "1", want: []string{"ADVISE node is installed"}, not: []string{"OK "}},
	} {
		install := t.TempDir()
		_ = os.MkdirAll(filepath.Join(install, "client", ".git"), 0o755)
		if c.src != "" {
			_ = os.MkdirAll(filepath.Join(install, "src", ".git"), 0o755)
		}
		bundle := filepath.Join(install, "client")
		if c.bundle != "" {
			bundle = strings.ReplaceAll(c.bundle, "INSTALL", install)
		}
		envFile := filepath.Join(install, "fleet.env")
		_ = os.WriteFile(envFile, []byte("FLEET_CLIENT_CONFIG_DIR="+bundle+"\n"), 0o600)
		out, err := runEnvShellWith(t, nil, deployLib(t)+
			"command() { if [[ \"$1\" == -v && ( \"$2\" == go || \"$2\" == node ) ]]; then [[ \"$2\" == '"+c.tools+"' ]] && echo /usr/bin/$2; else builtin command \"$@\"; fi; }\n"+
			"INSTALL_DIR='"+install+"'; ENV_FILE='"+envFile+"'; tree_ok="+c.treeOK+"\n#"+block+"\ntrue\n")
		if err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		out = strings.ReplaceAll(out, install, "INSTALL")
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %q in %q", name, w, out)
			}
		}
		for _, n := range append(c.not, "INSTALL/client") {
			if strings.Contains(out, n) {
				t.Errorf("%s: unexpected %q in %q", name, n, out)
			}
		}
	}
}

// TestStateMigratesOnce — the state is copied out of the old checkout the first
// time only: a pin cleared afterwards must not come back from the old copy.
func TestStateMigratesOnce(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	old, state := filepath.Join(base, "src", ".fleet-state"), filepath.Join(base, "etc", "state")
	_ = os.MkdirAll(filepath.Join(old, "subdir"), 0o755)
	for name, body := range map[string]string{"client-config.pin": "v1\n", "update.lock": ""} {
		_ = os.WriteFile(filepath.Join(old, name), []byte(body), 0o600)
	}
	_ = os.Symlink("/etc/hostname", filepath.Join(old, "client-config.dir"))
	run := func() {
		t.Helper()
		if out, err := runEnvShellWith(t, nil, deployLib(t)+"fleet_state_migrate '"+state+"' '"+base+"/none' '"+old+"'"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	run()
	onlyPin := func(want int) {
		t.Helper()
		entries, err := os.ReadDir(state)
		if err != nil || len(entries) != want {
			t.Fatalf("state holds %v (%v), want %d file(s)", entries, err, want)
		}
	}
	onlyPin(1) // not the lock, the symlink or the directory
	if b, _ := os.ReadFile(filepath.Join(state, "client-config.pin")); string(b) != "v1\n" {
		t.Errorf("pin = %q", b)
	}
	if err := os.Remove(filepath.Join(state, "client-config.pin")); err != nil {
		t.Fatal(err)
	}
	run()
	onlyPin(0)
	if _, err := os.Stat(filepath.Join(old, "client-config.pin")); err != nil {
		t.Error("the old copy was removed")
	}
}

// TestToolRootsPreferTheExtractedTree — `sudo fleet update` must not run the
// scripts/ of whatever directory it was typed in.
func TestToolRootsPreferTheExtractedTree(t *testing.T) {
	tree, cwd := t.TempDir(), t.TempDir()
	for _, d := range []string{tree, cwd} {
		_ = os.MkdirAll(filepath.Join(d, "scripts"), 0o755)
		_ = os.WriteFile(filepath.Join(d, "scripts", "update.sh"), nil, 0o600)
	}
	t.Chdir(cwd)
	t.Setenv("FLEET_ROOT", "")
	t.Setenv("FLEET_DEPLOY_DIR", tree)
	if got, want := findScript("update.sh"), filepath.Join(tree, "scripts", "update.sh"); got != want {
		t.Errorf("findScript = %q, want %q", got, want)
	}
	t.Setenv("FLEET_ROOT", cwd)
	if got, want := findScript("update.sh"), filepath.Join(cwd, "scripts", "update.sh"); got != want {
		t.Errorf("with FLEET_ROOT: findScript = %q, want %q", got, want)
	}
}

func TestExtractDeployCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fleet")
	if rc := cmdExtractDeploy([]string{"--check", dir}); rc != 1 {
		t.Errorf("--check of an absent tree: exit %d, want 1", rc)
	}
	if rc := cmdExtractDeploy([]string{dir}); rc != 0 {
		t.Fatalf("extract: exit %d", rc)
	}
	if rc := cmdExtractDeploy([]string{"--check", dir}); rc != 0 {
		t.Errorf("--check of a fresh tree: exit %d", rc)
	}
	if rc := cmdExtractDeploy(nil); rc != 2 {
		t.Errorf("no argument: exit %d, want 2", rc)
	}
	if rc := cmdExtractDeploy([]string{"--help"}); rc != 0 { // update.sh probes with it
		t.Errorf("--help: exit %d, want 0", rc)
	}
}
