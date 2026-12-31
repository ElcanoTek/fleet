package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/admission"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/boxdoctor"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/creds"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/tools"
	"github.com/ElcanoTek/fleet/internal/worktree"
)

// The concrete interactive engine. Manager owns the per-process state reused
// across every chat turn (MCP client, model resolver, sandbox warm pool, native
// tools, persona/protocol/system-prompt source dirs) and drives one live turn
// through agent.RunInteractiveTurn → agentcore.Run, forwarding the run's
// streamed events into the caller's EventSink and mapping the accumulated
// agentcore.RunEntry transcript back to agent.HistoryEntry for persistence.
//
// This is the concrete implementation of httpapi.turnEngine: RunTurn /
// Summarize / SuggestTitle / MCPBroker / SandboxPool / MCPServerCatalog /
// ListPersonas. cmd/fleet constructs it once at boot and hands it to
// httpapi.New.

// TurnInput carries per-turn inputs from the HTTP layer to the engine.
type TurnInput struct {
	// UserMessage is what the USER typed — nothing else. The server-derived
	// blocks that used to be concatenated onto it ride in InjectedContext.
	UserMessage string
	// InjectedContext is this turn's server-derived suffix (attachment
	// manifest, workspace inventory, shared file library, expanded context
	// handles, skill note, connector hints). The governed prompt assembly
	// joins the two for the provider call (ComposeUserMessage) and persists
	// them separately, so nothing downstream mistakes injected context for
	// something the user wrote. See injected.go and ADR-0058.
	InjectedContext string
	Persona         string // persona name, e.g. "assistant"
	// UserPersona is the user-authored persona layer for this turn
	// (docs/USER-PERSONAS.md), nil for a plain bundle persona. When set, Persona
	// is the bundle persona the layer builds on — its YAML and tool policy still
	// apply — and the layer is written right after it in the system prompt.
	UserPersona *UserPersonaLayer
	// Model is the OpenRouter slug to drive this turn. Required: the server
	// holds no default. A blank or unresolvable slug fails the turn up-front.
	Model   string
	History []HistoryEntry

	// ImageAttachments are user-attached image files for THIS turn only.
	ImageAttachments []ImageAttachment
	// UploadsRoot is the host directory image paths must stay inside
	// (the authenticated user's uploads subtree). loadImageAttachments
	// rebuilds each path with Rel+IsLocal+Join against this root so a
	// client-supplied Path cannot read arbitrary host files. Empty means
	// image files are not read (fail closed). Callers that handle images
	// MUST pass the scoped root; RunTurn does not invent one.
	UploadsRoot string

	// ConversationID scopes per-turn filesystem state to this chat.
	ConversationID string

	// UserEmail is the authenticated user driving this turn. Used to resolve the
	// user's connected remote (hosted) MCP servers + mint their OAuth bearers for
	// the per-turn overlay (#443). Empty disables the overlay for the turn.
	UserEmail string

	// OptionalMCPServersEnabled is the conversation's opt-in list for Optional
	// MCP servers (e.g. gamma). nil/empty means "no optional servers".
	OptionalMCPServersEnabled []string

	// AvailableOptionalMCPServers, when non-nil, is the caller-resolved catalog
	// of connected Optional MCP connectors available to this user (bundled
	// optional servers not disabled in ConnectorPrefs + connected user remote
	// MCP servers). Used to populate the "Available Optional MCP Connectors"
	// system-prompt section; when nil, RunTurn falls back to MCPServerCatalog().
	AvailableOptionalMCPServers []OptionalServerInfo

	// UserSkills is the caller's user-authored skill roster for this turn
	// (docs/SKILLS.md phase 2): the HTTP layer materializes each ACTIVE skill
	// into the conversation workspace (user-skills/<name>/SKILL.md) before the
	// run and passes the Level-1 metadata here for the prompt roster. Only the
	// author's own runs ever see them.
	UserSkills []UserSkillPromptEntry

	// MCPAccountDefaults maps an opted-in server name to the credential-account
	// seat the user chose as their default on the connections page (unified
	// connector UX). Absent/empty entries use the server's default seat. The
	// HTTP layer validates a seat against the catalog before passing it, so a
	// stale pref (seat's env vars removed) degrades to the default seat instead
	// of failing the turn.
	MCPAccountDefaults map[string]string

	// MCPExtraAccounts lists, per opted-in bundled server, the accounts the
	// conversation runs it as IN ADDITION to MCPAccountDefaults[server]
	// (docs/MULTI-ACCOUNT-CHATS.md); "" is the default seat. Each becomes its
	// own {server, account} selection entry: a separate credentialed process
	// whose tools carry the account in their names. nil for every
	// conversation that uses one account per connector, which is then bound
	// exactly as before. Validated by the HTTP layer like MCPAccountDefaults.
	MCPExtraAccounts map[string][]string

	// Memories are user-scoped long-term facts injected into the system prompt.
	// Project-scoped shared memories (#509) ride the same slice, prefixed
	// "[project] " by the HTTP layer.
	Memories []string

	// ProjectInstructions are the standing instructions of the project/space
	// this conversation belongs to (#509); injected as a dedicated system-prompt
	// section. Empty = no project.
	ProjectInstructions string

	// ApprovalStager, when set, intercepts critical tool calls (send_email /
	// risky bash / preview_email / suggest_advanced_model) and routes them
	// through the approvals table instead of running directly.
	ApprovalStager ApprovalStager

	// MemoryProposer, when set, intercepts propose_memory tool calls and creates
	// pending memory proposals for user confirmation.
	MemoryProposer MemoryProposer

	// SkillProposer, when set, intercepts propose_skill tool calls and stages
	// an agent-drafted personal skill for THIS turn's user to review in the
	// builder (docs/SKILLS.md phase 3). Per-turn like MemoryProposer so the
	// proposal is attributed to the right owner.
	SkillProposer agentcore.SkillProposer

	// Lockdown is set when the conversation row has lockdown=true, or for
	// every conversation under FLEET_LOCKDOWN_ONLY (the HTTP layer's
	// lockdownApplies). Forces a per-turn container sandbox and constrains
	// the resolved model slug to the operator's lockdown allow-list.
	Lockdown bool

	// ThinkingConfig, when set and Enabled, activates Claude extended thinking
	// (#220) for this turn. The caller (httpapi) resolves it from the
	// per-conversation override or the global default before the call; nil = off.
	// A non-Claude model silently ignores it (see agentcore.supportsExtendedThinking).
	ThinkingConfig *agentcore.ThinkingConfig

	// Durable turn journal + gated terminal commit (#798). All three are
	// optional (tests leave them nil, preserving legacy behavior).
	//
	// TurnJournal persists tool intents/results from inside the run loop.
	// CommitUser durably persists the user entry BEFORE the first provider
	// call; an error fails the turn before any side effect.
	// CommitTerminal transactionally projects the turn's transcript (everything
	// AFTER the already-committed user entry) into canonical history. RunTurn
	// calls it BEFORE emitting turn.completed / turn.cancelled — a failure
	// yields ErrHistoryCommitFailed and a visible turn.error instead of a
	// completed answer that disappears on reload.
	TurnJournal    agentcore.TurnJournal
	CommitUser     func(ctx context.Context, entry HistoryEntry) error
	CommitTerminal func(entries []HistoryEntry, cancelled bool) error
	// OnReplyStored, when set, is called once a turn that ran to completion has
	// its reply in canonical history, BEFORE turn.completed is emitted, so what
	// it records is there when a client hears the reply is done. A stopped or
	// failed turn never calls it, though both may commit rows.
	OnReplyStored func()

	// SteerSource feeds mid-turn steer inputs (#785) into the run's
	// PrepareStep boundary. nil = no steering.
	SteerSource agentcore.SteerSource

	// Finish is the user's "Answer now" request for this turn
	// (docs/LIVE-TURN-BAR.md). nil = the turn cannot be asked.
	Finish *agentcore.FinishSignal
	// LiveProgress streams agentcore.EventTurnProgress snapshots to the sink
	// while the turn runs. Off, the turn's events are exactly its history.
	LiveProgress bool

	// InputKind says who wrote UserMessage. Empty: the user typed it.
	// InputKindApprovalResume: fleet started this turn itself after an
	// approval card was settled (docs/RESUME-AFTER-APPROVAL.md), and
	// UserMessage is the server's labelled notice, not the user's words. It is
	// persisted on the user entry (TextContent.Kind) and announced on
	// turn.started (input_kind) so every client can render the row as a
	// notice; the model sees the labelled text either way.
	InputKind string

	// Attended reports that a person sent this turn and can answer a question
	// about it. It enables the spend checkpoint, which ends the turn by asking
	// whether to go on. The zero value is unattended: a patrol, a webhook, an
	// auto-submitted card or a resume must not stop to ask nobody.
	Attended bool

	// OnConnectorNeedsSignIn, when set, is told the name of each connector
	// switched on for the conversation that this turn went without because its
	// sign-in has expired: left out before the turn started, or refused at a
	// call. A patrol run is not "fine" when that happened, however well its
	// reply reads.
	OnConnectorNeedsSignIn func(names ...string)

	// PatrolFullHistory is the waking patrol's full_history setting: it is sent
	// the whole history however long it slept.
	PatrolFullHistory bool
	// PatrolSleep lets a finishing patrol run leave a carry-forward record for
	// the next one (carry_forward.go). nil = never.
	PatrolSleep *PatrolSleep

	// SenderEmail, when non-empty (multiplayer conversations), is persisted
	// on the user entry (TextContent.SenderEmail) so every participant in the
	// shared thread can see who sent which message.
	SenderEmail string
	// AdminEmail is the administrator who wrote an InputKindAdminMessage
	// input (ADR-0115); persisted on the user entry as TextContent.AdminEmail.
	AdminEmail string

	// MCPUser is the signed-in user who SENT this turn, for the bundle's
	// ${FLEET_USER_EMAIL} env token (ADR-0087). The HTTP
	// layer fills it from the authenticated request only for a turn a person
	// sent (directly or from their queue) and for the turn fleet resumes in
	// their conversation after one of their approval cards settles (it
	// continues their own turn); a webhook-started turn leaves it zero, and so
	// do scheduled runs, which never come through here. Distinct from
	// UserEmail on purpose: UserEmail is set for
	// webhook turns too (the trigger owner's hosted connections), but nobody
	// signed in sent those.
	MCPUser agentcore.MCPUserIdentity
}

// TurnResult is returned after a turn completes.
//
// RunTurn also returns one alongside an error once the turn's run has started
// (spentTurnResult): then only the usage fields, Model and Cancelled are set,
// so the caller can record what the turn was billed for. Nothing else in it
// was committed or shown.
type TurnResult struct {
	FinalText           string
	NewHistory          []HistoryEntry // the user msg + any assistant/tool events this turn
	PromptTokens        int
	CompletionTokens    int
	CachedTokens        int
	CacheCreationTokens int
	// ReasoningTokens is the hidden-thinking subset of CompletionTokens.
	ReasoningTokens int
	CostUSD         float64
	// Model is the resolved OpenRouter slug this turn actually ran against.
	Model string
	// FellBack is true when the turn finished on another model than the one
	// its input resolved to (a patrol's fallback model, a model failover):
	// Model then names the model that served it, and the spend it recorded
	// belongs to that model, not to the conversation's (F-81). A failover to
	// the same model on another provider is not one.
	FellBack bool
	// Cancelled is true when the turn ended because the caller's ctx was
	// cancelled. Partial history and cost are still returned.
	Cancelled bool
}

// Billed reports whether the turn incurred any model usage.
func (r *TurnResult) Billed() bool {
	return r != nil && (r.CostUSD != 0 || r.PromptTokens != 0 || r.CompletionTokens != 0 ||
		r.CachedTokens != 0 || r.CacheCreationTokens != 0)
}

// spentTurnResult is the result RunTurn returns with an error once the turn's
// run has started: the usage the run was billed for and the model, nothing
// else. The provider charged for those completions whether or not the turn
// then failed or its history could be saved, so the caller records them like
// a completed turn's (turn_metrics, which budgets and usage analytics read).
func spentTurnResult(usage agentcore.RunUsage, modelSlug string, cancelled bool) *TurnResult {
	return &TurnResult{
		PromptTokens:        usage.PromptTokens,
		CompletionTokens:    usage.CompletionTokens,
		CachedTokens:        usage.CachedTokens,
		CacheCreationTokens: usage.CacheCreationTokens,
		ReasoningTokens:     usage.ReasoningTokens,
		CostUSD:             usage.CostUSD,
		Model:               modelSlug,
		Cancelled:           cancelled,
	}
}

// SummarizeInput carries the inputs the summarize endpoint needs.
type SummarizeInput struct {
	// History is the full conversation history up to (and not including) any new
	// user message.
	History []HistoryEntry
	// Model is the OpenRouter slug to drive the summarize call.
	Model string
	// Lockdown mirrors TurnInput.Lockdown.
	Lockdown bool
	// OnTextDelta, if non-nil, is invoked for each chunk of summary text the
	// model produces (wired to the SSE stream). Optional.
	OnTextDelta func(text string)
	// UploadsRoot confines history-image replay the same way TurnInput does.
	// Empty means those files are not read (fail closed).
	UploadsRoot string
}

// SummarizeResult is what the summarize endpoint returns.
type SummarizeResult struct {
	Text             string
	Model            string
	PromptTokens     int
	CompletionTokens int
	CostUSD          float64
}

// ManagerOptions configure a Manager.
type ManagerOptions struct {
	Config           *config.Config
	ServerSpecs      map[string]MCPServerSpec
	PersonasDir      string
	ProtocolsDir     string
	SkillsDir        string
	SystemPromptsDir string

	// Limiter is the SHARED process-wide admission governor. When set, RunTurn
	// admits each interactive turn through it (with a short bounded wait, then a
	// graceful ErrAtCapacity) so chat counts against the box-wide concurrency cap.
	// Nil = no interactive admission control (cutlass one-shot, tests).
	Limiter *admission.Limiter

	// ChatSystemPromptFile is the bundle-relative filename (inside
	// SystemPromptsDir) of the INTERACTIVE base prompt. Empty defaults to
	// "chat.md". The scheduled path reads its own base (default.md) separately.
	ChatSystemPromptFile string

	// NotesProvider supplies the admin-curated knowledge base injected into the
	// system prompt every turn. Nil = no notes section (always, since nothing
	// sets it: see NoteProposer).
	NotesProvider agentcore.NotesProvider

	// SharedFilesPrompt returns the cross-chat shared file library announcement
	// placed at the end of system-prompt Layer 1. Nil or "" omits the section.
	// Mirrors scheduledrun.Options.SharedFilesPrompt so interactive chat and
	// scheduled runs render the library through one shared provider.
	SharedFilesPrompt func(ctx context.Context) string

	// NoteProposer would stage agent-proposed admin-notes edits (propose_note)
	// for every interactive turn: GLOBAL proposals (author "agent", un-scoped),
	// unlike per-conversation/user memory proposals. Like NotesProvider it is
	// inert since ADR-0111: nothing wires it and no propose_note tool is
	// registered (follow-up FU-42 of #2102).
	NoteProposer agentcore.NoteProposer

	// PersonaPolicies is the per-persona tool allowlist (Gate-4, #294), keyed by
	// persona basename, translated from the bundle manifest's personas: block.
	// nil/empty = no narrowing for any persona (defaults unchanged). cmd/fleet
	// builds it once from the bundle and hands it to BOTH drivers.
	PersonaPolicies map[string]agentcore.PersonaToolPermissions

	// RemoteMCP resolves a user's OAuth-connected remote (hosted) MCP servers and
	// mints their bearer tokens for the per-turn overlay (#443). nil = the feature
	// is off unless OpenRemoteMCPOverlay is set; retained as the in-process
	// compatibility path.
	RemoteMCP RemoteMCPResolver
	// OpenRemoteMCPOverlay creates a per-user remote-server overlay without
	// exposing its credentialed client. When set it takes precedence over
	// RemoteMCP, allowing production to bind the overlay in a broker subprocess.
	OpenRemoteMCPOverlay RemoteMCPOverlayOpener

	// LLMProviders is the resolved multi-provider routing table (#289), translated
	// by cmd/fleet from the bundle manifest's providers: block (API-key env vars
	// already resolved host-side). Empty = the historical single-OpenRouter path
	// (NewModelResolver with cfg.OpenRouterAPIKey), so existing deployments are
	// unchanged.
	LLMProviders []agentcore.ProviderConfig

	// MCPBroker/MCPCatalog replace the credentialed in-process MCP client with a
	// call seam and public discovery data. OpenMCPScope, when set, creates an
	// isolated broker-owned client per interactive turn. The scope input carries
	// public server/account names and a workspace path, never credential values.
	MCPBroker    agentcore.MCPBroker
	MCPCatalog   []mcp.ServerTool
	OpenMCPScope MCPScopeOpener
	// ReleaseMCPLeases, when set, is told of every deleted conversation.
	ReleaseMCPLeases MCPLeaseReleaser
	// ReloadMCP asks an injected credential owner to reload its own catalog and
	// return public metadata. Nil is accepted for transitional embedders, but a
	// broker-mode reload then fails explicitly instead of silently succeeding.
	ReloadMCP MCPReloader
	// MCPAccounts contains public credential-seat names keyed by server. It lets
	// the picker avoid scanning connector environment variables in broker mode.
	MCPAccounts map[string][]string
	// ReclaimOrphanSandboxes reclaims, on the podman backend, sandboxes a
	// crashed prior server left behind before the workspace repository is
	// recorded (they still have that server's mounts). Set by `fleet serve`
	// only; a one-off process such as `fleet task run` leaves them to it.
	ReclaimOrphanSandboxes bool
}

// MCPScope is one isolated per-turn MCP call/discovery lease. Close must release
// the broker-owned client; Manager invokes it with a fresh bounded context so a
// cancelled turn cannot suppress cleanup.
type MCPScope struct {
	Broker  agentcore.MCPBroker
	Catalog []mcp.ServerTool
	Close   func(context.Context) error
	// ConnectFailures lists the selected servers that failed to register in
	// this scope (agentcore.BindMCPSelectionReport), credential-free.
	ConnectFailures []agentcore.MCPConnectFailure
}

// MCPScopePolicy is the parent's effective, already-decided gate snapshot for
// one scope. It crosses the credential boundary at scope open so the credential
// owner can enforce the run's limits itself (#167 residual 1) instead of
// trusting that the distrusted address space did.
//
// It carries public configuration identifiers only, and it can only NARROW: the
// credential owner re-derives the bundle tool allowlist from its own copy of
// the bundle and intersects this with it, so a parent-side bug (or a scrubbed
// parent that lost its gates entirely, the #960 failure mode) restricts a scope
// rather than widening one.
type MCPScopePolicy struct {
	// ToolAllowlist is the run's effective Gate-2 map (bundle server name →
	// allowed tools). Same convention as in-process: an absent or empty entry
	// adds no narrowing.
	ToolAllowlist agentcore.MCPAllowlist
	// CredentialAllowlist is the run's effective Gate-3 pairs, or nil for
	// "inherit global" — the scheduled driver's per-task allowlist (#184). Only
	// the scheduled driver sets it; interactive turns leave it nil.
	CredentialAllowlist agentcore.CredentialAllowlist
	// A2ADepth is the run's inbound A2A delegation depth (#1368): the task
	// row's a2a_delegation_depth, 0 for anything a human started. The broker
	// child stamps it on the scope's a2a peer tools so a task that itself
	// arrived over A2A cannot re-delegate past FLEET_A2A_MAX_DELEGATION_DEPTH.
	// Public configuration state, not a credential; like every other field
	// here it can only NARROW what the child allows.
	A2ADepth int
}

// MCPScopeOpener binds the selected public server/account names to a per-turn
// broker scope rooted at workspace, under the run's effective policy.
// Credential resolution remains behind the opener's process boundary. user is
// the signed-in user the scope is opened for (zero = none); the credential
// owner substitutes it for ${FLEET_USER_EMAIL} and nothing else (ADR-0087).
// conversationID names the conversation whose turn the scope serves, so the
// credential owner may keep its connector processes warm for that
// conversation's next turn (ADR-0131); "" starts and ends them with the scope.
type MCPScopeOpener func(ctx context.Context, selection agentcore.MCPSelection, policy MCPScopePolicy, conversationID, workspace string, user agentcore.MCPUserIdentity) (*MCPScope, error)

// MCPLeaseReleaser tells the credential owner a conversation is gone, so the
// processes it kept warm for it end now.
type MCPLeaseReleaser func(ctx context.Context, conversationID string) error

// MCPReloadResult is the public post-reload state returned by an injected
// credential owner. It contains configuration identifiers and tool schemas,
// never resolved connector definitions or credential values.
type MCPReloadResult struct {
	Summary  mcp.ReloadSummary
	Catalog  []mcp.ServerTool
	Accounts map[string][]string
	Specs    map[string]MCPServerSpec
	// Connectors is the reloaded bundle's public picker metadata (category,
	// configured or not), derived by the credential owner, whose environment
	// decides "configured". Nil keeps the previous snapshot.
	Connectors []clientconfig.ConnectorMeta
}

// MCPReloader reloads credential-bearing MCP configuration behind the injected
// broker boundary and returns one coherent public snapshot.
type MCPReloader func(ctx context.Context) (*MCPReloadResult, error)

// New constructs a Manager: it dials OpenRouter (via the model resolver), uses
// an injected MCP broker/catalog or connects enabled MCP servers locally,
// registers the native tool set, and builds the per-turn sandbox warm pool.
// No language model is preloaded — each turn's model is resolved lazily from the
// slug the frontend sends.
// BuildMCPClient registers every enabled server in specs onto a fresh MCP client,
// credentialed host-side via each spec's Env (stdio) or Headers (HTTP), then
// registers any inline http_tools (issue #261) onto the same client, and returns
// it. A server that fails to connect is logged and skipped so the rest still
// register. It is shared by the interactive Manager and the out-of-process broker
// (fleet mcp-broker) so both connect the catalog identically — one credential path,
// not two (issue #167). httpTools may be nil/empty (the generic default), in which
// case no inline HTTP tools are registered and behavior is unchanged.
func BuildMCPClient(specs map[string]MCPServerSpec, httpTools []config.HTTPToolConfig, a2aPeers []config.A2APeerConfig) *mcp.Client {
	client := mcp.NewClient()
	RegisterConnectorSecrets(specs, httpTools, a2aPeers)
	for name, spec := range specs {
		if !spec.Enabled {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		var addErr error
		switch {
		case spec.URL != "":
			addErr = client.AddHTTPServerWithOptions(ctx, name, spec.URL, mcp.HTTPServerOptions{Headers: spec.Headers, TLS: spec.TLS})
		case spec.Command != "":
			// Substitute the reserved ${FLEET_WORKSPACE} manifest-env token with
			// the stable per-deployment MCP workspace dir: this is a SHARED
			// (process-lifetime) spawn, so every run sees the same directory
			// (managed-run detection + a cross-run ledger window). Resolved
			// lazily so token-free catalogs create nothing on disk.
			// One shared dir serves both jobs here: the ${FLEET_WORKSPACE}
			// substitution AND the subprocess cwd. It is resolved
			// unconditionally now (not only for token-bearing catalogs),
			// because a server that never mentions the token still writes its
			// relative output paths somewhere — and "somewhere" must not be
			// the operator's bundle checkout.
			shared := agentcore.SharedMCPWorkspaceDir(context.Background())
			// The one token helper, in its one order (MCPServerDefs, the
			// reload diff, calls it identically). Shared spawn ⇒ no task
			// identity and no signed-in user: ${FLEET_TASK_ID}- and
			// ${FLEET_USER_EMAIL}-bearing keys are dropped rather than handed
			// to the connector as literal placeholders — a process-lifetime
			// subprocess serves every user and every run (ADR-0087).
			env := agentcore.SpawnEnv(spec.Env, shared, "", agentcore.MCPUserIdentity{})
			addErr = client.AddStdioServerDef(ctx, mcp.ServerDef{
				Name: name, Command: spec.Command, Args: spec.Args, Env: env,
				Dir: agentcore.StdioCwd(spec.Dir, spec.DirPinned, shared), MaxConcurrentCalls: spec.MaxConcurrentCalls,
			})
		default:
			addErr = fmt.Errorf("spec has neither Command nor URL")
		}
		cancel()
		if addErr != nil {
			logging.From(ctx).Warn("MCP server failed to connect", "name", name, "err", addErr)
			continue
		}
		logging.From(ctx).Info("MCP server connected", "name", name, "tools", len(client.GetAllTools()), "optional", spec.Optional)
	}
	// Inline HTTP tools (issue #261): registered host-side on the SAME credentialed
	// client so they route through the same broker/governance seam as MCP tools. The
	// resolved auth headers live only in this process and are applied to the outbound
	// request at call time — never shipped to the sandbox or the model.
	RegisterHTTPTools(client, httpTools)
	// Outbound A2A peers (#1368): the same synthetic-server seam. This is a
	// shared, process-lifetime client, so the calling run's depth is unknown
	// here and defaults to 0 (human-initiated); scheduled runs stamp their real
	// depth on the call context (mcp.WithA2ADepth), which wins.
	RegisterA2APeers(client, a2aPeers, 0)
	return client
}

// RegisterHTTPTools translates the resolved config.HTTPToolConfig catalog into the
// mcp package's spec shape and registers it onto client. Exported so the scheduled
// per-task binder (which builds a fresh per-run client for a task with an explicit
// MCP selection) carries the SAME inline-HTTP-tool catalog as the interactive
// Manager and the broker — one registration path, host-side credentials only.
func RegisterHTTPTools(client *mcp.Client, httpTools []config.HTTPToolConfig) {
	if len(httpTools) == 0 {
		return
	}
	specs := make([]mcp.HTTPToolSpec, 0, len(httpTools))
	for _, t := range httpTools {
		specs = append(specs, mcp.HTTPToolSpec{
			Name:         t.Name,
			Description:  t.Description,
			Method:       t.Method,
			URL:          t.URL,
			Headers:      t.Headers,
			BodyTemplate: t.BodyTemplate,
			InputSchema:  t.InputSchema,
			ResponseJQ:   t.ResponseJQ,
		})
	}
	client.AddHTTPTools(specs)
	slog.Info("inline HTTP tools registered", "count", len(specs))
}

// RegisterA2APeers translates the resolved config.A2APeerConfig catalog into
// the mcp package's spec shape and registers it onto client (#1368). Exported
// for the same reason as RegisterHTTPTools: the interactive Manager, the
// broker (boot client and per-scope clients), and the scheduled per-task
// binder all register the SAME peer catalog through ONE path, host-side
// credentials only. defaultDepth is the calling run's delegation depth when
// the call context carries none — 0 for human-initiated work.
//
// The two knobs are resolved HERE, at the point of use, because the broker
// child registers peers without ever running config.Load: a malformed value
// was already refused at boot by the parent's external-knob gate, so the
// child keeping its safe default on a parse error is defense in depth.
func RegisterA2APeers(client *mcp.Client, peers []config.A2APeerConfig, defaultDepth int) {
	if len(peers) == 0 {
		return
	}
	maxDepth, err := config.EnvKnobInt("FLEET_A2A_MAX_DELEGATION_DEPTH", config.DefaultA2AMaxDelegationDepth)
	if err != nil {
		slog.Warn("a2a: invalid FLEET_A2A_MAX_DELEGATION_DEPTH; peers keep the default delegation ceiling", "err", err, "default", config.DefaultA2AMaxDelegationDepth)
		maxDepth = config.DefaultA2AMaxDelegationDepth
	}
	allowPrivate, err := config.EnvKnobBool("FLEET_A2A_CLIENT_ALLOW_PRIVATE", false)
	if err != nil {
		slog.Warn("a2a: invalid FLEET_A2A_CLIENT_ALLOW_PRIVATE; peers keep the SSRF guard on", "err", err)
		allowPrivate = false
	}
	if defaultDepth < 0 {
		defaultDepth = 0
	}
	specs := make([]mcp.A2APeerSpec, 0, len(peers))
	for _, p := range peers {
		specs = append(specs, mcp.A2APeerSpec{
			Name:         p.Name,
			Description:  p.Description,
			RPCURL:       p.RPCURL,
			Headers:      p.Headers,
			MaxDepth:     maxDepth,
			DefaultDepth: defaultDepth,
			AllowPrivate: allowPrivate,
		})
	}
	client.AddA2APeers(specs)
	slog.Info("a2a peers registered", "count", len(specs), "delegation_depth", defaultDepth, "max_depth", maxDepth, "allow_private", allowPrivate)
}

func New(opts ManagerOptions) (*Manager, error) {
	cfg := opts.Config
	if cfg == nil {
		return nil, fmt.Errorf("config required")
	}
	if opts.OpenMCPScope != nil && opts.MCPBroker == nil {
		return nil, fmt.Errorf("open MCP scope requires MCP broker")
	}
	if opts.MCPBroker != nil && opts.MCPCatalog == nil {
		return nil, fmt.Errorf("MCP broker requires an explicit MCP catalog")
	}
	if opts.ReloadMCP != nil && opts.MCPBroker == nil {
		return nil, fmt.Errorf("MCP reload seam requires MCP broker")
	}

	// Multi-provider LLM routing (#289): when the bundle declares a providers:
	// block, resolve models across the configured providers; otherwise fall back
	// to the historical single-OpenRouter resolver (byte-identical behavior).
	var (
		resolver *agentcore.ModelResolver
		err      error
	)
	if len(opts.LLMProviders) > 0 {
		resolver, err = agentcore.NewModelResolverWithProviders(opts.LLMProviders)
	} else {
		resolver, err = agentcore.NewModelResolver(cfg.OpenRouterAPIKey)
	}
	if err != nil {
		return nil, err
	}

	// An injected broker owns credentialed execution and supplies only public
	// discovery/account data. The compatibility path builds the local client with
	// the SAME builder used by fleet mcp-broker, so registration does not diverge.
	// Inline http_tools (#261) join that local client only on the compatibility path.
	client := (*mcp.Client)(nil)
	broker := opts.MCPBroker
	catalog := cloneMCPCatalog(opts.MCPCatalog)
	accounts := cloneMCPAccounts(opts.MCPAccounts)
	if broker == nil {
		client = BuildMCPClient(opts.ServerSpecs, cfg.HTTPTools, cfg.A2APeers)
		broker = agentcore.NewLocalMCPBroker(client)
		catalog = client.GetAllTools()
		for name, spec := range opts.ServerSpecs {
			accounts[name] = creds.AccountsFor(spec.AccountVars)
		}
	}
	// Gating metadata (per-server allowlist + Optional flag) is pure spec data,
	// independent of the live connection.
	allow := mcpAllowlist{}
	optional := mcpOptionalSet{}
	enabledServers := make(map[string]bool)
	for name, spec := range opts.ServerSpecs {
		if !spec.Enabled {
			continue
		}
		if len(spec.ToolAllowlist) > 0 {
			allow[name] = spec.ToolAllowlist
		}
		if spec.Optional {
			optional[name] = true
		}
		enabledServers[name] = true
	}

	pool, err := buildSandboxPool(cfg, opts.PersonasDir, opts.ProtocolsDir, opts.SystemPromptsDir, opts.SkillsDir, opts.ReclaimOrphanSandboxes)
	if err != nil {
		return nil, err
	}

	chatPromptFile := strings.TrimSpace(opts.ChatSystemPromptFile)
	if chatPromptFile == "" {
		chatPromptFile = "chat.md"
	}

	m := &Manager{
		config:               cfg,
		mcpClient:            client,
		mcpBroker:            broker,
		mcpCatalog:           catalog,
		openMCPScope:         opts.OpenMCPScope,
		releaseMCPLeases:     opts.ReleaseMCPLeases,
		reloadMCP:            opts.ReloadMCP,
		mcpAccounts:          accounts,
		allowlist:            allow,
		resolver:             resolver,
		sandboxPool:          pool,
		notesProvider:        opts.NotesProvider,
		sharedFilesPrompt:    opts.SharedFilesPrompt,
		noteProposer:         opts.NoteProposer,
		optionalServers:      optional,
		enabledMCPServers:    enabledServers,
		personasDir:          opts.PersonasDir,
		protocolsDir:         opts.ProtocolsDir,
		skillsDir:            opts.SkillsDir,
		systemPromptsDir:     opts.SystemPromptsDir,
		chatSystemPromptFile: chatPromptFile,
		limiter:              opts.Limiter,
		health:               agentcore.NewProviderHealthRegistry(),
		personaPolicies:      opts.PersonaPolicies,
		remoteMCP:            opts.RemoteMCP,
		openRemoteMCPOverlay: opts.OpenRemoteMCPOverlay,
	}
	m.mcpToolRoster = m.computeMCPToolRoster(allow)
	m.optionalServerMetadata = m.buildOptionalServerMetadata(opts.ServerSpecs)
	m.alwaysOnServerMetadata = m.buildAlwaysOnServerMetadata(opts.ServerSpecs)
	return m, nil
}

// buildSandboxPool constructs the per-turn container warm pool from config,
// mirroring chat's New() wiring: container mode in production (an image is
// mandatory — bash/run_python only run inside per-turn containers), a no-op
// host-mode stub in mock mode.
// warmPoolSize derives how many sandboxes to keep pre-warmed from the configured
// concurrency cap, clamped to [2, 8]. Warm sandboxes are cheap to park — each is
// an idle `sleep infinity` container until a turn claims it — so scaling with the
// cap cuts cold-start latency on a busy box at negligible idle cost, while the
// ceiling bounds how many containers the pool spawns (in a background goroutine)
// at boot. This is NOT a concurrency limit: the pool's Take() cold-starts a fresh
// sandbox whenever the warm slots are empty, so real concurrency is bounded by
// host resources (and, for scheduled tasks, the worker-pool semaphore), not this.
func warmPoolSize(maxConcurrent int) int {
	const floor, ceiling = 2, 8
	switch {
	case maxConcurrent < floor:
		return floor
	case maxConcurrent > ceiling:
		return ceiling
	default:
		return maxConcurrent
	}
}

// resolveWarmSize picks the warm-pool depth: an explicit FLEET_SANDBOX_WARM_SIZE
// pins it — including 0, which disables warming entirely so every take pays a
// cold start (#1264; the config default is a -1 "unset" sentinel precisely so
// 0 stays expressible) — otherwise it is derived from MaxConcurrentAgents
// (clamped 2..8), preserving the prior default (#181).
func resolveWarmSize(cfg *config.Config) int {
	if cfg.SandboxWarmSize >= 0 {
		return cfg.SandboxWarmSize
	}
	return warmPoolSize(cfg.MaxConcurrentAgents)
}

func buildSandboxPool(cfg *config.Config, personasDir, protocolsDir, systemPromptsDir, skillsDir string, reclaimOrphans bool) (*sandbox.Pool, error) {
	poolCfg := sandbox.PoolConfig{
		Size:         resolveWarmSize(cfg),
		Mode:         sandbox.ModeContainer,
		BridgeScript: tools.PythonBridgeScript(),
		WarmTTL:      time.Duration(cfg.SandboxWarmTTLSeconds) * time.Second,
		// Python REPL knobs (#213). PythonCellTimeout is the per-cell ceiling;
		// the persistent-* knobs only bite when PersistentREPL is on.
		PythonCellTimeout:     time.Duration(cfg.PythonCellTimeoutSeconds) * time.Second,
		PersistentREPL:        cfg.PersistentPythonREPL(),
		PersistentIdleTTL:     time.Duration(cfg.PythonREPLIdleTTLSeconds) * time.Second,
		PersistentMaxSessions: cfg.PythonREPLMaxSessions,
	}
	if cfg.MockMode {
		// MockMode runs ModeHost (unsandboxed, os/exec). That executor is only
		// compiled in with -tags fleet_host_executor (#159); fail closed at boot in
		// a release binary so a stray FLEET_MOCK_MODE in production can never run
		// agent tool calls unsandboxed on the host.
		if !sandbox.HostExecutorCompiledIn() {
			return nil, fmt.Errorf(
				"FLEET_MOCK_MODE is set but the host executor is not compiled into this binary; " +
					"it is gated behind -tags fleet_host_executor (tests/dev only) and must not run in production")
		}
		// Host-side worktree code acts only on the .git the workspace root
		// had at startup, in every mode (see wholeRootGitDirs).
		mockRoot := cfg.WorkspaceRoot
		if mockRoot == "" {
			if abs, err := filepath.Abs("workspace"); err == nil {
				mockRoot = abs
			}
		}
		if worktree.PinAtStartup(mockRoot).IsRepo() {
			if err := worktree.PrepareRepoAtStartup(context.Background(), mockRoot); err != nil {
				slog.Warn("sandbox: the workspace repository's .git layout is not usable for worktree tasks; they will be refused", "path", safe.LogSafe(mockRoot), "err", err)
			}
		}
		poolCfg.Size = 0
		poolCfg.Mode = sandbox.ModeHost
		slog.Warn("sandbox: mock mode — tool calls are stubbed by e2e harness")
		return sandbox.NewPool(poolCfg), nil
	}

	if cfg.SandboxImage == "" {
		return nil, fmt.Errorf(
			"FLEET_SANDBOX_IMAGE is required: bash and run_python only execute inside per-turn containers. " +
				"Run scripts/build-sandbox-image.sh and set FLEET_SANDBOX_IMAGE to enable container mode")
	}
	workspaceRoot := cfg.WorkspaceRoot
	if workspaceRoot == "" {
		abs, err := filepath.Abs("workspace")
		if err != nil {
			return nil, fmt.Errorf("resolve workspace root: %w", err)
		}
		workspaceRoot = abs
	}
	if err := os.MkdirAll(workspaceRoot, 0o755); err != nil { //nolint:gosec // bind-mount source must be readable by the rootless container user
		return nil, fmt.Errorf("ensure workspace root %s: %w", workspaceRoot, err)
	}
	// The chat-attachment uploads root is NOT mounted into a sandbox on either
	// backend (ADR-0058, docs/ATTACHMENT-SCOPING.md). It is one flat tree
	// shared by every user and every conversation, so mounting it made a path
	// the only thing standing between one chat's sandbox and another user's
	// upload — and a path travels: a copied user message, an export, a
	// branched transcript. Validated attachments are copied into the sending
	// conversation's own workspace at send time (httpapi
	// stageAttachmentsIntoWorkspace) and the prompt block advertises THAT
	// path, so an attachment is reachable exactly from the conversation it was
	// attached to. The directory is still created here: it is where uploads
	// land host-side, and the TTL sweep plus the admin storage report both
	// expect it to exist on a fresh box.
	uploadsRoot := filepath.Join(cfg.EmailAttachmentDir, UploadsDirName)
	if abs, err := filepath.Abs(uploadsRoot); err == nil {
		uploadsRoot = abs
	}
	if err := os.MkdirAll(uploadsRoot, 0o755); err != nil { //nolint:gosec // host-side upload landing area; not a sandbox mount source
		return nil, fmt.Errorf("ensure uploads root %s: %w", uploadsRoot, err)
	}
	// The shared file library's staged tree (docs/SHARED-FILES.md). It lives
	// UNDER the workspace root because that is the one tree both backends make
	// visible inside sandboxes; the read-only mount below then overlays the
	// read-write workspace mount so no turn can tamper with what every other
	// chat reads. Created here, before the pool spawns anything, because on
	// kubernetes the pod spec mounts this directory as a subPath of the
	// workspace claim — if the kubelet creates it first it is root-owned and
	// the control plane can no longer stage files into it.
	sharedFilesDir := tools.SharedFilesDir(workspaceRoot)
	if err := os.MkdirAll(sharedFilesDir, 0o755); err != nil { //nolint:gosec // same — readable by the rootless container user via bind mount
		return nil, fmt.Errorf("ensure shared files dir %s: %w", sharedFilesDir, err)
	}
	// The per-occurrence MCP run dirs (${FLEET_WORKSPACE} for a scheduled
	// task's dedicated client: mcp-runs/task-<id>, holding its ledger and
	// staged inputs) get the same read-only overlay, so no sandbox can swap a
	// run dir for a symlink, plant a FIFO over a ledger, or edit one — the
	// host-side connectors write there by pathname for the whole run. Created
	// here for the same kubelet subPath reason, and because the podman backend
	// silently skips a read-only mount whose source is missing.
	mcpRunsDir, err := ensureMountBaseDir(agentcore.PerRunMCPWorkspaceBase(workspaceRoot), 0o750, "MCP run dir base")
	if err != nil {
		return nil, err
	}
	// The per-job scheduled workspaces tree (tasks/, ADR-0069) is read-only
	// to every sandbox that mounts the whole root (#1897, ADR-0097): a
	// scheduled job's scoped sandbox mounts only tasks/<lineage>, and a chat
	// or worktree sandbox that could rename that directory could swap
	// another job's in before the mount. Created here, before any sandbox
	// exists, for the same kubelet subPath and missing-source reasons as
	// mcp-runs/ above.
	// 0o755: traversable by the rootless container user, like the root.
	tasksDir, err := ensureMountBaseDir(filepath.Join(workspaceRoot, tools.TaskWorkspacesDirName), 0o755, "scheduled workspaces dir")
	if err != nil {
		return nil, err
	}
	// The shared MCP workspace (mcp-shared/, ${FLEET_WORKSPACE} for the
	// process-lifetime MCP spawns) holds what host-side connectors write by
	// pathname — run ledgers, reports — exactly like mcp-runs/, so it gets
	// the same read-only overlay in every whole-root sandbox. Scoped
	// sandboxes never mount it. Created here for the same kubelet subPath
	// and missing-source reasons; 0o750 matches agentcore.SharedMCPWorkspaceDir.
	mcpSharedDir, err := ensureMountBaseDir(agentcore.SharedMCPWorkspaceBase(workspaceRoot), 0o750, "shared MCP workspace dir")
	if err != nil {
		return nil, err
	}
	// Sandboxes a crashed prior process left running still have the mounts of
	// that process, which (on the first start after an upgrade) is a writable
	// .git: reclaim them before the repository is recorded and prepared below.
	// Label-scoped and best-effort (sandbox.PruneOrphanedContainers); the
	// startup sweep in cmd/fleet runs again later. The kubernetes backend's
	// orphan pods are reclaimed only once its client exists, after this point
	// (docs/adr/0118). Only `fleet serve` asks for it (reclaimOrphans).
	if reclaimOrphans && cfg.SandboxBackend != sandbox.BackendKubernetes {
		pruneCtx, pruneCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if n, err := sandbox.PruneOrphanedContainers(pruneCtx, "podman"); err != nil {
			slog.Warn("sandbox: could not reclaim sandboxes left by a prior process before recording the workspace repository", "err", err)
		} else if n > 0 {
			slog.Info("sandbox: reclaimed sandboxes left by a prior process before recording the workspace repository", "pruned", n)
		}
		pruneCancel()
	}
	// The root repository's .git and the per-run worktree directory, which
	// host-side code and the worktree sweep act on (ADR-0118):
	// mounted as their own bind mounts in every whole-root sandbox,
	// read-only except in a worktree run's.
	gitDirs, err := wholeRootGitDirs(workspaceRoot)
	if err != nil {
		return nil, err
	}

	// Normalize the OCI runtime name to what podman understands ("libkrun" →
	// "krun") so the --runtime flag, the preflight, and the probe binary mapping
	// all key off the same value. main.go normalizes cfg.SandboxRuntime up front;
	// re-normalizing here is idempotent and keeps a direct buildSandboxPool caller
	// (tests) on the same path.
	sandboxRuntime, _ := sandbox.NormalizeRuntime(cfg.SandboxRuntime)
	poolCfg.Container = sandbox.ContainerConfig{
		Image:            cfg.SandboxImage,
		WorkspaceHostDir: workspaceRoot,
		Runtime:          sandboxRuntime,
		MemoryLimit:      cfg.SandboxMemory, // empty → sandbox default (512m)
		CPULimit:         cfg.SandboxCPUs,   // empty → sandbox default (1.0)
		PidsLimit:        cfg.SandboxPids,   // 0 → sandbox default (128)
		DiskLimitGB:      cfg.SandboxDiskGB, // 0 → sandbox default (5); negative disables
		// 0 → sandbox default (30s). The #1358 escape hatch; the boot pre-warm
		// below is what keeps the default sufficient after an image update.
		StartTimeout:   time.Duration(cfg.SandboxStartTimeoutSeconds) * time.Second,
		BridgeDir:      filepath.Join(filepath.Dir(workspaceRoot), "data", "sandbox-bridge"),
		ReadOnlyMounts: append(sandboxReadOnlyMounts(cfg, personasDir, protocolsDir, systemPromptsDir, skillsDir, sharedFilesDir), mcpRunsDir),
		// Read-only only where the whole root is mounted; scoped and
		// persistent sandboxes never see them (sandbox.ContainerConfig).
		WholeRootReadOnly: []string{tasksDir, mcpSharedDir},
		WholeRootGitDirs:  gitDirs,
	}
	// Kubernetes backend (#989): sandboxes are ephemeral pods in a cluster
	// instead of co-located podman containers. All podman-specific boot work
	// below (bridge-file prune, OCI-runtime preflight, egress proxy) is
	// replaced by the backend's own fail-closed cluster preflight.
	if cfg.SandboxBackend == sandbox.BackendKubernetes {
		return buildKubernetesSandboxPool(cfg, poolCfg, sandboxRuntime,
			absSupportingDocs(personasDir, protocolsDir, systemPromptsDir, skillsDir))
	}
	// Reclaim bridge-script/seccomp temp files orphaned by a PRIOR crash: only
	// the graceful close path removes them, so without this sweep every
	// non-graceful exit leaks them into BridgeDir permanently. Age-bounded and
	// best-effort — log and continue, like the container orphan prune.
	if n, err := sandbox.PruneOrphanedBridgeFiles(poolCfg.Container.BridgeDir); err != nil {
		slog.Error("sandbox: prune orphaned bridge files failed", "err", err)
	} else if n > 0 {
		slog.Info("sandbox: pruned orphaned bridge temp files from a prior run", "pruned", n)
	}
	// Fail closed BEFORE the warm pool spawns its first container: a kata/krun
	// runtime whose KVM or runtime binary is missing must abort boot, never
	// silently degrade to a shared-kernel container (the no-degrade invariant,
	// ADR-0010). A named shared-kernel runtime (runc/crun/runsc) is checked too,
	// but only for podman resolvability; the empty default preflights as a no-op.
	// The exec context is prefix-free: the service process already IS the service
	// user, so every probe runs exactly as the historical podmanBin-only shape.
	if err := sandbox.PreflightRuntime(context.Background(), sandbox.PodmanExec{Binary: poolCfg.Container.PodmanBinary}, sandboxRuntime); err != nil {
		return nil, fmt.Errorf("sandbox runtime preflight failed (fail-closed): %w", err)
	}
	// Pay the one-time keep-id id-remapped layer copy of a NEW sandbox image
	// up front (#1358), BEFORE the warm pool's first cold start: without this,
	// every start after an image update died at the start timeout mid-copy
	// ("podman run: signal: killed") and each retry restarted the copy, so the
	// box stayed wedged. Marker-gated: an unchanged image costs one
	// `podman image inspect` per boot. Best-effort — the tunable start
	// timeout plus its named error remain the backstop.
	sandbox.PrewarmKeepIDImage(context.Background(), poolCfg.Container.PodmanBinary,
		poolCfg.Container.Image,
		filepath.Join(filepath.Dir(workspaceRoot), "data", "sandbox-keepid-prewarm"))
	slog.Info("sandbox: container mode", "image", poolCfg.Container.Image, "pool", poolCfg.Size, "workspace", poolCfg.Container.WorkspaceHostDir, "runtime", defaultIfEmpty(poolCfg.Container.Runtime, "podman default"))
	if poolCfg.PersistentREPL {
		memoryLimit := defaultIfEmpty(poolCfg.Container.MemoryLimit, sandbox.DefaultMemoryLimit)
		// An unreadable host RAM reads as 0, which leaves the default alone.
		hostRAM, _ := hostMemoryBytes()
		poolCfg.PersistentMaxSessions = persistentMaxSessions(cfg.PythonREPLMaxSessions, cfg.PythonREPLMaxSessionsSet, memoryLimit, hostRAM)
		slog.Info("sandbox: run_python REPL mode=persistent — one kernel per conversation survives across turns", "idle_ttl", poolCfg.PersistentIdleTTL, "max_sessions", poolCfg.PersistentMaxSessions, "operator_set", cfg.PythonREPLMaxSessionsSet)
		warnPersistentMemoryBudget(poolCfg.PersistentMaxSessions, memoryLimit)
	} else {
		slog.Info("sandbox: run_python REPL mode=per-turn — kernel is fresh each turn (the default)")
	}
	if poolCfg.PythonCellTimeout > 0 {
		slog.Info("sandbox: run_python per-cell timeout ceiling set (FLEET_PYTHON_CELL_TIMEOUT)", "ceiling", poolCfg.PythonCellTimeout)
	}

	// Sandbox egress mode (#211). The mode + allowlist are carried on the pool so
	// the scheduled run path can pick a take method; for allowlisted mode we also
	// stand up the host-side egress proxy here and fail CLOSED at boot if it can't
	// bind (never silently downgrade to open egress). Best-effort control over
	// proxy-honoring clients, NOT a hard jail — lockdown remains the hard seal.
	// See docs/adr/0012-sandbox-egress-allowlist.md.
	poolCfg.DefaultNetworkMode = cfg.DefaultNetworkMode
	poolCfg.DefaultEgressAllowlist = cfg.SandboxNetworkAllowlist
	switch cfg.DefaultNetworkMode {
	case sandbox.NetworkModeAllowlisted:
		// Allowlisted is the one posture that needs a specific rootless network
		// helper (slirp4netns, for the host-loopback route to the proxy). Probe
		// it BEFORE the warm pool spawns anything: on a host without that helper
		// every container start fails, and without this check boot would succeed,
		// log "egress filtered to […]", and then error on every single tool call.
		// Fails closed — never downgraded to open egress. Prefix-free exec context:
		// the service already IS the user whose podman store and config matter.
		if err := sandbox.PreflightAllowlistedNetwork(context.Background(), sandbox.PodmanExec{Binary: poolCfg.Container.PodmanBinary}); err != nil {
			return nil, fmt.Errorf("sandbox egress preflight failed (fail-closed): %w", err)
		}
		proxy := sandbox.NewEgressProxy()
		if err := proxy.Start(); err != nil {
			return nil, fmt.Errorf("start sandbox egress proxy (#211): %w", err)
		}
		poolCfg.EgressProxy = proxy
		if len(cfg.SandboxNetworkAllowlist) == 0 {
			slog.Warn("sandbox: WARNING network mode=allowlisted but the allowlist is EMPTY — networked scheduled-task, interactive chat, AND approved-bash sandboxes can reach NO domains (set sandbox.network_allowlist in the bundle manifest)")
		} else {
			slog.Info("sandbox: network mode=allowlisted — networked scheduled-task, interactive chat, AND approved-bash egress filtered via the host proxy (best-effort; ADR-0012).", "allowlist", cfg.SandboxNetworkAllowlist)
		}
	case sandbox.NetworkModeLockdown:
		slog.Info("sandbox: network mode=lockdown — scheduled-task, interactive chat, AND approved-bash egress sealed regardless of per-task AllowNetwork; the warm pool spawns sealed (--network=none) containers, and sealed turns claim them (#1291).")
	}
	return sandbox.NewPool(poolCfg), nil
}

// buildKubernetesSandboxPool finishes pool construction for the kubernetes
// backend (#989): it refuses podman-only knobs that would otherwise be
// silently ignored (a configured-but-inert security knob is the failure mode
// ADR-0010's no-degrade rule exists for), builds the backend handle, and runs
// the fail-closed cluster preflight before the warm pool spawns its first pod.
//
// bundleDocDirs are the bundle's own supporting-doc roots (personas,
// protocols, system_prompts, skills) — the subset of
// poolCfg.Container.ReadOnlyMounts a sandbox IMAGE could plausibly carry, and
// therefore the only ones bundle_docs_in_image can vouch for.
func buildKubernetesSandboxPool(cfg *config.Config, poolCfg sandbox.PoolConfig, sandboxRuntime string, bundleDocDirs []string) (*sandbox.Pool, error) {
	if sandboxRuntime != "" {
		return nil, fmt.Errorf(
			"FLEET_SANDBOX_RUNTIME=%q is a podman OCI-runtime knob and has no effect under FLEET_SANDBOX_BACKEND=kubernetes; "+
				"select hypervisor isolation with FLEET_SANDBOX_K8S_RUNTIME_CLASS (a cluster RuntimeClass, e.g. kata) instead (fail-closed)", sandboxRuntime)
	}
	if v := strings.TrimSpace(envreg.Get("FLEET_SANDBOX_SECCOMP_PROFILE")); v != "" {
		return nil, fmt.Errorf(
			"FLEET_SANDBOX_SECCOMP_PROFILE=%q is a podman knob and has no effect under FLEET_SANDBOX_BACKEND=kubernetes; "+
				"install the profile on the sandbox nodes and set FLEET_SANDBOX_K8S_SECCOMP_PROFILE (a kubelet-relative Localhost profile) instead (fail-closed)", v)
	}
	if cfg.DefaultNetworkMode == sandbox.NetworkModeAllowlisted {
		return nil, fmt.Errorf(
			"FLEET_DEFAULT_NETWORK_MODE=allowlisted is not supported under FLEET_SANDBOX_BACKEND=kubernetes: the host-side egress proxy " +
				"is unreachable from sandbox pods. Use lockdown (sealed by the deny-all NetworkPolicy) or open, and shape egress with cluster NetworkPolicies (fail-closed)")
	}
	// A pids ceiling is a containment control — it is what bounds a fork bomb —
	// and a Pod spec cannot express one: the cap lives on the kubelet
	// (podPidsLimit), outside anything this process writes. Podman applies
	// --pids-limit on every container, so the same knob means "bounded" there
	// and "unbounded" here. That is exactly the configured-but-inert shape the
	// three refusals above exist for, and it stayed silent only because a pids
	// limit reads like a resource knob rather than a security one.
	if poolCfg.Container.PidsLimit > 0 {
		return nil, fmt.Errorf(
			"FLEET_SANDBOX_PIDS=%d is a podman cgroup knob and has no effect under FLEET_SANDBOX_BACKEND=kubernetes: a Pod spec has no per-pod pids limit, "+
				"so this would read as a process ceiling while imposing none. Set the kubelet's podPidsLimit on the sandbox nodes instead, and unset this knob "+
				"to acknowledge that process counts there are bounded only by the pod's memory and CPU limits (fail-closed)", poolCfg.Container.PidsLimit)
	}
	// Supporting-doc mounts are same-path HOST bind mounts, and a pod has no
	// host filesystem to bind them from — so by default they are dropped, and
	// the fileop anchor then refuses those roots rather than trusting paths
	// nothing mounted. A sandbox IMAGE can still carry the bundle's doc dirs
	// at the same absolute paths (that is how bash/run_python keep resolving
	// `protocols/…` through the workspace symlinks); an operator who built
	// such an image declares it with bundle_docs_in_image, and the anchors for
	// those roots stay valid so the FILE TOOLS work too.
	//
	// The declaration cannot be probed — fleet does not inspect image
	// contents — but it cannot widen anything either: it only re-admits
	// read-only anchors for operator-configured bundle paths, and the reads
	// still execute inside the sandbox. A wrong declaration surfaces as a
	// not-found read, which is the podman missing-dir behavior.
	docsInImage, err := sandbox.ParseK8sBundleDocsInImage(cfg.SandboxK8sBundleDocsInImage)
	if err != nil {
		return nil, fmt.Errorf("FLEET_SANDBOX_K8S_BUNDLE_DOCS_IN_IMAGE / sandbox.kubernetes.bundle_docs_in_image: %w", err)
	}
	// Read-only roots nested INSIDE the workspace claim (the shared file
	// library's staged tree; the skills tree StageSkillsForBackend staged at
	// boot) are not host paths at all — every pod sees them by construction,
	// mounted read-only as a subPath of the claim by the pod spec builder — so
	// they bypass the host-mount drop below entirely.
	wsNested, hostMounts := splitWorkspaceNestedMounts(poolCfg.Container.ReadOnlyMounts, poolCfg.Container.WorkspaceHostDir)
	if len(wsNested) > 0 {
		slog.Info("sandbox: kubernetes backend — read-only roots inside the workspace claim are mounted read-only (subPath) in every sandbox pod", "count", len(wsNested), "roots", wsNested)
	}
	kept, dropped := k8sDocMounts(hostMounts, bundleDocDirs, docsInImage)
	poolCfg.Container.ReadOnlyMounts = slices.Concat(wsNested, kept)
	if len(kept) > 0 {
		slog.Info("sandbox: kubernetes backend — bundle_docs_in_image declared: keeping fileop read anchors for bundle doc roots; the SANDBOX IMAGE must carry them at these exact paths or reads fail not-found", "count", len(kept), "roots", kept)
	}
	for _, d := range dropped {
		switch {
		case clientconfig.IsMaterializedSkillsDir(d):
			// Only reachable when StageSkillsForBackend failed at boot: the
			// staged copy inside the claim would have been split off as a
			// nested mount above.
			slog.Warn("sandbox: kubernetes backend — skills dir is still the merged tree under the control plane's data dir because staging it into the workspace claim failed at boot (see the earlier 'stage skills' warning); no pod can see it, so in-sandbox skill reads will not resolve", "dir", d)
		case docsInImage:
			slog.Warn("sandbox: kubernetes backend — dir is not a bundle doc dir, so bundle_docs_in_image does not vouch for it; in-sandbox reads there will not resolve", "dir", d)
		}
	}
	if !docsInImage && len(dropped) > 0 {
		slog.Warn("sandbox: kubernetes backend — supporting-doc bind mounts do not apply (pods mount only the workspace claim); in-sandbox reads of these host dirs will not resolve. If your sandbox image carries the bundle's doc dirs at the same paths, set sandbox.kubernetes.bundle_docs_in_image (FLEET_SANDBOX_K8S_BUNDLE_DOCS_IN_IMAGE=true)", "dirs", len(dropped))
	}
	poolCfg.Container.Runtime = ""

	// Scheduling knobs fail closed on a malformed value: a typo'd selector
	// must not silently schedule sandboxes onto the wrong (untainted,
	// unlabeled) nodes.
	nodeSelector, err := sandbox.ParseK8sNodeSelector(cfg.SandboxK8sNodeSelector)
	if err != nil {
		return nil, fmt.Errorf("FLEET_SANDBOX_K8S_NODE_SELECTOR / sandbox.kubernetes.node_selector: %w", err)
	}
	tolerations, err := sandbox.ParseK8sTolerations(cfg.SandboxK8sTolerations)
	if err != nil {
		return nil, fmt.Errorf("FLEET_SANDBOX_K8S_TOLERATIONS / sandbox.kubernetes.tolerations: %w", err)
	}
	backend, err := sandbox.NewKubernetesBackend(sandbox.KubernetesConfig{
		Namespace:                      cfg.SandboxK8sNamespace,
		WorkspaceClaim:                 cfg.SandboxK8sWorkspaceClaim,
		ServiceAccount:                 cfg.SandboxK8sServiceAccount,
		ImagePullSecret:                cfg.SandboxK8sImagePullSecret,
		RuntimeClassName:               cfg.SandboxK8sRuntimeClass,
		SeccompLocalhostProfile:        cfg.SandboxK8sSeccompProfile,
		KubeconfigPath:                 cfg.SandboxK8sKubeconfig,
		NetworkPolicyName:              cfg.SandboxK8sNetworkPolicy,
		OpenEgressPolicyName:           cfg.SandboxK8sOpenEgressPolicy,
		DefaultNetworkMode:             cfg.DefaultNetworkMode,
		UnrestrictedEgressAcknowledged: cfg.SandboxK8sOpenEgressAcknowledged,
		NodeSelector:                   nodeSelector,
		Tolerations:                    tolerations,
		// The same knob as the podman backend's container start bound (#1358):
		// here it caps one pod's schedule+pull+start. 0 → the backend's own
		// 2-minute default.
		StartTimeout: time.Duration(cfg.SandboxStartTimeoutSeconds) * time.Second,
	})
	if err != nil {
		return nil, err
	}
	// Fail closed BEFORE the warm pool spawns its first pod: a cluster that
	// cannot run sandboxes (unreachable apiserver, missing RBAC, absent
	// workspace claim or sealed-egress policy) must abort boot, never
	// silently fall back to podman or host execution.
	if err := backend.Preflight(context.Background()); err != nil {
		return nil, fmt.Errorf("kubernetes sandbox preflight failed (fail-closed): %w", err)
	}
	poolCfg.Mode = sandbox.ModeKubernetes
	poolCfg.KubernetesBackend = backend

	poolCfg.DefaultNetworkMode = cfg.DefaultNetworkMode
	poolCfg.DefaultEgressAllowlist = nil
	slog.Info("sandbox: kubernetes backend", "image", poolCfg.Container.Image, "pool", poolCfg.Size, "workspace", poolCfg.Container.WorkspaceHostDir, "namespace", backend.Namespace(), "runtime_class", defaultIfEmpty(cfg.SandboxK8sRuntimeClass, "cluster default"))
	if poolCfg.PersistentREPL {
		slog.Info("sandbox: run_python REPL mode=persistent — one kernel per conversation survives across turns", "idle_ttl", poolCfg.PersistentIdleTTL, "max_sessions", cfg.PythonREPLMaxSessions)
	} else {
		slog.Info("sandbox: run_python REPL mode=per-turn — kernel is fresh each turn (the default)")
	}
	slog.Info(k8sNetworkModeLine(cfg.DefaultNetworkMode))
	return sandbox.NewPool(poolCfg), nil
}

// k8sNetworkModeLine renders the boot line describing the egress posture every
// sandbox pod will be created with.
//
// Both postures speak, which they did not before (#1264): lockdown printed a
// full paragraph and open printed nothing at all, so the riskier configuration
// was the quieter one and an operator reading the log of an open deployment
// saw no sign that model-authored code could reach the cluster.
//
// Neither line claims enforcement. Under lockdown that is the CNI's job, and
// fleet verifies only that the policy OBJECT exists. Under open there is
// nothing to verify: the protecting policy may carry any name and come from
// any tooling, so fleet states the posture it is creating pods with and leaves
// the conclusion to the reader rather than inventing a verdict.
//
// Only these two modes reach here — allowlisted is refused at the top of
// buildKubernetesSandboxPool.
func k8sNetworkModeLine(mode string) string {
	if mode == sandbox.NetworkModeLockdown {
		// "Every pod" includes the warm pool's parked spawns: the pool seals
		// warm spawns under fleet-wide lockdown (#1291), so this claim is true
		// by construction. Before that fix, warm pods were labeled egress=open
		// right beside this line.
		return fmt.Sprintf("sandbox: network mode=lockdown — every sandbox pod, warm-pool spawns included, is labeled %s=none for the deny-all NetworkPolicy (enforcement is the cluster CNI's job — see docs/DEPLOYMENT-KUBERNETES.md)", k8sEgressLabel)
	}
	return fmt.Sprintf("sandbox: WARNING network mode=open — every sandbox pod is labeled %s=open and has UNRESTRICTED pod-network reach unless a NetworkPolicy selects that label. Model-authored code can then reach the fleet Service, the in-cluster database, the apiserver, and the node's metadata endpoint. The chart ships that policy but does NOT enable it by default: set networkPolicies.openEgress.create=true with blockedCIDRs, or use mode=lockdown (see docs/DEPLOYMENT-KUBERNETES.md)", k8sEgressLabel)
}

// k8sEgressLabel is the pod label both the chart's NetworkPolicies and the
// backend's pod builder key on.
const k8sEgressLabel = "fleet.elcanotek.com/egress"

// splitWorkspaceNestedMounts partitions the read-only mount list into roots
// nested inside the workspace root and everything else. Under the kubernetes
// backend the two have opposite fates: a workspace-nested root lives in the
// shared claim (reachable in every pod — the pod spec re-mounts it read-only
// via subPath), while any other root is a HOST path a pod cannot bind and goes
// through the k8sDocMounts drop rules. Pure so the policy is pinned by tests.
func splitWorkspaceNestedMounts(mounts []string, workspaceRoot string) (nested, others []string) {
	root := filepath.Clean(workspaceRoot)
	for _, m := range mounts {
		if m == "" {
			continue
		}
		rel, err := filepath.Rel(root, filepath.Clean(m))
		if workspaceRoot != "" && err == nil && rel != "." && filepath.IsLocal(rel) {
			nested = append(nested, m)
			continue
		}
		others = append(others, m)
	}
	return nested, others
}

// StageSkillsForBackend makes the bundle's skills tree reachable from inside
// a sandbox on the selected backend and returns the skills dir every downstream
// consumer (SetSupportingDocDirs, ManagerOptions.SkillsDir, the pool's
// read-only mounts) must use from then on.
//
// Under podman the merged tree under the data dir is bind-mounted same-path,
// so nothing changes and bundle.SkillsDir is returned as is. Under kubernetes a
// pod mounts only the workspace claim, so the complete tree — built-in pack,
// Agent Plugin skills, the bundle's own skills/ — is re-staged at
// <workspace root>/skills (tools.StagedSkillsDir) inside that claim, where
// buildKubernetesSandboxPool then treats it like the shared file library: a
// read-only subPath mount in every pod, no image bake, no declaration
// (ADR-0055). Staging always happens on that backend, whether or not the
// built-in pack is inherited — the point is that skills reach a pod at all.
//
// It must run BEFORE the pool is built (the pod spec mounts the directory as a
// subPath, so the control plane has to create it first — the same ordering
// the shared library needs) and before the skills dir is registered anywhere.
// A staging failure is returned with bundle.SkillsDir unchanged so the caller
// can degrade loudly rather than fail boot: skills are a capability, not a
// boot invariant, and buildKubernetesSandboxPool's IsMaterializedSkillsDir
// branch then names the consequence in the log.
func StageSkillsForBackend(cfg *config.Config, bundle *clientconfig.Bundle) (string, error) {
	if bundle == nil {
		return "", nil
	}
	if cfg == nil || cfg.SandboxBackend != sandbox.BackendKubernetes {
		return bundle.SkillsDir, nil
	}
	root := strings.TrimSpace(cfg.WorkspaceRoot)
	if root == "" {
		root = "workspace"
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return bundle.SkillsDir, fmt.Errorf("stage skills: resolve workspace root: %w", err)
	}
	staged := tools.StagedSkillsDir(abs)
	if err := bundle.StageSkillsAt(staged); err != nil {
		return bundle.SkillsDir, err
	}
	slog.Info("sandbox: kubernetes backend — skills tree (built-in pack + plugin skills + bundle skills/) staged inside the workspace claim; every sandbox pod mounts it read-only, no image bake needed", "staged", staged)
	return bundle.SkillsDir, nil
}

// k8sDocMounts splits the supporting-doc mount list into the roots whose
// fileop anchors survive under the kubernetes backend and the roots that are
// dropped, given the operator's bundle_docs_in_image declaration.
//
// Pure and total so the policy is pinned by tests rather than read out of the
// boot log. Three rules, in order:
//
//   - Without the declaration, nothing survives: a pod mounts only the
//     workspace claim, so every host path is a path the anchor must not trust.
//   - With it, only the BUNDLE's own doc dirs survive. Any other host root a
//     future call site adds to the list lives in control-plane state a sandbox
//     image cannot contain, and the declaration says nothing about it, so it
//     stays dropped. (The chat-attachment uploads root used to be such an
//     entry; since ADR-0058 it is mounted on neither backend — attachments are
//     staged into the sending conversation's workspace instead, via httpapi
//     stageAttachmentsIntoWorkspace.)
//   - A materialized (merged built-in + bundle) skills tree never survives:
//     it lives under the data dir with a path derived from the bundle path, so
//     no image can carry it. See clientconfig.IsMaterializedSkillsDir.
func k8sDocMounts(mounts, bundleDocDirs []string, docsInImage bool) (kept, dropped []string) {
	bundle := make(map[string]bool, len(bundleDocDirs))
	for _, d := range bundleDocDirs {
		if d != "" {
			bundle[filepath.Clean(d)] = true
		}
	}
	for _, m := range mounts {
		if m == "" {
			continue
		}
		clean := filepath.Clean(m)
		if docsInImage && bundle[clean] && !clientconfig.IsMaterializedSkillsDir(clean) {
			kept = append(kept, m)
			continue
		}
		dropped = append(dropped, m)
	}
	return kept, dropped
}

// sandboxReadOnlyMounts is the complete set of read-only roots every sandbox
// mounts: the bundle's supporting-doc dirs plus the shared file library's
// staged tree.
//
// It takes cfg so that one tested place both decides this list and ENFORCES
// the exclusion of the chat-attachment uploads root
// (`<cfg.EmailAttachmentDir>/uploads`) from it. Mounting that tree is what let a turn
// in ANY conversation read ANY user's upload given nothing but the path, and a
// path travels: into a copied user message, an export, a branched transcript
// (ADR-0058, docs/ATTACHMENT-SCOPING.md). Attachments reach a sandbox as a
// per-conversation staged copy under the workspace root instead, so if you are
// about to add cfg.EmailAttachmentDir back here, that is the regression the
// test on this function exists to catch.
func sandboxReadOnlyMounts(cfg *config.Config, personasDir, protocolsDir, systemPromptsDir, skillsDir, sharedFilesDir string) []string {
	mounts := absSupportingDocs(personasDir, protocolsDir, systemPromptsDir, skillsDir, sharedFilesDir)
	uploads := filepath.Join(cfg.EmailAttachmentDir, UploadsDirName)
	if abs, err := filepath.Abs(uploads); err == nil {
		uploads = abs
	}
	kept := make([]string, 0, len(mounts))
	for _, m := range mounts {
		if pathIsWithin(uploads, m) {
			// Enforced, not just documented: a doc dir configured to sit
			// inside the uploads tree (or a future edit that adds the tree
			// itself) is dropped rather than quietly re-opening the hole.
			slog.Warn("sandbox: refusing to mount a path inside the chat-attachment uploads tree, which no sandbox may see (ADR-0058); attachments reach a turn as a per-conversation staged copy", "mount", safe.LogSafe(m))
			continue
		}
		kept = append(kept, m)
	}
	return kept
}

// ensureMountBaseDir creates a directory that the sandbox pool mounts
// read-only over the workspace (the MCP run-dir base,
// agentcore.PerRunMCPWorkspaceBase, and the per-job scheduled workspaces
// tree, tools.TaskWorkspacesDirName) before any sandbox exists, and returns
// it for the read-only mount set. A symlink or non-directory squatting on the
// name (for mcp-runs, a leftover from before the overlay existed) fails boot:
// mounting it would overlay its target, and both the per-run opener and the
// scoped take refuse a symlinked component anyway. what names the directory
// in errors.
func ensureMountBaseDir(dir string, mode fs.FileMode, what string) (string, error) {
	if err := os.Mkdir(dir, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("ensure %s %s: %w", what, dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("ensure %s %s: %w", what, dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%s %s exists and is not a directory (%s); remove it so it can be recreated and mounted read-only in sandboxes", what, dir, info.Mode().Type())
	}
	return dir, nil
}

// wholeRootGitDirs records what the workspace root's .git is at boot
// (worktree.PinAtStartup: host-side worktree code acts only on that .git for
// the life of the process) and returns the directories every whole-root
// sandbox mounts read-only, for sandbox.ContainerConfig.WholeRootGitDirs: the
// root repository's .git and the per-run worktree directory (worktree.Subdir)
// that fleet registers worktrees in and the worktree sweep reclaims. It runs before
// any sandbox exists, which is what lets every whole-root sandbox mount them
// as directories none can swap. Only a .git that is a real directory counts:
// .fleet-worktrees is created then, so it is mounted from the first sandbox
// on. A .git that is a gitfile (a root that is itself a linked worktree) or a
// symlink names a repository elsewhere; worktree tasks are refused for such a
// root (worktree.RepoPin.Check), and it is reported here. A root that becomes
// a repository later is picked up at the next restart; until then worktree
// tasks are refused there too.
func wholeRootGitDirs(workspaceRoot string) ([]string, error) {
	gitDir := filepath.Join(workspaceRoot, ".git")
	pin := worktree.PinAtStartup(workspaceRoot)
	if !pin.IsRepo() {
		if _, err := os.Lstat(gitDir); err == nil {
			slog.Warn("sandbox: the workspace root's .git is not a real directory (a gitfile or a symlink); worktree tasks are refused for this root", "path", safe.LogSafe(gitDir), "reason", pin.Check(context.Background(), workspaceRoot).Error())
		}
		return nil, nil
	}
	// 0o755: traversable by the rootless container user, like the root and
	// like scheduledrun.prepareWorktree creates it.
	wt, err := ensureMountBaseDir(filepath.Join(workspaceRoot, worktree.Subdir), 0o755, "per-run worktree dir")
	if err != nil {
		return nil, err
	}
	// The directories inside .git that the host's worktree code writes into
	// or a worktree run's sandbox mounts (.git/worktrees, .git/logs, .git/objects/info, …)
	// must be real directories before any sandbox exists; create the missing
	// ones now. A layout that cannot be made right is reported, and worktree
	// tasks are then refused (worktree.RepoPin.Check, sandbox.Pool.TakeWorktree).
	if err := worktree.PrepareRepoAtStartup(context.Background(), workspaceRoot); err != nil {
		slog.Warn("sandbox: the workspace repository's .git layout is not usable for worktree tasks; they will be refused", "path", safe.LogSafe(gitDir), "err", err)
	}
	// Say now, not when the first worktree task fails, if this box cannot run
	// worktree tasks against the repository (boxdoctor reports the same).
	if c := boxdoctor.CheckWorktreeGit(context.Background(), workspaceRoot); c.Status == boxdoctor.StatusWarn {
		slog.Warn("sandbox: worktree tasks cannot run against the workspace repository", "reason", c.Detail)
	}
	return []string{gitDir, wt}, nil
}

// pathIsWithin reports whether path is root or sits underneath it. Lexical on
// purpose: it guards a mount LIST at boot, where the alternative — resolving
// symlinks on a tree that may not exist yet — would fail open.
func pathIsWithin(root, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel == "." || filepath.IsLocal(rel)
}

// absSupportingDocs absolutizes the persona/protocol/skill/system-prompt dirs
// (plus the uploads root) and drops empties so they can be passed as
// ContainerConfig.ReadOnlyMounts. The container backend bind-mounts each at the
// SAME absolute path inside the container.
func absSupportingDocs(dirs ...string) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			slog.Warn("sandbox: cannot absolutize supporting-doc dir (skipping bind mount)", "dir", d, "err", err)
			continue
		}
		out = append(out, abs)
	}
	return out
}

func defaultIfEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Resolve loads + caches the model for a slug. Exposed so the scheduled
// runner (cmd/fleet) resolves its task model through the SAME cached resolver
// the interactive turns use.
func (m *Manager) Resolve(ctx context.Context, slug string) (fantasy.LanguageModel, error) {
	return m.modelResolver().Resolve(ctx, slug)
}

// ModelProviders exposes only public metadata from the currently serving table.
func (m *Manager) ModelProviders() []agentcore.ModelProviderInfo {
	return m.modelResolver().ModelProviders()
}

func (m *Manager) CheckModelRoute(slug string) (agentcore.ProviderType, error) {
	return m.modelResolver().CheckModelRoute(slug)
}

// RouteSlug names a resolved model's route the way a model setting would
// (agentcore.ModelResolver.RouteSlug).
func (m *Manager) RouteSlug(model fantasy.LanguageModel) string {
	return m.modelResolver().RouteSlug(model)
}

func (m *Manager) CatalogModelSlug(slug string) string {
	return m.modelResolver().CatalogModelSlug(slug)
}

func (m *Manager) ResolveWithFallbacks(ctx context.Context, slug string) (fantasy.LanguageModel, []fantasy.LanguageModel, error) {
	return m.modelResolver().ResolveWithFallbacks(ctx, slug)
}

// modelResolver returns the current resolver snapshot. The resolver is
// hot-swappable (SetLLMProviders), so runtime reads take the RLock; the
// returned pointer is safe to use lock-free (a swap installs a fresh resolver,
// never mutates a published one) — the same discipline as the MCP gating maps.
func (m *Manager) modelResolver() *agentcore.ModelResolver {
	m.resolverMu.RLock()
	defer m.resolverMu.RUnlock()
	return m.resolver
}

// SetLLMProviders rebuilds the model resolver over the given routing table and
// swaps it in atomically — the runtime half of admin-managed LLM providers.
// An empty table falls back to the single catch-all OpenRouter resolver
// (exactly the boot default), and a table that fails eager construction
// (bad type, missing key) leaves the CURRENT resolver serving — the swap is
// all-or-nothing, so a bad admin edit can never take chat down.
func (m *Manager) SetLLMProviders(providers []agentcore.ProviderConfig) error {
	var (
		resolver *agentcore.ModelResolver
		err      error
	)
	if len(providers) > 0 {
		resolver, err = agentcore.NewModelResolverWithProviders(providers)
	} else {
		resolver, err = agentcore.NewModelResolver(m.config.OpenRouterAPIKey)
	}
	if err != nil {
		return err
	}
	m.resolverMu.Lock()
	m.resolver = resolver
	m.resolverMu.Unlock()
	return nil
}

// MCPClient exposes the shared MCP client to the scheduled-run compatibility
// path. Interactive and out-of-band approval calls use MCPBroker instead so
// production can move connector execution across the broker process boundary.
func (m *Manager) MCPClient() *mcp.Client { return m.mcpClient }

// MCPBroker returns the interactive manager's MCP call seam. The local-client
// default is intentionally adapted here rather than in the HTTP layer, so the
// transport can remain agnostic to where credentialed execution runs.
func (m *Manager) MCPBroker() agentcore.MCPBroker {
	if m.mcpBroker == nil && m.mcpClient != nil {
		return agentcore.NewLocalMCPBroker(m.mcpClient)
	}
	return m.mcpBroker
}

// MCPCatalog returns the public server-qualified tool catalog used to resolve
// staged approval calls without reaching into a concrete MCP client.
func (m *Manager) MCPCatalog() []mcp.ServerTool {
	return m.mcpCatalogSnapshot()
}

// OpenApprovalMCPScope reopens the credential seat a staged approval recorded,
// so an approved call executes on the {server, account} its turn was running on
// instead of the broker's default bundle seat (#167 residual 2). An approval
// card can outlive its turn scope, so this is a NEW short-lived scope carrying
// the same public selection — never a rehydration of the closed one.
//
// It returns (nil, nil) when this Manager has no scope opener (the transitional
// local-client mode), which tells the caller to fall back to MCPBroker(). A
// seat the credential owner no longer provisions fails the open, and the
// approval fails closed rather than silently running as a different account.
//
// user is the person who approved the card — the only user who can claim it —
// so an approved call sees the same ${FLEET_USER_EMAIL} values the staging turn
// did (ADR-0087).
func (m *Manager) OpenApprovalMCPScope(ctx context.Context, selection agentcore.MCPSelection, workspace string, user agentcore.MCPUserIdentity) (*MCPScope, error) {
	if m.openMCPScope == nil {
		return nil, nil
	}
	// The card's own turn is gone, so the live gates are the right snapshot:
	// a tool the operator has since removed from a server's allowlist must not
	// execute just because it was staged while it was still permitted.
	allow, _ := m.mcpGates()
	scope, err := m.openMCPScope(ctx, selection, MCPScopePolicy{ToolAllowlist: agentcore.MCPAllowlist(allow)}, "", workspace, user)
	if err != nil {
		return nil, err
	}
	if scope == nil || scope.Broker == nil || scope.Close == nil {
		if scope != nil && scope.Close != nil {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpScopeCloseTimeout)
			defer cancel()
			_ = scope.Close(closeCtx)
		}
		return nil, errors.New("open MCP approval scope: opener returned an incomplete scope")
	}
	return scope, nil
}

// SandboxPool exposes the per-turn sandbox warm pool for the out-of-band
// approved-bash execution path (runStagedBash).
func (m *Manager) SandboxPool() *sandbox.Pool { return m.sandboxPool }

// TurnHostEgress is the network posture of an interactive turn's HOST-side
// network tools (web_fetch, download_url, playwright_browser,
// connector_studio, and saved browser connectors), from the same
// inputs as its sandbox (takeTurnSandboxFrom): lockdown is the conversation's
// Lockdown mode, and the fleet-wide mode and allowlist come from the pool.
// Without a pool the fleet-wide mode is unknown, so the posture is sealed
// rather than open. (An approved card computes the same posture from the
// same inputs in httpapi's browserHostEgress, ADR-0126.)
func (m *Manager) TurnHostEgress(lockdown bool) tools.HostEgress {
	if m.sandboxPool == nil {
		return tools.HostEgress{}
	}
	mode, allowlist := m.sandboxPool.EgressDefault()
	return tools.HostEgressFor(lockdown, mode, allowlist)
}

// Close releases MCP subprocesses and reaps any pooled sandboxes.
func (m *Manager) Close() error {
	if m.sandboxPool != nil {
		m.sandboxPool.Close()
	}
	if m.mcpClient != nil {
		return m.mcpClient.Close()
	}
	return nil
}

// computeMCPToolRoster walks the live MCP registry once and returns a sorted
// list of the tool names that survive the per-server allowlist filter. The
// allowlist is passed in (rather than read from m.allowlist) so this stays
// pure over the gating snapshot — the boot path and a hot reload (#218) each
// call it with their own allowlist without a lock.
func (m *Manager) computeMCPToolRoster(allow mcpAllowlist) []string {
	return computeMCPToolRosterFromCatalog(m.mcpCatalogSnapshot(), allow)
}

func computeMCPToolRosterFromCatalog(all []mcp.ServerTool, allow mcpAllowlist) []string {
	names := make([]string, 0, len(all))
	for _, st := range all {
		if list, ok := allow[st.ServerName]; ok && len(list) > 0 {
			allowed := false
			for _, n := range list {
				if n == st.Tool.Name {
					allowed = true
					break
				}
			}
			if !allowed {
				continue
			}
		}
		names = append(names, fmt.Sprintf("mcp_%s_%s", st.ServerName, st.Tool.Name))
	}
	sort.Strings(names)
	return names
}

// takeTurnSandbox pulls the sandbox for one interactive turn.
//
//   - Lockdown chats ALWAYS get a fresh no-network locked-down container (never
//     persistent): isolation is the whole point of lockdown.
//   - The fleet-wide egress posture (#211, FLEET_DEFAULT_NETWORK_MODE) then
//     applies to ordinary chat turns exactly as it does to scheduled tasks
//     (see takeTaskSandbox): `lockdown` seals every turn, `allowlisted` routes
//     the turn's egress through the host proxy scoped to the bundle allowlist.
//     Before this, chat turns silently got OPEN egress even when the operator
//     set a containing mode — a real gap ADR-0012 called out as deferred.
//   - When persistent REPL mode is on (#213) and this is an open-egress,
//     non-lockdown chat with a conversation ID, the turn borrows the
//     conversation's long-lived sandbox so the python kernel survives across
//     turns. A containing network mode takes PRECEDENCE over persistence: an
//     allowlisted turn needs a fresh per-turn proxy token (so it must
//     cold-start) and a sealed turn must have no network at all, neither of
//     which a shared long-lived container can provide. Containment is a
//     security boundary; persistence is a convenience — the boundary wins.
//   - Otherwise (the default) it's a fresh warm-pool container, closed at turn
//     end via the returned cleanup.
//
// Scheduled runs never reach here — they drive agentcore.Run through the
// scheduled runner, which owns its own per-run sandbox + worktree.
func (m *Manager) takeTurnSandbox(ctx context.Context, lockdown bool, convID string) (*sandbox.Sandbox, func(), error) {
	persistent := m.config.PersistentPythonREPL() && convID != ""
	return takeTurnSandboxFrom(ctx, m.sandboxPool, turnSandboxPosture{
		lockdown:          lockdown,
		lockdownAvailable: m.config.LockdownAvailable(),
		persistent:        persistent,
		convID:            convID,
	})
}

// turnSandboxTaker is the slice of *sandbox.Pool that takeTurnSandboxFrom uses.
// An interface so the egress routing is unit-testable with a fake (mirroring
// scheduledrun.sandboxTaker), rather than requiring a live podman pool.
type turnSandboxTaker interface {
	EgressDefault() (mode string, allowlist []string)
	TakeContainer(ctx context.Context) (*sandbox.Sandbox, func(), error)
	TakeContainerWithEgress(ctx context.Context, ov sandbox.ResourceOverride, allowlist []string) (*sandbox.Sandbox, func(), error)
	TakePersistent(ctx context.Context, convID string) (*sandbox.Sandbox, func(), error)
	Take(ctx context.Context) (*sandbox.Sandbox, func(), error)
}

// turnSandboxPosture is the per-turn decision inputs for the interactive
// sandbox take.
type turnSandboxPosture struct {
	lockdown          bool   // this conversation is in lockdown mode
	lockdownAvailable bool   // a sandbox image is configured (lockdown can run)
	persistent        bool   // persistent REPL is on AND we have a conversation
	convID            string // conversation id for the persistent borrow
}

// takeTurnSandboxFrom applies the interactive sandbox posture over taker (see
// takeTurnSandbox for the full contract). Extracted as a free function over an
// interface so the #211 egress routing is testable without a real pool.
func takeTurnSandboxFrom(ctx context.Context, taker turnSandboxTaker, p turnSandboxPosture) (*sandbox.Sandbox, func(), error) {
	mode, allowlist := taker.EgressDefault()

	// A per-conversation lockdown OR the fleet-wide lockdown mode seals the turn.
	if p.lockdown || mode == sandbox.NetworkModeLockdown {
		if p.lockdown && !p.lockdownAvailable {
			return nil, nil, &TurnRefusalError{Err: errors.New("conversation is in lockdown mode but the server has no sandbox image configured")}
		}
		sb, cleanup, err := taker.TakeContainer(ctx)
		if errors.Is(err, sandbox.ErrContainerUnavailable) {
			// Host/mock pool (no container backend): nothing to seal — fall back
			// to the host take, matching takeTaskSandbox's degrade.
			return taker.Take(ctx)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("take lockdown sandbox: %w", err)
		}
		return sb, cleanup, nil
	}

	// Fleet-wide allowlisted mode: filter the turn's egress through the host
	// proxy (fresh per-turn token). Precedes persistence (a per-turn token
	// can't be shared by a long-lived container). Fails closed in the pool.
	if mode == sandbox.NetworkModeAllowlisted {
		sb, cleanup, err := taker.TakeContainerWithEgress(ctx, sandbox.ResourceOverride{}, allowlist)
		if errors.Is(err, sandbox.ErrContainerUnavailable) {
			return taker.Take(ctx)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("take allowlisted sandbox: %w", err)
		}
		return sb, cleanup, nil
	}

	if p.persistent {
		// TakePersistent reuses the conversation's sandbox (or creates one,
		// pulling a warm container for the first turn). It degrades to a per-turn
		// Take internally if persistence is disabled in the pool, so this is
		// always safe to call.
		sb, cleanup, err := taker.TakePersistent(ctx, p.convID)
		if err != nil {
			return nil, nil, fmt.Errorf("take persistent sandbox: %w", err)
		}
		return sb, cleanup, nil
	}
	sb, cleanup, err := taker.Take(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("take sandbox: %w", err)
	}
	return sb, cleanup, nil
}

// ReleaseChatSession tears down what the engine keeps alive between convID's
// turns: its persistent sandbox (#213) and its warm connector processes
// (ADR-0131). Called when a conversation is deleted, so both are reclaimed
// promptly rather than waiting for their idle reapers. A no-op for whatever
// the conversation does not have. The connector processes live in the
// credential owner, so they are released in the background: a deletion never
// waits on it, and the idle timeout covers a release that fails.
func (m *Manager) ReleaseChatSession(convID string) {
	if release := m.releaseMCPLeases; release != nil && convID != "" {
		safe.Go("mcp.lease.release", func() {
			ctx, cancel := context.WithTimeout(context.Background(), mcpScopeCloseTimeout)
			defer cancel()
			if err := release(ctx, convID); err != nil {
				// The id comes from the request path: no line breaks reach the log.
				id := strings.ReplaceAll(strings.ReplaceAll(convID, "\n", ""), "\r", "")
				logging.From(ctx).Warn("release conversation connector processes failed", "conv_id", id, "err", err)
			}
		})
	}
	if m.sandboxPool == nil {
		return
	}
	m.sandboxPool.ReleaseChatSession(convID)
}

// ── RunTurn ──

func (m *Manager) configureTurnWorkspace(ctx context.Context, sb *sandbox.Sandbox, conversationID string) (context.Context, string, func(), error) {
	fileOpRoot := m.config.WorkspaceRoot
	var err error
	if conversationID != "" {
		fileOpRoot, err = tools.EnsureWorkspaceDir(conversationID)
		if err != nil {
			return ctx, "", func() {}, fmt.Errorf("prepare conversation workspace: %w", err)
		}
	}
	if fileOpRoot == "" {
		fileOpRoot = tools.WorkspaceDirForConversation(conversationID)
	}
	if err := sb.BindFileOpRoot(ctx, fileOpRoot); err != nil {
		return ctx, "", func() {}, fmt.Errorf("bind conversation file capability: %w", err)
	}
	// Retained model-output artifacts are an optional recovery aid, never a
	// reason to weaken the hard output cap or fall back to host I/O. Install the
	// writer only after this turn owns its live sandbox and private conversation
	// workspace; agentcore then uses it after governance for native and MCP tools.
	if conversationID == "" {
		return ctx, fileOpRoot, func() {}, nil
	}
	artifactCtx, releaseArtifacts, artifactErr := tools.WithSandboxModelOutputArtifacts(ctx, sb, fileOpRoot)
	if artifactErr != nil {
		logging.From(ctx).Warn("RunTurn: governed tool-output artifact recovery unavailable", "conv_id", conversationID, "err", artifactErr)
		return ctx, fileOpRoot, func() {}, nil
	}
	return artifactCtx, fileOpRoot, releaseArtifacts, nil
}

func (m *Manager) openTurnMCPScope(ctx context.Context, selection agentcore.MCPSelection, policy MCPScopePolicy, conversationID, workspace string, user agentcore.MCPUserIdentity) (agentcore.MCPBroker, []mcp.ServerTool, func(), error) {
	if m.openMCPScope == nil {
		// Transitional local-client mode: the shared, process-lifetime client
		// serves every user, so its ${FLEET_USER_EMAIL} keys were dropped at spawn
		// and the turn's user has nowhere to go.
		return m.mcpBroker, m.mcpCatalogSnapshot(), func() {}, nil
	}
	scope, err := m.openMCPScope(ctx, selection, policy, conversationID, workspace, user)
	if err != nil {
		return nil, nil, func() {}, fmt.Errorf("open MCP turn scope: %w", err)
	}
	if scope == nil || scope.Close == nil {
		return nil, nil, func() {}, errors.New("open MCP turn scope: opener returned an incomplete scope")
	}
	cleanup := func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpScopeCloseTimeout)
		defer cancel()
		if closeErr := scope.Close(closeCtx); closeErr != nil {
			logging.From(ctx).Error("RunTurn: close MCP turn scope failed", "err", closeErr)
		}
	}
	if scope.Broker == nil {
		cleanup()
		return nil, nil, func() {}, errors.New("open MCP turn scope: opener returned an incomplete scope")
	}
	return scope.Broker, cloneMCPCatalog(scope.Catalog), cleanup, nil
}

func (m *Manager) openRemoteOverlay(ctx context.Context, email string, baseCatalog []mcp.ServerTool, sel RemoteMCPSelection) (*RemoteMCPOverlay, error) {
	shadowed := make(map[string]bool, len(baseCatalog))
	for _, st := range baseCatalog {
		shadowed[st.ServerName] = true
	}
	if m.openRemoteMCPOverlay != nil {
		overlay, err := m.openRemoteMCPOverlay(ctx, email, shadowed, sel)
		if err != nil {
			return nil, err
		}
		if err := overlay.Validate(); err != nil {
			overlay.Close()
			return nil, err
		}
		return overlay, nil
	}
	return BuildRemoteMCPOverlay(ctx, m.remoteMCP, email, shadowed, sel)
}

// OpenApprovalRemoteMCPScope reopens the hosted-connection seat a staged
// approval recorded (#988, the remote half of #167 residual 2): a short-lived
// overlay mounting exactly {server, account} — Exact, so "" means the
// unlabeled seat and a default that has since moved is never substituted. It
// returns (nil, nil) when remote MCP is not wired into this Manager. A seat
// that no longer resolves (disconnected, needs re-auth, removed) yields an
// error naming it, so the approval fails closed rather than running as a
// different account. The caller owns the returned overlay and MUST Close it.
//
// egress is the network posture the approved call runs under (the staging
// conversation's, as it is now): a saved browser connector's tools follow it
// (ADR-0127).
func (m *Manager) OpenApprovalRemoteMCPScope(ctx context.Context, email, server, account string, egress tools.HostEgress) (*RemoteMCPOverlay, error) {
	if m.openRemoteMCPOverlay == nil && m.remoteMCP == nil {
		return nil, nil
	}
	sel := RemoteMCPSelection{
		Filter:   true,
		Enabled:  map[string]bool{server: true},
		Accounts: map[string]string{server: account},
		Exact:    true,
		Egress:   egress,
	}
	overlay, err := m.openRemoteOverlay(ctx, email, m.mcpCatalogSnapshot(), sel)
	if err != nil {
		return nil, err
	}
	want := agentcore.RegisteredMCPName(server, account)
	if overlay == nil || !overlay.Servers[want] {
		overlay.Close()
		return nil, fmt.Errorf("hosted connection %q is not connected for %s (skipped: %v)", want, email, overlay.skippedNames())
	}
	return overlay, nil
}

// turnSink adapts the httpapi EventSink to an agentcore.Observer, forwarding the
// run's streamed events as SSE frames. Run-loop events arrive as
// (eventType, payload) and pass straight through to Emit — the agentcore stream
// bridge already names them with the SSE event names the frontend reads
// (text.delta / reasoning.* / tool.call / tool.result).
type turnSink struct {
	sink        EventSink
	senderEmail string
}

func (o turnSink) Observe(eventType string, payload map[string]any) {
	if o.sink == nil {
		return
	}
	// Drop the run loop's internal "enforcement" event — interactive runs never
	// emit one (CanFinish is always true at round 0) but guard anyway so an
	// internal marker never leaks to the browser as an unknown SSE event.
	if eventType == "enforcement" {
		return
	}
	if o.senderEmail != "" && payload != nil {
		switch eventType {
		case "user.message":
			if _, ok := payload["sender_email"]; !ok {
				payload["sender_email"] = o.senderEmail
			}
		case "tool.call", "tool.result", "reasoning.start", "reasoning.delta", "reasoning.end", "turn.completed", "turn.cancelled", "turn.error", "turn.model_required", agentcore.EventTurnProgress:
			if _, ok := payload["user_email"]; !ok {
				payload["user_email"] = o.senderEmail
			}
		}
	}
	o.sink.Emit(eventType, payload)
}

// admitInteractiveTurn is RunTurn's admission control: an interactive turn
// holds one slot in the shared box-wide concurrency limiter for its whole
// duration, so chat counts against the same cap as scheduled tasks (and draws
// on the reserve that keeps chat ahead of background work). Wait only briefly —
// a human is watching — then surface ErrAtCapacity so the UI shows a clean "at
// capacity, retry" instead of a hung turn or an over-subscribed box. The caller
// defers the returned release so the slot is held for the whole turn; without a
// limiter the release is a no-op.
func (m *Manager) admitInteractiveTurn(ctx context.Context) (func(), error) {
	if m.limiter != nil {
		admitCtx, cancel := context.WithTimeout(ctx, interactiveAdmitWait)
		release, admitted := m.limiter.AcquireInteractive(admitCtx.Done())
		cancel()
		if !admitted {
			if ctx.Err() != nil {
				return nil, ctx.Err() // the caller (user) abandoned the turn while waiting
			}
			return nil, ErrAtCapacity
		}
		return release, nil
	}
	return func() {}, nil
}

// composeTurnSystemPrompt builds the per-turn system prompt, first fetching the
// admin-curated knowledge base (best-effort: a notes failure runs the turn
// without the section rather than failing it). `hosted` carries the per-user
// remote overlay's outcome for this turn — the hosted connections that could
// NOT be mounted: RunTurn opens that overlay first and composes the prompt
// second, so the prompt can name them (#1006). The tools that DID mount are
// described by agentcore.Run's roster-derived live-registry section, not here.
//
// hidden is the turn's interactive_hidden_tools snapshot, the same slice the
// turn's RunConfig carries, so the prompt describes what the run offers.
func (m *Manager) composeTurnSystemPrompt(ctx context.Context, in TurnInput, persona string, hosted hostedMCPRoster, hidden []string) (string, error) {
	var notes []agentcore.Note
	if m.notesProvider != nil {
		if got, err := m.notesProvider.PublishedNotes(ctx); err != nil {
			logging.From(ctx).Warn("agent notes unavailable; running without notes section", "err", err)
		} else {
			notes = got
		}
	}
	var sharedFilesBlock string
	if m.sharedFilesPrompt != nil {
		sharedFilesBlock = m.sharedFilesPrompt(ctx)
	}
	systemPrompt, err := m.buildSystemPromptWithSharedFiles(persona, in.UserPersona, in.ConversationID, in.Memories, in.ProjectInstructions, notes, sharedFilesBlock, in.OptionalMCPServersEnabled, in.UserSkills, hosted, hidden)
	if err != nil {
		return "", fmt.Errorf("compose system prompt: %w", err)
	}
	return systemPrompt, nil
}

// assembleTurnMessages replays the persisted history and appends this turn's
// user message (with any image attachments) as the outgoing model messages,
// followed by the runtime_today note when the replayed history does not already
// end its notes on today: the first turn, the first one after UTC midnight, and
// a turn whose earlier note a compaction summarized away. It also returns the
// user HistoryEntry: the new user message + its image refs + the day of the
// note, if one was sent, are persisted as the first entry of the turn; the run
// loop's accumulated entries follow. Persisting the day exactly when the note
// was sent is what lets the next turn replay it in place
// (agentcore.RuntimeDateMessage), so this request is a prefix of the next.
//
// A patrol that wakes on an expired cache gets a rewritten history (planWake),
// and one set to reread the whole chat gets earlier rewrites undone; either is
// recorded on the same entry. The returned calibration is what earlier turns
// measured of this history's size on modelSlug.
func assembleTurnMessages(ctx context.Context, in TurnInput, modelSlug string, now time.Time) ([]fantasy.Message, HistoryEntry, *agentcore.TokenCalibration, error) {
	history, state, err := replayHistoryState(ctx, in.History, in.UploadsRoot, false)
	if err != nil {
		return nil, HistoryEntry{}, nil, fmt.Errorf("replay history: %w", err)
	}
	calibration := storedCalibration(in.History, history, modelSlug)
	wake := planWake(in, history, state, now)
	switch {
	case wake == nil:
	case wake.FullHistory:
		// The measured rate is kept as it is: it cannot say how dense the
		// restored results are, and the first step measures them.
		if history, _, err = replayHistoryState(ctx, in.History, in.UploadsRoot, true); err != nil {
			return nil, HistoryEntry{}, nil, fmt.Errorf("restore full history: %w", err)
		}
	default:
		before := history
		history = state.apply(history, *wake, state.end, state.sel, map[int][][]fantasy.Message{})
		calibration.Rewrite = agentcore.MeasureRewrite(before, history, modelSlug)
	}
	imageParts, imageRefs := loadImageAttachments(ctx, in.ImageAttachments, in.UploadsRoot)
	messages := make([]fantasy.Message, 0, len(history)+2)
	messages = append(messages, history...)
	// The model gets both halves, joined here and nowhere else; the persisted
	// entry keeps them apart so the branch copy and the transcript can tell
	// the user's own words from server-injected context (ADR-0058).
	messages = append(messages, fantasy.NewUserMessage(ComposeUserMessage(in.UserMessage, in.InjectedContext), imageParts...))
	noteDay := ""
	if today := agentcore.RuntimeToday(now); agentcore.LastRuntimeDate(history) != today {
		note, _ := agentcore.RuntimeDateMessage(today) // RuntimeToday always yields a valid day
		messages = append(messages, note)
		noteDay = today
	}
	userEntry := mustEntry("user", "text", TextContent{
		Text: in.UserMessage, Images: imageRefs, Kind: in.InputKind,
		RuntimeToday: noteDay, TurnStart: noteDay == "",
		SenderEmail: in.SenderEmail, AdminEmail: in.AdminEmail,
		Wake: wake,
	})
	userEntry.InjectedContext = in.InjectedContext
	return messages, userEntry, calibration, nil
}

// storedCalibration is what the latest measured turn says about the size of
// the replayed history: its stored rate, or, for a turn stored before rates
// were, the input size of its last call next to the history that call carried
// (all but the answer it wrote). A turn on another model says nothing.
func storedCalibration(entries []HistoryEntry, history []fantasy.Message, modelSlug string) *agentcore.TokenCalibration {
	cal := &agentcore.TokenCalibration{Model: modelSlug}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == "summary" {
			break // the measured history is gone
		}
		if entries[i].Type != "turn_summary" {
			continue
		}
		var c TurnSummaryContent
		if json.Unmarshal(entries[i].Content, &c) != nil || c.Model != modelSlug {
			break
		}
		if c.TokenRate <= 0 && c.PromptTokensLastStep <= 0 {
			continue // stopped or failed before a call was measured
		}
		cal.Rate = c.TokenRate
		sent := len(history)
		for sent > 0 && history[sent-1].Role != fantasy.MessageRoleAssistant {
			sent--
		}
		if cal.Rate <= 0 && sent > 0 {
			cal.PromptTokens = c.PromptTokensLastStep
			cal.HistoryTokens = agentcore.EstimateHistoryTokens(history[:sent-1], modelSlug)
		}
		break
	}
	return cal
}

// interactiveRunSelection maps the conversation's opt-in list to the per-run
// MCP selection (default account). agentcore.buildFantasyTools registers the
// opted-in servers' tools through the InteractivePolicy gate. A server the
// conversation runs as several accounts contributes one entry per account
// (extraAccounts), its first account first.
func interactiveRunSelection(enabled []string, accountDefaults map[string]string, extraAccounts map[string][]string) agentcore.MCPSelection {
	selection := make(agentcore.MCPSelection, 0, len(enabled))
	for _, name := range enabled {
		if n := strings.TrimSpace(name); n != "" {
			// The user's default seat (connections page) rides along; a chat
			// turn is supervised, so the per-user default is the right seat —
			// scheduled tasks pin their own {server, account} explicitly.
			selection = append(selection, agentcore.MCPChoice{Server: n, Account: accountDefaults[n]})
			selection = appendExtraAccountChoices(selection, n, accountDefaults[n], extraAccounts[n])
		}
	}
	return selection
}

// appendExtraAccountChoices adds one selection entry per additional account of
// server, skipping any that names the first account again (the binder would
// refuse nothing, but the entry would be noise in the scope and the prompt).
func appendExtraAccountChoices(selection agentcore.MCPSelection, server, first string, extra []string) agentcore.MCPSelection {
	seen := map[string]bool{creds.CanonicalAccount(first): true}
	for _, account := range extra {
		key := creds.CanonicalAccount(account)
		if seen[key] {
			continue
		}
		seen[key] = true
		selection = append(selection, agentcore.MCPChoice{Server: server, Account: account})
	}
	return selection
}

// openTurnRemoteOverlay opens the per-user remote (hosted) MCP overlay (#443):
// a short-lived client of the user's OAuth-connected servers (fresh bearer,
// SSRF-safe transport) that composes with the shared catalog. Best-effort: a
// server that needs re-auth is skipped, and an overlay failure logs and returns
// nil, never failing the turn. The caller closes a non-nil overlay when the
// turn ends.
func (m *Manager) openTurnRemoteOverlay(ctx context.Context, in TurnInput, turnCatalog []mcp.ServerTool) *RemoteMCPOverlay {
	var overlay *RemoteMCPOverlay
	if in.UserEmail != "" && (m.openRemoteMCPOverlay != nil || m.remoteMCP != nil) {
		// The conversation's seat overrides (and, for bundled names, the user's
		// connections-page default) ride in MCPAccountDefaults; a remote name
		// without an entry mounts its default seat (#988).
		// Saved browser connectors follow the turn's network posture, the
		// same one its host-side network tools get (ADR-0127).
		sel := RemoteMCPEnabledOnly(in.OptionalMCPServersEnabled, in.MCPAccountDefaults)
		sel.Egress = m.TurnHostEgress(in.Lockdown)
		ov, oerr := m.openRemoteOverlay(ctx, in.UserEmail, turnCatalog, sel)
		if oerr != nil {
			logging.From(ctx).Warn("RunTurn: remote-mcp overlay unavailable", "user", safe.LogSafe(in.UserEmail), "err", oerr)
		} else if ov != nil {
			overlay = ov
			if len(ov.Skipped) > 0 {
				// Interactive: the user can see+fix these on the Connections page.
				// Skipped carries USER-NAMED servers — CR/LF-strip them so a
				// hostile name cannot forge a log entry (log-injection guard).
				logging.From(ctx).Warn("RunTurn: remote MCP servers not mounted", "user", safe.LogSafe(in.UserEmail), "skipped", safe.LogSafe(skippedWithReasons(ov)))
			}
		}
	}
	return overlay
}

// enableConnectorsWiredForTurn reports whether the interactive
// enable_mcp_connectors tool and prompt section should be wired for this turn.
// Background patrol turns (InputKindChatPatrol) run unattended and never offer
// interactive connector suggestions.
func enableConnectorsWiredForTurn(ctx context.Context, in TurnInput) bool {
	return in.InputKind != InputKindChatPatrol && tools.HasEnableMCPConnectorsHandler(ctx)
}

func (m *Manager) resolvePatrolFallbackModel(
	ctx context.Context,
	in TurnInput,
	modelSlug string,
	providerFallbacks []fantasy.LanguageModel,
) fantasy.LanguageModel {
	if in.InputKind != InputKindChatPatrol || len(providerFallbacks) > 0 {
		return nil
	}
	fbSlug := agentcore.CurrentFallbackModel()
	if fbSlug == "" || fbSlug == modelSlug || (in.Lockdown && !m.config.LockdownAllows(fbSlug)) {
		return nil
	}
	fb, err := m.modelResolver().Resolve(ctx, fbSlug)
	if err != nil {
		return nil
	}
	return fb
}

func (m *Manager) bindTurnOverlayMCPScope(
	stager ApprovalStager,
	overlay *RemoteMCPOverlay,
	turnBroker agentcore.MCPBroker,
	turnCatalog []mcp.ServerTool,
	turnSelection agentcore.MCPSelection,
	persona string,
) {
	if !overlay.Active() {
		return
	}
	binder, ok := stager.(MCPScopeBinder)
	if !ok || binder == nil {
		return
	}
	broker, catalog := overlay.ComposeWith(turnBroker, turnCatalog)
	dynServers := make(map[string]bool, len(overlay.Servers))
	for srv := range overlay.Servers {
		dynServers[srv] = true
	}
	binder.BindTurnMCPScope(TurnMCPScope{
		Broker:               broker,
		Catalog:              catalog,
		Selection:            append(append(agentcore.MCPSelection(nil), turnSelection...), overlay.SeatSelection()...),
		PersonaPolicy:        m.personaPolicy(persona),
		DynamicRemoteServers: dynServers,
	})
}

// RunTurn executes one interactive turn: it builds the per-turn system prompt +
// sandbox + tools, resolves the model, drives RunInteractiveTurn (which streams
// through the sink), then maps the accumulated transcript to history + usage.
// Mirrors chat's session.go::RunTurn over the unified loop. An error after the
// run started comes with a spentTurnResult carrying the turn's usage; an error
// before it (no provider call yet) comes with nil.
func (m *Manager) RunTurn(ctx context.Context, in TurnInput, sink EventSink) (*TurnResult, error) {
	startedAt := time.Now()
	persona := defaultIfEmpty(strings.TrimSpace(in.Persona), m.config.PersonaDefault)
	if IsUserPersonaRef(persona) {
		// An unresolved "user:<name>" reference is not a persona file: the
		// HTTP layer resolves it to the base persona before the turn. Fail safe
		// to the deployment default rather than failing the turn on a missing
		// file (or reading one named after user input).
		persona = m.config.PersonaDefault
	}

	if in.ConversationID != "" {
		ctx = tools.WithConversationID(ctx, in.ConversationID)
	}

	if in.Lockdown && in.Model != "" && !m.config.LockdownAllows(in.Model) {
		return nil, &TurnRefusalError{Err: fmt.Errorf("model %q not allowed in lockdown mode", in.Model)}
	}

	release, err := m.admitInteractiveTurn(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Reject stale/unconfigured selections before provisioning a sandbox or MCP
	// scope. No provider call is needed to explain how to repair the selection.
	if _, err := m.CheckModelRoute(in.Model); err != nil {
		return nil, &TurnRefusalError{Err: fmt.Errorf("resolve model: %w", err)}
	}

	sb, sbCleanup, err := m.takeTurnSandbox(ctx, in.Lockdown, in.ConversationID)
	if err != nil {
		return nil, err
	}
	defer sbCleanup()
	ctx, workspace, releaseArtifacts, err := m.configureTurnWorkspace(ctx, sb, in.ConversationID)
	if err != nil {
		return nil, err
	}
	defer releaseArtifacts()

	// Snapshot the MCP gating ONCE under one RLock (#218 can swap it mid-turn)
	// and use that single snapshot for both halves of enforcement: the scope
	// policy the credential owner enforces, and the tool registration below.
	// Two reads could disagree, which would show up as a tool the loop
	// advertises and the broker then refuses.
	turnAllowlist, turnOptional := m.mcpGates()
	turnSelection := m.scopeSelection(in.OptionalMCPServersEnabled, in.MCPAccountDefaults, in.MCPExtraAccounts)
	turnBroker, turnCatalog, releaseMCPScope, err := m.openTurnMCPScope(ctx, turnSelection,
		MCPScopePolicy{ToolAllowlist: agentcore.MCPAllowlist(turnAllowlist)}, in.ConversationID, workspace, in.MCPUser)
	if err != nil {
		return nil, err
	}
	defer releaseMCPScope()
	// Hand the approval stager the seat this turn actually runs on, before any
	// tool can stage a card (#167 residual 2). Without it, staging resolves and
	// pre-validates against the process-wide default-seat catalog, and the
	// approval it persists carries no seat for execution to reopen.
	if binder, ok := in.ApprovalStager.(MCPScopeBinder); ok && binder != nil {
		binder.BindTurnMCPScope(TurnMCPScope{
			Broker:        turnBroker,
			Catalog:       turnCatalog,
			Selection:     turnSelection,
			PersonaPolicy: m.personaPolicy(persona),
		})
	}
	// The host-side network tools follow the same posture as the turn's
	// sandbox (takeTurnSandbox): a Lockdown conversation or fleet-wide
	// lockdown seals them, allowlisted mode holds them to the allowlist.
	turnTools := tools.NewTurnTools(sb, m.browserbaseKeyFunc(ctx, in.UserEmail, in.OptionalMCPServersEnabled), m.TurnHostEgress(in.Lockdown))
	turnTools.Tools = filterNativeToolsByOptIn(turnTools.Tools, in.OptionalMCPServersEnabled)
	enableConnectorsWired := enableConnectorsWiredForTurn(ctx, in)
	if !enableConnectorsWired {
		turnTools.Tools = dropToolByName(turnTools.Tools, tools.EnableMCPConnectorsToolName)
	}
	// show_ui stays on a patrol turn's roster: a patrol that re-shows a panel
	// is how a dashboard board updates (docs/DASHBOARD-VIEW.md), and a card it
	// draws reaches every participant of a multiplayer chat. What a patrol
	// turn never does is arm the Autonomous auto-submit countdown — that is
	// refused where the countdown is armed (newShowUIDisplayedHandler), not by
	// taking the tool away.

	model, providerFallbacks, err := m.modelResolver().ResolveWithFallbacks(ctx, in.Model)
	if err != nil {
		return nil, fmt.Errorf("resolve model: %w", err)
	}
	modelSlug := model.Model()
	turnFallbackModel := m.resolvePatrolFallbackModel(ctx, in, modelSlug, providerFallbacks)

	// Open the per-user hosted (remote) MCP overlay BEFORE composing the system
	// prompt: the prompt's "not mounted this turn" section needs the overlay's
	// skipped list, which only exists once the overlay is up. (The live
	// registry of tools that DID mount is appended by agentcore.Run from the
	// built roster, so it can no longer disagree with the tool list — the
	// hosted-only failure #1006's GitHub verification caught, where a prompt
	// composed first denied the very tools in the list, is closed at the
	// source.) Composition still precedes the user-message commit below, so a
	// persona/prompt failure keeps failing with no side effects (#798).
	overlay := m.openTurnRemoteOverlay(ctx, in, turnCatalog)
	if overlay != nil {
		defer overlay.Close()
		overlay.announceReauth(sink, in.UserEmail)
		overlay.reportSignInNeeded(in.OnConnectorNeedsSignIn)
	}
	// Rebind the stager once the hosted overlay is up (#988): a remote tool
	// must resolve against the composite the loop dispatches on, and its
	// staged card must record the {connection, account} seat that was
	// actually mounted — the seat approval execution reopens verbatim.
	m.bindTurnOverlayMCPScope(in.ApprovalStager, overlay, turnBroker, turnCatalog, turnSelection, persona)

	// One interactive_hidden_tools snapshot per turn: the prompt's tool-gated
	// sections and the run gate read the same list (a policy reload between
	// the two cannot split them).
	hiddenTools := agentcore.InteractiveHiddenTools()
	hosted := hostedRosterFromOverlay(overlay)
	if enableConnectorsWired {
		hosted.availableOptional = in.AvailableOptionalMCPServers
	}
	systemPrompt, err := m.composeTurnSystemPrompt(ctx, in, persona, hosted, hiddenTools)
	if err != nil {
		return nil, err
	}

	messages, userEntry, calibration, err := assembleTurnMessages(ctx, in, modelSlug, startedAt)
	if err != nil {
		return nil, err
	}

	// Durable-before-execution (#798): the user message commits to canonical
	// history before the first provider or tool call. A store failure fails
	// the turn HERE — with no side effects yet — instead of surfacing later
	// as a completed answer with no question above it.
	if in.CommitUser != nil {
		if err := in.CommitUser(ctx, userEntry); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrHistoryCommitFailed, err)
		}
	}

	started := map[string]any{"persona": persona}
	if in.InputKind != "" {
		// Not the user's words: the clients render the turn's input as a
		// notice (docs/RESUME-AFTER-APPROVAL.md). Omitted for an ordinary
		// turn, so its frame is unchanged.
		started["input_kind"] = in.InputKind
	}
	sink.Emit("turn.started", started)

	maxTokens := m.config.LLMMaxTokens
	if maxTokens <= 0 {
		maxTokens = 16384
	}

	selection := interactiveRunSelection(in.OptionalMCPServersEnabled, in.MCPAccountDefaults, in.MCPExtraAccounts)

	tc := TurnConfig{
		SystemPrompt: systemPrompt,
		Messages:     messages,
		// assembleTurnMessages made sure Messages carries today's persisted
		// runtime_today note; Run must not add a request-local one.
		RuntimeDateInMessages: true,
		EnableResendBudget:    in.InputKind == InputKindChatPatrol,
		SpendCheckpoint:       in.Attended,
		Label:                 in.ConversationID,
		ConversationID:        in.ConversationID,
		Model:                 model,
		FallbackModel:         turnFallbackModel,
		FallbackModels:        providerFallbacks,
		Temperature:           m.config.LiveTemperature(),
		MaxTokens:             maxTokens,
		MaxIterations:         m.config.LiveMaxIterations(),
		NativeTools:           turnTools.Tools,
		Sandbox:               sb,
		MCPClient:             m.mcpClient,
		MCPBroker:             turnBroker,
		MCPCatalog:            turnCatalog,
		Allowlist:             agentcore.MCPAllowlist(turnAllowlist),
		OptionalServers:       agentcore.MCPOptionalSet(turnOptional),
		Selection:             selection,
		Persona:               persona,
		PersonaPolicy:         m.personaPolicy(persona),
		// agent_policy.interactive_hidden_tools: tools a chat turn neither
		// offers nor calls (scheduled runs keep them).
		HiddenToolSuffixes: hiddenTools,
		// Every email dispatch in this turn, carded or not, sends checked
		// private copies of its attachments from this conversation's
		// workspace (the step an approved card takes in httpapi).
		PrepareEmailAttachments: emailAttachmentSnapshotter(in.ConversationID, m.config.EmailAttachmentDir),
		MaxCostUSD:              m.config.LiveMaxCostUSD(),
		MaxTotalTokens:          m.config.LiveMaxTotalTokens(),
		ApprovalStager:          in.ApprovalStager,
		MemoryProposer:          in.MemoryProposer,
		NoteProposer:            m.noteProposer,
		// The finish nudge / BLOCKED texts name protocols/self-audit.md only when
		// this bundle actually ships it.
		AuditProtocolRef: AuditProtocolRef(m.protocolsDir),
		SkillProposer:    in.SkillProposer,
		HealthRegistry:   m.health,
		ThinkingConfig:   in.ThinkingConfig,
		TurnJournal:      in.TurnJournal,
		SteerSource:      in.SteerSource,
		Finish:           in.Finish,
		LiveProgress:     in.LiveProgress,
	}
	tc.Overlay = overlay
	tc.TokenCalibration = calibration
	sleepSummarizer, carry := in.sleepSummarizer(model)
	tc.SleepSummarizer = sleepSummarizer

	res, runErr := RunInteractiveTurn(ctx, tc, turnSink{sink: sink, senderEmail: in.SenderEmail})
	effectiveModelSlug := defaultIfEmpty(strings.TrimSpace(res.ModelSlug), modelSlug)

	var (
		tr    *TurnResult
		trErr error
	)
	switch {
	case runErr != nil:
		tr, trErr = m.failedTurnResult(ctx, runErr, res, userEntry, in.SenderEmail, effectiveModelSlug, startedAt, sink, in.CommitTerminal)
	case res.Cancelled:
		tr, trErr = m.cancelledTurnResult(res, userEntry, in.SenderEmail, effectiveModelSlug, startedAt, ctx.Err(), sink, in.CommitTerminal)
	default:
		if carry != nil && (res.SleepNotes == "" || carry.Text == "") {
			carry = nil
		}
		tr, trErr = m.completedTurnResult(res, userEntry, in.SenderEmail, effectiveModelSlug, startedAt, carry, sink, in.CommitTerminal, in.OnReplyStored)
	}
	if tr != nil {
		tr.FellBack = effectiveModelSlug != modelSlug
	}
	return tr, trErr
}

func userEntrySender(userEntry HistoryEntry) string {
	if userEntry.Role != "user" || userEntry.Type != "text" || len(userEntry.Content) == 0 {
		return ""
	}
	var tc TextContent
	if err := json.Unmarshal(userEntry.Content, &tc); err != nil {
		return ""
	}
	return strings.TrimSpace(tc.SenderEmail)
}

func resolveTurnSender(userEntry HistoryEntry, fallback string) string {
	if s := userEntrySender(userEntry); s != "" {
		return s
	}
	return strings.TrimSpace(fallback)
}

// cancelledTurnResult builds the partial TurnResult for a cancelled turn,
// persisting whatever transcript accumulated and emitting turn.cancelled.
// commitPartialSideEffects terminally commits a failed turn's executed tool
// records. A mid-stream failure AFTER a committed tool side effect (ADR-0035)
// carries the partial transcript back with the error; dropping it left the
// executed call visible only in the turn journal — never projected into
// canonical history (the turn seals non-`running`, so RecoverStrandedTurns
// skips it) — and the retried turn re-issued the side effect blind, the exact
// hazard the #798 journal closes. Best-effort: a commit failure is logged,
// the original stream error still surfaces.
//
// The records close with a turn_summary carrying the failure. Without it the
// reloaded transcript held a turn of tool calls with no answer and no summary,
// which reads exactly like a model that stopped on its own: the web drew "The
// assistant finished without a written reply." over a turn that had failed,
// and lost the turn's cost.
func hasToolEntries(entries []agentcore.RunEntry) bool {
	for _, e := range entries {
		if e.Type == "tool_call" || e.Type == "tool_result" {
			return true
		}
	}
	return false
}

func commitPartialSideEffects(ctx context.Context, runErr error, res agentcore.Result, senderEmail string, summary TurnSummaryContent, commit func([]HistoryEntry, bool) error) {
	if (!errors.Is(runErr, agentcore.ErrCommittedSideEffects) && !hasToolEntries(res.Entries)) || len(res.Entries) == 0 || commit == nil {
		return
	}
	entries := append(mapRunEntriesWithSender(res.Entries, senderEmail), mustEntry("assistant", "turn_summary", summary))
	if cerr := commit(entries, false); cerr != nil {
		logging.From(ctx).Error("RunTurn: committing partial side-effect transcript failed", "err", cerr)
	}
}

func (m *Manager) cancelledTurnResult(res agentcore.Result, userEntry HistoryEntry, senderEmail, modelSlug string, startedAt time.Time, ctxErr error, sink EventSink, commitTerminal func([]HistoryEntry, bool) error) (*TurnResult, error) {
	newHistory := make([]HistoryEntry, 0, len(res.Entries)+2)
	newHistory = append(newHistory, userEntry)
	newHistory = append(newHistory, mapRunEntriesWithSender(res.Entries, resolveTurnSender(userEntry, senderEmail))...)
	usage := res.Usage
	summary := TurnSummaryContent{
		CostUSD:              usage.CostUSD,
		PromptTokens:         usage.PromptTokens,
		PromptTokensLastStep: usage.LastStepInputTokens,
		CompletionTokens:     usage.CompletionTokens,
		CachedTokens:         usage.CachedTokens,
		CacheCreationTokens:  usage.CacheCreationTokens,
		ReasoningTokens:      usage.ReasoningTokens,
		DurationMs:           int(time.Since(startedAt).Milliseconds()),
		Cancelled:            true,
		Model:                modelSlug,
		SwappedToFallback:    res.SwappedToFallback,
		Compactions:          res.Compactions,
		TokenRate:            res.TokenRate,
	}
	newHistory = append(newHistory, mustEntry("assistant", "turn_summary", summary))
	// Same terminal gate as the completed path (#798): partial work commits
	// before turn.cancelled is advertised, so a Stop never loses transcript.
	// A failed commit still returns the turn's usage: it was billed.
	if commitTerminal != nil {
		if err := commitTerminal(newHistory[1:], true); err != nil {
			return spentTurnResult(usage, modelSlug, true), fmt.Errorf("%w: %w", ErrHistoryCommitFailed, err)
		}
	}
	reason := "cancelled"
	switch {
	case res.StoppedByBudget:
		// A per-turn cost/token ceiling fired — not a user Stop. Surface it
		// distinctly so the UI can say "budget reached" instead of "cancelled".
		reason = "cost_ceiling_reached"
	case ctxErr != nil:
		reason = ctxErr.Error()
	}
	sink.Emit("turn.cancelled", map[string]any{
		"reason":                  reason,
		"budget_reached":          res.StoppedByBudget,
		"cost_usd":                usage.CostUSD,
		"prompt_tokens":           usage.PromptTokens,
		"prompt_tokens_last_step": usage.LastStepInputTokens,
		"completion_tokens":       usage.CompletionTokens,
		"cached_tokens":           usage.CachedTokens,
		"cache_creation_tokens":   usage.CacheCreationTokens,
		"reasoning_tokens":        usage.ReasoningTokens,
		"duration_ms":             summary.DurationMs,
		"model":                   modelSlug,
	})
	return &TurnResult{
		FinalText:           res.FinalText,
		NewHistory:          newHistory,
		PromptTokens:        usage.PromptTokens,
		CompletionTokens:    usage.CompletionTokens,
		CachedTokens:        usage.CachedTokens,
		CacheCreationTokens: usage.CacheCreationTokens,
		ReasoningTokens:     usage.ReasoningTokens,
		CostUSD:             usage.CostUSD,
		Model:               modelSlug,
		Cancelled:           true,
	}, nil
}

// failedTurnResult classifies a RunInteractiveTurn error. Caller-cancelled
// (distinguished from a genuine stream failure via ctx.Err(); the loop returned
// a partial result) finalizes as a cancelled turn. A guardrail block surfaces
// as-is after emitting turn.policy_blocked. Everything else is a stream failure
// the user can fix by choosing another model: committed side effects persist
// first (ADR-0035), then ErrModelSelectionRequired wraps the cause so the HTTP
// layer suppresses its generic turn.error in favor of turn.model_required.
// Every error return carries the run's usage (spentTurnResult): a provider
// error at step 30 still leaves 29 billed steps to record.
func (m *Manager) failedTurnResult(ctx context.Context, runErr error, res agentcore.Result, userEntry HistoryEntry, senderEmail, modelSlug string, startedAt time.Time, sink EventSink, commitTerminal func([]HistoryEntry, bool) error) (*TurnResult, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return m.cancelledTurnResult(res, userEntry, senderEmail, modelSlug, startedAt, ctxErr, sink, commitTerminal)
	}
	if errors.Is(runErr, agentcore.ErrGuardrailBlocked) {
		sink.Emit("turn.policy_blocked", map[string]any{"policy": "prompt-injection"})
		return spentTurnResult(res.Usage, modelSlug, false), runErr
	}
	reason, status, _ := agentcore.ClassifyStreamErrorReason(runErr)
	failure := turnFailureFor(reason, modelSlug, status, runErr)
	usage := res.Usage
	commitPartialSideEffects(ctx, runErr, res, resolveTurnSender(userEntry, senderEmail), TurnSummaryContent{
		CostUSD:              usage.CostUSD,
		PromptTokens:         usage.PromptTokens,
		PromptTokensLastStep: usage.LastStepInputTokens,
		CompletionTokens:     usage.CompletionTokens,
		CachedTokens:         usage.CachedTokens,
		CacheCreationTokens:  usage.CacheCreationTokens,
		ReasoningTokens:      usage.ReasoningTokens,
		DurationMs:           int(time.Since(startedAt).Milliseconds()),
		Failure:              &failure,
		Model:                modelSlug,
		SwappedToFallback:    res.SwappedToFallback,
		Compactions:          res.Compactions,
		TokenRate:            res.TokenRate,
	}, commitTerminal)
	// modelSlug is a user-selected string and runErr can embed provider
	// response text — CR/LF-strip both so neither can forge a log entry
	// (log-injection guard); %q on the slug keeps a hostile value visibly
	// quoted rather than blending into the line. reason is a fixed enum
	// the classifier returns, but it is DERIVED from runErr, so it gets the
	// same guard to keep the whole line provably clean.
	logging.From(ctx).Error("RunTurn stream failed", "reason", safe.LogSafe(string(reason)), "model", safe.LogSafe(modelSlug), "status", status, "err", safe.LogSafe(runErr.Error()))
	emitModelSelectionRequired(sink, reason, modelSlug, status, runErr)
	return spentTurnResult(usage, modelSlug, false), fmt.Errorf("%w: %w", ErrModelSelectionRequired, runErr)
}

// completedTurnResult finalizes a turn that ran to completion: it maps the
// accumulated transcript to history entries, appends the turn_summary, commits
// canonical history behind the terminal gate, emits turn.completed, and builds
// the TurnResult. Mirrors cancelledTurnResult for the completed path.
func (m *Manager) completedTurnResult(res agentcore.Result, userEntry HistoryEntry, senderEmail, modelSlug string, startedAt time.Time, carry *CarryForward, sink EventSink, commitTerminal func([]HistoryEntry, bool) error, onReplyStored func()) (*TurnResult, error) {
	newHistory := make([]HistoryEntry, 0, len(res.Entries)+2)
	newHistory = append(newHistory, userEntry)
	newHistory = append(newHistory, mapRunEntriesWithSender(res.Entries, resolveTurnSender(userEntry, senderEmail))...)

	finalText := res.FinalText
	usage := res.Usage
	summary := TurnSummaryContent{
		CostUSD:              usage.CostUSD,
		PromptTokens:         usage.PromptTokens,
		PromptTokensLastStep: usage.LastStepInputTokens,
		CompletionTokens:     usage.CompletionTokens,
		CachedTokens:         usage.CachedTokens,
		CacheCreationTokens:  usage.CacheCreationTokens,
		ReasoningTokens:      usage.ReasoningTokens,
		DurationMs:           int(time.Since(startedAt).Milliseconds()),
		Model:                modelSlug,
		SwappedToFallback:    res.SwappedToFallback,
		Compactions:          res.Compactions,
		TokenRate:            res.TokenRate,
		CarryForward:         carry,
	}
	newHistory = append(newHistory, mustEntry("assistant", "turn_summary", summary))

	// Terminal gate (#798): canonical history commits BEFORE turn.completed is
	// advertised. The user entry (newHistory[0]) was committed up-front and is
	// excluded. On failure the turn errors visibly — the SSE ledger and the
	// journal keep the evidence, and startup recovery does not re-project a
	// turn that ended alive (the driver records a terminal error state). The
	// turn's usage still returns with the error: it was billed.
	if commitTerminal != nil {
		if err := commitTerminal(newHistory[1:], false); err != nil {
			return spentTurnResult(usage, modelSlug, false), fmt.Errorf("%w: %w", ErrHistoryCommitFailed, err)
		}
	}
	if onReplyStored != nil {
		onReplyStored()
	}

	completed := map[string]any{
		"cost_usd":                usage.CostUSD,
		"prompt_tokens":           usage.PromptTokens,
		"prompt_tokens_last_step": usage.LastStepInputTokens,
		"completion_tokens":       usage.CompletionTokens,
		"cached_tokens":           usage.CachedTokens,
		"cache_creation_tokens":   usage.CacheCreationTokens,
		"reasoning_tokens":        usage.ReasoningTokens,
		"duration_ms":             summary.DurationMs,
		"model":                   modelSlug,
	}
	if carry != nil {
		// The reply says so where it happened (docs/PATROL-COST-CONTROLS.md).
		completed["carry_forward"] = true
	}
	sink.Emit("turn.completed", completed)

	return &TurnResult{
		FinalText:           finalText,
		NewHistory:          newHistory,
		PromptTokens:        usage.PromptTokens,
		CompletionTokens:    usage.CompletionTokens,
		CachedTokens:        usage.CachedTokens,
		CacheCreationTokens: usage.CacheCreationTokens,
		ReasoningTokens:     usage.ReasoningTokens,
		CostUSD:             usage.CostUSD,
		Model:               modelSlug,
	}, nil
}

// mapRunEntries converts the agentcore run transcript into agent.HistoryEntry
// records for persistence + replay. Mirrors the entry shapes session.go's
// RunTurn produced (reasoning / tool_call / tool_result / assistant text).
func mapRunEntries(entries []agentcore.RunEntry) []HistoryEntry {
	return mapRunEntriesWithSender(entries, "")
}

func mapRunEntriesWithSender(entries []agentcore.RunEntry, senderEmail string) []HistoryEntry {
	out := make([]HistoryEntry, 0, len(entries))
	for _, e := range entries {
		switch e.Type {
		case "reasoning":
			out = append(out, mustEntry("assistant", "reasoning", ReasoningContent{Text: e.Text}))
		case "text":
			out = append(out, mustEntry("assistant", "text", TextContent{Text: e.Text}))
		case "user_text":
			// A steered mid-turn user message (#785): persisted in stream order
			// like every other entry, exactly once (the sink dedupes by SteerID).
			steered := mustEntry("user", "text", TextContent{Text: e.Text, Steered: true, SenderEmail: senderEmail})
			steered.InjectedContext = e.Injected
			out = append(out, steered)
		case "tool_call":
			out = append(out, mustEntry("assistant", entryTypeToolCall, ToolCallContent{
				ID: e.ToolCallID, Name: e.ToolName, Input: e.ToolInput,
			}))
		case "tool_result":
			out = append(out, mustEntry("tool", "tool_result", ToolResultContent{
				ID: e.ToolCallID, Name: e.ToolName, Text: e.Text, IsErr: e.IsErr, Card: e.Card, NotRun: e.NotRun,
			}))
		}
	}
	return out
}

// CreditsExhaustedMessage is the friendly user-facing notice shown when the
// configured provider API key or account runs out of included credits or hits
// its spend limit.
const CreditsExhaustedMessage = "You're out of included credits. Top up your API key, or contact licensing@elcanotek.com to add more credits and keep going."

// ToolUseUnsupportedMessage is the card shown when the chat's model cannot use
// tools. A chat can still be pinned to one: from before the picker hid them, by
// a typed slug, or through an operator's pin.
const ToolUseUnsupportedMessage = "The selected model can't use tools, and every chat here needs them. Pick a different model to continue."

// emitModelSelectionRequired tells the frontend to reopen its model picker
// because the current model can't complete the turn. Mirrors chat's helper of
// the same name; the HTTP layer detects ErrModelSelectionRequired and suppresses
// its own generic turn.error so only this structured event is sent.
func emitModelSelectionRequired(sink EventSink, reason agentcore.StreamErrorReason, failedModel string, status int, streamErr error) {
	if sink == nil {
		return
	}
	raw := ""
	if streamErr != nil {
		raw = streamErr.Error()
	}
	failure := turnFailureFor(reason, failedModel, status, streamErr)
	if failure.Reason == string(agentcore.ReasonCreditsExhausted) || agentcore.IsToolUseUnsupportedError(streamErr) {
		raw = "" // the message already says all of it
	}
	sink.Emit("turn.model_required", map[string]any{
		"reason":       failure.Reason,
		"failed_model": failure.FailedModel,
		"status_code":  failure.StatusCode,
		"message":      failure.Message,
		"raw":          truncate(raw, 1000),
	})
}

// turnFailureFor resolves the turn.model_required card: the same value is
// emitted live and persisted on the failed turn's turn_summary, so a reload
// shows what the live stream showed.
func turnFailureFor(reason agentcore.StreamErrorReason, failedModel string, status int, streamErr error) TurnFailure {
	// One resolved status for the payload AND the message. An event whose
	// message says "rate limiting" while its structured status_code says "no
	// provider error" is worse than either alone: it corrupts telemetry and any
	// client branching on the field (#1585). The classifier now recovers the
	// status a watchdog expiry hid (#1590), so a caller that resolved it
	// through ClassifyStreamErrorReason already has it; this stays for a caller
	// that resolved status some other way, and costs one comparison.
	if status == 0 {
		if providerStatus, ok := agentcore.FirstChunkTimeoutAfterProviderError(streamErr); ok && providerStatus > 0 {
			status = providerStatus
		}
	}
	if reason == agentcore.ReasonCreditsExhausted || status == http.StatusPaymentRequired || agentcore.IsCreditsExhaustedError(streamErr) {
		reason = agentcore.ReasonCreditsExhausted
	}
	return TurnFailure{
		Reason:      string(reason),
		FailedModel: failedModel,
		StatusCode:  status,
		Message:     humanMessageForReason(reason, status, streamErr),
	}
}

// humanMessageForReason is the one sentence the card shows. streamErr lets the
// retry-exhausted case tell a provider that FAILED apart from one that never
// started answering: the first-chunk watchdog (#1585) fires on a healthy
// reasoning model whose hidden thinking outlasts the deadline, and calling that
// "failing repeatedly" sent users away from a model that was fine.
//
// streamErr is the LAST attempt's error, not a history, so the wording says
// what that attempt hit and counts nothing: a reset followed by one expiry,
// or an expiry followed by a reset, must not be reported as two timeouts.
func humanMessageForReason(reason agentcore.StreamErrorReason, status int, streamErr error) string {
	if agentcore.IsToolUseUnsupportedError(streamErr) {
		return ToolUseUnsupportedMessage
	}
	switch reason {
	case agentcore.ReasonCreditsExhausted:
		return CreditsExhaustedMessage
	case agentcore.ReasonContextTooLarge:
		return "This conversation exceeds the selected model's context window. Pick a model with a larger window or start a new chat."
	case agentcore.ReasonRetryExhausted:
		// A watchdog expiry that FOLLOWED provider errors is the provider's
		// failure, not a silent model: the inner retry backoff simply outlasted
		// the deadline. Report what the provider actually said (#1585).
		if providerStatus, afterProviderErr := agentcore.FirstChunkTimeoutAfterProviderError(streamErr); afterProviderErr {
			if providerStatus == http.StatusPaymentRequired || status == http.StatusPaymentRequired {
				return CreditsExhaustedMessage
			}
			if providerStatus == 429 || status == 429 {
				return "The selected model is rate-limiting this request. Retrying did not help — pick a different model to continue."
			}
			return "The selected model's provider is failing repeatedly. Pick a different model to continue."
		}
		if status == http.StatusPaymentRequired || agentcore.IsCreditsExhaustedError(streamErr) {
			return CreditsExhaustedMessage
		}
		if status == 429 {
			return "The selected model is rate-limiting this request. Retrying did not help — pick a different model to continue."
		}
		if errors.Is(streamErr, agentcore.ErrFirstChunkTimeout) {
			return "The selected model did not start responding within the time allowed. Retrying did not help — retry again, or pick a different model to continue."
		}
		return "The selected model's provider is failing repeatedly. Pick a different model to continue."
	default:
		if status == http.StatusPaymentRequired || agentcore.IsCreditsExhaustedError(streamErr) {
			return CreditsExhaustedMessage
		}
		if status > 0 {
			return fmt.Sprintf("The selected model returned an error (HTTP %d). Pick a different model to continue.", status)
		}
		return "The selected model could not complete this turn. Pick a different model to continue."
	}
}

// ErrModelSelectionRequired is the sentinel RunTurn returns when the chosen
// model failed in a way the user can fix by picking a different model. The HTTP
// layer detects it with errors.Is and does NOT emit a generic turn.error
// (turn.model_required was already emitted). Mirrors chat's sentinel.
var ErrModelSelectionRequired = fmt.Errorf("model selection required")

// TurnRefusalError is a RunTurn failure whose text is written for the person
// who sent the message: a model lockdown does not allow, one the workspace
// has no provider route for (the text says how to pick another), or a
// Lockdown chat on a server with no sandbox image configured. Its text names
// only the model or the configuration, and the fix. The chat API shows it as is; any other turn failure
// is answered with a fixed message.
type TurnRefusalError struct{ Err error }

func (e *TurnRefusalError) Error() string { return e.Err.Error() }
func (e *TurnRefusalError) Unwrap() error { return e.Err }

// ErrHistoryCommitFailed marks a turn that failed because its canonical
// history could not be durably committed (#798) — before the first provider
// call (user commit) or at terminal projection. The turn surfaces a visible
// error; it never advertises success for work that would vanish on reload.
var ErrHistoryCommitFailed = fmt.Errorf("conversation history could not be saved")

// interactiveAdmitWait bounds how long an interactive turn waits for a free
// concurrency slot before giving up. Short, because a human is watching: it
// smooths a momentary spike (a slot usually frees in well under this) but on a
// genuinely saturated box yields a fast, honest "at capacity" instead of a hung
// turn. A var (not const) so tests can shorten it.
var interactiveAdmitWait = 5 * time.Second

const mcpScopeCloseTimeout = 5 * time.Second

// ErrAtCapacity is the sentinel RunTurn returns when the box is at its concurrency
// cap and no interactive slot freed within interactiveAdmitWait. The HTTP layer
// surfaces its message as a turn.error so the user sees a clean "try again in a
// moment" rather than a hung spinner. The user-facing text is the error itself.
var ErrAtCapacity = fmt.Errorf("the workspace is at capacity right now — please resend your message in a moment")

// persistentMaxSessions resolves the persistent-session cap for the podman
// backend. An operator's own FLEET_PYTHON_REPL_MAX (set) is returned unchanged.
// The default is lowered to the number of containers whose memory limits fit in
// two thirds of host RAM — the threshold warnPersistentMemoryBudget warns at —
// and never below 1: persistent containers live for hours (the idle TTL), so a
// default sized for a large box would OOM a small one. With no usable limit or
// host RAM figure there is nothing to budget against and def stands.
func persistentMaxSessions(def int, set bool, memoryLimit string, hostRAM uint64) int {
	if set || hostRAM == 0 {
		return def
	}
	perSession, err := sandbox.ParseMemoryLimitBytes(memoryLimit)
	if err != nil || perSession == 0 {
		return def
	}
	fit := hostRAM / 3 * 2 / perSession
	if fit >= uint64(max(def, 1)) {
		return def
	}
	return max(int(fit), 1) //nolint:gosec // G115: fit < def, an int
}

// warnPersistentMemoryBudget flags a persistent-REPL configuration whose worst
// case oversubscribes host RAM.
//
// The ceiling is arithmetic, not a guess: PersistentMaxSessions conversations
// may each hold a container capped at MemoryLimit, so the pool's worst case is
// their product: 64 x 512 MiB = 32 GiB before the fleet process, Postgres, or
// the warm pool have taken a byte. On a smaller box that is an OOM waiting for a
// busy afternoon. persistentMaxSessions keeps the DEFAULT under the threshold,
// so this fires for an operator's own FLEET_PYTHON_REPL_MAX (or a single
// container limit larger than the box can hold).
//
// Advisory only. It never clamps the operator's configuration — a box may
// legitimately be sized for it, and containers rarely reach their cap — it just
// makes the number visible at boot instead of at 3am.
func warnPersistentMemoryBudget(maxSessions int, memoryLimit string) {
	if maxSessions <= 0 || memoryLimit == "" {
		return
	}
	perSession, err := sandbox.ParseMemoryLimitBytes(memoryLimit)
	if err != nil || perSession <= 0 {
		return // unparseable limits are podman's problem to report, not ours
	}
	worstCase := uint64(maxSessions) * perSession
	total, err := hostMemoryBytes()
	if err != nil || total == 0 {
		return // no /proc/meminfo (non-Linux, restricted container): stay quiet
	}
	// Two thirds: the fleet process, Postgres, the warm sandbox pool and the OS
	// all need headroom, so "the persistent pool alone could claim most of RAM"
	// is already the warning-worthy case — waiting for it to exceed 100% would
	// warn only after the box was certain to OOM.
	if worstCase*3 <= total*2 {
		return
	}
	slog.Warn("⚠ sandbox: persistent REPL worst case exceeds host RAM — lower FLEET_PYTHON_REPL_MAX or FLEET_SANDBOX_MEMORY, or expect OOM kills under load", "max_sessions", maxSessions, "memory_limit", memoryLimit, "worst_case_gib", fmt.Sprintf("%.1f", float64(worstCase)/(1<<30)), "host_ram_gib", fmt.Sprintf("%.1f", float64(total)/(1<<30)))
}

// hostMemoryBytes reads MemTotal from /proc/meminfo. Returns an error on any
// platform or sandbox where that is unavailable; callers treat that as "do not
// warn" rather than as a fault.
func hostMemoryBytes() (uint64, error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 1 {
			return 0, fmt.Errorf("malformed MemTotal line")
		}
		kb, perr := strconv.ParseUint(fields[0], 10, 64)
		if perr != nil {
			return 0, perr
		}
		return kb * 1024, nil
	}
	return 0, fmt.Errorf("MemTotal not found in /proc/meminfo")
}

// emailAttachmentSnapshotter binds tools.SnapshotEmailAttachments to one
// conversation, staging the copies under the host-side outbound attachment
// directory (tools.OutboundAttachmentStagingDir).
func emailAttachmentSnapshotter(conversationID, emailAttachmentDir string) func(map[string]any) (func(), error) {
	staging := tools.OutboundAttachmentStagingDir(emailAttachmentDir)
	return func(args map[string]any) (func(), error) {
		if err := tools.MaterializeContentFileMap(conversationID, args); err != nil {
			return func() {}, err
		}
		return tools.SnapshotEmailAttachments(conversationID, args, staging)
	}
}

// WarmPoolSize is the warm-pool depth the sandbox pool is built with for cfg
// (resolveWarmSize). Exported so the configuration registry's inherited
// default for FLEET_SANDBOX_WARM_SIZE is checked against it.
func WarmPoolSize(cfg *config.Config) int { return resolveWarmSize(cfg) }
