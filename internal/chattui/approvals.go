package chattui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ElcanoTek/fleet/internal/croncount"
	"github.com/ElcanoTek/fleet/internal/cronzone"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/truncate"
)

// frozenApprovalReview is the last thing a terminal user sees before a
// decision: the complete execution arguments (ArgsJSON), JSON-escaped so
// C0/C1/ESC/CR and bidi controls cannot drive the TTY. Local schedule_task
// edits are overlaid so the printed object is what the POST will send.
// Incomplete, typed-nil, or truncated snapshots are not a review.
func frozenApprovalReview(a pendingApproval) string {
	if !a.reviewComplete() {
		return "INCOMPLETE frozen argument review: the server did not provide a complete snapshot of the arguments that will execute. Approval is refused."
	}
	text, err := reviewJSON(a.executionArgs())
	if err != nil {
		return "INCOMPLETE frozen argument review: the snapshot could not be encoded. Approval is refused."
	}
	return "Frozen argument review (complete execution args):\n" + text
}

// reviewJSON is args as indented JSON, safe to print. '<', '>' and '&' stay as
// they are: \u003c is for JSON inside HTML, and here it only hides the text.
func reviewJSON(args map[string]any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(args); err != nil {
		return "", err
	}
	return sanitizeTerminalText(strings.TrimSuffix(b.String(), "\n")), nil
}

func (a pendingApproval) reviewComplete() bool {
	return a.frozenPresent && a.frozenComplete && a.frozenArgs != nil
}

func (a pendingApproval) refuseApprove() string {
	if a.executing {
		return ""
	}
	if !a.reviewComplete() {
		return "Refusing to approve: complete frozen arguments are unavailable or truncated. Deny, reload, or wait for a restage."
	}
	if _, err := json.Marshal(a.executionArgs()); err != nil {
		return "Refusing to approve: frozen arguments could not be encoded."
	}
	return ""
}

// executionArgs is the object that will be sent (frozen snapshot plus any
// local schedule_task edits). The server still revalidates edits.
func (a pendingApproval) executionArgs() map[string]any {
	out := make(map[string]any, len(a.frozenArgs)+3)
	for k, v := range a.frozenArgs {
		out[k] = v
	}
	if a.edits == nil {
		return out
	}
	if a.edits.Name != nil {
		out["name"] = *a.edits.Name
	}
	if a.edits.Prompt != nil {
		out["prompt"] = *a.edits.Prompt
	}
	if a.edits.Cron != nil {
		out["cron"] = *a.edits.Cron
	}
	return out
}

// displaySummary is the headline an operator reviews before deciding: the
// server's summary line, unless local schedule_task edits exist — then the
// edited name / prompt / cron are overlaid on a COPY of the server's summary
// map and the line is re-rendered. A stale headline is worse than a plain
// one: it is the human-readable review, and its runs/month cadence warning
// must describe the cron about to be approved. An edited cron re-runs the
// estimate through internal/croncount — the same estimator the server used,
// lifted into a leaf both sides import so the two can never drift — and an
// unparseable edit drops the hint rather than guessing.
func (a pendingApproval) displaySummary() string {
	if a.edits == nil {
		return a.summary
	}
	details := make(map[string]any, len(a.details)+3)
	for k, v := range a.details {
		details[k] = v
	}
	if a.edits.Cron != nil {
		details["cron"] = *a.edits.Cron
		// The server's count describes the PRE-edit schedule; recompute
		// against the edited cron (see the comment above for why the shared
		// estimator is the only acceptable source).
		if n, ok := croncount.EstimateRunsPerMonth(*a.edits.Cron); ok {
			// An int, deliberately: the summary map mixes JSON-decoded
			// float64 (server) with locally computed ints, and the renderer's
			// runsPerMonth accepts both — do NOT cast here and re-narrow it.
			details["runs_per_month"] = n
		} else {
			delete(details, "runs_per_month")
		}
	}
	if a.edits.Name != nil {
		details["name"] = *a.edits.Name
	}
	if a.edits.Prompt != nil {
		details["prompt_preview"] = *a.edits.Prompt
	}
	return approvalSummaryLine(a.tool, details)
}

var errTrailingJSON = errors.New("trailing JSON")

// decodeJSONNumbers decodes one JSON value with json.Number so integers above
// 2^53 and exponent literals survive. A second token is rejected so this is
// not more lenient than json.Unmarshal.
func decodeJSONNumbers(raw []byte, dest any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	var extra json.RawMessage
	switch err := dec.Decode(&extra); err {
	case io.EOF:
		return nil
	case nil:
		return errTrailingJSON
	default:
		return err
	}
}

// parseFrozenArgs copies the server's frozen_args object. Wire JSON (SSE/GET)
// arrives as json.RawMessage and is decoded with json.Number. A missing or
// typed-nil payload is not present (legacy servers); a present object with
// complete:true and an object args is the only approvable snapshot.
func parseFrozenArgs(v any) (args map[string]any, complete, present bool) {
	switch t := v.(type) {
	case nil:
		return nil, false, false
	case json.RawMessage:
		return parseFrozenArgsRaw(t)
	case map[string]any:
		if t == nil {
			return nil, false, false
		}
		return frozenArgsFromMap(t)
	default:
		return nil, false, false
	}
}

func parseFrozenArgsRaw(raw json.RawMessage) (args map[string]any, complete, present bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false, false
	}
	var v any
	if err := decodeJSONNumbers(raw, &v); err != nil {
		return nil, false, true
	}
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return nil, false, true
	}
	return frozenArgsFromMap(m)
}

func frozenArgsFromMap(m map[string]any) (args map[string]any, complete, present bool) {
	complete, _ = m["complete"].(bool)
	raw, hasArgs := m["args"]
	if !hasArgs || raw == nil {
		return nil, false, true
	}
	args, ok := raw.(map[string]any)
	if !ok || args == nil {
		return nil, false, true
	}
	return args, complete, true
}

// approvalSummaryLine renders the server's tool.approval_required summary
// payload as ONE readable line for the terminal. The summary shape is
// tool-specific (built by httpapi.summarizeApprovalInput): known tools get a
// tailored line, anything else falls back to sorted key=value pairs. Display
// only — the staged arguments on the server stay the execution source of
// truth, exactly like the web card.
func approvalSummaryLine(tool string, summary any) string {
	return sanitizeTerminal(formatApprovalSummary(tool, summary))
}

func formatApprovalSummary(tool string, summary any) string {
	m, _ := summary.(map[string]any)
	if m == nil {
		return ""
	}
	if sendEmailTool(tool) {
		tool = "send_email"
	}
	switch tool {
	case "schedule_task":
		name := strField(m, "name")
		when := "runs as soon as a worker is free"
		if cron := strField(m, "cron"); cron != "" {
			when = "cron " + cron
			// The zone the task will be saved with, as `fleet sched task
			// list` prints it (beside every cron, an interval too): the same
			// cron is a different time of day in every zone. An inline
			// CRON_TZ=/TZ= prefix already names the zone it fires in.
			if zone, _, fromPrefix := cronzone.FiresIn(cron, strField(m, "timezone")); zone != "" && !fromPrefix {
				when += " " + zone
			}
			if n, ok := runsPerMonth(m["runs_per_month"]); ok {
				if n >= croncount.CountCap {
					// At the cap the count is a floor, not an estimate — the
					// contract internal/croncount documents and the web card
					// already renders as "1000+". "≈1000" would understate a
					// per-minute cron by more than an order of magnitude.
					when += fmt.Sprintf(" (≥%d runs/month)", n)
				} else {
					when += fmt.Sprintf(" (≈%s/month)", plural.Count(n, "run", "runs"))
				}
			}
		} else if runAt := strField(m, "run_at"); runAt != "" {
			when = "one-time at " + runAt
		}
		line := fmt.Sprintf("%q — %s", name, when)
		if preview := strField(m, "prompt_preview"); preview != "" {
			line += " — " + truncate.Runes(preview, 80, "…")
		}
		return line
	case "manage_tasks":
		action := strField(m, "action")
		match := strField(m, "match")
		if action != "" {
			return truncate.Runes(strings.TrimSpace(action+" "+match), 140, "…")
		}
	case "send_email", "preview_email":
		to := displayValue(m["to"])
		subject := strField(m, "subject")
		if to == "null" && subject == "" {
			return genericSummaryLine(m)
		}
		return fmt.Sprintf("to %s — %q", to, truncate.Runes(subject, 80, "…"))
	case "enable_mcp_connectors":
		if line := connectorsSummaryLine(m); line != "" {
			return line
		}
	case "bash":
		if cmd := strField(m, "command"); cmd != "" {
			return truncate.Runes(cmd, 120, "…")
		}
	case "suggest_advanced_model":
		if slug := strField(m, "recommend_model"); slug != "" {
			return "switch to " + slug
		}
	case "chat_patrol":
		if p, ok := m["patrol"].(map[string]any); ok {
			if line := chatPatrolSummaryLine(p); line != "" {
				return line
			}
		}
	}
	return genericSummaryLine(m)
}

// connectorAccessWords says a connector's access level (httpapi
// connectorAccess) in words.
var connectorAccessWords = map[string]string{
	"read_only":  "read-only",
	"write":      "write-capable",
	"mixed":      "read and write",
	"undeclared": "access not declared",
}

// connectorsSummaryLine is an enable_mcp_connectors card's line: what it
// turns on, what each connector can do, and where.
func connectorsSummaryLine(m map[string]any) string {
	labels, _ := m["labels"].([]any)
	access, _ := m["access"].([]any)
	parts := make([]string, 0, len(labels))
	for i, l := range labels {
		label, _ := l.(string)
		if label == "" {
			continue
		}
		if i < len(access) {
			if level, _ := access[i].(string); connectorAccessWords[level] != "" {
				label += " [" + connectorAccessWords[level] + "]"
			}
		}
		parts = append(parts, label)
	}
	if len(parts) == 0 {
		return ""
	}
	line := "turn on " + strings.Join(parts, ", ")
	if strField(m, "scope") == "conversation" {
		line += " for this conversation"
	}
	if reason := strField(m, "reason"); reason != "" {
		line += " — " + reason
	}
	return truncate.Runes(line, 200, "…")
}

// previewCard reports a card that only shows a draft: it asks for no
// decision, so nothing about it says "approval". Settling it either way
// (/approve or /deny) dismisses it; nothing is ever sent.
func previewCard(tool string) bool { return tool == "preview_email" }

// chatPatrolSummaryLine is a chat_patrol card's line (the server's
// summary.patrol, httpapi.summarizeChatPatrolInput): what the call sets up or
// changes, not its arguments as key=value. A create reads
// `start patrol "Morning pacing" (replaces your patrol in this chat, if any) —
// cron 0 9 * * * (Europe/Prague) — <task>`,
// a timer `set timer "Backfill" — once, 30m after approval`, an update
// `change cs-1 — title "New", cron 0 */2 * * *, task`.
func chatPatrolSummaryLine(p map[string]any) string {
	title := strField(p, "title")
	cron := strField(p, "cron")
	zone := strField(p, "timezone")
	duration, _ := p["duration_seconds"].(float64)
	var when string
	switch {
	case duration > 0:
		when = "once, " + shortDuration(int(duration)) + " after approval"
	case cron != "":
		when = "cron " + cron
		if zone != "" {
			when += " (" + zone + ")"
		}
	}
	switch strField(p, "action") {
	case "create":
		what := "start patrol"
		if p["kind"] == "timer" {
			what = "set timer"
		}
		if title != "" {
			what += " " + strconv.Quote(title)
		}
		// Without allow_multiple the server changes the person's newest
		// patrol in this chat in place, if there is one (CreateChatSchedule).
		// The terminal does not read the chat's schedules, so it says so
		// rather than guess which.
		if p["kind"] != "timer" && p["allow_multiple"] != true {
			what += " (replaces your patrol in this chat, if any)"
		}
		parts := []string{what}
		if when != "" {
			parts = append(parts, when)
		}
		if p["full_history"] == true {
			parts = append(parts, "rereads the whole chat on every run")
		}
		if task := strField(p, "prompt"); task != "" {
			parts = append(parts, truncate.Runes(task, 80, "…"))
		}
		return truncate.Runes(strings.Join(parts, " — "), 160, "…")
	case "update":
		target := strField(p, "schedule_id")
		if target == "" {
			target = "this chat's patrol or timer"
		}
		var changes []string
		if title != "" {
			changes = append(changes, "title "+strconv.Quote(title))
		}
		// An update keeps a paused schedule paused (applyChatSchedulePatch),
		// and a paused timer's countdown starts when it is resumed. The
		// terminal does not read the schedule's status, so it says both.
		if duration > 0 {
			when = "once, " + shortDuration(int(duration)) + " after approval (after resume, if paused)"
		}
		if when != "" {
			changes = append(changes, when)
		} else if zone != "" {
			changes = append(changes, "zone "+zone)
		}
		if n, ok := p["max_runs"].(float64); ok {
			if n > 0 {
				changes = append(changes, "stops after "+plural.Count(int(n), "run", "runs"))
			} else {
				changes = append(changes, "no run limit")
			}
		}
		if full, ok := p["full_history"].(bool); ok {
			if full {
				changes = append(changes, "rereads the whole chat on every run")
			} else {
				changes = append(changes, "chat history shortened after an idle hour")
			}
		}
		if strField(p, "prompt") != "" {
			changes = append(changes, "task")
		}
		if len(changes) == 0 {
			return "change " + target
		}
		return truncate.Runes("change "+target+" — "+strings.Join(changes, ", "), 160, "…")
	}
	return ""
}

// shortDuration is a timer's length without trailing zero units: "30m",
// "2h", "1h30m", "45s".
func shortDuration(secs int) string {
	s := (time.Duration(secs) * time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// runsPerMonth reads the cadence count from a summary map that TWO producers
// write with different numeric types: the server's value arrives through JSON
// decoding (float64 — both the SSE event and the settlement GET), while a
// locally recomputed estimate (displaySummary) stores a plain int. Accepting
// both at this ONE read site keeps either producer from silently losing the
// hint to a failed type assertion.
func runsPerMonth(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

// genericSummaryLine is the honest floor for a tool with no tailored line:
// the summary's scalar fields as sorted key=value pairs (nested values
// compacted), truncated to card-friendly size — mirroring the web's generic
// approval card.
func genericSummaryLine(m map[string]any) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		// raw_args repeat the call's arguments for the web card's Details;
		// the one-line summary keeps to the readable rows.
		if k == "raw_args" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+displayValue(m[k]))
	}
	return truncate.Runes(strings.Join(parts, " "), 160, "…")
}

func displayValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return "null"
	case float64, bool:
		return fmt.Sprintf("%v", t)
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(b)
	}
}

func strField(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// sanitizeTerminal keeps one-liners from driving the terminal: C0/C1/DEL and
// bidi controls become visible \uXXXX escapes so a staged recipient or
// command cannot clear the viewport, inject OSC writes, or reverse text.
func sanitizeTerminal(s string) string {
	return sanitizeTerminalRunes(s, false)
}

// sanitizeTerminalText is the same neutralization for multi-line terminal
// sinks (frozen JSON review, result_text, errors). Newlines and tabs stay so
// JSON indent remains readable; every other control is escaped.
func sanitizeTerminalText(s string) string {
	return sanitizeTerminalRunes(s, true)
}

func sanitizeTerminalRunes(s string, keepSpaceControls bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case keepSpaceControls && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case r == '\t' && !keepSpaceControls:
			b.WriteByte(' ')
		case r < 32 || r == 127 || (r >= 0x80 && r <= 0x9f) || unicode.Is(unicode.Bidi_Control, r):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
