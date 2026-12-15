// Package taskrun is fleet's local one-shot harness: it runs a SINGLE task
// YAML to completion in an isolated workspace through the SAME governed
// scheduled runtime the production scheduler uses — with no orchestrator
// round-trip, no HTTP server, no scheduler ticker, and no database.
//
// It exists so an operator can iterate on a task/persona/MCP setup locally and
// watch it run end to end (`fleet task run <task.yaml>`). The execution is NOT
// a debug shortcut: it builds the interactive Manager (model resolver + sandbox
// warm pool) exactly as the fleet server does, then drives
// internal/scheduledrun — which calls agentcore.Run (Mode=Scheduled), the
// single governed core (policy, cost/token ceilings, audit, the finish
// verifier). Tool calls still execute inside the rootless-Podman sandbox; MCP
// credentials are still brokered host-side. Only the orchestrator's
// persistence/dispatch is swapped for a CLI front-end.
//
// The bundle's runtime policy — agent tool-behavior policy, pricing overrides
// and lifecycle hooks — is installed through the same clientconfig projections
// fleet serve uses, so the two cannot drift. PII redaction and the content
// guardrail are NOT installed here: they are operator settings (env plus the
// admin panel's database overrides) wired through fleet serve's settings
// service, which this database-free harness does not run.
//
// The task YAML is a thin mirror of the scheduled-task create shape:
//
//	prompt: "Summarize today's news and email it to me."
//	model: anthropic/claude-opus-4.8              # optional; else the task tier (FLEET_TASK_MODEL, else the advanced model)
//	fallback_model: anthropic/claude-sonnet-4-6   # optional
//	max_iterations: 20                            # optional
//	mcp_selection:                                # optional
//	  - server: sendgrid
//	    account: client_a
//
// On exit it writes the run's session log (the full transcript + token/cost
// accounting, secrets redacted) as JSON to --log (default
// <workspace>/session.json).
package taskrun

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/scheduledrun"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Run executes one task YAML to completion and returns the process exit code.
// progName labels messages/usage ("fleet task run" from the unified binary).
func Run(argv []string, progName string) int {
	if err := run(argv, progName); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", progName, err)
		return 1
	}
	return 0
}

// taskYAML is the on-disk task schema cutlass parses — a thin YAML mirror of the
// fields models.TaskCreate carries that matter for a one-shot local run.
type taskYAML struct {
	Prompt        string          `yaml:"prompt"`
	Model         string          `yaml:"model"`
	FallbackModel string          `yaml:"fallback_model"`
	MaxIterations *int            `yaml:"max_iterations"`
	MCPSelection  []mcpChoiceYAML `yaml:"mcp_selection"`
	// AllowNetwork mirrors the task column: omitted is FALSE, so the run's
	// sandbox is sealed, web_fetch and playwright_browser are not registered,
	// and download_url fetches only connector handles (ADR-0094, ADR-0126),
	// exactly as for a task created through the API.
	AllowNetwork bool `yaml:"allow_network"`
	// PrivateEmails mirrors the task column: every email the run sends stays
	// out of the team Outbox.
	PrivateEmails bool `yaml:"private_emails"`
}

type mcpChoiceYAML struct {
	Server  string `yaml:"server"`
	Account string `yaml:"account"`
}

func run(argv []string, progName string) error {
	fs := flag.NewFlagSet(progName, flag.ContinueOnError)
	logPath := fs.String("log", "", "path to write the JSON session log (default <workspace>/session.json)")
	workspace := fs.String("workspace", "", "workspace dir for this run (default: a fresh per-run dir)")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s [--log FILE] [--workspace DIR] <task.yaml>", progName)
	}
	taskFile := fs.Arg(0)

	task, err := loadTaskYAML(taskFile)
	if err != nil {
		return err
	}

	// Load the client bundle FIRST: it supplies the MCP catalog, the
	// supporting-doc dirs, branding, and the connector env-var names config.Load
	// must admit — exactly as cmd/fleet does at boot.
	bundle, err := clientconfig.Load(clientconfig.Dir())
	if err != nil {
		return fmt.Errorf("load client config bundle: %w", err)
	}
	config.RegisterAllowedEnvVars(bundle.EnvVarNames()...)

	cfg, err := config.Load(envreg.Get("FLEET_ENV_FILE"))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	cfg.MCPServers = bundle.MCPServerConfigs()
	cfg.HTTPTools = bundle.HTTPToolConfigs()
	cfg.A2APeers = bundle.A2APeerConfigs()
	// The SAME sandbox resolution fleet serve applies (env wins, field by
	// field): image, OCI runtime, backend with its kubernetes settings, and
	// the egress allowlist.
	if err := agent.ApplyBundleSandbox(cfg, bundle); err != nil {
		return fmt.Errorf("resolve sandbox: %w", err)
	}

	// Install the bundle's runtime policy before any turn runs — the SAME
	// projections fleet serve installs (#1934): agent tool-behavior policy,
	// custom model pricing (#297) and governed lifecycle hooks (#788). The
	// generic bundle ships none of these, so each is a no-op by default.
	agentcore.ConfigureAgentPolicy(bundle.AgentcorePolicy())
	agentcore.ConfigurePricing(clientconfig.MergePinnedModelPricing(bundle.AgentcorePricing(), cfg.PinnedModels))
	agentcore.ConfigureLifecycleHooks(bundle.AgentcoreHooks())

	// A task YAML without a model runs on the task tier, the same as on the
	// server. There is no settings service here, so seed the tier holders from
	// the env: FLEET_TASK_MODEL when set, else FLEET_ADVANCED_MODEL, else the
	// compiled-in advanced model.
	agentcore.SetAdvancedModel(cfg.AdvancedModel)
	agentcore.SetTaskModel(cfg.TaskModel)

	// Fresh, isolated workspace for this run so it never collides with the
	// server's shared workspace/ — set BEFORE agent.New so the sandbox pool
	// bind-mounts the isolated root.
	wsDir, err := resolveWorkspace(*workspace, cfg)
	if err != nil {
		return err
	}
	cfg.WorkspaceRoot = wsDir
	// The minted one-shot directory IS this run's private workspace, so the
	// per-job nesting scheduled runs get under a shared root (#1543,
	// <root>/tasks/<lineage>/) would only push the seeded symlinks one level
	// below where the sandbox works. Use the root directly.
	cfg.ScheduledSharedWorkspace = true
	fmt.Fprintf(os.Stderr, "%s: workspace=%s\n", progName, wsDir)

	// Register the same two file-tool confinement globals the serve boot does
	// (#1290). Without SetWorkspaceRoot, tools.ValidatePath falls back to its
	// legacy process-cwd allowlist — /opt/fleet/client in the split
	// control-plane image — and EVERY workspace-relative
	// view_file/write_file/edit_file call fails "outside allowed directories".
	// Without SetSupportingDocDirs, `view_file protocols/…` cannot resolve
	// through the workspace symlinks into the bundle's read-only doc roots
	// (the same registration fileOpRoot's read-only exception checks).
	tools.SetWorkspaceRoot(wsDir)
	// Same staging step as `fleet serve` (ADR-0055): under the kubernetes
	// backend the skills tree is re-staged inside the workspace claim so the
	// one-shot run's sandbox pod can read it; podman is a no-op.
	skillsDir, err := agent.StageSkillsForBackend(cfg, bundle)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: warning: stage skills for the kubernetes sandbox backend: %v — skills stay unreadable inside sandbox pods\n", progName, err)
	}
	tools.SetSupportingDocDirs(map[string]string{
		"personas":       bundle.PersonasDir,
		"protocols":      bundle.ProtocolsDir,
		"system_prompts": bundle.SystemPromptsDir,
		"skills":         skillsDir,
		// No shared-file library entry: the one-shot harness has no DB, so
		// there is no staged tree to expose (docs/SHARED-FILES.md).
	})

	mgr, err := agent.New(agent.ManagerOptions{
		Config:               cfg,
		ServerSpecs:          agent.BuildMCPSpecs(cfg),
		PersonasDir:          bundle.PersonasDir,
		ProtocolsDir:         bundle.ProtocolsDir,
		SkillsDir:            skillsDir,
		SystemPromptsDir:     bundle.SystemPromptsDir,
		ChatSystemPromptFile: "chat.md",
		// No NotesProvider/NoteProposer: the one-shot harness has no sched DB, so
		// admin notes + propose_note are simply unavailable (honest: the tool
		// reports UNAVAILABLE rather than silently dropping).
	})
	if err != nil {
		return fmt.Errorf("build agent runtime: %w", err)
	}
	defer mgr.Close()

	// This is a LOCAL debug harness that drives the governed in-process native
	// loop (agentcore.Run, Mode=Scheduled) — the same and only runtime fleet ships.
	runner := scheduledrun.New(scheduledrun.Options{
		Config:           cfg,
		Manager:          mgr,
		PersonasDir:      bundle.PersonasDir,
		SystemPromptsDir: bundle.SystemPromptsDir,
		ProtocolsDir:     bundle.ProtocolsDir,
	})

	ctx := context.Background()
	session, runErr := runner.Run(ctx, task)

	// Always write whatever session we got (a failed run still has a useful
	// partial transcript), then surface the run error.
	out := *logPath
	if out == "" {
		out = filepath.Join(wsDir, "session.json")
	}
	if werr := writeSessionLog(out, session); werr != nil {
		fmt.Fprintf(os.Stderr, "%s: warning: write session log: %v\n", progName, werr)
	} else {
		fmt.Fprintf(os.Stderr, "%s: session log → %s\n", progName, out)
	}
	if runErr != nil {
		return fmt.Errorf("run task: %w", runErr)
	}
	return nil
}

// loadTaskYAML parses the task file into a models.Task ready for the runner.
func loadTaskYAML(path string) (*models.Task, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: operator-supplied task file path — reading it is the whole point of the CLI.
	if err != nil {
		return nil, fmt.Errorf("read task file: %w", err)
	}
	var y taskYAML
	if err := yaml.Unmarshal(raw, &y); err != nil {
		return nil, fmt.Errorf("parse task YAML: %w", err)
	}
	if strings.TrimSpace(y.Prompt) == "" {
		return nil, fmt.Errorf("task YAML: prompt is required")
	}
	task := &models.Task{
		ID:        uuid.New(),
		Prompt:    y.Prompt,
		Status:    models.TaskStatusRunning,
		CreatedAt: time.Now().UTC(),
		// Same default a task created through the API gets (#1043): delegation
		// is opt-out, so an omitted key means true.
		AllowNetwork:  y.AllowNetwork,
		PrivateEmails: y.PrivateEmails,
	}
	if s := strings.TrimSpace(y.Model); s != "" {
		task.Model = &s
	}
	if s := strings.TrimSpace(y.FallbackModel); s != "" {
		task.FallbackModel = &s
	}
	if y.MaxIterations != nil {
		task.MaxIterations = y.MaxIterations
	}
	for _, c := range y.MCPSelection {
		if strings.TrimSpace(c.Server) == "" {
			return nil, fmt.Errorf("task YAML: mcp_selection entry has no server")
		}
		task.MCPSelection = append(task.MCPSelection, models.MCPChoice{Server: c.Server, Account: c.Account})
	}
	return task, nil
}

// resolveWorkspace returns the workspace dir for this run. An explicit
// --workspace is used as-is (created if needed); otherwise a fresh per-run dir is
// minted under cfg.WorkspaceRoot, else cfg.DataDir, else the OS temp dir.
func resolveWorkspace(override string, cfg *config.Config) (string, error) {
	// 0o755 (not 0o750) because the sandbox container user (uid 1000) must be
	// able to chdir into the bind-mounted workspace under rootless podman —
	// same rationale as tools.EnsureWorkspaceDir for chat workspaces.
	if strings.TrimSpace(override) != "" {
		if err := os.MkdirAll(override, 0o755); err != nil { //nolint:gosec // see comment above — readable to the lockdown container user
			return "", fmt.Errorf("create workspace %s: %w", override, err)
		}
		_ = os.Chmod(override, 0o755) //nolint:gosec // pre-existing dirs: same rationale
		abs, err := filepath.Abs(override)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	base := firstNonEmpty(cfg.WorkspaceRoot, cfg.DataDir, os.TempDir())
	if err := os.MkdirAll(base, 0o750); err != nil {
		return "", fmt.Errorf("create workspace base %s: %w", base, err)
	}
	dir, err := os.MkdirTemp(base, "task-run-")
	if err != nil {
		return "", fmt.Errorf("create per-run workspace: %w", err)
	}
	// MkdirTemp mints 0o700 — unreadable to the container user (see above).
	// The mode is changed through the directory opened without following a
	// symbolic link: base may be the workspace root, whose children a running
	// chat sandbox can rename, and a chmod must never land on whatever a link
	// swapped in there points at.
	opened, err := tools.OpenRunDir(context.Background(), base, dir)
	if err != nil {
		return "", fmt.Errorf("open per-run workspace to the sandbox user: %w", err)
	}
	err = opened.Chmod(".", 0o755)
	_ = opened.Close()
	if err != nil {
		return "", fmt.Errorf("open per-run workspace to the sandbox user: %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// writeSessionLog writes the session log as indented JSON. A nil session (the
// run produced no log) writes an explicit null so the file always exists.
func writeSessionLog(path string, session *models.LogSession) error {
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
