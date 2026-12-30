// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// killModeMigration is update.sh's own KillMode= step, cut out of the script
// so the test runs the shipped lines, not a copy of them.
var killModeMigration = regexp.MustCompile(`(?s)    if \[\[ "\$unit" == "fleet\.service" && "\$DRY_RUN" != "1" \]\] \\\n      && grep -q '\^TimeoutStopSec='.*?\n    fi\n`)

// TestFleetServiceStopsWithKillModeMixed pins both sides of the stuck-stop
// fix: the shipped unit sets KillMode=mixed, and `fleet update` adds it to an
// installed unit that sets no KillMode= while keeping an operator's own.
func TestFleetServiceStopsWithKillModeMixed(t *testing.T) {
	root := repoRoot(t)
	unit := readFile(t, root, "deploy/fleet.service")
	if n := strings.Count(unit, "\nKillMode=mixed\n"); n != 1 {
		t.Fatalf("deploy/fleet.service sets KillMode=mixed %d times, want once", n)
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	step := killModeMigration.FindString(readFile(t, root, "scripts/update.sh"))
	if step == "" {
		t.Fatal("scripts/update.sh has no KillMode= migration for existing boxes")
	}

	migrate := func(t *testing.T, content string) (string, bool) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "fleet.service")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		script := "set -euo pipefail\nok() { :; }\nunit=fleet.service DRY_RUN=0 NEED_DAEMON_RELOAD=0\ninstalled=\"$1\"\n" +
			step + "echo \"$NEED_DAEMON_RELOAD\"\n"
		out, err := exec.CommandContext(t.Context(), "bash", "-c", script, "bash", path).CombinedOutput() //nolint:gosec // the repo's own script on a temp file
		if err != nil {
			t.Fatalf("migration: %v\n%s", err, out)
		}
		got, err := os.ReadFile(path) //nolint:gosec // the temp file above
		if err != nil {
			t.Fatal(err)
		}
		return string(got), strings.TrimSpace(string(out)) == "1"
	}

	legacy := strings.Replace(unit, "\nKillMode=mixed\n", "\n", 1)
	migrated, reload := migrate(t, legacy)
	if !reload || strings.Count(migrated, "\nTimeoutStopSec=330s\nKillMode=mixed\n") != 1 {
		t.Fatalf("a unit without KillMode= was not migrated (daemon-reload asked for: %v)", reload)
	}
	for name, content := range map[string]string{
		"already migrated":        migrated,
		"the shipped unit":        unit,
		"an operator's KillMode=": strings.Replace(unit, "\nKillMode=mixed\n", "\nKillMode=process\n", 1),
	} {
		if got, reload := migrate(t, content); got != content || reload {
			t.Errorf("%s: the migration changed the unit", name)
		}
	}
}
