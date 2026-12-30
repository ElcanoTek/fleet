package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/piiredact"
	"github.com/ElcanoTek/fleet/internal/store"
)

// These tests cover editing an email on its approval card
// (approval_email_edit.go, docs/APPROVAL-EMAIL-EDIT.md, ADR-0135).

const (
	editTool       = "mcp_ses_outbound_send_email"
	editStagedArgs = `{"to_email":"alcie@client.example","cc_emails":["ops@client.example"],"subject":"Wekly numbers","content":"Hi Alice,\n\nSee you Monday.","from_email":"reports@fleet.example","reply_to":"team@fleet.example","n":9007199254740993}`
)

// editStore is privateStore plus the claim that writes an edit.
type editStore struct {
	privateStore
	editClaims int
}

func (e *editStore) ClaimApprovalEmailEdited(_ context.Context, _, _, text, record string, private *bool) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.approval.Status != "pending" {
		return false, nil
	}
	e.editClaims++
	e.approval.Status, e.approval.ResultText, e.approval.EmailEditJSON, e.approval.PrivateChoice = "approved", text, record, private
	return true, nil
}

func (e *editStore) ClaimExpiredApproval(_ context.Context, _, _, status, text string) (bool, error) {
	return e.ClaimApproval(context.Background(), "", "", status, text)
}

func (e *editStore) Get(_ context.Context, user, convID string) (*store.Conversation, error) {
	return &store.Conversation{ID: convID, UserEmail: user}, nil
}

func (e *editStore) AppendHistory(context.Context, string, []agent.HistoryEntry) ([]int64, error) {
	return nil, nil
}

// editChild is the credential-owning side: it records the send and answers
// validate_email_content with verdict ("" = no such answer).
type editChild struct {
	narrowChild
	verdict   string
	validated []map[string]any
}

func (c *editChild) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	if tool == "validate_email_content" {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.validated = append(c.validated, args)
		return c.verdict, false, nil
	}
	return c.narrowChild.CallMCP(ctx, server, tool, args)
}

func editRow(tool, args string) store.Approval {
	return store.Approval{ID: "ap1", ConversationID: "c1", UserEmail: "u@example.com", ToolName: tool, ArgsJSON: args, Status: "pending"}
}

var editSchema = map[string]any{"properties": map[string]any{
	"to_email":   map[string]any{"type": "string"},
	"cc_emails":  map[string]any{"anyOf": []any{map[string]any{"type": "array"}, map[string]any{"type": "null"}}},
	"bcc_emails": map[string]any{"anyOf": []any{map[string]any{"type": "array"}, map[string]any{"type": "null"}}},
	"priority":   map[string]any{"enum": []any{"high", "low"}},
}}

func editServer(t *testing.T, args string) (*Server, *editStore, *editChild) {
	t.Helper()
	st := &editStore{privateStore: privateStore{narrowStore: narrowStore{approval: editRow(editTool, args)}}}
	child := &editChild{verdict: `{"valid":true}`}
	s := narrowServer(t, st, child)
	s.sessionApprovals = NewSessionApprovalRegistry()
	s.agent.(*approvalEngine).catalog = []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email", InputSchema: editSchema}},
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "validate_email_content"}},
	}
	return s, st, child
}

func replyOf(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var reply map[string]any
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("reply %s: %v", raw, err)
	}
	return reply
}

// The person fixes the address, adds a Cc, rewrites the subject and the body:
// the sender gets exactly that, and everything else as staged. The staged call
// stays on the row beside the edit, and the model's note says what changed.
func TestEmailEdit_SendsExactlyWhatThePersonWrote(t *testing.T) {
	s, st, child := editServer(t, editStagedArgs)
	rec := postNarrowApproval(t, s, `{"approved":true,"scope":"once","private":true,"email_edits":{
		"to":"Alice <alice@client.example>; bob@client.example","cc":"ops@client.example, lead@client.example",
		"subject":"Weekly numbers","body":"Hi Alice,\n\nSee you Tuesday."}}`)
	if rec.Code != 200 {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body.String())
	}
	want := map[string]any{
		"to_email": "Alice <alice@client.example>, bob@client.example", "cc_emails": []any{"ops@client.example", "lead@client.example"},
		"subject": "Weekly numbers", "content": "Hi Alice,\n\nSee you Tuesday.",
		"from_email": "reports@fleet.example", "reply_to": "team@fleet.example", "n": json.Number("9007199254740993"),
	}
	if !reflect.DeepEqual(child.args, want) {
		t.Fatalf("the sender got %#v\nwant %#v", child.args, want)
	}
	if st.editClaims != 1 || st.wholeClaims != 0 || st.approval.ArgsJSON != editStagedArgs {
		t.Fatalf("claims edit %d whole %d, args_json %s: want one edit claim and the staged call kept", st.editClaims, st.wholeClaims, st.approval.ArgsJSON)
	}
	if st.approval.PrivateChoice == nil || !*st.approval.PrivateChoice || child.meta[mcp.PrivateEmailsMetaKey] != true {
		t.Fatalf("the Private choice was lost: row %v meta %v", st.approval.PrivateChoice, child.meta)
	}
	reply := replyOf(t, rec.Body.Bytes())
	edit, _ := reply["email_edit"].(map[string]any)
	if reply["email_edit_applied"] != true || edit["subject"] != "Weekly numbers" || edit["bcc"] != nil {
		t.Fatalf("reply = %v", reply)
	}
	for _, part := range []string{"changed: To, Cc, subject, body", `to "Alice <alice@client.example>", "bob@client.example"; Cc "ops@client.example", "lead@client.example", subject "Weekly numbers"`, "do not send it again"} {
		if !strings.Contains(st.result, part) {
			t.Errorf("the model's note lacks %q: %s", part, st.result)
		}
	}
	if !strings.HasPrefix(st.result, `{"success":true}`) || strings.Contains(st.result, "Tuesday") {
		t.Errorf("result = %q, want the tool's text, then the note without the body", st.result)
	}
}

// Fields sent back as they were staged are no edit: the plain claim and the
// staged arguments, with nothing recorded.
func TestEmailEdit_NothingChangedIsAnOrdinaryApproval(t *testing.T) {
	s, st, child := editServer(t, editStagedArgs)
	rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"to":" alcie@client.example\n","cc":"ops@client.example","bcc":"","subject":"Wekly numbers ","body":"Hi Alice,\r\n\r\nSee you Monday."}}`)
	if rec.Code != 200 || st.wholeClaims != 1 || st.editClaims != 0 || st.approval.EmailEditJSON != "" {
		t.Fatalf("POST = %d %s; claims whole %d edit %d", rec.Code, rec.Body.String(), st.wholeClaims, st.editClaims)
	}
	reply := replyOf(t, rec.Body.Bytes())
	if child.args["to_email"] != "alcie@client.example" || reply["email_edit"] != nil || reply["email_edit_applied"] != true {
		t.Fatalf("args %v reply %v", child.args, reply)
	}
}

// Each refusal leaves the card pending, calls nothing and says what is wrong.
func TestEmailEdit_RefusedBeforeAnythingIsClaimed(t *testing.T) {
	edits := func(fields string) string { return `{"approved":true,"scope":"once","email_edits":{` + fields + `}}` }
	many := strings.TrimSuffix(strings.Repeat("a@b.example,", maxEditedRecipients+1), ",")
	cases := []struct{ name, body, want string }{
		{"with a decline", `{"approved":false,"email_edits":{"subject":"x"}}`, "goes with an approval"},
		{"for the whole chat", `{"approved":true,"scope":"session","email_edits":{"subject":"x"}}`, "for this send only"},
		{"for a pattern", `{"approved":true,"scope":"pattern","pattern":"subject=*","email_edits":{"subject":"x"}}`, "for this send only"},
		{"null", `{"approved":true,"email_edits":null}`, "email_edits is null"},
		{"a null field", edits(`"subject":null`), "must be text"},
		{"an attachment", edits(`"attachments":"/etc/hosts"`), "only to, cc, bcc, subject and body"},
		{"the sender", edits(`"from_email":"x@y.example"`), "only to, cc, bcc, subject and body"},
		{"no recipient", edits(`"to":"  "`), "no recipient"},
		{"not an address", edits(`"to":"alice"`), `"alice" is not an email address`},
		{"an address without a domain ending", edits(`"cc":"alice@client"`), "is not an email address"},
		{"two addresses in one", edits(`"to":"a@b.example c@d.example"`), "is not an email address"},
		{"an address in a comment", edits(`"to":"a@b.example (c@d.example)"`), "is not an email address"},
		{"a hidden character", edits(`"to":"a\u200b@b.example"`), "is not an email address"},
		{"a comma in a name", edits(`"to":"\"Doe, Jane\" <jane@b.example>"`), "remove the comma"},
		{"too many", edits(`"bcc":"` + many + `"`), "at most 100"},
		{"an empty subject", edits(`"subject":" "`), "the subject is empty"},
		{"a second header line", edits(`"subject":"x\r\nBcc: z@z.example"`), "line break"},
		{"a long subject", edits(`"subject":"` + strings.Repeat("x", 999) + `"`), "longer than 998"},
		{"an empty body", edits(`"body":"\n "`), "the body is empty"},
		{"a control character", edits(`"body":"a\u0000b"`), "control character"},
		{"a large body", edits(`"body":"` + strings.Repeat("x", maxEditedEmailBody+1) + `"`), "longer than 1 MiB"},
		{"a tag in a plain body", edits(`"body":"<b>hi</b>"`), "cannot contain HTML tags"},
		{"a placeholder", edits(`"body":"total ${tool:x}"`), "placeholder"},
		{"a recipient this chat declines", edits(`"to":"rival@blocked.example"`), "you chose to decline"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, st, child := editServer(t, editStagedArgs)
			s.sessionApprovals.RegisterForUser("c1", "u@example.com", editTool, SessionApprovalPolicy{Pattern: "to_email=*@blocked.example", Mode: "deny"})
			rec := postNarrowApproval(t, s, tc.body)
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("POST = %d %q, want 400 with %q", rec.Code, clipClientValue(rec.Body.String()), tc.want)
			}
			if st.approval.Status != "pending" || child.tool != "" || len(child.validated) != 0 {
				t.Fatalf("status %q, sent %q, validated %d: want the card pending and nothing called", st.approval.Status, child.tool, len(child.validated))
			}
		})
	}
}

// The bundle's validator reads the edited email, and its refusal reaches the
// person with the card still pending.
func TestEmailEdit_TheValidatorSeesTheEditedEmailBeforeTheClaim(t *testing.T) {
	s, st, child := editServer(t, editStagedArgs)
	child.verdict = `{"valid":false,"errors":["Unresolved token {{name}}"]}`
	rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"body":"Hi {{name}}"}}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Unresolved token {{name}}") {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body.String())
	}
	if want := []map[string]any{{"content": "Hi {{name}}", "subject": "Wekly numbers"}}; !reflect.DeepEqual(child.validated, want) {
		t.Fatalf("validated %v, want %v", child.validated, want)
	}
	if st.approval.Status != "pending" || child.tool != "" {
		t.Fatalf("status %q, sent %q: want nothing claimed or sent", st.approval.Status, child.tool)
	}
	// The same card, corrected, then sends.
	child.verdict = `{"valid":true}`
	if rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"body":"Hi Alice"}}`); rec.Code != 200 || child.args["content"] != "Hi Alice" {
		t.Fatalf("corrected POST = %d %s, args %v", rec.Code, rec.Body.String(), child.args)
	}
}

// A card that expired, or that someone settled first, sends nothing of the
// edit, and the answer says so. A repeat of the request that won says the
// opposite.
func TestEmailEdit_AnswerSaysWhetherTheEditWasSent(t *testing.T) {
	const body = `{"approved":true,"email_edits":{"subject":"Mine"}}`
	t.Run("expired", func(t *testing.T) {
		s, st, child := editServer(t, editStagedArgs)
		st.approval.ExpiresAt = time.Now().Add(-time.Minute).Unix()
		reply := replyOf(t, postNarrowApproval(t, s, body).Body.Bytes())
		if reply["status"] != "rejected" || reply["email_edit_applied"] != false || child.tool != "" {
			t.Fatalf("reply %v, sent %q", reply, child.tool)
		}
	})
	t.Run("sent as staged elsewhere", func(t *testing.T) {
		s, _, child := editServer(t, editStagedArgs)
		postNarrowApproval(t, s, `{"approved":true}`)
		child.tool = ""
		reply := replyOf(t, postNarrowApproval(t, s, body).Body.Bytes())
		if reply["status"] != "approved" || reply["email_edit_applied"] != false || child.tool != "" {
			t.Fatalf("reply %v, sent %q", reply, child.tool)
		}
	})
	t.Run("the same request again", func(t *testing.T) {
		s, _, child := editServer(t, editStagedArgs)
		postNarrowApproval(t, s, body)
		child.tool = ""
		reply := replyOf(t, postNarrowApproval(t, s, body).Body.Bytes())
		if reply["email_edit_applied"] != true || child.tool != "" {
			t.Fatalf("reply %v, sent again %q", reply, child.tool)
		}
	})
}

// Execution re-checks the record against the staged call and sends nothing
// when they disagree: never the staged email in place of the edited one.
func TestEmailEdit_ARecordThatDoesNotMatchSendsNothing(t *testing.T) {
	record := func(args string) string {
		return fmt.Sprintf(`{"staged_sha256":%q,"args":%s}`, emailArgsDigest(editStagedArgs), args)
	}
	cases := []struct{ name, args, record, want string }{
		{"another staged call", strings.Replace(editStagedArgs, "alcie", "mallory", 1), record(`{"subject":"x"}`), "does not match the staged email"},
		{"unreadable", editStagedArgs, `{`, "could not be read"},
		{"a field that is not editable", editStagedArgs, record(`{"from_email":"x@y.example"}`), "could not be read"},
		{"nothing", editStagedArgs, record(`{}`), "could not be read"},
		{"no recipient", editStagedArgs, record(`{"to_email":null}`), "removes a required field"},
		{"a list where the call has text", editStagedArgs, record(`{"to_email":["a@b.example"]}`), "wrong shape"},
		{"text where the call has a list", editStagedArgs, record(`{"cc_emails":"a@b.example"}`), "wrong shape"},
		{"a bad address", editStagedArgs, record(`{"to_email":"nobody"}`), "not valid"},
		{"a body of another format", editStagedArgs, record(`{"content":"<table></table>"}`), "not valid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, child := editServer(t, tc.args)
			row := editRow(editTool, tc.args)
			row.Status, row.EmailEditJSON = "approved", tc.record
			_, err := s.runStagedTool(context.Background(), &row)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was sent") {
				t.Fatalf("err = %v, want %q and nothing sent", err, tc.want)
			}
			if child.tool != "" {
				t.Fatalf("%s was called with %v", child.tool, child.args)
			}
		})
	}
}

func editable(t *testing.T, tool, args string, catalog []mcp.ServerTool) map[string]any {
	t.Helper()
	row := editRow(tool, args)
	out, _ := withApprovalEmailEditable(map[string]any{}, &row, catalog)["email_editable"].(map[string]any)
	return out
}

// What a card offers: the fields the call has, a Cc or Bcc where the tool
// declares one, and the body only while a person can edit it as text.
func TestEmailEdit_WhatACardOffers(t *testing.T) {
	catalog := []mcp.ServerTool{{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email", InputSchema: editSchema}}}
	mail := func(content string) string {
		b, _ := json.Marshal(map[string]any{"to_email": "a@b.example, c@d.example", "subject": "s", "content": content})
		return string(b)
	}
	cases := []struct {
		name, tool, args string
		catalog          []mcp.ServerTool
		fields           []string
		format, locked   any
	}{
		{"plain", editTool, mail("Hi **Bob**,\n\n1 < 2"), catalog, []string{"to", "cc", "bcc", "subject", "body"}, "plain", nil},
		{"no schema: nothing can be added", editTool, mail("Hi"), nil, []string{"to", "subject", "body"}, "plain", nil},
		{"simple HTML", editTool, mail(`<p>Hi <a href="https://x.example">Bob</a></p>`), nil, []string{"to", "subject", "body"}, "html", nil},
		{"HTML with a layout", editTool, mail(`<table><tr><td>Hi</td></tr></table>`), nil, []string{"to", "subject"}, nil, "formatted"},
		{"HTML with styles", editTool, mail(`<p style="color:red">Hi</p>`), nil, []string{"to", "subject"}, nil, "formatted"},
		{"longer than the card shows", editTool, mail(strings.Repeat("x", 1<<20)), nil, []string{"to", "subject"}, nil, "large"},
		{"a template", "mcp_ses_outbound_send_template_email", `{"to_email":"a@b.example","template_id":"t1"}`, catalog, []string{"to"}, nil, "absent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := editable(t, tc.tool, tc.args, tc.catalog)
			if !reflect.DeepEqual(got["fields"], tc.fields) || got["body_format"] != tc.format || got["body_locked"] != tc.locked {
				t.Fatalf("email_editable = %v, want fields %v format %v locked %v", got, tc.fields, tc.format, tc.locked)
			}
		})
	}
	if got := editable(t, editTool, mail("Hi"), nil)["to"]; !reflect.DeepEqual(got, []string{"a@b.example", "c@d.example"}) {
		t.Fatalf("to = %v", got)
	}
}

// Cards that offer no Edit at all, and refuse one that is sent anyway.
func TestEmailEdit_CardsThatOfferNone(t *testing.T) {
	const plain = `{"to_email":"a@b.example","subject":"s","content":"c"}`
	hook := func(t *testing.T) {
		t.Cleanup(func() { agentcore.ConfigureLifecycleHooks(nil) })
		agentcore.ConfigureLifecycleHooks([]agentcore.LifecycleHook{{ID: "h", Event: agentcore.HookPreToolUse, Matcher: "mcp_ses_*", Command: "true"}})
	}
	describer := func(t *testing.T) {
		t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
		agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
			CriticalToolSuffixes:       []string{"send_email"},
			ParallelSafeTools:          []string{"mcp_ses_outbound_describe_email"},
			CriticalToolCardDescribers: map[string]string{"send_email": "describe_email"},
		})
	}
	cases := []struct {
		name, tool, args string
		setup            func(*testing.T)
	}{
		{"a preview", "preview_email", plain, nil},
		{"another tool", "mcp_ix_deploy_page", plain, nil},
		{"a field given twice", editTool, `{"to_email":"a@b.example","to_email":"c@d.example","subject":"s","content":"c"}`, nil},
		{"a field spelled two ways", editTool, `{"to_email":"a@b.example","Subject":"x","subject":"s","content":"c"}`, nil},
		{"a policy hook reads the arguments", editTool, plain, hook},
		{"a describer drew the card", editTool, plain, describer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t)
			}
			if got := editable(t, tc.tool, tc.args, nil); got != nil {
				t.Fatalf("email_editable = %v, want none", got)
			}
			s, st, child := editServer(t, tc.args)
			st.approval.ToolName = tc.tool
			rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"subject":"x"}}`)
			if rec.Code != 400 || st.approval.Status != "pending" || child.tool != "" {
				t.Fatalf("POST = %d %s, status %q, called %q", rec.Code, rec.Body.String(), st.approval.Status, child.tool)
			}
		})
	}
}

// A template email changes only the fields its call has; the template and its
// data stay as staged. Emptying Cc removes it.
func TestEmailEdit_ATemplateEmailKeepsItsTemplate(t *testing.T) {
	const args = `{"to_email":["a@b.example"],"cc_emails":["x@y.example"],"template_id":"t1","data":{"n":1}}`
	s, st, child := editServer(t, args)
	st.approval.ToolName = "mcp_ses_outbound_send_template_email"
	s.agent.(*approvalEngine).catalog = []mcp.ServerTool{{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_template_email"}}}
	if rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"body":"mine"}}`); rec.Code != 400 {
		t.Fatalf("a body the call has not: %d %s", rec.Code, rec.Body.String())
	}
	rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"to":"c@d.example","cc":""}}`)
	want := map[string]any{"to_email": []any{"c@d.example"}, "template_id": "t1", "data": map[string]any{"n": json.Number("1")}}
	if rec.Code != 200 || !reflect.DeepEqual(child.args, want) {
		t.Fatalf("POST = %d %s; sent %#v, want %#v", rec.Code, rec.Body.String(), child.args, want)
	}
}

// A body keeps its own line breaks.
func TestEmailEdit_ABodyKeepsItsLineBreaks(t *testing.T) {
	s, _, child := editServer(t, `{"to_email":"a@b.example","subject":"s","content":"one\r\ntwo"}`)
	if rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"body":"one\nthree"}}`); rec.Code != 200 || child.args["content"] != "one\r\nthree" {
		t.Fatalf("POST = %d %s, content %q", rec.Code, rec.Body.String(), child.args["content"])
	}
}

// An edited email is its own card's: the group route takes no edit.
func TestEmailEdit_AGroupDecisionTakesNone(t *testing.T) {
	var req approvalGroupRequest
	dec := json.NewDecoder(strings.NewReader(`{"approve":["ap1"],"email_edits":{"ap1":{"subject":"x"}}}`))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err == nil {
		t.Fatal("the group decision accepted email_edits")
	}
}

// The note fits the room fleet's lines have at the smallest output limit, says
// how many recipients it leaves out, and gives way to a stop line.
func TestEmailEdit_TheNoteStaysWithinItsRoom(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	to := make([]string, 0, 60)
	for i := range 60 {
		to = append(to, fmt.Sprintf("person%02d@client.example", i))
	}
	s, _, _ := editServer(t, editStagedArgs)
	row := editRow(editTool, editStagedArgs)
	var fields emailEditsField
	raw, _ := json.Marshal(map[string]string{"to": strings.Join(to, ","), "cc": "a@b.example", "bcc": "c@d.example", "subject": strings.Repeat("é", 400), "body": "new"})
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	edit, err := s.editedEmail(&row, approvalRequest{Approved: true, EmailEdits: fields})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(edit)
	row.EmailEditJSON = string(b)

	note := approvalEmailEditNote(context.Background(), &row)
	if len(note) > agentcore.ApprovalTrailerRoom() || !strings.Contains(note, `"person00@client.example"`) || !strings.Contains(note, " more, subject ") {
		t.Fatalf("note (%d bytes, room %d) = %s", len(note), agentcore.ApprovalTrailerRoom(), note)
	}
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{CriticalToolSuffixes: []string{"send_email"}, CriticalToolStop: []string{"send_email"}})
	note = approvalEmailEditNote(context.Background(), &row)
	if len(note)+approvalStopTrailerReserve(editTool) > agentcore.ApprovalTrailerRoom() || !strings.Contains(note, "changed: To, Cc, Bcc, subject, body") {
		t.Fatalf("stoppable note (%d bytes) = %s", len(note), note)
	}
	if text := store.ApprovalRecoveryText("", row.EmailEditJSON, true); len(text) > agentcore.MinMaxToolOutputBytes || !strings.Contains(text, "The person edited this email") || strings.Contains(text, "person00") {
		t.Fatalf("restart breadcrumb (%d bytes) = %s", len(text), text)
	}
}

// Output rules that would alter the addresses keep them out of the note, which
// then names the changed fields only.
func TestEmailEdit_TheNoteKeepsToTheOutputRules(t *testing.T) {
	t.Cleanup(func() { agentcore.SetPIIRedactor(nil) })
	agentcore.SetPIIRedactor(piiredact.New(piiredact.ModeRedact))
	s, st, _ := editServer(t, editStagedArgs)
	if rec := postNarrowApproval(t, s, `{"approved":true,"email_edits":{"to":"alice@client.example"}}`); rec.Code != 200 {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(st.result, "changed: To)") || strings.Contains(st.result, "alice@") {
		t.Fatalf("result = %s", st.result)
	}
}

// A patrol's record of settled actions replaces the history, so it must give
// the email that was approved, not the staged one.
func TestEmailEdit_ThePatrolRecordReadsTheEditedEmail(t *testing.T) {
	row := editRow(editTool, editStagedArgs)
	row.Status = "approved"
	row.EmailEditJSON = fmt.Sprintf(`{"staged_sha256":%q,"args":{"to_email":"alice@client.example"}}`, emailArgsDigest(editStagedArgs))
	line := strings.Join(settledApprovalLines([]store.Approval{row}), "\n")
	if !strings.Contains(line, "to_email=alice@client.") || strings.Contains(line, "alcie") || !strings.Contains(line, "edited it before approving") {
		t.Fatalf("line = %s", line)
	}
	row.EmailEditJSON = `{`
	if line := settledApprovalLines([]store.Approval{row})[0]; strings.Contains(line, "alcie") {
		t.Fatalf("an unreadable edit shows the staged email: %s", line)
	}
}
