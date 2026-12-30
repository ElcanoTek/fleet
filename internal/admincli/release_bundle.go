// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/deployfiles"
	"github.com/ElcanoTek/fleet/internal/hostgit"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// What a rollback takes back besides the binary and the database (ADR-0139):
// the client bundle, and what the update derived from it.

// bundleKind says how a bundle directory is put back.
type bundleKind string

const (
	bundleGit    bundleKind = "git"    // a checkout: back to its commit
	bundleStaged bundleKind = "staged" // the service's copy of the generic bundle: restaged from the previous binary
	bundleTree   bundleKind = "tree"   // the generic bundle inside the operator files: extracted from it
	bundleOther  bundleKind = "other"  // a plain directory, which an update never changes
)

// bundleRecord is the state `fleet update` found before it changed anything.
// Kept beside fleet.prev, in a directory only root writes: a rollback acts on
// the paths in it as root.
type bundleRecord struct {
	Version  int        `json:"version"`
	Kind     bundleKind `json:"kind"`
	Dir      string     `json:"dir"`
	Service  string     `json:"service"`
	StateDir string     `json:"state_dir"`
	// ServiceDir is the bundle the service loaded when the update left this
	// one: repointed since, the bundle here is no longer the service's.
	ServiceDir string `json:"service_dir,omitempty"`

	// A checkout: the commit and branch ("" detached) before the update, and
	// the commit the update left it at.
	Commit string `json:"commit,omitempty"`
	Branch string `json:"branch,omitempty"`
	LeftAt string `json:"left_at,omitempty"`
	// Digest is the content of a generic bundle (staged, tree).
	Digest string `json:"digest,omitempty"`

	// The sandbox image the service ran: the tag it is resolved by, its ID, and
	// the extra tag that keeps it while this record can ask for it back.
	SandboxTag  string `json:"sandbox_tag,omitempty"`
	SandboxID   string `json:"sandbox_id,omitempty"`
	SandboxHeld string `json:"sandbox_held,omitempty"`
	// State is the update's stamp files, by name; an absent file is not listed.
	State map[string]string `json:"state,omitempty"`
}

const (
	bundleRecordVersion = 1
	heldSandboxRepo     = "localhost/fleet-sandbox-held"
	mcpRequirementStamp = "mcp-requirements.sha256"
	sandboxReclaimList  = "sandbox-image.reclaim"
	pipTimeout          = 3 * time.Minute
	podmanTimeout       = 90 * time.Second
)

// sandboxStamps describe the image in the service user's store; update.sh
// writes them in step 3 and compares them to decide on a pull or a build.
var sandboxStamps = []string{"sandbox-containerfile.sha256", "sandbox-image.ref", "sandbox-image.digest", "sandbox-base.ref"}

// bundleKeeper is release.Bundle.
type bundleKeeper struct {
	live string // <install dir>/fleet: at restore time, the previous binary again
	log  io.Writer
}

func (k bundleKeeper) logf(format string, a ...any) {
	if k.log != nil {
		fmt.Fprintf(k.log, format+"\n", a...)
	}
}

func parseBundleRecord(b []byte) (bundleRecord, error) {
	var r bundleRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("unreadable bundle record: %w", err)
	}
	if r.Version != bundleRecordVersion {
		return r, fmt.Errorf("bundle record of version %d, this binary writes version %d", r.Version, bundleRecordVersion)
	}
	if !filepath.IsAbs(r.Dir) || !filepath.IsAbs(r.StateDir) {
		return r, errors.New("bundle record without absolute paths")
	}
	return r, nil
}

func (r bundleRecord) encode() ([]byte, error) { return json.MarshalIndent(r, "", "  ") }

// podman runs podman against the store the service reads.
func (r bundleRecord) podman(ctx context.Context, args ...string) (string, error) {
	user, home := serviceUserAndHome(r.Service)
	asRoot := os.Geteuid() == 0
	if asRoot && user != "" && user != "root" {
		// /run/<user> is the unit's RuntimeDirectory: gone while it is stopped,
		// which is when a rollback asks.
		_ = exec.CommandContext(ctx, "install", "-d", "-o", user, "-g", user, "-m", "0700", "/run/"+user).Run() //nolint:gosec // G204: the unit's own User=.
	}
	store, _ := sandbox.ServiceStorePodmanExec(user, home, asRoot)
	cmd := store.CommandContext(ctx, "", args...)
	boundPipes(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (r bundleRecord) imageID(ctx context.Context, ref string) string {
	id, err := r.podman(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return ""
	}
	return id
}

func (r bundleRecord) git(ctx context.Context, args ...string) (string, error) {
	out, err := hostgit.OutputOwned(ctx, r.Dir, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		err = fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

func (r bundleRecord) readState(name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(r.StateDir, name)) //nolint:gosec // G304: fixed names in the operator's state dir.
	return string(b), err == nil
}

// serviceBundleDir is the bundle the service's env file names.
func serviceBundleDir() string { return clientconfig.EnvFileDir(config.ResolveEnvFile("")) }

// captureBundle records the state of dir. Reading it changes nothing except
// one more tag on the sandbox image, without which the update would remove it.
func captureBundle(ctx context.Context, dir, stateDir, service string) (bundleRecord, error) {
	r := bundleRecord{
		Version: bundleRecordVersion, Kind: bundleOther, Service: service,
		ServiceDir: serviceBundleDir(), State: map[string]string{},
	}
	var err error
	if r.Dir, err = filepath.Abs(dir); err != nil {
		return r, err
	}
	if r.StateDir, err = filepath.Abs(stateDir); err != nil {
		return r, err
	}
	_, marker := stagedBundleSource(r.Dir)
	switch _, gitErr := os.Lstat(filepath.Join(r.Dir, ".git")); { //nolint:gosec // G703: the operator's bundle dir.
	case strings.HasPrefix(canonicalPath(r.Dir)+"/", canonicalPath(deployfiles.Dir())+"/"):
		r.Kind = bundleTree
	case marker == markerOK:
		r.Kind = bundleStaged
	case gitErr == nil:
		r.Kind = bundleGit
	}
	switch r.Kind {
	case bundleGit:
		if r.Commit, err = r.git(ctx, "rev-parse", "HEAD"); err != nil {
			return r, err
		}
		r.LeftAt = r.Commit
		r.Branch, _ = r.git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	case bundleStaged, bundleTree:
		if r.Digest, err = treeDigest(r.Dir); err != nil {
			return r, err
		}
	case bundleOther:
	}
	for _, name := range append([]string{mcpRequirementStamp}, sandboxStamps...) {
		if v, ok := r.readState(name); ok {
			r.State[name] = v
		}
	}
	r.captureSandbox(ctx)
	return r, nil
}

// captureSandbox notes the image the service runs and tags it once more.
func (r *bundleRecord) captureSandbox(ctx context.Context) {
	if _, err := exec.LookPath("podman"); err != nil {
		return
	}
	// podman waits for a start that is copying an image. Without an answer the
	// record goes without the image, and a rollback says so.
	ctx, cancel := context.WithTimeout(ctx, podmanTimeout)
	defer cancel()
	r.SandboxTag = strings.TrimSpace(r.State["sandbox-image.ref"])
	if r.SandboxTag == "" {
		r.SandboxTag = manifestSandboxTag(r.Dir)
	}
	id := r.imageID(ctx, r.SandboxTag)
	short := strings.TrimPrefix(id, "sha256:")
	if len(short) < 12 {
		r.SandboxTag = ""
		return
	}
	held := heldSandboxRepo + ":" + short[:12]
	if _, err := r.podman(ctx, "tag", id, held); err != nil {
		r.SandboxTag = ""
		return
	}
	r.SandboxID, r.SandboxHeld = id, held
}

// manifestSandboxTag is the literal sandbox.tag of a bundle, else the default:
// what a box without a recorded tag (no update yet) runs.
func manifestSandboxTag(dir string) string {
	const def = "localhost/fleet-sandbox:latest"
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.yaml")) //nolint:gosec // G304: the operator's bundle.
	if err != nil {
		return def
	}
	var m struct {
		Sandbox struct {
			Tag string `yaml:"tag"`
		} `yaml:"sandbox"`
	}
	if yaml.Unmarshal(raw, &m) != nil || strings.TrimSpace(m.Sandbox.Tag) == "" || strings.Contains(m.Sandbox.Tag, "${") {
		return def
	}
	return strings.TrimSpace(m.Sandbox.Tag)
}

// treeDigest hashes the files under dir (names and contents), leaving out
// the staging marker.
func treeDigest(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error { //nolint:gosec // G703: the operator's bundle dir.
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || strings.HasPrefix(rel, ".fleet-staged-from") {
			return err
		}
		if !d.Type().IsRegular() {
			_, err = fmt.Fprintf(h, "%q %s\n", rel, d.Type())
			return err
		}
		f, err := os.Open(p) //nolint:gosec // G304: a file under the operator's bundle.
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		sum := sha256.New()
		if _, err := io.Copy(sum, f); err != nil {
			return err
		}
		_, err = fmt.Fprintf(h, "%q %x\n", rel, sum.Sum(nil))
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// Capture implements release.Bundle.
func (k bundleKeeper) Capture(ctx context.Context, like []byte) ([]byte, error) {
	l, err := parseBundleRecord(like)
	if err != nil {
		return nil, err
	}
	r, err := captureBundle(ctx, l.Dir, l.StateDir, l.Service)
	if err != nil {
		return nil, err
	}
	return r.encode()
}

// Left implements release.Bundle.
func (k bundleKeeper) Left(ctx context.Context, record, start []byte) []byte {
	r, err := parseBundleRecord(record)
	if err != nil {
		return record
	}
	if start != nil {
		s, err := parseBundleRecord(start)
		if err != nil || s.Dir != r.Dir || s.Commit != r.LeftAt {
			return record
		}
	}
	r.ServiceDir = serviceBundleDir()
	if r.Kind == bundleGit {
		head, err := r.git(ctx, "rev-parse", "HEAD")
		if err != nil {
			return record
		}
		r.LeftAt = head
	}
	out, err := r.encode()
	if err != nil {
		return record
	}
	return out
}

// Restore implements release.Bundle.
func (k bundleKeeper) Restore(ctx context.Context, record []byte) (bool, error) {
	r, err := parseBundleRecord(record)
	if err != nil {
		return false, err
	}
	if now := serviceBundleDir(); now != r.ServiceDir {
		return false, fmt.Errorf("the service loads %s now, not %s as when the update ran — %s is left as it is", orNone(now), orNone(r.ServiceDir), r.Dir)
	}
	changed := false
	switch r.Kind {
	case bundleGit:
		changed, err = k.restoreCheckout(ctx, r)
	case bundleStaged, bundleTree:
		changed, err = k.restoreGeneric(ctx, r)
	case bundleOther:
	}
	if err != nil {
		return false, err // and the sandbox image stays the one this bundle asks for
	}
	image := k.restoreSandbox(ctx, r)
	packages := k.restorePackages(ctx, r)
	return changed || image || packages, nil
}

// restoreCheckout moves a checkout back to the recorded commit. Local edits
// are never discarded, nor commits nobody recorded: a checkout with either is
// left, with the command that would do it by hand.
func (k bundleKeeper) restoreCheckout(ctx context.Context, r bundleRecord) (bool, error) {
	head, err := r.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	branch, _ := r.git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if head == r.Commit && branch == r.Branch {
		return false, nil
	}
	verb := "checkout"
	if branch == r.Branch {
		verb = "reset --keep"
	}
	byHand := fmt.Sprintf("%s stays at %s; to go back by hand: git -C %s %s %s", r.Dir, short(head), r.Dir, verb, r.Commit)
	if head != r.LeftAt {
		return false, fmt.Errorf("it is no longer where the update left it (%s) — %s", short(r.LeftAt), byHand)
	}
	edits, err := r.git(ctx, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return false, err
	}
	if edits != "" {
		return false, fmt.Errorf("it has local edits (%s) — %s", strings.Join(strings.Fields(firstLine(edits)), " "), byHand)
	}
	to := ""
	if r.Branch != "" && branch != r.Branch {
		if tip, err := r.git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+r.Branch); err == nil && tip == r.Commit {
			to = r.Branch
		}
	}
	if err := hostgit.Move(ctx, r.Dir, r.Commit, to, branch == r.Branch); err != nil {
		return false, fmt.Errorf("%w — %s", err, byHand)
	}
	r.own(ctx)
	k.logf("client bundle %s is back at %s (was %s)", r.Dir, short(r.Commit), short(head))
	return true, nil
}

// own gives the checkout back to the service user: root just wrote files the
// rootless sandbox relabels, which only their owner may.
func (r bundleRecord) own(ctx context.Context) {
	user, _ := serviceUserAndHome(r.Service)
	if os.Geteuid() != 0 || user == "" {
		return
	}
	_ = exec.CommandContext(ctx, "chown", "-R", user+":", r.Dir).Run() //nolint:gosec // G204: the unit's own User= and the operator's bundle dir.
}

// restoreGeneric puts the generic bundle of the live binary (the previous one
// by now) back where the service reads it.
func (k bundleKeeper) restoreGeneric(ctx context.Context, r bundleRecord) (bool, error) {
	was, err := treeDigest(r.Dir)
	if err != nil || was == r.Digest {
		return false, err
	}
	if r.Kind == bundleTree {
		if err := k.extract(ctx, deployfiles.Dir()); err != nil {
			return false, fmt.Errorf("extract the previous release's operator files: %w", err)
		}
	} else if err := k.restage(ctx, r); err != nil {
		return false, err
	}
	now, err := treeDigest(r.Dir)
	if err != nil || now == was {
		return false, err
	}
	k.logf("generic client bundle %s is the previous release's again", r.Dir)
	return true, nil
}

// restage refreshes the service's copy from the live binary's embedded bundle
// with that release's own staging script.
func (k bundleKeeper) restage(ctx context.Context, r bundleRecord) error {
	source, state := stagedBundleSource(r.Dir)
	user, _ := serviceUserAndHome(r.Service)
	if state != markerOK || user == "" {
		return fmt.Errorf("%s is no longer a staged copy of the generic bundle, or %s has no User=", r.Dir, r.Service)
	}
	tree := filepath.Join(filepath.Dir(k.live), ".bundle-restore")
	_ = os.RemoveAll(tree)
	defer func() { _ = os.RemoveAll(tree) }()
	if err := k.extract(ctx, tree); err != nil {
		return fmt.Errorf("the previous release cannot write its generic bundle, so the newer one stays in %s: %w", r.Dir, err)
	}
	const stage = `. "$1/scripts/lib/bundle.sh" && stage_default_bundle "$1/config/default" "$2" "$3" "$4"`
	return quiet(exec.CommandContext(ctx, "bash", "-c", stage, "stage", tree, r.Dir, user, source)) //nolint:gosec // G204: a constant script; the paths are its arguments.
}

// extract has the live binary write its embedded operator files to dir.
func (k bundleKeeper) extract(ctx context.Context, dir string) error {
	return quiet(exec.CommandContext(ctx, k.live, "extract-deploy", dir)) //nolint:gosec // G204: the binary the rollback just put back.
}

// restoreSandbox points the sandbox tag at the recorded image again, with the
// stamps that describe it, and queues what the update had put in its place.
func (k bundleKeeper) restoreSandbox(ctx context.Context, r bundleRecord) bool {
	ctx, cancel := context.WithTimeout(ctx, podmanTimeout)
	defer cancel()
	if r.SandboxID == "" {
		if now, _ := r.readState("sandbox-image.ref"); now != r.State["sandbox-image.ref"] {
			k.logf("warning: the sandbox image the service ran before was not on record, so it was not put back — check it with: sudo fleet doctor")
		}
		return false
	}
	changed := false
	if r.imageID(ctx, r.SandboxTag) != r.SandboxID {
		if _, err := r.podman(ctx, "tag", r.SandboxHeld, r.SandboxTag); err != nil {
			k.logf("warning: could not put the sandbox image %s back (%v) — check it with: sudo fleet doctor", r.SandboxTag, err)
			return false
		}
		k.logf("sandbox image %s is the one from before the update again", r.SandboxTag)
		changed = true
	}
	var leftover []string
	for _, name := range sandboxStamps {
		now, _ := r.readState(name)
		if now = strings.TrimSpace(now); now == "" || now == strings.TrimSpace(r.State[name]) {
			continue
		}
		switch name {
		case "sandbox-image.digest", "sandbox-base.ref":
			leftover = append(leftover, now)
		case "sandbox-image.ref":
			leftover = append(leftover, "tag:"+now)
		}
	}
	// The next update removes them (scripts/lib/sandbox-bundle.sh), under its
	// own rules: nothing current, nothing by force.
	if len(leftover) > 0 {
		if err := appendLines(filepath.Join(r.StateDir, sandboxReclaimList), leftover); err != nil {
			k.logf("warning: could not queue %s for removal: %v", strings.Join(leftover, ", "), err)
		}
	}
	for _, name := range sandboxStamps {
		k.writeState(r, name)
	}
	return changed
}

// restorePackages reinstalls the connectors' Python packages when the update
// installed a different requirements file. Best effort and bounded: a
// connector that does not start is not a server that does not start.
func (k bundleKeeper) restorePackages(ctx context.Context, r bundleRecord) bool {
	now, _ := r.readState(mcpRequirementStamp)
	then, recorded := r.State[mcpRequirementStamp]
	if !recorded || strings.TrimSpace(now) == strings.TrimSpace(then) {
		return false
	}
	reqs := filepath.Join(r.Dir, "mcp", "requirements.txt")
	if _, err := os.Stat(reqs); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, pipTimeout)
	defer cancel()
	if err := quiet(exec.CommandContext(ctx, "python3", "-m", "pip", "install", "--break-system-packages", "-r", reqs)); err != nil { //nolint:gosec // G204: the bundle's own requirements file, as update.sh installs it.
		k.logf("warning: could not reinstall the connectors' Python packages (%v) — run: python3 -m pip install --break-system-packages -r %s", err, reqs)
		_ = os.Remove(filepath.Join(r.StateDir, mcpRequirementStamp)) // the next update installs them
		return false
	}
	k.logf("connector Python packages are those of %s again", reqs)
	k.writeState(r, mcpRequirementStamp)
	return true
}

// writeState puts one stamp file back to its recorded content, or away.
func (k bundleKeeper) writeState(r bundleRecord, name string) {
	path := filepath.Join(r.StateDir, name)
	v, ok := r.State[name]
	var err error
	if ok {
		err = os.WriteFile(path, []byte(v), 0o644) //nolint:gosec // G306: hashes and image refs, as update.sh writes them.
	} else if err = os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		k.logf("warning: could not restore %s: %v", path, err)
	}
}

// Keep implements release.Bundle: the extra sandbox tags no record names go.
func (k bundleKeeper) Keep(ctx context.Context, record []byte) {
	r, err := parseBundleRecord(record)
	if err != nil {
		return // no record to go by: leave them, the next update asks again
	}
	if _, err := exec.LookPath("podman"); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, podmanTimeout)
	defer cancel()
	out, err := r.podman(ctx, "images", "--filter", "reference="+heldSandboxRepo, "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return
	}
	for _, ref := range strings.Fields(out) {
		if ref != r.SandboxHeld && strings.HasPrefix(ref, heldSandboxRepo+":") {
			_, _ = r.podman(ctx, "rmi", ref) // in use by a container: the next update asks again
		}
	}
}

func appendLines(path string, lines []string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644) //nolint:gosec // G302/G304: update.sh's own list of image refs.
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	return errors.Join(err, f.Close())
}

// boundPipes makes cmd end with its context: runuser and bash are killed, but a
// child of theirs may hold the output open.
func boundPipes(cmd *exec.Cmd) { cmd.WaitDelay = 5 * time.Second }

// quiet runs cmd and puts the end of its output in the error.
func quiet(cmd *exec.Cmd) error {
	boundPipes(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		return fmt.Errorf("%w: %s", err, lines[len(lines)-1])
	}
	return nil
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return orNone(commit)
}

// releaseBundle is `fleet release bundle save|moved|restore`: update.sh's
// handle on the record, from before it touches the bundle until `release
// install` takes it over.
func releaseBundle(ctx context.Context, argv []string) int {
	if len(argv) == 0 {
		return errf(2, "usage: fleet release bundle save|moved|restore --file <record> [--bundle-dir <dir> --state-dir <dir>] [--service fleet] [--install-dir /opt/fleet]")
	}
	fl := flag.NewFlagSet("release bundle "+argv[0], flag.ContinueOnError)
	file := fl.String("file", "", "the record")
	dir := fl.String("bundle-dir", "", "save: the client bundle this update may change")
	stateDir := fl.String("state-dir", "", "save: fleet update's state directory")
	service := fl.String("service", "fleet", "save: systemd unit")
	installDir := fl.String("install-dir", "/opt/fleet", "restore: directory holding the live fleet binary")
	if err := fl.Parse(argv[1:]); err != nil {
		return 2
	}
	if *file == "" || fl.NArg() > 0 {
		return errf(2, "release bundle %s: --file is required and no other argument is taken", argv[0])
	}
	k := bundleKeeper{live: filepath.Join(*installDir, "fleet"), log: os.Stderr}
	if argv[0] == "save" {
		if *dir == "" || *stateDir == "" {
			return errf(2, "release bundle save: --bundle-dir and --state-dir are required")
		}
		r, err := captureBundle(ctx, *dir, *stateDir, *service)
		if err != nil {
			return errf(5, "record the client bundle %s: %v", *dir, err)
		}
		b, err := r.encode()
		if err == nil {
			err = os.WriteFile(*file, b, 0o600) //nolint:gosec // G703: the record file update.sh names.
		}
		if err != nil {
			return errf(5, "record the client bundle %s: %v", *dir, err)
		}
		return 0
	}
	record, err := os.ReadFile(*file) //nolint:gosec // G304: the record this update wrote.
	if err != nil {
		return errf(5, "%v", err)
	}
	switch argv[0] {
	case "moved":
		if err := os.WriteFile(*file, k.Left(ctx, record, nil), 0o600); err != nil { //nolint:gosec // G703: the record file update.sh names.
			return errf(5, "%v", err)
		}
	case "restore":
		if _, err := k.Restore(ctx, record); err != nil {
			return errf(5, "the client bundle did NOT go back: %v", err)
		}
	default:
		return errf(2, "unknown: fleet release bundle %s", strconv.Quote(argv[0]))
	}
	return 0
}
