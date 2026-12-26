package chattui

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const testWorkspaceDir = "/var/lib/fleet/workspace/012cb6be-5b9d-4b68-bc36-814e7ad6c9f6/"

func htmlEmailArgs() map[string]any {
	return map[string]any{
		"to_emails":          []any{"a@example.com"},
		"subject":            "Weekly report",
		"html_body":          "<html>" + strings.Repeat("<td class=\"x\">cell</td>\n", 200) + "</html>",
		"attachments":        []any{testWorkspaceDir + "out/report.csv"},
		"inline_attachments": []any{map[string]any{"path": testWorkspaceDir + "logo.png", "cid": "logo"}},
	}
}

func TestEmailCardDoesNotFloodTheTerminal(t *testing.T) {
	args := htmlEmailArgs()
	m := newModel(Config{})
	m.applyEvent(Event{Name: "tool.approval_required", Data: map[string]any{
		"approval_id": "a1", "tool": "mcp_ses_outbound_send_email",
		"summary":     map[string]any{"to": "a@example.com", "subject": "Weekly report"},
		"frozen_args": frozenWire(args, true),
	}})
	staged := strings.Join(m.approvalLines, "\n")
	m.showApprovals()
	listed := m.history[len(m.history)-1]
	for name, text := range map[string]string{"staged card": staged, "/approvals": listed} {
		if lines := strings.Count(text, "\n") + 1; lines > 30 {
			t.Errorf("%s takes %d lines", name, lines)
		}
		if len(text) > 2000 {
			t.Errorf("%s is %d bytes", name, len(text))
		}
		for _, bad := range []string{`\u003c`, "<td", "/var/lib/fleet"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s shows %q", name, bad)
			}
		}
		for _, want := range []string{
			"a@example.com", "Weekly report", `"out/report.csv"`, `"logo.png"`,
			fmt.Sprintf("[HTML body, %d chars — preview on web UI]", len(args["html_body"].(string))),
			"/approvals full a1",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q:\n%s", name, want, text)
			}
		}
	}
	// Display only: what executes is what was staged.
	if !reflect.DeepEqual(m.pending[0].executionArgs(), htmlEmailArgs()) {
		t.Error("shortening the card changed the frozen arguments")
	}
}

func TestApprovalsFullPrintsTheCompleteEmail(t *testing.T) {
	m := newModel(Config{})
	m.pending = []pendingApproval{
		withFrozen(pendingApproval{id: "a1", tool: "send_email"}, map[string]any{"html_body": "first"}),
		withFrozen(pendingApproval{id: "a2", tool: "send_email"}, htmlEmailArgs()),
	}
	last := func() string { return m.history[len(m.history)-1] }
	m.runSlash("/approvals full a2")
	if got := last(); strings.Count(got, "<td") != 200 || !strings.Contains(got, testWorkspaceDir+"logo.png") {
		t.Errorf("full review is not complete:\n%.500s", got)
	}
	m.runSlash("/approvals full")
	if got := last(); !strings.Contains(got, "first") {
		t.Errorf("without an id the oldest card prints, got:\n%.500s", got)
	}
	m.runSlash("/approvals full nope")
	if got := last(); !strings.Contains(got, "Unknown approval id") {
		t.Errorf("unknown id: %s", got)
	}
}

func TestEmailCardKeepsTheEnvelopeWhole(t *testing.T) {
	to := strings.Repeat("someone@example.com, ", 30) + "last@example.com"
	text := cardReview(withFrozen(pendingApproval{id: "a", tool: "send_email"}, map[string]any{
		"to": to, "body": strings.Repeat("é", 400) + "BODY_END",
	}))
	if !strings.Contains(text, "last@example.com") {
		t.Error("a long recipient list was cut")
	}
	if strings.Contains(text, "BODY_END") || !strings.Contains(text, strings.Repeat("é", 200)+"… [408 chars in all]") {
		t.Errorf("plain-text body preview:\n%s", text)
	}
}

func TestEmailCardLeavesTelltalePathsVisible(t *testing.T) {
	for in, want := range map[string]string{
		testWorkspaceDir + "a/b.csv":                                     "a/b.csv",
		"/opt/chat/workspace/012cb6be-5b9d-4b68-bc36-814e7ad6c9f6/b.csv": "b.csv",
		testWorkspaceDir + "../other/b.csv":                              "../other/b.csv",
		"/var/lib/fleet/workspace/../b.csv":                              "/var/lib/fleet/workspace/../b.csv",
		"/etc/passwd":                                                    "/etc/passwd",
	} {
		shortened := false
		if got := shortenEmailString("path", in, &shortened); got != want || shortened != (in != want) {
			t.Errorf("%s: got %q (shortened %v), want %q", in, got, shortened, want)
		}
	}
}

// Only email cards are shortened: a hidden tail on any other tool is the thing
// the review exists to show.
func TestOtherCardsStayComplete(t *testing.T) {
	long := strings.Repeat("echo safe; ", 60) + "rm -rf " + testWorkspaceDir
	for _, tool := range []string{"bash", "schedule_task", "mcp_pages_deploy_page"} {
		card := withFrozen(pendingApproval{id: "x", tool: tool}, map[string]any{"html": long})
		if text := cardReview(card); !strings.Contains(text, long) {
			t.Errorf("%s review is not complete:\n%s", tool, text)
		}
	}
	incomplete := pendingApproval{tool: "send_email", frozenPresent: true, frozenArgs: htmlEmailArgs()}
	if !strings.Contains(cardReview(incomplete), "INCOMPLETE") {
		t.Error("an incomplete email snapshot must still say so")
	}
}
