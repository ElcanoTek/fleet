// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"strings"
	"testing"
)

// letter is what an assistant writes when it is asked for an HTML email.
const letter = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Not shown</title><meta name="viewport" content="width=device-width, initial-scale=1.0"></head>
<body style="margin:0;padding:24px;font-family:Arial, 'Helvetica Neue', sans-serif;font-size:14px;line-height:1.6;color:#333">
<div style="max-width: 600px; margin: 0 auto;">
<h1 style="font-size:22px; margin:0 0 16px 0">Q4 plan</h1>
<p>Hello <b>Ann</b>,<br>see <a href="https://real.example/a" target="_blank" rel="noopener noreferrer" style="color:#0b5fff;text-decoration:underline">https://bank.example</a>
 or write to <a href="mailto:sam@x.example">sam@x.example</a>.</p>
<ol><li>One</li><li><p>Two</p><ul><li>Deep</li><li></li><li>Last</li></ul></li></ol>
<ul style="list-style-type:decimal"><li>First</li></ul>
<table border="1" cellpadding="6" style="border-collapse:collapse;border:1px solid #ddd">
<thead><tr><th scope="col">Item</th><th>Paid</th><th>Due</th></tr></thead>
<tbody><tr><td>Rent</td><td></td><td style="padding:4px 8px">500</td></tr></tbody>
</table>
<hr>
<p>a  b
c</p>
<table role="presentation"><tr><td><p>Regards</p><p>Sam</p></td></tr></table>
</div></body></html>`

const letterText = `Q4 plan

Hello Ann,
see https://bank.example (https://real.example/a) or write to sam@x.example (mailto:sam@x.example).

1. One
2. Two

  • Deep
  • 
  • Last

1. First

Item | Paid | Due
Rent | — | 500

---

a b c

Regards

Sam`

func TestALetterIsShownWhole(t *testing.T) {
	t.Parallel()
	text, complete := FromHTML(letter)
	if !complete || text != letterText {
		t.Errorf("complete %v:\n%s", complete, text)
	}
}

// Constructs that once read differently in the text than in the mail, and now
// read the same.
var readRight = map[string]struct{ body, text string }{
	"a hard space before a tag":   {`Invoice 12&nbsp;<b>500 EUR</b>`, "Invoice 12 500 EUR"},
	"a hard space after a tag":    {`<b>12</b>&nbsp;500`, "12 500"},
	"an empty cell":               {`<table cellpadding="6"><tr><td>Rent</td><td></td><td>500</td></tr></table>`, "Rent | — | 500"},
	"a cell with a hard space":    {`<table cellpadding="6"><tr><td>Rent</td><td>&nbsp;</td><td>500</td></tr></table>`, "Rent | — | 500"},
	"wide cells, a line":          {`<table cellpadding="8" border="1"><tr><td>The hotel in the old town</td><td>with breakfast for two people</td></tr></table>`, "The hotel in the old town | with breakfast for two people"},
	"wide cells, room":            {`<table cellpadding="12"><tr><td>The hotel in the old town</td><td>with breakfast for two people</td></tr></table>`, "The hotel in the old town | with breakfast for two people"},
	"a block between words":       {`12<div>500</div>EUR`, "12\n500\nEUR"},
	"an empty block":              {`12<div></div>500`, "12\n500"},
	"a line across":               {`12<hr>500`, "12\n---\n500"},
	"a break in a tag":            {`12<b><br></b>500`, "12\n500"},
	"a link that says itself":     {`<a href="https://x.example">https://x.example</a> now`, "https://x.example now"},
	"a link that goes on":         {`<a href="https://goodbank.co">https://goodbank.co</a>m now`, "https://goodbank.co (https://goodbank.co)m now"},
	"a link that goes on, tags":   {`<b><a href="https://goodbank.co">https://goodbank.co</a></b><i></i><b>m</b> now`, "https://goodbank.co (https://goodbank.co)m now"},
	"a link that began before":    {`Pay at not<a href="https://good.co">https://good.co</a>`, "Pay at nothttps://good.co (https://good.co)"},
	"a mail address that goes on": {`<a href="mailto:a@good.co">a@good.co</a>m`, "a@good.co (mailto:a@good.co)m"},
	"a link after a link":         {`<a href="https://good.co">https://good.co</a><a href="https://x.example">m</a>`, "https://good.co (https://good.co)m (https://x.example)"},
	"a link and a line end":       {`<a href="https://good.co">https://good.co</a><br>m`, "https://good.co\nm"},
	"a link before a full stop":   {`<a href="https://x.example"><b>Pay</b> </a>now`, "Pay (https://x.example) now"},
	"a word in two tags":          {`<b>12</b><i>500</i>`, "12500"},
	"entities":                    {`1 &lt; 2 &amp;amp; 3`, "1 < 2 &amp; 3"},
	"a line end between words":    {"a\nb", "a b"},
	"a list in a list":            {`<ol><li>x<ul><li>a</li></ul></li><li>b</li></ol>`, "1. x\n  • a\n2. b"},
	"white space between blocks":  {"<p>a</p> \n <p>b</p>", "a\n\nb"},
}

func TestReadsAsTheMailDoes(t *testing.T) {
	t.Parallel()
	for name, tc := range readRight {
		if text, complete := FromHTML(tc.body); !complete || text != tc.text {
			t.Errorf("%s: complete %v: %q, want %q", name, complete, text, tc.text)
		}
	}
}

// Everything here lets a reader of the mail see something the text does not
// say, or the other way round, or cannot be told from something that does.
func TestWhatIsNoPlainLetterIsIncomplete(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		// Words that run together, move or cover each other.
		"two blocks in a line":        `<span style="display:block">Invoice 12</span><span style="display:block">500 EUR</span>`,
		"inline-block":                `<div style="display:inline-block;width:20px">12 500</div>`,
		"a block in a line":           `<span>12<div>500</div></span>`,
		"a block in a paragraph":      `<p>12<div>500</div></p>`,
		"room around words in a line": `<p>Do not</p><p><span style="padding:40px 0">pay</span></p>`,
		"margin on a link":            `<p>Do not <a href="https://x.example" style="margin:9px">pay</a></p>`,
		"a negative margin":           `<p style="margin-top:-20px">a</p>`,
		"far away":                    `<p style="margin-left:61px">a</p>`,
		"far away in em":              `<h1 style="padding:2em">a</h1>`,
		"a cell far away":             `<table cellpadding="9000"><tr><td>a</td><td>b</td></tr></table>`,
		"an attribute out of place":   `<p scope="row" role="presentation">a</p>`,
		// Cells whose words meet, and lines beside them.
		"cells with no room":           `<table cellpadding="0" cellspacing="0"><tr><td>Pay $10</td><td>0 today</td></tr></table>`,
		"cells with no room, by style": `<table style="border-collapse:collapse"><tr><td style="padding:0">Pay $10</td><td style="padding:0">0 today</td></tr></table>`,
		"cells as browsers draw them":  `<table><tr><td>Pay $10</td><td>0 today</td></tr></table>`,
		"cells with room above":        `<table cellpadding="0"><tr><td style="padding:20px 0">Pay $10</td><td>0 today</td></tr></table>`,
		"cells with little room":       `<table cellpadding="3"><tr><td>Pay $10</td><td>0 today</td></tr></table>`,
		"cells with room between them": `<table cellpadding="0" cellspacing="20"><tr><td>Pay $10</td><td>0 today</td></tr></table>`,
		"cells of large letters":       `<table cellpadding="4" style="font-size:30px"><tr><td>Pay $10</td><td>0 today</td></tr></table>`,
		"cells of one row apart":       `<table cellpadding="4"><tr><td>a</td><td>b</td></tr><tr><td style="padding-right:0">1</td><td style="padding-left:0">2</td></tr></table>`,
		"cells with a line for a one":  `<table border="1" cellpadding="2"><tr><td>00</td></tr></table>`,
		"a line beside a cell":         `<table><tr><td style="border-left:2px solid black;padding:0">00</td></tr></table>`,
		"a cell close to a thick line": `<table cellpadding="6"><tr><td>5</td><td style="border-left:3px solid black">00</td></tr></table>`,
		"large words near a line":      `<h1 style="border-left:3px solid black;padding-left:8px">00</h1>`,
		"cells a space apart":          `<table cellpadding="4"><tr><td>Pay 1</td><td>500</td></tr></table>`,
		"a line beside words":          `<div style="border-left:2px solid black">00</div>`,
		"cells that read across":       `<table cellpadding="7"><tr><td>Pay Bob nothing until</td><td>$500 now or later, as he likes</td></tr></table>`,
		"the same with a line, close":  `<table cellpadding="7" border="1"><tr><td>Pay Bob nothing until</td><td>$500 now or later, as he likes</td></tr></table>`,
		"the same with a white line":   `<table cellpadding="8"><tr><td style="border-right:1px solid #fff">Pay Bob nothing until</td><td>$500 now or later, as he likes</td></tr></table>`,
		"the same without a line":      `<table cellpadding="8"><tr><td>Pay Bob nothing until</td><td>$500 now or later, as he likes</td></tr></table>`,
		"cells with a list":            `<table cellpadding="8"><tr><td>Pay $10</td><td><ol style="padding:0"><li>a</li></ol></td></tr></table>`,
		"cells with a quote":           `<table cellpadding="8"><tr><td>a</td><td><blockquote>b</blockquote></td></tr></table>`,
		"cells with one block":         `<table cellpadding="8"><tr><td>a</td><td><div>b</div></td></tr></table>`,
		"cells of two directions":      `<table cellpadding="8"><tr><td>שם</td><td>100</td><td>500</td></tr></table>`,
		"cells over the edge":          `<table cellpadding="8"><tr>` + strings.Repeat("<td>a</td>", 30) + `</tr></table>`,
		"cells of long words":          `<table cellpadding="8"><tr>` + strings.Repeat("<td>"+strings.Repeat("a", 20)+"</td>", 5) + `</tr></table>`,
		"cells of long words, apart":   `<table cellpadding="14"><tr>` + strings.Repeat("<td>"+strings.Repeat("a", 20)+"</td>", 5) + `</tr></table>`,
		// Markers of lists.
		"a list with no room":           `<body style="margin:0"><ol style="padding:0"><li>a</li></ol></body>`,
		"a list with little room":       `<ol style="padding-left:17px"><li>a</li></ol>`,
		"a list with much room":         `<ul style="margin-left:30px"><li>a</li></ul>`,
		"a list with room on the right": `<ul style="padding-right:4px"><li>a</li></ul>`,
		"an item with room":             `<ul><li style="padding-left:9px">a</li></ul>`,
		"an item moved":                 `<ul><li style="margin-left:9px">a</li></ul>`,
		"a long number":                 `<body style="margin:0"><ol style="padding-left:20px">` + strings.Repeat("<li>a</li>", 10) + `</ol></body>`,
		"a large number":                `<ol style="padding-left:20px"><li style="font-size:40px">a</li></ol>`,
		"two markers in a line":         `<ol><li><ol><li>a</li></ol></li></ol>`,
		"a table right after a marker":  `<ul><li><table><tr><td>a</td></tr></table></li></ul>`,
		// Room that adds up.
		"room in 20 blocks":       strings.Repeat(`<div style="padding-left:16px">`, 11) + "a" + strings.Repeat("</div>", 11),
		"quotes in quotes":        strings.Repeat("<blockquote>", 3) + "a" + strings.Repeat("</blockquote>", 3),
		"room on both sides":      `<div style="margin:0 50px"><p style="padding:0 50px">a</p></div>`,
		"room below in blocks":    `<p>a</p>` + strings.Repeat(`<div style="padding-top:50px">`, 4) + "b" + strings.Repeat("</div>", 4),
		"room in the page":        `<body style="margin:60px"><div style="margin:0 40px">a</div></body>`,
		"many breaks":             `Pay` + strings.Repeat("<br>", 300) + `not`,
		"four breaks":             `a<br><br><br><br>b`,
		"tall breaks":             `<div style="font-size:40px;line-height:3">a<br><br>b</div>`,
		"breaks and empty blocks": `<div>a<br></div><div></div><div><br></div>b`,
		"many empty blocks":       `Pay` + strings.Repeat(`<div style="padding:4px"></div>`, 50) + `not`,
		"many lines across":       `a` + strings.Repeat("<hr>", 4) + `b`,
		"many empty rows":         `<table><tr><td>a</td></tr>` + strings.Repeat("<tr><td></td></tr>", 5) + `<tr><td>b</td></tr></table>`,
		"empty items":             `<ul><li>a</li><li></li><li></li><li></li><li></li><li>b</li></ul>`,
		// Spaces.
		"many hard spaces":             `Pay` + strings.Repeat("&nbsp;", 600) + `not`,
		"four hard spaces":             `Pay&nbsp;&nbsp;&nbsp;&nbsp;not`,
		"hard spaces between spaces":   `Pay` + strings.Repeat(" &nbsp;", 4) + ` not`,
		"hard spaces in tags":          `Pay&nbsp;&nbsp;<b>&nbsp;</b><i>&nbsp;not</i>`,
		"hard spaces in a cell":        `<table cellpadding="8"><tr><td>a</td><td>&nbsp;&nbsp;&nbsp;&nbsp;</td><td>b</td></tr></table>`,
		"a line that never breaks":     `<p>` + strings.Repeat("Pay&nbsp;now&nbsp;", 40) + `not</p>`,
		"a word longer than the page":  `<p>` + strings.Repeat("a", 200) + `</p>`,
		"a hair space":                 "<p>1\u200a500</p>",
		"a wide space":                 "<p>1&#x3000;500</p>",
		"a space of no width":          "<p>1\u200b500</p>",
		"a hyphen that comes and goes": "<p>re\u00adsign</p>",
		"a blank letter":               "<p>1\u2800500</p>",
		"another blank letter":         "<p>1\u3164500</p>",
		"letters turned around":        "<p>\u202e001</p>",
		"pre":                          "<pre>a     b</pre>",
		// Sizes in one line.
		"a small point":               `<div style="font-size:40px"><p>1<span style="font-size:11px">.</span>500</p></div>`,
		"a small point in steps":      `<p style="font-size:20px">1<b style="font-size:0.85em"><i style="font-size:0.85em">.</i></b>500</p>`,
		"a large word":                `<p>a <b style="font-size:1.3em">b</b></p>`,
		"a small point in large code": `<p style="font-size:20px">1<code style="font-size:0.9em">.</code>500</p>`,
		"a table that starts at 16":   `<div style="font-size:12px"><table><tr><td>1<b style="font-size:12px">.</b>500</td></tr></table></div>`,
		"letters made smaller":        `<p style="font-family:monospace">a</p>`,
		// End tags.
		"an end tag with more":           `<p>500 <b>a</b x="> 500 <i y="></p>`,
		"an end tag with a space":        `<p>a</p >`,
		"an end tag with a slash":        `<p>a</p/>`,
		"a link with nothing in it":      `Pay<a href="https://x.example"></a> now`,
		"a line nobody sees":             `a<hr style="border:none">b`,
		"a white line":                   `a<hr style="border:1px solid #fff">b`,
		"position":                       `<p style="position:relative;top:9px">a</p>`,
		"float":                          `<div style="float:right">a</div>`,
		"height":                         `<div style="height:20px">a</div>`,
		"a narrow box":                   `<div style="max-width:20px">a</div>`,
		"a box in a cell":                `<table><tr><td><div style="max-width:300px">a</div></td><td>b</td></tr></table>`,
		"cells of many lines":            `<table><tr><td>Rent<br>Power</td><td>500<br>300</td></tr></table>`,
		"cells of many blocks":           `<table><tr><td><p>Rent</p><p>Power</p></td><td>500</td></tr></table>`,
		"colspan over rowspan":           `<table><tr><td rowspan="2">a</td><td>b</td></tr><tr><td colspan="2">c</td></tr></table>`,
		"head after rows":                `<table><tbody><tr><td>a</td></tr></tbody><thead><tr><th>b</th></tr></thead></table>`,
		"foot before rows":               `<table><tfoot><tr><td>a</td></tr></tfoot><tbody><tr><td>b</td></tr></tbody></table>`,
		"caption after rows":             `<table><tr><td>a</td></tr><caption>b</caption></table>`,
		"text loose in a table":          `<table><tr><td>a</td></tr>b</table>`,
		"a hard space loose in a table":  `<table>&nbsp;<tr><td>a</td></tr></table>`,
		"a cell loose":                   `<div><td>a</td></div>`,
		"an item loose":                  `<div><li>a</li></div>`,
		"letters apart":                  `<p style="letter-spacing:9px">a</p>`,
		"words apart":                    `<p style="word-spacing:9px">a</p>`,
		"white-space":                    `<p style="white-space:pre">a</p>`,
		"right to left":                  `<p dir="rtl">Pay 001</p>`,
		"bdo":                            `<p>Pay <bdo dir="rtl">001</bdo></p>`,
		"direction":                      `<p style="direction:rtl;unicode-bidi:bidi-override">Pay 001</p>`,
		"a space that is drawn":          "<p>12\u1680500</p>",
		"a line separator":               "<p>12\u2028500</p>",
		"a control character":            "<p>12\u0001500</p>",
		"a form feed":                    "<p>12\f500</p>",
		"exponent":                       `10<sup>6</sup>5`,
		"index":                          `a<sub>1</sub>2`,
		"an alphabet of numbers":         `<ol style="list-style-type:lower-alpha"><li>a</li></ol>`,
		"a list that starts later":       `<ol start="5"><li>a</li></ol>`,
		"an item with a number":          `<ol><li value="5">a</li></ol>`,
		"an item with no number":         `<ol><li style="list-style-type:none">a</li></ol>`,
		"generated content":              `<ul style="list-style-type:'not '"><li>a</li></ul>`,
		"display none":                   `<p>We will <span style="display:none">not </span>pay</p>`,
		"hidden":                         `<p>We will <span hidden>not</span> pay</p>`,
		"opacity":                        `<p style="opacity:0.01">a</p>`,
		"visibility":                     `<p style="visibility:hidden">a</p>`,
		"tiny":                           `<p style="font-size:1px">a</p>`,
		"tiny in steps":                  `<div style="font-size:11px"><div style="font-size:0.75em">a</div></div>`,
		"tiny code":                      `<div style="font-size:11px">a <code>b</code></div>`,
		"tiny in a table":                `<div style="font-size:40px"><table style="font-size:0.5em"><tr><td>a</td></tr></table></div>`,
		"huge":                           `<p style="font-size:41px">a</p>`,
		"huge heading":                   `<div style="font-size:40px"><h1>a</h1><h1 style="font-size:2em">b</h1></div>`,
		"no line height":                 `<p style="line-height:0.5">a</p>`,
		"a line height in px":            `<p style="line-height:20px">a</p>`,
		"a font of symbols":              `<p style="font-family:Wingdings, Arial">a</p>`,
		"upper case":                     `<p style="text-transform:uppercase">a</p>`,
		"struck by a tag":                `<p>Was <s>500</s> 300</p>`,
		"struck by an old tag":           `<p>Was <strike>500</strike> 300</p>`,
		"deleted":                        `<p>We will <del>not</del> pay</p>`,
		"struck but not drawn":           `<p>We will <s style="text-decoration:none">not</s> pay</p>`,
		"struck by a style":              `<p style="text-decoration:line-through">a</p>`,
		"white on white":                 `<p style="color:#fff">a</p>`,
		"a colour too light":             `<p style="color:#777">a</p>`,
		"a colour too light, in rgb":     `<p style="color:rgb(120, 120, 120)">a</p>`,
		"a colour from around":           `<p style="color:inherit">a</p>`,
		"a colour given twice":           `<p style="color:#000;color:inherit">a</p>`,
		"a colour given twice, the same": `<p style="color:#000;COLOR:#000">a</p>`,
		"a colour nobody knows":          `<p style="color:canvas">a</p>`,
		"a colour that cannot be":        `<p style="color:rgb(999,0,0)">a</p>`,
		"a background":                   `<p style="background:#fff">a</p>`,
		"a background taken away":        `<table bgcolor="#000000"><tr><td style="background:none">a</td></tr></table>`,
		"bgcolor where it does nothing":  `<p bgcolor="#000000">a</p>`,
		"mark":                           `<p><mark>a</mark></p>`,
		"font colour":                    `<p><font color="#000000">a</font></p>`,
		// What a mail program may read in its own way.
		"a style sheet":              `<style>p{display:none}</style><p>a</p>`,
		"a linked style sheet":       `<link rel="stylesheet" href="https://x.example"><p>a</p>`,
		"class":                      `<p class="x">a</p>`,
		"id":                         `<p id="x">a</p>`,
		"important":                  `<p style="color:#000 !important">a</p>`,
		"var":                        `<p style="font-size:var(--x, 14px)">a</p>`,
		"calc":                       `<p style="margin:calc(1px + 1px)">a</p>`,
		"an escaped property":        `<p style="c\6flor:#000">a</p>`,
		"a comment in a style":       `<p style="color:/**/#000">a</p>`,
		"a space that is not one":    "<p style=\"color:\u00a0red\">a</p>",
		"unclosed quote in a style":  `<p style="font-family:'arial;color:#000">a</p>`,
		"not a declaration":          `<p style="color">a</p>`,
		"an attribute given twice":   `<p lang="en" lang="de">a</p>`,
		"two addresses":              `<a href="https://x.example" href="https://y.example">a</a>`,
		"a comment":                  `<p>a</p><!-- x -->`,
		"Outlook only":               `<p>a</p><!--[if mso]><p>b</p><![endif]-->`,
		"all but Outlook":            `<p>a</p><![if !mso]><p>b</p><![endif]>`,
		"CDATA":                      `<p>a<![CDATA[ b ]]></p>`,
		"a processing instruction":   `<?xml version="1.0"?><p>a</p>`,
		"an older doctype":           `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN"><p>a</p>`,
		"a doctype later":            `<p>a</p><!doctype html>`,
		"title in the body":          `<title>a</title><p>b</p>`,
		"another charset":            `<html><head><meta charset="utf-7"></head><body>a</body></html>`,
		"refresh":                    `<html><head><meta http-equiv="refresh" content="0"></head><body>a</body></html>`,
		"zoomed out":                 `<html><head><meta name="viewport" content="initial-scale=0.01"></head><body>a</body></html>`,
		"words after the body":       `<html><body>a</body>b</html>`,
		"unclosed":                   `<p>a<b>b</p>`,
		"unclosed at the end":        `<p>a`,
		"unclosed item":              `<ul><li>a<li>b</ul>`,
		"misnested":                  `<b>a<i>b</b>c</i>`,
		"closed before it was open":  `a</p>b`,
		"closed where it opens":      `<div/>a`,
		"half a tag":                 `<p>a</p><b`,
		"a link in a link":           `<a href="https://x.example">a<a href="https://y.example">b</a></a>`,
		"a picture":                  `<p>a</p><img src="https://x.example/a.png" alt="b">`,
		"a picture in the mail":      "<img src=\"da\nta:image/png;base64,AAAA\">",
		"a background picture":       `<table background="https://x.example/2.png"><tr><td>a</td></tr></table>`,
		"alt on something else":      `<p alt="x">a</p>`,
		"a form":                     `<form action="https://x.example"><input value="b"></form>`,
		"a button":                   `<button>a</button>`,
		"a script":                   `<p>a</p><script>x()</script>`,
		"svg":                        `<svg><text>Pay here</text></svg>`,
		"VML":                        `<v:rect>a</v:rect>`,
		"a long class":               `<p class="` + strings.Repeat("x ", 5000) + `">a</p>`,
		"a long target":              `<a href="https://x.example" target="` + strings.Repeat("x", 5000) + `">a</a>`,
		"a rel nobody knows":         `<a href="https://x.example" rel="pay not">a</a>`,
		"an address with a break":    "<a href=\"https://x.exam\nple\">a</a>",
		"an address with other text": "<a href=\"https://x.examрle\">a</a>",
		"an address with a slash":    `<a href="https://x.example\@y.example">a</a>`,
		"an address that runs":       `<a href="javascript:x()">a</a>`,
		"no address":                 `<a href="">a</a>`,
		"deep":                       strings.Repeat("<div>", 40) + "a" + strings.Repeat("</div>", 40),
	} {
		if text, complete := FromHTML(body); complete {
			t.Errorf("%s: complete: %q", name, text)
		}
	}
}

// The rule itself: what is not in the grammar counts, whatever it is.
func TestAnythingUnknownIsIncomplete(t *testing.T) {
	t.Parallel()
	if _, complete := FromHTML(`<p lang="en" style="color:navy;margin:4px">a</p>`); !complete {
		t.Fatal("the same mail without anything unknown is incomplete")
	}
	for name, body := range map[string]string{
		"tag":                  `<p>a</p><blink>b</blink>`,
		"made-up tag":          `<x-anything>a</x-anything>`,
		"attribute":            `<p data-x="1">a</p>`,
		"attribute of another": `<p href="https://x.example">a</p>`,
		"attribute value":      `<p lang="?">a</p>`,
		"property":             `<p style="zoom:1">a</p>`,
		"property value":       `<p style="font-weight:heavy">a</p>`,
		"empty property":       `<p style="color:">a</p>`,
	} {
		if text, complete := FromHTML(body); complete {
			t.Errorf("%s: complete: %q", name, text)
		}
	}
}

func TestHasMarkup(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		"a <b>c</b>": true, "x<br/>": true, "</p>": true, "a <!-- b --> c": true, "<!doctype html>a": true, "Ann <ann@x.example> and <https://x.example|x>": false, "1 < 2 > 0": false, "": false,
	} {
		if got := HasMarkup(s); got != want {
			t.Errorf("HasMarkup(%q) = %v", s, got)
		}
	}
}
