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
	// newChain starts a chain of its own, as a clone into the lineage does:
	// no previous_occurrence_id. Otherwise the row continues the chain of
	// the row seeded before it, as the scheduler's spawn does.
	newChain bool
}

// seedSweepLineage inserts rows oldest first, so the last row is the
// lineage's newest occurrence, and returns the lineage key.
func seedSweepLineage(t *testing.T, s *Store, title string, rows ...sweepTaskRow) string {
	t.Helper()
	ctx := context.Background()
	lineage := ""
	var prev any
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
		switch r.status {
		case "success", "error", "dead_lettered", "cancelled":
			completed = created.Add(time.Minute)
		}
		if r.parked {
			parkedAt = created.Add(2 * time.Minute)
			parkWhy = r.parkWhy
		}
		if r.runResult != "" {
			outcome = r.runResult
		}
		if r.newChain {
			prev = nil
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO sched.tasks (id, prompt, priority, status, created_at, completed_at, recurrence,
			                         title, lineage_id, recurrence_spawned, recurrence_parked_at,
			                         recurrence_parked_reason, run_outcome, previous_occurrence_id)
			VALUES ($1, 'Pull the daily report', 0, $2, $3, $4, '0 9 * * *', $5, $6, $7, $8, $9, $10, $11)`,
			id, r.status, created, completed, title, lineage, r.spawned, parkedAt, parkWhy, outcome, prev); err != nil {
			t.Fatalf("seed %s row %d: %v", title, i, err)
		}
		prev = id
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

// lineageSnapshot is every row of a lineage as the pause could change it.
func lineageSnapshot(t *testing.T, s *Store, lineage string) string {
	t.Helper()
	var snap string
	if err := s.db.QueryRowContext(context.Background(), `
		SELECT string_agg(concat_ws('|', id, status, recurrence_spawned, recurrence_parked_at, recurrence_parked_reason), ',' ORDER BY id)
		  FROM sched.tasks WHERE lineage_id = $1`, lineage).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

// Whether the scan lists a lineage, and whether a pause changes it, depends
// on whether any of its occurrences can still run or carry a chain on, on
// any branch: not on its newest row, and not on a park stamp, which the
// breaker and an administrator's pause both write.
func TestAdminSweepDeadWork_RecurringLineageStates(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const h = time.Hour
	adminParked := sweepTaskRow{spawned: true, parked: true, parkWhy: "Dead-task sweep cleanup"}
	with := func(r sweepTaskRow, status string, age time.Duration) sweepTaskRow {
		r.status, r.age = status, age
		return r
	}

	cases := []struct {
		name string
		rows []sweepTaskRow
		// live: some occurrence can still run or spawn, so the scan counts
		// it, and a pause stops it, cancelling that many waiting runs. A live
		// lineage is flagged (high: every failing case here is) and listed
		// unless clean: nothing on its live branches has failed.
		live      bool
		clean     bool
		cancelled int
	}{
		{
			name: "two dead-letters in a row: the breaker parked it",
			rows: []sweepTaskRow{
				{status: "success", age: 96 * h, spawned: true},
				{status: "dead_lettered", age: 72 * h, spawned: true},
				{status: "dead_lettered", age: 48 * h, spawned: true},
				{status: "dead_lettered", age: 24 * h, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
			},
		},
		{
			name: "resumed after a park, then ended on its own",
			rows: []sweepTaskRow{
				{status: "dead_lettered", age: 120 * h, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
				{status: "success", age: 48 * h, spawned: true, newChain: true},
				{status: "success", age: 24 * h, spawned: true},
			},
		},
		{
			name: "resumed after a park, failing again",
			rows: []sweepTaskRow{
				{status: "dead_lettered", age: 120 * h, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
				{status: "success", age: 96 * h, spawned: true, runResult: "blocked", newChain: true},
				{status: "success", age: 72 * h, spawned: true, runResult: "blocked"},
				{status: "success", age: 48 * h, spawned: true, runResult: "blocked"},
				{status: "scheduled", age: h},
			},
			live: true, cancelled: 1,
		},
		{
			// A clone joins its source's lineage, and the source keeps
			// running: the newer branch's park does not stop the older one.
			name: "an older branch still scheduled, a newer clone parked by the breaker",
			rows: []sweepTaskRow{
				{status: "error", age: 96 * h, spawned: true},
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 60 * h, spawned: true},
				{status: "scheduled", age: 50 * h},
				{status: "dead_lettered", age: 30 * h, spawned: true, newChain: true},
				{status: "dead_lettered", age: 10 * h, spawned: true, parked: true, parkWhy: "two consecutive dead-letters"},
			},
			live: true, cancelled: 1,
		},
		{
			name: "paused mid-run, and that run then dead-lettered",
			rows: []sweepTaskRow{
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
				with(adminParked, "dead_lettered", h),
			},
		},
		{
			// Still runs once more, so there is something to pause: the retry.
			name: "paused mid-run, and that run was queued for a retry",
			rows: []sweepTaskRow{
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
				with(adminParked, "pending", h),
			},
			live: true, cancelled: 1,
		},
		{
			name: "ended on its own (run count or end date)",
			rows: []sweepTaskRow{
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
			},
		},
		{
			name: "next run cancelled by its owner",
			rows: []sweepTaskRow{
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
				{status: "cancelled", age: h},
			},
		},
		{
			// Nothing scheduled, but the run in flight spawns the next one
			// when it finishes: the pause claims its credit, cancelling nothing.
			name: "failing, with a run in flight and nothing scheduled yet",
			rows: []sweepTaskRow{
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
				{status: "running", age: time.Minute},
			},
			live: true,
		},
		{
			// Finished, its successor not spawned yet: ReconcileRecurrences
			// will spawn it unless the pause claims the credit first.
			name: "failing, the last run finished and its successor not spawned yet",
			rows: []sweepTaskRow{
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h},
			},
			live: true,
		},
		{
			// The pause cancelled the next run; a clone then restarted the
			// schedule as a new chain in the same lineage. The paused chain's
			// failures are not the new chain's: counted, not flagged, so a
			// sweep does not pause the fixed schedule before its first run.
			name: "paused, then restarted by a clone into the same lineage",
			rows: []sweepTaskRow{
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
				with(adminParked, "cancelled", 2*h),
				{status: "scheduled", age: 10 * time.Minute, newChain: true},
			},
			live: true, clean: true, cancelled: 1,
		},
		{
			name: "restarted by a clone that has failed since",
			rows: []sweepTaskRow{
				{status: "error", age: 72 * h, spawned: true},
				{status: "error", age: 48 * h, spawned: true},
				{status: "error", age: 24 * h, spawned: true},
				with(adminParked, "cancelled", 6*h),
				{status: "error", age: 5 * h, spawned: true, newChain: true},
				{status: "scheduled", age: h},
			},
			live: true, cancelled: 1,
		},
		{
			// A replay continues its own chain (the replayed row keeps its
			// predecessor), so that chain's earlier failures still count.
			name: "parked by the breaker, then replayed",
			rows: []sweepTaskRow{
				{status: "error", age: 96 * h, spawned: true},
				{status: "error", age: 72 * h, spawned: true},
				{status: "dead_lettered", age: 48 * h, spawned: true},
				{status: "pending", age: 24 * h},
			},
			live: true, cancelled: 1,
		},
	}

	lineages := make([]string, len(cases))
	wantTotal := 0
	for i, tc := range cases {
		lineages[i] = seedSweepLineage(t, s, tc.name, tc.rows...)
		if tc.live {
			wantTotal++
		}
	}

	rep, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if rep.TotalActiveTasks != wantTotal {
		t.Errorf("TotalActiveTasks = %d, want %d (the live lineages)", rep.TotalActiveTasks, wantTotal)
	}
	for i, tc := range cases {
		c, listed := sweepCandidateByID(rep, lineages[i])
		switch wantListed := tc.live && !tc.clean; {
		case listed != wantListed:
			t.Errorf("%s: listed = %v, want %v; %+v", tc.name, listed, wantListed, c)
		case listed && c.Severity != SweepSeverityHigh:
			t.Errorf("%s: severity = %q, want high; %+v", tc.name, c.Severity, c.Signals)
		}
	}

	for i, tc := range cases {
		before := lineageSnapshot(t, s, lineages[i])
		res, err := s.AdminSweepPause(ctx, cliAdmin, AdminSweepPauseRequest{
			Items:  []SweepPauseItem{{Kind: SweepKindTask, ID: lineages[i]}},
			Reason: "Sweep pause",
		})
		if err != nil {
			t.Fatalf("%s: AdminSweepPause: %v", tc.name, err)
		}
		r := res.Results[0]
		audits := taskPauseAudits(t, s, lineages[i])
		if tc.live {
			if !r.Paused || r.AlreadyPaused || r.CancelledRuns != tc.cancelled || audits != 1 {
				t.Errorf("%s: pause = %+v with %d audit row(s), want paused, %d cancelled, 1 audit row", tc.name, r, audits, tc.cancelled)
			}
			continue
		}
		if r.Paused || !r.AlreadyPaused || audits != 0 {
			t.Errorf("%s: pause = %+v with %d audit row(s), want already paused and no audit row", tc.name, r, audits)
		}
		if after := lineageSnapshot(t, s, lineages[i]); after != before {
			t.Errorf("%s: a pause with nothing to stop changed rows:\nbefore %s\nafter  %s", tc.name, before, after)
		}
	}

	after, err := s.AdminSweepDeadWork(ctx, SweepOptions{Kind: SweepKindTask, IncludeHealthy: true})
	if err != nil {
		t.Fatalf("AdminSweepDeadWork: %v", err)
	}
	if after.TotalActiveTasks != 0 || len(after.Candidates) != 0 {
		t.Errorf("after pausing everything: total=%d candidates=%+v, want none", after.TotalActiveTasks, after.Candidates)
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
