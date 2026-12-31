package store

import (
	"context"
	"testing"
)

func TestReplyAlertDue(t *testing.T) {
	const alice, bob = "alice@x.com", "bob@x.com"
	s, _ := newTestStoreDSN(t)
	seedAccount(t, s, alice)
	seedAccount(t, s, bob)
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, alice, "Deals", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, user string, at int64, want bool) {
		t.Helper()
		got, err := s.ReplyAlertDue(ctx, user, c.ID, at)
		must(err)
		if got != want {
			t.Errorf("%s: due = %v, want %v", when, got, want)
		}
	}
	card := func(id, user, tool string) string {
		t.Helper()
		a, err := s.CreateApproval(ctx, c.ID, user, tool, id, "{}", 0, ApprovalSeat{})
		must(err)
		return a.ID
	}

	check("before the reply", alice, 100, false)
	must(s.MarkReplyReady(ctx, alice, c.ID, ReadyReply{FinishedAt: 100, LastMessageID: 1}))
	check("not looked at", alice, 100, true)
	check("someone else", bob, 100, false)

	card("draft", alice, "preview_email")
	card("bob", bob, "send_email")
	check("no card of alice's waits", alice, 100, true)
	waiting := card("wait", alice, "send_email")
	check("a card waits, and said so itself", alice, 100, false)
	_, err = s.db.ExecContext(ctx, `UPDATE approvals SET status = 'approved' WHERE id = $1`, waiting)
	must(err)

	// Her other alert choices and this one leave each other alone.
	must(s.SetPatrolAlertsMuted(ctx, alice, true))
	check("only patrol alerts are off", alice, 100, true)
	must(s.SetReplyAlertsMuted(ctx, alice, true))
	check("turned off", alice, 100, false)
	if muted, err := s.PatrolAlertsMuted(ctx, alice); err != nil || !muted {
		t.Errorf("patrol alerts muted = %v, %v; want still muted", muted, err)
	}
	must(s.SetReplyAlertsMuted(ctx, alice, false))
	check("turned on again", alice, 100, true)

	must(s.MarkReplyReady(ctx, alice, c.ID, ReadyReply{FinishedAt: 200, LastMessageID: 2}))
	check("a later reply took over", alice, 100, false)
	must(s.ClearReplyReady(ctx, alice, c.ID, 200))
	check("looked at", alice, 200, false)
}
