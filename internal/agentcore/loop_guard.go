package agentcore

import (
	"fmt"
	"regexp"
	"strings"
)

// The bridge executes a second governed call. Count the inner outcome once,
// but still account for corrections which never reached a target.
type bridgeDispatchKey struct{}

type failureStreak struct {
	signature string
	count     int
}

// Match JSON keys before volatile tokens so even numeric field names survive.
// Keep quoted prose: the message is often the only distinction between errors.
var volatileErrorPart = regexp.MustCompile(`(?i)"(?:\\.|[^"\\])*"\s*:|` +
	`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d[.0-9Z:+-]*|` +
	`[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}|` +
	`(?:https?://|/|[a-z]:\\)[^\s"']+|\b(?:0x)?[a-f0-9]{8,}\b|` +
	`\b[a-z0-9_-]{12,}\b|[0-9]+`)
var quotedIdentifier = regexp.MustCompile(`(?i)\b(file|path|id|identifier)\s+(?:\d+\s+)?["'][^"'\s]+["']`)

func failureSignature(result string) string {
	text := quotedIdentifier.ReplaceAllString(headTailPreview(result, 2048), "$1 #")
	return volatileErrorPart.ReplaceAllStringFunc(text, func(token string) string {
		if token[0] == '"' {
			return token
		}
		// Long English words are not opaque IDs. Normalize mixed letters and
		// digits together so changing the alphabetic part doesn't split a streak.
		if len(token) >= 12 && !strings.ContainsAny(token, "0123456789/\\") && strings.Trim(token, "abcdefABCDEF") != "" {
			return token
		}
		return "#"
	})
}

var retryTiming = regexp.MustCompile(`(?i)retry[-_ ]after|\b429\b`)

func (o *orchestrationState) failureGuidance(tool, input, result string, success bool) string {
	name := bridgedToolName(tool, input)
	result = strings.TrimSpace(result)
	if strings.HasPrefix(result, "PREVIEW_DISPLAYED") || strings.HasPrefix(result, "APPROVAL_REQUIRED") {
		return ""
	}
	// Bound parsing just as the policy result recorder does.
	if len(result) > maxDealOutcomesBytes {
		result = headTailPreview(result, maxDealOutcomesBytes)
	}
	ok := classifyActionResult(name, result, success) == ActionSucceeded
	if ok && reportsAsyncInProgress(result) || !ok && retryTiming.MatchString(result) {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ok {
		for key, state := range o.failures {
			if key == name && state.count < 6 || key != name && state.count >= 6 {
				delete(o.failures, key)
			}
		}
		return ""
	}
	if o.failures == nil {
		o.failures = map[string]failureStreak{}
	}
	sig := failureSignature(result)
	state := o.failures[name]
	if state.count >= 6 {
		return ""
	}
	if state.signature != sig {
		state = failureStreak{signature: sig}
	}
	state.count++
	o.failures[name] = state
	switch state.count {
	case 3:
		return fmt.Sprintf("%s failed three times with the same error. Inspect the parameter schema or change strategy before retrying.", name)
	case 6:
		return failureBlock(name)
	}
	return ""
}

func failureBlock(name string) string {
	return fmt.Sprintf("LOOP_GUARD: %s failed six times. Blocked until another tool succeeds or a new user turn begins.", name)
}

// Keep the wrapper and inner histories separate so dispatch never consumes
// two positions in the same window. Async repeats use their own poll budget.
type callWindow [12]string

func (w *callWindow) repeated(key, previousKey string, repeats int) bool {
	copy(w[:], w[1:])
	w[len(w)-1] = key
	n := 0
	for _, previous := range w {
		if previous == key {
			n++
		}
	}
	// Defer to the existing consecutive guard for its more specific message.
	return n >= 4 && (key != previousKey || repeats < maxConsecutiveIdenticalCalls)
}
