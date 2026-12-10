package httpapi

// FU-12 (QA #2102): the schedule_task card said a task made from chat runs
// "in the workspace's default time zone", because the chat server did not know
// FLEET_DEFAULT_TIMEZONE. main.go now hands it the zone the scheduler saves
// such a task with (WithTaskTimezone ← storage.TaskTimezoneFor); the stager
// snapshots it into the staged args, the card's summary names it, and the
// approval creates the task in it and says so. These tests pin that chain
// without a database; cmd/fleet's provider test pins the storage end.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func TestScheduleTaskCardNamesTheZoneTheTaskIsSavedWith(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// zone is what main.go configured (WithTaskTimezone); "" for none.
		zone string
		args string
		want string
	}{
		{"a configured default", "America/Sao_Paulo", `{"name":"Digest","prompt":"weekday digest","cron":"0 9 * * 1-5"}`, "America/Sao_Paulo"},
		{"the model cannot pick the zone", " America/Sao_Paulo ", `{"name":"Digest","prompt":"weekday digest","cron":"0 9 * * 1-5","timezone":"Asia/Tokyo"}`, "America/Sao_Paulo"},
		{"none configured", "", `{"name":"Digest","prompt":"weekday digest","cron":"0 9 * * 1-5"}`, ""},
		{"none configured drops the model's", "", `{"name":"Digest","prompt":"weekday digest","cron":"0 9 * * 1-5","timezone":"Asia/Tokyo"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var created TaskScheduleRequest
			s := &Server{
				cfg: &config.Config{},
				scheduleTask: func(_ context.Context, req TaskScheduleRequest) (*TaskScheduleResult, error) {
					created = req
					zone := req.Timezone
					if zone == "" {
						zone = "UTC" // the scheduler's own default, as TaskTimezoneFor("") gives it
					}
					return &TaskScheduleResult{ID: "task-1", Status: "scheduled", NextRun: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), Timezone: zone}, nil
				},
			}
			WithTaskTimezone(tc.zone)(s)

			fs := newEnableMCPTestStore()
			const user = "ana@example.com"
			conv, err := fs.CreateConversation(ctx, user, "weekday digest", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			sink := &eventSink{}
			stager := &approvalStager{ctx: ctx, store: fs, conversationID: conv.ID, userEmail: user, sink: sink, taskTimezone: s.taskTimezone}
			id, err := stager.Stage(tools.ScheduleTaskToolName, "call-1", tc.args)
			if err != nil {
				t.Fatal(err)
			}

			// The live card (the SSE event) and a reloaded one (the stored row)
			// name the same zone.
			var live map[string]any
			for i, name := range sink.names {
				if name == "tool.approval_required" {
					live, _ = sink.payloads[i].(map[string]any)["summary"].(map[string]any)
				}
			}
			approval, _ := fs.GetApproval(ctx, user, id)
			if approval == nil || live == nil {
				t.Fatalf("staged approval %v, live summary %v", approval, live)
			}
			reloaded, _ := approvalClientFields(approval.ToolName, approval.ArgsJSON, conv.ID, true)["summary"].(map[string]any)
			for which, summary := range map[string]map[string]any{"live": live, "reloaded": reloaded} {
				got, has := summary["timezone"]
				if tc.want == "" {
					if has {
						t.Errorf("%s card names zone %v, want none", which, got)
					}
				} else if got != tc.want {
					t.Errorf("%s card zone = %v, want %q", which, got, tc.want)
				}
			}

			// Approving creates the task in the zone the card named, and the
			// confirmation the model and the person read names it.
			text, err := s.runStagedScheduleTask(ctx, approval, nil)
			if err != nil {
				t.Fatal(err)
			}
			if created.Timezone != tc.want {
				t.Errorf("task created in zone %q, want %q (the card's)", created.Timezone, tc.want)
			}
			wantZone := tc.want
			if wantZone == "" {
				wantZone = "UTC"
			}
			if want := `Schedule: recurring (cron "0 9 * * 1-5", time zone ` + wantZone + `)`; !strings.Contains(text, want) {
				t.Errorf("confirmation missing %q:\n%s", want, text)
			}
		})
	}
}

// A cron with an inline CRON_TZ= prefix fires in the prefix's zone whatever
// the task's own is (internal/cron), so the confirmation does not name the
// task's zone beside it; the card reads the prefix itself (cronInZone).
func TestScheduleTaskConfirmationLeavesACronTZPrefixToNameItsZone(t *testing.T) {
	t.Parallel()

	s := &Server{
		cfg: &config.Config{},
		scheduleTask: func(_ context.Context, req TaskScheduleRequest) (*TaskScheduleResult, error) {
			return &TaskScheduleResult{ID: "task-1", Status: "scheduled", Timezone: req.Timezone}, nil
		},
	}
	raw, _ := json.Marshal(scheduleTaskStagedArgs{
		ScheduleTaskParams: tools.ScheduleTaskParams{Prompt: "tokyo digest", Cron: "CRON_TZ=Asia/Tokyo 0 9 * * *"},
		Timezone:           "America/Sao_Paulo",
	})
	approval := &store.Approval{ToolName: tools.ScheduleTaskToolName, ArgsJSON: string(raw)}
	text, err := s.runStagedScheduleTask(context.Background(), approval, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `Schedule: recurring (cron "CRON_TZ=Asia/Tokyo 0 9 * * *")`; !strings.Contains(text, want) || strings.Contains(text, "time zone") {
		t.Errorf("confirmation = %q, want %q and no other zone", text, want)
	}
	if summary := summarizeScheduleTaskInput(tools.ScheduleTaskToolName, string(raw)); summary["timezone"] != "America/Sao_Paulo" {
		t.Errorf("summary zone = %v, want the task's own (the card reads the prefix)", summary["timezone"])
	}
}
