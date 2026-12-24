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
		{ID: "a/base", CanonicalSlug: "a/base-20261201", SupportedParameters: []string{"tools"}},
		{ID: "a/base:batch", CanonicalSlug: "a/base-20261201", SupportedParameters: []string{"tools"}},
	}
	pins := []config.PinnedModel{{Slug: "a/tools"}, {Slug: "a/none-20261201"}, {Slug: "a/tools:batch"}, {Slug: "a/unknown"}, {Slug: "elsewhere/x"}, {Slug: "a/base-20261201"}, {Slug: "a/unlisted:batch"}}
	if got, want := unusablePins(entries, pins), []string{"a/none-20261201", "a/tools:batch", "a/unlisted:batch"}; !slices.Equal(got, want) {
		t.Errorf("unusablePins = %v, want %v", got, want)
	}
}
