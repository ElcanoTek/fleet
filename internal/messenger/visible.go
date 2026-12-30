// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package messenger

import (
	"fmt"
	"strings"
	"unicode"
)

// Visible spells out the characters a reader could not see or that reorder the
// text around them, so what is approved is what is read. Line breaks and tabs
// stay, and so do joiners and the emoji mark where a script or an emoji is
// written with them.
func Visible(s string) string {
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r' && i+1 < len(runes) && runes[i+1] == '\n': // the line break follows
		case unseen(r) && !needed(runes, i):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unseen reports whether r normally draws nothing: controls, line and paragraph
// separators, and the characters Unicode calls default ignorable (formats,
// fillers, variation selectors), as classes from its own tables. The marks that
// go before a number and are drawn around it are formats too, but seen. The
// blank Braille pattern is in no such class.
func unseen(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) &&
		!unicode.Is(unicode.Prepended_Concatenation_Mark, r) || r == 0x2800
}

// joined are the scripts whose spelling uses the two joiners between letters.
var joined = []*unicode.RangeTable{
	unicode.Arabic, unicode.Syriac, unicode.Mongolian, unicode.Nko, unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi,
	unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Sinhala,
	unicode.Khmer, unicode.Myanmar, unicode.Tibetan,
}

// needed reports whether the unseen character at i is part of how the text
// around it is written.
func needed(runes []rune, i int) bool {
	at := func(j int) rune {
		if j < 0 || j >= len(runes) {
			return 0
		}
		return runes[j]
	}
	prev, next := at(i-1), at(i+1)
	switch runes[i] {
	case 0xfe0f: // draw as an emoji: after a symbol, or in a keycap such as 1️⃣
		return emoji(prev) || (next == 0x20e3 && strings.ContainsRune("0123456789#*", prev))
	case 0x200d:
		if prev == 0xfe0f {
			prev = at(i - 2)
		}
		if emoji(prev) && emoji(next) {
			return true
		}
	case 0x200c:
	default:
		return false
	}
	if unicode.Is(unicode.Mn, prev) && unicode.In(prev, joined[3:]...) {
		return true // after an Indic vowel killer it changes the letter, at the end of a word too
	}
	letter := func(r rune) bool { return unicode.In(r, joined...) && unicode.In(r, unicode.L, unicode.M) }
	return letter(prev) && letter(next)
}

// emoji reports whether r can be one: Go's tables have no such class, so it is
// any symbol outside ASCII, and the three emoji that are punctuation.
func emoji(r rune) bool {
	return r > 0x7f && r != 0x2800 && (unicode.In(r, unicode.So, unicode.Sm) || (r >= 0x1f3fb && r <= 0x1f3ff) || r == 0x203c || r == 0x2049 || r == 0x3030)
}
