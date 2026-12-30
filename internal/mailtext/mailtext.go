// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

// Package mailtext writes an HTML email as text that a person can approve it
// from, in a place without an HTML view (docs/SLACK-APPROVALS.md).
//
// The text stands for the mail only when the mail has words and nothing that
// says how they look: paragraphs, line breaks, bold, italics, headings, lists
// and links, without one attribute but a link's address. Every mail program
// draws those the same way, one line under the other, so the words, their order
// and the spaces between them are the ones in the text. There is no list of
// harmless styles, sizes or tables here on purpose. Earlier versions had one,
// and each time an email was found that kept to it and still misled its reader.
package mailtext

import (
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

var (
	outer  = []string{"", "html", "body", "div"}
	inline = []string{"b", "strong", "i", "em", "a"}
	words  = append([]string{"p", "h1", "h2", "h3", "h4", "li"}, inline...)
)

// parents says for every tag that may be used what it may stand in ("" is the
// mail itself). A tag anywhere else would be moved by the browser.
var parents = map[string][]string{
	"html": {""}, "body": {"", "html"}, "div": outer,
	"p": outer, "h1": outer, "h2": outer, "h3": outer, "h4": outer,
	"ul": append([]string{"li"}, outer...), "ol": append([]string{"li"}, outer...), "li": {"ul", "ol"},
	"b": append(words, outer...), "strong": append(words, outer...), "i": append(words, outer...), "em": append(words, outer...),
	"a": append(words, outer...), "br": append(words, outer...),
}

const (
	maxLists = 3   // lists inside each other: each moves its words to the right
	maxOpen  = 100 // open tags; no letter comes near, and it bounds the work
	// maxRun is the letters in a row without a place to break the line. The end
	// of a longer run can lie outside the page.
	maxRun = 50
	// linkEnd marks the end of a link that has its address beside it, until the
	// text is complete. No mail contains it: HTML reads a zero as U+FFFD.
	linkEnd = "\x00"
)

var (
	// address is a link's target when it is shown as it is followed.
	address = regexp.MustCompile(`^(?i:https?://[a-z0-9]|mailto:[a-z0-9])[A-Za-z0-9\-._~:/?#\[\]@!$&'()*+,;=%|]*$`)
	// joined is a link whose words go on after it: with the address between
	// them, one word or number would read as two.
	joined = regexp.MustCompile(linkEnd + `[.,;:!?)]*[^\s.,;:!?)]`)
	// rightToLeft holds the blocks Unicode reserves for letters written from
	// right to left, and its marks for the direction. Which way the numbers
	// between them run depends on the program that shows them.
	rightToLeft = regexp.MustCompile(`[\x{590}-\x{8ff}\x{200e}\x{200f}\x{202a}-\x{202e}\x{2066}-\x{2069}\x{fb1d}-\x{fdff}\x{fe70}-\x{fefe}\x{10800}-\x{10fff}\x{1e800}-\x{1efff}]`)
	// unwritten are elements whose content is not text of the mail.
	unwritten = []string{"style", "script", "title", "noscript", "textarea", "iframe", "xmp", "noembed", "noframes"}
)

type list struct {
	ordered bool
	item    int
}

type link struct {
	href  string
	start int  // where its words begin in the text
	long  bool // they hold a run longer than maxRun
}

type writer struct {
	b      strings.Builder
	whole  bool
	open   []string // the open tags
	lists  []list
	link   *link
	breaks int  // line breaks before the next word
	space  bool // a space before the next word
	run    int  // letters since the line could last break
}

// FromHTML returns body as text, with the address of every link beside it.
// complete is true only when the text says all that the mail says and nothing
// else. The text of an incomplete mail is for recognising it.
func FromHTML(body string) (text string, complete bool) {
	w := writer{whole: true}
	z := html.NewTokenizer(strings.NewReader(body))
	read, skip := 0, false
	for {
		kind := z.Next()
		raw := string(z.Raw())
		if kind != html.ErrorToken { // at the end it holds a tag cut off there
			read += len(raw)
		}
		switch kind {
		case html.ErrorToken:
			text = w.b.String()
			w.need(errors.Is(z.Err(), io.EOF) && read == len(body) && len(w.open) == 0)
			w.need(!joined.MatchString(text) && !rightToLeft.MatchString(text))
			return strings.ReplaceAll(text, linkEnd, ""), w.whole && strings.TrimSpace(text) != ""
		case html.TextToken:
			if !skip {
				w.text(z.Token().Data)
			}
			skip = false
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			skip = kind == html.StartTagToken && slices.Contains(unwritten, t.Data)
			w.start(t, kind == html.SelfClosingTagToken)
		case html.EndTagToken:
			skip = false
			name := z.Token().Data
			w.need(strings.EqualFold(raw, "</"+name+">"))
			w.end(name)
		case html.CommentToken, html.DoctypeToken:
			w.whole = false
		}
	}
}

func (w *writer) need(ok bool) { w.whole = w.whole && ok }

func (w *writer) parent() string {
	if len(w.open) == 0 {
		return ""
	}
	return w.open[len(w.open)-1]
}

func (w *writer) start(t html.Token, closed bool) {
	in, known := parents[t.Data]
	w.need(known && slices.Contains(in, w.parent()) && (!closed || t.Data == "br"))
	w.need(len(t.Attr) == 0 || (t.Data == "a" && len(t.Attr) == 1))
	w.around(t.Data)
	if len(w.open) == maxOpen {
		w.whole = false
		return
	}
	switch t.Data {
	case "br":
		w.breaks++
		return
	case "ul", "ol":
		w.lists = append(w.lists, list{ordered: t.Data == "ol"})
		w.need(len(w.lists) <= maxLists)
	case "li":
		w.marker()
	case "a":
		w.need(w.link == nil && len(t.Attr) == 1 && t.Attr[0].Key == "href")
		w.link = &link{start: -1}
		if len(t.Attr) > 0 {
			w.link.href = t.Attr[0].Val
		}
	}
	if known && !closed {
		w.open = append(w.open, t.Data)
	}
}

func (w *writer) end(name string) {
	w.need(name == w.parent() && name != "")
	w.around(name)
	switch {
	case (name == "ul" || name == "ol") && len(w.lists) > 0:
		w.lists = w.lists[:len(w.lists)-1]
	case name == "a" && w.link != nil:
		w.endLink()
	}
	// In a mail that is not complete the tags need not match.
	if i := len(w.open) - 1; i >= 0 && w.open[i] == name {
		w.open = w.open[:i]
	} else if i := slices.Index(w.open, name); i >= 0 {
		w.open = w.open[:i]
	}
}

// around is the room a tag leaves before and after its words.
func (w *writer) around(name string) {
	switch name {
	case "p", "h1", "h2", "h3", "h4":
		w.breaks = max(w.breaks, 2)
	case "ul", "ol":
		w.breaks = max(w.breaks, 1)
		if len(w.lists) == 0 || (len(w.lists) == 1 && w.parent() == name) {
			w.breaks = max(w.breaks, 2)
		}
	case "li", "div", "tr", "table", "section", "header", "footer", "article", "blockquote", "hr", "h5", "h6", "pre":
		w.breaks = max(w.breaks, 1)
	case "td", "th", "img":
		w.space = true
	}
}

// marker writes what a browser draws before an item of a list.
func (w *writer) marker() {
	if len(w.lists) == 0 {
		return
	}
	l := &w.lists[len(w.lists)-1]
	l.item++
	mark := "•"
	if l.ordered {
		mark = strconv.Itoa(l.item) + "."
	}
	w.put(strings.Repeat("   ", min(len(w.lists), maxLists)-1) + mark)
	w.space = true
}

// text writes the words of s. Only the spaces HTML folds into one are folded;
// any other, a hard space too, is written as it is and looks the same there.
func (w *writer) text(s string) {
	w.need(!strings.ContainsRune(s, '\r')) // only a character reference leaves one
	for i, word := range strings.FieldsFunc(s, blank) {
		if i > 0 || blank(rune(s[0])) {
			w.space = true
		}
		// Between the items of a list there are no words.
		w.need(w.parent() != "ul" && w.parent() != "ol" && w.parent() != "html")
		w.put(word)
	}
	if s != "" && blank(rune(s[len(s)-1])) {
		w.space = true
	}
}

func blank(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r' }

func (w *writer) put(s string) {
	if w.breaks > 0 || w.space {
		w.run = 0
	}
	switch {
	case w.b.Len() == 0:
	case w.breaks > 0:
		w.b.WriteString(strings.Repeat("\n", w.breaks))
	case w.space:
		w.b.WriteByte(' ')
	}
	w.breaks, w.space = 0, false
	if w.link != nil && w.link.start < 0 {
		w.link.start = w.b.Len()
	}
	w.b.WriteString(s)
	for _, c := range s {
		w.run++
		if c >= 0x2e80 { // Chinese, Japanese and Korean lines break anywhere
			w.run = 0
		}
		if w.run > maxRun {
			w.need(w.link != nil)
			if w.link != nil {
				w.link.long = true
			}
		}
	}
}

func (w *writer) endLink() {
	l := w.link
	w.link = nil
	if l.start < 0 {
		w.whole = false // a link without words: nobody would see it
		return
	}
	_, err := url.Parse(l.href)
	w.need(err == nil && address.MatchString(l.href))
	shown, before := w.b.String()[l.start:], w.b.String()[:l.start]
	if shown == l.href || strings.EqualFold(l.href, "mailto:"+shown) {
		if before == "" || strings.HasSuffix(before, " ") || strings.HasSuffix(before, "\n") {
			w.b.WriteString(linkEnd) // it shows its own address
			w.run = 0
			return
		}
	}
	w.need(!l.long)
	w.b.WriteString(" (" + l.href + ")" + linkEnd)
}
