// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ElcanoTek/fleet/internal/hostgit"
	"github.com/ElcanoTek/fleet/internal/release"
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
	out, err := exec.Command("git", append([]string{"-C", b.dir}, args...)...).CombinedOutput()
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
	raw, err := os.ReadFile(filepath.Join(b.state, name))
	if err != nil {
		return "<absent>"
	}
	return strings.TrimSpace(string(raw))
}

func (b *bundleBox) release(args ...string) {
	b.t.Helper()
	if rc := releaseBundle(args); rc != 0 {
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

// byHand runs the command a refusal ends with and says whether it succeeded.
func (b *bundleBox) byHand(refused error) bool {
	b.t.Helper()
	_, advice, ok := strings.Cut(refused.Error(), "to go back by hand, ")
	at := strings.Index(advice, ": git ")
	if !ok || at < 0 {
		b.t.Fatalf("no command to run by hand: %v", refused)
	}
	out, err := exec.Command("bash", "-c", advice[at+2:]).CombinedOutput()
	b.t.Logf("%s\n%s", advice, out)
	return err == nil
}

// asFleet runs git as fleet's own move of the checkout.
func (b *bundleBox) asFleet(args ...string) {
	b.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", b.dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_REFLOG_ACTION="+hostgit.ReflogAction)
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// serviceReadyFor makes the fleet unit one that became ready that long ago, or
// with 0 not since the machine started.
func serviceReadyFor(t *testing.T, systemctl string, up time.Duration) {
	t.Helper()
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
		t.Fatal(err)
	}
	entered := int64(0)
	if up > 0 {
		entered = (now.Nano() - up.Nanoseconds()) / 1000
	}
	body := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in cat*) exit 0 ;; *ActiveEnterTimestampMonotonic*) echo %d; exit 0 ;; esac\nexit 1\n", entered)
	if err := os.WriteFile(systemctl, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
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
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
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
	b.release("moving", "--file", b.record, "--commit", b.new)
	b.release("moved", "--file", b.record)
	return b
}

// moveTo is an update's move of the checkout to commit.
func (b *bundleBox) moveTo(commit string) {
	b.t.Helper()
	b.release("moving", "--file", b.record, "--commit", commit)
	b.git("merge", "-q", "--ff-only", commit)
	b.release("moved", "--file", b.record)
}

func (b *bundleBox) save() {
	b.t.Helper()
	b.release("save", "--file", b.record, "--bundle-dir", b.dir, "--state-dir", b.state)
}

// newSubmoduleBox is a bundle whose connectors are the submodule mcp, itself
// with the submodule lib, recorded at its first commit and then moved to one
// that names a newer mcp. inMCP runs git in the submodule.
func newSubmoduleBox(t *testing.T) (b *bundleBox, inMCP func(args ...string) string, mcpOld, mcpNew string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_COUNT", "3") // the submodule commands clone from a directory
	for i, kv := range [][2]string{{"protocol.file.allow", "always"}, {"user.name", "t"}, {"user.email", "t@example.com"}} {
		t.Setenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i), kv[0])
		t.Setenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i), kv[1])
	}
	b = newBundleBox(t)
	root := filepath.Dir(b.dir)
	repo := func(name string) string {
		dir := filepath.Join(root, name)
		b.git("init", "-q", "-b", "main", dir)
		b.write(filepath.Join(dir, "server.py"), "1\n")
		b.git("-C", dir, "add", "-A")
		b.git("-C", dir, "commit", "-q", "-m", "1")
		return dir
	}
	lib, mcp := repo("lib-origin"), repo("mcp-origin")
	b.git("-C", mcp, "submodule", "--quiet", "add", lib, "lib")
	b.git("-C", mcp, "commit", "-q", "-m", "lib")
	b.git("submodule", "--quiet", "add", mcp, "mcp")
	b.git("submodule", "--quiet", "update", "--init", "--recursive")
	b.old = b.commit("branding: {} # with mcp\n")
	inMCP = func(args ...string) string {
		b.t.Helper()
		return b.git(append([]string{"-C", filepath.Join(b.dir, "mcp")}, args...)...)
	}
	mcpOld = inMCP("rev-parse", "HEAD")
	b.write(filepath.Join(mcp, "server.py"), "2\n")
	b.git("-C", mcp, "commit", "-qam", "2")
	mcpNew = b.git("-C", mcp, "rev-parse", "HEAD")

	inMCP("fetch", "-q")
	inMCP("checkout", "-q", mcpNew)
	b.new = b.commit("branding: {} # with a newer mcp\n")
	b.git("reset", "-q", "--hard", b.old)
	b.git("submodule", "--quiet", "update", "--recursive")
	b.save()
	return b, inMCP, mcpOld, mcpNew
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
			switch tc.name {
			case "local edits":
				if b.byHand(err) || b.git("rev-parse", "HEAD") != b.new {
					t.Fatal("the command by hand went over the edit")
				}
				b.git("stash")
				if !b.byHand(err) || b.git("rev-parse", "HEAD") != b.old || b.git("stash", "list") == "" {
					t.Fatalf("by hand, with the edit put aside: HEAD %s", b.git("rev-parse", "HEAD"))
				}
			case "a commit made since":
				if !b.byHand(err) || b.git("rev-parse", "HEAD") != b.old || b.git("symbolic-ref", "--short", "HEAD") != "main" {
					t.Fatalf("by hand: HEAD %s", b.git("rev-parse", "HEAD"))
				}
				if b.git("for-each-ref", "--contains", b.new, "refs/heads") == "" {
					t.Fatal("no branch has the commit made by hand")
				}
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
	b.release("moving", "--file", b.record, "--commit", b.new)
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
	b.release("moving", "--file", b.record, "--commit", b.new)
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
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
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

// git updates no submodule with the checkout by default, so a commit that names
// a newer one leaves ` M mcp`: that is no local edit, and the bundle goes back.
func TestBundleRestoreWithSubmodules(t *testing.T) {
	for name, followed := range map[string]bool{"left behind by the pull": false, "updated with it": true} {
		t.Run(name, func(t *testing.T) {
			b, inMCP, mcpOld, mcpNew := newSubmoduleBox(t)
			b.release("moving", "--file", b.record, "--commit", b.new)
			b.git("merge", "-q", "--ff-only", b.new)
			if followed {
				b.git("submodule", "--quiet", "update", "--recursive")
				if at := inMCP("rev-parse", "HEAD"); at != mcpNew {
					t.Fatalf("fixture: mcp at %s, want %s", at, mcpNew)
				}
			} else if s := b.git("status", "--porcelain"); s != "M mcp" {
				t.Fatalf("fixture: status %q, want the moved pointer", s)
			}
			b.release("moved", "--file", b.record)
			if changed, err := b.restore(); err != nil || !changed {
				t.Fatalf("Restore = %v, %v", changed, err)
			}
			if head, mcp := b.git("rev-parse", "HEAD"), inMCP("rev-parse", "HEAD"); head != b.old || mcp != mcpOld {
				t.Fatalf("checkout at %s with mcp at %s, want %s with %s", head, mcp, b.old, mcpOld)
			}
			if s := b.git("status", "--porcelain"); s != "" {
				t.Fatalf("status after the way back: %q", s)
			}
		})
	}
}

// What a person did inside a submodule stays, and the whole bundle with it.
func TestBundleRestoreKeepsEditsInASubmodule(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(b *bundleBox, inMCP func(...string) string)
		says   string
	}{
		"an edit": {func(b *bundleBox, _ func(...string) string) {
			b.write(filepath.Join(b.dir, "mcp", "server.py"), "mine\n")
		}, "its submodule mcp has local edits (M server.py)"},
		"a commit in a nested one": {func(_ *bundleBox, inMCP func(...string) string) {
			inMCP("-C", "lib", "checkout", "-q", "--orphan", "away")
			inMCP("-C", "lib", "commit", "-qm", "mine")
		}, "its submodule mcp/lib is no longer where the update left it"},
		"a commit": {func(b *bundleBox, inMCP func(...string) string) {
			b.write(filepath.Join(b.dir, "mcp", "server.py"), "mine\n")
			inMCP("commit", "-qam", "mine")
		}, "its submodule mcp is no longer where the update left it"},
	} {
		t.Run(name, func(t *testing.T) {
			b, inMCP, _, _ := newSubmoduleBox(t)
			b.release("moving", "--file", b.record, "--commit", b.new)
			b.git("merge", "-q", "--ff-only", b.new)
			b.git("submodule", "--quiet", "update", "--recursive")
			b.release("moved", "--file", b.record)
			tc.change(b, inMCP)
			at := inMCP("rev-parse", "HEAD")
			_, err := b.restore()
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want %q", err, tc.says)
			}
			if head := b.git("rev-parse", "HEAD"); head != b.new || inMCP("rev-parse", "HEAD") != at {
				t.Fatalf("something moved: the checkout is at %s", head)
			}
			if raw, _ := os.ReadFile(filepath.Join(b.dir, "mcp", "server.py")); name != "a commit in a nested one" && string(raw) != "mine\n" {
				t.Fatalf("the submodule's file now holds %q", raw)
			}
			if name != "a commit" {
				return
			}
			if !b.byHand(err) || b.git("rev-parse", "HEAD") != b.old || inMCP("for-each-ref", "--contains", at, "refs/heads") == "" {
				t.Fatalf("by hand: HEAD %s, mcp %s", b.git("rev-parse", "HEAD"), inMCP("branch", "-v"))
			}
		})
	}
}

// The new commit took mcp out of the bundle: it is checked out again.
func TestBundleRestoreBringsBackARemovedSubmodule(t *testing.T) {
	for _, mine := range []bool{false, true} {
		t.Run(fmt.Sprintf("a file of the operator's in its place: %v", mine), func(t *testing.T) { bringsBackARemovedSubmodule(t, mine) })
	}
}

func bringsBackARemovedSubmodule(t *testing.T, mine bool) {
	t.Helper()
	b, inMCP, mcpOld, _ := newSubmoduleBox(t)
	b.git("rm", "-q", "mcp")
	b.git("commit", "-q", "-m", "no mcp")
	b.new = b.git("rev-parse", "HEAD")
	b.git("reset", "-q", "--hard", b.old)
	b.git("submodule", "--quiet", "update", "--init", "--recursive")
	b.save()
	b.release("moving", "--file", b.record, "--commit", b.new)
	b.git("rm", "-q", "mcp") // as a checkout with submodule.recurse removes it
	b.git("reset", "-q", "--hard", b.new)
	b.release("moved", "--file", b.record)
	if mine { // git checks a submodule out over whatever is there
		file := filepath.Join(b.dir, "mcp", "server.py")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		b.write(file, "mine\n")
		_, refused := b.restore()
		if refused == nil || !strings.Contains(refused.Error(), "holds mcp/server.py, which git does not track there") || !strings.Contains(refused.Error(), "move "+file+" somewhere else first") {
			t.Fatalf("err = %v, want a refusal that names the file", refused)
		}
		if raw, _ := os.ReadFile(file); string(raw) != "mine\n" || b.git("rev-parse", "HEAD") != b.new {
			t.Fatalf("the file now holds %q", raw)
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if !b.byHand(refused) {
			t.Fatal("the command by hand failed")
		}
	} else if _, err := b.restore(); err != nil {
		t.Fatal(err)
	}
	if head, mcp := b.git("rev-parse", "HEAD"), inMCP("rev-parse", "HEAD"); head != b.old || mcp != mcpOld {
		t.Fatalf("checkout at %s with mcp at %s, want %s with %s", head, mcp, b.old, mcpOld)
	}
}

// The new commit stopped tracking local.yaml and ignores it, and the operator
// wrote their own: git would replace it on the way back without a word.
func TestBundleRestoreKeepsAnIgnoredFile(t *testing.T) {
	b := newBundleBox(t)
	mine := filepath.Join(b.dir, "local.yaml")
	b.write(mine, "from git\n")
	b.old = b.commit("branding: {} # with local.yaml\n")
	b.save()
	b.git("rm", "-q", "--cached", "local.yaml")
	b.write(filepath.Join(b.dir, ".gitignore"), "local.yaml\n")
	b.new = b.commit("branding: {} # without\n")
	b.git("reset", "-q", "--hard", b.old)
	b.moveTo(b.new)
	b.write(mine, "mine\n")
	if s := b.git("status", "--porcelain"); s != "" {
		t.Fatalf("fixture: git shows %q", s)
	}
	_, err := b.restore()
	if err == nil || !strings.Contains(err.Error(), "holds local.yaml, which git does not track there") || !strings.Contains(err.Error(), "move "+mine+" somewhere else first") {
		t.Fatalf("err = %v, want a refusal that names local.yaml", err)
	}
	ran := b.byHand(err) // without moving it
	if raw, _ := os.ReadFile(mine); ran || string(raw) != "mine\n" || b.git("rev-parse", "HEAD") != b.new {
		t.Fatalf("the file now holds %q, HEAD %s", raw, b.git("rev-parse", "HEAD"))
	}
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	if !b.byHand(err) || b.git("rev-parse", "HEAD") != b.old || b.git("symbolic-ref", "--short", "HEAD") != "main" {
		t.Fatalf("by hand, with the file out of the way: HEAD %s", b.git("rev-parse", "HEAD"))
	}
}

// A run that is killed leaves its record, and the next one goes on with it: the
// bundle from before is the one before both, not the half-updated one.
func TestBundleSaveGoesOnWithAnUnfinishedRun(t *testing.T) {
	b := newBundleBox(t)
	live := filepath.Join(filepath.Dir(b.dir), "fleet")
	b.write(live, "old fleet")
	install := filepath.Dir(live)
	save := func() bundleRecord {
		t.Helper()
		b.release("save", "--file", b.record, "--bundle-dir", b.dir, "--state-dir", b.state, "--install-dir", install)
		raw, err := os.ReadFile(b.record)
		if err != nil {
			t.Fatal(err)
		}
		r, err := parseBundleRecord(raw)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		t.Fatal(err)
	}
	start := func() {
		t.Helper()
		serviceReadyFor(t, systemctl, time.Minute)
		_ = os.Remove(b.record)
		b.git("reset", "-q", "--hard", b.old)
		save()
		b.release("moving", "--file", b.record, "--commit", b.new)
	}
	start()
	b.asFleet("reset", "-q", "--hard", b.new) // killed right after the pull
	if r := save(); r.Commit != b.old {
		t.Fatalf("before = %s, want %s from before the killed run", r.Commit, b.old)
	}
	serviceReadyFor(t, systemctl, 0) // a power loss, and the previous release does not start on it
	if r := save(); r.Commit != b.old {
		t.Fatalf("before = %s, want %s: the box does not run on the other", r.Commit, b.old)
	}
	// Whatever says that the box runs on the commit since, or may, wins.
	start()
	b.asFleet("reset", "-q", "--hard", b.new)
	time.Sleep(50 * time.Millisecond)
	serviceReadyFor(t, systemctl, time.Millisecond)
	if r := save(); r.Commit != b.new {
		t.Fatalf("before = %s, want %s, which the service came up on since", r.Commit, b.new)
	}
	start()
	b.asFleet("reset", "-q", "--hard", b.new)
	if err := os.WriteFile(systemctl, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { // no unit to ask
		t.Fatal(err)
	}
	if r := save(); r.Commit != b.new {
		t.Fatalf("before = %s, want %s: nobody knows what the service came up on", r.Commit, b.new)
	}
	start()
	b.git("reset", "-q", "--hard", b.new) // killed before git moved, and a person pulled that commit
	if r := save(); r.Commit != b.new {
		t.Fatalf("before = %s, want %s, which a person pulled", r.Commit, b.new)
	}
	start() // killed right before it
	if r := save(); r.Commit != b.old {
		t.Fatalf("before = %s, want %s", r.Commit, b.old)
	}
	start()
	b.git("reset", "-q", "--hard", b.new)
	third := b.commit("branding: {} # by hand\n")
	if r := save(); r.Commit != third {
		t.Fatalf("before = %s, want the commit made by hand since (%s)", r.Commit, third)
	}
	start()
	b.git("reset", "-q", "--hard", b.new)
	b.write(live, "new fleet") // that run got as far as the swap
	if r := save(); r.Commit != b.new {
		t.Fatalf("before = %s, want %s: another binary is live", r.Commit, b.new)
	}
	b.write(live, "old fleet")
	if rc := releaseBundle([]string{"restore", "--file", b.record, "--install-dir", install}); rc == 0 {
		t.Fatal("a record of another live binary was restored")
	}
}

// Ctrl-C while `release install` verifies the files: nothing was swapped, so the
// bundle goes back, although the command's own context has ended.
func TestReleaseInstallInterruptedWhileVerifying(t *testing.T) {
	b := newBundleBox(t)
	ctx, cancel := context.WithCancel(context.Background())
	old := newVerifier
	t.Cleanup(func() { newVerifier = old })
	newVerifier = func(context.Context, string) (release.Verifier, error) {
		cancel()
		return nil, context.Canceled
	}
	var rc int
	out := captureStderr(t, func() {
		rc = releaseInstall(ctx, []string{"--tag", "v2026.12.30.1", "--dir", t.TempDir(), "--install-dir", t.TempDir(), "--bundle-record", b.record})
	})
	if !strings.Contains(out, "putting the client bundle back") {
		t.Errorf("the output does not say what it is doing:\n%s", out)
	}
	if rc != releaseExitNothingChanged || b.git("rev-parse", "HEAD") != b.old {
		t.Fatalf("exit %d with the bundle at %s, want %d and %s", rc, b.git("rev-parse", "HEAD"), releaseExitNothingChanged, b.old)
	}
}

// The operator presses Ctrl-C again while the bundle goes back: the terminal
// sends it to every process of the foreground group.
func TestBundleRestoreIsNotInterrupted(t *testing.T) {
	b := newBundleBox(t)
	marker := filepath.Join(t.TempDir(), "started")
	slow := "#!/usr/bin/env bash\n[[ \"$1\" != tag || -e '" + marker + "' ]] || { touch '" + marker + "'; sleep 1; }\n" + strings.TrimPrefix(podmanStore, "#!/usr/bin/env bash\n")
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(podman, []byte(slow), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "restore", "--file", b.record, "--install-dir", filepath.Dir(b.dir))
	cmd.Env = append(os.Environ(), "ADMINCLI_RELEASE_BUNDLE=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Fatal(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if raw, _ := os.ReadFile(filepath.Join(b.store, "localhost%x:1")); !strings.Contains(string(raw), "aaaa") {
		t.Fatalf("the sandbox image did not go back\n%s", out.String())
	}
	if head := b.git("rev-parse", "HEAD"); head != b.old || b.stateFile("sandbox-containerfile.sha256") != "context-1" {
		t.Fatalf("the restore stopped half-way: HEAD %s\n%s", head, out.String())
	}
}

// The SSH session closes while a rollback starts the previous binary: the
// terminal hangs up on the whole group, and nobody reads the output any more.
func TestReleaseRollbackOutlivesTheTerminal(t *testing.T) {
	root := t.TempDir()
	put := func(name, body string) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	live := put("opt/fleet", "NEW")
	put("opt/fleet.prev", "OLD")
	starting, up := filepath.Join(root, "starting"), filepath.Join(root, "up")
	put("bin/systemctl", "#!/bin/sh\ncase \"$1\" in start|restart) touch '"+starting+"'; sleep 1; touch '"+up+"' ;; cat|stop) ;; *) exit 1 ;; esac\n")
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(up); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(ready.Close)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "rollback", "--install-dir", filepath.Dir(live), "--without-schema-check", "--health-url", ready.URL+"/readyz", "--health-timeout", "20s")
	cmd.Env = append(os.Environ(), "ADMINCLI_RELEASE=1", "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
		"DATABASE_URL=postgres://127.0.0.1:1/none?sslmode=disable", "FLEET_ENV_FILE="+filepath.Join(root, "none"), "FLEET_UPDATE_DRAIN_FILE="+filepath.Join(root, "drain"),
		"FLEET_DEPLOY_DIR="+filepath.Join(root, "deploy"))
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	for range 300 {
		if _, err := os.Stat(starting); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = r.Close()
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the rollback did not finish: %v", err)
	}
	raw, _ := os.ReadFile(live)
	if _, err := os.Stat(up); err != nil || string(raw) != "OLD" {
		t.Fatalf("live is %q, started: %v", raw, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(live), "*.pending")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The service moved from the operator tree to a copy, and by the time of the
// rollback that tree has the newer release's files: the previous binary brings
// its own. Rolled forward again, the newer one does.
func TestBundleRestoreAfterTheServiceMovedToACopy(t *testing.T) {
	b := newBundleBox(t)
	root := filepath.Dir(b.dir)
	tree, stage, env := filepath.Join(root, "tree"), filepath.Join(root, "bundle"), filepath.Join(root, "fleet.env")
	put := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary := func(content string) {
		t.Helper()
		put(b.keeper.live, `#!/bin/sh
[ "$1" = extract-deploy ] || exit 2
mkdir -p "$2/scripts/lib" "$2/config/default"
echo `+content+` > "$2/config/default/manifest.yaml"
echo 'stage_default_bundle() { cp "$1/manifest.yaml" "$2/manifest.yaml"; }' > "$2/scripts/lib/bundle.sh"
`)
	}
	put(filepath.Join(root, "bin", "systemctl"), "#!/bin/sh\n[ \"$1\" = cat ] && exit 0\n[ \"$3\" = User ] && id -un\nexit 0\n")
	put(filepath.Join(tree, "manifest.yaml"), "old\n")
	put(env, "FLEET_CLIENT_CONFIG_DIR="+tree+"\n")
	b.release("save", "--file", b.record, "--bundle-dir", tree, "--state-dir", b.state)
	b.release("staging", "--file", b.record, "--bundle-dir", stage)
	put(filepath.Join(stage, "manifest.yaml"), "new\n")
	put(filepath.Join(stage, ".fleet-staged-from"), "/usr/local/lib/fleet/config/default\n")
	put(env, "FLEET_CLIENT_CONFIG_DIR="+stage+"\n")
	b.release("moved", "--file", b.record)
	put(filepath.Join(tree, "manifest.yaml"), "new\n") // `release install` came through

	raw, err := os.ReadFile(b.record)
	if err != nil {
		t.Fatal(err)
	}
	newer, err := b.keeper.Capture(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		content string
		record  []byte
	}{{"old", raw}, {"new", newer}} {
		binary(step.content)
		if changed, err := b.keeper.Restore(context.Background(), step.record); err != nil || !changed {
			t.Fatalf("back to %s: %v, %v\n%s", step.content, changed, err, b.log.String())
		}
		if got, _ := os.ReadFile(filepath.Join(stage, "manifest.yaml")); string(got) != step.content+"\n" {
			t.Fatalf("the service loads %q, want %s", got, step.content)
		}
	}

	// A copy that was lost before the update, which stages it anew.
	if err := os.RemoveAll(stage); err != nil {
		t.Fatal(err)
	}
	b.release("save", "--file", b.record, "--bundle-dir", stage, "--state-dir", b.state)
	b.release("staging", "--file", b.record, "--bundle-dir", stage)
	put(filepath.Join(stage, "manifest.yaml"), "new\n")
	put(filepath.Join(stage, ".fleet-staged-from"), "/usr/local/lib/fleet/config/default\n")
	binary("old")
	if changed, err := b.restore(); err != nil || !changed {
		t.Fatalf("after a lost copy: %v, %v", changed, err)
	}
	if got, _ := os.ReadFile(filepath.Join(stage, "manifest.yaml")); string(got) != "old\n" {
		t.Fatalf("after a lost copy the service loads %q", got)
	}
}
