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
// lock refuses before fetching anything.
func TestUpdateRunsOneAtATime(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available")
	}
	b := newUpdateBox(t)
	if err := os.MkdirAll(b.state, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(b.state, "update.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), nil, "--yes")
	if err == nil || !strings.Contains(out, "another fleet update is running") {
		t.Fatalf("want a refusal while another update holds the lock, got err=%v\n%s", err, out)
	}
	if calls, _ := os.ReadFile(b.log); strings.Contains(string(calls), "release fetch") {
		t.Fatal("the refused update fetched a release")
	}
}

// TestUpdateLockNotHeldByGitChildren — a background process git leaves behind
// must not keep the update lock. The bundle's `git fetch` starts `git maintenance run
// --auto`, which detaches and outlives the update; when it inherited fd 9 it
// kept the lock, and the next run on such a box (2026-12-18) refused with "another fleet update is running". A shimmed git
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
	b := newUpdateBox(t)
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

	out, err := b.run(t, filepath.Join(b.src, "scripts", "update.sh"), []string{"PATH=" + shim + ":" + filepath.Join(filepath.Dir(b.install), "shim") + ":" + os.Getenv("PATH")}, "--yes")
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	if pids, _ := os.ReadFile(pidFile); len(strings.TrimSpace(string(pids))) == 0 {
		t.Fatalf("fixture: update.sh never ran git fetch through the shim\n%s", out)
	}
	f, err := os.OpenFile(filepath.Join(b.state, "update.lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("update.sh did not take the lock: %v\n%s", err, out)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the update lock is still held after update.sh exited (a git child inherited it): %v\n%s", err, out)
	}
}
