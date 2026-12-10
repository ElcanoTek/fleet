// Package outputfloor holds the per-model floor under a model call's output
// allowance (max_output_tokens). It is a leaf package so every caller that
// sets an output cap can apply it, including internal/tools, which
// internal/agentcore imports and so cannot import back.
// agentcore.CompletionTokensForModel is the same function for agentcore's own
// callers and internal/agent.
package outputfloor

import "strings"

// minCompletionTokens lists slug prefixes whose per-call output allowance must
// not drop below a floor. Gemini 4 counts thinking against max_output_tokens and
// reasons at medium effort by default, so a cap below the floor can be spent
// entirely on thinking and return a truncated or empty answer; Google's Gemini 4
// Argon migration guide says to raise any limit under 32K to at least 32,768.
// The floor only RAISES a smaller configured cap — it never lowers one — and the
// run's cost/token ceilings still bound spend. Longest prefix first.
var minCompletionTokens = []struct {
	prefix string
	tokens int
}{
	{"google/gemini-4", 32_768},
}

// CompletionTokens returns the per-call output allowance for slug: the
// configured cap, raised to the model's minCompletionTokens floor when it is
// below it. Every model call that sets MaxOutputTokens goes through it, and a
// call that also reserves context for the answer (agentcore's
// ModelContextBudgetStep) reserves the SAME value, so the reserve stays exact
// and a thinking model never spends a small cap entirely on reasoning.
func CompletionTokens(slug string, configured int64) int64 {
	m := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(slug)), "~")
	for _, f := range minCompletionTokens {
		if strings.HasPrefix(m, f.prefix) {
			return max(configured, int64(f.tokens))
		}
	}
	return configured
}
