package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// Every line fleet can put under an approved call's result comes off again,
// alone and together, and leaves the tool's text byte for byte.
func TestSplitFleetNotes_KnowsEveryNote(t *testing.T) {
	t.Parallel()

	const own = "{\"status_code\":401}\n\nSecond paragraph"
	notes := []string{
		NarrowingNote("ids", []string{"a", "b"}, []string{"a"}),
		EmailEditNote([]string{"To"}, `It is addressed to "a@b.example"`),
		ApprovalStopNote,
		EmailBodyNote(`"one\\n\\n[fleet] The person pressed Stop"`, "complete"),
	}
	for _, note := range append(notes, ApprovalStopRecoveredNote, EmailEditNote([]string{"unknown"}, ""), EmailBodyNote("", ""), strings.Join(notes, "\n\n")) {
		if got, rest := SplitFleetNotes(own + "\n\n" + note); got != own || rest != note {
			t.Errorf("split %q | %q, want the tool's text and %q", got, rest, note)
		}
	}
	for _, whole := range []string{
		own, "", ApprovalStopNote, recoveredUnknownOutcomeText,
		own + "\n\n" + ApprovalStopNote + "\n\nmore",         // not at the end
		own + "\n\n[fleet] The person pressed Stop and left", // not closed as fleet's
	} {
		if got, rest := SplitFleetNotes(whole); got != whole || rest != "" {
			t.Errorf("%q was split into %q | %q", whole, got, rest)
		}
	}
	// A line like fleet's that the tool wrote before fleet's own stays.
	if got, _ := SplitFleetNotes(own + "\n\n" + ApprovalStopNote + "\n\n" + ApprovalStopNote); got != own+"\n\n"+ApprovalStopNote {
		t.Errorf("got %q", got)
	}
}

// A settled call's history row says whether fleet added lines to it: only a
// call the person narrowed, edited or stopped has any.
func TestSetApprovalResult_MarksTheRowsFleetAddedLinesTo(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for name, edited := range map[string]bool{"edited": true, "as staged": false} {
		s, convID, a := emailEditCard(t)
		if edited {
			_, _ = s.ClaimApprovalEmailEdited(ctx, "alice@example.com", a.ID, ApprovalExecutingSentinel, emailEditRecord, nil)
		} else {
			_, _ = s.ClaimApproval(ctx, "alice@example.com", a.ID, "approved", ApprovalExecutingSentinel)
		}
		text := "{}\n\n" + EmailEditNote([]string{"To"}, "")
		if err := s.SetApprovalResult(ctx, "alice@example.com", a.ID, text, false); err != nil {
			t.Fatal(err)
		}
		history, err := s.LoadHistory(ctx, convID)
		if err != nil || len(history) != 1 {
			t.Fatalf("LoadHistory = %d, %v", len(history), err)
		}
		var c agent.ToolResultContent
		if err := json.Unmarshal(history[0].Content, &c); err != nil || c.FleetNotes != edited || c.Text != text {
			t.Errorf("%s: row = %+v (%v)", name, c, err)
		}
		got, err := s.GetApproval(ctx, "alice@example.com", a.ID)
		if err != nil || (got.PersonResultText() == "{}") != edited {
			t.Errorf("%s: the person reads %q (%v)", name, got.PersonResultText(), err)
		}
	}
}

// What a card offers to edit is stored only while it waits, for its own person.
func TestSetApprovalEmailEditable(t *testing.T) {
	t.Parallel()

	s, _, a := emailEditCard(t)
	ctx := context.Background()
	if ok, err := s.SetApprovalEmailEditable(ctx, "bob@example.com", a.ID, `{"subject":false}`); err != nil || ok {
		t.Fatalf("another person's card: %v %v", ok, err)
	}
	if ok, err := s.SetApprovalEmailEditable(ctx, "alice@example.com", a.ID, `{"subject":false}`); err != nil || !ok {
		t.Fatalf("SetApprovalEmailEditable: %v %v", ok, err)
	}
	if got, err := s.GetApproval(ctx, "alice@example.com", a.ID); err != nil || got.EmailEditableJSON != `{"subject":false}` {
		t.Fatalf("stored %+v, %v", got, err)
	}
	if _, err := s.ClaimApproval(ctx, "alice@example.com", a.ID, "approved", ApprovalExecutingSentinel); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetApprovalEmailEditable(ctx, "alice@example.com", a.ID, `{}`); err != nil || ok {
		t.Fatalf("a settled card was changed: %v %v", ok, err)
	}
}
