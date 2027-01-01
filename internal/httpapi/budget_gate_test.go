package httpapi

// Budgets that stop everything, in chat (docs/BUDGETS.md): what is refused,
// what is held, how held inputs go on, and what never asks.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
)

// switchGate is a BudgetGate a test opens and closes per person.
type switchGate struct {
	mu         sync.Mutex
	closed     map[string]time.Time // person → when the budget opens
	err        error
	started    []string // people CheckStart was asked about
	unattended []string
	stalled    *stalledCheck // the next CheckUnattended waits in it
}

// stalledCheck keeps one queued input between its claim and its turn: its
// budget check has begun (entered) and answers when the test closes resume,
// with err if set.
type stalledCheck struct {
	entered, resume chan struct{}
	err             error
}

func (g *switchGate) stallNext(err error) *stalledCheck {
	c := &stalledCheck{entered: make(chan struct{}), resume: make(chan struct{}), err: err}
	g.mu.Lock()
	g.stalled = c
	g.mu.Unlock()
	return c
}

func newSwitchGate(closed ...string) *switchGate {
	g := &switchGate{closed: map[string]time.Time{}}
	for _, who := range closed {
		g.closed[who] = time.Now().Add(time.Hour).Truncate(time.Second)
	}
	return g
}

func (g *switchGate) open(who string) { g.mu.Lock(); delete(g.closed, who); g.mu.Unlock() }

// closeAlice puts Alice's budget at its limit for an hour.
func (g *switchGate) closeAlice() {
	g.closeUntil(budgetAlice, time.Now().Add(time.Hour).Truncate(time.Second))
}

func (g *switchGate) fail(err error) { g.mu.Lock(); g.err = err; g.mu.Unlock() }

// aliceOpensAt is when her budget opens, as the server reports it.
func (g *switchGate) aliceOpensAt() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed[budgetAlice].Unix()
}

func (g *switchGate) closeUntil(who string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed[who] = at
}

func (g *switchGate) answer(who string) error {
	if g.err != nil {
		return g.err
	}
	if at, ok := g.closed[pgtext.EmailKey(who)]; ok {
		return &budget.ExceededError{Budget: models.Budget{Scope: models.BudgetScopeUser, PrincipalID: who, Window: models.BudgetWindowDay}, WindowEnd: at}
	}
	return nil
}

func (g *switchGate) CheckStart(_ context.Context, p models.BudgetPrincipals) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.started = append(g.started, p.User)
	return g.answer(p.User)
}

func (g *switchGate) CheckUnattended(_ context.Context, p models.BudgetPrincipals) error {
	g.mu.Lock()
	c := g.stalled
	g.stalled = nil
	g.mu.Unlock()
	if c != nil {
		close(c.entered)
		<-c.resume
		if c.err != nil {
			return c.err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.unattended = append(g.unattended, p.User)
	return g.answer(p.User)
}

const (
	budgetAlice = "alice@x.com"
	budgetBob   = "bob@x.com"
)

func budgetServer(t *testing.T, g *switchGate) (*Server, *gatedEngine) {
	t.Helper()
	s := serverFixture(t)
	seedUsers(t, s, budgetAlice, budgetBob)
	eng := &gatedEngine{started: make(chan struct{}, 8), release: make(chan struct{}, 8)}
	s.agent, s.budgetGate = eng, g
	return s, eng
}

func budgetChat(t *testing.T, s *Server, user string) string {
	t.Helper()
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	return conv.ID
}

func queuedRows(t *testing.T, s *Server, user, convID string) []store.InputQueueRow {
	t.Helper()
	rows, err := s.store.ListQueuedInputs(t.Context(), user, convID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// holdOne queues message behind a running turn of Alice's, closes the budget,
// ends the turn, and waits until the queued message is held.
func holdOne(t *testing.T, s *Server, eng *gatedEngine, g *switchGate, convID, message string) {
	t.Helper()
	const user = budgetAlice
	go postChatJSON(t, s, user, map[string]any{"message": "running " + message, "conversation_id": convID})
	<-eng.started
	if w := postChatJSON(t, s, user, map[string]any{"message": message, "conversation_id": convID, "input_id": "in-" + message}); w.Code != http.StatusAccepted {
		t.Fatalf("queue %s: %d %s", message, w.Code, w.Body.String())
	}
	g.closeAlice()
	eng.release <- struct{}{}
	waitFor(t, message+" to be held", func() bool {
		rows := queuedRows(t, s, user, convID)
		return len(rows) == 1 && rows[0].BudgetHeldUntil == g.aliceOpensAt()
	})
}

// A message, a first message, Edit/Retry and Send now are refused at the limit
// with whose budget it is and when it opens, before anything changes.
func TestBudget_RefusesBeforeAnythingChanges(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	st := s.concreteStore(t)
	conv := budgetChat(t, s, budgetAlice)
	ids, err := st.AppendHistory(t.Context(), conv, []agent.HistoryEntry{textEntry("user", "question"), textEntry("assistant", "answer")})
	if err != nil {
		t.Fatal(err)
	}
	g.closeAlice()

	refused := func(what string, w *httptest.ResponseRecorder) {
		t.Helper()
		var body struct {
			Code, Error, Person, Window string
			OpensAt                     int64 `json:"opens_at"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusPaymentRequired {
			t.Fatalf("%s = %d %s, want 402 with a JSON body", what, w.Code, w.Body.String())
		}
		if body.Code != "budget_reached" || body.Person != budgetAlice || body.Window != "day" || body.OpensAt != g.aliceOpensAt() || body.Error == "" {
			t.Errorf("%s body = %+v", what, body)
		}
		if w.Header().Get("Retry-After") == "" {
			t.Errorf("%s has no Retry-After", what)
		}
	}
	refused("message", postChatJSON(t, s, budgetAlice, map[string]any{"message": "hi", "conversation_id": conv, "input_id": "m1"}))
	refused("first message", postChatJSON(t, s, budgetAlice, map[string]any{"message": "hi"}))
	refused("edit", do(t, s.Routes(), http.MethodPost, fmt.Sprintf("/conversations/%s/truncate?mode=edit_last&row=%d", conv, ids[0]), nil, budgetAlice))

	if h, err := st.LoadHistory(t.Context(), conv); err != nil || len(h) != 2 {
		t.Errorf("history has %d entries (%v), want the 2 it had", len(h), err)
	}
	if n := len(queuedRows(t, s, budgetAlice, conv)); n != 0 {
		t.Errorf("a refused message left %d rows in the queue", n)
	}
	if list, err := st.List(t.Context(), budgetAlice, false); err != nil || len(list) != 1 {
		t.Errorf("a refused first message left %d chats (%v), want 1", len(list), err)
	}
	if eng.turns.Load() != 0 {
		t.Errorf("%d turns ran", eng.turns.Load())
	}

	// Another person is not affected; and once it opens, the same message with
	// the same id runs.
	bobs := budgetChat(t, s, budgetBob)
	eng.release <- struct{}{}
	if w := postChatJSON(t, s, budgetBob, map[string]any{"message": "hi", "conversation_id": bobs}); w.Code != http.StatusOK {
		t.Errorf("another person's message = %d %s", w.Code, w.Body.String())
	}
	g.open(budgetAlice)
	eng.release <- struct{}{}
	if w := postChatJSON(t, s, budgetAlice, map[string]any{"message": "hi", "conversation_id": conv, "input_id": "m1"}); w.Code != http.StatusOK {
		t.Errorf("the message after opening = %d %s", w.Code, w.Body.String())
	}
}

// A budget that cannot be read sends nothing and says so; it is not taken for
// an open one, nor for one at its limit.
func TestBudget_UnreadableRefusesChat(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	g.fail(errors.New("down"))
	s, eng := budgetServer(t, g)
	conv := budgetChat(t, s, budgetAlice)
	eng.release <- struct{}{} // a turn started by mistake ends, and is counted
	w := postChatJSON(t, s, budgetAlice, map[string]any{"message": "hi", "conversation_id": conv})
	var body struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusServiceUnavailable || body.Code != "budget_unavailable" || eng.turns.Load() != 0 {
		t.Errorf("unreadable = %d %q, %d turns; want 503 budget_unavailable and none", w.Code, body.Code, eng.turns.Load())
	}
	if _, err := s.DeliverChatScheduleFire(t.Context(), models.ChatScheduleFire{UserEmail: budgetAlice, Trigger: models.ChatScheduleTriggerSchedule}); err == nil {
		t.Error("a slot whose budget cannot be read was delivered or skipped; want it tried again")
	}
}

// A queued message whose turn comes at the limit stays in the queue, marked
// with when it goes on. The turn that was running is not cut off, reading and
// stopping still work, and Send now is refused.
func TestBudget_QueuedMessageIsHeldNotLost(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	conv := budgetChat(t, s, budgetAlice)
	holdOne(t, s, eng, g, conv, "later")
	if eng.turns.Load() != 1 || eng.cancelled.Load() != 0 {
		t.Fatalf("%d turns, %d cancelled; want the running one finished and no other", eng.turns.Load(), eng.cancelled.Load())
	}
	row := queuedRows(t, s, budgetAlice, conv)[0]
	h := s.Routes()
	var snap struct {
		Items []struct {
			Held int64 `json:"budget_held_until"`
		} `json:"items"`
	}
	w := do(t, h, http.MethodGet, "/conversations/"+conv+"/queue", nil, budgetAlice)
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil || len(snap.Items) != 1 || snap.Items[0].Held != g.aliceOpensAt() {
		t.Errorf("queue snapshot = %s", w.Body.String())
	}
	if w := do(t, h, http.MethodPost, "/conversations/"+conv+"/queue/"+row.ID+"/send-now", nil, budgetAlice); w.Code != http.StatusPaymentRequired {
		t.Errorf("Send now at the limit = %d, want 402", w.Code)
	}
	if w := do(t, h, http.MethodGet, "/conversations/"+conv, nil, budgetAlice); w.Code != http.StatusOK {
		t.Errorf("reading the chat at the limit = %d", w.Code)
	}
	if w := do(t, h, http.MethodDelete, "/conversations/"+conv+"/queue/"+row.ID, nil, budgetAlice); w.Code != http.StatusNoContent {
		t.Errorf("removing a held message = %d", w.Code)
	}
}

// When the budget opens, held messages go on by themselves one chat at a time
// per person, not all at once.
func TestBudget_HeldMessagesGoOnOneChatAtATime(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	first, second := budgetChat(t, s, budgetAlice), budgetChat(t, s, budgetAlice)
	holdOne(t, s, eng, g, first, "one")
	g.open(budgetAlice)
	// The first stays held while the second is prepared: only a pass releases.
	holdOne(t, s, eng, g, second, "two")
	ctx := context.Background()

	s.KickQueuedChatScheduleTurns(ctx)
	if eng.turns.Load() != 2 {
		t.Fatalf("a pass with the budget closed ran something: %d turns", eng.turns.Load())
	}
	// Still closed in a new window: the marks say the new time.
	later := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	g.closeUntil(budgetAlice, later)
	s.KickQueuedChatScheduleTurns(ctx)
	if got := queuedRows(t, s, budgetAlice, first)[0].BudgetHeldUntil; got != later.Unix() {
		t.Errorf("held until %d, want the new window's end %d", got, later.Unix())
	}

	g.open(budgetAlice)
	s.KickQueuedChatScheduleTurns(ctx)
	<-eng.started
	s.KickQueuedChatScheduleTurns(ctx) // one of theirs is running: nothing more
	if n := eng.turns.Load(); n != 3 {
		t.Fatalf("%d turns, want the one longest-waiting released", n)
	}
	if rows := queuedRows(t, s, budgetAlice, second); len(rows) != 1 || rows[0].BudgetHeldUntil == 0 {
		t.Fatalf("the second chat = %+v, want it still held", rows)
	}
	eng.release <- struct{}{}
	waitFor(t, "the first to finish", func() bool { return !s.hasRunningTurn(budgetAlice) && len(queuedRows(t, s, budgetAlice, first)) == 0 })
	s.KickQueuedChatScheduleTurns(ctx)
	<-eng.started
	eng.release <- struct{}{}
	waitFor(t, "the second to finish", func() bool { return len(queuedRows(t, s, budgetAlice, second)) == 0 })
}

// userTexts is what was said in a chat, in the order it ran.
func userTexts(t *testing.T, s *Server, convID string) []string {
	t.Helper()
	h, err := s.concreteStore(t).LoadHistory(t.Context(), convID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range h {
		if e.Role != "user" {
			continue
		}
		var c struct{ Text string }
		if err := json.Unmarshal(e.Content, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c.Text)
	}
	return out
}

// holdTwo leaves "a" and "b" held in one chat of Alice's, in that order.
func holdTwo(t *testing.T, s *Server, eng *gatedEngine, g *switchGate, convID string) []store.InputQueueRow {
	t.Helper()
	go postChatJSON(t, s, budgetAlice, map[string]any{"message": "running", "conversation_id": convID})
	<-eng.started
	for _, m := range []string{"a", "b"} {
		if w := postChatJSON(t, s, budgetAlice, map[string]any{"message": m, "conversation_id": convID, "input_id": "in-" + m}); w.Code != http.StatusAccepted {
			t.Fatalf("queue %s: %d %s", m, w.Code, w.Body.String())
		}
	}
	g.closeAlice()
	eng.release <- struct{}{}
	waitFor(t, "both to be held", func() bool {
		rows := queuedRows(t, s, budgetAlice, convID)
		return len(rows) == 2 && rows[0].BudgetHeldUntil > 0 && rows[1].BudgetHeldUntil > 0
	})
	return queuedRows(t, s, budgetAlice, convID)
}

// Send now on a message removed in another tab releases the chat's other held
// ones on its way to saying so. They run; nothing is left waiting unmarked.
func TestBudget_SendNowOnARemovedMessageStartsTheOthers(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	conv := budgetChat(t, s, budgetAlice)
	rows := holdTwo(t, s, eng, g, conv)
	h := s.Routes()
	if w := do(t, h, http.MethodDelete, "/conversations/"+conv+"/queue/"+rows[0].ID, nil, budgetAlice); w.Code != http.StatusNoContent {
		t.Fatalf("remove = %d", w.Code)
	}
	g.open(budgetAlice)
	eng.release <- struct{}{}
	if w := do(t, h, http.MethodPost, "/conversations/"+conv+"/queue/"+rows[0].ID+"/send-now", nil, budgetAlice); w.Code != http.StatusConflict {
		t.Fatalf("Send now on the removed message = %d, want 409", w.Code)
	}
	waitFor(t, "the other message to run", func() bool {
		return len(queuedRows(t, s, budgetAlice, conv)) == 0 && slices.Equal(userTexts(t, s, conv), []string{"running", "b"})
	})
}

// Send now runs the message it names first, and the other one it released
// after it.
func TestBudget_SendNowRunsItsMessageFirst(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	conv := budgetChat(t, s, budgetAlice)
	rows := holdTwo(t, s, eng, g, conv)
	g.open(budgetAlice)
	eng.release <- struct{}{}
	eng.release <- struct{}{}
	if w := do(t, s.Routes(), http.MethodPost, "/conversations/"+conv+"/queue/"+rows[1].ID+"/send-now", nil, budgetAlice); w.Code != http.StatusOK {
		t.Fatalf("Send now = %d %s", w.Code, w.Body.String())
	}
	waitFor(t, "both to run", func() bool { return len(userTexts(t, s, conv)) == 3 })
	if got := userTexts(t, s, conv); !slices.Equal(got, []string{"running", "b", "a"}) {
		t.Errorf("ran %q", got)
	}
}

// pauseDrain waits for the chat's drain to end and takes its place, so nothing
// claims from the chat's queue until resume is called.
func pauseDrain(t *testing.T, s *Server, convID string) (resume func()) {
	t.Helper()
	waitFor(t, "the drain to end", func() bool {
		s.inflightMu.Lock()
		defer s.inflightMu.Unlock()
		if s.queueDrains[convID] != nil {
			return false
		}
		if s.queueDrains == nil {
			s.queueDrains = make(map[string]*queueDrain)
		}
		s.queueDrains[convID] = &queueDrain{}
		return true
	})
	return func() {
		s.inflightMu.Lock()
		defer s.inflightMu.Unlock()
		delete(s.queueDrains, convID)
	}
}

// A chat released by a process that stopped before it started the queue is
// started by the next pass, also after a restart put the rows back. An
// ordinary queued message is not: a restart leaves those for the person
// (docs/INPUT-QUEUE.md).
func TestBudget_AReleaseThatWasNeverStartedGoesOn(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	st := s.concreteStore(t)
	conv, plain := budgetChat(t, s, budgetAlice), budgetChat(t, s, budgetBob)
	holdOne(t, s, eng, g, conv, "later")
	if _, _, err := st.EnqueueInput(t.Context(), store.InputQueueRow{ID: "iq-plain", ConversationID: plain, UserEmail: budgetBob,
		ClientInputID: "plain", Message: "ordinary", Attachments: "[]", Mode: store.InputModeQueued}); err != nil {
		t.Fatal(err)
	}
	// Holding the message re-kicks the chat's drain. One that comes after the
	// release below would run the message before this test can lose its claim.
	resume := pauseDrain(t, s, conv)
	g.open(budgetAlice)
	if n, err := st.ReleaseBudgetHold(t.Context(), budgetAlice, conv); err != nil || n != 1 {
		t.Fatalf("release = %d, %v", n, err)
	}
	if row, err := st.ClaimNextQueuedInput(t.Context(), conv, store.ClaimTurnPrefix+"lost"); err != nil || row == nil {
		t.Fatalf("claim = %+v, %v", row, err)
	}
	if _, _, _, err := st.RecoverInputQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	resume()
	eng.release <- struct{}{}
	s.KickQueuedChatScheduleTurns(context.Background())
	waitFor(t, "the released message to run", func() bool {
		return slices.Equal(userTexts(t, s, conv), []string{"running later", "later"})
	})
	if rows := queuedRows(t, s, budgetBob, plain); len(rows) != 1 || rows[0].State != store.InputStateQueued {
		t.Errorf("the ordinary message = %+v, want it left waiting", rows)
	}
}

// Once the budget is open, a new message in a chat with held ones goes behind
// them, also as a steer, and starts that chat at once although another chat of
// the person has waited longer. Someone with nothing held there sends directly.
func TestBudget_ANewMessageGoesBehindHeldOnes(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	longer, conv := budgetChat(t, s, budgetAlice), budgetChat(t, s, budgetAlice)
	holdOne(t, s, eng, g, longer, "elsewhere")
	g.open(budgetAlice)
	holdOne(t, s, eng, g, conv, "older")
	g.open(budgetAlice)
	// Both turns may end at once: a message that starts its own turn by mistake
	// is answered, not waited for.
	eng.release <- struct{}{}
	eng.release <- struct{}{}
	w := postChatJSON(t, s, budgetAlice, map[string]any{"message": "newer", "conversation_id": conv, "input_id": "n1", "mode": "steer"})
	var ack struct {
		Input struct{ Mode string } `json:"input"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil || w.Code != http.StatusAccepted || ack.Input.Mode != store.InputModeQueued {
		t.Fatalf("new message = %d %s, want it queued", w.Code, w.Body.String())
	}
	waitFor(t, "both to run", func() bool { return len(userTexts(t, s, conv)) == 3 })
	if got := userTexts(t, s, conv); !slices.Equal(got, []string{"running older", "older", "newer"}) {
		t.Errorf("ran %q, want the held message first", got)
	}
	if rows := queuedRows(t, s, budgetAlice, longer); len(rows) != 1 || rows[0].BudgetHeldUntil == 0 {
		t.Errorf("the other chat = %+v, want it still held for its own turn", rows)
	}
	waitFor(t, "the last turn to end", func() bool {
		return !s.hasRunningTurn(budgetAlice) && len(queuedRows(t, s, budgetAlice, conv)) == 0
	})
	eng.release <- struct{}{}
	if w := postChatJSON(t, s, budgetAlice, map[string]any{"message": "direct", "conversation_id": conv}); w.Code != http.StatusOK {
		t.Errorf("a message with nothing held before it = %d, want it to start its turn", w.Code)
	}
}

// While a released message is being started, neither a new message, nor a pass
// of the scheduler starts anything before it: not the next one of its chat,
// not another chat of the person.
func TestBudget_NothingOvertakesAReleasedMessageBeingStarted(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	other, conv := budgetChat(t, s, budgetAlice), budgetChat(t, s, budgetAlice)
	holdOne(t, s, eng, g, other, "elsewhere")
	g.open(budgetAlice)
	holdTwo(t, s, eng, g, conv)
	g.open(budgetAlice)
	ran := eng.turns.Load()

	check := g.stallNext(nil)
	start, err := s.releaseBudgetHold(t.Context(), budgetAlice, conv)
	if err != nil {
		t.Fatal(err)
	}
	go start()
	<-check.entered // "a" is claimed, and has no turn yet
	if w := postChatJSON(t, s, budgetAlice, map[string]any{"message": "newer", "conversation_id": conv, "input_id": "n1"}); w.Code != http.StatusAccepted {
		t.Fatalf("new message = %d %s, want it queued", w.Code, w.Body.String())
	}
	s.KickQueuedChatScheduleTurns(context.Background())
	if n, rows := eng.turns.Load()-ran, queuedRows(t, s, budgetAlice, other); n != 0 || len(rows) != 1 || rows[0].BudgetHeldUntil == 0 {
		t.Errorf("%d turns started before the message being started; the other chat = %+v", n, rows)
	}
	close(check.resume)
	for range 3 {
		<-eng.started
		eng.release <- struct{}{}
	}
	waitFor(t, "all three to run", func() bool { return len(userTexts(t, s, conv)) == 4 })
	if got := userTexts(t, s, conv); !slices.Equal(got, []string{"running", "a", "b", "newer"}) {
		t.Errorf("ran %q", got)
	}
}

// The turn of a message that was held is a turn like any other: what its
// person types meanwhile steers it.
func TestBudget_AReleasedMessagesTurnCanBeSteered(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	conv := budgetChat(t, s, budgetAlice)
	holdOne(t, s, eng, g, conv, "older")
	g.open(budgetAlice)
	s.KickQueuedChatScheduleTurns(context.Background())
	<-eng.started
	w := postChatJSON(t, s, budgetAlice, map[string]any{"message": "also", "conversation_id": conv, "input_id": "s1", "mode": "steer"})
	var ack struct {
		Input struct{ Mode string } `json:"input"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil || w.Code != http.StatusAccepted || ack.Input.Mode != store.InputModeSteer {
		t.Errorf("typed during the turn = %d %s, want a steer", w.Code, w.Body.String())
	}
	eng.release <- struct{}{}
	eng.release <- struct{}{}
	waitFor(t, "the chat to be idle", func() bool {
		return !s.hasRunningTurn(budgetAlice) && len(queuedRows(t, s, budgetAlice, conv)) == 0
	})
}

// A chat that cannot start a held message now does not keep the person's
// other chats waiting: someone else's long turn runs there, or its launch does
// not get to a turn.
func TestBudget_AChatThatCannotStartIsPassed(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]func(t *testing.T, s *Server, eng *gatedEngine, convID string){
		"someone else's turn runs there": func(t *testing.T, s *Server, eng *gatedEngine, convID string) {
			go postChatJSON(t, s, mpParticipant, map[string]any{"message": "long", "conversation_id": convID})
			<-eng.started
		},
		"its queue does not start": func(_ *testing.T, s *Server, _ *gatedEngine, convID string) { s.beginStopSweep(convID) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, shared, eng := participantQueueFixture(t)
			s.budgetGate = newSwitchGate()
			st, second := s.concreteStore(t), budgetChat(t, s, mpOwner)
			for _, convID := range []string{shared.ID, second} { // in this order: the shared chat waits longest
				enqueueAs(t, s, convID, mpOwner, "held-"+convID)
				if err := st.HoldInputsForBudget(t.Context(), store.InputQueueRow{ConversationID: convID, UserEmail: mpOwner}, time.Now().Unix()); err != nil {
					t.Fatal(err)
				}
			}
			block(t, s, eng, shared.ID)
			s.KickQueuedChatScheduleTurns(context.Background())
			if rows := queuedRows(t, s, mpOwner, second); !s.hasRunningTurn(mpOwner) || len(rows) != 1 || rows[0].State != store.InputStateRunning {
				t.Errorf("the second chat did not start: %+v", rows)
			}
			if row := queuedRows(t, s, mpOwner, shared.ID)[0]; name == "someone else's turn runs there" && row.BudgetHeldUntil == 0 {
				t.Error("the busy chat was released too; its message would run beside the second chat's")
			}
			eng.release <- struct{}{}
			eng.release <- struct{}{}
		})
	}
}

// An account disabled while its message was held starts nothing.
func TestBudget_DisabledAccountIsNotReleased(t *testing.T) {
	t.Parallel()
	g := newSwitchGate()
	s, eng := budgetServer(t, g)
	conv := budgetChat(t, s, budgetAlice)
	holdOne(t, s, eng, g, conv, "later")
	if _, err := s.concreteStore(t).Identity().DB().Exec(`UPDATE core.users SET enabled = FALSE WHERE email = $1`, budgetAlice); err != nil {
		t.Fatal(err)
	}
	g.open(budgetAlice)
	s.KickQueuedChatScheduleTurns(context.Background())
	if rows := queuedRows(t, s, budgetAlice, conv); len(rows) != 1 || rows[0].BudgetHeldUntil == 0 {
		t.Errorf("rows = %+v, want still held", rows)
	}
}

// In a Multiplayer chat the budget asked about is the sender's. One
// participant at their limit holds their own message and nobody else's.
func TestBudget_MultiplayerUsesTheSendersBudget(t *testing.T) {
	t.Parallel()
	s, conv, eng := participantQueueFixture(t)
	g := newSwitchGate(mpOwner)
	s.budgetGate = g
	if w := postChatJSON(t, s, mpOwner, map[string]any{"message": "mine", "conversation_id": conv.ID}); w.Code != http.StatusPaymentRequired {
		t.Fatalf("the owner at the limit = %d, want 402", w.Code)
	}
	g.open(mpOwner)

	// The participant runs a turn; the owner, then the participant, queue.
	go postChatJSON(t, s, mpParticipant, map[string]any{"message": "theirs", "conversation_id": conv.ID})
	<-eng.started
	for who, id := range map[string]string{mpOwner: "o1", mpParticipant: "p1"} {
		if w := postChatJSON(t, s, who, map[string]any{"message": "next " + id, "conversation_id": conv.ID, "input_id": id, "mode": "queue"}); w.Code != http.StatusAccepted {
			t.Fatalf("queue %s = %d %s", id, w.Code, w.Body.String())
		}
	}
	g.closeUntil(mpOwner, time.Now().Add(time.Hour))
	eng.release <- struct{}{}
	select {
	case <-eng.started: // the participant's queued message
	case <-time.After(15 * time.Second):
		t.Fatalf("the participant's own message did not run: %+v", queuedRows(t, s, mpOwner, conv.ID))
	}
	eng.release <- struct{}{}
	waitFor(t, "only the owner's message to be left, held", func() bool {
		rows := queuedRows(t, s, mpOwner, conv.ID)
		return eng.turns.Load() == 2 && len(rows) == 1 && rows[0].UserEmail == mpOwner && rows[0].BudgetHeldUntil != 0
	})
}

// A webhook that opens a chat is on its notify_user's budget. Refused, it
// leaves no chat, and the same delivery sent again runs once it opens.
func TestBudget_WebhookChatIsRefusedAndRetriable(t *testing.T) {
	// No t.Parallel: newWebhookServer sets the signing secrets with t.Setenv.
	engine, st := &fakeEngine{}, newFakeChatStore()
	srv := newWebhookServer(t, engine, st)
	t.Cleanup(srv.StopBackground)
	g := newSwitchGate(webhookOwner)
	srv.budgetGate = g
	body := []byte(`{"title":"Fix the widget"}`)
	send := func() *httptest.ResponseRecorder {
		return postWebhook(t, srv, "gh", body, map[string]string{"X-Hub-Signature-256": hmacSig("hmac-signing-secret", body)})
	}
	w := send()
	if w.Code != http.StatusPaymentRequired || w.Header().Get("Retry-After") == "" {
		t.Fatalf("at the limit = %d %s", w.Code, w.Body.String())
	}
	st.mu.Lock()
	chats := len(st.convs)
	st.mu.Unlock()
	if chats != 0 {
		t.Errorf("a refused webhook left %d chats", chats)
	}
	g.open(webhookOwner)
	if w := send(); w.Code != http.StatusAccepted {
		t.Errorf("the retry after opening = %d %s, want 202", w.Code, w.Body.String())
	}
}

// Approving at the limit still runs the approved call, which asks no model.
// The assistant's follow-up turn waits in the queue and starts on its own when
// the budget opens.
func TestBudget_ApprovedCallRunsAndItsFollowUpWaits(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	g := newSwitchGate(resumeTestUser)
	h.s.budgetGate = g

	if out := h.resolve(conv.ID, a.ID, true); out["status"] != "approved" || out["is_err"] != false {
		t.Fatalf("approve at the limit = %v", out)
	}
	if res := h.decision(); res.Input == nil {
		t.Fatalf("decision = %+v, want a follow-up input", res)
	}
	waitFor(t, "the follow-up to be held", func() bool {
		rows := queuedRows(t, h.s, resumeTestUser, conv.ID)
		return len(rows) == 1 && rows[0].BudgetHeldUntil == g.aliceOpensAt()
	})
	if n := len(h.rec.requests()); n != 0 {
		t.Fatalf("%d model requests at the limit", n)
	}
	g.open(resumeTestUser)
	h.s.KickQueuedChatScheduleTurns(context.Background())
	waitFor(t, "the follow-up turn", func() bool { return len(h.resumeRequests()) == 1 })
	h.idle(conv.ID)
}

// Run now at the limit is answered on the spot, and starts nothing later.
func TestBudget_RunNowIsRefused(t *testing.T) {
	t.Parallel()
	st := newScheduleFakeStore()
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.chatSchedules = &fakeChatScheduleEngine{st: st, srv: srv}
	t.Cleanup(srv.StopBackground)
	g := newSwitchGate(budgetAlice)
	srv.budgetGate = g
	conv, err := st.CreateConversation(t.Context(), budgetAlice, "c", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(t.Context(), store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: budgetAlice, Prompt: "Check.", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	w := do(t, srv.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/schedules/"+sc.ID+"/run-now", map[string]any{}, budgetAlice)
	var body struct {
		Code    string
		OpensAt int64 `json:"opens_at"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusPaymentRequired || body.Code != "budget_reached" || body.OpensAt != g.aliceOpensAt() {
		t.Errorf("Run now = %d %s", w.Code, w.Body.String())
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.queue) != 0 {
		t.Errorf("%d rows queued", len(st.queue))
	}
	if len(g.unattended) != 0 {
		t.Errorf("a person who is told on the spot was checked as unwatched work: %v", g.unattended)
	}
}
