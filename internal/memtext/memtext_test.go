package memtext

import "testing"

func TestSameRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"Prefers short, direct answers", "Wants short direct answers.", true},
		{"Always format currency as USD in reports", "Format currency as USD in all reports", true},
		{"Never send alerts on weekends", "Send alerts on weekends", false},
		{"Keep summaries under 5 bullets", "Keep summaries under 7 bullets", false},
		{"Prefers short answers", "Prefers long answers", false},
		{"Office is in Austin", "Office is in Boston", false},
		{"the", "the", false},
	} {
		for _, pair := range [][2]string{{tc.a, tc.b}, {tc.b, tc.a}} {
			if got := SameRule(Split(pair[0]), Split(pair[1])); got != tc.want {
				t.Errorf("SameRule(%q, %q) = %v, want %v", pair[0], pair[1], got, tc.want)
			}
		}
	}
}

func TestSameTopicIgnoresNumbersAndNegation(t *testing.T) {
	t.Parallel()
	if !SameTopic(Split("Never send alerts on weekends"), Split("Send alerts on weekends")) {
		t.Error("a rule and its opposite are about the same thing")
	}
	if SameTopic(Split("likes tea"), Split("works in Berlin")) {
		t.Error("unrelated facts share no topic")
	}
}
