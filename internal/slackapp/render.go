// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package slackapp

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/messenger"
)

// Slack's documented Block Kit limits, and one fleet sets itself.
const (
	maxBlocks      = 50
	maxHeader      = 150
	maxSection     = 3000
	maxButtonLabel = 75
	maxPairs       = 5   // a section takes 10 fields: five label/value pairs
	shortValue     = 150 // longer values, and any with a line break, get a row of their own
	maxLabel       = 200
	// maxBlocksText is fleet's own bound on the blocks as sent. Slack
	// documents no total, but refuses large messages with msg_blocks_too_long,
	// reported from around 13,000 characters.
	maxBlocksText = 12000
)

type textObject struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Emoji *bool  `json:"emoji,omitempty"`
	// Verbatim stops Slack from turning bare URLs, #names and @names in a
	// mrkdwn text into links and mentions.
	Verbatim bool `json:"verbatim,omitempty"`
}

type block struct {
	Type     string       `json:"type"`
	BlockID  string       `json:"block_id,omitempty"`
	Text     *textObject  `json:"text,omitempty"`
	Fields   []textObject `json:"fields,omitempty"`
	Expand   bool         `json:"expand,omitempty"`
	Elements []any        `json:"elements,omitempty"`
}

type button struct {
	Type     string      `json:"type"`
	ActionID string      `json:"action_id"`
	Text     *textObject `json:"text"`
	Value    string      `json:"value,omitempty"`
	URL      string      `json:"url,omitempty"`
	Style    string      `json:"style,omitempty"`
}

// escape replaces the three characters Slack reads as markup in any text, so
// a value can never open a <link>, a <@mention> or a <!broadcast>.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace

// visible spells out the characters a reader could not see or that reorder the
// text around them (controls, bidirectional controls, zero-width and tag
// characters), so what is approved is what is read. Line breaks and tabs stay.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r':
		case r < 32 || (r >= 0x7f && r <= 0x9f) || unicode.Is(unicode.Bidi_Control, r) ||
			r == 0x200b || r == 0x2060 || r == 0xfeff || r == 0x00ad || r == 0x2028 || r == 0x2029 ||
			(r >= 0xe0000 && r <= 0xe007f):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// plain is a text object Slack reads no formatting in.
func plain(s string) *textObject {
	off := false
	return &textObject{Type: "plain_text", Text: s, Emoji: &off}
}

// bold is a label in fleet's hand: the only bold text in the message, which no
// value (always plain) can imitate.
func bold(s string) *textObject {
	return &textObject{Type: "mrkdwn", Text: "*" + strings.ReplaceAll(escape(clip(visible(oneLine(s)), maxLabel)), "*", "∗") + "*", Verbatim: true}
}

// chunks escapes s and cuts it into pieces of at most max characters, at a
// line break when one is near and never inside an escape.
func chunks(s string, limit int) []string {
	var out []string
	var cur strings.Builder
	n, lastBreak, lastBreakRunes := 0, -1, 0
	for _, r := range s {
		piece := escape(string(r))
		w := utf8.RuneCountInString(piece)
		if n+w > limit {
			if lastBreak > 0 && lastBreakRunes > limit/2 {
				text := cur.String()
				out = append(out, text[:lastBreak])
				cur.Reset()
				cur.WriteString(text[lastBreak:])
				n -= lastBreakRunes
			} else {
				out = append(out, cur.String())
				cur.Reset()
				n = 0
			}
			lastBreak, lastBreakRunes = -1, 0
		}
		cur.WriteString(piece)
		n += w
		if r == '\n' {
			lastBreak, lastBreakRunes = cur.Len(), n
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// render draws m as blocks: what became of it, the title, the fields, fleet's
// notes and the buttons.
func render(m messenger.Message) []block {
	var out []block
	if m.Outcome != "" {
		out = append(out, block{Type: "section", Text: bold(m.Outcome)})
	}
	// A header is plain text and is not cut by "See more".
	out = append(out, block{Type: "header", Text: plain(clip(escape(visible(oneLine(m.Title))), maxHeader))})

	var pairs []textObject
	flush := func() {
		if len(pairs) > 0 {
			out = append(out, block{Type: "section", Fields: pairs})
			pairs = nil
		}
	}
	for _, f := range m.Fields {
		value := visible(f.Value)
		if strings.TrimSpace(value) == "" {
			value = "—"
		}
		if utf8.RuneCountInString(value) <= shortValue && !strings.Contains(value, "\n") {
			pairs = append(pairs, *bold(f.Label), *plain(escape(value)))
			if len(pairs) == 2*maxPairs {
				flush()
			}
			continue
		}
		flush()
		out = append(out, block{Type: "section", Text: bold(f.Label)})
		for _, c := range chunks(value, maxSection) {
			if strings.TrimSpace(c) == "" {
				continue // Slack refuses a text of only blank lines
			}
			// expand: the whole value at once, not behind "See more".
			out = append(out, block{Type: "section", Text: plain(c), Expand: true})
		}
	}
	flush()
	for _, n := range m.Notes {
		out = append(out, block{Type: "context", Elements: []any{plain(escape(visible(oneLine(n))))}})
	}
	if len(m.Buttons) > 0 {
		b := block{Type: "actions", BlockID: "fleet_" + randomHex()}
		for _, x := range m.Buttons {
			el := button{Type: "button", ActionID: actionPrefix + string(x.Action), Text: plain(clip(escape(x.Label), maxButtonLabel)), Value: m.ID, URL: x.URL}
			switch x.Action {
			case messenger.Approve:
				el.Style = "primary"
			case messenger.Reject:
				el.Style = "danger"
			case messenger.Open:
			}
			b.Elements = append(b.Elements, el)
		}
		out = append(out, b)
	}
	return out
}

// Fits implements messenger.Channel: whether Slack will take m and show all of
// it, title included.
func (a *App) Fits(m messenger.Message) bool {
	if utf8.RuneCountInString(escape(visible(oneLine(m.Title)))) > maxHeader {
		return false
	}
	for _, f := range m.Fields {
		if utf8.RuneCountInString(visible(oneLine(f.Label))) > maxLabel {
			return false
		}
	}
	blocks := render(m)
	if len(blocks) > maxBlocks {
		return false
	}
	raw, err := encodeJSON(blocks)
	return err == nil && utf8.RuneCount(raw) <= maxBlocksText
}

func randomHex() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
