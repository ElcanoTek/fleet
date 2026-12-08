package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// writeConvFile writes name into convID's workspace.
func writeConvFile(t *testing.T, convID, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(tools.WorkspaceDirForConversation(convID), name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rejectingValidatorBroker answers every validate_email_content call with a
// failed validation.
type rejectingValidatorBroker struct{}

func (rejectingValidatorBroker) CallMCP(context.Context, string, string, map[string]any) (string, bool, error) {
	return `{"valid":false,"errors":["unresolved template token {{first_name}}"],"warnings":[]}`, false, nil
}

// A session deny on an email's body reads the body the email will carry, so
// it covers a call that names a workspace file (content_file) as well as one
// that writes the body inline: in every mode, including the self-addressed
// owner email an Autonomous or patrol turn otherwise sends without a card. A
// deny on content_file, the argument as the model wrote it, still holds too.
func TestSessionDeny_CoversTheBodyAContentFileEmailCarries(t *testing.T) {
	convID := selfEmailWorkspace(t)
	writeConvFile(t, convID, "draft.html", "<p>CONFIDENTIAL: Q3 numbers</p>")
	writeConvFile(t, convID, "clean.html", "<p>Daily digest</p>")
	const (
		tool      = "mcp_ses_outbound_send_email"
		selfDraft = `{"to":["alice@example.com"],"subject":"Digest","content_file":"draft.html"}`
		selfClean = `{"to":["alice@example.com"],"subject":"Digest","content_file":"clean.html"}`
		external  = `{"to":["bob@example.com"],"subject":"Digest","content_file":"draft.html"}`
	)
	for _, mode := range []struct {
		name      string
		inputKind string
		approval  string
		selfEmail string // what the self-addressed clean email resolves to
	}{
		{"manual chat", "", store.ConversationApprovalManual, "ap-new"},
		{"auto chat", "", store.ConversationApprovalAuto, "ap-new"},
		{"autonomous chat", "", store.ConversationApprovalAutonomous, agentcore.RecordedSentinel},
		{"autonomous patrol", agent.InputKindChatPatrol, store.ConversationApprovalAutonomous, agentcore.RecordedSentinel},
		{"manual patrol", agent.InputKindChatPatrol, store.ConversationApprovalManual, agentcore.PreApprovedSentinel},
	} {
		for _, pattern := range []string{"content=*CONFIDENTIAL*", "content_file=draft*"} {
			a, _, _, sink := newSelfEmailStager(convID, mode.inputKind, mode.approval, mode.inputKind != "")
			reg := NewSessionApprovalRegistry()
			reg.RegisterForUser(convID, "alice@example.com", tool, SessionApprovalPolicy{Mode: "deny", Pattern: pattern})
			a.sessionRegistry = reg

			for _, args := range []string{selfDraft, external} {
				sink.names = nil
				got, err := a.Stage(tool, "call_denied", args)
				if err != nil || got != agentcore.PreDeniedSentinel {
					t.Errorf("%s: deny %q on %s = (%q, %v), want PreDeniedSentinel", mode.name, pattern, args, got, err)
					continue
				}
				if len(sink.names) != 1 || sink.names[0] != "tool.auto_resolved" {
					t.Errorf("%s: deny %q emitted %v, want one tool.auto_resolved", mode.name, pattern, sink.names)
				}
			}
			// The deny covers only what it names: the clean draft goes the
			// way it would without the policy.
			got, err := a.Stage(tool, "call_clean", selfClean)
			if err != nil || got != mode.selfEmail {
				t.Fatalf("%s: deny %q on the clean draft = (%q, %v), want %q", mode.name, pattern, got, err, mode.selfEmail)
			}
		}
	}
}

// A session approval skips the card, not the checks staging gives every
// email: one with no body (content empty, or a content_file that is empty)
// or one its validator rejects is refused before it can run, and a valid one
// is validated on the body its content_file holds, then runs.
func TestSessionApprove_KeepsTheEmailChecks(t *testing.T) {
	convID := selfEmailWorkspace(t)
	writeConvFile(t, convID, "empty.html", "")
	writeConvFile(t, convID, "digest.html", "<p>Hello {{first_name}}</p>")
	const tool = "mcp_ses_outbound_send_email"
	for _, approval := range []string{store.ConversationApprovalManual, store.ConversationApprovalAuto} {
		newApproved := func() (*approvalStager, *selfEmailStageStore, *validatorLogBroker) {
			a, st, broker, _ := newSelfEmailStager(convID, "", approval, false)
			reg := NewSessionApprovalRegistry()
			reg.RegisterForUser(convID, "alice@example.com", tool, SessionApprovalPolicy{Mode: "approve"})
			a.sessionRegistry = reg
			return a, st, broker
		}

		for _, tc := range []struct{ name, args string }{
			{"empty content", `{"to":["bob@example.com"],"subject":"Hi","content":"  "}`},
			{"no body", `{"to":["bob@example.com"],"subject":"Hi"}`},
			{"empty content_file", `{"to":["bob@example.com"],"subject":"Hi","content_file":"empty.html"}`},
		} {
			a, st, _ := newApproved()
			got, err := a.Stage(tool, "call_"+tc.name, tc.args)
			if err == nil || !strings.Contains(err.Error(), "without an email body") {
				t.Errorf("%s: session-approved %s = (%q, %v), want the empty-body refusal", approval, tc.name, got, err)
			}
			if st.created != nil {
				t.Errorf("%s: %s staged a card", approval, tc.name)
			}
		}

		a, st, _ := newApproved()
		a.BindTurnMCPScope(agent.TurnMCPScope{Broker: rejectingValidatorBroker{}, Catalog: selfEmailCatalog(true)})
		got, err := a.Stage(tool, "call_invalid", `{"to":["bob@example.com"],"subject":"Hi","content_file":"digest.html"}`)
		if err == nil || !strings.Contains(err.Error(), "email validation failed") {
			t.Errorf("%s: session-approved email its validator rejects = (%q, %v), want the validation refusal", approval, got, err)
		}
		if st.created != nil {
			t.Errorf("%s: the rejected email staged a card", approval)
		}

		a, _, broker := newApproved()
		got, err = a.Stage(tool, "call_valid", `{"to":["bob@example.com"],"subject":"Hi","content_file":"digest.html"}`)
		if err != nil || got != agentcore.PreApprovedSentinel {
			t.Fatalf("%s: session-approved valid email = (%q, %v), want PreApprovedSentinel", approval, got, err)
		}
		broker.mu.Lock()
		contents := append([]string(nil), broker.contents...)
		broker.mu.Unlock()
		if len(contents) != 1 || contents[0] != "<p>Hello {{first_name}}</p>" {
			t.Errorf("%s: validator saw %q, want the body digest.html holds", approval, contents)
		}
	}
}
