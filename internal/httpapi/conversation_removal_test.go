package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// deleteOrderStore records, in order, a turn's terminal history commit
// (whether it landed) and each chat delete, so a test can see whether a
// stopped turn finished its writes before its chat's rows went.
type deleteOrderStore struct {
	chatStore
	mu     sync.Mutex
	events []string
}

func (o *deleteOrderStore) record(e string) {
	o.mu.Lock()
	o.events = append(o.events, e)
	o.mu.Unlock()
}

func (o *deleteOrderStore) recorded() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.events...)
}

func (o *deleteOrderStore) CommitTurnHistory(ctx context.Context, convID, turnID string, entries []agent.HistoryEntry) ([]int64, error) {
	ids, err := o.chatStore.CommitTurnHistory(ctx, convID, turnID, entries)
	if err != nil {
		o.record("commit failed")
	} else {
		o.record("commit")
	}
	return ids, err
}

func (o *deleteOrderStore) Delete(ctx context.Context, user, id string) error {
	o.record("delete")
	return o.chatStore.Delete(ctx, user, id)
}

func (o *deleteOrderStore) DeleteByIDs(ctx context.Context, user string, ids []string) (int, error) {
	o.record("delete")
	return o.chatStore.DeleteByIDs(ctx, user, ids)
}

func (o *deleteOrderStore) DeleteAllUnpinned(ctx context.Context, user string, ids []string) ([]string, error) {
	o.record("delete")
	return o.chatStore.DeleteAllUnpinned(ctx, user, ids)
}

func (o *deleteOrderStore) DeleteAllMatching(ctx context.Context, user, label string, ids []string) ([]string, error) {
	o.record("delete")
	return o.chatStore.DeleteAllMatching(ctx, user, label, ids)
}

// TestDeleteStopsTheChatsTurnBeforeItsRowsGo is QA #2102's finding: a chat
// deleted while a turn ran in it (a reply being written, or a patrol or timer
// run) kept the turn going. It called the model again and its writes then
// failed on the deleted rows. Every owner's delete (the chat's own, and the
// three bulk forms) now cancels the turn and lets it finish its writes (its
// partial history commit) before the rows go, in both delete modes.
func TestDeleteStopsTheChatsTurnBeforeItsRowsGo(t *testing.T) {
	t.Parallel()

	const user = "alice@x.com"
	type deleteReq struct {
		name string
		do   func(t *testing.T, s *Server, convID string) *httptest.ResponseRecorder
		code int
	}
	deletes := []deleteReq{
		{"chat", func(t *testing.T, s *Server, convID string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations/"+convID, nil, user)
		}, http.StatusNoContent},
		{"selected chats", func(t *testing.T, s *Server, convID string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations",
				map[string]any{"conversation_ids": []string{convID}, "confirm": true}, user)
		}, http.StatusOK},
		{"all matching", func(t *testing.T, s *Server, _ string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations",
				map[string]any{"all_matching": true, "confirm": true}, user)
		}, http.StatusOK},
		{"temporary chats", func(t *testing.T, s *Server, _ string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations", nil, user)
		}, http.StatusOK},
	}
	for _, d := range deletes {
		for _, soft := range []bool{false, true} {
			name := d.name
			if soft {
				name += " soft delete"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := serverFixture(t)
				seedUsers(t, s, user)
				st := s.concreteStore(t)
				st.SetSoftDelete(soft)
				conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
				if err != nil {
					t.Fatal(err)
				}
				eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
				s.agent = eng
				// Never leave the turn blocked past the test (the release
				// channel is buffered).
				t.Cleanup(func() { eng.release <- struct{}{} })
				order := &deleteOrderStore{chatStore: s.store}
				s.store = order

				go postChatJSON(t, s, user, map[string]any{"message": "long task", "conversation_id": conv.ID})
				<-eng.started

				w := d.do(t, s, conv.ID)
				if w.Code != d.code {
					t.Fatalf("delete: status %d, want %d: %s", w.Code, d.code, w.Body.String())
				}
				if d.code == http.StatusOK {
					var resp struct {
						Deleted int `json:"deleted"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Deleted != 1 {
						t.Fatalf("delete answered %s, want deleted 1", w.Body.String())
					}
				}
				if n := eng.cancelled.Load(); n != 1 {
					t.Fatalf("the delete left the chat's turn running (cancelled %d)", n)
				}
				if got, want := order.recorded(), []string{"commit", "delete"}; !slices.Equal(got, want) {
					t.Fatalf("store calls %v, want %v: the stopped turn's writes must land before the chat is deleted", got, want)
				}
				if c, _ := st.Get(t.Context(), user, conv.ID); c != nil {
					t.Fatal("the chat was not deleted")
				}
				time.Sleep(100 * time.Millisecond)
				if n := eng.turns.Load(); n != 1 {
					t.Fatalf("%d turns ran, want only the stopped one", n)
				}
			})
		}
	}
}

// TestDeleteOfSomeoneElsesChatStopsNothing: the delete stops a chat's work
// before deleting it, so the ownership check must come first. A delete of a
// chat that is not the caller's is a 404 and leaves its turn running.
func TestDeleteOfSomeoneElsesChatStopsNothing(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com", "mallory@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	s.agent = eng
	go postChatJSON(t, s, "alice@x.com", map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started

	if w := do(t, s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, "mallory@x.com"); w.Code != http.StatusNotFound {
		t.Fatalf("someone else's delete: status %d, want 404", w.Code)
	}
	if w := do(t, s.Routes(), http.MethodDelete, "/conversations",
		map[string]any{"conversation_ids": []string{conv.ID}, "confirm": true}, "mallory@x.com"); w.Code != http.StatusForbidden {
		t.Fatalf("someone else's bulk delete: status %d, want 403", w.Code)
	}
	for _, body := range []any{nil, map[string]any{"all_matching": true, "confirm": true}} {
		if w := do(t, s.Routes(), http.MethodDelete, "/conversations", body, "mallory@x.com"); w.Code != http.StatusOK {
			t.Fatalf("someone else's filtered delete: status %d", w.Code)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := eng.cancelled.Load(); n != 0 {
		t.Fatal("someone else's delete stopped the owner's turn")
	}
	if c, _ := s.store.Get(t.Context(), "alice@x.com", conv.ID); c == nil {
		t.Fatal("someone else's delete deleted the chat")
	}
	eng.release <- struct{}{}
	waitFor(t, "the owner's turn to finish", func() bool {
		e, ok := s.getInflight(conv.ID)
		return ok && !e.IsRunning()
	})
	if n := eng.cancelled.Load(); n != 0 {
		t.Fatal("the owner's turn was cancelled")
	}
}

// TestDeleteRefusesATurnPreparedBeforeIt: a turn whose preparation began
// before the delete (it read the chat while the chat still existed) and that
// registers after it must not start — not an owner's message, and not a
// queued input being drained (a patrol or timer run waits in the queue the
// same way). In soft-delete mode the rows survive, so such a turn would
// otherwise run in full on the deleted chat.
func TestDeleteRefusesATurnPreparedBeforeIt(t *testing.T) {
	t.Parallel()

	const user = "alice@x.com"
	for _, queued := range []bool{false, true} {
		for _, soft := range []bool{false, true} {
			name := "message"
			if queued {
				name = "queued input"
			}
			if soft {
				name += " soft delete"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := serverFixture(t)
				seedUsers(t, s, user)
				s.concreteStore(t).SetSoftDelete(soft)
				conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
				if err != nil {
					t.Fatal(err)
				}
				eng := &fakeEngine{}
				s.agent = eng
				// The turn has been prepared (the chat read, the owner's
				// access checked) and is about to register: the owner
				// deletes the chat now.
				var once sync.Once
				s.beforeTurnRegister = func() {
					once.Do(func() {
						if w := do(t, s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, user); w.Code != http.StatusNoContent {
							t.Errorf("delete: status %d: %s", w.Code, w.Body.String())
						}
					})
				}
				if queued {
					if _, _, err := s.store.EnqueueInput(t.Context(), store.InputQueueRow{
						ID: "q-1", ConversationID: conv.ID, UserEmail: user, ClientInputID: "cli-q-1",
						Message: "queued work", Attachments: "[]", Mode: store.InputModeQueued,
					}); err != nil {
						t.Fatal(err)
					}
					s.maybeDrainQueue(conv.ID)
				} else {
					w := postChatJSON(t, s, user, map[string]any{"message": "hello", "conversation_id": conv.ID})
					if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
						t.Fatalf("message to a chat deleted while its turn was prepared: status %d %q, want 404 conversation not found", w.Code, w.Body.String())
					}
				}
				time.Sleep(100 * time.Millisecond)
				eng.mu.Lock()
				turns := eng.turns
				eng.mu.Unlock()
				if turns != 0 {
					t.Fatalf("%d turn(s) ran in the deleted chat", turns)
				}
				if queued && soft {
					items, err := s.store.ListQueuedInputs(t.Context(), user, conv.ID)
					if err != nil {
						t.Fatal(err)
					}
					if len(items) != 0 {
						t.Fatalf("the queued input outlived the delete: %+v", items)
					}
				}
			})
		}
	}
}

// heldChatDeleteStore holds Delete until release is closed, signalling
// entered when it starts.
type heldChatDeleteStore struct {
	chatStore
	entered chan struct{}
	release chan struct{}
}

func (b *heldChatDeleteStore) Delete(ctx context.Context, user, id string) error {
	close(b.entered)
	<-b.release
	return b.chatStore.Delete(ctx, user, id)
}

// TestNoTurnStartsWhileAChatIsBeingDeleted: from the moment a delete starts
// stopping a chat's work until the rows are gone, a message to the chat
// starts no turn.
func TestNoTurnStartsWhileAChatIsBeingDeleted(t *testing.T) {
	t.Parallel()

	const user = "alice@x.com"
	s := serverFixture(t)
	seedUsers(t, s, user)
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &fakeEngine{}
	s.agent = eng
	blocking := &heldChatDeleteStore{chatStore: s.store, entered: make(chan struct{}), release: make(chan struct{})}
	s.store = blocking

	done := make(chan int, 1)
	go func() {
		done <- do(t, s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, user).Code
	}()
	<-blocking.entered
	w := postChatJSON(t, s, user, map[string]any{"message": "hello", "conversation_id": conv.ID})
	close(blocking.release)
	if code := <-done; code != http.StatusNoContent {
		t.Fatalf("delete: status %d", code)
	}
	if w.Code != http.StatusNotFound {
		t.Fatalf("message during the delete: status %d %q, want 404", w.Code, w.Body.String())
	}
	eng.mu.Lock()
	turns := eng.turns
	eng.mu.Unlock()
	if turns != 0 {
		t.Fatalf("%d turn(s) started in a chat being deleted", turns)
	}
}
