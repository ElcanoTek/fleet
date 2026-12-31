// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"cmp"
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
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/goccy/go-yaml"
	"golang.org/x/sys/unix"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/deployfiles"
	"github.com/ElcanoTek/fleet/internal/hostgit"
	"github.com/ElcanoTek/fleet/internal/procgroup"
	"github.com/ElcanoTek/fleet/internal/release"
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
	// Moving is the commit the update is about to move to, from before it does
	// until it notes LeftAt: a run that is killed in between left HEAD there.
	Moving     string           `json:"moving,omitempty"`
	Submodules []submoduleState `json:"submodules,omitempty"`
	// Live is the digest of the live binary when the record was made. A record
	// left by a run that was killed holds only while that binary is still live.
	Live string `json:"live,omitempty"`
	// Digest is the content of a generic bundle (staged, tree), and of any Dir
	// the service is moved away from.
	Digest string `json:"digest,omitempty"`
	// StageDir is the staged copy the update is about to point the service at
	// instead of Dir (#1655). It is noted before that happens; whether it did is
	// what the service's env file says.
	StageDir string `json:"stage_dir,omitempty"`

	// The sandbox image the service ran: the tag it is resolved by, its ID, and
	// the extra tag that keeps it while this record can ask for it back.
	SandboxTag  string `json:"sandbox_tag,omitempty"`
	SandboxID   string `json:"sandbox_id,omitempty"`
	SandboxHeld string `json:"sandbox_held,omitempty"`
	// State is the update's stamp files, by name; an absent file is not listed.
	State map[string]string `json:"state,omitempty"`
}

// submoduleState is a populated submodule of the checkout, at Path inside it
// (nested ones too), as Commit, Branch and LeftAt are for the checkout itself.
type submoduleState struct {
	Path   string `json:"path"`
	Commit string `json:"commit"`
	Branch string `json:"branch,omitempty"`
	LeftAt string `json:"left_at,omitempty"`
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
		_ = quiet(exec.CommandContext(ctx, "install", "-d", "-o", user, "-g", user, "-m", "0700", "/run/"+user)) //nolint:gosec // G204: the unit's own User=.
	}
	store, _ := sandbox.ServiceStorePodmanExec(user, home, asRoot)
	cmd := store.CommandContext(ctx, "", args...)
	procgroup.Detach(cmd)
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

// gitIn runs a read-only git command in the checkout at dir.
func gitIn(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := hostgit.OutputOwned(ctx, dir, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		err = fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// headOf is the commit and the branch ("" when detached) checked out at dir.
func headOf(ctx context.Context, dir string) (commit, branch string, err error) {
	if commit, err = gitIn(ctx, dir, "rev-parse", "HEAD"); err != nil {
		return "", "", err
	}
	branch, _ = gitIn(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	return commit, branch, nil
}

// submodulesOf lists the populated submodules of the checkout at root/under.
func submodulesOf(ctx context.Context, root, under string) ([]submoduleState, error) {
	index, err := gitIn(ctx, filepath.Join(root, under), "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	var all []submoduleState
	for _, entry := range strings.Split(index, "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		if !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		s := submoduleState{Path: filepath.Join(under, name)}
		if _, err := os.Lstat(filepath.Join(root, s.Path, ".git")); err != nil { //nolint:gosec // G703: a path of the operator's own checkout.
			continue // never checked out
		}
		if s.Commit, s.Branch, err = headOf(ctx, filepath.Join(root, s.Path)); err != nil {
			return nil, fmt.Errorf("submodule %s: %w", s.Path, err)
		}
		s.LeftAt = s.Commit
		nested, err := submodulesOf(ctx, root, s.Path)
		if err != nil {
			return nil, err
		}
		all = append(append(all, s), nested...)
	}
	return all, nil
}

func (r bundleRecord) readState(name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(r.StateDir, name)) //nolint:gosec // G304: fixed names in the operator's state dir.
	return string(b), err == nil
}

// serviceBundleDir is the bundle the service's env file names.
func serviceBundleDir() string { return clientconfig.EnvFileDir(config.ResolveEnvFile("")) }

// onStage: the service loads StageDir now, not Dir.
func (r bundleRecord) onStage() bool {
	return r.StageDir != "" && filepath.Clean(serviceBundleDir()) == r.StageDir
}

// loaded is the directory r is about as the service loads it now.
func (r bundleRecord) loaded() string {
	if r.onStage() {
		return r.StageDir
	}
	return r.Dir
}

// noteStage notes that the update is about to make dir a copy of the new
// release's generic bundle, and to have the service load that.
func (r *bundleRecord) noteStage(dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if dir == r.Dir {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) { //nolint:gosec // G703: the staging path update.sh names.
			r.Kind = bundleStaged // it was lost: what goes back is what the previous binary brings
		}
		return nil
	}
	if r.StageDir == dir {
		return nil // noted by the run this one goes on for
	}
	r.StageDir = dir
	if r.Digest == "" {
		if r.Digest, err = treeDigest(r.Dir); errors.Is(err, fs.ErrNotExist) {
			err = nil // the same
		}
	}
	return err
}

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
		if r.Commit, r.Branch, err = headOf(ctx, r.Dir); err != nil {
			return r, err
		}
		r.LeftAt = r.Commit
		if r.Submodules, err = submodulesOf(ctx, r.Dir, ""); err != nil {
			return r, err
		}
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
	r, err := captureBundle(ctx, l.loaded(), l.StateDir, l.Service)
	if err != nil {
		return nil, err
	}
	return r.encode()
}

// Follow implements release.Bundle.
func (k bundleKeeper) Follow(record, update []byte) []byte {
	r, err := parseBundleRecord(record)
	if err != nil {
		return record
	}
	u, err := parseBundleRecord(update)
	if err != nil || u.Dir != r.Dir || u.Commit != r.LeftAt {
		return record
	}
	r.LeftAt, r.ServiceDir = u.LeftAt, u.ServiceDir
	r.StageDir = cmp.Or(u.StageDir, r.StageDir)
	for i, s := range r.Submodules {
		for _, us := range u.Submodules {
			if us.Path == s.Path && us.Commit == s.LeftAt {
				r.Submodules[i].LeftAt = us.LeftAt
			}
		}
	}
	return r.encodeOr(record)
}

// Settled implements release.Bundle.
func (k bundleKeeper) Settled(record, at []byte) []byte {
	r, err := parseBundleRecord(record)
	if err != nil {
		return record
	}
	a, err := parseBundleRecord(at)
	if err != nil || a.Dir != r.Dir {
		return record
	}
	r.LeftAt, r.Moving, r.ServiceDir = a.Commit, "", a.ServiceDir
	for i, s := range r.Submodules {
		for _, as := range a.Submodules {
			if as.Path == s.Path {
				r.Submodules[i].LeftAt = as.Commit
			}
		}
	}
	return r.encodeOr(record)
}

func (r bundleRecord) encodeOr(record []byte) []byte {
	if out, err := r.encode(); err == nil {
		return out
	}
	return record
}

// noteLeft notes where the update left the bundle. A commit that is neither
// where it began nor where it was going was made by a person meanwhile, and is
// not noted: Restore then leaves the checkout alone.
func (r *bundleRecord) noteLeft(ctx context.Context) error {
	r.ServiceDir = serviceBundleDir()
	if r.Kind != bundleGit {
		return nil
	}
	head, _, err := headOf(ctx, r.Dir)
	if err != nil {
		return err
	}
	if !slices.Contains([]string{r.Commit, r.LeftAt, r.Moving}, head) {
		return nil
	}
	r.LeftAt, r.Moving = head, ""
	for i, s := range r.Submodules {
		if at, _, err := headOf(ctx, filepath.Join(r.Dir, s.Path)); err == nil {
			r.Submodules[i].LeftAt = at
		}
	}
	return nil
}

// Restore implements release.Bundle.
func (k bundleKeeper) Restore(ctx context.Context, record []byte) (bool, error) {
	r, err := parseBundleRecord(record)
	if err != nil {
		return false, err
	}
	if now := serviceBundleDir(); now != r.ServiceDir && !r.onStage() {
		return false, fmt.Errorf("the service loads %s now, not %s as when the update ran — %s is left as it is", orNone(now), orNone(r.ServiceDir), r.Dir)
	}
	changed := false
	switch {
	case r.onStage(), r.Kind == bundleStaged, r.Kind == bundleTree:
		changed, err = k.restoreGeneric(ctx, r)
	case r.Kind == bundleGit:
		changed, err = k.restoreCheckout(ctx, r)
	}
	if err != nil {
		return false, err // and the sandbox image stays the one this bundle asks for
	}
	image := k.restoreSandbox(ctx, r)
	packages := k.restorePackages(ctx, r)
	return changed || image || packages, nil
}

// checkoutMove is one repository a restore takes back: the checkout itself
// (path "") or a submodule in it.
type checkoutMove struct {
	path, from, fromBranch, commit, branch string
	missing                                bool // the update removed the submodule's files
}

func (m checkoutMove) keepsBranch() bool { return m.branch == m.fromBranch }

func (m checkoutMove) name() string {
	if m.path == "" {
		return "it"
	}
	return "its submodule " + m.path
}

// byHand is the command that would do m. Whatever is in the way, and more than
// the refusal it is printed with may be, git stops instead of replacing it:
// `git reset --keep` would write over an ignored file without a word.
func (r bundleRecord) byHand(m checkoutMove) string {
	dir := filepath.Join(r.Dir, m.path)
	cmd := gitCommand(dir, "-c", "submodule.recurse=false", "checkout", "--no-overwrite-ignore")
	if m.keepsBranch() && m.branch != "" {
		cmd += " -B " + shellWord(m.branch)
	}
	cmd += " " + m.commit
	if m.missing {
		parent := r.superproject(m.path)
		name := strings.TrimPrefix(strings.TrimPrefix(m.path, parent), "/")
		// Without files of its own, dir is still the superproject's to git.
		return gitCommand(filepath.Join(r.Dir, parent), "submodule", "update", "--init", "--checkout", "--", name) + " && " + cmd
	}
	return cmd
}

func gitCommand(dir string, args ...string) string {
	words := append([]string{"git", "-C", dir}, args...)
	for i, w := range words {
		words[i] = shellWord(w)
	}
	return strings.Join(words, " ")
}

// shellWord quotes s where a shell would not take it as one plain word.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./_-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// refusal is why a move back is not made, and what a person has to do before
// they make it by hand.
type refusal struct {
	why, first string
}

func (e refusal) Error() string { return e.why }

// movesBack lists what differs from the record: the checkout, then submodules.
func (r bundleRecord) movesBack(ctx context.Context) ([]checkoutMove, error) {
	head, branch, err := headOf(ctx, r.Dir)
	if err != nil {
		return nil, err
	}
	var moves []checkoutMove
	if head != r.Commit || branch != r.Branch {
		moves = append(moves, checkoutMove{from: head, fromBranch: branch, commit: r.Commit, branch: r.Branch})
	}
	for _, s := range r.Submodules {
		dir := filepath.Join(r.Dir, s.Path)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
			moves = append(moves, checkoutMove{path: s.Path, commit: s.Commit, branch: s.Branch, missing: true})
			continue
		}
		at, on, err := headOf(ctx, dir)
		if err != nil {
			return nil, fmt.Errorf("submodule %s: %w", s.Path, err)
		}
		if at != s.Commit || on != s.Branch {
			moves = append(moves, checkoutMove{path: s.Path, from: at, fromBranch: on, commit: s.Commit, branch: s.Branch})
		}
	}
	return moves, nil
}

// refuses says why m must not be made, or nil: it would lose a local edit, a
// file git does not track, or a commit the update did not bring.
func (r bundleRecord) refuses(ctx context.Context, m checkoutMove) error {
	if m.missing {
		parent := r.superproject(m.path)
		dir := filepath.Join(r.Dir, parent)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
			return nil //nolint:nilerr // missing too, so there is nothing in it
		}
		file, err := hostgit.Untracked(ctx, dir, strings.TrimPrefix(strings.TrimPrefix(m.path, parent), "/"))
		return r.inTheWay(m, parent, file, err)
	}
	known := []string{r.LeftAt, r.Moving, r.Commit}
	if m.path != "" {
		known = r.submoduleCommits(ctx, m.path)
	}
	dir := filepath.Join(r.Dir, m.path)
	if !slices.Contains(known, m.from) {
		return refusal{m.name() + " is no longer where the update left it",
			"keep the commit it is at first, then move it: " + gitCommand(dir, "branch", "kept-"+short(m.from), m.from) + " && "}
	}
	switch edits, err := localEdit(ctx, dir); {
	case err != nil:
		return err
	case edits != "":
		return refusal{fmt.Sprintf("%s has local edits (%s)", m.name(), edits),
			fmt.Sprintf("run this; where it stops at an edit, put that aside first (%s, and %s afterwards): ", gitCommand(dir, "stash"), gitCommand(dir, "stash", "pop"))}
	}
	file, err := hostgit.InTheWay(ctx, dir, m.commit)
	return r.inTheWay(m, m.path, file, err)
}

// inTheWay refuses m for the untracked file in the repository at repo, if any.
func (r bundleRecord) inTheWay(m checkoutMove, repo, file string, err error) error {
	if err != nil || file == "" {
		return err
	}
	return refusal{fmt.Sprintf("%s holds %s, which git does not track there and the move back would overwrite", m.name(), file),
		fmt.Sprintf("move %s somewhere else first, then run: ", shellWord(filepath.Join(r.Dir, repo, file)))}
}

// superproject is the submodule the one at path is nested in, "" for none.
func (r bundleRecord) superproject(path string) string {
	parent := ""
	for _, s := range r.Submodules {
		if strings.HasPrefix(path, s.Path+"/") && len(s.Path) > len(parent) {
			parent = s.Path
		}
	}
	return parent
}

// submoduleCommits is where the update can have put the submodule at path:
// where the record says, or where a commit of its superproject names.
func (r bundleRecord) submoduleCommits(ctx context.Context, path string) []string {
	parent, revs := r.superproject(path), []string{"HEAD"}
	if parent == "" {
		revs = append(revs, r.LeftAt, r.Moving)
	}
	var known []string
	for _, s := range r.Submodules {
		if s.Path == path {
			known = append(known, s.Commit, s.LeftAt)
		}
	}
	name := strings.TrimPrefix(strings.TrimPrefix(path, parent), "/")
	for _, rev := range revs {
		if rev == "" {
			continue
		}
		entry, err := gitIn(ctx, filepath.Join(r.Dir, parent), "ls-tree", rev, "--", name)
		if f := strings.Fields(entry); err == nil && len(f) > 2 && f[0] == "160000" {
			known = append(known, f[2])
		}
	}
	return known
}

// localEdit is the first edit of a tracked file in the checkout at dir, as
// `git status` prints it, "" for none. A submodule whose checked out commit is
// not the one the index names is no edit: a pull leaves every submodule it does
// not update that way. What is inside one is asked in the submodule.
func localEdit(ctx context.Context, dir string) (string, error) {
	status, err := gitIn(ctx, dir, "status", "--porcelain=v2", "-z", "--untracked-files=no", "--ignore-submodules=dirty")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(status, "\x00") {
		f := strings.SplitN(line, " ", 9)
		if len(f) < 9 || (f[0] == "1" && strings.HasPrefix(f[2], "S") && f[1][0] == '.') {
			continue
		}
		path := f[8]
		switch f[0] {
		case "1":
		case "2", "u": // "… Xscore path", "… h1 h2 h3 path"
			path = path[strings.LastIndex(path, " ")+1:]
		default:
			continue
		}
		return strings.ReplaceAll(f[1], ".", "") + " " + path, nil
	}
	return "", nil
}

// restoreCheckout moves a checkout, and the submodules in it, back to the
// recorded commits. Local edits are never discarded, nor files git does not
// track, nor commits nobody recorded: a checkout with either in the way is left
// as a whole, with the commands that would do it by hand.
func (k bundleKeeper) restoreCheckout(ctx context.Context, r bundleRecord) (bool, error) {
	moves, err := r.movesBack(ctx)
	if err != nil || len(moves) == 0 {
		return false, err
	}
	byHand := make([]string, len(moves))
	for i, m := range moves {
		byHand[i] = r.byHand(m)
	}
	leave := func(err error) error {
		at, _, _ := headOf(ctx, r.Dir)
		var no refusal
		_ = errors.As(err, &no)
		return fmt.Errorf("%w — %s stays at %s; to go back by hand, %s%s", err, r.Dir, short(at), cmp.Or(no.first, "run: "), strings.Join(byHand, " && "))
	}
	for _, m := range moves {
		if err := r.refuses(ctx, m); err != nil {
			return false, leave(err)
		}
	}
	defer r.own(ctx)
	for _, m := range moves {
		if err := r.moveBack(ctx, m); err != nil {
			return false, leave(err)
		}
		if m.path == "" {
			k.logf("client bundle %s is back at %s (was %s)", r.Dir, short(m.commit), short(m.from))
		} else {
			k.logf("submodule %s of the client bundle is back at %s", m.path, short(m.commit))
		}
	}
	return true, nil
}

func (r bundleRecord) moveBack(ctx context.Context, m checkoutMove) error {
	dir := filepath.Join(r.Dir, m.path)
	if m.missing {
		parent := r.superproject(m.path)
		name := strings.TrimPrefix(strings.TrimPrefix(m.path, parent), "/")
		if err := hostgit.PopulateSubmodule(ctx, filepath.Join(r.Dir, parent), name); err != nil {
			return err
		}
		var err error
		if m.from, m.fromBranch, err = headOf(ctx, dir); err != nil {
			return err
		}
	}
	to := ""
	if m.branch != "" && !m.keepsBranch() {
		if tip, err := gitIn(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+m.branch); err == nil && tip == m.commit {
			to = m.branch
		}
	}
	return hostgit.Move(ctx, dir, m.commit, to, m.keepsBranch())
}

// own gives the checkout back to the service user: root just wrote files the
// rootless sandbox relabels, which only their owner may.
func (r bundleRecord) own(ctx context.Context) {
	user, _ := serviceUserAndHome(r.Service)
	if os.Geteuid() != 0 || user == "" {
		return
	}
	_ = quiet(exec.CommandContext(ctx, "chown", "-R", user+":", r.Dir)) //nolint:gosec // G204: the unit's own User= and the operator's bundle dir.
}

// restoreGeneric puts the generic bundle of the live binary (the previous one
// by now) back where the service reads it.
func (k bundleKeeper) restoreGeneric(ctx context.Context, r bundleRecord) (bool, error) {
	dir := r.loaded()
	was, err := treeDigest(dir)
	if err != nil || was == r.Digest {
		return false, err
	}
	if r.Kind == bundleTree && dir == r.Dir {
		if err := k.extract(ctx, deployfiles.Dir()); err != nil {
			return false, fmt.Errorf("extract the previous release's operator files: %w", err)
		}
	} else if err := k.restage(ctx, r); err != nil {
		return false, err
	}
	now, err := treeDigest(dir)
	if err != nil || now == was {
		return false, err
	}
	k.logf("generic client bundle %s is the previous release's again", dir)
	return true, nil
}

// restage refreshes the service's copy: from the directory the update moved the
// service away from while that is as it was, else from the live binary's
// embedded bundle with that release's own staging script.
func (k bundleKeeper) restage(ctx context.Context, r bundleRecord) error {
	dir := r.loaded()
	source, state := stagedBundleSource(dir)
	user, _ := serviceUserAndHome(r.Service)
	if state != markerOK || user == "" {
		return fmt.Errorf("%s is no longer a staged copy of the generic bundle, or %s has no User=", dir, r.Service)
	}
	tree := filepath.Join(filepath.Dir(k.live), ".bundle-restore")
	_ = os.RemoveAll(tree)
	defer func() { _ = os.RemoveAll(tree) }()
	from := filepath.Join(tree, "config", "default")
	if at, err := treeDigest(r.Dir); err == nil && dir != r.Dir && at == r.Digest {
		from = r.Dir
		if _, err := deployfiles.Extract(tree); err != nil {
			return err
		}
	} else if err := k.extract(ctx, tree); err != nil {
		return fmt.Errorf("the previous release cannot write its generic bundle, so the newer one stays in %s: %w", dir, err)
	}
	const stage = `. "$1/scripts/lib/bundle.sh" && stage_default_bundle "$5" "$2" "$3" "$4"`
	return quiet(exec.CommandContext(ctx, "bash", "-c", stage, "stage", tree, dir, user, source, from)) //nolint:gosec // G204: a constant script; the paths are its arguments.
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
	reqs := filepath.Join(r.loaded(), "mcp", "requirements.txt")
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

// quiet runs cmd, in a process group of its own, and puts the end of its output in the error.
func quiet(cmd *exec.Cmd) error {
	procgroup.Detach(cmd)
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

// releaseBundle is `fleet release bundle save|staging|moving|moved|restore`: update.sh's
// handle on the record, from before it touches the bundle until `release
// install` takes it over. The record outlives a run that is killed, and the
// next save goes on with it.
func releaseBundle(argv []string) int {
	const usage = "usage: fleet release bundle save|staging|moving|moved|restore --file <record> [--bundle-dir <dir> --state-dir <dir>] [--service fleet] [--install-dir /opt/fleet] [--commit <hash>]"
	if len(argv) == 0 {
		return errf(2, usage)
	}
	fl := flag.NewFlagSet("release bundle "+argv[0], flag.ContinueOnError)
	file := fl.String("file", "", "the record")
	dir := fl.String("bundle-dir", "", "save: the client bundle this update may change; staging: the copy the service is about to load instead")
	stateDir := fl.String("state-dir", "", "save: fleet update's state directory")
	service := fl.String("service", "fleet", "save: systemd unit")
	installDir := fl.String("install-dir", "/opt/fleet", "directory holding the live fleet binary")
	commit := fl.String("commit", "", "moving: the commit the checkout is about to move to")
	if err := fl.Parse(argv[1:]); err != nil {
		return 2
	}
	if *file == "" || fl.NArg() > 0 {
		return errf(2, "release bundle %s: --file is required and no other argument is taken", argv[0])
	}
	if argv[0] == "save" {
		if *dir == "" || *stateDir == "" {
			return errf(2, "release bundle save: --bundle-dir and --state-dir are required")
		}
		return saveBundle(*file, *dir, *stateDir, *service, *installDir)
	}
	// What is left is short and must be finished: a Ctrl-C while the bundle
	// goes back would leave it half-way. cmdRelease takes the signals, this
	// context does not end with them, and the programs run here are in process
	// groups of their own.
	ctx, cancel := context.WithTimeout(context.Background(), release.BundleRestoreLimit)
	defer cancel()
	raw, err := os.ReadFile(*file) //nolint:gosec // G304: the record this update wrote.
	if err != nil {
		return errf(5, "%v", err)
	}
	r, err := parseBundleRecord(raw)
	if err != nil {
		return errf(5, "%v", err)
	}
	switch argv[0] {
	case "staging":
		if *dir == "" {
			return errf(2, "release bundle staging: --bundle-dir is required")
		}
		if err := r.noteStage(*dir); err != nil {
			return errf(5, "note where the client bundle goes: %v", err)
		}
	case "moving":
		r.Moving = *commit
	case "moved":
		if err := r.noteLeft(ctx); err != nil {
			return errf(5, "note where the client bundle is: %v", err)
		}
	case "restore":
		return restoreBundle(ctx, r, raw, *file, *installDir)
	default:
		return errf(2, "unknown: fleet release bundle %s", strconv.Quote(argv[0]))
	}
	if err := writeRecord(*file, r); err != nil {
		return errf(5, "%v", err)
	}
	return 0
}

// restoreBundle is `release bundle restore` and the end of an install that never
// began: the bundle goes back under the binary that is still live. A record
// made for another binary is of no use then.
func restoreBundle(ctx context.Context, r bundleRecord, raw []byte, file, installDir string) int {
	if live := liveDigest(installDir); r.Live != "" && live != r.Live {
		return errf(5, "the client bundle was left as it is: another fleet binary is live than when the update began")
	}
	k := bundleKeeper{live: filepath.Join(installDir, "fleet"), log: os.Stderr}
	if _, err := k.Restore(ctx, raw); err != nil {
		return errf(5, "the client bundle did NOT go back: %v", err)
	}
	// Done with; a record that stays is one the next run goes on with.
	_ = os.Remove(file) //nolint:gosec // G703: the record file update.sh names.
	return 0
}

// saveBundle writes the record of the bundle at dir and prints the commit in it.
// Interrupted, it has changed nothing.
func saveBundle(file, dir, stateDir, service, installDir string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	live := liveDigest(installDir)
	r, ok := unfinishedRecord(ctx, file, dir, service, installDir, live)
	if ok {
		fmt.Fprintf(os.Stderr, "the last update or rollback did not finish: a rollback of this one goes to the client bundle from before it (%s)\n", short(r.Commit))
	} else {
		var err error
		if r, err = captureBundle(ctx, dir, stateDir, service); err != nil {
			return errf(5, "record the client bundle %s: %v", dir, err)
		}
	}
	r.Live = live
	if err := writeRecord(file, r); err != nil {
		return errf(5, "record the client bundle %s: %v", dir, err)
	}
	fmt.Println(r.Commit)
	return 0
}

// unfinishedRecord is the record a run that was killed left for the binary that
// is still live: of an update at file, of a rollback in installDir. It holds
// while the checkout is where that run left it and the service has not come up
// on that since. In doubt it does not: what the box runs now is what a rollback
// returns to.
func unfinishedRecord(ctx context.Context, file, dir, service, installDir, live string) (bundleRecord, bool) {
	raw, at := release.InterruptedRollbackBundle(installDir)
	if raw == nil {
		raw, _ = os.ReadFile(file)                  //nolint:gosec // G304: the record file update.sh names.
		if info, err := os.Stat(file); err == nil { //nolint:gosec // G703: the record file update.sh names.
			at = info.ModTime()
		}
	}
	r, err := parseBundleRecord(raw)
	if err != nil || live == "" || (r.Live != "" && r.Live != live) {
		return r, false
	}
	if abs, err := filepath.Abs(dir); err != nil || abs != r.loaded() {
		return r, false
	}
	if r.Kind == bundleGit {
		head, _, err := headOf(ctx, r.Dir)
		if err != nil || !slices.Contains([]string{r.Commit, r.LeftAt, r.Moving}, head) || (head != r.Commit && !movedByFleet(ctx, r.Dir)) {
			return r, false
		}
	}
	return r, !mayBeReadySince(service, at)
}

// movedByFleet: the last move of the checkout is one of fleet's, not a person's
// pull of the same commit. Read from the file: `git rev-list` does not print
// what an entry says, and hostgit runs no `git log`.
func movedByFleet(ctx context.Context, dir string) bool {
	path, err := gitIn(ctx, dir, "rev-parse", "--git-path", "logs/HEAD")
	if err != nil {
		return false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the reflog of the checkout the service loads.
	entries := strings.Split(strings.TrimSpace(string(raw)), "\n")
	_, action, _ := strings.Cut(entries[len(entries)-1], "\t")
	return err == nil && strings.HasPrefix(action, hostgit.ReflogAction)
}

// mayBeReadySince: the service became ready (Type=notify) after at, on the
// bundle as it is, or nobody can say: there is no systemd unit.
func mayBeReadySince(service string, at time.Time) bool {
	entered, err := strconv.ParseInt(unitProperty(service, "ActiveEnterTimestampMonotonic"), 10, 64)
	var now unix.Timespec
	if err != nil || unix.ClockGettime(unix.CLOCK_MONOTONIC, &now) != nil {
		return true
	}
	if entered == 0 {
		return false // not once since the machine started
	}
	up := time.Duration(now.Nano()) - time.Duration(entered)*time.Microsecond
	return !time.Now().Add(-up).Before(at)
}

// liveDigest is the digest of the live binary, "" when there is none.
func liveDigest(installDir string) string {
	sum, err := release.FileSHA256(filepath.Join(installDir, "fleet"))
	if err != nil {
		return ""
	}
	return sum
}

// writeRecord replaces the record in one step: a run may be killed at any time.
func writeRecord(file string, r bundleRecord) error {
	b, err := r.encode()
	if err != nil {
		return err
	}
	return release.WriteFileDurably(file, b)
}
