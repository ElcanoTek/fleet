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
		if err := s.MarkReplyReady(ctx, user, id, at); err != nil {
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
		got, err := s.ListReadyReplies(ctx, user)
		if err != nil {
			t.Fatal(err)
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
