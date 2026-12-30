package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

// A Multiplayer chat shared before the operator turned FLEET_LOCKDOWN_ONLY on
// is a Lockdown chat once it is on (its own lockdown column is still false):
// its participants lose their way in, the shared list stops offering it, and
// its owner cannot share it further, but can still take people off it and
// turn Multiplayer off. cmd/fleet hands the switch to both the server config
// and the store, as this test does.
func TestLockdownOnlyClosesAPreSwitchMultiplayerChat(t *testing.T) {
	t.Parallel()

	const owner, mate, other = "user@x.com", "mate@x.com", "other@x.com"
	s := memberFixture(t, owner, mate, other)
	h := s.Routes()
	convID := createConv(t, h, owner, "Pre-switch plan")
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"multiplayer": true, "participants": []string{mate}}, owner); w.Code != http.StatusOK {
		t.Fatalf("turn on Multiplayer: %d %s", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodGet, "/conversations/"+convID+"/multiplayer", nil, mate); w.Code != http.StatusOK {
		t.Fatalf("before the switch, mate opens the chat: %d %s", w.Code, w.Body.String())
	}

	s.cfg.LockdownOnly = true
	s.concreteStore(t).SetLockdownOnly(true)

	if w := do(t, h, http.MethodGet, "/conversations/"+convID+"/multiplayer", nil, mate); w.Code != http.StatusNotFound {
		t.Errorf("mate opens the Lockdown chat: %d, want 404", w.Code)
	}
	w := do(t, h, http.MethodGet, "/conversations?scope=shared", nil, mate)
	if w.Code != http.StatusOK {
		t.Fatalf("shared list: %d %s", w.Code, w.Body.String())
	}
	var list struct {
		Conversations []struct {
			ID string `json:"id"`
		} `json:"conversations"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode shared list: %v", err)
	}
	for _, c := range list.Conversations {
		if c.ID == convID {
			t.Errorf("the shared list offers mate the Lockdown chat")
		}
	}

	for name, body := range map[string]map[string]any{
		"add":          {"add": []string{other}},
		"participants": {"multiplayer": true, "participants": []string{mate, other}},
	} {
		if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", body, owner); w.Code != http.StatusConflict {
			t.Errorf("owner widens the Lockdown chat (%s): %d %s, want 409", name, w.Code, w.Body.String())
		}
	}
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"remove": []string{mate}}, owner); w.Code != http.StatusOK {
		t.Errorf("owner removes mate: %d %s, want 200", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"multiplayer": false}, owner); w.Code != http.StatusOK {
		t.Errorf("owner turns Multiplayer off: %d %s, want 200", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"multiplayer": true}, owner); w.Code != http.StatusConflict {
		t.Errorf("owner turns Multiplayer back on: %d %s, want 409", w.Code, w.Body.String())
	}
}

// A participant shut out of a chat shared before FLEET_LOCKDOWN_ONLY keeps
// their own approval cards in it, but deciding one reads from or writes into
// the sealed chat: a settled card's result is not handed back and a pending
// card is not rejected (nothing is appended to the chat). The card stays
// pending for the expiry sweep.
func TestLockdownOnlyShutsParticipantsOutOfTheirCards(t *testing.T) {
	t.Parallel()

	const owner, mate = "user@x.com", "mate@x.com"
	s := memberFixture(t, owner, mate)
	h := s.Routes()
	st := s.concreteStore(t)
	ctx := t.Context()
	convID := createConv(t, h, owner, "Pre-switch plan")
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"multiplayer": true, "participants": []string{mate}}, owner); w.Code != http.StatusOK {
		t.Fatalf("turn on Multiplayer: %d %s", w.Code, w.Body.String())
	}
	pending, err := st.CreateApproval(ctx, convID, mate, "bash", "call-pending", `{"command":"ls"}`, 0, store.ApprovalSeat{})
	if err != nil {
		t.Fatalf("CreateApproval(pending): %v", err)
	}
	settled, err := st.CreateApproval(ctx, convID, mate, "bash", "call-settled", `{"command":"ls"}`, 0, store.ApprovalSeat{})
	if err != nil {
		t.Fatalf("CreateApproval(settled): %v", err)
	}
	if err := st.ResolveApproval(ctx, mate, settled.ID, "approved", "sealed tool output"); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	before, err := st.LoadHistory(ctx, convID)
	if err != nil {
		t.Fatalf("LoadHistory: %v", err)
	}

	s.cfg.LockdownOnly = true
	st.SetLockdownOnly(true)

	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/approvals/"+settled.ID, map[string]any{"approved": true}, mate); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "sealed tool output") {
		t.Errorf("mate reads the settled card: %d %s, want 404 without its result", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/approvals/"+pending.ID, map[string]any{"approved": false}, mate); w.Code != http.StatusNotFound {
		t.Errorf("mate rejects the pending card: %d %s, want 404", w.Code, w.Body.String())
	}
	// The card's other routes take the same gate, before anything about the
	// card is read: Stop on the settled card, and a group decision naming the
	// pending card under a group id it does not carry (a 409 there would tell
	// mate the card exists and is pending).
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/approvals/"+settled.ID+"/stop", nil, mate); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "sealed tool output") {
		t.Errorf("mate stops the settled card: %d %s, want 404 without its result", w.Code, w.Body.String())
	}
	group := map[string]any{"decline": []string{pending.ID}}
	if w := do(t, h, http.MethodPost, "/conversations/"+convID+"/approval-groups/not-its-group", group, mate); w.Code != http.StatusNotFound {
		t.Errorf("mate decides a group with the pending card: %d %s, want 404", w.Code, w.Body.String())
	}
	if a, err := st.GetApproval(ctx, mate, pending.ID); err != nil || a == nil || a.Status != "pending" {
		t.Errorf("pending card after the refused reject = %+v, %v; want still pending", a, err)
	}
	after, err := st.LoadHistory(ctx, convID)
	if err != nil {
		t.Fatalf("LoadHistory: %v", err)
	}
	if len(after) != len(before) {
		t.Errorf("history grew from %d to %d entries: the refused decision wrote into the sealed chat", len(before), len(after))
	}
}
