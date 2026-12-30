package chattui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestApprovalReplayDoesNotClaimUnknownExecutionSuccess(t *testing.T) {
	for _, tc := range []struct{ name, body, status, says string }{
		{"running", `{"status":"approved","executing":true}`, "", ""},
		{"legacy", `{"status":"approved","execution_unknown":true}`, "approved", "outcome is unavailable"},
		// The person reads what the server says to do, and the cause.
		{"unknown", `{"status":"approved","execution_unknown":true,"result_text":"The outcome is unknown. First look up whether it did.\n\ndeadline exceeded"}`, "approved", "First look up whether it did.\n\ndeadline exceeded"},
		{"failed", `{"status":"approved","is_err":true,"result_text":"Tool failed"}`, "approved", "Tool failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tc.body) }))
			defer srv.Close()
			status, text, err := NewClient(Config{ServerURL: srv.URL}).ResolveApproval(context.Background(), "c", "a", true)
			if err == nil || status != tc.status || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("status=%q text=%q err=%v, want %q", status, text, err, tc.says)
			}
		})
	}
}

func TestRunningApprovalSurvivesDeadlineAndReload(t *testing.T) {
	m := newModel(Config{})
	m.finishApproval(approvalResolvedMsg{card: pendingApproval{id: "a", tool: "schedule_task", expiresAt: 1}, err: approvalRunningError{}})
	m.expireApprovals(time.Now())
	if len(m.pending) != 1 || !m.pending[0].executing {
		t.Fatal("running action expired locally")
	}
	if m.autoResolveCard() != nil {
		t.Fatal("running action automatically replayed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"pending_approvals":[],"resolved_approvals":[{"approval_id":"a","tool":"schedule_task","status":"approved","executing":true,"expires_at":1}]}`)
	}))
	defer srv.Close()
	pending, err := NewClient(Config{ServerURL: srv.URL}).loadApprovals(context.Background(), "c")
	if err != nil || len(pending) != 1 || !pending[0].executing {
		t.Fatalf("reload lost running action: %v %v", pending, err)
	}
}

func TestMissingPatternMetadataAndOptionalEdits(t *testing.T) {
	if parsePatternArgs(map[string]any(nil)) != nil {
		t.Fatal("absent metadata became an empty supported map")
	}
	cron := "0 9 * * *"
	a := pendingApproval{patternArgs: map[string]string{"name": "one-time"}, edits: &ScheduleEdits{Cron: &cron}}
	if !policyMatchesCard(ApprovalDecision{Scope: "pattern", Pattern: "cron=0 9 * * *"}, a) {
		t.Fatal("new optional edit was not matched")
	}
}

func TestPatternCommandPreservesLiteralWhitespace(t *testing.T) {
	fields := approvalCommandFields("/approve a pattern prompt=two  spaces*")
	if len(fields) != 4 || fields[3] != "prompt=two  spaces*" {
		t.Fatalf("glob changed: %#v", fields)
	}
}

func TestSessionConsentIsIndependentOfToolFailure(t *testing.T) {
	m := newModel(Config{})
	m.convID = "c"
	m.finishApproval(approvalResolvedMsg{conversation: "c", tool: "schedule_task", approved: true, status: "approved", decision: ApprovalDecision{Approved: true, Scope: "session"}, err: fmt.Errorf("task creation failed")})
	if d, ok := m.matchCardPolicy(pendingApproval{tool: "schedule_task"}); !ok || !d.Approved {
		t.Fatal("recorded session consent lost on execution failure")
	}
}

func TestResumedModelHelpDoesNotClaimWorkspaceDefault(t *testing.T) {
	m := newModel(Config{})
	m.client.AdoptDefaultModel("workspace/default")
	m.convID = "stored-thread"
	m.runSlash("/model")
	got := m.history[len(m.history)-1]
	if strings.Contains(got, "workspace/default") || !strings.Contains(got, "stored conversation model") {
		t.Fatal(got)
	}
}

// TestModelUsagePrintsServerKnownSlug: when the server owns the conversation's
// model (a suggestion was accepted, or the thread was resumed), /model with no
// argument must print the real slug — the same one the header displays — not
// the "stored conversation model" placeholder. turnModel deliberately returns
// "" for these conversations; displayModel resolves them.
func TestModelUsagePrintsServerKnownSlug(t *testing.T) {
	m := newModel(Config{})
	m.convID = "0cc68f9d"
	m.client.conversationModels = map[string]string{"0cc68f9d": "google/gemini-3.8-flash"}
	m.client.serverModelConversations = map[string]bool{"0cc68f9d": true}
	m.runSlash("/model")
	got := m.history[len(m.history)-1]
	if !strings.Contains(got, "google/gemini-3.8-flash") {
		t.Fatalf("/model usage should print the known slug, got: %q", got)
	}
	if strings.Contains(got, "stored conversation model") {
		t.Fatalf("/model usage fell back to the placeholder despite a known slug: %q", got)
	}
}
