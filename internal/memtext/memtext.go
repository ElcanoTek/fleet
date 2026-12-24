// Package memtext compares short remembered facts as text: whether two are
// rewordings of one another, or about the same thing. It is lexical and needs
// no model. The post-turn extractor (internal/httpapi) uses it so that a fact
// is not asked about twice, and the operator's memory report (internal/store)
// to find what several people have saved.
package memtext

import (
	"maps"
	"strings"
	"unicode"
)

const (
	// overlapThreshold is the share of their distinct words two facts must
	// have in common to count as the same one (Same).
	overlapThreshold = 0.75
	// topicThreshold is the share of non-numeric, non-negation topic words
	// two facts must share to be about the same thing (SameTopic).
	topicThreshold = 0.5
	// ruleThreshold is SameTopic's share for SameRule: looser than
	// overlapThreshold, since people word the same rule their own way, and
	// above one half, where "short answers" would meet "long answers".
	ruleThreshold = 0.6
)

// Normalize is the case/whitespace-insensitive key used to dedup a fact
// against existing memories + pending proposals.
func Normalize(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Fact is a fact reduced to what Same and SameTopic compare.
type Fact struct {
	Words map[string]bool
	// Exact holds the words that change what a fact says all by themselves:
	// those with a digit, and negations.
	Exact map[string]bool
}

// fillerWords say nothing about which fact a sentence states. English
// only: in another language they simply count as words, which makes the match
// stricter, never looser.
var fillerWords = wordSet("a an the and or of to in on at for from by with as is are was were be been it its that this their his her they user users")

var negations = wordSet("no not never without don doesn isn aren won cannot dont doesnt nicht kein keine non pas nunca")

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// Split breaks a fact into its distinct words. A Han, kana or Thai
// character is a word of its own: those scripts put no spaces between words.
func Split(s string) Fact {
	f := Fact{Words: map[string]bool{}, Exact: map[string]bool{}}
	var word strings.Builder
	flush := func() {
		w := word.String()
		word.Reset()
		if w == "" || fillerWords[w] {
			return
		}
		f.Words[w] = true
		if negations[w] || strings.ContainsFunc(w, unicode.IsDigit) {
			f.Exact[w] = true
		}
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai):
			flush()
			word.WriteRune(r)
			flush()
		case unicode.IsLetter(r), unicode.IsMark(r), unicode.IsDigit(r):
			word.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return f
}

// Same reports whether two facts are rewordings of one another: they share
// at least overlapThreshold of their distinct words, and agree on every
// number and negation. It is a backstop behind the extractor's own lists and
// catches reordered or lightly edited sentences, not paraphrases.
func Same(a, b Fact) bool {
	if len(a.Words) == 0 || len(b.Words) == 0 || len(a.Exact) != len(b.Exact) {
		return false
	}
	for w := range a.Exact {
		if !b.Exact[w] {
			return false
		}
	}
	shared := 0
	for w := range a.Words {
		if b.Words[w] {
			shared++
		}
	}
	return float64(shared) >= overlapThreshold*float64(len(a.Words)+len(b.Words)-shared)
}

// SameTopic reports whether two facts talk about the same topic even if
// their numbers or negations disagree (e.g. "prefers reports before 9am" vs
// "prefers reports before 10am", or "never send alerts" vs "send alerts").
// Auto-save uses this so potential corrections stay on the proposal path
// instead of creating conflicting standing preferences.
func SameTopic(a, b Fact) bool { return topicShare(a, b) >= topicThreshold }

// SameRule reports whether two people's facts are likely the same rule in
// different words: about the same thing, agreeing on every number, and both or
// neither negated ("never send alerts" is not "send alerts"). It still judges
// words, not meaning: a person reads what it grouped before acting on it.
func SameRule(a, b Fact) bool {
	numbers := func(f Fact) (n map[string]bool, negated bool) {
		n = map[string]bool{}
		for w := range f.Exact {
			if negations[w] {
				negated = true
			} else {
				n[w] = true
			}
		}
		return n, negated
	}
	an, aNot := numbers(a)
	bn, bNot := numbers(b)
	return aNot == bNot && maps.Equal(an, bn) && topicShare(a, b) >= ruleThreshold
}

// topicShare is the share of their words, numbers and negations aside, that
// two facts have in common.
func topicShare(a, b Fact) float64 {
	var aCount, bCount, shared int
	for w := range a.Words {
		if a.Exact[w] {
			continue
		}
		aCount++
		if b.Words[w] && !b.Exact[w] {
			shared++
		}
	}
	for w := range b.Words {
		if b.Exact[w] {
			continue
		}
		bCount++
	}
	if aCount == 0 || bCount == 0 {
		return 0
	}
	return float64(shared) / float64(aCount+bCount-shared)
}
