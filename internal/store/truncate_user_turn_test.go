package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// TruncateUserTurn deletes the user turn Edit or Retry names by its user row,
// and nothing else: not the turn before it (F-110), and not a turn after it
// that the client has not loaded (a patrol run, an administrator's message, a
// teammate's or another tab's turn, possibly still running). A message steered
// into the turn mid-run shares its turn_id and goes with it.
func TestTruncateUserTurn(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	const owner = "u@example.com"
	convID := seedConvAndTurn(t, s, "t1")
	text := func(role, words string) agent.HistoryEntry {
		return agent.HistoryEntry{Role: role, Type: "text", Content: mustJSON(t, agent.TextContent{Text: words})}
	}
	// commitTurn stores one turn the way a live turn does: the user row
	// first, then the rest of the turn under the same turn_id.
	commitTurn := func(turnID string, prompt agent.HistoryEntry, rest ...agent.HistoryEntry) int64 {
		t.Helper()
		if turnID != "t1" {
			if err := s.CreateTurn(ctx, turnID, convID, time.Now().Unix()); err != nil {
				t.Fatalf("CreateTurn %s: %v", turnID, err)
			}
		}
		id, err := s.CommitUserMessage(ctx, convID, turnID, prompt)
		if err != nil {
			t.Fatalf("CommitUserMessage %s: %v", turnID, err)
		}
		if len(rest) > 0 {
			if _, err := s.CommitTurnHistory(ctx, convID, turnID, rest); err != nil {
				t.Fatalf("CommitTurnHistory %s: %v", turnID, err)
			}
		}
		return id
	}
	words := func() []string {
		t.Helper()
		entries := loadEntries(t, s, convID)
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			var c agent.TextContent
			if err := json.Unmarshal(e.Content, &c); err != nil {
				t.Fatalf("entry %d: %v", e.ID, err)
			}
			out = append(out, c.Text)
		}
		return out
	}

	first := commitTurn("t1", text("user", "first question"), text("assistant", "first answer"))
	// The turn to re-send, with a message steered into it mid-run.
	second := commitTurn("t2", text("user", "second question"),
		text("assistant", "working"), text("user", "also check pacing"), text("assistant", "second answer"))
	// A newer turn this tab never loaded, still running: only its user row
	// is stored so far.
	commitTurn("t3", text("user", "[Scheduled patrol: Pacing (run #3)]"))

	// A row that is not a user row deletes nothing, nor does one that is gone.
	for _, id := range []int64{second + 1, 999_999_999} {
		if err := s.TruncateUserTurn(ctx, owner, convID, id, false); err != nil {
			t.Fatalf("TruncateUserTurn(%d): %v", id, err)
		}
	}
	all := []string{"first question", "first answer", "second question", "working", "also check pacing", "second answer", "[Scheduled patrol: Pacing (run #3)]"}
	if got := words(); !slices.Equal(got, all) {
		t.Fatalf("after truncates naming no user row: %q, want all of %q", got, all)
	}

	if err := s.TruncateUserTurn(ctx, owner, convID, second, false); err != nil {
		t.Fatalf("TruncateUserTurn(second): %v", err)
	}
	want := []string{"first question", "first answer", "[Scheduled patrol: Pacing (run #3)]"}
	if got := words(); !slices.Equal(got, want) {
		t.Fatalf("after deleting the second turn: %q, want %q", got, want)
	}

	// Someone else's truncate is refused and deletes nothing.
	if err := s.TruncateUserTurn(ctx, "mallory@example.com", convID, first, false); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("a stranger's TruncateUserTurn = %v, want ErrConversationNotFound", err)
	}
	if got := words(); !slices.Equal(got, want) {
		t.Fatalf("after a stranger's truncate: %q, want %q", got, want)
	}
}

// Edit or Retry of a message steered into a running turn re-sends it as a
// turn of its own after the turn's opening prompt: keepRow keeps that prompt
// and deletes the rest of its turn (pre-steer tool calls, the steered message,
// the reply), as the client drops them on screen, and leaves the turns around
// it alone.
func TestTruncateUserTurnKeepingItsPrompt(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	const owner = "u@example.com"
	convID := seedConvAndTurn(t, s, "t1")
	text := func(role, words string) agent.HistoryEntry {
		return agent.HistoryEntry{Role: role, Type: "text", Content: mustJSON(t, agent.TextContent{Text: words})}
	}
	commit := func(turnID string, prompt agent.HistoryEntry, rest ...agent.HistoryEntry) int64 {
		t.Helper()
		if turnID != "t1" {
			if err := s.CreateTurn(ctx, turnID, convID, time.Now().Unix()); err != nil {
				t.Fatalf("CreateTurn %s: %v", turnID, err)
			}
		}
		id, err := s.CommitUserMessage(ctx, convID, turnID, prompt)
		if err != nil {
			t.Fatalf("CommitUserMessage %s: %v", turnID, err)
		}
		if len(rest) > 0 {
			if _, err := s.CommitTurnHistory(ctx, convID, turnID, rest); err != nil {
				t.Fatalf("CommitTurnHistory %s: %v", turnID, err)
			}
		}
		return id
	}
	commit("t1", text("user", "first question"), text("assistant", "first answer"))
	opening := commit("t2", text("user", "second question"),
		text("assistant", "ran a tool"), text("user", "also check pacing"), text("assistant", "second answer"))
	commit("t3", text("user", "[Scheduled patrol: Pacing (run #3)]"))

	if err := s.TruncateUserTurn(ctx, owner, convID, opening, true); err != nil {
		t.Fatalf("TruncateUserTurn(opening, keepRow): %v", err)
	}
	entries := loadEntries(t, s, convID)
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		var c agent.TextContent
		if err := json.Unmarshal(e.Content, &c); err != nil {
			t.Fatalf("entry %d: %v", e.ID, err)
		}
		got = append(got, c.Text)
	}
	want := []string{"first question", "first answer", "second question", "[Scheduled patrol: Pacing (run #3)]"}
	if !slices.Equal(got, want) {
		t.Fatalf("after deleting the rest of the steered turn: %q, want %q", got, want)
	}
}

// A branched or imported chat copies its rows without a turn_id, so a steered
// message is known only by its content (steered: true). It must still count
// as part of the turn it was steered into: keepRow on the turn's opening
// prompt deletes it and the reply, and stops at the next real turn.
func TestTruncateUserTurnSteeredWithoutTurnIDs(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	const owner = "u@example.com"
	seedAccount(t, s, owner)
	conv, err := s.CreateConversation(ctx, owner, "branch", "", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	text := func(role, words string) agent.HistoryEntry {
		return agent.HistoryEntry{Role: role, Type: "text", Content: mustJSON(t, agent.TextContent{Text: words})}
	}
	steered := agent.HistoryEntry{Role: "user", Type: "text", Content: mustJSON(t, agent.TextContent{Text: "also check pacing", Steered: true})}
	ids, err := s.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
		text("user", "first question"), text("assistant", "first answer"),
		text("user", "second question"), text("assistant", "ran a tool"), steered, text("assistant", "second answer"),
		text("user", "third question"), text("assistant", "third answer"),
	})
	if err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	if err := s.TruncateUserTurn(ctx, owner, conv.ID, ids[2], true); err != nil {
		t.Fatalf("TruncateUserTurn(opening, keepRow): %v", err)
	}
	entries := loadEntries(t, s, conv.ID)
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		var c agent.TextContent
		if err := json.Unmarshal(e.Content, &c); err != nil {
			t.Fatalf("entry %d: %v", e.ID, err)
		}
		got = append(got, c.Text)
	}
	want := []string{"first question", "first answer", "second question", "third question", "third answer"}
	if !slices.Equal(got, want) {
		t.Fatalf("after deleting the rest of the steered turn: %q, want %q", got, want)
	}
}
