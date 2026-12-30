package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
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
