package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/store"
)

// titlingEngine is fakeEngine with a first-turn auto-title that always names
// the chat "Robot title", so a test can see whether it replaced a name, and
// counts the titling calls.
type titlingEngine struct {
	fakeEngine
	titleCalls atomic.Int32
}

func (e *titlingEngine) SuggestTitle(context.Context, string, string) string {
	e.titleCalls.Add(1)
	return "Robot title"
}

// TestFirstTurnAutoTitleKeepsAKeptTitle: a chat created with keep_title (the
// Launchpad's patrol name, the Patrols page's "A new chat" with a label,
// Settings → Personas' "Start patrol") keeps its name through its first turn,
// and the titling model is not called for it. Every other title is a stand-in
// the auto-title still replaces: none, the placeholder, a title sent without
// keep_title (what an older web bundle sends), and POST /chat's excerpt title
// for an ordinary new chat.
func TestFirstTurnAutoTitleKeepsAKeptTitle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		create     map[string]any // nil: the chat is made by POST /chat itself
		wantTitle  string
		wantLocked bool
	}{
		{"kept title", map[string]any{"title": "Deals patrol", "keep_title": true}, "Deals patrol", true},
		{"title without keep_title", map[string]any{"title": "Nueva conversación"}, "Robot title", false},
		{"no title", map[string]any{}, "Robot title", false},
		{"blank title kept", map[string]any{"title": "   ", "keep_title": true}, "Robot title", false},
		{"placeholder kept", map[string]any{"title": "New conversation", "keep_title": true}, "Robot title", false},
		{"POST /chat with an excerpt title", nil, "Robot title", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := newFakeChatStore()
			engine := &titlingEngine{}
			srv := newDefaultChatServer(t, engine, st)
			srv.cfg.AutoTitle = true
			msg := map[string]any{"message": "Check the deals and flag anything odd"}
			if tc.create != nil {
				create := map[string]any{"persona": "generic"}
				for k, v := range tc.create {
					create[k] = v
				}
				w := do(t, srv.Routes(), http.MethodPost, "/conversations", create, "u@x.com")
				if w.Code != http.StatusOK {
					t.Fatalf("create: %d %s", w.Code, w.Body.String())
				}
				var conv store.Conversation
				if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil {
					t.Fatalf("decode create: %v", err)
				}
				if conv.TitleLocked != tc.wantLocked {
					t.Errorf("created title_locked = %v, want %v", conv.TitleLocked, tc.wantLocked)
				}
				msg["conversation_id"] = conv.ID
			} else {
				// The web client's ordinary new chat: the message's opening
				// words as a provisional title.
				msg["title"] = "Check the deals and flag anything odd"
			}
			if w := postChatRequest(t, srv, msg); w.Code != http.StatusOK {
				t.Fatalf("chat: %d %s", w.Code, w.Body.String())
			}
			got, err := st.Get(context.Background(), "u@x.com", "conv-1")
			if err != nil || got == nil {
				t.Fatalf("Get: %v %v", got, err)
			}
			if got.Title != tc.wantTitle {
				t.Errorf("title after the first turn = %q, want %q", got.Title, tc.wantTitle)
			}
			wantCalls := int32(1)
			if tc.wantLocked {
				wantCalls = 0
			}
			if n := engine.titleCalls.Load(); n != wantCalls {
				t.Errorf("titling model calls = %d, want %d", n, wantCalls)
			}
		})
	}
}

// TestConversationCreate_KeptTitleIsLocked pins the stored side against the
// real store: POST /conversations with keep_title locks the title
// (title_locked, the flag a manual rename sets), so the auto-titler's
// UpdateTitle is refused, and caps it like a rename; a title sent without
// keep_title, no title, and the placeholder stay open to it. A later manual
// rename still replaces a kept title, and a keyed create's retry answers with
// the same locked chat.
func TestConversationCreate_KeptTitleIsLocked(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	h := s.Routes()
	ctx := context.Background()

	create := func(t *testing.T, body map[string]any) store.Conversation {
		t.Helper()
		w := do(t, h, http.MethodPost, "/conversations", body, "u@x.com")
		if w.Code != http.StatusOK {
			t.Fatalf("create %v: %d %s", body, w.Code, w.Body.String())
		}
		var conv store.Conversation
		if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil {
			t.Fatalf("decode create: %v", err)
		}
		return conv
	}
	stored := func(t *testing.T, id string) store.Conversation {
		t.Helper()
		w := do(t, h, http.MethodGet, "/conversations/"+id, nil, "u@x.com")
		var resp struct {
			Conversation store.Conversation `json:"conversation"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode get: %v (%s)", err, w.Body.String())
		}
		return resp.Conversation
	}

	t.Run("kept title", func(t *testing.T) {
		body := map[string]any{"title": "Morning sweep", "keep_title": true, "persona": "victoria", "client_request_id": "launch-1"}
		conv := create(t, body)
		if !conv.TitleLocked || !stored(t, conv.ID).TitleLocked {
			t.Fatalf("kept title not locked: created %+v", conv)
		}
		if err := s.store.UpdateTitle(ctx, "u@x.com", conv.ID, "Robot title"); !errors.Is(err, store.ErrTitleLocked) {
			t.Errorf("auto-title on a kept title: want ErrTitleLocked, got %v", err)
		}
		if got := stored(t, conv.ID); got.Title != "Morning sweep" {
			t.Errorf("kept title replaced: %q", got.Title)
		}
		// The keyed retry answers with the chat the first attempt made.
		if again := create(t, body); again.ID != conv.ID || !again.TitleLocked {
			t.Errorf("keyed retry = %+v, want the same locked chat %s", again, conv.ID)
		}
		// A manual rename still wins, and the name stays locked.
		if w := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/rename",
			map[string]string{"title": "Renamed by hand"}, "u@x.com"); w.Code != http.StatusOK {
			t.Fatalf("rename: %d %s", w.Code, w.Body.String())
		}
		if got := stored(t, conv.ID); got.Title != "Renamed by hand" || !got.TitleLocked {
			t.Errorf("after rename: title=%q locked=%v", got.Title, got.TitleLocked)
		}
	})

	t.Run("kept title is capped like a rename", func(t *testing.T) {
		long := strings.Repeat("é", 150) // 300 bytes
		conv := create(t, map[string]any{"title": long, "keep_title": true})
		got := stored(t, conv.ID)
		if len(got.Title) > titleMaxBytes || !utf8.ValidString(got.Title) || !strings.HasPrefix(long, got.Title) || got.Title == "" {
			t.Errorf("kept title = %d bytes (valid UTF-8 %v), want a prefix of at most %d", len(got.Title), utf8.ValidString(got.Title), titleMaxBytes)
		}
	})

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"title without keep_title", map[string]any{"title": "Nueva conversación", "persona": "victoria"}},
		{"no title", map[string]any{"persona": "victoria"}},
		{"placeholder kept", map[string]any{"title": "New conversation", "keep_title": true, "persona": "victoria"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conv := create(t, tc.body)
			if conv.TitleLocked || stored(t, conv.ID).TitleLocked {
				t.Fatalf("%s: title locked at create", tc.name)
			}
			if err := s.store.UpdateTitle(ctx, "u@x.com", conv.ID, "Robot title"); err != nil {
				t.Fatalf("auto-title: %v", err)
			}
			if got := stored(t, conv.ID); got.Title != "Robot title" {
				t.Errorf("auto-title did not land: %q", got.Title)
			}
		})
	}

	t.Run("project chat", func(t *testing.T) {
		proj, err := s.concreteStore(t).CreateProject(ctx, &store.Project{OwnerEmail: "u@x.com", Name: "Growth"})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		kept := create(t, map[string]any{"title": "Weekly pipeline", "keep_title": true, "project_id": proj.ID})
		if !kept.TitleLocked || !stored(t, kept.ID).TitleLocked {
			t.Errorf("project chat with a kept title not locked: %+v", kept)
		}
		standIn := create(t, map[string]any{"title": "Nova conversa", "project_id": proj.ID})
		if standIn.TitleLocked || stored(t, standIn.ID).TitleLocked {
			t.Errorf("project chat with a stand-in title locked: %+v", standIn)
		}
	})
}
