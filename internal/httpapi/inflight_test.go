package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

// TestInflightRegistry covers the cancel-on-replace + token-scoped
// finish semantics of registerTurn / finishTurn. Each call returns a
// fresh buffer plus a monotonic token the finish call must present.
func TestInflightRegistry_RefusesWhileRunning(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)

	// Register a turn for conv "A".
	ctx1, cancel1 := context.WithCancel(context.Background())
	buf1, _, tok1, ok := s.registerTurn("A", cancel1)
	if !ok {
		t.Fatal("first register refused")
	}

	// A second submission while the first is RUNNING is refused (#785): the
	// running turn is never implicitly cancelled — the input queues instead.
	_, cancel2 := context.WithCancel(context.Background())
	if _, _, _, ok := s.registerTurn("A", cancel2); ok {
		t.Fatal("registerTurn replaced a running turn; #785 requires refusal")
	}
	cancel2()
	if ctx1.Err() != nil {
		t.Error("running turn was cancelled by a second submission")
	}

	// After the first finishes, a new register evicts the RETAINED entry and
	// seals its buffer, exactly as before.
	s.finishTurn("A", tok1)
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	buf3, _, tok3, ok := s.registerTurn("A", cancel3)
	if !ok {
		t.Fatal("register after finish refused")
	}
	if tok3 == tok1 {
		t.Error("replacement should have a fresh token")
	}
	if buf3 == buf1 {
		t.Error("replacement should have a fresh buffer")
	}
	if ctx3.Err() != nil {
		t.Error("replacement turn was cancelled prematurely")
	}
	// Emit on the old sealed buffer must be a no-op.
	before := buf1.HighestID()
	buf1.Emit("should-drop", nil)
	if buf1.HighestID() != before {
		t.Errorf("old buffer accepted post-finish emit")
	}
	cancel1()
}

func TestInflightRegistry_FinishScopedByToken(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)

	_, cancel1 := context.WithCancel(context.Background())
	_, _, tok1, _ := s.registerTurn("A", cancel1)

	// Finish the first turn, then start a replacement (the only order the
	// #785 refusal semantics allow).
	s.finishTurn("A", tok1)
	_, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	_, _, _, _ = s.registerTurn("A", cancel2)

	// A late duplicate finishTurn with the STALE token (the old turn's
	// deferred finisher firing again) MUST NOT mutate the replacement entry.
	s.finishTurn("A", tok1)

	s.inflightMu.Lock()
	entry, present := s.inflight["A"]
	s.inflightMu.Unlock()
	if !present {
		t.Fatal("replacement entry was clobbered by stale finishTurn")
	}
	if !entry.IsRunning() {
		t.Error("replacement entry was marked finished by stale finishTurn")
	}

	cancel1()
}

func TestInflightRegistry_CancelInflight(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)

	ctx, cancel := context.WithCancel(context.Background())
	_, _, tok, _ := s.registerTurn("A", cancel)
	defer s.finishTurn("A", tok)

	if !s.cancelInflight("A") {
		t.Fatal("cancelInflight returned false for live entry")
	}
	if ctx.Err() == nil {
		t.Error("turn context was not cancelled")
	}
	if s.cancelInflight("nonexistent") {
		t.Error("cancelInflight returned true for missing entry")
	}
}

// A finished buffer is retained in the map but cancelInflight should
// report it as no-op (nothing to stop).
func TestInflightRegistry_CancelAfterFinishIsNoOp(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)

	_, cancel := context.WithCancel(context.Background())
	_, _, tok, _ := s.registerTurn("A", cancel)
	s.finishTurn("A", tok)

	if s.cancelInflight("A") {
		t.Error("cancelInflight returned true for already-finished turn")
	}
	// Retained entry should still be in the map for replay.
	entry, ok := s.getInflight("A")
	if !ok {
		t.Fatal("finished entry was evicted immediately; expected retention")
	}
	if entry.IsRunning() {
		t.Error("retained entry reports still-running")
	}

	// Manually evict so the TTL timer doesn't leak across tests.
	s.inflightMu.Lock()
	delete(s.inflight, "A")
	s.inflightMu.Unlock()
}

// TestCancelEndpoint_OwnerScoped confirms POST /conversations/{id}/cancel
// only cancels turns owned by the calling user, and returns 404 for a
// conversation owned by someone else (so a token leak can't be used to
// kill another tenant's work).
func TestCancelEndpoint_OwnerScoped(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Register an in-flight turn under that conv.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, tok, _ := s.registerTurn(conv.ID, cancel)
	defer s.finishTurn(conv.ID, tok)

	h := s.Routes()

	// Bob (not the owner) cannot cancel — handler must return 404.
	rr := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/cancel", nil, "bob@x.com")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("non-owner cancel: status %d, want 404", rr.Code)
	}
	if ctx.Err() != nil {
		t.Error("non-owner cancel still cancelled the turn")
	}

	// Alice (owner) succeeds with 204 and the turn is cancelled.
	rr = do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/cancel", nil, "alice@x.com")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("owner cancel: status %d body=%q, want 204", rr.Code, rr.Body.String())
	}
	if ctx.Err() == nil {
		t.Error("owner cancel did not cancel the turn")
	}
}

// TestCancelEndpoint_TurnTargeted pins the turn_id form of Stop: it cancels
// the named turn while it runs (204), and stops nothing for any other turn,
// saying so (409) — so a client stopping the turn it watched can never cancel
// a successor, and learns its own turn had already finished.
func TestCancelEndpoint_TurnTargeted(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var buf *turnBuffer
	buf, turnID, tok, _ := s.registerTurn(conv.ID, func() {
		cancel()
		buf.Emit("turn.cancelled", map[string]any{}) // a real turn reports its stop
	})
	defer s.finishTurn(conv.ID, tok)
	h := s.Routes()

	rr := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/cancel", map[string]any{"scope": "turn", "turn_id": "some-earlier-turn"}, "alice@x.com")
	if rr.Code != http.StatusConflict {
		t.Fatalf("mismatched turn_id: status %d, want 409", rr.Code)
	}
	if ctx.Err() != nil {
		t.Fatal("a Stop naming another turn cancelled the running one")
	}

	rr = do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/cancel", map[string]any{"scope": "turn", "turn_id": turnID}, "alice@x.com")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("matching turn_id: status %d, want 204", rr.Code)
	}
	if ctx.Err() == nil {
		t.Error("a Stop naming the running turn did not cancel it")
	}
}

// A Stop naming an input by its key withdraws that input from the queue, and
// leaves a running turn that is not the input's alone.
func TestCancelEndpoint_InputTargeted(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, tok, _ := s.registerTurn(conv.ID, cancel) // someone else's running turn
	defer s.finishTurn(conv.ID, tok)
	if _, _, err := s.store.EnqueueInput(t.Context(), store.InputQueueRow{
		ID: "row-key", ConversationID: conv.ID, UserEmail: "alice@x.com",
		ClientInputID: "the-key", Message: "later", Attachments: "[]", Mode: store.InputModeQueued,
	}); err != nil {
		t.Fatal(err)
	}
	rr := do(t, s.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/cancel", map[string]any{"scope": "turn", "input_id": "the-key"}, "alice@x.com")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", rr.Code)
	}
	if ctx.Err() != nil {
		t.Fatal("a Stop naming a queued input cancelled the running turn")
	}
	row, err := s.store.LookupInput(t.Context(), conv.ID, "the-key")
	if err != nil || row == nil || row.State != store.InputStateCancelled {
		t.Fatalf("row = %+v, %v: want the keyed input withdrawn", row, err)
	}
}

// A steer already injected into the running turn cannot be taken back out of
// it: a Stop naming its key cancels the row (so the turn's settlement cannot
// re-queue it) and stops the turn carrying it.
func TestCancelEndpoint_InputTargetedInjectedSteer(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var buf *turnBuffer
	buf, turnID, tok, _ := s.registerTurn(conv.ID, func() {
		cancel()
		buf.Emit("turn.cancelled", map[string]any{}) // a real turn reports its stop
	})
	defer s.finishTurn(conv.ID, tok)
	if _, _, err := s.store.EnqueueInput(t.Context(), store.InputQueueRow{
		ID: "row-steer", ConversationID: conv.ID, UserEmail: "alice@x.com",
		ClientInputID: "steer-key", Message: "also do this", Attachments: "[]", Mode: store.InputModeSteer,
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.store.MarkInputInjected(t.Context(), "row-steer", turnID); err != nil || !ok {
		t.Fatalf("MarkInputInjected: %v %v", ok, err)
	}
	rr := do(t, s.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/cancel", map[string]any{"scope": "turn", "input_id": "steer-key"}, "alice@x.com")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", rr.Code)
	}
	if ctx.Err() == nil {
		t.Error("the turn carrying the injected steer was not stopped")
	}
	row, err := s.store.LookupInput(t.Context(), conv.ID, "steer-key")
	if err != nil || row == nil || row.State != store.InputStateCancelled {
		t.Fatalf("row = %+v, %v: want the injected steer cancelled", row, err)
	}
}

func TestCancelEndpoint_NoInflightStillReturns204(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// No registerTurn call — endpoint should still 204 (idempotent).
	h := s.Routes()
	rr := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/cancel", nil, "alice@x.com")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", rr.Code)
	}
}

// /inflight returns a JSON probe the client uses to decide whether to
// open a reattach stream.
func TestInflightEndpoint_ReportsStatus(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	h := s.Routes()

	// No in-flight turn yet.
	rr := do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/inflight", nil, "alice@x.com")
	if rr.Code != http.StatusOK {
		t.Fatalf("no-turn inflight: status %d body=%s", rr.Code, rr.Body.String())
	}
	var probe map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &probe); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if probe["inflight"] != false {
		t.Errorf("expected inflight=false, got %v", probe)
	}

	// Register a turn and prime the buffer like postChat does.
	_, turnCancel := context.WithCancel(context.Background())
	defer turnCancel()
	buf, turnID, tok, _ := s.registerTurn(conv.ID, turnCancel)
	defer s.finishTurn(conv.ID, tok)
	buf.Emit("conversation", map[string]any{"id": conv.ID})
	buf.Emit("turn.started", map[string]any{"turn_id": turnID})

	rr = do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/inflight", nil, "alice@x.com")
	if rr.Code != http.StatusOK {
		t.Fatalf("running inflight: status %d", rr.Code)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &probe); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if probe["inflight"] != true {
		t.Errorf("expected inflight=true, got %v", probe)
	}
	if probe["turn_id"] != turnID {
		t.Errorf("expected turn_id=%q, got %v", turnID, probe["turn_id"])
	}
	// JSON numbers decode as float64.
	if lid, _ := probe["last_event_id"].(float64); lid != 2 {
		t.Errorf("expected last_event_id=2 (2 primed events), got %v", probe["last_event_id"])
	}
}

// Cross-user probes are 404. Prevents a token leak probing other tenants.
func TestInflightEndpoint_OwnerScoped(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}

	h := s.Routes()
	rr := do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/inflight", nil, "eve@x.com")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-user inflight: status %d, want 404", rr.Code)
	}
}

// Stream reattach with Last-Event-ID should only replay events AFTER
// the given id.
func TestStreamEndpoint_ReplaysFromLastEventID(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	conv, err := s.store.CreateConversation(t.Context(), "alice@x.com", "hi", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}

	// Register a turn, prime some events, then finish it so Attach
	// returns promptly without a live channel.
	_, turnCancel := context.WithCancel(context.Background())
	defer turnCancel()
	buf, turnID, tok, _ := s.registerTurn(conv.ID, turnCancel)
	for i := 1; i <= 4; i++ {
		buf.Emit("delta", map[string]any{"i": i})
	}
	s.finishTurn(conv.ID, tok)

	// Simulate a reconnect that already saw events 1-2.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet,
		"/conversations/"+conv.ID+"/stream?turn_id="+turnID, bytes.NewReader(nil))
	req = req.WithContext(asUser(req.Context(), "alice@x.com"))
	req.Header.Set("Last-Event-ID", "2")
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("stream: status %d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "id: 1\n") || strings.Contains(body, "id: 2\n") {
		t.Errorf("replay included acknowledged events: %s", body)
	}
	if !strings.Contains(body, "id: 3\n") || !strings.Contains(body, "id: 4\n") {
		t.Errorf("replay missing unacknowledged events: %s", body)
	}

	// Cleanup retained entry so the TTL timer doesn't leak.
	s.inflightMu.Lock()
	delete(s.inflight, conv.ID)
	s.inflightMu.Unlock()
}

// GET /conversations/inflight lists the caller's OWN chats with a turn
// running, and whose turn each is: the owner's delete, archive and
// stop-sharing confirmations name a reply they stop from it, whatever the
// size of the selection and wherever the reply was started. A participant
// is never told about a chat they only take part in, and an ended turn is
// listed to nobody.
func TestRunningTurnsEndpoint_ListsTheCallersOwnChatsOnly(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	// The participant has an idle chat of their own.
	if _, err := s.concreteStore(t).CreateConversation(t.Context(), mpParticipant, "mine", "victoria", "openrouter/auto", false); err != nil {
		t.Fatal(err)
	}
	listAs := func(user string) []map[string]any {
		t.Helper()
		rr := do(t, s.Routes(), http.MethodGet, "/conversations/inflight", nil, user)
		if rr.Code != http.StatusOK {
			t.Fatalf("running turns as %s: status %d body=%s", user, rr.Code, rr.Body.String())
		}
		var body struct {
			Conversations []map[string]any `json:"conversations"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v (%s)", err, rr.Body.String())
		}
		if body.Conversations == nil {
			t.Fatalf("conversations is not a list: %s", rr.Body.String())
		}
		return body.Conversations
	}

	// Nothing running: an empty list, for everyone.
	if got := listAs(mpOwner); len(got) != 0 {
		t.Fatalf("owner's list with nothing running = %v, want empty", got)
	}

	// The participant's turn in the owner's chat: the owner sees it, named.
	go postChatJSON(t, s, mpParticipant, map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started
	got := listAs(mpOwner)
	if len(got) != 1 || got[0]["id"] != conv.ID || got[0]["started_by"] != mpParticipant {
		t.Fatalf("owner's list during the participant's turn = %v, want [{id: %s, started_by: %s}]", got, conv.ID, mpParticipant)
	}
	// The participant takes part in that chat but does not own it.
	if got := listAs(mpParticipant); len(got) != 0 {
		t.Fatalf("participant's list = %v, want empty: the chat is not theirs", got)
	}
	// Nor does anyone else hear of it.
	if got := listAs("carol@x.com"); len(got) != 0 {
		t.Fatalf("a stranger's list = %v, want empty", got)
	}
	eng.release <- struct{}{}
	waitFor(t, "the participant's turn to end", func() bool { return len(listAs(mpOwner)) == 0 })

	// The owner's own turn names the owner.
	go postChatJSON(t, s, mpOwner, map[string]any{"message": "my task", "conversation_id": conv.ID})
	<-eng.started
	if got := listAs(mpOwner); len(got) != 1 || got[0]["started_by"] != mpOwner {
		t.Fatalf("owner's list during their own turn = %v, want started_by=%s", got, mpOwner)
	}
	eng.release <- struct{}{}
	waitFor(t, "the owner's turn to end", func() bool { return len(listAs(mpOwner)) == 0 })
}
