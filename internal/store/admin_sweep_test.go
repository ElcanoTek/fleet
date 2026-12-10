package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAdminSweepDeadWork_PatrolSignalsAndPause(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()

	// 1. High-burn unattended patrol + simulation patrol in separate chats, plus duplicate patrols in one chat.
	burnChat, err := s.CreateConversation(ctx, "owner@client.example", "Runaway Patrol", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	burnSched, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: burnChat.ID,
		UserEmail:      "owner@client.example",
		Title:          "Every-2h Patrol",
		Prompt:         "Check deals",
		CronExpr:       "0 */2 * * *",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < 4; i++ {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO sched.chat_schedule_runs (schedule_id, run_number, trigger_kind, outcome, fired_at)
			 VALUES ($1, $2, 'schedule', 'queued', $3)`,
			burnSched.ID, i+1, now.Add(-time.Duration(i+1)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO turn_metrics (conversation_id, user_email, completed_at, cost_usd, prompt_tokens, completion_tokens)
		 VALUES ($1, $2, $3, 75.50, 100000, 5000)`,
		burnChat.ID, "owner@client.example", now.Unix()-3600); err != nil {
		t.Fatal(err)
	}

	// Duplicate patrols sharing one conversation.
	dupChat, err := s.CreateConversation(ctx, "owner@client.example", "Shared Opti Chat", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	dupA, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: dupChat.ID,
		UserEmail:      "owner@client.example",
		Title:          "Morning Opt A",
		Prompt:         "Run opt A",
		CronExpr:       "0 8 * * 1-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: dupChat.ID,
		UserEmail:      "owner@client.example",
		Title:          "Morning Opt B",
		Prompt:         "Run opt B",
		CronExpr:       "0 8 * * 1-5",
		AllowMultiple:  true,
	}); err != nil {
		t.Fatal(err)
	}

	// Healthy patrol (low spend, no errors, recent human message).
	okChat, err := s.CreateConversation(ctx, "owner@client.example", "Healthy Patrol", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: okChat.ID,
		UserEmail:      "owner@client.example",
		Title:          "Healthy Daily",
		Prompt:         "Brief me",
		CronExpr:       "0 9 * * 1-5",
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := s.AdminSweepDeadWork(ctx, SweepOptions{LookbackDays: 14})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if rep.TotalActivePatrols != 4 {
		t.Fatalf("TotalActivePatrols = %d, want 4", rep.TotalActivePatrols)
	}
	if rep.FlaggedCount != 3 {
		t.Fatalf("FlaggedCount = %d, want 3 (burn + 2 duplicates); got %+v", rep.FlaggedCount, rep.Candidates)
	}
	if rep.Candidates[0].ID != burnSched.ID || rep.Candidates[0].Severity != SweepSeverityHigh {
		t.Fatalf("top candidate = %+v, want burnSched high", rep.Candidates[0])
	}
	if !strings.Contains(rep.Candidates[0].SuggestedNote, "credits and usage limits") ||
		!strings.Contains(rep.Candidates[0].SuggestedNote, "overage") {
		t.Fatalf("SuggestedNote missing credits/overage warning: %q", rep.Candidates[0].SuggestedNote)
	}

	// Politely pause the burn patrol + one duplicate with a pinned note.
	pauseRes, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
		Items: []SweepPauseItem{
			{Kind: SweepKindPatrol, ID: burnSched.ID},
			{Kind: SweepKindPatrol, ID: dupA.ID[:8]},
		},
		Reason:  "Dead-task sweep cleanup",
		PinNote: true,
	})
	if err != nil {
		t.Fatalf("AdminSweepPause: %v", err)
	}
	if pauseRes.PausedCount != 2 || pauseRes.FailedCount != 0 {
		t.Fatalf("pauseRes = %+v, want 2 paused 0 failed", pauseRes)
	}
	for _, r := range pauseRes.Results {
		if !r.Paused || !r.NotePinned {
			t.Fatalf("expected paused + note pinned, got %+v", r)
		}
	}
	note, err := s.GetAdminNote(ctx, burnChat.ID)
	if err != nil || note == nil {
		t.Fatalf("GetAdminNote = %+v, %v", note, err)
	}
	if !strings.Contains(note.Text, "overage") {
		t.Fatalf("pinned note = %q, want overage reminder", note.Text)
	}
	gotSched, err := s.AdminGetChatSchedule(ctx, burnSched.ID)
	if err != nil || gotSched.Status != ChatScheduleStatusPaused {
		t.Fatalf("after pause status = %+v, %v", gotSched, err)
	}

	// Re-pausing is idempotent.
	again, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
		Items:   []SweepPauseItem{{Kind: SweepKindPatrol, ID: burnSched.ID}},
		Reason:  "Repeat check",
		PinNote: false,
	})
	if err != nil || !again.Results[0].AlreadyPaused {
		t.Fatalf("idempotent pause = %+v, %v", again, err)
	}
}

// sweepTaskRow is one sched.tasks occurrence of a recurring lineage, seeded
// directly: the store reads the scheduler's table, it does not own it.
type sweepTaskRow struct {
	status    string
	age       time.Duration // created (and, unless live, completed) this long ago
	spawned   bool
	parked    bool
	parkWhy   string
	runResult string // run_outcome; "" leaves it NULL
}

// seedSweepLineage inserts rows oldest first, so the last row is the
// lineage's newest occurrence, and returns the lineage key.
func seedSweepLineage(t *testing.T, s *Store, title string, rows ...sweepTaskRow) string {
	t.Helper()
	ctx := context.Background()
	lineage := ""
	now := time.Now().UTC()
	for i, r := range rows {
		var id string
		if err := s.db.QueryRowContext(ctx, `SELECT gen_random_uuid()::text`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			lineage = id
		}
		created := now.Add(-r.age)
		var completed, parkedAt, outcome, parkWhy any
		if r.status != "scheduled" && r.status != "pending" && r.status != "running" {
			completed = created.Add(time.Minute)
		}
		if r.parked {
			parkedAt = created.Add(2 * time.Minute)
			parkWhy = r.parkWhy
		}
		if r.runResult != "" {
			outcome = r.runResult
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO sched.tasks (id, prompt, priority, status, created_at, completed_at, recurrence,
			                         title, lineage_id, recurrence_spawned, recurrence_parked_at,
			                         recurrence_parked_reason, run_outcome)
			VALUES ($1, 'Pull the daily report', 0, $2, $3, $4, '0 9 * * *', $5, $6, $7, $8, $9, $10)`,
			id, r.status, created, completed, title, lineage, r.spawned, parkedAt, parkWhy, outcome); err != nil {
			t.Fatalf("seed %s row %d: %v", title, i, err)
		}
	}
	return lineage
}

func sweepCandidateByID(rep SweepReport, id string) (SweepCandidate, bool) {
	for _, c := range rep.Candidates {
		if c.ID == id {
			return c, true
		}
	}
	return SweepCandidate{}, false
}

func taskPauseAudits(t *testing.T, s *Store, lineage string) int {
	t.Helper()
	acts, err := s.ListAdminActions(context.Background(), "", 1000)
	if err != nil {
		t.Fatalf("ListAdminActions: %v", err)
	}
	n := 0
	for _, a := range acts {
		if a.Action == "task_pause" && a.ScheduleID == lineage {
			n++
		}
	}
	return n
}

// A recurring task an administrator paused is stopped work: the next scan
// must not flag it again, and pausing it again changes and records nothing.
func TestAdminSweepDeadWork_PausedRecurringTaskIsNotFlaggedAgain(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()

	failing := seedSweepLineage(t, s, "Failing daily report",
		sweepTaskRow{status: "error", age: 72 * time.Hour, spawned: true},
		sweepTaskRow{status: "error", age: 48 * time.Hour, spawned: true},
		sweepTaskRow{status: "error", age: 24 * time.Hour, spawned: true},
		sweepTaskRow{status: "scheduled", age: time.Hour},
	)
	healthy := seedSweepLineage(t, s, "Healthy daily report",
		sweepTaskRow{status: "success", age: 24 * time.Hour, spawned: true},
		sweepTaskRow{status: "scheduled", age: time.Hour},
	)

	before, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if before.TotalActiveTasks != 2 || before.FlaggedCount != 1 {
		t.Fatalf("before pause: total=%d flagged=%d, want 2 and 1; %+v", before.TotalActiveTasks, before.FlaggedCount, before.Candidates)
	}
	if c, ok := sweepCandidateByID(before, failing); !ok || c.Severity != SweepSeverityHigh {
		t.Fatalf("before pause: failing lineage candidate = %+v (found %v), want high", c, ok)
	}

	first, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
		Items:  []SweepPauseItem{{Kind: SweepKindTask, ID: failing}},
		Reason: "Dead-task sweep cleanup",
	})
	if err != nil {
		t.Fatalf("AdminSweepPause: %v", err)
	}
	if first.PausedCount != 1 || !first.Results[0].Paused || first.Results[0].CancelledRuns != 1 {
		t.Fatalf("first pause = %+v, want 1 paused with 1 cancelled run", first)
	}

	after, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if c, ok := sweepCandidateByID(after, failing); ok {
		t.Fatalf("after pause: the paused lineage is flagged again: %+v", c)
	}
	if after.TotalActiveTasks != 1 || after.FlaggedCount != 0 {
		t.Fatalf("after pause: total=%d flagged=%d, want 1 and 0; %+v", after.TotalActiveTasks, after.FlaggedCount, after.Candidates)
	}
	withHealthy, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask, IncludeHealthy: true})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if _, ok := sweepCandidateByID(withHealthy, healthy); !ok {
		t.Fatalf("include-healthy scan lost the live lineage: %+v", withHealthy.Candidates)
	}
	if c, ok := sweepCandidateByID(withHealthy, failing); ok {
		t.Fatalf("include-healthy scan lists the paused lineage as live work: %+v", c)
	}

	again, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
		Items:  []SweepPauseItem{{Kind: SweepKindTask, ID: failing}},
		Reason: "Repeat sweep",
	})
	if err != nil {
		t.Fatalf("AdminSweepPause again: %v", err)
	}
	if again.PausedCount != 0 || again.Results[0].Paused || !again.Results[0].AlreadyPaused {
		t.Fatalf("second pause = %+v, want already paused and nothing paused", again)
	}
	if n := taskPauseAudits(t, s, failing); n != 1 {
		t.Fatalf("task_pause audit rows = %d, want 1 (a pause that changed nothing records nothing)", n)
	}
	var why string
	if err := s.db.QueryRowContext(ctx, `
		SELECT recurrence_parked_reason FROM sched.tasks
		 WHERE lineage_id = $1 ORDER BY created_at DESC LIMIT 1`, failing).Scan(&why); err != nil {
		t.Fatal(err)
	}
	if why != "Dead-task sweep cleanup" {
		t.Fatalf("park reason = %q, want the first pause's reason kept", why)
	}
}

// What the scan makes of a lineage depends on where the lineage stands now,
// its newest occurrence, and not on a park stamp somewhere in its history.
func TestAdminSweepDeadWork_RecurringLineageStates(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()

	// Two dead-letters in a row: the breaker parked the chain. It is stopped
	// (nothing to pause), but an operator replay resumes it, so the scan
	// reports the park and nothing else.
	breaker := seedSweepLineage(t, s, "Breaker-parked report",
		sweepTaskRow{status: "success", age: 96 * time.Hour, spawned: true},
		sweepTaskRow{status: "dead_lettered", age: 72 * time.Hour, spawned: true},
		sweepTaskRow{status: "dead_lettered", age: 48 * time.Hour, spawned: true},
		sweepTaskRow{status: "dead_lettered", age: 24 * time.Hour, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
	)
	// Parked once, resumed, and since ended on its own (run budget spent):
	// the old stamp no longer describes the lineage.
	ended := seedSweepLineage(t, s, "Resumed then ended report",
		sweepTaskRow{status: "dead_lettered", age: 120 * time.Hour, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
		sweepTaskRow{status: "success", age: 48 * time.Hour, spawned: true},
		sweepTaskRow{status: "success", age: 24 * time.Hour, spawned: true},
	)
	// Parked once, resumed, and failing again now: live, and flagged as such.
	resumed := seedSweepLineage(t, s, "Resumed and failing report",
		sweepTaskRow{status: "dead_lettered", age: 120 * time.Hour, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
		sweepTaskRow{status: "success", age: 96 * time.Hour, spawned: true, runResult: "blocked"},
		sweepTaskRow{status: "success", age: 72 * time.Hour, spawned: true, runResult: "blocked"},
		sweepTaskRow{status: "success", age: 48 * time.Hour, spawned: true, runResult: "blocked"},
		sweepTaskRow{status: "scheduled", age: time.Hour},
	)

	rep, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}

	c, ok := sweepCandidateByID(rep, breaker)
	if !ok {
		t.Fatalf("breaker-parked lineage missing: %+v", rep.Candidates)
	}
	if c.Status != "parked" || c.Severity != SweepSeverityLow || len(c.Signals) != 1 || c.Signals[0].Code != "already_parked" {
		t.Fatalf("breaker-parked lineage = %+v, want status parked with only already_parked (low)", c)
	}
	if c, ok := sweepCandidateByID(rep, ended); ok {
		t.Fatalf("a lineage that ended after being resumed is still listed: %+v", c)
	}
	c, ok = sweepCandidateByID(rep, resumed)
	if !ok {
		t.Fatalf("resumed failing lineage missing: %+v", rep.Candidates)
	}
	if c.Status != "scheduled" || c.Severity != SweepSeverityHigh {
		t.Fatalf("resumed failing lineage = %+v, want scheduled and high", c)
	}
	for _, sig := range c.Signals {
		if sig.Code == "already_parked" {
			t.Fatalf("resumed lineage still reads as parked: %+v", c.Signals)
		}
	}
	if rep.TotalActiveTasks != 1 {
		t.Fatalf("TotalActiveTasks = %d, want 1 (only the resumed lineage is live)", rep.TotalActiveTasks)
	}

	// Pausing the breaker-parked lineage changes nothing: no audit row, and
	// the breaker's reason (what the owner reads) is kept.
	res, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
		Items:  []SweepPauseItem{{Kind: SweepKindTask, ID: breaker}},
		Reason: "Dead-task sweep cleanup",
	})
	if err != nil {
		t.Fatalf("AdminSweepPause: %v", err)
	}
	if !res.Results[0].AlreadyPaused || res.Results[0].Paused {
		t.Fatalf("pause of a breaker-parked lineage = %+v, want already paused", res.Results[0])
	}
	if n := taskPauseAudits(t, s, breaker); n != 0 {
		t.Fatalf("task_pause audit rows = %d, want 0", n)
	}
	var why string
	if err := s.db.QueryRowContext(ctx, `
		SELECT recurrence_parked_reason FROM sched.tasks
		 WHERE lineage_id = $1 ORDER BY created_at DESC LIMIT 1`, breaker).Scan(&why); err != nil {
		t.Fatal(err)
	}
	if why != "two consecutive dead-letters" {
		t.Fatalf("park reason = %q, want the breaker's kept", why)
	}
}

// Pausing while the newest occurrence is still running parks that occurrence
// (it finishes but spawns no successor): the pause counts, and the lineage
// leaves the scan at once rather than when the run ends.
func TestAdminSweepDeadWork_PausedMidRunLeavesTheScan(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()

	lineage := seedSweepLineage(t, s, "Report paused mid-run",
		sweepTaskRow{status: "error", age: 72 * time.Hour, spawned: true},
		sweepTaskRow{status: "error", age: 48 * time.Hour, spawned: true},
		sweepTaskRow{status: "error", age: 24 * time.Hour, spawned: true},
		sweepTaskRow{status: "running", age: time.Minute},
	)
	res, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
		Items:  []SweepPauseItem{{Kind: SweepKindTask, ID: lineage}},
		Reason: "Dead-task sweep cleanup",
	})
	if err != nil {
		t.Fatalf("AdminSweepPause: %v", err)
	}
	if !res.Results[0].Paused || res.Results[0].AlreadyPaused || res.Results[0].CancelledRuns != 0 {
		t.Fatalf("pause mid-run = %+v, want paused with no run cancelled", res.Results[0])
	}
	if n := taskPauseAudits(t, s, lineage); n != 1 {
		t.Fatalf("task_pause audit rows = %d, want 1", n)
	}

	rep, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if c, ok := sweepCandidateByID(rep, lineage); ok {
		t.Fatalf("lineage paused mid-run is still flagged: %+v", c)
	}
	if rep.TotalActiveTasks != 0 {
		t.Fatalf("TotalActiveTasks = %d, want 0", rep.TotalActiveTasks)
	}
}
