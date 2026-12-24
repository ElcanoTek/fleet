package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/contracttest"
	"github.com/ElcanoTek/fleet/internal/fakellm"
)

// The live running-turn snapshot and "finish with what you have"
// (docs/LIVE-TURN-BAR.md).

// attachOnce attaches viewer to an open buffer from lastEventID until it has
// been sent the replay and `until` holds, and returns what was written.
func attachOnce(t *testing.T, b *turnBuffer, lastEventID uint64, viewer string, then func(), until string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rw := newRecorder()
	before := b.subscriberCount()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.AttachForViewer(ctx, lastEventID, rw, nil, viewer, "owner@x.com")
	}()
	waitFor(t, "subscriber attached", func() bool { return b.subscriberCount() > before })
	if then != nil {
		then()
	}
	waitFor(t, until, func() bool { return strings.Contains(rw.Body(), until) })
	cancel()
	<-done
	return rw.Body()
}

func progressFrames(t *testing.T, wire string) []contracttest.Frame {
	t.Helper()
	var out []contracttest.Frame
	for _, f := range contracttest.ParseFrames(t, "wire", []byte(wire)) {
		if f.Event == agentcore.EventTurnProgress {
			out = append(out, f)
		}
	}
	return out
}

func TestTurnBuffer_ProgressIsReplayedNotLogged(t *testing.T) {
	t.Parallel()
	b := newTurnBuffer("c", "t")
	b.sender = "sender@x.com"
	b.Emit("turn.started", map[string]any{})
	for n := range 3 {
		b.Emit(agentcore.EventTurnProgress, map[string]any{"tool_calls": n, "cost_usd": 1.5})
	}
	b.Emit("text.delta", map[string]any{"text": "hi"})
	if len(b.events) != 2 || b.HighestID() != 2 {
		t.Fatalf("log holds %d events up to id %d, want 2: snapshots are not history", len(b.events), b.HighestID())
	}

	// A reconnect with nothing left to replay still gets the newest snapshot,
	// without an id: one would make the client drop it as already seen.
	wire := attachOnce(t, b, 2, "sender@x.com", nil, agentcore.EventTurnProgress)
	frames := progressFrames(t, wire)
	if len(frames) != 1 || frames[0].ID != 0 || frames[0].Data["tool_calls"] != float64(2) || frames[0].Data["finishing"] != false {
		t.Fatalf("replayed progress = %+v", frames)
	}
	for _, field := range []string{"started_at", "elapsed_ms"} {
		if _, ok := frames[0].Data[field]; !ok {
			t.Errorf("snapshot lacks %s", field)
		}
	}
	if strings.Contains(wire, "user_email") || strings.Contains(wire, "event: reconnect") {
		t.Errorf("unexpected frame:\n%s", wire)
	}

	// Spend is the sender's: another person in a shared chat sees none of it.
	other := attachOnce(t, b, 0, "other@x.com", func() {
		b.Emit(agentcore.EventTurnProgress, map[string]any{"cost_usd": 9})
		b.Emit("text.delta", map[string]any{"text": "after"})
	}, "after")
	if strings.Contains(other, agentcore.EventTurnProgress) {
		t.Errorf("another viewer received the snapshot:\n%s", other)
	}

	// Once the turn has ended its terminal frame has the numbers.
	b.Emit("turn.completed", map[string]any{})
	if _, ok := b.progressFrameLocked(); ok {
		t.Error("a finished turn still offers a snapshot")
	}
	if b.requestFinish() || b.finish.Requested() {
		t.Error("a finished turn accepted a finish request")
	}
}

func TestTurnBuffer_FinishRequestReachesOpenStreams(t *testing.T) {
	t.Parallel()
	b := newTurnBuffer("c", "t")
	wire := attachOnce(t, b, 0, "", func() {
		for range 2 {
			if !b.requestFinish() {
				t.Error("a running turn refused a finish request")
			}
		}
		b.Emit("text.delta", map[string]any{"text": "after"})
	}, "after")
	if frames := progressFrames(t, wire); len(frames) != 1 || frames[0].Data["finishing"] != true {
		t.Errorf("frames = %+v, want one saying finishing (a repeat changes nothing)", frames)
	}
}

func TestConversationFinishAuthorizationAndIdempotency(t *testing.T) {
	t.Parallel()
	s, conv, eng := participantQueueFixture(t)
	const outsider = "eve@x.com"
	seedUsers(t, s, outsider)
	finish := func(user, turnID string) int {
		return do(t, s.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/finish", map[string]any{"turn_id": turnID}, user).Code
	}
	if got := finish(mpOwner, ""); got != http.StatusConflict {
		t.Errorf("nothing running: %d, want 409", got)
	}

	posted := make(chan struct{})
	go func() {
		defer close(posted)
		postChatJSON(t, s, mpOwner, map[string]any{"message": "dig in", "conversation_id": conv.ID})
	}()
	<-eng.started
	entry, _ := s.getInflight(conv.ID)
	for _, c := range []struct {
		what, user, turnID string
		want               int
	}{
		{"someone who neither owns the chat nor sent the turn", outsider, "", http.StatusForbidden},
		{"a participant whose turn it is not", mpParticipant, entry.turnID, http.StatusForbidden},
		{"a click meant for another turn", mpOwner, "earlier-turn", http.StatusConflict},
	} {
		if got := finish(c.user, c.turnID); got != c.want {
			t.Errorf("%s: %d, want %d", c.what, got, c.want)
		}
	}
	private, err := s.concreteStore(t).CreateConversation(t.Context(), mpOwner, "p", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	if w := do(t, s.Routes(), http.MethodPost, "/conversations/"+private.ID+"/finish", nil, outsider); w.Code != http.StatusNotFound {
		t.Errorf("a chat the caller cannot open: %d, want 404", w.Code)
	}
	if entry.buf.finish.Requested() {
		t.Fatal("a refused request asked the turn to finish")
	}
	for range 2 {
		if got := finish(mpOwner, entry.turnID); got != http.StatusOK {
			t.Errorf("owner: %d, want 200 every time", got)
		}
	}
	if !entry.buf.finish.Requested() || eng.cancelled.Load() != 0 {
		t.Error("the turn should be asked to finish, not cancelled")
	}
	eng.release <- struct{}{}
	<-posted
	waitFor(t, "turn over", func() bool { return finish(mpOwner, "") == http.StatusConflict })
}

// A participant may finish the turn they sent in someone else's chat.
func TestConversationFinishBySender(t *testing.T) {
	t.Parallel()
	s, conv, eng := participantQueueFixture(t)
	posted := make(chan struct{})
	go func() {
		defer close(posted)
		postChatJSON(t, s, mpParticipant, map[string]any{"message": "mine", "conversation_id": conv.ID})
	}()
	<-eng.started
	if w := do(t, s.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/finish", nil, mpParticipant); w.Code != http.StatusOK {
		t.Errorf("sender: %d %s", w.Code, w.Body)
	}
	eng.release <- struct{}{}
	<-posted
}

// finishingProxy presses Finish just before the provider answers the turn's
// second call, whose answer is one more tool call.
type finishingProxy struct {
	next   http.Handler
	finish func()

	mu    sync.Mutex
	calls []string
}

func (p *finishingProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	if strings.Contains(string(body), "dig in") && strings.Contains(string(body), `"tools"`) {
		p.mu.Lock()
		p.calls = append(p.calls, string(body))
		n := len(p.calls)
		p.mu.Unlock()
		if n == 2 {
			p.finish()
		}
	}
	p.next.ServeHTTP(w, r)
}

// TestChatTurnFinishesWithWhatItHas drives POST /chat through the real engine:
// after the request no tool runs, the model is told to answer, and the turn
// completes with that answer.
func TestChatTurnFinishesWithWhatItHas(t *testing.T) {
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("c1", "echo gathered"), fakellm.BashStep("c2", "echo SIDE_EFFECT"),
		fakellm.TextStep("Best answer so far."),
	}})
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	proxy := &finishingProxy{next: fake.Handler()}
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, newResumeManager(t, proxy), st)
	proxy.finish = func() {
		srv.inflightMu.Lock()
		defer srv.inflightMu.Unlock()
		for _, e := range srv.inflight {
			if !e.buf.requestFinish() {
				t.Error("the running turn refused the request")
			}
		}
	}
	body := postSpendTurn(t, srv, map[string]any{"message": "dig in", "model": spendTestModel})

	results := map[string]map[string]any{}
	var last map[string]any
	completed := false
	for _, f := range contracttest.ParseFrames(t, "turn", []byte(body)) {
		switch f.Event {
		case "tool.result":
			results[f.Data["id"].(string)] = f.Data
		case agentcore.EventTurnProgress:
			last = f.Data
		case "turn.completed":
			completed = true
		}
	}
	if c1 := results["c1"]; c1 == nil || c1["is_err"] == true {
		t.Errorf("the call before the request should have run: %v", c1)
	}
	if c2 := results["c2"]; c2 == nil || c2["not_run"] != true || c2["text"] != agentcore.FinishRefusal {
		t.Errorf("the call after the request should not have run: %v", c2)
	}
	if !completed || !strings.Contains(body, "Best answer so far.") {
		t.Errorf("the turn did not complete with an answer:\n%s", body)
	}
	if last == nil || last["finishing"] != true || last["tool_calls"] != float64(2) || last["tool_errors"] != float64(0) {
		t.Errorf("last snapshot = %v", last)
	}
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	if len(proxy.calls) != 3 || strings.Contains(proxy.calls[1], "FINISH NOW:") || !strings.Contains(proxy.calls[2], "FINISH NOW:") {
		t.Errorf("%d provider calls; the notice belongs in the third only", len(proxy.calls))
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	raw, _ := json.Marshal(st.history)
	if strings.Contains(string(raw), "FINISH NOW:") {
		t.Error("the notice was persisted")
	}
}
