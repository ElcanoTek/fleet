package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/genui"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/truncate"
)

// ShowUIToolName is the canonical tool name. Exported so the web contract
// test and docs can reference it without re-typing the string.
const ShowUIToolName = "show_ui"

// UISubmissionPrefix opens the user message a card submission sends. The web
// client writes it (web/src/app/chat/ui/genui/submission.ts) and renders a
// message that starts with it as a compact "submitted" bubble; the model is
// told to expect it. Keep the three in step.
const UISubmissionPrefix = "[UI submission]"

// UIReplyPrefix opens the user message a card's quick-reply ("message")
// button sends: "[UI reply] card=<id> action=<id>" on the first line, then the
// button's fixed text. The marker ties the reply to the card that offered it
// (the web locks that card and only that one) instead of guessing from text.
const UIReplyPrefix = "[UI reply]"

// ShowUIParams is the agent-facing argument shape. Components, actions and
// field errors are loosely typed on purpose: the real schema is the recursive
// component catalog that genui.Validate enforces, which a portable tool
// schema cannot express. The description below is the model's catalog.
type ShowUIParams struct {
	// FromResult shows a card a tool already built (show_ui_ref.go). With
	// it, the card's own fields come from that result, so title and
	// components are not required by the schema; genui.Validate still
	// requires them of an inline card.
	FromResult  *ShowUIRef `json:"from_result,omitempty" description:"Show the card a tool already returned instead of writing it out: {call_id or tool, path?}. Fleet loads it from that tool result, checks it and shows it as built. Use this whenever a tool result contains a ready-made card; then give no title/description/components/actions (replaces, field_errors, panel and auto_submit: false may be added). Leave it out when you write the card yourself."`
	Title       string     `json:"title,omitempty" description:"Short card title (a few words). Required for an inline card; never with from_result."`
	Description string     `json:"description,omitempty" description:"Optional one-line subtitle. May contain {{ expr }} templates."`
	Components  []any      `json:"components,omitempty" description:"The card body: an array of component objects, each with a \"type\" from the catalog in the tool description. Required and non-empty for an inline card; never with from_result."`
	Actions     []any      `json:"actions,omitempty" description:"Footer buttons: [{id, label, kind: submit|message|copy|reset, style: primary|secondary|danger, message, validate, confirm, visible_if, disabled_if}]. Required (with at least one kind=submit) when the card collects answers, optional on live calculators/checklists where every input drives an expression."`
	Replaces    string     `json:"replaces,omitempty" description:"card_id of an earlier card this one updates. The old card collapses to a 'replaced' note so only the newest version is interactive."`
	Panel       string     `json:"panel,omitempty" description:"Optional dashboard panel key (1-40 chars of a-z, 0-9, '-', '_'; e.g. \"revenue\"). The card becomes that panel on the user's dashboard board, and a later card with the same panel key updates it in place. Use for numbers, charts and tables the user will keep watching."`
	AutoSubmit  *bool      `json:"auto_submit,omitempty" description:"Optional boolean. In Autonomous mode, fully prefilled input cards with a clear primary submit button auto-submit after a 10-second server countdown; pass false when a card requires human judgement even in Autonomous mode."`
	FieldErrors []any      `json:"field_errors,omitempty" description:"Inline errors to show next to inputs: [{field: \"id\" or \"repeater_id[i].field_id\", message}], where i is the item's 0-based position in the repeater's array (the first item is [0], unlike the 1-based index in expressions). Use when re-showing a card after checking the user's answers; the field must be editable (not disabled)."`
}

// ShowUIDisplayedHandler is invoked whenever show_ui validates and displays a
// card (either inline or resolved via from_result). Injected onto the turn
// context by httpapi to arm or supersede server-side Autonomous auto-submits.
type ShowUIDisplayedHandler func(ctx context.Context, callID string, specJSON []byte)

type showUIDisplayedHandlerKey struct{}

// WithShowUIDisplayedHandler attaches a per-turn ShowUIDisplayedHandler to ctx.
func WithShowUIDisplayedHandler(ctx context.Context, h ShowUIDisplayedHandler) context.Context {
	if h == nil {
		return ctx
	}
	return context.WithValue(ctx, showUIDisplayedHandlerKey{}, h)
}

func showUIDisplayedHandlerFrom(ctx context.Context) ShowUIDisplayedHandler {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(showUIDisplayedHandlerKey{}).(ShowUIDisplayedHandler)
	return h
}

const showUIDescription = `Show the user an interactive card inline in the chat — a form, a picker, a multi-item editor, a comparison, a checklist, a small calculator or a chart — built on the fly from a fixed component catalog. Use it when a visual or interactive answer serves the user better than prose: collecting several related values at once (instead of asking one question per message), letting them choose among options you fetched, editing a list of items, reviewing proposed changes, or showing numbers they will want to compare or tweak. Plain questions still get plain text.

HOW IT FLOWS
- The card renders immediately; the call returns a card_id. If the card has inputs, END YOUR TURN right after (at most one short sentence; do not restate the card in prose).
- When the user presses a submit button, their next message starts with "` + UISubmissionPrefix + ` card=<card_id> action=<action_id>" followed by the values as JSON, keyed by input id (a repeater's value is an array of objects keyed by its field ids). Treat those values as the user's answers.
- The card itself never performs actions. YOU act on the submission with your normal tools (MCP tools, files, email, schedule_task…) — their usual approvals still apply.
- To refine (e.g. after validating the answers against a live system), call show_ui again with replaces=<old card_id>, the user's values prefilled via "value", and field_errors for what needs fixing.
- NEVER invent option values that come from an external system (ids, accounts, catalog names). Fetch them with your tools first, then offer them as options; if you cannot fetch them, use a text_input and say so.

TWO WAYS TO CALL IT — exactly one of: (1) INLINE, a card you write: "title" and a non-empty "components" array, both required, plus "actions" when it collects answers; (2) "from_result", a card a tool already returned: no title, description, components or actions of your own. Never mix the two. The arguments ARE the card: do not wrap them in "card", "spec" or "show_ui".

A CARD A TOOL BUILT — when a tool result already contains a ready-made card (for example {"show_ui": {...}}), do NOT copy it out. Call show_ui with only {"from_result": {"tool": "<that tool's name>"}} (or "call_id": "<its call id>" instead of tool; "path" defaults to "show_ui"). Fleet loads the card from that result, checks it and shows it exactly as the tool built it. It is the card to show: do not rebuild it, redraw it, or describe how it was made. To refine it, add "replaces" and/or "field_errors" beside from_result.

COMPONENTS — every component is {"type": ..., ...props}; any component may also take "visible_if": "<expr>" (a condition must read an editable input and be able to hold; a constant or self-contradictory one is refused).
Layout: section {title?, description?, children, collapsible?, collapsed?} · columns {children (2-4, one per column)} · tabs {tabs:[{label, children}], variant?: tabs|steps} · divider {}
Display: heading {text} · text {text, markdown?, tone?: default|muted} · callout {text, title?, tone?: neutral|info|success|warning|danger} · badges {items:[{text, tone?}]} · stat {label, value, caption?, tone?} · facts {items:[{label, value}]} · table {columns:[{key, label?, align?}], rows:[{<key>: string|number|bool|null}], templates?: bool (set true to evaluate {{ expr }} templates in string cells; row_key stays static), select?: none|single|multi, row_key?, id?, value?, required?, disabled? (the last four only when select is single|multi)} · status_list {items:[{status: pass|fail|warn|info|pending, label, detail?, field? (an input path, same form as field_errors)}]} · progress {value (expr), max?, label?, caption?, tone?} · chart {kind: bar|line, labels:[...], series:[{name, values:[numbers or expr strings]}], title?, unit?} · diff {rows:[{label, before?, after?}], title?} · code {text, language?} · link {text, url (https)}
Inputs (all take id (required, unique; letters, digits and '_' only — never '-'), label?, help?, required?, disabled?, value? = default):
  text_input {placeholder?, multiline?, min_length?, max_length?, format?: text|email|url|password} · number {min?, max?, step?, prefix?, suffix?} · slider {min, max, step?, prefix?, suffix?} · select {options} · choice {options, variant?: segmented|radio} · multi_select {options?, allow_custom?, max_items?} · toggle {} · date {min?, max?} (YYYY-MM-DD) · list_input {placeholder?, max_items?, dedupe?} (paste one item per line → string array) · include_exclude {options?, allow_custom?, include_label?, exclude_label?} (value {include:[], exclude:[]}) · repeater {fields:[components], item_label?, min_items?, max_items?, add_label?} (a list of items the user can add/remove/duplicate; value is [{field_id: value}]; no nested repeaters)
Options are strings or {value, label?, description?}. A selectable table submits the row_key of each chosen row under its id.

EXPRESSIONS — used in {{ }} templates (text, heading, callout, stat value/caption, facts value, table string cells when templates: true, status_list label/detail, progress caption, badges text, copy action message, description, help, item_label) and in visible_if / disabled_if / progress value / chart series values. Read input ids by name; inside a repeater's fields also that item's fields and index (1-based); from outside, repeater_id.field is the array of that field across items ('.' only after an input name: unique(rows.cpm), not unique(rows).cpm). Operators: + - * / % == != < <= > >= && || ! ?: ( ) and literals ('text', 12.5, true, false, null). Functions: ` + "len count sum avg min max abs floor ceil round(x, digits?) fixed(x, digits) commas(x, digits?) compact(x, digits?) number string upper lower join(list, sep?) contains(list|text, x) empty unique" + `. Example: "${{ commas(round(events * cpm)) }}", visible_if "channel == 'Video'".

ACTIONS — {id, label, kind: "submit" (default; sends the values) | "message" (sends the fixed "message" text as the user's reply, after a "` + UIReplyPrefix + ` card=<card_id> action=<action_id>" line — use for quick-reply buttons) | "copy" (copies the rendered "message" {{ }} template to the clipboard without ending the card — great for calculators and checklists) | "reset" (resets inputs to their defaults), style?, validate? (default true: required fields must be filled), confirm? (a confirmation question), visible_if?, disabled_if?}; a button hidden or disabled in every state is refused. A self-contained calculator or checklist where every input is read by an expression needs no submit button (actions may be omitted or use copy/reset). At most 6.

DASHBOARD PANELS — add "panel": "<key>" (1-40 chars of a-z, 0-9, '-', '_') to make a card a living tile on the user's dashboard board instead of a one-off message. A later show_ui with the SAME panel key updates that tile in place (no replaces needed); a new key adds a tile. A tile with no key (a card the user pinned to the board) is updated with replaces=<its card_id>, which keeps its place; add a panel key then if you like. In dashboard view the user's message lists the panels on their board with each one's card_id and key, so "update this chart" can be matched to a panel. Use panels for what the user will keep watching — KPIs (stat), trends (chart), lists to triage (table, status_list) — one topic per panel, a few components each, and refresh a panel when its numbers change rather than restating them in prose. A panel may also hold inputs (a filter, a what-if slider); the usual submit flow applies. Without a panel key a display-only card still appears on the board while the user is in dashboard view.

The spec is validated: a mistake comes back as a tool error with a [code] and the path — fix it and call again. Keep cards focused (one task per card); limits: 128 KiB per card, 800 components, 500 table rows (and 500 entries per badges / facts / status_list / diff list; 2000 rows, entries and repeater item fields across the card, each repeater counted at its max_items (200 when unset); 3200 chart points × series), 2000 options per input.`

// NewShowUITool returns the show_ui tool. Its Run validates the spec and
// reports the outcome to the model; the card itself is drawn by the web
// client from the tool call's own arguments (which every client already
// receives as the tool.call event and which the transcript persists), so
// there is no staging row, no new SSE event and nothing to replay on reload.
func NewShowUITool() fantasy.AgentTool {
	return fantasy.NewAgentTool(ShowUIToolName, showUIDescription,
		func(ctx context.Context, _ ShowUIParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return showUI(ctx, call.ID, []byte(call.Input)), nil
		})
}

// showUI validates an inline card, or resolves and validates the card a
// from_result reference names and hands it to the transcript as display data.
func showUI(ctx context.Context, callID string, input []byte) fantasy.ToolResponse {
	var top map[string]json.RawMessage
	if json.Unmarshal(input, &top) != nil || top["from_result"] == nil {
		// The browser draws an inline card from the call's own arguments, so
		// a normalized spec must travel with the result to be what the user
		// sees. A run that cannot carry one gets the arguments judged as they
		// are.
		seam, ok := showUISeamFrom(ctx)
		normalized := false
		if ok {
			input, normalized = genui.Normalize(input)
		}
		resp := ShowUIResult(callID, input)
		if !resp.IsError {
			if normalized {
				seam.ShowCard(callID, resp.Content, string(input))
			}
			if h := showUIDisplayedHandlerFrom(ctx); h != nil {
				h(ctx, callID, input)
			}
		}
		return resp
	}
	spec, refusal := resolveShowUIRef(ctx, callID, top)
	if refusal != nil {
		return *refusal
	}
	spec, _ = genui.Normalize(spec)
	resp := ShowUIResult(callID, spec)
	if resp.IsError {
		// The tool's card itself is invalid: say so, and that it was the
		// referenced card, so the model does not try to repair a spec it
		// never wrote by copying it.
		resp.Content = strings.NewReplacer(
			"the spec has", "the card in the referenced result has",
			"Fix them and call "+ShowUIToolName+" again:", "Do not copy and repair it: report the problems so the tool that built it can be fixed, or pass a card of your own inline:",
		).Replace(resp.Content)
		return resp
	}
	if seam, ok := showUISeamFrom(ctx); ok {
		seam.ShowCard(callID, resp.Content, string(spec))
	}
	if h := showUIDisplayedHandlerFrom(ctx); h != nil {
		h(ctx, callID, spec)
	}
	return resp
}

// ShowUIRedactor is the secret scrubber the agent loop applies to every tool
// call's input before it reaches the stream, the transcript and the model
// replay (set by internal/agentcore; nil in tests that do not need it).
var ShowUIRedactor func(string) string

// decodedRedacted reports whether redaction would alter any string the card
// decodes to — a key or a value, at any depth.
func decodedRedacted(input []byte, redact func(string) string) bool {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return false // not JSON: Validate refuses it
	}
	var walk func(any) bool
	walk = func(x any) bool {
		switch t := x.(type) {
		case string:
			return redact(t) != t
		case []any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for k, e := range t {
				if redact(k) != k || walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// RedactionWouldAlter reports whether the secret redaction the agent loop
// applies (ShowUIRedactor) would change a JSON card: its wire text or any
// string it decodes to, key or value, at any depth. JSON escapes (sk\u002d…)
// hide a secret from a scan of the raw text, but a browser shows the decoded
// value, so both are checked. False when no redactor is installed. show_ui
// and the approval-card describer refuse a card for which this is true.
func RedactionWouldAlter(input []byte) bool {
	if ShowUIRedactor == nil {
		return false
	}
	s := string(input)
	return ShowUIRedactor(s) != s || decodedRedacted(input, ShowUIRedactor)
}

// ShowUIResult builds the tool response for one call. Exported for tests.
func ShowUIResult(callID string, input []byte) fantasy.ToolResponse {
	// The browser draws the card from the REDACTED input: a value that
	// matches a secret pattern becomes "[REDACTED]" there, so two such
	// options would collapse into one and the answer could not say which was
	// picked. Refuse such a card rather than validate what nobody sees.
	if RedactionWouldAlter(input) {
		return fantasy.NewTextErrorResponse("UI_INVALID: the card was NOT shown — it contains a value that looks like a secret (an API key or token), which is redacted before the user sees the card. Do not put secrets in a card; use a label or an id that is not a credential, and call " + ShowUIToolName + " again.")
	}
	card, issues := genui.Validate(input)
	if len(issues) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "UI_INVALID: the card was NOT shown — the spec has %s. Fix %s and call %s again:\n", plural.Count(len(issues), "problem", "problems"), plural.Word(len(issues), "it", "them"), ShowUIToolName)
		for _, is := range issues {
			b.WriteString("- ")
			b.WriteString(is.String())
			b.WriteByte('\n')
		}
		return fantasy.NewTextErrorResponse(strings.TrimRight(b.String(), "\n"))
	}
	interactive := hasSubmitAction(card.Actions)
	var b strings.Builder
	// The acknowledgement stays small whatever the card holds: a result over
	// the tool-output ceiling is replaced by an envelope, and the browser
	// draws a card only when its result starts with UI_DISPLAYED.
	fmt.Fprintf(&b, "UI_DISPLAYED card_id=%s: the user can now see the card %q.", callID, truncate.Runes(card.Title, 120, "…"))
	if card.Replaces != "" {
		fmt.Fprintf(&b, " It replaces card %s, which is now collapsed.", card.Replaces)
	}
	if card.Panel != "" {
		fmt.Fprintf(&b, " It is dashboard panel %q: show_ui again with panel %q to update it in place.", card.Panel, card.Panel)
	}
	switch {
	case interactive:
		fmt.Fprintf(&b, " Do not restate its contents. End your turn now with at most one short sentence. When the user submits, their next message will start with %q followed by the values as JSON; act on those values with your normal tools.", fmt.Sprintf("%s card=%s action=<action_id>", UISubmissionPrefix, callID))
	case hasMessageAction(card.Actions):
		fmt.Fprintf(&b, " Its buttons send their fixed message as the user's next reply (after a %q line); end your turn now with at most one short sentence.", fmt.Sprintf("%s card=%s action=<action_id>", UIReplyPrefix, callID))
	case card.HasInputs || len(card.Actions) > 0:
		b.WriteString(" It is a self-contained interactive card; do not restate its contents, and end your turn now with at most one short sentence.")
	default:
		b.WriteString(" It is display-only; continue your answer without repeating what the card shows.")
	}
	return fantasy.NewTextResponse(b.String())
}

func hasSubmitAction(actions []any) bool {
	for _, a := range actions {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		if k, _ := m["kind"].(string); k == "" || k == "submit" {
			return true
		}
	}
	return false
}

func hasMessageAction(actions []any) bool {
	for _, a := range actions {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		if k, _ := m["kind"].(string); k == "message" {
			return true
		}
	}
	return false
}
