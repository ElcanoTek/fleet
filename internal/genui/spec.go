// Package genui validates generative-UI card specs: the declarative component
// trees the interactive chat agent hands the show_ui tool so the web client
// can render a purpose-built card (a form, a comparison, a checklist, a small
// calculator, a multi-item editor) inline in the conversation.
//
// Why a declarative spec and not generated code: the model's output is
// untrusted, and a card is rendered inside the user's authenticated session.
// A fixed component catalog rendered by fleet's own React code means the
// model can choose WHAT to show and HOW it is laid out, but every pixel, every
// event handler and every network request is fleet's. There is no HTML, no
// script, no style, and no URL fetched on render. The one "logic" surface —
// templates, visibility conditions and computed values — is the side-effect
// free expression language in expr.go.
//
// Why validate on the server when the browser renders: the browser's only
// recourse with a bad spec is to draw an error box the model never hears
// about. Validating at tool-call time turns every mistake (an unknown
// component, a select with no options, an expression naming a field that does
// not exist) into a tool error the model reads and fixes in the same turn.
// The web renderer is still defensive — it renders only known components and
// treats every string as text — so this is a feedback loop, not the security
// boundary.
//
// See docs/GENERATIVE-UI.md and ADR-0080.
package genui

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/truncate"
)

// Protocol limits. They bound what one card can make the browser do and what
// one tool call can cost in context; they are not operator knobs, because a
// card valid on one fleet must render on another.
const (
	// MaxSpecBytes keeps a card's tool call within the size the agent loop
	// replays to the model verbatim (agentcore.HardMaxToolOutputBytes; a
	// larger input is replaced by a short envelope, and the model would lose
	// the card it is waiting on). Pinned by a test in internal/agentcore.
	MaxSpecBytes = 128 << 10
	// MaxSubmissionBytes mirrors MAX_SUBMISSION_BYTES in
	// web/src/app/chat/ui/genui/model.ts: the largest answer a card sends.
	MaxSubmissionBytes = 256 << 10
	MaxNodes           = 800
	MaxDepth           = 12
	MaxOptions         = 2000
	// MaxChoiceItems bounds a multi_select / include_exclude value (one chip
	// each): no more than the options there can be, custom entries included.
	MaxChoiceItems = MaxOptions
	MaxTableRows   = 500
	// MaxDisplayItems bounds the other object lists (badges, facts,
	// status_list items, diff rows): each entry is DOM, like a table row.
	MaxDisplayItems = 500
	// MaxCardRows bounds the rows a whole card renders: table rows, every
	// badges / facts / status_list / diff entry, and each starting repeater
	// item's fields, so many capped lists cannot add up to a frozen tab.
	MaxCardRows = 2000
	// MaxCardChartPoints bounds chart marks across the card (points ×
	// series, each drawn and listed in the chart's data table).
	MaxCardChartPoints = 2 * MaxChartSeries * MaxChartPoints
	MaxTableColumns    = 20
	MaxChartSeries     = 8
	MaxChartPoints     = 200
	MaxActions         = 6
	MaxRepeaterItems   = 200
	MaxListItems       = 20000
	MaxStringLen       = 20000
	MaxColumns         = 4
	MaxTabs            = 12
	MaxFieldErrors     = 200
	maxIssuesReported  = 25
	// maxCardIDLen bounds replaces: a card_id is a tool call id.
	maxCardIDLen       = 256
	maxNamesInHintText = 30
	// MaxPanelKeyLen bounds a card's panel key: a short slug the browser
	// uses as the board slot's identity, never shown as the title.
	MaxPanelKeyLen = 40
)

// Issue is one validation problem, addressed by a JSON-ish path into the
// tool call's arguments so the model can find it.
type Issue struct {
	Code    IssueCode `json:"code"`
	Path    string    `json:"path"`
	Message string    `json:"message"`
}

func (i Issue) String() string {
	s := i.Message
	if i.Path != "" {
		s = i.Path + ": " + s
	}
	if i.Code != "" {
		s = "[" + string(i.Code) + "] " + s
	}
	return s
}

// IssueCode names the kind of mistake, stable while the wording of a message
// changes, so refused cards can be counted by cause.
type IssueCode string

const (
	CodeInvalidJSON             IssueCode = "invalid_json"
	CodeMissingTitle            IssueCode = "missing_title"
	CodeMissingComponents       IssueCode = "missing_components"
	CodeUnknownTopLevelKey      IssueCode = "unknown_top_level_key"
	CodeUnknownComponentType    IssueCode = "unknown_component_type"
	CodeUnknownProperty         IssueCode = "unknown_property"
	CodeMissingRequiredProperty IssueCode = "missing_required_property"
	CodeInvalidEnum             IssueCode = "invalid_enum"
	CodeInvalidType             IssueCode = "invalid_type"
	CodeMissingInputID          IssueCode = "missing_input_id"
	CodeInvalidID               IssueCode = "invalid_id"
	CodeDuplicateID             IssueCode = "duplicate_id"
	CodeDuplicateValue          IssueCode = "duplicate_value"
	CodeMissingSubmitAction     IssueCode = "missing_submit_action"
	CodeInvalidExpression       IssueCode = "invalid_expression"
	CodeLimitExceeded           IssueCode = "limit_exceeded"
	// CodeInvalidValue is every other mistake: a value of the right type that
	// the component cannot take.
	CodeInvalidValue IssueCode = "invalid_value"
)

// Card is the show_ui tool's argument shape. Components and actions stay
// loosely typed (any) because the tool schema cannot express a recursive
// discriminated union portably across providers; Validate is the real schema.
type Card struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Components  []any  `json:"components"`
	Actions     []any  `json:"actions,omitempty"`
	Replaces    string `json:"replaces,omitempty"`
	FieldErrors []any  `json:"field_errors,omitempty"`
	// Panel names the dashboard panel this card lives in
	// (docs/DASHBOARD-VIEW.md). A later card with the same panel takes the
	// panel over, so a card can be a living tile the agent refreshes rather
	// than a new message each time. Display metadata only: it never changes
	// what the card can do or send.
	Panel string `json:"panel,omitempty"`
	// AutoSubmit optionally opts a card in or out of server-side 10-second
	// auto-submission in Autonomous mode. Nil defaults to eligible when all
	// safety and completeness checks pass; explicit false disables auto-submit.
	AutoSubmit *bool `json:"auto_submit,omitempty"`
	// HasInputs reports whether the validated card declares any input
	// components (or selectable tables), including inside repeaters.
	HasInputs bool `json:"-"`
}

type kind int

const (
	kString   kind = iota // plain text
	kTemplate             // text with {{ expr }} holes
	kExpr                 // a bare expression
	kBool
	kNumber
	kInt
	kEnum
	kChildren   // []component
	kOptions    // []string | []{value,label?,description?}
	kStringList // []string
	kNumberList // []number
	kValue      // an input's default value — checked per component in checkValue
	kURL        // https only
	kDate       // YYYY-MM-DD
	kObjects    // []object validated against a sub-spec (items)
	kRows       // table rows: []object of primitives
	kFieldPath  // "id" or "repeater[i].field", resolved after the walk
	kNonBlank   // a string the user must be able to read: never empty or whitespace
)

type prop struct {
	kind     kind
	required bool
	enum     []string
	items    map[string]prop // for kObjects
	// entries: a kObjects list rendered one row each (badges, facts,
	// status_list, diff), counted toward MaxCardRows.
	entries bool
}

func p(k kind) prop            { return prop{kind: k} }
func req(k kind) prop          { return prop{kind: k, required: true} }
func enum(vals ...string) prop { return prop{kind: kEnum, enum: vals} }
func reqObjects(items map[string]prop) prop {
	return prop{kind: kObjects, items: items, required: true}
}

// entryList is a display list of objects, one rendered row per entry.
func entryList(items map[string]prop) prop {
	pr := reqObjects(items)
	pr.entries = true
	return pr
}

var tones = []string{"neutral", "info", "success", "warning", "danger"}

type compSpec struct {
	props map[string]prop
	input bool // has an id + a submitted value
	// scope marks a component whose children see per-item names (repeater).
	scope bool
}

// inputCommon is merged into every input component.
var inputCommon = map[string]prop{
	"id":       req(kString),
	"label":    p(kString),
	"help":     p(kTemplate),
	"required": p(kBool),
	"disabled": p(kBool),
	"value":    p(kValue),
}

// components is the catalog. Keep in step with the renderer registry in
// web/src/app/chat/ui/genui/GenerativeCard.tsx and the catalog text in
// internal/tools/show_ui.go; TestCatalogMatchesFixture pins the names.
var components = map[string]compSpec{
	// ── layout ──
	"section": {props: map[string]prop{
		"title": p(kString), "description": p(kTemplate), "children": req(kChildren),
		"collapsible": p(kBool), "collapsed": p(kBool),
	}},
	"columns": {props: map[string]prop{"children": req(kChildren)}},
	"tabs": {props: map[string]prop{
		"variant": enum("tabs", "steps"),
		"tabs": reqObjects(map[string]prop{
			// The tab button's only name: blank would draw an unnamed tab.
			"label": req(kNonBlank), "children": req(kChildren),
		}),
	}},
	"divider": {props: map[string]prop{}},

	// ── display ──
	"heading": {props: map[string]prop{"text": req(kTemplate)}},
	"text": {props: map[string]prop{
		"text": req(kTemplate), "markdown": p(kBool), "tone": enum("default", "muted"),
	}},
	"callout": {props: map[string]prop{
		"tone": enum(tones...), "title": p(kString), "text": req(kTemplate),
	}},
	"badges": {props: map[string]prop{"items": entryList(map[string]prop{
		"text": req(kTemplate), "tone": enum(tones...),
	})}},
	"stat": {props: map[string]prop{
		"label": req(kString), "value": req(kTemplate), "caption": p(kTemplate), "tone": enum(tones...),
	}},
	"facts": {props: map[string]prop{"items": entryList(map[string]prop{
		"label": req(kString), "value": req(kTemplate),
	})}},
	"table": {props: map[string]prop{
		"id": p(kString), "label": p(kString), "help": p(kTemplate),
		"columns": reqObjects(map[string]prop{
			"key": req(kString), "label": p(kString), "align": enum("left", "right", "center"),
		}),
		"rows":      {kind: kRows, required: true},
		"templates": p(kBool),
		"select":    enum("none", "single", "multi"),
		"row_key":   p(kString),
		"value":     p(kValue),
		"required":  p(kBool),
		"disabled":  p(kBool),
	}},
	"status_list": {props: map[string]prop{"items": entryList(map[string]prop{
		"status": {kind: kEnum, required: true, enum: []string{"pass", "fail", "warn", "info", "pending"}},
		"label":  req(kTemplate), "detail": p(kTemplate), "field": p(kFieldPath),
	})}},
	"progress": {props: map[string]prop{
		"label": p(kString), "value": req(kExpr), "max": p(kNumber),
		"caption": p(kTemplate), "tone": enum(tones...),
	}},
	"chart": {props: map[string]prop{
		"kind":  {kind: kEnum, required: true, enum: []string{"bar", "line"}},
		"title": p(kString), "labels": req(kStringList), "unit": p(kString),
		"series": reqObjects(map[string]prop{
			"name": req(kString), "values": req(kNumberList),
		}),
	}},
	"code": {props: map[string]prop{"text": req(kString), "language": p(kString)}},
	// The text is the link's only name, visible and accessible.
	"link": {props: map[string]prop{"text": req(kNonBlank), "url": req(kURL)}},
	"diff": {props: map[string]prop{
		"title": p(kString),
		"rows": entryList(map[string]prop{
			"label": req(kString), "before": p(kString), "after": p(kString),
		}),
	}},

	// ── inputs ──
	"text_input": {input: true, props: withInput(map[string]prop{
		"placeholder": p(kString), "multiline": p(kBool),
		"min_length": p(kInt), "max_length": p(kInt), "format": enum("text", "email", "url", "password"),
	})},
	"number": {input: true, props: withInput(map[string]prop{
		"min": p(kNumber), "max": p(kNumber), "step": p(kNumber),
		"prefix": p(kString), "suffix": p(kString), "placeholder": p(kString),
	})},
	"slider": {input: true, props: withInput(map[string]prop{
		"min": req(kNumber), "max": req(kNumber), "step": p(kNumber),
		"prefix": p(kString), "suffix": p(kString),
	})},
	"select": {input: true, props: withInput(map[string]prop{
		"options": req(kOptions), "placeholder": p(kString),
	})},
	"choice": {input: true, props: withInput(map[string]prop{
		"options": req(kOptions), "variant": enum("segmented", "radio"),
	})},
	"multi_select": {input: true, props: withInput(map[string]prop{
		"options": p(kOptions), "allow_custom": p(kBool), "max_items": p(kInt), "placeholder": p(kString),
	})},
	"toggle": {input: true, props: withInput(map[string]prop{})},
	"date":   {input: true, props: withInput(map[string]prop{"min": p(kDate), "max": p(kDate)})},
	"list_input": {input: true, props: withInput(map[string]prop{
		"placeholder": p(kString), "max_items": p(kInt), "dedupe": p(kBool),
	})},
	"include_exclude": {input: true, props: withInput(map[string]prop{
		"options": p(kOptions), "allow_custom": p(kBool),
		"include_label": p(kString), "exclude_label": p(kString),
	})},
	"repeater": {input: true, scope: true, props: withInput(map[string]prop{
		"fields": req(kChildren), "item_label": p(kTemplate),
		"min_items": p(kInt), "max_items": p(kInt), "add_label": p(kString),
	})},
}

func withInput(m map[string]prop) map[string]prop {
	for k, v := range inputCommon {
		m[k] = v
	}
	return m
}

// commonProps are allowed on every component.
var commonProps = map[string]prop{
	"type":       req(kString),
	"id":         p(kString),
	"visible_if": p(kExpr),
}

var actionProps = map[string]prop{
	"id":          req(kString),
	"label":       req(kString),
	"kind":        enum("submit", "message", "copy", "reset"),
	"style":       enum("primary", "secondary", "danger"),
	"message":     p(kString),
	"validate":    p(kBool),
	"confirm":     p(kNonBlank),
	"visible_if":  p(kExpr),
	"disabled_if": p(kExpr),
}

var fieldErrorProps = map[string]prop{"field": req(kFieldPath), "message": req(kNonBlank)}

// ComponentTypes lists the catalog, sorted.
func ComponentTypes() []string {
	out := make([]string, 0, len(components))
	for k := range components {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var idRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// reservedNames cannot be field ids: they are expression keywords, the
// repeater's per-item index, or function names (an id shadowing a function
// would make "len(len)" legal and baffling).
var reservedNames = func() map[string]bool {
	// __proto__ / constructor / prototype would hit JavaScript's legacy
	// prototype setters when the browser assigns values[id], silently
	// dropping the input from drafts and submissions.
	m := map[string]bool{"true": true, "false": true, "null": true, "index": true,
		"__proto__": true, "constructor": true, "prototype": true}
	for f := range exprFuncs {
		m[f] = true
	}
	return m
}()

// field is a declared input, recorded in the first pass.
type field struct {
	id       string
	typ      string
	path     string
	repeater string // enclosing repeater id, "" at card scope
	// items is a repeater's item count when the card opens (its value, else
	// max(1, min_items)) — the indexes a field_error or Fix link can name.
	items int
	obj   map[string]any // the component's own props
}

type validator struct {
	issues []Issue
	nodes  int
	fields map[string]*field
	// pending expression references and field paths, resolved after all
	// ids are known.
	exprs      []exprRef
	fieldPaths []pathRef
	// component visible_if / disabled_if references, checked once every
	// input is declared (a condition may read an input declared later).
	conds []condRef
	// reach: input ids the user can ever edit (reachableInputs), and the
	// gates on the path to each input.
	reach map[string]bool
	gates map[string]gated
	// rows counts the card's table rows and display entries (MaxCardRows);
	// points its chart marks (MaxCardChartPoints).
	rows, points int
}

type condRef struct {
	path string
	refs []string
	src  string
}

type pathRef struct{ path, target string }

type exprRef struct {
	path     string
	src      string
	repeater string // scope the expression is written in
}

// addf reports an issue with no more specific code than CodeInvalidValue.
func (v *validator) addf(path, format string, args ...any) {
	v.addCodef(CodeInvalidValue, path, format, args...)
}

func (v *validator) addCodef(code IssueCode, path, format string, args ...any) {
	v.issues = append(v.issues, Issue{Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
}

// ValidPanelKey reports whether s is a usable dashboard panel key: 1 to
// MaxPanelKeyLen characters of lowercase ASCII letters, digits, '-' and '_'.
// The browser matches keys exactly, so the alphabet is kept small enough that
// two keys a person would read as the same are the same string.
func ValidPanelKey(s string) bool {
	if s == "" || len(s) > MaxPanelKeyLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// Validate checks a raw show_ui argument payload and returns every issue
// found (capped). An empty slice means the card is renderable.
func Validate(raw []byte) (Card, []Issue) {
	var c Card
	if len(raw) > MaxSpecBytes {
		return c, []Issue{{Code: CodeLimitExceeded, Message: fmt.Sprintf("card is %d bytes; the limit is %d. Split it, or put long data in a file and summarize it", len(raw), MaxSpecBytes)}}
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return c, []Issue{{Code: CodeInvalidJSON, Message: "arguments are not a JSON object: " + err.Error()}}
	}
	v := &validator{fields: map[string]*field{}}
	allowedTop := map[string]bool{"title": true, "description": true, "components": true, "actions": true, "replaces": true, "field_errors": true, "panel": true, "auto_submit": true}
	for k := range top {
		if !allowedTop[k] {
			v.addCodef(CodeUnknownTopLevelKey, k, "unknown top-level key (allowed: title, description, components, actions, replaces, field_errors, panel, auto_submit)")
		}
	}
	title, _ := top["title"].(string)
	if strings.TrimSpace(title) == "" {
		v.addCodef(CodeMissingTitle, "title", "required: a short card title")
	}
	v.checkString("title", title)
	if d, ok := top["description"]; ok {
		v.checkProp("description", p(kTemplate), d, "")
	}
	comps, ok := top["components"].([]any)
	if !ok || len(comps) == 0 {
		v.addCodef(CodeMissingComponents, "components", "required: a non-empty array of components")
	}
	for i, comp := range comps {
		v.component(fmt.Sprintf("components[%d]", i), comp, 1, "")
	}

	var gates map[string]gated
	v.reach, gates = reachableInputs(comps)
	v.gates = gates
	if cyc := visibilityCycles(gates); len(cyc) > 0 {
		for _, id := range cyc {
			if f, ok := v.fields[id]; ok {
				v.addCodef(CodeInvalidExpression, f.path+".visible_if", "is part of a visibility cycle (%s show each other); gate them on an input outside the cycle", strings.Join(cyc, ", "))
			}
		}
	}
	kinds := v.inputKinds(false)
	for _, c := range v.conds {
		switch {
		case neverTrue(c.src, kinds):
			v.addCodef(CodeInvalidExpression, c.path, "can never be true whatever the inputs are (it contradicts itself), so it never changes; fix the logic or drop it")
		case v.unreachable(c.refs):
			v.addCodef(CodeInvalidExpression, c.path, "%s", unreachableMsg)
		}
	}
	v.actions(top["actions"], len(v.fields) > 0)
	if r, ok := top["replaces"]; ok {
		if s, isStr := r.(string); !isStr || strings.TrimSpace(s) == "" {
			v.addf("replaces", "must be the card_id string of an earlier card")
		} else if len(s) > maxCardIDLen {
			v.addf("replaces", "must be a card_id (at most %d characters)", maxCardIDLen)
		} else if s != strings.TrimSpace(s) {
			// The browser matches the id exactly; padding would leave the
			// old card live while the model is told it collapsed.
			v.addf("replaces", "must be the card_id exactly, without surrounding spaces")
		}
	}
	if pk, ok := top["panel"]; ok {
		if s, isStr := pk.(string); !isStr || !ValidPanelKey(s) {
			v.addf("panel", "must be a short panel key: 1-%d characters of a-z, 0-9, '-' or '_' (e.g. \"revenue\" or \"open-deals\"); reuse the same key to update that panel", MaxPanelKeyLen)
		}
	}
	if as, ok := top["auto_submit"]; ok && as != nil {
		if _, isBool := as.(bool); !isBool {
			v.addCodef(CodeInvalidType, "auto_submit", "must be a boolean")
		}
	}
	v.fieldErrors(top["field_errors"])
	v.resolveExprs()

	if len(v.issues) == 0 {
		// Decode into the typed shape only once the payload is known-good.
		_ = json.Unmarshal(raw, &c)
		c.HasInputs = len(v.fields) > 0
	}
	if len(v.issues) > maxIssuesReported {
		extra := len(v.issues) - maxIssuesReported
		v.issues = append(v.issues[:maxIssuesReported], Issue{Message: fmt.Sprintf("…and %s", plural.Count(extra, "more issue", "more issues"))})
	}
	return c, v.issues
}

func (v *validator) component(path string, raw any, depth int, repeater string) {
	v.nodes++
	if v.nodes == MaxNodes+1 {
		v.addCodef(CodeLimitExceeded, path, "card has more than %d components; split it into smaller cards", MaxNodes)
	}
	if v.nodes > MaxNodes {
		return
	}
	if depth > MaxDepth {
		v.addCodef(CodeLimitExceeded, path, "nested more than %d levels deep", MaxDepth)
		return
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		v.addCodef(CodeInvalidType, path, "a component must be an object with a \"type\"")
		return
	}
	typ, _ := obj["type"].(string)
	spec, known := components[typ]
	if !known {
		v.addCodef(CodeUnknownComponentType, path, "unknown component type %q (allowed: %s)", typ, strings.Join(ComponentTypes(), ", "))
		return
	}
	path = path + "(" + typ + ")"
	v.componentProps(path, typ, spec, obj, depth, repeater)

	id, hasID := obj["id"].(string)
	if _, present := obj["id"]; present && !hasID {
		v.addCodef(CodeInvalidType, path+".id", "must be a string")
	}
	if spec.input || (typ == "table" && hasID) {
		if !hasID {
			if spec.input {
				v.addCodef(CodeMissingInputID, path+".id", "required: every input needs an id (it becomes the key in the submitted values)")
			}
		} else {
			v.declare(path, id, typ, repeater)
			if f, ok := v.fields[id]; ok && f.path == path {
				f.obj = obj
				if typ == "repeater" {
					f.items = initialItems(obj)
				}
			}
		}
	} else if hasID && !idRe.MatchString(id) {
		v.addCodef(CodeInvalidID, path+".id", "ids must match %s (letters, digits and '_' only; use '_' instead of '-')", idRe.String())
	}

	v.componentRules(path, typ, obj, repeater)
	if val, ok := obj["value"]; ok && spec.props["value"].kind == kValue {
		v.checkValue(path+".value", typ, obj, val)
	}
}

// inputKinds: the inputs whose values the satisfiability check (satisfy.go)
// can reason about, by kind. Ids are unique across the card, so within one
// condition a name always means one value (a repeater field's, inside its
// item).
// validating: the kinds as a validating submit action sees them, where a
// number input must also pass its own checks to be submitted (below).
func (v *validator) inputKinds(validating bool) map[string]inputKind {
	out := map[string]inputKind{}
	for id, f := range v.fields {
		switch f.typ {
		case "toggle":
			k := inputKind{kind: kindBool}
			// Likewise a required toggle that is always shown and editable
			// must be on before a validating action can submit.
			if g := v.gates[id]; validating && len(g.shows) == 0 && !g.fixed && f.repeater == "" {
				k.on, _ = f.obj["required"].(bool)
			}
			out[id] = k
		case "number":
			k := inputKind{kind: kindNumber}
			// A validating action submits only while each visible input
			// passes checkField, so a number it reads must then lie within
			// its min / max on its step grid. That binds only an input that
			// is always shown and editable: a hidden one is not validated,
			// so it could hold any value it was given before it was hidden.
			if g := v.gates[id]; validating && len(g.shows) == 0 && !g.fixed && f.repeater == "" {
				lo, okLo := f.obj["min"].(float64)
				hi, okHi := f.obj["max"].(float64)
				step, _ := f.obj["step"].(float64)
				req, _ := f.obj["required"].(bool)
				// required alone constrains it too: a blank cannot be sent.
				if okLo || okHi || step > 0 || req {
					k.domain = &numDomain{min: lo, max: hi, hasMin: okLo, hasMax: okHi, step: step, blank: !req}
				}
			}
			out[id] = k
		case "slider":
			// A range control can only hold min + k*step within [min, max]
			// (step 1 when unset, as it renders).
			k := inputKind{kind: kindSlider}
			lo, okLo := f.obj["min"].(float64)
			hi, okHi := f.obj["max"].(float64)
			step, okStep := f.obj["step"].(float64)
			if !okStep {
				step, okStep = 1, true
			}
			if okLo && okHi && okStep && step > 0 && hi >= lo {
				k.domain = &numDomain{min: lo, max: hi, hasMin: true, hasMax: true, step: step}
			}
			out[id] = k
		}
	}
	return out
}

func (v *validator) declare(path, id, typ, repeater string) {
	if !idRe.MatchString(id) {
		v.addCodef(CodeInvalidID, path+".id", "ids must match %s (letters, digits and '_' only; use '_' instead of '-')", idRe.String())
		return
	}
	if reservedNames[id] {
		v.addCodef(CodeInvalidID, path+".id", "%q is reserved (expression keyword or function name); pick another id", id)
		return
	}
	if prev, dup := v.fields[id]; dup {
		v.addCodef(CodeDuplicateID, path+".id", "duplicate id %q (first used at %s); ids must be unique across the card", id, prev.path)
		return
	}
	v.fields[id] = &field{id: id, typ: typ, path: path, repeater: repeater}
}

func (v *validator) tabs(path string, val any, depth int, repeater string) {
	arr, ok := val.([]any)
	if !ok || len(arr) == 0 {
		v.addCodef(CodeInvalidType, path+".tabs", "must be a non-empty array of {label, children}")
		return
	}
	if len(arr) > MaxTabs {
		v.addCodef(CodeLimitExceeded, path+".tabs", "at most %d tabs", MaxTabs)
	}
	for i, t := range arr {
		tp := fmt.Sprintf("%s.tabs[%d]", path, i)
		obj, ok := t.(map[string]any)
		if !ok {
			v.addCodef(CodeInvalidType, tp, "must be an object {label, children}")
			continue
		}
		for k := range obj {
			if k != "label" && k != "children" {
				v.addCodef(CodeUnknownProperty, tp+"."+k, "unknown property (allowed: label, children)")
			}
		}
		lbl, _ := obj["label"].(string)
		if strings.TrimSpace(lbl) == "" {
			v.addCodef(CodeMissingRequiredProperty, tp+".label", "required")
		}
		kids, ok := obj["children"].([]any)
		if !ok || len(kids) == 0 {
			v.addCodef(CodeInvalidType, tp+".children", "must be a non-empty array of components")
			continue
		}
		for j, kid := range kids {
			v.component(fmt.Sprintf("%s.children[%d]", tp, j), kid, depth+1, repeater)
		}
	}
}

func propNames(spec compSpec) []string {
	out := []string{}
	for k := range spec.props {
		out = append(out, k)
	}
	for k := range commonProps {
		if _, dup := spec.props[k]; !dup {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (v *validator) checkString(path, s string) {
	if utf8.RuneCountInString(s) > MaxStringLen {
		v.addCodef(CodeLimitExceeded, path, "string longer than %d characters", MaxStringLen)
	}
}

func (v *validator) checkProp(path string, pr prop, val any, repeater string) {
	switch pr.kind {
	case kBool:
		if _, ok := val.(bool); !ok {
			v.addCodef(CodeInvalidType, path, "must be true or false")
		}
	case kNumber:
		if f, ok := val.(float64); !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			v.addCodef(CodeInvalidType, path, "must be a number")
		}
	case kInt:
		f, ok := val.(float64)
		if !ok || f != math.Trunc(f) || f < 0 {
			v.addCodef(CodeInvalidType, path, "must be a non-negative whole number")
		}
	case kEnum:
		s, _ := val.(string)
		if !slices.Contains(pr.enum, s) {
			v.addCodef(CodeInvalidEnum, path, "must be one of: %s", strings.Join(pr.enum, ", "))
		}
	case kString, kURL, kDate, kFieldPath, kTemplate, kExpr, kNonBlank:
		v.checkTextProp(path, pr, val, repeater)
	case kOptions, kStringList, kNumberList, kObjects, kRows:
		v.checkListProp(path, pr, val, repeater)
	case kChildren, kValue:
		// Walked / type-checked by component(), which knows the component.
	}
}

// checkTextProp checks the string-valued kinds.
func (v *validator) checkTextProp(path string, pr prop, val any, repeater string) {
	switch pr.kind {
	case kString, kURL, kDate:
		s, ok := val.(string)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be a string")
			return
		}
		v.checkString(path, s)
		if pr.kind == kURL {
			u, err := url.Parse(s)
			// A host is required (not just a port: "https://:443" has a Host
			// but no hostname, and browsers reject it), and any port must be
			// a real one.
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || !portOK(u.Port(), 1) {
				v.addf(path, "must be an absolute https:// URL with a host")
			}
		}
		if pr.kind == kDate {
			if !isCalendarDate(s) {
				v.addf(path, "must be a YYYY-MM-DD date (year 0001 or later)")
			}
		}
	case kNonBlank:
		s, ok := val.(string)
		if !ok || strings.TrimSpace(s) == "" {
			v.addf(path, "must be a non-blank string")
			return
		}
		v.checkString(path, s)
	case kFieldPath:
		s, ok := val.(string)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be a field path string")
			return
		}
		v.fieldPaths = append(v.fieldPaths, pathRef{path: path, target: s})
	case kTemplate:
		s, ok := val.(string)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be a string")
			return
		}
		v.checkString(path, s)
		holes, err := TemplateExprs(s)
		if err != nil {
			v.addCodef(CodeInvalidExpression, path, "%v", err)
			return
		}
		for _, h := range holes {
			v.exprs = append(v.exprs, exprRef{path: path, src: h, repeater: repeater})
		}
	case kExpr:
		s, ok := val.(string)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be an expression string")
			return
		}
		v.exprs = append(v.exprs, exprRef{path: path, src: s, repeater: repeater})
	case kStringList:
		arr, ok := val.([]any)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be an array of strings")
			return
		}
		for i, e := range arr {
			if _, ok := e.(string); !ok {
				v.addCodef(CodeInvalidType, fmt.Sprintf("%s[%d]", path, i), "must be a string")
				return
			}
		}
	default:
	}
}

// checkListProp checks the array-valued kinds.
func (v *validator) checkListProp(path string, pr prop, val any, repeater string) {
	switch pr.kind {
	case kOptions:
		v.options(path, val)
	case kStringList:
		arr, ok := val.([]any)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be an array of strings")
			return
		}
		for i, e := range arr {
			if _, ok := e.(string); !ok {
				v.addCodef(CodeInvalidType, fmt.Sprintf("%s[%d]", path, i), "must be a string")
				return
			}
		}
	case kNumberList:
		arr, ok := val.([]any)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be an array of numbers")
			return
		}
		for i, e := range arr {
			switch s := e.(type) {
			case float64, nil:
			case string:
				src := strings.TrimSpace(s)
				if strings.HasPrefix(src, "{{") && strings.HasSuffix(src, "}}") && !strings.Contains(src[2:len(src)-2], "{{") {
					src = strings.TrimSpace(src[2 : len(src)-2])
				}
				v.exprs = append(v.exprs, exprRef{path: fmt.Sprintf("%s[%d]", path, i), src: src, repeater: repeater})
			default:
				v.addCodef(CodeInvalidType, fmt.Sprintf("%s[%d]", path, i), "must be a number, expression string, or null (for a gap)")
				return
			}
		}
	case kObjects:
		arr, ok := val.([]any)
		if !ok || len(arr) == 0 {
			v.addCodef(CodeInvalidType, path, "must be a non-empty array of objects")
			return
		}
		if len(arr) > MaxDisplayItems {
			v.addCodef(CodeLimitExceeded, path, "at most %d entries; summarize or paginate across cards", MaxDisplayItems)
			return
		}
		if pr.entries {
			v.countRows(path, len(arr))
		}
		for i, e := range arr {
			ep := fmt.Sprintf("%s[%d]", path, i)
			obj, ok := e.(map[string]any)
			if !ok {
				v.addCodef(CodeInvalidType, ep, "must be an object")
				continue
			}
			for k, ev := range obj {
				ip, ok := pr.items[k]
				if !ok {
					v.addCodef(CodeUnknownProperty, ep+"."+k, "unknown property (allowed: %s)", strings.Join(slices.Sorted(maps.Keys(pr.items)), ", "))
					continue
				}
				v.checkProp(ep+"."+k, ip, ev, repeater)
			}
			for k, ip := range pr.items {
				if _, present := obj[k]; ip.required && !present {
					v.addCodef(CodeMissingRequiredProperty, ep+"."+k, "required")
				}
			}
		}
	case kRows:
		arr, ok := val.([]any)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be an array of row objects")
			return
		}
		if len(arr) > MaxTableRows {
			v.addCodef(CodeLimitExceeded, path, "at most %d rows; summarize or paginate across cards", MaxTableRows)
		}
		v.countRows(path, len(arr))
		for i, e := range arr {
			obj, ok := e.(map[string]any)
			if !ok {
				v.addf(fmt.Sprintf("%s[%d]", path, i), "each row must be an object keyed by column key")
				return
			}
			for k, cell := range obj {
				switch s := cell.(type) {
				case string:
					v.checkString(fmt.Sprintf("%s[%d].%s", path, i, k), s)
				case float64, bool, nil:
				default:
					v.addf(fmt.Sprintf("%s[%d].%s", path, i, k), "cells must be strings, numbers, booleans or null")
				}
			}
		}

	default:
	}
}

// optionValues decodes an options list into its values; ok=false when the
// shape is wrong (the issue is reported by options()).
func optionValues(val any) ([]string, bool) {
	arr, ok := val.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		switch o := e.(type) {
		case string:
			out = append(out, o)
		case map[string]any:
			s, ok := o["value"].(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		default:
			return nil, false
		}
	}
	return out, true
}

func (v *validator) options(path string, val any) {
	arr, ok := val.([]any)
	if !ok || len(arr) == 0 {
		v.addCodef(CodeInvalidType, path, "must be a non-empty array of strings or {value, label, description} objects")
		return
	}
	if len(arr) > MaxOptions {
		v.addCodef(CodeLimitExceeded, path, "at most %d options; narrow the list with what you already know", MaxOptions)
		return
	}
	seen := map[string]bool{}
	for i, e := range arr {
		ep := fmt.Sprintf("%s[%d]", path, i)
		var value string
		switch o := e.(type) {
		case string:
			value = o
		case map[string]any:
			s, ok := o["value"].(string)
			if !ok {
				v.addCodef(CodeMissingRequiredProperty, ep+".value", "required string")
				continue
			}
			value = s
			for k, ov := range o {
				switch k {
				case "value":
				case "label", "description":
					if _, ok := ov.(string); !ok {
						v.addCodef(CodeInvalidType, ep+"."+k, "must be a string")
					}
				default:
					v.addCodef(CodeUnknownProperty, ep+"."+k, "unknown option property (allowed: value, label, description)")
				}
			}
		default:
			v.addCodef(CodeInvalidType, ep, "must be a string or {value, label, description}")
			continue
		}
		if strings.TrimSpace(value) == "" {
			// "" is the "nothing chosen" value of select / choice and fails
			// required — an option with it could never be a real answer.
			v.addf(ep, "option values must be non-empty")
		}
		if seen[value] {
			v.addCodef(CodeDuplicateValue, ep, "duplicate option value %q", value)
		}
		seen[value] = true
	}
}

// componentRules holds the cross-property checks a flat prop table cannot
// express.
// constantConditions refuses a visible_if / disabled_if that names no input:
// it never changes, so it is either pointless or hides / disables its target
// for good — an input the user can never reach while the model waits.
func (v *validator) constantConditions(path string, obj map[string]any) {
	for _, cond := range []string{"visible_if", "disabled_if"} {
		src, ok := obj[cond].(string)
		if !ok {
			continue
		}
		refs, err := ParseExpr(src)
		if err != nil {
			continue
		}
		if len(refs) == 0 {
			v.addCodef(CodeInvalidExpression, path+"."+cond, "names no input, so it never changes; drop it (a component is shown and enabled by default)")
			continue
		}
		v.conds = append(v.conds, condRef{path: path + "." + cond, refs: refs, src: src})
		// A visible_if that reads any input it hides (the component itself,
		// or an input inside it) can lock that input away for good: "gate &&
		// !empty(name)" on name never opens once name is empty and hidden.
		// Whether some other branch could still open it depends on the
		// expression's logic, so it is refused outright — gate visibility on
		// other inputs.
		if cond == "visible_if" {
			owned := map[string]map[string]any{}
			collectInputs([]any{obj}, owned)
			for _, r := range refs {
				if _, mine := owned[r]; mine {
					v.addCodef(CodeInvalidExpression, path+".visible_if", "reads %q, an input it hides; gate visibility on other inputs only", r)
					break
				}
			}
		}
	}
}

// requiredMinBytes bounds the answer a validating submit may have to send,
// measured as the browser measures it (submissionBytes in model.ts: the
// message JSON-escaped). Every input a send can carry costs its key, quoting
// and smallest value (collect sends visible inputs even when empty), and a
// required text input its min_length (a required option input or selectable
// table its shortest option or row key) on top; a repeater's fields count once
// per item it starts with (the user can remove items only down to
// min_items). Inputs behind visible_if count too: which of them a send
// carries depends on the state the action is pressed in, so the sum is a
// protocol limit on the card rather than a judgement of any one state.
func (v *validator) requiredMinBytes() int {
	// The "[UI submission] card=<id> action=<id>" header, code fence and
	// outer quotes, with room for the longest card and action ids.
	total := 256
	for id, f := range v.fields {
		if f.obj == nil {
			continue
		}
		n := 1
		if rep, ok := v.fields[f.repeater]; ok && rep.obj != nil {
			n = 0
			if m, ok := rep.obj["min_items"].(float64); ok && m > 0 {
				n = int(min(m, MaxRepeaterItems))
			}
			// A required repeater needs at least one item to send.
			if req, _ := rep.obj["required"].(bool); req {
				n = max(n, 1)
			}
			// A disabled repeater's items cannot be removed: all are sent.
			if dis, _ := rep.obj["disabled"].(bool); dis {
				n = max(n, rep.items)
			}
			// Each item's braces and comma.
			total += 3 * n
		}
		// \"id\": and a comma — the key with its quotes escaped (the answer
		// is JSON inside a JSON-escaped message) — then the value.
		size := len(id) + 6
		dis, _ := f.obj["disabled"].(bool)
		if rep, ok := v.fields[f.repeater]; ok && rep.obj != nil {
			// A disabled repeater disables every field in its items.
			if rd, _ := rep.obj["disabled"].(bool); rd {
				dis = true
			}
		}
		req, _ := f.obj["required"].(bool)
		if val, ok := f.obj["value"]; ok && dis {
			// A disabled input sends its default, whatever it holds.
			raw, _ := json.Marshal(val)
			size += wireLen(string(raw))
		} else {
			size += minValueWire(f.typ, f.obj, req && !dis)
		}
		total += size * n
	}
	return total
}

// shortestRowKey is the wire size of a selectable table's shortest row key.
func shortestRowKey(obj map[string]any) (int, bool) {
	key, _ := obj["row_key"].(string)
	rows, _ := obj["rows"].([]any)
	short, found := 0, false
	for _, r := range rows {
		m, _ := r.(map[string]any)
		k, ok := m[key].(string)
		if !ok {
			continue
		}
		if n := wireLen(k); !found || n < short {
			short, found = n, true
		}
	}
	return short, found
}

// minValueWire is the smallest value an input can send, as the browser
// measures it (quotes escaped): an empty string, list or include/exclude
// pair; for a required input, also the smallest entry it must hold — its
// min_length, its shortest option or row key, or one typed character where
// free entry is allowed.
func minValueWire(typ string, obj map[string]any, required bool) int {
	shortestOption := func() int {
		opts, ok := optionValues(obj["options"])
		if !ok || len(opts) == 0 {
			return 0
		}
		short := wireLen(opts[0])
		for _, o := range opts[1:] {
			short = min(short, wireLen(o))
		}
		return short
	}
	custom, _ := obj["allow_custom"].(bool)
	// One entry inside a list: its escaped quotes and content.
	entry := func() int {
		if custom {
			return 4 + 1
		}
		return 4 + shortestOption()
	}
	switch typ {
	case "multi_select":
		if required {
			return 2 + entry()
		}
		return 2
	case "list_input":
		if required {
			return 2 + 4 + 1
		}
		return 2
	case "include_exclude":
		// {\"include\":[],\"exclude\":[]}
		const empty = 31
		if required {
			return empty + entry()
		}
		return empty
	case "repeater":
		return 2
	case "table":
		multi := obj["select"] == "multi"
		base := 4
		if multi {
			base = 2
		}
		if !required {
			return base
		}
		short, _ := shortestRowKey(obj)
		if multi {
			return base + 4 + short
		}
		return base + short
	}
	// A scalar: an empty string's escaped quotes.
	size := 4
	if !required {
		return size
	}
	switch typ {
	case "text_input":
		if lo, _ := obj["min_length"].(float64); lo > 0 {
			size += int(min(lo, MaxStringLen))
		}
	case "select", "choice":
		size += shortestOption()
	}
	return size
}

// wireLen is a string value's size as the browser measures an answer: JSON
// inside the message, and the message JSON-escaped again (quotes excluded,
// they are counted with the key).
func wireLen(s string) int {
	once, _ := json.Marshal(s)
	twice, _ := json.Marshal(string(once[1 : len(once)-1]))
	return len(twice) - 2
}

// defaultEntries counts the entries in the collection defaults of the inputs
// in a list (list, choice and include/exclude values).
func defaultEntries(list []any) int {
	fields := map[string]map[string]any{}
	collectInputs(list, fields)
	n := 0
	for _, f := range fields {
		switch val := f["value"].(type) {
		case []any:
			// A list_input default splits on line breaks in the browser;
			// count what it becomes, not the array length.
			typ, _ := f["type"].(string)
			if allStrings(val) {
				n += listCount(typ, f, val)
			} else {
				n += len(val)
			}
		case map[string]any:
			inc, _ := val["include"].([]any)
			exc, _ := val["exclude"].([]any)
			n += len(inc) + len(exc)
		}
	}
	return n
}

func allStrings(arr []any) bool {
	for _, e := range arr {
		if _, ok := e.(string); !ok {
			return false
		}
	}
	return true
}

// choiceOptions counts the option elements the choice and select inputs in a
// list render (a choice renders every option as a radio or segmented button,
// a select every option as an <option>).
func choiceOptions(list []any) int {
	n := 0
	walkComponents(list, func(m map[string]any) {
		if m["type"] == "choice" || m["type"] == "select" {
			if opts, ok := m["options"].([]any); ok {
				n += len(opts)
			}
		}
	})
	return n
}

// nestedDisplay totals the table rows and display-list entries, and the chart
// points × series, of the components in a list, nested ones included.
func nestedDisplay(list []any) (rows, points int) {
	walkComponents(list, func(m map[string]any) {
		switch m["type"] {
		case "table", "diff":
			r, _ := m["rows"].([]any)
			rows += len(r)
		case "badges", "facts", "status_list":
			it, _ := m["items"].([]any)
			rows += len(it)
		case "chart":
			labels, _ := m["labels"].([]any)
			series, _ := m["series"].([]any)
			points += len(labels) * max(1, len(series))
		}
	})
	return rows, points
}

// walkComponents visits every component in a list, nested ones included.
func walkComponents(list []any, visit func(map[string]any)) {
	for _, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		visit(m)
		for _, k := range []string{"children", "fields"} {
			if kids, ok := m[k].([]any); ok {
				walkComponents(kids, visit)
			}
		}
		if tabs, ok := m["tabs"].([]any); ok {
			for _, t := range tabs {
				if tm, ok := t.(map[string]any); ok {
					if kids, ok := tm["children"].([]any); ok {
						walkComponents(kids, visit)
					}
				}
			}
		}
	}
}

// countComponents counts the components in a list, nested ones included.
func countComponents(list []any) int {
	n := 0
	for _, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		n++
		for _, k := range []string{"children", "fields"} {
			if kids, ok := m[k].([]any); ok {
				n += countComponents(kids)
			}
		}
		if tabs, ok := m["tabs"].([]any); ok {
			for _, t := range tabs {
				if tm, ok := t.(map[string]any); ok {
					if kids, ok := tm["children"].([]any); ok {
						n += countComponents(kids)
					}
				}
			}
		}
	}
	return n
}

// countPoints adds chart marks to the card-wide budget, reporting where it
// first goes over.
func (v *validator) countPoints(path string, n int) {
	before := v.points
	v.points += n
	if before <= MaxCardChartPoints && v.points > MaxCardChartPoints {
		v.addCodef(CodeLimitExceeded, path, "the card's charts draw more than %d points in all (points × series); summarize or split it across cards", MaxCardChartPoints)
	}
}

// countRows adds a list's entries to the card-wide budget, reporting the
// list that first goes over it.
func (v *validator) countRows(path string, n int) {
	before := v.rows
	v.rows += n
	if before <= MaxCardRows && v.rows > MaxCardRows {
		v.addCodef(CodeLimitExceeded, path, "the card renders more than %d table rows, list entries and repeater item fields in all (a repeater counts every item it can grow to, so set max_items); summarize or split it across cards", MaxCardRows)
	}
}

// lengthRules: a text input's min_length must be reachable, within its own
// max_length and within what one answer can carry (a minimum longer than any
// string the card takes from the model can never be sent).
func (v *validator) lengthRules(path string, num func(string) (float64, bool)) {
	lo, okLo := num("min_length")
	hi, okHi := num("max_length")
	if okLo && okHi && lo > hi {
		v.addf(path, "min_length must not exceed max_length")
	}
	if okLo && lo > MaxStringLen {
		v.addCodef(CodeLimitExceeded, path+".min_length", "at most %d", MaxStringLen)
	}
}

func (v *validator) componentRules(path, typ string, obj map[string]any, repeater string) {
	v.constantConditions(path, obj)
	num := func(k string) (float64, bool) { f, ok := obj[k].(float64); return f, ok }
	// A zero cap leaves the input nothing to hold: never answerable if
	// required, never changeable otherwise.
	for _, k := range []string{"max_items", "max_length"} {
		if hi, ok := num(k); ok && hi == 0 {
			v.addf(path+"."+k, "%s 0 leaves the input nothing to hold; raise it or drop the input", k)
		}
	}
	v.requiredRules(path, typ, obj)
	switch typ {
	case "section":
		// A collapsed section's header is its only way open; it needs a name.
		if c, _ := obj["collapsible"].(bool); c {
			if t, _ := obj["title"].(string); strings.TrimSpace(t) == "" {
				v.addCodef(CodeMissingRequiredProperty, path+".title", "required when collapsible: it is the toggle that opens the section")
			}
		}
	case "text_input":
		v.lengthRules(path, num)
	case "date":
		lo, _ := obj["min"].(string)
		hi, _ := obj["max"].(string)
		if lo != "" && hi != "" && lo > hi {
			v.addf(path, "min must not be after max")
		}
	case "slider", "number":
		lo, okLo := num("min")
		hi, okHi := num("max")
		if okLo && okHi && lo >= hi {
			v.addf(path, "min must be less than max")
		}
		if st, ok := num("step"); ok && st <= 0 {
			v.addf(path+".step", "must be greater than 0")
		}
	case "multi_select", "include_exclude":
		if hi, ok := num("max_items"); ok && hi > MaxChoiceItems {
			v.addCodef(CodeLimitExceeded, path+".max_items", "at most %d", MaxChoiceItems)
		}
		_, hasOpts := obj["options"]
		custom, _ := obj["allow_custom"].(bool)
		if !hasOpts && !custom {
			v.addCodef(CodeMissingRequiredProperty, path, "needs options, or allow_custom: true for free entry")
		}
	case "progress":
		if hi, ok := num("max"); ok && hi <= 0 {
			v.addf(path+".max", "must be greater than 0")
		}
	case "list_input":
		// A paste can be enormous; the card-level max_items may narrow the
		// protocol cap but never raise it (the browser enforces the cap even
		// when max_items is absent).
		if hi, ok := num("max_items"); ok && hi > MaxListItems {
			v.addCodef(CodeLimitExceeded, path+".max_items", "at most %d", MaxListItems)
		}
	case "repeater":
		v.repeaterRules(path, obj, num)
	case "table":
		v.tableRules(path, obj, repeater)
	case "chart":
		v.chartRules(path, obj)
	}
}

func (v *validator) repeaterRules(path string, obj map[string]any, num func(string) (float64, bool)) {
	lo, okLo := num("min_items")
	hi, okHi := num("max_items")
	if okHi && hi > MaxRepeaterItems {
		v.addCodef(CodeLimitExceeded, path+".max_items", "at most %d", MaxRepeaterItems)
	}
	// min_items is materialized eagerly by the browser (one empty item each),
	// so it is bounded by the same protocol limit.
	if okLo && lo > MaxRepeaterItems {
		v.addCodef(CodeLimitExceeded, path+".min_items", "at most %d", MaxRepeaterItems)
	}
	if okLo && okHi && lo > hi {
		v.addf(path, "min_items must not exceed max_items")
	}
	if kids, ok := obj["fields"].([]any); ok {
		// Every starting item renders all of the repeater's fields, and
		// copies each field's default: list defaults count once per item.
		// A table, display list or chart among the fields renders once per
		// item too, so its rows and points count per item.
		// The budgets count the most items the repeater can reach, not the
		// ones it starts with: the user can add (or duplicate) items up to
		// max_items (200 when unset), and each new item renders every field,
		// any table, list or chart among them, and a copy of every field
		// default. Counted card-wide like everything else.
		most := max(initialItems(obj), MaxRepeaterItems)
		if okHi {
			most = max(initialItems(obj), int(min(hi, MaxRepeaterItems)))
		}
		// A disabled repeater hides add, duplicate and remove: it renders
		// exactly the items it opens with.
		if dis, _ := obj["disabled"].(bool); dis {
			most = initialItems(obj)
		}
		// Walking the fields already charged one item's tables, lists and
		// charts; the other items add the rest. Every item renders its
		// components and each choice's option buttons.
		rows, points := nestedDisplay(kids)
		weight := max(1, countComponents(kids)) + choiceOptions(kids)
		v.countRows(path, most*weight+max(most-1, 0)*rows)
		v.countPoints(path, max(most-1, 0)*points)
		if n := most * defaultEntries(kids); n > MaxListItems {
			v.addCodef(CodeLimitExceeded, path, "its field defaults hold %d list entries across the %d items it can reach, more than %d; shorten the defaults or lower max_items", n, most, MaxListItems)
		}
		v.noNestedRepeater(path+".fields", kids)
		v.disabledItems(path, obj, kids)
	}
}

// disabledItems: a disabled repeater disables every field in its items, and
// a disabled field is submitted without being validated, so each required
// field that is disabled (on its own or with the repeater) must already be
// answered in every item the browser will render (the value's items over the
// field defaults, or the min_items fresh items).
func (v *validator) disabledItems(path string, obj map[string]any, kids []any) {
	repDisabled, _ := obj["disabled"].(bool)
	fields := map[string]map[string]any{}
	collectInputs(kids, fields)
	var items []map[string]any
	if arr, ok := obj["value"].([]any); ok {
		for _, x := range arr {
			if m, ok := x.(map[string]any); ok {
				items = append(items, m)
			}
		}
	} else {
		items = make([]map[string]any, initialItems(obj))
	}
	for _, id := range slices.Sorted(maps.Keys(fields)) {
		f := fields[id]
		// A visible_if gate does not excuse it: once shown, the field is
		// disabled with the rest of the item and submitted unvalidated.
		if req, _ := f["required"].(bool); !req {
			continue
		}
		fieldDisabled, _ := f["disabled"].(bool)
		if !repDisabled && !fieldDisabled {
			continue
		}
		typ, _ := f["type"].(string)
		for i, item := range items {
			val, has := item[id]
			if !has {
				if !repDisabled {
					// The field's own default: requiredRules judges it.
					continue
				}
				val = f["value"]
			}
			if !answered(typ, val) {
				what := "the repeater is disabled"
				if !repDisabled {
					what = fmt.Sprintf("field %q is disabled", id)
				}
				v.addf(fmt.Sprintf("%s.value[%d].%s", path, i, id), "%s, so required field %q needs an answer in every item (the user cannot fill it in); give it one, or drop required or disabled", what, id)
				break
			}
		}
	}
}

// noNestedRepeater refuses a repeater anywhere under another repeater's
// fields — through section / columns / tabs wrappers too. Card state and
// error paths are one repeater level deep ("rep[i].field"), so an inner
// repeater would write to the wrong place.
func (v *validator) noNestedRepeater(path string, kids []any) {
	for i, k := range kids {
		m, ok := k.(map[string]any)
		if !ok {
			continue
		}
		kp := fmt.Sprintf("%s[%d]", path, i)
		if t, _ := m["type"].(string); t == "repeater" {
			v.addf(kp, "repeaters cannot nest (not even inside a section, columns or tabs); flatten the inner list or use a second card")
			continue
		}
		if c, ok := m["children"].([]any); ok {
			v.noNestedRepeater(kp+".children", c)
		}
		if tabs, ok := m["tabs"].([]any); ok {
			for j, t := range tabs {
				if tm, ok := t.(map[string]any); ok {
					if c, ok := tm["children"].([]any); ok {
						v.noNestedRepeater(fmt.Sprintf("%s.tabs[%d].children", kp, j), c)
					}
				}
			}
		}
	}
}

func (v *validator) tableRules(path string, obj map[string]any, repeater string) {
	if sel, _ := obj["select"].(string); sel == "" || sel == "none" {
		for _, k := range []string{"disabled", "required"} {
			if _, has := obj[k]; has {
				v.addf(path+"."+k, "only a selectable table (select: single or multi) is an input")
			}
		}
	}
	cols, _ := obj["columns"].([]any)
	if len(cols) > MaxTableColumns {
		v.addCodef(CodeLimitExceeded, path+".columns", "at most %d columns", MaxTableColumns)
	}
	keys := map[string]bool{}
	for i, c := range cols {
		if m, ok := c.(map[string]any); ok {
			if k, ok := m["key"].(string); ok {
				cp := fmt.Sprintf("%s.columns[%d].key", path, i)
				switch {
				case strings.TrimSpace(k) == "":
					v.addf(cp, "column keys must be non-empty")
				case keys[k]:
					v.addCodef(CodeDuplicateValue, cp, "duplicate column key %q", k)
				}
				keys[k] = true
			}
		}
	}
	// A cell under a key no column declares is never drawn: report it, so a
	// mistyped key is fixed rather than shown as a blank.
	tmpl, _ := obj["templates"].(bool)
	if rows, ok := obj["rows"].([]any); ok && (len(keys) > 0 || tmpl) {
		for i, r := range rows {
			m, ok := r.(map[string]any)
			if !ok {
				continue
			}
			cells := make([]string, 0, len(m))
			for k := range m {
				cells = append(cells, k)
			}
			sort.Strings(cells)
			for _, k := range cells {
				cp := fmt.Sprintf("%s.rows[%d].%s", path, i, k)
				if len(keys) > 0 && !keys[k] {
					v.addf(cp, "no column has key %q; add the column or fix the key", k)
				}
				if tmpl {
					if s, ok := m[k].(string); ok {
						holes, err := TemplateExprs(s)
						if err != nil {
							v.addCodef(CodeInvalidExpression, cp, "%v", err)
						} else {
							for _, h := range holes {
								v.exprs = append(v.exprs, exprRef{path: cp, src: h, repeater: repeater})
							}
						}
					}
				}
			}
		}
	}
	sel, _ := obj["select"].(string)
	if sel == "single" || sel == "multi" {
		if _, ok := obj["id"].(string); !ok {
			v.addCodef(CodeMissingInputID, path+".id", "required when select is single or multi (the selection is submitted under it)")
		}
		rk, _ := obj["row_key"].(string)
		if !keys[rk] {
			v.addCodef(CodeMissingRequiredProperty, path+".row_key", "required when selectable: the column key whose value identifies a row")
		} else {
			v.selectableRowKeys(path, rk, obj)
		}
	} else {
		if _, ok := obj["id"]; ok {
			v.addf(path+".id", "only a selectable table (select: single|multi) takes an id")
		}
		if _, ok := obj["required"]; ok {
			v.addf(path+".required", "only a selectable table (select: single|multi) can be required: a display table collects nothing")
		}
	}
}

// selectableRowKeys requires every row of a selectable table to carry a
// unique, non-empty STRING under row_key (the submitted identifier must be the
// row's own value, not display text derived from a number or null), and a
// default selection to name existing rows.
func (v *validator) selectableRowKeys(path, rk string, obj map[string]any) {
	rows, _ := obj["rows"].([]any)
	if req, _ := obj["required"].(bool); req && len(rows) == 0 {
		v.addf(path+".rows", "a required selectable table has no rows to pick from; add rows or drop required")
	}
	tmpl, _ := obj["templates"].(bool)
	seen := map[string]bool{}
	for i, r := range rows {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		key, ok := m[rk].(string)
		rp := fmt.Sprintf("%s.rows[%d].%s", path, i, rk)
		switch {
		case !ok || strings.TrimSpace(key) == "":
			v.addf(rp, "every row of a selectable table needs a non-empty string %q (the value submitted for that row)", rk)
		case tmpl && strings.Contains(key, "{{"):
			v.addf(rp, "row_key %q must be a static string identifier, not a {{ }} template", rk)
		case seen[key]:
			v.addCodef(CodeDuplicateValue, rp, "duplicate row_key value %q; each row needs its own", key)
		default:
			seen[key] = true
		}
	}
	var picked []string
	switch val := obj["value"].(type) {
	case string:
		if val != "" {
			picked = []string{val}
		}
	case []any:
		for _, e := range val {
			if s, ok := e.(string); ok {
				picked = append(picked, s)
			}
		}
	}
	for _, k := range picked {
		if !seen[k] {
			v.addf(path+".value", "%q is not the row_key of any row", k)
		}
	}
}

func (v *validator) chartRules(path string, obj map[string]any) {
	labels, _ := obj["labels"].([]any)
	if len(labels) > MaxChartPoints {
		v.addCodef(CodeLimitExceeded, path+".labels", "at most %d points", MaxChartPoints)
	}
	series, _ := obj["series"].([]any)
	if len(series) > MaxChartSeries {
		v.addCodef(CodeLimitExceeded, path+".series", "at most %d series", MaxChartSeries)
	}
	v.countPoints(path, len(labels)*max(1, len(series)))
	for i, s := range series {
		if m, ok := s.(map[string]any); ok {
			if vals, ok := m["values"].([]any); ok && len(vals) != len(labels) {
				v.addf(fmt.Sprintf("%s.series[%d].values", path, i), "has %s but there %s %s", plural.Count(len(vals), "value", "values"), plural.Word(len(labels), "is", "are"), plural.Count(len(labels), "label", "labels"))
			}
		}
	}
}

// checkValue type-checks an input's default value against its component.
func (v *validator) checkValue(path, typ string, obj map[string]any, val any) {
	strList := func(x any) bool {
		arr, ok := x.([]any)
		if !ok {
			return false
		}
		for _, e := range arr {
			if _, ok := e.(string); !ok {
				return false
			}
		}
		return true
	}
	inOptions := func(s string) bool {
		opts, ok := optionValues(obj["options"])
		return !ok || slices.Contains(opts, s)
	}
	switch typ {
	case "text_input":
		if s, ok := val.(string); !ok {
			v.addCodef(CodeInvalidType, path, "must be a string")
		} else if strings.TrimSpace(s) != "" {
			v.textValue(path, obj, s)
		}
	case "date":
		if s, ok := val.(string); !ok {
			v.addf(path, "must be a YYYY-MM-DD string")
		} else if s != "" {
			lo, _ := obj["min"].(string)
			hi, _ := obj["max"].(string)
			switch {
			case !isCalendarDate(s):
				v.addf(path, "must be a YYYY-MM-DD string (year 0001 or later)")
			// YYYY-MM-DD compares correctly as text.
			case lo != "" && s < lo, hi != "" && s > hi:
				v.addf(path, "%s is outside min..max", s)
			}
		}
	case "number", "slider":
		n, ok := val.(float64)
		if !ok && val != nil {
			v.addCodef(CodeInvalidType, path, "must be a number")
		}
		if ok {
			v.numberValue(path, obj, n)
		}
	case "toggle":
		if _, ok := val.(bool); !ok {
			v.addCodef(CodeInvalidType, path, "must be true or false")
		}
	case "select", "choice":
		s, ok := val.(string)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be a string option value")
		} else if s != "" && !inOptions(s) {
			v.addf(path, "%q is not one of the options", s)
		}
	default:
		v.checkCollectionValue(path, typ, obj, val, strList, inOptions)
	}
}

// checkCollectionValue type-checks the list- and object-valued inputs.
func (v *validator) checkCollectionValue(path, typ string, obj map[string]any, val any, strList func(any) bool, inOptions func(string) bool) {
	switch typ {
	case "multi_select", "list_input":
		if !strList(val) {
			v.addCodef(CodeInvalidType, path, "must be an array of strings")
			return
		}
		if typ == "multi_select" {
			custom, _ := obj["allow_custom"].(bool)
			for _, e := range val.([]any) {
				switch s := e.(string); {
				case strings.TrimSpace(s) == "" && !inOptionsStrict(obj, s):
					// The adder trims and skips empty input: a blank entry is
					// not an answer the user could have given.
					v.addf(path, "has a blank entry")
					return
				case !custom && !inOptions(s):
					v.addf(path, "%q is not one of the options (set allow_custom: true to permit free entry)", e)
					return
				}
			}
		}
		n := listCount(typ, obj, val.([]any))
		// The cap binds both the default as written and the entries the
		// browser keeps from it (a string can split into many lines).
		if typ == "list_input" && max(len(val.([]any)), n) > MaxListItems {
			v.addCodef(CodeLimitExceeded, path, "at most %d items", MaxListItems)
		}
		v.itemCount(path, obj, n)
		if typ == "multi_select" && len(val.([]any)) > MaxChoiceItems {
			v.addCodef(CodeLimitExceeded, path, "at most %d items", MaxChoiceItems)
		}
	case "include_exclude":
		m, ok := val.(map[string]any)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be {\"include\": [...], \"exclude\": [...]}")
			return
		}
		for k, side := range m {
			if k != "include" && k != "exclude" {
				v.addCodef(CodeUnknownProperty, path+"."+k, "only include and exclude are allowed")
				continue
			}
			if !strList(side) {
				v.addCodef(CodeInvalidType, path+"."+k, "must be an array of strings")
			}
		}
		v.includeExcludeEntries(path, obj, m, inOptions)
		inc, _ := m["include"].([]any)
		exc, _ := m["exclude"].([]any)
		if len(inc)+len(exc) > MaxChoiceItems {
			v.addCodef(CodeLimitExceeded, path, "at most %d entries across include and exclude", MaxChoiceItems)
		}
	case "table":
		sel, _ := obj["select"].(string)
		switch sel {
		case "single":
			if _, ok := val.(string); !ok {
				v.addCodef(CodeInvalidType, path, "a single-select table's value is one row_key string")
			}
		case "multi":
			if !strList(val) {
				v.addCodef(CodeInvalidType, path, "a multi-select table's value is an array of row_key strings")
			}
		default:
			v.addf(path, "only a selectable table takes a value")
		}
	case "repeater":
		arr, ok := val.([]any)
		if !ok {
			v.addCodef(CodeInvalidType, path, "must be an array of item objects keyed by the repeater's field ids")
			return
		}
		if len(arr) > MaxRepeaterItems {
			v.addCodef(CodeLimitExceeded, path, "at most %d items", MaxRepeaterItems)
		}
		n := 0
		for _, item := range arr {
			if _, ok := item.(map[string]any); ok {
				n++
			}
		}
		v.itemCount(path, obj, n)
		fields := map[string]map[string]any{}
		if kids, ok := obj["fields"].([]any); ok {
			collectInputs(kids, fields)
		}
		for i, item := range arr {
			m, ok := item.(map[string]any)
			if !ok {
				v.addCodef(CodeInvalidType, fmt.Sprintf("%s[%d]", path, i), "must be an object")
				continue
			}
			for k, fv := range m {
				ip := fmt.Sprintf("%s[%d].%s", path, i, k)
				f, known := fields[k]
				if !known {
					v.addf(ip, "not a field of this repeater (fields: %s)", strings.Join(slices.Sorted(maps.Keys(fields)), ", "))
					continue
				}
				// Each item value is checked exactly like a top-level default.
				ft, _ := f["type"].(string)
				v.checkValue(ip, ft, f, fv)
			}
		}
	default:
		v.addf(path, "%s does not take a value", typ)
	}
}

// itemCount checks a collection default against the input's own bounds.
// Over max_items is never a value the user could have built. Under
// min_items is fine while the user can add more, but a disabled input is
// submitted without being validated, so its default must already comply.
func (v *validator) itemCount(path string, obj map[string]any, n int) {
	if hi, ok := obj["max_items"].(float64); ok && float64(n) > hi {
		v.addf(path, "has %s, more than max_items %v", plural.Count(n, "item", "items"), hi)
	}
	if lo, ok := obj["min_items"].(float64); ok && float64(n) < lo {
		if dis, _ := obj["disabled"].(bool); dis {
			v.addf(path, "has %s, fewer than min_items %v, and the input is disabled (the user cannot add any)", plural.Count(n, "item", "items"), lo)
		}
	}
}

var lineBreaks = regexp.MustCompile(`[\r\n]+`)

// listCount is how many entries the browser keeps from a list default: a
// list_input drops blank lines (and repeats, with dedupe), like normalizeList
// in web/src/app/chat/ui/genui/model.ts.
func listCount(typ string, obj map[string]any, arr []any) int {
	if typ != "list_input" {
		return len(arr)
	}
	// dedupe defaults to on in the browser.
	dedupe := true
	if d, ok := obj["dedupe"].(bool); ok {
		dedupe = d
	}
	seen := map[string]bool{}
	n := 0
	for _, e := range arr {
		// An entry with a line break in it is that many entries.
		for _, line := range lineBreaks.Split(e.(string), -1) {
			s := strings.TrimSpace(line)
			if s == "" || (dedupe && seen[s]) {
				continue
			}
			seen[s] = true
			n++
		}
	}
	return n
}

// includeExcludeEntries refuses a default the user could not have built: an
// entry outside the options (unless allow_custom), or one in both lanes.
func (v *validator) includeExcludeEntries(path string, obj, m map[string]any, inOptions func(string) bool) {
	custom, _ := obj["allow_custom"].(bool)
	seen := map[string]string{}
	for _, k := range []string{"include", "exclude"} {
		side, _ := m[k].([]any)
		for _, e := range side {
			s, ok := e.(string)
			if !ok {
				continue
			}
			if strings.TrimSpace(s) == "" && !inOptionsStrict(obj, s) {
				v.addf(path+"."+k, "has a blank entry")
			} else if !custom && !inOptions(s) {
				v.addf(path+"."+k, "%q is not one of the options (set allow_custom: true to permit free entry)", s)
			}
			if other, dup := seen[s]; dup && other != k {
				v.addf(path, "%q is in both include and exclude", s)
			}
			seen[s] = k
		}
	}
}

// inOptionsStrict: s is literally one of the declared option values.
func inOptionsStrict(obj map[string]any, s string) bool {
	opts, ok := optionValues(obj["options"])
	return ok && slices.Contains(opts, s)
}

// collectInputs gathers the input components under a component list by id,
// descending through layout containers (but not into a nested repeater's
// fields).
func collectInputs(kids []any, into map[string]map[string]any) {
	for _, k := range kids {
		m, ok := k.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		if spec, ok := components[typ]; ok && (spec.input || typ == "table") {
			if id, ok := m["id"].(string); ok {
				into[id] = m
			}
		}
		if typ == "repeater" {
			continue
		}
		if c, ok := m["children"].([]any); ok {
			collectInputs(c, into)
		}
		if tabs, ok := m["tabs"].([]any); ok {
			for _, t := range tabs {
				if tm, ok := t.(map[string]any); ok {
					if c, ok := tm["children"].([]any); ok {
						collectInputs(c, into)
					}
				}
			}
		}
	}
}

func (v *validator) actions(raw any, hasInput bool) {
	if raw == nil {
		if hasInput && !v.allInputsReadByExprs() {
			v.addCodef(CodeMissingSubmitAction, "actions", "the card has inputs but no actions; add one with kind \"submit\" so the user can send their answers")
		}
		return
	}
	arr, ok := raw.([]any)
	if !ok {
		v.addCodef(CodeInvalidType, "actions", "must be an array of {id, label, kind, ...}")
		return
	}
	if len(arr) > MaxActions {
		v.addCodef(CodeLimitExceeded, "actions", "at most %d actions", MaxActions)
	}
	seen := map[string]bool{}
	submit := false
	for i, a := range arr {
		ap := fmt.Sprintf("actions[%d]", i)
		obj, ok := a.(map[string]any)
		if !ok {
			v.addCodef(CodeInvalidType, ap, "must be an object")
			continue
		}
		for k, val := range obj {
			pr, ok := actionProps[k]
			if !ok {
				v.addCodef(CodeUnknownProperty, ap+"."+k, "unknown action property (allowed: %s)", strings.Join(slices.Sorted(maps.Keys(actionProps)), ", "))
				continue
			}
			v.checkProp(ap+"."+k, pr, val, "")
		}
		for k, pr := range actionProps {
			if _, present := obj[k]; pr.required && !present {
				v.addCodef(CodeMissingRequiredProperty, ap+"."+k, "required")
			}
		}
		id, _ := obj["id"].(string)
		if !idRe.MatchString(id) {
			v.addCodef(CodeInvalidID, ap+".id", "ids must match %s (letters, digits and '_' only; use '_' instead of '-')", idRe.String())
		}
		if seen[id] {
			v.addCodef(CodeDuplicateID, ap+".id", "duplicate action id %q", id)
		}
		seen[id] = true
		if lbl, ok := obj["label"].(string); ok && strings.TrimSpace(lbl) == "" {
			v.addf(ap+".label", "must be non-blank: it is the button's only name")
		}
		for _, cond := range []string{"visible_if", "disabled_if"} {
			src, ok := obj[cond].(string)
			if !ok {
				continue
			}
			// A condition that names no input the user can change never
			// changes, so the button is always or never available: either the
			// condition is pointless, or the card can never be answered while
			// the model waits for it.
			refs, err := ParseExpr(src)
			if err != nil {
				continue
			}
			if len(refs) == 0 {
				v.addCodef(CodeInvalidExpression, ap+"."+cond, "names no input, so it never changes; drop it (an action is shown and enabled by default)")
			} else if v.unreachable(refs) {
				v.addCodef(CodeInvalidExpression, ap+"."+cond, "%s", unreachableMsg)
			}
		}
		// A button disabled in every state where it is shown (or never shown)
		// can never be pressed; see satisfy.go for what is decided.
		vis, _ := obj["visible_if"].(string)
		dis, _ := obj["disabled_if"].(string)
		actKind, _ := obj["kind"].(string)
		validating := (actKind == "" || actKind == "submit") && obj["validate"] != false
		if (vis != "" || dis != "") && neverUsable(vis, dis, v.inputKinds(validating)) {
			v.addCodef(CodeInvalidExpression, ap, "can never be pressed: whatever the inputs are, it is hidden or disabled (check visible_if and disabled_if together)")
		}
		if n := v.requiredMinBytes(); validating && n > MaxSubmissionBytes {
			v.addCodef(CodeLimitExceeded, ap, "the card's inputs (each key, the required fields' min_length and shortest options) add up to an answer of at least %d bytes, more than one answer carries (%d bytes); lower min_length, shorten the options or split the card", n, MaxSubmissionBytes)
		}
		if v.checkActionKind(ap, obj) {
			submit = true
		}
	}
	if hasInput && !submit && !v.allInputsReadByExprs() {
		v.addCodef(CodeMissingSubmitAction, "actions", "the card has inputs but no submit action; add one with kind \"submit\"")
	}
}

func (v *validator) checkActionKind(ap string, obj map[string]any) (isSubmit bool) {
	kind, _ := obj["kind"].(string)
	if kind == "" {
		kind = "submit"
	}
	switch kind {
	case "message":
		if m, _ := obj["message"].(string); strings.TrimSpace(m) == "" {
			v.addCodef(CodeMissingRequiredProperty, ap+".message", "required for kind %q: the text sent as the user's reply", kind)
		}
		return false
	case "copy":
		m, _ := obj["message"].(string)
		if strings.TrimSpace(m) == "" {
			v.addCodef(CodeMissingRequiredProperty, ap+".message", "required for kind %q: the text copied to the clipboard", kind)
		} else if holes, err := TemplateExprs(m); err != nil {
			v.addCodef(CodeInvalidExpression, ap+".message", "%v", err)
		} else {
			for _, h := range holes {
				v.exprs = append(v.exprs, exprRef{path: ap + ".message", src: h})
			}
		}
		return false
	case "reset":
		if _, has := obj["message"]; has {
			v.addf(ap+".message", "only kind \"message\" or \"copy\" takes a message")
		}
		if len(v.reach) == 0 {
			v.addf(ap+".kind", "kind \"reset\" requires at least one editable input on the card")
		}
		return false
	default:
		if _, has := obj["message"]; has {
			v.addf(ap+".message", "only kind \"message\" or \"copy\" takes a message")
		}
		return true
	}
}

// allInputsReadByExprs reports whether every input on the card is reachable
// and read by at least one expression outside its own props (so a submit-less
// card is a live calculator, checklist or what-if explorer rather than a form
// with dead inputs).
func (v *validator) allInputsReadByExprs() bool {
	if len(v.fields) == 0 || len(v.exprs) == 0 {
		return false
	}
	for id := range v.fields {
		if !v.reach[id] {
			return false
		}
	}
	isOwnInputProp := func(f *field, path string) bool {
		if f.typ == "repeater" || !strings.HasPrefix(path, f.path+".") {
			return false
		}
		return f.typ != "table" || !strings.HasPrefix(path, f.path+".rows[")
	}
	isInputProp := func(path string) bool {
		for _, f := range v.fields {
			if isOwnInputProp(f, path) {
				return true
			}
		}
		return false
	}
	read := map[string]bool{}
	readMember := map[string]bool{}
	hasOutputExpr := false
	for _, e := range v.exprs {
		refs, paths, err := parseExprPaths(e.src)
		if err != nil || len(refs) == 0 {
			continue
		}
		if !isInputProp(e.path) {
			hasOutputExpr = true
		}
		for _, r := range refs {
			if f, ok := v.fields[r]; ok && isOwnInputProp(f, e.path) {
				continue
			}
			read[r] = true
		}
		for _, mp := range paths {
			if len(mp) >= 2 {
				readMember[mp[0]+"."+mp[1]] = true
			}
		}
	}
	if !hasOutputExpr {
		return false
	}
	for id, f := range v.fields {
		if f.repeater != "" {
			if !read[id] && !readMember[f.repeater+"."+id] {
				return false
			}
			continue
		}
		if !read[id] {
			return false
		}
	}
	return true
}

// immutable: an enabled input whose own shape leaves the user nothing to
// change, so a condition on it is as fixed as one on a disabled input. (A
// zero max_items / max_length is refused outright in componentRules.)
func immutable(typ string, m map[string]any) bool {
	custom, _ := m["allow_custom"].(bool)
	switch typ {
	case "slider":
		lo, okLo := m["min"].(float64)
		hi, okHi := m["max"].(float64)
		return okLo && okHi && lo == hi
	case "multi_select", "include_exclude":
		opts, _ := optionValues(m["options"])
		return !custom && len(opts) == 0
	case "table":
		rows, _ := m["rows"].([]any)
		sel, _ := m["select"].(string)
		return sel != "" && len(rows) == 0
	}
	return false
}

// requiredRules: a required input must be answerable. A zero cap can never be
// satisfied, and a disabled field is never validated in the browser but is
// still submitted, so required + disabled needs an answer already in place.
func (v *validator) requiredRules(path, typ string, obj map[string]any) {
	if req, _ := obj["required"].(bool); !req {
		return
	}
	val := obj["value"]
	if _, has := obj["value"]; !has && typ == "slider" {
		// A slider with no value starts at min (defaultValue in model.ts),
		// which is a real answer.
		val = obj["min"]
	}
	if dis, _ := obj["disabled"].(bool); dis && !answered(typ, val) {
		v.addf(path+".required", "a disabled required field needs a value that answers it (the user cannot fill it in); give it one, or drop required or disabled")
	}
}

// answered reports whether a default satisfies `required` for its input type
// (mirroring checkField's emptiness test; a toggle must be on).
func answered(typ string, val any) bool {
	switch x := val.(type) {
	case nil:
		return false
	case bool:
		return typ != "toggle" || x
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		if typ == "list_input" {
			// The browser drops blank lines (normalizeList).
			for _, e := range x {
				if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
					return true
				}
			}
			return false
		}
		return len(x) > 0
	case map[string]any:
		if typ == "include_exclude" {
			inc, _ := x["include"].([]any)
			exc, _ := x["exclude"].([]any)
			return len(inc)+len(exc) > 0
		}
		return true
	default:
		return true
	}
}

// numberValue refuses a number / slider default outside its own [min, max] or
// off the step grid from min. A slider's native range control would coerce it
// (the thumb shows one number, the card submits another); a disabled number
// skips the browser's own check yet still submits the value.
func (v *validator) numberValue(path string, obj map[string]any, n float64) {
	minV, hasMin := obj["min"].(float64)
	maxV, hasMax := obj["max"].(float64)
	if (hasMin && n < minV) || (hasMax && n > maxV) {
		v.addf(path, "%v is outside min..max", n)
		return
	}
	step, ok := obj["step"].(float64)
	if !ok && obj["type"] == "slider" {
		// A range control with no step attribute steps by 1 (the HTML
		// default the renderer applies), so its value snaps to that grid.
		step, ok = 1, true
	}
	if ok && step > 0 {
		base := 0.0
		if hasMin {
			base = minV
		}
		q := (n - base) / step
		if math.Abs(q-math.Round(q)) > 1e-9 {
			v.addf(path, "%v is not on the step grid (min + k × step)", n)
		}
	}
}

// textValue checks a text default against the input's own rules, as
// checkField does in the browser: a disabled field is never validated there
// but still submitted, so an invalid default would reach the model.
func (v *validator) textValue(path string, obj map[string]any, s string) {
	// The browser measures String.length: UTF-16 code units.
	n := len(utf16.Encode([]rune(s)))
	if lo, ok := obj["min_length"].(float64); ok && float64(n) < lo {
		v.addf(path, "is shorter than min_length %v", lo)
	}
	if hi, ok := obj["max_length"].(float64); ok && float64(n) > hi {
		v.addf(path, "is longer than max_length %v", hi)
	}
	t := strings.TrimSpace(s)
	switch obj["format"] {
	case "email":
		if !emailRe.MatchString(t) {
			v.addf(path, "is not an email address (format \"email\")")
		}
	case "url":
		if u, err := url.Parse(t); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || !portOK(u.Port(), 0) {
			v.addf(path, "is not an absolute http(s) URL (format \"url\")")
		}
	}
}

// portOK: no port, or a number in [lo, 65535] (the browser's URL parser
// refuses anything above).
func portOK(port string, lo int) bool {
	if port == "" {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= lo && n <= 65535
}

// emailRe mirrors EMAIL_RE in web/src/app/chat/ui/genui/model.ts: the HTML
// spec's valid email address, plus a dot in the domain.
var emailRe = regexp.MustCompile("^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@" + emailLabel + "(?:\\." + emailLabel + ")+$")

const emailLabel = "[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?"

// isCalendarDate: a real YYYY-MM-DD day an HTML date input can hold. The
// input has no year 0, which time.Parse accepts. Mirrors isCalendarDate in
// web/src/app/chat/ui/genui/model.ts.
func isCalendarDate(s string) bool {
	t, err := time.Parse("2006-01-02", s)
	return err == nil && t.Year() >= 1
}

const unreachableMsg = "reads only inputs the user can never reach (disabled, or hidden behind conditions that never open, this one included), so it never changes; gate it on an input the user can edit"

// unreachable reports whether a condition's input references are all inputs
// the user can never reach (see reachableInputs). A reference that is not an
// input (index, or an unknown id the expression check reports) leaves the
// condition alone.
func (v *validator) unreachable(refs []string) bool {
	inputs := 0
	for _, r := range refs {
		if _, ok := v.fields[r]; !ok {
			return false
		}
		if v.reach[r] {
			return false
		}
		inputs++
	}
	return inputs > 0
}

// gated is one input as reachableInputs sees it: the conditions on the path
// to it (its own visible_if / disabled_if and every enclosing component's)
// and whether it, or an enclosing repeater, is disabled.
type gated struct {
	gates [][]string
	// shows: input ids read by visible_if conditions on the path (own and
	// enclosing) — the edges visibilityCycles follows.
	shows []string
	fixed bool
}

// reachableInputs computes which inputs the user can ever get to edit. An
// input is reachable when it is not disabled and every condition on its path
// reads at least one reachable input — a fixed point, so a gate on a disabled
// input, a gate on the input itself, and a cycle of gates (a shown by b, b by
// a) all come out unreachable. Conditions that read no input are refused
// elsewhere and do not gate here.
func reachableInputs(comps []any) (map[string]bool, map[string]gated) {
	info := map[string]gated{}
	var walk func(list []any, gates [][]string, shows []string, fixed bool)
	walk = func(list []any, gates [][]string, shows []string, fixed bool) {
		for _, k := range list {
			m, ok := k.(map[string]any)
			if !ok {
				continue
			}
			own := gates
			ownShows := shows
			for _, cond := range []string{"visible_if", "disabled_if"} {
				if src, ok := m[cond].(string); ok {
					if refs, err := ParseExpr(src); err == nil && len(refs) > 0 {
						own = append(append([][]string{}, own...), refs)
						if cond == "visible_if" {
							ownShows = append(append([]string{}, ownShows...), refs...)
						}
					}
				}
			}
			typ, _ := m["type"].(string)
			f := fixed || immutable(typ, m)
			if d, _ := m["disabled"].(bool); d {
				f = true
			}
			if spec, ok := components[typ]; ok && (spec.input || typ == "table") {
				if id, ok := m["id"].(string); ok {
					info[id] = gated{gates: own, shows: ownShows, fixed: f}
				}
			}
			if c, ok := m["children"].([]any); ok {
				walk(c, own, ownShows, f)
			}
			if c, ok := m["fields"].([]any); ok {
				walk(c, own, ownShows, f)
			}
			if tabs, ok := m["tabs"].([]any); ok {
				for _, t := range tabs {
					if tm, ok := t.(map[string]any); ok {
						if c, ok := tm["children"].([]any); ok {
							walk(c, own, ownShows, f)
						}
					}
				}
			}
		}
	}
	walk(comps, nil, nil, false)
	reach := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for id, g := range info {
			if reach[id] || g.fixed {
				continue
			}
			ok := true
			for _, refs := range g.gates {
				if !opens(refs, info, reach) {
					ok = false
					break
				}
			}
			if ok {
				reach[id] = true
				changed = true
			}
		}
	}
	return reach, info
}

// visibilityCycles returns, sorted, the inputs whose visibility depends on
// itself through other inputs (a shown by b, b shown by a — also when each
// condition also reads an editable gate: "gate && b" / "gate && a" with both
// false never opens). Whether such a cycle can open depends on the values and
// the logic, so it is refused: gate visibility on inputs outside the cycle.
func visibilityCycles(info map[string]gated) []string {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	onCycle := map[string]bool{}
	var stack []string
	var visit func(id string)
	visit = func(id string) {
		color[id] = grey
		stack = append(stack, id)
		for _, dep := range info[id].shows {
			if _, isInput := info[dep]; !isInput || dep == id {
				continue // self-reference is reported on its own
			}
			switch color[dep] {
			case white:
				visit(dep)
			case grey:
				for i := len(stack) - 1; i >= 0; i-- {
					onCycle[stack[i]] = true
					if stack[i] == dep {
						break
					}
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = black
	}
	ids := make([]string, 0, len(info))
	for id := range info {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if color[id] == white {
			visit(id)
		}
	}
	out := make([]string, 0, len(onCycle))
	for id := range onCycle {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// opens: a gate can change if it reads a reachable input, or anything that is
// not an input at all (index, or an id the expression check reports).
func opens(refs []string, info map[string]gated, reach map[string]bool) bool {
	for _, r := range refs {
		if _, isInput := info[r]; !isInput || reach[r] {
			return true
		}
	}
	return false
}

func (v *validator) fieldErrors(raw any) {
	if raw == nil {
		return
	}
	arr, ok := raw.([]any)
	if !ok {
		v.addCodef(CodeInvalidType, "field_errors", "must be an array of {field, message}")
		return
	}
	if len(arr) > MaxFieldErrors {
		v.addCodef(CodeLimitExceeded, "field_errors", "at most %d", MaxFieldErrors)
		return
	}
	for i, e := range arr {
		ep := fmt.Sprintf("field_errors[%d]", i)
		obj, ok := e.(map[string]any)
		if !ok {
			v.addCodef(CodeInvalidType, ep, "must be {field, message}")
			continue
		}
		for k, val := range obj {
			pr, ok := fieldErrorProps[k]
			if !ok {
				v.addCodef(CodeUnknownProperty, ep+"."+k, "unknown property (allowed: field, message)")
				continue
			}
			v.checkProp(ep+"."+k, pr, val, "")
		}
		for k, pr := range fieldErrorProps {
			if _, present := obj[k]; pr.required && !present {
				v.addCodef(CodeMissingRequiredProperty, ep+"."+k, "required")
			}
		}
	}
}

var fieldPathRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\[(\d+)\]\.([A-Za-z_][A-Za-z0-9_]*))?$`)

// checkFieldPath validates a field_errors / status_list target: "id" for a
// card-level input, or "repeater[i].field" for a field of one repeater item.
func (v *validator) checkFieldPath(path string) string {
	m := fieldPathRe.FindStringSubmatch(path)
	if m == nil {
		return `must be "field_id" or "repeater_id[index].field_id"`
	}
	root, ok := v.fields[m[1]]
	if !ok {
		return fmt.Sprintf("no input with id %q", m[1])
	}
	if m[2] == "" {
		if root.repeater != "" {
			return fmt.Sprintf("%q is a field of repeater %q; address it as %s[index].%s", m[1], root.repeater, root.repeater, m[1])
		}
		return disabledTarget(root)
	}
	if root.typ != "repeater" {
		return fmt.Sprintf("%q is not a repeater", m[1])
	}
	inner, ok := v.fields[m[3]]
	if !ok || inner.repeater != m[1] {
		return fmt.Sprintf("%q is not a field of repeater %q", m[3], m[1])
	}
	if idx, err := strconv.Atoi(m[2]); err != nil || idx >= root.items {
		return fmt.Sprintf("repeater %q opens with %s; there is no item %s", m[1], plural.Count(root.items, "item", "items"), m[2])
	}
	if msg := disabledTarget(root); msg != "" {
		return msg
	}
	return disabledTarget(inner)
}

// disabledTarget refuses a field error on a disabled input: the user cannot
// edit it to clear the error, and a disabled input is submitted unvalidated,
// so the card would resend the rejected value. Re-show the card with the
// input editable instead.
func disabledTarget(f *field) string {
	if dis, _ := f.obj["disabled"].(bool); dis {
		return fmt.Sprintf("%q is disabled, so the user cannot fix it; make it editable in this card or drop the error", f.id)
	}
	return ""
}

// initialItems is how many items a repeater shows when the card opens:
// its value's length, else max(1, min_items) — mirroring defaultValue in
// web/src/app/chat/ui/genui/model.ts.
func initialItems(obj map[string]any) int {
	if arr, ok := obj["value"].([]any); ok {
		return len(arr)
	}
	if lo, ok := obj["min_items"].(float64); ok && lo > 1 {
		// Over the cap is refused (repeaterRules); clamp first so a huge
		// min_items never sizes an allocation or overflows int.
		return int(min(lo, MaxRepeaterItems))
	}
	return 1
}

// resolveExprs parses every collected expression and checks each name it
// reads is in scope: a card-level input anywhere; inside a repeater, also
// that repeater's own fields and "index". A repeater field read from outside
// its repeater is refused with the aggregate spelling that works.
func (v *validator) resolveExprs() {
	for _, e := range v.exprs {
		refs, paths, err := parseExprPaths(e.src)
		if err != nil {
			v.addCodef(CodeInvalidExpression, e.path, "expression %q: %v", truncate.Runes(e.src, 120, "…"), err)
			continue
		}
		for _, r := range refs {
			if r == "index" {
				if e.repeater == "" {
					v.addCodef(CodeInvalidExpression, e.path, "expression %q: index is only defined inside a repeater's fields", truncate.Runes(e.src, 120, "…"))
				}
				continue
			}
			f, ok := v.fields[r]
			if !ok {
				v.addCodef(CodeInvalidExpression, e.path, "expression %q reads %q, which is not an input id on this card (inputs: %s)", truncate.Runes(e.src, 120, "…"), r, v.inputNames())
				continue
			}
			if f.repeater != "" && f.repeater != e.repeater {
				v.addCodef(CodeInvalidExpression, e.path, "expression %q reads %q, a field of repeater %q; outside that repeater use %s.%s (an array) with sum/count/join", truncate.Runes(e.src, 120, "…"), r, f.repeater, f.repeater, r)
			}
		}
		for _, mp := range paths {
			if f, ok := v.fields[mp[0]]; ok && len(mp) > 1 {
				if msg := v.memberError(f, mp[1:]); msg != "" {
					v.addCodef(CodeInvalidExpression, e.path, "expression %q reads %s: %s", truncate.Runes(e.src, 120, "…"), strings.Join(mp, "."), msg)
				}
			}
		}
	}
	for _, fp := range v.fieldPaths {
		if msg := v.checkFieldPath(fp.target); msg != "" {
			v.addf(fp.path, "%s", msg)
			continue
		}
		// A field error blocks submit until the user edits that field, so it
		// must name one they can edit. (A status_list Fix link on such a
		// field just does not render.)
		if strings.HasPrefix(fp.path, "field_errors") {
			m := fieldPathRe.FindStringSubmatch(fp.target)
			leaf := m[1]
			if m[3] != "" {
				leaf = m[3]
			}
			if !v.reach[leaf] {
				v.addf(fp.path, "%q is an input the user can never change (disabled, or never shown), so an error on it could never be fixed; report it in the card text instead", fp.target)
			}
		}
	}
}

// memberError checks the member names read off a field: a repeater exposes
// its own fields (each an array across items), an include_exclude its two
// lanes, and nothing else has members. A typo here would otherwise evaluate
// to null in the browser and silently zero a total or flip a condition.
func (v *validator) memberError(f *field, members []string) string {
	switch f.typ {
	case "repeater":
		inner, ok := v.fields[members[0]]
		if !ok || inner.repeater != f.id {
			return fmt.Sprintf("%q is not a field of repeater %q (fields: %s)", members[0], f.id, v.repeaterFieldNames(f.id))
		}
		if len(members) > 1 {
			return v.memberError(inner, members[1:])
		}
		return ""
	case "include_exclude":
		if members[0] != "include" && members[0] != "exclude" {
			return fmt.Sprintf("an include_exclude value has only .include and .exclude, not %q", members[0])
		}
		if len(members) > 1 {
			return "include / exclude are lists of strings and have no fields"
		}
		return ""
	default:
		return fmt.Sprintf("%q is a %s input and has no fields", f.id, f.typ)
	}
}

func (v *validator) repeaterFieldNames(rep string) string {
	var names []string
	for id, f := range v.fields {
		if f.repeater == rep {
			names = append(names, id)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func (v *validator) inputNames() string {
	names := make([]string, 0, len(v.fields))
	for k := range v.fields {
		names = append(names, k)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "none"
	}
	if len(names) > maxNamesInHintText {
		names = append(names[:maxNamesInHintText], "…")
	}
	return strings.Join(names, ", ")
}

// componentProps checks one component's own properties, recursing into
// children and tabs.
func (v *validator) componentProps(path, typ string, spec compSpec, obj map[string]any, depth int, repeater string) {
	for k, val := range obj {
		pr, ok := spec.props[k]
		if !ok {
			pr, ok = commonProps[k]
		}
		if !ok {
			v.addCodef(CodeUnknownProperty, path+"."+k, "unknown property for %s (allowed: %s)", typ, strings.Join(propNames(spec), ", "))
			continue
		}
		if k == "type" || k == "id" {
			continue
		}
		if pr.kind == kValue {
			continue // an input default: checked once the component is known
		}
		if pr.kind == kChildren {
			kids, ok := val.([]any)
			if !ok || len(kids) == 0 {
				v.addCodef(CodeInvalidType, path+"."+k, "must be a non-empty array of components")
				continue
			}
			if typ == "columns" && len(kids) > MaxColumns {
				v.addCodef(CodeLimitExceeded, path+"."+k, "at most %d columns", MaxColumns)
			}
			inner := repeater
			if spec.scope {
				inner, _ = obj["id"].(string)
			}
			for i, kid := range kids {
				v.component(fmt.Sprintf("%s.%s[%d]", path, k, i), kid, depth+1, inner)
			}
			continue
		}
		if k == "tabs" {
			v.tabs(path, val, depth, repeater)
			continue
		}
		scope := repeater
		if spec.scope && k == "item_label" {
			scope, _ = obj["id"].(string)
		}
		v.checkProp(path+"."+k, pr, val, scope)
	}
	for k, pr := range spec.props {
		if _, present := obj[k]; pr.required && !present {
			v.addCodef(CodeMissingRequiredProperty, path+"."+k, "required for %s", typ)
		}
	}
}
