// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package deployfiles

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/ElcanoTek/fleet"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func onlyEntry(t *testing.T, dir, want string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != want {
		t.Fatalf("%s holds %v, want only %s (staging left behind?)", dir, entries, want)
	}
}

func TestExtractWritesTheEmbeddedTree(t *testing.T) {
	old := syscall.Umask(0o077) // root's umask must not decide who can read a unit
	defer syscall.Umask(old)
	parent := t.TempDir()
	got, err := Extract(filepath.Join(parent, "fleet"))
	if err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]fs.FileMode{
		"scripts/update.sh":                                0o755,
		"scripts/build-sandbox-image.sh":                   0o755,
		"scripts/lib/release.sh":                           0o644,
		"deploy/fleet.service":                             0o644,
		"deploy/fleet-backup.timer":                        0o644,
		"deploy/fleet-motd.sh":                             0o644,
		"deploy/journald.conf.d/60-fleet-journal-cap.conf": 0o644,
		"config/default/manifest.yaml":                     0o644,
		"internal/release/cosign.lock":                     0o644,
		markerName:                                         0o644,
	} {
		fi, err := os.Stat(filepath.Join(got, name))
		if err != nil {
			t.Error(err)
			continue
		}
		if fi.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, want %v", name, fi.Mode().Perm(), mode)
		}
	}
	if fi, _ := os.Stat(got); fi.Mode().Perm() != 0o755 {
		t.Errorf("the tree is mode %v, want 0755", fi.Mode().Perm())
	}
	if diff, err := Check(got); err != nil || diff != "" {
		t.Errorf("Check of a fresh tree: %q, %v", diff, err)
	}
	onlyEntry(t, parent, "fleet")
}

func TestExtractReplacesItsOwnTreeWhole(t *testing.T) {
	for _, atomic := range []bool{true, false} {
		if !atomic {
			saved := exchange
			exchange = func(string, string) error { return syscall.EINVAL }
			defer func() { exchange = saved }()
		}
		parent := t.TempDir()
		dst := filepath.Join(parent, "fleet")
		if _, err := extract(fstest.MapFS{"scripts/old.sh": {Data: []byte("old")}, "same": {Data: []byte("1")}}, dst); err != nil {
			t.Fatal(err)
		}
		if _, err := extract(fstest.MapFS{"scripts/new.sh": {Data: []byte("new")}, "same": {Data: []byte("2")}}, dst); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dst, "scripts/old.sh")); err == nil {
			t.Error("a file of the old release survived the replacement")
		}
		if b, _ := os.ReadFile(filepath.Join(dst, "same")); string(b) != "2" {
			t.Errorf("same = %q", b)
		}
		onlyEntry(t, parent, "fleet")
	}
}

func TestExtractRefusesUnsafeDestinations(t *testing.T) {
	base := t.TempDir()
	mk := func(name string) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	client := mk("client") // e.g. /opt/fleet/client, by a mistyped argument
	write(t, filepath.Join(client, "manifest.yaml"), "keep")
	link := filepath.Join(base, "link")
	if err := os.Symlink(mk("target"), link); err != nil {
		t.Fatal(err)
	}
	open := mk("open")
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	write(t, file, "x")
	// A marker that is a symlink vouches for nothing.
	fake := mk("fake")
	if err := os.Symlink(file, filepath.Join(fake, markerName)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ dst, want string }{
		{"", "required"},
		{"/", "refusing to extract over /"},
		{base + "/client/../client", `".."`},
		{"../x", `".."`},
		{link, "symlink"},
		{client, "not written by"},
		{fake, "not written by"},
		{file, "not a directory"},
		{filepath.Join(open, "fleet"), "writ"},
	} {
		if _, err := Extract(c.dst); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Extract(%q) = %v, want an error containing %q", c.dst, err, c.want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(client, "manifest.yaml")); string(b) != "keep" {
		t.Error("a refused destination was changed")
	}
}

func TestExtractRefusesHostileNames(t *testing.T) {
	for _, src := range []fs.FS{
		fstest.MapFS{markerName: {Data: []byte("x")}},
		fstest.MapFS{"link": {Data: []byte("/etc/passwd"), Mode: fs.ModeSymlink}},
	} {
		parent := t.TempDir()
		if _, err := extract(src, filepath.Join(parent, "fleet")); err == nil {
			t.Errorf("%v was extracted", src)
		}
		if entries, _ := os.ReadDir(parent); len(entries) != 0 {
			t.Errorf("a refused extraction left %v", entries)
		}
	}
}

func TestCheckNamesTheDifference(t *testing.T) {
	src := fstest.MapFS{"scripts/a.sh": {Data: []byte("a")}, "deploy/u": {Data: []byte("u")}}
	for name, c := range map[string]struct {
		edit func(dir string) error
		want string
	}{
		"edited":  {func(d string) error { return os.WriteFile(filepath.Join(d, "deploy/u"), []byte("v"), 0o600) }, "deploy/u: has other content"},
		"mode":    {func(d string) error { return os.Chmod(filepath.Join(d, "scripts/a.sh"), 0o777) }, "scripts/a.sh: is -rwxrwxrwx"},
		"missing": {func(d string) error { return os.Remove(filepath.Join(d, "deploy/u")) }, "deploy/u: missing"},
		"extra":   {func(d string) error { return os.WriteFile(filepath.Join(d, "scripts/b.sh"), nil, 0o600) }, "scripts/b.sh: is not part"},
		"symlink": {func(d string) error {
			p := filepath.Join(d, "deploy/u")
			_ = os.Remove(p)
			return os.Symlink("/etc/hostname", p)
		}, "deploy/u: is L"},
	} {
		dst, err := extract(src, filepath.Join(t.TempDir(), "fleet"))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.edit(dst); err != nil {
			t.Fatal(err)
		}
		if diff, err := check(src, dst); err != nil || !strings.HasPrefix(diff, c.want) {
			t.Errorf("%s: check = %q, %v; want %q", name, diff, err, c.want)
		}
	}
	if _, err := check(src, filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("check of an absent tree reported no error")
	}
	// A world-writable operator tree root (or ancestor) must be rejected even
	// when every file inside matches.
	writableDst, err := extract(src, filepath.Join(t.TempDir(), "fleet"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(writableDst, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := check(src, writableDst); err == nil {
		t.Error("check of a world-writable root reported no error")
	}
}

// TestEmbeddedScriptsAreSelfContained — a script that sources or runs a sibling
// the binary does not carry works in every checkout and fails on every box.
func TestEmbeddedScriptsAreSelfContained(t *testing.T) {
	has := func(p string) bool { _, err := fs.Stat(fleet.OperatorFiles, p); return err == nil }
	refs := regexp.MustCompile(`\$\{?(SCRIPT_DIR|REPO_ROOT|SRC_DIR|GENERIC_BUNDLE)\}?/([A-Za-z0-9_./-]+\.(?:sh|service|timer|conf|lock|yaml))`)
	found := 0
	err := fs.WalkDir(fleet.OperatorFiles, "scripts", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(fleet.OperatorFiles, p)
		if err != nil {
			return err
		}
		for _, m := range refs.FindAllStringSubmatch(string(body), -1) {
			target := m[2]
			switch m[1] {
			case "SCRIPT_DIR":
				target = "scripts/" + target
			case "GENERIC_BUNDLE":
				target = "config/default/" + target
			}
			found++
			if !has(target) {
				t.Errorf("%s uses %s, which embed.go does not embed", p, target)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 20 {
		t.Errorf("only %d references found — the pattern no longer matches the scripts", found)
	}
	for _, name := range []string{"fleet.service", "fleet-backup.service", "fleet-backup.timer", "fleet-maintenance.service", "fleet-maintenance.timer"} {
		if !has("deploy/" + name) {
			t.Errorf("deploy/%s is not embedded", name)
		}
	}
}
