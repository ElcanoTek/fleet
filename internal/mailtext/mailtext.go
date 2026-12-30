// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

// Package mailtext writes an HTML email as text that a person can approve it
// from, in a place without an HTML view (docs/SLACK-APPROVALS.md).
//
// The text stands for the mail only when the mail is a plain letter: words in
// paragraphs, headings, lists, links and simple tables, dark on the white they
// come on. That is a small closed grammar (grammar.go), and complete is false
// for everything outside it. Nothing here works out how a design would look:
// markup that could cover, hide, move, recolour or strike out a word is simply
// not in the grammar, whatever it would have done.
//
// What remains to the author is room, and room alone can mislead: two numbers
// with nothing between them are one number, and a word a page further down is
// not read. So the writer adds up the room from word to word and from the edge
// of the page, whatever elements it comes from, and complete is false when a
// sum is outside the limits below.
package mailtext

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	pageWidth = 800 // on a page this wide nothing reaches over its edge
	// maxSide is the room on both sides of a word together, up to the page.
	maxSide = 160
	// maxDown is the room between two words that follow each other, and
	// maxEmpty the breaks and the blocks without a word.
	maxDown  = 200
	maxEmpty = 3
	// maxHard is the hard spaces between two words.
	maxHard = 3
	// A list keeps this much room for its markers.
	minListRoom, maxListRoom = 18, 60
	// Between the words of two cells: this, and with a line between them half a
	// letter's height, without one more than any space inside a number.
	minCellGap, minLinedGap, minOpenGap = 8, .5, .75
	// Cells whose words may take a second line stand beside each other as
	// columns, and a reader has to see that: a line between them and this many
	// times a letter's height, or more without one.
	phoneWidth, linedGap, openGap = 360, 1, 1.5
	// Between a word and a line that stands beside it. One of more than a pixel
	// could be a letter or a figure if it stood nearer.
	minEdge, minThickEdge = 4, 8
	// The size of a word against that of its paragraph.
	minRatio, maxRatio = 0.8, 1.25
)

// FromHTML returns body as text, with the address of every link beside it.
// complete is true only when the text says all that the mail will say and
// nothing else. The text of an incomplete mail is for recognising it.
func FromHTML(body string) (text string, complete bool) {
	text, standard, complete := write(body, false)
	if !standard {
		// Without a doctype it depends on the mail program which of two sets of
		// rules it draws by.
		_, _, too := write(body, true)
		complete = complete && too
	}
	return text, complete
}

func write(body string, old bool) (text string, standard, whole bool) {
	root, standard, whole := parse(body, old)
	w := &writer{whole: &whole}
	root.width = pageWidth
	w.place(root, 0, 0)
	w.down = root.margin[top]
	w.nodes(root.kids)
	w.gap()
	return w.b.String(), standard, whole
}

// HasMarkup reports whether s contains an HTML tag, comment or doctype. A mail
// that does not say whether it is HTML may be sent as either.
func HasMarkup(s string) bool {
	z := html.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return false
		case html.CommentToken, html.DoctypeToken:
			return true
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			if name, _ := z.TagName(); atom.Lookup(name) != 0 {
				return true
			}
		case html.TextToken:
		}
	}
}

// writer collects the text. Line breaks and spaces wait until the next word,
// so any number of them between two words comes out as one gap.
type writer struct {
	b      strings.Builder
	whole  *bool
	breaks int  // line breaks before the next word; 2 leaves an empty line
	space  bool // a space before the next word
	glued  bool // the next word stands right after a list marker
	lists  []list

	// The address of a link that says it itself. It is left out when nothing
	// follows the link that could be read as the rest of it.
	address string
	apart   *bool // set by the next word: whether anything is before it

	// Since the last word.
	down  float64
	empty int
	hard  int
	words int // so far, in all

	run    float64 // the width of what cannot be broken, up to here
	widest float64 // the widest so far, with the room beside it
	all    float64 // the width of everything, on one line
}

type list struct {
	numbered bool
	next     int
}

func (w *writer) fail(when bool) {
	if when {
		*w.whole = false
	}
}

func (w *writer) put(s string) {
	free := w.b.Len() == 0 || w.glued || w.breaks > 0 || w.space
	if w.address != "" && !free {
		w.b.WriteString(" (" + w.address + ")")
	}
	w.address = ""
	if w.apart != nil {
		*w.apart, w.apart = free, nil
	}
	if w.b.Len() > 0 && !w.glued {
		if w.breaks > 0 {
			w.b.WriteString("\n\n"[:min(w.breaks, 2)])
		} else if w.space {
			w.b.WriteByte(' ')
		}
	}
	w.breaks, w.space, w.glued = 0, false, false
	w.b.WriteString(s)
}

func (w *writer) newline(n int) {
	w.run = 0
	if !w.glued {
		w.breaks = max(w.breaks, n)
	}
}

// gap checks what is between two words, and starts the next one.
func (w *writer) gap() {
	w.fail(w.down > maxDown || w.empty > maxEmpty || w.hard > maxHard)
	w.down, w.empty, w.hard = 0, 0, 0
}

// place works out the room from the edge of the page to the words in n, with
// l and r beside n's own.
func (w *writer) place(n *node, l, r float64) {
	if in := n.parent; in != nil {
		n.side, n.before, n.width = in.side, in.before, in.width
	}
	l += n.margin[left] + n.border[left] + n.padding[left]
	r += n.margin[right] + n.border[right] + n.padding[right]
	n.side, n.before = n.side+l+r, n.before+l
	n.width = min(n.width-l-r, n.maxWidth)
	w.fail(n.side > maxSide)
	for _, i := range []int{left, right} {
		w.fail(!isTablePart(n.tag) && n.border[i] > 0 && n.padding[i] < thickEdge(n.px))
	}
}

func thickEdge(px float64) float64 { return max(minThickEdge, px/2) }

func (w *writer) nodes(list []*node) {
	for _, n := range list {
		w.node(n)
	}
}

// block writes n's children on lines of their own, n apart from the rest.
func (w *writer) block(n *node, apart int) {
	words := w.words
	w.place(n, 0, 0)
	w.newline(apart)
	w.down += n.margin[top] + n.border[top] + n.padding[top]
	w.nodes(n.kids)
	w.down += n.margin[bottom] + n.border[bottom] + n.padding[bottom]
	if w.words == words {
		w.empty++
	}
	w.newline(apart)
}

func (w *writer) node(n *node) {
	switch n.tag {
	case "#text":
		w.text(n)
	case "br":
		w.newline(min(w.breaks+1, 2))
		w.down += n.px * n.line
		w.empty++
	case "hr":
		w.fail(w.glued || n.unseen) // a line right after a list marker
		w.block(n, 1)
		w.put("---")
		w.newline(1)
	case "a":
		w.link(n)
	case "p", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote":
		w.block(n, 2)
	case "table":
		w.tables(n)
	case "ul", "ol":
		w.list(n)
	case "tr":
		w.row(n, nil)
	case "body", "div":
		w.block(n, 1)
	case "td", "th", "li": // not where they belong
		w.block(n, 1)
	default:
		w.place(n, 0, 0)
		w.nodes(n.kids)
	}
}

// paragraph is the element whose lines n's words are in.
func (n *node) paragraph() *node {
	for n.parent != nil && isInline(n.tag) {
		n = n.parent
	}
	return n
}

// text writes words. Every kind of space is one space: two words with any gap
// between them in the mail have one here.
func (w *writer) text(n *node) {
	w.place(n, 0, 0)
	wide := func(px float64) {
		w.run += px
		w.all += px
		w.widest = max(w.widest, w.run+n.side)
		w.fail(w.run > n.width)
	}
	start := -1
	flush := func(end int) {
		if start < 0 {
			return
		}
		w.put(n.text[start:end])
		w.words++
		start = -1
		of := n.paragraph().px
		w.fail(n.small < minTextPx || n.px > maxTextPx || n.small < of*minRatio-.01 || n.px > of*maxRatio+.01)
	}
	last := ' '
	for i, r := range n.text {
		switch r {
		case '\n', '\t', ' ', '\u00a0':
			flush(i)
			w.space = true
			if r == '\u00a0' {
				w.hard++
				wide(n.px * .6)
			} else {
				w.run = 0
				w.all += n.px * .3
			}
		default:
			// Other spaces, and what is a gap to some programs and nothing to
			// others.
			w.fail(unicode.In(r, unicode.Zs, unicode.Cc, unicode.Zl, unicode.Zp) || noWidth(r))
			if start < 0 {
				start = i
				w.gap()
			}
			if unicode.In(r, breaksAnywhere...) && last != '\u00a0' {
				w.run = 0
			}
			wide(n.px * widthOf(r))
		}
		last = r
	}
	flush(len(n.text))
}

// noWidth reports whether r draws nothing, or draws a gap without being a
// space. The joiners are part of how some languages are written.
func noWidth(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point) && r != '\u200c' && r != '\u200d' || r == '\u2800'
}

// breaksAnywhere are the scripts without spaces between words.
var breaksAnywhere = []*unicode.RangeTable{
	unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar,
}

// widthOf is about the most a letter takes in the fonts of the grammar, in
// parts of the font size.
func widthOf(r rune) float64 {
	switch {
	case r > 0x7e || strings.ContainsRune("mwMW@%", r):
		return 1.05
	case r >= 'A' && r <= 'Z':
		return .85
	}
	return .7
}

// link writes n's words and its address. The address is left out only when the
// words are the address and stand alone: what touches it would read as part of
// it.
func (w *writer) link(n *node) {
	w.place(n, 0, 0)
	start, alone := w.b.Len(), false
	w.apart = &alone
	w.nodes(n.kids)
	w.apart = nil
	shown := strings.Trim(w.b.String()[start:], " \n")
	w.fail(shown == "") // nothing to press
	switch {
	case n.href == "" || shown == "":
	case alone && (n.href == shown || n.href == "mailto:"+shown):
		w.address = n.href
	default:
		// It belongs to the words before it, not to what follows them.
		w.b.WriteString(" (" + n.href + ")")
	}
}

func (w *writer) list(n *node) {
	w.fail(w.glued) // two markers in one line
	own := n.margin[left] + n.padding[left]
	w.fail(own < minListRoom || own > maxListRoom || n.margin[right]+n.padding[right] > 0)
	w.lists = append(w.lists, list{n.numbered, 1})
	apart := 1
	if len(w.lists) == 1 {
		apart = 2
	}
	words := w.words
	w.place(n, 0, 0)
	w.newline(apart)
	w.down += n.margin[top] + n.padding[top]
	for _, k := range n.kids {
		if k.tag == "li" {
			w.item(k)
		} else {
			w.node(k)
		}
	}
	w.down += n.margin[bottom] + n.padding[bottom]
	if w.words == words {
		w.empty++
	}
	w.newline(apart)
	w.lists = w.lists[:len(w.lists)-1]
}

func (w *writer) item(n *node) {
	w.fail(n.margin[left]+n.margin[right]+n.padding[left]+n.padding[right] > 0)
	w.glued = false // also after an item with nothing in it
	w.newline(1)
	depth := len(w.lists)
	l := &w.lists[depth-1]
	marker, wide := "• ", 1.1
	if l.numbered {
		marker = strconv.Itoa(l.next) + ". "
		wide = .72 + .64*float64(len(marker)-2)
		l.next++
	}
	// The marker stands left of the words, in the room up to the page's edge.
	w.fail(n.parent.before < wide*n.px-2)
	w.put(strings.Repeat("  ", depth-1) + marker)
	w.glued = true
	w.block(n, 1)
	w.glued = false
	w.newline(1)
}

func (w *writer) tables(n *node) {
	w.fail(w.glued)
	words, before := w.words, w.widest
	w.widest = 0
	w.place(n, 0, 0)
	w.newline(2)
	w.down += n.margin[top] + n.border[top] + n.padding[top]
	columns, lined := &columns{}, max(n.border[left], n.border[right])
	if n.ruled {
		lined = max(lined, 1)
	}
	var rows func(list []*node, do func(*node))
	rows = func(list []*node, do func(*node)) {
		for _, k := range list {
			if k.tag == "tr" {
				do(k)
			} else if isTablePart(k.tag) && !isCell(k.tag) {
				w.place(k, 0, 0)
				rows(k.kids, do)
			}
		}
	}
	rows(n.kids, func(r *node) {
		for _, c := range append([]*node{r}, r.kids...) {
			lined = max(lined, c.border[left], c.border[right])
		}
	})
	n.lined = lined
	if !*w.whole { // the text of a table that is wrong has all the words in it
		w.nodes(n.kids)
	} else {
		rows(n.kids, func(r *node) { w.row(r, columns) })
	}
	total := n.spacing
	asOne := n.side + n.spacing
	for i, c := range columns.word {
		total += c + n.spacing
		asOne += columns.whole[i] + n.spacing
	}
	w.fail(total > n.width || columns.close && asOne > phoneWidth)
	w.widest = max(before, w.widest, total+n.side)
	w.down += n.spacing + n.margin[bottom] + n.border[bottom] + n.padding[bottom]
	if w.words == words {
		w.empty++
	}
	w.newline(2)
}

// columns are the widths of a table's columns so far: of the longest word, and
// of all words on one line. close is whether two cells stand too near each other
// to take more than a line.
type columns struct {
	word, whole []float64
	close       bool
}

// row writes the cells of a row on one line. In a row of several, each may hold
// one line only: more would stand side by side in the mail, which lines of text
// cannot do.
func (w *writer) row(n *node, of *columns) {
	if of == nil {
		of = &columns{}
	}
	var cells []*node
	for _, c := range n.kids {
		if isCell(c.tag) {
			cells = append(cells, c)
		}
	}
	w.place(n, 0, 0)
	if n.table == nil {
		w.nodes(n.kids)
		return
	}
	words := w.words
	var above, below, across float64
	for i, c := range cells {
		if c.table == nil {
			c.table = n.table
		}
		edge := min(c.padding[left], c.padding[right])
		w.fail(n.table.lined > 0 && edge < minEdge || n.table.lined > 1 && edge < thickEdge(c.px))
		above = max(above, c.border[top]+c.padding[top]+n.border[top])
		below = max(below, c.border[bottom]+c.padding[bottom]+n.border[bottom])
		across += c.border[left] + c.padding[left] + c.padding[right] + c.border[right] + n.table.spacing
		if i > 0 {
			beside := cells[i-1]
			gap, px := beside.padding[right]+c.padding[left], max(beside.px, c.px)
			line := beside.border[right] > 0 && !beside.faint || c.border[left] > 0 && !c.faint || n.table.ruled
			w.fail(gap < max(minCellGap, px*minLinedGap) || !line && gap < px*minOpenGap)
			of.close = of.close || gap < px*linedGap || !line && gap < px*openGap
		}
	}
	w.fail(across > maxSide)
	w.newline(1)
	w.down += above + n.table.spacing
	texts, some := make([]string, len(cells)), false
	outside := w.widest
	for i, c := range cells {
		in := w
		w.widest = 0
		if len(cells) > 1 {
			in = &writer{whole: w.whole, down: w.down, empty: w.empty}
			w.fail(!oneLine(c.kids))
		}
		spacing := n.table.spacing
		if len(cells) > 1 {
			// Beside each other: the room of the row is in across and in the
			// width of the table.
			in.place(c, -c.border[left]-c.padding[left], -c.border[right]-c.padding[right])
		} else {
			in.place(c, spacing, spacing)
		}
		in.nodes(c.kids)
		if len(cells) > 1 {
			in.fail(in.hard > maxHard)
			texts[i] = in.b.String()
			w.words += in.words
			some = some || in.words > 0
			w.fail(strings.Contains(texts[i], "\n") || strings.ContainsFunc(texts[i], rightToLeft))
		}
		if len(of.word) <= i {
			of.word, of.whole = append(of.word, 0), append(of.whole, 0)
		}
		wide := max(in.widest, n.side) - n.side
		if len(cells) > 1 {
			room := c.border[left] + c.padding[left] + c.padding[right] + c.border[right]
			of.whole[i] = max(of.whole[i], in.all+room)
			wide += room
		} else {
			of.whole[i] = phoneWidth // blocks: they take all they get
		}
		of.word[i] = max(of.word[i], wide)
	}
	w.widest = outside
	if some {
		w.down, w.empty, w.hard = 0, 0, 0
	}
	if len(cells) > 1 {
		for i, c := range texts {
			if c == "" {
				texts[i] = "—"
			}
		}
		w.put(strings.Join(texts, " | "))
	}
	w.down += below
	if w.words == words {
		w.empty++
	}
	w.newline(1)
}

// oneLine reports whether nothing in list starts a line.
func oneLine(list []*node) bool {
	return !slices.ContainsFunc(list, func(n *node) bool { return !isInline(n.tag) || n.tag == "br" || !oneLine(n.kids) })
}

// rightToLeft reports whether r is a letter of such a script. In a line of
// text it would turn the order of the cells around.
func rightToLeft(r rune) bool {
	return unicode.In(r, unicode.Hebrew, unicode.Arabic, unicode.Syriac, unicode.Thaana, unicode.Nko, unicode.Adlam, unicode.Mandaic, unicode.Samaritan)
}
