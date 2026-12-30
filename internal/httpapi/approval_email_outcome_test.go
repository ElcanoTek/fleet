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
				if got := replyOf(t, rec.Body.Bytes()); rec.Code != 200 || got["status"] != "approved" || got["is_err"] != tc.Refused {
					t.Fatalf("reply = %d %v, want is_err %v", rec.Code, got, tc.Refused)
				}
				// A refusal is an error in the record and the model's history
				// too, but for one that leaves open whether the email went out.
				// The first would tell a continued turn to try again.
				stored := st.approval.IsErr.Bool
				if want := tc.Refused && !tc.Open; stored != want {
					t.Errorf("stored is_err = %v, want %v", stored, want)
				}
				resume := store.ApprovalResumeInputText([]store.ApprovalResumeItem{{ID: "ap-1", ToolName: editTool, Outcome: store.ApprovalResumeOutcomeApproved, IsErr: stored}})
				if got := strings.Contains(resume, "and retry or recover"); got != (tc.Refused && !tc.Open) {
					t.Errorf("the continued turn is told %q", resume)
				}
				patrol := map[bool]string{true: "outcome unknown", false: "failed"}[tc.Open]
				if !tc.Refused {
					patrol = "ran"
				}
				row := st.approval
				row.ResultText = st.result
				old := row
				old.IsErr = sql.NullBool{Valid: true}
				for name, a := range map[string]*store.Approval{"new row": &row, "old row": &old} {
					// An old row of a refusal that is not open has no error flag,
					// and reads the same.
					if got := settledApprovalOutcome(*a); !strings.HasPrefix(got, "approved, "+patrol+"; result") {
						t.Errorf("%s: the patrol's line reads %q, want %q", name, got, patrol)
					}
					if got := s.formatResolvedApprovalCards([]store.Approval{*a}, "c1", false, false)[0]["is_err"]; got != tc.Refused {
						t.Errorf("%s: a reload reads is_err %v, want %v", name, got, tc.Refused)
					}
					want := map[bool]string{true: "failed", false: "done"}[tc.Refused]
					if key, _ := messengerOutcome(a, s.approvalOutcomeFlags(a)); key != want {
						t.Errorf("%s: the chat-app message reads %q, want %q", name, key, want)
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

// A refusal that leaves open whether the email went out is not stored as an
// error, so its answer must stay readable however long it is.
func TestApprovedEmail_LongOpenRefusalStaysReadable(t *testing.T) {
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
				if got := replyOf(t, postNarrowApproval(t, s, body).Body.Bytes()); got["is_err"] != true {
					t.Fatalf("reply is_err = %v", got["is_err"])
				}
				if st.approval.IsErr.Bool {
					t.Error("stored as an error, which tells a continued turn to try again")
				}
				row := st.approval
				row.ResultText = st.result
				if got := s.approvalClientState(&row)["is_err"]; got != true {
					t.Errorf("a reload reads is_err %v", got)
				}
				if got := settledApprovalOutcome(row); !strings.HasPrefix(got, "approved, outcome unknown; result") {
					t.Errorf("the patrol's line reads %q", got)
				}
				if len(st.result) > 2000 {
					t.Errorf("stored %d bytes", len(st.result))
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
