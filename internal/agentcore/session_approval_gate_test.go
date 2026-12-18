package agentcore

import (
	"strings"
	"testing"
)

// sentinelStager returns a fixed value from Stage to drive the gate's
// session-pre-approval branches (#300).
type sentinelStager struct{ ret string }

func (s sentinelStager) Stage(_, _, _ string) (string, error)           { return s.ret, nil }
func (s sentinelStager) StageSuggestion(string) (string, string, error) { return "", "", nil }

func TestEmailGate_SessionPreApprovedRunsNormally(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: PreApprovedSentinel})
	blocked, _ := o.checkEmailSafety("mcp_sendgrid_send_email", "call-1", `{"to":"a@b.com","content":"hi"}`, nil)
	if blocked {
		t.Fatal("a session pre-approved send must NOT be blocked — it should run through the normal tool path")
	}
}

func TestEmailGate_SessionPreDeniedBlocks(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: PreDeniedSentinel})
	blocked, msg := o.checkEmailSafety("mcp_sendgrid_send_email", "call-1", `{"to":"a@b.com"}`, nil)
	if !blocked || !strings.Contains(msg, "APPROVAL_DENIED") {
		t.Fatalf("pre-denied send: blocked=%v msg=%q, want blocked + APPROVAL_DENIED", blocked, msg)
	}
}

func TestEmailGate_NormalStagingUnchanged(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: "approval-xyz"})
	blocked, msg := o.checkEmailSafety("mcp_sendgrid_send_email", "call-1", `{"to":"a@b.com"}`, nil)
	if !blocked || !strings.Contains(msg, "approval_id=approval-xyz") {
		t.Fatalf("normal staging: blocked=%v msg=%q, want APPROVAL_REQUIRED with the id", blocked, msg)
	}
}

func TestScheduleTaskGate_StagesForApproval(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: "appr-sched"})
	blocked, msg := o.checkScheduleTaskSafety("schedule_task", "call-1",
		`{"name":"weekly report","prompt":"summarize the week","cron":"0 9 * * MON"}`)
	if !blocked {
		t.Fatal("schedule_task must always block (the approval card is the feature)")
	}
	if !strings.Contains(msg, "APPROVAL_REQUIRED") || !strings.Contains(msg, "appr-sched") {
		t.Fatalf("schedule_task staging msg=%q, want APPROVAL_REQUIRED with the approval id", msg)
	}
}

// zoneStager is a sentinelStager that knows the zone a staged task will be
// saved with (TaskZoneReporter), as the chat stager does.
type zoneStager struct {
	sentinelStager
	zone string
}

func (s zoneStager) StagedTaskTimezone() string { return s.zone }

// FU-12 (QA #2102): the model is told to summarize "when it runs" but never
// learned the zone the task's cron is read in, so it said "every weekday at
// 9:00" with no zone, which the user reads as their own. The staging message
// now names the zone the task will be saved with.
func TestScheduleTaskGate_NamesTheZoneTheCronIsReadIn(t *testing.T) {
	const note = "Its cron is read in the time zone America/Sao_Paulo"
	for _, tc := range []struct {
		name  string
		sink  ApprovalStager
		args  string
		named bool
	}{
		{"a recurring task names the zone", zoneStager{sentinelStager{ret: "appr-1"}, "America/Sao_Paulo"}, `{"prompt":"digest","cron":"0 9 * * MON-FRI"}`, true},
		{"a CRON_TZ= prefix names its own", zoneStager{sentinelStager{ret: "appr-2"}, "America/Sao_Paulo"}, `{"prompt":"digest","cron":"CRON_TZ=Asia/Tokyo 0 9 * * *"}`, false},
		{"an interval reads the same everywhere, as on the card", zoneStager{sentinelStager{ret: "appr-5"}, "America/Sao_Paulo"}, `{"prompt":"digest","cron":"*/30 * * * *"}`, false},
		{"a CRON_TZ=Local prefix is read in the task's zone", zoneStager{sentinelStager{ret: "appr-6"}, "America/Sao_Paulo"}, `{"prompt":"digest","cron":"CRON_TZ=Local 0 9 * * *"}`, true},
		{"a one-time task is a moment, not a clock time", zoneStager{sentinelStager{ret: "appr-3"}, "America/Sao_Paulo"}, `{"prompt":"digest","run_at":"2026-12-11T09:00:00Z"}`, false},
		{"a stager that does not know the zone says nothing", sentinelStager{ret: "appr-4"}, `{"prompt":"digest","cron":"0 9 * * MON-FRI"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOrchestrationState(NewLogSession())
			o.setApprovalSink(tc.sink)
			blocked, msg := o.checkScheduleTaskSafety("schedule_task", "call-1", tc.args)
			if !blocked || !strings.HasPrefix(msg, "APPROVAL_REQUIRED: the scheduled task has been staged") {
				t.Fatalf("blocked=%v msg=%q, want a staged card", blocked, msg)
			}
			if got := strings.Contains(msg, note); got != tc.named {
				t.Fatalf("zone named = %v, want %v: %q", got, tc.named, msg)
			}
			if !tc.named && strings.Contains(msg, "time zone") {
				t.Fatalf("no zone expected: %q", msg)
			}
		})
	}
}

func TestScheduleTaskGate_UnavailableWithoutSink(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	// No approval sink wired (e.g. scheduled mode). Must NOT pass through to the
	// guarded-error Run, and must NOT loop — a clear unavailable message.
	blocked, msg := o.checkScheduleTaskSafety("schedule_task", "call-1", `{"prompt":"x"}`)
	if !blocked || !strings.Contains(msg, "SCHEDULE_TASK_UNAVAILABLE") {
		t.Fatalf("no-sink schedule_task: blocked=%v msg=%q, want blocked + SCHEDULE_TASK_UNAVAILABLE", blocked, msg)
	}
}

func TestScheduleTaskGate_IgnoresOtherTools(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: "appr-x"})
	if blocked, _ := o.checkScheduleTaskSafety("bash", "call-1", `{"command":"ls"}`); blocked {
		t.Fatal("schedule_task gate must ignore non-schedule_task tools")
	}
}

func TestBashGate_SessionPreApprovedRunsNormally(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: PreApprovedSentinel})
	// "git push" is risky → would normally stage; the sentinel lets it run.
	blocked, _ := o.checkBashSafety("bash", "call-1", `{"command":"git push origin main"}`, nil)
	if blocked {
		t.Fatal("a session pre-approved risky bash must NOT be blocked")
	}
}

func TestBashGate_SessionPreDeniedBlocks(t *testing.T) {
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sentinelStager{ret: PreDeniedSentinel})
	blocked, msg := o.checkBashSafety("bash", "call-1", `{"command":"git push origin main"}`, nil)
	if !blocked || !strings.Contains(msg, "APPROVAL_DENIED") {
		t.Fatalf("pre-denied bash: blocked=%v msg=%q, want blocked + APPROVAL_DENIED", blocked, msg)
	}
}
