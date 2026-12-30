package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/tools"
)

const fakeProductionBrokerScript = `
import json, os, sys
for line in sys.stdin:
    req = json.loads(line)
    method = req.get("method")
    resp = {"id": req.get("id")}
    if method == "ping" and os.environ.get("CONNECTOR_TOKEN") != "child-secret":
        resp["err"] = "connector environment was not inherited"
    elif method == "list_tools":
        resp["tools"] = [{"server":"demo","tool":"lookup","description":"lookup","inputSchema":{"type":"object"}}]
    elif method == "list_accounts":
        resp["accounts"] = ["blue"]
    elif method == "scope_open":
        spec = req.get("scopeSpec", {})
        remote = spec.get("remote")
        if remote is not None:
            if remote == {"userEmail":"scheduled@example.com", "shadowed":["demo"], "hostEgress":"sealed"}:
                resp["scope"] = "scheduled-remote-scope"
            elif remote != {"userEmail":"user@example.com", "filterEnabled":True, "enabled":["alpha","zeta"], "shadowed":["base","demo"], "hostEgress":"allowlisted", "hostEgressAllowlist":["portal.example.com"]}:
                resp["err"] = "remote scope metadata mismatch"
            else:
                resp["scope"] = "remote-scope"
                resp["tools"] = [{"server":"hosted","tool":"search","inputSchema":{"type":"object"}}]
                resp["skipped"] = [{"name":"needs-login","reason":"needs_reauth"}]
        elif spec.get("taskId") != "task-123" or spec.get("workspace") != "/workspace" or spec.get("selection") != [{"server":"demo","account":"blue"}]:
            resp["err"] = "scope metadata mismatch"
        else:
            resp["scope"] = "scope-1"
            resp["tools"] = [{"server":"demo","tool":"scoped_lookup","inputSchema":{"type":"object"}}]
    elif method == "call":
        if req.get("scope") != "remote-scope" or req.get("server") != "hosted" or req.get("tool") != "search":
            resp["err"] = "remote call routing mismatch"
        else:
            resp["text"] = "remote result"
    elif method == "reload":
        resp["reload"] = {
            "summary": {"added":["future"], "removed":["demo"], "restarted":[], "unchanged":[]},
            "tools": [{"server":"future","tool":"fresh_lookup","inputSchema":{"type":"object"}}],
            "accounts": {"future":["green"]},
            "servers": [{"name":"future", "toolAllowlist":["fresh_lookup"], "accountVars":["TOKEN"], "optional":True, "usesWorkspace":True}]
        }
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`

func TestStartProductionMCPRuntime_InheritsThenScrubsParent(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
	t.Setenv("CONNECTOR_TOKEN", "child-secret")
	t.Setenv("TOKEN_BLUE", "account-secret")
	t.Setenv("MODEL_KEY", "parent-model-secret")
	bundleDir := mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      TOKEN: "${CONNECTOR_TOKEN}"
      WORK: "${FLEET_WORKSPACE}"
    tools: [lookup]
    account_vars: [TOKEN]
`)
	bundle, err := clientconfig.Load(bundleDir)
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	bundle.Providers = []clientconfig.ProviderDef{{Name: "models", Type: "openai", APIKeyEnv: "MODEL_KEY"}}
	cfg := &config.Config{
		MCPServers: bundle.MCPServerConfigs(),
		HTTPTools:  []config.HTTPToolConfig{{Name: "sensitive", Headers: map[string]string{"Authorization": "secret"}}},
	}
	cmd := exec.Command("python3", "-u", "-c", fakeProductionBrokerScript)
	cmd.Stderr = os.Stderr

	runtime, specs, err := startProductionMCPRuntime(bundle, cfg, cmd)
	if err != nil {
		t.Fatalf("startProductionMCPRuntime: %v", err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	if os.Getenv("CONNECTOR_TOKEN") != "" || os.Getenv("TOKEN_BLUE") != "" {
		t.Fatalf("connector environment survived scrub: base=%q account=%q", os.Getenv("CONNECTOR_TOKEN"), os.Getenv("TOKEN_BLUE"))
	}
	if os.Getenv("MODEL_KEY") != "parent-model-secret" {
		t.Fatal("parent-owned provider credential was scrubbed")
	}
	if cfg.MCPServers != nil || cfg.HTTPTools != nil || bundle.MCPCatalog != nil || bundle.HTTPTools != nil {
		t.Fatalf("resolved connector state survived: cfg=%+v bundle_servers=%+v bundle_tools=%+v", cfg.MCPServers, bundle.MCPCatalog, bundle.HTTPTools)
	}
	if len(runtime.catalog) != 1 || runtime.catalog[0].ServerName != "demo" || runtime.catalog[0].Tool.Name != "lookup" {
		t.Fatalf("public catalog = %+v", runtime.catalog)
	}
	if !slices.Equal(runtime.accounts["demo"], []string{"blue"}) {
		t.Fatalf("public accounts = %+v", runtime.accounts)
	}
	if len(specs) != 1 || specs["demo"].Command != "" || specs["demo"].Env != nil || specs["demo"].Headers != nil || specs["demo"].URL != "" {
		t.Fatalf("parent specs retained credential-bearing fields: %+v", specs)
	}
	if !runtime.inventory.snapshot()["demo"].UsesWorkspace {
		t.Fatal("public scheduled inventory lost uses-workspace metadata")
	}
	if runtime.inventory.snapshot()["demo"].Optional {
		t.Fatal("public scheduled inventory misclassified always-on demo as optional")
	}
	if !slices.Equal(runtime.inventory.snapshot()["demo"].ToolAllowlist, []string{"lookup"}) {
		t.Fatalf("public scheduled inventory lost the Gate-2 tool allowlist after scrub: %+v", runtime.inventory.snapshot()["demo"])
	}
	if err := runtime.client.Ping(context.Background()); err != nil {
		t.Fatalf("child lost inherited environment after parent scrub: %v", err)
	}
	scope, err := runtime.openTaskScope(context.Background(), agentcore.MCPSelection{{Server: "demo", Account: "blue"}}, agent.MCPScopePolicy{}, "task-123", "/workspace")
	if err != nil {
		t.Fatalf("open task scope: %v", err)
	}
	if len(scope.Catalog) != 1 || scope.Catalog[0].Tool.Name != "scoped_lookup" {
		t.Fatalf("scoped catalog = %+v", scope.Catalog)
	}
	if err := scope.Close(context.Background()); err != nil {
		t.Fatalf("close task scope: %v", err)
	}
	assertProductionRemoteOverlay(t, runtime)
	assertProductionReload(t, runtime)
}

func assertProductionReload(t *testing.T, runtime *productionMCPRuntime) {
	t.Helper()
	reloaded, err := runtime.reload(context.Background())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(reloaded.Catalog) != 1 || reloaded.Catalog[0].ServerName != "future" ||
		!slices.Equal(reloaded.Accounts["future"], []string{"green"}) ||
		!reloaded.Specs["future"].Optional || reloaded.Specs["future"].Env != nil {
		t.Fatalf("public reload result = %+v", reloaded)
	}
	if inventory := runtime.inventory.snapshot(); len(inventory) != 1 || !inventory["future"].UsesWorkspace ||
		!inventory["future"].Optional ||
		!slices.Equal(inventory["future"].ToolAllowlist, []string{"fresh_lookup"}) {
		t.Fatalf("live inventory after reload = %+v", inventory)
	}
}

func assertProductionRemoteOverlay(t *testing.T, runtime *productionMCPRuntime) {
	t.Helper()
	remote, err := runtime.openRemoteOverlay(
		context.Background(),
		"user@example.com",
		map[string]bool{"demo": true, "ignored": false, "base": true},
		// The run's network posture crosses to the child, whose saved browser
		// connectors follow it (ADR-0127); the scheduled selection below
		// leaves it zero, which crosses as sealed.
		agent.RemoteMCPSelection{
			Filter:  true,
			Enabled: map[string]bool{"zeta": true, "off": false, "alpha": true},
			Egress:  tools.HostEgressFor(false, sandbox.NetworkModeAllowlisted, []string{"portal.example.com"}),
		},
	)
	if err != nil {
		t.Fatalf("open remote overlay: %v", err)
	}
	if err := remote.Validate(); err != nil {
		t.Fatalf("validate remote overlay: %v", err)
	}
	if len(remote.Catalog) != 1 || remote.Catalog[0].ServerName != "hosted" ||
		remote.Catalog[0].Tool.Name != "search" || !remote.Servers["hosted"] ||
		!slices.Equal(remote.Skipped, []string{"needs-login"}) ||
		remote.SkipReason("needs-login") != agent.SkipReasonNeedsReauth {
		t.Fatalf("remote overlay = %+v", remote)
	}
	text, isError, err := remote.Broker.CallMCP(context.Background(), "hosted", "search", map[string]any{"q": "fleet"})
	if err != nil || isError || text != "remote result" {
		t.Fatalf("remote call = (%q, %v, %v)", text, isError, err)
	}
	remote.Close()
	scheduledRemote, err := runtime.openRemoteOverlay(
		context.Background(),
		"scheduled@example.com",
		map[string]bool{"demo": true},
		agent.RemoteMCPAllConnected,
	)
	if err != nil {
		t.Fatalf("open scheduled remote overlay: %v", err)
	}
	if scheduledRemote.Active() || scheduledRemote.Servers == nil {
		t.Fatalf("empty scheduled remote overlay = %+v", scheduledRemote)
	}
	scheduledRemote.Close()
}

func TestProductionRemoteMCPOverlayOpenerGatesFeature(t *testing.T) {
	runtime := &productionMCPRuntime{}
	if opener := productionRemoteMCPOverlayOpener(nil, runtime); opener != nil {
		t.Fatal("disabled remote MCP produced an overlay opener")
	}
	if opener := productionRemoteMCPOverlayOpener(new(remotemcp.Service), nil); opener != nil {
		t.Fatal("missing broker runtime produced an overlay opener")
	}
	if opener := productionRemoteMCPOverlayOpener(new(remotemcp.Service), runtime); opener == nil {
		t.Fatal("enabled remote MCP did not produce an overlay opener")
	}
}

func TestValidateConnectorParentEnvSeparation_AllowsCutlassConnectorWireKeys(t *testing.T) {
	t.Setenv("CUTLASS_ALLOWED_DIRS", "/srv/drops")
	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: sendgrid
    type: stdio
    command: /bin/true
    env:
      CUTLASS_MOC_TASK_ID: "${FLEET_TASK_ID}"
      CUTLASS_ALLOWED_DIRS: "${CUTLASS_ALLOWED_DIRS}"
      CUTLASS_RUN_WORKDIR: "${FLEET_WORKSPACE}"
      CUTLASS_USER_AGENT: "${CUTLASS_USER_AGENT}"
      CUTLASS_REPORT_DIR: "${CUTLASS_REPORT_DIR}"
      CUTLASS_INPUT_DIR: "${FLEET_WORKSPACE}/inputs"
    optional_env:
      - CUTLASS_ALLOWED_DIRS
      - CUTLASS_RUN_WORKDIR
      - CUTLASS_MOC_TASK_ID
`))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	if err := validateConnectorParentEnvSeparation(bundle); err != nil {
		t.Fatalf("cutlass-family connector wire keys refused: %v", err)
	}
}

func TestValidateConnectorParentEnvSeparation_RejectsParentOwnedCutlassNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"CUTLASS_TASK_MODEL", "CUTLASS_LOG_FILE", "CUTLASS_RETRY_MAX_ATTEMPTS",
		// Removed (ADR-0106) spellings of names the parent resolves after
		// broker boot: the shared server auth secret plus the per-run
		// lookups (config.lookupFleet, agentcore.fleetEnv). A stale copy on
		// a box holds the same value, so a connector may not claim it.
		"CUTLASS_SERVER_TOKEN",
		"CUTLASS_OPENROUTER_BASE_URL", "CUTLASS_MODEL_CACHE_TTL_MINUTES",
		"CUTLASS_CONTEXT_PRESSURE_WARN_THRESHOLD", "CUTLASS_CONTEXT_COMPACTION_THRESHOLD",
		"CUTLASS_SCHEDULED_AUTO_COMPACT", "CUTLASS_MAX_ITERATIONS",
	} {
		t.Run(name, func(t *testing.T) {
			bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      WIRE_KEY: "${`+name+`}"
`))
			if err != nil {
				t.Fatalf("load bundle: %v", err)
			}
			requireOverlap(t, bundle, name)
		})
	}
}

// Walks the whole parent-owned enumeration: every FLEET_ name and its removed
// CHAT_/CUTLASS_ spellings (envreg.RetiredSpellings) must be refused, so a
// name added to the enumeration later cannot silently escape in a stale
// legacy spelling.
func TestValidateConnectorParentEnvSeparation_RefusesEveryAliasSpelling(t *testing.T) {
	t.Parallel()

	spellings := map[string]bool{}
	var refs strings.Builder
	for _, name := range parentOwnedRuntimeEnvNames(nil) {
		for _, spelling := range envreg.RetiredSpellings(name) {
			if spellings[spelling] {
				continue
			}
			// The bare ${FLEET_WORKSPACE_ROOT} is a RESERVED spawn-time token
			// (agentcore.WorkspaceRootEnvToken): a bundle writing it is not
			// claiming the operator's variable — fleet substitutes the token
			// at launch and the loader keeps the name out of
			// ConnectorEnvVarNames — so it is the one parent-owned spelling
			// that must NOT be refused (pinned separately below). Its
			// CHAT_/CUTLASS_ spellings are ordinary claims and still are.
			if spelling == "FLEET_WORKSPACE_ROOT" {
				continue
			}
			spellings[spelling] = true
			fmt.Fprintf(&refs, "      WIRE_KEY_%d: \"${%s}\"\n", len(spellings), spelling)
		}
	}
	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
`+refs.String()))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	err = validateConnectorParentEnvSeparation(bundle)
	if err == nil {
		t.Fatal("bundle claiming every parent-owned spelling validated")
	}
	list := overlapNames(t, bundle)
	refused := map[string]bool{}
	for _, name := range strings.Split(list, ", ") {
		refused[name] = true
	}
	for spelling := range spellings {
		if !refused[spelling] {
			t.Errorf("alias spelling %s of a parent-owned name was not refused", spelling)
		}
		if strings.Contains(err.Error(), spelling) {
			t.Errorf("loggable overlap error echoed alias spelling %s: %v", spelling, err)
		}
	}
}

// TestValidateConnectorParentEnvSeparation_AdmitsReservedWorkspaceRootToken:
// the bare reserved token is substituted by fleet at spawn, never read from or
// scrubbed out of the parent env, so a connector allowlisting the workspace
// root through it is not an overlap — while the alias spellings of the same
// knob remain ordinary (refused) claims.
func TestValidateConnectorParentEnvSeparation_AdmitsReservedWorkspaceRootToken(t *testing.T) {
	t.Parallel()

	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: mailer
    type: stdio
    command: /bin/true
    always: true
    env:
      CUTLASS_ALLOWED_DIRS: "${CUTLASS_ALLOWED_DIRS}:${FLEET_WORKSPACE_ROOT}"
      CUTLASS_RUN_WORKDIR: "${FLEET_WORKSPACE}"
`))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	if err := validateConnectorParentEnvSeparation(bundle); err != nil {
		t.Fatalf("reserved ${FLEET_WORKSPACE_ROOT} token must not read as a parent-env claim: %v", err)
	}
	for _, alias := range []string{"CHAT_WORKSPACE_ROOT", "CUTLASS_WORKSPACE_ROOT"} {
		aliased, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: mailer
    type: stdio
    command: /bin/true
    always: true
    env:
      CUTLASS_ALLOWED_DIRS: "${`+alias+`}"
`))
		if err != nil {
			t.Fatalf("load bundle: %v", err)
		}
		requireOverlap(t, aliased, alias)
	}
}

func TestValidateConnectorParentEnvSeparation(t *testing.T) {
	t.Setenv("MODEL_KEY", "placeholder")
	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      TOKEN: "${MODEL_KEY}"
providers:
  - name: models
    type: openai
    api_key_env: MODEL_KEY
`))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	err = requireOverlap(t, bundle, "MODEL_KEY")
	if strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("overlap error echoed env value: %v", err)
	}
}

func TestValidateConnectorParentEnvSeparation_RejectsRuntimeAndAccountOverlap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		manifest string
		prepare  func(*clientconfig.Bundle)
		want     string
	}{
		{
			name: "runtime environment",
			manifest: `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      CONNECTOR_HOME: "${HOME}"
`,
			want: "HOME",
		},
		{
			name: "account-suffixed provider key",
			manifest: `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      MODEL_KEY: "${CONNECTOR_TOKEN:-default}"
`,
			prepare: func(bundle *clientconfig.Bundle) {
				bundle.Providers = []clientconfig.ProviderDef{{Name: "models", Type: "openai", APIKeyEnv: "MODEL_KEY_BLUE"}}
			},
			want: "MODEL_KEY_BLUE",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bundle, err := clientconfig.Load(mcpTestBundle(t, tt.manifest))
			if err != nil {
				t.Fatalf("load bundle: %v", err)
			}
			if tt.prepare != nil {
				tt.prepare(bundle)
			}
			requireOverlap(t, bundle, tt.want)
		})
	}
}

// TestScrubParentConnectorState_LeavesPathsReadable pins the Bob's Discount
// Furniture refresh failure: CUTLASS_ALLOWED_DIRS carries the workspace root,
// and registering it as a secret literal masked every run-folder path in tool
// output. A path under a non-credential name stays readable; a credential, and
// a path under a credential-shaped name, are still scrubbed.
func TestScrubParentConnectorState_LeavesPathsReadable(t *testing.T) {
	t.Setenv("SCRUBTEST_ALLOWED_DIRS", "/srv/scrubtest-workspace")
	t.Setenv("SCRUBTEST_CERT_KEY", "/srv/scrubtest-keys/client.pem")
	t.Setenv("SCRUBTEST_TOKEN", "scrubtest-novel-credential-41f7")
	bundleDir := mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      DIRS: "${SCRUBTEST_ALLOWED_DIRS}"
      CERT: "${SCRUBTEST_CERT_KEY}"
      TOKEN: "${SCRUBTEST_TOKEN}"
    tools: [lookup]
`)
	bundle, err := clientconfig.Load(bundleDir)
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	if err := scrubParentConnectorState(bundle, &config.Config{}, map[string]agent.MCPServerSpec{}); err != nil {
		t.Fatalf("scrubParentConnectorState: %v", err)
	}
	if os.Getenv("SCRUBTEST_ALLOWED_DIRS") != "" || os.Getenv("SCRUBTEST_TOKEN") != "" {
		t.Fatal("connector environment survived scrub")
	}
	runPath := "saved to /srv/scrubtest-workspace/mcp-runs/task-9-1/data.parquet"
	if got := agentcore.RedactSecrets(runPath); got != runPath {
		t.Fatalf("workspace path was masked: %q", got)
	}
	if got := agentcore.RedactSecrets("token scrubtest-novel-credential-41f7 rejected"); strings.Contains(got, "scrubtest-novel-credential-41f7") {
		t.Fatalf("connector credential not scrubbed: %q", got)
	}
	if got := agentcore.RedactSecrets("cert at /srv/scrubtest-keys/client.pem"); strings.Contains(got, "/srv/scrubtest-keys/client.pem") {
		t.Fatalf("path under a credential-shaped name not scrubbed: %q", got)
	}
}

func TestStartProductionMCPRuntime_FailureDoesNotScrubParent(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
	t.Setenv("CONNECTOR_TOKEN", "must-survive")
	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      TOKEN: "${CONNECTOR_TOKEN}"
`))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	cfg := &config.Config{MCPServers: bundle.MCPServerConfigs()}
	cmd := exec.Command("python3", "-u", "-c", `
import json, sys
for line in sys.stdin:
    req = json.loads(line)
    sys.stdout.write(json.dumps({"id": req.get("id"), "err": "boot refused"}) + "\n")
    sys.stdout.flush()
`)

	runtime, _, err := startProductionMCPRuntime(bundle, cfg, cmd)
	if err == nil || runtime != nil {
		t.Fatalf("startProductionMCPRuntime = (%v, %v), want failure", runtime, err)
	}
	if os.Getenv("CONNECTOR_TOKEN") != "must-survive" {
		t.Fatal("failed startup scrubbed connector environment")
	}
	if len(cfg.MCPServers) != 1 || len(bundle.MCPCatalog) != 1 {
		t.Fatalf("failed startup scrubbed resolved state: cfg=%+v bundle=%+v", cfg.MCPServers, bundle.MCPCatalog)
	}
}

func TestStartProductionMCPRuntime_RejectsExplicitCommandEnvWithoutScrubbing(t *testing.T) {
	t.Setenv("CONNECTOR_TOKEN", "must-survive")
	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      TOKEN: "${CONNECTOR_TOKEN}"
`))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	cfg := &config.Config{MCPServers: bundle.MCPServerConfigs()}
	cmd := exec.Command("unused")
	cmd.Env = []string{"CONNECTOR_TOKEN=must-survive"}

	runtime, _, err := startProductionMCPRuntime(bundle, cfg, cmd)
	if err == nil || runtime != nil || !strings.Contains(err.Error(), "must be inherited") {
		t.Fatalf("startProductionMCPRuntime = (%v, %v), want inherited-environment refusal", runtime, err)
	}
	if os.Getenv("CONNECTOR_TOKEN") != "must-survive" || len(cfg.MCPServers) != 1 || len(bundle.MCPCatalog) != 1 {
		t.Fatal("pre-spawn refusal mutated parent connector state")
	}
}

func TestPublicMCPServerSpecsStripPrivateRuntimeFields(t *testing.T) {
	t.Parallel()

	tlsConfig := &mcp.TLSOptions{ServerName: "private.example"}
	src := map[string]agent.MCPServerSpec{
		"enabled": {
			Enabled: true, Command: "/private/bin", Args: []string{"secret"},
			Env: map[string]string{"TOKEN": "secret"}, Dir: "/private/dir",
			URL: "https://private.example", Headers: map[string]string{"Authorization": "secret"}, TLS: tlsConfig,
			ToolAllowlist: []string{"lookup"}, AccountVars: []string{"TOKEN"}, Optional: true,
			DisplayName: "Public", Description: "Public description", Beta: true, EnabledByDefault: true,
		},
		"disabled": {Enabled: false, Env: map[string]string{"TOKEN": "secret"}},
	}

	got := publicMCPServerSpecs(src)
	want := map[string]agent.MCPServerSpec{
		"enabled": {
			Enabled: true, ToolAllowlist: []string{"lookup"}, AccountVars: []string{"TOKEN"}, Optional: true,
			DisplayName: "Public", Description: "Public description", Beta: true, EnabledByDefault: true,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("publicMCPServerSpecs = %#v, want %#v", got, want)
	}
	src["enabled"].ToolAllowlist[0] = "mutated"
	src["enabled"].AccountVars[0] = "mutated"
	if got["enabled"].ToolAllowlist[0] != "lookup" || got["enabled"].AccountVars[0] != "TOKEN" {
		t.Fatal("public spec aliases source slices")
	}
}

func TestLoadMCPBrokerConfigUsesBootEnvironmentSnapshot(t *testing.T) {
	t.Setenv("CONNECTOR_TOKEN", "boot-secret")
	bundleDir := mcpTestBundle(t, `mcp_servers:
  - name: demo
    type: stdio
    command: /bin/true
    always: true
    env:
      TOKEN: "${CONNECTOR_TOKEN}"
`)
	t.Setenv(clientconfig.EnvDir, bundleDir)
	envPath := t.TempDir() + "/fleet.env"
	if err := os.WriteFile(envPath, []byte("CONNECTOR_TOKEN=rotated-secret\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	t.Setenv("FLEET_ENV_FILE", envPath)

	cfg, err := loadMCPBrokerConfig()
	if err != nil {
		t.Fatalf("loadMCPBrokerConfig: %v", err)
	}
	if got := cfg.MCPServers["demo"].Env["TOKEN"]; got != "boot-secret" {
		t.Fatalf("broker token = %q, want boot snapshot", got)
	}
	if got := os.Getenv("CONNECTOR_TOKEN"); got != "boot-secret" {
		t.Fatalf("broker config load mutated process environment to %q", got)
	}
}

// The broker parent unsets connector env, so it must record which connectors
// are configured first. Recorded afterwards, every gated connector read as
// needs-setup and the Tools picker listed it twice (running + Needs setup).
func TestScrubParentConnectorState_PinsConfiguredConnectorsFirst(t *testing.T) {
	t.Setenv("PINTEST_SSP_TOKEN", "pintest-token-7c2e")
	t.Setenv("PINTEST_EMAIL_TOKEN", "pintest-token-91ab")
	bundle, err := clientconfig.Load(mcpTestBundle(t, `mcp_servers:
  - name: ssp
    type: stdio
    command: /bin/true
    optional: true
    category: ssps
    enabled_env: [PINTEST_SSP_TOKEN]
    env:
      TOKEN: "${PINTEST_SSP_TOKEN}"
  - name: email
    type: stdio
    command: /bin/true
    enabled_env: [PINTEST_EMAIL_TOKEN]
    env:
      TOKEN: "${PINTEST_EMAIL_TOKEN}"
  - name: unset
    type: stdio
    command: /bin/true
    optional: true
    enabled_env: [PINTEST_NEVER_SET]
`))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	if err := scrubParentConnectorState(bundle, &config.Config{}, map[string]agent.MCPServerSpec{}); err != nil {
		t.Fatalf("scrubParentConnectorState: %v", err)
	}
	if os.Getenv("PINTEST_SSP_TOKEN") != "" {
		t.Fatal("connector environment survived scrub")
	}
	configured := map[string]bool{}
	for _, m := range bundle.ConnectorMeta() {
		configured[m.Name] = m.Configured
	}
	if !configured["ssp"] || !configured["email"] || configured["unset"] {
		t.Fatalf("configured after scrub = %v, want ssp and email configured, unset not", configured)
	}
	if on := bundle.AlwaysOnServers(); len(on) != 1 || on[0].Name != "email" {
		t.Fatalf("always-on after scrub = %+v, want [email]", on)
	}
}

// The credentials that let a chat app answer approvals stay in the fleet process
// (docs/SLACK-APPROVALS.md, docs/TEAMS-APPROVALS.md): a connector process is not
// given them.
func TestChatAppCredentialsStayOutOfConnectorProcesses(t *testing.T) {
	t.Parallel()
	owned := parentOwnedRuntimeEnvNames(nil)
	for _, name := range []string{"FLEET_SLACK_BOT_TOKEN", "FLEET_SLACK_SIGNING_SECRET", "FLEET_TEAMS_CLIENT_SECRET"} {
		if !slices.Contains(owned, name) {
			t.Errorf("%s reaches connector processes", name)
		}
	}
}
