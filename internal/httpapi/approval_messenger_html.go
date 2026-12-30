package httpapi

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// emailHTMLText writes an HTML email body as text a person can read in a chat
// app and approve from: every word, with each link's and image's address
// spelled out beside it. Text the page would hide is kept, since the approver
// should see more, not less. complete is false when the body holds something
// this cannot show (a script, a form, an embedded page, text for one mail
// program only), and then nobody is offered Approve on it.
func emailHTMLText(body string) (text string, complete bool) {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", false
	}
	w := &htmlTextWriter{complete: true}
	w.node(doc)
	return strings.TrimSpace(blankLines.ReplaceAllString(w.b.String(), "\n\n")), w.complete
}

var (
	blankLines    = regexp.MustCompile(`\n[ \t]*\n[ \t\n]*`)
	cssContent    = regexp.MustCompile(`(?i)content\s*:|@import`)
	mailCondition = regexp.MustCompile(`(?i)<!\[(end)?if[^\]]*\]>|\[(end)?if[^\]]*\]>?`)
)

type htmlTextWriter struct {
	b        strings.Builder
	complete bool
	pre      int
}

func (w *htmlTextWriter) node(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		w.text(n.Data)
		return
	case html.CommentNode:
		w.comment(n.Data)
		return
	case html.ElementNode:
		if w.element(n) {
			return
		}
	case html.ErrorNode, html.DocumentNode, html.DoctypeNode, html.RawNode:
	}
	w.children(n)
}

func (w *htmlTextWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c)
	}
}

// element writes one element and reports whether it is done with; false goes
// on to its children.
func (w *htmlTextWriter) element(n *html.Node) bool {
	switch n.DataAtom {
	case atom.Title:
		return true
	case atom.Style:
		// Styles change the look, except generated text and other sheets.
		if n.FirstChild != nil && cssContent.MatchString(n.FirstChild.Data) {
			w.complete = false
		}
		return true
	case atom.Meta:
		if attr(n, "http-equiv") != "" && strings.EqualFold(attr(n, "http-equiv"), "refresh") {
			w.complete = false
		}
		return true
	case atom.Script, atom.Noscript, atom.Iframe, atom.Frame, atom.Frameset, atom.Object, atom.Embed, atom.Applet,
		atom.Form, atom.Input, atom.Button, atom.Select, atom.Textarea, atom.Video, atom.Audio, atom.Svg, atom.Math,
		atom.Canvas, atom.Map, atom.Area, atom.Link, atom.Base, atom.Template:
		w.complete = false
		return true
	case atom.Br:
		w.b.WriteString("\n")
		return true
	case atom.Hr:
		w.b.WriteString("\n---\n")
		return true
	case atom.Img:
		w.image(n)
		return true
	case atom.A:
		w.link(n)
		return true
	case atom.Pre:
		w.pre++
		w.b.WriteString("\n")
		w.children(n)
		w.b.WriteString("\n")
		w.pre--
		return true
	case atom.Li:
		w.b.WriteString("\n- ")
		w.children(n)
		return true
	case atom.Td, atom.Th:
		w.children(n)
		w.b.WriteString("  ")
		return true
	case atom.P, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Blockquote, atom.Table, atom.Ul, atom.Ol:
		w.b.WriteString("\n\n")
		w.children(n)
		w.b.WriteString("\n\n")
		return true
	case atom.Div, atom.Tr, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Center, atom.Dt, atom.Dd:
		w.b.WriteString("\n")
		w.children(n)
		w.b.WriteString("\n")
		return true
	default:
		return false // nothing of its own to write
	}
}

func (w *htmlTextWriter) text(s string) {
	if w.pre > 0 {
		w.b.WriteString(s)
		return
	}
	words := strings.Join(strings.Fields(s), " ")
	if words == "" {
		if s != "" {
			w.space()
		}
		return
	}
	if strings.TrimLeft(s, " \t\r\n") != s {
		w.space()
	}
	w.b.WriteString(words)
	if strings.TrimRight(s, " \t\r\n") != s {
		w.b.WriteString(" ")
	}
}

// space writes one space unless the text so far already ends in one.
func (w *htmlTextWriter) space() {
	if s := w.b.String(); s != "" && !strings.HasSuffix(s, " ") && !strings.HasSuffix(s, "\n") {
		w.b.WriteString(" ")
	}
}

func (w *htmlTextWriter) link(n *html.Node) {
	start := w.b.Len()
	w.children(n)
	shown := strings.TrimSpace(w.b.String()[start:])
	if href := strings.TrimSpace(attr(n, "href")); href != "" && href != shown {
		w.b.WriteString(" (" + href + ")")
	}
}

func (w *htmlTextWriter) image(n *html.Node) {
	src := attr(n, "src")
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(src)), "data:") {
		src = "data:…"
	}
	w.b.WriteString("[" + strings.TrimSpace(strings.Join(strings.Fields(attr(n, "alt")), " ")+" "+src) + "]")
}

// comment handles the one kind a recipient may see: a conditional block that
// Outlook renders. The usual layout scaffolding in one has no words; anything
// else would be text the approver is not shown.
func (w *htmlTextWriter) comment(s string) {
	if !strings.Contains(strings.ToLower(s), "[if") {
		return
	}
	inner, complete := emailHTMLText(mailCondition.ReplaceAllString(s, ""))
	if inner != "" || !complete {
		w.complete = false
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == key {
			return a.Val
		}
	}
	return ""
}
