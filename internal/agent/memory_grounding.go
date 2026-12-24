package agent

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The mechanical half of the memory auto-indexer's "only what the user said"
// rule (docs/MEMORY.md). The extraction prompt asks for it; these checks hold
// whatever the model answers. They apply to the extractor's facts only: a
// memory the user types, or asks the assistant to remember, may hold anything.

const (
	minEvidenceRunes = 10
	minEvidenceWords = 2
	// minEvidenceUnspaced is the floor for scripts written without spaces,
	// where a whole sentence is one "word" of a few characters.
	minEvidenceUnspaced = 4
	// maxFactDigitRun is the longest run of digits a proposed fact may hold: a
	// year or a limit fits, a record number does not.
	maxFactDigitRun = 4
)

var (
	uuidPattern      = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	hexTokenPattern  = regexp.MustCompile(`(?i)^[0-9a-f]{8,}$`)
	quoteFolder      = strings.NewReplacer("“", `"`, "”", `"`, "„", `"`, "«", `"`, "»", `"`, "‘", "'", "’", "'")
	evidenceTrimming = "\"'`.…,;:!? "
)

// factGrounded reports whether an extracted fact may be proposed: its evidence
// is a real quote of the user's message, every token with a digit in it was
// written by the user, and it carries no record identifier.
//
// It proves the user wrote the quoted words, not that the fact follows from
// them, and it cannot tell pasted text from typed text. The user's Save is
// still what decides.
func factGrounded(content, evidence, message string) bool {
	return evidenceInMessage(evidence, message) &&
		!hasIdentifier(content) &&
		digitTokensIn(content, message)
}

// normalizeForQuote folds the differences a verbatim copy may still have:
// case, runs of whitespace, and typographic quotes.
func normalizeForQuote(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(quoteFolder.Replace(s)), " "))
}

func evidenceInMessage(evidence, message string) bool {
	quote := strings.Trim(normalizeForQuote(evidence), evidenceTrimming)
	return substantialQuote(quote) && strings.Contains(normalizeForQuote(message), quote)
}

// substantialQuote refuses evidence too short to state anything ("yes", "ok").
func substantialQuote(quote string) bool {
	if utf8.RuneCountInString(quote) >= minEvidenceRunes || len(alnumTokens(quote)) >= minEvidenceWords {
		return true
	}
	unspaced := 0
	for _, r := range quote {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai) {
			unspaced++
		}
	}
	return unspaced >= minEvidenceUnspaced
}

// alnumTokens splits s, lower-cased, into its runs of letters, marks and digits.
func alnumTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r)
	})
}

// digitTokensIn reports whether every token of content with a digit in it is
// also a token of message.
func digitTokensIn(content, message string) bool {
	var said map[string]bool
	for _, tok := range alnumTokens(content) {
		if !strings.ContainsFunc(tok, unicode.IsDigit) {
			continue
		}
		if said == nil {
			said = map[string]bool{}
			for _, t := range alnumTokens(message) {
				said[t] = true
			}
		}
		if !said[tok] {
			return false
		}
	}
	return true
}

// hasIdentifier reports whether s carries what reads as a record identifier: a
// UUID, a hexadecimal string of eight or more characters with a digit in it,
// or five or more digits in a row.
func hasIdentifier(s string) bool {
	if uuidPattern.MatchString(s) {
		return true
	}
	for _, tok := range alnumTokens(s) {
		run := 0
		digits := false
		for _, r := range tok {
			if !unicode.IsDigit(r) {
				run = 0
				continue
			}
			digits = true
			if run++; run > maxFactDigitRun {
				return true
			}
		}
		if digits && hexTokenPattern.MatchString(tok) {
			return true
		}
	}
	return false
}
