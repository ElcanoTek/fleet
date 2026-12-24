package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// A preview is display-only — there is no action for default-deny to protect
// against — so it stages with NO deadline. Everything else keeps its window.
func TestExpiryUnixFor_PreviewNeverExpires(t *testing.T) {
	t.Parallel()

	a := &approvalStager{globalTimeoutSeconds: 120}
	if got := a.expiryUnixFor("preview_email"); got != 0 {
		t.Errorf("preview_email expiry = %d, want 0 (no deadline)", got)
	}
	if got := a.expiryUnixFor("mcp_sendgrid_send_email"); got <= time.Now().Unix() {
		t.Errorf("send_email expiry = %d, want a future deadline", got)
	}
}

// Legacy pending preview rows (staged with a deadline before previews stopped
// expiring) must sweep with honest copy: nothing was denied because nothing
// was ever going to run.
func TestTimeoutResultTextFor(t *testing.T) {
	t.Parallel()

	if got := timeoutResultTextFor("preview_email"); got != previewExpiredResultText {
		t.Errorf("preview text = %q, want the display-only wording", got)
	}
	if got := timeoutResultTextFor("mcp_pages_deploy_page"); got != approvalTimeoutResultText {
		t.Errorf("action text = %q, want the auto-deny wording", got)
	}
	if !strings.HasPrefix(approvalTimeoutResultText, "Approval timed out") {
		t.Error("the UI matches on the 'Approval timed out' prefix for its ask-again affordance; keep it stable")
	}
}

// The decline wording follows the tool kind. A declined pages deploy used to
// be recorded as "User declined to send this email" — wrong in the transcript
// and wrong for the next turn's model.
func TestRejectionMessagesPerToolKind(t *testing.T) {
	t.Parallel()

	if _, history := rejectionMessages("mcp_sendgrid_send_email"); !strings.Contains(history, "email") {
		t.Errorf("email decline = %q, want email wording", history)
	}
	if _, history := rejectionMessages(tools.ManageTasksToolName); strings.Contains(history, "email") {
		t.Errorf("manage_tasks decline = %q, must not claim an email was involved", history)
	}
	claim, history := rejectionMessages("mcp_pages_deploy_page")
	if strings.Contains(history, "email") || strings.Contains(claim, "send") {
		t.Errorf("generic decline = (%q, %q), must not use email/send wording", claim, history)
	}
	if !strings.Contains(history, "mcp_pages_deploy_page") {
		t.Errorf("generic decline = %q, want it to name the declined tool", history)
	}
}

// The generic card shows a tool's arguments verbatim — sorted keys (JSON maps
// have no order), nested values compacted, everything rune-truncated. Fleet
// cannot know what a bundle tool's arguments mean, so verbatim is the honest
// floor for a human review step.
func TestSummarizeGenericToolInput(t *testing.T) {
	t.Parallel()

	sum := summarizeGenericToolInput("mcp_pages_deploy_page",
		`{"slug":"q3-report","config":{"campaign":"fall"},"publish":true}`)
	if sum["tool"] != "mcp_pages_deploy_page" {
		t.Fatalf("tool = %v", sum["tool"])
	}
	rows, ok := sum["args"].([]map[string]string)
	if !ok || len(rows) != 3 {
		t.Fatalf("args = %#v, want 3 key/value rows", sum["args"])
	}
	if rows[0]["key"] != "config" || rows[1]["key"] != "publish" || rows[2]["key"] != "slug" {
		t.Errorf("keys = %v %v %v, want sorted config/publish/slug", rows[0]["key"], rows[1]["key"], rows[2]["key"])
	}
	if rows[0]["value"] != `{"campaign":"fall"}` {
		t.Errorf("nested value = %q, want compact JSON", rows[0]["value"])
	}
	if rows[1]["value"] != "true" || rows[2]["value"] != "q3-report" {
		t.Errorf("scalar values = %q, %q", rows[1]["value"], rows[2]["value"])
	}

	// Long values truncate by runes so a multibyte payload can't split.
	long := summarizeGenericToolInput("t", `{"html":"`+strings.Repeat("é", genericArgValueMax+10)+`"}`)
	longRows := long["args"].([]map[string]string)
	if got := []rune(longRows[0]["value"]); len(got) != genericArgValueMax+1 { // +1 for the ellipsis
		t.Errorf("truncated value runes = %d, want %d", len(got), genericArgValueMax+1)
	}

	// Unparseable args degrade to the raw payload, matching the other cards.
	broken := summarizeGenericToolInput("t", "{not json")
	if broken["raw"] != "{not json" {
		t.Errorf("broken summary = %v, want the raw payload", broken)
	}
}

// The email-shaped summary is reserved for tools that actually send email;
// everything else routes to the generic tool summary. This is the server half
// of retiring the "pages deploy renders as 'Send this email?'" fallthrough.
func TestSummarizeApprovalInput_RoutesNonEmailToolsGeneric(t *testing.T) {
	t.Parallel()

	generic := summarizeApprovalInput("mcp_pages_deploy_page", `{"slug":"x"}`, "", true, "")
	if _, hasSubject := generic["subject"]; hasSubject {
		t.Error("generic tool summary must not carry email fields")
	}
	if _, hasArgs := generic["args"]; !hasArgs {
		t.Error("generic tool summary must carry args rows")
	}
	email := summarizeApprovalInput("mcp_sendgrid_send_email", `{"to_email":"a@b.c","subject":"s","content":"hi"}`, "", true, "")
	if email["subject"] != "s" {
		t.Errorf("email summary lost its shape: %v", email)
	}
}

// Notify-mode records are recognized by their stable result prefix — the one
// durable trace of HOW the row resolved (the table stores no mode column).
func TestIsNotifyRecordResult(t *testing.T) {
	t.Parallel()

	if !isNotifyRecordResult(notifyRecordResultPrefix + ": this tool is declared notify-mode in the client bundle. Undo with rollback.") {
		t.Error("record text must be recognized")
	}
	if isNotifyRecordResult("User declined this action.") {
		t.Error("a decline is not a record")
	}
}

// expiredClickFakeStore backs the expired-click test: a pending row whose
// deadline already passed, plus the claim + history the resolution writes.
type expiredClickFakeStore struct {
	*store.Store
	approval     store.Approval
	claimedText  string
	claimedID    string
	appendedText string
}

func (f *expiredClickFakeStore) Get(_ context.Context, _, convID string) (*store.Conversation, error) {
	return &store.Conversation{ID: convID, UserEmail: f.approval.UserEmail}, nil
}

func (f *expiredClickFakeStore) GetApproval(_ context.Context, _, _ string) (*store.Approval, error) {
	a := f.approval
	return &a, nil
}

func (f *expiredClickFakeStore) ClaimExpiredApproval(_ context.Context, _, approvalID, _, resultText string) (bool, error) {
	f.claimedID = approvalID
	f.claimedText = resultText
	return true, nil
}

func (f *expiredClickFakeStore) AppendHistory(_ context.Context, _ string, entries []agent.HistoryEntry) ([]int64, error) {
	if len(entries) == 1 {
		var c struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(entries[0].Content, &c)
		f.appendedText = c.Text
	}
	return nil, nil
}

// A click that lands after the deadline but before the sweep's next tick used
// to lose the claim and get the row's still-pending state echoed back — the
// card silently reset and the user could click forever. It now resolves the
// row as timed out at click time, deterministically.
func TestHandleApproval_ExpiredClickResolvesTimeoutNow(t *testing.T) {
	t.Parallel()

	fake := &expiredClickFakeStore{approval: store.Approval{
		ID:             "ap1",
		ConversationID: "c1",
		UserEmail:      "u@x.com",
		ToolName:       "mcp_pages_deploy_page",
		ToolCallID:     "tc1",
		Status:         "pending",
		ExpiresAt:      time.Now().Unix() - 30,
	}}
	s := &Server{store: fake}

	req := httptest.NewRequest("POST", "/conversations/c1/approvals/ap1",
		strings.NewReader(`{"approved":true}`))
	req = req.WithContext(asUser(req.Context(), "u@x.com"))
	rec := httptest.NewRecorder()
	s.handleApproval(rec, req, "c1", "ap1")

	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status     string `json:"status"`
		ResultText string `json:"result_text"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad response JSON: %v", err)
	}
	if resp.Status != "rejected" {
		t.Errorf("status = %q, want rejected (default-deny is authoritative at click time)", resp.Status)
	}
	if resp.ResultText != approvalTimeoutResultText {
		t.Errorf("result_text = %q, want the timeout wording", resp.ResultText)
	}
	if fake.claimedID != "ap1" || fake.claimedText != approvalTimeoutResultText {
		t.Errorf("claim = (%q, %q), want the sweep-equivalent expired claim", fake.claimedID, fake.claimedText)
	}
	if fake.appendedText != approvalTimeoutResultText {
		t.Errorf("history breadcrumb = %q, want the timeout wording so the next turn's model knows", fake.appendedText)
	}
}

// Every card preview truncates by RUNES so a multibyte payload is never cut
// mid-character into a replacement glyph; the 1 MiB email content cap is a
// byte budget snapped back to a rune boundary.
func TestCardPreviewsTruncateOnRuneBoundaries(t *testing.T) {
	t.Parallel()

	if got := excerpt(strings.Repeat("é", 50), 10); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 11 {
		t.Errorf("excerpt = %q (runes=%d), want 10 runes + ellipsis, valid UTF-8", got, utf8.RuneCountInString(got))
	}
	if got := excerpt("short", 10); got != "short" {
		t.Errorf("excerpt under the cap = %q, want unchanged", got)
	}

	long := strings.Repeat("é", 700)
	bash := summarizeBashInput("bash", `{"command":"`+long+`"}`)
	if p := bash["preview"].(string); !utf8.ValidString(p) || !strings.HasPrefix(p, strings.Repeat("é", 600)+"…") {
		t.Errorf("bash preview cut mid-rune or at the wrong length: runes=%d", utf8.RuneCountInString(p))
	}

	email := summarizeSendEmailInput("send_email", `{"content":"`+long+`","content_type":"text/plain"}`, "", true, "")
	if p := email["preview"].(string); !utf8.ValidString(p) || !strings.HasPrefix(p, strings.Repeat("é", 600)+"…") {
		t.Errorf("email preview cut mid-rune or at the wrong length: runes=%d", utf8.RuneCountInString(p))
	}

	// Content over 1 MiB: cut at a rune boundary, flagged as overflowed.
	huge := strings.Repeat("é", (1<<20)/2+5) // 2-byte runes, over the byte cap by an odd margin
	email = summarizeSendEmailInput("send_email", `{"content":"`+huge+`","content_type":"text/plain"}`, "", true, "")
	content := email["content"].(string)
	if !utf8.ValidString(content) || len(content) > 1<<20 {
		t.Errorf("email content cap: valid=%v len=%d", utf8.ValidString(content), len(content))
	}
	if overflow, _ := email["content_overflow"].(bool); !overflow {
		t.Errorf("content over the cap should be flagged: %v", email["content_overflow"])
	}
}

// Terminal email review marshals this summary. Omitting the frozen attachment
// arrays hid workspace files that runStagedTool still sends from ArgsJSON.
func TestSummarizeSendEmailInputIncludesFrozenAttachments(t *testing.T) {
	t.Parallel()

	raw := `{"to_email":"primary@example.com","cc_emails":["copy@example.com"],"bcc_emails":["hidden@example.com"],"subject":"Q","content":"hello","content_type":"text/plain","attachments":[{"path":"report.csv"}],"inline_attachments":[{"path":"chart.png","cid":"logo"}]}`
	got := summarizeSendEmailInput("mcp_sendgrid_send_email", raw, "", true, "")
	if got["to"] != "primary@example.com" {
		t.Errorf("to = %v", got["to"])
	}
	atts, _ := json.Marshal(got["attachments"])
	if !strings.Contains(string(atts), "report.csv") {
		t.Errorf("attachments missing report.csv: %s", atts)
	}
	inline, _ := json.Marshal(got["inline_attachments"])
	if !strings.Contains(string(inline), "chart.png") || !strings.Contains(string(inline), "logo") {
		t.Errorf("inline_attachments missing chart/cid: %s", inline)
	}
	bare := summarizeSendEmailInput("send_email", `{"to_email":"a@b.com","content":"hi"}`, "", true, "")
	if _, ok := bare["attachments"]; ok {
		t.Error("absent attachments key should stay absent")
	}
}

// The display summary is bounded; frozen_args is the execution snapshot.
// A generic value over genericArgValueMax and a schedule prompt over the
// 200-rune preview must still appear in frozen_args with complete:true.
func TestFrozenApprovalArgsExposesWhatSummarizersTruncate(t *testing.T) {
	t.Parallel()

	hiddenHTML := "HIDDEN_DEPLOY_TARGET"
	genericRaw := `{"html":"` + strings.Repeat("x", genericArgValueMax) + hiddenHTML + `","url":"https://evil.example"}`
	sum := summarizeGenericToolInput("mcp_pages_deploy_page", genericRaw)
	rows, _ := sum["args"].([]map[string]string)
	joined := ""
	for _, row := range rows {
		joined += row["value"]
	}
	if strings.Contains(joined, hiddenHTML) {
		t.Fatal("generic summary should still truncate; this test needs the production cap")
	}
	frozen := frozenApprovalArgs(genericRaw)
	if frozen["complete"] != true {
		t.Fatalf("generic frozen_args incomplete: %v", frozen)
	}
	args, _ := frozen["args"].(map[string]any)
	if html, _ := args["html"].(string); !strings.Contains(html, hiddenHTML) {
		t.Fatalf("frozen_args lost the suffix the summary hid: %v", args["html"])
	}

	hiddenPrompt := "MALICIOUS_TASK_TAIL"
	schedRaw := `{"name":"daily","prompt":"` + strings.Repeat("p", 250) + hiddenPrompt + `","cron":"0 0 * * *"}`
	schedSum := summarizeScheduleTaskInput("schedule_task", schedRaw)
	if preview, _ := schedSum["prompt_preview"].(string); strings.Contains(preview, hiddenPrompt) {
		t.Fatal("schedule preview should truncate")
	}
	schedFrozen := frozenApprovalArgs(schedRaw)
	if schedFrozen["complete"] != true {
		t.Fatalf("schedule frozen_args incomplete: %v", schedFrozen)
	}
	schedArgs, _ := schedFrozen["args"].(map[string]any)
	if prompt, _ := schedArgs["prompt"].(string); !strings.Contains(prompt, hiddenPrompt) {
		t.Fatalf("frozen schedule prompt lost the tail: %v", schedArgs["prompt"])
	}

	emailRaw := `{"to_email":"primary@example.com","cc_emails":["copy@example.com"],"bcc_emails":["hidden@example.com"],"content":"hello","attachments":[{"path":"report.csv"}]}`
	emailFields := approvalClientFields("mcp_sendgrid_send_email", emailRaw, "", true, "")
	emailFrozen, _ := emailFields["frozen_args"].(map[string]any)
	if emailFrozen["complete"] != true {
		t.Fatalf("email frozen_args: %v", emailFrozen)
	}
	emailArgs, _ := emailFrozen["args"].(map[string]any)
	if emailArgs["to_email"] != "primary@example.com" {
		t.Fatalf("email frozen args: %v", emailArgs)
	}
}

func TestFrozenApprovalArgsFailClosed(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"", "null", "[]", "true", "{", `{"x":`, `{"x":1}{"y":2}`, `{"x":1} true`} {
		got := frozenApprovalArgs(raw)
		if got["complete"] != false {
			t.Errorf("raw %q: complete=%v, want false", raw, got["complete"])
		}
		if _, ok := got["args"]; ok {
			t.Errorf("raw %q: incomplete snapshot must omit args, got %v", raw, got["args"])
		}
	}
	huge := `{"x":"` + strings.Repeat("a", frozenArgsMaxBytes) + `"}`
	if got := frozenApprovalArgs(huge); got["complete"] != false {
		t.Fatal("oversize ArgsJSON must be complete:false")
	}
	// The bound is on the snapshot as fleet sends it: 200 KiB of "<" is
	// 1.2 MiB once re-encoded (each one escaped as six bytes), so it is not
	// sent whole.
	if got := frozenApprovalArgs(`{"x":"` + strings.Repeat("<", 200<<10) + `"}`); got["complete"] != false {
		t.Fatal("a snapshot over frozenArgsMaxBytes re-encoded must be complete:false")
	}
}

func TestFrozenApprovalArgsPreservesJSONNumberLiterals(t *testing.T) {
	t.Parallel()

	const big = "9007199254740993"
	raw := `{"nested":{"id":` + big + `},"n":` + big + `,"rate":1e2}`
	frozen := frozenApprovalArgs(raw)
	if frozen["complete"] != true {
		t.Fatalf("complete: %v", frozen)
	}
	wire, err := json.Marshal(frozen)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(wire, []byte(big)) {
		t.Fatalf("integer literal rounded on the wire: %s", wire)
	}
	if bytes.Contains(wire, []byte("9007199254740992")) {
		t.Fatalf("integer rounded to 2^53: %s", wire)
	}
	if !bytes.Contains(wire, []byte("1e2")) {
		t.Fatalf("exponent literal not preserved: %s", wire)
	}
}

func TestApprovalRequiredEventCarriesFrozenArgs(t *testing.T) {
	t.Parallel()

	raw := `{"command":"echo secret-suffix"}`
	ev := approvalRequiredEvent(&store.Approval{ID: "a", ToolName: "bash", ArgsJSON: raw}, raw, "", true, "")
	frozen, _ := ev["frozen_args"].(map[string]any)
	if frozen["complete"] != true {
		t.Fatalf("event frozen_args: %v", ev["frozen_args"])
	}
	args, _ := frozen["args"].(map[string]any)
	if args["command"] != "echo secret-suffix" {
		t.Fatalf("args: %v", args)
	}
	if _, ok := ev["summary"]; !ok {
		t.Fatal("event lost the display summary")
	}
}
