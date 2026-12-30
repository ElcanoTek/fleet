package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
)

type emailSendResultCase struct {
	Name    string `json:"name"`
	Result  string `json:"result"`
	Refused bool   `json:"refused"`
	Status  int    `json:"status"`
	// Open: refused, but the email may have gone out.
	Open bool `json:"open"`
}

// The answers an email sender gives and whether each says the email did not go
// out: one table, read here and by the web (emailSendAnswer.test.ts).
func emailSendResultCases(t *testing.T) []emailSendResultCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "contracts", "email-send-results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []emailSendResultCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 40 {
		t.Fatalf("only %d cases", len(cases))
	}
	return cases
}

func TestEmailSendResultsContract(t *testing.T) {
	t.Parallel()
	for _, tc := range emailSendResultCases(t) {
		if got := emailSendRefused(editTool, tc.Result); got != tc.Refused {
			t.Errorf("%s: refused = %v, want %v (%s)", tc.Name, got, tc.Refused, tc.Result)
		}
		if status := readEmailSendAnswer(tc.Result).status; tc.Refused && status != tc.Status {
			t.Errorf("%s: status = %d, want %d", tc.Name, status, tc.Status)
		}
		if got := emailRefusalOpen(editTool, tc.Result); got != tc.Open {
			t.Errorf("%s: open = %v, want %v", tc.Name, got, tc.Open)
		}
		if emailSendRefused("mcp_http_fetch", tc.Result) {
			t.Errorf("%s: read as an email's although its tool sends none", tc.Name)
		}
	}
}

// Every surface says the same about an approved email, whatever the provider
// answered: the reply to the press, the same card after a reload, the chat-app
// message, and a row stored as a success before fleet read the answer.
func TestApprovedEmail_OutcomeIsTheProvidersAnswer(t *testing.T) {
	for _, tc := range emailSendResultCases(t) {
		if strings.TrimSpace(tc.Result) == "" {
			continue // the fake sender's default answer
		}
		for _, edited := range []bool{false, true} {
			t.Run(tc.Name+map[bool]string{true: ", edited"}[edited], func(t *testing.T) {
				s, st, child := editServer(t, editStagedArgs)
				child.answer = tc.Result
				body := `{"approved":true}`
				if edited {
					body = `{"approved":true,"email_edits":{"subject":"Weekly numbers"}}`
				}
				rec := postNarrowApproval(t, s, body)
				sent, failed, open := !tc.Refused, tc.Refused && !tc.Open, tc.Open
				reads := func(m map[string]any) bool {
					if open {
						_, known := m["is_err"]
						text, _ := m["result_text"].(string)
						return m["execution_unknown"] == true && !known && strings.HasPrefix(text, store.ApprovalOutcomeUnknownPrefix)
					}
					return m["execution_unknown"] == nil && m["is_err"] == failed
				}
				if got := replyOf(t, rec.Body.Bytes()); rec.Code != 200 || got["status"] != "approved" || !reads(got) {
					t.Fatalf("reply = %d %v (sent %v, failed %v, open %v)", rec.Code, got, sent, failed, open)
				}
				// The row says it too: a refusal is an error, which a continued
				// turn is told to fix, and an open answer is neither.
				if got := st.approval.IsErr; got.Valid == open || got.Bool != failed {
					t.Errorf("stored is_err = %v (sent %v, failed %v, open %v)", got, sent, failed, open)
				}
				patrol, chatApp := "ran", "done"
				if failed {
					patrol, chatApp = "failed", "failed"
				}
				if open {
					patrol, chatApp = "outcome unknown", "unknown"
				}
				row := st.approval
				row.ResultText = st.result
				old := row // as a release before stored it: a success, with the answer
				old.ResultText, old.IsErr = tc.Result, sql.NullBool{Valid: true}
				for name, a := range map[string]*store.Approval{"new row": &row, "old row": &old} {
					if got := settledApprovalOutcome(*a); !strings.HasPrefix(got, "approved, "+patrol+"; result") {
						t.Errorf("%s: the patrol's line reads %q, want %q", name, got, patrol)
					}
					if got := s.formatResolvedApprovalCards([]store.Approval{*a}, "c1", false, false)[0]; !reads(got) {
						t.Errorf("%s: a reload reads %v", name, got)
					}
					if key, _ := messengerOutcome(a, s.approvalOutcomeFlags(a)); key != chatApp {
						t.Errorf("%s: the chat-app message reads %q, want %q", name, key, chatApp)
					}
				}
			})
		}
	}
}

// An answer longer than the output limit is cut in the record, so the record
// has to say itself that the email was refused.
func TestApprovedEmail_RefusedWithALongAnswerStaysRefused(t *testing.T) {
	s, st, child := editServer(t, editStagedArgs)
	child.answer = `{"status_code":400,"error":"` + strings.Repeat("no such recipient ", 20_000) + `"}`
	if got := replyOf(t, postNarrowApproval(t, s, `{"approved":true}`).Body.Bytes()); got["is_err"] != true {
		t.Fatalf("reply is_err = %v", got["is_err"])
	}
	if emailSendRefused(editTool, st.result) {
		t.Fatal("the stored answer was not cut, so this proves nothing")
	}
	if got := s.approvalClientState(&st.approval)["is_err"]; got != true {
		t.Errorf("a reload reads is_err %v", got)
	}
}

// An open answer is unknown on the row itself, so it reads the same however
// much of a long one the record keeps.
func TestApprovedEmail_LongOpenAnswerStaysUnknown(t *testing.T) {
	long := strings.Repeat("the queue is full ", 20_000)
	for name, answer := range map[string]string{
		"a 5xx":                  `{"status_code":503,"error":"` + long + `"}`,
		"a 5xx written as text":  `{"status_code":"503 Busy","error":{"message":"` + long + `"}}`,
		"a timeout at the end":   `{"error":"` + long + `timed out"}`,
		"a code and long detail": `{"success":false,"error_code":"ses_outcome_unknown","detail":"` + long + `"}`,
	} {
		for _, body := range []string{`{"approved":true}`, `{"approved":true,"email_edits":{"subject":"Weekly numbers","body":"Hi Alice"}}`} {
			t.Run(name, func(t *testing.T) {
				s, st, child := editServer(t, editStagedArgs)
				child.answer = answer
				if got := replyOf(t, postNarrowApproval(t, s, body).Body.Bytes()); got["execution_unknown"] != true {
					t.Fatalf("reply = %v", got["is_err"])
				}
				row := st.approval
				row.ResultText = st.result
				if len(row.ResultText) >= len(answer) {
					t.Fatal("the stored answer was not cut, so this proves nothing")
				}
				if got := s.approvalClientState(&row); got["execution_unknown"] != true || row.IsErr.Valid {
					t.Errorf("a reload reads is_err %v, unknown %v", got["is_err"], got["execution_unknown"])
				}
				if got := settledApprovalOutcome(row); !strings.HasPrefix(got, "approved, outcome unknown; result") {
					t.Errorf("the patrol's line reads %q", got)
				}
			})
		}
	}
}

// An email that went without asking: its record agrees with its result too.
func TestRecordedEmail_OutcomeIsTheProvidersAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		tool, result string
		want         agentcore.ActionOutcome
	}{
		"accepted":               {editTool, `{"status_code":202}`, agentcore.ActionSucceeded},
		"a status as text":       {editTool, `{"status_code":"400"}`, agentcore.ActionFailed},
		"an error with success":  {editTool, `{"success":true,"error":"boom"}`, agentcore.ActionFailed},
		"a 5xx status as text":   {editTool, `{"status_code":"503"}`, agentcore.ActionOutcomeUnknown},
		"a tool that sends none": {"mcp_pages_deploy_page", `{"status_code":"400"}`, agentcore.ActionSucceeded},
	} {
		t.Run(name, func(t *testing.T) {
			st := &recordStageStore{}
			a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
			if err := a.RecordAction(tc.tool, "call-1", `{}`, ""); err != nil {
				t.Fatal(err)
			}
			a.RecordActionResult(tc.tool, "call-1", `{}`, tc.result, agentcore.ActionSucceeded)
			got := map[agentcore.ActionOutcome][]string{agentcore.ActionSucceeded: st.ran, agentcore.ActionFailed: st.failed, agentcore.ActionOutcomeUnknown: st.unknown}
			for outcome, ids := range got {
				if slices.Equal(ids, []string{"ap-new"}) != (outcome == tc.want) {
					t.Errorf("ran %v, failed %v, unknown %v; want outcome %v", st.ran, st.failed, st.unknown, tc.want)
				}
			}
		})
	}
}

// The patrol's own list of what it did, which the model reads.
func TestPatrolLines_ARefusedEmailDidNotRun(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string]string{
		`{"status_code":202}`:                       "",
		`{"status_code":400,"error":"no such box"}`: "failed",
		`{"status_code":503}`:                       "outcome unknown",
		`{"error":"Read timeout on endpoint URL"}`:  "outcome unknown",
	} {
		card := settledApprovalOutcome(store.Approval{ToolName: editTool, Status: "approved", ResultText: answer, IsErr: sql.NullBool{Valid: true}})
		if w := want; !strings.HasPrefix(card, "approved, "+map[bool]string{true: "ran", false: w}[w == ""]+"; result") {
			t.Errorf("%s: the card's line reads %q", answer, card)
		}
		call := journalActionLines([]store.TurnJournalRow{
			{Kind: store.TurnJournalIntent, CallID: "c1", ToolName: editTool, Content: `{}`},
			{Kind: store.TurnJournalResult, CallID: "c1", Content: answer},
		}, func(string) bool { return true })
		if w := want; len(call) != 1 || !strings.Contains(call[0], "): "+map[bool]string{true: "succeeded", false: w}[w == ""]+"; result") {
			t.Errorf("%s: the call's line reads %q", answer, call)
		}
	}
}
