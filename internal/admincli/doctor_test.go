// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDoctorDryRunSmoke — `doctor.sh --dry-run` must succeed on any host (no
// root, no dnf, no systemd) and its checklist must name the load-bearing
// passes: package currency, the rootless-podman prerequisites, unit drift,
// the env files, the health probes, the scheduled timers + disk headroom, and
// the sandbox smoke.
func TestDoctorDryRunSmoke(t *testing.T) {
	t.Parallel()

	out := runScriptDryRun(t, "doctor.sh", "--dry-run")
	for _, want := range []string{
		"Toolchain",
		"Package currency",
		"Rootless podman",
		"subuid/subgid",
		"functional drift",
		"OPENROUTER_API_KEY",
		// The process probes, not /healthz: it answers 503 while a model's
		// circuit breaker is open, which is advised, never failed.
		"/livez + /readyz",
		"open circuit breaker on /healthz is advised",
		"Scheduled maintenance",
		"fleet-backup.timer",
		// The maintenance timer is what keeps stale sandbox image layers from
		// filling the disk, and the disk check is what notices when nothing
		// has. Both are new enough that a silent regression is plausible.
		"fleet-maintenance.timer",
		"free space on the data dir",
		"root package cache",
		"60-fleet-journal-cap.conf",
		"Sandbox smoke",
		"Release + binary-only box",
		"extract-deploy --check",
		"no leftover source checkout",
		"staged copy under", // the client bundle must be service-owned and outside fleet's own files (#1655)
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor --dry-run checklist missing %q\n--- output ---\n%s", want, out)
		}
	}
}

// TestDoctorHelp — --help must work unprivileged and document the three modes.
func TestDoctorHelp(t *testing.T) {
	t.Parallel()

	out, err := runScript(t, nil, "doctor.sh", "--help")
	if err != nil {
		t.Fatalf("doctor --help exited non-zero: %v\n--- output ---\n%s", err, out)
	}
	for _, want := range []string{"--check", "--no-restart", "--dry-run"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor --help missing %q\n--- output ---\n%s", want, out)
		}
	}
}

// TestDoctorRejectsUnknownFlag — a typo must die loudly, not run repairs with
// a silently-ignored flag (e.g. `--chek` running fixes the operator wanted to
// preview).
func TestDoctorRejectsUnknownFlag(t *testing.T) {
	t.Parallel()

	out, err := runScript(t, nil, "doctor.sh", "--chek")
	if err == nil {
		t.Fatalf("doctor accepted an unknown flag\n--- output ---\n%s", out)
	}
	if !strings.Contains(out, "unknown argument") {
		t.Errorf("expected the unknown-argument error, got:\n%s", out)
	}
}

// TestDoctorLoadBearingStrings — the repair semantics that took production
// debugging to learn must stay in the script: the dnf skip_if_unavailable
// guard, `dnf upgrade` (NOT install) for currency, the bootstrap-matching
// subuid range and containers.conf body, root-owned-0600 env-file enforcement
// (fleet's env file is root's, unlike chat's app-user-owned .env.local), the
// report-only source-freshness rule, and never sourcing the secrets file.
func TestDoctorLoadBearingStrings(t *testing.T) {
	t.Parallel()

	root := repoRootFromTest(t)
	body, err := os.ReadFile(filepath.Join(root, "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	for _, want := range []string{
		"skip_if_unavailable=1",
		":100000:65536",
		`cgroup_manager = "cgroupfs"`,
		"podman system migrate",
		"600 root",
		"Report-only in every mode",
		// Post-upgrade podman-info deferral: step 2's own stack upgrade must
		// not fail the box on the transient store lock it created (the step-6
		// restart clears it; step 7 re-verifies). Learned in production on
		// chat's doctor.
		"re-verifying after the service restart",
		// A stale pause is matched BEFORE that post-upgrade deferral, and it
		// holds step 6's automatic restart: restarting fleet onto a stale
		// store swaps a process still serving from its pool for a unit that
		// cannot start its sandboxes.
		"stale_pause=1",
		"fixes applied that want a restart — held: the rootless store has a stale pause process",
		"without sourcing it",
		"--network=none",
		// The bundle ownership check walks the whole tree (#1655): one
		// root-owned file under a service-owned dir is enough for the
		// rootless :z relabel to be refused.
		`find "$bundle_dir" ! -user "$SERVICE_USER"`,
		// A read-only or root-owned bundle only breaks the :z relabel, which
		// podman attempts only where SELinux is enabled: a failure there,
		// advice on a host without it, never a broken report of a healthy box.
		`bundle_report=advise`,
		`"$bundle_report" "client bundle $bundle_dir is the generic bundle inside fleet's own files`,
		`"$bundle_report" "client bundle $bundle_dir is inside fleet's own files`,
		// The one migration ledger (#2049 M6): read through the CLI, a dirty
		// ledger fails (fleet will not start on it), not adopted is advice.
		`"$id_cli" migrate status --json`,
		`core.schema_versions has a DIRTY version`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("doctor.sh must contain %q", want)
		}
	}
	// #966: the backup check must stay an ADVISORY when no timer is installed
	// (an operator who snapshots the volume is not misconfigured) and a FAILURE
	// when the timer's last run did not succeed.
	for _, want := range []string{
		`advise "no ${BACKUP_TIMER} + ${BACKUP_SERVICE} pair installed`,
		// The absent-pair advisories hand the operator the one-command verb
		// (which installs from deploy/, reloads and enables), not a copy-paste
		// install/daemon-reload/enable chain.
		"sudo fleet timers install --backup",
		"sudo fleet timers install --maintenance",
		`fail "${BACKUP_SERVICE} last run FAILED`,
		`systemctl show -p Result --value "$BACKUP_SERVICE"`,
		// is-enabled reads the install symlink only: an enabled-but-stopped
		// timer fires nothing while its service's Result still says "success".
		`systemctl is-active --quiet "$BACKUP_TIMER"`,
		// Both timer pairs must ride the same unit-drift check as fleet.service.
		`for unit in "${SERVICE_NAME}.service" "$BACKUP_SERVICE" "$BACKUP_TIMER" "$MAINT_SERVICE" "$MAINT_TIMER"; do`,
		// …with the restart it can trigger scoped to the app units: reinstalling
		// a backup unit must not bounce the chat service.
		`*) restart_needed=1 ;;`,
		// Host maintenance: same advisory-if-absent / fail-if-last-run-failed
		// posture as backups, because the layers it prunes accumulate silently.
		`advise "no ${MAINT_TIMER} + ${MAINT_SERVICE} pair installed`,
		`fail "${MAINT_SERVICE} last run FAILED`,
		// Disk headroom must name the configured floor, not just "getting
		// full": below the floor the process has already stopped claiming
		// scheduled work, which is a different statement to an operator.
		"FLEET_DISK_MIN_FREE_PERCENT",
		"HOLDING BACK scheduled tasks",
		// Disk hygiene: dnf fills ROOT's package cache while the maintenance
		// timer runs as the service user, so doctor (root) is the only pass
		// that can reclaim it — above a threshold, so a run does not cost the
		// next dnf transaction a full re-download. The journal cap yields
		// to an operator's own SystemMaxUse, and root's podman store is only
		// ever reported: an image with no container is not proof it is unwanted.
		"ROOT_CACHE_RECLAIM_BYTES=$((1024 * 1024 * 1024))",
		"dnf clean all >/dev/null 2>&1 || true",
		// The operator's limit is read from journald's MERGED config, so a
		// shadowed vendor drop-in is not mistaken for an active setting.
		"systemd-analyze cat-config systemd/journald.conf",
		// …and an unreadable merged config fails closed instead of reading
		// as "no limit set".
		`if ! merged="$(systemd-analyze cat-config systemd/journald.conf 2>/dev/null)"; then`,
		// Vacuum removes only archived files; rotate first, then re-measure.
		"journalctl --rotate --vacuum-size=1G",
		"restart held by --no-restart",
		"dnf --dump-main-config",
		// An installed cap is only in effect once journald has restarted onto
		// it: a --no-restart run leaves it unloaded however small the journal.
		"systemctl show -p ActiveEnterTimestamp --value systemd-journald",
		`(( started >= mtime ))`,
		// …and so is an operator's own limit file written after journald
		// started; doctor advises (never performs) that restart.
		`journald_loaded_since "$f" || loaded=0`,
		// A cache root symlinked to another volume is measured at its target.
		`du -sxbD "$p"`,
		// journalctl's --disk-usage prose is localized; parse it in the C locale.
		"LC_ALL=C journalctl --disk-usage",
		// …and the operator's value must win even AFTER fleet's cap is
		// installed (a 60- drop-in would otherwise override it), the reclaim
		// is verdicted on a re-measure rather than exit codes, and hygiene
		// runs before the headroom verdict so a reclaimed box is not failed.
		`removed ${dst} so the explicit limit in ${operator} applies`,
		"root package cache reclaim left",
		"{{.Store.GraphRoot}}",
		// Build leftovers are often intermediate images, hidden without -a.
		`podman images -a -q`,
		`advise "  review: podman images -a   —   reclaim if nothing of yours uses them: podman system prune -a"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("doctor.sh must contain %q", want)
		}
	}
	// Doctor must never source the secrets env file (a tampered box would get
	// code execution as root the moment the operator runs doctor).
	for _, forbid := range []string{"source \"$ENV_FILE\"", ". \"$ENV_FILE\""} {
		if strings.Contains(script, forbid) {
			t.Errorf("doctor.sh must not source the env file (%q present)", forbid)
		}
	}
}

// TestDoctorNeverRunsPodmanMigrate — `podman system migrate` stops every
// running container of the service user, and fleet's sandboxes run --rm, so
// running it under a live fleet deletes the whole warm pool while the process
// keeps handing out the dead handles: "no such container" on every chat turn
// and task until a restart (learned in production on fleetdev, where a
// repair-mode doctor did exactly that). Doctor must never run it; it detects a
// stale pause process and prints the repair for an operator or agent to judge.
func TestDoctorNeverRunsPodmanMigrate(t *testing.T) {
	t.Parallel()

	root := repoRootFromTest(t)
	body, err := os.ReadFile(filepath.Join(root, "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(body), "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "#") {
			continue
		}
		// Printed guidance lives inside double-quoted strings; an executed
		// call would be a bare command such as `run_as_fleet podman system migrate`.
		if strings.Contains(code, "podman system migrate") && !strings.Contains(code, `"`) && !strings.Contains(code, `'`) {
			t.Errorf("doctor.sh:%d executes podman system migrate: %s", i+1, code)
		}
		if strings.Contains(code, "run_as_fleet podman system migrate") {
			t.Errorf("doctor.sh:%d executes podman system migrate: %s", i+1, code)
		}
	}
}

// TestDoctorStalePauseHelpers — the detection and the hint, run straight out
// of doctor.sh. Only podman's own stale-pause error is matched (a disk or PID
// failure is not migrate's to fix), and the hint names the CONFIGURED unit and
// user and points at the runbook rather than prescribing a script: when fleet
// can be stopped is a judgment call for an operator or agent.
func TestDoctorStalePauseHelpers(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	root := repoRootFromTest(t)
	body, err := os.ReadFile(filepath.Join(root, "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	fns := make([]string, 0, 2)
	for _, name := range []string{"is_stale_pause_error", "stale_pause_hint"} {
		start := strings.Index(string(body), "\n"+name+"() {")
		if start < 0 {
			t.Fatalf("doctor.sh has no %s()", name)
		}
		end := strings.Index(string(body)[start:], "\n}\n")
		fns = append(fns, string(body)[start:start+end+3])
	}
	const stale = `Error: invalid internal status, try resetting the pause process with "podman system migrate": could not find any running process: no such process`
	script := strings.Join(fns, "\n") + `
SERVICE_NAME=fleet-prod SERVICE_USER=svc
for e in "$STALE" "Error: crun: pids limit reached" "Error: no space left on device"; do
  if is_stale_pause_error "$e"; then echo "match: $e"; else echo "no: $e"; fi
done
stale_pause_hint`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "STALE="+stale)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	for _, want := range []string{
		"match: " + stale,
		"no: Error: crun: pids limit reached",
		"no: Error: no space left on device",
		"stop fleet-prod, run podman system migrate as svc, and start fleet-prod again",
		`docs/OPERATORS.md, "Stale podman pause process"`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}
}

// TestDoctorBundleResidueIsReadOnly — check_bundle_residue runs as root on a
// real box, so anything it writes into the bundle comes out root-owned. A plain
// `git status` rewrites .git/index to refresh its stat cache, which left the
// index root-owned and made the NEXT doctor run fail its own bundle-ownership
// check (seen on every customer box after a repair-mode doctor). The check must
// leave the index byte-for-byte and mtime-for-mtime alone, and must not grow the
// caller's ~/.gitconfig with a safe.directory line per run.
func TestDoctorBundleResidueIsReadOnly(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := repoRootFromTest(t)
	body, err := os.ReadFile(filepath.Join(root, "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const name = "check_bundle_residue"
	start := strings.Index(string(body), "\n"+name+"() {")
	if start < 0 {
		t.Fatalf("doctor.sh has no %s()", name)
	}
	end := strings.Index(string(body)[start:], "\n}\n")
	fn := string(body)[start : start+end+3]

	home := t.TempDir()
	bundle := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", bundle}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	manifest := filepath.Join(bundle, "manifest.yaml")
	if err := os.WriteFile(manifest, []byte("name: t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "manifest.yaml")
	git("commit", "-qm", "init")
	// Touch the tracked file so its stat no longer matches the index entry:
	// exactly the state in which `git status` refreshes and rewrites the index.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(manifest, later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "report.csv"), []byte("a,b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(bundle, ".git", "index")
	before, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	beforeBytes, _ := os.ReadFile(index)

	script := fn + `
env_get() { echo "$BUNDLE"; }
pass() { echo "pass: $*"; }
advise() { echo "advise: $*"; }
SERVICE_USER=svc
` + name
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "BUNDLE="+bundle, "HOME="+home, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "holds 1 untracked file, ") {
		t.Errorf("residue not reported:\n%s", out)
	}
	after, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	afterBytes, _ := os.ReadFile(index)
	if !after.ModTime().Equal(before.ModTime()) || string(afterBytes) != string(beforeBytes) {
		t.Errorf("check_bundle_residue rewrote %s (mtime %v → %v) — a root-run doctor leaves it root-owned", index, before.ModTime(), after.ModTime())
	}
	if _, err := os.Stat(filepath.Join(home, ".gitconfig")); err == nil {
		t.Errorf("check_bundle_residue wrote %s — root's gitconfig grows a safe.directory line every run", filepath.Join(home, ".gitconfig"))
	}

	// Two files: the words agree with the count, as in fleet doctor's Go
	// half (QA #2102: "1 untracked file(s)").
	if err := os.WriteFile(filepath.Join(bundle, "notes.txt"), []byte("n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "BUNDLE="+bundle, "HOME="+home, "GIT_CONFIG_NOSYSTEM=1")
	if out, err = cmd.CombinedOutput(); err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "holds 2 untracked files, ") {
		t.Errorf("two files not counted:\n%s", out)
	}
}
