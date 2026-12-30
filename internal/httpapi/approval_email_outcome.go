package httpapi

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// An email provider that refuses an email answers its tool call normally, with
// the refusal in the answer ({"status_code":400,"error":"…"}). The call did
// not fail, so nothing but the answer says the email did not go out. This file
// is the one place the server reads that; emailSendAnswer.ts is the web's, and
// testdata/contracts/email-send-results.json pins the two to each other.
//
// agentcore reads the same answers for a run's accounting (classifyActionResult,
// sendEmailSucceeded), and differs on purpose. It reads any tool's result, so
// it takes any "error" but null and "" as a failure, and an explicit
// "success": true over an "error" beside it; and it counts only a numeric
// status_code, since a wrong guess there changes what a run may do next. Here a
// person is told whether their email went out: an "error" that is false or
// empty is none, one with something in it is a refusal whatever stands beside
// it, and a status written as text counts.

// emailSendRefused reports whether text is the answer of an email sender,
// called through toolName, that says the email did not go out.
func emailSendRefused(toolName, text string) bool {
	if !agentcore.IsOutboundEmailTool(toolName) {
		return false
	}
	refused, _ := readEmailSendAnswer(text)
	return refused
}

// emailRefusalOpen reports whether a refusal leaves open whether the email went
// out: a provider's error of its own (5xx) may come after it took the message.
func emailRefusalOpen(text string) bool {
	refused, status := readEmailSendAnswer(text)
	return refused && status >= 500
}

// readEmailSendAnswer reads an email sender's answer: whether it says the email
// did not go out, and the provider's status, 0 when it gives none.
func readEmailSendAnswer(text string) (refused bool, status int) {
	// A map, not a struct: a struct field also takes a name in another case,
	// which the web's reading does not.
	var p map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &p) != nil {
		return false, 0
	}
	status, hasStatus := emailAnswerStatus(p["status_code"])
	var success *bool
	if json.Unmarshal(p["success"], &success) != nil {
		success = nil
	}
	return emailAnswerHasError(p["error"]) || (success != nil && !*success) || (hasStatus && (status < 200 || status >= 300)), status
}

// emailAnswerStatus reads status_code: a number, or text that starts with a
// three-digit status ("400", "400 Bad Request").
func emailAnswerStatus(raw json.RawMessage) (int, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return 0, false
	}
	switch v := v.(type) {
	case float64:
		return int(v), true
	case string:
		code, _, _ := strings.Cut(strings.TrimSpace(v), " ")
		n, err := strconv.ParseUint(code, 10, 16)
		return int(n), err == nil && len(code) == 3
	}
	return 0, false
}

// emailAnswerHasError reports whether an answer's error field says anything.
func emailAnswerHasError(raw json.RawMessage) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case bool:
		return v
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
