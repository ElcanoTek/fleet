package httpapi

// FU-12 (QA #2102): the schedule_task card said a task made from chat runs
// "in the workspace's default time zone", because the chat server did not know
// FLEET_DEFAULT_TIMEZONE. main.go now hands it the zone the scheduler saves
// such a task with (WithTaskTimezone ← storage.TaskTimezoneFor); the stager
// snapshots it into the staged args, the card's summary names it, and the
// approval creates the task in it and says so. These tests pin that chain
// (the promote test on a database of its own); cmd/fleet's provider test pins
// the storage end.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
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
			reloaded, _ := approvalClientFields(approval.ToolName, approval.ArgsJSON, conv.ID, true, "")["summary"].(map[string]any)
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

// An interval such as every 30 minutes reads the same in every zone, so the
// confirmation names none, as the card names none (cadenceZone/cronzone).
func TestScheduleTaskConfirmationNamesNoZoneForAnInterval(t *testing.T) {
	t.Parallel()

	s := &Server{
		cfg: &config.Config{},
		scheduleTask: func(_ context.Context, req TaskScheduleRequest) (*TaskScheduleResult, error) {
			return &TaskScheduleResult{ID: "task-1", Status: "scheduled", Timezone: req.Timezone}, nil
		},
	}
	raw, _ := json.Marshal(scheduleTaskStagedArgs{
		ScheduleTaskParams: tools.ScheduleTaskParams{Prompt: "queue check", Cron: "*/30 * * * *"},
		Timezone:           "America/Sao_Paulo",
	})
	text, err := s.runStagedScheduleTask(context.Background(), &store.Approval{ToolName: tools.ScheduleTaskToolName, ArgsJSON: string(raw)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `Schedule: recurring (cron "*/30 * * * *")`; !strings.Contains(text, want) || strings.Contains(text, "time zone") {
		t.Errorf("confirmation = %q, want %q and no zone", text, want)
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

// The zone reaches a chat turn's stager the way production builds it: a
// server made with WithTaskTimezone (as cmd/fleet's serve does) and the turn's
// stager from newTurnStager, not one assembled by hand. Dropping the field
// from newTurnStager leaves the card without the zone and fails this.
func TestScheduleTaskZoneReachesTheChatTurnStager(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fs := newEnableMCPTestStore()
	srv := New(&config.Config{}, &fakeEngine{}, fs, WithTaskTimezone("America/Sao_Paulo"))
	defer srv.StopBackground()
	const user = "ana@example.com"
	conv, err := fs.CreateConversation(ctx, user, "weekday digest", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	a := srv.newTurnStager(ctx, conv, user, newTurnBuffer(conv.ID, "turn-1"))
	if got := a.StagedTaskTimezone(); got != "America/Sao_Paulo" {
		t.Errorf("the turn's stager reports zone %q, want the configured one", got)
	}
	id, err := a.Stage(tools.ScheduleTaskToolName, "call-1", `{"name":"Digest","prompt":"weekday digest","cron":"0 9 * * 1-5"}`)
	if err != nil {
		t.Fatal(err)
	}
	approval, _ := fs.GetApproval(ctx, user, id)
	if approval == nil {
		t.Fatalf("no approval staged for %q", id)
	}
	summary, _ := approvalClientFields(approval.ToolName, approval.ArgsJSON, conv.ID, true, "")["summary"].(map[string]any)
	if summary["timezone"] != "America/Sao_Paulo" {
		t.Errorf("card summary timezone = %v, want America/Sao_Paulo", summary["timezone"])
	}
}

// Promote-to-task stages its card with a stager of its own
// (handlePromoteToTask), which has to carry the zone too.
func TestPromoteToTask_CardNamesTheConfiguredZone(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	WithTaskTimezone("America/Sao_Paulo")(s)
	const user = "alice@x.com"
	seedUsers(t, s, user)
	conv := seedConv(t, s, user)
	s.agent = &fakeTurnEngine{recurringProposal: &agent.RecurringTaskProposal{
		Name:   "Weekday digest",
		Prompt: "Summarise yesterday's failed tasks.",
		Cron:   "0 9 * * 1-5",
	}}

	req := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/promote-to-task", nil)
	rec := httptest.NewRecorder()
	s.handlePromoteToTask(rec, req, conv.ID, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	appr := pendingScheduleApproval(t, s, user, conv.ID)
	if appr == nil {
		t.Fatal("expected a pending schedule_task approval to be staged")
	}
	var staged scheduleTaskStagedArgs
	if err := json.Unmarshal([]byte(appr.ArgsJSON), &staged); err != nil {
		t.Fatalf("staged args: %v", err)
	}
	if staged.Timezone != "America/Sao_Paulo" {
		t.Errorf("staged zone = %q, want America/Sao_Paulo", staged.Timezone)
	}
	var body struct {
		Approval map[string]any `json:"approval"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if summary, _ := body.Approval["summary"].(map[string]any); summary["timezone"] != "America/Sao_Paulo" {
		t.Errorf("card summary = %v, want timezone America/Sao_Paulo", body.Approval["summary"])
	}
}
