package httpapi

// A multiplayer participant's own Stop (POST /conversations/{id}/cancel by a
// non-owner, handleNonOwnerConversationCancel) covers the participant's work
// the way the owner's Stop scope=all covers the whole chat's: the turn it
// cancels cannot hand its queued follow-up to the completion drain, and an
// input a drain has already claimed but not yet started is stopped too. It
// covers nothing another participant sent.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	mpOwner       = "alice@x.com"
	mpParticipant = "bob@x.com"
)

// participantQueueFixture is a DB-backed server with a multiplayer chat that
// alice owns and bob takes part in, run by a gatedEngine.
func participantQueueFixture(t *testing.T) (*Server, *store.Conversation, *gatedEngine) {
	t.Helper()
	s := serverFixture(t)
	seedUsers(t, s, mpOwner, mpParticipant)
	st := s.concreteStore(t)
	conv, err := st.CreateConversation(t.Context(), mpOwner, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Identity().DB().ExecContext(t.Context(),
		`UPDATE conversations SET multiplayer = TRUE, multiplayer_participants = $2 WHERE id = $1`,
		conv.ID, `["`+mpParticipant+`"]`); err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	s.agent = eng
	return s, conv, eng
}

// postCancel sends the browser's Stop (no body: scope=all) as user.
func postCancel(t *testing.T, s *Server, user, convID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(asUser(context.Background(), user), http.MethodPost,
		"/conversations/"+convID+"/cancel", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, req)
	return w
}

func enqueueAs(t *testing.T, s *Server, convID, user, id string) {
	t.Helper()
	if _, _, err := s.store.EnqueueInput(t.Context(), store.InputQueueRow{
		ID: id, ConversationID: convID, UserEmail: user, ClientInputID: "cli-" + id,
		Message: "follow-up " + id, Attachments: "[]", Mode: store.InputModeQueued,
	}); err != nil {
		t.Fatal(err)
	}
}

func inputState(t *testing.T, s *Server, convID, id string) string {
	t.Helper()
	got, err := s.store.LookupInput(context.Background(), convID, "cli-"+id)
	if err != nil || got == nil {
		t.Fatalf("lookup %s: row=%v err=%v", id, got, err)
	}
	return got.State
}

// participantSweepHoldStore forces the order a participant's Stop has to win:
// its queue sweep does not run until the cancelled turn has settled (the
// point right before its completion tail-calls the drain) and that drain has
// had the chance to claim the participant's queued follow-up. It also records
// whether the drain interlock was held while the sweep ran.
type participantSweepHoldStore struct {
	chatStore
	t           *testing.T
	srv         *Server
	settled     chan struct{}
	claimed     chan struct{}
	settledOnce sync.Once
	claimedOnce sync.Once
}

func (w *participantSweepHoldStore) SettleTurnInputs(ctx context.Context, turnID, drainedID string) (int, int, error) {
	defer w.settledOnce.Do(func() { close(w.settled) })
	return w.chatStore.SettleTurnInputs(ctx, turnID, drainedID)
}

func (w *participantSweepHoldStore) ClaimNextQueuedInput(ctx context.Context, convID, turnID string) (*store.InputQueueRow, error) {
	row, err := w.chatStore.ClaimNextQueuedInput(ctx, convID, turnID)
	if row != nil {
		w.claimedOnce.Do(func() { close(w.claimed) })
	}
	return row, err
}

func (w *participantSweepHoldStore) hold(convID string) {
	if !w.srv.stopSweepPending(convID) {
		w.t.Error("a participant's Stop swept the queue without holding the drain interlock: the cancelled turn's completion drain could claim the follow-up first")
	}
	select {
	case <-w.settled:
	case <-time.After(5 * time.Second):
		w.t.Error("sweep held 5s without the cancelled turn settling: Stop must cancel the participant's turn before it sweeps")
	}
	// The completion drain runs right after the settlement. Without the
	// interlock it claims the follow-up within milliseconds; with it, it
	// defers and nothing is claimed.
	select {
	case <-w.claimed:
	case <-time.After(500 * time.Millisecond):
	}
}

func (w *participantSweepHoldStore) StopInputsOf(ctx context.Context, userEmail, convID string, upTo int64) (int, error) {
	w.hold(convID)
	return w.chatStore.StopInputsOf(ctx, userEmail, convID, upTo)
}

// A participant's Stop cancels their running turn and their queued
// follow-up, and the turn's completion drain must not launch the follow-up
// before the sweep reaches it.
func TestQueue_ParticipantStopCoversTheirQueuedWork(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	hold := &participantSweepHoldStore{chatStore: s.store, t: t, srv: s, settled: make(chan struct{}), claimed: make(chan struct{})}
	s.store = hold

	go postChatJSON(t, s, mpParticipant, map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started
	if w := postChatJSON(t, s, mpParticipant, map[string]any{"message": "follow-up", "conversation_id": conv.ID}); w.Code != http.StatusAccepted {
		t.Fatalf("queue submit: %d %s", w.Code, w.Body.String())
	}

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusNoContent {
		t.Fatalf("participant Stop: %d %s, want 204", w.Code, w.Body.String())
	}
	waitFor(t, "participant's turn cancelled", func() bool { return eng.cancelled.Load() == 1 })
	waitFor(t, "follow-up cancelled", func() bool {
		items, _ := s.store.ListQueuedInputs(context.Background(), mpParticipant, conv.ID)
		return len(items) == 0
	})
	time.Sleep(150 * time.Millisecond)
	if n := eng.turns.Load(); n != 1 {
		t.Fatalf("the stopped participant's follow-up still ran: %d turns, want 1", n)
	}
}

// A participant's Stop that lands while a drain has claimed their queued
// input and is still preparing its turn is a Stop of that input: answered
// 204, the input cancelled, and its turn never started.
func TestQueue_ParticipantStopCoversTheirClaimedInput(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	enqueueAs(t, s, conv.ID, mpParticipant, "b-1")
	pause, launched := launchPausedInPrep(t, s, conv.ID)

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusNoContent {
		t.Fatalf("participant Stop of their claimed input: %d %s, want 204", w.Code, w.Body.String())
	}
	expectGateCancelled(t, s, eng, conv.ID, "cli-b-1", pause, launched)
}

// A participant's Stop covers nothing another participant sent: with only
// the owner's work in the chat it is refused (403), and the owner's claimed
// input and the one queued behind it both still run, in the order they were
// sent. The Stop held no drain off, so it must not kick one: a kick would
// claim the queued input while the one ahead of it is still being prepared,
// and run it first.
func TestQueue_ParticipantStopLeavesOthersInputs(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	enqueueAs(t, s, conv.ID, mpOwner, "a-1")
	enqueueAs(t, s, conv.ID, mpOwner, "a-2")
	pause, launched := launchPausedInPrep(t, s, conv.ID)
	proceed := sync.OnceFunc(func() { close(pause.proceed) })
	t.Cleanup(proceed) // a failure below must not leave the launch held

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusForbidden {
		t.Fatalf("participant Stop with only the owner's work: %d %s, want 403", w.Code, w.Body.String())
	}
	// Time for a drain the Stop might have started to claim a-2.
	time.Sleep(200 * time.Millisecond)
	if got := inputState(t, s, conv.ID, "a-1"); got != store.InputStateRunning {
		t.Fatalf("owner's claimed input a-1 is %q after another participant's Stop, want still running", got)
	}
	if got := inputState(t, s, conv.ID, "a-2"); got != store.InputStateQueued {
		t.Fatalf("owner's next input a-2 is %q while a-1 is still being prepared: another participant's Stop started the queue out of order", got)
	}
	proceed()
	select {
	case ok := <-launched:
		if !ok {
			t.Fatal("owner's claimed input a-1 lost its registration")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("launchQueuedTurn did not return")
	}
	<-eng.started
	if got := inputState(t, s, conv.ID, "a-2"); got != store.InputStateQueued {
		t.Fatalf("a-2 is %q while a-1's turn runs, want queued behind it", got)
	}
	eng.release <- struct{}{}
	waitFor(t, "owner's first input ran", func() bool {
		return inputState(t, s, conv.ID, "a-1") == store.InputStateCompleted
	})
	eng.release <- struct{}{}
	waitFor(t, "owner's second input ran after it", func() bool {
		return inputState(t, s, conv.ID, "a-2") == store.InputStateCompleted
	})
	if n := eng.turns.Load(); n != 2 {
		t.Fatalf("turns = %d, want the owner's two", n)
	}
}

// A participant's claimed input refused at registration by their Stop took
// the place of the next input's: the owner's input queued behind it must
// still run, with no other submission to start the queue again.
func TestQueue_RefusedClaimDrainsTheNextInput(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	enqueueAs(t, s, conv.ID, mpParticipant, "b-1")
	enqueueAs(t, s, conv.ID, mpOwner, "a-1")
	pause, launched := launchPausedInPrep(t, s, conv.ID)
	proceed := sync.OnceFunc(func() { close(pause.proceed) })
	t.Cleanup(proceed) // a failure below must not leave the launch held

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusNoContent {
		t.Fatalf("participant Stop of their claimed input: %d %s, want 204", w.Code, w.Body.String())
	}
	proceed()
	select {
	case <-launched:
	case <-time.After(5 * time.Second):
		t.Fatal("launchQueuedTurn did not return")
	}
	select {
	case <-eng.started:
	case <-time.After(10 * time.Second):
		t.Fatalf("the owner's input never ran after the participant's claimed input was refused (b-1 %q, a-1 %q)",
			inputState(t, s, conv.ID, "b-1"), inputState(t, s, conv.ID, "a-1"))
	}
	if got := inputState(t, s, conv.ID, "b-1"); got != store.InputStateCancelled {
		t.Fatalf("stopped participant's input is %q, want cancelled", got)
	}
	eng.release <- struct{}{}
	waitFor(t, "owner's input ran", func() bool {
		return inputState(t, s, conv.ID, "a-1") == store.InputStateCompleted
	})
	if n := eng.turns.Load(); n != 1 {
		t.Fatalf("turns = %d, want only the owner's", n)
	}
}

// A drain that claims an input a Stop already covers cancels it and moves on
// to the next input. Here the participant's input was accepted before their
// Stop but reached the queue after its sweep, which could not see it; the
// owner's input queued behind it must still run, not wait for an unrelated
// submission.
func TestQueue_StoppedClaimDrainsTheNextInput(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	// A turn is running, so nothing drains while the queue is set up.
	_, _, tok, ok := s.registerTurn(conv.ID, func() {})
	if !ok {
		t.Fatal("registerTurn refused on an idle conversation")
	}
	enqueueAs(t, s, conv.ID, mpParticipant, "b-1")
	// The participant's Stop boundary, with no sweep of b-1.
	s.beginParticipantStopSweep(conv.ID, mpParticipant)
	s.endStopSweep(conv.ID)
	enqueueAs(t, s, conv.ID, mpOwner, "a-1")
	s.finishTurn(conv.ID, tok)

	s.maybeDrainQueue(conv.ID)
	select {
	case <-eng.started:
	case <-time.After(10 * time.Second):
		t.Fatalf("the owner's input never ran after the stopped input was refused (b-1 %q, a-1 %q)",
			inputState(t, s, conv.ID, "b-1"), inputState(t, s, conv.ID, "a-1"))
	}
	if got := inputState(t, s, conv.ID, "b-1"); got != store.InputStateCancelled {
		t.Fatalf("stopped participant's input is %q, want cancelled", got)
	}
	eng.release <- struct{}{}
	waitFor(t, "owner's input ran", func() bool {
		return inputState(t, s, conv.ID, "a-1") == store.InputStateCompleted
	})
	if n := eng.turns.Load(); n != 1 {
		t.Fatalf("turns = %d, want only the owner's", n)
	}
}

// precommitEngine is a gatedEngine whose turn for a message containing "hold"
// stops before its user entry commits (where turn preparation sets up the
// workspace, sandbox and MCP scopes) and stays there until it is cancelled.
type precommitEngine struct{ *gatedEngine }

func (e precommitEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	if !strings.Contains(in.UserMessage, "hold") {
		return e.gatedEngine.RunTurn(ctx, in, sink)
	}
	e.turns.Add(1)
	select {
	case e.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	e.cancelled.Add(1)
	return nil, ctx.Err()
}

// A participant's Stop that cancels their drained input's turn before the
// input's user entry commits stops that input: its turn's settlement cancels
// it rather than return it to the queue, where it would show as queued, hold
// the next input back, and run after a restart. The owner's input behind it
// runs next.
func TestQueue_ParticipantStopCancelsTheirStartedInput(t *testing.T) {
	t.Parallel()

	s, conv, gated := participantQueueFixture(t)
	s.agent = precommitEngine{gated}
	enqueueAs(t, s, conv.ID, mpParticipant, "hold-b1")
	s.maybeDrainQueue(conv.ID)
	select {
	case <-gated.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the participant's input never started")
	}
	enqueueAs(t, s, conv.ID, mpOwner, "a-1")

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusNoContent {
		t.Fatalf("participant Stop of their running turn: %d %s, want 204", w.Code, w.Body.String())
	}
	waitFor(t, "stopped turn settled", func() bool {
		return inputState(t, s, conv.ID, "hold-b1") != store.InputStateRunning
	})
	if got := inputState(t, s, conv.ID, "hold-b1"); got != store.InputStateCancelled {
		t.Fatalf("the stopped input settled %q, want cancelled: it went back to the queue after its sender's Stop", got)
	}
	gated.release <- struct{}{}
	waitFor(t, "owner's input ran", func() bool {
		return inputState(t, s, conv.ID, "a-1") == store.InputStateCompleted
	})
	time.Sleep(150 * time.Millisecond)
	if n := gated.turns.Load(); n != 2 {
		t.Fatalf("turns = %d, want the stopped one and the owner's", n)
	}
}

// stopAroundEnqueueStore runs a participant's Stop next to a queue insert, to
// place the Stop where only timing could put it. after: the Stop began once
// the row's acceptance sequence was allocated, and its sweep ran before the
// row committed, so it never saw the row (simulated as the Stop's boundary
// with no sweep). before: the Stop runs in full, through the handler, just
// before the row is written.
type stopAroundEnqueueStore struct {
	chatStore
	t        *testing.T
	srv      *Server
	user     string
	after    atomic.Bool
	before   atomic.Bool
	stopCode atomic.Int32
}

func (w *stopAroundEnqueueStore) EnqueueInput(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error) {
	if w.before.CompareAndSwap(true, false) {
		w.stopCode.Store(int32(postCancel(w.t, w.srv, w.user, r.ConversationID).Code))
	}
	row, created, err := w.chatStore.EnqueueInput(ctx, r)
	if err == nil && created && w.after.CompareAndSwap(true, false) {
		w.srv.beginParticipantStopSweep(r.ConversationID, w.user)
		w.srv.endStopSweep(r.ConversationID)
	}
	return row, created, err
}

func queueAckState(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var ack struct {
		Input struct {
			State string `json:"state"`
		} `json:"input"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil {
		t.Fatalf("queue ack %d %q: %v", w.Code, w.Body.String(), err)
	}
	return ack.Input.State
}

// A message a participant sends while their Stop's sweep is running, accepted
// just before the Stop began but written just after the sweep, belongs to the
// Stop. It is answered as cancelled, not acknowledged as queued and then
// cancelled without a word when the drain reaches it.
func TestQueue_InputRacingParticipantStopIsAnsweredStopped(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	go postChatJSON(t, s, mpOwner, map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started
	wrap := &stopAroundEnqueueStore{chatStore: s.store, t: t, srv: s, user: mpParticipant}
	wrap.after.Store(true)
	s.store = wrap

	w := postChatJSON(t, s, mpParticipant, map[string]any{"message": "follow-up", "conversation_id": conv.ID, "input_id": "k-b1"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("participant's submission: %d %s, want 202", w.Code, w.Body.String())
	}
	if got := queueAckState(t, w); got != store.InputStateCancelled {
		t.Fatalf("submission covered by its sender's Stop acknowledged as %q, want cancelled", got)
	}
	eng.release <- struct{}{}
	time.Sleep(200 * time.Millisecond)
	if n := eng.turns.Load(); n != 1 {
		t.Fatalf("turns = %d, want only the owner's", n)
	}
}

// pauseFirstRegistration holds the first turn registration until the test
// lets it go, and lets it go at cleanup too, so a failed test does not leave
// the send blocked.
func pauseFirstRegistration(t *testing.T, s *Server) (paused <-chan struct{}, proceed func()) {
	t.Helper()
	reached, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	var releaseOnce sync.Once
	s.beforeTurnRegister = func() {
		// Not a sync.Once: a later registration must pass while the first
		// is held, not wait for it.
		if first.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
	}
	proceed = func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(proceed)
	return reached, proceed
}

func sendAsync(t *testing.T, s *Server, user string, body map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	res := make(chan *httptest.ResponseRecorder, 1)
	go func() { res <- postChatJSON(t, s, user, body) }()
	return res
}

// A participant's Stop that lands while their own message, sent with no
// input_id (as the browser sends one into an idle chat), is still being
// prepared stops it: the Stop is answered 204, the send 409, and no turn runs.
func TestQueue_ParticipantStopCoversTheirSendBeingPrepared(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	paused, proceed := pauseFirstRegistration(t, s)
	res := sendAsync(t, s, mpParticipant, map[string]any{"message": "oops", "conversation_id": conv.ID})
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("the send never reached its registration")
	}

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusNoContent {
		t.Fatalf("participant Stop of their send being prepared: %d %s, want 204", w.Code, w.Body.String())
	}
	proceed()
	if w := <-res; w.Code != http.StatusConflict {
		t.Fatalf("send stopped while it was prepared: %d %s, want 409", w.Code, w.Body.String())
	}
	time.Sleep(150 * time.Millisecond)
	if n := eng.turns.Load(); n != 0 {
		t.Fatalf("the stopped send ran %d turn(s)", n)
	}
}

// A participant's direct send that loses its registration to another turn is
// queued instead. Their Stop landing between the two covers it: the send was
// accepted before the Stop, though its queue row is written after. The Stop
// is answered 204, the send is acknowledged cancelled, and it never runs.
func TestQueue_ParticipantStopCoversTheirSendQueuedBehindAnotherTurn(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	wrap := &stopAroundEnqueueStore{chatStore: s.store, t: t, srv: s, user: mpParticipant}
	s.store = wrap
	paused, proceed := pauseFirstRegistration(t, s)
	res := sendAsync(t, s, mpParticipant, map[string]any{"message": "oops", "conversation_id": conv.ID})
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("the send never reached its registration")
	}
	// The owner's turn registers first, so the send will be queued.
	_, _, tok, ok := s.registerTurn(conv.ID, func() {})
	if !ok {
		t.Fatal("the owner's turn was refused")
	}
	wrap.before.Store(true)
	proceed()

	w := <-res
	if w.Code != http.StatusAccepted {
		t.Fatalf("send queued behind another turn: %d %s, want 202", w.Code, w.Body.String())
	}
	if got := queueAckState(t, w); got != store.InputStateCancelled {
		t.Fatalf("send covered by its sender's Stop acknowledged as %q, want cancelled", got)
	}
	if code := wrap.stopCode.Load(); code != http.StatusNoContent {
		t.Fatalf("participant Stop of their send being queued: %d, want 204", code)
	}
	s.finishTurn(conv.ID, tok)
	s.maybeDrainQueue(conv.ID)
	time.Sleep(200 * time.Millisecond)
	if n := eng.turns.Load(); n != 0 {
		t.Fatalf("the stopped send ran %d turn(s)", n)
	}
}

// The owner's Stop (scope=all) and an administrator's Stop (fleet chats stop)
// cover every sender's work, so a drained input whose turn they cancel before
// its user entry commits is stopped too: its turn's settlement cancels it
// rather than return it to the queue, where it would show as queued, hold the
// next input back, and run after a restart. The input queued behind it is
// cancelled by the same Stop.
func TestQueue_OwnerAndAdminStopCancelTheStartedInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, s *Server, convID string)
	}{
		{"owner", func(t *testing.T, s *Server, convID string) {
			if w := postCancel(t, s, mpOwner, convID); w.Code != http.StatusNoContent {
				t.Fatalf("owner Stop: %d %s, want 204", w.Code, w.Body.String())
			}
		}},
		{"admin", func(t *testing.T, s *Server, convID string) {
			if !s.adminStopConversation(t.Context(), convID) {
				t.Fatal("admin Stop found no running turn")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, conv, gated := participantQueueFixture(t)
			s.agent = precommitEngine{gated}
			enqueueAs(t, s, conv.ID, mpParticipant, "hold-b1")
			s.maybeDrainQueue(conv.ID)
			select {
			case <-gated.started:
			case <-time.After(10 * time.Second):
				t.Fatal("the drained input never started")
			}
			enqueueAs(t, s, conv.ID, mpOwner, "a-1")

			tc.stop(t, s, conv.ID)
			waitFor(t, "stopped turn settled", func() bool {
				return inputState(t, s, conv.ID, "hold-b1") != store.InputStateRunning
			})
			if got := inputState(t, s, conv.ID, "hold-b1"); got != store.InputStateCancelled {
				t.Fatalf("the stopped input settled %q, want cancelled: it went back to the queue after the Stop", got)
			}
			if got := inputState(t, s, conv.ID, "a-1"); got != store.InputStateCancelled {
				t.Fatalf("the input queued before the Stop is %q, want cancelled", got)
			}
			time.Sleep(150 * time.Millisecond)
			if n := gated.turns.Load(); n != 1 {
				t.Fatalf("turns = %d, want only the stopped one", n)
			}
		})
	}
}
