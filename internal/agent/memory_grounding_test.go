package agent

import "testing"

func TestEvidenceInMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, evidence, message string
		want                    bool
	}{
		{"verbatim", "I prefer short answers", "Hi. I prefer short answers.", true},
		{"across a line break", "I prefer short answers", "I prefer\n  short answers", true},
		{"typographic apostrophe", "don't email clients", "Please don’t email clients directly", true},
		{"two short words", "use tabs", "always use tabs", true},
		{"one long word", "vegetarian", "I am vegetarian", true},
		{"one filler word", "yes", "yes, do it", false},
		{"punctuation is not evidence", "...........", "wait...........what", false},
		{"unspaced script", "我喜欢简短回答", "你好，我喜欢简短回答。", true},
		{"unspaced filler", "好的", "好的，谢谢", false},
		{"not in the message", "I prefer long answers", "I prefer short answers", false},
		{"empty", "", "anything at all", false},
	} {
		if got := evidenceInMessage(tc.evidence, tc.message); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHasIdentifier(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		"seat is 3f2504e0-4f89-11d3-9a0c-0305e82c3301": true,
		"node a1b2c3d4 holds the deck":                 true,
		"deal ELC07463 is Base Power":                  true,
		"segment 987654 is retail":                     true,
		"works in the 2026 planning team":              false,
		"wants at most 3 bullets":                      false,
		"budget alerts start above 10,000":             false,
		"prefers a defaced facade photo":               false, // hex letters, no digit
		"works in Boston":                              false,
	} {
		if got := hasIdentifier(s); got != want {
			t.Errorf("hasIdentifier(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestDigitTokensIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		content, message string
		want             bool
	}{
		{"wants 3 bullets", "give me 3 bullets", true},
		{"reviews Q3 plans", "I review q3 plans", true},
		{"wants 3 bullets", "give me 30 bullets", false},
		{"wants 3 bullets", "give me three bullets", false},
		{"wants bullets", "no numbers here", true},
	} {
		if got := digitTokensIn(tc.content, tc.message); got != tc.want {
			t.Errorf("digitTokensIn(%q, %q) = %v, want %v", tc.content, tc.message, got, tc.want)
		}
	}
}
