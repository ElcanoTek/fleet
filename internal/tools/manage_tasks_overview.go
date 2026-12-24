package tools

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Bounds of a ManageTasksOverview: enough to choose a narrower selector from,
// small enough to read. The sample is as long as the cap, so a set of that size
// can be named by id straight away.
const (
	maxOverviewFacetValues = 10
	maxOverviewSample      = MaxManagedTasks
)

// ManageTasksOverview describes a selection that is over MaxManagedTasks, in
// place of acting on it: how many tasks matched, what they have in common and a
// few of their names, so the next selector can be right. It covers only tasks
// the requester created, and carries no prompts.
type ManageTasksOverview struct {
	Matched    int                 `json:"matched"`
	Limit      int                 `json:"limit"`
	ByStatus   []TaskFacet         `json:"by_status"`
	ByOwner    []TaskFacet         `json:"by_owner"`
	ByKind     []TaskFacet         `json:"by_kind"`
	BySchedule []TaskFacet         `json:"by_schedule,omitempty"`
	ByTag      []TaskFacet         `json:"by_tag,omitempty"`
	ByModel    []TaskFacet         `json:"by_model,omitempty"`
	Sample     []TaskOverviewEntry `json:"sample"`
}

// TaskFacet is one value and how many of the matched tasks have it.
type TaskFacet struct {
	Value string `json:"value"`
	Tasks int    `json:"tasks"`
}

// TaskOverviewEntry names one matched task.
type TaskOverviewEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Cron   string `json:"cron,omitempty"`
}

// OverviewTask is what the overview counts of one matched task.
type OverviewTask struct {
	TaskOverviewEntry
	Owner string // "you": only the requester's own tasks are ever counted
	Kind  string // recurring, one_time or run_now
	Model string
	Tags  []string
}

// ManageTasksOverviewBuilder counts matched tasks one at a time, so a large
// selection is never held in memory.
type ManageTasksOverviewBuilder struct {
	matched                                    int
	status, owner, kind, schedule, tags, model map[string]int
	sample                                     []TaskOverviewEntry
}

// Add counts one matched task.
func (b *ManageTasksOverviewBuilder) Add(t OverviewTask) {
	b.matched++
	count := func(m *map[string]int, v string) {
		if v = strings.TrimSpace(v); v == "" {
			return
		}
		if *m == nil {
			*m = map[string]int{}
		}
		(*m)[v]++
	}
	count(&b.status, t.Status)
	count(&b.owner, t.Owner)
	count(&b.kind, t.Kind)
	count(&b.schedule, t.Cron)
	count(&b.model, t.Model)
	for _, tag := range t.Tags {
		count(&b.tags, tag)
	}
	if len(b.sample) < maxOverviewSample {
		b.sample = append(b.sample, t.TaskOverviewEntry)
	}
}

// Overview returns the counts so far.
func (b *ManageTasksOverviewBuilder) Overview() *ManageTasksOverview {
	return &ManageTasksOverview{
		Matched: b.matched, Limit: MaxManagedTasks,
		ByStatus: topFacets(b.status), ByOwner: topFacets(b.owner), ByKind: topFacets(b.kind),
		BySchedule: topFacets(b.schedule), ByTag: topFacets(b.tags), ByModel: topFacets(b.model),
		Sample: b.sample,
	}
}

// topFacets lists the most common values first and folds the rest into one
// entry, so a cut list never reads as complete.
func topFacets(counts map[string]int) []TaskFacet {
	out := make([]TaskFacet, 0, len(counts))
	for v, n := range counts {
		out = append(out, TaskFacet{Value: v, Tasks: n})
	}
	slices.SortFunc(out, func(a, b TaskFacet) int {
		return cmp.Or(cmp.Compare(b.Tasks, a.Tasks), cmp.Compare(a.Value, b.Value))
	})
	if len(out) > maxOverviewFacetValues {
		rest := TaskFacet{Value: fmt.Sprintf("(%d other values)", len(out)-maxOverviewFacetValues)}
		for _, f := range out[maxOverviewFacetValues:] {
			rest.Tasks += f.Tasks
		}
		out = append(out[:maxOverviewFacetValues], rest)
	}
	return out
}

const manageTasksNarrowHint = "Narrow match (its query, tag and model combine), or name up to 25 tasks with task_ids."

const manageTasksOverviewNote = "The selector matches more tasks than one call may read or change, so no prompt is shown and nothing was changed. " +
	manageTasksNarrowHint + " The counts cover every matched task; sample lists only the first of them."

// TooManyTasksError refuses a change whose selector is over MaxManagedTasks.
// Nothing was changed; the message carries the overview.
type TooManyTasksError struct{ Overview *ManageTasksOverview }

func (e *TooManyTasksError) Error() string {
	o := e.Overview
	var b strings.Builder
	fmt.Fprintf(&b, "that selector matches %d tasks, above the %d-task limit for one approved change, so nothing was changed. %s", o.Matched, o.Limit, manageTasksNarrowHint)
	facet := func(name string, facets []TaskFacet) {
		if len(facets) == 0 {
			return
		}
		parts := make([]string, len(facets))
		for i, f := range facets {
			parts[i] = fmt.Sprintf("%s: %d", f.Value, f.Tasks)
		}
		fmt.Fprintf(&b, "\n- %s: %s", name, strings.Join(parts, "; "))
	}
	facet("By status", o.ByStatus)
	facet("By owner", o.ByOwner)
	facet("By kind", o.ByKind)
	facet("By schedule", o.BySchedule)
	facet("By tag", o.ByTag)
	facet("By model", o.ByModel)
	if len(o.Sample) > 0 {
		fmt.Fprintf(&b, "\n- The first %d:", len(o.Sample))
		for _, t := range o.Sample {
			fmt.Fprintf(&b, "\n  - %s (%s)", t.Name, t.ID)
		}
	}
	return b.String()
}
