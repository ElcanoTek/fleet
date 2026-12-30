// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
)

// Letters made at random from the grammar, each with its text. The live suite
// (web/e2e/live/mail-text.spec.ts) opens them in Chromium and compares: the
// same words, in the same order, with the same gaps, none over another.

type corpus struct {
	r     *rand.Rand
	words int
	links int
}

func (c *corpus) pick(list ...string) string { return list[c.r.IntN(len(list))] }

func (c *corpus) word() string {
	c.words++
	return fmt.Sprintf("w%dz", c.words)
}

func (c *corpus) gap() string {
	return c.pick("", "", " ", " ", "\n  ", "&nbsp;", " &nbsp; ", "&#x2003;", "\u202f")
}

// tag writes an element with some attributes and styles of the grammar.
func (c *corpus) tag(name, content string) string {
	var styles []string
	some := func(style ...string) {
		if c.r.IntN(6) == 0 {
			styles = append(styles, c.pick(style...))
		}
	}
	some("color:#333", "color: #767676", "color:navy", "COLOR:rgb(10, 20, 30)")
	some("font-size:11px", "font-size:18px", "font-size:12pt", "font-size:24px", "font-size: 1.2em")
	some("font-weight:bold", "font-weight:400")
	some("line-height:1", "line-height:1.6", "line-height:3")
	some("text-align:center", "text-align:right")
	some("text-decoration:none", "text-decoration:underline")
	some("font-family:Georgia, 'Times New Roman', serif", "font-family:monospace")
	if strings.Contains(" p div h1 h2 h3 ul ol li blockquote pre table tr td th hr ", " "+name+" ") {
		some("margin:0", "margin:0 auto", "margin: 0 0 60px 0", "margin-left:2pt", "margin-top:0")
		some("padding:0", "padding:4px 60px", "padding-top:12px")
	}
	switch name {
	case "ul", "ol":
		some("list-style-type:disc", "list-style-type:decimal")
	case "table":
		some("border-collapse:collapse", "border:1px solid #ddd")
	}
	attrs := ""
	if len(styles) > 0 {
		attrs = ` style="` + strings.Join(styles, "; ") + `"`
	}
	if c.r.IntN(12) == 0 {
		attrs += c.pick(` lang="de"`, ` dir="ltr"`)
	}
	return "<" + name + attrs + ">" + content + "</" + name + ">"
}

func (c *corpus) inline(depth int, breaks bool) string {
	var b strings.Builder
	for range 1 + c.r.IntN(4) {
		switch k := c.r.IntN(12); {
		case k < 6 || depth > 3:
			b.WriteString(c.word())
		case k < 7 && breaks:
			b.WriteString("<br>")
		case k < 8 && depth == 0:
			c.links++
			b.WriteString(fmt.Sprintf(`<a href="https://l.example/%d">`, c.links) + c.inline(4, false) + "</a>")
		case k < 9:
			b.WriteString(c.tag("span", ""))
		default:
			b.WriteString(c.tag(c.pick("b", "strong", "i", "em", "u", "span", "code"), c.inline(depth+1, breaks)))
		}
		b.WriteString(c.gap())
	}
	return b.String()
}

func (c *corpus) blocks(depth int) string {
	var b strings.Builder
	for range 1 + c.r.IntN(3) {
		k := c.r.IntN(12)
		if depth > 3 {
			k = c.r.IntN(5)
		}
		switch k {
		case 0, 1:
			b.WriteString(c.tag("p", c.inline(0, true)))
		case 2:
			b.WriteString(c.inline(0, true)) // words between blocks
		case 3:
			b.WriteString(c.tag(c.pick("h1", "h2", "h3"), c.inline(0, true)))
		case 4:
			b.WriteString(c.pick("<hr>", "<div></div>", "<p></p>", "<br>", "<pre>"+c.word()+"\n"+c.word()+"  "+c.word()+"\n\n"+c.word()+"</pre>"))
		case 5, 6:
			b.WriteString(c.tag(c.pick("div", "blockquote"), c.blocks(depth+1)))
		case 7, 8:
			items := ""
			for range 1 + c.r.IntN(3) {
				items += c.tag("li", c.pick("", c.inline(0, true), c.blocks(depth+1))) + c.pick("", "\n")
			}
			b.WriteString(c.tag(c.pick("ul", "ol"), items))
		default:
			b.WriteString(c.table(depth))
		}
		b.WriteString(c.pick("", " ", "\n"))
	}
	return b.String()
}

func (c *corpus) table(depth int) string {
	columns := 1 + c.r.IntN(4)
	row := func(cell string) string {
		cells := ""
		for range columns {
			content := c.pick("", "&nbsp;", c.inline(1, false), c.inline(1, false), "<p>"+c.inline(1, false)+"</p>")
			if columns == 1 {
				content = c.blocks(depth + 1)
			}
			cells += c.tag(cell, content) + c.pick("", "\n")
		}
		return c.tag("tr", cells)
	}
	if c.r.IntN(2) == 0 {
		return c.tag("table", row("td")+"\n"+row("td"))
	}
	return c.tag("table", "<thead>"+row("th")+"</thead><tbody>"+row("td")+row("td")+"</tbody>"+c.pick("", "<tfoot>"+row("td")+"</tfoot>"))
}

func TestCorpus(t *testing.T) {
	t.Parallel()
	type entry struct {
		HTML string `json:"html"`
		Text string `json:"text"`
	}
	var out []entry
	add := func(body string) bool {
		text, complete := FromHTML(body)
		if complete {
			out = append(out, entry{body, text})
		}
		return complete
	}
	fixed := []string{letter}
	for _, tc := range readRight {
		fixed = append(fixed, tc.body)
	}
	for _, body := range fixed {
		if !add(body) {
			t.Errorf("incomplete: %s", body)
		}
	}
	c := &corpus{r: rand.New(rand.NewPCG(2539, 1))} //nolint:gosec // the same letters every time
	left := 0
	for i := range 500 {
		body := c.blocks(0)
		if i%2 == 0 {
			body = "<!doctype html><html><head><meta charset=\"utf-8\"></head><body>" + body + "</body></html>"
		}
		if !add(body) {
			left++
		}
	}
	// Sizes in em add up, some to letters too large or small.
	if left > 100 {
		t.Errorf("%d of 500 letters made from the grammar are incomplete", left)
	}
	if path := os.Getenv("MAILTEXT_CORPUS"); path != "" {
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
