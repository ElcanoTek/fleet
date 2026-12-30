// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// The grammar of a plain letter. Before adding to it: could this, in any mail
// program, show a reader something the text does not say, or keep from them
// something it does? If that depends on what else is in the mail, leave it out,
// or bound the sum (mailtext.go does that for room).

// inside says what each element may hold, as the names of its children with a
// space after each (#text for text that is more than white space). What an
// element holds outside these a browser would move somewhere else.
var inside = func() map[string]*regexp.Regexp {
	const (
		inline = `#text|span|b|strong|i|em|u|a|code|br`
		flow   = inline + `|div|p|hr|h1|h2|h3|h4|h5|h6|ul|ol|blockquote|table`
	)
	out := map[string]*regexp.Regexp{}
	add := func(content string, names ...string) {
		re := regexp.MustCompile(`^(?:` + content + `)$`)
		for _, n := range names {
			out[n] = re
		}
	}
	add(`html |(?:head )?body |(?:(?:`+flow+`) )*`, "#root")
	add(`(?:head )?body `, "html")
	add(`(?:meta )*(?:title )?(?:meta )*`, "head")
	add(`(?:(?:`+flow+`) )*`, "body", "div", "blockquote", "li", "td", "th")
	add(`(?:(?:`+inline+`) )*`, "p", "h1", "h2", "h3", "h4", "h5", "h6", "span", "b", "strong", "i", "em", "u", "a", "code")
	add(`(?:li )*`, "ul", "ol")
	add(`(?:thead )?(?:(?:tbody )*|(?:tr )*)(?:tfoot )?`, "table")
	add(`(?:tr )*`, "thead", "tbody", "tfoot")
	add(`(?:(?:td|th) )*`, "tr")
	add(``, "br", "hr", "meta", "title")
	return out
}()

// roomy are the elements that may set room around themselves: blocks, so that
// it cannot reach the words before or after them in a line.
var roomy = strings.Fields("body div p hr h1 h2 h3 h4 h5 h6 ul ol li blockquote table th td")

func isCell(tag string) bool { return tag == "td" || tag == "th" }

func isTablePart(tag string) bool {
	return isCell(tag) || slices.Contains([]string{"table", "thead", "tbody", "tfoot", "tr"}, tag)
}

func isInline(tag string) bool {
	return slices.Contains([]string{"#text", "span", "b", "strong", "i", "em", "u", "a", "code", "br"}, tag)
}

const maxDepth = 16

// The four sides, in the order CSS names them.
const (
	top = iota
	right
	bottom
	left
)

type node struct {
	tag    string
	text   string // of #text
	kids   []*node
	parent *node
	table  *node // the table a table part belongs to

	px       float64 // font size
	small    float64 // the same if code is drawn smaller, as browsers do on their own
	line     float64 // line-height
	href     string
	numbered bool // a list with numbers
	unseen   bool // an hr without a line
	faint    bool // a border nobody sees on white

	margin, border, padding [4]float64

	maxWidth float64
	spacing  float64 // between cells
	cellRoom float64 // cellpadding
	ruled    bool    // a table with lines around its cells from its border attribute
	lined    float64 // of a table: the widest line beside some cell

	// Set while writing: the room on both sides and on the left, from the edge
	// of the page to the words, and the width that is left for them.
	side, before, width float64
}

func newNode(tag string, in *node) *node {
	n := &node{tag: tag, parent: in, table: in.table, px: in.px, small: in.small, line: in.line, maxWidth: math.Inf(1)}
	switch tag {
	case "table":
		n.table, n.spacing, n.cellRoom = n, 2, 1
	case "td", "th":
		if n.table != nil {
			n.padding = [4]float64{n.table.cellRoom, n.table.cellRoom, n.table.cellRoom, n.table.cellRoom}
		}
	}
	return n
}

// parse reads body into its elements. ok is false when anything in it is
// outside the grammar. It works on the tags as written, not on what a browser
// makes of wrong ones: every element has to be closed, in order. old asks for
// what browsers do without a doctype, where a table starts again at 16px.
func parse(body string, old bool) (root *node, standard, ok bool) {
	root, ok = &node{tag: "#root", px: 16, small: 16, line: normalLine, maxWidth: math.Inf(1)}, true
	open := []*node{root}
	first := true
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		kind := z.Next()
		raw := string(z.Raw()) // before Token, which works in the same bytes
		if kind == html.ErrorToken {
			ok = ok && raw == "" // else it ends in half a tag
			break
		}
		t := z.Token()
		in := open[len(open)-1]
		switch kind {
		case html.TextToken:
			if skipped(in.tag) {
				continue
			}
			n := newNode("#text", in)
			n.text = t.Data
			in.kids = append(in.kids, n)
			first = first && blank(t.Data)
		case html.StartTagToken, html.SelfClosingTagToken:
			n := newNode(t.Data, in)
			if old && n.tag == "table" {
				n.px, n.small = 16, 16
			}
			ok = n.read(t.Attr) && isTag(raw) && len(attribute.FindAllString(raw, -1)) == len(t.Attr) && ok
			in.kids = append(in.kids, n)
			first = false
			if n.tag == "a" && slices.ContainsFunc(open, func(o *node) bool { return o.tag == "a" }) || len(open) > maxDepth {
				ok = false
			}
			// Deeper elements stay beside each other: the text keeps its order.
			if n.tag != "br" && n.tag != "hr" && n.tag != "meta" && len(open) <= maxDepth {
				open = append(open, n)
			}
		case html.EndTagToken:
			if len(open) > 1 && in.tag == t.Data {
				ok = in.holds() && isEndTag(raw) && ok
				open = open[:len(open)-1]
			} else {
				ok = false
			}
		case html.DoctypeToken:
			standard = first && strings.EqualFold(t.Data, "html")
			ok, first = ok && standard, false
		case html.CommentToken, html.ErrorToken: // also CDATA and <?…>
			ok = false
		}
	}
	if !slices.ContainsFunc(root.kids, func(n *node) bool { return n.tag == "html" || n.tag == "body" }) {
		root.margin = around(8) // the page's own
	}
	return root, standard, ok && len(open) == 1 && root.holds()
}

func around(v float64) [4]float64 { return [4]float64{v, v, v, v} }

// skipped are the elements whose text is not words.
func skipped(tag string) bool {
	return tag == "style" || tag == "script" || tag == "title" || tag == "noscript" || tag == "textarea"
}

func blank(s string) bool { return strings.Trim(s, " \t\n\r\f") == "" }

func (n *node) holds() bool {
	var names strings.Builder
	for _, k := range n.kids {
		if k.tag != "#text" || !blank(k.text) {
			names.WriteString(k.tag + " ")
		}
	}
	re := inside[n.tag]
	return re != nil && re.MatchString(names.String())
}

func match(pattern string) func(string) bool {
	return regexp.MustCompile(`^(?:` + pattern + `)$`).MatchString
}

var (
	isLang     = match(`[A-Za-z0-9-]{1,35}`)
	isRel      = match(`(?:noopener|noreferrer|nofollow|external)(?: (?:noopener|noreferrer|nofollow|external))*`)
	isScope    = match(`row|col|rowgroup|colgroup`)
	isSpacing  = match(`1?[0-9]|20`)
	isViewport = match(`width=device-width(?:, ?initial-scale=1(?:\.0)?)?`)
	isUTF8     = match(`(?i)text/html; ?charset=utf-8`)
	// No space, no backslash and no letter a browser would rewrite.
	isAddress = match(`(?:https?://|mailto:|tel:)[!-\[\]-~]+`)
)

// A start tag in the ordinary spelling. The tokenizer keeps the first of two
// attributes of one name; a mail program may keep the other.
var (
	attribute = regexp.MustCompile(attributeForm)
	isTag     = match(`<[a-zA-Z0-9]+(?:` + attributeForm + `)*\s*/?>`)
	isEndTag  = match(`</[a-zA-Z0-9]+>`)
)

const attributeForm = `\s+[a-zA-Z-]+=(?:"[^"]*"|'[^']*'|[\w.:/#%-]+)`

// read takes in n's attributes; false when one is not in the grammar.
func (n *node) read(attrs []html.Attribute) bool {
	ok := true
	got := map[string]string{}
	for _, a := range attrs {
		got[a.Key] = a.Val
	}
	if n.tag == "meta" {
		return len(got) == 1 && strings.EqualFold(got["charset"], "utf-8") ||
			len(got) == 2 && got["name"] == "viewport" && isViewport(got["content"]) ||
			len(got) == 2 && strings.EqualFold(got["http-equiv"], "content-type") && isUTF8(got["content"])
	}
	for key, v := range got {
		ok = ok && (key == "style" || n.takes(key, v))
	}
	n.href = strings.TrimSpace(got["href"])
	n.numbered = n.tag == "ol"
	return n.style(got["style"]) && ok
}

func (n *node) takes(key, v string) bool {
	switch key {
	case "lang":
		return isLang(v)
	case "dir":
		return v == "ltr"
	case "href":
		return n.tag == "a" && isAddress(v)
	case "target":
		return n.tag == "a" && v == "_blank"
	case "rel":
		return n.tag == "a" && isRel(v)
	case "scope":
		return isCell(n.tag) && isScope(v)
	case "align":
		return isCell(n.tag) && isAlign(v)
	case "valign":
		return isCell(n.tag) && (v == "top" || v == "middle")
	case "role":
		return isTablePart(n.tag) && v == "presentation"
	case "width":
		return n.tag == "table" && v == "100%"
	case "border":
		n.ruled = v == "1"
		return n.tag == "table" && (v == "0" || v == "1")
	case "cellpadding":
		n.cellRoom, _ = strconv.ParseFloat(v, 64)
		return n.tag == "table" && isSpacing(v)
	case "cellspacing":
		n.spacing, _ = strconv.ParseFloat(v, 64)
		return n.tag == "table" && isSpacing(v)
	}
	return false
}

// ── Styles ───────────────────────────────────────────────────────────────

const (
	number = `(?:\d{1,3}(?:\.\d{1,4})?)`
	size   = `(?:0|` + number + `(?:px|pt|em))`
	family = `(?:[a-z0-9-]+(?: [a-z0-9-]+)*|"[a-z0-9 -]+"|'[a-z0-9 -]+')`

	normalLine = 1.2
	// monospace is how much smaller browsers draw code whose font nobody set.
	monospace = 13.0 / 16
	maxRoomPx = 60
	// Letters outside these sizes can be missed.
	minTextPx, maxTextPx = 10, 40
)

var (
	isWeight     = match(`normal|bold|[1-9]00`)
	isLineHeight = match(`[12](?:\.\d{1,4})?|3(?:\.0{1,4})?`)
	isAlign      = match(`left|start|center|right`)
	isFamily     = match(family + `(?: ?, ?` + family + `)*`)
	isMaxWidth   = match(`(?:[3-9]\d\d|[12]\d{3})px`)
	isSize       = match(size)
	sides        = regexp.MustCompile(`^(margin|padding|border)(?:-(top|right|bottom|left))?$`)
	borderParts  = regexp.MustCompile(`^(?:0|none|([0-3])px (?:solid|dashed|dotted)(?: (.+))?)$`)
)

// ownRoom is what browsers give an element that asks for nothing. Two margins
// that meet become one there and are counted twice here.
func (n *node) ownRoom() {
	em := map[string]float64{"p": 1, "h1": .67, "h2": .83, "h3": 1, "h4": 1.33, "h5": 1.67, "h6": 2.33, "ul": 1, "ol": 1, "blockquote": 1, "hr": .5}[n.tag]
	n.margin[top], n.margin[bottom] = em*n.px, em*n.px
	switch n.tag {
	case "body":
		n.margin = around(8)
	case "blockquote":
		n.margin[left], n.margin[right] = 40, 40
	case "ul", "ol":
		n.padding[left] = 40
	case "hr":
		n.border[top] = 1
	}
}

// style reads an inline style; false when a declaration is not in the grammar.
// What a mail program could read differently from this simple split (escapes,
// comments, functions, !important) is in no allowed value.
func (n *node) style(css string) bool {
	parent, small := n.px, n.small
	if em := map[string]float64{"h1": 2, "h2": 1.5, "h3": 1.17, "h5": 0.83, "h6": 0.67}[n.tag]; em > 0 {
		n.px, n.small = n.px*em, n.small*em
	}
	if n.tag == "code" {
		n.small *= monospace
	}
	type decl struct{ prop, val string }
	var decls []decl
	seen, ok := map[string]bool{}, true
	for _, d := range strings.Split(css, ";") {
		if blank(d) {
			continue
		}
		prop, val, found := strings.Cut(d, ":")
		prop = strings.ToLower(strings.Trim(prop, " \t\n"))
		ok = ok && found && !seen[prop]
		seen[prop] = true
		// Only ASCII space separates anything in CSS.
		val = strings.ToLower(strings.Join(strings.FieldsFunc(val, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' }), " "))
		if prop != "font-size" {
			decls = append(decls, decl{prop, val})
			continue
		}
		// First: em in the other values counts in it.
		px, isSize := pixels(val, parent)
		if ok = ok && isSize && px >= 11 && px <= maxTextPx; isSize {
			n.px, n.small = px, px
			if strings.HasSuffix(val, "em") {
				if n.small, _ = pixels(val, small); n.tag == "code" {
					n.small *= monospace
				}
			}
		}
	}
	n.ownRoom()
	for _, d := range decls { // in order: a later one adds to a shorthand
		ok = n.allows(d.prop, d.val) && ok
	}
	return ok
}

func (n *node) allows(prop, v string) bool {
	switch prop {
	case "font-family":
		return knownFonts(v)
	case "font-weight":
		return isWeight(v)
	case "font-style":
		return v == "normal" || v == "italic"
	case "line-height":
		n.line, _ = strconv.ParseFloat(v, 64)
		return isLineHeight(v)
	case "text-align":
		return isAlign(v)
	case "text-decoration":
		return v == "none" || v == "underline"
	case "color":
		// Nothing in the grammar has a background, so the text is on white.
		c, known := parseColour(v)
		return known && onWhite(c) >= minContrast
	}
	if at := sides.FindStringSubmatch(prop); at != nil {
		if at[1] == "border" {
			return n.edge(at[2], v)
		}
		return n.room(at[1], at[2], v)
	}
	switch {
	case prop == "max-width" && !isTablePart(n.tag) && slices.Contains(roomy, n.tag):
		n.maxWidth, _ = pixels(v, 0)
		return isMaxWidth(v)
	case prop == "width" && n.tag == "table":
		return v == "100%"
	case prop == "vertical-align" && isCell(n.tag):
		return v == "top" || v == "middle"
	case prop == "list-style-type" && (n.tag == "ul" || n.tag == "ol"):
		n.numbered = v == "decimal"
		return v == "decimal" || v == "disc"
	case prop == "border-collapse" && n.tag == "table":
		if v == "collapse" {
			n.spacing = 0
		}
		return v == "collapse" || v == "separate"
	}
	return false
}

// at is the sides a property without or with a name sets.
func at(name string) []int {
	if i := slices.Index([]string{"top", "right", "bottom", "left"}, name); i >= 0 {
		return []int{i}
	}
	return []int{top, right, bottom, left}
}

func (n *node) edge(side, v string) bool {
	m := borderParts.FindStringSubmatch(v)
	if m == nil || !slices.Contains(roomy, n.tag) && n.tag != "tr" || n.tag == "body" || n.tag == "ul" || n.tag == "ol" || n.tag == "li" {
		return false
	}
	px, _ := strconv.ParseFloat("0"+m[1], 64)
	c, known := parseColour(m[2])
	for _, i := range at(side) {
		n.border[i] = px
	}
	n.unseen = n.tag == "hr" && n.border[top]+n.border[bottom] == 0
	n.faint = n.faint || known && onWhite(c) < 1.1
	return known && (n.tag != "hr" || !n.faint) || m[2] == ""
}

func (n *node) room(kind, side, v string) bool {
	if !slices.Contains(roomy, n.tag) || kind == "margin" && isCell(n.tag) {
		return false
	}
	parts := strings.Fields(v)
	if len(parts) == 0 || len(parts) > 4 || side != "" && len(parts) != 1 {
		return false
	}
	box := &n.margin
	if kind == "padding" {
		box = &n.padding
	}
	for i, s := range at(side) {
		part := parts[0]
		switch { // 1 value: all sides; 2: top and bottom, sides; 3: top, sides, bottom
		case i < len(parts):
			part = parts[i]
		case i == left && len(parts) > 1:
			part = parts[1]
		}
		px, ok := pixels(part, n.px)
		if !ok && (part != "auto" || kind != "margin") || px > maxRoomPx {
			return false
		}
		box[s] = px
	}
	return true
}

func pixels(v string, em float64) (px float64, ok bool) {
	if !isSize(v) && !isMaxWidth(v) {
		return 0, false
	}
	num := strings.TrimRight(v, "pxtem")
	px, err := strconv.ParseFloat(num, 64)
	switch v[len(num):] {
	case "pt":
		px *= 4.0 / 3
	case "em":
		px *= em
	}
	return px, err == nil
}

// fonts are the ones that draw letters as letters: one of symbols would show
// something else than the text says.
var fonts = strings.Split("arial,helvetica,helvetica neue,verdana,tahoma,trebuchet ms,geneva,georgia,garamond,palatino,times,times new roman,"+
	"courier,courier new,consolas,menlo,monaco,calibri,cambria,aptos,segoe ui,lucida grande,lucida sans unicode,"+
	"roboto,open sans,lato,inter,montserrat,noto sans,source sans pro,ubuntu,cantarell,oxygen,"+
	"-apple-system,blinkmacsystemfont,system-ui,sans-serif,serif,monospace", ",")

func knownFonts(v string) bool {
	if !isFamily(v) || v == "monospace" { // alone, it also makes the letters smaller
		return false
	}
	for _, name := range strings.Split(v, ",") {
		if !slices.Contains(fonts, strings.Trim(name, ` '"`)) {
			return false
		}
	}
	return true
}

// minContrast is what WCAG asks of ordinary text.
const minContrast = 4.5

var (
	hexColour = regexp.MustCompile(`^#(?:([0-9a-f])([0-9a-f])([0-9a-f])|([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2}))$`)
	rgbColour = regexp.MustCompile(`^rgb\( ?(\d{1,3}) ?, ?(\d{1,3}) ?, ?(\d{1,3}) ?\)$`)
	named     = map[string][3]uint64{
		"black": {0, 0, 0}, "white": {255, 255, 255}, "gray": {128, 128, 128}, "grey": {128, 128, 128}, "silver": {192, 192, 192},
		"red": {255, 0, 0}, "maroon": {128, 0, 0}, "yellow": {255, 255, 0}, "olive": {128, 128, 0}, "lime": {0, 255, 0},
		"green": {0, 128, 0}, "aqua": {0, 255, 255}, "teal": {0, 128, 128}, "blue": {0, 0, 255}, "navy": {0, 0, 128},
		"fuchsia": {255, 0, 255}, "purple": {128, 0, 128}, "orange": {255, 165, 0},
	}
)

func parseColour(v string) (c [3]uint64, ok bool) {
	if c, ok = named[v]; ok {
		return c, true
	}
	base, parts := 10, rgbColour.FindStringSubmatch(v)
	if parts == nil {
		base, parts = 16, hexColour.FindStringSubmatch(v)
	}
	if parts == nil {
		return c, false
	}
	if parts = parts[1:]; parts[0] == "" {
		parts = parts[3:]
	}
	for i := range c {
		if base == 16 && len(parts[i]) == 1 {
			parts[i] += parts[i]
		}
		c[i], _ = strconv.ParseUint(parts[i], base, 16)
		if c[i] > 255 {
			return c, false
		}
	}
	return c, true
}

// onWhite is the contrast of c with white.
func onWhite(c [3]uint64) float64 { return 1.05 / (luminance(c) + 0.05) }

func luminance(c [3]uint64) float64 {
	lin := func(n uint64) float64 {
		v := float64(n) / 255
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c[0]) + 0.7152*lin(c[1]) + 0.0722*lin(c[2])
}
