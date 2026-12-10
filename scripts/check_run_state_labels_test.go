// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// A task's status reaches the screen through one web map, RUN_STATE_LABELS
// (web/src/app/shared/ui/StatusChip.tsx), whose values are catalog sources
// that es.json and pt.json translate (check-localizations fails on a source
// either lacks). A status the map lacks is shown as the server sent it, in
// English, whatever the page's language. This test keeps every status a task
// row can hold (models.AllTaskStatuses) in the map. English shows the
// identifier for some of them (dead_lettered), as the user guide's Run states
// table documents.
func TestRunStateLabelsCoverTaskStatuses(t *testing.T) {
	root := repoRoot(t)
	web := readFile(t, root, "web/src/app/shared/ui/StatusChip.tsx")

	start := strings.Index(web, "const RUN_STATE_LABELS")
	if start < 0 {
		t.Fatal("StatusChip.tsx: no `const RUN_STATE_LABELS` map")
	}
	end := strings.Index(web[start:], "\n};\n")
	if end < 0 {
		t.Fatal("StatusChip.tsx: RUN_STATE_LABELS has no closing `};`")
	}
	block := web[start : start+end]

	labels := map[string]string{}
	for _, m := range regexp.MustCompile(`([a-z_]+): t\("([^"]*)"\)`).FindAllStringSubmatch(block, -1) {
		labels[m[1]] = m[2]
	}
	if len(labels) == 0 {
		t.Fatal("StatusChip.tsx: RUN_STATE_LABELS has no `state: t(\"label\")` entries")
	}
	for _, status := range models.AllTaskStatuses {
		if _, ok := labels[string(status)]; !ok {
			t.Errorf("RUN_STATE_LABELS has no entry for task status %q: add one, with es.json and pt.json translations", status)
		}
	}
}
