package agentcore

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"charm.land/fantasy"

	trunc "github.com/ElcanoTek/fleet/internal/truncate"
)

// Cold-wake elision for chat patrols (docs/PATROL-COST-CONTROLS.md).
//
// A patrol that wakes after the provider's prompt cache has expired pays the
// full input price for its whole history whatever that history says, so this
// is the one moment a rewrite of old messages costs nothing extra. The bulky
// tool results from before the previous patrol run are replaced with one-line
// stubs; the previous run, all human and assistant text and every tool call
// stay as they were.
//
// Unlike a scheduled run's elision (checkpoint_elision.go) this one has to
// survive the run: the next turn replays the history from the database, and a
// history that came back unshortened would miss the cache the wake just wrote.
// So the driver stores WHERE the wake cut (a HistoryAnchor, never content),
// and replay calls ElideBeforeAnchor at the same place. The stub is a pure
// function of the call and its result, so both produce the same bytes. A
// change to anything below that alters a stub's bytes costs each live patrol
// chat one uncached turn after the deploy, and nothing else.

const (
	// wakeElisionMinBytes is the smallest result worth a stub. It is far above
	// the largest stub, so a stub is never shortened again.
	wakeElisionMinBytes = 2 * 1024
	// wakeStubArgRunes bounds the call's arguments as a stub repeats them.
	wakeStubArgRunes = 200
	// approvalOutcomePrefix opens the outcome of an approval card settled after
	// its turn (agent.approvalOutcomeNote). It can arrive after the wake that
	// elided its neighbours and is the only record of what a person decided, so
	// it is never shortened.
	approvalOutcomePrefix = "[Fleet: approval outcome."
	// wakeStubPrefix opens every stub.
	wakeStubPrefix = "[Fleet: earlier tool result shortened]"
)

const wakeStubRecovery = "This result is from before the previous patrol run and was shortened when the patrol woke up, to save cost. The call itself is done. " +
	"If you need the data, read it again; do not repeat a call that changed something just to see its result."

// HistoryAnchor names one user message in a replayed history by the length and
// hash of the text it starts with. It holds no content, so it can sit on a
// record every reader of a shared chat receives. It is compared with the start
// of a message because a message can be followed by context fleet added, which
// is not the same for every participant's replay.
type HistoryAnchor struct {
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// NewHistoryAnchor anchors to a user message that starts with text.
func NewHistoryAnchor(text string) HistoryAnchor {
	text = strings.TrimRight(text, "\n")
	sum := sha256.Sum256([]byte(text))
	return HistoryAnchor{Bytes: len(text), SHA256: hex.EncodeToString(sum[:])}
}

// index is the last message a names, or -1.
func (a HistoryAnchor) index(messages []fantasy.Message) int {
	if a.Bytes <= 0 {
		return -1
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != fantasy.MessageRoleUser {
			continue
		}
		text := messageText(messages[i])
		if len(text) >= a.Bytes && NewHistoryAnchor(text[:a.Bytes]) == a {
			return i
		}
	}
	return -1
}

// WakeElision is what ElideBeforeAnchor did.
type WakeElision struct {
	Messages []fantasy.Message
	Stubs    int
	// SavedTokens is in the estimator's tokens.
	SavedTokens int
}

// ElideBeforeAnchor replaces every bulky tool result before the anchored
// message with its stub. An anchor that is not in the history (a compaction
// summarized it away) changes nothing. The input is never written.
func ElideBeforeAnchor(messages []fantasy.Message, anchor HistoryAnchor) WakeElision {
	res := WakeElision{Messages: messages}
	end := anchor.index(messages)
	var out []fantasy.Message
	for mi := 0; mi < end; mi++ {
		var parts []fantasy.MessagePart
		for pi, part := range messages[mi].Content {
			p, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok {
				continue
			}
			call, _ := callBefore(messages, mi, pi, p.ToolCallID)
			stub, ok := wakeStub(call, p.Output)
			if !ok {
				continue
			}
			if parts == nil {
				parts = append([]fantasy.MessagePart(nil), messages[mi].Content...)
			}
			before := estimateToolResultTokens(p.Output)
			p.Output = replaceToolResultOutput(p.Output, stub)
			parts[pi] = p
			res.Stubs++
			res.SavedTokens += before - estimateToolResultTokens(p.Output)
		}
		if parts != nil {
			if out == nil {
				out = append([]fantasy.Message(nil), messages...)
			}
			out[mi].Content = parts
		}
	}
	if out != nil {
		res.Messages = out
	}
	return res
}

// wakeStub is the stub for one tool result, or ok=false when it stays: small,
// media, the run's plan, a skill file (instructions, not data), or a person's
// decision on an approval card.
func wakeStub(call fantasy.ToolCallPart, output fantasy.ToolResultOutputContent) (string, bool) {
	if elisionKeptTools[call.ToolName] || keepsSkillFileRead(call, output) {
		return "", false
	}
	if _, isMedia := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](output); isMedia {
		return "", false
	}
	text, ok := toolResultOutputText(output)
	if !ok || len(text) < wakeElisionMinBytes || strings.HasPrefix(text, approvalOutcomePrefix) {
		return "", false
	}
	size, artifact, _ := existingEnvelopeMetadata(text)
	if size <= 0 {
		size = len(text)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\ntool: %s\n", wakeStubPrefix, boundedToolName(bridgedToolName(call.ToolName, call.Input)))
	if args := strings.Join(strings.Fields(call.Input), " "); args != "" && args != "{}" {
		fmt.Fprintf(&b, "arguments: %s\n", trunc.Runes(args, wakeStubArgRunes, "…"))
	}
	fmt.Fprintf(&b, "original_bytes: %d\n", size)
	if artifact != "" {
		fmt.Fprintf(&b, "artifact_path: %s (read it with view_file)\n", artifact)
	}
	b.WriteString(wakeStubRecovery)
	return b.String(), true
}
