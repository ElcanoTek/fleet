package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
)

// armArchiveCountdown makes owner's chat Autonomous and arms a show_ui
// auto-submit countdown in it, with a turn in flight whose buffer a tab is
// following. It returns the chat, the countdown and that buffer.
func armArchiveCountdown(t *testing.T, srv *Server, st *store.Store, owner string) (*store.Conversation, store.UIAutoSubmit, *turnBuffer) {
	t.Helper()
	ctx := context.Background()
	if err := st.AcceptAutonomousPolicy(ctx, owner, store.CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}
	conv, err := st.CreateConversation(ctx, owner, "Countdown", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := st.SetApprovalMode(ctx, owner, conv.ID, store.ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode: %v", err)
	}
	nowMs := time.Now().UnixMilli()
	row, err := st.CreateUIAutoSubmit(ctx, store.UIAutoSubmit{
		ConversationID: conv.ID, UserEmail: owner, CallID: "call_card", ActionID: "submit",
		ValuesJSON: `{"deal":"d1"}`, DeadlineMs: nowMs + store.UIAutoSubmitDelayMs, Status: store.UIAutoSubmitStatusPending,
		CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit: %v", err)
	}
	buf := newTurnBuffer(conv.ID, "running-turn")
	srv.inflightMu.Lock()
	srv.inflight[conv.ID] = inflightEntry{buf: buf, cancel: func() {}, token: 1, turnID: "running-turn"}
	srv.inflightMu.Unlock()
	return conv, row, buf
}

// assertCountdownCancelled fails unless the countdown is no longer active
// and the tab following buf was told it was cancelled.
func assertCountdownCancelled(t *testing.T, st *store.Store, buf *turnBuffer, row store.UIAutoSubmit) {
	t.Helper()
	if active, err := st.ListActiveUIAutoSubmits(context.Background(), row.ConversationID); err != nil || len(active) != 0 {
		t.Fatalf("active auto-submits after the archive = (%+v, %v), want none", active, err)
	}
	for _, ev := range bufferEvents(buf) {
		if ev.Name != "ui.autosubmit" {
			continue
		}
		var payload struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			t.Fatalf("ui.autosubmit payload %s: %v", ev.Data, err)
		}
		if payload.ID == row.ID && payload.Status == store.UIAutoSubmitStatusCancelled {
			return
		}
	}
	t.Fatalf("the stream got no ui.autosubmit cancelling %s: %+v", row.ID, bufferEvents(buf))
}

// Archiving an Autonomous chat cancels a card's auto-submit countdown, so it
// cannot start a turn in the archived chat once it runs out, and a tab
// following a turn in the chat stops counting down.
func TestConversationArchive_CancelsAutoSubmitCountdown(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	const owner = "alice@x.com"
	seedUsers(t, srv, owner)
	st := srv.concreteStore(t)
	conv, row, buf := armArchiveCountdown(t, srv, st, owner)

	w := do(t, srv.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/archive", map[string]any{"archived": true}, owner)
	if w.Code != http.StatusNoContent {
		t.Fatalf("archive = %d %s", w.Code, w.Body.String())
	}
	assertCountdownCancelled(t, st, buf, row)
}

// An administrator's archive takes the owner's path: the countdown is
// cancelled and the tab following the chat's turn is told.
func TestAdminChatArchive_CancelsAutoSubmitCountdown(t *testing.T) {
	srv, st, _, h := adminChatsFixture(t)
	conv, row, buf := armArchiveCountdown(t, srv, st, "owner@x")

	rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"archived":true,"reason":"client finished"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin archive = %d %s", rec.Code, rec.Body.String())
	}
	assertCountdownCancelled(t, st, buf, row)
}
