// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/settings"
)

// TestAdminSettingsDocMatchesRegistry — docs/ADMIN-SETTINGS.md's registry
// table is what an operator reads to learn what the Settings → Admin panel
// can change. A key that leaves the registry is never resolved again (a
// stored row under it changes nothing), so a table row for it describes a
// control that does nothing: the phone_a_friend_enabled row outlived
// ADR-0111's removal of the review. And a registered key with no row is a
// control nobody documented. So the table's keys and settings.Registry() must
// be the same set.
func TestAdminSettingsDocMatchesRegistry(t *testing.T) {
	root := repoRoot(t)
	doc := readFile(t, root, filepath.Join("docs", "ADMIN-SETTINGS.md"))
	_, table, ok := strings.Cut(doc, "\n## The registry\n")
	if !ok {
		t.Fatal(`docs/ADMIN-SETTINGS.md has no "## The registry" section`)
	}
	if i := strings.Index(table, "\n## "); i >= 0 {
		table = table[:i]
	}

	documented := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\|").FindAllStringSubmatch(table, -1) {
		documented[m[1]] = true
	}
	if len(documented) == 0 {
		t.Fatal("no setting rows found under \"## The registry\" in docs/ADMIN-SETTINGS.md")
	}

	registered := map[string]bool{}
	for _, s := range settings.Registry() {
		registered[s.Key] = true
		if !documented[s.Key] {
			t.Errorf("settings.Registry() has %s, but docs/ADMIN-SETTINGS.md's registry table has no row for it", s.Key)
		}
	}
	var stale []string
	for k := range documented {
		if !registered[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	for _, k := range stale {
		t.Errorf("docs/ADMIN-SETTINGS.md's registry table has a row for %s, which settings.Registry() does not register — a stored value under it changes nothing; drop the row", k)
	}
}
