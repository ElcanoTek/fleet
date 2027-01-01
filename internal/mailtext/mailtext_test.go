// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"strings"
	"testing"
	"time"
)

func TestFromHTML_AnUnstyledLetterIsItsText(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ body, want string }{
		"paragraphs":           {"<p>Hi Ann,</p>\n<p>The report\n is <b>ready</b>.<br>See you.</p>", "Hi Ann,\n\nThe report is ready.\nSee you."},
		"a whole page":         {"<html><body><div>One</div><div>Two</div></body></html>", "One\nTwo"},
		"an empty line":        {"<div>One</div><div><br></div><div>Two</div>", "One\n\nTwo"},
		"a heading":            {"<h2>Q4</h2>Up <i>4 %</i>", "Q4\n\nUp 4 %"},
		"words run together":   {"<p>Pay 1<b>500</b></p>", "Pay 1500"},
		"characters by name":   {"<p>Q&amp;A &lt;b&gt; &pound;5 &#8364;6</p>", "Q&A <b> £5 €6"},
		"hard spaces stay":     {"<p>Seats&nbsp;&nbsp;&nbsp;1&nbsp;&nbsp;&nbsp;500 EUR</p>", "Seats\u00a0\u00a0\u00a01\u00a0\u00a0\u00a0500 EUR"},
		"a link":               {`<p>See <a href="https://a.example/x?b=1&amp;c=2">the page</a>.</p>`, "See the page (https://a.example/x?b=1&c=2)."},
		"a link by itself":     {`<p>See <a href="https://a.example/x">https://a.example/x</a>, please</p>`, "See https://a.example/x, please"},
		"another address":      {`<p><a href="https://b.example/">https://a.example/</a></p>`, "https://a.example/ (https://b.example/)"},
		"a mail address":       {`<p><a href="mailto:a@x.example">a@x.example</a></p>`, "a@x.example"},
		"a mail address, more": {`<p><a href="mailto:a@x.example?cc=b@y.example">a@x.example</a></p>`, "a@x.example (mailto:a@x.example?cc=b@y.example)"},
		"an address after a word": {`<p>x<a href="https://a.example">https://a.example</a></p>`,
			"xhttps://a.example (https://a.example)"},
		"a long address":  {`<p><a href="https://a.example/` + strings.Repeat("x", 90) + `">the sheet</a></p>`, "the sheet (https://a.example/" + strings.Repeat("x", 90) + ")"},
		"lists":           {"<p>Do:</p><ol><li>One</li><li>Two<ul><li>a</li><li>b</li></ul></li><li>Three</li></ol><p>Bye</p>", "Do:\n\n1. One\n2. Two\n   • a\n   • b\n3. Three\n\nBye"},
		"after a list":    {"<ul><li>Never:<ul><li>a</li></ul>pay Bob<br>or Ann</li></ul>Bye", "• Never:\n   • a\n   pay Bob\n   or Ann\n\nBye"},
		"after a link":    {`<p>"<a href="https://a.example">The plan</a>". <a href="https://a.example">Acme</a>'s, <a href="https://a.example">this</a>—please</p>`, `"The plan (https://a.example)". Acme (https://a.example)'s, this (https://a.example)—please`},
		"Thai":            {"<p>" + strings.Repeat("ไทย", 40) + "</p>", strings.Repeat("ไทย", 40)},
		"a long text":     {"<p>" + strings.Repeat("word ", 500) + "</p>", strings.TrimSpace(strings.Repeat("word ", 500))},
		"Chinese":         {"<p>" + strings.Repeat("汉字", 100) + "</p>", strings.Repeat("汉字", 100)},
		"not a tag":       {"<p>1 < 2, x <3</p>", "1 < 2, x <3"},
		"capital letters": {"<P>One</P><BR/>Two", "One\n\n\nTwo"},
	} {
		if text, complete := FromHTML(tc.body); text != tc.want || !complete {
			t.Errorf("%s: complete %v\n%q, want\n%q", name, complete, text, tc.want)
		}
	}
}

// Each of these reads otherwise in some mail program than its text does, or
// could with one more change: none may stand for the mail. Most were found by
// reviews of versions that allowed tables and styles.
func TestFromHTML_AnythingElseIsNotComplete(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"nothing":                       "",
		"no words":                      "<p> </p>",
		"a style":                       `<p style="margin:0">a</p>`,
		"a hidden word":                 `<p>We will <span style="display:none">not </span>pay</p>`,
		"a hidden word by attribute":    "<p>We will <i hidden>not</i> pay</p>",
		"a class":                       `<p class="x">a</p>`,
		"a style sheet":                 "<style>b{display:none}</style><p>We will <b>not</b> pay</p>",
		"a comment":                     "<p>We will <!-- not --> pay</p>",
		"a doctype":                     "<!doctype html><p>a</p>",
		"an unknown tag":                "<p>We will <not> pay</p>",
		"a span":                        "<p><span>a</span></p>",
		"small print":                   "<p>We will <small>not</small> pay</p>",
		"struck out":                    "<p>We will <s>not</s> pay</p>",
		"a raised figure":               "<p>10<sup>3</sup> EUR</p>",
		"a picture":                     `<p>a<img src="cid:x" alt="not"></p>`,
		"heads over the wrong column":   `<table width="100%"><tr><th align="right">Paid</th><th align="right">Due</th></tr><tr><td>500</td><td>300</td></tr></table>`,
		"a table without attributes":    "<table><tr><td>Pay 1</td><td>500 EUR</td></tr></table>",
		"another direction":             `<p>x <bdo dir="rtl">100</bdo></p>`,
		"Hebrew":                        "<p>המחיר בין 100 - 500 שקל</p>",
		"an Arabic mark by itself":      "<p>\u0640 500 300</p>",
		"a mark that turns the text":    "<p>\u202e001</p>",
		"a list that starts elsewhere":  `<ol start="5"><li>a</li></ol>`,
		"an item that says its number":  `<ol><li value="5">a</li></ol>`,
		"words between items":           "<ul>not<li>a</li></ul>",
		"an item without a list":        "<li>a</li>",
		"lists far to the right":        "<ul><li><ul><li><ul><li><ul><li>a</li></ul></li></ul></li></ul></li></ul>",
		"a block in a paragraph":        "<p>a<div>b</div></p>",
		"a block in bold":               "<b><p>a</p></b>",
		"tags that cross":               "<p><b>a<i>b</b>c</i></p>",
		"a tag left open":               "<p>a",
		"an end without a start":        "a</p>",
		"an end with more in it":        `<p>a</p style="x">`,
		"a tag cut off":                 "<p>We will</p><not pay",
		"a paragraph closed in itself":  "<p/>a",
		"a link without words":          `<p>a<a href="https://a.example"></a></p>`,
		"a link without an address":     "<p><a>a</a></p>",
		"a link with more":              `<p><a href="https://a.example" title="not">a</a></p>`,
		"a link in a link":              `<p><a href="https://a.example">a<a href="https://b.example">b</a></a></p>`,
		"a link that runs":              `<p><a href="javascript:x()">a</a></p>`,
		"an address with a line break":  "<p><a href=\"https://a.example/\nx\">a</a></p>",
		"an address with a backslash":   `<p><a href="https://a.example\@b.example">a</a></p>`,
		"an address in other letters":   `<p><a href="https://exаmple.com">a</a></p>`,
		"a written-out host":            `<p><a href="https://%62.example">a</a></p>`,
		"a number that goes on":         `<p>$1<a href="https://a.example">0</a>00</p>`,
		"a number that goes on in bold": `<p>$<a href="https://a.example">10</a><b>.50</b></p>`,
		"an address that goes on":       `<p><a href="https://a.example">https://a.example</a>.evil.example</p>`,
		"words off the page":            "<p>We will" + strings.Repeat("&nbsp;", 200) + "not pay</p>",
		"words off the page by letters": "<p>We will " + strings.Repeat("_", 200) + "not pay</p>",
		"words off the page by spaces":  "<p>We will pay" + strings.Repeat("\u3000", 60) + ".not today</p>",
		"words off a heading":           "<h1>We will" + strings.Repeat("&emsp;", 40) + ".not pay today</h1>",
		"words far down by spaces":      "<p>today." + strings.Repeat("&emsp; ", 500) + "We will not</p>",
		"words far down":                "<p>We will pay" + strings.Repeat("<br>", 12) + "not</p>",
		"words far down by lines":       "<p>We will pay</p>" + strings.Repeat("<p>&nbsp;</p>", 12) + "<p>not</p>",
		"long letters that do not fold": "<p>" + strings.Repeat("𝐀", 60) + "not</p>",
		"long words over a link":        `<p><a href="https://a.example">` + strings.Repeat("x", 60) + `</a></p>`,
		"a link with only a title":      `<p><a title="https://a.example">a</a></p>`,
		"a written-out letter in one":   `<p><a href="https://a%62.example">a</a></p>`,
		"a link and a thousand":         `<p><a href="https://a.example">1</a>'000</p>`,
		"a link and a range":            `<p><a href="https://a.example">10</a>–20</p>`,
		"a link right after a link":     `<p><a href="https://a.example">1</a><a href="https://a.example">0</a></p>`,
		"more open tags than a letter":  strings.Repeat("<div>", 101) + "a" + strings.Repeat("</div>", 101),
		"a carriage return by number":   "<p>a&#13;b</p>",
		"a form feed":                   "<p>100&#12;200</p>",
		"a zero":                        "<p>a\x00b</p>",
	} {
		if text, complete := FromHTML(body); complete {
			t.Errorf("%s: stands for the mail: %q", name, text)
		}
	}
}

// The text of a mail that is not complete still says which mail it is.
func TestFromHTML_AnotherMailCanBeRecognised(t *testing.T) {
	t.Parallel()
	body := `<!doctype html><html><head><title>x</title><style>p{color:red}</style></head><body><table><tr><td>Rent</td><td>500</td></tr><tr><td>Power</td></tr></table><p class="a">Bye</p></body></html>`
	if text, _ := FromHTML(body); text != "Rent 500\nPower\n\nBye" {
		t.Errorf("text = %q", text)
	}
}

func TestFromHTML_LargeMailsAreRead(t *testing.T) {
	t.Parallel()
	const n = 200_000
	// Each takes well under a second, but several under -race on a busy runner.
	// Work that grows with the square of these sizes takes minutes.
	const limit = 30 * time.Second
	for name, body := range map[string]string{
		"open tags":        strings.Repeat("<b>", n),
		"open lists":       strings.Repeat("<ul><li>x", n/4),
		"ends that differ": strings.Repeat("<div>", n) + strings.Repeat("</p>", n),
		"links":            strings.Repeat(`<a href="https://a.example">x</a> `, n/10),
		"breaks":           strings.Repeat("<br>", n) + "x",
		"one word":         strings.Repeat("x", n*5),
		"attributes":       "<p " + strings.Repeat("a=1 ", n) + ">x</p>",
	} {
		start := time.Now()
		text, _ := FromHTML(body)
		if took := time.Since(start); took > limit || len(text) > 4*len(body) {
			t.Errorf("%s: %v for %d bytes, text of %d", name, took, len(body), len(text))
		}
	}
}
