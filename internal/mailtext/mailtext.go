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
package mailtext

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// FromHTML returns body as text, with the address of every link beside it.
// complete is true only when the text says all that the mail will say and
// nothing else. The text of an incomplete mail is for recognising it.
func FromHTML(body string) (text string, complete bool) {
	root, whole := parse(body)
	w := &writer{whole: &whole}
	w.nodes(root.kids)
	return w.b.String(), whole
}

// HasMarkup reports whether s contains an HTML tag. A mail that does not say
// whether it is HTML may be sent as either.
func HasMarkup(s string) bool {
	z := html.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return false
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			if name, _ := z.TagName(); atom.Lookup(name) != 0 {
				return true
			}
		case html.TextToken, html.CommentToken, html.DoctypeToken:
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
	pre    bool
	lists  []list
}

type list struct {
	numbered bool
	next     int
}

func (w *writer) put(s string) {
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
	if !w.glued {
		w.breaks = max(w.breaks, n)
	}
}

func (w *writer) nodes(list []*node) {
	for _, n := range list {
		w.node(n)
	}
}

// block writes n's children on lines of their own, n apart from the rest.
func (w *writer) block(n *node, apart int) {
	w.newline(apart)
	w.nodes(n.kids)
	w.newline(apart)
}

func (w *writer) node(n *node) {
	switch n.tag {
	case "#text":
		w.text(n)
	case "br":
		w.newline(min(w.breaks+1, 2))
	case "hr":
		w.newline(1)
		w.put("---")
		w.newline(1)
	case "a":
		w.link(n)
	case "pre":
		w.pre = true
		w.block(n, 2)
		w.pre = false
	case "p", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "table":
		w.block(n, 2)
	case "ul", "ol":
		w.lists = append(w.lists, list{n.numbered, 1})
		apart := 1
		if len(w.lists) == 1 {
			apart = 2
		}
		w.block(n, apart)
		w.lists = w.lists[:len(w.lists)-1]
	case "li":
		w.item(n)
	case "tr":
		w.row(n)
	case "div":
		w.block(n, 1)
	default:
		w.nodes(n.kids)
	}
}

// text writes words. Every kind of space is one space: two words with any gap
// between them in the mail have one here.
func (w *writer) text(n *node) {
	start := -1
	flush := func(end int) {
		if start >= 0 {
			w.put(n.text[start:end])
			start = -1
			if n.px < minTextPx || n.px > maxTextPx {
				*w.whole = false
			}
		}
	}
	for i, r := range n.text {
		switch {
		case r == '\n' && w.pre:
			flush(i)
			w.newline(min(w.breaks+1, 2))
		case r == '\n' || r == '\t' || unicode.Is(unicode.Zs, r):
			flush(i)
			w.space = true
			if r == '\u1680' { // drawn as a line, not as a gap
				*w.whole = false
			}
		default:
			if unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) {
				*w.whole = false // a gap to some programs and nothing to others
			}
			if start < 0 {
				start = i
			}
		}
	}
	flush(len(n.text))
}

func (w *writer) link(n *node) {
	start := w.b.Len()
	w.nodes(n.kids)
	shown := strings.Trim(w.b.String()[start:], " \n")
	if n.href == "" || n.href == shown || n.href == "mailto:"+shown {
		return
	}
	if shown == "" {
		w.put("(" + n.href + ")")
		return
	}
	// The address belongs to the words before it, not to what follows them.
	w.b.WriteString(" (" + n.href + ")")
}

func (w *writer) item(n *node) {
	w.glued = false // also after an item with nothing in it
	w.newline(1)
	marker, depth := "- ", len(w.lists)
	if depth > 0 {
		if l := &w.lists[depth-1]; l.numbered {
			marker = strconv.Itoa(l.next) + ". "
			l.next++
		}
		marker = strings.Repeat("  ", depth-1) + marker
	}
	w.put(marker)
	w.glued = true
	w.nodes(n.kids)
	w.glued = false
	w.newline(1)
}

// row writes the cells of a row on one line. Cells of more than one line stand
// side by side in the mail, which lines of text cannot do.
func (w *writer) row(n *node) {
	var cells []string
	for _, c := range n.kids {
		if c.tag != "td" && c.tag != "th" {
			continue
		}
		cell := &writer{whole: w.whole}
		cell.nodes(c.kids)
		cells = append(cells, cell.b.String())
	}
	w.newline(1)
	switch {
	case len(cells) == 1 && cells[0] != "":
		w.put(cells[0])
	case len(cells) > 1:
		for i, c := range cells {
			if c == "" {
				cells[i] = "—"
			}
			if strings.Contains(c, "\n") {
				*w.whole = false
			}
		}
		w.put(strings.Join(cells, " | "))
	}
	w.newline(1)
}
