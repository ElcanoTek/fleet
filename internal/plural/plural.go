// Package plural writes a count with words that agree with it, so a message
// reads "1 task" and "2 tasks", never "1 tasks" or a hedged "task(s)".
//
// It is for English text only: operator CLI output, logs, model-facing tool
// results. A message the browser translates (an HTTP error, a doctor
// detail) is a whole sentence per count instead, written out in an if/else
// with the literal 1 in its one-form ("1 task already exists: %s",
// "%d tasks already exist: %s"): the localization inventory reads those
// literals (scripts/check_localizations_test.go), and Spanish and
// Portuguese change more words than the noun for a count of 1
// (docs/LOCALIZATION.md). scripts/check_hedged_plurals_test.go fails on a
// "(s)" hedge in a Go string literal, and on one in a shell script, Python
// file or workflow; scripts/lib/plural.sh is this package for the shell.
package plural

import "fmt"

type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// Count is n followed by the noun that agrees with it: "1 task" when n is 1,
// "0 tasks" and "2 tasks" otherwise. Use it for a label or where the rest of
// the sentence does not change with the count ("pruned 1 old backup").
func Count[N integer](n N, one, other string) string {
	return fmt.Sprintf("%d %s", n, Word(n, one, other))
}

// Word is one when n is 1 and other otherwise: the verb or noun elsewhere in
// a sentence that agrees with a count ("was" / "were", "reference" /
// "references").
func Word[N integer](n N, one, other string) string {
	if n == 1 {
		return one
	}
	return other
}
