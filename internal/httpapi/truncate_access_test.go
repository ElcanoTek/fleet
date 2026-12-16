package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// TestConversationTruncate_ChecksOwnershipFirst: the truncate cancels the
// chat's auto-submit countdowns before it deletes anything, so the ownership
// check must come first. A truncate by someone who may not truncate the chat
// is a 404 and changes nothing in it: the countdown stays pending, a tab
// following the chat is not told it was cancelled, and no message goes. Only
// the owner may truncate, so that holds for a Multiplayer participant too, as
// it does for someone with no access to the chat at all. The owner's own
// truncate still cancels the countdown and drops the reply.
func TestConversationTruncate_ChecksOwnershipFirst(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	const (
		owner       = "alice@x.com"
		participant = "bob@x.com"
		stranger    = "mallory@x.com"
	)
	seedUsers(t, srv, owner, participant, stranger)
	st := srv.concreteStore(t)
	ctx := t.Context()
	conv, row, buf := armArchiveCountdown(t, srv, st, owner)
	if _, err := st.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
		textEntry("user", "first question"),
		textEntry("assistant", "first answer"),
		textEntry("user", "second question"),
		textEntry("assistant", "second answer"),
	}); err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{participant}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	h := srv.Routes()
	// The participant can open the chat, so their 404 below is the truncate's
	// owner-only rule, not a chat they cannot reach.
	if w := do(t, h, http.MethodGet, "/conversations/"+conv.ID, nil, participant); w.Code != http.StatusOK {
		t.Fatalf("participant GET = %d %s, want 200", w.Code, w.Body.String())
	}

	for _, caller := range []string{stranger, participant} {
		for _, path := range []string{"/truncate", "/truncate?mode=edit_last"} {
			w := do(t, h, http.MethodPost, "/conversations/"+conv.ID+path, nil, caller)
			if w.Code != http.StatusNotFound || strings.TrimSpace(w.Body.String()) != "conversation not found" {
				t.Fatalf("POST %s by %s = %d %q, want 404 \"conversation not found\"", path, caller, w.Code, w.Body.String())
			}
		}
	}

	active, err := st.ListActiveUIAutoSubmits(ctx, conv.ID)
	if err != nil {
		t.Fatalf("ListActiveUIAutoSubmits: %v", err)
	}
	if len(active) != 1 || active[0].ID != row.ID || active[0].Status != store.UIAutoSubmitStatusPending {
		t.Fatalf("countdowns after the refused truncates = %+v, want %s still pending", active, row.ID)
	}
	for _, ev := range bufferEvents(buf) {
		if ev.Name == "ui.autosubmit" {
			t.Fatalf("a refused truncate told the chat's tab about its countdown: %s", ev.Data)
		}
	}
	history, err := st.LoadHistory(ctx, conv.ID)
	if err != nil {
		t.Fatalf("LoadHistory: %v", err)
	}
	if len(history) != 4 {
		t.Fatalf("messages after the refused truncates = %d, want all 4", len(history))
	}

	// The owner's Retry drops the latest reply and cancels the countdown.
	if w := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/truncate", nil, owner); w.Code != http.StatusNoContent {
		t.Fatalf("owner truncate = %d %s, want 204", w.Code, w.Body.String())
	}
	assertCountdownCancelled(t, st, buf, row)
	history, err = st.LoadHistory(ctx, conv.ID)
	if err != nil {
		t.Fatalf("LoadHistory: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("messages after the owner's truncate = %d, want 3 (the latest reply dropped)", len(history))
	}
}
