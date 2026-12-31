package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/mcpbroker"
	"github.com/ElcanoTek/fleet/internal/ms365mcp"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/redact"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/scheduledrun"
)

const mcpBrokerBootTimeout = 60 * time.Second

// productionMCPRuntime is the parent-side, public-data-only handle to the
// credential-owning child. The client transports calls; inventory is the live
// names/uses-workspace snapshot consumed by scheduled scope construction.
type productionMCPRuntime struct {
	client                *mcpbroker.Client
	stop                  func() error
	inventory             *brokerMCPInventory
	catalog               []mcp.ServerTool
	accounts              map[string][]string
	ms365AttachmentSocket string
}

func (r *productionMCPRuntime) ms365AttachmentSocketPath() string {
	if r == nil {
		return ""
	}
	return r.ms365AttachmentSocket
}

type brokerMCPInventory struct {
	mu      sync.RWMutex
	servers map[string]scheduledrun.TaskMCPServerInfo
}

func productionMCPBrokerCommand() (*exec.Cmd, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve fleet executable for MCP broker: %w", err)
	}
	cmd := exec.CommandContext(context.Background(), executable, "mcp-broker") //nolint:gosec // executable is the running fleet binary, not request input.
	// The child logs to its stderr in the parent's format and level
	// (mcpBrokerLogConfig); its lines join the parent's log destination,
	// FLEET_LOG_FILE included.
	cmd.Stderr = logging.ChildStderr("mcp-broker")
	return cmd, nil
}

func startDefaultProductionMCPRuntime(bundle *clientconfig.Bundle, cfg *config.Config) (*productionMCPRuntime, map[string]agent.MCPServerSpec, error) {
	cmd, err := productionMCPBrokerCommand()
	if err != nil {
		return nil, nil, err
	}
	return startProductionMCPRuntime(bundle, cfg, cmd)
}

func (i *brokerMCPInventory) replace(descriptors []mcpbroker.ServerDescriptor) {
	servers := make(map[string]scheduledrun.TaskMCPServerInfo, len(descriptors))
	for _, descriptor := range descriptors {
		servers[descriptor.Name] = scheduledrun.TaskMCPServerInfo{
			UsesWorkspace: descriptor.UsesWorkspace,
			Optional:      descriptor.Optional,
			ToolAllowlist: append([]string(nil), descriptor.ToolAllowlist...),
		}
	}
	i.mu.Lock()
	i.servers = servers
	i.mu.Unlock()
}

func (i *brokerMCPInventory) snapshot() map[string]scheduledrun.TaskMCPServerInfo {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := make(map[string]scheduledrun.TaskMCPServerInfo, len(i.servers))
	for name, server := range i.servers {
		server.ToolAllowlist = append([]string(nil), server.ToolAllowlist...)
		out[name] = server
	}
	return out
}

// startProductionMCPRuntime starts and verifies the broker before removing any
// connector material from the parent. cmd.Env must remain nil so Start snapshots
// the current environment into the child; scrubbing happens only after Ping and
// public discovery succeed.
func startProductionMCPRuntime(bundle *clientconfig.Bundle, cfg *config.Config, cmd *exec.Cmd) (*productionMCPRuntime, map[string]agent.MCPServerSpec, error) {
	if bundle == nil || cfg == nil || cmd == nil {
		return nil, nil, errors.New("start MCP broker: bundle, config, and command are required")
	}
	if cmd.Env != nil {
		return nil, nil, errors.New("start MCP broker: command environment must be inherited")
	}
	if err := validateConnectorParentEnvSeparation(bundle); err != nil {
		return nil, nil, err
	}

	resolvedSpecs := agent.BuildMCPSpecs(cfg)
	publicSpecs := publicMCPServerSpecs(resolvedSpecs)

	var (
		attachmentDir    string
		attachmentSocket string
		listenerFile     *os.File
	)
	if (mcpBrokerRemoteConfigured() || strings.TrimSpace(envreg.Get("MS365_MCP_CLIENT_SECRET")) != "") && ms365mcp.ConfigFromEnv(cfg).CanMount() && len(cmd.ExtraFiles) == 0 {
		dir, mkErr := os.MkdirTemp("", "fleet-ms365-attachment-*")
		if mkErr != nil {
			return nil, nil, fmt.Errorf("start MCP broker: create ms365 attachment dir: %w", mkErr)
		}
		sockPath := filepath.Join(dir, "attachment.sock")
		ul, listenErr := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
		if listenErr != nil {
			_ = os.RemoveAll(dir)
			return nil, nil, fmt.Errorf("start MCP broker: listen ms365 attachment socket: %w", listenErr)
		}
		ul.SetUnlinkOnClose(false)
		f, fileErr := ul.File()
		_ = ul.Close()
		if fileErr != nil {
			_ = os.RemoveAll(dir)
			return nil, nil, fmt.Errorf("start MCP broker: dup ms365 attachment listener: %w", fileErr)
		}
		attachmentDir = dir
		attachmentSocket = sockPath
		listenerFile = f
		cmd.ExtraFiles = []*os.File{f}
	}
	if ms365mcp.ConfigFromEnv(cfg).Enabled() && strings.TrimSpace(envreg.Get("MS365_MCP_CLIENT_SECRET")) != "" && attachmentSocket == "" {
		return nil, nil, errors.New("start MCP broker: confidential MS365_MCP_CLIENT_SECRET requires broker attachment socket")
	}

	client, rawStop, err := mcpbroker.SpawnClient(cmd)
	if listenerFile != nil {
		_ = listenerFile.Close()
	}
	if err != nil {
		if attachmentDir != "" {
			_ = os.RemoveAll(attachmentDir)
		}
		return nil, nil, err
	}
	stop := func() error {
		stopErr := rawStop()
		if attachmentDir != "" {
			_ = os.RemoveAll(attachmentDir)
		}
		return stopErr
	}
	failed := true
	defer func() {
		if failed {
			_ = stop()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), mcpBrokerBootTimeout)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		return nil, nil, fmt.Errorf("start MCP broker: ping: %w", err)
	}
	descriptors, err := client.ListTools(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("start MCP broker: list tools: %w", err)
	}
	accounts := make(map[string][]string, len(publicSpecs))
	for name, spec := range publicSpecs {
		accounts[name], err = client.ListAccounts(ctx, name, spec.AccountVars)
		if err != nil {
			return nil, nil, fmt.Errorf("start MCP broker: list accounts for %s: %w", name, err)
		}
	}
	inventory := &brokerMCPInventory{servers: taskMCPInventoryFromResolvedSpecs(resolvedSpecs)}
	runtime := &productionMCPRuntime{
		client:                client,
		stop:                  stop,
		inventory:             inventory,
		catalog:               brokerToolCatalog(descriptors),
		accounts:              cloneToolAllowlist(accounts),
		ms365AttachmentSocket: attachmentSocket,
	}

	if err := scrubParentConnectorState(bundle, cfg, resolvedSpecs); err != nil {
		return nil, nil, err
	}
	failed = false
	return runtime, publicSpecs, nil
}

func (r *productionMCPRuntime) Close() error { return r.stop() }

// openInteractiveScope opens a chat turn's (or an approved card's) scope. user
// is the signed-in user the turn belongs to — the zero value when there is none
// (a webhook-started turn) — and becomes ScopeSpec.User for the child to
// substitute into ${FLEET_USER_EMAIL} (ADR-0087).
func (r *productionMCPRuntime) openInteractiveScope(ctx context.Context, selection agentcore.MCPSelection, policy agent.MCPScopePolicy, conversationID, workspace string, user agentcore.MCPUserIdentity) (*agent.MCPScope, error) {
	return r.openScope(ctx, selection, policy, "", conversationID, workspace, user)
}

// openTaskScope opens a scheduled run's scope. It takes no user: a task run has
// no one at the keyboard, so its ${FLEET_USER_EMAIL} keys are always dropped.
func (r *productionMCPRuntime) openTaskScope(ctx context.Context, selection agentcore.MCPSelection, policy agent.MCPScopePolicy, taskID, workspace string) (*agent.MCPScope, error) {
	return r.openScope(ctx, selection, policy, taskID, "", workspace, agentcore.MCPUserIdentity{})
}

// openRemoteOverlay asks the credential-owning child to construct one user's
// hosted-MCP overlay. Only identity and public routing names cross the process
// boundary; connection records, URLs, and credentials remain child-side.
func (r *productionMCPRuntime) openRemoteOverlay(ctx context.Context, email string, shadowed map[string]bool, sel agent.RemoteMCPSelection) (*agent.RemoteMCPOverlay, error) {
	var enabled []string
	if sel.Filter {
		enabled = sortedEnabledNames(sel.Enabled)
		if enabled == nil {
			enabled = []string{}
		}
	}
	var accounts map[string]string
	if len(sel.Accounts) > 0 {
		accounts = make(map[string]string, len(sel.Accounts))
		for name, account := range sel.Accounts {
			accounts[name] = account
		}
	}
	// The run's network posture crosses as plain data: the child's saved
	// browser connectors follow it (ADR-0127).
	posture, allowlist := sel.Egress.Posture()
	scope, err := r.client.OpenScope(ctx, mcpbroker.ScopeSpec{Remote: &mcpbroker.RemoteScopeSpec{
		UserEmail:           email,
		FilterEnabled:       sel.Filter,
		Enabled:             enabled,
		Shadowed:            sortedEnabledNames(shadowed),
		Accounts:            accounts,
		Exact:               sel.Exact,
		HostEgress:          posture,
		HostEgressAllowlist: allowlist,
	}})
	if err != nil {
		return nil, err
	}
	tools := scope.Tools()
	servers := make(map[string]bool, len(tools))
	for _, tool := range tools {
		servers[tool.Server] = true
	}
	return &agent.RemoteMCPOverlay{
		Broker:          scope,
		Catalog:         brokerToolCatalog(tools),
		Servers:         servers,
		CloseScope:      scope.Close,
		OpenCtx:         ctx,
		Skipped:         scope.Skipped(),
		SkipReasons:     scope.SkipReasons(),
		SkippedSeats:    scope.SkippedSeats(),
		ConnectFailures: scope.ConnectFailures(),
	}, nil
}

func sortedEnabledNames(enabled map[string]bool) []string {
	names := make([]string, 0, len(enabled))
	for name, on := range enabled {
		if on {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (r *productionMCPRuntime) openScope(ctx context.Context, selection agentcore.MCPSelection, policy agent.MCPScopePolicy, taskID, conversationID, workspace string, user agentcore.MCPUserIdentity) (*agent.MCPScope, error) {
	choices := make([]mcpbroker.ScopeChoice, 0, len(selection))
	for _, choice := range selection {
		choices = append(choices, mcpbroker.ScopeChoice{Server: choice.Server, Account: choice.Account})
	}
	scope, err := r.client.OpenScope(ctx, mcpbroker.ScopeSpec{
		Selection: choices,
		TaskID:    taskID,
		Workspace: workspace,
		User:      brokerScopeUser(taskID, user),
		Policy:    brokerScopePolicy(policy),

		ConversationID: conversationID,
	})
	if err != nil {
		return nil, err
	}
	return &agent.MCPScope{Broker: scope, Catalog: brokerToolCatalog(scope.Tools()), Close: scope.Close, ConnectFailures: scope.ConnectFailures()}, nil
}

// brokerScopeUser is the wire form of an interactive scope's signed-in user:
// nil when there is none, and ALWAYS nil for a task scope, so a scheduled run
// cannot carry a person's identity even if a caller passed one (the child
// refuses a task scope with a user too — this keeps the parent from sending
// one). Only an email that passes validation crosses.
func brokerScopeUser(taskID string, user agentcore.MCPUserIdentity) *mcpbroker.ScopeUser {
	if taskID != "" {
		return nil
	}
	user = user.Sanitized()
	if user.IsZero() {
		return nil
	}
	return &mcpbroker.ScopeUser{Email: user.Email}
}

// brokerScopePolicy serializes the parent's effective gates for the credential
// owner. Only public names cross: server names, tool names, and account labels.
// A run with no narrowing at all sends no policy, which the child reads as
// "apply your own bundle allowlist and nothing more".
func brokerScopePolicy(policy agent.MCPScopePolicy) *mcpbroker.ScopePolicy {
	out := &mcpbroker.ScopePolicy{}
	if len(policy.ToolAllowlist) > 0 {
		out.Tools = make(map[string][]string, len(policy.ToolAllowlist))
		for server, tools := range policy.ToolAllowlist {
			if len(tools) > 0 {
				out.Tools[server] = append([]string(nil), tools...)
			}
		}
	}
	if policy.CredentialAllowlist != nil {
		// Explicit, because a nil allowlist ("inherit global") and an empty one
		// ("deny every call") are different answers (#184).
		out.RestrictCredentials = true
		out.Credentials = make([]mcpbroker.ScopeChoice, 0, len(policy.CredentialAllowlist))
		for _, entry := range policy.CredentialAllowlist {
			out.Credentials = append(out.Credentials, mcpbroker.ScopeChoice{Server: entry.Server, Account: entry.Account})
		}
	}
	// The inbound delegation depth (#1368) is a narrowing too: a delegated
	// task's a2a peer tools must refuse past the ceiling in the child, which
	// has no other source for the task row's depth.
	out.A2ADepth = policy.A2ADepth
	if len(out.Tools) == 0 && !out.RestrictCredentials && out.A2ADepth == 0 {
		return nil
	}
	return out
}

func (r *productionMCPRuntime) reload(ctx context.Context) (*agent.MCPReloadResult, error) {
	if err := ms365mcp.ReloadActiveHandlerFromEnv(); err != nil {
		logging.From(ctx).Warn("mcp-runtime: failed to reload public ms365_tools.json catalog", "err", safe.LogSafe(err.Error()))
	}
	result, err := r.client.Reload(ctx)
	if err != nil {
		return nil, err
	}
	r.inventory.replace(result.Servers)
	return &agent.MCPReloadResult{
		Summary: mcp.ReloadSummary{
			Added:     append([]string(nil), result.Summary.Added...),
			Removed:   append([]string(nil), result.Summary.Removed...),
			Restarted: append([]string(nil), result.Summary.Restarted...),
			Unchanged: append([]string(nil), result.Summary.Unchanged...),
		},
		Catalog:    brokerToolCatalog(result.Tools),
		Accounts:   cloneToolAllowlist(result.Accounts),
		Specs:      publicSpecsFromDescriptors(result.Servers),
		Connectors: connectorMetaFromDescriptors(result.Connectors),
	}, nil
}

// connectorMetaFromDescriptors maps the child's public connector metadata;
// nil (an older child, or a test reloader) keeps the previous snapshot.
func connectorMetaFromDescriptors(descriptors []mcpbroker.ConnectorDescriptor) []clientconfig.ConnectorMeta {
	if descriptors == nil {
		return nil
	}
	out := make([]clientconfig.ConnectorMeta, 0, len(descriptors))
	for _, d := range descriptors {
		out = append(out, clientconfig.ConnectorMeta{
			Name:        d.Name,
			DisplayName: d.DisplayName,
			Description: d.Description,
			Category:    d.Category,
			Optional:    d.Optional,
			Configured:  d.Configured,
			Tools:       append([]string(nil), d.Tools...),
		})
	}
	return out
}

func brokerToolCatalog(descriptors []mcpbroker.ToolDescriptor) []mcp.ServerTool {
	out := make([]mcp.ServerTool, 0, len(descriptors))
	for _, descriptor := range descriptors {
		out = append(out, mcp.ServerTool{
			ServerName:    descriptor.Server,
			CatalogServer: descriptor.CatalogServer,
			Tool: mcp.Tool{
				Name:        descriptor.Tool,
				Description: descriptor.Description,
				InputSchema: descriptor.InputSchema,
				Critical:    descriptor.Critical,
			},
		})
	}
	return out
}

func publicSpecsFromDescriptors(descriptors []mcpbroker.ServerDescriptor) map[string]agent.MCPServerSpec {
	out := make(map[string]agent.MCPServerSpec, len(descriptors))
	for _, descriptor := range descriptors {
		out[descriptor.Name] = agent.MCPServerSpec{
			Enabled:          true,
			ToolAllowlist:    append([]string(nil), descriptor.ToolAllowlist...),
			AccountVars:      append([]string(nil), descriptor.AccountVars...),
			Optional:         descriptor.Optional,
			DisplayName:      descriptor.DisplayName,
			Description:      descriptor.Description,
			Beta:             descriptor.Beta,
			EnabledByDefault: descriptor.EnabledByDefault,
			DataSources:      append([]string(nil), descriptor.DataSources...),
		}
	}
	return out
}

func publicMCPServerSpecs(src map[string]agent.MCPServerSpec) map[string]agent.MCPServerSpec {
	out := make(map[string]agent.MCPServerSpec, len(src))
	for name, spec := range src {
		if !spec.Enabled {
			continue
		}
		out[name] = agent.MCPServerSpec{
			Enabled:          true,
			ToolAllowlist:    append([]string(nil), spec.ToolAllowlist...),
			AccountVars:      append([]string(nil), spec.AccountVars...),
			Optional:         spec.Optional,
			DisplayName:      spec.DisplayName,
			Description:      spec.Description,
			Beta:             spec.Beta,
			EnabledByDefault: spec.EnabledByDefault,
			DataSources:      append([]string(nil), spec.DataSources...),
		}
	}
	return out
}

func taskMCPInventoryFromResolvedSpecs(src map[string]agent.MCPServerSpec) map[string]scheduledrun.TaskMCPServerInfo {
	out := make(map[string]scheduledrun.TaskMCPServerInfo, len(src))
	for name, spec := range src {
		if spec.Enabled {
			out[name] = scheduledrun.TaskMCPServerInfo{
				UsesWorkspace: agentcore.EnvReferencesWorkspace(spec.Env),
				Optional:      spec.Optional,
				ToolAllowlist: append([]string(nil), spec.ToolAllowlist...),
			}
		}
	}
	return out
}

func validateConnectorParentEnvSeparation(bundle *clientconfig.Bundle) error {
	n := len(connectorParentEnvOverlap(bundle))
	if n > 0 {
		// Count only: the overlapping names can be provider api_key_env
		// metadata (or a pasted credential in an invalid manifest). Putting
		// them on the returned error re-taints log.Fatalf even when Error()
		// never prints them (CodeQL alert #179).
		return fmt.Errorf("connector environment overlaps parent-owned configuration (%s); separate connector env/account variables from provider api_key_env and fleet runtime variables", plural.Count(n, "field", "fields"))
	}
	return nil
}

// connectorParentEnvOverlap returns the colliding names for tests. Boot and
// broker logs must use validateConnectorParentEnvSeparation, which reports
// only the count.
func connectorParentEnvOverlap(bundle *clientconfig.Bundle) []string {
	parent := map[string]bool{}
	parentNames := parentOwnedRuntimeEnvNames(bundle)
	for _, name := range parentNames {
		parent[strings.ToUpper(strings.TrimSpace(name))] = true
	}
	isParent := func(name string) bool {
		upper := strings.ToUpper(strings.TrimSpace(name))
		if parent[upper] {
			return true
		}
		// CUTLASS_ is deliberately NOT a blanket parent-owned prefix: fleet's
		// own connector contract (internal/agentcore/mcp_workspace.go) hands
		// CUTLASS_RUN_WORKDIR / CUTLASS_MOC_TASK_ID / CUTLASS_REPORT_DIR /
		// CUTLASS_INPUT_DIR to cutlass-family MCP servers as bundle-declared
		// wire keys, and operators pass knobs like CUTLASS_ALLOWED_DIRS through
		// to connectors. The CUTLASS_* names the parent runtime itself resolves
		// are derived in parentOwnedRuntimeEnvNames instead.
		for _, prefix := range []string{"FLEET_", "CHAT_", "DB_", "OPENROUTER_"} {
			if strings.HasPrefix(upper, prefix) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	var overlap []string
	for _, name := range bundle.ConnectorEnvVarNames() {
		if isParent(name) && !seen[name] {
			seen[name] = true
			overlap = append(overlap, name)
		}
	}
	for _, base := range bundle.ConnectorAccountEnvVarNames() {
		if isParent(base) && !seen[base] {
			seen[base] = true
			overlap = append(overlap, base)
		}
		prefix := strings.ToUpper(strings.TrimSpace(base)) + "_"
		for _, parentName := range parentNames {
			upper := strings.ToUpper(strings.TrimSpace(parentName))
			if strings.HasPrefix(upper, prefix) && validAccountEnvSuffix(strings.TrimPrefix(upper, prefix)) && !seen[parentName] {
				seen[parentName] = true
				overlap = append(overlap, parentName)
			}
		}
	}
	// Include concrete account-suffixed keys that this boot would scrub. Their
	// base is a connector subprocess env key rather than necessarily a ${VAR}
	// source name, so the raw-reference inventory alone cannot detect overlap.
	for _, name := range bundle.ConnectorEnvironmentKeys(os.Environ()) {
		if isParent(name) && !seen[name] {
			seen[name] = true
			overlap = append(overlap, name)
		}
	}
	sort.Strings(overlap)
	return overlap
}

func validAccountEnvSuffix(suffix string) bool {
	if suffix == "" {
		return false
	}
	for _, r := range suffix {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func parentOwnedRuntimeEnvNames(bundle *clientconfig.Bundle) []string {
	names := []string{
		"FLEET_ENV_FILE", clientconfig.EnvDir,
		// FLEET_SERVER_TOKEN is retired (ADR-0108) but still stripped: a
		// stale line in the env file reaches the process all the same.
		"OPENROUTER_API_KEY", "FLEET_SERVER_TOKEN", "ADMIN_API_KEY",
		"DATABASE_URL", "DB_PASSWORD",
		"TAVILY_API_KEY", "BROWSERBASE_API_KEY", "FLEET_SMTP_PASSWORD", "FLEET_WEBHOOK_SECRET", "FLEET_VAPID_PRIVATE_KEY",
		"FLEET_SLACK_BOT_TOKEN", "FLEET_SLACK_SIGNING_SECRET", "FLEET_TEAMS_CLIENT_SECRET",
		// Retired (ADR-0096, ADR-0098) but still stripped: systemd hands a
		// stale value in the env file to the process all the same.
		"FLEET_ACCOUNT_EVENTS_URL", "FLEET_ACCOUNT_EVENTS_SECRET",
		"FLEET_CHAT_DATABASE_URL", "FLEET_SCHED_DATABASE_URL", "SCHED_DATABASE_URL",
		"FLEET_MCP_OAUTH_ENCRYPTION_KEY", "FLEET_LOG_ARCHIVE_ENCRYPTION_KEY",
		"MS365_MCP_CLIENT_ID", "MS365_MCP_TENANT_ID",
		"MS365_MCP_PUBLIC_URL", "MS365_MCP_ALIASES", "MS365_MCP_ALLOWED_REDIRECT_URIS",
		"MS365_MCP_ATTACHMENT_URL_TTL_S",
		// Scheduled-task inputs the boot loader reads, and the canonical
		// CUTLASS_ image keys.
		"FLEET_TASK_MODEL", "FLEET_TASK_FALLBACK_MODEL",
		"CUTLASS_IMAGE_OUTPUT", "CUTLASS_IMAGE_MODEL",
		// Knobs the parent still resolves after broker boot: config reload
		// watches or re-applies the first group (internal/config/reload.go);
		// the second group is read lazily per run (config.lookupFleet,
		// agentcore.fleetEnv).
		"FLEET_SERVER_ADDR", "FLEET_MAX_CONCURRENT_AGENTS",
		"FLEET_TEMPERATURE", "FLEET_MAX_COST_USD", "FLEET_MAX_TOTAL_TOKENS", "FLEET_MAX_ITERATIONS",
		"FLEET_LOG_FILE", "FLEET_WORKSPACE_ROOT", "FLEET_RETRY_MAX_ATTEMPTS",
		"FLEET_DISABLE_OPENROUTER_MODELS", "FLEET_DISABLE_PROMPT_CACHE",
		"FLEET_OPENROUTER_BASE_URL", "FLEET_MODEL_CACHE_TTL_MINUTES",
		"FLEET_CONTEXT_PRESSURE_WARN_THRESHOLD", "FLEET_CONTEXT_COMPACTION_THRESHOLD",
		"FLEET_SCHEDULED_AUTO_COMPACT",
		// Process/runtime inputs still read after broker boot. A connector cannot
		// claim one of these because removing it would mutate parent behavior.
		"HOME", "PATH", "TMPDIR", "SHELL", "USER", "LANG", "TZ", "NOTIFY_SOCKET",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR",
		"LLM_MAX_TOKENS", "SYSTEM_PROMPT",
		// The default-persona knobs resolve through FLEET_ AND their bare
		// historical spelling (config.getenvFleetOrBare), so both forms are
		// enumerated.
		"FLEET_PERSONA", "PERSONA", "FLEET_PERSONA_DEFAULT", "PERSONA_DEFAULT",
		"MAX_ITERATIONS", "LOG_LEVEL", "DEBUG", "VERBOSE",
	}
	if bundle != nil {
		names = append(names, bundle.WebhookSecretEnvNames()...)
		for _, provider := range bundle.Providers {
			names = append(names, provider.APIKeyEnv)
		}
	}
	// Every name is protected in its removed CHAT_/CUTLASS_ spellings too
	// (ADR-0106): fleet no longer reads them, but a box that still carries
	// one holds the same value (a server token, a DSN), which must not reach
	// a connector that claims it. The CUTLASS_ prefix as a whole must stay
	// claimable by bundles (the connector wire contract — see the isParent
	// comment above), so those spellings are derived per name from the
	// registry's prefix list, never hand-enumerated.
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, envreg.RetiredSpellings(name)...)
	}
	return out
}

func scrubParentConnectorState(bundle *clientconfig.Bundle, cfg *config.Config, resolvedSpecs map[string]agent.MCPServerSpec) error {
	// Before the unset below: which connectors are configured is read from
	// this environment.
	bundle.PinConnectorMetadata()
	reloadExcluded := append(bundle.ConnectorEnvVarNames(), bundle.ConnectorAccountEnvVarNames()...)
	reloadExcluded = append(reloadExcluded, "MS365_MCP_CLIENT_SECRET")
	if err := cfg.ExcludeEnvVarsFromReload(reloadExcluded...); err != nil {
		return fmt.Errorf("exclude connector environment from parent reload: %w", err)
	}
	keys := bundle.ConnectorEnvironmentKeys(os.Environ())
	keys = append(keys, "MS365_MCP_CLIENT_SECRET")
	var errs []error
	for _, key := range keys {
		// Hand the VALUE to the tool-output scrubber before it becomes
		// unreachable. agentcore's redactor snapshots os.Environ() lazily, on the
		// first tool output, which is long after this loop — so without this the
		// literal set held no connector secret at all, and a connector echoing
		// its own credential back in a tool result was caught only if the value
		// happened to match one of internal/redact's shape patterns. A novel bare
		// token would have reached the model context, the SSE stream and the
		// session log.
		//
		// This does not weaken the divestment below or re-expose anything: the
		// value is kept solely as a redaction target and is never emitted. It is
		// the backstop for what comes BACK across the broker boundary, which the
		// boundary itself cannot police.
		//
		// A filesystem path under a non-credential name is the exception: it is
		// configuration, not a secret. CUTLASS_ALLOWED_DIRS holds the workspace
		// root, and as a literal it turned every run-folder path in a tool
		// result into "[REDACTED]/mcp-runs/task-…", which the model then passed
		// back to tools that needed the real folder.
		if value := envreg.Unregistered(key); redact.IsSecretEnvName(key) || !redact.IsPathListValue(value) {
			agentcore.RegisterSecretLiteral(value)
		}
		if err := os.Unsetenv(key); err != nil {
			errs = append(errs, fmt.Errorf("unset connector environment %s: %w", key, err))
		}
	}
	for name := range resolvedSpecs {
		resolvedSpecs[name] = agent.MCPServerSpec{}
		delete(resolvedSpecs, name)
	}
	for name := range cfg.MCPServers {
		cfg.MCPServers[name] = config.MCPServerConfig{}
		delete(cfg.MCPServers, name)
	}
	for i := range cfg.HTTPTools {
		cfg.HTTPTools[i] = config.HTTPToolConfig{}
	}
	for i := range cfg.A2APeers {
		cfg.A2APeers[i] = config.A2APeerConfig{}
	}
	cfg.MCPServers = nil
	cfg.HTTPTools = nil
	cfg.A2APeers = nil
	bundle.ScrubConnectorRuntimeDefinitions()
	return errors.Join(errs...)
}
