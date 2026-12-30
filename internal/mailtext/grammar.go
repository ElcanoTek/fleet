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
// something it does? If that depends on what else is in the mail, leave it out.

// inside says what each element may hold, as the names of its children with a
// space after each (#text for text that is more than white space). What an
// element holds outside these a browser would move somewhere else.
var inside = func() map[string]*regexp.Regexp {
	const (
		inline = `#text|span|b|strong|i|em|u|a|code|br`
		flow   = inline + `|div|p|hr|h1|h2|h3|h4|h5|h6|ul|ol|blockquote|pre|table`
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
	add(`(?:meta )*`, "head")
	add(`(?:(?:`+flow+`) )*`, "body", "div", "blockquote", "li", "td", "th")
	add(`(?:(?:`+inline+`) )*`, "p", "h1", "h2", "h3", "h4", "h5", "h6", "pre", "span", "b", "strong", "i", "em", "u", "a", "code")
	add(`(?:li )*`, "ul", "ol")
	add(`(?:thead )?(?:(?:tbody )*|(?:tr )*)(?:tfoot )?`, "table")
	add(`(?:tr )*`, "thead", "tbody", "tfoot")
	add(`(?:(?:td|th) )*`, "tr")
	add(``, "br", "hr", "meta")
	return out
}()

// blocks are the elements that take room of their own, so that space around
// one cannot reach the words before or after it.
var blocks = strings.Fields("body div p hr h1 h2 h3 h4 h5 h6 ul ol li blockquote pre table thead tbody tfoot tr th td")

func isTablePart(tag string) bool {
	return slices.Contains([]string{"table", "thead", "tbody", "tfoot", "tr", "th", "td"}, tag)
}

const (
	maxDepth = 32
	// Letters outside these sizes can be missed. h6 and code are a little
	// smaller than the 11px a style may ask for.
	minTextPx = 10
	maxTextPx = 80
)

type node struct {
	tag      string
	text     string // of #text
	kids     []*node
	px       float64 // font size
	href     string
	numbered bool // a list with numbers
	inCell   bool
}

// parse reads body into its elements. ok is false when anything in it is
// outside the grammar. It works on the tags as written, not on what a browser
// makes of wrong ones: every element has to be closed, in order.
func parse(body string) (root *node, ok bool) {
	root, ok = &node{tag: "#root", px: 16}, true
	open := []*node{root}
	standard, first := false, true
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
			in.kids = append(in.kids, &node{tag: "#text", text: t.Data, px: in.px})
			first = first && blank(t.Data)
		case html.StartTagToken, html.SelfClosingTagToken:
			n := &node{tag: t.Data, px: in.px, inCell: in.inCell || in.tag == "td" || in.tag == "th"}
			ok = n.read(t.Attr, standard) && isTag(raw) && len(attribute.FindAllString(raw, -1)) == len(t.Attr) && ok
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
				ok = in.holds() && ok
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
	return root, ok && len(open) == 1 && root.holds()
}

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
	isSpacing  = match(`[0-9]|[1-5][0-9]|60`)
	isViewport = match(`width=device-width(?:, ?initial-scale=1(?:\.0)?)?`)
	// No space, no backslash and no letter a browser would rewrite.
	isAddress = match(`(?:https?://|mailto:|tel:)[!-\[\]-~]+`)
)

// A start tag in the ordinary spelling. The tokenizer keeps the first of two
// attributes of one name; a mail program may keep the other.
var (
	attribute = regexp.MustCompile(attributeForm)
	isTag     = match(`<[a-zA-Z0-9]+(?:` + attributeForm + `)*\s*/?>`)
)

const attributeForm = `\s+[a-zA-Z-]+=(?:"[^"]*"|'[^']*'|[\w.:/#%-]+)`

// read takes in n's attributes; false when one is not in the grammar.
func (n *node) read(attrs []html.Attribute, standard bool) bool {
	ok, style := true, ""
	got := map[string]string{}
	for _, a := range attrs {
		got[a.Key] = a.Val
	}
	for key, v := range got {
		switch {
		case n.tag == "meta":
			ok = ok && (key == "charset" && strings.EqualFold(v, "utf-8") && len(got) == 1 ||
				(key == "name" || key == "content") && got["name"] == "viewport" && isViewport(got["content"]) && len(got) == 2)
		case key == "style":
			style = v
		case key == "lang":
			ok = ok && isLang(v)
		case key == "dir":
			ok = ok && v == "ltr"
		case key == "href" && n.tag == "a":
			n.href = strings.TrimSpace(v)
			ok = ok && isAddress(v)
		case key == "target" && n.tag == "a":
			ok = ok && v == "_blank"
		case key == "rel" && n.tag == "a":
			ok = ok && isRel(v)
		case key == "scope" && (n.tag == "th" || n.tag == "td"):
			ok = ok && isScope(v)
		case key == "role" && isTablePart(n.tag):
			ok = ok && v == "presentation"
		case (key == "border" || key == "cellpadding" || key == "cellspacing") && n.tag == "table":
			ok = ok && isSpacing(v)
		default:
			ok = false
		}
	}
	n.numbered = n.tag == "ol"
	if n.tag == "table" && !standard {
		n.px = min(n.px, 16) // without a doctype a table starts again at 16
	}
	return n.style(style) && ok
}

// ── Styles ───────────────────────────────────────────────────────────────

const (
	number = `(?:\d{1,3}(?:\.\d{1,4})?)`
	size   = `(?:0|` + number + `(?:px|pt|em))`
	family = `(?:[a-z0-9-]+(?: [a-z0-9-]+)*|"[a-z0-9 -]+"|'[a-z0-9 -]+')`
)

var (
	isWeight     = match(`normal|bold|[1-9]00`)
	isLineHeight = match(`normal|[12](?:\.\d{1,4})?|3(?:\.0{1,4})?`)
	isAlign      = match(`left|start|center|right`)
	isRoom       = match(size + `(?: ` + size + `){0,3}`)
	isMargin     = match(`(?:auto|` + size + `)(?: (?:auto|` + size + `)){0,3}`)
	isSide       = match(`(?:margin|padding)(?:-(?:top|right|bottom|left))?`)
	isFamily     = match(family + `(?: ?, ?` + family + `)*`)
	isMaxWidth   = match(`(?:[3-9]\d\d|[12]\d{3})px`)
	borderParts  = regexp.MustCompile(`^(?:0|none|(?:\d|10)px (?:solid|dashed|dotted|double) (.+))$`)
)

// style reads an inline style; false when a declaration is not in the grammar.
// What a mail program could read differently from this simple split (escapes,
// comments, functions, !important) is in no allowed value.
func (n *node) style(css string) bool {
	parent := n.px
	n.px *= map[string]float64{"h1": 2, "h2": 1.5, "h3": 1.17, "h5": 0.83, "h6": 0.67, "pre": monospace, "code": monospace}[n.tag]
	if n.px == 0 {
		n.px = parent
	}
	got, ok := map[string]string{}, true
	for _, decl := range strings.Split(css, ";") {
		if blank(decl) {
			continue
		}
		prop, val, found := strings.Cut(decl, ":")
		prop = strings.ToLower(strings.Trim(prop, " \t\n"))
		if _, twice := got[prop]; twice || !found {
			ok = false
		}
		// Only ASCII space separates anything in CSS.
		got[prop] = strings.ToLower(strings.Join(strings.FieldsFunc(val, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' }), " "))
	}
	if v, sized := got["font-size"]; sized {
		// First: em in the other values counts in it.
		px, isSize := pixels(v, parent)
		if strings.HasSuffix(v, "em") && (n.tag == "pre" || n.tag == "code") {
			px *= monospace
		}
		if ok = ok && isSize && px >= 11 && px <= 40; isSize {
			n.px = px
		}
	}
	for prop, v := range got {
		ok = ok && (prop == "font-size" || n.allows(prop, v))
	}
	return ok
}

// monospace is how much smaller browsers draw pre and code.
const monospace = 13.0 / 16

func (n *node) allows(prop, v string) bool {
	switch prop {
	case "font-family":
		return knownFonts(v)
	case "font-weight":
		return isWeight(v)
	case "font-style":
		return v == "normal" || v == "italic"
	case "line-height":
		return isLineHeight(v)
	case "text-align":
		return isAlign(v)
	case "text-decoration":
		return v == "none" || v == "underline"
	case "color":
		// Nothing in the grammar has a background, so the text is on white.
		c, known := parseColour(v)
		return known && 1.05/(luminance(c)+0.05) >= minContrast
	}
	if !slices.Contains(blocks, n.tag) {
		return false // around words in a line, room can cover their neighbours
	}
	switch {
	case isSide(prop):
		return n.room(prop, v)
	case prop == "max-width":
		// In a cell, a word that is longer would reach over the next one.
		return isMaxWidth(v) && !n.inCell && !isTablePart(n.tag)
	case prop == "list-style-type" && (n.tag == "ul" || n.tag == "ol"):
		n.numbered = v == "decimal"
		return v == "decimal" || v == "disc"
	case prop == "border-collapse" && isTablePart(n.tag):
		return v == "collapse" || v == "separate"
	case prop == "border" && isTablePart(n.tag):
		m := borderParts.FindStringSubmatch(v)
		if m == nil {
			return false
		}
		_, known := parseColour(m[1])
		return known || m[1] == ""
	}
	return false
}

const maxRoomPx = 60

func (n *node) room(prop, v string) bool {
	if strings.HasPrefix(prop, "margin") {
		if !isMargin(v) {
			return false
		}
	} else if !isRoom(v) {
		return false
	}
	for _, part := range strings.Fields(v) {
		if px, _ := pixels(part, n.px); px > maxRoomPx { // auto is 0
			return false
		}
	}
	return true
}

var isSize = match(size)

func pixels(v string, em float64) (px float64, ok bool) {
	if !isSize(v) {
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
	if !isFamily(v) {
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
