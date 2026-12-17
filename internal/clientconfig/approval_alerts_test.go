package clientconfig

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestApprovalAlertsValidLoadAndDefaults(t *testing.T) {
	unsetTracked(t, "SLACK_ALERT_CHAN")
	armEnvFile(t, "")
	dir := writeManifest(t, `
mcp_servers:
  - name: ses_outbound
    display_name: "Email"
    description: "Outbound email."
    command: python3
    args: ["mcp/ses_sender.py"]
    tools:
      - send_email
approval_alerts:
  - name: slack-channel
    enabled_env: ["SLACK_ALERT_CHAN"]
    server: slack
    source: remote
    tool: slack_send_message
    stop_on_success: true
    args:
      channel_id: "${SLACK_ALERT_CHAN:-}"
      message: "Approval needed: {{.ToolLabel}} — {{.ChatURL}}"
  - name: email-owner
    server: ses_outbound
    source: bundle
    tool: send_email
    args:
      to_email: "{{.UserEmail}}"
      subject: "[{{.AppName}}] Action needed"
      content: "Please review: {{.ChatURL}}"
      content_type: "text/plain"
      private: true
`)
	b, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(b.ApprovalAlerts) != 2 {
		t.Fatalf("len(ApprovalAlerts) = %d, want 2", len(b.ApprovalAlerts))
	}
	slack := b.ApprovalAlerts[0]
	if !slack.IsEnabled() {
		t.Error("slack.IsEnabled() = false, want true")
	}
	if slack.EffectiveSource() != ApprovalAlertSourceRemote {
		t.Errorf("slack.EffectiveSource() = %q, want remote", slack.EffectiveSource())
	}
	if slack.EffectiveCooldown() != time.Duration(DefaultApprovalAlertCooldownSeconds)*time.Second {
		t.Errorf("slack.EffectiveCooldown() = %v, want %ds", slack.EffectiveCooldown(), DefaultApprovalAlertCooldownSeconds)
	}
	if !slack.StopOnSuccess {
		t.Error("slack.StopOnSuccess = false, want true")
	}
	if slack.EnvGateSatisfied(func(string) string { return "" }) {
		t.Error("EnvGateSatisfied with unset env = true, want false")
	}
	if !slack.EnvGateSatisfied(func(k string) string {
		if k == "SLACK_ALERT_CHAN" {
			return "C12345"
		}
		return ""
	}) {
		t.Error("EnvGateSatisfied with set env = false, want true")
	}
	if !slices.Contains(b.EnvVarNames(), "SLACK_ALERT_CHAN") {
		t.Errorf("EnvVarNames() = %v, missing SLACK_ALERT_CHAN", b.EnvVarNames())
	}

	email := b.ApprovalAlerts[1]
	if email.EffectiveSource() != ApprovalAlertSourceBundle {
		t.Errorf("email.EffectiveSource() = %q, want bundle", email.EffectiveSource())
	}
	if got, ok := email.Args["private"].(bool); !ok || !got {
		t.Errorf("email.Args[private] = %#v, want bool true", email.Args["private"])
	}
}

func TestApprovalAlertsSurviveScrubConnectorRuntimeDefinitions(t *testing.T) {
	t.Setenv("SCRUB_ALERT_GATE", "on")
	armEnvFile(t, "")
	dir := writeManifest(t, `
mcp_servers:
  - name: ses_outbound
    display_name: "Email"
    description: "Outbound email."
    command: python3
    args: ["mcp/ses_sender.py"]
    enabled_env: ["SCRUB_ALERT_GATE"]
    tools:
      - send_email
approval_alerts:
  - name: auto-email
    enabled_env: ["SCRUB_ALERT_GATE"]
    server: ses_outbound
    tool: send_email
    args:
      to_email: "{{.UserEmail}}"
  - name: auto-slack
    server: slack
    tool: slack_send_message
    args:
      message: "hi"
`)
	b, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Simulate production startup scrubbing connector definitions & parent env.
	b.ScrubConnectorRuntimeDefinitions()
	t.Setenv("SCRUB_ALERT_GATE", "")

	if b.ApprovalAlerts[0].EffectiveSource() != ApprovalAlertSourceBundle {
		t.Errorf("auto-email source after scrub = %q, want bundle", b.ApprovalAlerts[0].EffectiveSource())
	}
	if !b.ApprovalAlerts[0].EnvGateSatisfied(func(string) string { return "" }) {
		t.Errorf("auto-email EnvGateSatisfied after scrub = false, want true (pinned before scrub)")
	}
	if b.ApprovalAlerts[1].EffectiveSource() != ApprovalAlertSourceRemote {
		t.Errorf("auto-slack source after scrub = %q, want remote", b.ApprovalAlerts[1].EffectiveSource())
	}
}

func TestApprovalAlertsValidationErrors(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		wantErr  string
	}{
		{
			name: "missing name",
			manifest: `
approval_alerts:
  - server: slack
    tool: slack_send_message
    args: {message: "hi"}
`,
			wantErr: "name is required",
		},
		{
			name: "duplicate name",
			manifest: `
approval_alerts:
  - name: dup
    server: slack
    tool: slack_send_message
    args: {message: "hi"}
  - name: dup
    server: slack
    tool: slack_send_message
    args: {message: "hi"}
`,
			wantErr: "duplicate rule name",
		},
		{
			name: "missing server",
			manifest: `
approval_alerts:
  - name: a
    tool: send_email
    args: {to_email: "x"}
`,
			wantErr: "server is required",
		},
		{
			name: "missing tool",
			manifest: `
approval_alerts:
  - name: a
    server: slack
    args: {message: "hi"}
`,
			wantErr: "tool is required",
		},
		{
			name: "bad source",
			manifest: `
approval_alerts:
  - name: a
    server: slack
    source: webhook
    tool: slack_send_message
    args: {message: "hi"}
`,
			wantErr: "unknown source",
		},
		{
			name: "negative cooldown",
			manifest: `
approval_alerts:
  - name: a
    server: slack
    tool: slack_send_message
    cooldown_seconds: -5
    args: {message: "hi"}
`,
			wantErr: "cooldown_seconds must not be negative",
		},
		{
			name: "missing args",
			manifest: `
approval_alerts:
  - name: a
    server: slack
    tool: slack_send_message
`,
			wantErr: "args is required",
		},
		{
			name: "invalid template",
			manifest: `
approval_alerts:
  - name: a
    server: slack
    tool: slack_send_message
    args:
      message: "broken {{.ChatURL"
`,
			wantErr: "invalid template",
		},
		{
			name: "bundle source unknown server",
			manifest: `
approval_alerts:
  - name: a
    server: nonexistent
    source: bundle
    tool: send_email
    args: {to_email: "{{.UserEmail}}"}
`,
			wantErr: "not declared in mcp_servers",
		},
		{
			name: "bundle server tool not in allowlist",
			manifest: `
mcp_servers:
  - name: ses_outbound
    display_name: "Email"
    description: "Email."
    command: python3
    args: ["mcp/ses_sender.py"]
    tools:
      - render_email
approval_alerts:
  - name: a
    server: ses_outbound
    tool: send_email
    args: {to_email: "{{.UserEmail}}"}
`,
			wantErr: "not in mcp_servers[\"ses_outbound\"].tools allowlist",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			armEnvFile(t, "")
			dir := writeManifest(t, tc.manifest)
			_, err := Load(dir)
			if err == nil {
				t.Fatalf("Load succeeded, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}
