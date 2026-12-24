package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"
)

func TestManageTasksOverviewIsBounded(t *testing.T) {
	t.Parallel()
	var b ManageTasksOverviewBuilder
	const n = 60
	for i := range n {
		b.Add(OverviewTask{
			TaskOverviewEntry: TaskOverviewEntry{ID: fmt.Sprint("id-", i), Name: fmt.Sprint("job ", i), Status: "scheduled", Cron: fmt.Sprintf("%d * * * *", i)},
			Owner:             "you", Kind: "recurring", Tags: []string{"all", " "},
		})
	}
	o := b.Overview()
	if o.Matched != n || o.Limit != MaxManagedTasks || len(o.Sample) != maxOverviewSample || o.ByModel == nil || len(o.ByModel) != 0 {
		t.Fatalf("%+v", o)
	}
	if len(o.BySchedule) != maxOverviewFacetValues+1 {
		t.Fatalf("schedules: %v", o.BySchedule)
	}
	if last := o.BySchedule[maxOverviewFacetValues]; last != (TaskFacet{Value: "(50 other values)", Tasks: 50}) {
		t.Errorf("the cut tail reads as %v", last)
	}
	if len(o.ByTag) != 1 || o.ByTag[0] != (TaskFacet{Value: "all", Tasks: n}) {
		t.Errorf("tags: %v", o.ByTag)
	}
	msg := (&TooManyTasksError{Overview: o}).Error()
	for _, want := range []string{"matches 60 tasks, above the 25-task limit", "nothing was changed", "By kind: recurring: 60", "job 24 (id-24)"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "By model") || strings.Contains(msg, "id-25") {
		t.Errorf("error:\n%s", msg)
	}
}

func TestManageTasksToolRunShow_Overview(t *testing.T) {
	t.Parallel()
	var b ManageTasksOverviewBuilder
	b.Add(OverviewTask{TaskOverviewEntry: TaskOverviewEntry{ID: "a", Name: "Job", Status: "pending"}})
	ctx := WithManageTasksShowHandler(context.Background(), func(context.Context, ManageTasksParams) (*ManageTasksShowResult, error) {
		return &ManageTasksShowResult{Overview: b.Overview()}, nil
	})
	resp, err := NewManageTasksTool().Run(ctx, fantasy.ToolCall{ID: "c", Name: ManageTasksToolName, Input: `{"action":"show","match":{"query":"x"}}`})
	if err != nil || resp.IsError {
		t.Fatalf("%+v, %v", resp, err)
	}
	var got ManageTasksShowResult
	if err := json.Unmarshal([]byte(resp.Content), &got); err != nil {
		t.Fatal(err)
	}
	if got.Tasks == nil || len(got.Tasks) != 0 || got.Overview == nil || got.Overview.Matched != 1 || got.Note != manageTasksOverviewNote {
		t.Fatalf("%s", resp.Content)
	}
}
