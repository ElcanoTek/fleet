package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
)

// A long reply its person did not look at sends one normal-urgency push; a
// seen one, a muted person and a short reply send none.
func TestReplyAlert(t *testing.T) {
	t.Parallel()
	const user = "u@example.com" // the relay's subscriber
	s := memberFixture(t, user)
	relay, svc := newPushRelay(t)
	s.push = svc
	h, ctx := s.Routes(), context.Background()
	conv, err := s.store.CreateConversation(ctx, user, "Dell pacing", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	finish := func(at int64) {
		t.Helper()
		if err := s.store.MarkReplyReady(ctx, user, conv.ID, store.ReadyReply{FinishedAt: at, LastMessageID: 1}); err != nil {
			t.Fatal(err)
		}
		s.sendReplyAlert(user, conv.ID, at)
	}
	prefs := func(method string, body any, want int) (p replyAlertPrefs) {
		t.Helper()
		w := do(t, h, method, "/reply-alert-prefs", body, user)
		if w.Code != want {
			t.Fatalf("%s /reply-alert-prefs = %d %s, want %d", method, w.Code, w.Body.String(), want)
		}
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		return p
	}

	finish(1000)
	if got := relay.seen(); len(got) != 1 || got[0] != "normal" {
		t.Fatalf("pushes = %v, want one of normal urgency", got)
	}
	if err := s.store.ClearReplyReady(ctx, user, conv.ID, 1000); err != nil {
		t.Fatal(err)
	}
	s.sendReplyAlert(user, conv.ID, 1000)

	if p := prefs(http.MethodGet, nil, http.StatusOK); p.Muted || !p.Push {
		t.Errorf("prefs = %+v, want on, and push available", p)
	}
	prefs(http.MethodPut, map[string]any{}, http.StatusBadRequest)
	prefs(http.MethodPost, map[string]any{}, http.StatusMethodNotAllowed)
	if p := prefs(http.MethodPut, map[string]any{"muted": true}, http.StatusOK); !p.Muted {
		t.Errorf("prefs = %+v, want muted", p)
	}
	finish(2000)
	if got := relay.seen(); len(got) != 1 {
		t.Errorf("pushes = %v, want none for a seen reply or a muted person", got)
	}
}

// A chat its person can no longer open in the grace period sends nothing: one
// deleted, soft-deleted (its Ready row stays), or never theirs.
func TestReplyAlertNeedsAnOpenableChat(t *testing.T) {
	t.Parallel()
	const user, other = "u@example.com", "o@example.com"
	s := memberFixture(t, user)
	seedUsers(t, s, other)
	relay, svc := newPushRelay(t)
	s.push = svc
	ctx := context.Background()
	st := s.concreteStore(t)
	st.SetSoftDelete(true)
	finish := func(owner string) string {
		t.Helper()
		conv, err := s.store.CreateConversation(ctx, owner, "Dell pacing", "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.MarkReplyReady(ctx, user, conv.ID, store.ReadyReply{FinishedAt: 1000, LastMessageID: 1}); err != nil {
			t.Fatal(err)
		}
		return conv.ID
	}
	gone := finish(user)
	if err := st.Delete(ctx, user, gone); err != nil {
		t.Fatal(err)
	}
	if due, err := st.ReplyAlertDue(ctx, user, gone, 1000); err != nil || !due {
		t.Fatalf("due = %v, %v: a soft delete no longer leaves the Ready row, so this test proves nothing", due, err)
	}
	s.sendReplyAlert(user, gone, 1000)
	s.sendReplyAlert(user, finish(other), 1000)
	if got := relay.seen(); len(got) != 0 {
		t.Fatalf("pushes = %v, want none", got)
	}
	s.sendReplyAlert(user, finish(user), 1000)
	if got := relay.seen(); len(got) != 1 {
		t.Fatalf("pushes = %v, want the one for a chat that is there", got)
	}
}

// Only a reply that ran for two minutes is planned, and only with push set up.
func TestScheduleReplyAlert(t *testing.T) {
	t.Parallel()
	_, svc := newPushRelay(t)
	start := time.UnixMilli(1_000_000)
	for _, c := range []struct {
		name string
		s    *Server
		ran  time.Duration
		want int
	}{
		{"long", &Server{push: svc}, longReply, 1},
		{"short", &Server{push: svc}, longReply - time.Millisecond, 0},
		{"push not set up", &Server{}, time.Hour, 0},
	} {
		c.s.scheduleReplyAlert("u@example.com", "c1", start, start.Add(c.ran).UnixMilli())
		c.s.background.mu.Lock()
		got := len(c.s.background.timers)
		c.s.background.mu.Unlock()
		c.s.background.StopAndWait()
		if got != c.want {
			t.Errorf("%s: %d planned, want %d", c.name, got, c.want)
		}
	}
}
