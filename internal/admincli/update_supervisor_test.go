// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestUpdateWithoutAUnitSwapsButNeverClaimsARestart — a fleet run by a
// supervisor other than systemd still gets the verified binary (an atomic swap
// with --no-restart), and update never reports it as running: the operator is
// told to restart it.
func TestUpdateWithoutAUnitSwapsButNeverClaimsARestart(t *testing.T) {
	stub := t.TempDir()
	// A systemctl that knows no units (as on a box whose fleet is not one).
	if err := os.WriteFile(filepath.Join(stub, "systemctl"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + stub + string(os.PathListSeparator) + os.Getenv("PATH")}
	out, err := runScript(t, env, "update.sh", "--dry-run", "--no-pull", "--tag", "v2026.11.07.3")
	_ = err // the tag is not in this checkout: a blocker, still exit 0 under --dry-run
	if !strings.Contains(out, "is not installed: would install") || !strings.Contains(out, "NO restart") {
		t.Errorf("the plan must swap without a restart when there is no unit\n%s", out)
	}

	root := repoRootFromTest(t)
	body, rerr := os.ReadFile(filepath.Join(root, "scripts", "update.sh"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	script := string(body)
	for _, want := range []string{
		`--install-dir "$INSTALL_DIR" --service "$SERVICE_NAME" --no-restart`,
		`INSTALL_STATE=swapped`,
		`INSTALL_STATE=restarted`,
		`"$INSTALL_STATE" != "restarted" ]]; then
  die`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("update.sh must contain %q", want)
		}
	}
}

// TestStoppedUpdateMayFinishItsCleanup — Ctrl-C reaches `fleet update`, which
// tells the script to stop. The script then puts the client bundle back, which
// can take minutes; it must not be killed half-way, and the terminal must say
// what it waits for.
func TestStoppedUpdateMayFinishItsCleanup(t *testing.T) {
	done := filepath.Join(t.TempDir(), "done")
	_, out := signalUpdate(t, "trap 'sleep 7; touch \""+done+"\"; exit 130' TERM", syscall.SIGINT)
	if _, err := os.Stat(done); err != nil {
		t.Errorf("the script was killed before it had finished\n%s", out)
	}
	if !strings.Contains(out, "waiting for it to put back what it changed") {
		t.Errorf("the output does not say what it waits for\n%s", out)
	}
}

// A closed terminal is told to `fleet update` alone; the script, in a process
// group of its own, decides what to do about it.
func TestUpdatePassesAClosedTerminalOn(t *testing.T) {
	// See TestUpdateWhoseTerminalCloses.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(hup) })
	if rc, out := signalUpdate(t, "trap 'exit 7' HUP", syscall.SIGHUP); rc != 7 {
		t.Errorf("exit %d, want the script's 7\n%s", rc, out)
	}
}

// signalUpdate runs `fleet update` with an update.sh that sets trap and waits,
// and sends sig to the first only.
func signalUpdate(t *testing.T, trap string, sig os.Signal) (int, string) {
	t.Helper()
	root := t.TempDir()
	started := filepath.Join(root, "started")
	script := trap + "\ntouch '" + started + "'\nfor _ in $(seq 100); do sleep 0.1; done\n"
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "update.sh"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "ADMINCLI_UPDATE=1", "FLEET_ROOT="+root, "FLEET_ENV_FILE="+filepath.Join(root, "none"))
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if _, err := os.Stat(started); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	return cmd.ProcessState.ExitCode(), out.String()
}
