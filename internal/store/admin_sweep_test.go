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
