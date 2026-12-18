package plural

import "testing"

func TestCount(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{0, "0 tasks"},
		{1, "1 task"},
		{2, "2 tasks"},
		{-1, "-1 tasks"},
	}
	for _, c := range cases {
		if got := Count(c.n, "task", "tasks"); got != c.want {
			t.Errorf("Count(%d) = %q, want %q", c.n, got, c.want)
		}
	}
	if got := Count(int64(1), "entry", "entries"); got != "1 entry" {
		t.Errorf("Count(int64(1)) = %q", got)
	}
	if got := Count(uint(3), "entry", "entries"); got != "3 entries" {
		t.Errorf("Count(uint(3)) = %q", got)
	}
}

func TestWord(t *testing.T) {
	if got := Word(1, "was", "were"); got != "was" {
		t.Errorf("Word(1) = %q, want was", got)
	}
	for _, n := range []int{0, 2, 10} {
		if got := Word(n, "was", "were"); got != "were" {
			t.Errorf("Word(%d) = %q, want were", n, got)
		}
	}
}
