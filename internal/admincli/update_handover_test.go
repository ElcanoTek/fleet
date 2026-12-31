// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fixtureTag is the release updateBox publishes, newer than the installed one.
const fixtureTag = "v2026.11.02.1"

// updateBox is a box laid out as releases before ADR-0132 left it, in a temp
// dir: update.sh runs from a source checkout at <install>/src holding the
// update state, the client bundle is a git checkout one commit behind its
// origin, and the installed fleet is a stub that "verifies" and hands out the
// next one. git, podman, python3 and systemctl are shims that log their calls,
// so the test host is not changed and a git call on the source checkout shows.
type updateBox struct {
	install, src, client, clientOrigin, state, deploy, cache, log string
	env                                                           []string
}

// stubFleet is both fleets: STUB_VERSION is baked in per copy. Its
// extract-deploy lays down the repository's own operator files.
const stubFleet = `#!/bin/bash
echo "fleet@STUB_VERSION $*" >> "@LOG"
case "$1" in
  version) [[ "${2:-}" == --build-info ]] && { echo '{"host_executor":false,"web_bundle":"x"}'; exit 0; }
           echo "fleet STUB_VERSION (abcdef012345)" ;;
  release)
    case "$2" in
      --help) exit 0 ;;
      fetch)
        while [[ $# -gt 0 ]]; do [[ "$1" == --dir ]] && dir="$2"; shift; done
        [[ -n "${STUB_FETCH_FAILS:-}" ]] && { echo "signature verification FAILED" >&2; exit 5; }
        sed "s/STUB""_VERSION/@NEWVER/g" "@TEMPLATE" > "$dir/fleet-linux-@ARCH"
        chmod 0755 "$dir/fleet-linux-@ARCH"; echo "$dir/fleet-linux-@ARCH" ;;
      install)
        [[ -n "${STUB_INSTALL_FAILS:-}" ]] && exit 5
        while [[ $# -gt 0 ]]; do [[ "$1" == --bundle-record ]] && rec="$2"; shift; done
        [[ -n "${STUB_INSTALL_ROLLS_BACK:-}" ]] && { "$0" release bundle restore --file "$rec" --install-dir "@INSTALL"; exit 4; }
        [[ -n "${STUB_INSTALL_KILLED:-}" ]] && kill -9 $$
        [[ -n "${STUB_INSTALL_HANGUP:-}" ]] && kill -HUP "$(cat "@LOG.pid")"
        rm -f "$rec"
        cp "$0" "@INSTALL/fleet.new" && mv "@INSTALL/fleet.new" "@INSTALL/fleet" ;;
      bundle)
        [[ -n "${STUB_NO_BUNDLE_VERBS:-}" ]] && { echo "unknown command" >&2; exit 2; }
        shift 2; ADMINCLI_RELEASE_BUNDLE=1 "@TESTBIN" "$@" || exit ;;
    esac ;;
  validate-config)
    # A manifest says what is wrong with it: REFUSED, UNKNOWN, PROVIDERS or
    # RETIRED; SUBREFUSED does in a file of the submodule mcp.
    [[ -n "${STUB_NO_BUNDLE_VERBS:-}" && "$2" == --boot-bundle ]] && { echo "flag provided but not defined: -boot-bundle" >&2; exit 2; }
    [[ -n "${STUB_LOADER:-}" && "$2" == --boot-bundle ]] && { ADMINCLI_LOAD_BUNDLE=1 "@TESTBIN" "$4" "$6"; exit; }
    m="$(cat "$4/manifest.yaml")"
    [[ "$4" == "@CLIENT" || "$4" == */home/bundle ]] && loaded=1 # what the service loads, not a private copy
    echo "checked $2 $4 live=$(grep -hos 'REFUSED' "@CLIENT/manifest.yaml" "@CLIENT/mcp/server.py")" >> "@LOG"
    if [[ "$2" == --retired-only ]]; then
      [[ -n "$loaded" && -n "${STUB_LATE_FAILURE:-}" ]] && { echo "cannot read" >&2; exit 1; }
      [[ "$4" == "@CLIENT" && -n "${STUB_LATE_COMMIT:-}" ]] && git -C "$4" commit -q --allow-empty -m "by hand"
      [[ -n "$loaded" && -n "${STUB_LATE_KILL:-}" ]] && kill -9 "$(cat "@LOG.pid")"
      [[ "$4" == "@CLIENT" && -n "${STUB_LATE_HANGUP:-}" ]] && kill -HUP "$(cat "@LOG.pid")"
      [[ "$m" == *RETIRED* ]] && { echo "$4/manifest.yaml uses CHAT_X"; exit 7; }
    else
      [[ "$m" == *REFUSED* ]] && { echo "this release does not start with the client bundle $4:"; echo '  - unknown field "brandng"'; exit 8; }
      grep -qs SUBREFUSED "$4/mcp/server.py" && { echo "this release does not start with the client bundle $4:"; echo "  - mcp/server.py"; exit 8; }
      [[ "$m" == *UNKNOWN* ]] && { echo "not known whether this release starts with the client bundle $4:"; echo "  - ACME_REF is not set"; exit 10; }
      [[ "$m" == *CRASH* ]] && { echo "cannot make a temporary directory" >&2; exit 1; }
      [[ "$m" == *PROVIDERS* ]] && { echo "  - provider has no key"; exit 9; }
    fi
    exit 0 ;;
  extract-deploy)
    [[ -n "${STUB_NO_EXTRACT:-}" ]] && { echo "unknown command" >&2; exit 2; }
    [[ "$2" == --help ]] && exit 0
    rm -rf "$2"; mkdir -p "$2/internal/release"
    cp -r "@REPO/scripts" "@REPO/deploy" "@REPO/config" "$2/"
    cp "@REPO/internal/release/cosign.lock" "$2/internal/release/"
    echo STUB_VERSION > "$2/.fleet-deploy"; echo "$2" ;;
  *) exit 0 ;;
esac
`

func newUpdateBox(t *testing.T) *updateBox {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("update.sh as root would write to this host's /etc")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	root := repoRootFromTest(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &updateBox{
		install: filepath.Join(base, "opt"), client: filepath.Join(base, "opt", "client"),
		clientOrigin: filepath.Join(base, "client-origin"), state: filepath.Join(base, "state"),
		deploy: filepath.Join(base, "lib", "fleet"), cache: filepath.Join(base, "cache"), log: filepath.Join(base, "log"),
	}
	b.src = filepath.Join(b.install, "src")
	put := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(base, "home") // git_trust_dir writes --global config
	put(filepath.Join(home, ".keep"), "", 0o600)
	// Strip ambient FLEET_* variables (e.g. CI's FLEET_CLIENT_CONFIG_DIR) so
	// update.sh reads only the synthetic box's own env file and overrides.
	gitEnv := make([]string, 0, len(os.Environ())+6)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "FLEET_") {
			gitEnv = append(gitEnv, kv)
		}
	}
	gitEnv = append(gitEnv, "HOME="+home, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(realGit, args...)
		cmd.Dir, cmd.Env = dir, gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// The old source checkout, its state included.
	copyTree(t, filepath.Join(root, "scripts"), filepath.Join(b.src, "scripts"))
	copyTree(t, filepath.Join(root, "deploy"), filepath.Join(b.src, "deploy"))
	copyTree(t, filepath.Join(root, "config"), filepath.Join(b.src, "config"))
	copyTree(t, filepath.Join(root, "internal", "release"), filepath.Join(b.src, "internal", "release"))
	put(filepath.Join(b.src, ".git", "HEAD"), "ref: refs/heads/main\n", 0o644)
	put(filepath.Join(b.src, ".fleet-state", "client-config.dir"), b.client+"\n", 0o644)
	put(filepath.Join(b.src, ".fleet-state", "update.lock"), "", 0o644)

	// The client bundle, one commit behind. It names a prebuilt sandbox image,
	// so the run needs no image store.
	put(filepath.Join(b.clientOrigin, "manifest.yaml"), "sandbox:\n  image: localhost/x:1\n", 0o644)
	git(b.clientOrigin, "init", "-q", "-b", "main")
	git(b.clientOrigin, "add", ".")
	git(b.clientOrigin, "commit", "-q", "-m", "A")
	git(base, "clone", "-q", b.clientOrigin, b.client)
	put(filepath.Join(b.clientOrigin, "personas", "new.md"), "new\n", 0o644)
	git(b.clientOrigin, "add", ".")
	git(b.clientOrigin, "commit", "-q", "-m", "B")

	tmpl := filepath.Join(base, "fleet.tmpl")
	stub := strings.NewReplacer("@LOG", b.log, "@TESTBIN", os.Args[0], "@CLIENT", b.client, "@TEMPLATE", tmpl, "@ARCH", runtime.GOARCH, "@INSTALL", b.install,
		"@REPO", root, "@NEWVER", strings.TrimPrefix(fixtureTag, "v")).Replace(stubFleet)
	put(tmpl, stub, 0o644)
	put(filepath.Join(b.install, "fleet"), strings.ReplaceAll(stub, "STUB_VERSION", "2026.11.01.1"), 0o755)

	shim := filepath.Join(base, "shim")
	put(filepath.Join(shim, "git"), "#!/bin/sh\necho \"git [$PWD] $*\" >> '"+b.log+"'\nexec '"+realGit+"' \"$@\"\n", 0o755)
	for _, name := range []string{"podman", "python3", "dnf", "apt-get", "chromium"} {
		put(filepath.Join(shim, name), "#!/bin/sh\nexit 0\n", 0o755)
	}
	put(filepath.Join(shim, "systemctl"), "#!/bin/sh\nexit 1\n", 0o755)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"` + fixtureTag + `"}`))
	}))
	t.Cleanup(api.Close)
	envFile := filepath.Join(base, "fleet.env")
	put(envFile, "FLEET_CLIENT_CONFIG_DIR="+b.client+"\n", 0o600)
	b.env = append(append([]string{}, gitEnv...), "TERM=dumb", "PATH="+shim+":"+os.Getenv("PATH"),
		"FLEET_RELEASE_LATEST_URL="+api.URL, "FLEET_RELEASE_CACHE_DIR="+b.cache, "FLEET_INSTALL_DIR="+b.install,
		"FLEET_DEPLOY_DIR="+b.deploy, "FLEET_STATE_DIR="+b.state, "FLEET_ENV_FILE="+envFile, "FLEET_UPDATE_FORCE=1",
		"FLEET_WEB_ENV_FILE="+filepath.Join(base, "none"), "FLEET_CADDYFILE="+filepath.Join(base, "none"))
	return b
}

func (b *updateBox) run(t *testing.T, script string, extra []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir, cmd.Env = b.install, append(append([]string{}, b.env...), extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (b *updateBox) version(t *testing.T) string {
	t.Helper()
	out, err := exec.Command(filepath.Join(b.install, "fleet"), "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))[1]
}

// TestUpdateLeavesTheSourceCheckoutBehind — the one-step transition: a box
// whose update still runs from <install>/src ends up on the new release with
// its operator files at FLEET_DEPLOY_DIR, its state copied out and its client
// bundle pulled, without one git command on the old checkout, which is then
// named as removable and left alone. The next update runs with it gone.
func TestUpdateLeavesTheSourceCheckoutBehind(t *testing.T) {
	t.Parallel()

	b := newUpdateBox(t)
	// As an update.sh from before ADR-0132 re-executes this one.
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"),
		[]string{"FLEET_UPDATE_REEXEC=1", "FLEET_UPDATE_YES=1", "FLEET_UPDATE_BASE_SHA=abc", "FLEET_UPDATE_BRANCH=", "FLEET_CLIENT_CONFIG_EXPLICIT=0", "FLEET_UPDATE_TAG=" + fixtureTag})
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	if got := "v" + b.version(t); got != fixtureTag {
		t.Errorf("installed fleet is %s, want %s\n%s", got, fixtureTag, out)
	}
	if m, _ := os.ReadFile(filepath.Join(b.deploy, ".fleet-deploy")); strings.TrimSpace(string(m)) != strings.TrimPrefix(fixtureTag, "v") {
		t.Errorf("the operator files are %q, want the new release's\n%s", m, out)
	}
	if d, _ := os.ReadFile(filepath.Join(b.state, "client-config.dir")); strings.TrimSpace(string(d)) != b.client {
		t.Errorf("state was not carried over: client-config.dir = %q\n%s", d, out)
	}
	if _, err := os.Stat(filepath.Join(b.client, "personas", "new.md")); err != nil {
		t.Errorf("the client bundle was not pulled: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(b.src, "scripts", "update.sh")); err != nil {
		t.Errorf("update removed the old checkout itself: %v", err)
	}
	if !strings.Contains(out, "sudo rm -rf "+b.src) || strings.Contains(out, "rm -rf "+b.client) {
		t.Errorf("want advice to remove %s and never %s\n%s", b.src, b.client, out)
	}
	calls, _ := os.ReadFile(b.log)
	gits := 0
	for _, line := range strings.Split(string(calls), "\n") {
		if !strings.HasPrefix(line, "git ") {
			continue
		}
		gits++
		if strings.Contains(line, b.src) {
			t.Errorf("git ran on the source checkout: %s", line)
		}
	}
	if gits == 0 {
		t.Error("the git shim logged nothing — this test proves nothing about the checkout")
	}

	// The next update, as the CLI starts it, with the checkout gone.
	if err := os.RemoveAll(b.src); err != nil {
		t.Fatal(err)
	}
	out, err = b.run(t, filepath.Join(b.deploy, "scripts", "update.sh"), nil, "--yes")
	if err != nil || !strings.Contains(out, "already on "+fixtureTag) {
		t.Fatalf("update without the checkout: %v\n%s", err, out)
	}
	if strings.Contains(out, "source checkout") {
		t.Errorf("a box with no checkout is told about one\n%s", out)
	}
}

// TestUpdateChangesNothingWhenTheReleaseDoesNotVerify — and says so: same
// binary, same operator files, the bundle not pulled.
func TestUpdateChangesNothingWhenTheReleaseDoesNotVerify(t *testing.T) {
	t.Parallel()

	b := newUpdateBox(t)
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), []string{"STUB_FETCH_FAILS=1"}, "--yes")
	if err == nil || !strings.Contains(out, "did not verify") || !strings.Contains(out, "nothing was installed") {
		t.Fatalf("want a refusal, got err=%v\n%s", err, out)
	}
	if b.version(t) != "2026.11.01.1" {
		t.Error("the binary changed")
	}
	if _, err := os.Stat(b.deploy); err == nil {
		t.Error("operator files of an unverified release were installed")
	}
	if _, err := os.Stat(filepath.Join(b.client, "personas")); err == nil {
		t.Error("the bundle was pulled although no release was verified")
	}
}

// TestUpdateKeepsTheOldOperatorFilesWhenTheInstallFails — a release that did
// not go live (refused, or rolled back) must not leave its scripts behind.
func TestUpdateKeepsTheOldOperatorFilesWhenTheInstallFails(t *testing.T) {
	t.Parallel()

	b := newUpdateBox(t)
	if err := os.MkdirAll(b.deploy, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(b.deploy, ".fleet-deploy")
	if err := os.WriteFile(marker, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), []string{"STUB_INSTALL_FAILS=1"}, "--yes")
	if err == nil {
		t.Fatalf("a failed install must fail the update\n%s", out)
	}
	if m, _ := os.ReadFile(marker); string(m) != "old\n" {
		t.Errorf("the operator files were replaced (%q) although the release never went live\n%s", m, out)
	}
}

// TestUpdateToAReleaseWithoutOperatorFiles — a downgrade past ADR-0132: that
// binary cannot extract anything, so the current scripts finish the job.
func TestUpdateToAReleaseWithoutOperatorFiles(t *testing.T) {
	t.Parallel()

	b := newUpdateBox(t)
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), []string{"STUB_NO_EXTRACT=1"}, "--yes")
	if err != nil || !strings.Contains(out, "predates `fleet extract-deploy`") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	if "v"+b.version(t) != fixtureTag {
		t.Error("the release was not installed")
	}
	if strings.Contains(out, "rm -rf") {
		t.Errorf("the checkout is still what this box updates from; do not call it removable\n%s", out)
	}
}

// TestUpdateAsksBeforeInstalling — without --yes and without an answer the
// update stops before downloading anything.
func TestUpdateAsksBeforeInstalling(t *testing.T) {
	t.Parallel()

	b := newUpdateBox(t)
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), nil)
	if err == nil || !strings.Contains(out, "v2026.11.01.1 → "+fixtureTag) || !strings.Contains(out, "cancelled") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	if calls, _ := os.ReadFile(b.log); strings.Contains(string(calls), "release fetch") {
		t.Error("the release was fetched without confirmation")
	}
}
