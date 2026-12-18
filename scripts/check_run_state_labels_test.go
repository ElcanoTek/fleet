// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// A task's status reaches the screen through one web map, the `task:` block
// of STATE_LABELS (web/src/app/shared/ui/StatusChip.tsx), whose values are
// catalog sources that es.json and pt.json translate (check-localizations
// fails on a source either lacks). Runs and patrols have blocks of their own,
// because Spanish and Portuguese make a state agree with its thing ("tarea
// programada", "patrulla activa"; QA #2102). A status the task block lacks is
// shown as the server sent it, in English, whatever the page's language. This
// test keeps every status a task row can hold (models.AllTaskStatuses) in the
// block. English shows the identifier for some of them (dead_lettered), as
// the user guide's Run states table documents.
func TestRunStateLabelsCoverTaskStatuses(t *testing.T) {
	root := repoRoot(t)
	web := readFile(t, root, "web/src/app/shared/ui/StatusChip.tsx")

	start := strings.Index(web, "const STATE_LABELS")
	if start < 0 {
		t.Fatal("StatusChip.tsx: no `const STATE_LABELS` map")
	}
	taskStart := strings.Index(web[start:], "\n  task: {")
	if taskStart < 0 {
		t.Fatal("StatusChip.tsx: STATE_LABELS has no `task: {` block")
	}
	block := web[start+taskStart:]
	end := strings.Index(block, "\n  },")
	if end < 0 {
		t.Fatal("StatusChip.tsx: STATE_LABELS's task block has no closing `},`")
	}
	block = block[:end]

	labels := map[string]string{}
	for _, m := range regexp.MustCompile(`([a-z_]+): t\("([^"]*)"\)`).FindAllStringSubmatch(block, -1) {
		labels[m[1]] = m[2]
	}
	if len(labels) == 0 {
		t.Fatal("StatusChip.tsx: STATE_LABELS's task block has no `state: t(\"label\")` entries")
	}
	for _, status := range models.AllTaskStatuses {
		if _, ok := labels[string(status)]; !ok {
			t.Errorf("STATE_LABELS.task has no entry for task status %q: add one, with es.json and pt.json translations", status)
		}
	}
}
