package agent

import (
	"context"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/mcp"
)

// Every spelling of a bundle persona the chat turn loads (personas/<name>.yaml)
// gets that persona's Gate-4 tool policy. The policy map is keyed by the bare
// basename, so a "restricted.yaml" or "sub/restricted" reference must not miss
// it and fall through to "no narrowing".
func TestPersonaPolicy_NormalizesThePersonaReference(t *testing.T) {
	restricted := agentcore.PersonaToolPermissions{Deny: []string{"mcp_ox_ox_create_deal"}}
	m := &Manager{
		config:          &config.Config{PersonaDefault: "restricted"},
		personaPolicies: map[string]agentcore.PersonaToolPermissions{"restricted": restricted},
	}
	for _, persona := range []string{
		"restricted",
		"restricted.yaml",
		"restricted.yml",
		"restricted.YAML",
		"  restricted.yaml  ",
		"sub/restricted",
		"sub/restricted.yaml",
		"../restricted.yaml",
		"",
		"user:custom",
	} {
		got := m.PersonaPolicy(persona)
		if got == nil || len(got.Deny) != 1 || got.Deny[0] != restricted.Deny[0] {
			t.Errorf("PersonaPolicy(%q) = %+v, want the restricted policy", persona, got)
		}
	}
	for _, persona := range []string{"other", "other.yaml", "restricted-two", "restricted.md"} {
		if got := m.PersonaPolicy(persona); got != nil {
			t.Errorf("PersonaPolicy(%q) = %+v, want nil (no manifest entry)", persona, got)
		}
	}
}

// The real chat turn (Manager.RunTurn) applies the persona's tool policy when
// the conversation names the persona by its file name or with a directory: the
// turn loads personas/generic.yaml either way, so the denied tool must not be
// offered to the model either way.
func TestPersonaPolicy_ManagerRunTurnDeniesForEverySpelling(t *testing.T) {
	catalog := []mcp.ServerTool{
		{ServerName: "ox", Tool: mcp.Tool{Name: "ox_create_deal", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}},
		{ServerName: "ox", Tool: mcp.Tool{Name: "ox_get_deal", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}},
	}
	for _, persona := range []string{"generic", "generic.yaml", "sub/generic", "sub/generic.yaml"} {
		t.Run(persona, func(t *testing.T) {
			fake := fakellm.New()
			fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("noted")}})
			capture := &systemPromptCapture{next: fake.Handler()}
			mgr := newFakeLLMManagerWithHandler(t, capture, func(opts *ManagerOptions) {
				opts.PersonaPolicies = map[string]agentcore.PersonaToolPermissions{
					"generic": {Deny: []string{"mcp_ox_ox_create_deal"}},
				}
				opts.OpenRemoteMCPOverlay = func(context.Context, string, map[string]bool, RemoteMCPSelection) (*RemoteMCPOverlay, error) {
					return &RemoteMCPOverlay{
						Broker:     inertMCPBroker{},
						Servers:    map[string]bool{"ox": true},
						Catalog:    catalog,
						CloseScope: func(context.Context) error { return nil },
					}, nil
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			in := TurnInput{UserMessage: "hi", Model: "anthropic/claude-opus-4.8", UserEmail: "user@example.test", Persona: persona}
			if _, err := mgr.RunTurn(ctx, in, &recordingSink{}); err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			tools := capture.toolNames()
			if tools["mcp_ox_ox_create_deal"] || !tools["mcp_ox_ox_get_deal"] {
				t.Fatalf("tools offered to the model: %v", tools)
			}
		})
	}
}
