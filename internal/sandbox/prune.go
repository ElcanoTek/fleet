package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ElcanoTek/fleet/internal/plural"
)

// instanceLabelKey is the podman label every sandbox container carries to
// record WHICH fleet process created it (set in start(), container.go). The
// value is thisInstanceLabel — "<pid>@<process start unix seconds>". The pid
// is the first thing PruneOrphanedContainers checks; the start time is then
// compared against the live process's actual /proc start time, so a pid that has
// merely been REUSED by an unrelated process cannot make a crashed run's
// container immortal (see labeledOwnerStillRunning). The pair also makes the
// label unique per process incarnation, which is what lets the sweep recognize
// its OWN containers and leave them alone.
const instanceLabelKey = "fleet.instance"

// thisInstanceLabel identifies the current fleet process for container
// ownership. Computed once at startup so every container this process creates
// carries the same value.
var thisInstanceLabel = fmt.Sprintf("%d@%d", os.Getpid(), time.Now().Unix())

// pidAlive reports whether pid belongs to a currently-running process.
// Signal 0 performs the existence check without delivering anything; EPERM
// still means "exists" (just owned by someone we can't signal). A package
// variable so the prune tests can substitute deterministic liveness.
var pidAlive = func(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// procUSERHZ is the unit /proc/<pid>/stat reports `starttime` in. Linux fixes
// USER_HZ at 100 for procfs reporting on every architecture, independently of
// the kernel's internal CONFIG_HZ, so this does not need sysconf (and therefore
// no cgo).
const procUSERHZ = 100

// pidStartedAtUnix returns the wall-clock second at which pid started, derived
// from /proc/<pid>/stat field 22 (start time in USER_HZ ticks since boot) plus
// /proc/stat's `btime` (boot time as a unix second). ok is false when either
// cannot be read or parsed — callers must treat that as "unknown", never as
// "mismatch". A package variable so tests can substitute deterministic values.
var pidStartedAtUnix = func(pid int) (int64, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	// The comm field is parenthesized and may itself contain spaces and
	// parens, so split AFTER its final ')'. starttime is overall field 22,
	// i.e. index 19 of what follows comm.
	commEnd := strings.LastIndexByte(string(raw), ')')
	if commEnd < 0 || commEnd+2 >= len(raw) {
		return 0, false
	}
	fields := strings.Fields(string(raw[commEnd+2:]))
	if len(fields) < 20 {
		return 0, false
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks < 0 {
		return 0, false
	}
	btime, ok := bootTimeUnix()
	if !ok {
		return 0, false
	}
	return btime + ticks/procUSERHZ, true
}

// bootTimeUnix reads the boot time from /proc/stat's `btime` line.
func bootTimeUnix() (int64, bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		rest, ok := strings.CutPrefix(line, "btime ")
		if !ok {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
		if err != nil {
			return 0, false
		}
		return v, true
	}
	return 0, false
}

// pidReuseTolerance bounds how much later than its label a live process may
// have started and still be believed to be the labeling process.
//
// thisInstanceLabel is stamped during package init, a hair AFTER exec, so the
// true owner's /proc start time is always <= its label. A process that merely
// INHERITED the pid started strictly later — after the previous owner died —
// so a generous window still separates them, while leaving no chance of
// mistaking a live sibling for a stale one.
const pidReuseTolerance = 120

// instanceLabelOwner parses an instance label value ("<pid>@<unix start>").
// startedAt is 0 when the label carries no parseable start half — older
// containers, or a truncated value — which callers must treat as "unverifiable"
// rather than "mismatched".
func instanceLabelOwner(label string) (pid int, startedAt int64, ok bool) {
	pidStr, startStr, found := strings.Cut(label, "@")
	if !found {
		return 0, 0, false
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		return 0, 0, false
	}
	startedAt, err = strconv.ParseInt(startStr, 10, 64)
	if err != nil || startedAt <= 0 {
		return pid, 0, true
	}
	return pid, startedAt, true
}

// labeledOwnerStillRunning reports whether the process named by an instance
// label is still the process that created the container.
//
// The pid alone is not enough, and relying on it was a real starvation bug: a
// crashed run's container is skipped forever once its pid is REUSED by any
// unrelated live process, so the orphan the sweep exists to reclaim becomes
// immortal. The label has always carried the owner's start time for exactly this
// purpose — prune.go's own comment said the start time "disambiguates pid reuse"
// — but nothing read it.
//
// Fails SAFE in both unknown directions: an unparseable start half, or a
// /proc read we cannot complete, means "assume still running". Leaking a
// container is recoverable; force-removing a live sibling's sandbox mid-turn is
// not.
func labeledOwnerStillRunning(pid int, labeledStart int64) bool {
	if !pidAlive(pid) {
		return false
	}
	if labeledStart <= 0 {
		return true // label predates start-time verification
	}
	actualStart, ok := pidStartedAtUnix(pid)
	if !ok {
		return true // cannot verify — assume alive
	}
	return actualStart <= labeledStart+pidReuseTolerance
}

// PruneOrphanedContainers removes leftover sandbox containers (the
// containerNamePrefix family) using podmanBinary. It is a best-effort boot-time
// backstop: sandboxes run `podman run --detach --rm ... sleep infinity`, so they
// are owned by conmon and `--rm` only fires when PID 1 exits — which only the
// graceful close path triggers. After a process CRASH that close never runs, so
// every in-flight + warm-pool container is orphaned and keeps consuming host
// RAM/CPU/PIDs across systemd restarts. Calling this on startup (before the pool
// is built) reclaims a prior crash's orphans so a crash-loop cannot accumulate
// them.
//
// The name prefix alone is NOT proof of orphanhood: multiple fleet instances
// can share one podman user, and a blanket `rm -f` on the prefix would kill a
// sibling instance's LIVE containers at every boot. So the sweep is scoped by
// the fleet.instance ownership label (see instanceLabelKey): a RUNNING
// container is removed only when its label names a process that no longer
// exists (a crashed prior run). Running containers whose labeled owner is
// still alive — or that carry no parseable label, so ownership cannot be
// established — are skipped: leaking a container is recoverable, killing a
// live sibling's sandbox mid-turn is not. Exited/created containers from OTHER
// instances are always removed regardless of their label state.
//
// Containers carrying THIS process's own label are skipped in every state. That
// is load-bearing rather than belt-and-braces: the sweep is called after the
// agent manager is built, and building it constructs the sandbox pool, which
// spawns its warm members from a goroutine — so this process's own containers
// can legitimately be in "created" state while the sweep is listing them.
//
// Returns the number of containers removed; never returns an error for the
// "nothing to prune" case.
func PruneOrphanedContainers(ctx context.Context, podmanBinary string) (int, error) {
	if podmanBinary == "" {
		podmanBinary = "podman"
	}
	containers, err := listSandboxContainers(ctx, podmanBinary)
	if err != nil {
		return 0, fmt.Errorf("list orphaned sandbox containers: %w", err)
	}
	var ids []string
	for _, c := range containers {
		id, state, label := c.ID, c.State, c.Labels[instanceLabelKey]
		if id == "" {
			continue
		}
		// NEVER touch a container this process owns, in ANY state. The sweep
		// runs after the warm pool has already begun filling (the pool spawns
		// its members from a goroutine in NewPool), so without this a warm
		// container caught mid-creation — state "created", which the branch
		// below removes regardless of label — would be force-removed by its
		// own process at every boot.
		if label != "" && label == thisInstanceLabel {
			continue
		}
		if strings.EqualFold(state, "running") {
			pid, labeledStart, ok := instanceLabelOwner(label)
			if !ok || labeledOwnerStillRunning(pid, labeledStart) {
				// Alive owner, or ownership can't be established (unlabeled /
				// malformed) — skip rather than kill a live sibling's sandbox.
				continue
			}
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	args := append([]string{"rm", "-f"}, ids...)
	if err := exec.CommandContext(ctx, podmanBinary, args...).Run(); err != nil { //nolint:gosec // podmanBinary is operator-configured; args are container IDs from podman's own output
		return 0, fmt.Errorf("remove %s: %w", plural.Count(len(ids), "orphaned sandbox container", "orphaned sandbox containers"), err)
	}
	return len(ids), nil
}

// sandboxContainer is one row of `podman ps --format json`, as far as the
// orphan sweep reads it.
type sandboxContainer struct {
	ID     string            `json:"Id"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
}

// listSandboxContainers lists every container, in any state, named with the
// sandbox prefix. It reads podman's JSON, not a Go template: what .Labels is
// inside a template differs between podman releases, and on 6.2 the template
// this used ({{index .Labels "fleet.instance"}}) fails with "cannot index
// slice/array with type string" as soon as one container exists, so the sweep
// removed nothing and every crash left its containers running (QA #2102).
func listSandboxContainers(ctx context.Context, podmanBinary string) ([]sandboxContainer, error) {
	out, err := exec.CommandContext(ctx, podmanBinary, "ps", "-a", "--filter", "name="+containerNamePrefix, "--format", "json").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, err
	}
	var containers []sandboxContainer
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(out, &containers); err != nil {
		return nil, fmt.Errorf("parse podman ps: %w", err)
	}
	return containers, nil
}

// bridgeFilePruneAge is how old a bridge-script/seccomp temp file must be
// before PruneOrphanedBridgeFiles may remove it. Files younger than this may
// belong to a container start still in flight — here or in a SIBLING fleet
// instance sharing the same BridgeDir — whose `podman run` has not read them
// yet. A crash's leftovers are minutes-to-days old by the next boot, so the
// generous bound loses nothing.
const bridgeFilePruneAge = time.Hour

// PruneOrphanedBridgeFiles removes bridge-script and seccomp temp files
// (bridgeScriptTempPattern / seccompProfileTempPattern) that a prior crash
// left in bridgeDir: the graceful close()/deferred-cleanup paths are the only
// thing that removes them, so every non-graceful exit leaks its files
// permanently. Companion to PruneOrphanedContainers, called at the same boot
// stage. An empty bridgeDir falls back to os.TempDir(), matching where
// os.CreateTemp puts the files when ContainerConfig.BridgeDir is unset.
//
// The sweep is bounded by age (bridgeFilePruneAge) rather than by ownership:
// unlike containers, the files carry no instance label, and removing a LIVE
// container's script is harmless anyway — the bind mount pins the inode, so
// the container keeps reading it and only the host directory entry goes.
// The age bound exists for the one window that is not harmless: a file
// created but not yet read by `podman run`. Non-matching names, directories,
// and non-regular files are never touched.
//
// Returns the number of files removed; a missing directory is "nothing to
// prune", not an error.
func PruneOrphanedBridgeFiles(bridgeDir string) (int, error) {
	return pruneBridgeFilesBefore(bridgeDir, time.Now().Add(-bridgeFilePruneAge))
}

func pruneBridgeFilesBefore(bridgeDir string, cutoff time.Time) (int, error) {
	if bridgeDir == "" {
		bridgeDir = os.TempDir()
	}
	entries, err := os.ReadDir(bridgeDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("list bridge dir %s: %w", bridgeDir, err)
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		matched := false
		for _, pattern := range []string{bridgeScriptTempPattern, seccompProfileTempPattern} {
			// The patterns are fixed literals, so filepath.Match cannot
			// return its only error (malformed pattern).
			if ok, _ := filepath.Match(pattern, name); ok {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		info, err := entry.Info()
		// Only regular files old enough to predate any in-flight start
		// qualify; a stat error means the file vanished (a concurrent close()
		// removed it) — skip, best-effort.
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(bridgeDir, name)); err == nil {
			removed++
		}
	}
	return removed, nil
}
