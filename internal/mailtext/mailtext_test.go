// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import (
	"strings"
	"testing"
)

var english = Words{Hidden: "hidden", Struck: "struck out"}

const ordinary = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><title>x</title></head>
<body bgcolor="#f4f4f4" style="margin:0;padding:0"><!-- note -->
<table role="presentation" width="600" align="center" cellpadding="0" cellspacing="0" style="background-color:#ffffff; font-family:Arial, 'Helvetica Neue', sans-serif">
<tr><td height="4"></td></tr>
<tr><td bgcolor="#1a2b3c" style="padding:12px 24px;color:#fff"><h1 style="font-size:24px;margin:0">Q4 plan</h1></td></tr>
<tr><td style="padding: 24px; font-size: 14px; line-height: 1.5; color: rgb(51, 51, 51)">
<p style="margin:0 0 16px 0">Hello <b>Ann</b>,<br>see <a href="https://real.example/a" style="color:#0b5fff;text-decoration:underline">https://bank.example</a>.</p>
<ol><li>One</li><li>Two</li></ol><ul><li>Three</li></ul>
<p>Was <s>500</s> 300, 10<sup>6</sup></p>
<img src="https://img.example/x.png" alt="Chart" width="300" style="display:block">
<table border="1"><tr><td>A</td><td>B</td></tr></table>
</td></tr></table></body></html>`

func TestAnOrdinaryMailIsShownWhole(t *testing.T) {
	t.Parallel()
	text, complete := FromHTML(ordinary, english)
	if !complete {
		t.Errorf("an ordinary mail was called incomplete:\n%s", text)
	}
	for _, want := range []string{"Q4 plan", "Hello Ann,\nsee https://bank.example (https://real.example/a).", "1. One\n2. Two", "- Three",
		"Was [struck out: 500] 300, 10^6", "[Chart https://img.example/x.png]", "A  B"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "note") || strings.Contains(text, "hidden") {
		t.Errorf("a comment, or a mark nothing asked for, is in the text:\n%s", text)
	}
}

// Everything here would let a reader of the mail see something the text does
// not say, or the other way round. says is what the text has in its place.
func TestWhatTheTextCannotStandForIsIncomplete(t *testing.T) {
	t.Parallel()
	hiddenNot := "We will [hidden: not] pay"
	for name, tc := range map[string]struct{ body, says string }{
		"display none":            {`<p>We will <span style="display:none">not </span>pay the invoice.</p>`, hiddenNot},
		"display none, important": {`<p>We will <span style="display: none !important">not </span>pay</p>`, hiddenNot},
		"visibility":              {`<p>We will <span style="visibility:hidden">not</span> pay</p>`, hiddenNot},
		"hidden attribute":        {`<p>We will <span hidden>not</span> pay</p>`, hiddenNot},
		"opacity":                 {`<p>We will <span style="opacity:0.01">not</span> pay</p>`, hiddenNot},
		"mso-hide":                {`<p>We will <span style="mso-hide:all">not</span> pay</p>`, hiddenNot},
		"no size":                 {`<p>We will <span style="font-size:0">not</span> pay</p>`, hiddenNot},
		"tiny size":               {`<p>We will <span style="font-size:1px">not</span> pay</p>`, hiddenNot},
		"tiny size in steps":      {`<p>We will <span style="font-size:60%"><span style="font-size:.7em">x</span><span style="font-size:0.7em">not</span></span> pay</p>`, "[hidden: not]"},
		"no line height":          {`<p>We will <span style="line-height:0">not</span> pay</p>`, hiddenNot},
		"lines over each other":   {`<div style="font-size:60px;line-height:10px">We will</div>`, "[hidden: We will]"},
		"under what comes next":   {`<div style="height:20px"><br><br>not</div><img src="https://x.example/white.png">`, "not"},
		"a cell made a box":       {`<table><tr><td style="display:block;height:20px"><br><br>not</td></tr></table>`, "not"},
		"a font of symbols":       {`<p style="font-family:Wingdings, Arial">not</p>`, "not"},
		"font face of symbols":    {`<font face="Webdings">not</font>`, "not"},
		"zoomed out":              {`<meta name="viewport" content="initial-scale=0.01"><p>a</p>`, "a"},
		"no height":               {`<div style="height:0;overflow:hidden">not</div>`, "[hidden: not]"},
		"height attribute":        {`<table><tr><td height="1">not</td></tr></table>`, "not"},
		"off screen":              {`<p>We will <span style="position:absolute;left:-9999px">not</span> pay</p>`, hiddenNot},
		"off screen by indent":    {`<p>We will <span style="text-indent:-9999px">not</span> pay</p>`, hiddenNot},
		"off screen by margin":    {`<p style="margin-left:-5000px">not</p>`, "[hidden: not]"},
		"pushed out in steps":     {strings.Repeat(`<div style="margin-left:100px">`, 7) + "not", "[hidden: not]"},
		"white on white":          {`<p>We will <span style="color:#ffffff">not</span> pay</p>`, hiddenNot},
		"nearly white on white":   {`<p>We will <font color="#fdfdfd">not</font> pay</p>`, hiddenNot},
		"black on black":          {`<p>We will <span style="background-color:#000">not</span> pay</p>`, hiddenNot},
		"same colour, inherited":  {`<div style="color:#336699"><table><tr><td bgcolor="336699">not</td></tr></table></div>`, "[hidden: not]"},
		"link on its own colour":  {`<div style="background:#0000ee;color:#fff">see <a href="https://x.example">not</a></div>`, "[hidden: not]"},
		"page background dropped": {`<body bgcolor="#000000"><p style="color:#ffffff">not</p></body>`, "[hidden: not]"},
		"colour a table drops":    {`<div style="background-color:#000;color:#fff"><table><tr><td>not</td></tr></table></div>`, "[hidden: not]"},
		"a style sheet":           {`<style>.x{display:none}</style><p>We will <span class="x">not</span> pay</p>`, "We will not pay"},
		"any style sheet":         {`<style>p{color:red}</style><p>a</p>`, "a"},
		"a linked style sheet":    {`<link rel="stylesheet" href="https://x.example"><p>a</p>`, "a"},
		"bdo":                     {`<p>Pay <bdo dir="rtl">001</bdo></p>`, "Pay 001"},
		"dir":                     {`<p dir="rtl">Pay 001</p>`, "Pay 001"},
		"direction":               {`<p style="direction:rtl;unicode-bidi:bidi-override">Pay 001</p>`, "Pay 001"},
		"srcset":                  {`<img src="https://a.example/1.png" srcset="https://b.example/2.png 2x" alt="a">`, "[a https://a.example/1.png]"},
		"picture source":          {`<picture><source srcset="https://b.example/2.png"><img src="https://a.example/1.png"></picture>`, "[https://a.example/1.png]"},
		"a picture in the mail":   {`<img src="data:image/png;base64,AAAA" alt="a">`, "[a data:…]"},
		"background attribute":    {`<table background="https://b.example/2.png"><tr><td>a</td></tr></table>`, "a"},
		"url in a style":          {`<div style="background:url(https://b.example/2.png)">a</div>`, "a"},
		"background image":        {`<div style="background-image:url('https://b.example/2.png')">a</div>`, "a"},
		"generated content":       {`<ul style="list-style-type:'not '"><li>a</li></ul>`, "- a"},
		"VML":                     {`<v:rect href="https://b.example"><v:fill src="https://b.example/2.png"/>a</v:rect>`, "a"},
		"Outlook only":            {`<p>a</p><!--[if mso]><p>not</p><![endif]-->`, "a"},
		"all but Outlook":         {`<p>a</p><![if !mso]><p>b</p><![endif]>`, "b"},
		"empty condition":         {`<!--[if mso]><table><tr><td><![endif]--><p>a</p>`, "a"},
		"script":                  {`<p>a</p><script>x()</script>`, "a"},
		"form":                    {`<form action="https://x.example"><input value="b"></form>`, ""},
		"iframe":                  {`<iframe src="https://x.example"></iframe>`, ""},
		"svg":                     {`<svg><text>Pay here</text></svg>`, "Pay here"},
		"noscript":                {`<noscript>b</noscript>`, ""},
		"refresh":                 {`<meta http-equiv="refresh" content="0;url=https://x.example">`, ""},
		"another charset":         {`<meta charset="utf-7"><p>a</p>`, "a"},
		"floated order":           {`<table align="right"><tr><td>pay</td></tr></table>not`, "pay"},
		"head after rows":         {`<table><tbody><tr><td>pay</td></tr></tbody><thead><tr><td>not</td></tr></thead></table>`, "pay"},
		"changed case":            {`<p style="text-transform:uppercase">a</p>`, "a"},
		"an escaped property":     {`<p style="d\69splay:none">a</p>`, "a"},
		"a comment in a value":    {`<p style="color:/**/red">a</p>`, "a"},
		"a space that is not one": {"<p style=\"color:\u00a0red\">a</p>", "a"},
		"a colour nobody knows":   {`<p style="color:canvas">a</p>`, "a"},
		"unclosed quote":          {`<p style="font-family:'a;color:red">a</p>`, "a"},
		"wider than any screen":   {`<table width="9999"><tr><td>a</td></tr></table>`, "a"},
	} {
		text, complete := FromHTML(tc.body, english)
		if complete {
			t.Errorf("%s: complete: %q", name, text)
		}
		if !strings.Contains(text, tc.says) {
			t.Errorf("%s: %q does not say %q", name, text, tc.says)
		}
	}
}

// The rule itself: what is not on a list counts, whatever it is.
func TestAnythingUnknownIsIncomplete(t *testing.T) {
	t.Parallel()
	if _, complete := FromHTML(`<p style="color:red" class="x">a</p>`, english); !complete {
		t.Fatal("the same mail without anything unknown is incomplete")
	}
	for name, body := range map[string]string{
		"tag":                  `<p>a</p><blink>b</blink>`,
		"made-up tag":          `<x-anything>a</x-anything>`,
		"attribute":            `<p data-x="1">a</p>`,
		"attribute of another": `<p src="https://x.example">a</p>`,
		"attribute value":      `<p align="somewhere">a</p>`,
		"property":             `<p style="zoom:1">a</p>`,
		"property value":       `<p style="font-weight:heavy">a</p>`,
		"important":            `<p style="color:red !important">a</p>`,
		"not a declaration":    `<p style="color">a</p>`,
	} {
		if text, complete := FromHTML(body, english); complete {
			t.Errorf("%s: complete: %q", name, text)
		}
	}
}

func TestHasMarkup(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		"a <b>c</b>": true, "x<br/>": true, "</p>": true, "Ann <ann@x.example> and <https://x.example|x>": false, "1 < 2 > 0": false, "": false,
	} {
		if got := HasMarkup(s); got != want {
			t.Errorf("HasMarkup(%q) = %v", s, got)
		}
	}
}
