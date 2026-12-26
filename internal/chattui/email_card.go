package chattui

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/truncate"
)

// An email's frozen arguments carry its whole body, often kilobytes of HTML on
// one JSON line, which pushed the conversation off the screen. The terminal
// cards show an email with its long fields shortened; /approvals full prints
// the complete snapshot (docs/LIVE-QA-HARDENING.md).
//
// Email cards only. The tail of a bash command, a scheduled prompt or a page to
// deploy is what a reviewer must not miss, so every other tool keeps the
// complete review. This is display only: approval still requires a complete
// snapshot, and the arguments that execute are never touched.

const (
	// emailFieldMax is the longest string an email card prints whole, in runes.
	emailFieldMax = 300
	// emailFieldPreview is how much of a longer plain-text one it prints.
	emailFieldPreview = 200
)

// workspaceDirPrefix matches a conversation's directory on the server: the
// production root with any id, or any other workspace root with a UUID. An id
// starts with a letter or digit, so ".." is never taken for one.
var workspaceDirPrefix = regexp.MustCompile(
	`(?i)/var/lib/fleet/workspace/[a-z0-9][a-z0-9_-]*/` +
		`|(?:/[a-z0-9._-]+)*/workspace/[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/`)

func sendEmailTool(tool string) bool {
	return tool == "send_email" || strings.HasSuffix(tool, "_send_email")
}

// cardReview is the review a terminal card shows: frozenApprovalReview, with an
// email's long fields and server paths shortened.
func cardReview(a pendingApproval) string {
	if !a.reviewComplete() || (!sendEmailTool(a.tool) && !previewCard(a.tool)) {
		return frozenApprovalReview(a)
	}
	shortened := false
	args := make(map[string]any, len(a.frozenArgs))
	for k, v := range a.executionArgs() {
		args[k] = shortenEmailValue(k, v, &shortened)
	}
	if !shortened {
		return frozenApprovalReview(a)
	}
	text, err := reviewJSON(args)
	if err != nil {
		return frozenApprovalReview(a)
	}
	return "Email review (shortened for display; /approvals full " + sanitizeTerminal(a.id) +
		" prints the complete arguments that will execute):\n" + text
}

// shortenEmailValue returns a display copy of v, the value of field key. It
// builds new maps and slices: v is part of the frozen snapshot.
func shortenEmailValue(key string, v any, shortened *bool) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = shortenEmailValue(k, e, shortened)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = shortenEmailValue(key, e, shortened)
		}
		return out
	case string:
		return shortenEmailString(key, t, shortened)
	default:
		return v
	}
}

func shortenEmailString(key, s string, shortened *bool) string {
	display := workspaceDirPrefix.ReplaceAllString(s, "")
	if display != s {
		*shortened = true
	}
	n := utf8.RuneCountInString(s)
	if n <= emailFieldMax || envelopeField(key) {
		return display
	}
	*shortened = true
	if htmlField(key, s) {
		return fmt.Sprintf("[HTML body, %d chars — preview on web UI]", n)
	}
	return truncate.Runes(display, emailFieldPreview, "") + fmt.Sprintf("… [%d chars in all]", n)
}

// envelopeField reports a field that says who gets the email, what it is called
// or which files go with it. Those print whole at any length: a recipient past
// the cut would be one the reviewer approved without seeing.
func envelopeField(key string) bool {
	key = strings.ToLower(key)
	for _, prefix := range []string{"to", "cc", "bcc", "from", "reply", "recipient", "subject", "attachment", "inline_attachment", "path", "file"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func htmlField(key, s string) bool {
	if strings.Contains(strings.ToLower(key), "html") {
		return true
	}
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
}
