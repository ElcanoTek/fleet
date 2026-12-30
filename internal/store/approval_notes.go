package store

import (
	"strings"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// Fleet's own lines under an approved call's result are for the model: what
// the person narrowed, edited or stopped. A person sees those choices on the
// card itself, so every surface a person reads (the card, the transcript, an
// export, the admin view) shows the tool's text without them, and a reader
// that parses it (an email's status, a result card) gets what the tool wrote.

// fleetNoteEnd closes every such line.
const fleetNoteEnd = "(Written by fleet, not the tool.)"

// fleetNoteStarts are the openings of the lines fleet appends to an approved
// call's result. Each line is one paragraph with no line break in it. A new
// one belongs here (TestSplitFleetNotes_KnowsEveryNote).
var fleetNoteStarts = []string{
	"[fleet] The person narrowed this call: ",
	"[fleet] The person edited this email on its card ",
	"[fleet] The person pressed Stop ",
	"[fleet] The person's version of the email body",
}

// SplitFleetNotes splits an approved call's result into the tool's own text and
// the lines fleet appended after it ("" when there are none). Only whole lines
// at the very end count, each kind at most once, so nothing a tool wrote
// before them is taken for fleet's; a text that is one of fleet's messages
// from the start (a crash recovery's) is left as it is.
func SplitFleetNotes(text string) (own, notes string) {
	own = text
	seen := make([]bool, len(fleetNoteStarts))
	for {
		i := strings.LastIndex(own, "\n\n")
		if i < 0 {
			break
		}
		kind := fleetNoteKind(own[i+2:])
		if kind < 0 || seen[kind] {
			break
		}
		seen[kind] = true
		own = own[:i]
	}
	return own, strings.TrimPrefix(text[len(own):], "\n\n")
}

func fleetNoteKind(line string) int {
	if strings.Contains(line, "\n") || !strings.HasSuffix(line, fleetNoteEnd) {
		return -1
	}
	for i, start := range fleetNoteStarts {
		if strings.HasPrefix(line, start) {
			return i
		}
	}
	return -1
}

// PersonResultText is what a person is shown of a settled approval's result.
// Only a call the person narrowed, edited or stopped has fleet's lines.
func (a *Approval) PersonResultText() string {
	if a.NarrowedJSON == "" && a.EmailEditJSON == "" && a.StopRequestedAt == 0 {
		return a.ResultText
	}
	own, _ := SplitFleetNotes(a.ResultText)
	return own
}

// PersonToolResultText is the same for a tool result in a chat's history. The
// row says whether fleet added lines (agent.ToolResultContent.FleetNotes), so
// a tool cannot hide text from the person by writing a line like fleet's.
func PersonToolResultText(c agent.ToolResultContent) string {
	if !c.FleetNotes {
		return c.Text
	}
	own, _ := SplitFleetNotes(c.Text)
	return own
}

// ToolResultOutcomeUnknown reports whether c is an approved call that may have
// taken effect: its result is flagged as an error, since the call reported no
// success, but it is not one (SetApprovalOutcomeUnknown), or a restart cut it
// off (RecoverStrandedApprovals).
func ToolResultOutcomeUnknown(c agent.ToolResultContent) bool {
	return c.IsErr && (strings.HasPrefix(c.Text, ApprovalOutcomeUnknownPrefix) || strings.HasPrefix(c.Text, ApprovalRecoveryOutcome))
}

// EditedEmailResult reports whether c settles an email the person edited on its
// card, so its tool call's arguments are not what was approved.
func EditedEmailResult(c agent.ToolResultContent) bool {
	if !c.FleetNotes {
		return false
	}
	_, notes := SplitFleetNotes(c.Text)
	return strings.Contains("\n\n"+notes, "\n\n"+fleetNoteStarts[1])
}
