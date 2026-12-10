package httpapi

// A multiplayer participant's own Stop (POST /conversations/{id}/cancel by a
// non-owner, handleNonOwnerConversationCancel) covers the participant's work
// the way the owner's Stop scope=all covers the whole chat's: the turn it
// cancels cannot hand its queued follow-up to the completion drain, and an
// input a drain has already claimed but not yet started is stopped too. It
// covers nothing another participant sent.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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

func (w *participantSweepHoldStore) CancelUnstartedInputsOf(ctx context.Context, userEmail, convID string, upTo int64) (int, error) {
	w.hold(convID)
	return w.chatStore.CancelUnstartedInputsOf(ctx, userEmail, convID, upTo)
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
// input and the one queued behind it both still run. (The Stop's closing
// drain kick may start the queued one first while the claimed one is still
// being prepared; the claimed one then goes back to the queue and runs next.)
func TestQueue_ParticipantStopLeavesOthersInputs(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	enqueueAs(t, s, conv.ID, mpOwner, "a-1")
	enqueueAs(t, s, conv.ID, mpOwner, "a-2")
	pause, launched := launchPausedInPrep(t, s, conv.ID)

	if w := postCancel(t, s, mpParticipant, conv.ID); w.Code != http.StatusForbidden {
		t.Fatalf("participant Stop with only the owner's work: %d %s, want 403", w.Code, w.Body.String())
	}
	for _, id := range []string{"a-1", "a-2"} {
		if got := inputState(t, s, conv.ID, id); got == store.InputStateCancelled {
			t.Fatalf("owner's input %s was cancelled by another participant's Stop", id)
		}
	}
	eng.release <- struct{}{}
	eng.release <- struct{}{}
	close(pause.proceed)
	select {
	case <-launched:
	case <-time.After(5 * time.Second):
		t.Fatal("launchQueuedTurn did not return")
	}
	waitFor(t, "owner's inputs both ran", func() bool {
		return inputState(t, s, conv.ID, "a-1") == store.InputStateCompleted &&
			inputState(t, s, conv.ID, "a-2") == store.InputStateCompleted
	})
	if n := eng.turns.Load(); n != 2 {
		t.Fatalf("turns = %d, want the owner's two", n)
	}
}

// A drain that claims an input a Stop already covers cancels it and moves on
// to the next input. Here the participant's drained input, interrupted by
// their Stop before it committed, is returned to the queue by its turn's
// settlement after the sweep; the owner's input queued behind it must still
// run, not wait for an unrelated submission.
func TestQueue_StoppedClaimDrainsTheNextInput(t *testing.T) {
	t.Parallel()

	s, conv, eng := participantQueueFixture(t)
	ctx := t.Context()
	// A turn is running, so nothing drains while the queue is set up.
	_, _, tok, ok := s.registerTurn(conv.ID, func() {})
	if !ok {
		t.Fatal("registerTurn refused on an idle conversation")
	}
	enqueueAs(t, s, conv.ID, mpParticipant, "b-1")
	row, err := s.store.ClaimNextQueuedInput(ctx, conv.ID, store.ClaimTurnPrefix+"b-1")
	if err != nil || row == nil {
		t.Fatalf("claim: row=%v err=%v", row, err)
	}
	if bound, err := s.store.BindInputTurn(ctx, row.ID, "turn-b-1"); err != nil || !bound {
		t.Fatalf("bind: bound=%v err=%v", bound, err)
	}
	// The participant's Stop: their input is bound to its turn, so the sweep
	// leaves it to that turn's settlement.
	epoch, _, _ := s.beginParticipantStopSweep(conv.ID, mpParticipant)
	if n, err := s.store.CancelUnstartedInputsOf(ctx, mpParticipant, conv.ID, epoch); err != nil || n != 0 {
		t.Fatalf("sweep: cancelled=%d err=%v, want the bound input left alone", n, err)
	}
	s.endStopSweep(conv.ID)
	enqueueAs(t, s, conv.ID, mpOwner, "a-1")
	// The interrupted turn never committed: its settlement re-queues it,
	// ahead of the owner's input.
	if err := s.store.MarkInputTerminal(ctx, row.ID, store.InputStateQueued); err != nil {
		t.Fatal(err)
	}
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
