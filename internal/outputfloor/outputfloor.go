// Package outputfloor holds the per-model floor under a model call's output
// allowance (max_output_tokens). It is a leaf package so every caller that
// sets an output cap can apply it, including internal/tools, which
// internal/agentcore imports and so cannot import back.
// agentcore.CompletionTokensForModel is the same function for agentcore's own
// callers and internal/agent.
package outputfloor

import "strings"

// minCompletionTokens lists model names whose per-call output allowance must
// not drop below a floor, by prefix of the model's own name (modelName), so a
// floor holds on every route to the model. Gemini Helium and Gemini 4 count
// thinking against max_output_tokens and reason at medium effort by default,
// so a cap below the floor can be spent entirely on thinking and return a
// truncated or empty answer; Google's migration guidance says to raise any
// limit under 32K to at least 32,768. The floor only RAISES a smaller
// configured cap — it never lowers one — and the run's cost/token ceilings
// still bound spend. Longest prefix first.
var minCompletionTokens = []struct {
	name   string
	tokens int
}{
	{"gemini-helium", 32_768},
	{"gemini-4", 32_768},
}

// CompletionTokens returns the per-call output allowance for slug: the
// configured cap, raised to the model's minCompletionTokens floor when it is
// below it. Every model call that sets MaxOutputTokens goes through it, and a
// call that also reserves context for the answer (agentcore's
// ModelContextBudgetStep) reserves the SAME value, so the reserve stays exact
// and a thinking model never spends a small cap entirely on reasoning.
func CompletionTokens(slug string, configured int64) int64 {
	name := modelName(slug)
	for _, f := range minCompletionTokens {
		if strings.HasPrefix(name, f.name) {
			return max(configured, int64(f.tokens))
		}
	}
	return configured
}

// modelName is the model's own name in slug, whatever route the slug names:
// its last path segment, lowercased, without OpenRouter's "~" alias sigil.
// Callers pass the RESOLVED model's id, and that id depends on the route: the
// OpenRouter slug google/gemini-helium; the Gemini API's gemini-helium
// or models/gemini-helium on a native google provider entry (the resolver
// strips the entry's "<name>/" routing prefix); a gateway's
// gemini/gemini-helium. All of them name gemini-helium.
func modelName(slug string) string {
	m := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(slug)), "~")
	return m[strings.LastIndex(m, "/")+1:]
}
