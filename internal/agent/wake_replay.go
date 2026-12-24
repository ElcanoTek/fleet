package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	trunc "github.com/ElcanoTek/fleet/internal/truncate"
)

// What a chat patrol replays when it wakes (docs/PATROL-COST-CONTROLS.md).
//
// A patrol that wakes after the provider's prompt cache has expired pays the
// full input price for everything it is sent, so it is sent less: either the
// carry-forward record the last run left, with the last report and the
// messages people sent, or, when there is no usable record, the history with
// the bulky tool results from before the previous run shortened.
//
// The rewrite is decided once, by the waking turn, and recorded on that turn's
// message (WakeRecord, committed before its first provider call). Replay
// applies it at that message with the same code, so the wake's own later
// steps, the turns after it and a retry after a crash all send the same bytes
// and keep the cache the wake wrote. Nothing stored is changed: the transcript
// people see is the whole conversation.

// promptCacheLifetime is how long after a conversation's last turn its cached
// prompt is taken to be gone. Providers keep one from five minutes to an hour;
// past the longest, a rewrite cannot cost a cache hit.
const promptCacheLifetime = time.Hour

const (
	// minWakeElisionSavings is the least a wake must save, in estimated
	// tokens, to shorten anything.
	minWakeElisionSavings = 4_000
	// maxCarriedMessages and maxCarriedMessageBytes bound the messages quoted
	// beside a carry-forward record, newest kept.
	maxCarriedMessages     = 10
	maxCarriedMessageBytes = 16 * 1024
)

// WakeRecord says how a patrol's wake rewrote the history ahead of its
// message. One field is set.
type WakeRecord struct {
	// CarryForward: the run started from the latest carry-forward record.
	CarryForward bool `json:"carry_forward,omitempty"`
	// ElideBefore: bulky tool results before this message, the previous patrol
	// run's, were shortened.
	ElideBefore *agentcore.HistoryAnchor `json:"elide_before,omitempty"`
	// FullHistory: the patrol rereads the whole chat, so the rewrites of every
	// wake before this message were undone, for this run and the turns after it.
	FullHistory bool `json:"full_history,omitempty"`
}

// carriedMessagesHeader opens the message that quotes what people sent. The
// quotes sit in one message because each on its own would read as a request
// still to be answered.
const carriedMessagesHeader = "[Fleet: recent messages in this chat, word for word, oldest first. They were answered in earlier turns; use them for what was asked and decided, and do not answer them again.]"

// wakeState is what replay knows, at one point of the history, that a patrol
// waking there could start from.
type wakeState struct {
	// patrol is the text of the latest patrol message, turnStart the index of
	// the message that opened the latest turn, report the assistant text since
	// that turn's last tool call.
	patrol    string
	turnStart int
	report    []string
	// people are the messages sent to the chat by people.
	people []string
	carry  *carrySnapshot
	// rewritten: an earlier wake's rewrite is part of the replayed history.
	// skipping: one was left out, and what follows was built on it.
	rewritten, skipping bool
	// restoredBefore is the index before which no rewrite is applied.
	restoredBefore int

	// sel and end are set when the replay is complete.
	sel toolResultSelection
	end int
}

// carrySnapshot is a carry-forward record with the state of the replay where
// it was written.
type carrySnapshot struct {
	record       CarryForward
	summaryIdx   int
	turnStart    int
	outLen       int
	instructions string
	report       string
	people       int
}

func (w *wakeState) noteUser(c TextContent, idx int, steer bool) {
	if c.Kind == "" || c.Kind == InputKindAdminMessage {
		text := strings.TrimSpace(c.Text)
		if n := len(c.Images); n > 0 {
			text += "\n(sent with images, not shown again here)"
		}
		if text != "" {
			w.people = append(w.people, text)
		}
	}
	w.report = nil
	if steer {
		return
	}
	w.turnStart = idx
	if c.Kind == InputKindChatPatrol {
		w.patrol = c.Text
	}
}

func (w *wakeState) noteAssistantText(text string) {
	if strings.TrimSpace(text) != "" {
		w.report = append(w.report, text)
	}
}

func (w *wakeState) noteToolCall() { w.report = nil }

// noteCompaction drops a record written before a compaction: the messages it
// is counted against are gone.
func (w *wakeState) noteCompaction() { w.carry = nil }

func (w *wakeState) noteCarryForward(record CarryForward, summaryIdx, outLen int) {
	if strings.TrimSpace(record.Text) == "" || w.patrol == "" {
		return
	}
	w.carry = &carrySnapshot{
		record: record, summaryIdx: summaryIdx, turnStart: w.turnStart, outLen: outLen,
		instructions: w.patrol, report: strings.Join(w.report, "\n\n"), people: len(w.people),
	}
}

// replay applies a stored wake, or passes over it when a later run undid it.
// After one that itself restored the history, what follows was built on the
// history as replayed.
func (w *wakeState) replay(out []fantasy.Message, rec WakeRecord, idx int, sel toolResultSelection, deferred map[int][][]fantasy.Message) []fantasy.Message {
	if idx < w.restoredBefore || rec.FullHistory {
		w.skipping = !rec.FullHistory
		return out
	}
	return w.apply(out, rec, idx, sel, deferred)
}

// restoredBefore is the index before which no wake's rewrite is applied: the
// end of entries for a run that restores them all, else the latest message
// that did.
func restoredBefore(entries []HistoryEntry, all bool) int {
	if all {
		return len(entries)
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type != "text" || entries[i].Role != "user" {
			continue
		}
		var c TextContent
		if json.Unmarshal(entries[i].Content, &c) == nil && c.Wake != nil && c.Wake.FullHistory {
			return i
		}
	}
	return 0
}

// apply rewrites out, the history ahead of the patrol message at idx, as the
// wake recorded.
func (w *wakeState) apply(out []fantasy.Message, rec WakeRecord, idx int, sel toolResultSelection, deferred map[int][][]fantasy.Message) []fantasy.Message {
	w.rewritten = true
	switch {
	case rec.CarryForward && w.carry != nil:
		out = w.carry.messages(out, w.people, idx, sel, deferred)
		w.carry = nil
	case rec.ElideBefore != nil:
		out = agentcore.ElideBeforeAnchor(out, *rec.ElideBefore).Messages
	}
	return out
}

// messages is the history a run starts from when it uses the record: the
// patrol's instructions, the record, what people said, the last report, then
// everything after the record as it was.
//
// An approval card settled after the record was written is not in it, and its
// call is in the part the record replaces. The call and its outcome are put
// back behind the report; one settled after the wake is deferred to where its
// outcome was stored (as applyTurnSummaryCompactions does), so what the wake
// already sent does not change.
func (c *carrySnapshot) messages(out []fantasy.Message, people []string, wakeIdx int, sel toolResultSelection, deferred map[int][][]fantasy.Message) []fantasy.Message {
	replaced, after := out[:c.outLen], out[c.outLen:]
	next := []fantasy.Message{
		fantasy.NewUserMessage(c.instructions),
		fantasy.NewUserMessage(c.record.Text),
	}
	if quoted := carriedMessages(people[:c.people]); quoted != "" {
		next = append(next, fantasy.NewUserMessage(quoted))
	}
	if strings.TrimSpace(c.report) != "" {
		next = append(next, fantasy.Message{
			Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: c.report}},
		})
	}
	for _, callID := range sel.callsByResult() {
		resIdx := sel.chosenIdx[callID]
		sameTurn := sel.chosenOOO[callID] && sel.firstSummaryIdx[callID] == c.summaryIdx
		if !sel.isOutOfBandResolution[callID] || strings.HasPrefix(sel.chosen[callID].Text, approvalPlaceholderPrefix) ||
			(resIdx <= c.turnStart && !sameTurn) || hasToolCallIDInMessages(after, callID) {
			continue
		}
		pair, ok := extractSingleToolExchange(replaced, callID)
		switch {
		case !ok:
		case resIdx > wakeIdx:
			deferred[resIdx] = append(deferred[resIdx], pair)
		default:
			next = append(next, pair...)
		}
	}
	return append(next, after...)
}

// callsByResult is every answered call, in the order the chosen results were
// stored.
func (sel toolResultSelection) callsByResult() []string {
	ids := make([]string, 0, len(sel.chosenIdx))
	for id := range sel.chosenIdx {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if d := sel.chosenIdx[a] - sel.chosenIdx[b]; d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return ids
}

// carriedMessages quotes the newest messages people sent, whole, within the
// bounds. Only a single message larger than the whole allowance is cut.
func carriedMessages(people []string) string {
	first, size := len(people), 0
	for first > 0 && len(people)-first < maxCarriedMessages {
		n := len(people[first-1])
		if size+n > maxCarriedMessageBytes && size > 0 {
			break
		}
		size += n
		first--
	}
	if first == len(people) {
		return ""
	}
	var b strings.Builder
	b.WriteString(carriedMessagesHeader)
	for _, text := range people[first:] {
		b.WriteString("\n\n<<<\n" + trunc.Clamp(text, maxCarriedMessageBytes, "\n…[message cut]") + "\n>>>")
	}
	return b.String()
}

// planWake decides how a patrol waking at now rewrites history, or returns nil
// to send it as it is: another kind of turn, a cache that may still be warm, or
// nothing worth rewriting. A patrol set to keep its full history never gets a
// rewrite, and undoes what earlier wakes rewrote whether or not the cache is
// warm.
func planWake(in TurnInput, history []fantasy.Message, state wakeState, now time.Time) *WakeRecord {
	if in.InputKind != InputKindChatPatrol {
		return nil
	}
	if in.PatrolFullHistory {
		if state.rewritten {
			return &WakeRecord{FullHistory: true}
		}
		return nil
	}
	if !cacheExpired(in.History, now) {
		return nil
	}
	if state.carry != nil {
		return &WakeRecord{CarryForward: true}
	}
	if state.patrol == "" {
		return nil
	}
	anchor := agentcore.NewHistoryAnchor(state.patrol)
	if agentcore.ElideBeforeAnchor(history, anchor).SavedTokens < minWakeElisionSavings {
		return nil
	}
	return &WakeRecord{ElideBefore: &anchor}
}

// cacheExpired reports whether the conversation's last turn ended longer ago
// than a prompt cache lives. A history without times is taken as warm.
func cacheExpired(history []HistoryEntry, now time.Time) bool {
	for i := len(history) - 1; i >= 0; i-- {
		switch history[i].Type {
		case "turn_summary", "text", entryTypeToolCall, "reasoning", "summary":
			at := history[i].CreatedAt
			return at > 0 && now.Sub(time.Unix(at, 0)) > promptCacheLifetime
		}
	}
	return false
}
