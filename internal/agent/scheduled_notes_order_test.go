package agent

import (
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// The Agent Notes are the same for every scheduled run, so they stay ahead of
// what belongs to one run (docs/PROMPT-CACHE-CONTRACT.md): runs of different
// owners and tasks then share the base prompt AND the notes.
func TestScheduledPrompt_NotesPrecedeRunSections(t *testing.T) {
	notes := []agentcore.Note{{Slug: "limits", Title: "Limits", Body: "Max 5 per minute."}}
	compose := func(run string) string {
		return scheduledSystemPrompt("BASE", notes, run)
	}
	a, b := compose("\n\n## Your user's skills\n\nA"), compose("\n\n## Previous Run\n\nB")
	shared := compose("")
	if !strings.HasPrefix(a, shared) || !strings.HasPrefix(b, shared) {
		t.Fatal("a run's own sections changed the bytes ahead of them")
	}
	if !strings.HasPrefix(shared, "BASE\n\n## Agent Notes") || !strings.Contains(shared, "Max 5 per minute.") {
		t.Fatalf("shared prefix = %q", shared)
	}
	if got := scheduledSystemPrompt("BASE", nil, "\n\nX"); got != "BASE\n\nX" {
		t.Fatalf("without notes the prompt gained bytes: %q", got)
	}
}
