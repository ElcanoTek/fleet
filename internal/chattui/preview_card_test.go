package chattui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// A preview_email card only shows a draft: the terminal names it a preview and
// never counts it as a pending approval. A send beside it still counts.
func TestPreviewCardIsNotAPendingApproval(t *testing.T) {
	m := newModel(Config{ServerURL: "http://127.0.0.1:0", Email: "e@x.co"})
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
	m = updated.(*model)
	stage := func(id, tool string) {
		m.applyEvent(Event{Name: "tool.approval_required", Data: map[string]any{
			"approval_id": id, "tool": tool, "summary": map[string]any{"to": "a@example.com", "subject": "Hi"},
		}})
	}
	stage("p1", "preview_email")
	if got := strings.Join(m.approvalLines, "\n"); strings.Contains(got, "needs approval") || !strings.Contains(got, "Preview available") {
		t.Fatalf("preview line = %q", got)
	}
	if view := m.render(); strings.Contains(view, "pending") || !strings.Contains(view, "1 preview available") {
		t.Fatalf("status bar counts a preview as pending:\n%s", view)
	}
	stage("s1", "send_email")
	if view := m.render(); !strings.Contains(view, "1 approval pending") {
		t.Fatalf("status bar does not count the send:\n%s", view)
	}
	m.finishApproval(approvalResolvedMsg{tool: "preview_email", status: "rejected"})
	if last := m.history[len(m.history)-1]; strings.Contains(last, "denied") || !strings.Contains(last, "Preview dismissed") {
		t.Fatalf("settled preview = %q", last)
	}
}

func TestConnectorsSummaryLine(t *testing.T) {
	got := approvalSummaryLine("enable_mcp_connectors", map[string]any{
		"labels": []any{"Slack", "HubSpot"}, "access": []any{"mixed", "read_only"}, "scope": "conversation", "reason": "find the owner",
	})
	want := "turn on Slack [read and write], HubSpot [read-only] for this conversation — find the owner"
	if got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}
