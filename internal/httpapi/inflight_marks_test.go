package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/store"
)

// A tab learns that its chat moved on from the database, not from the turn
// buffers, so the answer does not depend on how long ago it happened or on
// this process having run the turn.
func TestInflightReportsStoredMarks(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	h := s.Routes()
	id := newRouteProbeConversationAs(t, h)
	appendEntries(t, s.store, id, windowTurn(t, 0, ""))

	probe := func() map[string]json.RawMessage {
		t.Helper()
		w := do(t, h, http.MethodGet, "/conversations/"+id+"/inflight", nil, windowTestOwner)
		if w.Code != http.StatusOK {
			t.Fatalf("inflight: %d %s", w.Code, w.Body.String())
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// What an open (windowed or not) read says it holds is what the probe
	// says is stored, so an idle chat compares equal.
	before := probe()
	if string(before["inflight"]) != "false" || before["turn_id"] != nil {
		t.Fatalf("no turn ran here, yet the probe says %s", before)
	}
	for _, query := range []string{"", "?limit=80"} {
		_, keys := getConversation(t, h, id, query)
		if string(keys["history_mark"]) != string(before["history_mark"]) {
			t.Errorf("GET %q history_mark = %s, probe says %s", query, keys["history_mark"], before["history_mark"])
		}
	}
	_, keys := getConversation(t, h, id, "?omit_history=1")
	if _, ok := keys["history_mark"]; ok {
		t.Error("a read without the history names a mark for it")
	}

	// A turn this process holds no buffer for.
	appendEntries(t, s.store, id, windowTurn(t, 1, ""))
	card, err := s.store.CreateApproval(t.Context(), id, windowTestOwner, "bash", "call", "{}", 0, store.ApprovalSeat{})
	if err != nil {
		t.Fatal(err)
	}
	after := probe()
	if string(after["history_mark"]) == string(before["history_mark"]) {
		t.Errorf("a new turn left history_mark at %s", after["history_mark"])
	}
	var cards store.OpenCards
	if err := json.Unmarshal(after["open_cards"], &cards); err != nil || len(cards.Approvals) != 1 || cards.Approvals[0] != card.ID {
		t.Errorf("open_cards = %s, want the pending approval %s", after["open_cards"], card.ID)
	}
}

type markDownStore struct{ chatStore }

func (markDownStore) HistoryMark(context.Context, string) (store.HistoryMark, error) {
	return store.HistoryMark{}, errors.New("statement timeout")
}

// The mark is a helper: when it cannot be read, the chat opens and the probe
// answers, both without it.
func TestChatOpensWithoutItsHistoryMark(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	h := s.Routes()
	id := newRouteProbeConversationAs(t, h)
	appendEntries(t, s.store, id, windowTurn(t, 0, ""))
	s.store = markDownStore{s.store}

	_, keys := getConversation(t, h, id, "?limit=80")
	if len(keys["history"]) < 3 {
		t.Errorf("history = %s, want the stored turn", keys["history"])
	}
	if mark, ok := keys["history_mark"]; ok {
		t.Errorf("history_mark = %s, want it left out", mark)
	}
	w := do(t, h, http.MethodGet, "/conversations/"+id+"/inflight", nil, windowTestOwner)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "history_mark") || !strings.Contains(w.Body.String(), `"inflight":false`) {
		t.Errorf("inflight = %d %s", w.Code, w.Body.String())
	}
}

type sentDownStore struct{ chatStore }

func (sentDownStore) SentInputs(context.Context, string, string, []string) (map[string]store.SentInput, error) {
	return nil, errors.New("statement timeout")
}

// ?sent= tells a tab re-reading a chat which of its own sends were stored, and
// as which row, so it never has to match messages by their text.
func TestConversationReadSaysWhatBecameOfASend(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	h := s.Routes()
	id := newRouteProbeConversationAs(t, h)
	ctx := context.Background()
	// The second key is stored under a Multiplayer participant's form.
	for i, key := range []string{"in-1", effectiveMultiplayerInputID(windowTestOwner, "in-2")} {
		if _, _, err := s.store.ClaimDirectInput(ctx, store.InputQueueRow{
			ID: fmt.Sprintf("d-%d", i), ConversationID: id, UserEmail: windowTestOwner,
			ClientInputID: key, Message: "hi", Attachments: "[]",
		}); err != nil {
			t.Fatal(err)
		}
	}

	_, keys := getConversation(t, h, id, "?limit=80&sent=in-1&sent=in-2&sent=never")
	if got, want := string(keys["sent"]), `{"in-1":{"state":"running"},"in-2":{"state":"running"}}`; got != want {
		t.Errorf("sent = %s, want %s", got, want)
	}
	// Keys Postgres refuses to compare with are unknown ones, not an error.
	if _, keys = getConversation(t, h, id, "?limit=80&sent=a%00b&sent=%ff%fe&sent=in-1"); string(keys["sent"]) != `{"in-1":{"state":"running"}}` {
		t.Errorf("beside a NUL and invalid UTF-8, sent = %s", keys["sent"])
	}
	if _, keys = getConversation(t, h, id, "?limit=80&sent=never"); string(keys["sent"]) != "{}" {
		t.Errorf("sent = %s, want an empty answer, not a missing one", keys["sent"])
	}
	if _, keys = getConversation(t, h, id, "?limit=80"); keys["sent"] != nil {
		t.Errorf("sent = %s though none was asked about", keys["sent"])
	}

	// Not known is not "never stored": the read fails and the tab asks again.
	s.store = sentDownStore{s.store}
	if w := do(t, h, http.MethodGet, "/conversations/"+id+"?limit=80&sent=in-1", nil, windowTestOwner); w.Code != http.StatusInternalServerError {
		t.Errorf("with the lookup down = %d, want 500", w.Code)
	}
	if w := do(t, h, http.MethodGet, "/conversations/"+id+"?limit=80", nil, windowTestOwner); w.Code != http.StatusOK {
		t.Errorf("opening the chat = %d, want 200", w.Code)
	}
}

// A turn that fails after its side effects were stored names those rows, as a
// finished turn does: the tab that followed it then knows them for its own,
// and does not take them for news from elsewhere.
func TestFailedTurnNamesTheRowsItStored(t *testing.T) {
	srv, st := newSpendHarness(t, fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("call-1", "echo hi"),
		{Kind: fakellm.StepStatus, Status: http.StatusBadRequest},
	}})
	body := postSpendTurn(t, srv, map[string]any{"message": "run it", "model": spendTestModel})
	rows := st.recordedTurnMetrics()
	if len(rows) != 1 {
		t.Fatalf("turns recorded = %d, want 1", len(rows))
	}
	st.mu.Lock()
	stored := len(st.history[rows[0].ConversationID])
	st.mu.Unlock()
	var last struct {
		Entries []struct {
			ID   int64  `json:"id"`
			Role string `json:"role"`
		} `json:"entries"`
	}
	frames := strings.Split(body, "event: history.persisted\ndata: ")
	line, _, _ := strings.Cut(frames[len(frames)-1], "\n")
	if err := json.Unmarshal([]byte(line), &last); err != nil {
		t.Fatalf("history.persisted: %v in\n%s", err, body)
	}
	if stored < 3 || len(last.Entries) != stored || last.Entries[0].Role != "user" {
		t.Fatalf("history.persisted names %+v, want all %d stored rows", last.Entries, stored)
	}
}

// probingStore asks /inflight about a turn from inside it: when the rest of its
// rows are about to be stored, right after that, and in the work that follows.
type probingStore struct {
	chatStore
	convID string
	probe  func(convID string) turnProbe
	before []turnProbe
	settle []turnProbe
	after  []turnProbe
}

type turnProbe struct {
	Inflight    bool   `json:"inflight"`
	TurnID      string `json:"turn_id"`
	PromptID    int64  `json:"prompt_id"`
	ReplyStored bool   `json:"reply_stored"`
}

func (s *probingStore) CommitTurnHistory(ctx context.Context, convID, turnID string, entries []agent.HistoryEntry) ([]int64, error) {
	s.convID = convID
	s.before = append(s.before, s.probe(convID))
	return s.chatStore.CommitTurnHistory(ctx, convID, turnID, entries)
}

func (s *probingStore) CompleteInjectedInputs(ctx context.Context, turnID string) error {
	s.settle = append(s.settle, s.probe(s.convID))
	return s.chatStore.CompleteInjectedInputs(ctx, turnID)
}

func (s *probingStore) RecordTurn(ctx context.Context, m store.TurnMetric) error {
	s.after = append(s.after, s.probe(m.ConversationID))
	return s.chatStore.RecordTurn(ctx, m)
}

// A turn goes on after its rows are stored, and /inflight says it runs. The
// probe names the turn's prompt row, and says whether the rest is stored: by
// the two a tab that has loaded the reply knows not to replay the same turn
// beside it. However the turn ended, and not before.
func TestInflightSaysWhatOfTheTurnIsStored(t *testing.T) {
	bash := fakellm.BashStep("call-1", "echo hi")
	for _, tc := range []struct {
		name   string
		steps  []fakellm.Step
		stored bool
	}{
		{"completed", []fakellm.Step{bash, fakellm.TextStep("done")}, true},
		{"failed after a tool ran", []fakellm.Step{bash, {Kind: fakellm.StepStatus, Status: http.StatusBadRequest}}, true},
		{"stopped", []fakellm.Step{fakellm.BashStep("call-1", "sleep 30")}, true},
		{"its rows refused", []fakellm.Step{bash, fakellm.TextStep("done")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, st := newSpendHarness(t, fakellm.Scenario{Steps: tc.steps})
			if !tc.stored {
				st.commitTurnErr = errors.New("database unavailable")
			}
			probes := &probingStore{chatStore: st}
			probes.probe = func(convID string) (p turnProbe) {
				w := do(t, srv.Routes(), http.MethodGet, "/conversations/"+convID+"/inflight", nil, "u@x.com")
				if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
					t.Errorf("inflight: %v in %s", err, w.Body.String())
				}
				return p
			}
			srv.store = probes
			done := make(chan string, 1)
			go func() {
				done <- postChatRequest(t, srv, map[string]any{"message": "say it", "model": spendTestModel}).Body.String()
			}()
			if tc.name == "stopped" {
				stopWhenAToolRuns(t, srv)
			}
			body := <-done

			_, first, _ := strings.Cut(body, "event: history.persisted\ndata: ")
			line, _, _ := strings.Cut(first, "\n")
			var prompt struct {
				Entries []struct{ ID int64 } `json:"entries"`
			}
			if err := json.Unmarshal([]byte(line), &prompt); err != nil || len(prompt.Entries) != 1 {
				t.Fatalf("the prompt's history.persisted = %q (%v)", line, err)
			}
			if len(probes.before) == 0 || len(probes.after) != 1 {
				t.Fatalf("probed %d times before the commit and %d after, want 1 of each", len(probes.before), len(probes.after))
			}
			want := turnProbe{Inflight: true, TurnID: probes.before[0].TurnID, PromptID: prompt.Entries[0].ID}
			if want.TurnID == "" || probes.before[0] != want {
				t.Errorf("before the commit /inflight = %+v, want %+v", probes.before[0], want)
			}
			want.ReplyStored = tc.stored
			// Settling the steered messages can wait on a slow database.
			for _, got := range probes.settle {
				if got != want {
					t.Errorf("right after the commit /inflight = %+v, want %+v", got, want)
				}
			}
			if tc.stored && len(probes.settle) == 0 {
				t.Error("not probed right after the commit")
			}
			if probes.after[0] != want {
				t.Errorf("in the work after the turn /inflight = %+v, want %+v", probes.after[0], want)
			}
		})
	}
}

func stopWhenAToolRuns(t *testing.T, srv *Server) {
	waitForCond(t, 10*time.Second, func() bool {
		srv.inflightMu.Lock()
		defer srv.inflightMu.Unlock()
		for _, e := range srv.inflight {
			if e.buf != nil && bufferHasEvent(e.buf, "tool.call") {
				e.cancel()
				return true
			}
		}
		return false
	})
}
