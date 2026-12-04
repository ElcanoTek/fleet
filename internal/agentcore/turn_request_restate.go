package agentcore

// Post-compaction restatement of the run's own request.
//
// Both compaction paths keep only the history's first message verbatim
// (compactionHeadLen) and summarize the oldest part after it. In a chat the
// history is every earlier turn plus this turn's message, so that first
// message is the conversation's FIRST question — possibly days old — while
// this turn's question sits after it and is summarized away once a long turn
// compacts. The model then sees the old question verbatim and the current one
// only as the summarizer's paraphrase, and it answers the old one: the forced
// final answer ("Write your complete response to my request now") has no
// other request left to read. In production this answered a chat's third,
// fourth and fifth questions with the reply to its first question.
//
// So the run notes its request when it starts (noteTurnRequest) and, whenever
// a compaction leaves no verbatim copy of it in what survives, spliceCompaction
// inserts one right after the summary. The copy is run-local, like the plan
// re-announcement: it is never persisted and never counted in a
// CompactionRecord, so a replay on a later turn finds the same cut — and a
// later turn carries its own request at the end of its history.

import (
	"fmt"
	"strings"

	"charm.land/fantasy"
)

// turnRequestRestatePrefix tags the post-compaction restatement so a later
// compaction drops a stale copy before inserting a fresh one, and so
// isRunLocalMessage recognizes it by content.
const turnRequestRestatePrefix = "[current request, restated after compaction"

// maxTurnRequestRestateBytes bounds the restated copy. A request is normally
// a few lines; the bound only stops a pasted document from doubling the
// pressure the compaction is relieving.
const maxTurnRequestRestateBytes = 32 * 1024

// engineAuthoredUserPrefixes are the openings of the user-role messages the
// engine (not the user) writes into a run's history: the runtime-date and
// working-directory tails (datewindow.go, workdir_tail.go), a compaction
// summary, and the post-compaction re-announcements. None of them is the
// request a run answers.
var engineAuthoredUserPrefixes = []string{
	"## Runtime today (authoritative)",
	"## Working directory (this run)",
	compactionSummaryPrefix,
	planReannouncePrefix,
	turnRequestRestatePrefix,
}

// turnRequestFrom returns the text of the run's request: the last user
// message of the seed history that carries text and is not engine-authored
// context. Empty when there is none.
func turnRequestFrom(seed []fantasy.Message) string {
	for i := len(seed) - 1; i >= 0; i-- {
		m := seed[i]
		if m.Role != fantasy.MessageRoleUser {
			continue
		}
		text := messageText(m)
		if strings.TrimSpace(text) == "" || isEngineAuthoredUserText(text) {
			continue
		}
		return text
	}
	return ""
}

func isEngineAuthoredUserText(text string) bool {
	for _, prefix := range engineAuthoredUserPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// noteTurnRequest records the run's request from its seed history (the
// driver's input, before any hook output or engine tail is appended).
func (e *engine) noteTurnRequest(seed []fantasy.Message) {
	if e == nil {
		return
	}
	e.turnRequest = turnRequestFrom(seed)
}

// turnRequestRestateText is the message a compaction inserts after its
// summary: the run's request verbatim, or "" when the run noted none or a
// user message carrying it still survives in head or kept.
func (e *engine) turnRequestRestateText(head, kept []fantasy.Message) string {
	if e == nil || strings.TrimSpace(e.turnRequest) == "" {
		return ""
	}
	request := e.turnRequest
	if containsUserText(head, request) || containsUserText(kept, request) {
		return ""
	}
	if len(request) > maxTurnRequestRestateBytes {
		request = strings.ToValidUTF8(request[:maxTurnRequestRestateBytes], "") + "\n…[request truncated]"
	}
	return fmt.Sprintf(
		"%s] Earlier messages were summarized above. This is the user's latest message, verbatim: the request this turn must answer. Answer it, not an earlier question from the conversation.\n\n%s",
		turnRequestRestatePrefix, request)
}

func containsUserText(messages []fantasy.Message, text string) bool {
	for _, m := range messages {
		if m.Role == fantasy.MessageRoleUser && messageText(m) == text {
			return true
		}
	}
	return false
}

// dropTurnRequestRestateMessages filters earlier restatements out of a kept
// slice so repeated compactions leave at most one live copy. Copies rather
// than filtering in place, for the same reason as dropPlanReannounceMessages.
func dropTurnRequestRestateMessages(messages []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(messages))
	for _, m := range messages {
		if isTurnRequestRestateMessage(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func isTurnRequestRestateMessage(m fantasy.Message) bool {
	if m.Role != fantasy.MessageRoleUser {
		return false
	}
	tp, ok := fantasy.AsMessagePart[fantasy.TextPart](firstPart(m))
	return ok && strings.HasPrefix(tp.Text, turnRequestRestatePrefix)
}
