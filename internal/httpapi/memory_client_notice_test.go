package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/principal"
	"github.com/ElcanoTek/fleet/internal/store"
)

// memoryWriteStore records whether a mined fact was saved or only proposed.
type memoryWriteStore struct {
	*fakeChatStore
	mu     sync.Mutex
	writes []string
}

func (s *memoryWriteStore) CreateAutoMemory(_ context.Context, _, convID, content, kind string, _ ...store.MemoryOption) (*store.Memory, error) {
	s.record("saved")
	return &store.Memory{ID: "m1", Content: content, Kind: kind, ConversationID: convID}, nil
}

func (s *memoryWriteStore) CreateMemoryProposal(_ context.Context, _, convID string, p store.MemoryProposalParams) (*store.Memory, error) {
	s.record("proposed")
	return &store.Memory{ID: "m1", Content: p.Content, Kind: p.Kind, ConversationID: convID}, nil
}

func (s *memoryWriteStore) record(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, what)
}

func (s *memoryWriteStore) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.writes)
}

func newMemoryWriteServer(t *testing.T) (*Server, *memoryWriteStore) {
	t.Helper()
	st := &memoryWriteStore{fakeChatStore: newFakeChatStore()}
	eng := &fakeEngine{extractFacts: []agent.ExtractedFact{{Content: "prefers short answers", Kind: "preference"}}}
	srv := newDefaultChatServer(t, eng, st)
	srv.cfg.SetMemoryAutoIndexEnabled(true)
	srv.lastMaintenance.Store(time.Now().UnixNano()) // the fake has no maintenance queries
	return srv, st
}

// chatRequestFrom is a POST /chat as p, from the client named in the header.
func chatRequestFrom(p principal.Principal, client, body string) *http.Request {
	r := httptest.NewRequestWithContext(principal.With(context.Background(), p), http.MethodPost, "/chat", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if client != "" {
		r.Header.Set("X-Fleet-Client", client)
	}
	return r
}

// The notice with its Undo stands in for the click, so a memory is saved
// without one only when the client that sent the message shows it. queued is
// the same message sent while another turn runs: only the web UI is still
// there when the turn that drains it ends.
func TestAutoSaveNeedsAClientThatShowsTheNotice(t *testing.T) {
	t.Parallel()
	const user = "u@x.com"
	session := principal.Principal{Email: user, AuthMethod: principal.MethodSession}
	key := principal.Principal{Email: user, AuthMethod: principal.MethodAPIKey}
	for _, tc := range []struct {
		name           string
		who            principal.Principal
		client         string
		direct, queued string
	}{
		{"web", session, "", "saved", "saved"},
		{"fleet chat", key, "fleet-chat", "saved", "proposed"},
		{"fleet chat, other case", key, " Fleet-Chat ", "saved", "proposed"},
		{"fleet acp", key, "fleet-acp", "proposed", "proposed"},
		{"unknown client", session, "someone-else", "proposed", "proposed"},
		{"script with an API key", key, "", "proposed", "proposed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, st := newMemoryWriteServer(t)
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, chatRequestFrom(tc.who, tc.client, `{"message":"I prefer short answers","persona":"generic","model":"any/model"}`))
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			srv.activeTurns.Wait()
			if got := st.recorded(); !slices.Equal(got, []string{tc.direct}) {
				t.Errorf("direct: %v, want %s", got, tc.direct)
			}
			event := map[string]string{"saved": "memory.auto_saved", "proposed": "memory.proposed"}[tc.direct]
			if !strings.Contains(w.Body.String(), "event: "+event+"\n") {
				t.Errorf("stream lacks %s", event)
			}

			srv, st = newMemoryWriteServer(t)
			conv, err := st.CreateConversation(context.Background(), user, "t", "generic", "any/model", false)
			if err != nil {
				t.Fatal(err)
			}
			w = httptest.NewRecorder()
			req := chatRequest{ConversationID: conv.ID, Message: "I prefer short answers"}
			if !srv.handleBusySubmit(w, chatRequestFrom(tc.who, tc.client, "{}"), user, conv, req, nil) {
				t.Fatalf("not queued: %d %s", w.Code, w.Body.String())
			}
			srv.maybeDrainQueue(conv.ID)
			waitFor(t, "the queued message's memory", func() bool { return len(st.recorded()) > 0 })
			srv.activeTurns.Wait()
			if got := st.recorded(); !slices.Equal(got, []string{tc.queued}) {
				t.Errorf("queued: %v, want %s", got, tc.queued)
			}
		})
	}
}
