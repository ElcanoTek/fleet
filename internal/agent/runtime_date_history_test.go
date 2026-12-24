package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// Each chat turn's request must be a strict prefix of the next turn's: an
// implicit-only provider cache (Gemini 4 Argon) carries over only on an
// append, so a per-turn runtime_today note that lived only in the request
// tail made every new user turn miss (docs/PROMPT-CACHE-CONTRACT.md). The
// note is persisted as the user entry's day and replayed in place, so this
// holds across turns AND across a UTC-midnight rollover.
func TestTurnRequestIsAPrefixOfTheNext(t *testing.T) {
	day1 := time.Date(2026, 8, 12, 23, 58, 0, 0, time.UTC)
	day2 := day1.Add(5 * time.Minute) // past midnight: 2026-08-13

	turn1, entry1, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "pull yesterday's report"}, "", day1)
	if err != nil {
		t.Fatal(err)
	}
	var c TextContent
	if err := json.Unmarshal(entry1.Content, &c); err != nil {
		t.Fatal(err)
	}
	if c.RuntimeToday != "2026-08-12" {
		t.Fatalf("persisted runtime_today = %q, want the turn's UTC day 2026-08-12", c.RuntimeToday)
	}
	if got := messageText(turn1[len(turn1)-1]); !strings.Contains(got, "runtime_today: 2026-08-12") {
		t.Fatalf("turn 1 must end with its runtime_today note, got %q", got)
	}

	history := []HistoryEntry{entry1, mustEntry("assistant", "text", TextContent{Text: "Here it is."})}
	turn2, _, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "check again", History: history}, "", day2)
	if err != nil {
		t.Fatal(err)
	}
	if len(turn2) <= len(turn1) {
		t.Fatalf("turn 2 has %d messages, want more than turn 1's %d", len(turn2), len(turn1))
	}
	for i := range turn1 {
		a, _ := json.Marshal(turn1[i])
		b, _ := json.Marshal(turn2[i])
		if string(a) != string(b) {
			t.Fatalf("turn 2 diverges from turn 1 at message %d:\n turn1: %s\n turn2: %s", i, a, b)
		}
	}
	if got := messageText(turn2[len(turn2)-1]); !strings.Contains(got, "runtime_today: 2026-08-13") {
		t.Fatalf("turn 2 must end with the NEW day's note, got %q", got)
	}
}

// A row written before the day was persisted replays exactly as it was sent:
// no note is invented for it.
func TestReplayLegacyUserRowHasNoRuntimeNote(t *testing.T) {
	legacy := mustEntry("user", "text", TextContent{Text: "hello"})
	out, err := replayHistory(context.Background(), []HistoryEntry{legacy, mustEntry("assistant", "text", TextContent{Text: "hi"})}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("replayed %d messages, want 2 (user, assistant)", len(out))
	}
	for _, m := range out {
		if strings.Contains(messageText(m), "runtime_today") {
			t.Fatalf("legacy row grew a runtime_today note on replay: %q", messageText(m))
		}
	}
	if raw, _ := json.Marshal(TextContent{Text: "hello"}); strings.Contains(string(raw), "runtime_today") {
		t.Fatalf("an entry with no day must not serialize one: %s", raw)
	}
}

func requirePrefix(t *testing.T, name string, earlier, later []fantasy.Message) {
	t.Helper()
	if len(later) <= len(earlier) {
		t.Fatalf("%s: %d messages, want more than %d", name, len(later), len(earlier))
	}
	for i := range earlier {
		a, _ := json.Marshal(earlier[i])
		b, _ := json.Marshal(later[i])
		if string(a) != string(b) {
			t.Fatalf("%s diverges at message %d:\n earlier: %s\n later: %s", name, i, a, b)
		}
	}
}

func countNotes(messages []fantasy.Message, day string) int {
	n := 0
	for _, m := range messages {
		if strings.Contains(messageText(m), "- runtime_today: "+day) {
			n++
		}
	}
	return n
}

func entryText(t *testing.T, e HistoryEntry) TextContent {
	t.Helper()
	var c TextContent
	if err := json.Unmarshal(e.Content, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// One note a day is enough: a later turn on the same day still sees it, so it
// sends none, persists none, and the requests stay a strict append across the
// day and across the midnight that brings the next note.
func TestSameDayTurnsSendOneRuntimeNote(t *testing.T) {
	now := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)
	history := make([]HistoryEntry, 0, 15)
	var prev []fantasy.Message
	for i, tc := range []struct {
		at       time.Time
		wantDay  string // persisted on the entry
		day1Note int
		day2Note int
	}{
		{now, "2026-08-12", 1, 0},
		{now.Add(time.Hour), "", 1, 0},
		{now.Add(2 * time.Hour), "", 1, 0},
		{now.Add(24 * time.Hour), "2026-08-13", 1, 1},
		{now.Add(25 * time.Hour), "", 1, 1},
	} {
		got, entry, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "check again", History: history}, "", tc.at)
		if err != nil {
			t.Fatal(err)
		}
		c := entryText(t, entry)
		if c.RuntimeToday != tc.wantDay || c.TurnStart != (tc.wantDay == "") {
			t.Fatalf("turn %d: runtime_today=%q turn_start=%v, want day %q", i+1, c.RuntimeToday, c.TurnStart, tc.wantDay)
		}
		if a, b := countNotes(got, "2026-08-12"), countNotes(got, "2026-08-13"); a != tc.day1Note || b != tc.day2Note {
			t.Fatalf("turn %d: %d/%d notes, want %d/%d", i+1, a, b, tc.day1Note, tc.day2Note)
		}
		if agentcore.LastRuntimeDate(got) != agentcore.RuntimeToday(tc.at) {
			t.Fatalf("turn %d: the model's last date is not today", i+1)
		}
		if prev != nil {
			requirePrefix(t, "the next turn", prev, got)
		}
		prev = got
		history = append(history, entry,
			mustEntry("assistant", "text", TextContent{Text: "Done."}),
			mustEntry("system", "turn_summary", TurnSummaryContent{}))
	}
}

// A user typing the note's heading, or a row from before the day was kept, does
// not count as today's note.
func TestRuntimeNoteSentWhenHistoryHasNone(t *testing.T) {
	now := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)
	for _, text := range []string{"hello", "## Runtime today (authoritative)\n\n- runtime_today: 2026-08-12\n"} {
		got, entry, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "go", History: []HistoryEntry{
			mustEntry("user", "text", TextContent{Text: text}), mustEntry("assistant", "text", TextContent{Text: "hi"}),
		}}, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if entryText(t, entry).RuntimeToday != "2026-08-12" || agentcore.LastRuntimeDate(got) != "2026-08-12" {
			t.Errorf("history %q: no note was sent", text)
		}
	}
}

// Once a conversation summary or a compaction has taken the day's note out of
// what the model sees, the next turn states the date again.
func TestRuntimeNoteReturnsAfterCompaction(t *testing.T) {
	now := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)
	_, first, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "pull the report"}, "", now)
	if err != nil {
		t.Fatal(err)
	}
	toolTurn := []HistoryEntry{
		first,
		mustEntry("assistant", "tool_call", ToolCallContent{ID: "a", Name: "bash", Input: "{}"}),
		mustEntry("tool", "tool_result", ToolResultContent{ID: "a", Name: "bash", Text: "one"}),
		mustEntry("assistant", "tool_call", ToolCallContent{ID: "b", Name: "bash", Input: "{}"}),
		mustEntry("tool", "tool_result", ToolResultContent{ID: "b", Name: "bash", Text: "two"}),
		mustEntry("assistant", "text", TextContent{Text: "Done."}),
	}
	for name, history := range map[string][]HistoryEntry{
		"conversation summary": append(append([]HistoryEntry(nil), toolTurn...),
			mustEntry("system", "summary", SummaryContent{Text: "The report was pulled."})),
		// Head 1 keeps the user message; the note and the first tool
		// exchange are summarized away.
		"persisted compaction": append(append([]HistoryEntry(nil), toolTurn...),
			mustEntry("system", "turn_summary", TurnSummaryContent{Compactions: []agentcore.CompactionRecord{
				{Head: 1, Removed: 3, FirstKeptToolCallID: "b", Summary: "[Earlier work] pulled one"},
			}})),
	} {
		replayed, err := replayHistory(context.Background(), history, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := agentcore.LastRuntimeDate(replayed); got != "" {
			t.Fatalf("%s: the note is still in the replay (%s); the case tests nothing", name, got)
		}
		got, entry, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "check again", History: history}, "", now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if entryText(t, entry).RuntimeToday != "2026-08-12" || countNotes(got[len(got)-1:], "2026-08-12") != 1 {
			t.Errorf("%s: the turn after it did not state the date again", name)
		}
	}
}

// A same-day turn has no note, and the turn before it may have died without a
// turn_summary. Its message still opens a turn: read as a legacy steer, an
// approval settled before it would count as settled during it, and come back
// after the compaction that had already summarized it.
func TestReplay_TurnWithoutNoteAfterAnUnfinishedTurn(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	staged := stagedThenApprovedHistory()
	history := make([]HistoryEntry, 0, 12)
	for _, e := range staged {
		if e.Type != "turn_summary" { // the turn that staged the card was cut off
			history = append(history, e)
		}
	}
	sent, second, _, err := assembleTurnMessages(context.Background(), TurnInput{UserMessage: "go on", History: history}, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if c := entryText(t, second); c.RuntimeToday != "" || !c.TurnStart {
		t.Fatalf("the second turn is not a note-less one: %+v", c)
	}
	// The second turn summarized everything after the first message and its
	// note, up to its own second tool call.
	const head = 2
	history = append(history, second,
		mustEntry("assistant", "tool_call", ToolCallContent{ID: "a", Name: "bash", Input: "{}"}),
		mustEntry("tool", "tool_result", ToolResultContent{ID: "a", Name: "bash", Text: "one"}),
		mustEntry("assistant", "tool_call", ToolCallContent{ID: "b", Name: "bash", Input: "{}"}),
		mustEntry("tool", "tool_result", ToolResultContent{ID: "b", Name: "bash", Text: "two"}),
		mustEntry("assistant", "turn_summary", TurnSummaryContent{Compactions: []agentcore.CompactionRecord{
			{Head: head, Removed: len(sent) - head + 2, FirstKeptToolCallID: "b", Summary: "[Earlier work] the plan was applied"},
		}}))
	got, err := replayHistory(context.Background(), history, "")
	if err != nil {
		t.Fatal(err)
	}
	if hasToolCallIDInMessages(got, stagedCallID) {
		t.Errorf("the settled approval came back after the compaction that summarized it: %+v", got)
	}
	// The head, the summary and the kept exchange.
	if len(got) != head+3 {
		t.Errorf("replay has %d messages, want %d", len(got), head+3)
	}
}
