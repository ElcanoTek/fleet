package agentcore

import (
	"errors"
	"os"
	"strings"
	"testing"
)

type stubMemoryProposer struct{ err error }

func (s stubMemoryProposer) Propose(_, _ string) (string, error) { return "mem-1", s.err }

type stubNoteProposer struct{ err error }

func (s stubNoteProposer) Propose(_, _, _, _ string) (string, error) { return "note-1", s.err }

type failingStageSink struct{}

func (failingStageSink) Stage(_, _, _ string) (string, error) { return "", errors.New("down") }
func (failingStageSink) StageSuggestion(_ string) (string, string, error) {
	return "", "", errors.New("down")
}

// Each staging gate's success text is recognized by IsStagedResult, and its
// failure texts are not: the chat escalation signals read the first as a card
// shown to the user and the second as a failed call. Driving the real gates
// keeps the prefixes and the texts from drifting apart.
func TestIsStagedResult_MatchesTheGatesOwnText(t *testing.T) {
	t.Parallel()

	staged := newOrchestrationState(nil)
	staged.setMemoryProposer(stubMemoryProposer{})
	staged.setNoteProposer(stubNoteProposer{})
	staged.setSkillProposer(&fakeSkillProposer{id: "skill-1"})
	staged.setApprovalSink(&stubApprovalSink{returnID: "preview-1"})

	failed := newOrchestrationState(nil)
	failed.setMemoryProposer(stubMemoryProposer{err: errors.New("down")})
	failed.setNoteProposer(stubNoteProposer{err: errors.New("down")})
	failed.setApprovalSink(failingStageSink{})

	skipped := newOrchestrationState(nil)
	skipped.setMemoryProposer(stubMemoryProposer{err: MemoryProposalSkippedError("already saved.")})

	unwired := newOrchestrationState(nil)

	type gate func(o *orchestrationState) (bool, string)
	memory := func(o *orchestrationState) (bool, string) {
		return o.checkMemoryProposal("propose_memory", "c1", `{"content":"x","kind":"project"}`)
	}
	note := func(o *orchestrationState) (bool, string) {
		return o.checkNoteProposal("propose_note", "c1", `{"slug":"s","title":"t","body":"b","reason":"r"}`)
	}
	skill := func(o *orchestrationState) (bool, string) {
		return o.checkSkillProposal("propose_skill", "c1", `{"name":"n","description":"d","body":"b","reason":"r"}`)
	}
	preview := func(o *orchestrationState) (bool, string) {
		return o.checkPreviewEmailSafety(toolNamePreviewEmail, "call-1", `{"to":["a@example.com"],"subject":"s","body":"b"}`)
	}
	badMemory := func(o *orchestrationState) (bool, string) {
		return o.checkMemoryProposal("propose_memory", "c1", `{`)
	}

	for _, tc := range []struct {
		name   string
		o      *orchestrationState
		g      gate
		staged bool
	}{
		{"memory proposed", staged, memory, true},
		{"memory not needed", skipped, memory, true},
		{"note proposed", staged, note, true},
		{"skill proposed", staged, skill, true},
		{"preview displayed", staged, preview, true},
		{"memory stage failed", failed, memory, false},
		{"memory invalid arguments", staged, badMemory, false},
		{"note stage failed", failed, note, false},
		{"preview failed", failed, preview, false},
		{"memory unavailable", unwired, memory, false},
		{"skill unavailable", unwired, skill, false},
		{"preview unavailable", unwired, preview, false},
	} {
		blocked, msg := tc.g(tc.o)
		if !blocked {
			t.Fatalf("%s: gate did not answer the call", tc.name)
		}
		if got := IsStagedResult(msg); got != tc.staged {
			t.Errorf("%s: IsStagedResult(%q) = %v, want %v", tc.name, msg, got, tc.staged)
		}
	}
}

// A deliberate skip reaches the model as MEMORY_NOT_NEEDED with its reason, and
// claims neither a proposal nor a failure.
func TestMemoryProposalSkippedText(t *testing.T) {
	t.Parallel()
	o := newOrchestrationState(nil)
	o.setMemoryProposer(stubMemoryProposer{err: MemoryProposalSkippedError("already saved.")})
	blocked, msg := o.checkMemoryProposal("propose_memory", "c1", `{"content":"x"}`)
	if !blocked || msg != "MEMORY_NOT_NEEDED: already saved. Do NOT retry the tool." {
		t.Errorf("(%v, %q)", blocked, msg)
	}
}

// The chat's tool chips draw these results as neutral rather than failed, from
// a list of their own: every prefix here must be in it.
func TestStagedResultPrefixesMatchWeb(t *testing.T) {
	t.Parallel()
	const path = "../../web/src/app/shared/lib/stagedResult.ts"
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range stagedResultPrefixes {
		if !strings.Contains(string(src), `"`+p+`"`) {
			t.Errorf("%s does not list %q", path, p)
		}
	}
	if got := strings.Count(string(src), `:"`); got != len(stagedResultPrefixes) {
		t.Errorf("%s lists %d prefixes, want %d", path, got, len(stagedResultPrefixes))
	}
}
