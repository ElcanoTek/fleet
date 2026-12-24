package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

const wakeModel = "anthropic/claude-opus-4.8"

var wakeStart = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// chatLog builds a stored conversation, one turn at a time.
type chatLog struct {
	entries []HistoryEntry
	at      time.Time
}

func (l *chatLog) add(role, kind string, content any) {
	e := mustEntry(role, kind, content)
	e.CreatedAt = l.at.Unix()
	l.entries = append(l.entries, e)
}

func patrolText(run int) string {
	return fmt.Sprintf("[Scheduled patrol: Pacing (run #%d)]\nCheck pacing on deal 7.\n\n(Triggered automatically.)", run)
}

func reportTable(seed int) string {
	var b strings.Builder
	for i := range 1500 {
		fmt.Fprintf(&b, "%d,%d.%03d\n", 900000+i*seed, i*seed%97, i*7%1000)
	}
	return b.String()
}

// human adds a turn a person sent, patrol a run with one bulky read.
func (l *chatLog) human(text, reply string) {
	l.add("user", "text", TextContent{Text: text, RuntimeToday: l.at.Format("2006-01-02")})
	l.add("assistant", "text", TextContent{Text: reply})
	l.add("assistant", "turn_summary", TurnSummaryContent{Model: wakeModel})
}

func (l *chatLog) patrolStart(run int) {
	l.add("user", "text", TextContent{Text: patrolText(run), Kind: InputKindChatPatrol, RuntimeToday: l.at.Format("2006-01-02")})
}

func (l *chatLog) patrolEnd(run int, carry *CarryForward) {
	id := fmt.Sprintf("read-%d", run)
	l.add("assistant", "text", TextContent{Text: "Reading the report."})
	l.add("assistant", "tool_call", ToolCallContent{ID: id, Name: "mcp_dsp_report", Input: `{"deal_id":"D7"}`})
	l.add("tool", "tool_result", ToolResultContent{ID: id, Name: "mcp_dsp_report", Text: reportTable(run)})
	l.add("assistant", "text", TextContent{Text: fmt.Sprintf("Run %d: deal 7 is at 9%d%%.", run, run)})
	l.add("assistant", "turn_summary", TurnSummaryContent{Model: wakeModel, CarryForward: carry})
}

func wire(t *testing.T, messages []fantasy.Message) []string {
	t.Helper()
	out := make([]string, len(messages))
	for i, m := range messages {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(b)
	}
	return out
}

// wakeAt assembles a patrol run's first request and the entry it stores.
func wakeAt(t *testing.T, l *chatLog, run int, at time.Time, change func(*TurnInput)) ([]fantasy.Message, HistoryEntry) {
	t.Helper()
	in := TurnInput{History: l.entries, UserMessage: patrolText(run), InputKind: InputKindChatPatrol}
	if change != nil {
		change(&in)
	}
	msgs, entry, _, err := assembleTurnMessages(context.Background(), in, wakeModel, at)
	if err != nil {
		t.Fatal(err)
	}
	assertWellFormedToolPairs(t, msgs)
	entry.CreatedAt = at.Unix()
	return msgs, entry
}

func storedWake(t *testing.T, entry HistoryEntry) *WakeRecord {
	t.Helper()
	var c TextContent
	if err := json.Unmarshal(entry.Content, &c); err != nil {
		t.Fatal(err)
	}
	return c.Wake
}

// assertReplaysPrefix replays entries, as a retry or any later turn does, and
// requires the messages sent before to be its exact prefix: anything else is
// a full-price resend.
func assertReplaysPrefix(t *testing.T, sent []fantasy.Message, entries []HistoryEntry) {
	t.Helper()
	replayed, err := replayHistory(context.Background(), entries, "")
	if err != nil {
		t.Fatal(err)
	}
	assertWellFormedToolPairs(t, replayed)
	want, got := wire(t, sent), wire(t, replayed)
	if len(got) < len(want) {
		t.Fatalf("replay has %d messages, fewer than the %d sent", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("message %d replays differently\nsent:   %.300s\nreplay: %.300s", i, want[i], got[i])
		}
	}
}

func TestColdPatrolWakeShortensOldResultsAndReplaysTheSame(t *testing.T) {
	l := &chatLog{at: wakeStart}
	l.human("Watch deal 7. Flag anything under 90%.", "I will.")
	for run := 1; run <= 3; run++ {
		l.at = l.at.Add(6 * time.Hour)
		l.patrolStart(run)
		l.patrolEnd(run, nil)
	}
	full, err := replayHistory(context.Background(), l.entries, "")
	if err != nil {
		t.Fatal(err)
	}

	l.at = l.at.Add(6 * time.Hour)
	sent, entry := wakeAt(t, l, 4, l.at, nil)
	wake := storedWake(t, entry)
	if wake == nil || wake.ElideBefore == nil || wake.CarryForward {
		t.Fatalf("wake record = %+v, want an elision", wake)
	}
	for id, kept := range map[string]bool{"read-1": false, "read-2": false, "read-3": true} {
		text, _, ok := toolResultTextFor(t, sent, id)
		if !ok || (text == reportTable(int(id[5]-'0'))) != kept {
			t.Errorf("%s kept whole = %v, want %v (the previous run stays whole)", id, !kept, kept)
		}
	}
	for i, m := range full {
		if m.Role != fantasy.MessageRoleTool && wire(t, full[i:i+1])[0] != wire(t, sent[i:i+1])[0] {
			t.Errorf("message %d (%s) changed", i, m.Role)
		}
	}
	// The record is content-free and the stored transcript is untouched.
	if raw, _ := json.Marshal(wake); strings.Contains(string(raw), "deal") {
		t.Errorf("wake record holds content: %s", raw)
	}

	// A retry before the run wrote anything, the run's own later turns, and a
	// second cold wake after them all send the same prefix.
	l.entries = append(l.entries, entry)
	assertReplaysPrefix(t, sent, l.entries)
	l.patrolEnd(4, nil)
	assertReplaysPrefix(t, sent, l.entries)
	l.human("Thanks, what about deal 8?", "Deal 8 is fine.")
	assertReplaysPrefix(t, sent, l.entries)

	l.at = l.at.Add(6 * time.Hour)
	sent5, entry5 := wakeAt(t, l, 5, l.at, nil)
	if text, _, _ := toolResultTextFor(t, sent5, "read-3"); text == reportTable(3) {
		t.Error("the second wake kept a result from before the previous run")
	}
	if text, _, _ := toolResultTextFor(t, sent5, "read-4"); text != reportTable(4) {
		t.Error("the second wake shortened the previous run")
	}
	l.entries = append(l.entries, entry5)
	l.patrolEnd(5, nil)
	assertReplaysPrefix(t, sent5, l.entries)
}

func TestPatrolWakeKeepsTheWholeHistory(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gap    time.Duration
		carry  bool
		change func(*TurnInput)
	}{
		{"cache may be warm", 59 * time.Minute, false, nil},
		{"cache may be warm, with a record", 59 * time.Minute, true, nil},
		{"full history", 24 * time.Hour, false, func(in *TurnInput) { in.PatrolFullHistory = true }},
		{"full history, with a record", 24 * time.Hour, true, func(in *TurnInput) { in.PatrolFullHistory = true }},
		{"a person's message", 24 * time.Hour, true, func(in *TurnInput) { in.InputKind = "" }},
		{"unknown time", 24 * time.Hour, false, func(in *TurnInput) {
			in.History = slices.Clone(in.History)
			for i := range in.History {
				in.History[i].CreatedAt = 0
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &chatLog{at: wakeStart}
			for run := 1; run <= 3; run++ {
				l.patrolStart(run)
				var carry *CarryForward
				if tc.carry {
					carry = &CarryForward{Text: compactionSummaryPrefix + "] record"}
				}
				l.patrolEnd(run, carry)
			}
			full, err := replayHistory(context.Background(), l.entries, "")
			if err != nil {
				t.Fatal(err)
			}
			sent, entry := wakeAt(t, l, 4, l.at.Add(tc.gap), tc.change)
			if wake := storedWake(t, entry); wake != nil {
				t.Fatalf("wake record = %+v, want none", wake)
			}
			if !slices.Equal(wire(t, sent[:len(full)]), wire(t, full)) {
				t.Error("the history was rewritten")
			}
		})
	}
	// Nothing worth shortening.
	l := &chatLog{at: wakeStart}
	l.patrolStart(1)
	l.patrolEnd(1, nil)
	if _, entry := wakeAt(t, l, 2, l.at.Add(24*time.Hour), nil); storedWake(t, entry) != nil {
		t.Error("a wake recorded an elision that saves nothing")
	}
}

func TestColdPatrolWakeStartsFromTheCarryForwardRecord(t *testing.T) {
	record := CarryForward{Text: compactionSummaryPrefix + ": patrol carry-forward record]\nbaseline 92%", Actions: []string{"a"}}
	l := &chatLog{at: wakeStart}
	l.human("Watch deal 7. Flag anything under 90%.", "I will.")
	l.patrolStart(1)
	l.patrolEnd(1, nil)
	l.human("Ignore weekends.", "Understood.")
	l.at = l.at.Add(6 * time.Hour)
	l.patrolStart(2)
	l.patrolEnd(2, &record)
	l.at = l.at.Add(5 * time.Minute)
	l.human("Is that number final?", "Yes.")

	l.at = l.at.Add(6 * time.Hour)
	sent, entry := wakeAt(t, l, 3, l.at, nil)
	if wake := storedWake(t, entry); wake == nil || !wake.CarryForward {
		t.Fatalf("wake record = %+v, want the carry-forward", wake)
	}
	// Instructions, record, what people said, the last report, the turn after
	// the record whole, the new wake message.
	if messageText(sent[0]) != patrolText(2) || messageText(sent[1]) != record.Text {
		t.Fatalf("starts with %q, %q", messageText(sent[0]), messageText(sent[1]))
	}
	quoted := messageText(sent[2])
	first, second := strings.Index(quoted, "Flag anything under 90%."), strings.Index(quoted, "Ignore weekends.")
	if !strings.HasPrefix(quoted, carriedMessagesHeader) || first < 0 || second < first || strings.Contains(quoted, "Is that number final?") {
		t.Fatalf("quoted messages = %q", quoted)
	}
	if sent[3].Role != fantasy.MessageRoleAssistant || messageText(sent[3]) != "Run 2: deal 7 is at 92%." {
		t.Fatalf("last report = %s %q", sent[3].Role, messageText(sent[3]))
	}
	var rest strings.Builder
	for _, m := range sent[4:] {
		rest.WriteString(messageText(m) + "\n")
	}
	for _, want := range []string{"Is that number final?", "Yes.", patrolText(3)} {
		if !strings.Contains(rest.String(), want) {
			t.Errorf("the turns after the record lack %q", want)
		}
	}
	for _, id := range []string{"read-1", "read-2"} {
		if _, _, ok := toolResultTextFor(t, sent, id); ok {
			t.Errorf("%s was sent though the record replaces it", id)
		}
	}

	l.entries = append(l.entries, entry)
	assertReplaysPrefix(t, sent, l.entries)
	l.patrolEnd(3, &CarryForward{Text: compactionSummaryPrefix + "] record 3"})
	assertReplaysPrefix(t, sent, l.entries)
	l.human("Good.", "Glad to help.")
	assertReplaysPrefix(t, sent, l.entries)

	// Records chain: the next wake starts from run 3's, and people's messages
	// from before either record are still quoted.
	l.at = l.at.Add(24 * time.Hour)
	sent4, entry4 := wakeAt(t, l, 4, l.at, nil)
	if messageText(sent4[1]) != compactionSummaryPrefix+"] record 3" || !strings.Contains(messageText(sent4[2]), "Flag anything under 90%.") ||
		!strings.Contains(messageText(sent4[2]), "Is that number final?") {
		t.Fatalf("second record: %q then %q", messageText(sent4[1]), messageText(sent4[2]))
	}
	l.entries = append(l.entries, entry4)
	assertReplaysPrefix(t, sent4, l.entries)
}

// An approval card settled after the record was written: its outcome comes
// back with its call when it was settled before the wake, and where it was
// stored when it was settled after, which leaves what the wake sent alone.
func TestCarryForwardKeepsApprovalsSettledAfterIt(t *testing.T) {
	record := &CarryForward{Text: compactionSummaryPrefix + "] record"}
	build := func() *chatLog {
		l := &chatLog{at: wakeStart}
		l.patrolStart(1)
		l.add("assistant", "tool_call", ToolCallContent{ID: stagedCallID, Name: stagedToolName, Input: `{"plan_id":"p1"}`})
		l.add("tool", "tool_result", ToolResultContent{ID: stagedCallID, Name: stagedToolName, IsErr: true,
			Text: "APPROVAL_REQUIRED: staged (approval_id=a1)."})
		l.add("assistant", "text", TextContent{Text: stagedReply})
		l.add("assistant", "turn_summary", TurnSummaryContent{Model: wakeModel, CarryForward: record})
		return l
	}
	settle := func(l *chatLog) {
		l.add("tool", "tool_result", ToolResultContent{ID: stagedCallID, Name: stagedToolName, Text: executedResult})
	}

	l := build()
	settle(l)
	l.at = l.at.Add(6 * time.Hour)
	sent, entry := wakeAt(t, l, 2, l.at, nil)
	if text, isErr, ok := toolResultTextFor(t, sent, stagedCallID); !ok || isErr || !strings.HasSuffix(text, executedResult) {
		t.Fatalf("settled before the wake: result %q (error %v, found %v)", text, isErr, ok)
	}
	l.entries = append(l.entries, entry)
	l.patrolEnd(2, nil)
	assertReplaysPrefix(t, sent, l.entries)

	l = build()
	l.at = l.at.Add(6 * time.Hour)
	sent, entry = wakeAt(t, l, 2, l.at, nil)
	if _, _, ok := toolResultTextFor(t, sent, stagedCallID); ok {
		t.Fatal("an unsettled call was sent; the record's pending list names it")
	}
	l.entries = append(l.entries, entry)
	l.patrolEnd(2, nil)
	settle(l)
	assertReplaysPrefix(t, sent, l.entries)
	replayed, err := replayHistory(context.Background(), l.entries, "")
	if err != nil {
		t.Fatal(err)
	}
	if text, _, ok := toolResultTextFor(t, replayed, stagedCallID); !ok || !strings.HasSuffix(text, executedResult) {
		t.Fatalf("settled after the wake: result %q (found %v)", text, ok)
	}
}

// A compaction of the history a record counts against drops the record.
func TestCompactionAfterTheRecordDropsIt(t *testing.T) {
	l := &chatLog{at: wakeStart}
	l.patrolStart(1)
	l.patrolEnd(1, &CarryForward{Text: compactionSummaryPrefix + "] record"})
	l.add("user", "text", TextContent{Text: "carry on"})
	l.add("assistant", "text", TextContent{Text: "ok"})
	l.add("assistant", "turn_summary", TurnSummaryContent{Model: wakeModel, Compactions: []agentcore.CompactionRecord{{}}})
	_, state, err := replayHistoryState(context.Background(), l.entries, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if state.carry != nil {
		t.Fatal("the record outlived the history it replaces")
	}
}

func TestCarriedMessagesAreBounded(t *testing.T) {
	people := make([]string, 0, 30)
	for i := range 30 {
		people = append(people, fmt.Sprintf("message %02d", i))
	}
	got := carriedMessages(people)
	if strings.Contains(got, "message 19") || !strings.Contains(got, "message 20") || !strings.Contains(got, "message 29") {
		t.Errorf("want the newest %d: %q", maxCarriedMessages, got)
	}
	got = carriedMessages([]string{"ancient", strings.Repeat("x", maxCarriedMessageBytes*2)})
	if len(got) > maxCarriedMessageBytes+1024 || !strings.Contains(got, "[message cut]") || strings.Contains(got, "ancient") {
		t.Errorf("an oversized message gave %d bytes", len(got))
	}
	if carriedMessages(nil) != "" {
		t.Error("no messages still produced a header")
	}
}

func TestStoredCalibration(t *testing.T) {
	l := &chatLog{at: wakeStart}
	l.patrolStart(1)
	l.patrolEnd(1, nil)
	history, err := replayHistory(context.Background(), l.entries, "")
	if err != nil {
		t.Fatal(err)
	}
	with := func(c TurnSummaryContent) []HistoryEntry {
		out := slices.Clone(l.entries)
		out[len(out)-1] = mustEntry("assistant", "turn_summary", c)
		return out
	}
	if got := storedCalibration(with(TurnSummaryContent{Model: wakeModel, TokenRate: 2.5, PromptTokensLastStep: 9}), history, wakeModel); got.Rate != 2.5 || got.PromptTokens != 0 || got.Model != wakeModel {
		t.Errorf("stored rate: %+v", got)
	}
	// A turn from before rates were stored: its last call carried everything
	// but the answer.
	want := agentcore.EstimateHistoryTokens(history[:len(history)-1], wakeModel)
	if got := storedCalibration(with(TurnSummaryContent{Model: wakeModel, PromptTokensLastStep: 50_000}), history, wakeModel); got.PromptTokens != 50_000 || got.HistoryTokens != want {
		t.Errorf("legacy turn: %+v, want %d history tokens", got, want)
	}
	if got := storedCalibration(with(TurnSummaryContent{Model: "google/gemini-3.8-flash", TokenRate: 4}), history, wakeModel); got.Rate != 0 || got.PromptTokens != 0 {
		t.Errorf("a turn on another model gave %+v", got)
	}
}

// Turning full_history on after cold wakes brings the earlier history back,
// once: that run and every turn after it replay it whole, and nothing is
// rewritten again until a run without the setting wakes cold.
func TestFullHistoryRestoresWhatEarlierWakesRewrote(t *testing.T) {
	full := func(in *TurnInput) { in.PatrolFullHistory = true }
	for _, carry := range []bool{false, true} {
		t.Run(fmt.Sprintf("carry-forward=%v", carry), func(t *testing.T) {
			var record *CarryForward
			if carry {
				record = &CarryForward{Text: compactionSummaryPrefix + "] record"}
			}
			l := &chatLog{at: wakeStart}
			l.human("Watch deal 7.", "I will.")
			for run := 1; run <= 2; run++ {
				l.patrolStart(run)
				l.patrolEnd(run, record)
			}
			l.at = l.at.Add(6 * time.Hour)
			_, entry := wakeAt(t, l, 3, l.at, nil)
			if storedWake(t, entry) == nil {
				t.Fatal("the cold wake rewrote nothing")
			}
			l.entries = append(l.entries, entry)
			l.patrolEnd(3, record)
			// The rewritten run compacted: its counts and its summary belong to
			// the rewritten history.
			l.add("user", "text", TextContent{Text: "carry on", RuntimeToday: l.at.Format("2006-01-02")})
			l.add("assistant", "text", TextContent{Text: "ok"})
			l.add("assistant", "turn_summary", TurnSummaryContent{Model: wakeModel, Compactions: []agentcore.CompactionRecord{
				{Head: 1, Removed: 2, Summary: compactionSummaryPrefix + "] summary of a rewritten history"},
			}})

			// The cache is still warm: the setting is honored all the same.
			sent, entry := wakeAt(t, l, 4, l.at.Add(time.Minute), full)
			if wake := storedWake(t, entry); wake == nil || *wake != (WakeRecord{FullHistory: true}) {
				t.Fatalf("wake record = %+v, want the restoration", wake)
			}
			for run := 1; run <= 3; run++ {
				if text, _, _ := toolResultTextFor(t, sent, fmt.Sprintf("read-%d", run)); text != reportTable(run) {
					t.Errorf("run %d's result is not whole: %.80q", run, text)
				}
			}
			if messageText(sent[0]) != "Watch deal 7." || strings.Contains(strings.Join(wire(t, sent), "\n"), "summary of a rewritten history") {
				t.Error("the start of the chat was not restored")
			}
			l.entries = append(l.entries, entry)
			assertReplaysPrefix(t, sent, l.entries)
			l.patrolEnd(4, record)
			assertReplaysPrefix(t, sent, l.entries)

			// Another run with the setting only appends.
			l.at = l.at.Add(6 * time.Hour)
			sent5, entry := wakeAt(t, l, 5, l.at, full)
			if wake := storedWake(t, entry); wake != nil {
				t.Fatalf("a second restoration was recorded: %+v", wake)
			}
			l.entries = append(l.entries, entry)
			l.patrolEnd(5, record)
			assertReplaysPrefix(t, sent, l.entries)
			assertReplaysPrefix(t, sent5, l.entries)

			// Off again: the next cold wake rewrites, and can be undone again.
			l.at = l.at.Add(6 * time.Hour)
			sent6, entry := wakeAt(t, l, 6, l.at, nil)
			if wake := storedWake(t, entry); wake == nil || wake.FullHistory {
				t.Fatalf("wake record = %+v, want a rewrite", wake)
			}
			l.entries = append(l.entries, entry)
			l.patrolEnd(6, record)
			assertReplaysPrefix(t, sent6, l.entries)
			sent7, entry := wakeAt(t, l, 7, l.at, full)
			if text, _, _ := toolResultTextFor(t, sent7, "read-1"); text != reportTable(1) {
				t.Error("the second restoration left run 1 out")
			}
			l.entries = append(l.entries, entry)
			l.patrolEnd(7, record)
			assertReplaysPrefix(t, sent7, l.entries)
		})
	}
}

// A compaction made after a restoration is of the restored history, so it
// still applies when a later run restores again.
func TestRestorationKeepsCompactionsOfTheRestoredHistory(t *testing.T) {
	full := func(in *TurnInput) { in.PatrolFullHistory = true }
	l := &chatLog{at: wakeStart}
	for run := 1; run <= 2; run++ {
		l.patrolStart(run)
		l.patrolEnd(run, nil)
	}
	for run := 3; run <= 5; run++ {
		l.at = l.at.Add(6 * time.Hour)
		var change func(*TurnInput)
		if run != 3 && run != 5 {
			change = full
		}
		_, entry := wakeAt(t, l, run, l.at, change)
		l.entries = append(l.entries, entry)
		l.patrolEnd(run, nil)
		if run == 4 {
			l.add("assistant", "turn_summary", TurnSummaryContent{Model: wakeModel, Compactions: []agentcore.CompactionRecord{
				{Head: 1, Removed: 2, Summary: compactionSummaryPrefix + "] summary of the whole history"},
			}})
		}
	}
	sent, entry := wakeAt(t, l, 6, l.at, full)
	if !strings.Contains(strings.Join(wire(t, sent), "\n"), "summary of the whole history") {
		t.Error("a compaction of the restored history was dropped")
	}
	l.entries = append(l.entries, entry)
	assertReplaysPrefix(t, sent, l.entries)
}
