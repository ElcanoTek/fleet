// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestUpdateRunsOneAtATime — a second `fleet update` while one holds the
// lock refuses before touching the checkout.
func TestUpdateRunsOneAtATime(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available")
	}
	_, env, sha := realignFixture(t)
	state := t.TempDir()
	f, err := os.OpenFile(filepath.Join(state, "update.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	before := sha("HEAD")
	out, err := runScript(t, append(env, "FLEET_STATE_DIR="+state), "update.sh", "--yes")
	if err == nil || !strings.Contains(out, "another fleet update is running") {
		t.Fatalf("want a refusal while another update holds the lock, got err=%v\n%s", err, out)
	}
	if sha("HEAD") != before {
		t.Fatal("the refused update moved the checkout")
	}
}

// TestUpdateLockNotHeldByGitChildren — a background process git leaves behind
// must not keep the update lock. `git fetch` starts `git maintenance run
// --auto`, which detaches and outlives the update; when it inherited fd 9 it
// kept the lock, and the self-update re-exec on sandbox.reklaimfleet.com
// (2026-12-18) refused with "another fleet update is running". A shimmed git
// leaves a sleeper behind on fetch the same way (stdio closed, every other fd
// kept), and once update.sh exits the lock must be free while it still runs.
func TestUpdateLockNotHeldByGitChildren(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	_, env, _ := realignFixture(t)
	state := t.TempDir()
	shim := t.TempDir()
	pidFile := filepath.Join(shim, "sleeper.pid")
	script := "#!/bin/sh\n" +
		"case \" $* \" in *\" fetch \"*)\n" +
		"  sleep 30 </dev/null >/dev/null 2>&1 &\n" +
		"  echo $! >> '" + pidFile + "' ;;\n" +
		"esac\n" +
		"exec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pids, _ := os.ReadFile(pidFile)
		for _, p := range strings.Fields(string(pids)) {
			if pid, err := strconv.Atoi(p); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	// The fixture cannot verify a release, so the update stops after the
	// fetch; what matters is the lock once it has exited.
	out, _ := runScript(t, append(env, "FLEET_STATE_DIR="+state, "PATH="+shim+":"+os.Getenv("PATH")), "update.sh", "--yes")
	if pids, _ := os.ReadFile(pidFile); len(strings.TrimSpace(string(pids))) == 0 {
		t.Fatalf("fixture: update.sh never ran git fetch through the shim\n%s", out)
	}
	f, err := os.OpenFile(filepath.Join(state, "update.lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("update.sh did not take the lock: %v\n%s", err, out)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the update lock is still held after update.sh exited (a git child inherited it): %v\n%s", err, out)
	}
}
