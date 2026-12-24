package main

import (
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
)

func TestUnusablePins(t *testing.T) {
	entries := []agentcore.ModelInfo{
		{ID: "a/tools", SupportedParameters: []string{"tools"}},
		{ID: "a/none", CanonicalSlug: "a/none-20261201", SupportedParameters: []string{"temperature"}},
		{ID: "a/tools:batch", SupportedParameters: []string{"tools"}},
		{ID: "a/unknown"},
	}
	pins := []config.PinnedModel{{Slug: "a/tools"}, {Slug: "a/none-20261201"}, {Slug: "a/tools:batch"}, {Slug: "a/unknown"}, {Slug: "elsewhere/x"}}
	if got, want := unusablePins(entries, pins), []string{"a/none-20261201", "a/tools:batch"}; !slices.Equal(got, want) {
		t.Errorf("unusablePins = %v, want %v", got, want)
	}
}
