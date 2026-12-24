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

// noSessionEvent is a tool.approval_required event as the server sends it for
// a call that must be decided card by card (critical_tool_no_session_approval,
// or the Autonomous hard-block floor: schedule_task, mutating manage_tasks).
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

// The handler-only path strips scope before the POST, so the server cannot
// refuse it: the terminal itself must refuse session and pattern scope on a
// card the server marked no_session_approval, before anything is sent.
func TestNoSessionApprovalCardRefusesSessionAndPatternScope(t *testing.T) {
	for _, command := range []string{"/approve session", "/approve pattern name=*", "/deny session", "/deny pattern name=n"} {
		t.Run(command, func(t *testing.T) {
			posts := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts++
				fmt.Fprint(w, `{"status":"approved","result_text":"ok"}`)
			}))
			defer s.Close()
			m := newModel(Config{ServerURL: s.URL})
			m.convID = "c"
			m.applyEvent(noSessionEvent("a", "schedule_task", true))
			if cmd := m.runSlash(command); cmd != nil {
				if msg, ok := cmd().(approvalResolvedMsg); ok {
					m.finishApproval(msg)
				}
			}
			if posts != 0 {
				t.Fatalf("%s sent %d decision(s) for a per-call card", command, posts)
			}
			if len(m.pending) != 1 || m.pending[0].id != "a" || m.reviewBusy {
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

// A one-off decision on such a card still goes through.
func TestNoSessionApprovalCardAcceptsOnce(t *testing.T) {
	var d ApprovalDecision
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"status":"approved","result_text":"task created"}`)
	}))
	defer s.Close()
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.applyEvent(noSessionEvent("a", "schedule_task", true))
	m.finishApproval(m.runSlash("/approve")().(approvalResolvedMsg))
	if !d.Approved || d.Scope != "" || len(m.pending) != 0 {
		t.Fatalf("decision %+v pending %+v", d, m.pending)
	}
}

// A session or pattern decision taken on a card that allowed it must not
// settle a later card the server marked per-call: in an Autonomous chat a
// manage_tasks show card allows session scope, a mutating one does not.
func TestNoSessionApprovalCardIsNeverAutoResolved(t *testing.T) {
	for _, command := range []string{"/approve session", "/deny session", "/approve pattern name=*"} {
		t.Run(command, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var d ApprovalDecision
				if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
					t.Error(err)
				}
				if d.Approved {
					fmt.Fprint(w, `{"status":"approved","result_text":"ok"}`)
					return
				}
				fmt.Fprint(w, `{"status":"rejected","result_text":"denied"}`)
			}))
			defer s.Close()
			m := newModel(Config{ServerURL: s.URL})
			m.convID = "c"
			m.applyEvent(noSessionEvent("allowed", "manage_tasks", false))
			m.finishApproval(m.runSlash(command)().(approvalResolvedMsg))
			if got := m.cardPolicies["c"]["manage_tasks"]; len(got) != 1 {
				t.Fatalf("policy from an allowed card not recorded: %+v", got)
			}
			m.applyEvent(noSessionEvent("per-call", "manage_tasks", true))
			if cmd := m.autoResolveCard(); cmd != nil {
				t.Fatalf("a %s policy settled a per-call card", command)
			}
			if len(m.pending) != 1 || m.pending[0].id != "per-call" {
				t.Fatalf("per-call card must wait for its own decision: %+v", m.pending)
			}
		})
	}
}

// A card reloaded with GET /conversations/{id} (/resume, /approvals reload)
// carries the same restriction as one that arrived on the stream.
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
	if len(pending) != 2 {
		t.Fatalf("pending %+v", pending)
	}
	m := newModel(Config{ServerURL: s.URL})
	m.convID = "c"
	m.pending = pending
	if cmd := m.runSlash("/approve a session"); cmd != nil {
		if msg, ok := cmd().(approvalResolvedMsg); ok {
			m.finishApproval(msg)
		}
	}
	if posts != 0 || len(m.pending) != 2 {
		t.Fatalf("reloaded per-call card accepted session scope: posts=%d pending=%+v", posts, m.pending)
	}
	m.finishApproval(m.runSlash("/approve b session")().(approvalResolvedMsg))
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
