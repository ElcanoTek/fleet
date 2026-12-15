package agent

import (
	"context"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// An interactive turn's host-side network tools follow the same posture as
// its sandbox (ADR-0126), driven through the real Manager.RunTurn against the
// fake LLM. A Lockdown conversation's turn is offered neither web_fetch nor
// playwright_browser, and its download_url refuses an outside URL; under a
// fleet-wide allowlist, download_url refuses an unlisted host. Before this,
// RunTurn built every turn's tools with unrestricted host egress, so a
// Lockdown chat could fetch any URL from the host with no approval.
func TestManagerRunTurn_HostNetworkToolsFollowNetworkPosture(t *testing.T) {
	const model = "anthropic/claude-opus-4.8"
	cases := []struct {
		name        string
		lockdown    bool
		mode        string
		wantOffered bool   // web_fetch and playwright_browser advertised to the model
		wantResult  string // what download_url answers for an outside URL
	}{
		{name: "lockdown conversation", lockdown: true, wantOffered: false, wantResult: "no network access"},
		{name: "fleet-wide lockdown", mode: sandbox.NetworkModeLockdown, wantOffered: false, wantResult: "no network access"},
		{name: "allowlisted deployment", mode: sandbox.NetworkModeAllowlisted, wantOffered: true, wantResult: "not on this run's egress allowlist"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakellm.New()
			fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
				fakellm.ToolStep(fakellm.ToolCall{ID: "call_1", Name: "download_url", Arguments: `{"url":"https://elsewhere.example.net/report.csv"}`}),
				fakellm.TextStep("done"),
			}})
			mgr := newFakeLLMManager(t, fake)
			// LockdownAvailable (a sandbox image is configured) and the model on
			// the lockdown allow-list; the mock pool then serves the sealed take
			// from its host executor.
			mgr.config.SandboxImage = "fleet-sandbox:test"
			mgr.config.LockdownAllowedModels = []string{model}
			// The mock pool is built without a network mode; give it the
			// fleet-wide posture under test, as buildSandboxPool does.
			mgr.sandboxPool = sandbox.NewPool(sandbox.PoolConfig{
				Mode:                   sandbox.ModeHost,
				DefaultNetworkMode:     tc.mode,
				DefaultEgressAllowlist: []string{"reports.example.com"},
			})
			t.Cleanup(mgr.sandboxPool.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			sink := &recordingSink{}
			if _, err := mgr.RunTurn(ctx, TurnInput{UserMessage: "fetch the report", Model: model, Lockdown: tc.lockdown}, sink); err != nil {
				t.Fatalf("RunTurn: %v", err)
			}

			for _, name := range []string{tools.WebFetchToolName, tools.PlaywrightBrowserToolName} {
				if got := fake.SawTool("__default__", name); got != tc.wantOffered {
					t.Errorf("%s advertised = %v, want %v", name, got, tc.wantOffered)
				}
			}
			if !fake.SawTool("__default__", "download_url") {
				t.Error("download_url must stay on the roster: it resolves fleet-download handles")
			}
			if !sandboxProbeEcho(sink, tc.wantResult) {
				t.Errorf("download_url's tool.result did not carry %q; events=%v", tc.wantResult, sink.names())
			}
		})
	}
}

// Without a sandbox pool the fleet-wide mode is unknown, so a turn's host
// network tools are sealed, not open.
func TestTurnHostEgressWithoutAPoolIsSealed(t *testing.T) {
	t.Parallel()
	if got := (&Manager{}).TurnHostEgress(false); !got.Sealed() {
		t.Fatalf("TurnHostEgress with no pool = %+v, want sealed", got)
	}
}
