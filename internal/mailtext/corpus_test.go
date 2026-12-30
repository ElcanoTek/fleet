// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Letters made at random from far more than the grammar allows. Most are
// refused. The live suite (web/e2e/live/mail-text.spec.ts) opens the accepted
// ones in Chromium and looks for one that misleads, so a value here is chosen
// because it might, and not because it is allowed.

type corpus struct {
	r     *rand.Rand
	words int
	wild  float64 // how often a value is one that no letter needs
}

func (c *corpus) pick(list ...string) string { return list[c.r.IntN(len(list))] }

func (c *corpus) chance(p float64) bool { return c.r.Float64() < p }

// of is a value from what letters use, or a wild one.
func (c *corpus) of(tame, wild string) string {
	if c.chance(c.wild) {
		tame = wild
	}
	return c.pick(strings.Split(tame, "|")...)
}

// some is how many times something is repeated: mostly once or twice.
func (c *corpus) some() int {
	if !c.chance(c.wild) {
		return 1 + c.r.IntN(3)
	}
	return []int{2, 3, 4, 5, 8, 15, 30, 100, 600}[c.r.IntN(9)]
}

func (c *corpus) word() string {
	c.words++
	if c.chance(c.wild) {
		return c.pick("500", "1.", "0", ".", ",", "-", "•", "|", "漢字", "Wm", "(https://x.example)", strings.Repeat("W", 5+c.r.IntN(60)), "a\u00adb", "\u200b", "e\u0301", "שלום")
	}
	return fmt.Sprintf("w%dz", c.words)
}

func (c *corpus) gap() string {
	switch {
	case c.chance(c.wild):
		return strings.Repeat(c.pick("&nbsp;", " &nbsp;", "\u00a0"), c.some())
	case c.chance(c.wild / 4):
		return c.pick("\u200a", "&#x2003;", "\u3000", "\f", "\u2800")
	}
	return c.pick("", "", " ", " ", " ", "\n  ", "&nbsp;")
}

const (
	lengths     = "0|4px|8px|12px|16px|20px|24px|1em|12pt"
	wildLengths = "0|1px|2px|7px|17px|18px|30px|40px|60px|61px|3em|5em|45pt|auto|400px|900px|-20px|50%|calc(9px)"
	sizes       = "12px|14px|16px|18px|1em|11pt|22px"
	wildSizes   = "0|1px|9px|10px|11px|13px|20px|26px|40px|41px|80px|0.5em|0.7em|0.8em|1.3em|2em|3em|small|200%"
)

func (c *corpus) room(kind string) string {
	switch c.r.IntN(4) {
	case 0:
		return kind + ":" + c.of(lengths, wildLengths)
	case 1:
		return kind + ":" + c.of(lengths, wildLengths) + " " + c.of(lengths, wildLengths)
	case 2:
		return kind + ":" + c.of(lengths, wildLengths) + " " + c.of(lengths, wildLengths) + " " + c.of(lengths, wildLengths) + " " + c.of(lengths, wildLengths)
	}
	return kind + "-" + c.pick("left", "left", "right", "top", "bottom") + ":" + c.of(lengths, wildLengths)
}

func (c *corpus) style(name string) string {
	var out []string
	some := func(p float64, style func() string) {
		for c.chance(p) {
			out = append(out, style())
			p = c.wild / 4 // again
		}
	}
	block := !isInline(name) || c.chance(c.wild/8)
	some(.05, func() string { return "color:" + c.of("#333|navy|rgb(10, 20, 30)", "#777|#999|white|inherit") })
	some(.05+c.wild/4, func() string { return "font-size:" + c.of(sizes, wildSizes) })
	some(.03, func() string {
		return c.pick("font-weight:", "font-style:", "text-decoration:") + c.of("bold|normal|italic|underline|none", "line-through|900")
	})
	some(.03, func() string { return "line-height:" + c.of("1.5|1.6|2", "0|0.5|1|3|4|20px") })
	some(.04, func() string { return "text-align:" + c.pick("left", "center", "right") })
	some(.02, func() string {
		return "font-family:" + c.of("Georgia, 'Times New Roman', serif|Verdana, sans-serif|Consolas, monospace", "monospace|Wingdings")
	})
	some(c.wild/20, func() string {
		return c.pick("display:none", "display:inline-block", "float:right", "position:absolute", "letter-spacing:9px", "text-indent:-90px", "height:0", "width:20px", "white-space:nowrap", "background:#000")
	})
	if block {
		some(.12+c.wild/2, func() string { return c.room("margin") })
		some(.12+c.wild/2, func() string { return c.room("padding") })
		some(.03, func() string {
			return "border" + c.pick("", "-left", "-right", "-top", "-bottom") + ":" + c.of("1px solid #ccc|2px solid black|none", "0|3px dotted navy|9px solid #000|1px solid white")
		})
		some(.03, func() string { return "max-width:" + c.of("600px|480px|640px", "300px|20px|0") })
	}
	switch name {
	case "ul", "ol":
		some(.1, func() string { return "list-style-type:" + c.of("disc|decimal", "none|lower-alpha|'- '") })
	case "table":
		some(.4, func() string { return "border-collapse:" + c.pick("collapse", "separate") })
		some(.2, func() string { return "width:" + c.of("100%", "20px|50%") })
	case "td", "th":
		some(.1, func() string { return "vertical-align:" + c.of("top|middle", "bottom|super|40px") })
	}
	if len(out) == 0 {
		return ""
	}
	return ` style="` + strings.Join(out, "; ") + `"`
}

func (c *corpus) tag(name, content string) string {
	attrs := c.style(name)
	if name == "table" {
		if c.chance(.7) {
			attrs += ` cellpadding="` + c.of("4|6|8|10", "0|1|2|3|5|12|20|60|900") + `"`
		}
		if c.chance(.5) {
			attrs += ` cellspacing="` + c.of("0|2", "1|8|20|60|900") + `"`
		}
		if c.chance(.4) {
			attrs += ` border="` + c.of("0|1", "2|30") + `"`
		}
	}
	if c.chance(c.wild / 20) {
		attrs += c.pick(` dir="rtl"`, ` lang="de"`, ` align="right"`, ` start="7"`, ` value="7"`, ` hidden`, ` class="x"`, ` width="9"`, ` colspan="2"`, ` bgcolor="#000"`)
	}
	end := "</" + name + ">"
	if c.chance(c.wild / 60) {
		end = c.pick("", "</"+name+" >", "</"+name+` x=">9<i y=">`, "</b>")
	}
	return "<" + name + attrs + ">" + content + end
}

func (c *corpus) link() string {
	c.words++
	address := fmt.Sprintf("https://l%d.example", c.words)
	shown := address
	switch c.r.IntN(6) {
	case 0:
		shown = c.inline(4, false)
	case 1:
		address, shown = fmt.Sprintf("mailto:a%d@x.example", c.words), fmt.Sprintf("a%d@x.example", c.words)
	case 2:
		shown = address + c.pick(" ", "/", "m", " now")
	case 3:
		shown = "<b>" + shown + "</b>"
	}
	return c.pick("", "", " ", c.word()) + `<a href="` + address + `"` + c.style("a") + ">" + shown + "</a>" + c.pick("", " ", ".", "m", "<b>9</b>", "&nbsp;", "<i></i>x")
}

func (c *corpus) inline(depth int, breaks bool) string {
	var b strings.Builder
	for range 1 + c.r.IntN(4) {
		switch k := c.r.IntN(14); {
		case k < 6 || depth > 3:
			b.WriteString(c.word())
		case k < 7 && breaks:
			b.WriteString(strings.Repeat("<br>", c.some()))
		case k < 9 && depth == 0:
			b.WriteString(c.link())
		case k < 10:
			b.WriteString(c.tag("span", c.of("", "&nbsp;| |<br>")))
		default:
			name := c.pick("b", "strong", "i", "em", "u", "span", "code")
			if c.chance(c.wild / 10) {
				name = c.pick("s", "sup", "small", "big", "font", "mark", "pre", "del")
			}
			b.WriteString(c.tag(name, c.inline(depth+1, breaks)))
		}
		b.WriteString(c.gap())
	}
	return b.String()
}

func (c *corpus) blocks(depth int) string {
	var b strings.Builder
	for range 1 + c.r.IntN(max(1, 3-depth)) {
		k := c.r.IntN(13)
		if depth > 3 {
			k = c.r.IntN(5)
		}
		switch k {
		case 0, 1:
			b.WriteString(c.tag("p", c.inline(0, true)))
		case 2:
			b.WriteString(c.inline(0, true)) // words between blocks
		case 3:
			b.WriteString(c.tag(c.pick("h1", "h2", "h3", "h4", "h6"), c.inline(0, true)))
		case 4:
			b.WriteString(strings.Repeat(c.pick(c.tag("hr", "")[:3]+">", "<div"+c.style("div")+"></div>", "<p></p>", "<br>", "<p>&nbsp;</p>", "<hr"+c.style("hr")+">"), c.some()))
		case 5, 6:
			// The same around itself.
			name, times := c.pick("div", "div", "blockquote"), 1
			if c.chance(c.wild) {
				times = 2 + c.r.IntN(12)
			}
			style := c.style(name)
			b.WriteString(strings.Repeat("<"+name+style+">", times) + c.blocks(depth+1) + strings.Repeat("</"+name+">", times))
		case 7, 8, 9:
			b.WriteString(c.list(depth))
		default:
			b.WriteString(c.table(depth))
		}
		b.WriteString(c.pick("", " ", "\n"))
	}
	return b.String()
}

func (c *corpus) list(depth int) string {
	items := ""
	count := 1 + c.r.IntN(3)
	if c.chance(c.wild / 2) {
		count = 9 + c.r.IntN(4)
	}
	for range count {
		content := c.pick("", c.inline(0, true), c.inline(0, true))
		if k := c.r.IntN(4); depth < 4 && k == 0 {
			content = c.inline(0, false) + c.list(depth+1)
		} else if depth < 4 && k == 1 {
			content = c.blocks(depth + 1)
		}
		items += c.tag("li", content) + c.pick("", "\n")
	}
	return c.tag(c.pick("ul", "ol"), items)
}

func (c *corpus) table(depth int) string {
	columns := 1 + c.r.IntN(4)
	if c.chance(c.wild / 8) {
		columns = 5 + c.r.IntN(20)
	}
	row := func(cell string) string {
		cells := ""
		for range columns {
			content := c.pick("", "&nbsp;", c.inline(1, false), c.inline(1, false), c.inline(1, false), c.word())
			if columns == 1 || c.chance(c.wild/6) {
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

// one is a letter with little else than one thing taken far, so that nothing
// else in it is refused first.
func (c *corpus) one() string {
	c.wild = .4
	style := func(props ...string) string { return ` style="` + strings.Join(props, ";") + `"` }
	a, b := fmt.Sprintf("w%dz", c.words+1), fmt.Sprintf("w%dz", c.words+2)
	c.words += 2
	times := 1 + c.r.IntN(14)
	switch c.r.IntN(8) {
	case 6: // a word that may be longer than the page
		return "<p>" + a + " " + strings.Repeat(c.pick("W", "a", a+"&nbsp;"), 10+c.r.IntN(90)) + " " + b + "</p>"
	case 0: // the same around itself
		open, end := "<div"+style(c.room(c.pick("padding", "margin")))+">", "</div>"
		if c.r.IntN(3) == 0 {
			open, end = "<blockquote>", "</blockquote>"
		}
		return a + strings.Repeat(open, times) + b + strings.Repeat(end, times)
	case 1: // the same in a row
		return a + strings.Repeat(c.pick("<br>", "<p></p>", "<hr>", "&nbsp;", " &nbsp;", "<div"+style(c.room("padding"))+"></div>", "<p>&nbsp;</p>"), c.some()) + b
	case 2, 3: // a table
		columns := 2 + c.r.IntN(4)
		long := strings.Repeat("W", 8+c.r.IntN(14))
		holds := [][]string{{"$10", "0", a}, {"$10", "0", a}, {a + " " + b, a + " " + a + " " + a + " " + b}, {long, long, a}, {a, a, a, "<div>" + a + "</div>", a + "<br>" + b, "<p>" + a + "</p><p>" + b + "</p>"}}[c.r.IntN(5)]
		cells := func() string {
			row := ""
			for range columns {
				own := ""
				if c.r.IntN(4) == 0 {
					own = style(c.room("padding"))
				}
				row += "<td" + own + ">" + c.pick(holds...) + "</td>"
			}
			return "<tr>" + row + "</tr>"
		}
		return fmt.Sprintf(`<table cellpadding="%s" cellspacing="%d" border="%d">`, c.pick("0", "1", "3", "4", "6", "8", "12", "14"), c.r.IntN(3), c.r.IntN(2)) + cells() + cells() + "</table>"
	case 4: // a list, at the edge of the page
		room := c.pick("padding-left:", "margin-left:") + c.of("18px|20px|24px", "0|9px|17px|40px")
		if strings.HasPrefix(room, "margin") {
			room += ";padding:0"
		}
		name := c.pick("ul", "ol", "ol")
		return "<body" + style("margin:"+c.pick("0", "0", "4px")) + "><" + name + style(room) + ">" + strings.Repeat("<li>"+a+"</li>", times) + "</" + name + "></body>"
	case 5: // a list in a list
		return "<ol><li>" + c.pick("", "", a) + "<ul><li>" + b + "</li></ul></li></ol>"
	}
	size := func() string {
		return "font-size:" + c.pick("11px", "13px", "0.9em", "0.8em", "0.7em", "1.2em", "1.3em", "20px")
	}
	return "<p" + style("font-size:"+c.pick("12px", "14px", "16px", "20px", "40px")) + ">" + a + "<span" + style(size()) + ">.<b" + style(size()) + ">,</b></span>" + b + "</p>"
}

func (c *corpus) letter() string {
	c.wild = []float64{0, .02, .06, .15, .3}[c.r.IntN(5)]
	body := ""
	if c.r.IntN(2) == 0 {
		body = c.blocks(0)
	} else {
		body = c.one()
	}
	switch c.r.IntN(3) {
	case 0:
		if strings.HasPrefix(body, "<body") {
			return "<!doctype html><html>" + body + "</html>"
		}
		return "<!doctype html><html><head><meta charset=\"utf-8\"><title>x</title></head>" + "<body" + c.style("body") + ">" + body + "</body></html>"
	case 1:
		return "<!DOCTYPE html>\n" + body
	}
	return body // most mail programs, but not all, give it a doctype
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
	if !add(letter) {
		t.Error("the letter of the other tests is incomplete")
	}
	for _, tc := range readRight {
		add(tc.body)
	}
	for _, l := range letters {
		add(l.body)
	}
	// MAILTEXT_SEEDS asks for more than CI needs, when the grammar changes.
	seeds, _ := strconv.Atoi(os.Getenv("MAILTEXT_SEEDS"))
	made, accepted, wild := 0, 0, 0
	for seed := range max(seeds, 1) {
		c := &corpus{r: rand.New(rand.NewPCG(2539, uint64(seed)))}
		for range 4000 {
			made++
			body := c.letter()
			if len(body) > 20_000 {
				continue // too much to look at
			}
			if add(body) {
				accepted++
				if c.wild > 0 {
					wild++
				}
			}
		}
	}
	t.Logf("%d letters made, %d accepted, %d of them with wild values", made, accepted, wild)
	// A grammar that refuses everything would find no fault either.
	if accepted < made/10 || wild < made/20 {
		t.Errorf("only %d of %d letters are accepted, %d of them with wild values", accepted, made, wild)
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
