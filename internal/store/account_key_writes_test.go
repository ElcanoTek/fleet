package store

import (
	"context"
	"testing"
	"time"
)

// TestChatWritesKeyTheirPersonAsTheAccount: the writes that decide whose a
// chat, its spend and its schedules are store their person as accounts are
// keyed, whatever form the caller passes — so the chat is in the account's
// list, the spend is the account's one usage row, and the timer is in the
// account's schedules.
func TestChatWritesKeyTheirPersonAsTheAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	const account = "alice@example.com"
	seedAccount(t, s, account)

	conv, err := s.CreateConversation(ctx, "Alice@Example.com", "t", "generic", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if conv.UserEmail != account {
		t.Errorf("the chat's owner = %q, want %q", conv.UserEmail, account)
	}
	list, err := s.List(ctx, account, false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != conv.ID || list[0].UserEmail != account {
		t.Errorf("%s's chats = %+v, want the one chat, owned by %s", account, list, account)
	}

	sched, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: conv.ID, UserEmail: " ALICE@example.com ", Prompt: "check in",
		DurationSeconds: MinChatTimerDurationSeconds,
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}
	if sched.UserEmail != account {
		t.Errorf("the timer's person = %q, want %q", sched.UserEmail, account)
	}
	scheds, err := s.ListChatSchedules(ctx, account, conv.ID, false)
	if err != nil {
		t.Fatalf("ListChatSchedules: %v", err)
	}
	if len(scheds) != 1 || scheds[0].ID != sched.ID {
		t.Errorf("%s's schedules in the chat = %+v, want the timer", account, scheds)
	}

	now := time.Now()
	for _, user := range []string{account, "Alice@Example.com"} {
		if err := s.RecordTurn(ctx, TurnMetric{ConversationID: conv.ID, UserEmail: user, CompletedAt: now.Unix(), CostUSD: 1}); err != nil {
			t.Fatalf("RecordTurn(%q): %v", user, err)
		}
	}
	rows, err := s.UsageSummary(ctx, now.Add(-time.Hour), now.Add(time.Hour), "user")
	if err != nil {
		t.Fatalf("UsageSummary: %v", err)
	}
	if len(rows) != 1 || rows[0].Key != account || rows[0].Turns != 2 || rows[0].CostUSD != 2 {
		t.Errorf("usage by user = %+v, want one row for %s with both turns", rows, account)
	}
}

// TestOwnerScheduleKeepsTheChatsOwnerForm: in a chat whose owner migration
// 0218 left in the form a webhook bundle wrote (the chat is older than the
// account; stored here directly), a turn carries the owner in that form, and
// the patrol it creates names the owner as the chat and its other rows do —
// not the account's key, which would show the patrol to a later account
// under the same email — so changing the patrol updates it in place rather
// than starting a second one.
func TestOwnerScheduleKeepsTheChatsOwnerForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	const stored = "Dave@Example.com"
	seedAccount(t, s, "dave@example.com")
	conv, err := s.CreateConversation(ctx, "dave@example.com", "t", "generic", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE conversations SET user_email = $1 WHERE id = $2`, stored, conv.ID); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 2)
	for _, in := range []struct{ user, prompt string }{{stored, "check in"}, {stored, "check in daily"}} {
		sched, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
			ConversationID: conv.ID, UserEmail: in.user, Prompt: in.prompt, CronExpr: "0 9 * * *",
		})
		if err != nil {
			t.Fatalf("CreateChatSchedule(%q): %v", in.user, err)
		}
		if sched.UserEmail != stored {
			t.Errorf("CreateChatSchedule(%q): the patrol's person = %q, want the chat's owner %q", in.user, sched.UserEmail, stored)
		}
		ids = append(ids, sched.ID)
	}
	if ids[0] != ids[1] {
		t.Errorf("changing the patrol started a second one (%s, then %s)", ids[0], ids[1])
	}
	var live int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sched.chat_schedules WHERE conversation_id = $1 AND status IN ('active', 'paused')`, conv.ID).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if live != 1 {
		t.Errorf("live patrols in the chat = %d, want 1", live)
	}
}
