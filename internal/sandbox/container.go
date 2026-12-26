package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// containerImpl is the production backend: rootless Podman container,
// --read-only rootfs, dropped caps, capped memory/cpu/pids. Both the
// bash tool and the run_python bridge run inside the container; the
// workspace root is bind-mounted in. Network egress is controlled by
// ContainerConfig.NoNetwork — lockdown turns set it (sealed namespace),
// non-lockdown turns leave it off so `pip install` / outbound HTTP work.
//
// Lifecycle: start one container in `podman run -d sleep infinity` mode;
// the bridge is launched lazily on the first runPython call via
// `podman exec -i`, and that exec session's stdin/stdout is held for
// subsequent runPython calls in the turn. bash calls use one-shot
// `podman exec` per invocation. Close kills the container, which reaps
// every exec'd process inside.
type containerImpl struct {
	cfg ContainerConfig

	// logCtx carries the session-level correlation (conversation, user,
	// task) of the context the sandbox was started under, for lines logged
	// where no request is in flight (teardown). Set once in start.
	logCtx context.Context

	// containerID is the random ULID-ish name we assigned at start.
	// Using a name (not the SHA) keeps `podman ps` readable.
	//
	// Guarded by idMu, NOT c.mu: c.mu is held for the entire duration of a
	// run_python cell, so a concurrent runBash/fileop reading the id under
	// c.mu would stall behind the cell (the same reason killContainerNow
	// takes the id as a parameter). close() clears the id under idMu;
	// cross-goroutine readers snapshot it via currentContainerID and treat
	// "" as "already torn down". start() writes it before any concurrent
	// use is possible, but takes idMu anyway to keep the invariant simple.
	idMu        sync.Mutex
	containerID string

	// bridge state — lazily initialized on first runPython call.
	mu               sync.Mutex
	bridgeCmd        *exec.Cmd
	bridgeStdin      io.WriteCloser
	bridgeStdout     *bufio.Reader
	bridgeStderrLog  *logging.StderrLogger // the bridge's stderr as log records; Closed after Wait
	bridgeStderr     *syncBuffer           // captured `podman exec` stderr — used to surface the real reason on broken-pipe write failures
	bridgeStarted    bool
	bridgeScriptPath string // host-side temp file (bind-mounted into container)

	// Resource-telemetry collector (#263). statsCancel stops the polling
	// goroutine; statsDone is closed once it has published its rollup to
	// /metrics. All read-only sampling — never affects isolation. nil when
	// collection is disabled.
	statsCancel context.CancelFunc
	statsDone   chan struct{}

	// execPoisoned latches when a cancelled/timed-out bash invocation's
	// in-container process tree could NOT be proved dead (#796). A poisoned
	// container refuses further work (Sandbox gates on it) and is retired by
	// its owner — close() podman-kills the container, which is the one
	// guaranteed way to stop whatever is still running inside.
	execPoisoned atomic.Bool
}

// syncBuffer is a goroutine-safe wrapper around bytes.Buffer. We need
// it because `podman exec`'s stderr is read in the background and the
// runPython path reads the captured bytes when surfacing an error —
// without the lock, that's a data race the race detector trips on.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) Snapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// DefaultMemoryLimit is the per-container --memory limit when the operator sets
// none (FLEET_SANDBOX_MEMORY). Exported so the persistent-session cap budgets
// host RAM against the limit containers really get.
const DefaultMemoryLimit = "512m"

// ContainerConfig configures one Sandbox container. Most fields have
// sensible defaults; only Image and WorkspaceHostDir are required.
type ContainerConfig struct {
	// Image is the container image reference, e.g.
	// "elcanotek/chat-sandbox:v1" or "localhost/chat-sandbox:dev".
	Image string

	// WorkspaceHostDir is the host path to the workspace ROOT (e.g.
	// /opt/chat/workspace). It is bind-mounted at the SAME absolute
	// path inside the container so absolute paths mean the same thing
	// on both sides — that's what lets MCP-returned paths (host-side
	// subprocesses) resolve cleanly inside bash and run_python without
	// a translation layer. Per-conversation subdirs are addressed via
	// WorkingDir / WorkspaceDir on individual calls.
	WorkspaceHostDir string

	// BridgeScript is the contents of python_bridge.py (embedded in the
	// Go binary). Written to a host temp file at sandbox start and
	// bind-mounted read-only at /opt/bridge/bridge.py.
	BridgeScript []byte

	// BridgeDir is the host directory where the bridge script tempfile
	// lives before being bind-mounted into the container. Defaults to
	// os.TempDir(). Override to escape systemd's PrivateTmp= namespace
	// (the rootless-podman OCI helpers can leave the unit's mount
	// namespace and lose visibility of the unit's private /tmp).
	BridgeDir string

	// PodmanBinary overrides the executable used (default "podman").
	PodmanBinary string

	// MemoryLimit defaults to DefaultMemoryLimit if empty.
	MemoryLimit string

	// CPULimit defaults to "1.0" if empty.
	CPULimit string

	// PidsLimit defaults to 128 if zero.
	PidsLimit int

	// DiskLimitGB caps the container's writable disk usage, in GiB. Without it,
	// an agent (`dd if=/dev/zero of=big`, or a runaway log) can fill the host
	// disk and crash the whole box. 0 → default (5); a NEGATIVE value disables
	// the quota (not recommended on production hosts). FLEET_SANDBOX_DISK_GB.
	//
	// Always applied as `--ulimit fsize=N*GiB`, which caps the size of any
	// SINGLE file anywhere the container can write — including the
	// bind-mounted workspace, the only persistent writable surface under the
	// --read-only rootfs. On a quota-capable storage driver (see
	// StorageOptSupported) `--storage-opt size=Ng` is added on top, hard-capping
	// TOTAL bytes in the writable LAYER.
	//
	// HONEST LIMIT: total WORKSPACE bytes are not bounded by either flag —
	// storage-opt quotas do not apply to bind mounts, and RLIMIT_FSIZE is
	// per-file. Many files each under the cap still fill the disk. Bounding the
	// total would need a dedicated quota'd volume per sandbox, which fleet does
	// not do.
	DiskLimitGB int

	// StorageOptSupported is set by the Pool from a one-time boot probe
	// (ProbeStorageOptSupport): true when `podman run --storage-opt size` works
	// on this host's storage driver + backing filesystem. It decides whether
	// start() ADDS the writable-layer quota on top of the always-applied
	// per-file ulimit — it is not a choice between the two. A zero value
	// (false) is safe: the per-file cap, the one that reaches the workspace,
	// applies either way.
	StorageOptSupported bool

	// Runtime overrides the default OCI runtime, emitted verbatim as
	// `podman run --runtime=<value>`. Empty means Podman's configured default
	// (crun/runc) — a shared-kernel rootless container. Hypervisor-isolated
	// values ("kata" for Kata Containers, "krun" for libkrun) make this whole
	// container a dedicated KVM VM; "runsc" selects gVisor. The friendly name
	// "libkrun" is normalized to "krun" upstream (see NormalizeRuntime), and
	// kata/krun are fail-closed preflighted at boot (PreflightRuntime). When
	// Runtime == "kata" the memory ceiling is raised by the guest overhead
	// (applyKataMemoryOverhead).
	Runtime string

	// NoNetwork forces `--network=none` so the container gets a private,
	// otherwise-empty network namespace: the only device is the kernel's
	// loopback (lo — usable for container-local sockets). There is no other
	// interface, no route, and no resolver (podman writes no
	// /etc/resolv.conf), so nothing inside can reach the host, the LAN, or
	// the internet.
	// Used by the lockdown path (TakeContainer) where the security model
	// requires that an LLM-driven prompt injection cannot exfiltrate to
	// an external host. Non-lockdown chats default to false (slirp4netns,
	// outbound network on) so `pip install` and `curl` work in routine
	// data-analysis flows. The host-side MCP servers and the model
	// provider always have full network access — this flag only governs
	// what happens *inside* bash/run_python.
	NoNetwork bool

	// ProxyURL, when set (and NoNetwork is false), puts the container in
	// "allowlisted" egress mode (#211): it runs on slirp4netns with
	// host-loopback enabled and HTTPS_PROXY/HTTP_PROXY pointed at this URL — the
	// host-side EgressProxy that permits only allowlisted domains. The URL embeds
	// a per-turn token as basic-auth userinfo (see EgressProxy.ProxyURLForToken).
	// This is a BEST-EFFORT control over proxy-honoring clients, NOT a hard jail —
	// lockdown (NoNetwork) remains the hard seal. NoNetwork takes precedence (an
	// empty netns has no route to the proxy). Empty = open or lockdown per
	// NoNetwork. See docs/adr/0012-sandbox-egress-allowlist.md.
	ProxyURL string

	// ReadOnlyMounts are absolute host directories that should appear
	// inside the container at the SAME absolute path, read-only.
	//
	// Used for the agent's supporting docs (personas/, protocols/,
	// system_prompts/). chat-server's tools/workspace.go drops symlinks
	// into the per-conversation workspace pointing at the host paths of
	// these dirs. Without this same-path remount, those symlinks dangle
	// inside the container and `cat personas/assistant.yaml` from bash
	// (or `open(...)` from run_python) fails — even though the *host*
	// view via view_file works fine.
	//
	// Empty / nonexistent paths are silently skipped — operators running
	// without supporting docs (e.g. FLEET_MOCK_MODE=1 tests) shouldn't
	// have to populate this list.
	ReadOnlyMounts []string

	// WholeRootReadOnly lists directories strictly inside WorkspaceHostDir
	// that a sandbox mounting the WHOLE root gets read-only, over its
	// read-write root mount (#1897). It holds the per-job scheduled
	// workspaces tree (tasks/): a scoped scheduled sandbox mounts only
	// tasks/<lineage>, and if a chat or worktree sandbox could still rename
	// or replace that directory, it could swap another job's directory in
	// between the scope check and the mount — on kubernetes nothing after
	// the kubelet's subPath resolution could tell. Read-only here, nobody
	// but the host (and each job's own scoped sandbox, inside its own
	// directory) can change anything under tasks/. Ignored by a scoped
	// sandbox and by one whose WorkspaceHostDir no longer contains the entry
	// (a persistent conversation sandbox), so it never widens what those see.
	WholeRootReadOnly []string

	// WholeRootGitDirs lists the directories directly inside WorkspaceHostDir
	// that the host's worktree code and the sweep act on: the root repository's
	// .git and the per-run worktree directory (.fleet-worktrees). The pool
	// sets it at boot, and only when the root's .git is a real directory then
	// (agent.buildSandboxPool). A sandbox mounting the WHOLE root gets each one
	// as its own read-only bind mount, so it can neither change their contents
	// nor rename, replace or remove the directories. Like WholeRootReadOnly it
	// is ignored by a scoped sandbox and by one whose WorkspaceHostDir no
	// longer contains the entry. An entry that is not a real directory when a
	// sandbox starts (removed on the host since boot) gets no mount.
	WholeRootGitDirs []string

	// Worktree, set only by Pool.TakeWorktree, is the worktree run this
	// sandbox serves. On top of the read-only WholeRootGitDirs it gets, as
	// their own writable bind mounts, exactly what its in-sandbox git writes:
	// its checkout (Worktree.Path, under .fleet-worktrees), its record
	// (Worktree.AdminDir, under .git/worktrees — index, HEAD, its reflog), and
	// the repository's object store, refs, reflogs and Git LFS store
	// (.git/objects, .git/refs, .git/logs, .git/lfs: git-lfs in the image
	// downloads objects into .git/lfs). .git/objects/info (where alternates
	// live) is read-only again inside the object store. Everything else in .git —
	// config, hooks, info/, HEAD, packed-refs, commondir, the other worktrees'
	// records — stays read-only (gitDirMounts).
	Worktree *WorktreeMount

	// Scope, when non-nil, narrows what of WorkspaceHostDir this sandbox
	// mounts (#1897): Scope.Dir replaces the whole root as the read-write
	// workspace mount and the working directory, and the read-only set is
	// adjusted per the scope. nil keeps the whole-root mount. Set only by
	// Pool.TakeScoped, which validates every path against the root first;
	// see WorkspaceScope.
	Scope *WorkspaceScope

	// StartTimeout caps how long we wait for `podman run` to return a
	// container ID. Defaults to 30s.
	StartTimeout time.Duration

	// StatsInterval is the cadence at which per-task resource telemetry
	// (#263) samples `podman stats` for this container. Zero defers to
	// FLEET_SANDBOX_STATS_INTERVAL_SECONDS (default 10s, floor 5s); a
	// negative value disables collection. Sampling is read-only and never
	// touches the container's isolation or limits.
	StatsInterval time.Duration

	// cgroupParentFn overrides resolveDelegatedCgroupParent in package unit
	// tests so arg-assembly tests are deterministic regardless of the runner's
	// own /proc/self/cgroup.
	cgroupParentFn func() string
}

// WorkspaceScope narrows a sandbox's view of the workspace root to one
// directory inside it (#1897). Without a scope every sandbox bind-mounts the
// whole root read-write, so bash and run_python can list and read every other
// conversation's and every other scheduled job's directory — the file tools
// are confined by the fileop anchor, the shells are not. A scoped sandbox
// mounts:
//
//   - Dir, read-write, as the working directory: the only part of the
//     workspace root the sandbox can write;
//   - ReadOnlyMounts minus Withhold: the supporting docs and the read-only
//     trees nested in the root (the shared file library, the staged skills);
//   - ReadOnly: further directories inside the root this sandbox may read,
//     narrower than a withheld tree (one scheduled occurrence's own
//     mcp-runs/task-<id>, instead of every occurrence's).
//
// Nothing else under the root exists inside the container, so `ls ..` from
// Dir shows only the mount points above.
type WorkspaceScope struct {
	// Dir is the scoped read-write workspace: an existing directory strictly
	// inside the workspace root.
	Dir string
	// ReadOnly lists extra directories strictly inside the workspace root to
	// mount read-only. A missing one is skipped.
	ReadOnly []string
	// Withhold lists entries of the pool's ReadOnlyMounts this sandbox must
	// not get (the whole mcp-runs/ tree, which holds every occurrence's
	// ledger and staged inputs).
	Withhold []string
}

// workspaceMounts is the backend-shared mount plan for the workspace: the one
// read-write directory (the root, or the scope's Dir) and the read-only set.
// The podman argument list, the kubernetes pod spec and the fileop anchor all
// read it, so what a sandbox can reach and what its file tools trust cannot
// drift apart.
//
// The read-only set includes WholeRootGitDirs for every whole-root sandbox
// but a worktree run's, whether or not they exist right now, so the fileop
// anchor treats them as read-only regardless; the backends mount only the
// ones that exist (gitDirMounts), each skipping them in its read-only loop. A
// worktree run's file tools work inside its checkout, a writable mount nested
// in .fleet-worktrees, so its anchors leave the git directories to the mounts
// themselves.
func (cfg ContainerConfig) workspaceMounts() (rw string, ro []string) {
	if cfg.Scope == nil {
		ro = make([]string, 0, len(cfg.ReadOnlyMounts)+len(cfg.WholeRootReadOnly)+len(cfg.WholeRootGitDirs))
		ro = append(ro, cfg.ReadOnlyMounts...)
		for _, dir := range cfg.WholeRootReadOnly {
			if dir != "" && strictlyWithin(cfg.WorkspaceHostDir, dir) {
				ro = append(ro, dir)
			}
		}
		if cfg.Worktree == nil {
			ro = append(ro, cfg.wholeRootGitDirs()...)
		}
		return cfg.WorkspaceHostDir, ro
	}
	withheld := make(map[string]bool, len(cfg.Scope.Withhold))
	for _, w := range cfg.Scope.Withhold {
		if w != "" {
			withheld[filepath.Clean(w)] = true
		}
	}
	ro = make([]string, 0, len(cfg.ReadOnlyMounts)+len(cfg.Scope.ReadOnly))
	for _, dir := range cfg.ReadOnlyMounts {
		// A read-only mount at or above the scoped directory would re-expose
		// its siblings (or shadow the writable workspace): never mount one.
		if dir == "" || withheld[filepath.Clean(dir)] ||
			filepath.Clean(dir) == filepath.Clean(cfg.Scope.Dir) || strictlyWithin(dir, cfg.Scope.Dir) {
			continue
		}
		ro = append(ro, dir)
	}
	ro = append(ro, cfg.Scope.ReadOnly...)
	return cfg.Scope.Dir, ro
}

// wholeRootGitDirs is WholeRootGitDirs restricted to the entries strictly
// inside the mounted root: empty for a scoped sandbox (whose plan never
// reaches this) and for one whose WorkspaceHostDir no longer contains them.
func (cfg ContainerConfig) wholeRootGitDirs() []string {
	var out []string
	for _, dir := range cfg.WholeRootGitDirs {
		if dir != "" && strictlyWithin(cfg.WorkspaceHostDir, dir) {
			out = append(out, filepath.Clean(dir))
		}
	}
	return out
}

// WorktreeMount is a worktree run's checkout and its record in the root
// repository, as Pool.TakeWorktree mounts them.
type WorktreeMount struct {
	// Path is the checkout: <root>/.fleet-worktrees/<name>.
	Path string
	// AdminDir is the repository's record of it: <root>/.git/worktrees/<id>.
	AdminDir string
}

// gitDirMount is one bind mount of the root repository's directories.
type gitDirMount struct {
	path     string
	readOnly bool
}

// gitDirMounts returns the bind mounts of the root repository's directories
// this sandbox gets, parents before children: WholeRootGitDirs read-only and,
// for a worktree run, the writable parts listed on ContainerConfig.Worktree
// with .git/objects/info read-only inside them. Each one is mounted only if it
// is a real directory beneath the root right now (walked without following a
// symlink). The pool records WholeRootGitDirs at boot, before any sandbox
// exists, and every whole-root sandbox started since has them as mount
// points it cannot replace, so the directory checked here is the one
// mounted; an entry removed or replaced on the host since boot is skipped
// rather than followed.
func (cfg ContainerConfig) gitDirMounts() []gitDirMount {
	if cfg.Scope != nil {
		return nil
	}
	var planned []gitDirMount
	gitDir, worktreesDir := "", ""
	for _, dir := range cfg.wholeRootGitDirs() {
		planned = append(planned, gitDirMount{path: dir, readOnly: true})
		switch filepath.Base(dir) {
		case ".git":
			gitDir = dir
		case ".fleet-worktrees":
			worktreesDir = dir
		}
	}
	if wt := cfg.Worktree; wt != nil && gitDir != "" && worktreesDir != "" {
		for _, sub := range []string{"objects", "refs", "logs", "lfs"} {
			planned = append(planned, gitDirMount{path: filepath.Join(gitDir, sub)})
		}
		if isDirectChild(filepath.Join(gitDir, "worktrees"), wt.AdminDir) {
			planned = append(planned, gitDirMount{path: filepath.Clean(wt.AdminDir)})
		}
		if isDirectChild(worktreesDir, wt.Path) {
			planned = append(planned, gitDirMount{path: filepath.Clean(wt.Path)})
		}
		planned = append(planned, gitDirMount{path: filepath.Join(gitDir, "objects", "info"), readOnly: true})
	}
	var out []gitDirMount
	for _, m := range planned {
		if _, err := pinNoSymlinks(cfg.WorkspaceHostDir, m.path); err != nil {
			continue
		}
		out = append(out, m)
	}
	// Parents before children, so every nested mount lands on top of the one
	// it overrides, whatever order a runtime applies them in.
	slices.SortStableFunc(out, func(a, b gitDirMount) int {
		return strings.Count(a.path, string(filepath.Separator)) - strings.Count(b.path, string(filepath.Separator))
	})
	return out
}

// isDirectChild reports, lexically, whether path is exactly one component
// below parent.
func isDirectChild(parent, path string) bool {
	if parent == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(path))
	return err == nil && rel != "." && filepath.IsLocal(rel) && !strings.Contains(rel, string(filepath.Separator))
}

// isWholeRootGitDir reports whether dir is one of WholeRootGitDirs, which the
// backends mount from gitDirMounts rather than from the read-only loop.
func (cfg ContainerConfig) isWholeRootGitDir(dir string) bool {
	return slices.Contains(cfg.wholeRootGitDirs(), filepath.Clean(dir))
}

// strictlyWithin reports, lexically, whether path lies strictly beneath root.
func strictlyWithin(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// NewContainer starts a fresh sandbox container and returns a Sandbox
// handle wrapping it. The container is detached; its bridge is NOT yet
// running — it lazy-starts on the first RunPython call.
//
// On error the container is best-effort cleaned up.
func NewContainer(ctx context.Context, cfg ContainerConfig) (*Sandbox, error) {
	if cfg.Image == "" {
		return nil, fmt.Errorf("sandbox: ContainerConfig.Image required")
	}
	if cfg.WorkspaceHostDir == "" {
		return nil, fmt.Errorf("sandbox: ContainerConfig.WorkspaceHostDir required")
	}
	if cfg.BridgeScript == nil {
		return nil, fmt.Errorf("sandbox: ContainerConfig.BridgeScript required")
	}
	defaulted := applyContainerDefaults(cfg)
	// Kata VMs carry a guest-kernel + VMM memory baseline; bump the --memory
	// ceiling so the operator's limit still reflects usable guest RAM (#217).
	// Done here, after defaults and any per-task ResourceOverride, so the bump
	// stacks on the final limit. Fails closed on an unparseable limit rather
	// than shipping a guest that may be too small to boot.
	if err := applyKataMemoryOverhead(ctx, &defaulted); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	c := &containerImpl{cfg: defaulted}
	if err := c.start(ctx); err != nil {
		c.close()
		return nil, err
	}
	return &Sandbox{mode: ModeContainer, impl: c}, nil
}

func applyContainerDefaults(cfg ContainerConfig) ContainerConfig {
	if cfg.PodmanBinary == "" {
		cfg.PodmanBinary = "podman"
	}
	// Normalize the OCI runtime to the name podman understands ("libkrun" →
	// "krun") so the --runtime flag start() emits is always valid, even for a
	// direct NewContainer caller that didn't pre-normalize. The production path
	// already normalizes upstream; this is the idempotent backstop.
	if cfg.Runtime != "" {
		cfg.Runtime, _ = NormalizeRuntime(cfg.Runtime)
	}
	if cfg.MemoryLimit == "" {
		cfg.MemoryLimit = DefaultMemoryLimit
	}
	if cfg.CPULimit == "" {
		cfg.CPULimit = "1.0"
	}
	if cfg.PidsLimit == 0 {
		cfg.PidsLimit = 128
	}
	if cfg.DiskLimitGB == 0 {
		cfg.DiskLimitGB = defaultDiskLimitGB
	}
	if cfg.StartTimeout == 0 {
		cfg.StartTimeout = defaultContainerStartTimeout
	}
	return cfg
}

// defaultDiskLimitGB is the writable-disk quota applied when DiskLimitGB is
// unset (0). A negative DiskLimitGB disables the quota; this default keeps it ON
// so the host disk can't be exhausted by an unbounded sandbox write.
const defaultDiskLimitGB = 5

// effectiveDiskGB resolves a configured DiskLimitGB to the value start() will
// actually apply: 0 → the default; any other value (incl. negative = disabled)
// is returned unchanged. Lets the Pool log the right number before the
// per-container applyContainerDefaults runs.
func effectiveDiskGB(n int) int {
	if n == 0 {
		return defaultDiskLimitGB
	}
	return n
}

// diskQuotaArgs returns the `podman run` flags that cap the container's
// writable disk. The two mechanisms cover DIFFERENT surfaces and are therefore
// applied together, not either/or:
//
//   - `--ulimit fsize` (RLIMIT_FSIZE) is per-process and bounds the size of any
//     SINGLE file wherever it is written — including the bind-mounted
//     workspace. Always emitted.
//   - `--storage-opt size` hard-caps TOTAL bytes in the container's writable
//     LAYER, but only on a quota-capable storage driver, and it does not apply
//     to bind mounts. Added on top when the boot probe says it works.
//
// Applying only storage-opt (the original #216 behavior) left the workspace
// completely unbounded on exactly the hosts with the better storage driver:
// the container runs `--read-only` with size-bounded tmpfs, so the writable
// layer storage-opt caps is essentially unwritable, and the workspace bind
// mount — which is also the default workdir — was the one persistent writable
// surface with no cap at all. `dd if=/dev/zero of=big` in the default cwd
// filled the host disk, the precise scenario DiskLimitGB exists to prevent.
//
// Neither flag bounds TOTAL workspace bytes: many files each under the
// per-file cap still add up. That is a known limit of what podman can express
// for a bind mount, and DiskLimitGB's doc says so rather than implying a hard
// total. A non-positive limit disables the quota (returns nil).
func diskQuotaArgs(diskLimitGB int, storageOptSupported bool) []string {
	if diskLimitGB <= 0 {
		return nil
	}
	// RLIMIT_FSIZE is in bytes; N GiB = N << 30.
	args := []string{fmt.Sprintf("--ulimit=fsize=%d", int64(diskLimitGB)<<30)}
	if storageOptSupported {
		args = append(args, fmt.Sprintf("--storage-opt=size=%dg", diskLimitGB))
	}
	return args
}

// defaultContainerStartTimeout is exposed so callers (Pool.newSandbox,
// Pool.TakeContainer) can compute their outer context timeout against
// the same number NewContainer applies internally — otherwise an
// unset StartTimeout means the outer context is `0 + 5s = 5s` and
// cancels the inner before the first-run idmapped-layer chown
// finishes (which takes ~12s on a freshly-pulled image).
// FLEET_SANDBOX_START_TIMEOUT_SECONDS overrides it (#1358) — the escape
// hatch for boxes where even prepared starts exceed 30s; the boot-time
// keep-id pre-warm (prewarm.go) is what keeps the default sufficient
// after a sandbox image update.
const defaultContainerStartTimeout = 30 * time.Second

// keepIDUserns is THE idmap every fleet sandbox runs under, and the cache key
// half of podman's one-time id-remapped layer copy (image × idmap): the boot
// pre-warm (prewarm.go) and the test warm-up (main_test.go) must prime with
// exactly this string or they prime the wrong cache entry (#1358).
const keepIDUserns = "--userns=keep-id:uid=1000,gid=1000"

// resolveStartTimeout returns the StartTimeout NewContainer will apply
// internally given the supplied config — i.e. the caller's value if
// non-zero, else the package default. Pool's outer context timeout
// derives from this so cold-start container creation isn't cancelled
// from above before the inner timeout has a chance to expire.
func resolveStartTimeout(cfg ContainerConfig) time.Duration {
	if cfg.StartTimeout > 0 {
		return cfg.StartTimeout
	}
	return defaultContainerStartTimeout
}

// Network modes (#211) — the operator-selected default egress posture for a
// sandbox, resolved from FLEET_DEFAULT_NETWORK_MODE. These name the THREE
// postures; the per-container mechanics are (NoNetwork, ProxyURL) — see
// networkArgs.
const (
	// NetworkModeOpen is the historical non-lockdown default: full rootless
	// slirp4netns egress (outbound only).
	NetworkModeOpen = "open"
	// NetworkModeAllowlisted routes a networked sandbox's HTTP(S) clients through
	// the host EgressProxy, limiting egress to allowlisted domains (best-effort;
	// see EgressProxy / ADR-0012).
	NetworkModeAllowlisted = "allowlisted"
	// NetworkModeLockdown is a fleet-wide egress kill-switch: every sandbox is
	// sealed (--network=none) regardless of a task's AllowNetwork opt-in.
	NetworkModeLockdown = "lockdown"
)

// networkArgs returns the podman network (and, for allowlisted mode, proxy
// --env) arguments for a container's network posture. It is a pure function so
// the three modes are unit-testable and cannot drift:
//
//   - lockdown   (noNetwork)            → --network=none (sealed netns: lo only, no route — the hard seal)
//   - allowlisted (proxyURL set)        → slirp4netns + host-loopback + HTTP(S)_PROXY
//     pointed at the host EgressProxy (best-effort; see EgressProxy / ADR-0012).
//     This is the one posture that REQUIRES the slirp4netns helper to be
//     installed — PreflightAllowlistedNetwork fails boot closed if it is not.
//   - open       (neither)              → no --network flag, i.e. podman's own
//     rootless default (pasta on >= 5.0, slirp4netns before it), outbound only
//
// noNetwork takes precedence: an empty network namespace has no route to the
// proxy, so a lockdown turn is never put in allowlisted mode.
func networkArgs(noNetwork bool, proxyURL string) []string {
	switch {
	case noNetwork:
		return []string{"--network=none"}
	case proxyURL != "":
		// allow_host_loopback lets the container reach the host-bound proxy at
		// slirpHostGateway. NO_PROXY keeps loopback + the proxy host itself direct
		// so the proxy connection isn't recursively proxied. Both upper- and
		// lower-case env names are set because tools disagree on which they read.
		noProxy := "localhost,127.0.0.1," + slirpHostGateway
		return []string{
			"--network=slirp4netns:allow_host_loopback=true",
			"--env", "HTTPS_PROXY=" + proxyURL,
			"--env", "HTTP_PROXY=" + proxyURL,
			"--env", "https_proxy=" + proxyURL,
			"--env", "http_proxy=" + proxyURL,
			"--env", "NO_PROXY=" + noProxy,
			"--env", "no_proxy=" + noProxy,
		}
	default:
		return nil
	}
}

// sandboxCacheDir is the sandbox user's cache directory, a writable scratch
// mount on both backends.
const sandboxCacheDir = "/home/sandbox/.cache"

// bridgeScriptTempPattern is the os.CreateTemp pattern for the bridge-script
// temp file written into BridgeDir at container start. Also a filepath.Match
// glob: PruneOrphanedBridgeFiles keys on it to sweep files a crash orphaned
// (close() removes the file on the graceful path only) — keep the two uses in
// lockstep.
const bridgeScriptTempPattern = "chat-sandbox-bridge-*.py"

func (c *containerImpl) start(ctx context.Context) error {
	c.logCtx = sessionContext(ctx)
	// Write the bridge script to a host temp file so we can bind-mount
	// it into the container. We bind-mount the file (not a directory)
	// so the rest of /opt inside the container stays untouched.
	//
	// BridgeDir defaults to os.TempDir(); production overrides it to a
	// path under WorkspaceHostDir's parent (e.g. /opt/chat/data) so
	// the file remains visible regardless of unit-level PrivateTmp= or
	// rootless-podman OCI helper reparenting.
	bridgeDir := c.cfg.BridgeDir
	if bridgeDir != "" {
		if err := os.MkdirAll(bridgeDir, 0o755); err != nil { //nolint:gosec // bridge dir must be readable by the rootless-podman user
			return fmt.Errorf("ensure bridge dir: %w", err)
		}
	}
	scriptF, err := os.CreateTemp(bridgeDir, bridgeScriptTempPattern)
	if err != nil {
		return fmt.Errorf("temp bridge file: %w", err)
	}
	if _, err := scriptF.Write(c.cfg.BridgeScript); err != nil {
		_ = scriptF.Close()
		_ = os.Remove(scriptF.Name())
		return fmt.Errorf("write bridge: %w", err)
	}
	if err := scriptF.Close(); err != nil {
		_ = os.Remove(scriptF.Name())
		return fmt.Errorf("close bridge: %w", err)
	}
	// Make the file world-readable so the unprivileged user inside the
	// container can read it through the bind mount. The temp file is in
	// /tmp; the contents are not secret (it's the embedded bridge that
	// already ships in our Go binary).
	if err := os.Chmod(scriptF.Name(), 0o644); err != nil { //nolint:gosec // script is non-secret embedded code, must be world-readable for the container user
		_ = os.Remove(scriptF.Name())
		return fmt.Errorf("chmod bridge: %w", err)
	}
	c.bridgeScriptPath = scriptF.Name()
	// The workspace mount plan: the whole root, or a scoped sandbox's own
	// directory (#1897). See WorkspaceScope.
	workspaceRW, workspaceRO := c.cfg.workspaceMounts()

	// Resolve the seccomp profile passed to `podman run` (#219). The bundled
	// default is a curated default-deny allowlist that adds syscall filtering on
	// top of --cap-drop=ALL + no-new-privileges; FLEET_SANDBOX_SECCOMP_PROFILE
	// can point at a custom profile or "none" to disable it for debugging. The
	// runtime reads the file only at container-create time, so it's safe to
	// remove once `podman run` returns — hence the defer here rather than
	// tracking it for the container's lifetime like the bridge script.
	// On any error after this point, NewContainer calls close(), which removes
	// the bridge script (tracked via c.bridgeScriptPath); the seccomp temp file
	// is cleaned up by the deferred seccompCleanup below.
	seccompArg, seccompCleanup, err := resolveSeccompArg(ctx, bridgeDir)
	if err != nil {
		return fmt.Errorf("seccomp profile: %w", err)
	}
	defer seccompCleanup()

	name := generateContainerName()
	c.idMu.Lock()
	c.containerID = name
	c.idMu.Unlock()

	args := []string{
		"run",
		"--detach",
		"--rm",
		// --init runs a tiny init (catatonit/tini) as PID 1 that reaps zombie
		// processes. Matters for persistent REPL mode (#213): a kernel orphaned
		// by a SIGKILLed bridge is reaped-by-SIGKILL on the next bridge start, and
		// --init then reaps the resulting zombie so a long conversation can't leak
		// PID slots toward --pids-limit. Harmless in per-turn mode.
		"--init",
		"--name", name,
		// Ownership label for the boot-time orphan sweep: it lets
		// PruneOrphanedContainers tell a crashed prior run's leftovers apart
		// from the LIVE containers of another fleet instance sharing the same
		// podman user (which the shared name prefix alone cannot). See prune.go.
		"--label", instanceLabelKey + "=" + thisInstanceLabel,
		// Hardening defaults: --read-only rootfs, no caps,
		// no-new-privileges. The workspace bind below is the only
		// persistent writable surface; tmpfs covers IPython /
		// matplotlib / /tmp scratch. Network egress is controlled
		// separately (NoNetwork) — lockdown turns seal it off, normal
		// turns leave the rootless slirp4netns default in place so
		// `pip install` + outbound HTTP work in routine analysis flows.
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		// Seccomp syscall filter (#219): defense-in-depth beyond the capability
		// drops above. The bundled default-deny allowlist blocks kernel attack
		// surface (ptrace, perf_event_open, keyctl, userfaultfd, io_uring, bpf,
		// personality) that --cap-drop=ALL alone does not filter, while still
		// permitting everything bash/python/file-IO/MCP tools need. Resolved
		// above from FLEET_SANDBOX_SECCOMP_PROFILE (default = bundled profile,
		// "none" = unconfined for debugging, or a custom path). See seccomp.go.
		"--security-opt", "seccomp=" + seccompArg,
		// Map the container's running user (uid 1000 / sandbox, set by
		// the image's USER directive) to the HOST chat user. Without
		// this, rootless podman maps host-chat to container-root and
		// the in-container sandbox uid 1000 falls into the subuid range
		// (~100999 on host). Files in the bind-mounted workspace,
		// created by host-chat, then appear as root:root inside the
		// container — and the sandbox user can neither chdir into the
		// per-conversation workspace nor write `marker.txt` next to a
		// host-MCP-downloaded attachment. Lockdown chats hit this on
		// every turn (see TakeContainer in pool.go); non-lockdown
		// Before the host fallback was removed, non-lockdown chats could hide
		// this because they used the host fixture instead.
		//
		// keep-id:uid=N,gid=N tells podman: inside the container, the
		// host user appears at uid=N. Picking N=1000 lines up with the
		// image's `USER sandbox` so the running user owns the
		// bind-mounted workspace from both sides — host-chat to its
		// host filesystem, container-sandbox to its container view —
		// and 0o755 dirs work without `:U` (which chowns the host side
		// to a subuid the chat user can't write to next turn).
		keepIDUserns,
		fmt.Sprintf("--memory=%s", c.cfg.MemoryLimit),
		// --memory-swap == --memory disables the swap escape: without it a
		// process on a swap-enabled host can exceed the RSS cap via swap.
		fmt.Sprintf("--memory-swap=%s", c.cfg.MemoryLimit),
		fmt.Sprintf("--cpus=%s", c.cfg.CPULimit),
		fmt.Sprintf("--pids-limit=%d", c.cfg.PidsLimit),
		// Tmpfs for the directories Python / IPython / matplotlib
		// expect to write to. Without these, kernel start fails or
		// degrades silently on a --read-only rootfs. Each is owned by
		// container root, and podman gives it the mode of the image
		// directory under it: 1777 for a path the image lacks (.config),
		// but 0755 for one it has, which the sandbox user cannot write.
		//
		// .cache therefore sets its mode. Without it fontconfig printed
		// "No writable cache directories" into the stderr the model reads
		// on every WeasyPrint render. The container has one user, so
		// 1777 (as on /tmp) opens it to nobody else. XDG_CACHE_HOME names
		// the same directory for tools that look there first; on its own
		// it does not make the directory writable.
		//
		// .config covers matplotlib's default MPLCONFIGDIR
		// (~/.config/matplotlib). Without it, the first plt.savefig in
		// every turn prints a noisy "mkdir failed: read-only file
		// system" warning and falls back to /tmp/matplotlib-XXXX —
		// works, but the warning leaks into stderr the model sees and
		// the pre-warmed font cache from the image build is bypassed.
		"--tmpfs=/tmp:rw,size=128m",
		"--tmpfs=/home/sandbox/.ipython:rw,size=32m",
		"--tmpfs=" + sandboxCacheDir + ":rw,size=32m,mode=1777",
		"--env=XDG_CACHE_HOME=" + sandboxCacheDir,
		"--tmpfs=/home/sandbox/.config:rw,size=8m",
		// Workspace root — readable + writable, the only persistent
		// writable surface. Mounted at the SAME absolute path inside the
		// container as on the host so an absolute path means the same
		// thing on both sides — that's what keeps MCP-returned paths
		// (host-side subprocesses) usable inside bash/run_python (per-
		// turn container) without a translation layer. Without same-
		// path mounting, the LLM gets handed `/opt/chat/workspace/<id>`
		// by the email MCP and then `pd.read_csv` of that path fails
		// because the container only mounts the workspace at /workspace.
		//
		// `:z` (lowercase) — SHARED SELinux label. Every container in the
		// warm pool bind-mounts the same workspace root; each one isolates
		// to its own per-conversation subdir but the ROOT is shared. With
		// `:Z` (private per-container), the warm pool's second `Pool.fill`
		// races the first: podman relabels the dir with a new MCS for B,
		// container A — already warm and waiting to be Take()'d — now has
		// the wrong MCS and bash/run_python inside it hit "Permission
		// denied" on the dir it's chdir'd to, and writes return "Read-only
		// file system". At the time, lockdown's TakeContainer always
		// cold-started, so its container always had the matching MCS —
		// which is why the bug only surfaced in non-lockdown chats whose
		// turn drew a stale warm container. (Fleet-wide lockdown takes now
		// claim warm containers too, #1291 — safe precisely because `:z`
		// gives every container the same shared label.) Same fix as the
		// supporting-doc mounts below.
		//
		// A scoped sandbox (#1897) mounts only its own directory here, at its
		// own same path, so no other conversation's or job's directory exists
		// inside the container at all.
		fmt.Sprintf("--volume=%s:%s:rw,z", workspaceRW, workspaceRW),
		// Bridge script — read-only bind of the host temp file.
		fmt.Sprintf("--volume=%s:/opt/bridge/bridge.py:ro,Z", c.bridgeScriptPath),
		fmt.Sprintf("--workdir=%s", workspaceRW),
	}
	// Disk quota (#216): without it an agent can fill the host disk and crash
	// the box. ulimit fsize (per-file, reaches the workspace bind mount) is
	// always applied; storage-opt (total writable-LAYER cap) is added on top
	// where the driver supports it. See diskQuotaArgs for why both.
	args = append(args, diskQuotaArgs(c.cfg.DiskLimitGB, c.cfg.StorageOptSupported)...)
	// Sibling cgroup parent under DelegateSubgroup=supervisor (see
	// cgroup_parent.go): places each container in its own leaf cgroup beneath
	// the delegated unit so cgroup v2 enforces --memory / --cpus / --pids-limit.
	resolveCgroupParent := c.cfg.cgroupParentFn
	if resolveCgroupParent == nil {
		resolveCgroupParent = resolveDelegatedCgroupParent
	}
	if cgParent := resolveCgroupParent(); cgParent != "" {
		args = append(args, fmt.Sprintf("--cgroup-parent=%s", cgParent))
	}
	// Supporting-doc bind mounts — same-path so the personas/protocols/
	// system_prompts symlinks tools/workspace.go drops into the per-
	// conversation workspace resolve inside the container too. Read-only:
	// the agent should never write to these from a turn. See the field's
	// doc on ReadOnlyMounts for the lockdown bug this closes.
	for _, dir := range workspaceRO {
		if dir == "" || c.cfg.isWholeRootGitDir(dir) {
			continue
		}
		if _, err := os.Stat(dir); err != nil {
			// Skip silently — operators in dev/test setups may not
			// have every supporting-doc dir provisioned. The agent
			// still handles "personas/foo.yaml" via view_file (host
			// path resolution), so a missing mount degrades the
			// in-container bash/python view but doesn't break the
			// turn.
			continue
		}
		// `:z` (lowercase) — shared SELinux label. Each container in the
		// warm pool plus every lockdown turn bind-mounts the same host
		// dirs read-only, so concurrent `:Z` (private per-container)
		// relabels race on the same path: the loser's container ends up
		// with an MCS that no longer matches the dir and `cat
		// personas/foo.yaml` fails inside it. Shared label is also what
		// podman docs explicitly recommend for read-only volumes.
		args = append(args, fmt.Sprintf("--volume=%s:%s:ro,z", dir, dir))
	}
	// The root repository's .git and .fleet-worktrees, each its own read-only
	// bind mount, plus a worktree run's writable parts nested in them (see
	// ContainerConfig.WholeRootGitDirs and Worktree): mount points in every
	// whole-root sandbox, so none can swap a directory host-side code acts on.
	for _, m := range c.cfg.gitDirMounts() {
		mode := "rw"
		if m.readOnly {
			mode = "ro"
		}
		args = append(args, fmt.Sprintf("--volume=%s:%s:%s,z", m.path, m.path, mode))
	}
	args = append(args, networkArgs(c.cfg.NoNetwork, c.cfg.ProxyURL)...)
	if c.cfg.Runtime != "" {
		args = append(args, fmt.Sprintf("--runtime=%s", c.cfg.Runtime))
	}
	args = append(args, c.cfg.Image)
	// PID 1 inside the container: a do-nothing process so the
	// namespace stays alive. We exec into it for actual work.
	args = append(args, "sleep", "infinity")

	startCtx, cancel := context.WithTimeout(ctx, c.cfg.StartTimeout)
	defer cancel()
	cmd := exec.CommandContext(startCtx, c.cfg.PodmanBinary, c.podmanArgs(args)...) //nolint:gosec // podman binary + args are operator-configured, not user input
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// A start-timeout expiry SIGKILLs podman, which surfaces as the bare
		// "signal: killed" with empty stderr — an error that reads like a podman
		// regression and cost real diagnosis time (#1358). Name the actual
		// cause and the likeliest trigger: the first keep-id start of a NEW
		// sandbox image builds a one-time id-remapped copy of every layer,
		// which can take minutes on slow I/O (WSL2 especially).
		if errors.Is(startCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("podman run: sandbox start exceeded the %s start timeout (FLEET_SANDBOX_START_TIMEOUT_SECONDS; default %s): %w — "+
				"the first start after a sandbox image update builds a one-time id-remapped copy of every image layer, which can take minutes on slow disks; "+
				"the boot pre-warm normally pays that cost up front, so either wait for it or raise the timeout (stderr: %s)",
				c.cfg.StartTimeout, defaultContainerStartTimeout, err, bytes.TrimSpace(stderr.Bytes()))
		}
		return fmt.Errorf("podman run: %w (stderr: %s)", err, bytes.TrimSpace(stderr.Bytes()))
	}
	// The collector outlives start; it keeps start's correlation, not its
	// cancellation.
	c.startStatsCollector(context.WithoutCancel(ctx))
	return nil
}

// startStatsCollector launches the read-only resource-telemetry poller (#263)
// for this container, if collection is enabled. The goroutine runs for the
// container's lifetime and is cancelled in close(), which then reads the rollup
// out of the done channel. A disabled interval (negative env / negative config)
// spawns nothing, so there is no goroutine to leak and no `podman stats` cost.
//
// This is OBSERVABILITY only: it samples `podman stats` and records peaks; it
// never alters the container's caps or isolation.
func (c *containerImpl) startStatsCollector(ctx context.Context) {
	interval := c.cfg.StatsInterval
	if interval == 0 {
		interval = resolveStatsInterval(envreg.Get("FLEET_SANDBOX_STATS_INTERVAL_SECONDS"))
	}
	if interval <= 0 {
		// Collection disabled (operator opt-out) — no goroutine, no rollup.
		return
	}
	containerID := c.currentContainerID()
	podman := c.cfg.PodmanBinary
	// NoNetwork containers have an empty namespace; their net counters are
	// meaningless, so we tell the collector not to surface Net* fields.
	netReported := !c.cfg.NoNetwork
	statsCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	c.statsCancel = cancel
	c.statsDone = done
	onBreach := func(usedBytes, limitBytes uint64) {
		// memBreached only crosses once, so this fires at most once per
		// container — no log spam. The warning surfaces in the journal so an
		// operator can see a turn brushing its --memory cap.
		logMemoryBreach(ctx, containerID, usedBytes, limitBytes)
	}
	safe.Go("sandbox.stats.collect", func() {
		defer close(done)
		summary := collectStats(statsCtx, podman, containerID, interval, netReported, onBreach)
		if summary.Samples > 0 {
			// Publish the run's peaks to /metrics (#263). Last-write-wins
			// gauges, no per-task label — see metrics.RecordSandboxResourceUsage.
			metrics.RecordSandboxResourceUsage(
				summary.CPUPercentPeak,
				summary.MemUsageBytesPeak,
				summary.MemLimitBytes,
				summary.BlockInputBytes,
				summary.BlockOutputBytes,
				summary.PidsPeak,
				summary.NetReported,
				summary.NetInputBytes,
				summary.NetOutputBytes,
			)
		}
	})
}

// podmanArgs prepends the global flags every podman invocation needs.
//
// --cgroup-manager=cgroupfs: write cgroups directly to cgroupfs instead
// of asking the user systemd manager (at /run/user/$UID) to create a
// transient scope. chat-server runs as a system unit (User=chat under
// system.slice/chat-server.service) so its process tree lives in
// system.slice. Rootless podman's default systemd cgroup driver places
// container scopes under user-987.slice/user@987.service/user.slice/,
// a different cgroup subtree. Migrating a container's init pid across
// that LCA boundary requires write access on the common ancestor cgroup
// (effectively /), which the chat user does NOT have, and crun fails
// with `write to .../cgroup.procs: Permission denied: OCI permission
// denied` on every podman exec — i.e. every bash invocation and every
// run_python bridge call. The cgroupfs driver places the container
// cgroup under the unit's OWN delegated subtree (Delegate=yes), where
// the chat user can write.
//
// The flag has to go on every invocation: `podman exec` doesn't inherit
// the cgroup driver chosen at `podman run` time — it re-resolves from
// the global default (which on a stock Fedora install is "systemd").
func (c *containerImpl) podmanArgs(rest []string) []string {
	// No manual capacity arithmetic (len(rest)+1 trips CodeQL's
	// allocation-size-overflow check); append sizes the backing array itself.
	var out []string
	// --cgroup-manager=cgroupfs is needed on Linux where chat-server runs as a
	// systemd unit (system.slice) but rootless podman defaults to the systemd
	// cgroup driver, causing cgroup migration permission errors on every exec.
	// On macOS (Podman Machine) the flag doesn't exist — skip it.
	if runtime.GOOS == "linux" {
		out = append(out, "--cgroup-manager=cgroupfs")
	}
	return append(out, rest...)
}

// statsDrainTimeout bounds how long close() waits for the telemetry poller to
// publish its rollup. Generously larger than statsPollWaitDelay so the normal
// path always completes; the point is that teardown can never be blocked
// indefinitely by a telemetry goroutine.
const statsDrainTimeout = 5 * time.Second

// execReapTimeout bounds the synchronous container-kill on a cancelled/timed-out
// bash call (#796). A daemon too wedged to answer in this window still leaves the
// sandbox poisoned, so it is retired regardless.
const execReapTimeout = 10 * time.Second

// bridgeReapTimeout bounds how long terminateBridgeLocked waits for the
// SIGKILLed bridge exec client to be reaped. The wait runs under c.mu, so an
// unbounded one lets a single wedged client block every bash/python/fileop on
// the container; past the bound the state is cleared anyway and the abandoned
// Wait finishes on its own (the exec's WaitDelay force-closes its pipes).
const bridgeReapTimeout = 5 * time.Second

func (c *containerImpl) runBash(ctx context.Context, req BashRequest) (BashResult, error) {
	// Snapshot the container id up front: close() concurrently clears the
	// field, and an unsynchronized read is a data race. The snapshot also
	// pins one consistent id for the exec AND the cancellation kill below.
	containerID := c.currentContainerID()
	if containerID == "" {
		return BashResult{}, fmt.Errorf("run bash: %w", ErrClosed)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{"exec"}
	if req.WorkingDir != "" {
		args = append(args, "--workdir", req.WorkingDir)
	}
	args = append(args, containerID, "bash", "-c", req.Command)

	cmd := exec.CommandContext(cmdCtx, c.cfg.PodmanBinary, c.podmanArgs(args)...) //nolint:gosec // bash command runs inside an isolated rootless container by design
	// Without WaitDelay, cmd.Run blocks until the stdout/stderr pipes
	// close — a background grandchild holding them open would hang the
	// agent past its own timeout.
	cmd.WaitDelay = BashWaitDelay

	// Capture stdout/stderr separately, bounded so runaway output can't
	// exhaust memory before the truncation logic runs.
	stdoutBuf := &cappedBuffer{cap: BashOutputCaptureCap}
	stderrBuf := &cappedBuffer{cap: BashOutputCaptureCap}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	execErr := cmd.Run()

	stdoutBytes, stdoutDiscarded := stdoutBuf.snapshot()
	stderrBytes, stderrDiscarded := stderrBuf.snapshot()
	res := BashResult{
		Stdout:          stdoutBytes,
		Stderr:          stderrBytes,
		StdoutDiscarded: stdoutDiscarded,
		StderrDiscarded: stderrDiscarded,
	}
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	} else {
		res.ExitCode = -1
	}
	if cmdCtx.Err() != nil {
		// Cancellation/timeout kills only the podman exec CLIENT; the shell
		// and its descendants keep running inside the container (#796). The
		// ONLY way to guarantee every straggler dies — a backgrounded
		// grandchild, a `setsid` daemon that left the process group, a child
		// that ignores SIGTERM — is to tear down the container's PID
		// namespace: podman kill signals init, the kernel reaps the whole
		// namespace. So we kill the container synchronously here (marker can
		// no longer be written) AND poison the sandbox so the pool never
		// lends this now-dead container to another turn. This is the issue's
		// "poison and retire the entire sandbox" default, chosen over
		// per-process targeting precisely because targeting cannot catch a
		// process that escaped the group.
		res.TimedOut = errors.Is(cmdCtx.Err(), context.DeadlineExceeded)
		res.Cancelled = !res.TimedOut
		// Pass the containerID captured for this call — killContainerNow must
		// NOT re-acquire c.mu, which a concurrent long run_python cell holds
		// for its whole duration; blocking the kill behind it would re-open
		// the #796 window (the straggler runs while we wait for the lock).
		c.execPoisoned.Store(true)
		res.CleanupConfirmed = c.killContainerNow(containerID)
		res.SandboxRetired = true
		return res, nil
	}
	if execErr != nil && cmd.ProcessState == nil {
		return res, fmt.Errorf("podman exec: %w", execErr)
	}
	return res, nil
}

// killContainerNow SIGKILLs the whole container synchronously on a cancelled or
// timed-out bash call (#796), destroying its PID namespace and with it every
// process the call spawned — including ones that escaped the process group. It
// runs on a fresh context because the caller's is already cancelled, and takes
// containerID as a parameter so it never touches c.mu — a concurrent
// run_python cell holds that mutex for its whole runtime, and blocking the kill
// behind it would leave the straggler running. Reports whether the kill was
// confirmed; either way the caller poisons the sandbox so close()/retirement
// removes the container even if this best-effort kill did not land. Idempotent
// with close()'s own kill (a second kill of a gone container is harmless).
func (c *containerImpl) killContainerNow(containerID string) bool {
	if containerID == "" {
		return true // already torn down by close()
	}
	killCtx, cancel := context.WithTimeout(context.Background(), execReapTimeout)
	defer cancel()
	args := c.podmanArgs([]string{"kill", "--signal", "KILL", containerID})
	out, err := exec.CommandContext(killCtx, c.cfg.PodmanBinary, args...).CombinedOutput() //nolint:gosec // containerID is our generated name, not user input
	if err != nil {
		// An "already gone" error means every process in it is dead — cleanup
		// is effectively confirmed. Any other error (daemon wedged, timeout)
		// leaves cleanup unconfirmed; the poison + retirement below is the
		// backstop.
		if containerAlreadyGone(string(out)) {
			return true
		}
		logging.From(killCtx).Warn("sandbox: cancelled-exec container kill unconfirmed", "container_id", containerID, "err", err, "output", fmt.Sprintf("%.200s", string(out)))
		return false
	}
	return true
}

// containerAlreadyGone reports whether a failed `podman kill`'s output means
// the container is already dead or removed — the routine teardown race (#796
// kill or natural exit beat us to it; --rm removal may still be in flight),
// not a leak. The "can only kill running containers" form is podman's state
// error for a container that has exited but is not yet removed; it names the
// state, and only the DEAD states qualify — a paused container's processes
// are frozen, not gone, so it must keep counting as unconfirmed.
func containerAlreadyGone(out string) bool {
	low := strings.ToLower(out)
	if strings.Contains(low, "no such container") || strings.Contains(low, "not running") || strings.Contains(low, "no container") {
		return true
	}
	// podman 5.x: `Error: can only kill running containers. <id> is in state
	// exited: container state improper` (verified verbatim on podman 5.8.2).
	return strings.Contains(low, "can only kill running containers") &&
		(strings.Contains(low, "in state exited") || strings.Contains(low, "in state stopped"))
}

// currentContainerID snapshots the container id under idMu. close() clears
// the field concurrently, so cross-goroutine readers must go through here and
// treat "" as "already torn down". Deliberately NOT c.mu: that mutex is held
// for the entire duration of a run_python cell, and a bash/fileop call must
// not stall behind it just to read the id.
func (c *containerImpl) currentContainerID() string {
	c.idMu.Lock()
	defer c.idMu.Unlock()
	return c.containerID
}

// poisoned reports whether a cancelled/timed-out invocation retired this
// sandbox (#796); a poisoned container has been killed and must not be reused.
func (c *containerImpl) poisoned() bool {
	return c.execPoisoned.Load()
}

// reapDetachedScript kills every process in the container's PID namespace except
// the ones a persistent container needs to outlive a turn:
//
//   - PID 1, which is podman's --init (catatonit), NOT the container command;
//   - the container command itself (`sleep infinity`), PID 1's original child.
//     catatonit exits when that child does, taking the whole container down with
//     exit 137, so killing it here would end every persistent container at the
//     first turn release;
//   - the root Python bridge and its kernel, which hold the conversation's
//     run_python state;
//   - this script.
//
// The container command is identified as the OLDEST direct child of PID 1 (start
// time from /proc/<pid>/stat field 22; the lower pid breaks a same-tick tie),
// never by its command line: a stray that daemonized is reparented to PID 1 too,
// and model code can name itself "sleep infinity", but it cannot have started
// before the process whose container it runs in.
//
// stat's second field (comm) is chosen by the process and may hold spaces and
// parentheses, so the fields are split after the LAST ')'.
const reapDetachedScript = `import os, signal
self_pid = os.getpid()
bridge_pid = None
main_pid = None
main_key = None
kernel_pids = set()
proc_info = {}
for entry in os.listdir('/proc'):
    if not entry.isdigit():
        continue
    pid = int(entry)
    if pid in (1, self_pid):
        continue
    try:
        with open(f'/proc/{pid}/stat', 'rb') as f:
            stat = f.read()
        fields = stat[stat.rindex(b')') + 1:].split()
        ppid, started = int(fields[1]), int(fields[19])
        with open(f'/proc/{pid}/cmdline', 'rb') as f:
            cmd = f.read()
    except Exception:
        continue
    proc_info[pid] = (ppid, cmd)
    if ppid == 1 and (main_key is None or (started, pid) < main_key):
        main_key, main_pid = (started, pid), pid
    if b'/opt/bridge/bridge.py' in cmd and bridge_pid is None:
        bridge_pid = pid
if bridge_pid is not None:
    for pid, (ppid, cmd) in proc_info.items():
        if ppid == bridge_pid and b'ipykernel_launcher' in cmd:
            kernel_pids.add(pid)
keep = {1, self_pid, main_pid, bridge_pid} | kernel_pids
for pid in proc_info:
    if pid in keep:
        continue
    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
`

// reapDetachedProcesses runs reapDetachedScript when a persistent turn releases
// its borrow. If the reap fails or cannot be confirmed, it poisons and kills the
// container so no detached background process can survive across turns.
func (c *containerImpl) reapDetachedProcesses() bool {
	containerID := c.currentContainerID()
	if containerID == "" {
		return false
	}
	reapCtx, cancel := context.WithTimeout(context.Background(), execReapTimeout)
	defer cancel()
	args := c.podmanArgs([]string{"exec", containerID, "python3", "-c", reapDetachedScript})
	out, err := exec.CommandContext(reapCtx, c.cfg.PodmanBinary, args...).CombinedOutput() //nolint:gosec // fixed podman binary + generated containerID + constant script
	if err != nil {
		if containerAlreadyGone(string(out)) {
			return false
		}
		logging.From(reapCtx).Warn("sandbox: persistent turn-release process reap failed; retiring container", "container_id", containerID, "err", err, "output", fmt.Sprintf("%.200s", string(out)))
		c.execPoisoned.Store(true)
		c.killContainerNow(containerID)
		return false
	}
	return true
}

// fileOpTimeout bounds a single sandboxed file operation (#784). Generous
// enough for a 10 MB view read, short enough that a wedged container surfaces
// an error instead of hanging the turn.
const fileOpTimeout = 60 * time.Second

// maxFileOpTimeout caps FileOpRequest.Timeout.
const maxFileOpTimeout = 10 * time.Minute

// timeout is the op's time limit: fileOpTimeout unless the request asks for
// more, up to maxFileOpTimeout.
func (req FileOpRequest) timeout() time.Duration {
	return min(max(req.Timeout, fileOpTimeout), maxFileOpTimeout)
}

// runFileOp executes one file operation INSIDE the container via a one-shot
// `podman exec -i python3 -c <fileops.py>` (#784), so read/write/edit inherit
// the container's runtime, seccomp, caps, cgroups, disk/PID limits, and network
// posture exactly like bash/run_python. It does not use the run_python bridge
// (no kernel boot, no c.mu serialization, works in lockdown).
func (c *containerImpl) runFileOp(ctx context.Context, req FileOpRequest) (FileOpResult, error) {
	anchor, readOnly, err := c.fileOpAnchor(req.Root)
	if err != nil {
		return FileOpResult{}, err
	}
	if readOnly && !req.Op.IsReadOnly() {
		return FileOpResult{}, fmt.Errorf("fileop write requested beneath a read-only mount: %w", ErrFileOpUnsafePath)
	}
	if !readOnly && !req.rootBound {
		return FileOpResult{}, fmt.Errorf("writable fileop root was not bound before the turn: %w", ErrFileOpUnsafePath)
	}
	return c.executeFileOp(ctx, req, anchor)
}

func (c *containerImpl) bindFileOpRoot(ctx context.Context, root string) (FileOpRootIdentity, error) {
	anchor, readOnly, err := c.fileOpAnchor(root)
	if err != nil {
		return FileOpRootIdentity{}, err
	}
	if readOnly {
		return FileOpRootIdentity{}, fmt.Errorf("cannot bind a read-only mount as the writable fileop root: %w", ErrFileOpUnsafePath)
	}
	res, err := c.executeFileOp(ctx, FileOpRequest{
		Op: fileOpBindRoot, Path: root, Root: root,
	}, anchor)
	if err != nil {
		return FileOpRootIdentity{}, err
	}
	return res.rootIdentity, nil
}

func (c *containerImpl) executeFileOp(ctx context.Context, req FileOpRequest, anchor string) (FileOpResult, error) {
	// Same snapshot discipline as runBash: close() clears the id field
	// concurrently, so read it once under idMu and fail closed when the
	// container is already torn down.
	containerID := c.currentContainerID()
	if containerID == "" {
		return FileOpResult{}, fmt.Errorf("fileop %s: %w", req.Op, ErrClosed)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, req.timeout())
	defer cancel()

	reqJSON, err := encodeFileOpWire(req, anchor)
	if err != nil {
		return FileOpResult{}, err
	}

	// -I (isolated mode) and a root working directory: the helper must not
	// import a module the model planted in the workspace (a shadow hashlib.py
	// or json.py beside the cwd), nor honor PYTHON* variables from the
	// container environment. Fleet re-verifies what matters host-side anyway
	// (ADR-0088); this keeps the helper's own guards honest.
	args := c.podmanArgs([]string{"exec", "-i", "--workdir", "/", containerID, "python3", "-I", "-c", string(fileOpsScript)})
	cmd := exec.CommandContext(cmdCtx, c.cfg.PodmanBinary, args...) //nolint:gosec // fixed embedded script; container is our isolated sandbox
	cmd.Stdin = bytes.NewReader(reqJSON)
	cmd.WaitDelay = BashWaitDelay
	stdout := newFileOpSink(req)
	defer stdout.discard()
	stderr := &cappedBuffer{cap: 4096}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		if cmdCtx.Err() != nil {
			// CommandContext only kills the host-side podman client. Exactly like
			// bash (#796), the helper may still be alive inside the persistent
			// container and could complete a rename after the turn stopped. Tear
			// down the PID namespace synchronously and poison the handle so the
			// pool retires it before another turn can borrow it.
			c.execPoisoned.Store(true)
			_ = c.killContainerNow(containerID)
			return FileOpResult{}, fmt.Errorf("fileop %s interrupted (%w); sandbox retired: %w", req.Op, cmdCtx.Err(), ErrPoisoned)
		}
		return FileOpResult{}, fmt.Errorf("fileop %s exec: %w%s", req.Op, err, stderrSuffix(stderr))
	}
	out, err := stdout.output(req.Op)
	if err != nil {
		return FileOpResult{}, err
	}
	return decodeFileOpOutput(req, out)
}

// stderrSuffix renders captured helper stderr the way stderrOf renders an
// ExitError's, for callers that collect stderr themselves.
func stderrSuffix(buf *cappedBuffer) string {
	captured := stderrText(buf)
	if captured == "" {
		return ""
	}
	return " (" + summarizeBytes([]byte(captured), 200) + ")"
}

// stderrText is the captured stderr as a string.
func stderrText(buf *cappedBuffer) string {
	captured, _ := buf.snapshot()
	return string(captured)
}

// fileOpAnchor returns the most specific trusted bind mount containing root.
// The helper opens this mount with O_NOFOLLOW, then walks Root and Path beneath
// it using directory descriptors. A model-controlled Root can therefore never
// turn the shared workspace mount into authority over a sibling conversation.
func (c *containerImpl) fileOpAnchor(root string) (anchor string, readOnly bool, err error) {
	rw, ro := c.cfg.workspaceMounts()
	return fileOpAnchorFor(rw, ro, root)
}

// fileOpAnchorFor is the backend-shared anchor resolution (see fileOpAnchor's
// doc): the kubernetes backend applies the identical policy over its own
// mount set, so anchor semantics cannot drift between backends.
func fileOpAnchorFor(workspaceDir string, readOnlyMounts []string, root string) (anchor string, readOnly bool, err error) {
	type mount struct {
		path     string
		readOnly bool
	}
	candidates := make([]mount, 0, len(readOnlyMounts)+1)
	candidates = append(candidates, mount{path: workspaceDir})
	for _, path := range readOnlyMounts {
		candidates = append(candidates, mount{path: path, readOnly: true})
	}
	best := ""
	for _, candidate := range candidates {
		if candidate.path == "" {
			continue
		}
		abs, absErr := filepath.Abs(candidate.path)
		if absErr != nil {
			continue
		}
		inside, withinErr := pathWithin(abs, root)
		if withinErr == nil && inside && len(abs) > len(best) {
			best = filepath.Clean(abs)
			readOnly = candidate.readOnly
		}
	}
	if best == "" {
		return "", false, fmt.Errorf("fileop root is not inside a sandbox bind mount: %w", ErrFileOpUnsafePath)
	}
	return best, readOnly, nil
}

// stderrOf appends a captured stderr tail from an *exec.ExitError, if any.
func stderrOf(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return " (" + summarizeBytes(ee.Stderr, 200) + ")"
	}
	return ""
}

func summarizeBytes(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func (c *containerImpl) runPython(ctx context.Context, req PythonRequest) (PythonResult, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if err := c.ensureBridge(ctx); err != nil {
		return PythonResult{}, fmt.Errorf("start python bridge in container: %w", err)
	}

	wireReq := bridgeRequest{
		Code:           req.Code,
		ReturnVars:     req.ReturnVars,
		TimeoutSeconds: int(timeout.Seconds()),
		WorkspaceDir:   req.WorkspaceDir,
		ResetKernel:    req.ResetKernel,
	}
	reqBytes, err := json.Marshal(wireReq)
	if err != nil {
		return PythonResult{}, fmt.Errorf("marshal bridge request: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Re-validate under the lock: ensureBridge released c.mu before this
	// re-acquire, and a concurrent close() nils the bridge fields in that
	// window — writing to a nil bridgeStdin would panic (typed-nil interface
	// Write), and this path is not under a safe.Go recover, so the panic
	// would take down the whole single-host process. Fail closed instead.
	if c.bridgeStdin == nil || c.bridgeStdout == nil {
		return PythonResult{}, fmt.Errorf("send bridge request: %w", ErrClosed)
	}
	// The bridge's stderr during this request is this request's; cleared
	// at its end.
	c.bridgeStderrLog.Attribute(ctx)
	defer func() { c.bridgeStderrLog.ClearAttribution() }()

	if _, err := fmt.Fprintf(c.bridgeStdin, "%s\n", reqBytes); err != nil {
		// A failed write means the exec client is gone (EPIPE) yet
		// ensureBridge would still judge the session healthy — ProcessState
		// is nil until the child is Wait()ed — wedging every later
		// run_python in the turn. Reap and reset so the next call starts
		// fresh; the container is intact, so no poison.
		c.terminateBridgeLocked(ctx)
		return PythonResult{}, fmt.Errorf("send bridge request: %w%s", err, c.bridgeStderrSuffix())
	}

	type readResult struct {
		data      []byte
		discarded int64
		err       error
	}
	ch := make(chan readResult, 1)
	// Snapshot the reader under c.mu (held for this whole body) BEFORE
	// launching the goroutine: the cancel/timeout arms below call
	// terminateBridgeLocked, which nils c.bridgeStdout, so re-reading the
	// FIELD inside the goroutine is a data race — and in the
	// ctx-already-cancelled ordering the goroutine can observe nil and
	// panic (#583). The goroutine owns this snapshot; a fresh bridge gets
	// a fresh reader via ensureBridge.
	stdout := c.bridgeStdout
	go func() {
		// Belt-and-braces: a panic in a bare goroutine would kill the whole
		// single-host process. Surface it as a read error instead (ch is
		// buffered, and the normal send cannot have happened if ReadBytes
		// panicked, so this send never blocks).
		defer safe.RecoverContext(ctx, "sandbox.container.bridge_read", func(any) {
			ch <- readResult{err: fmt.Errorf("bridge reader panicked")}
		})
		// Capped read (mirrors the bash path's BashOutputCaptureCap): the
		// response line is otherwise buffered whole into host memory, and the
		// bridge's `vars` field has no size bound of its own.
		data, discarded, err := readCappedLine(stdout, bridgeResponseCaptureCap)
		ch <- readResult{data: data, discarded: discarded, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		// Cancellation reaches only the host side; the kernel keeps executing
		// the cell inside the container — exactly the bash/fileop straggler
		// problem (#796). Killing the bridge exec client alone leaves that
		// cell free to finish a side effect (a delayed file write, a network
		// call), so tear down the container's PID namespace synchronously and
		// poison the sandbox before reporting the cancel. currentContainerID
		// takes only idMu, and killContainerNow deliberately takes no lock at
		// all, so neither can deadlock against the c.mu we hold here.
		c.execPoisoned.Store(true)
		_ = c.killContainerNow(c.currentContainerID())
		// Also reap the host-side exec client and clear the bridge state
		// (mirrors hostImpl.readLocked): the orphaned reader goroutine above
		// still owns c.bridgeStdout and the session's response stream can no
		// longer be trusted.
		c.terminateBridgeLocked(ctx)
		return PythonResult{}, fmt.Errorf("python execution cancelled (%w); sandbox retired: %w", ctx.Err(), ErrPoisoned)
	case <-timer.C:
		// Same containment as the cancel arm: the timed-out cell is still
		// running in the container until the PID namespace goes away.
		c.execPoisoned.Store(true)
		_ = c.killContainerNow(c.currentContainerID())
		c.terminateBridgeLocked(ctx)
		return PythonResult{}, fmt.Errorf("python execution timed out after %v; sandbox retired: %w", timeout, ErrPoisoned)
	case r := <-ch:
		if r.err != nil {
			// The session is dead (EOF/broken pipe from the exec client) but
			// ensureBridge's health check cannot see that: ProcessState stays
			// nil until someone Wait()s the child. Without a reset here every
			// later run_python in the turn would write into the same corpse
			// and fail — reap it and clear the state so the next call boots a
			// fresh bridge. The container itself is intact: no poison.
			c.terminateBridgeLocked(ctx)
			return PythonResult{}, fmt.Errorf("bridge closed unexpectedly: %w%s", r.err, c.bridgeStderrSuffix())
		}
		if r.discarded > 0 {
			// The response overran the cap, so its JSON cannot be parsed — but
			// the reader drained to the newline, the stream is still framed,
			// and the kernel is healthy: fail only this call, keep the
			// session. No poison, no reset (mirrors bash truncation, which is
			// not fatal to the sandbox).
			return PythonResult{}, fmt.Errorf("bridge response exceeded %d bytes (%d bytes discarded) and was dropped — return large results by writing them to a workspace file instead", bridgeResponseCaptureCap, r.discarded)
		}
		return parseBridgeResponse(ctx, r.data)
	}
}

// terminateBridgeLocked kills the bridge exec session and clears the
// bridge state so the next ensureBridge starts fresh. Called when the
// session's response stream can no longer be trusted: after a cancel/timeout
// (where a reader goroutine still holds bridgeStdout), after a bridge
// write/read error, and from close(). Caller must hold c.mu.
//
// SIGKILLing the host-side `podman exec` client does not run the bridge's
// in-process cleanup() (which would SIGTERM the kernel's process group), so the
// kernel can be left orphaned inside the container. On the cancel/timeout arms
// that's moot — runPython kills the whole container and poisons the sandbox
// first (#796), so nothing survives. On the write/read-error reset paths the
// container stays alive, and the orphan is reaped by the NEXT bridge start
// (reap_stale_kernels in python_bridge.py SIGKILLs leftover ipykernel
// processes), and --init reaps the resulting zombie. A reset therefore
// restarts the kernel and loses prior in-conversation state — surfaced in the
// run_python tool description.
// ctx is the request's when a run_python request tears the bridge down, else
// the sandbox's session context (logContext): the reap warning carries it.
func (c *containerImpl) terminateBridgeLocked(ctx context.Context) {
	if cmd := c.bridgeCmd; cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		// Brief grace period; force-kill if still alive.
		done := make(chan struct{})
		stderrLog := c.bridgeStderrLog
		go func() {
			_ = cmd.Wait()
			// Wait joined the stderr copier: flush its last partial line
			// (also when the wait below is abandoned and finishes later).
			if stderrLog != nil {
				_ = stderrLog.Close()
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(200 * time.Millisecond):
			_ = cmd.Process.Kill()
			// The post-kill wait is BOUNDED: this runs under c.mu, and a Wait
			// that never returns (a client wedged in uninterruptible sleep, or
			// a pre-WaitDelay exec whose pipes are held open) would otherwise
			// block every other operation on this container forever. Past the
			// bound the wait goroutine is abandoned; the exec's WaitDelay
			// force-closes the pipes so it still finishes on its own once the
			// process exits.
			select {
			case <-done:
			case <-time.After(bridgeReapTimeout):
				logging.From(ctx).Warn("sandbox: bridge exec client did not reap in time after SIGKILL; abandoning the wait and clearing the bridge state", "timeout", bridgeReapTimeout)
			}
		}
	}
	if c.bridgeStdin != nil {
		_ = c.bridgeStdin.Close()
	}
	c.bridgeCmd = nil
	c.bridgeStderrLog = nil
	c.bridgeStdin = nil
	c.bridgeStdout = nil
	c.bridgeStarted = false
}

// bridgeStderrSuffix returns " (bridge stderr: ...)" when the captured
// stderr buffer has content, or "" otherwise. Suffix form so callers
// can append unconditionally with %s. Trims whitespace so we don't pad
// the error with the trailing newlines podman/crun emit.
func (c *containerImpl) bridgeStderrSuffix() string {
	if c.bridgeStderr == nil {
		return ""
	}
	stderr := strings.TrimSpace(c.bridgeStderr.Snapshot())
	if stderr == "" {
		return ""
	}
	const maxLen = 1024
	if len(stderr) > maxLen {
		stderr = stderr[len(stderr)-maxLen:]
	}
	return " (bridge stderr: " + stderr + ")"
}

// ensureBridge starts the bridge exec session under c.mu when it is not
// already running and healthy. There is no post-start settle delay: a request
// written before the bridge reads stdin just sits in the exec client's pipe
// until it does, and the first ReadBytes waits for the reply either way.
func (c *containerImpl) ensureBridge(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.bridgeStarted && c.bridgeCmd != nil && c.bridgeCmd.ProcessState == nil {
		return nil
	}

	// Snapshot the id (close() clears the field concurrently under idMu) and
	// refuse to start a bridge in a container that is already torn down.
	containerID := c.currentContainerID()
	if containerID == "" {
		return fmt.Errorf("start bridge: %w", ErrClosed)
	}

	// `podman exec -i` keeps stdin open; the bridge reads JSON-per-line
	// from there and writes JSON-per-line to stdout. Tee stderr into
	// both the parent's stderr (so operators see it in the journal) and
	// a buffer (so the runPython path can include it when surfacing a
	// broken-pipe write failure — otherwise the error is opaque).
	args := []string{"exec", "-i", containerID, "python3", "/opt/bridge/bridge.py"}
	// The bridge is intentionally not bound to the caller's ctx: it outlives
	// any single request and is torn down in close() via podman kill.
	cmd := exec.Command(c.cfg.PodmanBinary, c.podmanArgs(args)...) //nolint:gosec,noctx // G204: fixed operator-configured podman binary + our own args (no shell). noctx: the bridge intentionally outlives any single request ctx and is torn down in close() via podman kill.
	// Without WaitDelay, terminateBridgeLocked's cmd.Wait() blocks until the
	// stdout/stderr pipes close — anything that inherited them (conmon, a
	// stray descendant of the exec client) keeps Wait blocked forever after
	// the client itself is dead, and terminateBridgeLocked runs under c.mu, so
	// every other operation on this container stalls behind it. Same hazard
	// BashWaitDelay exists for on the bash path.
	cmd.WaitDelay = BashWaitDelay
	stderrBuf := &syncBuffer{}
	stderrLog := bridgeStderrLogger(ctx)
	cmd.Stderr = io.MultiWriter(stderrLog, stderrBuf)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start bridge exec: %w", err)
	}
	c.bridgeCmd = cmd
	c.bridgeStderrLog = stderrLog
	c.bridgeStdin = stdin
	c.bridgeStdout = bufio.NewReader(stdout)
	c.bridgeStderr = stderrBuf
	c.bridgeStarted = true
	return nil
}

// logContext is the sandbox's session context (logCtx), for a line logged
// with no request in flight.
func (c *containerImpl) logContext() context.Context {
	if c.logCtx == nil {
		return context.Background()
	}
	return c.logCtx
}

func (c *containerImpl) close() {
	c.mu.Lock()
	// Tear the bridge down the same way a timeout/cancel does: signal the
	// `podman exec` client, Wait() it, and clear the fields. Merely closing
	// stdin and nil'ing bridgeCmd (the old behavior) never reaped the child —
	// every sandbox that ever ran Python leaked a zombie, its pipe FDs, and
	// the stderr-copier goroutine cmd.Start spawned for the MultiWriter.
	c.terminateBridgeLocked(c.logContext())
	c.bridgeStderr = nil
	scriptPath := c.bridgeScriptPath
	statsCancel := c.statsCancel
	statsDone := c.statsDone
	c.statsCancel = nil
	c.bridgeScriptPath = ""
	c.mu.Unlock()

	// Clear the id under its own lock (idMu, not c.mu — see the field doc) so
	// concurrent runBash/fileop snapshots observe the teardown and fail closed.
	c.idMu.Lock()
	containerID := c.containerID
	c.containerID = ""
	c.idMu.Unlock()

	// Stop the telemetry poller and let it publish its rollup before we tear the
	// container down. The poller blocks only on a ticker or a `podman stats` that
	// is itself WaitDelay-bounded (statsPollWaitDelay), so it normally returns in
	// microseconds and this adds no meaningful latency.
	//
	// The wait is nonetheless BOUNDED. It used to be a bare receive, which made
	// teardown hostage to a telemetry goroutine: anything that wedged the poller
	// stalled close() forever, and with it the turn's sandbox release and the pool
	// slot. Telemetry must never be able to do that, so past the bound we abandon
	// the rollup (losing at most one sandbox's resource summary) and proceed to
	// kill the container.
	if statsCancel != nil {
		statsCancel()
	}
	if statsDone != nil {
		select {
		case <-statsDone:
		case <-time.After(statsDrainTimeout):
			logging.From(c.logContext()).Warn("sandbox: telemetry poller did not stop in time; abandoning its resource rollup and tearing the container down anyway", "timeout", statsDrainTimeout)
		}
	}

	if containerID != "" {
		// Best-effort kill. --rm in `podman run` means the container is
		// removed automatically once the root process exits, so killing
		// is enough. A failure here can leak a running container until the
		// boot-time orphan sweep — say so instead of failing silently, but
		// stay quiet for the already-gone case (a #796 kill or natural exit
		// beat us to it), which is routine, not a leak.
		killCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stop := exec.CommandContext(killCtx, c.cfg.PodmanBinary, c.podmanArgs([]string{"kill", containerID})...) //nolint:gosec // containerID is our generated UUID, not user input
		if out, err := stop.CombinedOutput(); err != nil {
			if !containerAlreadyGone(string(out)) {
				logging.From(killCtx).Warn("sandbox: close-time container kill unconfirmed — the container may linger until the boot-time orphan prune", "container_id", containerID, "err", err, "output", fmt.Sprintf("%.200s", string(out)))
			}
		}
	}
	if scriptPath != "" {
		_ = os.Remove(scriptPath)
	}
}

// containerNamePrefix is the shared prefix for every sandbox container name. It
// is the handle the boot-time orphan sweep (PruneOrphanedContainers) filters on.
const containerNamePrefix = "chat-sandbox-"

// generateContainerName returns "chat-sandbox-<16 hex chars>". Random
// suffix avoids collisions when multiple sandboxes are spawned in
// parallel by the warm pool.
func generateContainerName() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return containerNamePrefix + hex.EncodeToString(b[:])
}
