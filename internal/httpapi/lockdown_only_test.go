package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// FLEET_LOCKDOWN_ONLY makes every chat a Lockdown chat, including one created
// before the operator turned it on, whose own lockdown column is still false.
// Create and POST /chat persist the server-wide switch on new chats, but
// nothing rewrites the rows that already exist, so a chat from before the
// switch must still run sealed, on an allow-listed model only, wherever the
// server decides how its turn runs or which model it may use.

// preSwitchChatID names the fixture chat: created before FLEET_LOCKDOWN_ONLY
// was turned on, so its own lockdown flag is false.
const preSwitchChatID = "conv-1"

// lockdownOnlyChatServer is a FLEET_LOCKDOWN_ONLY server (only c/d and e/f
// allowed) holding one chat from before the switch, on the given model.
func lockdownOnlyChatServer(t *testing.T, engine turnEngine, model string) (*Server, *fakeChatStore) {
	t.Helper()
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, engine, st)
	srv.cfg.SandboxImage = "ghcr.io/x/y:1"
	srv.cfg.LockdownOnly = true
	srv.cfg.LockdownAllowedModels = []string{"c/d", "e/f"}
	st.convs[preSwitchChatID] = &store.Conversation{
		ID: preSwitchChatID, UserEmail: "u@x.com", Title: "t",
		Persona: "generic", Model: model, Lockdown: false,
	}
	return srv, st
}

// preSwitchModel is the fixture chat's stored model.
func (s *fakeChatStore) preSwitchModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.convs[preSwitchChatID].Model
}

func TestLockdownOnly_ChatFromBeforeTheSwitchRunsSealed(t *testing.T) {
	t.Parallel()

	t.Run("its turn runs under Lockdown", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, _ := lockdownOnlyChatServer(t, engine, "c/d")

		w := postChatRequest(t, srv, map[string]any{"conversation_id": preSwitchChatID, "message": "hello"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.turns != 1 || !engine.lastLockdown {
			t.Fatalf("turns = %d, Lockdown = %v; want one turn run under Lockdown (sealed sandbox, no external connectors)", engine.turns, engine.lastLockdown)
		}
	})

	// The fixture's own control: with the switch off, the chat's own flag
	// (false) decides, so the assertion above is about the switch.
	t.Run("without the switch the chat's own flag decides", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, _ := lockdownOnlyChatServer(t, engine, "c/d")
		srv.cfg.LockdownOnly = false

		w := postChatRequest(t, srv, map[string]any{"conversation_id": preSwitchChatID, "message": "hello"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.turns != 1 || engine.lastLockdown {
			t.Fatalf("turns = %d, Lockdown = %v; want one unsealed turn", engine.turns, engine.lastLockdown)
		}
	})

	t.Run("a per-turn model outside the allow-list is refused", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, st := lockdownOnlyChatServer(t, engine, "c/d")

		w := postChatRequest(t, srv, map[string]any{
			"conversation_id": preSwitchChatID, "model": "evil/unvetted", "message": "hello",
		})
		if got := decodeLockdownRefusal(t, w)["model"]; got != "c/d" {
			t.Fatalf("the refusal must name the chat's allowed model c/d, got %v", got)
		}
		if got := st.preSwitchModel(); got != "c/d" {
			t.Fatalf("the refused model was stored: %q", got)
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.turns != 0 {
			t.Fatalf("a refused model must not run a turn: turns = %d", engine.turns)
		}
	})

	// The chat was on a model the allow-list never had (its model from before
	// the switch, or one set later by a path that read only the chat's flag):
	// its next turn moves it to the lockdown default, as for any Lockdown chat.
	t.Run("a stored model outside the allow-list moves to the lockdown default", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, st := lockdownOnlyChatServer(t, engine, "a/b")

		w := postChatRequest(t, srv, map[string]any{"conversation_id": preSwitchChatID, "message": "hello"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		if got := st.preSwitchModel(); got != "c/d" {
			t.Fatalf("stored model = %q, want the lockdown default c/d", got)
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.lastModel != "c/d" || !engine.lastLockdown {
			t.Fatalf("turn ran on %q with Lockdown = %v, want c/d under Lockdown", engine.lastModel, engine.lastLockdown)
		}
	})
}

func TestLockdownOnly_ModelPickerRefusesAModelOutsideTheAllowList(t *testing.T) {
	t.Parallel()
	srv, st := lockdownOnlyChatServer(t, &fakeEngine{}, "c/d")
	h := srv.Routes()

	w := do(t, h, http.MethodPost, "/conversations/"+preSwitchChatID+"/model", map[string]string{"model": "evil/unvetted"}, "u@x.com")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not allowed in lockdown") {
		t.Fatalf("disallowed model = %d %q, want 400 not allowed in lockdown", w.Code, w.Body.String())
	}
	if got := st.preSwitchModel(); got != "c/d" {
		t.Fatalf("the refused model was stored: %q", got)
	}

	w = do(t, h, http.MethodPost, "/conversations/"+preSwitchChatID+"/model", map[string]string{"model": "e/f"}, "u@x.com")
	if w.Code != http.StatusNoContent {
		t.Fatalf("allowed model = %d %q, want 204", w.Code, w.Body.String())
	}
	if got := st.preSwitchModel(); got != "e/f" {
		t.Fatalf("stored model = %q, want e/f", got)
	}
}

// summarizeRecordingEngine records the SummarizeInput and fails the summary,
// which ends the request before anything is persisted.
type summarizeRecordingEngine struct {
	*fakeEngine
	mu sync.Mutex
	in *SummarizeInput
}

func (e *summarizeRecordingEngine) Summarize(_ context.Context, in SummarizeInput) (*SummarizeResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.in = &in
	return nil, errors.New("summary recorded")
}

func TestLockdownOnly_CompactRunsSealedOnAnAllowedModel(t *testing.T) {
	t.Parallel()
	engine := &summarizeRecordingEngine{fakeEngine: &fakeEngine{}}
	srv, st := lockdownOnlyChatServer(t, engine, "c/d")
	msg, _ := json.Marshal(agent.TextContent{Text: "hello"})
	st.history[preSwitchChatID] = []agent.HistoryEntry{{Role: "user", Type: "text", Content: msg}}

	w := do(t, srv.Routes(), http.MethodPost, "/conversations/"+preSwitchChatID+"/summarize", map[string]string{"model": "evil/unvetted"}, "u@x.com")
	if !strings.Contains(w.Body.String(), "summary.error") {
		t.Fatalf("summarize did not reach the model call: %d %s", w.Code, w.Body.String())
	}
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if engine.in == nil || !engine.in.Lockdown || engine.in.Model != "c/d" {
		t.Fatalf("summary input = %+v, want model c/d under Lockdown", engine.in)
	}
}

func TestLockdownOnly_ModelRolloutSkipsChatsFromBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{true, false} {
		srv, st := lockdownOnlyChatServer(t, &fakeEngine{}, "c/d")
		var out ModelRolloutResponse
		if err := srv.runChatRolloutPhase(t.Context(), resolvedRolloutTargets{chatTarget: "evil/unvetted"}, dryRun, &out); err != nil {
			t.Fatal(err)
		}
		if out.LockdownIncluded || out.ChatsMatched != 0 || out.ChatsUpdated != 0 {
			t.Fatalf("dry run %v: rollout to a disallowed model = %+v, want no chat matched", dryRun, out)
		}
		if got := st.preSwitchModel(); got != "c/d" {
			t.Fatalf("dry run %v: rollout moved the chat to %q", dryRun, got)
		}
	}

	// An allowed target still reaches the chat.
	srv, st := lockdownOnlyChatServer(t, &fakeEngine{}, "c/d")
	var out ModelRolloutResponse
	if err := srv.runChatRolloutPhase(t.Context(), resolvedRolloutTargets{chatTarget: "e/f"}, false, &out); err != nil {
		t.Fatal(err)
	}
	if !out.LockdownIncluded || out.ChatsUpdated != 1 || st.preSwitchModel() != "e/f" {
		t.Fatalf("rollout to an allowed model = %+v, stored %q; want the chat moved to e/f", out, st.preSwitchModel())
	}
}

func TestLockdownOnly_AdminCannotSwitchTheModel(t *testing.T) {
	srv, st, _, h := adminChatsFixture(t)
	srv.cfg.SandboxImage = "ghcr.io/x/y:1"
	srv.cfg.LockdownOnly = true
	srv.cfg.LockdownAllowedModels = []string{"c/d", "e/f"}
	conv, err := st.CreateConversation(t.Context(), "owner@x", "Workbench", "victoria", "c/d", false)
	if err != nil {
		t.Fatal(err)
	}

	rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"model":"evil/unvetted","reason":"r"}`)
	if want := "not allowed on this chat: a Lockdown chat keeps its model"; rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("model switch = %d %q, want 400 %q", rec.Code, rec.Body.String(), want)
	}
	got, err := st.Get(t.Context(), "owner@x", conv.ID)
	if err != nil || got == nil || got.Model != "c/d" {
		t.Fatalf("stored model = %+v (%v), want c/d", got, err)
	}
	// Everything else an administrator may change still works.
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"title":"Workbench (team)","model":"c/d","reason":"tidy"}`); rec.Code != http.StatusOK {
		t.Fatalf("rename keeping the model = %d %s", rec.Code, rec.Body.String())
	}
}
