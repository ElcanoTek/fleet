// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package teamsapp

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/ElcanoTek/fleet/internal/messenger"
)

const (
	// maxUnits is fleet's own bound on a whole message. Teams takes about
	// 100 KB counted in UTF-16 and says to stay within 80 KB; this is 60 KB.
	maxUnits = 30_000
	// breakEvery is how long a piece without a space may get before Teams may
	// break the line inside it.
	breakEvery = 20
	nbsp       = '\u00a0'
	zwsp       = '\u200b'
)

type outgoing struct {
	Type string `json:"type"`
	// Summary is what a notification shows; it carries no request content.
	Summary     string       `json:"summary,omitempty"`
	TextFormat  string       `json:"textFormat,omitempty"`
	Text        string       `json:"text,omitempty"`
	Attachments []attachment `json:"attachments,omitempty"`
}

type attachment struct {
	ContentType string `json:"contentType"`
	Content     card   `json:"content"`
}

type card struct {
	Type         string     `json:"type"`
	Schema       string     `json:"$schema"`
	Version      string     `json:"version"`
	Language     string     `json:"lang,omitempty"`
	RTL          bool       `json:"rtl"`
	FallbackText string     `json:"fallbackText,omitempty"`
	Body         []element  `json:"body"`
	Teams        teamsWidth `json:"msteams"`
}

type teamsWidth struct {
	Width string `json:"width"`
}

// element is a RichTextBlock, a Container or an ActionSet.
type element struct {
	Type    string    `json:"type"`
	Spacing string    `json:"spacing,omitempty"`
	RTL     *bool     `json:"rtl,omitempty"`
	Inlines []textRun `json:"inlines,omitempty"`
	Items   []element `json:"items,omitempty"`
	Actions []button  `json:"actions,omitempty"`
}

type textRun struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Weight string `json:"weight,omitempty"`
	Size   string `json:"size,omitempty"`
	Subtle bool   `json:"isSubtle,omitempty"`
}

type button struct {
	Type  string      `json:"type"`
	Title string      `json:"title"`
	Style string      `json:"style,omitempty"`
	URL   string      `json:"url,omitempty"`
	Verb  string      `json:"verb,omitempty"`
	Data  *buttonData `json:"data,omitempty"`
}

// buttonData comes back in a press, as it is.
type buttonData struct {
	ID       string `json:"id"`
	Language string `json:"lang"`
}

// line is one line of text. Every text on a card is a RichTextBlock with one
// run, because Teams reads Markdown and <at> mentions in a TextBlock and in a
// FactSet, and in a run it does not. One line is one block, so nothing depends
// on how an app draws a line break.
func line(s, spacing string, style textRun) element {
	style.Type, style.Text = "TextRun", literal(s)
	return element{Type: "RichTextBlock", Spacing: spacing, Inlines: []textRun{style}}
}

// literal makes a line show every character it has:
//
//   - {{DATE(…)}} and {{TIME(…)}} are replaced even in a run (the public
//     renderer does it), so two braces, and ${ of the card templates, are kept
//     apart;
//   - spaces at the ends and next to each other collapse, so they become
//     no-break spaces, and a tab four of them;
//   - a long piece without a space may run out of sight, so the line may break
//     inside it.
//
// What keeps characters apart is a zero-width space. One that is in the request
// is spelled out by messenger.Visible, so the two cannot be mistaken.
func literal(s string) string {
	if s == "" {
		return string(nbsp) // an empty block has no height
	}
	runes := []rune(strings.ReplaceAll(s, "\t", "    "))
	var b strings.Builder
	piece := 0
	for i, r := range runes {
		prev := rune(' ')
		if i > 0 {
			prev = runes[i-1]
		}
		if r == ' ' {
			piece = 0
			if prev == ' ' || i == len(runes)-1 {
				r = nbsp
			}
			b.WriteRune(r)
			continue
		}
		piece++
		if r == '{' && (prev == '{' || prev == '$') {
			b.WriteRune(zwsp)
		} else if piece > breakEvery && breakable(prev) && breakable(r) && !unicode.Is(unicode.M, r) {
			b.WriteRune(zwsp)
			piece = 1
		}
		b.WriteRune(r)
	}
	return b.String()
}

// breakable reports whether a line may break next to r without changing how the
// text is written: Latin, Greek, Cyrillic and Armenian. Other scripts join
// their letters, or break by themselves.
func breakable(r rune) bool { return r < 0x0590 && !unicode.Is(unicode.Cf, r) }

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// rightToLeft reports the direction of the first letter that has one; known is
// false when there is none.
func rightToLeft(s string) (rtl, known bool) {
	for _, r := range s {
		if unicode.In(r, unicode.Hebrew, unicode.Arabic, unicode.Syriac, unicode.Thaana, unicode.Nko) && unicode.IsLetter(r) {
			return true, true
		}
		if unicode.IsLetter(r) {
			return false, true
		}
	}
	return false, false
}

// value draws a field's value in its own direction, whatever the language of
// the card around it.
func value(s string) element {
	s = messenger.Visible(s)
	if strings.TrimSpace(s) == "" {
		s = "—"
	}
	box := element{Type: "Container", Spacing: "None"}
	if rtl, known := rightToLeft(s); known {
		box.RTL = &rtl
	}
	for l := range strings.SplitSeq(strings.TrimRight(s, "\n"), "\n") {
		box.Items = append(box.Items, line(l, "None", textRun{}))
	}
	return box
}

// render draws m: what became of it, the title, the fields, fleet's notes and
// the buttons. Bold text is fleet's own; no value can be bold.
func render(m messenger.Message) card {
	notice := messenger.Visible(oneLine(m.Notice))
	c := card{
		Type: "AdaptiveCard", Schema: "http://adaptivecards.io/schemas/adaptive-card.json",
		// 1.4 has Action.Execute and 1.5 has rtl; Teams documents 1.6 for bots.
		Version: "1.5", Language: m.Language, RTL: m.Language == "ar" || m.Language == "he",
		FallbackText: notice, Teams: teamsWidth{Width: "Full"},
	}
	add := func(s, spacing string, style textRun) {
		c.Body = append(c.Body, line(messenger.Visible(oneLine(s)), spacing, style))
	}
	if m.Outcome != "" {
		add(m.Outcome, "", textRun{Weight: "Bolder"})
	}
	add(m.Title, "", textRun{Weight: "Bolder", Size: "Medium"})
	for _, f := range m.Fields {
		add(f.Label, "Medium", textRun{Weight: "Bolder", Size: "Small"})
		c.Body = append(c.Body, value(f.Value))
	}
	for _, n := range m.Notes {
		add(n, "Medium", textRun{Size: "Small", Subtle: true})
	}
	if len(m.Buttons) == 0 {
		return c
	}
	set := element{Type: "ActionSet", Spacing: "Medium"}
	for _, b := range m.Buttons {
		out := button{Type: "Action.Execute", Title: b.Label, Verb: verbPrefix + string(b.Action), Data: &buttonData{ID: m.ID, Language: m.Language}}
		switch b.Action {
		case messenger.Approve:
			out.Style = "positive"
		case messenger.Reject:
			out.Style = "destructive"
		case messenger.Open:
			out = button{Type: "Action.OpenUrl", Title: b.Label, URL: b.URL}
		}
		set.Actions = append(set.Actions, out)
	}
	c.Body = append(c.Body, set)
	return c
}

// cardActivity is the message as it is sent.
func cardActivity(m messenger.Message) outgoing {
	notice := m.Notice
	if m.Outcome != "" {
		notice = m.Outcome
	}
	return outgoing{
		Type: "message", Summary: messenger.Visible(oneLine(notice)),
		Attachments: []attachment{{ContentType: "application/vnd.microsoft.card.adaptive", Content: render(m)}},
	}
}

// textActivity is a plain answer to a message.
func textActivity(s string) outgoing {
	return outgoing{Type: "message", TextFormat: "plain", Text: messenger.Visible(s)}
}

// Fits implements messenger.Channel. Teams wraps and cuts nothing, so size is
// all there is to it.
func (a *App) Fits(m messenger.Message) bool {
	raw, err := json.Marshal(cardActivity(m))
	return err == nil && len(utf16.Encode([]rune(string(raw)))) <= maxUnits
}
