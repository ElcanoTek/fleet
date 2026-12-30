// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package teamsapp

import (
	"strings"
	"unicode"
)

// Microsoft's renderer breaks a line of a text run only where the text itself
// allows it, and hides what is left over at the side of the card. A person would
// then approve something they cannot see all of. So literal offers a break in
// every long stretch, and says when it cannot.
//
// Lengths are counted in units of about half the width of a letter "m". A card
// on a phone is some 40 units wide.
const (
	// breakEvery is how much text may stand together before a break is offered.
	breakEvery = 20
	// maxTogether is how much may stand together where no break is possible:
	// 20 joined Arabic letters, more than the longest ordinary word.
	maxTogether = 40
)

// literal makes a line show every character it has:
//
//   - {{DATE(…)}} and {{TIME(…)}} are replaced even in a run (the public
//     renderer does it), so two braces, and ${ of the card templates, are kept
//     apart;
//   - spaces at the ends and next to each other collapse, so they become
//     no-break spaces, and a tab four of them;
//   - a long stretch without a space gets places to break. wraps is false when
//     some of it has none, and could run out of sight.
//
// What keeps characters apart is a zero-width space. One that is in the request
// is spelled out by messenger.Visible, so the two cannot be mistaken.
func literal(s string) (text string, wraps bool) {
	if s == "" {
		return string(nbsp), true // an empty block has no height
	}
	runes := []rune(strings.ReplaceAll(s, "\t", "    "))
	var b strings.Builder
	wraps = true
	stretch := 0 // the width since the last place to break
	for i := 0; i < len(runes); {
		end := i + 1
		for end < len(runes) && !mayBreak(runes[i:], end-i) {
			end++
		}
		width := widthOf(runes[i:end])
		prev := rune(' ')
		if i > 0 {
			prev = runes[i-1]
		}
		if runes[i] == ' ' && end == i+1 && prev != ' ' && end < len(runes) {
			b.WriteRune(' ')
			stretch, i = 0, end
			continue
		}
		if stretch+width > breakEvery && stretch > 0 || runes[i] == '{' && (prev == '{' || prev == '$') {
			b.WriteRune(zwsp)
			stretch = 0
		}
		if runes[i] == ' ' {
			b.WriteRune(nbsp)
			i++
			width = 1
		}
		b.WriteString(string(runes[i:end]))
		if width > maxTogether {
			wraps = false
		}
		stretch, i = stretch+width, end
	}
	return b.String(), wraps
}

// mayBreak reports whether a line may break before runes[i] (i > 0) without
// changing how the text is written. runes begins where a line may break, so
// looking back stays short in a long text. What is drawn together stays together: a
// character and its marks, an emoji sequence, a conjunct, a Korean syllable, and
// the letters of a script that joins them.
func mayBreak(runes []rune, i int) bool {
	prev, r := runes[i-1], runes[i]
	switch {
	case unicode.In(r, unicode.M, unicode.Cf) || unicode.Is(unicode.Cf, prev): // marks, joiners, tags
		return false
	case skinTone(r): // it colours the emoji before it
		return false
	case regionalIndicator(prev) && regionalIndicator(r): // a flag is two of them
		n := 0
		for k := i - 1; k >= 0 && regionalIndicator(runes[k]); k-- {
			n++
		}
		return n%2 == 0
	case strings.ContainsRune(viramas, prev) && unicode.IsLetter(r):
		return false
	case prev >= 0x1100 && prev <= 0x11FF && r >= 0x1100 && r <= 0x11FF: // Korean in single letters
		return r < 0x1160 && prev >= 0x1160 // a new syllable
	}
	return !joins(prev, runes[:i]) || !joins(r, nil)
}

func skinTone(r rune) bool { return r >= 0x1F3FB && r <= 0x1F3FF }

func regionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// viramas join the consonant before them to the one after.
const viramas = "\u094d\u09cd\u0a4d\u0acd\u0b4d\u0bcd\u0c4d\u0ccd\u0d4d\u0dca\u0f84\u1039\u17d2\u1a60\u1b44\u1baa"

// joins reports whether r is a letter that joins its neighbour. before is what
// precedes the next letter, r last: marks on a joined letter do not part it
// from the next.
func joins(r rune, before []rune) bool {
	for len(before) > 1 && unicode.In(r, unicode.M) {
		before = before[:len(before)-1]
		r = before[len(before)-1]
	}
	switch {
	case r == 0x0640: // the Arabic stretching line, which no one script owns
		return true
	case r >= 0xFB50 && r <= 0xFEFF: // Arabic letters in a fixed shape
		return false
	}
	return unicode.IsLetter(r) && unicode.In(r, unicode.Arabic, unicode.Syriac, unicode.Nko, unicode.Mandaic, unicode.Mongolian,
		unicode.Phags_Pa, unicode.Manichaean, unicode.Psalter_Pahlavi, unicode.Hanifi_Rohingya, unicode.Sogdian, unicode.Adlam, unicode.Chorasmian)
}

// widthOf is how wide what stands together may be drawn. It is generous: a
// break offered too early costs nothing.
func widthOf(together []rune) int {
	sum, marks := 0, 0
	for _, r := range together {
		w := runeWidth(r)
		if w == 0 || !unicode.Is(unicode.M, r) {
			marks = 0
		} else if marks++; marks > 2 {
			w = 3 // more than a letter takes: each is drawn on a circle of its own
		}
		sum += w
	}
	return sum
}

func runeWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Cf, r) || unicode.In(r, unicode.Mn, unicode.Me) && unicode.Is(unicode.Inherited, r) || skinTone(r):
		return 0
	case unicode.Is(unicode.M, r):
		return 1
	case r < 0x0590 && unicode.In(r, unicode.Lu, unicode.Lt) || r == 'm' || r == '@' || r == '%' ||
		r >= 0x01C4 && r <= 0x01CC || r >= 0x01F1 && r <= 0x01F3 || r >= 0x0460 && r <= 0x0482: // wide letters, and two in one
		return 2
	case r < 0x0590 || unicode.In(r, unicode.Thai, unicode.Lao) || r >= 0x1E00 && r <= 0x1FFF:
		return 1
	case joins(r, nil):
		return 2
	case r >= 0xFDF0 && r <= 0xFDFF || r >= 0x10000 && !unicode.Is(unicode.So, r): // whole phrases, and scripts with very wide signs
		return breakEvery
	case unicode.IsLetter(r) || unicode.IsDigit(r):
		return 2
	}
	return 4 // symbols, dashes, emoji
}
