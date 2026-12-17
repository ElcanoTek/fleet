package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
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

// CommitTurnHistory takes 100ms before it writes, so a delete that did not
// wait for the stopped turn would reliably go first.
func (o *deleteOrderStore) CommitTurnHistory(ctx context.Context, convID, turnID string, entries []agent.HistoryEntry) ([]int64, error) {
	time.Sleep(100 * time.Millisecond)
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

func (o *deleteOrderStore) DeleteAllMatching(ctx context.Context, user string, labels, ids []string) ([]string, error) {
	o.record("delete")
	return o.chatStore.DeleteAllMatching(ctx, user, labels, ids)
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

// cancelRequestOnDeleteStore ends the caller's request (cancels its context)
// as the store delete runs: the client went away while its delete was under
// way. It passes the multiplayer lookups through, so the clean-up after the
// delete reads the real chats.
type cancelRequestOnDeleteStore struct {
	chatStore
	st     *store.Store
	cancel context.CancelFunc
}

func (c *cancelRequestOnDeleteStore) GetConversationOwnerAndMultiplayer(ctx context.Context, id string) (*store.Conversation, error) {
	return c.st.GetConversationOwnerAndMultiplayer(ctx, id)
}

func (c *cancelRequestOnDeleteStore) ListActiveMultiplayerAndPendingConversationIDs(ctx context.Context) ([]string, error) {
	return c.st.ListActiveMultiplayerAndPendingConversationIDs(ctx)
}

func (c *cancelRequestOnDeleteStore) Delete(ctx context.Context, user, id string) error {
	c.cancel()
	return c.chatStore.Delete(ctx, user, id)
}

func (c *cancelRequestOnDeleteStore) DeleteByIDs(ctx context.Context, user string, ids []string) (int, error) {
	c.cancel()
	return c.chatStore.DeleteByIDs(ctx, user, ids)
}

func (c *cancelRequestOnDeleteStore) DeleteAllUnpinned(ctx context.Context, user string, ids []string) ([]string, error) {
	c.cancel()
	return c.chatStore.DeleteAllUnpinned(ctx, user, ids)
}

func (c *cancelRequestOnDeleteStore) DeleteAllMatching(ctx context.Context, user string, labels, ids []string) ([]string, error) {
	c.cancel()
	return c.chatStore.DeleteAllMatching(ctx, user, labels, ids)
}

// TestADeleteWhoseRequestEndsEarlyLeavesOtherChatsAlone: a delete runs to
// its end even if the client goes away, and so does the clean-up after it.
// That clean-up looks at other people's chats too (the bulk deletes reconcile
// every Multiplayer chat and every chat with queued work, approvals or a
// patrol); run on the ended request it read each of them as gone and
// cancelled Bob's patrol in his own chat when Alice's delete lost its client.
func TestADeleteWhoseRequestEndsEarlyLeavesOtherChatsAlone(t *testing.T) {
	t.Parallel()

	type deleteReq struct {
		name string
		path string
		body func(aliceConv string) string
		code int
	}
	deletes := []deleteReq{
		{"chat", "/conversations/", nil, http.StatusNoContent},
		{"selected chats", "/conversations", func(id string) string {
			return `{"conversation_ids":["` + id + `"],"confirm":true}`
		}, http.StatusOK},
		{"all matching", "/conversations", func(string) string { return `{"all_matching":true,"confirm":true}` }, http.StatusOK},
		{"temporary chats", "/conversations", nil, http.StatusOK},
	}
	for _, d := range deletes {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			s := serverFixture(t)
			seedUsers(t, s, "alice@x.com", "bob@x.com")
			st := s.concreteStore(t)
			ctx := context.Background()
			aliceConv, err := st.CreateConversation(ctx, "alice@x.com", "tmp", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			bobConv, err := st.CreateConversation(ctx, "bob@x.com", "bob's", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: bobConv.ID, UserEmail: "bob@x.com", Title: "Bob patrol", Prompt: "Scan.", CronExpr: "30 6 * * 1-5"})
			if err != nil {
				t.Fatal(err)
			}

			path := d.path
			if d.body == nil && d.code == http.StatusNoContent {
				path += aliceConv.ID
			}
			var body string
			if d.body != nil {
				body = d.body(aliceConv.ID)
			}
			reqCtx, cancel := context.WithCancel(gatewayContext(path, "alice@x.com"))
			defer cancel()
			s.store = &cancelRequestOnDeleteStore{chatStore: s.store, st: st, cancel: cancel}
			req := httptest.NewRequestWithContext(reqCtx, http.MethodDelete, path, strings.NewReader(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, req)
			if w.Code != d.code {
				t.Fatalf("Alice's delete: status %d, want %d: %s", w.Code, d.code, w.Body.String())
			}
			if c, _ := st.Get(ctx, "alice@x.com", aliceConv.ID); c != nil {
				t.Fatal("Alice's chat was not deleted")
			}
			scheds, err := st.ListChatSchedules(ctx, "bob@x.com", bobConv.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range scheds {
				if got.ID == sc.ID && got.Status != "active" {
					t.Fatalf("Bob's patrol in his own chat is %q after Alice's delete lost its client", got.Status)
				}
			}
		})
	}
}

// failingLookupStore fails the owner lookup (ownerErr) or the roster lookup
// (rosterErr) of the multiplayer reconcile; with neither set it reports the
// real chat as a Multiplayer one.
type failingLookupStore struct {
	chatStore
	st        *store.Store
	ownerErr  error
	rosterErr error
}

func (f *failingLookupStore) GetConversationOwnerAndMultiplayer(ctx context.Context, id string) (*store.Conversation, error) {
	if f.ownerErr != nil {
		return nil, f.ownerErr
	}
	c, err := f.st.GetConversationOwnerAndMultiplayer(ctx, id)
	if c != nil {
		c.Multiplayer = true
	}
	return c, err
}

func (f *failingLookupStore) ListMultiplayerRoster(context.Context, string, string) ([]string, error) {
	return nil, f.rosterErr
}

// TestAFailedLookupLeavesTheChatAsItIs: the Multiplayer reconcile that many
// requests run after they change access (a delete, a team or account change)
// treats a chat it finds gone as gone, cancelling everything in it. A failed
// lookup — the database erring, or the request having ended — is not "gone":
// the chat, its patrol and the participants' queued messages stay as they
// were.
func TestAFailedLookupLeavesTheChatAsItIs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(s *Server, st *store.Store) context.Context
	}{
		{"owner lookup fails", func(s *Server, st *store.Store) context.Context {
			s.store = &failingLookupStore{chatStore: s.store, st: st, ownerErr: errors.New("database unavailable")}
			return context.Background()
		}},
		{"request ended", func(*Server, *store.Store) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}},
		{"roster lookup fails", func(s *Server, st *store.Store) context.Context {
			s.store = &failingLookupStore{chatStore: s.store, st: st, rosterErr: errors.New("database unavailable")}
			return context.Background()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := serverFixture(t)
			seedUsers(t, s, "bob@x.com", "carol@x.com")
			st := s.concreteStore(t)
			ctx := context.Background()
			bobConv, err := st.CreateConversation(ctx, "bob@x.com", "bob's", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: bobConv.ID, UserEmail: "bob@x.com", Title: "Bob patrol", Prompt: "Scan.", CronExpr: "30 6 * * 1-5"})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.EnqueueInput(ctx, store.InputQueueRow{
				ID: "q-carol", ConversationID: bobConv.ID, UserEmail: "carol@x.com", ClientInputID: "cli-carol",
				Message: "carol's question", Attachments: "[]", Mode: store.InputModeQueued,
			}); err != nil {
				t.Fatal(err)
			}

			s.reconcileAllMultiplayerAccess(tc.setup(s, st), bobConv.ID)

			scheds, err := st.ListChatSchedules(ctx, "bob@x.com", bobConv.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range scheds {
				if got.ID == sc.ID && got.Status != "active" {
					t.Fatalf("Bob's patrol is %q after a failed lookup", got.Status)
				}
			}
			items, err := st.ListQueuedInputs(ctx, "", bobConv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 || items[0].State != store.InputStateQueued {
				t.Fatalf("Carol's queued message after a failed lookup: %+v, want it still queued", items)
			}
		})
	}
}

// countingCancelStore counts the calls that cancel a chat's queued work.
type countingCancelStore struct {
	chatStore
	batched, perChat atomic.Int64
}

func (c *countingCancelStore) CancelConversationsQueuedWork(ctx context.Context, ids []string) ([]string, []store.UIAutoSubmit, error) {
	c.batched.Add(1)
	return c.chatStore.CancelConversationsQueuedWork(ctx, ids)
}

func (c *countingCancelStore) CancelQueuedInputs(ctx context.Context, user, convID string, upTo int64) (int, error) {
	c.perChat.Add(1)
	return c.chatStore.CancelQueuedInputs(ctx, user, convID, upTo)
}

func (c *countingCancelStore) CancelActiveUIAutoSubmits(ctx context.Context, convID, callID string) ([]store.UIAutoSubmit, int, error) {
	c.perChat.Add(1)
	return c.chatStore.CancelActiveUIAutoSubmits(ctx, convID, callID)
}

// TestDeletingIdleChatsIsOneCancellation: a bulk delete of chats with nothing
// running in them cancels their queued work in one statement (which soft
// delete still needs: the rows stay), not a Stop per chat, and leaves no Stop
// state behind for them.
func TestDeletingIdleChatsIsOneCancellation(t *testing.T) {
	t.Parallel()

	const user = "alice@x.com"
	s := serverFixture(t)
	seedUsers(t, s, user)
	st := s.concreteStore(t)
	st.SetSoftDelete(true)
	var ids []string
	for i := 0; i < 5; i++ {
		c, err := st.CreateConversation(t.Context(), user, "tmp", "victoria", "openrouter/auto", false)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	if _, _, err := st.EnqueueInput(t.Context(), store.InputQueueRow{
		ID: "q-1", ConversationID: ids[0], UserEmail: user, ClientInputID: "cli-q-1",
		Message: "queued work", Attachments: "[]", Mode: store.InputModeQueued,
	}); err != nil {
		t.Fatal(err)
	}
	counting := &countingCancelStore{chatStore: s.store}
	s.store = counting

	w := do(t, s.Routes(), http.MethodDelete, "/conversations", nil, user)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":5`) {
		t.Fatalf("delete: %d %s, want 5 deleted", w.Code, w.Body.String())
	}
	if b, p := counting.batched.Load(), counting.perChat.Load(); b != 1 || p != 0 {
		t.Fatalf("cancellations: %d batched, %d per chat; want 1 and 0", b, p)
	}
	items, err := st.ListQueuedInputs(t.Context(), user, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.State == store.InputStateQueued {
			t.Fatalf("a queued input outlived the soft delete: %+v", it)
		}
	}
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	for _, id := range ids {
		if _, ok := s.stopEpochs[id]; ok {
			t.Fatal("an idle chat got a Stop boundary")
		}
		if _, ok := s.stopSweepGens[id]; ok {
			t.Fatal("an idle chat got a Stop generation")
		}
		if s.stopSweeps[id] != 0 || s.removing[id] != 0 || s.removalClaims[id] != 0 {
			t.Fatal("the delete left a hold on a chat")
		}
	}
}

// TestRemovedChatsAreForgottenAfterAnHour: what the process remembers of the
// chats it deleted is dropped after removalMemory, oldest first, except a
// chat deleted again since; a delete that deleted nothing leaves nothing.
func TestRemovedChatsAreForgottenAfterAnHour(t *testing.T) {
	t.Parallel()

	s := &Server{}
	end := func(ids, deleted []string) {
		(&conversationRemoval{s: s, ids: ids}).end(deleted)
	}
	age := func(i int) {
		s.inflightMu.Lock()
		s.removals[i].at = time.Now().Add(-2 * removalMemory)
		s.inflightMu.Unlock()
	}

	end([]string{"a"}, []string{"a"})
	end([]string{"b"}, []string{"b"})
	age(0)
	end([]string{"c"}, nil)
	if s.removedHere("a") || !s.removedHere("b") || s.removedHere("c") {
		t.Fatalf("remembered a=%v b=%v c=%v, want only b", s.removedHere("a"), s.removedHere("b"), s.removedHere("c"))
	}
	// b is deleted again (its ID came back): forgetting its first delete
	// keeps the second.
	end([]string{"b"}, []string{"b"})
	age(0)
	end(nil, nil)
	if !s.removedHere("b") || len(s.removals) != 1 {
		t.Fatalf("after b's first delete was forgotten: remembered %v, %d records; want b and 1", s.removedHere("b"), len(s.removals))
	}
	if len(s.removing) != 0 || len(s.removalClaims) != 0 {
		t.Fatalf("marks left: %v, claims left: %v", s.removing, s.removalClaims)
	}
}

// TestADeleteThatFailsHalfwayLeavesTheChatUsable: the marks and holds a
// delete puts on a chat are released however it ends, even by a panic in the
// store delete, so the chat can still start a turn.
func TestADeleteThatFailsHalfwayLeavesTheChatUsable(t *testing.T) {
	t.Parallel()

	const user = "alice@x.com"
	s := serverFixture(t)
	seedUsers(t, s, user)
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	s.agent = eng
	t.Cleanup(func() { eng.release <- struct{}{}; eng.release <- struct{}{} })
	go postChatJSON(t, s, user, map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started

	func() {
		defer func() { _ = recover() }()
		_, _ = s.deleteOwnConversations(t.Context(), user, []string{conv.ID}, nil, func(context.Context, []string) ([]string, error) {
			panic("store delete failed")
		})
	}()
	if s.stopSweepPending(conv.ID) || s.removedForTurn(conv.ID, nil) {
		t.Fatal("the failed delete left the chat held")
	}
	waitFor(t, "the stopped turn to finish", func() bool {
		e, ok := s.getInflight(conv.ID)
		return ok && !e.finishedAt.IsZero()
	})
	go postChatJSON(t, s, user, map[string]any{"message": "again", "conversation_id": conv.ID})
	select {
	case <-eng.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no turn started in the chat after the failed delete")
	}
}

// TestADeleteRefusesAParticipantsTurnAdmittedBeforeIt: a participant's
// message whose access was checked before the owner deleted the chat does not
// start a turn after the delete, even before the delete's clean-up has moved
// the chat's Multiplayer epoch.
func TestADeleteRefusesAParticipantsTurnAdmittedBeforeIt(t *testing.T) {
	t.Parallel()

	st := newFakeChatStore()
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	conv, err := st.CreateConversation(t.Context(), "alice@reklaim.com", "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.convs[conv.ID].Multiplayer = true
	st.mu.Unlock()

	steer := &steerMailbox{user: "bob@reklaim.com", owner: conv.UserEmail}
	if !srv.revalidateMultiplayerTurnAccess(t.Context(), "bob@reklaim.com", conv, steer, nil, nil, func(code int, err error) {
		t.Fatalf("participant's access check: %d %v", code, err)
	}) {
		t.Fatal("participant's access check refused")
	}
	if _, err := srv.deleteOwnConversations(t.Context(), conv.UserEmail, []string{conv.ID}, nil, func(ctx context.Context, _ []string) ([]string, error) {
		return []string{conv.ID}, st.Delete(ctx, conv.UserEmail, conv.ID)
	}); err != nil {
		t.Fatal(err)
	}
	_, _, token, ok, swept := srv.registerTurnChecked(conv.ID, conv.UserEmail, func() {}, steer, nil, "")
	if ok {
		srv.finishTurn(conv.ID, token)
		t.Fatal("a participant's turn admitted before the delete registered in the deleted chat")
	}
	if !swept {
		t.Fatal("the refusal was not reported as the chat going away")
	}
}

// ownerChangeStore runs afterFirstRead once, right after the delete's first
// read of the caller's chats returns (Get for the chat's own delete;
// OwnsConversations, MatchingConversationIDs or TemporaryConversationIDs for
// the bulk ones), and beforeReread once, as the delete reads their owner
// again (OwnedConversationIDs). Nested calls pass straight through.
type ownerChangeStore struct {
	chatStore
	firstReadDone, rereadDone atomic.Bool
	afterFirstRead            func()
	beforeReread              func()
}

func runOnce(done *atomic.Bool, f func()) {
	if f != nil && done.CompareAndSwap(false, true) {
		f()
	}
}

func (o *ownerChangeStore) Get(ctx context.Context, user, id string) (*store.Conversation, error) {
	c, err := o.chatStore.Get(ctx, user, id)
	runOnce(&o.firstReadDone, o.afterFirstRead)
	return c, err
}

func (o *ownerChangeStore) OwnsConversations(ctx context.Context, user string, ids []string) (bool, error) {
	ok, err := o.chatStore.OwnsConversations(ctx, user, ids)
	runOnce(&o.firstReadDone, o.afterFirstRead)
	return ok, err
}

func (o *ownerChangeStore) MatchingConversationIDs(ctx context.Context, user string, labels []string) ([]string, error) {
	ids, err := o.chatStore.MatchingConversationIDs(ctx, user, labels)
	runOnce(&o.firstReadDone, o.afterFirstRead)
	return ids, err
}

func (o *ownerChangeStore) TemporaryConversationIDs(ctx context.Context, user string) ([]string, error) {
	ids, err := o.chatStore.TemporaryConversationIDs(ctx, user)
	runOnce(&o.firstReadDone, o.afterFirstRead)
	return ids, err
}

func (o *ownerChangeStore) OwnedConversationIDs(ctx context.Context, user string, ids []string) ([]string, error) {
	runOnce(&o.rereadDone, o.beforeReread)
	return o.chatStore.OwnedConversationIDs(ctx, user, ids)
}

// TestATransferBeforeTheDeleteLeavesTheNewOwnersWorkAlone: Alice's delete
// read her chats; before it stopped anything, one of them was transferred
// to Bob, who started a reply in it and queued a message or has an
// auto-submit pending. Her delete leaves all of that running and in place,
// and answers as a delete of a chat that is not hers always has: 404 for the
// chat's own delete, 403 for a delete by ids, nothing deleted for the
// filtered ones.
func TestATransferBeforeTheDeleteLeavesTheNewOwnersWorkAlone(t *testing.T) {
	t.Parallel()

	const alice, bob = "alice@x.com", "bob@x.com"
	type deleteReq struct {
		name string
		do   func(t *testing.T, s *Server, convID string) *httptest.ResponseRecorder
		code int
	}
	deletes := []deleteReq{
		{"chat", func(t *testing.T, s *Server, convID string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations/"+convID, nil, alice)
		}, http.StatusNotFound},
		{"selected chats", func(t *testing.T, s *Server, convID string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations",
				map[string]any{"conversation_ids": []string{convID}, "confirm": true}, alice)
		}, http.StatusForbidden},
		{"all matching", func(t *testing.T, s *Server, _ string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations",
				map[string]any{"all_matching": true, "confirm": true}, alice)
		}, http.StatusOK},
		{"temporary chats", func(t *testing.T, s *Server, _ string) *httptest.ResponseRecorder {
			return do(t, s.Routes(), http.MethodDelete, "/conversations", nil, alice)
		}, http.StatusOK},
	}
	for _, d := range deletes {
		for _, work := range []string{"queued message", "auto-submit"} {
			t.Run(d.name+" "+work, func(t *testing.T) {
				t.Parallel()
				s := serverFixture(t)
				seedUsers(t, s, alice, bob)
				st := s.concreteStore(t)
				ctx := context.Background()
				conv, err := st.CreateConversation(ctx, alice, "q", "victoria", "openrouter/auto", false)
				if err != nil {
					t.Fatal(err)
				}
				eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
				s.agent = eng
				t.Cleanup(func() { eng.release <- struct{}{}; eng.release <- struct{}{} })
				s.store = &ownerChangeStore{chatStore: s.store, afterFirstRead: func() {
					if _, err := st.TransferConversation(ctx, alice, conv.ID, bob); err != nil {
						t.Errorf("transfer: %v", err)
						return
					}
					go postChatJSON(t, s, bob, map[string]any{"message": "bob's task", "conversation_id": conv.ID})
					select {
					case <-eng.started:
					case <-time.After(10 * time.Second):
						t.Error("Bob's reply did not start")
						return
					}
					if work == "queued message" {
						if _, _, err := st.EnqueueInput(ctx, store.InputQueueRow{
							ID: "q-bob", ConversationID: conv.ID, UserEmail: bob, ClientInputID: "cli-q-bob",
							Message: "bob's next", Attachments: "[]", Mode: store.InputModeQueued,
						}); err != nil {
							t.Errorf("EnqueueInput: %v", err)
						}
						return
					}
					nowMs := time.Now().UnixMilli()
					if _, err := st.CreateUIAutoSubmit(ctx, store.UIAutoSubmit{
						ConversationID: conv.ID, UserEmail: bob, CallID: "call_bob", ActionID: "submit",
						ValuesJSON: `{}`, DeadlineMs: nowMs + 60_000, Status: store.UIAutoSubmitStatusPending, CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
					}); err != nil {
						t.Errorf("CreateUIAutoSubmit: %v", err)
					}
				}}

				w := d.do(t, s, conv.ID)
				if t.Failed() {
					t.FailNow()
				}
				if w.Code != d.code {
					t.Fatalf("Alice's delete: status %d, want %d: %s", w.Code, d.code, w.Body.String())
				}
				if d.code == http.StatusOK {
					var resp struct {
						Deleted int `json:"deleted"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Deleted != 0 {
						t.Fatalf("Alice's delete answered %s, want deleted 0", w.Body.String())
					}
				}
				if n := eng.cancelled.Load(); n != 0 {
					t.Fatal("Alice's delete stopped Bob's reply in his chat")
				}
				if e, ok := s.getInflight(conv.ID); !ok || !e.IsRunning() {
					t.Fatal("Bob's reply is no longer running")
				}
				if c, _ := st.Get(ctx, bob, conv.ID); c == nil {
					t.Fatal("Bob's chat was deleted")
				}
				if work == "queued message" {
					items, err := st.ListQueuedInputs(ctx, bob, conv.ID)
					if err != nil {
						t.Fatal(err)
					}
					if len(items) != 1 || items[0].State != store.InputStateQueued {
						t.Fatalf("Bob's queued message after Alice's delete: %+v, want it still queued", items)
					}
				} else {
					active, err := st.ListActiveUIAutoSubmits(ctx, conv.ID)
					if err != nil {
						t.Fatal(err)
					}
					if len(active) != 1 {
						t.Fatalf("Bob's auto-submit after Alice's delete: %+v, want it still pending", active)
					}
				}
				s.inflightMu.Lock()
				claims, marks := s.removalClaims[conv.ID], s.removing[conv.ID]
				s.inflightMu.Unlock()
				if claims != 0 || marks != 0 {
					t.Fatalf("Alice's delete left a hold on Bob's chat (claims %d, marks %d)", claims, marks)
				}
				// Bob's queued message runs once his reply is done.
				wantTurns := int32(1)
				if work == "queued message" {
					wantTurns = 2
				}
				for range wantTurns {
					eng.release <- struct{}{}
				}
				waitFor(t, "Bob's turns to finish", func() bool {
					e, ok := s.getInflight(conv.ID)
					return eng.turns.Load() == wantTurns && ok && !e.IsRunning()
				})
				if n := eng.cancelled.Load(); n != 0 {
					t.Fatal("Bob's work was cancelled")
				}
			})
		}
	}
}

// TestTheNewOwnersMessageStartsWhileTheDeleteChecksTheOwner: once Alice's
// delete has begun, no transfer of her chats can, and the delete then reads
// their owner again. A chat transferred to Bob just before that is his: a
// message he sends while Alice's delete is reading the owner starts its turn,
// and the delete stops nothing in it.
func TestTheNewOwnersMessageStartsWhileTheDeleteChecksTheOwner(t *testing.T) {
	t.Parallel()

	const alice, bob = "alice@x.com", "bob@x.com"
	s := serverFixture(t)
	seedUsers(t, s, alice, bob)
	st := s.concreteStore(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, alice, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	s.agent = eng
	t.Cleanup(func() { eng.release <- struct{}{} })
	s.store = &ownerChangeStore{chatStore: s.store,
		afterFirstRead: func() {
			if _, err := st.TransferConversation(ctx, alice, conv.ID, bob); err != nil {
				t.Errorf("transfer: %v", err)
			}
		},
		beforeReread: func() {
			go postChatJSON(t, s, bob, map[string]any{"message": "bob's task", "conversation_id": conv.ID})
			select {
			case <-eng.started:
			case <-time.After(10 * time.Second):
				t.Error("Bob's message started no turn while Alice's delete was reading the chat's owner")
			}
		},
	}
	if w := do(t, s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, alice); w.Code != http.StatusNotFound {
		t.Fatalf("Alice's delete: status %d, want 404: %s", w.Code, w.Body.String())
	}
	if t.Failed() {
		t.FailNow()
	}
	if n := eng.turns.Load(); n != 1 {
		t.Fatalf("%d turns ran, want Bob's one", n)
	}
	if n := eng.cancelled.Load(); n != 0 {
		t.Fatal("Alice's delete stopped Bob's reply")
	}
	if c, _ := st.Get(ctx, bob, conv.ID); c == nil {
		t.Fatal("Bob's chat was deleted")
	}
}

// heldOwnerRereadStore holds the delete's second read of the owner until
// release is closed, signalling entered when it starts.
type heldOwnerRereadStore struct {
	chatStore
	entered chan struct{}
	release chan struct{}
}

func (h *heldOwnerRereadStore) OwnedConversationIDs(ctx context.Context, user string, ids []string) ([]string, error) {
	close(h.entered)
	<-h.release
	return h.chatStore.OwnedConversationIDs(ctx, user, ids)
}

// TestATransferIsRefusedWhileTheChatIsBeingDeleted: from the moment the
// owner's delete begins (while it reads the owner again, and while the store
// deletes the rows) until it ends, a transfer of the chat is refused with
// 409 "this chat is being deleted"; the delete then goes through.
func TestATransferIsRefusedWhileTheChatIsBeingDeleted(t *testing.T) {
	t.Parallel()

	const alice, bob = "alice@x.com", "bob@x.com"
	for _, step := range []string{"owner re-read", "store delete"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			s := serverFixture(t)
			seedUsers(t, s, alice, bob)
			st := s.concreteStore(t)
			conv, err := st.CreateConversation(t.Context(), alice, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			if step == "owner re-read" {
				s.store = &heldOwnerRereadStore{chatStore: s.store, entered: entered, release: release}
			} else {
				s.store = &heldChatDeleteStore{chatStore: s.store, entered: entered, release: release}
			}
			done := make(chan int, 1)
			go func() {
				done <- do(t, s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, alice).Code
			}()
			select {
			case <-entered:
			case code := <-done:
				t.Fatalf("the delete answered %d without reaching the %s", code, step)
			case <-time.After(10 * time.Second):
				t.Fatalf("the delete did not reach the %s", step)
			}
			w := do(t, s.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/transfer", map[string]any{"to_email": bob}, alice)
			close(release)
			if code := <-done; code != http.StatusNoContent {
				t.Fatalf("delete: status %d, want 204", code)
			}
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), errTransferDeleting.Error()) {
				t.Fatalf("transfer during the delete: status %d %q, want 409 %q", w.Code, w.Body.String(), errTransferDeleting.Error())
			}
			if c, _ := st.Get(t.Context(), bob, conv.ID); c != nil {
				t.Fatal("the chat being deleted was transferred")
			}
		})
	}
}

// TestADeleteWaitsForATransferUnderWay: a delete that arrives while the chat
// is changing owner waits for the transfer to end, then reads the owner
// again: if the chat moved, the delete is refused (404) and stops nothing;
// if the transfer did not happen, the delete goes through. A transfer that
// takes too long gets the delete refused with 409.
func TestADeleteWaitsForATransferUnderWay(t *testing.T) {
	t.Parallel()

	const alice, bob = "alice@x.com", "bob@x.com"
	for _, moved := range []bool{true, false} {
		name := "transfer happens"
		if !moved {
			name = "transfer refused"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := serverFixture(t)
			seedUsers(t, s, alice, bob)
			st := s.concreteStore(t)
			conv, err := st.CreateConversation(t.Context(), alice, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			endTransfer, idle := s.beginTransfer(conv.ID)
			if !idle {
				t.Fatal("the transfer could not begin")
			}
			done := make(chan int, 1)
			go func() {
				done <- do(t, s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, alice).Code
			}()
			select {
			case code := <-done:
				endTransfer()
				t.Fatalf("the delete answered %d while the chat was changing owner", code)
			case <-time.After(150 * time.Millisecond):
			}
			if moved {
				if _, err := st.TransferConversation(t.Context(), alice, conv.ID, bob); err != nil {
					t.Fatal(err)
				}
			}
			endTransfer()
			want := http.StatusNoContent
			if moved {
				want = http.StatusNotFound
			}
			if code := <-done; code != want {
				t.Fatalf("delete: status %d, want %d", code, want)
			}
			if c, _ := st.Get(t.Context(), bob, conv.ID); (c != nil) != moved {
				t.Fatalf("Bob has the chat: %v, want %v", c != nil, moved)
			}
		})
	}

	t.Run("transfer takes too long", func(t *testing.T) {
		t.Parallel()
		s := &Server{}
		endTransfer, idle := s.beginTransfer("c1")
		if !idle {
			t.Fatal("the transfer could not begin")
		}
		defer endTransfer()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := s.beginConversationRemoval(ctx, []string{"c1"}); !errors.Is(err, errDeleteTransferring) {
			t.Fatalf("delete during a long transfer: %v, want errDeleteTransferring", err)
		}
		if s.removalInProgress("c1") {
			t.Fatal("a refused delete left a claim on the chat")
		}
		w := httptest.NewRecorder()
		writeDeleteError(w, httptest.NewRequest(http.MethodDelete, "/conversations/c1", nil), errDeleteTransferring, nil)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), errDeleteTransferring.Error()) {
			t.Fatalf("refused delete answered %d %q, want 409", w.Code, w.Body.String())
		}
	})
}

// TestAnAdminDeleteRefusesATurnPreparedBeforeIt: an owner's message whose
// turn was being prepared (the chat read, the owner's access checked) when an
// administrator deleted the chat, to the recycle bin or for good, registered
// once the delete was done and ran in full in the deleted chat, writing its
// messages into the recycle bin. An administrator's delete goes through the
// owner's delete lifecycle, so the message is answered "conversation not
// found" and no turn runs, with or without an input_id.
func TestAnAdminDeleteRefusesATurnPreparedBeforeIt(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{store.AdminRequestDelete, store.AdminRequestPurge} {
		for _, inputID := range []string{"", "in-1"} {
			name := kind
			if inputID != "" {
				name += " with input_id"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				srv, st, eng, _ := adminChatsFixture(t)
				conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
				if err != nil {
					t.Fatal(err)
				}
				// The turn has been prepared and is about to register: an
				// administrator's delete is carried out now.
				var req store.AdminRequest
				var once sync.Once
				srv.beforeTurnRegister = func() {
					once.Do(func() {
						req = adminRequestFor(t, st, conv.ID, kind)
						srv.ExecuteAdminRequests(context.Background())
					})
				}
				body := map[string]any{"message": "hello", "conversation_id": conv.ID}
				if inputID != "" {
					body["input_id"] = inputID
				}
				w := postChatJSON(t, srv, "owner@x", body)
				if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestDone {
					t.Fatalf("the administrator's %s = %+v, %v; want it done", kind, r, err)
				}
				if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
					t.Fatalf("message to a chat an administrator deleted while its turn was prepared: status %d %q, want 404 conversation not found", w.Code, w.Body.String())
				}
				time.Sleep(100 * time.Millisecond)
				eng.mu.Lock()
				turns := eng.turns
				eng.mu.Unlock()
				if turns != 0 {
					t.Fatalf("%d turn(s) ran in the chat the administrator deleted", turns)
				}
				if kind == store.AdminRequestDelete {
					history, err := st.LoadHistory(t.Context(), conv.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, e := range history {
						if e.Role == "user" || e.Role == "assistant" {
							t.Fatalf("a %s message landed in the chat in the recycle bin: %s", e.Role, e.Content)
						}
					}
				}
			})
		}
	}
}

// adminDeleteOrderStore records, in order, a turn's terminal history commit
// (whether it landed) and an administrator's move to the recycle bin or
// permanent delete, so a test can see whether a stopped turn finished its
// writes before the request was done.
type adminDeleteOrderStore struct {
	*store.Store
	mu     sync.Mutex
	events []string
}

func (o *adminDeleteOrderStore) record(e string) {
	o.mu.Lock()
	o.events = append(o.events, e)
	o.mu.Unlock()
}

func (o *adminDeleteOrderStore) recorded() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.events...)
}

// CommitTurnHistory takes 100ms before it writes, so a delete that did not
// wait for the stopped turn would reliably be done first.
func (o *adminDeleteOrderStore) CommitTurnHistory(ctx context.Context, convID, turnID string, entries []agent.HistoryEntry) ([]int64, error) {
	time.Sleep(100 * time.Millisecond)
	ids, err := o.Store.CommitTurnHistory(ctx, convID, turnID, entries)
	if err != nil {
		o.record("commit failed")
	} else {
		o.record("commit")
	}
	return ids, err
}

func (o *adminDeleteOrderStore) AdminMoveChatToBin(ctx context.Context, convID, notice string) (int, error) {
	o.record("bin")
	return o.Store.AdminMoveChatToBin(ctx, convID, notice)
}

func (o *adminDeleteOrderStore) AdminPurgeChat(ctx context.Context, convID string) error {
	o.record("purge")
	return o.Store.AdminPurgeChat(ctx, convID)
}

// TestAnAdminDeleteStopsTheChatsTurnAndWaitsForIt: an administrator's delete
// of a chat with a reply being written stopped the reply but did not wait for
// it, so a permanent delete took the rows, the private stash, the sandbox and
// the workspace away while the stopped turn was still unwinding: its last
// writes failed on the deleted rows, and it could restore files into the
// workspace after the sweep. The delete now waits for the stopped turn to
// finish before it is done. A permanent delete stops the turn first, so its
// writes land before the rows go; the recycle bin moves the chat first (a
// failed move leaves the chat as it was), then stops the turn and waits.
func TestAnAdminDeleteStopsTheChatsTurnAndWaitsForIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		kind string
		want []string
	}{
		{store.AdminRequestDelete, []string{"bin", "commit"}},
		{store.AdminRequestPurge, []string{"commit", "purge"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
			srv.agent = eng
			// Never leave the turn blocked past the test (the release
			// channel is buffered).
			t.Cleanup(func() { eng.release <- struct{}{} })
			order := &adminDeleteOrderStore{Store: st}
			srv.store = order

			go postChatJSON(t, srv, "owner@x", map[string]any{"message": "long task", "conversation_id": conv.ID})
			<-eng.started

			req := adminRequestFor(t, st, conv.ID, tc.kind)
			srv.ExecuteAdminRequests(context.Background())
			if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Fatalf("the administrator's %s = %+v, %v; want it done", tc.kind, r, err)
			}
			if n := eng.cancelled.Load(); n != 1 {
				t.Fatalf("the administrator's %s left the chat's turn running (cancelled %d)", tc.kind, n)
			}
			if got := order.recorded(); !slices.Equal(got, tc.want) {
				t.Fatalf("store calls by the time the %s was done: %v, want %v", tc.kind, got, tc.want)
			}
			time.Sleep(100 * time.Millisecond)
			if n := eng.turns.Load(); n != 1 {
				t.Fatalf("%d turns ran, want only the stopped one", n)
			}
		})
	}
}

// heldFinishStore holds a turn's last write, the one that records it finished
// (FinishTurn, which its buffer makes once it is sealed), until the test lets
// it go, and records it among the admin request's writes.
type heldFinishStore struct {
	*adminDeleteOrderStore
	entered chan struct{}
	release chan struct{}
}

func (h *heldFinishStore) FinishTurn(ctx context.Context, turnID string, status store.TurnStatus, finishedAt int64, lossy bool) error {
	select {
	case h.entered <- struct{}{}:
	default:
	}
	<-h.release
	h.record("finish")
	return h.adminDeleteOrderStore.FinishTurn(ctx, turnID, status, finishedAt, lossy)
}

// TestAnAdminDeleteWaitsForATurnWritingItsEnd: a turn whose reply is over but
// which is still writing its end (its buffer sealed, its last events and its
// finish not yet written, which can take seconds on a slow database) did not
// count as running, so a delete neither stopped it nor waited for it: a
// permanent delete took the rows before those writes. A delete now waits for
// every turn of the chat that has not finished, and stops the ones still
// running.
func TestAnAdminDeleteWaitsForATurnWritingItsEnd(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		kind string
		want []string
	}{
		{store.AdminRequestDelete, []string{"commit", "bin", "finish"}},
		{store.AdminRequestPurge, []string{"commit", "finish", "purge"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
			srv.agent = eng
			held := &heldFinishStore{
				adminDeleteOrderStore: &adminDeleteOrderStore{Store: st},
				entered:               make(chan struct{}, 1),
				release:               make(chan struct{}),
			}
			var once sync.Once
			letFinish := func() { once.Do(func() { close(held.release) }) }
			t.Cleanup(letFinish)
			srv.store = held

			go postChatJSON(t, srv, "owner@x", map[string]any{"message": "short task", "conversation_id": conv.ID})
			<-eng.started
			eng.release <- struct{}{}
			select {
			case <-held.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the turn never wrote its end")
			}

			req := adminRequestFor(t, st, conv.ID, tc.kind)
			done := make(chan struct{})
			go func() {
				srv.ExecuteAdminRequests(context.Background())
				close(done)
			}()
			select {
			case <-done:
				t.Fatalf("the administrator's %s was done while the chat's turn was still writing its end (store calls %v)", tc.kind, held.recorded())
			case <-time.After(300 * time.Millisecond):
			}
			letFinish()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("the administrator's %s never finished", tc.kind)
			}
			if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Fatalf("the administrator's %s = %+v, %v; want it done", tc.kind, r, err)
			}
			if got := held.recorded(); !slices.Equal(got, tc.want) {
				t.Fatalf("store calls: %v, want %v", got, tc.want)
			}
		})
	}
}

// slowUnwindEngine is a turn that, once stopped, takes unwind to return (a
// sandbox command still finishing, say), so the turn's own end, which puts
// the chat owner's private files back into the chat's folder, comes that
// long after the stop.
type slowUnwindEngine struct {
	*gatedEngine
	unwind time.Duration
}

func (e *slowUnwindEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	res, err := e.gatedEngine.RunTurn(ctx, in, sink)
	if ctx.Err() != nil {
		time.Sleep(e.unwind)
	}
	return res, err
}

// TestAPermanentDeleteLeavesNoFilesOfAStoppedTurnBehind: an administrator's
// permanent delete stopped a participant's reply but did not wait for it, and
// removed the chat's private stash and swept its folder while the reply was
// still winding down. The reply's own end puts the owner's private files back
// into the chat's folder, so it made the folder again after the sweep had
// removed it, and the chat's files outlived the delete on disk. The delete now
// waits for the reply's end before it removes anything, so neither the
// folder nor the stash is left. Real directories, not a recorded order.
func TestAPermanentDeleteLeavesNoFilesOfAStoppedTurnBehind(t *testing.T) {
	// FLEET_WORKSPACE_ROOT is process-wide, so this test is not parallel.
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	srv, st, _, _ := adminChatsFixture(t)
	seedUser(t, st, "mate@x")
	ctx := t.Context()
	conv, err := st.CreateConversation(ctx, "owner@x", "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, "owner@x", conv.ID, true, []string{"mate@x"}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	wsDir, err := tools.EnsureWorkspaceDir(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerFile := filepath.Join(wsDir, uploadsDir, "slug1", "owner-secret.csv")
	if err := os.MkdirAll(filepath.Dir(ownerFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerFile, []byte("owner_private_attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	stashDir, err := srv.privateWorkspaceStashDir(conv.ID)
	if err != nil {
		t.Fatal(err)
	}

	eng := &slowUnwindEngine{
		gatedEngine: &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)},
		unwind:      300 * time.Millisecond,
	}
	srv.agent = eng
	go postChatJSON(t, srv, "mate@x", map[string]any{"message": "long task", "conversation_id": conv.ID})
	select {
	case <-eng.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the participant's reply never started")
	}
	if _, err := os.Stat(ownerFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the participant's turn did not move the owner's private file out of the chat's folder (%v)", err)
	}

	req := adminRequestFor(t, st, conv.ID, store.AdminRequestPurge)
	srv.ExecuteAdminRequests(context.Background())
	if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestDone {
		t.Fatalf("the permanent delete = %+v, %v; want it done", r, err)
	}
	// Everything settles: the stopped reply's end, then the delete's
	// background sweep.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if e, ok := srv.getInflight(conv.ID); !ok || !e.finishedAt.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stopped reply never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	srv.background.StopAndWait()
	for _, dir := range []string{wsDir, stashDir} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still on disk after the permanent delete (%v)", dir, err)
		}
	}
}

// TestAnAdminDeleteWaitsForATransferUnderWay: an administrator's delete of a
// chat that is changing owner waits for the transfer to end, as the owner's
// delete does, instead of deleting the chat in the middle of it. A transfer
// that takes too long gets the delete refused with a reason the administrator
// can act on.
func TestAnAdminDeleteWaitsForATransferUnderWay(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{store.AdminRequestDelete, store.AdminRequestPurge} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			endTransfer, idle := srv.beginTransfer(conv.ID)
			if !idle {
				t.Fatal("the transfer could not begin")
			}
			req := adminRequestFor(t, st, conv.ID, kind)
			done := make(chan struct{})
			go func() {
				defer close(done)
				srv.ExecuteAdminRequests(context.Background())
			}()
			select {
			case <-done:
				endTransfer()
				t.Fatalf("the administrator's %s went ahead while the chat was changing owner", kind)
			case <-time.After(150 * time.Millisecond):
			}
			endTransfer()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("the administrator's %s never went ahead once the transfer ended", kind)
			}
			if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Fatalf("the administrator's %s = %+v, %v; want it done", kind, r, err)
			}
		})
	}

	t.Run("transfer takes too long", func(t *testing.T) {
		t.Parallel()
		if got := adminRequestFailure(t.Context(), errDeleteTransferring); got != errDeleteTransferring.Error() {
			t.Fatalf("an administrator's delete refused during a long transfer reads %q, want %q", got, errDeleteTransferring.Error())
		}
	})
}

// failingAdminDeleteStore fails an administrator's move to the recycle bin
// and permanent delete, as a database error would.
type failingAdminDeleteStore struct {
	*store.Store
}

func (failingAdminDeleteStore) AdminMoveChatToBin(context.Context, string, string) (int, error) {
	return 0, errors.New("the database went away")
}

func (failingAdminDeleteStore) AdminPurgeChat(context.Context, string) error {
	return errors.New("the database went away")
}

// TestAFailedAdminDeleteLeavesTheChatUsable: when the store refuses an
// administrator's delete, the request fails and the chat is released: no
// mark or drain hold is left on it, and its owner's next message starts a
// turn. A failed move to the recycle bin stopped nothing, so the reply being
// written runs on; a failed permanent delete has already stopped it, as an
// owner's failed delete does.
func TestAFailedAdminDeleteLeavesTheChatUsable(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{store.AdminRequestDelete, store.AdminRequestPurge} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
			srv.agent = eng
			t.Cleanup(func() { eng.release <- struct{}{}; eng.release <- struct{}{} })
			srv.store = failingAdminDeleteStore{Store: st}
			go postChatJSON(t, srv, "owner@x", map[string]any{"message": "long task", "conversation_id": conv.ID})
			<-eng.started

			req := adminRequestFor(t, st, conv.ID, kind)
			srv.ExecuteAdminRequests(context.Background())
			if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestFailed {
				t.Fatalf("the administrator's failed %s = %+v, %v; want it failed", kind, r, err)
			}
			if srv.stopSweepPending(conv.ID) || srv.removedForTurn(conv.ID, nil) || srv.removalInProgress(conv.ID) {
				t.Fatal("the failed delete left the chat held")
			}
			stopped := kind == store.AdminRequestPurge
			if n := eng.cancelled.Load(); (n == 1) != stopped {
				t.Fatalf("the failed %s cancelled %d turn(s), want stopped %v", kind, n, stopped)
			}
			if !stopped {
				eng.release <- struct{}{}
			}
			waitFor(t, "the first turn to finish", func() bool {
				e, ok := srv.getInflight(conv.ID)
				return ok && !e.finishedAt.IsZero()
			})
			go postChatJSON(t, srv, "owner@x", map[string]any{"message": "again", "conversation_id": conv.ID})
			select {
			case <-eng.started:
			case <-time.After(5 * time.Second):
				t.Fatalf("no turn started in the chat after the failed %s", kind)
			}
		})
	}
}

// heldCallStore holds one store call, the stopped turn's history commit
// ("commit") or the move to the recycle bin ("bin"), until release is
// closed, signalling entered when the first such call starts.
type heldCallStore struct {
	*store.Store
	hold    string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *heldCallStore) wait(call string) {
	if h.hold == call {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
}

func (h *heldCallStore) CommitTurnHistory(ctx context.Context, convID, turnID string, entries []agent.HistoryEntry) ([]int64, error) {
	h.wait("commit")
	return h.Store.CommitTurnHistory(ctx, convID, turnID, entries)
}

func (h *heldCallStore) AdminMoveChatToBin(ctx context.Context, convID, notice string) (int, error) {
	h.wait("bin")
	return h.Store.AdminMoveChatToBin(ctx, convID, notice)
}

// TestAMessageToABusyChatBeingDeletedIsRefused: a message sent while the
// chat's reply is still running takes the queue path, not a turn of its own,
// and a delete under way did not refuse it there. It was acknowledged as
// queued (202), then went with the chat unanswered, or waited in the recycle
// bin. Sent once a delete has begun (the owner's or an administrator's, while
// it waits for the stopped reply or moves the chat to the bin), it is now
// answered "conversation not found" and nothing of it waits in the chat.
func TestAMessageToABusyChatBeingDeletedIsRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, hold string
		del        func(t *testing.T, srv *Server, st *store.Store, convID string)
	}{
		{"owner's delete", "commit", func(t *testing.T, srv *Server, _ *store.Store, convID string) {
			if w := do(t, srv.Routes(), http.MethodDelete, "/conversations/"+convID, nil, "owner@x"); w.Code != http.StatusNoContent {
				t.Errorf("owner's delete: status %d: %s", w.Code, w.Body.String())
			}
		}},
		{"administrator's delete", "bin", func(t *testing.T, srv *Server, st *store.Store, convID string) {
			adminRequestFor(t, st, convID, store.AdminRequestDelete)
			srv.ExecuteAdminRequests(context.Background())
		}},
		{"administrator's purge", "commit", func(t *testing.T, srv *Server, st *store.Store, convID string) {
			adminRequestFor(t, st, convID, store.AdminRequestPurge)
			srv.ExecuteAdminRequests(context.Background())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
			srv.agent = eng
			t.Cleanup(func() { eng.release <- struct{}{} })
			held := &heldCallStore{Store: st, hold: tc.hold, entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(held.release) })
			t.Cleanup(release)
			srv.store = held
			go postChatJSON(t, srv, "owner@x", map[string]any{"message": "long task", "conversation_id": conv.ID})
			<-eng.started

			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.del(t, srv, st, conv.ID)
			}()
			select {
			case <-held.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the delete never reached the held call")
			}
			if e, ok := srv.getInflight(conv.ID); !ok || !e.IsRunning() {
				t.Fatal("the chat's reply is no longer running, so the message would not take the queue path")
			}
			w := postChatJSON(t, srv, "owner@x", map[string]any{"message": "one more", "conversation_id": conv.ID, "input_id": "late-1"})
			release()
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("the delete never finished")
			}
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
				t.Fatalf("message to a busy chat being deleted: status %d %q, want 404 conversation not found", w.Code, w.Body.String())
			}
			if row, err := st.LookupInput(t.Context(), conv.ID, "late-1"); err != nil {
				t.Fatal(err)
			} else if row != nil && (row.State == store.InputStateQueued || row.State == store.InputStateRunning) {
				t.Fatalf("the refused message waits in the deleted chat: %+v", *row)
			}
		})
	}
}

// deleteBeforeClaimStore carries out an administrator's delete of the chat
// just before a direct submission's claim is written: the submission read the
// chat while it still existed, and the chat is gone, or in the recycle bin,
// by the time its input_id is claimed.
type deleteBeforeClaimStore struct {
	*store.Store
	once sync.Once
	del  func()
}

func (d *deleteBeforeClaimStore) ClaimDirectInput(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error) {
	d.once.Do(d.del)
	return d.Store.ClaimDirectInput(ctx, r)
}

// TestAMessageClaimedAfterAnAdminDeleteIsNotFound: a message to an idle chat
// carries an input_id (every browser send does) that is claimed before its
// turn starts. When an administrator's delete landed between the chat being
// read and the claim, a permanent delete made the claim fail as a 500
// "internal error", and the recycle bin took a claim row into the deleted
// chat. The claim is now refused by the store and the sender told
// "conversation not found", and nothing is written into the bin.
func TestAMessageClaimedAfterAnAdminDeleteIsNotFound(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{store.AdminRequestDelete, store.AdminRequestPurge} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			srv, st, eng, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), "owner@x", "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			var req store.AdminRequest
			srv.store = &deleteBeforeClaimStore{Store: st, del: func() {
				req = adminRequestFor(t, st, conv.ID, kind)
				srv.ExecuteAdminRequests(context.Background())
			}}
			w := postChatJSON(t, srv, "owner@x", map[string]any{"message": "hello", "conversation_id": conv.ID, "input_id": "in-1"})
			if r, err := st.GetAdminRequest(t.Context(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Fatalf("the administrator's %s = %+v, %v; want it done", kind, r, err)
			}
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
				t.Fatalf("message claimed after the chat was deleted: status %d %q, want 404 conversation not found", w.Code, w.Body.String())
			}
			if row, err := st.LookupInput(t.Context(), conv.ID, "in-1"); err != nil || row != nil {
				t.Fatalf("the message left a row in the deleted chat: %+v, %v", row, err)
			}
			eng.mu.Lock()
			turns := eng.turns
			eng.mu.Unlock()
			if turns != 0 {
				t.Fatalf("%d turn(s) ran in the deleted chat", turns)
			}
		})
	}
}
