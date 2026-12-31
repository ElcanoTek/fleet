package agentcore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/observability"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// MCP tool wrapping + the ONE buildFantasyTools skeleton both modes feed
// (merged from chat + cutlass fantasy.go).
//
// The Gate-1 opt-in (skip unless the Optional key governing the server is in
// optIn — see the keying rule below) is chat's gate and is byte-identical for
// both modes per the migration ledger: the scheduled producer derives optIn
// from its task's MCPSelection server names, the interactive producer from the
// conversation's opt-in list. Accounts do NOT affect which tools register (that
// is §6.3 wiring); they affect which subprocess/env backs the server — but they
// DO change the name the server registers under, which is why Gate-1 resolves
// its key through longestServerKey instead of an exact map lookup (#1272).
//
// Tool-level enforcement is routed through the Policy seam (BeforeToolCall /
// RecordToolResult) rather than a hardcoded orchestrationState method chain, so
// the interactive bundle (approvals/ceilings) and the scheduled bundle
// (audit gating) plug into the SAME wrapper. cutlass's additive mcpTool.Run
// behaviours — isError→error mapping, per-tool call timeout, parallel-safe
// marking, fast.io response trimming — are preserved.

// maxToolsPerRequest is OpenAI's hard ceiling on the tools array per request.
const maxToolsPerRequest = 128

// toolCallTimeout bounds a single MCP tool call so a hung stdio server can't
// block the agent loop. Var, not const: tests shrink it to prove post-call
// governance survives an expired callCtx.
var toolCallTimeout = 5 * time.Minute

// Server-side deal_ids batches (the bundle servers' *_merge_deal_* family)
// process records sequentially, each a GET -> merge -> PUT -> re-GET round
// trip (~7-10 s on OpenX with a 4k-value list). A flat toolCallTimeout killed a
// 59-deal batch on the Tunnl ELC07362 run (2026-09-30): the server was
// restarted mid-batch and the agent re-ran the remainder in chunks. A batch
// call gets a per-record budget for each targeted record, never less than
// toolCallTimeout and never more than maxBatchToolCallTimeout (ported from
// cutlass toolCallTimeoutForServer, cutlass#1067). The per-record budget is
// batchToolCallTimeoutPerDeal unless the bundle declares the server's own pace
// (mcp_servers[].batch_seconds_per_deal, e.g. a rate-limited upstream): which
// connector is slow is bundle data, not engine knowledge.
const (
	batchToolCallTimeoutPerDeal = 20 * time.Second
	maxBatchToolCallTimeout     = 30 * time.Minute
)

// toolCallTimeoutFor returns the per-call budget for an MCP call on the
// registered server serverName: toolCallTimeout, scaled up for a call whose
// input carries a non-empty deal_ids array so a long but healthy sequential
// batch is not killed mid-run. The per-record pace is the server's
// bundle-declared batch_seconds_per_deal (batchPerDealFor).
func toolCallTimeoutFor(serverName, rawInput string) time.Duration {
	t, ok := batchCallBudget(serverName, rawInput)
	if !ok {
		return toolCallTimeout
	}
	return min(max(t, toolCallTimeout), maxBatchToolCallTimeout)
}

// batchCallBudget is the one deal_ids scaling rule both call paths share: the
// number of records a call's input lists in deal_ids times the server's
// per-record pace (batchPerDealFor), unfloored and uncapped. ok is false when
// the input carries no non-empty deal_ids array; each caller then keeps its
// own default.
func batchCallBudget(serverName, rawInput string) (time.Duration, bool) {
	ids, ok := batchDealIDs(rawInput)
	if !ok {
		return 0, false
	}
	return time.Duration(len(ids)) * batchPerDealFor(serverName), true
}

// DefaultApprovedCallBudget is the budget of an approved chat card's MCP call
// on a server that declares no approved_call_timeout_seconds. It is the flat
// 60 s the approval path has always used, sized for an email send that
// usually returns in under a second.
const DefaultApprovedCallBudget = 60 * time.Second

// ApprovedCallBudget returns the budget for ONE MCP call a person approved on
// a chat approval card, on the REGISTERED server serverName with the card's
// frozen input rawInput, and whether the server opted in by declaring
// approved_call_timeout_seconds in the bundle.
//
// A server that did not opt in gets DefaultApprovedCallBudget whatever its
// input says, exactly as before the budget existed: a deal_ids input does not
// scale it. A server that opted in gets its declared budget, raised to the
// deal_ids scaling (batchCallBudget, the same rule and per-record pace the
// agent loop uses) when the input lists records, and never more than the
// 30-minute ceiling on any one MCP call. A named-account variant resolves to
// its base server's declaration through the one server-name keying rule.
func ApprovedCallBudget(serverName, rawInput string) (time.Duration, bool) {
	base, declared := approvedCallTimeoutFor(serverName)
	if !declared {
		return DefaultApprovedCallBudget, false
	}
	if scaled, ok := batchCallBudget(serverName, rawInput); ok {
		base = max(base, scaled)
	}
	return min(base, maxBatchToolCallTimeout), true
}

// ── THE ONE SERVER-NAME KEYING RULE (#1272) ──────────────────────────────────
//
// Every server-keyed MCP gate faces the same gap: the gate map is keyed by
// MANIFEST (spec) server name, while the catalog the loop walks — and the
// system prompt's roster of tool names — carries the REGISTERED name, which for
// a named-account seat is "<server>_<account>" (resolveMCPVariant). One rule
// closes that gap for every layer:
//
//	A key K governs a name N iff N == K, or N begins with K+"_".
//	When several keys qualify, the LONGEST one wins.
//
// Longest-wins is what makes the answer deterministic over a Go map range (two
// equal-length prefixes of one name at the same offset are the same string) —
// the property docs/PROMPT-CACHE-CONTRACT.md rests on, because the
// system-prompt roster applies this same rule and a coin-flip winner would
// silently bust the cacheable prefix (#1125). It also attributes a variant
// seat's tools to the variant's OWN key when the bundle declares one, and falls
// back to its base server's key when it does not — which for the Optional set
// means fail-closed: an Optional base gates its variant seats too.
//
// Callers, all of which MUST route through here rather than an exact lookup:
// mcpAllowlist.toolsFor (Gate-2 — except under a narrowed roster, whose
// exhaustive allowlist is looked up exactly, see gateEntry), OptionalServerFor
// (Gate-1), and — via OptionalServerForToolName — internal/agent's
// system-prompt roster filter. (The per-task credential allowlist's
// registered-name projection, permittedRegisteredNames, and the persona
// filter's mcp:<server>/* prefix are the same treatment over their own
// shapes.)
//
// wholeName admits the "N == K" branch. It is true for a REGISTERED server
// name, which can legitimately BE a declared server; it is false for a
// `mcp_`-stripped roster name, whose trailing `_<tool>` segment means a
// whole-name hit would be a server+tool coincidence and not the server (the
// roster name `mcp_jira_search` comes from server "jira" tool "search", and
// must not resolve to a server literally named "jira_search" — that server's
// own roster names all carry a further `_<tool>` segment). governs, when
// non-nil, filters out keys whose value does not participate (the Optional set
// stores `false` for a declared-but-not-Optional server).
func longestServerKey[V any](name string, keyed map[string]V, wholeName bool, governs func(V) bool) (string, bool) {
	best, found := "", false
	for key, val := range keyed {
		if governs != nil && !governs(val) {
			continue
		}
		if wholeName && key == name {
			return key, true
		}
		if (!found || len(key) > len(best)) && strings.HasPrefix(name, key+"_") {
			best, found = key, true
		}
	}
	return best, found
}

// mcpAllowlist maps server name → allowed tool names. Empty/missing = allow all.
type mcpAllowlist map[string][]string

// toolsFor returns the allowlist entry governing a REGISTERED server name,
// resolved by the one keying rule above: an exact manifest key wins, and a
// named-account seat "<server>_<account>" otherwise falls back to the longest
// manifest key it extends across an underscore. nil = no entry (allow all).
func (al mcpAllowlist) toolsFor(registered string) []string {
	if key, ok := longestServerKey(registered, al, true, nil); ok {
		return al[key]
	}
	return nil
}

// gateEntry is the Gate-2 lookup for a REGISTERED server name. An ordinary
// allowlist resolves through the keying rule (toolsFor). An EXHAUSTIVE one (a
// narrowed roster, #1603) is looked up EXACTLY: the driver keys it by every
// registered name it derived it for, so a name without its own entry — a
// `<server>_<account>` seat loaded mid-run with mcp_load_servers(client=…), or
// an independent server whose name merely extends a narrowed one (pages_archive
// → pages) — is a server the narrowing never saw, and it must register
// nothing rather than inherit another server's narrowed list.
func (al mcpAllowlist) gateEntry(registered string, exhaustive bool) []string {
	if exhaustive {
		return al[registered]
	}
	return al.toolsFor(registered)
}

// AllowlistToolsFor is the driver-visible form of the ordinary Gate-2 lookup:
// the allowlist entry governing a REGISTERED server name under the one keying
// rule (nil = no entry). Exported so a driver deriving a narrower allowlist
// from the manifest's (the #1603 required_tools_only roster) resolves the
// manifest's entries exactly as Gate-2 does rather than inventing a second
// rule. The narrowed allowlist itself is exhaustive and exact (gateEntry).
func AllowlistToolsFor(allow MCPAllowlist, registered string) []string {
	return allow.toolsFor(registered)
}

// mcpOptionalSet reports whether a server is Optional (participates only when
// opted in for the run).
type mcpOptionalSet map[string]bool

// optionalTrue is the mcpOptionalSet participation filter for longestServerKey:
// a key mapped to false is declared but not Optional, so it governs nothing.
func optionalTrue(optional bool) bool { return optional }

// OptionalServerFor returns the Optional key whose per-run opt-in toggle
// governs a REGISTERED server name, or "" when no Optional key governs it. It
// is the one keying rule above applied to the Gate-1 set: a variant seat is
// governed by its own key when the bundle declares one, and by its BASE
// server's key when it does not — so `jira_prod` (registered from
// {server: jira, account: prod}) is opt-in gated whenever `jira` is Optional,
// instead of slipping past an exact map lookup and registering unconditionally
// while the system prompt hid it (#1272). Exported so a driver cannot invent a
// second rule.
func OptionalServerFor(registered string, optional mcpOptionalSet) string {
	key, _ := longestServerKey(registered, optional, true, optionalTrue)
	return key
}

// MCPAllowlist / MCPOptionalSet are the exported aliases the DRIVERS use to
// build a RunConfig (the underlying map types are otherwise unexported).
type (
	// MCPAllowlist maps server name → allowed tool names (Gate-2). Empty = all.
	MCPAllowlist = mcpAllowlist
	// MCPOptionalSet reports which servers are Optional (Gate-1 opt-in).
	MCPOptionalSet = mcpOptionalSet
)

// OptionalServerForToolName resolves the Optional key governing a prefixed
// `mcp_<server>_<tool>` roster name — the system-prompt roster's view of the
// same decision Gate-1 makes over the registered server name, so what the model
// SEES and what actually REGISTERS cannot disagree for a variant seat (#1272).
// The `mcp_` prefix is stripped and the remainder resolved by the shared rule
// with the whole-name branch disabled (see longestServerKey).
func OptionalServerForToolName(toolName string, optional MCPOptionalSet) string {
	rest, ok := strings.CutPrefix(toolName, "mcp_")
	if !ok {
		return ""
	}
	key, _ := longestServerKey(rest, optional, false, optionalTrue)
	return key
}

// toolBuildConfig parameterizes the divergences between the two modes' tool sets.
type toolBuildConfig struct {
	// includeConfirmAudit appends the scheduled-mode confirm_audit tool.
	includeConfirmAudit bool
	readWorkspaceFile   tools.WorkspaceFileReadFunc
	// prepareEmail is Deps.PrepareEmailAttachments, carried onto every mcpTool.
	prepareEmail func(args map[string]any) (func(), error)
	// requestMeta is Deps.MCPRequestMeta, carried onto every mcpTool.
	requestMeta map[string]any
	// loaderTools are extra always-registered tools (scheduled mcp_list/load).
	loaderTools []fantasy.AgentTool
	// personaName/personaPolicy/observer carry Gate-4 (#294) into the tool build
	// so the persona allowlist is applied to the deferrable MCP set BEFORE the
	// disclosure decision (#570) — the roster-level resolvePersonaTools pass in
	// run.go cannot see a tool that deferred behind the bridges. nil
	// personaPolicy = no narrowing. observer receives the persona_tool_blocked
	// audit events for tools suppressed here; nil-safe.
	personaName   string
	personaPolicy *PersonaToolPermissions
	observer      Observer
	// hiddenSuffixes is RunConfig.HiddenToolSuffixes (interactive_hidden.go):
	// MCP tools it selects are dropped here, before the disclosure decision,
	// and every built mcpTool carries it as its call gate. nil = none.
	hiddenSuffixes []string
	// panicAttribution is copied into the universal dispatch wrapper for every
	// advertised route and into deferred logical MCP tools before registration.
	panicAttribution panicAttribution
	// hooks is the per-run lifecycle-hook engine (#788), nil when no hooks are
	// configured. Set on native/loader/confirm_audit/direct+deferred MCP tools;
	// deliberately NOT on the disclosure bridge wrappers (the deferred tool
	// fires the hook under its real name, so a bridge-level hook would
	// double-fire a "*" matcher).
	hooks *hookEngine
	// journal is the durable turn journal seam (#798), nil when the driver has
	// none (scheduled runs). Same placement contract as hooks: on the real
	// tools, never the disclosure bridge wrappers, so one call journals once.
	journal TurnJournal
	// exclusiveAllowlist makes Gate-2 exhaustive and exact
	// (RunConfig.MCPRosterNarrowing, #1603): a server without its own
	// allowlist entry registers nothing instead of everything (gateEntry).
	exclusiveAllowlist bool
}

// toolRoster is what buildFantasyTools actually registered, in the terms the
// system prompt's live-registry section needs (live_registry.go):
// which MCP tools the model can call by name, or — above the disclosure
// threshold — how many are hidden behind tool_search/tool_describe/tool_call
// and for which connectors. It is derived from the SAME loop that builds the
// roster, so the prompt can never disagree with the tool list about what is
// callable (#1006: the section used to be written before the roster existed,
// and above the threshold it listed 159 names none of which resolved).
type toolRoster struct {
	registry *deferredToolRegistry
	// directMCP holds the model-facing `mcp_<server>_<tool>` names registered
	// directly, sorted. Empty when the MCP set was deferred.
	directMCP []string
	// deferredMCP is how many MCP tools sit behind the disclosure bridges
	// (0 when nothing was deferred).
	deferredMCP int
	// deferredByServer counts the deferred tools per registration (server)
	// name, so the section can name the connectors the bridges reach.
	deferredByServer map[string]int
	// toolsByServer counts the MCP tools this build registered per
	// registration (server) name, direct or deferred: what survived every
	// gate. The multi-account section reads it to tell an account that has
	// tools from one that does not (multi_account.go).
	toolsByServer map[string]int

	// mcp is every `mcp_<server>_<tool>` name this build registered, direct or
	// deferred — what the model can reach at all. A narrowed run's audit gate
	// reads it (recordNarrowedRoster).
	mcp []string

	// removed names the gate that kept each catalog tool out of this run
	// (#1744): gateOptIn, gateAllowlist, gateNarrowed, gatePersona,
	// gateSchema or gateInteractiveHidden. A model that calls one of these
	// names is told which gate removed it, instead of only "tool not found"
	// (out_of_roster.go).
	removed map[string]string
	// servers is every registration name in the catalog, before the gates:
	// the server names an out-of-roster mcp_* call is matched against.
	servers map[string]bool
	// parallel names the registered tools fantasy may run in parallel, after
	// every gate (toolOrder's safety check reads it).
	parallel map[string]bool
}

// The gates a tool can be removed by, as toolRoster.removed records them.
const (
	gateOptIn     = "opt_in"
	gateAllowlist = "allowlist"
	gateNarrowed  = "narrowed"
	gatePersona   = "persona"
	gateSchema    = "schema"
)

// noteRemoved records that gate kept name out of the roster. The first gate
// to remove a name wins, as it does in the build loop.
func (r *toolRoster) noteRemoved(name, gate string) {
	if r.removed == nil {
		r.removed = map[string]string{}
	}
	if _, seen := r.removed[name]; !seen {
		r.removed[name] = gate
	}
}

// buildFantasyTools combines native tools with discovered MCP tools into the
// single slice the fantasy agent wants, applying the Gate-1 opt-in and the
// per-server allowlist. Every tool is wrapped in a policy-guarded wrapper so
// cost/audit/repeat enforcement runs before each call.
//
// optionalServers may be nil/empty. optIn is the per-run enabled set (server
// names). policy is the seam both modes feed.
//
// It also returns the roster summary the run loop appends to the system prompt
// after the tools exist.
func buildFantasyTools(
	ctx context.Context,
	nativeTools []fantasy.AgentTool,
	mcpServerTools []mcp.ServerTool,
	broker MCPBroker,
	allow mcpAllowlist,
	policy Policy,
	optionalServers mcpOptionalSet,
	optIn map[string]bool,
	cfg toolBuildConfig,
) ([]fantasy.AgentTool, toolRoster, error) {
	var roster toolRoster
	// mcpServerTools is the tool CATALOG (discovery, as data); broker is the seam
	// each tool's CALL routes through (the in-process localMCPBroker by default, or
	// an injected out-of-process broker — issue #167). They are deliberately
	// separate: where a call runs is decoupled from where the catalog is read, so
	// the broker can own the client while the loop just advertises what it fetched.
	allTools := make([]fantasy.AgentTool, 0, len(nativeTools)+len(mcpServerTools)+len(cfg.loaderTools)+1)

	for _, t := range nativeTools {
		allTools = append(allTools, &policyGuardedTool{inner: t, policy: policy, hooks: cfg.hooks, journal: cfg.journal})
	}
	for _, t := range cfg.loaderTools {
		allTools = append(allTools, &policyGuardedTool{inner: t, policy: policy, hooks: cfg.hooks, journal: cfg.journal})
	}
	// The MCP tools that pass gates 1+2 — these are the DEFERRABLE set (#506):
	// registered directly when the roster fits, or hidden behind the disclosure
	// bridges when it would blow the ceiling.
	mcpTools := make([]fantasy.AgentTool, 0, len(mcpServerTools))
	mcpNames := make([]string, 0, len(mcpServerTools))
	mcpByServer := map[string]int{}
	mcpSkippedOptional := 0
	mcpSkippedAllowlist := 0
	mcpSkippedPersona := 0
	mcpSkippedSchema := 0
	mcpSkippedHidden := 0
	// hiddenNames are the tools interactive_hidden_tools removed, so the
	// tool_call bridge can say why such a name is not callable.
	var hiddenNames map[string]bool
	critical := map[string]bool{}
	// personaDenied are the tools Gate-4 removed, so tool_describe and
	// tool_call can say why (the same words as the out-of-roster answer)
	// instead of "no tool named": a tool both the persona and the hidden list
	// remove is reported under the persona gate everywhere.
	var personaDenied map[string]bool
	catalogBudget := &catalogSchemaBudget{}
	for _, st := range mcpServerTools {
		if roster.servers == nil {
			roster.servers = map[string]bool{}
		}
		roster.servers[st.ServerName] = true
		// Gate 1: Optional servers only pass if the run opted in. Byte-identical
		// between modes. The opt-in key is resolved through the ONE keying rule
		// (OptionalServerFor) rather than an exact lookup on the registered
		// name, so a named-account variant seat is gated by its own Optional key
		// when the bundle declares one and by its BASE server's key when it does
		// not. The exact lookup missed the second case entirely: the seat
		// registered (and was callable) while the system-prompt roster — which
		// has always resolved the base key by prefix — hid it from the model
		// (#1272).
		if optionalKey := OptionalServerFor(st.ServerName, optionalServers); optionalKey != "" && !optIn[optionalKey] {
			mcpSkippedOptional++
			roster.noteRemoved(mcpToolName(st), gateOptIn)
			continue
		}
		// Gate 2: per-server tool allowlist. An absent entry allows all, unless
		// the run narrowed its roster (exclusiveAllowlist, #1603): then the
		// allowlist is exhaustive and exact, and a server without its own entry
		// registers nothing.
		if list := allow.gateEntry(st.ServerName, cfg.exclusiveAllowlist); (len(list) > 0 || cfg.exclusiveAllowlist) && !slices.Contains(list, st.Tool.Name) {
			mcpSkippedAllowlist++
			gate := gateAllowlist
			if cfg.exclusiveAllowlist {
				gate = gateNarrowed
			}
			roster.noteRemoved(mcpToolName(st), gate)
			continue
		}
		// Gate 3 (per-task credential allowlist, #184) is enforced at the MCPBroker
		// seam (gateMCPBrokerWithAllowlist), not here — the broker is the single
		// seam every MCP call routes through, so the allowlist holds for every
		// caller. The tool is advertised; a denied call is refused at dispatch with
		// a governance message.
		mt := &mcpTool{
			serverName:        st.ServerName,
			catalogServer:     st.CatalogServer,
			tool:              st.Tool,
			remoteOverlay:     st.RemoteOverlay,
			broker:            broker,
			policy:            policy,
			hooks:             cfg.hooks,
			journal:           cfg.journal,
			readWorkspaceFile: cfg.readWorkspaceFile,
			prepareEmail:      cfg.prepareEmail,
			requestMeta:       cfg.requestMeta,
			hiddenSuffixes:    cfg.hiddenSuffixes,
		}
		// Gate 4 (persona tool allowlist, #294): applied HERE — to the logical
		// mcp_<server>_<tool> identity, before the disclosure decision below —
		// and not only over the registered roster (run.go), because above the
		// disclosure threshold (#506) these tools defer behind the bridge tools
		// and never appear in that roster, so a roster-only filter would
		// silently stop governing them (#570). Filtering before deferral keeps
		// a denied tool out of the deferred registry entirely: it is neither
		// registered directly nor discoverable/callable via
		// tool_search/tool_describe/tool_call — disclosure changes visibility,
		// not governance.
		if cfg.personaPolicy != nil && !cfg.personaPolicy.empty() {
			if suppressed, reason := personaBlocksTool(*cfg.personaPolicy, mt.Name()); suppressed {
				emitPersonaToolBlocked(cfg.observer, cfg.personaName, mt.Name(), reason)
				mcpSkippedPersona++
				roster.noteRemoved(mt.Name(), gatePersona)
				if personaDenied == nil {
					personaDenied = map[string]bool{}
				}
				personaDenied[mt.Name()] = true
				continue
			}
		}
		// Gate 5 (schema validity): a tool whose input schema is still not valid
		// JSON Schema draft 2020-12 after normalization is skipped, not sent.
		// Anthropic rejects the whole request for one invalid tool schema, so
		// advertising it would fail every turn of every conversation with this
		// connector on, for every tool (tool_schema.go). Applied before deferral
		// so direct and deferred rosters agree. Every finding, rewritten or
		// invalid, goes to the runtime record that `fleet mcp schema-issues`
		// and `fleet doctor` read; each new finding is logged once.
		issue, hasIssue := checkMCPToolSchemaWithBudget(mt, catalogBudget)
		noteToolSchemaIssue(ctx, st.ServerName, st.Tool.Name, issue, hasIssue)
		if hasIssue && issue.Status == ToolSchemaInvalid {
			emitToolSchemaInvalid(cfg.observer, mt.Name(), issue.Detail)
			mcpSkippedSchema++
			roster.noteRemoved(mt.Name(), gateSchema)
			continue
		}
		// Interactive-hidden tools (agent_policy.interactive_hidden_tools,
		// interactive_hidden.go): a chat turn
		// drops these HERE, before the disclosure decision, for the same
		// reason Gate-4 is applied here (#570): a tool that deferred behind
		// the bridges would otherwise stay discoverable via tool_search and
		// callable via tool_call. Scheduled runs pass no list.
		//
		// It is the LAST gate, after the persona policy and the schema check.
		// Those remove a tool in every mode; this one only in chat. A tool two
		// gates remove is reported under the first one (roster.removed,
		// out_of_roster.go), so the broader gate wins: "reserved for scheduled
		// runs" would be false for a tool the persona denies everywhere. Only a
		// tool every mode-wide gate kept lands in hiddenNames, which is what
		// tool_describe and tool_call explain with interactiveHiddenRefusal.
		if hiddenByList(mt.Name(), cfg.hiddenSuffixes) {
			mcpSkippedHidden++
			roster.noteRemoved(mt.Name(), gateInteractiveHidden)
			if hiddenNames == nil {
				hiddenNames = map[string]bool{}
			}
			hiddenNames[mt.Name()] = true
			continue
		}
		// Install the final model-visible boundary before the tool enters the
		// deferred registry. That makes direct and tool_call dispatch identical;
		// wrapping only the advertised bridge would leave the hidden tool itself
		// as a future bypass route.
		if st.Tool.Critical {
			critical[mt.Name()] = true
			if orch, ok := policyOrchestration(policy); ok && orch != nil {
				if orch.runCriticalTools == nil {
					orch.runCriticalTools = make(map[string]string)
				}
				orch.runCriticalTools[mt.Name()] = st.Tool.Name
			}
		}
		mcpTools = append(mcpTools, withModelOutputBoundary(mt))
		mcpNames = append(mcpNames, mt.Name())
		mcpByServer[st.ServerName]++
	}

	confirmAudit := []fantasy.AgentTool{}
	if cfg.includeConfirmAudit {
		confirmAudit = append(confirmAudit, &policyGuardedTool{inner: buildConfirmAuditPolicyTool(policy), policy: policy, hooks: cfg.hooks, journal: cfg.journal})
	}

	// Progressive tool disclosure (#506): core (already in allTools) + confirm
	// audit are never deferred. If registering every MCP tool directly would
	// exceed the disclosure threshold, hide them behind the three bridge tools
	// backed by a BM25 index instead — removing the hard 128-tool ceiling and
	// cutting per-turn schema tokens. Small catalogs are unchanged (deferral
	// only triggers above the threshold).
	threshold := disclosureThreshold()
	directTotal := len(allTools) + len(mcpTools) + len(confirmAudit)
	if directTotal > threshold && len(mcpTools) > 0 {
		// Deferred MCP calls execute inside the advertised tool_call bridge. Wrap
		// each LOGICAL tool here as well as wrapping the final bridge roster below,
		// so an MCP panic is attributed and accounted to mcp_<server>_<tool>, not
		// only to the disclosure plumbing. containToolRoster is idempotent.
		reg := newDeferredToolRegistry(containToolRoster(mcpTools, cfg.panicAttribution, policy))
		reg.hidden = hiddenNames
		reg.critical = critical
		reg.removed = roster.removed
		roster.registry = reg
		reg.personaDenied = personaDenied
		reg.personaName = cfg.personaName
		bridges := reg.bridgeTools()
		for _, b := range bridges {
			guarded := &policyGuardedTool{inner: b, policy: policy}
			if _, isCallBridge := b.(*deferredToolCall); isCallBridge {
				// The call bridge returns either a Fleet-generated correction or the
				// verbatim response of a logical MCP tool that already crossed its
				// redaction/PII/guardrail boundary. Screening that response again is
				// not merely redundant: if the screen itself panicked, it would turn
				// one logical incident into a second bridge incident and replace the
				// original reference. The structural type assertion cannot be forged
				// by tool response metadata.
				guarded.outputAlreadyGoverned = true
			}
			allTools = append(allTools, guarded)
		}
		allTools = append(allTools, confirmAudit...)
		logging.From(ctx).Info("Fantasy tools registered; MCP tools DEFERRED behind tool_search/describe/call (#506)", "total", len(allTools), "native", len(nativeTools), "loader", len(cfg.loaderTools), "bridges", len(bridges), "mcp_deferred", len(mcpTools), "mcp_skipped_optional", mcpSkippedOptional, "mcp_skipped_allowlist", mcpSkippedAllowlist, "mcp_skipped_persona", mcpSkippedPersona, "mcp_skipped_schema", mcpSkippedSchema, "mcp_skipped_hidden", mcpSkippedHidden)
		if len(allTools) > maxToolsPerRequest {
			return nil, toolRoster{}, fmt.Errorf("registered %d core+bridge tools, exceeds the %d-tool ceiling even after deferral", len(allTools), maxToolsPerRequest)
		}
		roster.deferredMCP = len(mcpTools)
		roster.deferredByServer = mcpByServer
		roster.toolsByServer = mcpByServer
		roster.mcp = mcpNames
		// The model-output boundary sits inside the universal panic boundary: a
		// panic in a tool, policy hook, output screen, artifact stager, or bridge
		// dispatch becomes one paired in-band result, while every ordinary result
		// crosses the hard byte cap before Fantasy can retain it.
		wrapped := containToolRoster(BoundModelOutputTools(allTools), cfg.panicAttribution, policy)
		reg.native = make(map[string]fantasy.AgentTool)
		for _, t := range wrapped {
			name := t.Info().Name
			if name == toolNameToolCall {
				continue
			}
			if !PersonaPermitsTool(cfg.personaPolicy, name) {
				if reg.personaDenied == nil {
					reg.personaDenied = map[string]bool{}
				}
				reg.personaDenied[name] = true
				continue
			}
			reg.native[name] = t
		}
		return wrapped, roster, nil
	}

	allTools = append(allTools, mcpTools...)
	allTools = append(allTools, confirmAudit...)

	logging.From(ctx).Info("Fantasy tools registered", "total", len(allTools), "native", len(nativeTools), "loader", len(cfg.loaderTools), "mcp", len(mcpTools), "mcp_skipped_optional", mcpSkippedOptional, "mcp_skipped_allowlist", mcpSkippedAllowlist, "mcp_skipped_persona", mcpSkippedPersona, "mcp_skipped_schema", mcpSkippedSchema, "mcp_skipped_hidden", mcpSkippedHidden)

	if len(allTools) > maxToolsPerRequest {
		return nil, toolRoster{}, fmt.Errorf("registered %d tools, exceeds the %d-tool ceiling", len(allTools), maxToolsPerRequest)
	}
	sort.Strings(mcpNames)
	roster.directMCP = mcpNames
	roster.mcp = mcpNames
	roster.toolsByServer = mcpByServer
	return containToolRoster(BoundModelOutputTools(allTools), cfg.panicAttribution, policy), roster, nil
}

// buildConfirmAuditPolicyTool returns the scheduled confirm_audit tool wired to
// the policy's underlying orchestration when available, else a no-op stub. The
// scheduled Policy bundle (P3) embeds an orchestrationState; policyOrchestration
// (the one Policy→orchestrationState walk, shared with the resilience layer's
// usage accounting, #1125) unwraps to it so the tool can mutate audit state.
func buildConfirmAuditPolicyTool(policy Policy) fantasy.AgentTool {
	if orch, ok := policyOrchestration(policy); ok {
		return buildConfirmAuditTool(orch)
	}
	// Fallback: a confirm_audit that always reports it isn't wired (keeps the
	// schema present so the model can still call it in test doubles).
	return fantasy.NewAgentTool(
		toolNameConfirmAudit,
		"Confirms that the self-audit protocol has been completed.",
		func(_ context.Context, _ confirmAuditInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse("Audit acknowledged."), nil
		},
	)
}

// policyGuardedTool wraps any tool with the Policy gate: BeforeToolCall may
// block (returns the message as the tool result without executing); on
// execution, RecordToolResult records the outcome.
type policyGuardedTool struct {
	inner                 fantasy.AgentTool
	policy                Policy
	outputAlreadyGoverned bool
	hooks                 *hookEngine // #788; nil = no hooks (nil-safe methods)
	journal               TurnJournal // #798; nil = no durable journal (scheduled runs)
}

func (g *policyGuardedTool) Info() fantasy.ToolInfo { return g.inner.Info() }
func (g *policyGuardedTool) ProviderOptions() fantasy.ProviderOptions {
	return g.inner.ProviderOptions()
}
func (g *policyGuardedTool) SetProviderOptions(opts fantasy.ProviderOptions) {
	g.inner.SetProviderOptions(opts)
}

// Run defers the shared gate→journal→execute→govern→bound→record sequence to
// runGovernedToolCall (tool_call_framing.go) and injects only the native
// execute step.
func (g *policyGuardedTool) Run(ctx context.Context, params fantasy.ToolCall) (fantasy.ToolResponse, error) {
	name := g.inner.Info().Name
	return runGovernedToolCall(ctx, toolCallFraming{
		name:    name,
		policy:  g.policy,
		hooks:   g.hooks,
		journal: g.journal,
		execute: func(ctx context.Context) toolCallOutcome { return g.call(ctx, name, params) },
	}, params)
}

// call runs the wrapped tool plus the native-specific output handling —
// everything between the shared gates and the shared epilogue.
func (g *policyGuardedTool) call(ctx context.Context, name string, params fantasy.ToolCall) toolCallOutcome {
	setToolPanicPhase(ctx, panicPhaseToolExecute)
	resp, err := g.inner.Run(ctx, params)
	if err != nil {
		// Fantasy persists a non-nil Go error as the model-visible tool result.
		// Evaluate it under the outer panic boundary, then govern it here so
		// the stream sink and provider replay receive the exact same bytes (the
		// policy records them without any post_tool_use fragment,
		// policyRecordText). The shared epilogue wraps cause after bounding, so
		// err and resp.Content stay byte-identical (boundedModelToolError).
		cause := err
		setToolPanicPhase(ctx, panicPhaseOutputRedact)
		errText := cause.Error()
		errText, _ = governToolOutput(ctx, name, errText)
		if errText == "" {
			errText = "Tool execution failed without an error message."
		}
		return toolCallOutcome{resp: fantasy.NewTextErrorResponse(errText), failed: true, cause: cause}
	}
	if resp.Content != "" && !g.outputAlreadyGoverned {
		var outputBlocked bool
		resp.Content, outputBlocked = governToolOutput(ctx, name, resp.Content)
		if outputBlocked {
			resp.IsError = true
		}
	}
	return toolCallOutcome{resp: resp, failed: resp.IsError}
}

// governToolOutput is the one text-governance choke point for native, loader,
// and direct MCP tools. It applies secret and optional PII screening plus the
// workspace guardrail. The separate model-output boundary then renders and caps
// the governed response before it can become model context, transcript/SSE data,
// or policy accounting. The caller's outer panicContainedTool attributes and
// contains a panic in any configurable pass. Redaction runs in-process; the
// guardrail's detector checks the text on settleContext (screenToolOutput), so
// a call that was running when its run ended is screened like any other.
func governToolOutput(ctx context.Context, toolName, text string) (string, bool) {
	if text == "" {
		return "", false
	}
	setToolPanicPhase(ctx, panicPhaseOutputRedact)
	text = toolRedactor().Redact(text)
	var piiBlocked bool
	text, piiBlocked = redactPII(ctx, toolName, text)
	setToolPanicPhase(ctx, panicPhaseOutputGuardrail)
	var guardrailBlocked bool
	text, guardrailBlocked = screenToolOutput(ctx, toolName, text)
	return text, piiBlocked || guardrailBlocked
}

// mcpTool wraps an MCP server tool as a fantasy.AgentTool (crush pattern).
// Named mcp_<server>_<tool> to avoid collisions across servers.
//
// The actual call runs through the MCPBroker seam (not a direct *mcp.Client),
// so where the connector credentials live is decoupled from where this loop runs
// (see MCPBroker). The per-call FRAMING — gates, journal, hook append, bounding,
// result recording — is the shared runGovernedToolCall (tool_call_framing.go);
// mcpTool injects only the arg parse, the timeout, and the isError→error
// mapping, while the broker owns the call itself (guard, transport, flatten,
// fast.io trim).
type mcpTool struct {
	readWorkspaceFile tools.WorkspaceFileReadFunc
	// prepareEmail is Deps.PrepareEmailAttachments (nil = none); call applies
	// it to email-tool arguments before the dispatch.
	prepareEmail func(args map[string]any) (func(), error)
	// requestMeta is Deps.MCPRequestMeta (nil = none): `_meta` entries every
	// call of this tool carries.
	requestMeta map[string]any
	serverName  string
	// catalogServer is the bundle catalog entry the server was bound from
	// (mcp.ServerTool.CatalogServer): "pages" for the named-account seat
	// registered as "pages_acct2". Empty means serverName.
	catalogServer   string
	tool            mcp.Tool
	broker          MCPBroker
	policy          Policy
	providerOptions fantasy.ProviderOptions
	hooks           *hookEngine // #788; fires under the real mcp_<server>_<tool> name (also on the deferred route)
	journal         TurnJournal // #798; nil = no durable journal (scheduled runs)
	// hiddenSuffixes is the run's RunConfig.HiddenToolSuffixes, the call
	// gate Run checks first (interactive_hidden.go). nil = none.
	hiddenSuffixes []string
	// remoteOverlay is true when this tool comes from a user's hosted remote
	// MCP overlay rather than the deployment's bundle catalog.
	remoteOverlay bool
}

// catalogName is the bundle catalog entry this tool's server was bound from.
func (m *mcpTool) catalogName() string {
	if m.catalogServer != "" {
		return m.catalogServer
	}
	return m.serverName
}

func (m *mcpTool) Name() string {
	return fmt.Sprintf("mcp_%s_%s", m.serverName, m.tool.Name)
}

// mcpToolName is the model-facing name a catalog tool registers under, for a
// gate that drops it before its mcpTool exists.
func mcpToolName(st mcp.ServerTool) string {
	return (&mcpTool{serverName: st.ServerName, tool: st.Tool}).Name()
}

func (m *mcpTool) Info() fantasy.ToolInfo {
	// Normalize the WHOLE schema before taking properties/required apart: a
	// draft-03 boolean `required` on a top-level property hoists into the
	// top-level list (tool_schema.go).
	return m.infoFromSchema(normalizeToolSchema(m.tool.InputSchema))
}

func (m *mcpTool) infoFromSchema(schema map[string]any) fantasy.ToolInfo {
	parameters := make(map[string]any)
	required := make([]string, 0)

	if input, ok := schema["properties"].(map[string]any); ok {
		parameters = input
	}
	if req, ok := schema["required"].([]any); ok {
		for _, v := range req {
			if s, ok := v.(string); ok {
				required = append(required, s)
			}
		}
	} else if reqStr, ok := schema["required"].([]string); ok {
		required = reqStr
	}

	m.advertiseFileReferences(parameters)
	return fantasy.ToolInfo{
		Name:        m.Name(),
		Description: m.tool.Description,
		Parameters:  parameters,
		Required:    required,
		Parallel:    isParallelSafeTool(m.Name()),
	}
}

// Run defers the shared gate→journal→execute→govern→bound→record sequence to
// runGovernedToolCall (tool_call_framing.go) and injects the two MCP-specific
// steps: the argument parse (validate) and the brokered call (execute).
func (m *mcpTool) Run(ctx context.Context, params fantasy.ToolCall) (fantasy.ToolResponse, error) {
	toolName := m.Name()
	// The interactive-hidden call gate (interactive_hidden.go): refused before
	// the policy gate, so a hidden critical tool never stages an approval
	// card, nothing is journaled and the broker is never called. The build
	// loop already keeps such a tool out of the run; this is what makes it
	// uncallable rather than only unlisted, whatever path reaches it.
	if hiddenByList(toolName, m.hiddenSuffixes) {
		return fantasy.NewTextErrorResponse(interactiveHiddenRefusal(toolName)), nil
	}
	var args map[string]any
	return runGovernedToolCall(ctx, toolCallFraming{
		name:    toolName,
		policy:  m.policy,
		hooks:   m.hooks,
		journal: m.journal,
		validate: func() (string, bool) {
			if m.prepareEmail != nil && HasEmailFileArguments(toolName) {
				if err := tools.ValidateRawEmailFileArgs(params.Input); err != nil {
					return fmt.Sprintf("invalid arguments: %v", err), false
				}
			}
			if err := json.Unmarshal([]byte(params.Input), &args); err != nil {
				return fmt.Sprintf("invalid arguments: %v", err), false
			}
			return "", true
		},
		execute: func(ctx context.Context) toolCallOutcome { return m.call(ctx, toolName, params, args) },
	}, params)
}

// prepareEmailArguments applies the run's PrepareEmailAttachments to an
// email tool's arguments (HasEmailFileArguments). The returned release is
// never nil.
func (m *mcpTool) prepareEmailArguments(toolName string, args map[string]any) (func(), error) {
	noop := func() {}
	if m.prepareEmail == nil || args == nil || !HasEmailFileArguments(toolName) {
		return noop, nil
	}
	cleanup, err := m.prepareEmail(args)
	if err != nil {
		return noop, fmt.Errorf("email not sent: %w", err)
	}
	if cleanup == nil {
		return noop, nil
	}
	return cleanup, nil
}

// call runs the brokered MCP call plus the MCP-specific output handling —
// everything between the shared gates and the shared epilogue. Every failure
// (transport error, isError=true, guardrail block) becomes an error RESPONSE
// with no Go error, so the model can see it and recover (see the divergence
// note in tool_call_framing.go).
func (m *mcpTool) call(ctx context.Context, toolName string, params fantasy.ToolCall, args map[string]any) toolCallOutcome {
	// The broker owns the call itself — the fast.io inline-upload guard, the
	// transport against the credentialed client, the content flatten, and the
	// fast.io response trim. mcpTool keeps only the per-call framing.
	// The budget starts once the call holds the server's mutex
	// (mcp.WithCallTimeout), so time spent queued behind another call on the
	// same server does not eat a long batch's budget. The outer deadline is
	// the backstop for brokers that never reach an mcp.Server (and for the
	// queue itself): the budget plus one default call's worth of waiting. It
	// also bounds resolving workspace-file references, which may queue for
	// the workspace-file budget (ADR-0088).
	timeout := toolCallTimeoutFor(m.serverName, params.Input)
	callCtx, cancel := context.WithTimeout(mcp.WithCallTimeout(ctx, timeout), timeout+toolCallTimeout)
	defer cancel()
	if len(m.requestMeta) > 0 {
		callCtx = mcp.WithRequestMeta(callCtx, m.requestMeta)
	}
	// Email attachment paths are checked and replaced with private copies
	// before the dispatch, whether or not the call went through a card.
	releaseAttachments, err := m.prepareEmailArguments(toolName, args)
	if err != nil {
		message, _ := governToolOutput(ctx, toolName, err.Error())
		return toolCallOutcome{resp: fantasy.NewTextErrorResponse(message), failed: true}
	}
	resolved, err := m.resolveFileReferences(callCtx, args)
	if err != nil {
		releaseAttachments()
		message, _ := governToolOutput(ctx, toolName, err.Error())
		return toolCallOutcome{resp: fantasy.NewTextErrorResponse(message), failed: true}
	}
	// The references' windows stay charged, and the attachment copies stay on
	// disk, until the dispatch has let go of args: when CallMCP returns (on
	// every path, panics included) AND, for an out-of-process call cancelled
	// mid-flight, when the broker child has answered (mcp.RetainArguments).
	// The hold runs both releases then.
	callCtx, hold := mcp.WithArgumentHold(callCtx, func() {
		resolved()
		releaseAttachments()
	})
	defer hold.Done()
	// Resolution may have queued for the workspace-file budget past the
	// call's deadline (or its cancellation). Never dispatch then: an
	// out-of-process call sends the request before it notices ctx, and the
	// tool may have side effects.
	if err := callCtx.Err(); err != nil {
		message, _ := governToolOutput(ctx, toolName, fmt.Sprintf("%s%v", mcpCallNotSentPrefix, err))
		return toolCallOutcome{resp: fantasy.NewTextErrorResponse(message), failed: true}
	}
	// Sentry breadcrumb (#193): a trail of every MCP call so a captured
	// exception's Sentry event shows the agent's tool history. Tool ARGS are
	// deliberately NOT attached (they may carry connector params); the
	// BeforeSend hook is the last-line scrubber, but breadcrumbs stay lean.
	// No-op when FLEET_SENTRY_DSN is unset.
	observability.AddBreadcrumb(callCtx, "mcp", "mcp call: "+toolName, nil)
	setToolPanicPhase(ctx, panicPhaseToolExecute)
	resultText, isErr, err := m.broker.CallMCP(callCtx, m.serverName, m.tool.Name, args)
	// Everything after the call runs on ctx, never callCtx: when CallMCP fails
	// on its own timeout, callCtx is expired by definition, and a dead context
	// would fail-close the guardrail (rewriting a timeout into a fake guardrail
	// block), skip post_tool_use hooks, and abort artifact staging inside
	// boundModelVisibleToolResponse. callCtx scopes the broker call only. The
	// same goes for ctx itself once the run ends while the call is in flight,
	// so each of those passes runs on settleContext (settle_context.go).
	if err != nil {
		setToolPanicPhase(ctx, panicPhaseOutputRedact)
		// Transport errors are untrusted connector output. Evaluate Error directly
		// while the universal MCP wrapper can recover; fmt's %v would swallow a
		// panicking Error method into a raw %!v(PANIC=...) diagnostic.
		errText := mcpCallErrorPrefix(toolName, mcpCallDeliveryOf(err)) + err.Error()
		errText, _ = governToolOutput(ctx, toolName, errText)
		return toolCallOutcome{resp: fantasy.NewTextErrorResponse(errText), failed: true}
	}
	// Bundled file/archive connectors (Fast.io, Explorer, Pages, Lens) return
	// short-lived bearer download URLs intended for download_url. Vault them
	// into opaque fleet-download:// handles before secret redaction and before
	// the response enters provider context, SSE streams, or logs, so sealed
	// scheduled runs and Lockdown chats can fetch brokered connector files
	// without opening arbitrary URL egress or trusting a user-mounted remote
	// overlay server sharing the same registration name. The connector is
	// identified by its catalog entry, so a named-account seat (pages_acct2)
	// is vaulted exactly like its default seat (F-242).
	if !isErr && !m.remoteOverlay {
		resultText = tools.ProtectConnectorDownloadURLs(ctx, m.catalogName(), m.tool.Name, resultText)
	}
	// Scrub/screen/cap MCP output before it is recorded, returned to the model,
	// or streamed/persisted downstream.
	var outputBlocked bool
	resultText, outputBlocked = governToolOutput(ctx, toolName, resultText)

	// Engine-authored date-window / empty-search reminders (#1026). Computed
	// after output governance so the reminder cannot be used to smuggle
	// connector bytes past the scrubber. They travel as the outcome's
	// modelNote: the shared framing joins them to the text before
	// post_tool_use and the model-output boundary, so they are capped like
	// every other result, while the policy records the server's own payload
	// — a reminder appended to {"status_code":400} would leave nothing for
	// the result classifiers to parse.
	var note string
	if !outputBlocked {
		note = dateWindowNotes(toolName, params.Input, resultText, runtimeNow())
	}

	// Map MCP isError to a fantasy error response so both the LLM and the log
	// know the call failed (per MCP 2025-06-18 spec, tool-level errors arrive as
	// a successful JSON-RPC response with isError=true). The fast.io guard above
	// also surfaces through this path (it returns isError=true with the hint text).
	if isErr || outputBlocked {
		if resultText == "" {
			resultText = fmt.Sprintf("MCP tool %s returned isError=true with no text content", toolName)
		}
		return toolCallOutcome{resp: fantasy.NewTextErrorResponse(resultText), failed: true, modelNote: note}
	}

	return toolCallOutcome{resp: fantasy.NewTextResponse(resultText), failed: false, modelNote: note}
}

// mcpCallNotSentPrefix heads the error of an MCP call refused before
// dispatch (its deadline or cancellation came first): nothing was sent.
const mcpCallNotSentPrefix = "MCP call not sent: "

// mcpCallDelivery is what a failed MCP call's error says about its request
// (mcp.RequestNotSent, mcp.RequestRefused).
type mcpCallDelivery int

const (
	mcpCallMaybeSent mcpCallDelivery = iota // may have reached the server and run
	mcpCallNotSent                          // never reached the server
	mcpCallRefused                          // the server received it and refused it (HTTP 4xx)
)

func mcpCallDeliveryOf(err error) mcpCallDelivery {
	switch {
	case mcp.RequestNotSent(err):
		return mcpCallNotSent
	case mcp.RequestRefused(err):
		return mcpCallRefused
	}
	return mcpCallMaybeSent
}

// mcpCallErrorPrefix heads the error of an MCP call the broker failed. A
// call whose request provably never reached its server, or that the server
// received and refused, says so in the prefix, ahead of the error text, so
// the model can tell a safe retry from one that might act twice, and so can
// the policy reading the result (callOutcomeUnknown): the words sit before
// the first colon, where nothing a server put in its error text can reach.
func mcpCallErrorPrefix(toolName string, d mcpCallDelivery) string {
	switch d {
	case mcpCallNotSent:
		return "Error calling " + toolName + " (not sent): "
	case mcpCallRefused:
		return "Error calling " + toolName + " (refused by the server): "
	case mcpCallMaybeSent:
	}
	return "Error calling " + toolName + ": "
}

func (m *mcpTool) ProviderOptions() fantasy.ProviderOptions     { return m.providerOptions }
func (m *mcpTool) SetProviderOptions(o fantasy.ProviderOptions) { m.providerOptions = o }

// noteRosterNarrowing writes the `[roster] <narrowing>: N mcp tools registered`
// breadcrumb for a run whose roster was narrowed (RunConfig.MCPRosterNarrowing,
// #1603); a no-op otherwise. N counts every MCP tool that survived the gates,
// registered directly or deferred behind the disclosure bridges.
func noteRosterNarrowing(logSession *LogSession, narrowing string, roster toolRoster) {
	if narrowing == "" {
		return
	}
	logSession.AddMessage(roleUser, fmt.Sprintf("[roster] %s: %d mcp tools registered",
		narrowing, len(roster.directMCP)+roster.deferredMCP), nil, nil)
}

// recordNarrowedRoster hands a narrowed run's registered MCP roster to its
// audit gate (#1603): confirm_audit then refuses a typed critical action naming
// a tool this run cannot call, which would otherwise be an approval no call
// could ever discharge. Called on the first build and on every mid-run MCP
// rebuild, so the gate always reads the live roster. A no-op without a
// narrowing, or for a policy with no orchestration (no confirm_audit).
func recordNarrowedRoster(policy Policy, narrowing string, roster toolRoster) {
	if narrowing == "" {
		return
	}
	if orch, ok := policyOrchestration(policy); ok {
		orch.setNarrowedMCPRoster(roster.mcp)
	}
}
