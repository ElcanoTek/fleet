package genui

import "testing"

// A function's arity is said in words that agree with it: "1 argument",
// never "argument(s)" (QA #2102).
func TestArityTextAgreesWithItsCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		arity [2]int
		want  string
	}{
		{[2]int{1, 1}, "1 argument"},
		{[2]int{2, 2}, "2 arguments"},
		{[2]int{1, -1}, "at least 1 argument"},
		{[2]int{2, -1}, "at least 2 arguments"},
		{[2]int{1, 3}, "1-3 arguments"},
	} {
		if got := arityText(c.arity); got != c.want {
			t.Errorf("arityText(%v) = %q, want %q", c.arity, got, c.want)
		}
	}
}
