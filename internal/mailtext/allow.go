// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// What the text represents faithfully. Before adding to a list: could this, in
// any mail program, show a reader something the text does not say, or keep from
// them something it does?

var tags = set(
	atom.Html, atom.Head, atom.Title, atom.Meta, atom.Body,
	atom.P, atom.Div, atom.Span, atom.Br, atom.Hr, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6,
	atom.Section, atom.Article, atom.Header, atom.Footer, atom.Main, atom.Center, atom.Figure, atom.Figcaption, atom.Address,
	atom.Ul, atom.Ol, atom.Li, atom.Dl, atom.Dt, atom.Dd, atom.Blockquote, atom.Q, atom.Pre, atom.Code,
	atom.Table, atom.Thead, atom.Tbody, atom.Tr, atom.Td, atom.Th, atom.Caption, atom.Colgroup, atom.Col,
	atom.B, atom.Strong, atom.I, atom.Em, atom.U, atom.Ins, atom.Mark, atom.Small, atom.Sub, atom.Sup, atom.Font,
	atom.S, atom.Strike, atom.Del, atom.A, atom.Img,
)

func set[K comparable](keys ...K) map[K]bool {
	m := make(map[K]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func match(pattern string) func(string) bool {
	return regexp.MustCompile(`^(?:` + pattern + `)$`).MatchString
}

const (
	// length is a plain size; lengths is up to four of them.
	length  = `(?:0|\d{1,4}(?:\.\d{1,4})?(?:px|pt|em|rem|%))`
	lengths = length + `(?: ` + length + `){0,3}`
	colour  = `#[0-9a-f]{3}|#[0-9a-f]{6}|[a-z]{3,12}|rgb\( ?\d{1,3} ?, ?\d{1,3} ?, ?\d{1,3} ?\)`
	family  = `(?:[a-z0-9-]+(?: [a-z0-9-]+)*|"[a-z0-9 -]+"|'[a-z0-9 -]+')`
)

var (
	alignment  = match(`left|right|center|justify|start|end`)
	vertical   = match(`baseline|top|middle|center|bottom`)
	smallCount = match(`\d{1,3}`)
	digits     = match(`\d+`)
	hexColour  = match(`[0-9a-f]{6}`)
	isColour   = match(colour)
	isLength   = match(length)
	isLine     = match(`[1-3](?:\.\d+)?|` + length)
	isSpacing  = match(`(?:auto|` + length + `)(?: (?:auto|` + length + `)){0,3}`)
	fontList   = match(family + `(?: ?, ?` + family + `)*`)
	viewport   = match(`width=device-width(?:, ?initial-scale=1(?:\.0)?)?`)
	utf8HTML   = match(`text/html; ?charset=utf-8`)
	nearZero   = match(`(?:0|0?\.\d+)(?:px|pt|em|rem|%)?|1(?:\.\d+)?(?:px|pt|%)`)
	farAway    = match(`.*-\d{3,}.*|rect\(.*|inset\(.*|scale\(0.*`)
)

// attribute reports whether the attribute is on the list for n, and applies
// what it does to l. The parser has lower-cased key.
func (w *writer) attribute(n *html.Node, key, val string, l *look) bool {
	v := strings.ToLower(strings.TrimSpace(val))
	switch key {
	case "class", "id", "lang": // nothing without a style sheet, which is not on the list
		return true
	case "align":
		if n.DataAtom == atom.Table || n.DataAtom == atom.Img {
			return v == "center" // the others float it out of the order it is written in
		}
		return alignment(v)
	case "valign":
		return vertical(v)
	case "border", "cellpadding", "cellspacing":
		return smallCount(v) && len(v) < 3
	case "bgcolor":
		c, ok := parseColour(attributeColour(v))
		return ok && background(n, c, l)
	case "width", "height":
		if digits(v) {
			v += "px"
		}
		return sensible(key, v, n)
	case "hidden":
		l.hidden = true
		return false
	}
	switch n.DataAtom {
	case atom.A:
		return key == "href" || key == "target" || key == "rel"
	case atom.Img:
		return key == "src" || key == "alt" // both are printed
	case atom.Table:
		return key == "role" && v == "presentation"
	case atom.Td, atom.Th, atom.Col, atom.Colgroup:
		return (key == "colspan" || key == "rowspan" || key == "span") && smallCount(v) && v != "0"
	case atom.Ol:
		return key == "start" && smallCount(v)
	case atom.Html:
		return key == "xmlns" && v == "http://www.w3.org/1999/xhtml"
	case atom.Font:
		return fontAttribute(key, v, l)
	case atom.Meta:
		return metaAttribute(n, key, v)
	default:
		return false
	}
}

func fontAttribute(key, v string, l *look) bool {
	switch key {
	case "color":
		c, ok := parseColour(attributeColour(v))
		if ok {
			l.fg = []rgb{c}
		}
		return ok
	case "face":
		return knownFonts(v)
	case "size":
		px := map[string]float64{"1": 10, "2": 13, "3": 16, "4": 18, "5": 24, "6": 32, "7": 48}[v]
		if px > 0 {
			l.px = px
		}
		return px > 0
	}
	return false
}

func metaAttribute(n *html.Node, key, v string) bool {
	switch key {
	case "charset":
		return v == "utf-8"
	case "http-equiv":
		return v == "content-type" && utf8HTML(strings.ToLower(attr(n, "content")))
	case "name":
		return v == "viewport" && viewport(strings.ToLower(attr(n, "content")))
	case "content":
		return attr(n, "http-equiv") != "" || attr(n, "name") != "" // judged with them
	default:
		return false
	}
}

// attributeColour returns v for parseColour, or "" for what is a colour in a
// style only: an attribute reads it as some other colour.
func attributeColour(v string) string {
	switch {
	case strings.Contains(v, "("):
		return ""
	case hexColour(v):
		return "#" + v
	default:
		return v
	}
}

// properties are the CSS properties with no effect on what can be read, as
// long as the value has the form given.
var properties = map[string]func(string) bool{
	"font-family":     knownFonts,
	"font-weight":     match(`normal|bold|bolder|lighter|[1-9]00`),
	"font-style":      match(`normal|italic`),
	"text-align":      alignment,
	"vertical-align":  vertical,
	"border-collapse": match(`collapse|separate`),
	"border-spacing":  spacing,
	"border-radius":   match(lengths),
	"box-sizing":      match(`border-box|content-box`),
	"display":         match(`block|inline|inline-block|table|table-row|table-cell`),
}

func init() {
	line := match(`none|0|(?:(?:\d|1\d)(?:\.\d+)?px|none|solid|dashed|dotted|double|` + colour + `)(?: (?:solid|dashed|dotted|double|` + colour + `)){0,2}`)
	for _, side := range []string{"", "-top", "-right", "-bottom", "-left"} {
		properties["margin"+side] = spacing
		properties["padding"+side] = spacing
		properties["border"+side] = line
	}
}

// fonts are the ones that draw letters as letters: one of symbols would show
// something else than the text says.
var fonts = set(
	"arial", "helvetica", "helvetica neue", "verdana", "tahoma", "trebuchet ms", "geneva", "georgia", "garamond", "palatino", "times", "times new roman",
	"courier", "courier new", "consolas", "menlo", "monaco", "calibri", "cambria", "aptos", "segoe ui", "lucida grande", "lucida sans unicode",
	"roboto", "open sans", "lato", "inter", "montserrat", "noto sans", "source sans pro", "ubuntu", "cantarell", "oxygen",
	"-apple-system", "blinkmacsystemfont", "system-ui", "sans-serif", "serif", "monospace",
)

func knownFonts(v string) bool {
	if !fontList(v) {
		return false
	}
	for _, name := range strings.Split(v, ",") {
		if !fonts[strings.Trim(name, ` '"`)] {
			return false
		}
	}
	return true
}

// spacing allows room around text that cannot push it out of sight.
func spacing(v string) bool {
	for _, part := range strings.Split(v, " ") {
		if part == "auto" {
			continue
		}
		if px, ok := pixels(part, 16, 640); !ok || px > 100 {
			return false
		}
	}
	return isSpacing(v)
}

// style reports whether every declaration in an inline style is on the list,
// and applies them to l. Anything a mail program could read differently from
// this simple split (escapes, comments, functions) is in no allowed value.
func (w *writer) style(n *html.Node, css string, l *look) bool {
	ok, parent := true, l.px
	// Other sizes may be relative to the font size, wherever it is given.
	for _, sizes := range []bool{true, false} {
		for _, decl := range strings.Split(css, ";") {
			if strings.TrimSpace(decl) == "" {
				continue
			}
			prop, val, found := strings.Cut(decl, ":")
			prop = strings.ToLower(strings.TrimSpace(prop))
			val = strings.ToLower(strings.Join(strings.Fields(val), " "))
			if (prop == "font-size") != sizes || (found && declaration(n, prop, val, parent, l)) {
				continue
			}
			ok = false
			if hides(prop, strings.TrimSpace(strings.TrimSuffix(val, "!important"))) {
				l.hidden = true
			}
		}
	}
	return ok
}

func declaration(n *html.Node, prop, val string, parentPx float64, l *look) bool {
	switch prop {
	case "color":
		c, ok := parseColour(val)
		if ok {
			l.fg = []rgb{c}
		}
		return ok || val == "inherit"
	case "background-color", "background":
		c, ok := parseColour(val)
		return ok && background(n, c, l) || val == "transparent" || (val == "none" && prop == "background")
	case "font-size":
		px, ok := pixels(val, parentPx, parentPx)
		if ok {
			l.px = px
		}
		return ok && px <= 100
	case "text-decoration":
		if val == "line-through" {
			l.struck = true
			return true
		}
		return val == "none" || val == "underline"
	case "line-height":
		switch px, isSize := pixels(val, l.px, l.px); {
		case val == "normal" || (isLine(val) && !isSize):
			l.line = 0
		case isSize && px > 0:
			l.line = px
		default:
			return false
		}
		return true
	case "width", "min-width", "max-width", "height":
		return sensible(prop, val, n)
	case "display":
		switch n.DataAtom {
		case atom.Li: // it may take the number away
			return false
		case atom.Table, atom.Thead, atom.Tbody, atom.Tr, atom.Td, atom.Th: // and make a height a limit
			return false
		default:
		}
	}
	if strings.HasPrefix(prop, "margin") || strings.HasPrefix(prop, "padding") {
		widest := 0.0
		for _, part := range strings.Split(val, " ") {
			px, _ := pixels(part, l.px, 640)
			widest = max(widest, px)
		}
		l.indent += widest
	}
	allowed := properties[prop]
	return allowed != nil && allowed(val)
}

// sensible reports whether a box of this size neither hides what is in it nor
// moves it out of view.
func sensible(prop, v string, n *html.Node) bool {
	if v == "auto" {
		return true
	}
	if prop == "height" && hasContent(n) {
		switch n.DataAtom {
		case atom.Table, atom.Tr, atom.Td, atom.Th, atom.Img:
		default:
			return false // what does not fit runs under whatever comes next
		}
	}
	if !isLength(v) {
		return false
	}
	px, _ := pixels(v, 16, 100)
	if px > 1000 || (px > 100 && strings.HasSuffix(v, "%")) {
		return false
	}
	return px >= 10 || !hasContent(n)
}

// pixels reads a length; em is relative to em, and % to whole.
func pixels(v string, em, whole float64) (float64, bool) {
	if !isLength(v) {
		return 0, false
	}
	num := strings.TrimRight(v, "abcdefghijklmnopqrstuvwxyz%")
	f, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0, false
	}
	switch v[len(num):] {
	case "pt":
		f *= 4.0 / 3
	case "em":
		f *= em
	case "rem":
		f *= 16
	case "%":
		f *= whole / 100
	}
	return f, true
}

// hides reports whether a declaration that is not on the list is one of the
// usual ways to hide text, so that the text can say so in place. It decides
// nothing else: the mail is already incomplete.
func hides(prop, val string) bool {
	switch prop {
	case "display":
		return val == "none"
	case "visibility":
		return val == "hidden" || val == "collapse"
	case "mso-hide":
		return val == "all"
	case "opacity":
		f, err := strconv.ParseFloat(strings.TrimSuffix(val, "%"), 64)
		return err == nil && f < 0.2
	case "width", "height", "max-width", "max-height", "line-height":
		return nearZero(val)
	case "left", "top", "right", "bottom", "text-indent", "margin", "margin-left", "margin-top", "transform", "clip", "clip-path":
		return farAway(val)
	default:
		return false
	}
}

// ── Colours ──────────────────────────────────────────────────────────────

type rgb [3]float64

var (
	black = rgb{0, 0, 0}
	white = rgb{255, 255, 255}
	names = map[string]rgb{
		"black": black, "white": white, "gray": {128, 128, 128}, "grey": {128, 128, 128}, "silver": {192, 192, 192},
		"red": {255, 0, 0}, "maroon": {128, 0, 0}, "yellow": {255, 255, 0}, "olive": {128, 128, 0}, "lime": {0, 255, 0},
		"green": {0, 128, 0}, "aqua": {0, 255, 255}, "teal": {0, 128, 128}, "blue": {0, 0, 255}, "navy": {0, 0, 128},
		"fuchsia": {255, 0, 255}, "purple": {128, 0, 128}, "orange": {255, 165, 0},
	}
)

func parseColour(v string) (rgb, bool) {
	if c, ok := names[v]; ok {
		return c, true
	}
	if !isColour(v) {
		return rgb{}, false
	}
	if hex, ok := strings.CutPrefix(v, "#"); ok {
		if len(hex) == 3 {
			hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
		}
		n, err := strconv.ParseUint(hex, 16, 32)
		return rgb{float64(n >> 16), float64(n >> 8 & 255), float64(n & 255)}, err == nil
	}
	inner, ok := strings.CutPrefix(v, "rgb(")
	if !ok {
		return rgb{}, false // a name that is not in the list
	}
	var c rgb
	for i, part := range strings.Split(strings.TrimSuffix(inner, ")"), ",") {
		f, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil || f > 255 {
			return rgb{}, false
		}
		c[i] = f
	}
	return c, true
}

// background sets what is behind the text in n. Some mail programs drop the
// page's own background, so text has to be readable without it too.
func background(n *html.Node, c rgb, l *look) bool {
	if n.DataAtom == atom.Body || n.DataAtom == atom.Html {
		l.bg = []rgb{white, c}
	} else {
		l.bg = []rgb{c}
	}
	return true
}

// contrast is the WCAG contrast ratio, from 1 (the same) to 21.
func contrast(a, b rgb) float64 {
	x, y := luminance(a), luminance(b)
	return (math.Max(x, y) + 0.05) / (math.Min(x, y) + 0.05)
}

func luminance(c rgb) float64 {
	lin := func(v float64) float64 {
		if v /= 255; v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c[0]) + 0.7152*lin(c[1]) + 0.0722*lin(c[2])
}
