package agentcore

import "testing"

// Gemini 4 spends part of max_output_tokens on thinking, so a cap below its
// floor can return an empty answer. The floor raises a smaller cap, never
// lowers a larger one, and leaves every other family on the configured cap.
func TestCompletionTokensForModel(t *testing.T) {
	for _, tc := range []struct {
		slug       string
		configured int64
		want       int64
	}{
		{"google/gemini-helium", DefaultMaxCompletionTokens, 32_768},
		{"google/gemini-helium", 512, 32_768},
		{"~Google/Gemini-Helium", 1024, 32_768}, // alias sigil + case
		{"google/gemini-helium", 65_536, 65_536},
		{"google/gemini-4-argon", DefaultMaxCompletionTokens, 32_768},
		{"google/gemini-4-argon", 512, 32_768},
		{"~Google/Gemini-4-Argon", 1024, 32_768}, // alias sigil + case
		{"google/gemini-4-argon", 65_536, 65_536},
		{"google/gemini-3.8-flash", DefaultMaxCompletionTokens, DefaultMaxCompletionTokens},
		{DefaultCoreModel, DefaultMaxCompletionTokens, 32_768},
		{DefaultFallbackModel, DefaultMaxCompletionTokens, 32_768},
		{DefaultMaxModel, DefaultMaxCompletionTokens, 32_768},
		{"anthropic/claude-opus-5.5", DefaultMaxCompletionTokens, DefaultMaxCompletionTokens},
		{"anthropic/claude-opus-5.5", 512, 512},
		// A native google provider entry loads the Gemini API's own id: the
		// resolver strips the entry's "<name>/" routing prefix, so the model
		// reports gemini-helium / gemini-4-hydrogen (or models/...). A gateway
		// may name it gemini/gemini-helium. All get the floor.
		{"gemini-helium", 4096, 32_768},
		{"models/gemini-helium", 512, 32_768},
		{"gemini/gemini-helium", 64, 32_768},
		{"gemini-4-hydrogen", 4096, 32_768},
		{"models/gemini-4-neon", 512, 32_768},
		{"Models/Gemini-4-Argon", DefaultMaxCompletionTokens, 32_768},
		{"gemini/gemini-4-hydrogen", 64, 32_768},
		{"gemini-3.8-flash", 512, 512},
		{"models/gemini-3.8-flash", 512, 512},
		{"google/gemma-4-26b-a4b-it", 512, 512},
	} {
		if got := completionTokensForModel(tc.slug, tc.configured); got != tc.want {
			t.Errorf("completionTokensForModel(%q, %d) = %d, want %d", tc.slug, tc.configured, got, tc.want)
		}
	}
}
