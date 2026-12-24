package chattui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// noSessionEvent is a tool.approval_required event as the server sends it.
// no_session_approval is true when the call needs a decision of its own
// (critical_tool_no_session_approval, or the Autonomous hard-block floor:
// schedule_task, mutating manage_tasks), as of the moment it was staged.
func noSessionEvent(id, tool string, noSession bool) Event {
	return Event{Name: "tool.approval_required", Data: map[string]any{
		"approval_id":         id,
		"tool":                tool,
		"summary":             map[string]any{"name": "n"},
		"pattern_args":        map[string]any{"name": "n"},
		"frozen_args":         map[string]any{"complete": true, "args": map[string]any{"name": "n", "prompt": "p"}},
		"no_session_approval": noSession,
	}}
}

// serveLiveCard answers the terminal's re-read of one card
// (GET /conversations/{id}?approval_id=...) with a pending card of tool whose
// no_session_approval is the server's current answer, and reports whether the
// request was that re-read.
func serveLiveCard(w http.ResponseWriter, r *http.Request, tool string, noSession bool) bool {
	if r.Method != http.MethodGet {
		return false
	}
	fmt.Fprintf(w, `{"pending_approvals":[{"approval_id":%q,"tool":%q,"pattern_args":{"name":"n"},"frozen_args":{"complete":true,"args":{"name":"n","prompt":"p"}},"no_session_approval":%t}]}`,
		r.URL.Query().Get("approval_id"), tool, noSession)
	return true
}

// liveCardServer serves the re-read with the given current flag per card id
// and counts decision POSTs, recording the last one.
type liveCardServer struct {
	*httptest.Server
	posts int
	last  ApprovalDecision
}

func newLiveCardServer(t *testing.T, tool string, live map[string]bool) *liveCardServer {
	t.Helper()
	ls := &liveCardServer{}
	ls.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveLiveCard(w, r, tool, live[r.URL.Query().Get("approval_id")]) {
			return
		}
		ls.posts++
		if err := json.NewDecoder(r.Body).Decode(&ls.last); err != nil {
			t.Error(err)
		}
		if ls.last.Approved {
			fmt.Fprint(w, `{"status":"approved","result_text":"ok"}`)
			return
		}
		fmt.Fprint(w, `{"status":"rejected","result_text":"denied"}`)
	}))
	t.Cleanup(ls.Close)
	return ls
}

// settle runs a decision command to completion as the Bubble Tea loop would.
func settle(m *model, text string) {
	if cmd := m.runSlash(text); cmd != nil {
		if msg, ok := cmd().(approvalResolvedMsg); ok {
			m.finishApproval(msg)
		}
	}
}

// The handler-only path strips scope before the POST, so the server cannot
// refuse it: the terminal refuses session and pattern scope on a card the
// server says needs its own decision, before anything is decided.
func TestNoSessionApprovalCardRefusesSessionAndPatternScope(t *testing.T) {
	for _, command := range []string{"/approve session", "/approve pattern name=*", "/deny session", "/deny pattern name=n"} {
		t.Run(command, func(t *testing.T) {
			s := newLiveCardServer(t, "schedule_task", map[string]bool{"a": true})
			m := newModel(Config{ServerURL: s.URL})
			m.convID = "c"
			m.applyEvent(noSessionEvent("a", "schedule_task", true))
			settle(m, command)
			if s.posts != 0 {
				t.Fatalf("%s sent %d decision(s) for a per-call card", command, s.posts)
			}
			if len(m.pending) != 1 || m.pending[0].id != "a" || !m.pending[0].noSessionApproval || m.reviewBusy {
				t.Fatalf("card must stay pending: %+v busy=%v", m.pending, m.reviewBusy)
			}
			if got := m.cardPolicies["c"]["schedule_task"]; len(got) != 0 {
				t.Fatalf("policy recorded for a per-call card: %+v", got)
			}
			if joined := strings.Join(m.history, "\n"); !strings.Contains(joined, "its own decision") {
				t.Fatalf("no refusal shown: %q", joined)
			}
		})
	}
}

// The flag depends on the conversation's current mode: a card staged in a
// Manual chat says false, and switching the chat to Autonomous (in the web
// chat, say) makes the same schedule_task call per-call. The terminal asks
// the server, not the flag it read at staging.
func TestSessionScopeFollowsLiveModeNotStagedFlag(t *testing.T) {
	s := newLiveCardServer(t, "schedule_task", map[string]bool{"a": true})
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.applyEvent(noSessionEvent("a", "schedule_task", false))
	settle(m, "/approve session")
	if s.posts != 0 || len(m.pending) != 1 || !m.pending[0].noSessionApproval {
		t.Fatalf("stale staged flag let session scope through: posts=%d pending=%+v", s.posts, m.pending)
	}
	if len(m.cardPolicies["c"]["schedule_task"]) != 0 {
		t.Fatal("policy recorded")
	}
	// The card now reads per-call, so a one-off decision is what is left.
	settle(m, "/approve a")
	if s.posts != 1 || s.last.Scope != "" || !s.last.Approved || len(m.pending) != 0 {
		t.Fatalf("one-off approve: posts=%d last=%+v pending=%+v", s.posts, s.last, m.pending)
	}
}

// The reverse: an Autonomous chat switched back to Manual allows session
// scope again without a reload.
func TestSessionScopeAllowedAfterModeDowngrade(t *testing.T) {
	s := newLiveCardServer(t, "schedule_task", map[string]bool{"a": false})
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.applyEvent(noSessionEvent("a", "schedule_task", true))
	settle(m, "/approve session")
	if s.posts != 1 || s.last.Scope != "" || len(m.pending) != 0 {
		t.Fatalf("posts=%d last=%+v pending=%+v", s.posts, s.last, m.pending)
	}
	if got := m.cardPolicies["c"]["schedule_task"]; len(got) != 1 || got[0].Scope != "session" {
		t.Fatalf("session policy not recorded: %+v", got)
	}
}

// A one-off decision needs no re-read and still goes through.
func TestNoSessionApprovalCardAcceptsOnce(t *testing.T) {
	s := newLiveCardServer(t, "schedule_task", map[string]bool{"a": true})
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.applyEvent(noSessionEvent("a", "schedule_task", true))
	settle(m, "/approve")
	if s.posts != 1 || !s.last.Approved || s.last.Scope != "" || len(m.pending) != 0 {
		t.Fatalf("posts=%d decision %+v pending %+v", s.posts, s.last, m.pending)
	}
}

// A session or pattern decision taken on a card that allowed it never settles
// a per-call card: not one staged per-call, and not one staged before the
// chat became Autonomous whose staged flag still says false.
func TestNoSessionApprovalCardIsNeverAutoResolved(t *testing.T) {
	for _, command := range []string{"/approve session", "/deny session", "/approve pattern name=*"} {
		t.Run(command, func(t *testing.T) {
			live := map[string]bool{"allowed": false, "staged-per-call": true, "now-per-call": true}
			s := newLiveCardServer(t, "manage_tasks", live)
			m := newModel(Config{ServerURL: s.URL})
			m.convID = "c"
			m.applyEvent(noSessionEvent("allowed", "manage_tasks", false))
			settle(m, command)
			if got := m.cardPolicies["c"]["manage_tasks"]; len(got) != 1 || s.posts != 1 {
				t.Fatalf("policy from an allowed card not recorded: %+v posts=%d", got, s.posts)
			}
			m.applyEvent(noSessionEvent("staged-per-call", "manage_tasks", true))
			if cmd := m.autoResolveCard(); cmd != nil {
				t.Fatalf("a %s policy settled a card staged per-call", command)
			}
			m.pending = nil
			m.applyEvent(noSessionEvent("now-per-call", "manage_tasks", false))
			if cmd := m.autoResolveCard(); cmd != nil {
				m.finishApproval(cmd().(approvalResolvedMsg))
			}
			if s.posts != 1 {
				t.Fatalf("a %s policy settled a card the server now says is per-call", command)
			}
			if len(m.pending) != 1 || !m.pending[0].noSessionApproval {
				t.Fatalf("per-call card must wait for its own decision: %+v", m.pending)
			}
			if m.autoResolveCard() != nil {
				t.Fatal("refused card must not loop")
			}
		})
	}
}

// When the server cannot be asked, nothing is decided.
func TestLiveCheckFailureFailsClosed(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusNotFound} {
		posts := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				http.Error(w, "nope", status)
				return
			}
			posts++
			fmt.Fprint(w, `{"status":"approved","result_text":"ok"}`)
		}))
		m := newModel(Config{ServerURL: s.URL})
		m.convID = "c"
		m.applyEvent(noSessionEvent("a", "schedule_task", false))
		settle(m, "/approve session")
		s.Close()
		if posts != 0 || len(m.pending) != 1 || len(m.cardPolicies["c"]["schedule_task"]) != 0 {
			t.Fatalf("HTTP %d: posts=%d pending=%+v", status, posts, m.pending)
		}
	}
	// A card the server no longer lists pending is not decided either.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"pending_approvals":[]}`)
			return
		}
		t.Error("decision posted for a card the server no longer has")
	}))
	defer s.Close()
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.applyEvent(noSessionEvent("a", "schedule_task", false))
	settle(m, "/approve session")
	if len(m.pending) != 1 || !strings.Contains(strings.Join(m.history, "\n"), "no longer pending") {
		t.Fatalf("pending=%+v history=%q", m.pending, m.history)
	}
}

// For a card the server settles itself, the scope goes to the server, which
// checks the conversation's current mode; the terminal does not refuse it from
// the flag it read at staging.
func TestServerSettledCardSendsScopeToServer(t *testing.T) {
	var d ApprovalDecision
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			t.Error("server-settled card needs no re-read")
		}
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"status":"approved","result_text":"sent"}`)
	}))
	defer s.Close()
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.applyEvent(Event{Name: "tool.approval_required", Data: map[string]any{
		"approval_id":         "e",
		"tool":                "mcp_mail_send_email",
		"frozen_args":         map[string]any{"complete": true, "args": map[string]any{"to": "x@example.invalid"}},
		"no_session_approval": true,
	}})
	settle(m, "/approve session")
	if d.Scope != "session" {
		t.Fatalf("scope not sent to the server: %+v", d)
	}
}

// A card reloaded with GET /conversations/{id} (/resume, /approvals reload)
// carries the flag, and the re-read decides each card on its own.
func TestLoadApprovalsKeepsNoSessionApproval(t *testing.T) {
	posts := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"pending_approvals":[`+
				`{"approval_id":"a","tool":"schedule_task","pattern_args":{"name":"n"},"frozen_args":{"complete":true,"args":{"name":"n","prompt":"p"}},"no_session_approval":true},`+
				`{"approval_id":"b","tool":"schedule_task","pattern_args":{"name":"n"},"frozen_args":{"complete":true,"args":{"name":"n","prompt":"p"}},"no_session_approval":false}]}`)
			return
		}
		posts++
		fmt.Fprint(w, `{"status":"approved","result_text":"ok"}`)
	}))
	defer s.Close()
	pending, err := NewClient(Config{ServerURL: s.URL}).loadApprovals(context.Background(), "c")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 || !pending[0].noSessionApproval || pending[1].noSessionApproval {
		t.Fatalf("pending %+v", pending)
	}
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.pending = pending
	settle(m, "/approve a session")
	if posts != 0 || len(m.pending) != 2 {
		t.Fatalf("reloaded per-call card accepted session scope: posts=%d pending=%+v", posts, m.pending)
	}
	settle(m, "/approve b session")
	if posts != 1 || len(m.cardPolicies["c"]["schedule_task"]) != 1 {
		t.Fatalf("an unrestricted reloaded card lost session scope: posts=%d policies=%+v", posts, m.cardPolicies)
	}
}

// Whatever reaches finishApproval, a per-call card never installs a policy.
func TestNoSessionApprovalCardNeverRecordsPolicy(t *testing.T) {
	m := newModel(Config{})
	m.convID = "c"
	card := pendingApproval{id: "a", tool: "schedule_task", noSessionApproval: true}
	m.finishApproval(approvalResolvedMsg{tool: "schedule_task", approved: true, status: "approved", card: card, decision: ApprovalDecision{Approved: true, Scope: "session"}, conversation: "c"})
	if got := m.cardPolicies["c"]["schedule_task"]; len(got) != 0 {
		t.Fatalf("policy recorded for a per-call card: %+v", got)
	}
}
