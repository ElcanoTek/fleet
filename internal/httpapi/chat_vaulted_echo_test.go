package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// TestChatUserMessageEchoesTheVaultedCardAnswer pins the contract the chat page
// relies on to keep its transcript in step with the server's (F-224): a card
// answer's password fields are vaulted before the turn starts, so the live
// user.message frame carries the copy the server stores, not the typed
// password. The page replaces its optimistic row with that frame's text, and
// matches later sends against the stored history by it.
func TestChatUserMessageEchoesTheVaultedCardAnswer(t *testing.T) {
	t.Parallel()

	engine := &fakeEngine{}
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, engine, st)

	const typed = "f224-echo-typed-value"
	msg := "[UI submission] card=c1 action=go\n```json\n{\"user\":\"ann\",\"password\":\"" + typed + "\"}\n```"
	w := postChatRequest(t, srv, map[string]any{
		"message": msg,
		"persona": "generic",
		"model":   "anthropic/claude-opus-4.8",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}

	var echoed string
	found := false
	for _, frame := range strings.Split(w.Body.String(), "\n\n") {
		if !strings.Contains(frame, "event: user.message") {
			continue
		}
		for _, line := range strings.Split(frame, "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var ev struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatalf("user.message data: %v", err)
			}
			echoed, found = ev.Text, true
		}
	}
	if !found {
		t.Fatalf("no user.message frame in the stream:\n%s", w.Body.String())
	}
	if strings.Contains(echoed, typed) || !strings.Contains(echoed, `"$secret:password"`) {
		t.Fatalf("user.message text = %q, want the password vaulted", echoed)
	}

	st.mu.Lock()
	hist := append([]agent.HistoryEntry(nil), st.history["conv-1"]...)
	st.mu.Unlock()
	var stored string
	for _, h := range hist {
		if h.Role != "user" {
			continue
		}
		var tc agent.TextContent
		if err := json.Unmarshal(h.Content, &tc); err == nil {
			stored = tc.Text
			break
		}
	}
	if stored != echoed {
		t.Fatalf("stored user entry = %q, echoed = %q: the live frame must carry the stored copy", stored, echoed)
	}
}
