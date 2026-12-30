package store

import (
	"context"
	"maps"
	"testing"
)

// The "Ready" marks (docs/READY-REPLIES.md): one per person and chat, moved
// forward by a later reply, cleared only up to what the person saw.
func TestReadyReplies(t *testing.T) {
	const alice, bob = "alice@x.com", "bob@x.com"
	s, _ := newTestStoreDSN(t)
	seedAccount(t, s, alice, bob)
	ctx := context.Background()
	newChat := func() string {
		t.Helper()
		c, err := s.CreateConversation(ctx, alice, "Deals", "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	mark := func(user, id string, at int64) {
		t.Helper()
		if err := s.MarkReplyReady(ctx, user, id, ReadyReply{FinishedAt: at, LastMessageID: at}); err != nil {
			t.Fatal(err)
		}
	}
	see := func(user, id string, through int64) {
		t.Helper()
		if err := s.ClearReplyReady(ctx, user, id, through); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when, user string, w map[string]int64) {
		t.Helper()
		marks, err := s.ListReadyReplies(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for id, r := range marks {
			got[id] = r.FinishedAt
		}
		if !maps.Equal(got, w) {
			t.Errorf("%s: %s's marks = %v, want %v", when, user, got, w)
		}
	}
	one, two := newChat(), newChat()

	want("before any reply", alice, map[string]int64{})
	mark(alice, one, 1000)
	mark(alice, two, 1500)
	mark(bob, one, 1200)
	want("one mark per person and chat", alice, map[string]int64{one: 1000, two: 1500})
	want("bob's own", bob, map[string]int64{one: 1200})

	mark(alice, one, 2000)
	mark(alice, one, 1800) // written late: the newer time stays
	want("a later reply", alice, map[string]int64{one: 2000, two: 1500})

	see(alice, one, 1000)
	want("they saw only the earlier reply", alice, map[string]int64{one: 2000, two: 1500})
	see(alice, one, 2000)
	want("they saw it", alice, map[string]int64{two: 1500})
	want("bob has not", bob, map[string]int64{one: 1200})

	// A chat deleted while its reply was finishing is not marked, and one
	// deleted with a mark on it is not listed.
	if err := s.Delete(ctx, alice, two); err != nil {
		t.Fatal(err)
	}
	mark(alice, two, 3000)
	mark(alice, "no-such-chat", 3000)
	want("deleted", alice, map[string]int64{})
}

// The mark names the reply's last row, or, once that was deleted from another
// device, the newest one left: what a page that shows the chat holds.
func TestReadyReplies_LastMessage(t *testing.T) {
	const alice = "alice@x.com"
	s, _ := newTestStoreDSN(t)
	seedAccount(t, s, alice)
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, alice, "Deals", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	add := func(role, kind, turn string) int64 {
		t.Helper()
		var id int64
		if err := s.db.QueryRowContext(ctx,
			`INSERT INTO chat.messages (conversation_id, role, type, content, turn_id, created_at)
			 VALUES ($1, $2, $3, '{}', NULLIF($4, ''), 1) RETURNING id`, c.ID, role, kind, turn).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	prompt := add("user", "text", "t1")
	add("tool", "tool_result", "") // an approval's outcome row: HistoryMark leaves it out
	reply := add("assistant", "text", "t1")
	if err := s.MarkReplyReady(ctx, alice, c.ID, ReadyReply{FinishedAt: 5, LastMessageID: reply}); err != nil {
		t.Fatal(err)
	}
	last := func() int64 {
		t.Helper()
		marks, err := s.ListReadyReplies(ctx, alice)
		if err != nil {
			t.Fatal(err)
		}
		return marks[c.ID].LastMessageID
	}
	if got := last(); got != reply {
		t.Errorf("last message = %d, want the reply's %d", got, reply)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM chat.messages WHERE id = $1`, reply); err != nil {
		t.Fatal(err)
	}
	held, err := s.HistoryMark(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := last(); got != prompt || got != held.LastID {
		t.Errorf("after the reply was deleted: last message = %d, want %d (history mark %d)", got, prompt, held.LastID)
	}
}
