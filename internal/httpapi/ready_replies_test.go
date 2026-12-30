package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

func readyMarks(t *testing.T, h http.Handler, user string) map[string]store.ReadyReply {
	t.Helper()
	w := do(t, h, http.MethodGet, "/ready-replies", nil, user)
	var body struct {
		Ready map[string]store.ReadyReply `json:"ready"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusOK || err != nil || body.Ready == nil {
		t.Fatalf("GET /ready-replies = %d %s (%v)", w.Code, w.Body.String(), err)
	}
	return body.Ready
}

// Everyone reads and clears their own marks only, a Viewer included.
func TestReadyReplies_HTTP(t *testing.T) {
	t.Parallel()
	const alice, viewer = "alice@x.com", "viewer@x.com"
	s := memberFixture(t, alice, viewer)
	setRole(t, s, viewer, "viewer", "")
	h, ctx := s.Routes(), context.Background()
	conv, err := s.store.CreateConversation(ctx, alice, "Deals", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{alice, viewer} {
		if err := s.store.MarkReplyReady(ctx, u, conv.ID, store.ReadyReply{FinishedAt: 2000, LastMessageID: 7}); err != nil {
			t.Fatal(err)
		}
	}
	see := func(user string, body map[string]any) int {
		t.Helper()
		return do(t, h, http.MethodPost, "/ready-replies/seen", body, user).Code
	}

	for _, bad := range []map[string]any{{}, {"conversation_id": conv.ID}, {"through": 2000}, {"conversation_id": " ", "through": 2000}} {
		if code := see(alice, bad); code != http.StatusBadRequest {
			t.Errorf("seen %v = %d, want 400", bad, code)
		}
	}
	if code := see(viewer, map[string]any{"conversation_id": conv.ID, "through": 2000}); code != http.StatusOK {
		t.Fatalf("a Viewer's seen = %d", code)
	}
	if got := readyMarks(t, h, viewer); len(got) != 0 {
		t.Errorf("the Viewer's marks = %v, want none", got)
	}
	if got := readyMarks(t, h, alice); got[conv.ID].FinishedAt != 2000 {
		t.Errorf("alice's marks = %v, want hers untouched", got)
	}
	if code := see(alice, map[string]any{"conversation_id": conv.ID, "through": 1999}); code != http.StatusOK || len(readyMarks(t, h, alice)) != 1 {
		t.Errorf("a reply newer than what they saw lost its mark (%d)", code)
	}

	for path, method := range map[string]string{"/ready-replies": http.MethodPost, "/ready-replies/seen": http.MethodGet} {
		if w := do(t, h, method, path, nil, alice); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405", method, path, w.Code)
		}
	}
}

// Which turns mark a chat, on the real engine: a finished reply does; a failed
// one and a patrol run do not.
func TestReadyReplies_WhichTurnsMark(t *testing.T) {
	h := newPatrolAlertHarness(t, "Report pacing.")
	marks := func() map[string]store.ReadyReply {
		t.Helper()
		got, err := h.s.store.ListReadyReplies(context.Background(), resumeTestUser)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if sc := h.slot(); sc.LastResult != "succeeded" {
		t.Fatalf("the patrol run did not finish: %+v", sc)
	}
	if got := marks(); len(got) != 0 {
		t.Errorf("a patrol run left a mark: %v", got)
	}

	send := func(message string) string {
		t.Helper()
		conv := h.conversation()
		postChatJSON(t, h.s, resumeTestUser, map[string]any{"conversation_id": conv.ID, "message": message})
		h.idle(conv.ID)
		h.s.DrainTurns(context.Background())
		return conv.ID
	}
	failed, done := send("[[scenario:broken]] hello"), send("hello")
	got := marks()
	if len(got) != 1 || got[done].FinishedAt == 0 {
		t.Errorf("marks = %v, want only the finished reply's (%s; failed %s)", got, done, failed)
	}
	// It names the reply's last row, which is what a page then holds.
	if held, err := h.s.store.HistoryMark(context.Background(), done); err != nil || got[done].LastMessageID != held.LastID {
		t.Errorf("last message = %d, want the history's %d (%v)", got[done].LastMessageID, held.LastID, err)
	}

	for _, c := range []struct {
		kind          string
		webhook, want bool
	}{
		{"", false, true},
		{agent.InputKindApprovalResume, false, true},
		{agent.InputKindAdminMessage, false, true},
		{agent.InputKindChatPatrol, false, false},
		{"", true, false},
	} {
		if replyIsForSomeone(c.kind, c.webhook) != c.want {
			t.Errorf("replyIsForSomeone(%q, webhook %v) != %v", c.kind, c.webhook, c.want)
		}
	}
}
