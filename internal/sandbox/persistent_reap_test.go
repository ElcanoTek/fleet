package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// fakeProc is one /proc/<pid> entry for the reap script.
type fakeProc struct {
	pid, ppid, start int
	comm, cmdline    string
}

// runReapScript runs the real reapDetachedScript against a fake /proc, with
// os.kill recording instead of killing, and returns the pids it would kill.
func runReapScript(t *testing.T, procs []fakeProc) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	root := t.TempDir()
	for _, p := range procs {
		dir := filepath.Join(root, fmt.Sprint(p.pid))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Fields 3..22 of proc(5): state, ppid, 17 fields the script skips, starttime.
		stat := fmt.Sprintf("%d (%s) S %d%s %d 0 0\n", p.pid, p.comm, p.ppid, strings.Repeat(" 7", 17), p.start)
		for name, body := range map[string]string{"stat": stat, "cmdline": p.cmdline} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	script := "import os\nkilled = []\nos.kill = lambda pid, sig: killed.append(pid)\nos.getpid = lambda: 999\n" +
		strings.ReplaceAll(reapDetachedScript, "/proc", root) +
		"\nprint(*sorted(killed))\n"
	var stderr bytes.Buffer
	cmd := exec.Command(py, "-I", "-c", script)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script: %v\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func TestReapDetachedScript_SparesOnlyTheContainersOwnProcesses(t *testing.T) {
	t.Parallel()

	const bridge = "python3\x00/opt/bridge/bridge.py"
	base := []fakeProc{
		{1, 0, 100, "catatonit", "/run/podman-init\x00--\x00sleep\x00infinity"},
		{2, 1, 100, "sleep", "sleep\x00infinity"},
		{999, 0, 900, "python3", "python3\x00-c"}, // the reaper itself
	}
	cases := []struct {
		name  string
		extra []fakeProc
		want  string
	}{
		{"idle container", nil, ""},
		{"a daemonized stray", []fakeProc{{40, 1, 500, "bash", "bash"}}, "40"},
		{"a stray posing as the container command", []fakeProc{{40, 1, 500, "sleep", "sleep\x00infinity"}}, "40"},
		{"a stray with a lower, wrapped pid", []fakeProc{{41, 1, 500, "x", "x"}, {30, 1, 600, "y", "y"}}, "30 41"},
		{"a same-tick stray loses to the lower pid", []fakeProc{{40, 1, 100, "x", "x"}}, "40"},
		{"a comm crafted to forge the stat fields", []fakeProc{{40, 1, 500, "x) S 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 (", "x"}}, "40"},
		{"a stray that is not a child of init", []fakeProc{{40, 0, 500, "bash", "bash"}, {41, 40, 501, "sleep", "sleep"}}, "40 41"},
		{"the bridge and its kernel", []fakeProc{
			{20, 0, 200, "python3", bridge},
			{21, 20, 210, "python3", "python3\x00-m\x00ipykernel_launcher"},
			{22, 21, 300, "bash", "bash"},
			{23, 1, 310, "python3", "python3\x00-m\x00ipykernel_launcher"},
		}, "22 23"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := runReapScript(t, append(append([]fakeProc{}, base...), c.extra...)); got != c.want {
				t.Errorf("killed %q, want %q", got, c.want)
			}
		})
	}
}

// `podman exec` on a dead or missing container is a normal result with a
// nonzero exit, not a Go error; it must read as not-alive.
func TestSandboxAlive_NonzeroExitIsDead(t *testing.T) {
	t.Parallel()

	for code, want := range map[int]bool{0: true, 1: false, 125: false, 137: false} {
		bin := filepath.Join(t.TempDir(), "podman")
		if err := os.WriteFile(bin, []byte(fmt.Sprintf("#!/bin/sh\nexit %d\n", code)), 0o700); err != nil {
			t.Fatal(err)
		}
		sb := &Sandbox{impl: &containerImpl{cfg: ContainerConfig{PodmanBinary: bin}, containerID: "c"}}
		if got := (&Pool{}).sandboxAlive(sb); got != want {
			t.Errorf("exec exit %d: alive = %v, want %v", code, got, want)
		}
	}
}

// The live regression test for the exit-137 loop: a turn release must kill a
// setsid stray and leave the container, its kernel and its Python state alone;
// a container that is really gone must fail the probe.
func TestContainerReap_KeepsContainerAndKernelKillsStray(t *testing.T) {
	sb, workspace := newPythonCancelTestContainer(t)
	ctx := context.Background()
	c := sb.impl.(*containerImpl)
	pool := &Pool{}

	py := func(code string) string {
		t.Helper()
		res, err := sb.RunPython(ctx, PythonRequest{Code: code, Timeout: 60 * time.Second})
		if err != nil || res.Status != "success" {
			t.Fatalf("RunPython(%q) = %+v, %v", code, res, err)
		}
		return strings.TrimSpace(res.Stdout)
	}
	bash := func(cmd string) string {
		t.Helper()
		res, err := sb.RunBash(ctx, BashRequest{Command: cmd, Timeout: 20 * time.Second})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("RunBash(%q) = %+v, %v", cmd, res, err)
		}
		return strings.TrimSpace(string(res.Stdout))
	}

	py("kept = 4242")
	// Two strays: one plain, one wearing the container command's name.
	bash(`setsid bash -c 'echo $$ > stray1; exec sleep 300' >/dev/null 2>&1 &
setsid bash -c 'echo $$ > stray2; exec -a sleep sleep infinity' >/dev/null 2>&1 &
for i in $(seq 50); do [ -s stray1 ] && [ -s stray2 ] && exit 0; sleep 0.1; done; exit 1`)
	strays := []string{bash("cat stray1"), bash("cat stray2")}
	sort.Strings(strays)
	for _, pid := range strays {
		bash("test -d /proc/" + pid)
	}

	// Several releases in a row: the loop killed the container on the first.
	for i := range 3 {
		if !sb.ReapDetachedProcesses() {
			t.Fatalf("reap %d not confirmed", i)
		}
		if sb.Poisoned() || !pool.sandboxAlive(sb) {
			t.Fatalf("reap %d killed the container (poisoned=%v)", i, sb.Poisoned())
		}
	}
	for _, pid := range strays {
		// A killed stray may linger as a zombie until init reaps it.
		bash(`for i in $(seq 50); do [ ! -d /proc/` + pid + ` ] && exit 0; sleep 0.1; done; cat /proc/` + pid + `/stat; exit 1`)
	}
	if got := py("print(kept)"); got != "4242" {
		t.Errorf("python state after reap = %q, want 4242", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "stray1")); err != nil {
		t.Errorf("stray marker: %v", err)
	}

	if !c.killContainerNow(c.currentContainerID()) {
		t.Fatal("kill not confirmed")
	}
	if pool.sandboxAlive(sb) {
		t.Error("a killed container must fail the liveness probe")
	}
}
