// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

// Package mailtext writes an HTML email as text that a person can read in a
// place without an HTML view and approve from (docs/SLACK-APPROVALS.md).
//
// It answers two questions: what the mail says, and whether the text says the
// same as the mail will. The second is decided by lists of what is known to be
// harmless (allow.go), never by a list of tricks: every tag, attribute, CSS
// property and value has to be on them, and anything else, a new trick or an
// ordinary thing nobody has looked at, makes the text incomplete. Text that a
// reader of the mail would not see is still written, marked as hidden.
package mailtext

import (
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Words are the marks the text uses, in the reader's language.
type Words struct {
	Hidden string // "hidden": a reader of the mail would not see this
	Struck string // "struck out"
}

// FromHTML returns body as text, with the address of every link and image
// beside it. complete is true only when the text says all that the mail will
// say and nothing else.
func FromHTML(body string, words Words) (text string, complete bool) {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", false
	}
	w := &writer{words: words, complete: true}
	w.node(doc, look{fg: []rgb{black}, bg: []rgb{white}, px: 16})
	return strings.TrimSpace(blankLines.ReplaceAllString(w.b.String(), "\n\n")), w.complete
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

var blankLines = regexp.MustCompile(`\n[ \t]*\n[ \t\n]*`)

// look is what decides whether text at a place in the mail can be seen.
type look struct {
	hidden bool
	struck bool
	// fg and bg hold every colour the text and what is behind it may have:
	// more than one where mail programs differ (see writer.look).
	fg, bg []rgb
	px     float64 // font size
	line   float64 // line height, 0 for one that follows the font size
	indent float64 // room beside the text, all ancestors together
}

// Below these a reader can miss the text.
const (
	minFontPx   = 9
	minContrast = 2.0
	maxIndentPx = 600
)

func (l look) visible() bool {
	if l.boxHidden() || l.px < minFontPx || (l.line > 0 && l.line < 0.8*l.px) {
		return false
	}
	for _, c := range l.fg {
		for _, b := range l.bg {
			if contrast(c, b) < minContrast {
				return false
			}
		}
	}
	return true
}

// boxHidden is what also applies to a picture, which has no font or colour.
func (l look) boxHidden() bool { return l.hidden || l.indent > maxIndentPx }

type writer struct {
	b        strings.Builder
	words    Words
	complete bool
	pre      int
	doctype  bool
	bodyFg   []rgb
	lists    []int // the next number of each open list; -1 for bullets
}

func (w *writer) node(n *html.Node, l look) {
	switch n.Type {
	case html.TextNode:
		w.text(n.Data, l)
	case html.CommentNode:
		// Nobody sees a comment, except the kind some mail programs run.
		if s := strings.ToLower(n.Data); strings.Contains(s, "[if") || strings.Contains(s, "[endif") {
			w.complete = false
		}
	case html.ElementNode:
		w.element(n, l)
	case html.DoctypeNode:
		w.doctype = true
	case html.DocumentNode:
		w.children(n, l)
	case html.ErrorNode, html.RawNode:
		w.complete = false
	}
}

func (w *writer) children(n *html.Node, l look) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c, l)
	}
}

// between writes n's children with before and after around them.
func (w *writer) between(before string, n *html.Node, l look, after string) {
	w.b.WriteString(before)
	w.children(n, l)
	w.b.WriteString(after)
}

func (w *writer) element(n *html.Node, l look) {
	if n.Namespace != "" || !tags[n.DataAtom] {
		w.complete = false
	}
	l = w.look(n, l)
	switch n.DataAtom {
	case atom.Title: // shown in no mail program
	case atom.Script, atom.Style, atom.Template, atom.Noscript, atom.Meta, atom.Link: // no text of their own
	case atom.Body:
		w.bodyFg = l.fg
		w.children(n, l)
	case atom.Br:
		w.b.WriteString("\n")
	case atom.Hr:
		w.b.WriteString("\n---\n")
	case atom.Img:
		w.image(n, l)
	case atom.A:
		w.link(n, l)
	case atom.Pre:
		w.pre++
		w.between("\n", n, l, "\n")
		w.pre--
	case atom.Sup:
		w.between("^", n, l, "") // 10², not 102
	case atom.Sub:
		w.between("_", n, l, "")
	case atom.Q:
		w.between("“", n, l, "”")
	case atom.Ul, atom.Ol:
		next := -1
		if n.DataAtom == atom.Ol {
			next = 1
			if s, err := strconv.Atoi(attr(n, "start")); err == nil {
				next = s
			}
		}
		w.lists = append(w.lists, next)
		w.between("\n\n", n, l, "\n\n")
		w.lists = w.lists[:len(w.lists)-1]
	case atom.Li:
		w.between("\n"+w.bullet(), n, l, "")
	case atom.Td, atom.Th:
		w.between("", n, l, "  ")
	case atom.P, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Blockquote, atom.Table:
		w.between("\n\n", n, l, "\n\n")
	case atom.Div, atom.Tr, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Main, atom.Center, atom.Dt, atom.Dd,
		atom.Caption, atom.Figure, atom.Figcaption, atom.Address:
		w.between("\n", n, l, "\n")
	default:
		w.children(n, l)
	}
}

func (w *writer) bullet() string {
	if len(w.lists) == 0 || w.lists[len(w.lists)-1] < 0 {
		return "- "
	}
	i := len(w.lists) - 1
	w.lists[i]++
	return strconv.Itoa(w.lists[i]-1) + ". "
}

// look applies what n's tag, attributes and style do to its text, and notes
// anything that is not on the lists.
func (w *writer) look(n *html.Node, l look) look {
	switch n.DataAtom {
	case atom.S, atom.Strike, atom.Del:
		l.struck = true
	case atom.Small, atom.Sub, atom.Sup, atom.H5, atom.Pre, atom.Code:
		l.px *= 0.81
	case atom.H6:
		l.px *= 0.67
	case atom.Blockquote, atom.Ul, atom.Ol, atom.Dd, atom.Figure:
		l.indent += 40
	case atom.Mark:
		l.fg, l.bg = []rgb{black}, []rgb{{255, 255, 0}}
	case atom.Thead:
		// Drawn above its table's rows wherever it is written.
		for p := n.PrevSibling; p != nil; p = p.PrevSibling {
			if p.Type == html.ElementNode && p.DataAtom != atom.Caption && p.DataAtom != atom.Colgroup {
				w.complete = false
			}
		}
	case atom.A:
		if attr(n, "href") != "" {
			l.fg = []rgb{{0, 0, 238}}
		}
	case atom.Table:
		// Without a doctype a table does not take the colour around it.
		if !w.doctype {
			l.fg = append(append([]rgb{}, l.fg...), black)
			l.fg = append(l.fg, w.bodyFg...)
		}
	default:
	}
	style := ""
	for _, a := range n.Attr {
		if a.Key != "href" && a.Key != "src" && a.Key != "alt" && !plainASCII(a.Val) {
			// A space or a letter that a mail program does not take for one.
			w.complete = false
		}
		if a.Namespace == "" && a.Key == "style" {
			style = a.Val
			continue
		}
		if a.Namespace != "" || !w.attribute(n, a.Key, a.Val, &l) {
			w.complete = false
		}
	}
	if style != "" && !w.style(n, style, &l) {
		w.complete = false
	}
	return l
}

func (w *writer) text(s string, l look) {
	words := s
	if w.pre == 0 {
		words = strings.Join(strings.Fields(s), " ")
	}
	if strings.TrimSpace(words) == "" {
		if w.pre > 0 {
			w.b.WriteString(s)
		} else if s != "" {
			w.space()
		}
		return
	}
	if w.pre == 0 && strings.TrimLeft(s, " \t\r\n\f") != s {
		w.space()
	}
	w.b.WriteString(w.mark(words, l, l.visible()))
	if w.pre == 0 && strings.TrimRight(s, " \t\r\n\f") != s {
		w.b.WriteString(" ")
	}
}

// mark says in place what a reader of the mail would not see, or see crossed
// out.
func (w *writer) mark(s string, l look, visible bool) string {
	if l.struck {
		s = "[" + w.words.Struck + ": " + s + "]"
	}
	if !visible {
		w.complete = false
		s = "[" + w.words.Hidden + ": " + s + "]"
	}
	return s
}

// space writes one space unless the text so far already ends in one.
func (w *writer) space() {
	if s := w.b.String(); s != "" && !strings.HasSuffix(s, " ") && !strings.HasSuffix(s, "\n") {
		w.b.WriteString(" ")
	}
}

func (w *writer) link(n *html.Node, l look) {
	start := w.b.Len()
	w.children(n, l)
	shown := strings.TrimSpace(w.b.String()[start:])
	if href := strings.TrimSpace(attr(n, "href")); href != "" && href != shown {
		w.b.WriteString(" (" + href + ")")
	}
}

func (w *writer) image(n *html.Node, l look) {
	src := strings.TrimSpace(attr(n, "src"))
	if strings.HasPrefix(strings.ToLower(src), "data:") {
		w.complete = false // the picture itself is in the mail, and has no address
		src = "data:…"
	}
	w.b.WriteString(w.mark("["+strings.TrimSpace(strings.Join(strings.Fields(attr(n, "alt")), " ")+" "+src)+"]", l, !l.boxHidden()))
}

func plainASCII(s string) bool {
	for i := range len(s) {
		if c := s[i]; c > '~' || (c < ' ' && c != '\t' && c != '\n' && c != '\r') {
			return false
		}
	}
	return true
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == key {
			return a.Val
		}
	}
	return ""
}

// hasContent reports whether n holds words or a picture: a size that would hide
// them is harmless on an empty spacer.
func hasContent(n *html.Node) bool {
	if n.DataAtom == atom.Img || (n.Type == html.TextNode && strings.TrimSpace(n.Data) != "") {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasContent(c) {
			return true
		}
	}
	return false
}
