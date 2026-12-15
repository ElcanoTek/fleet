package scheduledrun

import (
	"context"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func toolNames(ts []fantasy.AgentTool) map[string]fantasy.AgentTool {
	out := make(map[string]fantasy.AgentTool, len(ts))
	for _, t := range ts {
		out[t.Info().Name] = t
	}
	return out
}

func unattendedBase() []fantasy.AgentTool {
	return []fantasy.AgentTool{
		tools.NewWebFetchTool(),
		tools.NewPlaywrightBrowserTool(tools.OpenHostEgress()),
		tools.NewCreateTaskTool(tools.CreateTaskConfig{Enqueuer: stubEnqueuer{}}),
		fantasy.NewAgentTool("noop", "noop", func(_ context.Context, _ struct{}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse("ok"), nil
		}),
	}
}

// The host-side network tools run outside the sandbox, so in an unattended
// run they follow the sandbox's egress posture instead of bypassing it
// (ADR-0094, ADR-0126). The roster is built the way runWorker builds it. A
// sealed run (no allow_network, or fleet-wide lockdown) gets neither web_fetch
// nor playwright_browser, and its download_url refuses outside URLs; an
// allowlisted run's tools are held to the allowlist; an open run's are
// unchanged. Before this, a sealed or allowlisted run still had
// playwright_browser and download_url with unrestricted host egress.
func TestScheduledHostNetworkToolsFollowEgress(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{})

	cases := []struct {
		name         string
		allowNetwork bool
		mode         string
		wantSealed   bool
		wantLimited  bool
	}{
		{name: "sealed by default", allowNetwork: false, mode: "", wantSealed: true},
		{name: "sealed even in open mode", allowNetwork: false, mode: sandbox.NetworkModeOpen, wantSealed: true},
		{name: "sealed in allowlisted mode", allowNetwork: false, mode: sandbox.NetworkModeAllowlisted, wantSealed: true},
		{name: "networked, open mode", allowNetwork: true, mode: sandbox.NetworkModeOpen},
		{name: "networked, default mode", allowNetwork: true, mode: ""},
		{name: "networked, lockdown", allowNetwork: true, mode: sandbox.NetworkModeLockdown, wantSealed: true},
		{name: "networked, allowlisted", allowNetwork: true, mode: sandbox.NetworkModeAllowlisted, wantLimited: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &models.Task{ID: uuid.New(), AllowNetwork: tc.allowNetwork}
			egress := scheduledHostEgress(task, tc.mode, []string{"reports.example.com"})
			roster := tools.ExcludeInteractiveOnly(tools.NewTurnTools(nil, nil, egress).Tools)
			got := toolNames(applyUnattendedBuiltinPolicy(context.Background(), roster, task))

			if egress.Sealed() != tc.wantSealed {
				t.Fatalf("Sealed() = %v, want %v", egress.Sealed(), tc.wantSealed)
			}
			for _, name := range []string{tools.WebFetchToolName, tools.PlaywrightBrowserToolName} {
				if _, ok := got[name]; ok == tc.wantSealed {
					t.Errorf("%s present = %v in a run with sealed = %v", name, ok, tc.wantSealed)
				}
			}
			// download_url's sealed and allowlisted behavior is pinned in
			// internal/tools (TestDownloadURL_*), with a real sandbox.
			if _, ok := got["download_url"]; !ok {
				t.Fatal("download_url stays in every posture: it resolves fleet-download handles")
			}
			if _, ok := got["bash"]; !ok {
				t.Fatal("unrelated tools must be kept")
			}
			if !tc.wantLimited {
				return
			}
			resp, err := got[tools.WebFetchToolName].Run(context.Background(), fantasy.ToolCall{Input: `{"url":"https://elsewhere.example.net/"}`})
			if err != nil {
				t.Fatal(err)
			}
			if !resp.IsError || !strings.Contains(resp.Content, "allowlist") {
				t.Fatalf("allowlisted web_fetch to an unlisted host = %+v, want an allowlist refusal", resp)
			}
		})
	}
}

// agent_policy.unattended_disabled_tools removes the named built-ins from
// every scheduled run, whatever the task's own grants (allow_task_creation,
// allow_network) say.
func TestApplyUnattendedBuiltinPolicy_BundleCanDropBuiltins(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		UnattendedDisabledTools: []string{"create_task", "web_fetch", "playwright_browser"},
	})
	task := &models.Task{ID: uuid.New(), AllowNetwork: true, AllowTaskCreation: true}
	got := toolNames(applyUnattendedBuiltinPolicy(context.Background(), unattendedBase(), task))
	if _, ok := got[tools.CreateTaskToolName]; ok {
		t.Error("create_task must be removed when the bundle disables it")
	}
	if _, ok := got[tools.WebFetchToolName]; ok {
		t.Error("web_fetch must be removed when the bundle disables it")
	}
	if _, ok := got[tools.PlaywrightBrowserToolName]; ok {
		t.Error("playwright_browser must be removed when the bundle disables it")
	}
	if _, ok := got["noop"]; !ok {
		t.Error("unrelated tools must be kept")
	}
}
