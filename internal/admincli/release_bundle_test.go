// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// podmanStore is a podman whose image store is a directory: one file per name,
// holding the image ID. It knows the calls the bundle record makes.
const podmanStore = `#!/usr/bin/env bash
key() { printf '%s/%s' "$PODMAN_STORE" "${1//\//%}"; }
id_of() { if [[ -f "$(key "$1")" ]]; then cat "$(key "$1")"; elif grep -qsx "$1" "$PODMAN_STORE"/*; then echo "$1"; else return 1; fi; }
case "$1" in
  image) id_of "$5" ;;
  tag) id="$(id_of "$2")" || exit 125; echo "$id" > "$(key "$3")" ;;
  images) for f in "$PODMAN_STORE"/*; do n="${f##*/}"; n="${n//%//}"; [[ "$n" == "${3#reference=}:"* ]] && echo "$n"; done; exit 0 ;;
  rmi) rm "$(key "$2")" ;;
  *) exit 2 ;;
esac
`

// bundleBox is a client bundle checkout with two commits, as an update finds
// and leaves it.
type bundleBox struct {
	t                         *testing.T
	dir, state, store, record string
	old, new                  string
	keeper                    bundleKeeper
	log                       strings.Builder
}

func (b *bundleBox) git(args ...string) string {
	b.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", b.dir}, args...)...).CombinedOutput() //nolint:gosec // a fixture repository
	if err != nil {
		b.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (b *bundleBox) write(path, body string) {
	b.t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bundleBox) commit(manifest string) string {
	b.write(filepath.Join(b.dir, "manifest.yaml"), manifest)
	b.git("add", "-A")
	b.git("commit", "-q", "-m", manifest)
	return b.git("rev-parse", "HEAD")
}

func (b *bundleBox) stateFile(name string) string {
	raw, err := os.ReadFile(filepath.Join(b.state, name)) //nolint:gosec // a test path
	if err != nil {
		return "<absent>"
	}
	return strings.TrimSpace(string(raw))
}

func (b *bundleBox) release(args ...string) {
	b.t.Helper()
	if rc := releaseBundle(context.Background(), args); rc != 0 {
		b.t.Fatalf("fleet release bundle %v: exit %d", args, rc)
	}
}

func (b *bundleBox) restore() (bool, error) {
	b.t.Helper()
	raw, err := os.ReadFile(b.record)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.keeper.Restore(context.Background(), raw)
}

// newBundleBox records the box at the first commit, then moves it as an
// update does: the second commit, a new sandbox image, new stamps.
func newBundleBox(t *testing.T) *bundleBox {
	t.Helper()
	root := t.TempDir()
	b := &bundleBox{
		t: t, dir: filepath.Join(root, "client"), state: filepath.Join(root, "state"),
		store: filepath.Join(root, "store"), record: filepath.Join(root, "record"),
	}
	bin := filepath.Join(root, "bin")
	for _, d := range []string{b.dir, b.state, b.store, bin} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"podman": podmanStore, "systemctl": "#!/bin/sh\nexit 1\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil { //nolint:gosec // test stubs
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PODMAN_STORE", b.store)
	env := filepath.Join(root, "fleet.env")
	b.write(env, "FLEET_CLIENT_CONFIG_DIR="+b.dir+"\n")
	t.Setenv("FLEET_ENV_FILE", env)
	b.keeper = bundleKeeper{live: filepath.Join(root, "fleet"), log: &b.log}

	b.git("init", "-q", "-b", "main")
	b.git("config", "user.email", "t@example.com")
	b.git("config", "user.name", "t")
	b.old = b.commit("branding: {}\n")
	b.write(filepath.Join(b.store, "localhost%x:1"), "sha256:aaaaaaaaaaaaaaaaaaaa\n")
	b.write(filepath.Join(b.state, "sandbox-image.ref"), "localhost/x:1\n")
	b.write(filepath.Join(b.state, "sandbox-containerfile.sha256"), "context-1\n")
	b.write(filepath.Join(b.state, "sandbox-image.digest"), "r.example/s@sha256:old\n")
	b.release("save", "--file", b.record, "--bundle-dir", b.dir, "--state-dir", b.state)

	b.new = b.commit("brandng: {}\n")
	b.write(filepath.Join(b.store, "localhost%x:1"), "sha256:bbbbbbbbbbbbbbbbbbbb\n")
	b.write(filepath.Join(b.state, "sandbox-containerfile.sha256"), "context-2\n")
	b.write(filepath.Join(b.state, "sandbox-image.digest"), "r.example/s@sha256:new\n")
	b.release("moved", "--file", b.record)
	return b
}

func TestBundleRestoreTakesTheSandboxAlong(t *testing.T) {
	b := newBundleBox(t)
	changed, err := b.restore()
	if err != nil || !changed {
		t.Fatalf("Restore = %v, %v\n%s", changed, err, b.log.String())
	}
	if head, branch := b.git("rev-parse", "HEAD"), b.git("symbolic-ref", "--short", "HEAD"); head != b.old || branch != "main" {
		t.Fatalf("checkout at %s on %s, want %s on main", head, branch, b.old)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.store, "localhost%x:1")); !strings.Contains(string(raw), "aaaa") {
		t.Fatalf("sandbox tag names %q, want the image from before", raw)
	}
	for name, want := range map[string]string{
		"sandbox-containerfile.sha256": "context-1",
		"sandbox-image.digest":         "r.example/s@sha256:old",
		sandboxReclaimList:             "r.example/s@sha256:new", // the next update removes it
	} {
		if got := b.stateFile(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	// Already there: nothing to do, whatever left_at says.
	if changed, err := b.restore(); err != nil || changed {
		t.Fatalf("second Restore = %v, %v; want nothing to change", changed, err)
	}
}

// Whatever a person did to the checkout stays, and so does the sandbox image
// that belongs to it.
func TestBundleRestoreLeavesWhatItDidNotDo(t *testing.T) {
	for _, tc := range []struct {
		name, says string
		change     func(b *bundleBox)
	}{
		{"local edits", "has local edits (M manifest.yaml)", func(b *bundleBox) {
			b.write(filepath.Join(b.dir, "manifest.yaml"), "branding: {} # edited\n")
		}},
		{"a commit made since", "no longer where the update left it", func(b *bundleBox) { b.new = b.commit("branding: {} # third\n") }},
		{"the service repointed", "the service loads /elsewhere now", func(b *bundleBox) {
			b.write(os.Getenv("FLEET_ENV_FILE"), "FLEET_CLIENT_CONFIG_DIR=/elsewhere\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBundleBox(t)
			tc.change(b)
			before, _ := os.ReadFile(filepath.Join(b.dir, "manifest.yaml"))
			_, err := b.restore()
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want %q", err, tc.says)
			}
			after, _ := os.ReadFile(filepath.Join(b.dir, "manifest.yaml"))
			if head := b.git("rev-parse", "HEAD"); head != b.new || string(after) != string(before) {
				t.Fatalf("the checkout changed: HEAD %s, manifest %q", head, after)
			}
			if got := b.stateFile("sandbox-containerfile.sha256"); got != "context-2" {
				t.Fatalf("the sandbox went back without its bundle (%s)", got)
			}
		})
	}
}

// A pin leaves HEAD detached; going back is to the branch it was on, or to the
// earlier detached commit.
func TestBundleRestoreFromAPin(t *testing.T) {
	b := newBundleBox(t)
	b.git("tag", "v2", b.new)
	b.git("reset", "-q", "--hard", b.old)
	b.release("save", "--file", b.record, "--bundle-dir", b.dir, "--state-dir", b.state)
	b.git("checkout", "-q", "v2")
	b.release("moved", "--file", b.record)
	if _, err := b.restore(); err != nil {
		t.Fatal(err)
	}
	if head, branch := b.git("rev-parse", "HEAD"), b.git("symbolic-ref", "--short", "HEAD"); head != b.old || branch != "main" {
		t.Fatalf("at %s on %s, want %s on main", head, branch, b.old)
	}

	b.git("checkout", "-q", "--detach", b.old)
	b.release("save", "--file", b.record, "--bundle-dir", b.dir, "--state-dir", b.state)
	b.git("checkout", "-q", "v2")
	b.release("moved", "--file", b.record)
	if _, err := b.restore(); err != nil {
		t.Fatal(err)
	}
	if head := b.git("rev-parse", "HEAD"); head != b.old || b.git("rev-parse", "--abbrev-ref", "HEAD") != "HEAD" {
		t.Fatalf("at %s, want detached at %s", head, b.old)
	}
}

// Only the image fleet.prev's record names is kept.
func TestBundleKeepDropsOtherHeldImages(t *testing.T) {
	b := newBundleBox(t)
	b.write(filepath.Join(b.store, "localhost%fleet-sandbox-held:000000000000"), "sha256:000000000000\n")
	raw, err := os.ReadFile(b.record)
	if err != nil {
		t.Fatal(err)
	}
	b.keeper.Keep(context.Background(), raw)
	held, _ := filepath.Glob(filepath.Join(b.store, "*held*"))
	if len(held) != 1 || !strings.HasSuffix(held[0], ":aaaaaaaaaaaa") {
		t.Fatalf("held images %v, want only the recorded one", held)
	}
}

// The generic bundle comes with the binary: the previous one writes its own.
func TestBundleRestoreGenericCopy(t *testing.T) {
	b := newBundleBox(t)
	copyDir := filepath.Join(filepath.Dir(b.dir), "bundle")
	if err := os.Mkdir(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b.write(filepath.Join(copyDir, ".fleet-staged-from"), "/usr/local/lib/fleet/config/default\n")
	b.write(filepath.Join(copyDir, "manifest.yaml"), "old\n")
	b.release("save", "--file", b.record, "--bundle-dir", copyDir, "--state-dir", b.state)
	b.write(filepath.Join(copyDir, "manifest.yaml"), "new\n")
	// The service user and the previous binary, whose extract-deploy writes a
	// tree with its own staging script.
	stubs := map[string]string{
		filepath.Join(filepath.Dir(b.dir), "bin", "systemctl"): "#!/bin/sh\n[ \"$1\" = cat ] && exit 0\n[ \"$3\" = User ] && id -un\nexit 0\n",
		b.keeper.live: `#!/bin/sh
[ "$1" = extract-deploy ] || exit 2
mkdir -p "$2/scripts/lib" "$2/config/default"
echo old > "$2/config/default/manifest.yaml"
echo 'stage_default_bundle() { cp "$1/manifest.yaml" "$2/manifest.yaml"; echo "$3 $4" > "$2/../staged-as"; }' > "$2/scripts/lib/bundle.sh"
`,
	}
	for p, body := range stubs {
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil { //nolint:gosec // test stubs
			t.Fatal(err)
		}
	}
	changed, err := b.restore()
	if err != nil || !changed {
		t.Fatalf("Restore = %v, %v\n%s", changed, err, b.log.String())
	}
	if raw, _ := os.ReadFile(filepath.Join(copyDir, "manifest.yaml")); string(raw) != "old\n" {
		t.Fatalf("manifest %q, want the previous release's", raw)
	}
	raw, _ := os.ReadFile(filepath.Join(filepath.Dir(b.dir), "staged-as"))
	if !strings.HasSuffix(strings.TrimSpace(string(raw)), " /usr/local/lib/fleet/config/default") {
		t.Fatalf("staged as %q, want the marker's source kept", raw)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(b.dir), ".bundle-restore")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
