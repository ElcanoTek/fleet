// Package scheduledrun is the shared, governed scheduled-task driver. It builds
// an agent.Agent over an interactive Manager's model resolver + sandbox warm pool
// and runs ONE task to completion through agentcore.Run (Mode=Scheduled) — the
// single governed core (policy, cost/token ceilings, audit, the finish verifier)
// every fleet entrypoint shares.
//
// Two callers drive it: cmd/fleet's capped worker pool (the production scheduler)
// and `fleet task run`'s local one-shot harness. Both reach the SAME governed loop, so
// the harness is not a second, weaker execution path — it is the production
// driver with a CLI front-end instead of the orchestrator round-trip. This is why
// the logic lives here, in a shared internal package, rather than being copied:
// the "governance is one core" invariant (AGENTS.md) forbids a divergent fork.
package scheduledrun

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/reclaim"
	"github.com/ElcanoTek/fleet/internal/rmtree"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/structuredoutput"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Options configures a Runner. Manager and Config are required; the rest mirror
// the bundle-resolved scheduled-runtime selection. NotesProvider and
// NoteProposer are inert since ADR-0111: nothing sets them and no propose_note
// tool is registered (follow-up FU-42 of #2102).
type Options struct {
	Config           *config.Config
	Manager          *agent.Manager
	NotesProvider    agentcore.NotesProvider
	NoteProposer     agentcore.NoteProposer
	PersonasDir      string
	SystemPromptsDir string
	ProtocolsDir     string

	// IterationStore records per-iteration telemetry for looped tasks (#179). nil
	// disables telemetry (the loop still runs); production wires the sched storage.
	IterationStore IterationStore

	// TaskEnqueuer backs the built-in create_task tool (#277): it lets a SCHEDULED
	// run of a task that opted in (allow_task_creation) enqueue follow-up tasks.
	// nil disables the tool entirely (it is never registered) — the secure default.
	// Production wires the sched storage; *storage.Storage satisfies the seam.
	TaskEnqueuer tools.TaskEnqueuer
	// StartGate refuses work the budget of a task's person or key holds
	// (docs/BUDGETS.md). A run asks it before it creates a follow-up task;
	// never about itself, since a run already going is not cut off. nil = no
	// gate.
	StartGate func(ctx context.Context, task *models.Task) error

	// PersonaPolicies is the per-persona tool allowlist (Gate-4, #294), keyed by
	// persona basename, translated from the bundle manifest's personas: block.
	// nil/empty = no narrowing for any persona (defaults unchanged). cmd/fleet
	// builds it once from the bundle and hands the SAME map to both drivers.
	PersonaPolicies map[string]agentcore.PersonaToolPermissions

	// RemoteMCP resolves a task owner's OAuth-connected remote (hosted) MCP servers
	// and mints their bearer tokens, so a scheduled (headless) run can use the same
	// per-user servers a chat turn would (#443). nil = feature off. OwnerEmail maps
	// the task's creator UUID to the chat-side email the tokens are keyed by; nil
	// disables remote-MCP wiring for scheduled runs even when RemoteMCP is set.
	RemoteMCP  agent.RemoteMCPResolver
	OwnerEmail func(ctx context.Context, userID uuid.UUID) (string, error)
	// OpenRemoteMCPOverlay creates the task owner's remote-server overlay behind
	// an injected broker boundary. It takes precedence over RemoteMCP and lets
	// production keep token minting and remote clients out of this process.
	OpenRemoteMCPOverlay agent.RemoteMCPOverlayOpener
	// HostedConnections lists a task owner's hosted (remote) connections — the
	// same ConnectedServersForUser view the run's overlay mounts from — without
	// minting a token or dialing anything. Only the create-time selection check
	// (CheckTaskMCPSelection) calls it; a run never does. nil falls back to
	// RemoteMCP's lister, and with neither that check cannot resolve a
	// hosted-connection pin and lets it through for the run to decide.
	HostedConnections func(ctx context.Context, email string) ([]agent.RemoteMCPConn, error)

	// UserSkills returns the owner's ACTIVE builder skills for prompt
	// inlining; SkillProposerFor binds propose_skill staging to the owner
	// (docs/SKILLS.md). nil = capability off.
	UserSkills       func(ctx context.Context, email string) ([]UserSkillDoc, error)
	SkillProposerFor func(ownerEmail string) agentcore.SkillProposer

	// SharedFilesPrompt returns the shared-file-library announcement block for
	// a run's system prompt (#1301), or "" when the library is empty or
	// unavailable. cmd/fleet wires it over the chat store through
	// sharedfiles.PromptBlock — the SAME renderer chat turns use — so a
	// scheduled run is told about the staged shared/ tree it can already read
	// (#1290 seeds the symlink) instead of discovering it only when a prompt
	// happens to name a file. nil = no announcement (`fleet task run` has no
	// DB and therefore no library — documented scope, not a gap).
	SharedFilesPrompt func(ctx context.Context) string

	// SharedFileWriterFor binds the shared_file_write tool (ADR-0114) to the
	// task's owner: writes are recorded as theirs, from "task:<id>", and are
	// refused when the owner is unknown or read-only. cmd/fleet wires it to the
	// chat server's handler, so a scheduled write and a chat write share one
	// path (and one staging lock). nil = the tool reports itself unavailable.
	SharedFileWriterFor func(ownerEmail, origin string) tools.SharedFileWriteHandler

	// DownloadLedgerFor returns the download record of a job's workspace
	// folder, by lineage (ADR-0125): download_url reuses an identical earlier
	// file in that folder and records what it saves. Nil (one-shot `fleet
	// task run`, tests) records nothing, as does a run that does not work in
	// its own tasks/<lineage> folder.
	DownloadLedgerFor func(lineage string) tools.DownloadLedger

	// OpenTaskMCPScope creates one broker-owned MCP client for a scheduled run.
	// Nil preserves the in-process compatibility binder.
	OpenTaskMCPScope TaskMCPScopeOpener
	// MCPServerInventory returns the live public bundle-server inventory used to
	// add every non-optional server to a task's explicit optional choices and
	// decide whether to mint a workspace. It carries public metadata only, so
	// broker mode need not retain cfg secrets.
	MCPServerInventory TaskMCPServerInventoryProvider
}

// TaskMCPScopeOpener binds public server/account choices plus task/workspace
// identity inside the credential-owning process. Credential values never cross
// this seam.
type TaskMCPScopeOpener func(ctx context.Context, selection agentcore.MCPSelection, policy agent.MCPScopePolicy, taskID, workspace string) (*agent.MCPScope, error)

// TaskMCPServerInfo is the public per-server state scheduled scope construction
// needs. Credential-bearing env, headers, URLs, and commands are absent.
type TaskMCPServerInfo struct {
	UsesWorkspace bool
	// Optional distinguishes task-selectable additions from always-on servers.
	// Scheduled runs bind every non-optional server regardless of which optional
	// choices the task saved.
	Optional bool
	// ToolAllowlist is the server's Gate-2 tool allowlist (empty = every
	// advertised tool). Carried here because broker mode scrubs the parent's
	// config.MCPServers after boot, leaving this inventory as the only public
	// copy a scheduled run can gate tool registration with.
	ToolAllowlist []string
}

// TaskMCPServerInventoryProvider returns a concurrency-safe snapshot of the
// currently enabled public bundle-server inventory.
type TaskMCPServerInventoryProvider func() map[string]TaskMCPServerInfo

// Runner executes claimed scheduled tasks in-process through the unified runtime
// (Mode=Scheduled). It reuses the model resolver + sandbox warm pool held on the
// interactive Manager — the SAME sandbox boundary interactive turns use.
//
// Per-task MCP credential-account isolation: an injected OpenTaskMCPScope gives
// every run a broker-owned client selected by public server/account names and
// task/workspace identity. The compatibility path builds the same dedicated
// selection locally. In both paths the saved task selection contains optional
// additions; every active non-optional server is added by the runner.
type Runner struct {
	cfg           *config.Config
	mgr           *agent.Manager
	notesProvider agentcore.NotesProvider
	noteProposer  agentcore.NoteProposer

	personasDir      string
	systemPromptsDir string
	protocolsDir     string

	baseSystemPrompt string

	iterationStore IterationStore
	taskEnqueuer   tools.TaskEnqueuer
	startGate      func(ctx context.Context, task *models.Task) error

	// personaPolicies is the per-persona tool allowlist (Gate-4, #294), keyed by
	// persona basename. nil/empty = no narrowing. Resolved per task at dispatch.
	personaPolicies map[string]agentcore.PersonaToolPermissions

	// remoteMCP + ownerEmail wire a task owner's OAuth-connected remote (hosted)
	// MCP servers into a headless run (#443). nil = feature off.
	remoteMCP            agent.RemoteMCPResolver
	ownerEmail           func(ctx context.Context, userID uuid.UUID) (string, error)
	openRemoteMCPOverlay agent.RemoteMCPOverlayOpener
	hostedConnections    func(ctx context.Context, email string) ([]agent.RemoteMCPConn, error)

	// userSkills + skillProposerFor extend the same owner-resolution to the
	// skills arc (docs/SKILLS.md): userSkills returns the owner's ACTIVE
	// builder skills (inlined into the run's system prompt — a headless run has
	// no per-conversation workspace to materialize files into, and writing
	// per-user files into the SHARED workspace root would leak them across
	// users), and skillProposerFor binds propose_skill staging to the owner.
	// nil = capability off.
	userSkills       func(ctx context.Context, email string) ([]UserSkillDoc, error)
	skillProposerFor func(ownerEmail string) agentcore.SkillProposer
	// sharedFileWriterFor binds shared_file_write to the task owner (Options).
	sharedFileWriterFor func(ownerEmail, origin string) tools.SharedFileWriteHandler
	// downloadLedgerFor is the download record of a job folder (Options).
	downloadLedgerFor func(lineage string) tools.DownloadLedger

	// sharedFilesPrompt announces the shared file library in a run's system
	// prompt (#1301). nil = no announcement.
	sharedFilesPrompt func(ctx context.Context) string

	openTaskMCPScope   TaskMCPScopeOpener
	mcpServerInventory TaskMCPServerInventoryProvider
}

// UserSkillDoc is one user-authored skill in the shape the scheduled prompt
// inlines (the runner is decoupled from the chat store's row type).
type UserSkillDoc struct {
	Name        string
	Description string
	Body        string
}

// IterationStore records per-iteration telemetry for a looped task (#179). It is
// the narrow subset of sched storage the loop runner needs; *storage.Storage
// satisfies it. nil = telemetry disabled (the loop still runs).
type IterationStore interface {
	AddTaskIteration(ctx context.Context, it *models.TaskIteration) error
}

// New builds a Runner. The base system prompt + persona are read once at
// construction (operators editing them in place take effect on the next process
// restart, matching the scheduled path's prior behaviour).
func New(opts Options) *Runner {
	r := &Runner{
		cfg:                  opts.Config,
		mgr:                  opts.Manager,
		notesProvider:        opts.NotesProvider,
		noteProposer:         opts.NoteProposer,
		personasDir:          opts.PersonasDir,
		systemPromptsDir:     opts.SystemPromptsDir,
		protocolsDir:         opts.ProtocolsDir,
		iterationStore:       opts.IterationStore,
		taskEnqueuer:         opts.TaskEnqueuer,
		startGate:            opts.StartGate,
		personaPolicies:      opts.PersonaPolicies,
		remoteMCP:            opts.RemoteMCP,
		ownerEmail:           opts.OwnerEmail,
		openRemoteMCPOverlay: opts.OpenRemoteMCPOverlay,
		hostedConnections:    opts.HostedConnections,
		userSkills:           opts.UserSkills,
		skillProposerFor:     opts.SkillProposerFor,
		sharedFileWriterFor:  opts.SharedFileWriterFor,
		downloadLedgerFor:    opts.DownloadLedgerFor,
		sharedFilesPrompt:    opts.SharedFilesPrompt,
		openTaskMCPScope:     opts.OpenTaskMCPScope,
		mcpServerInventory:   opts.MCPServerInventory,
	}
	r.baseSystemPrompt = r.buildBaseSystemPrompt()
	return r
}

// personaPolicy resolves the per-persona tool allowlist (#294) for a resolved
// scheduled persona filename (e.g. "code-reviewer.yaml" or the global default).
// It returns nil when there is no manifest entry or the entry's policy is empty
// — both mean "no narrowing". The persona filename is normalized to its bare
// basename to match the manifest keys.
func (r *Runner) personaPolicy(persona string) *agentcore.PersonaToolPermissions {
	if len(r.personaPolicies) == 0 {
		return nil
	}
	base := filepath.Base(strings.TrimSpace(persona))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	p, ok := r.personaPolicies[base]
	if !ok || (len(p.Allow) == 0 && len(p.Deny) == 0) {
		return nil
	}
	return &p
}

// buildBaseSystemPrompt composes the scheduled base prompt: the default system
// prompt + the configured GLOBAL persona's domain expertise. Baked once at
// startup and used for tasks with no per-task persona override (#221).
func (r *Runner) buildBaseSystemPrompt() string {
	personaPath := r.cfg.Persona
	if personaPath == "" {
		personaPath = "assistant.yaml"
	}
	return r.composeSystemPrompt(personaPath)
}

// composeSystemPrompt builds the scheduled system prompt = the default system
// prompt + the named persona's domain expertise block. personaFile is a
// personas/ filename (e.g. "assistant.yaml"); a missing persona file just omits
// the expertise block. Failures degrade to a partial prompt rather than blocking.
func (r *Runner) composeSystemPrompt(personaFile string) string {
	var sb strings.Builder
	spName := r.cfg.SystemPrompt
	if spName == "" {
		spName = "default.md"
	}
	if content, err := os.ReadFile(filepath.Join(r.systemPromptsDir, filepath.Base(spName))); err == nil {
		sb.Write(content)
	}
	if content, err := os.ReadFile(filepath.Join(r.personasDir, filepath.Base(personaFile))); err == nil && len(content) > 0 {
		name := strings.TrimSuffix(filepath.Base(personaFile), filepath.Ext(personaFile))
		fmt.Fprintf(&sb, "\n\n---\n\n# %s Domain Expertise & Context\n\n", name)
		sb.Write(content)
	}
	return sb.String()
}

// taskPromptAndPersona resolves the system prompt + effective persona filename
// for a task (#221). With no per-task persona it returns the pre-baked base
// prompt + global persona; with a valid override it rebuilds the prompt with
// that persona; an unknown override logs and falls back to the global default.
func (r *Runner) taskPromptAndPersona(ctx context.Context, task *models.Task) (systemPrompt, persona string) {
	override := strings.TrimSpace(task.Persona)
	if override == "" {
		return r.baseSystemPrompt, r.cfg.Persona
	}
	personaFile := filepath.Base(override) + ".yaml"
	if _, err := os.Stat(filepath.Join(r.personasDir, personaFile)); err != nil {
		logging.From(ctx).Warn("scheduled task: persona not found in bundle; using global default", "task_id", task.ID, "persona", override)
		return r.baseSystemPrompt, r.cfg.Persona
	}
	return r.composeSystemPrompt(personaFile), personaFile
}

// maybeAppendCreateTaskTool returns base with the built-in create_task tool
// appended ONLY when the run is authorized to spawn follow-up tasks (#277):
//   - an enqueuer must be wired (nil = the feature is disabled process-wide), and
//   - the task must have opted in via allow_task_creation (default false).
//
// This is the authority gate, evaluated at tool-list construction time, mirroring
// how the scheduled confirm_audit tool is conditionally appended. Because this
// driver is scheduled-only, an INTERACTIVE turn never reaches this code at all,
// and a scheduled run whose task did not opt in never gets the tool — so there is
// no privilege-escalation path and the model literally cannot see create_task
// unless its task granted the capability. When the gate is closed, base is
// returned unchanged (defaults are byte-identical to the prior behaviour).
//
// The deeper limits (per-run spawn cap, per-child budget fraction, the stricter
// recurrence grant) are enforced INSIDE the tool as defence in depth; this gate
// only decides whether the tool exists for the run. The per-run spawn counter is
// allocated here so it is scoped to exactly one task run.
func (r *Runner) maybeAppendCreateTaskTool(ctx context.Context, base []fantasy.AgentTool, task *models.Task) []fantasy.AgentTool {
	if r.taskEnqueuer == nil || !task.AllowTaskCreation {
		return base
	}
	counter := &atomic.Int32{}
	var budgetGate func(context.Context) error
	if r.startGate != nil {
		budgetGate = func(ctx context.Context) error { return r.startGate(ctx, task) }
	}
	out := append(append([]fantasy.AgentTool{}, base...),
		tools.NewCreateTaskTool(tools.CreateTaskConfig{
			Enqueuer:        r.taskEnqueuer,
			CreatingTaskID:  task.ID,
			ParentModel:     task.Model,
			ParentA2ADepth:  task.A2ADelegationDepth,
			ParentBudgetUSD: r.cfg.LiveMaxCostUSD(),
			// A private task's follow-ups stay private.
			ParentPrivateEmails: task.PrivateEmails,
			RecurringAllowed:    task.AllowRecurringTaskCreation,
			MaxCreations:        tools.DefaultMaxTaskCreations,
			BudgetGate:          budgetGate,
			Counter:             counter,
		}))
	logging.From(ctx).Info("scheduled task: create_task tool enabled", "task_id", task.ID, "recurring", task.AllowRecurringTaskCreation)
	return out
}

// scheduledHostEgress is the network posture a scheduled run's HOST-side
// network tools (web_fetch, download_url, playwright_browser, and the owner's
// saved browser connectors) follow, from
// the same inputs as the run's sandbox (ADR-0094, ADR-0126): sealed unless the
// task set allow_network, sealed in fleet-wide lockdown, held to the egress
// proxy's allowlist in allowlisted mode, open otherwise. Those tools fetch
// outside the sandbox, so without this a sealed run that read an outside
// email could still send data to, or take instructions from, any URL.
// allow_network is therefore the explicit opt-in for them in scheduled runs.
func scheduledHostEgress(task *models.Task, egressMode string, egressAllowlist []string) tools.HostEgress {
	return tools.HostEgressFor(!task.AllowNetwork, egressMode, egressAllowlist)
}

// applyUnattendedBuiltinPolicy removes from a scheduled run's native
// built-ins every one in the bundle's agent_policy.unattended_disabled_tools,
// whatever the task's own grants (create_task's allow_task_creation
// included). The network posture is not applied here: the roster is built
// with it (scheduledHostEgress).
//
// Interactive chat never comes through here, so attended behavior is
// unchanged.
func applyUnattendedBuiltinPolicy(ctx context.Context, in []fantasy.AgentTool, task *models.Task) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, 0, len(in))
	for _, t := range in {
		name := t.Info().Name
		if agentcore.UnattendedToolDisabled(name) {
			logging.From(ctx).Info("scheduled task: tool removed by agent_policy.unattended_disabled_tools", "task_id", task.ID, "tool", name)
			continue
		}
		out = append(out, t)
	}
	return out
}

// SystemPromptForPersona returns the assembled scheduled system prompt for a
// persona override, using the SAME composition the runner applies at dispatch:
// the global base prompt for an empty/unknown persona, or the default prompt
// plus that persona's domain-expertise block for a known override. It exists so
// the cost forecast (#233) can count the exact system prompt a real run would
// send. Read-only: it reads bundle files already on disk and assembles a string;
// it dispatches nothing.
func (r *Runner) SystemPromptForPersona(persona string) string {
	override := strings.TrimSpace(persona)
	if override == "" {
		return r.baseSystemPrompt
	}
	personaFile := filepath.Base(override) + ".yaml"
	if _, err := os.Stat(filepath.Join(r.personasDir, personaFile)); err != nil {
		return r.baseSystemPrompt
	}
	return r.composeSystemPrompt(personaFile)
}

// sandboxTaker is the subset of *sandbox.Pool that a scheduled run uses to
// acquire an execution sandbox. It is an interface so the take-decision
// (sealed-by-default vs. egress opt-in) is unit-testable without spinning a
// real podman container.
type sandboxTaker interface {
	// Take returns a warm, network-ENABLED sandbox (the interactive default).
	Take(ctx context.Context) (*sandbox.Sandbox, func(), error)
	// TakeContainer returns a fresh sandbox with egress SEALED
	// (--network=none) — the lockdown boundary. Warm under fleet-wide
	// lockdown (the pool's inventory is sealed there, #1291), cold-started
	// otherwise.
	TakeContainer(ctx context.Context) (*sandbox.Sandbox, func(), error)
	// TakeContainerWithOverrides cold-starts a fresh sandbox applying per-task
	// resource overrides (#205), with the caller's chosen network posture.
	TakeContainerWithOverrides(ctx context.Context, ov sandbox.ResourceOverride, noNetwork bool) (*sandbox.Sandbox, func(), error)
	// TakeContainerWithEgress cold-starts a fresh sandbox in allowlisted egress
	// mode (#211), restricting outbound HTTP(S) to allowlist via the host proxy.
	TakeContainerWithEgress(ctx context.Context, ov sandbox.ResourceOverride, allowlist []string) (*sandbox.Sandbox, func(), error)
	// TakeScoped cold-starts a sandbox that mounts only the job's own
	// directory of the workspace root (#1897), with the posture and overrides
	// the request carries.
	TakeScoped(ctx context.Context, req sandbox.ScopedTake) (*sandbox.Sandbox, func(), error)
	// TakeWorktree cold-starts a whole-root sandbox with the parts of the
	// root repository a worktree run writes made writable — read-only in
	// every other whole-root sandbox — with the posture and overrides the
	// request carries.
	TakeWorktree(ctx context.Context, req sandbox.WorktreeTake) (*sandbox.Sandbox, func(), error)
	// EgressDefault reports the fleet-wide network mode (#211) and the allowlist
	// for allowlisted mode. ("", nil) = open/current behavior.
	EgressDefault() (mode string, allowlist []string)
}

// takeTaskSandbox acquires the bash/run_python execution sandbox for a
// scheduled task. By default (task.AllowNetwork == false) it seals outbound
// egress via TakeContainer (--network=none), matching the interactive lockdown
// path — an unattended task can otherwise fetch arbitrary URLs, pip install,
// SSRF host-local services, or exfiltrate with no human on the loop. A task
// opts into egress by setting AllowNetwork, which draws from the shared warm
// pool (Take).
//
// The sealed path fails CLOSED on a real container error — it does not silently
// downgrade to egress-on. The single exception is ErrContainerUnavailable,
// which means there is no container backend at all (a host-mode / mock pool —
// e.g. the cutlass dev one-shot or tests without podman): a host sandbox has no
// network namespace to seal, so sealing is not applicable and we fall back to
// the host take. This is not a production downgrade — buildSandboxPool requires
// a container image outside mock mode, so a real deployment always seals here.
//
// A non-nil scope (#1897) routes EVERY posture through TakeScoped instead, so
// the sandbox mounts only the job's own directory of the workspace root: the
// same network and limit decisions, always a cold start. A scoped take never
// degrades to an unscoped one on a container error — only the no-container
// (host/mock) case falls back to Take, as above.
//
// A worktree run (non-nil worktree) routes every posture through
// TakeWorktree the same way: the warm inventory mounts the root repository's
// .git and .fleet-worktrees read-only, and the run's in-sandbox git needs the
// parts of them it writes — its own checkout and record, the object store,
// refs and reflogs — writable.
func takeTaskSandbox(ctx context.Context, pool sandboxTaker, task *models.Task, scope *sandbox.WorkspaceScope, worktree *sandbox.WorktreeMount) (*sandbox.Sandbox, func(), error) {
	// Fleet-wide egress mode (#211). lockdown is a kill-switch: it seals EVERY
	// sandbox, overriding a task's AllowNetwork. allowlisted routes a networked
	// task's egress through the host proxy (best-effort). open/"" = current.
	mode, allowlist := pool.EgressDefault()
	networked := task.AllowNetwork && mode != sandbox.NetworkModeLockdown
	allowlisted := networked && mode == sandbox.NetworkModeAllowlisted

	if worktree != nil && scope == nil {
		req := sandbox.WorktreeTake{
			Worktree:    *worktree,
			NoNetwork:   !networked,
			Allowlisted: allowlisted,
		}
		if allowlisted {
			req.Allowlist = allowlist
		}
		if !task.SandboxLimits.IsZero() {
			req.Override = sandboxOverride(task.SandboxLimits)
		}
		sb, cleanup, err := pool.TakeWorktree(ctx, req)
		if errors.Is(err, sandbox.ErrContainerUnavailable) {
			return pool.Take(ctx)
		}
		return sb, cleanup, err
	}

	if scope != nil {
		req := sandbox.ScopedTake{
			Scope:       *scope,
			NoNetwork:   !networked,
			Allowlisted: allowlisted,
		}
		if allowlisted {
			req.Allowlist = allowlist
		}
		if !task.SandboxLimits.IsZero() {
			req.Override = sandboxOverride(task.SandboxLimits)
		}
		sb, cleanup, err := pool.TakeScoped(ctx, req)
		if errors.Is(err, sandbox.ErrContainerUnavailable) {
			return pool.Take(ctx)
		}
		return sb, cleanup, err
	}

	// Per-task sandbox limits (#205) require a cold start (a warm pooled container
	// is already running with the pool's ceilings), so route through the override
	// path — applying the task's own network posture (sealed unless AllowNetwork).
	if !task.SandboxLimits.IsZero() {
		ov := sandboxOverride(task.SandboxLimits)
		if allowlisted {
			sb, cleanup, err := pool.TakeContainerWithEgress(ctx, ov, allowlist)
			if errors.Is(err, sandbox.ErrContainerUnavailable) {
				return pool.Take(ctx)
			}
			return sb, cleanup, err
		}
		sb, cleanup, err := pool.TakeContainerWithOverrides(ctx, ov, !networked)
		if errors.Is(err, sandbox.ErrContainerUnavailable) {
			// Host/mock pool: no container to size — fall back to the host take.
			return pool.Take(ctx)
		}
		return sb, cleanup, err
	}
	if networked {
		if allowlisted {
			sb, cleanup, err := pool.TakeContainerWithEgress(ctx, sandbox.ResourceOverride{}, allowlist)
			if errors.Is(err, sandbox.ErrContainerUnavailable) {
				return pool.Take(ctx)
			}
			return sb, cleanup, err
		}
		return pool.Take(ctx)
	}
	sb, cleanup, err := pool.TakeContainer(ctx)
	if errors.Is(err, sandbox.ErrContainerUnavailable) {
		return pool.Take(ctx)
	}
	return sb, cleanup, err
}

// sandboxOverride converts a task's optional per-task limits (#205) into the
// sandbox package's podman-ready override shape. A zero field maps to "" / 0,
// which the pool leaves at its default. memory is emitted in MiB ("Nm"), cpus
// with two decimals to match the global SandboxCPUs string format.
func sandboxOverride(l *models.TaskSandboxLimits) sandbox.ResourceOverride {
	if l == nil {
		return sandbox.ResourceOverride{}
	}
	ov := sandbox.ResourceOverride{PidsLimit: l.Pids}
	if l.MemoryMB > 0 {
		ov.MemoryLimit = fmt.Sprintf("%dm", l.MemoryMB)
	}
	if l.CPUs > 0 {
		ov.CPULimit = strconv.FormatFloat(l.CPUs, 'f', 2, 64)
	}
	return ov
}

// Run executes one task and returns the converted session log. It satisfies
// runner.TaskRunner. A task with no LoopConfig is a single worker pass (the
// prior behaviour, byte-identical); a task WITH a LoopConfig (#179) runs the
// worker+verify loop instead — see runWithLoop.
func (r *Runner) Run(ctx context.Context, task *models.Task) (*models.LogSession, error) {
	// Git worktree isolation (#180): prepare the worktree ONCE per task — before
	// the (possibly looped) execution — so a looped task's iterations share one
	// worktree and accumulate filesystem state, rather than each iteration
	// starting from a fresh empty checkout. wtPath is "" when worktree isolation
	// is disabled (the common case), leaving the sandbox working dir untouched.
	runID := uuid.NewString()[:8]
	wt, wtCleanup, err := prepareWorktree(ctx, r.workspaceRoot(), task, runID)
	if err != nil {
		return nil, fmt.Errorf("prepare worktree: %w", err)
	}
	wtPath := wt.dir()

	// Record the effective per-run workspace path for the file browser (#287): the
	// per-run git worktree subdir when isolation is enabled, otherwise the job's
	// own directory under the workspace root the sandbox bind-mounts (#1543).
	// Reported once, before the agent runs; the reporter (installed by the
	// runner pool) persists it to the task row. A nil reporter (tests / cutlass
	// one-shot) makes this a no-op.
	effectiveWorkspace := wtPath
	if effectiveWorkspace == "" {
		effectiveWorkspace = r.taskWorkspaceDir(ctx, task)
	}
	if abs, aerr := filepath.Abs(effectiveWorkspace); aerr == nil {
		effectiveWorkspace = abs
	}
	reportWorkspacePath(ctx, effectiveWorkspace)
	// Thread the same effective root into every worker pass, including
	// non-worktree tasks and loop retries. Relative file-tool recovery paths must
	// resolve to the workspace the file browser reports, not the server cwd.
	ctx = tools.WithForcedWorkingDir(ctx, effectiveWorkspace)
	ctx = r.withTaskDownloadLedger(ctx, task, wtPath, effectiveWorkspace)
	// Cleanup is scheduled in a defer so its clock starts at run COMPLETION, never
	// run start: the agent executes synchronously below (a loop can run for many
	// minutes), and arming the delay timer up-front would let a delay shorter than
	// the run delete the worktree out from under the live agent. With the defer,
	// cleanup_delay_seconds is the post-run inspection window the docs promise.
	// (A process crash before this defer leaves an orphan, reclaimed by the
	// server's maintenance loop or `fleet worktree prune`.)
	if wc := task.WorktreeConfig; wc != nil && wc.Enabled && wc.AutoCleanup {
		defer func() {
			if wc.CleanupDelaySeconds > 0 {
				time.AfterFunc(time.Duration(wc.CleanupDelaySeconds)*time.Second, wtCleanup)
			} else {
				wtCleanup()
			}
		}()
	}

	if task.LoopConfig != nil {
		return r.runWithLoop(ctx, task, wt)
	}
	// A single-pass run is metered as iteration 1 of 1. task_iterations is the
	// ONLY task-side spend ledger the usage read model and the budget enforcer
	// aggregate (db.TaskUsage → budget.Enforcer.spendFor), and until this row
	// existed only looped tasks wrote to it — so ordinary scheduled tasks
	// accrued $0 against every per-principal budget and were invisible in
	// /admin/usage. Recorded even when the worker returned no session (a
	// sandbox that never started): the attempt happened and counts as one,
	// at zero spend.
	startedAt := time.Now().UTC()
	session, _, _, err := r.runWorker(ctx, task, "", nil, wt)
	r.recordIteration(ctx, singlePassIteration(task, startedAt, time.Now().UTC(), session, err))
	return session, err
}

// singlePassIteration is the telemetry row for a non-looped run: iteration 1,
// passed on a clean return and failed otherwise, carrying the session's spend
// and the runner's copy of the task's attribution (withTaskAttribution), and
// the model the run fell back to, if it did.
func singlePassIteration(task *models.Task, startedAt, completedAt time.Time, session *models.LogSession, runErr error) *models.TaskIteration {
	it := &models.TaskIteration{
		TaskID:          task.ID,
		IterationNumber: 1,
		StartedAt:       startedAt,
		CompletedAt:     &completedAt,
		Status:          models.IterationStatusPassed,
	}
	if runErr != nil {
		it.Status = models.IterationStatusFailed
	}
	if session != nil {
		it.WorkerSessionID = session.ID
		it.CostUSD = session.Cost
		it.PromptTokens = int64(session.PromptTokens)
		it.CompletionTokens = int64(session.CompletionTokens)
		it.ReasoningTokens = int64(session.ReasoningTokens)
		it.FallbackModel = session.FallbackModel
	}
	withTaskAttribution(it, task)
	return it
}

// workspaceRoot resolves the host workspace root the same way the agent manager
// does (config, then ./workspace), so worktree operations target the same dir
// the sandbox bind-mounts.
func (r *Runner) workspaceRoot() string {
	if r.cfg != nil && strings.TrimSpace(r.cfg.WorkspaceRoot) != "" {
		return r.cfg.WorkspaceRoot
	}
	if abs, err := filepath.Abs("workspace"); err == nil {
		return abs
	}
	return "workspace"
}

// taskWorkspaceDir returns the working directory a non-worktree scheduled run
// gets (#1543): <root>/tasks/<lineage_id>/ — one directory per JOB, shared by
// every recurrence occurrence, re-run and clone of that job and by nothing
// else, so a daily job still finds its own previous downloads and never
// another job's leftovers. Before this every such run worked in the shared
// root: ~80 entries from every job and client on the box, other jobs' scripts
// that later runs picked up and executed, stale status files the end-of-run
// audit then treated as evidence about THIS run. The directory sits under the
// root the sandbox already bind-mounts, so no mount changes; the supporting-doc
// symlinks are seeded into it exactly as they were into the root, and the
// per-run MCP dirs (mcp-runs/) stay where they are. FLEET_SCHEDULED_SHARED_
// WORKSPACE=1 restores the shared root. A directory that cannot be created
// falls back to the root with a log line rather than failing the run.
//
// The directory is made under its reclaim.TaskDirs lock, which the workspace
// sweep holds while it decides a job directory is an orphan and removes it
// (storage.SweepTaskWorkspaces). This task's row is live before its run gets
// here, so the sweep either sees it and keeps the directory, or removed the
// directory before this makes a fresh one — never while the run works in it.
func (r *Runner) taskWorkspaceDir(ctx context.Context, task *models.Task) string {
	root := r.workspaceRoot()
	if task == nil || (r.cfg != nil && r.cfg.ScheduledSharedWorkspace) {
		return root
	}
	lineage := task.WorkspaceLineage().String()
	dir := tools.TaskWorkspaceDir(root, lineage)
	if dir == root {
		return root
	}
	key := reclaim.TaskWorkspaceKey(lineage)
	unlock := reclaim.TaskDirs.Lock(key)
	err := os.MkdirAll(dir, 0o750)
	if err == nil && taskDirMade != nil {
		taskDirMade(key)
	}
	unlock()
	if err != nil {
		logging.From(ctx).Warn("scheduled task: could not create per-job workspace (falling back to the shared root)", "task_id", task.ID, "dir", dir, "err", err)
		return root
	}
	return dir
}

// withTaskDownloadLedger attaches the job folder's download record to ctx
// when the run works in its own tasks/<lineage> folder. A worktree run, a
// run in the shared root (FLEET_SCHEDULED_SHARED_WORKSPACE=1, or a folder
// that could not be made) and a runner with no ledger get none: the record is
// per folder, and those directories are not one job's.
func (r *Runner) withTaskDownloadLedger(ctx context.Context, task *models.Task, wtPath, effectiveWorkspace string) context.Context {
	if r.downloadLedgerFor == nil || task == nil || wtPath != "" {
		return ctx
	}
	lineage := task.WorkspaceLineage().String()
	jobDir, err := filepath.Abs(tools.TaskWorkspaceDir(r.workspaceRoot(), lineage))
	if err != nil || jobDir != effectiveWorkspace || filepath.Base(jobDir) != lineage {
		return ctx
	}
	return tools.WithDownloadLedger(ctx, jobDir, r.downloadLedgerFor(lineage))
}

// taskDirMade is a test seam run while taskWorkspaceDir or openTaskMCPRunDir
// holds a directory's reclaim.TaskDirs lock, right after making it; nil in
// production.
var taskDirMade func(key string)

// runSandboxScope decides what of the workspace root a scheduled run's
// sandbox mounts (#1897). #1543 gave each job its own working directory, but
// the sandbox still bind-mounted the whole root read-write, so bash and
// run_python could `ls ..` every other job's and conversation's directory and
// read — or overwrite — their files; models did exactly that after an elided
// tool result and answered from another job's numbers. A run whose effective
// workspace is its own job directory now gets a sandbox that mounts only:
//
//   - that directory, read-write;
//   - the pool's read-only mounts (supporting docs, the shared file library,
//     the staged skills) EXCEPT the whole mcp-runs/ tree;
//   - this occurrence's own mcp-runs/task-<id>, read-only, when one of its
//     selected MCP servers uses ${FLEET_WORKSPACE} — created here, before the
//     sandbox starts, because a mount source must exist when it is mounted.
//
// It returns nil — the whole-root mount, as before — for a worktree run (its
// git metadata lives in the root repository's .git, which the worktree
// needs), under FLEET_SCHEDULED_SHARED_WORKSPACE=1 (the operator asked for
// the shared root), when the job directory fell back to the root, and for a
// focused caller that set no working directory.
func (r *Runner) runSandboxScope(ctx context.Context, task *models.Task, wtPath string) (*sandbox.WorkspaceScope, error) {
	if task == nil || wtPath != "" {
		return nil, nil
	}
	dir := tools.ForcedWorkingDirFromContext(ctx)
	if dir == "" {
		return nil, nil
	}
	root := r.workspaceRoot()
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if !strictlyInside(root, dir) {
		return nil, nil
	}
	runsBase := agentcore.PerRunMCPWorkspaceBase(root)
	scope := &sandbox.WorkspaceScope{Dir: dir, Withhold: []string{runsBase}}
	if !taskCredentialAllowlist(task).DeniesAll() && r.selectionUsesMCPRunDir(r.taskMCPSelection(task)) {
		runDir, run, err := openTaskMCPRunDir(ctx, task)
		if err != nil {
			return nil, fmt.Errorf("prepare MCP run dir for the scoped sandbox: %w", err)
		}
		_ = run.Close()
		// The MCP run dir hangs off FLEET_WORKSPACE_ROOT, the runner's root
		// off the config; they are one directory on every real deployment.
		// If they ever differ the dir was never inside the sandbox's mounts,
		// so leave it out rather than fail the scoped take.
		if strictlyInside(root, runDir) {
			scope.ReadOnly = append(scope.ReadOnly, runDir)
		} else {
			logging.From(ctx).Warn("scheduled task: MCP run dir is outside the workspace root; not mounted in the scoped sandbox", "task_id", task.ID, "run_dir", runDir, "root", root)
		}
	}
	return scope, nil
}

// strictlyInside reports whether path lies strictly beneath root (lexically,
// both already absolute): not root itself, not outside it.
func strictlyInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// configureRunWorkspace binds every sandbox and in-process file resolver to
// the same effective root, then installs the governed output-artifact writer.
// Keeping this as one seam prevents non-worktree scheduled runs from returning
// a relative recovery path that view_file resolves against the server cwd.
func configureRunWorkspace(ctx context.Context, sb *sandbox.Sandbox, wtPath, sharedRoot string) (context.Context, func(), string, error) {
	if sb == nil {
		return ctx, func() {}, "", fmt.Errorf("configure scheduled workspace: nil sandbox")
	}
	effectiveRoot := tools.ForcedWorkingDirFromContext(ctx)
	if effectiveRoot == "" {
		effectiveRoot = wtPath
		if effectiveRoot == "" {
			effectiveRoot = sharedRoot
		}
	}
	if abs, err := filepath.Abs(effectiveRoot); err == nil {
		effectiveRoot = abs
	} else {
		return ctx, func() {}, "", fmt.Errorf("resolve scheduled workspace root: %w", err)
	}
	ctx = tools.WithForcedWorkingDir(ctx, effectiveRoot)
	sb.SetDefaultWorkingDir(effectiveRoot)
	// Seed the supporting-doc symlinks chat workspaces get from
	// EnsureWorkspaceDir (#1290): without them the system prompt's bare
	// `protocols/foo.yaml` convention — which the audit enforcement itself
	// relies on ("read protocols/self-audit.md") — resolves to nothing in a
	// scheduled or one-shot workspace. Best-effort, exactly like the chat path.
	tools.SeedSupportingDocSymlinks(effectiveRoot)
	if err := sb.BindFileOpRoot(ctx, effectiveRoot); err != nil {
		return ctx, func() {}, "", fmt.Errorf("bind scheduled file capability: %w", err)
	}
	// A non-worktree task shares effectiveRoot with other scheduled tasks. Fixed
	// artifact paths there could be replaced by another live run and leak its
	// governed result through this run's recovery hint. Keep the hard output cap
	// but disable retention unless the task owns an isolated worktree root.
	if wtPath == "" {
		return ctx, func() {}, effectiveRoot, nil
	}
	artifactCtx, release, err := tools.WithSandboxModelOutputArtifacts(ctx, sb, effectiveRoot)
	if err != nil {
		return ctx, func() {}, "", fmt.Errorf("install governed tool-output artifact scope: %w", err)
	}
	return artifactCtx, release, effectiveRoot, nil
}

// privateEmailsRequestMeta is the MCP request `_meta` of a run of a task set
// to send privately (models.Task.PrivateEmails), or nil.
func privateEmailsRequestMeta(private bool) map[string]any {
	if !private {
		return nil
	}
	return map[string]any{mcp.PrivateEmailsMetaKey: true}
}

// resolveVerifierModel resolves the dedicated end-of-run verifier
// (FLEET_VERIFIER_MODEL). Unset returns nil, and the verifier judges with the
// run's own model; the fallback model only retries a verifier call that
// produced no verdict (agent.endOfRunVerifierModel). A configured slug that
// does not resolve returns runModel: configuring a verifier enables
// verification, so a bad slug must not silently switch it off on a run with no
// fallback model.
func (r *Runner) resolveVerifierModel(ctx context.Context, task *models.Task, runModel fantasy.LanguageModel) fantasy.LanguageModel {
	return verifierModelFor(ctx, r.cfg.VerifierModel, task.ID.String(), runModel, r.mgr.Resolve)
}

// verifierModelFor is resolveVerifierModel with the slug and resolver passed
// in, so the unresolved-slug branch is testable without a Manager.
func verifierModelFor(ctx context.Context, slug, taskID string, runModel fantasy.LanguageModel, resolve func(context.Context, string) (fantasy.LanguageModel, error)) fantasy.LanguageModel {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil
	}
	vm, err := resolve(ctx, slug)
	if err != nil {
		logging.From(ctx).Warn("scheduled task: verifier model unresolved; the run's own model will verify", "task_id", taskID, "slug", slug, "err", err)
		return runModel
	}
	return vm
}

// runWorker executes ONE worker pass: it resolves the model, acquires the
// sandbox + MCP, runs the agent to completion, and (when lc != nil) evaluates
// the loop exit condition while the sandbox is still live. extraPrompt carries a
// prior iteration's output forward as additional context (empty on the first /
// only pass). It returns the session, whether the exit condition passed (always
// true / unused when lc == nil), the exit-condition result label, and any run
// error.
func (r *Runner) runWorker(ctx context.Context, task *models.Task, extraPrompt string, lc *models.LoopConfig, wt *runWorktree) (*models.LogSession, bool, string, error) {
	wtPath := wt.dir()
	requirements, rosterNarrowing, err := r.checkTaskRequirementsAndRoster(task)
	if err != nil {
		return nil, false, "", err
	}
	// Resolve the task's model: its pinned slug, else the live task tier (the
	// admin task_model setting, else FLEET_TASK_MODEL, else the advanced tier),
	// read per run so a tier change reaches the next run of an unpinned task.
	modelSlug := agentcore.CurrentTaskModel()
	if task.Model != nil && strings.TrimSpace(*task.Model) != "" {
		modelSlug = strings.TrimSpace(*task.Model)
	}
	model, providerFallbacks, err := r.mgr.ResolveWithFallbacks(ctx, modelSlug)
	if err != nil {
		return nil, false, "", fmt.Errorf("resolve scheduled model %q: %w", modelSlug, err)
	}
	var (
		fallback     fantasy.LanguageModel
		fallbackSlug string // the fallback as configured, for spend attribution
	)
	if task.FallbackModel != nil && strings.TrimSpace(*task.FallbackModel) != "" {
		if fb, ferr := r.mgr.Resolve(ctx, strings.TrimSpace(*task.FallbackModel)); ferr == nil {
			fallback, fallbackSlug = fb, strings.TrimSpace(*task.FallbackModel)
		}
	} else if r.cfg.TaskFallbackModel != "" {
		if fb, ferr := r.mgr.Resolve(ctx, r.cfg.TaskFallbackModel); ferr == nil {
			fallback, fallbackSlug = fb, r.cfg.TaskFallbackModel
		}
	}
	if fallback != nil {
		providerFallbacks = nil
	}

	verifier := r.resolveVerifierModel(ctx, task, model)

	// Acquire the execution sandbox for this task. Scheduled runs are
	// network-SEALED by default (--network=none, same as interactive lockdown)
	// because unattended runs have no human on the loop; a task opts into
	// outbound egress only via its AllowNetwork field. See takeTaskSandbox.
	scope, err := r.runSandboxScope(ctx, task, wtPath)
	if err != nil {
		return nil, false, "", err
	}
	sb, cleanup, err := takeTaskSandbox(ctx, r.mgr.SandboxPool(), task, scope, wt.mount())
	if err != nil {
		return nil, false, "", fmt.Errorf("take sandbox: %w", err)
	}
	defer cleanup()
	// The host only registers the worktree; the first pass creates its branch
	// and fills it here, inside the sandbox (see checkoutInSandbox). A looped
	// task's later passes find it checked out.
	if wt != nil && !wt.checkedOut.Load() {
		if err := checkoutInSandbox(ctx, sb, wt.path, wt.branch, wt.base); err != nil {
			return nil, false, "", fmt.Errorf("check out the worktree: %w", err)
		}
		wt.checkedOut.Store(true)
	}

	// Scope every scheduled run to a concrete directory inside the bind-mounted
	// workspace. Worktree-enabled runs use their exact per-run worktree (#180);
	// ordinary runs use the configured workspace root. Previously the latter
	// left relative file tools resolving against Fleet's process cwd while the
	// container used the workspace mount, breaking parity and making a narrow
	// FileOp capability impossible (#784). The same root also scopes governed,
	// sandbox-readable model-output recovery (#793).
	// Two complementary seams cover the tool surface:
	//   - Sandbox.SetDefaultWorkingDir fills the cwd of any bash/run_python call
	//     that arrives with an empty WorkingDir, so the default applies host-side.
	//   - WithForcedWorkingDir scopes the IN-PROCESS tool layer (bash/run_python/
	//     file tools), whose resolvers otherwise default an empty working dir to
	//     the process cwd before the sandbox seam can fill it.
	// Run normally threads the absolute root in context; configureRunWorkspace
	// also derives it for focused runWorker/one-shot callers that bypass Run.
	artifactCtx, releaseArtifacts, toolRoot, artifactErr := configureRunWorkspace(ctx, sb, wtPath, r.workspaceRoot())
	if artifactErr != nil {
		return nil, false, "", artifactErr
	}
	ctx = artifactCtx
	defer releaseArtifacts()
	if wtPath != "" {
		logging.From(ctx).Info("scheduled task: git worktree isolation active; tool calls scoped to the worktree", "task_id", task.ID, "tool_root", toolRoot)
	}

	// nil Browserbase resolver: a scheduled run has no per-user connector key
	// wired here, so browserbase_live_view falls back to the host env
	// BROWSERBASE_API_KEY (docs/BROWSERBASE.md). Wiring the task owner's
	// connection through is a follow-on, not a silent gap.
	//
	// The host-side network tools follow the run's sandbox egress
	// (scheduledHostEgress): absent or refusing when sealed, held to the
	// allowlist in allowlisted mode.
	egressMode, egressAllowlist := r.mgr.SandboxPool().EgressDefault()
	turnTools := tools.NewTurnTools(sb, nil, scheduledHostEgress(task, egressMode, egressAllowlist))

	// Drop the interactive staging-card tools (preview_email, schedule_task,
	// suggest_advanced_model, propose_memory). Only the interactive
	// orchestration guard gives them behavior; headless they are a tripwire
	// that FAILS the whole run on first call (a model that finished a 16-minute
	// report and called preview_email to present it dead-lettered the task).
	// A scheduled task that needs to spawn tasks opts into create_task below.
	scheduledTools := tools.ExcludeInteractiveOnly(turnTools.Tools)

	// create_task (#277) is appended ONLY for a task that opted in. See
	// maybeAppendCreateTaskTool for the gate rationale.
	nativeTools := r.maybeAppendCreateTaskTool(ctx, scheduledTools, task)

	// Unattended built-in policy (ADR-0094, docs/UNATTENDED-BUILTINS.md):
	// the bundle may strip create_task / web_fetch / download_url from every
	// scheduled run.
	nativeTools = applyUnattendedBuiltinPolicy(ctx, nativeTools, task)

	// #191 git-metadata tools (suggest_branch_name / suggest_commit_message /
	// suggest_pr_description) are wired into the SCHEDULED native set only:
	// autonomous agents that produce branches/commits/PRs are the use case, and
	// a task's MCP selection is narrow, so the 3 extra tools stay well clear of
	// the 128-tool ceiling that the interactive chat turn runs near (#433/#449).
	// They resolve through the SAME host-side Manager resolver the run uses for
	// its main model (r.mgr), so the operator's key never enters the sandbox.
	// MetadataModel defaults to the title model in config.Load; an empty slug
	// (only reachable via a test double) makes the tool return a clear error.
	nativeTools = append(nativeTools, tools.MetadataTools(r.mgr, r.cfg.MetadataModel)...)

	// self-wake (docs/SELF-WAKE.md): sleep / wake_on_event park the task and
	// let the scheduler re-queue it on a deadline or a named event. The
	// handler installed by the runner is what registers the tools; absent →
	// the model never sees them.
	if tools.WakeHandlerInstalled(ctx) {
		nativeTools = append(nativeTools, tools.NewSleepTool(time.Now), tools.NewWakeOnEventTool(time.Now))
	}

	// publish_artifact (#204) lets a run mark workspace files as named, downloadable
	// deliverables (a curated manifest, distinct from the raw workspace the
	// file-browser endpoints already expose). Wired ONLY when the runner installed
	// an artifact collector on the run context (the production path); tests and the
	// cutlass one-shot leave it unset, so the tool is absent and behaviour is
	// unchanged. Scheduled-only and ungated — it only records files in the run's own
	// workspace, granting no access the operator didn't already have.
	if ac := ArtifactCollectorFromContext(ctx); ac != nil {
		// The workspace root is the non-worktree run's effective workspace (the
		// dir the #287 file browser serves); a worktree run's forced working dir
		// takes precedence inside the tool.
		nativeTools = append(nativeTools, tools.NewPublishArtifactTool(ac, r.workspaceRoot()))
	}

	maxIter := r.cfg.LiveMaxIterations()
	if task.MaxIterations != nil && *task.MaxIterations > 0 {
		maxIter = *task.MaxIterations
	}

	// Wire per-task MCP credential-account isolation. Broker mode opens one
	// child-owned scope per run; the compatibility path builds the same dedicated
	// always-on-plus-optional selection locally.
	//
	// An unattended run retries a server's fast, transient registration
	// failure (a DNS blip, a vendor's "temporarily unavailable") a few seconds
	// apart before skipping it. mcpCtx carries ONE retry allowance
	// (mcp.MaxConnectRetryBudget) shared by the bundle binding and the remote
	// overlay below, so the retry never adds more than that to the run.
	mcpCtx := mcp.WithConnectRetry(ctx)
	mcpBinding, err := r.bindTaskMCPRuntime(mcpCtx, task)
	if err != nil {
		return nil, false, "", err
	}
	defer mcpBinding.cleanup()

	// Per-user remote (hosted) MCP overlay (#443): wire the task owner's
	// OAuth-connected servers via the SAME composite mechanism the chat path uses,
	// so a headless run reaches them without mutating the shared/per-run client.
	// Optional servers stay best-effort. An explicitly required server missing
	// from the resulting roster fails preflight before model execution.
	remoteOverlay, err := r.buildTaskRemoteOverlayChecked(mcpCtx, task, mcpBinding, requirements, nativeTools)
	if err != nil {
		return nil, false, "", err
	}
	defer remoteOverlay.Close()

	// Roster narrowing (#1603): see taskRosterAllowlist.
	mcpToolAllowlist := r.taskRosterAllowlist(requirements, rosterNarrowing, mcpBinding, remoteOverlay)

	// The task owner's builder skills + propose_skill staging (docs/SKILLS.md):
	// resolve the owner once, mirror the remote-overlay best-effort posture —
	// an unresolvable owner just runs without the capability, never fails the
	// run.
	ownerSkillEmail := r.resolveOwnerEmail(ctx, task)

	// shared_file_write (ADR-0114) writes as the task owner, from this task.
	// An unresolvable owner leaves the handler unset: the tool then answers
	// that it is unavailable, rather than writing under no name.
	if r.sharedFileWriterFor != nil && ownerSkillEmail != "" {
		ctx = tools.WithSharedFileWriteHandler(ctx, r.sharedFileWriterFor(ownerSkillEmail, "task:"+task.ID.String()))
	}

	// Per-task persona override (#221): a task may name a personas/<name>.yaml to
	// swap in specialized domain expertise; empty uses the runner's global persona.
	taskSystemPrompt, taskPersona := r.taskPromptAndPersona(ctx, task)
	// What only this run's prompt carries. It is kept apart from the static
	// base so the agent can place the Agent Notes between the two.
	runSections := ""

	// Resumed after ask (#510): this run follows a human answer to a question a
	// prior run posed. Inject the Q&A so the agent continues with the answer in
	// hand; the runner clears the pending columns once the run has started.
	// ADR-0111 removed the ask tool, so only a task paused before then (and
	// answered through the A2A input-required follow-up) reaches this.
	if strings.TrimSpace(task.PendingAnswer) != "" {
		runSections += "\n\n## Resumed — Human Answer\n\n" +
			"A previous run of this task paused to ask a human a question. Continue the task using their answer.\n\n" +
			"Your question was: " + strings.TrimSpace(task.PendingQuestion) + "\n\n" +
			"The human answered: " + strings.TrimSpace(task.PendingAnswer) + "\n"
	}

	// Woken after self-wake (docs/SELF-WAKE.md): this run follows a sleep /
	// wake_on_event a prior run parked on. Inject WHY it woke and the note the
	// agent left itself; the runner clears the wake columns at the terminal
	// transition (like the Q&A columns, #582) so a retried woken run still
	// sees them.
	if strings.TrimSpace(task.WakeReason) != "" {
		runSections += "\n\n## Woken — Continue\n\n" +
			"A previous run of this task paused itself and scheduled this wake-up. Continue the task.\n\n" +
			"Why you woke: " + strings.TrimSpace(task.WakeReason) + "\n\n" +
			"Your note to yourself was: " + strings.TrimSpace(task.WakeNote) + "\n"
	}

	// Recurring context carry (#504): when the task opted into carry_context, the
	// runner installs a BOUNDED handoff from the prior run (its final answer,
	// clamped) — inject it as a "## Previous Run" section so this run continues
	// from where the last one left off. Deterministic + cheap: no whole-transcript
	// replay, no extra LLM call.
	if prior := PriorRunContextFromContext(ctx); prior != "" {
		runSections += "\n\n## Previous Run\n\n" +
			"This recurring task carries context across runs. The previous run's final output was:\n\n" +
			prior + "\n\nContinue from there; do not repeat work already done unless the schedule implies a fresh pass.\n"
	}

	// Structured-output mode (#244): when the task declares an output_schema, tell
	// the agent its final answer must be JSON conforming to that schema. The
	// runner Pool validates the produced output against the same schema after the
	// run and persists the result in the task's output_json.
	runSections += structuredoutput.PromptAugmentation(task.OutputSchema)

	runSections = r.appendOwnerSkills(ctx, runSections, ownerSkillEmail)

	// Shared file library announcement (#1301): the workspace already carries
	// the readable shared/ tree (#1290 seeds the symlink; the staged copy is
	// mounted on both backends), but nothing told the model it exists — so
	// "attach historical data once, every run uses it" only worked when a
	// prompt happened to name a file. Same renderer as chat turns; computed
	// once per run, so the run's system prompt stays byte-stable across its
	// turns (docs/PROMPT-CACHE-CONTRACT.md).
	runSections = r.appendSharedFilesSection(ctx, runSections)

	a := agent.NewAgent(agent.Options{
		AuditProtocolRef:    agent.AuditProtocolRef(r.protocolsDir),
		Config:              r.cfg,
		Model:               model,
		FallbackModel:       fallback,
		FallbackModels:      providerFallbacks,
		MCPClient:           mcpBinding.client,
		MCPBroker:           mcpBinding.broker,
		MCPCatalog:          mcpBinding.catalog,
		MCPToolAllowlist:    mcpToolAllowlist,
		NativeTools:         nativeTools,
		SystemPrompt:        taskSystemPrompt,
		RunPromptSections:   runSections,
		Persona:             taskPersona,
		MaxIterations:       maxIter,
		MaxCostUSD:          derefFloat(task.MaxCostUSD),
		MaxTotalTokens:      derefInt(task.MaxTotalTokens),
		Sandbox:             sb,
		NotesProvider:       r.notesProvider,
		NoteProposer:        r.noteProposer,
		SkillProposer:       r.taskSkillProposer(ownerSkillEmail),
		TaskID:              task.ID,
		CredentialAllowlist: taskCredentialAllowlist(task),
		// Every email dispatch in this run sends checked
		// private copies of its attachments from the run's own working
		// directory or the shared library, as a chat turn does.
		PrepareEmailAttachments: scheduledEmailAttachmentSnapshotter(r.workspaceRoot(), toolRoot, r.cfg.EmailAttachmentDir),
		// A task set to send privately: every MCP call of the run says so, and
		// the bundle's email sender keeps the email out of the team Outbox.
		MCPRequestMeta:     privateEmailsRequestMeta(task.PrivateEmails),
		MCPRosterNarrowing: rosterNarrowing,
		ThinkingBudget:     task.ThinkingBudgetTokens,
		PersonaPolicy:      r.personaPolicy(taskPersona),
		OutputSchema:       task.OutputSchema,
		Overlay:            remoteOverlay,
		VerifierModel:      verifier,
		// Deterministic completion predicate (#1602): the producer-declared
		// EXECUTION REQUIREMENTS completion.any_succeeded, resolved against this
		// run's roster at dispatch. nil = none declared, verifier as before.
		CompletionAnySucceeded: requirements.completionTools(),
		// Its optional blocked rule (completion.blocked_when): a run the
		// predicate completed whose recording call declared a blocked outcome
		// finishes as success with run outcome "blocked".
		CompletionBlockedWhen: requirements.completionBlockedWhen(),
	})

	// On a retry (a prior attempt failed transiently and was re-queued), warn the
	// agent so it can guard non-idempotent external side-effects: a counter alone
	// can't prevent a re-run from re-sending an email / re-charging / re-mutating
	// state, so the agent must verify before repeating. Only the integer attempt
	// number is injected — no prior error text (which could carry leaked context).
	prompt := task.Prompt
	if task.AttemptCount > 0 {
		prompt = fmt.Sprintf(
			"[retry] This is attempt %d of a previously-failed run. Before repeating any external "+
				"side-effect (sending email, payments, creating/mutating records), VERIFY it was not "+
				"already performed by an earlier attempt; do not duplicate it.\n\n%s",
			task.AttemptCount+1, task.Prompt)
	}
	// Owner-visible degradation notice (#443): a headless run can't re-prompt the
	// user to log in, so a connected remote MCP server whose token needs re-auth is
	// skipped. Surface it in the run transcript so the owner sees the task did less
	// than expected, and tell the agent so it doesn't silently rely on missing tools.
	prompt = withSkippedRemoteNotice(ctx, task, remoteOverlay, prompt)
	// A worktree run's git works in a repository whose .git is mostly
	// read-only to it: say up front what works, what does not, and which
	// error lines are expected (ADR-0118).
	prompt = withWorktreeNotice(prompt, wt)
	// Loop context (#179): a prior iteration's output is fed forward so the worker
	// can improve on it. Empty on the first / only pass.
	if strings.TrimSpace(extraPrompt) != "" {
		prompt = fmt.Sprintf(
			"%s\n\n---\nA previous attempt did NOT pass verification. Its output follows; "+
				"diagnose why it failed and produce a corrected result:\n---\n%s",
			prompt, extraPrompt)
	}
	// Start-of-run create reconciliation (#717): if the run's resolved MCP
	// workspace holds unresolved pre-POST create markers (a prior process died
	// between submitting a create and recording its outcome), append the
	// mandatory reconciliation sweep so this run verifies before it re-creates.
	// Appended to the TASK prompt, never the cached system prefix
	// (docs/PROMPT-CACHE-CONTRACT.md).
	prompt = agentcore.AugmentTaskWithCreateReconciliation(ctx, prompt, mcpBinding.workdir)
	// Outbound A2A recursion guard (#1368): the run's inbound delegation depth
	// rides the call context down to the a2a peer tools (it survives every
	// derivation to the transport call), so a task that itself arrived over
	// A2A refuses to re-delegate past FLEET_A2A_MAX_DELEGATION_DEPTH — on the
	// shared client as much as on a per-run one. Broker deployments carry the
	// same value in the scope policy instead (the context cannot cross stdio).
	ctx = mcp.WithA2ADepth(ctx, task.A2ADelegationDepth)
	runErr := a.Execute(ctx, prompt)
	session := convertLogSession(a.LogSession())
	if session != nil {
		// The model that billed the run, when it fell back: the iteration
		// row files the spend under it, not the task's model (F-209).
		session.FallbackModel = fallbackSpendModel(a.ServedModel(), model, fallback, fallbackSlug, r.mgr.RouteSlug)
	}
	if runErr != nil {
		return session, false, "", runErr
	}
	if lc == nil {
		// One-shot task: no exit condition to evaluate. "passed" is unused.
		return session, true, "", nil
	}
	// Evaluate the loop exit condition while the sandbox is still live (the
	// shell: form runs a command in it). model/fallback back the llm: form.
	passed, result := r.evaluateExitCondition(ctx, lc, sb, session, fallback)
	return session, passed, result, nil
}

// fallbackSpendModel names the model a run's spend is filed under when a
// model other than the task's own served it, or "" when the task's own model
// did (or nothing did: no step reported usage), so the iteration keeps the
// task's model (F-209). served is the route that produced the run's last
// metered step (agentcore.Result.ServedModel), so a fallback that was promoted
// but failed before answering is never named. Routes are compared by provider
// and model (agentcore.SameModelRoute): the same model slug served by another
// provider is a fallback, and its spend is that provider's. The task's
// fallback model is named as configured (fallbackSlug, provider prefix and
// all), so its runs share one bucket with runs of tasks pinned to it; a
// provider-chain failover is named by routeSlug, the form that routes back to
// the provider that billed it.
func fallbackSpendModel(served, primary, fallback fantasy.LanguageModel, fallbackSlug string, routeSlug func(fantasy.LanguageModel) string) string {
	switch {
	case served == nil || agentcore.SameModelRoute(served, primary):
		return ""
	case fallbackSlug != "" && agentcore.SameModelRoute(served, fallback):
		return fallbackSlug
	default:
		return routeSlug(served)
	}
}

// taskCredentialAllowlist converts the task's persisted credential allowlist
// (#184) into the agentcore form the run loop's Gate-3 enforces. nil → nil
// (inherit global); the nil-vs-empty distinction is preserved so an empty list
// still denies all MCP calls.
func taskCredentialAllowlist(task *models.Task) agentcore.CredentialAllowlist {
	if task.CredentialAllowlist == nil {
		return nil
	}
	al := make(agentcore.CredentialAllowlist, 0, len(task.CredentialAllowlist))
	for _, e := range task.CredentialAllowlist {
		al = append(al, agentcore.CredentialAllowlistEntry{Server: e.Server, Account: e.Account})
	}
	return al
}

// withSkippedRemoteNotice prefixes the prompt with the owner-visible
// degradation notice for hosted connectors the overlay could not mount (login
// expired, or a pinned seat not connected — #988). Unchanged prompt when
// nothing was skipped.
func withSkippedRemoteNotice(ctx context.Context, task *models.Task, overlay *agent.RemoteMCPOverlay, prompt string) string {
	if overlay == nil || len(overlay.Skipped) == 0 {
		return prompt
	}
	logging.From(ctx).Warn("scheduled task: skipped remote MCP servers", "task_id", task.ID, "skipped", agent.SkippedForLog(overlay))
	// The reason per connector decides the advice the result should carry
	// (F10): a dead login is fixed by the owner reconnecting, a vendor that
	// did not answer is not.
	// Names are user-authored (and a shared connection's name is authored by
	// someone else), so they are reduced to the tool-name grammar before they
	// enter the prompt, as the chat path does.
	var reauth, down, seats, capped, unknown []string
	for _, raw := range overlay.Skipped {
		name := agentcore.PromptSafeName(raw)
		switch overlay.SkipReason(raw) {
		case agent.SkipReasonSeatNotConnected:
			seats = append(seats, name)
		case agent.SkipReasonNeedsReauth:
			reauth = append(reauth, name)
		case agent.SkipReasonUnreachable:
			down = append(down, name)
		case agent.SkipReasonOverlayCap:
			capped = append(capped, name)
		default:
			unknown = append(unknown, name)
		}
	}
	var sb strings.Builder
	sb.WriteString("[notice] Remote MCP connectors unavailable this run — proceed without them; if the task depends on one, say so in your result rather than guessing.")
	if len(reauth) > 0 {
		sb.WriteString(" Login expired or rejected (the task owner must reconnect them in Settings → Connections): " + agent.JoinSkipNoticeNames(reauth) + ".")
	}
	if len(down) > 0 {
		sb.WriteString(" Did not respond this run (the vendor or the network, not the login — a later run may succeed; do not ask for a reconnect): " + agent.JoinSkipNoticeNames(down) + ".")
	}
	if len(seats) > 0 {
		sb.WriteString(" Pinned to an account that is not connected (the task owner must connect it in Settings → Connections): " + agent.JoinSkipNoticeNames(seats) + ".")
	}
	if len(capped) > 0 {
		fmt.Fprintf(&sb, " Left out because the task owner has more hosted connections than fleet mounts in one run (at most %d; connections the task names are mounted first, so name the ones it needs): %s.", agent.MaxOverlayServers, agent.JoinSkipNoticeNames(capped))
	}
	if len(unknown) > 0 {
		sb.WriteString(" Could not be mounted for a reason fleet could not classify (the task owner should check them in Settings → Connections; do not assert whether the login is the cause): " + agent.JoinSkipNoticeNames(unknown) + ".")
	}
	sb.WriteString("\n\n")
	sb.WriteString(prompt)
	return sb.String()
}

// buildTaskRemoteOverlay resolves the task owner's email (creator UUID →
// chat-side email) and builds a per-user remote-MCP overlay (#443) for the run.
// Returns nil (a no-op overlay) when the feature is off, the owner can't be
// resolved, or no server is connected — all best-effort, never fatal.
//
// Seats (#988): a hosted connection the task's mcp_selection names with an
// account is PINNED to that seat; every other connected name mounts on its
// owner-flagged default seat (the pre-#988 "auto-available" behaviour). The
// one fatal case is a selection entry that names neither a bundle server nor
// one of the owner's hosted connections — that is a misspelled or gated-off
// server, and the run must not proceed as if the operator's pin were honored.
func (r *Runner) buildTaskRemoteOverlay(ctx context.Context, task *models.Task, baseCatalog []mcp.ServerTool) (*agent.RemoteMCPOverlay, error) {
	_, remotePins := r.splitTaskMCPSelection(task)
	if (r.openRemoteMCPOverlay == nil && r.remoteMCP == nil) || r.ownerEmail == nil || task.CreatedBy == nil {
		if len(remotePins) > 0 {
			return nil, unknownMCPSelectionError(remotePins)
		}
		return nil, nil
	}
	// A deny-all task reaches no connector, and the owner's hosted connections are
	// connectors the task's own mcp_selection never names — an operator auditing
	// the task sees nothing, so they must not be wired behind its back (#979).
	// Gate-3 would refuse every call anyway; stopping here also avoids minting the
	// owner's bearer tokens and dialing third-party servers for a run that can
	// never use them.
	if taskCredentialAllowlist(task).DeniesAll() {
		logging.From(ctx).Warn("scheduled task: credential allowlist denies all MCP, skipping the owner's remote connections", "task_id", task.ID)
		return nil, nil
	}
	email, err := r.ownerEmail(ctx, *task.CreatedBy)
	if err != nil {
		logging.From(ctx).Error("scheduled task: cannot resolve owner email for remote MCP", "task_id", task.ID, "err", err)
		return nil, nil
	}
	if email == "" {
		if len(remotePins) > 0 {
			return nil, unknownMCPSelectionError(remotePins)
		}
		return nil, nil
	}
	shadowed := make(map[string]bool)
	for _, st := range baseCatalog {
		shadowed[st.ServerName] = true
	}
	// Scheduled runs have no interactive Tools picker, so all of the owner's
	// connected servers participate (no opt-in filter), bounded by the overlay
	// cap; pinned names mount the pinned seat.
	sel := agent.RemoteMCPAllConnected
	if len(remotePins) > 0 {
		sel.Accounts = remotePins
	}
	// Saved browser connectors follow the run's network posture, the same
	// one its host-side network tools get (ADR-0127).
	// Without a manager (no pool) the fleet-wide mode reads as unset, as it
	// does for the run's roster.
	var pool *sandbox.Pool
	if r.mgr != nil {
		pool = r.mgr.SandboxPool()
	}
	egressMode, egressAllowlist := pool.EgressDefault()
	sel.Egress = scheduledHostEgress(task, egressMode, egressAllowlist)
	var overlay *agent.RemoteMCPOverlay
	if r.openRemoteMCPOverlay != nil {
		overlay, err = r.openRemoteMCPOverlay(ctx, email, shadowed, sel)
		if err == nil {
			err = overlay.Validate()
			if err != nil {
				overlay.Close()
			}
		}
	} else {
		overlay, err = agent.BuildRemoteMCPOverlay(ctx, r.remoteMCP, email, shadowed, sel)
	}
	if err != nil {
		logging.From(ctx).Error("scheduled task: remote-mcp overlay unavailable", "task_id", task.ID, "err", err)
		if len(remotePins) > 0 {
			overlay.Close()
			return nil, fmt.Errorf("scheduled task pins hosted connection %s %v but the remote MCP overlay is unavailable: %w", plural.Word(len(remotePins), "seat", "seats"), pinnedNames(remotePins), err)
		}
		return nil, nil
	}
	// A pinned name the overlay neither mounted nor reported skipped is not a
	// hosted connection of the owner at all — fail loudly, like the bundle
	// binder does for an unknown server name.
	if unknown := unresolvedPins(remotePins, overlay); len(unknown) > 0 {
		overlay.Close()
		return nil, unknownMCPSelectionError(unknown)
	}
	if overlay.Active() {
		logging.From(ctx).Info("scheduled task: wired remote MCP servers", "task_id", task.ID, "servers", len(overlay.Servers), "user", email)
	}
	return overlay, nil
}

// splitTaskMCPSelection partitions a task's mcp_selection into the bundle
// choices the scope binder spawns and the hosted-connection pins (#988): a
// server name in the bundle inventory is a bundle choice; any other name is
// treated as a hosted connection pin (name → account label; "" = default
// seat). Whether such a name really is one of the owner's connections is
// checked once the overlay resolves (unresolvedPins).
//
// A runner with no remote-MCP capability at all keeps every name on the bundle
// side, so the binder's own unknown/disabled-server refusal fires exactly as
// before (#988 changes nothing for deployments without hosted connections).
func (r *Runner) splitTaskMCPSelection(task *models.Task) (agentcore.MCPSelection, map[string]string) {
	inventory := r.taskMCPServerInventory()
	remoteCapable := r.openRemoteMCPOverlay != nil || r.remoteMCP != nil
	bundle := make(agentcore.MCPSelection, 0, len(task.MCPSelection))
	var pins map[string]string
	for _, choice := range task.MCPSelection {
		name := strings.TrimSpace(choice.Server)
		if name == "" {
			continue
		}
		if _, ok := inventory[name]; ok || !remoteCapable {
			bundle = append(bundle, agentcore.MCPChoice{Server: name, Account: choice.Account})
			continue
		}
		if pins == nil {
			pins = map[string]string{}
		}
		pins[name] = strings.TrimSpace(choice.Account)
	}
	return bundle, pins
}

// unresolvedPins returns the pinned names the overlay neither mounted (any
// seat) nor listed as skipped (a known connection whose pinned seat is not
// connected, or needs re-auth).
func unresolvedPins(pins map[string]string, overlay *agent.RemoteMCPOverlay) map[string]string {
	if len(pins) == 0 {
		return nil
	}
	known := map[string]bool{}
	if overlay != nil {
		for _, seat := range overlay.Seats {
			known[seat.Server] = true
		}
		for name := range overlay.Servers {
			known[name] = true
		}
		for _, name := range overlay.Skipped {
			known[name] = true
		}
		// A skipped connection whose default seat is labelled was recorded
		// under "name_label"; the pin names the bare connection (#1656).
		for _, seat := range overlay.SkippedSeats {
			known[seat.Server] = true
		}
	}
	return pinsNotKnown(pins, known)
}

// pinsNotKnown returns the pins whose bare name and registered seat name are
// both missing from known — the one membership rule the run (overlay names)
// and the create-time check (the owner's listed connections) share.
func pinsNotKnown(pins map[string]string, known map[string]bool) map[string]string {
	var out map[string]string
	for name, acct := range pins {
		if known[name] || known[agentcore.RegisteredMCPName(name, acct)] {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = acct
	}
	return out
}

// CheckTaskMCPSelection is the create-time form of the refusal a run of task
// would hit while resolving its mcp_selection: a name that is neither a server
// in the active bundle inventory nor one of the task owner's hosted
// connections. The scheduler's create paths call it on the task they are about
// to persist (CreatedBy already set to the owner the run will resolve), so a
// selection no run could honor is refused with the run's own words instead of
// dead-lettering every occurrence.
//
// It reuses the run's resolution rather than restating it — the same
// splitTaskMCPSelection partition, the same guard order as
// buildTaskRemoteOverlay, the same membership rule (pinsNotKnown) and the same
// error text — with one difference: a run builds the owner's overlay (minting
// tokens, dialing each server), and a create only lists the owner's
// connections (HostedConnections). A seat that is connected but whose login
// has since lapsed therefore passes here and is skipped with a notice at run
// time, exactly as the run treats it.
//
// Only a definite refusal is returned. Where a run would proceed without an
// error — the owner's email lookup fails, or the selection is moot because the
// credential allowlist denies every server — this returns nil, and so does an
// infrastructure error listing the connections (the run will report it).
func (r *Runner) CheckTaskMCPSelection(ctx context.Context, task *models.Task) error {
	if task == nil || len(task.MCPSelection) == 0 {
		return nil
	}
	bundle, pins := r.splitTaskMCPSelection(task)
	denyAll := taskCredentialAllowlist(task).DeniesAll()
	// Bundle side: a remote-capable runner routes only inventory names here,
	// so this refuses only on a runner without hosted connections, where the
	// binder would refuse the unknown name. A deny-all run binds an empty
	// selection and never consults the binder (bindTaskMCPRuntime).
	if !denyAll {
		inventory := r.taskMCPServerInventory()
		for _, choice := range bundle {
			if _, ok := inventory[choice.Server]; !ok {
				return agentcore.UnknownMCPServerError(choice.Server)
			}
		}
	}
	if len(pins) == 0 {
		return nil
	}
	// buildTaskRemoteOverlay's guards, in its order.
	if (r.openRemoteMCPOverlay == nil && r.remoteMCP == nil) || r.ownerEmail == nil || task.CreatedBy == nil {
		return unknownMCPSelectionError(pins)
	}
	if denyAll {
		return nil
	}
	var email string
	if task.CreatedByUsername != nil {
		// The caller already read the owner's username, which is the address
		// ownerEmail resolves the id to (an owner change checks each row while
		// its transaction holds a scheduler connection).
		email = *task.CreatedByUsername
	} else {
		var err error
		if email, err = r.ownerEmail(ctx, *task.CreatedBy); err != nil {
			logging.From(ctx).Error("mcp selection check: cannot resolve owner email", "err", err)
			return nil
		}
	}
	if email == "" {
		return unknownMCPSelectionError(pins)
	}
	list := r.hostedConnections
	if list == nil && r.remoteMCP != nil {
		list = r.remoteMCP.ConnectedServersForUser
	}
	if list == nil {
		return nil
	}
	conns, err := list(ctx, email)
	if err != nil {
		logging.From(ctx).Error("mcp selection check: cannot list the owner's hosted connections", "err", err)
		return nil
	}
	known := make(map[string]bool, 2*len(conns))
	for _, c := range conns {
		known[c.Name] = true
		known[agentcore.RegisteredMCPName(c.Name, c.Account)] = true
	}
	if unknown := pinsNotKnown(pins, known); len(unknown) > 0 {
		return unknownMCPSelectionError(unknown)
	}
	return nil
}

func pinnedNames(pins map[string]string) []string {
	names := make([]string, 0, len(pins))
	for name, acct := range pins {
		names = append(names, agentcore.RegisteredMCPName(name, acct))
	}
	sort.Strings(names)
	return names
}

// unknownMCPSelectionError mirrors agentcore.BindMCPSelection's message for a
// selection entry that is neither a bundle server nor a hosted connection.
func unknownMCPSelectionError(pins map[string]string) error {
	if len(pins) == 1 {
		return fmt.Errorf(
			"mcp selection references server %v which is neither in the active bundle catalog nor "+
				"among the task owner's hosted connections — it is either misspelled, a bundle server "+
				"configured-but-gated-off (its default-seat credentials are unset), or a hosted connection "+
				"the owner has not connected", pinnedNames(pins))
	}
	return fmt.Errorf(
		"mcp selection references servers %v which are neither in the active bundle catalog nor "+
			"among the task owner's hosted connections — each is either misspelled, a bundle server "+
			"configured-but-gated-off (its default-seat credentials are unset), or a hosted connection "+
			"the owner has not connected", pinnedNames(pins))
}

// taskMCPBinding is the scheduled Agent's transport-neutral per-run MCP wiring.
// connectFailures are the selected bundle servers that failed to register for
// this run (credential-free), which the requirements check reads to tell a
// connector outage from a roster that genuinely lacks a server.
type taskMCPBinding struct {
	client          *mcp.Client
	broker          agentcore.MCPBroker
	catalog         []mcp.ServerTool
	workdir         string
	cleanup         func()
	connectFailures []agentcore.MCPConnectFailure
}

func (b taskMCPBinding) discoveryCatalog() []mcp.ServerTool {
	if b.catalog != nil {
		return b.catalog
	}
	if b.client != nil {
		return b.client.GetAllTools()
	}
	return nil
}

const taskMCPScopeCloseTimeout = 5 * time.Second

func (r *Runner) bindTaskMCPRuntime(ctx context.Context, task *models.Task) (taskMCPBinding, error) {
	// "May call no MCP server" is wired as "has no MCP server" (#979). Gate-3
	// already refuses every call at the broker seam, but the normal task binding
	// always adds mandatory bundle servers. A deny-all run must not spawn or
	// advertise those servers just to reject each call, so both paths below bind
	// an empty selection instead.
	denyAll := taskCredentialAllowlist(task).DeniesAll()
	if r.openTaskMCPScope == nil {
		if r.mgr != nil && r.mgr.MCPClient() == nil && r.mgr.MCPBroker() != nil {
			return taskMCPBinding{}, errors.New("scheduled MCP broker requires a task scope opener")
		}
		client, cleanup, workdir, failed, err := r.bindTaskMCP(ctx, task, denyAll)
		if err != nil {
			return taskMCPBinding{}, err
		}
		// Keep catalog nil so agentcore re-discovers the mutable local client on
		// every MCP-dirty rebuild after mcp_load_servers. discoveryCatalog still
		// snapshots it for remote-server shadowing before the run starts.
		return taskMCPBinding{client: client, workdir: workdir, cleanup: cleanup, connectFailures: failed}, nil
	}

	selection := agentcore.MCPSelection{}
	if !denyAll {
		selection = r.taskMCPSelection(task)
	}
	workdir, err := r.prepareTaskMCPWorkspace(ctx, task, selection)
	if err != nil {
		return taskMCPBinding{}, err
	}
	// The credential owner enforces this run's gates itself (#167 residual 1):
	// the Gate-2 allowlist it can also re-derive from the bundle, plus the
	// per-task Gate-3 credential pairs, which are task data it has no other
	// source for.
	policy := agent.MCPScopePolicy{
		ToolAllowlist:       r.taskMCPToolAllowlist(),
		CredentialAllowlist: taskCredentialAllowlist(task),
		A2ADepth:            task.A2ADelegationDepth,
	}
	scope, err := r.openTaskMCPScope(ctx, selection, policy, task.ID.String(), workdir)
	if err != nil {
		return taskMCPBinding{}, fmt.Errorf("open scheduled MCP scope: %w", err)
	}
	if scope == nil || scope.Close == nil {
		return taskMCPBinding{}, errors.New("open scheduled MCP scope: opener returned an incomplete scope")
	}
	cleanup := func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskMCPScopeCloseTimeout)
		defer cancel()
		if closeErr := scope.Close(closeCtx); closeErr != nil {
			logging.From(ctx).Error("scheduled task: close MCP scope failed", "task_id", task.ID, "err", closeErr)
		}
	}
	if scope.Broker == nil {
		cleanup()
		return taskMCPBinding{}, errors.New("open scheduled MCP scope: opener returned an incomplete scope")
	}
	catalog := append([]mcp.ServerTool(nil), scope.Catalog...)
	if scope.Catalog != nil && catalog == nil {
		catalog = []mcp.ServerTool{}
	}
	return taskMCPBinding{broker: scope.Broker, catalog: catalog, workdir: workdir, cleanup: cleanup, connectFailures: scope.ConnectFailures}, nil
}

func (r *Runner) taskMCPSelection(task *models.Task) agentcore.MCPSelection {
	// Hosted-connection pins (#988) are the remote overlay's business; the
	// bundle binder would reject them as unknown servers. They do not affect the
	// always-on bundle set.
	selection, _ := r.splitTaskMCPSelection(task)
	selected := make(map[string]bool, len(selection))
	for _, choice := range selection {
		selected[choice.Server] = true
	}
	for name, server := range r.taskMCPServerInventory() {
		if server.Optional || selected[name] {
			continue
		}
		selection = append(selection, agentcore.MCPChoice{Server: name})
	}
	sort.Slice(selection, func(i, j int) bool { return selection[i].Server < selection[j].Server })
	return selection
}

func (r *Runner) prepareTaskMCPWorkspace(ctx context.Context, task *models.Task, selection agentcore.MCPSelection) (string, error) {
	if !r.selectionUsesMCPRunDir(selection) {
		return "", nil
	}
	return r.stableTaskWorkdir(ctx, task)
}

// selectionUsesMCPRunDir reports whether any selected server references
// ${FLEET_WORKSPACE}, i.e. whether the run gets a per-occurrence MCP run dir.
// Shared by the MCP binding and the scoped sandbox (runSandboxScope), which
// must mount that dir, so the two cannot disagree about whether it exists.
func (r *Runner) selectionUsesMCPRunDir(selection agentcore.MCPSelection) bool {
	if r.openTaskMCPScope != nil {
		inventory := r.taskMCPServerInventory()
		for _, choice := range selection {
			if inventory[choice.Server].UsesWorkspace {
				return true
			}
		}
		return false
	}
	bases := agent.BuildMCPBases(r.cfg)
	for _, choice := range selection {
		if base, ok := bases[choice.Server]; ok && agentcore.EnvReferencesWorkspace(base.BaseEnv) {
			return true
		}
	}
	return false
}

// taskMCPRunKey is the per-occurrence MCP run dir key: mcp-runs/task-<id>.
func taskMCPRunKey(task *models.Task) string {
	return "task-" + task.ID.String()
}

// openTaskMCPRunDir opens the occurrence's MCP run dir
// (agentcore.OpenStableMCPWorkspace), making it under its reclaim.TaskDirs
// lock, the one the workspace sweep removes it under: as for the job
// directory (taskWorkspaceDir), a sweep that found no live task for it is
// done before the directory is made, or sees the task.
func openTaskMCPRunDir(ctx context.Context, task *models.Task) (string, *os.Root, error) {
	name := taskMCPRunKey(task)
	key := reclaim.MCPRunKey(name)
	defer reclaim.TaskDirs.Lock(key)()
	dir, run, err := agentcore.OpenStableMCPWorkspace(ctx, name)
	if err == nil && taskDirMade != nil {
		taskDirMade(key)
	}
	return dir, run, err
}

// stableTaskWorkdir resolves the ${FLEET_WORKSPACE} directory for a task's
// dedicated MCP client and stages its inputs into it. The directory is keyed by
// the task row id, which is the occurrence identity: a max_retries retry, an
// infra retry and a lease recovery all re-run the SAME row, so they re-mount
// the same ledger (what create reconciliation reads), while a recurring
// successor, re-run or clone is a new row and gets its own directory. A
// failure to create it fails the run's MCP setup rather than falling back to
// the unscoped shared dir.
//
// Two attempts of one row never overlap: the row is claimed under a lease and
// a retry is only queued after the failing attempt returned. A stalled worker
// whose lease expired and was recovered is the one residual overlap, and it
// already shares every other side effect of the run.
//
// The directory sits in the sandbox-writable workspace mount, so staging goes
// through the os.Root agentcore hands back (no write can leave the run dir)
// and rebuilds inputs/ from scratch every attempt (see stageTaskInputs).
func (r *Runner) stableTaskWorkdir(ctx context.Context, task *models.Task) (string, error) {
	workdir, run, err := openTaskMCPRunDir(ctx, task)
	if err != nil {
		return "", err
	}
	defer func() { _ = run.Close() }()
	if err := r.stageTaskInputs(task, run); err != nil {
		return "", fmt.Errorf("stage task inputs: %w", err)
	}
	return workdir, nil
}

func (r *Runner) taskMCPServerInventory() map[string]TaskMCPServerInfo {
	if r.mcpServerInventory != nil {
		return r.mcpServerInventory()
	}
	out := map[string]TaskMCPServerInfo{}
	if r.cfg == nil {
		return out
	}
	for name, server := range r.cfg.MCPServers {
		if server.Enabled {
			out[name] = TaskMCPServerInfo{
				UsesWorkspace: agentcore.EnvReferencesWorkspace(server.Env),
				Optional:      server.Optional,
				ToolAllowlist: append([]string(nil), server.ToolAllowlist...),
			}
		}
	}
	return out
}

// taskMCPToolAllowlist projects the live public inventory onto the Gate-2
// allowlist shape the scheduled agent gates tool registration with. Always
// non-nil so the agent prefers it over config.MCPServers, which broker mode
// scrubs after boot.
func (r *Runner) taskMCPToolAllowlist() agentcore.MCPAllowlist {
	allow := agentcore.MCPAllowlist{}
	for name, server := range r.taskMCPServerInventory() {
		if len(server.ToolAllowlist) > 0 {
			allow[name] = append([]string(nil), server.ToolAllowlist...)
		}
	}
	return allow
}

// bindTaskMCP resolves the local compatibility client the scheduled run should
// use. bindTaskMCPRuntime selects this path or the injected broker scope above.
//
//   - Every permitted task gets a DEDICATED per-run client containing all
//     non-optional servers plus its saved optional {server, account} choices.
//     Named accounts spawn <server>_<account> subprocesses whose env carries the
//     <VAR>_<ACCOUNT> overlay on cmd.Env only. Cleanup closes those subprocesses
//     at run end. A missing named-account credential is refused rather than
//     silently inheriting the default seat.
//
// A denyAll task (explicit empty credential allowlist) gets a DEDICATED EMPTY
// client on either branch: no bundle server, no http_tools, no shared-client
// fallback. See bindTaskMCPRuntime.
//
// The third return is the resolved ${FLEET_WORKSPACE} directory used for this
// task's connector ledger reconciliation ("" when no selected server references
// the token).
//
// The fourth return lists the selected servers that failed to register
// (agentcore.BindMCPSelectionReport), for the requirements check.
func (r *Runner) bindTaskMCP(ctx context.Context, task *models.Task, denyAll bool) (*mcp.Client, func(), string, []agentcore.MCPConnectFailure, error) {
	noop := func() {}
	if denyAll {
		// An empty per-run client, NOT the shared one: the shared client already
		// holds every boot-loaded bundle server, and handing it over would put that
		// whole roster in the model's tool list for a run permitted to call none of
		// it. Nothing is registered here, so there is no subprocess to reap — but
		// the client is still closed for symmetry with the dedicated path below.
		client := mcp.NewClient()
		return client, func() {
			if err := client.Close(); err != nil {
				logging.From(ctx).Error("scheduled task: error closing empty per-run MCP client", "task_id", task.ID, "err", err)
			}
		}, "", nil, nil
	}
	selection := r.taskMCPSelection(task)

	client := mcp.NewClient()
	cleanup := func() {
		if err := client.Close(); err != nil {
			logging.From(ctx).Error("scheduled task: error closing per-run MCP client", "task_id", task.ID, "err", err)
		}
	}

	// ${FLEET_WORKSPACE} (the reserved manifest-env token): a run with its OWN
	// client gets a per-task-occurrence workdir that every retry of that
	// occurrence re-mounts — cutlass-parity managed-run semantics (cross-attempt
	// ledger, managed-run detection). Minted lazily: a catalog that
	// never uses the token creates nothing on disk.
	bases := agent.BuildMCPBases(r.cfg)
	for name, base := range bases {
		// ${FLEET_TASK_ID}: stamped, substituted at spawn by agentcore.SpawnEnv
		// (after the user token, in the one shared order).
		base.TaskID = task.ID.String()
		bases[name] = base
	}
	workdir, err := r.prepareTaskMCPWorkspace(ctx, task, selection)
	if err != nil {
		cleanup()
		return nil, noop, "", nil, err
	}

	registered, failed, err := agentcore.BindMCPSelectionReport(ctx, client, selection, bases, workdir)
	if err != nil {
		cleanup() // reap any subprocesses bound before the failure
		return nil, noop, "", nil, fmt.Errorf("bind task mcp selection: %w", err)
	}
	// Inline http_tools (issue #261) are global manifest tools with no per-task
	// selection (like a non-optional server), so register them on this per-run
	// client too — otherwise a task that pins an MCP selection would silently lose
	// them. Same host-side credential path as the interactive Manager / broker.
	if r.cfg != nil {
		agent.RegisterHTTPTools(client, r.cfg.HTTPTools)
		// Outbound A2A peers (#1368), same reasoning; the task's inbound depth
		// is the default the call context normally overrides anyway.
		agent.RegisterA2APeers(client, r.cfg.A2APeers, task.A2ADelegationDepth)
	}
	logging.From(ctx).Info("scheduled task: bound MCP servers on per-run client", "task_id", task.ID, "count", len(registered), "servers", registered)
	return client, cleanup, workdir, failed, nil
}

// stageTaskInputs snapshots the task's CURRENT attachments into inputs/ of the
// run dir that run is anchored at, under the logical names referenced by the
// prompt. Source paths are server-owned names previously validated by the
// task-create handler; aliases are single path components and pair
// positionally with Files.
//
// The snapshot is rebuilt from scratch on every attempt rather than updated in
// place: a requeued task is editable, so an attachment renamed or removed
// between attempts must not linger for the retry's connector, and whatever the
// previous (sandboxed) attempt left at inputs/ — including a symlink planted
// to redirect these writes — is unlinked, never written through, and a
// directory in it the sandbox made read-only goes too (rmtree.RemoveAll).
// Files land in a fresh inputs.stage-<random> sibling that replaces inputs/
// only once complete, so a failure never leaves a partial snapshot under the
// real name.
// Everything else in the run dir (the ledger) is left alone.
func (r *Runner) stageTaskInputs(task *models.Task, run *os.Root) error {
	if err := removeInputStages(run); err != nil {
		return err
	}
	if len(task.Files) == 0 {
		if err := rmtree.RemoveAll(run, taskInputsDir); err != nil {
			return fmt.Errorf("remove previous inputs: %w", err)
		}
		return nil
	}
	if len(task.FileNames) > 0 && len(task.FileNames) != len(task.Files) {
		return fmt.Errorf("file_names must pair 1:1 with files")
	}
	stage := inputsStagePrefix + rand.Text()
	if err := run.Mkdir(stage, 0o750); err != nil {
		return fmt.Errorf("create inputs stage: %w", err)
	}
	if err := r.copyTaskInputs(task, run, stage); err != nil {
		_ = rmtree.RemoveAll(run, stage)
		return err
	}
	if err := rmtree.RemoveAll(run, taskInputsDir); err != nil {
		_ = rmtree.RemoveAll(run, stage)
		return fmt.Errorf("remove previous inputs: %w", err)
	}
	if err := run.Rename(stage, taskInputsDir); err != nil {
		_ = rmtree.RemoveAll(run, stage)
		return fmt.Errorf("publish inputs: %w", err)
	}
	return nil
}

// copyTaskInputs copies each attachment into the stage dir. O_EXCL on a dir
// this attempt just created: nothing can be pre-planted under the name, and a
// duplicate logical name is an error rather than a silent overwrite.
func (r *Runner) copyTaskInputs(task *models.Task, run *os.Root, stage string) error {
	for i, stored := range task.Files {
		logical := stored
		if len(task.FileNames) > 0 {
			logical = task.FileNames[i]
		}
		if logical == "" || logical != filepath.Base(logical) || !filepath.IsLocal(logical) {
			return fmt.Errorf("invalid logical file name %q", logical)
		}
		srcPath := filepath.Join(r.cfg.DataDir, "temp_uploads", stored)
		src, err := os.Open(srcPath) //nolint:gosec // stored names were validated at task creation.
		if err != nil {
			return fmt.Errorf("open %s: %w", stored, err)
		}
		dst, err := run.OpenFile(filepath.Join(stage, logical), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = src.Close()
			return fmt.Errorf("create %s: %w", logical, err)
		}
		_, copyErr := io.Copy(dst, src)
		closeErr := errors.Join(src.Close(), dst.Close())
		if copyErr != nil {
			return fmt.Errorf("copy %s: %w", logical, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close %s: %w", logical, closeErr)
		}
	}
	return nil
}

// removeInputStages sweeps stage dirs a crashed attempt left behind.
func removeInputStages(run *os.Root) error {
	dir, err := run.Open(".")
	if err != nil {
		return fmt.Errorf("list run dir: %w", err)
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return fmt.Errorf("list run dir: %w", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), inputsStagePrefix) {
			if err := rmtree.RemoveAll(run, e.Name()); err != nil {
				return fmt.Errorf("remove stale %s: %w", e.Name(), err)
			}
		}
	}
	return nil
}

const (
	// taskInputsDir is the attachment snapshot inside a task's run dir.
	taskInputsDir = "inputs"
	// inputsStagePrefix names an in-flight snapshot beside taskInputsDir.
	inputsStagePrefix = "inputs.stage-"
)

// convertLogSession maps the agentcore session log to the sched models log shape
// the orchestrator persists + renders. Secrets are scrubbed defensively.
func convertLogSession(ls *agent.LogSession) *models.LogSession {
	if ls == nil {
		return nil
	}
	msgs := ls.SnapshotMessages()
	out := &models.LogSession{
		ID:                  ls.ID,
		Title:               ls.Title,
		PromptTokens:        ls.PromptTokens,
		CompletionTokens:    ls.CompletionTokens,
		CachedTokens:        ls.CachedTokens,
		CacheCreationTokens: ls.CacheCreationTokens,
		ReasoningTokens:     ls.ReasoningTokens,
		Cost:                ls.Cost,
		CreatedAt:           ls.CreatedAt,
		UpdatedAt:           ls.UpdatedAt,
		Messages:            make([]models.LogMessage, 0, len(msgs)),
		// Redacted like message content: output_json is persisted task output
		// and must never carry raw secret material. If redaction alters the
		// bytes, the runner fails the contract loudly rather than committing
		// corrupted-but-schema-shaped output.
		OutputJSON: agentcore.RedactSecrets(ls.SnapshotOutputJSON()),
	}
	// The run's trace and run ids (#2052): ids, never secrets, so carried as-is.
	out.TraceID, out.RunID, _ = ls.SnapshotCorrelation()
	// The declared run outcome (completion.blocked_when) rides to the runner
	// like output_json; the detail quotes a tool argument, so it is redacted.
	if outcome, detail := ls.SnapshotRunOutcome(); outcome != "" {
		out.RunOutcome = outcome
		out.RunOutcomeDetail = agentcore.RedactSecrets(detail)
	}
	// Aux-usage ledger (#1118): carry the run's labeled host-side model-call
	// records (the end-of-run and loop exit verifiers) into the persisted session.
	for _, rec := range ls.SnapshotAuxUsage() {
		out.AuxUsage = append(out.AuxUsage, models.AuxUsageRecord{
			Label:            rec.Label,
			Model:            rec.Model,
			PromptTokens:     rec.PromptTokens,
			CompletionTokens: rec.CompletionTokens,
			CostUSD:          rec.CostUSD,
		})
	}
	for _, m := range msgs {
		mm := models.LogMessage{
			ID:          m.ID,
			Role:        m.Role,
			Content:     agentcore.RedactSecrets(m.Content),
			Reasoning:   agentcore.RedactSecrets(m.Reasoning),
			Model:       m.Model,
			Provider:    m.Provider,
			CreatedAt:   m.CreatedAt,
			FinishedAt:  m.FinishedAt,
			MessageType: m.MessageType,
			ToolCallID:  m.ToolCallID,
			ToolName:    m.ToolName,
			IsError:     m.IsError,
			NotRun:      m.NotRun,
		}
		for _, tc := range m.ToolCalls {
			mm.ToolCalls = append(mm.ToolCalls, models.LogToolCall{
				ID:        tc.ID,
				Name:      tc.Name,
				Arguments: agentcore.RedactSecrets(tc.Arguments),
			})
		}
		out.Messages = append(out.Messages, mm)
	}
	return out
}

// resolveOwnerEmail maps task.CreatedBy to the chat-side owner email, "" when
// unresolvable (capability off, API-key-created task, or lookup failure) —
// mirroring the remote-overlay best-effort posture.
func (r *Runner) resolveOwnerEmail(ctx context.Context, task *models.Task) string {
	if r.ownerEmail == nil || task.CreatedBy == nil {
		return ""
	}
	email, err := r.ownerEmail(ctx, *task.CreatedBy)
	if err != nil {
		return ""
	}
	return email
}

// appendOwnerSkills inlines the owner's ACTIVE builder skills into the run's
// system prompt (docs/SKILLS.md). Scheduled runs inline the full bodies
// instead of materializing files: there is no per-conversation workspace
// here, and per-user files in the shared workspace root would be readable by
// other users' runs. The section's total budget keeps a skill-heavy user from
// blowing up every task prompt; anything dropped is dropped LOUDLY inside the
// prompt so the agent knows.
func (r *Runner) appendOwnerSkills(ctx context.Context, prompt, ownerEmail string) string {
	if r.userSkills == nil || ownerEmail == "" {
		return prompt
	}
	docs, err := r.userSkills(ctx, ownerEmail)
	if err != nil || len(docs) == 0 {
		return prompt
	}
	return prompt + renderUserSkillsSection(docs)
}

// appendSharedFilesSection appends the shared-file-library announcement
// (#1301) to a run's system prompt. Best-effort like every other prompt
// section here: a nil provider (feature off, or `fleet task run`'s no-DB
// one-shot) or an empty library appends nothing, and the run proceeds.
func (r *Runner) appendSharedFilesSection(ctx context.Context, prompt string) string {
	if r.sharedFilesPrompt == nil {
		return prompt
	}
	block := r.sharedFilesPrompt(ctx)
	if block == "" {
		return prompt
	}
	return prompt + "\n\n" + block
}

// taskSkillProposer binds propose_skill staging to the resolved task owner;
// nil when the capability is off or the owner is unknown (the tool then stays
// unregistered for the run).
func (r *Runner) taskSkillProposer(ownerEmail string) agentcore.SkillProposer {
	if r.skillProposerFor == nil || ownerEmail == "" {
		return nil
	}
	return r.skillProposerFor(ownerEmail)
}

// userSkillsInlineBudget caps the total bytes of skill bodies inlined into a
// scheduled prompt (the interactive path materializes files instead and needs
// no cap).
const userSkillsInlineBudget = 24 * 1024

// renderUserSkillsSection renders the owner's builder skills as a prompt
// section, full bodies inline, dropping (loudly) past the budget.
func renderUserSkillsSection(docs []UserSkillDoc) string {
	var b strings.Builder
	b.WriteString("\n\n## Your user's skills\n\n")
	b.WriteString("Skills this task's owner authored for their own runs. Apply one when the task matches its description; ignore the rest.\n")
	used := 0
	dropped := 0
	for _, d := range docs {
		if used+len(d.Body) > userSkillsInlineBudget {
			dropped++
			continue
		}
		used += len(d.Body)
		b.WriteString("\n### ")
		b.WriteString(d.Name)
		b.WriteString("\n")
		b.WriteString(d.Description)
		b.WriteString("\n\n")
		b.WriteString(d.Body)
		if !strings.HasSuffix(d.Body, "\n") {
			b.WriteString("\n")
		}
	}
	if dropped == 1 {
		b.WriteString("\n(1 more skill was omitted for space.)\n")
	} else if dropped > 1 {
		fmt.Fprintf(&b, "\n(%d more skills were omitted for space.)\n", dropped)
	}
	return b.String()
}

// derefFloat / derefInt read an optional per-task ceiling (#1533): nil → 0,
// which the agent treats as "inherit the deployment ceiling".
func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// scheduledEmailAttachmentSnapshotter binds tools.MaterializeContentFileMapInDir
// and tools.SnapshotEmailAttachmentsInDir to one scheduled run: workDir is the
// run's effective working directory (the one configureRunWorkspace bound, which
// its sandbox mounts), and the copies are staged under the host-side outbound
// attachment directory.
func scheduledEmailAttachmentSnapshotter(workspaceRoot, workDir, emailAttachmentDir string) func(map[string]any) (func(), error) {
	staging := tools.OutboundAttachmentStagingDir(emailAttachmentDir)
	return func(args map[string]any) (func(), error) {
		if err := tools.MaterializeContentFileMapInDir(workspaceRoot, workDir, args); err != nil {
			return func() {}, err
		}
		return tools.SnapshotEmailAttachmentsInDir(workspaceRoot, workDir, args, staging)
	}
}
