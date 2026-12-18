package clientconfig

import (
	"fmt"
	"slices"
	"strings"
	"text/template"
	"time"
)

// DefaultApprovalAlertCooldownSeconds is the default per-(rule, user, conversation)
// deduplication window applied when an approval_alerts[] rule omits
// cooldown_seconds. It prevents a single turn that stages a batch of approval
// cards from sending a burst of duplicate alerts while still alerting again if
// a later turn needs approval.
const DefaultApprovalAlertCooldownSeconds = 60

// MaxApprovalAlertRules caps how many approval alert rules may be configured
// in a manifest or via the admin API.
const MaxApprovalAlertRules = 50

// ApprovalAlertSource constants name where an approval_alerts[] rule resolves
// its target MCP server.
const (
	ApprovalAlertSourceAuto   = "auto"
	ApprovalAlertSourceBundle = "bundle"
	ApprovalAlertSourceRemote = "remote"
)

// ApprovalAlertAudience constants control who an approval_alerts[] rule alerts
// when a blocking approval card is staged (including in Multiplayer chats).
const (
	// ApprovalAlertAudienceActor alerts only the user whose turn staged the card.
	ApprovalAlertAudienceActor = "actor"
	// ApprovalAlertAudienceOwner alerts only the conversation owner.
	ApprovalAlertAudienceOwner = "owner"
	// ApprovalAlertAudienceParticipants alerts the conversation owner and every
	// active Multiplayer participant (deduplicated; identical to actor in 1:1 chats).
	ApprovalAlertAudienceParticipants = "participants"
	// ApprovalAlertAudienceOnce fires once per conversation cooldown window
	// regardless of participant count — suited to shared team channels (e.g. Slack).
	ApprovalAlertAudienceOnce = "once"
)

// ApprovalAlertRule declares one deterministic, direct-MCP alert fired by fleet
// whenever a blocking approval card is staged for a user (docs/APPROVAL-ALERTS.md).
//
// Unlike agent tool calls, approval alerts NEVER go through an LLM: fleet
// renders the rule's Args templates from safe approval metadata (conversation
// link, title, tool label, user email, app name — never the staged tool
// arguments) and invokes the named MCP server/tool directly via either the
// host-side MCP broker (bundle connectors like ses_outbound or a custom SMS
// MCP) or the user's connected remote MCP server (like Slack).
type ApprovalAlertRule struct {
	// Name uniquely identifies the rule within the manifest (used in logs and
	// per-rule cooldown keys).
	Name string `yaml:"name" json:"name"`
	// Enabled toggles the rule. Nil defaults to true so a rule can be shipped
	// enabled out of the box or explicitly disabled with enabled: false.
	Enabled *bool `yaml:"enabled" json:"enabled,omitempty"`
	// EnabledEnv is an optional env-var enable gate mirroring mcp_servers[].
	// Every listed variable must be non-empty in fleet's host environment for
	// the rule to fire; when any is unset, the rule stays dark without error.
	EnabledEnv []string `yaml:"enabled_env" json:"enabled_env,omitempty"`
	// Server names the target MCP server (e.g. "ses_outbound", "slack", or any
	// future bundle/remote MCP such as an SMS connector).
	Server string `yaml:"server" json:"server"`
	// Source selects where Server is resolved: "auto" (default: bundle if
	// Server is declared in mcp_servers, else remote), "bundle", or "remote".
	Source string `yaml:"source" json:"source,omitempty"`
	// Account optionally selects a named account/seat for multi-account bundle
	// or remote MCP servers.
	Account string `yaml:"account" json:"account,omitempty"`
	// Tool is the bare MCP tool name to call on Server (e.g. "send_email",
	// "slack_send_message").
	Tool string `yaml:"tool" json:"tool"`
	// CooldownSeconds suppresses duplicate alerts for the same (rule, user,
	// conversation) within the window. Nil defaults to
	// DefaultApprovalAlertCooldownSeconds (60s); 0 disables cooldown.
	CooldownSeconds *int `yaml:"cooldown_seconds" json:"cooldown_seconds,omitempty"`
	// StopOnSuccess stops evaluating subsequent rules once this rule delivers
	// successfully — useful for "Slack first, fall back to email" chains.
	StopOnSuccess bool `yaml:"stop_on_success" json:"stop_on_success,omitempty"`
	// Audience controls who is alerted when a card is staged: "actor" (default),
	// "owner", "participants" (owner + all Multiplayer participants), or "once"
	// (single delivery per cooldown window, ideal for a shared Slack channel).
	Audience string `yaml:"audience" json:"audience,omitempty"`
	// Args is the tool argument map passed to Server/Tool. String values (at
	// top level or inside nested maps/slices) are rendered as Go text/templates
	// against the approval alert context; booleans, numbers, and other scalar
	// values are passed through with their native JSON types.
	Args map[string]any `yaml:"args" json:"args"`

	// envGatePinned caches EnvGateSatisfied before
	// Bundle.ScrubConnectorRuntimeDefinitions strips connector env vars from
	// the parent process environment (so an enabled_env reusing a connector
	// credential stays accurate in production). Nil until pinned.
	envGatePinned *bool
}

// Clone returns a deep copy of the rule (preserving any pinned env gate verdict).
func (r ApprovalAlertRule) Clone() ApprovalAlertRule {
	out := r
	if r.Enabled != nil {
		v := *r.Enabled
		out.Enabled = &v
	}
	if len(r.EnabledEnv) > 0 {
		out.EnabledEnv = append([]string(nil), r.EnabledEnv...)
	}
	if r.CooldownSeconds != nil {
		v := *r.CooldownSeconds
		out.CooldownSeconds = &v
	}
	if r.Args != nil {
		out.Args = cloneApprovalAlertMap(r.Args)
	}
	if r.envGatePinned != nil {
		v := *r.envGatePinned
		out.envGatePinned = &v
	}
	return out
}

func cloneApprovalAlertMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneApprovalAlertValue(v)
	}
	return out
}

func cloneApprovalAlertValue(val any) any {
	switch v := val.(type) {
	case map[string]any:
		return cloneApprovalAlertMap(v)
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = cloneApprovalAlertValue(child)
		}
		return out
	default:
		return v
	}
}

// IsEnabled reports whether the rule is statically enabled (nil defaults true).
func (r ApprovalAlertRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// EffectiveSource returns the normalized source ("auto", "bundle", or "remote").
func (r ApprovalAlertRule) EffectiveSource() string {
	s := strings.ToLower(strings.TrimSpace(r.Source))
	if s == "" {
		return ApprovalAlertSourceAuto
	}
	return s
}

// EffectiveAudience returns the normalized audience ("actor", "owner",
// "participants", or "once"). Empty defaults to "actor".
func (r ApprovalAlertRule) EffectiveAudience() string {
	a := strings.ToLower(strings.TrimSpace(r.Audience))
	if a == "" {
		return ApprovalAlertAudienceActor
	}
	return a
}

// EffectiveCooldown returns the per-(rule, user, conversation) cooldown window.
func (r ApprovalAlertRule) EffectiveCooldown() time.Duration {
	if r.CooldownSeconds == nil {
		return time.Duration(DefaultApprovalAlertCooldownSeconds) * time.Second
	}
	if *r.CooldownSeconds <= 0 {
		return 0
	}
	return time.Duration(*r.CooldownSeconds) * time.Second
}

// EnvGateSatisfied reports whether every env var named in EnabledEnv is set
// and non-empty according to lookup. When PinApprovalAlertEnvGates has already
// snapshotted the gate prior to parent env scrubbing, the pinned verdict wins.
func (r ApprovalAlertRule) EnvGateSatisfied(lookup func(string) string) bool {
	if r.envGatePinned != nil {
		return *r.envGatePinned
	}
	for _, k := range r.EnabledEnv {
		if strings.TrimSpace(lookup(strings.TrimSpace(k))) == "" {
			return false
		}
	}
	return true
}

// pinApprovalAlertEnvGates snapshots each rule's enabled_env verdict while
// connector env vars are still present in the parent process environment.
func (b *Bundle) pinApprovalAlertEnvGates(lookup func(string) string) {
	for i := range b.ApprovalAlerts {
		r := &b.ApprovalAlerts[i]
		if len(r.EnabledEnv) == 0 || r.envGatePinned != nil {
			continue
		}
		ok := r.EnvGateSatisfied(lookup)
		r.envGatePinned = &ok
	}
}

// ApprovalAlertValidationOptions controls optional bundle-context checks in
// ValidateApprovalAlertRules.
type ApprovalAlertValidationOptions struct {
	// BundleServers maps declared bundle MCP server names to their optional
	// tools allowlist (nil/empty slice means all tools allowed). When
	// CheckBundleServers is true, source:"bundle" rules must name a server in
	// BundleServers and a tool in its allowlist (when non-empty).
	BundleServers      map[string][]string
	CheckBundleServers bool
	// ResolveAuto rewrites source:"auto" to "bundle" or "remote" based on
	// BundleServers (used at manifest load time before parent env scrubbing).
	ResolveAuto bool
}

// ValidateApprovalAlertRules normalizes and validates an ordered slice of
// approval alert rules. Used by both manifest loading and the admin API so
// both surfaces enforce the exact same schema and template syntax checks.
func ValidateApprovalAlertRules(rules []ApprovalAlertRule, opts ApprovalAlertValidationOptions) error {
	if len(rules) == 0 {
		return nil
	}
	if len(rules) > MaxApprovalAlertRules {
		return fmt.Errorf("approval_alerts: at most %d rules are allowed (got %d)", MaxApprovalAlertRules, len(rules))
	}
	seen := make(map[string]bool, len(rules))
	for i := range rules {
		r := &rules[i]
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" {
			return fmt.Errorf("approval_alerts[%d]: name is required", i)
		}
		if seen[r.Name] {
			return fmt.Errorf("approval_alerts: duplicate rule name %q", r.Name)
		}
		seen[r.Name] = true

		r.Server = strings.TrimSpace(r.Server)
		if r.Server == "" {
			return fmt.Errorf("approval_alerts[%q]: server is required", r.Name)
		}
		r.Tool = strings.TrimSpace(r.Tool)
		if r.Tool == "" {
			return fmt.Errorf("approval_alerts[%q]: tool is required", r.Name)
		}
		r.Account = strings.TrimSpace(r.Account)

		src := strings.ToLower(strings.TrimSpace(r.Source))
		switch src {
		case "", ApprovalAlertSourceAuto:
			r.Source = ApprovalAlertSourceAuto
		case ApprovalAlertSourceBundle, ApprovalAlertSourceRemote:
			r.Source = src
		default:
			return fmt.Errorf("approval_alerts[%q]: unknown source %q (want auto|bundle|remote)", r.Name, r.Source)
		}

		aud := strings.ToLower(strings.TrimSpace(r.Audience))
		switch aud {
		case "", ApprovalAlertAudienceActor:
			r.Audience = ApprovalAlertAudienceActor
		case ApprovalAlertAudienceOwner, ApprovalAlertAudienceParticipants, ApprovalAlertAudienceOnce:
			r.Audience = aud
		default:
			return fmt.Errorf("approval_alerts[%q]: unknown audience %q (want actor|owner|participants|once)", r.Name, r.Audience)
		}

		if r.CooldownSeconds != nil && *r.CooldownSeconds < 0 {
			return fmt.Errorf("approval_alerts[%q]: cooldown_seconds must not be negative (got %d)", r.Name, *r.CooldownSeconds)
		}
		for idx, envName := range r.EnabledEnv {
			trimmed := strings.TrimSpace(envName)
			if trimmed == "" {
				return fmt.Errorf("approval_alerts[%q]: enabled_env contains an empty variable name", r.Name)
			}
			r.EnabledEnv[idx] = trimmed
		}
		if len(r.Args) == 0 {
			return fmt.Errorf("approval_alerts[%q]: args is required (must declare at least one tool argument)", r.Name)
		}
		if err := validateApprovalAlertTemplates(r.Name, "args", r.Args); err != nil {
			return err
		}

		if opts.CheckBundleServers {
			allowedTools, inBundle := opts.BundleServers[r.Server]
			if opts.ResolveAuto && r.Source == ApprovalAlertSourceAuto {
				// Resolve auto while MCPCatalog is intact so production parent-side
				// ScrubConnectorRuntimeDefinitions (which nils MCPCatalog) cannot
				// misroute a bundle connector like ses_outbound as remote.
				if inBundle {
					r.Source = ApprovalAlertSourceBundle
				} else {
					r.Source = ApprovalAlertSourceRemote
				}
			}
			if r.Source == ApprovalAlertSourceBundle && !inBundle {
				return fmt.Errorf("approval_alerts[%q]: source is %q but server %q is not declared in mcp_servers", r.Name, ApprovalAlertSourceBundle, r.Server)
			}
			if r.Source == ApprovalAlertSourceBundle && len(allowedTools) > 0 {
				if !slices.Contains(allowedTools, r.Tool) {
					return fmt.Errorf("approval_alerts[%q]: tool %q is not in mcp_servers[%q].tools allowlist", r.Name, r.Tool, r.Server)
				}
			}
		}
	}
	return nil
}

// validateApprovalAlerts checks every approval_alerts[] rule at bundle load
// time so a typo'd server, tool, source, or Go text/template fails
// `fleet validate-config` loudly rather than silently at runtime.
func (b *Bundle) validateApprovalAlerts() error {
	if len(b.ApprovalAlerts) == 0 {
		return nil
	}
	bundleServers := make(map[string][]string, len(b.MCPCatalog))
	for i := range b.MCPCatalog {
		bundleServers[b.MCPCatalog[i].Name] = b.MCPCatalog[i].Tools
	}
	return ValidateApprovalAlertRules(b.ApprovalAlerts, ApprovalAlertValidationOptions{
		BundleServers:      bundleServers,
		CheckBundleServers: true,
		ResolveAuto:        true,
	})
}

func validateApprovalAlertTemplates(ruleName, path string, val any) error {
	switch v := val.(type) {
	case string:
		if _, err := template.New(path).Option("missingkey=error").Parse(v); err != nil {
			return fmt.Errorf("approval_alerts[%q].%s: invalid template: %w", ruleName, path, err)
		}
	case map[string]any:
		for k, child := range v {
			if err := validateApprovalAlertTemplates(ruleName, path+"."+k, child); err != nil {
				return err
			}
		}
	case []any:
		for idx, child := range v {
			if err := validateApprovalAlertTemplates(ruleName, fmt.Sprintf("%s[%d]", path, idx), child); err != nil {
				return err
			}
		}
	}
	return nil
}
