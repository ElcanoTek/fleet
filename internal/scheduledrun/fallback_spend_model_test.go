package scheduledrun

import (
	"testing"

	"charm.land/fantasy"
)

// routeModel is a resolved model as far as spend attribution looks at one:
// a provider and a model slug (agentcore.SameModelRoute reads Provider when
// the model carries no fleet provider name).
type routeModel struct {
	fantasy.LanguageModel
	provider, slug string
}

func (m routeModel) Provider() string { return m.provider }
func (m routeModel) Model() string    { return m.slug }

// TestFallbackSpendModel (F-209): the model a run's spend is filed under when
// a model other than the task's own served it.
func TestFallbackSpendModel(t *testing.T) {
	routeSlug := func(m fantasy.LanguageModel) string { return "route:" + m.Provider() + "/" + m.Model() }
	freeOR := routeModel{provider: "openrouter", slug: "meta-llama/llama-4-maverick:free"}
	paidOR := routeModel{provider: "openrouter", slug: "anthropic/claude-opus-4.8"}
	localQwen := routeModel{provider: "local", slug: "qwen/qwen3-235b-a22b"}
	orQwen := routeModel{provider: "openrouter", slug: "qwen/qwen3-235b-a22b"}
	direct := routeModel{provider: "anthropic-direct", slug: "claude-opus-4-8"}

	for _, tc := range []struct {
		name                     string
		served, primary, fallbck fantasy.LanguageModel
		fallbackSlug             string
		want                     string
	}{
		{"the task's own model served it", freeOR, freeOR, paidOR, "anthropic/claude-opus-4.8", ""},
		// A fallback promoted and failed before answering never becomes the
		// served route (agentcore.Result.ServedModel), so the primary that
		// billed every step is what the runner sees.
		{"nothing answered", nil, freeOR, paidOR, "anthropic/claude-opus-4.8", ""},
		{"the task's fallback served it", paidOR, freeOR, paidOR, "anthropic/claude-opus-4.8", "anthropic/claude-opus-4.8"},
		// The same slug on another provider is another route: a free local
		// provider failing over to OpenRouter's paid copy of the model.
		{"same slug, another provider", orQwen, localQwen, orQwen, "qwen/qwen3-235b-a22b", "qwen/qwen3-235b-a22b"},
		// The fallback is named as the task saved it, provider prefix and all.
		{"a provider-prefixed fallback keeps its prefix", direct, freeOR, direct, "anthropic-direct/claude-opus-4-8", "anthropic-direct/claude-opus-4-8"},
		{"an openrouter-prefixed fallback keeps its prefix", paidOR, freeOR, paidOR, "openrouter/anthropic/claude-opus-4.8", "openrouter/anthropic/claude-opus-4.8"},
		// A provider-chain failover (no task fallback configured) is named by
		// the form that routes back to the provider that billed it.
		{"a provider-chain failover", orQwen, localQwen, nil, "", "route:openrouter/qwen/qwen3-235b-a22b"},
	} {
		if got := fallbackSpendModel(tc.served, tc.primary, tc.fallbck, tc.fallbackSlug, routeSlug); got != tc.want {
			t.Errorf("%s: fallbackSpendModel = %q, want %q", tc.name, got, tc.want)
		}
	}
}
