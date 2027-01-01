// Approvals: human-in-the-loop gate for high-risk tool calls.
//
// The agent never calls mcp_sendgrid_send_email directly. Orchestration
// intercepts the call, stages it in the approvals table, and emits a
// tool.approval_required SSE event during the live turn. The assistant
// message finishes with a summary of what it *would* send, and an inline
// card in the UI offers Send / Cancel buttons.
//
// When the user clicks Send, the UI POSTs here. The server calls the
// actual MCP tool (one-shot, outside the agent loop), writes the real
// tool result into both the approvals row and the conversation history,
// and returns it to the UI. No new agent turn runs — this is purely a
// resolution of a staged action.

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/cron"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/memtext"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
	"github.com/ElcanoTek/fleet/internal/webpush"
)

// approvalStager implements agent.ApprovalStager. It persists a pending
// approval and emits the tool.approval_required event on the live SSE sink
// so the frontend renders its approval card immediately.
type approvalStager struct {
	ctx            context.Context
	store          chatStore
	conversationID string
	userEmail      string
	// ownerEmail is the conversation's owner. In a Multiplayer chat the
	// turn's sender (userEmail) may be a participant, and store.Get filters
	// by owner, so a read of the conversation row itself goes by this. The
	// conversation was already authorized for the sender when the turn
	// started. Empty means the sender is the owner.
	ownerEmail string
	sink       agent.EventSink
	// mcpBroker / mcpCatalog are the credential seam staging uses to
	// pre-validate an email and to resolve mcp_<server>_<tool> identities. They
	// start as the manager's process-wide default-seat pair and are replaced by
	// the live turn scope through BindTurnMCPScope (#167 residual 2) — a
	// named-account turn registers its servers as "<server>_<account>", which
	// the default-seat catalog cannot resolve at all.
	mcpBroker  agentcore.MCPBroker
	mcpCatalog []mcp.ServerTool
	// mcpSeats maps a REGISTERED server name to the public {server, account}
	// selection behind it, so a staged card records the seat an approval must
	// reopen. Populated from the turn scope's own selection.
	mcpSeats map[string]store.ApprovalSeat
	// personaPolicy is the turn's persona tool policy (nil = no narrowing),
	// so a describer call never reaches a tool the persona does not offer.
	personaPolicy *agentcore.PersonaToolPermissions
	// dynamicRemoteServers names registered server identities mounted from the
	// user's dynamic remote MCP overlay (not declared in the bundle's
	// manifest.yaml mcp_servers).
	dynamicRemoteServers map[string]bool
	// mcpMu guards the five fields above: BindTurnMCPScope runs on the turn
	// goroutine before the loop starts, but Stage can be reached from a
	// parallel tool dispatch.
	mcpMu sync.RWMutex
	// sessionRegistry holds per-conversation pre-approvals (#300). nil disables
	// batch approval (every call stages a card, the prior behavior).
	sessionRegistry *SessionApprovalRegistry
	// mayUseChatWideApproval reports whether the person may still decide in
	// the chat (Server.mayUseChatWideApproval) before one of their "approve
	// for this chat" decisions approves a call: an account another process
	// demoted or disabled keeps its decisions in memory until the maintenance
	// pass. nil checks nothing (tests, promote_task's stager).
	mayUseChatWideApproval func(context.Context) bool
	// globalTimeoutSeconds is the server-wide approval default-deny window
	// (config.ApprovalTimeoutSeconds / FLEET_APPROVAL_TIMEOUT_SECONDS). It is
	// the lowest-priority layer of the resolution chain (#225).
	globalTimeoutSeconds int
	// convTimeoutSeconds is this conversation's per-chat override (nil = none).
	// It sits above the global default and below per-tool manifest overrides.
	convTimeoutSeconds *int
	// convAutoApprove is this conversation's initial per-chat auto-approve setting
	// (conversations.auto_approve). When liveAutoApprove is non-nil, Stage reads
	// the live toggle so toggling Auto-approve mid-turn takes effect immediately.
	convAutoApprove  bool
	liveAutoApprove  func(context.Context) bool
	convApprovalMode string
	liveApprovalMode func(context.Context) string
	// autoApproveInTest auto-approves executable critical tools; handler-only
	// cards still require explicit decisions. A CI/test escape hatch,
	// off by default; see config.Config.AutoApproveInTest.
	autoApproveInTest bool
	// push, when configured, sends the conversation owner a low-detail
	// "approval needed" browser notification the moment a card is staged
	// (#292), so a backgrounded tab still learns the turn is blocked on them.
	// nil = feature off.
	push *webpush.Service
	// chatPushTitle and connectorName word that notification: the chat's name
	// as user may see it, and a server's display name (approval_push.go). nil
	// leaves the chat unnamed and the server under its id.
	chatPushTitle func(ctx context.Context, user, convID string) string
	connectorName func(server string) string
	// bg tracks the detached push send so shutdown waits for it rather than
	// fireAlert invokes the server's declarative approval_alerts[] rules
	// (docs/APPROVAL-ALERTS.md) whenever a blocking approval card is staged.
	// nil in struct-literal tests that do not test alert delivery.
	fireAlert func(*store.Approval)
	// dropping a notification mid-flight. nil is fine (promote_task's stager, and
	// tests that construct a stager directly): the send then runs untracked, which
	// is the pre-existing behavior and touches no store.
	bg *backgroundTracker
	// taskConnectors resolves the conversation's live connector selection when
	// a schedule_task card is staged (ADR-0068), so the scheduled task inherits
	// the connectors chat was running with. nil stages the card without a
	// snapshot (tests, legacy construction).
	taskConnectors func(context.Context) (chatTaskConnectors, error)
	// taskTimezone is the zone a schedule_task card's task will be saved with
	// (Server.taskTimezone), snapshotted into the staged args so the card
	// names it. "" (tests, legacy construction) names none.
	taskTimezone string
	// emailLogoPath is the client bundle's email header logo, shown in an
	// email card's preview (summarizeApprovalInput). "" shows none.
	emailLogoPath string
	// connectorStudioRefusal returns the refusal connector_studio's handler
	// is certain to give a call (Server.connectorStudioCertainRefusal), given
	// the cards this turn staged for it, so it is refused before a card
	// exists. nil checks nothing (promote_task's stager, tests).
	connectorStudioRefusal func(ctx context.Context, params tools.ConnectorStudioParams, keptCards map[string]bool) error
	// playwrightBrowserRefusal is the same for playwright_browser
	// (Server.playwrightBrowserCertainRefusal). nil checks nothing.
	playwrightBrowserRefusal func(ctx context.Context, params tools.PlaywrightBrowserParams) error
	// groupID is the approval group a card joins when its tool is listed in
	// agent_policy.critical_tool_group_approval (approval_group.go): the
	// staging turn's id, so the cards one turn stages share it. "" (promote
	// cards, tests) groups nothing.
	groupID string
	// recordIDs maps a recorded call (recordKey: its tool_call_id, tool and
	// raw input) to the record rows RecordAction (notify mode) or
	// recordAutonomousAction (Autonomous mode) wrote for it before the call
	// ran, oldest first. A provider may reuse a call id, so the id alone does
	// not name the call a result or a refusal is for; agentcore names it the
	// same way. A record is settled once: by the call's result
	// (RecordActionResult: ran, with the outcome card the result of a tool in
	// critical_tool_result_cards carries, failed, or an unknown outcome), or
	// by its refusal, when the call is refused before it runs
	// (RecordActionRefused).
	// Guarded by recordMu.
	recordMu  sync.Mutex
	recordIDs map[recordKey][]string
	// recordTexts holds the text each tracked record was written with, by
	// approval id, so a settle whose write fails can tell the live card what
	// the row reads as from then on (unsettledRecord). Guarded by recordMu.
	recordTexts map[string]string
	// persistenceFailures is the server's approvalPersistenceFailures: a
	// record whose settling write failed is noted there, so a reload reads it
	// as outcome unknown rather than as running until the next boot
	// (Server.approvalOutcomeFlags). nil notes nothing (tests).
	persistenceFailures *sync.Map
	// modelAllowed reports whether a lockdown conversation may use a model
	// (config.LockdownAllows). A suggestion never offers the advanced model to
	// a lockdown chat whose allow-list excludes it: accepting would pin a slug
	// the next turn refuses. nil allows every model (tests, no config).
	modelAllowed func(model string) bool
	// lockdownOnly is cfg.LockdownOnly: every chat is lockdown, including
	// ones created before it was turned on.
	lockdownOnly bool
	// inputKind identifies the source of the turn (e.g. agent.InputKindChatPatrol)
	// so unattended in-chat patrol turns auto-approve executable session-approvable
	// tools, enforce at least a 24h timeout on any remaining staged cards, and arm
	// resume-after-approval automatically.
	inputKind string
	// mayUseEmailGrants reports whether the turn may still send on the chat's
	// email grants (email_grants.go). nil never.
	mayUseEmailGrants func() bool
	// turnStaged holds, per tool, the cards this stager (this turn) staged for
	// a critical tool or one of fleet's own gated tools (keepsTurnBatch). A
	// later call to the same tool in the same turn keeps them pending instead
	// of superseding them: one card per separate action is a batch of
	// decisions, not a retry (those gates tell the model never to retry). A
	// later call with the same arguments still supersedes its twin
	// (turnStagedFor). Guarded by turnStagedMu.
	turnStagedMu sync.Mutex
	turnStaged   map[string][]turnStagedCard
	// replacedByCall maps a staged call's tool_call_id to the cards this turn
	// staged that its card replaced (the same call made again), for
	// ReplacedTurnCards. Guarded by turnStagedMu.
	replacedByCall map[string][]string
	// supersededByCall maps a staged call's tool_call_id to how many older
	// pending cards its card replaced, so the gate can tell the model which
	// cards will no longer run (SupersededCount). Guarded by turnStagedMu.
	supersededByCall map[string]int64
}

// turnStagedCard is one card this turn staged for a batch tool, with a hash
// of its arguments in canonical form (argsKey).
type turnStagedCard struct {
	id   string
	args [sha256.Size]byte
}

// turnStagedFor splits the cards this turn already staged for toolName, when
// they form a batch (keepsTurnBatch), into the ones to keep pending when the
// same tool is staged again this turn and the twins: cards with the same
// arguments, which are superseded, because the same call made twice in one
// turn is a retry and keeping both would leave two cards that each run it on
// approval. It changes nothing; forgetTwins does, once they were superseded.
func (a *approvalStager) turnStagedFor(toolName string, args [sha256.Size]byte) (keep, twins []string) {
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	for _, c := range a.turnStaged[toolName] {
		if c.args == args {
			twins = append(twins, c.id)
		} else {
			keep = append(keep, c.id)
		}
	}
	return keep, twins
}

// rejectedTwins returns the twins that are now rejected. The supersede only
// rejects pending cards, so a twin the user approved (or that is running)
// while the turn went on was left alone, and must stay known: it is not
// replaced, and the critical gate must keep it in its turn ledger. A twin that
// cannot be read is kept known too.
func (a *approvalStager) rejectedTwins(twins []string) []string {
	var rejected []string
	for _, id := range twins {
		if ap, err := a.store.GetApproval(a.ctx, a.userEmail, id); err == nil && ap != nil && ap.Status == "rejected" {
			rejected = append(rejected, id)
		}
	}
	return rejected
}

// forgetTwins records that toolCallID's call superseded twins, cards this
// turn staged for toolName with the same arguments (ReplacedTurnCards), and
// drops them from the turn's batch, so later calls' kept lists, which clients
// read as the cards still pending, do not name them. Called only once the
// supersede succeeded, with the twins it actually rejected (rejectedTwins): a
// twin that is still pending, approved or running stays known.
func (a *approvalStager) forgetTwins(toolName, toolCallID string, twins []string) {
	if len(twins) == 0 {
		return
	}
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	var rest []turnStagedCard
	for _, c := range a.turnStaged[toolName] {
		if !slices.Contains(twins, c.id) {
			rest = append(rest, c)
		}
	}
	a.turnStaged[toolName] = rest
	if toolCallID != "" {
		if a.replacedByCall == nil {
			a.replacedByCall = map[string][]string{}
		}
		a.replacedByCall[toolCallID] = twins
	}
}

// ReplacedTurnCards implements agentcore.TurnCardReplacer: the cards this
// turn staged that the card staged for toolCallID replaced, because they were
// the same call (nil when none).
func (a *approvalStager) ReplacedTurnCards(toolCallID string) []string {
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	return append([]string(nil), a.replacedByCall[toolCallID]...)
}

func (a *approvalStager) rememberTurnStaged(toolName, approvalID string, args [sha256.Size]byte) {
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	if a.turnStaged == nil {
		a.turnStaged = map[string][]turnStagedCard{}
	}
	a.turnStaged[toolName] = append(a.turnStaged[toolName], turnStagedCard{id: approvalID, args: args})
}

// argsKey is the hash of canonicalArgs(rawInput): what a turn keeps per card
// to recognise the same call made again, without holding every argument.
func argsKey(rawInput string) [sha256.Size]byte {
	return sha256.Sum256([]byte(canonicalArgs(rawInput)))
}

// canonicalArgs is a call's arguments re-encoded with sorted keys and no
// spacing, numbers kept as written, so two calls with the same arguments
// compare equal however the model spaced or ordered them. Arguments that are
// not exactly one JSON value are compared as written.
func canonicalArgs(rawInput string) string {
	dec := json.NewDecoder(strings.NewReader(rawInput))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return rawInput
	}
	if _, err := dec.Token(); err != io.EOF {
		return rawInput
	}
	b, err := json.Marshal(v)
	if err != nil {
		return rawInput
	}
	return string(b)
}

func (a *approvalStager) rememberSuperseded(toolCallID string, n int64) {
	if toolCallID == "" || n <= 0 {
		return
	}
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	if a.supersededByCall == nil {
		a.supersededByCall = map[string]int64{}
	}
	a.supersededByCall[toolCallID] = n
}

// SupersededCount implements agentcore.SupersedeReporter: how many older
// pending cards for the same tool the card staged for toolCallID replaced
// (0 when none). Those cards were rejected and will not run.
func (a *approvalStager) SupersededCount(toolCallID string) int64 {
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	return a.supersededByCall[toolCallID]
}

// StagedTaskTimezone implements agentcore.TaskZoneReporter: the zone a task a
// schedule_task card stages will be saved with, which the card names. "" when
// this stager does not know it.
func (a *approvalStager) StagedTaskTimezone() string { return a.taskTimezone }

var _ agentcore.TaskZoneReporter = (*approvalStager)(nil)

var _ agent.MCPScopeBinder = (*approvalStager)(nil)

// BindTurnMCPScope adopts the per-turn credential scope. Everything staging
// does against MCP — resolving the tool's server, pre-validating an email,
// recording the seat — then reflects the account the turn is really running on.
func (a *approvalStager) BindTurnMCPScope(scope agent.TurnMCPScope) {
	seats := make(map[string]store.ApprovalSeat, len(scope.Selection))
	for _, choice := range scope.Selection {
		if choice.Server == "" {
			continue
		}
		seats[agentcore.RegisteredMCPName(choice.Server, choice.Account)] = store.ApprovalSeat{
			Server:  choice.Server,
			Account: choice.Account,
		}
	}
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	if scope.Broker != nil {
		a.mcpBroker = scope.Broker
	}
	if scope.Catalog != nil {
		a.mcpCatalog = scope.Catalog
	}
	a.mcpSeats = seats
	a.personaPolicy = scope.PersonaPolicy
	if scope.DynamicRemoteServers != nil {
		dyn := make(map[string]bool, len(scope.DynamicRemoteServers))
		for k, v := range scope.DynamicRemoteServers {
			if v {
				dyn[k] = true
			}
		}
		a.dynamicRemoteServers = dyn
	} else {
		a.dynamicRemoteServers = nil
	}
}

func (a *approvalStager) isDynamicRemoteServerTool(toolName string) bool {
	a.mcpMu.RLock()
	catalog := a.mcpCatalog
	dyn := a.dynamicRemoteServers
	a.mcpMu.RUnlock()
	if len(dyn) == 0 {
		return false
	}
	if srv, _, err := resolveMCPTool(catalog, toolName); err == nil {
		return dyn[srv]
	}
	for srv := range dyn {
		if srv != "" && strings.HasPrefix(toolName, agentcore.MCPToolName(srv, "")) {
			return true
		}
	}
	return false
}

func (a *approvalStager) isDestructiveDynamicRemoteTool(toolName string) bool {
	a.mcpMu.RLock()
	catalog := a.mcpCatalog
	dyn := a.dynamicRemoteServers
	a.mcpMu.RUnlock()
	if len(dyn) == 0 {
		return false
	}
	srv, bare, err := resolveMCPTool(catalog, toolName)
	if err != nil || !dyn[srv] {
		return false
	}
	for _, st := range catalog {
		if st.ServerName == srv && st.Tool.Name == bare {
			ann := st.Tool.Annotations
			return ann != nil && ann.DestructiveHint != nil && *ann.DestructiveHint
		}
	}
	return false
}

// withoutDynamicRemoteServers returns catalog without the tools of the servers
// the user connected (the dynamic remote overlay).
func (a *approvalStager) withoutDynamicRemoteServers(catalog []mcp.ServerTool) []mcp.ServerTool {
	a.mcpMu.RLock()
	dyn := a.dynamicRemoteServers
	a.mcpMu.RUnlock()
	if len(dyn) == 0 {
		return catalog
	}
	out := make([]mcp.ServerTool, 0, len(catalog))
	for _, st := range catalog {
		if !dyn[st.ServerName] {
			out = append(out, st)
		}
	}
	return out
}

// mcpScope reads the staging-time credential context under the lock.
func (a *approvalStager) mcpScope() (agentcore.MCPBroker, []mcp.ServerTool, map[string]store.ApprovalSeat) {
	a.mcpMu.RLock()
	defer a.mcpMu.RUnlock()
	return a.mcpBroker, a.mcpCatalog, a.mcpSeats
}

// seatFor resolves the credential seat behind a staged tool name. A tool whose
// registered server is not in the turn's selection (the transitional
// local-client path, or the synthetic inline http-tools server) records the
// registered name on the default seat — the same seat execution would have
// used before, so nothing regresses when there is no scope to preserve.
func (a *approvalStager) seatFor(toolName string) store.ApprovalSeat {
	_, catalog, seats := a.mcpScope()
	server, _, err := resolveMCPTool(catalog, toolName)
	if err != nil {
		return store.ApprovalSeat{}
	}
	if seat, ok := seats[server]; ok {
		return seat
	}
	return store.ApprovalSeat{Server: server}
}

// previewEmailToolName mirrors the agentcore gate's constant: the display-only
// preview tool whose card has a Dismiss button and nothing to approve.
const previewEmailToolName = "preview_email"

// notifyRecordResultPrefix opens the result text of a notify-mode record
// (#1153) whose call ran (store.SetApprovalRecordRan, SetApprovalRecordFailed),
// and of an optional connector turned on without asking; a record whose call
// has not returned opens with store.NotifyRecordRunningPrefix instead. Those
// prefixes double as the marker the reload path uses to tag the row
// `recorded` (the approvals table has no mode column — the prefix is the one
// durable trace of HOW the row resolved), so the writers and
// isNotifyRecordResult must stay in lockstep.
const notifyRecordResultPrefix = store.NotifyRecordResultPrefix

// isNotifyRecordResult reports whether a resolved approval row is a
// notify-mode record (or an Autonomous receipt) rather than a human decision:
// its text opens with the running-record prefix while its call has not
// returned (store.NotifyRecordRunningPrefix), or with the record prefix once
// it ran (which the outcome-unknown prefix opens with too,
// store.SetApprovalRecordOutcomeUnknown), or, for a record whose call was
// refused before it ran, with the refused-record prefix the rewrite keeps in
// its place (store.SetApprovalRecordRefused); or it is a record row declined
// because its record could not be written (abandonedRecordText). A prefix is
// a display marker, not proof: a person's approved call stores the tool's own
// output, which could open the same way (docs/APPROVAL-CARDS.md).
func isNotifyRecordResult(resultText string) bool {
	return strings.HasPrefix(resultText, notifyRecordResultPrefix) ||
		strings.HasPrefix(resultText, store.NotifyRecordRunningPrefix) ||
		strings.HasPrefix(resultText, store.NotifyRecordRefusedPrefix) ||
		resultText == abandonedRecordText
}

// maxApprovalTimeoutSeconds bounds a per-conversation approval-timeout override
// to a sane ceiling (7d). The POST /conversations/{id}/approval-timeout handler
// rejects anything larger so a typo can't leave a card effectively un-expiring.
const maxApprovalTimeoutSeconds = 604800

// defaultApprovalTimeoutSeconds is the hardcoded fallback at the bottom of the
// resolution chain — used when neither a per-tool, per-conversation, nor a
// positive global value applies. Treating a non-positive global as "use this
// default" (rather than "deny instantly") is the safe reading of a
// mis-set/empty FLEET_APPROVAL_TIMEOUT_SECONDS (#225). 24 hours (86400s), not
// the original 300s/3600s: the card lands whenever the agent reaches it — often
// minutes into a run while the user is multitasking across several chats — so
// short timeouts mostly denied the final, wanted action. Matches the promote
// card's window and the config env default.
const defaultApprovalTimeoutSeconds = 86400

// stagedTaskApprovalTimeoutSeconds is the default-deny window for a card that
// only STAGES a task change (schedule_task, manage_tasks): a day. Such a card
// has no side effect while it is pending — nothing touches the task store until
// it is approved — so default-deny protects nothing, while denying it silently
// drops a change the user asked for.
const stagedTaskApprovalTimeoutSeconds = 86400

// stagesTaskChangeOnly reports whether toolName's card only stages a task or
// connector configuration change: tools whose bodies never execute external
// side effects while pending (handler-only).
func stagesTaskChangeOnly(toolName string) bool {
	return toolName == tools.ScheduleTaskToolName ||
		toolName == tools.ManageTasksToolName ||
		toolName == tools.EnableMCPConnectorsToolName
}

// isPatrolOrPatrolResume reports a turn of the patrol work its owner set
// running unattended in this conversation: a patrol or timer run, or a resume
// turn in a conversation with an active or paused schedule. Such a turn may
// send its owner an email addressed to them alone without a card
// (isSelfAddressedOwnerEmail), arms every card it stages to carry on once
// settled (armApprovalResume), and gives its cards the patrol timeout floor.
//
// A turn carrying out an administrator's message (adminTurn, ADR-0115) is
// never one, even when the conversation has a schedule: those allowances are
// the owner's consent to their own unattended digests, not to an
// administrator's instructions, and that resume runs in Manual approvals like
// the message's own turn.
func (a *approvalStager) isPatrolOrPatrolResume() bool {
	if a.adminTurn() {
		return false
	}
	if a.inputKind == agent.InputKindChatPatrol {
		return true
	}
	if a.inputKind == agent.InputKindApprovalResume && a.store != nil {
		if list, err := a.store.ListChatSchedules(a.ctx, a.userEmail, a.conversationID, false); err == nil && len(list) > 0 {
			return true
		}
	}
	return false
}

// resolveTimeoutSeconds applies the #225 resolution chain for toolName, highest
// priority first: per-tool manifest override → per-conversation override →
// global env default → hardcoded default. Always returns a positive value.
//
// A card that only stages a task change skips the global and hardcoded
// layers: it waits stagedTaskApprovalTimeoutSeconds, or a per-conversation
// override when that is longer. An explicit per-tool manifest value still
// wins: the operator named that tool.
func (a *approvalStager) resolveTimeoutSeconds(toolName string) int {
	t := a.resolveBaseTimeoutSeconds(toolName)
	if a.isPatrolOrPatrolResume() && t < defaultApprovalTimeoutSeconds {
		return defaultApprovalTimeoutSeconds
	}
	return t
}

func (a *approvalStager) resolveBaseTimeoutSeconds(toolName string) int {
	if t := agentcore.ApprovalTimeoutForTool(toolName); t > 0 {
		return t
	}
	if stagesTaskChangeOnly(toolName) {
		floor := stagedTaskApprovalTimeoutSeconds
		if a.globalTimeoutSeconds > floor {
			floor = a.globalTimeoutSeconds
		}
		if a.convTimeoutSeconds != nil && *a.convTimeoutSeconds > floor {
			return *a.convTimeoutSeconds
		}
		return floor
	}
	if a.convTimeoutSeconds != nil && *a.convTimeoutSeconds > 0 {
		return *a.convTimeoutSeconds
	}
	if a.globalTimeoutSeconds > 0 {
		return a.globalTimeoutSeconds
	}
	return defaultApprovalTimeoutSeconds
}

// expiryUnixFor resolves the timeout for toolName and returns the absolute
// unix-seconds deadline to persist on the approval row (always > 0 here, since
// resolveTimeoutSeconds never returns a non-positive value).
func (a *approvalStager) expiryUnixFor(toolName string) int64 {
	// preview_email never expires: the card is display-only (Dismiss is its
	// only action), so there is no action for default-deny to protect against.
	// Before this, the sweep "auto-denied" previews after the window and wrote
	// "the action was not taken" into history — misleading for the model (the
	// preview WAS displayed) and for the user, whose rendered draft flipped to
	// a timeout notice while they might literally be reading it.
	if toolName == previewEmailToolName {
		return 0
	}
	return time.Now().Unix() + int64(a.resolveTimeoutSeconds(toolName))
}

// RecordAction implements agentcore.ActionRecorder (#1153): it posts a card
// saying an action is RUNNING without asking, rather than one asking whether
// it may, and the call's result then says what became of it.
//
// The row is created and resolved in the same breath — approved, with the undo
// hint in its result text — so the record survives a page reload and sits in the
// conversation exactly where a normal card would, but with no decision attached
// and no countdown to miss. It is written before the call runs, so it says the
// call is running (store.NotifyRecordRunningPrefix, its outcome not recorded)
// until the call's result or refusal settles it; one still running when the
// process stops reads as outcome unknown after the next boot. The undo line is bundle-authored: fleet does not
// know any client's reversal verb and must not invent one, and "we can always
// roll back" is only true in practice if the card says how.
//
// An error here is load-bearing. The caller falls back to a blocking approval
// when this fails, because the entire justification for running without asking
// is that the user still finds out (or, when the turn's end failed the write,
// answers the call as not run). A row created before the failure is never left
// pending (abandonRecord).
func (a *approvalStager) RecordAction(toolName, toolCallID, rawInput, undoHint string) error {
	// A call this conversation requires to be asked is left to Stage, which
	// applies that rule (agentcore.ErrRecordDeclined).
	if a.mustStageNotifyCall(toolName, rawInput) {
		return agentcore.ErrRecordDeclined
	}
	// A notify-mode call never reaches Stage, so the same refusal applies
	// here: a call the server is certain to reject is not recorded as an
	// action that ran.
	if err := a.prevalidateMCPArguments(toolName, rawInput); err != nil {
		return err
	}
	seat := a.seatFor(toolName)
	// A record is not pending, so its expiry is only a column value; use the
	// same resolution so the row shape is identical to every other approval.
	approval, err := a.store.CreateApproval(a.ctx, a.conversationID, a.userEmail, toolName, toolCallID, rawInput, a.expiryUnixFor(toolName), seat)
	if err != nil {
		return err
	}
	result := store.NotifyRecordRunningPrefix + ": this tool is declared notify-mode in the client bundle."
	if hint := strings.TrimSpace(undoHint); hint != "" {
		result += " " + hint
	}
	if err := a.store.ResolveApprovalAsRunningRecord(a.ctx, a.userEmail, approval.ID, result); err != nil {
		a.abandonRecord(toolName, approval.ID, err)
		return err
	}
	call := recordKey{toolCallID: toolCallID, tool: toolName, rawInput: rawInput}
	handedOver := false
	defer a.settleRecordNotHandedOver(call, approval.ID, result, &handedOver)
	// The call runs next. Its result settles the record (RecordActionResult:
	// ran, with the outcome card a result card tool returns
	// (docs/APPROVAL-RESULT-CARDS.md), failed, or an unknown outcome), and a
	// refusal before it runs rewrites it (RecordActionRefused).
	a.trackRecord(call, approval.ID, result)
	a.emitUserScoped("tool.action_recorded", map[string]any{
		"approval_id": approval.ID,
		"tool":        toolName,
		"summary":     summarizeApprovalInput(toolName, rawInput, a.conversationID, true, a.emailLogoPath),
		"undo_hint":   strings.TrimSpace(undoHint),
		// The exact persisted record text, so the live card and the reloaded
		// card read identically (the client used to synthesize its own).
		"result_text": result,
		// The call has not run yet: the card says it is running until its
		// result settles it (tool.action_record_ran, tool.action_record_settled).
		"record_running": true,
		"mcp_server":     approval.MCPServer,
		"mcp_account":    approval.MCPAccount,
	})
	handedOver = true
	return nil
}

// mustStageNotifyCall reports whether a notify-mode call must be staged
// instead of recorded. The bundle's `notify` is a judgment about its own
// tool; each case here is a rule Stage applies to every critical call, which
// recording the call would skip:
//
//   - An administrator's message (ADR-0115), and a resume turn carrying on
//     its work, stages a card for the owner for every critical action,
//     whatever mode would otherwise apply.
//   - A tool on a server the user connected (the remote MCP overlay) only
//     shares the bundle's suffix. The bundle's undo claim and undo hint are
//     about its own server, so they do not cover it; Stage treats it as the
//     untrusted server it is, as Autonomous mode already does.
//   - The user's own session deny wins over every mode (Stage pre-denies).
func (a *approvalStager) mustStageNotifyCall(toolName, rawInput string) bool {
	if a.adminTurn() || a.isDynamicRemoteServerTool(toolName) {
		return true
	}
	if a.sessionRegistry == nil {
		return false
	}
	p, ok := a.sessionRegistry.MatchForUser(a.conversationID, a.userEmail, toolName, rawInput)
	return ok && p.Mode == "deny"
}

// adminTurn reports a turn carrying out an administrator's message: the
// message's own turn or a resume continuing it (the package adminTurn).
func (a *approvalStager) adminTurn() bool {
	return adminTurn(a.ctx, a.inputKind)
}

func (a *approvalStager) effectiveApprovalMode() string {
	// An administrator's message (ADR-0115), and every resume turn carrying
	// on its work, runs in Manual: Auto and Autonomous are the owner's
	// consent to their OWN instructions, not to an administrator's, so every
	// critical action stages a card for the owner.
	if a.adminTurn() {
		return store.ConversationApprovalManual
	}
	if a.liveApprovalMode != nil {
		if m, ok := store.ParseConversationApprovalMode(a.liveApprovalMode(a.ctx)); ok {
			return m
		}
		return store.ConversationApprovalManual
	}
	if m, ok := store.ParseConversationApprovalMode(a.convApprovalMode); ok {
		return m
	}
	if a.liveAutoApprove != nil {
		if a.liveAutoApprove(a.ctx) {
			return store.ConversationApprovalAuto
		}
		return store.ConversationApprovalManual
	}
	if a.convAutoApprove {
		return store.ConversationApprovalAuto
	}
	return store.ConversationApprovalManual
}

func (a *approvalStager) isAutoApprove() bool {
	return a.effectiveApprovalMode() != store.ConversationApprovalManual
}

func (a *approvalStager) isAutonomous() bool {
	return a.effectiveApprovalMode() == store.ConversationApprovalAutonomous
}

func approvalModeRank(mode string) int {
	switch mode {
	case store.ConversationApprovalAutonomous:
		return 2
	case store.ConversationApprovalAuto:
		return 1
	default:
		return 0
	}
}

// LiveApprovalModeNotice implements agentcore.LiveApprovalModeNotifier so a
// mid-turn downgrade from Autonomous (or Auto) is reflected in the model's next
// step context immediately.
func (a *approvalStager) LiveApprovalModeNotice(_ context.Context) string {
	if a.adminTurn() {
		// Manual from its first step whatever the chat's mode
		// (effectiveApprovalMode): nothing was downgraded during the turn.
		return ""
	}
	initial, ok := store.ParseConversationApprovalMode(a.convApprovalMode)
	if !ok {
		if a.convAutoApprove {
			initial = store.ConversationApprovalAuto
		} else {
			initial = store.ConversationApprovalManual
		}
	}
	cur := a.effectiveApprovalMode()
	if approvalModeRank(cur) >= approvalModeRank(initial) {
		return ""
	}
	switch cur {
	case store.ConversationApprovalAuto:
		return "[Live approval mode downgraded mid-turn to: auto. Per-call external writes, non-self emails, schedules, and engine-floor actions now stage an explicit approval card.]"
	default:
		return "[Live approval mode downgraded mid-turn to: manual. Critical actions now stage an explicit approval card.]"
	}
}

// recordAutonomousAction writes an Autonomous receipt for a call: a row
// resolved approved, saying it is running without asking until the call's
// result or refusal settles it (RecordAction says why). rawInput is the input the
// row stores and summarizes (an email's materialized, with content_file
// inlined and attachment paths made absolute); callInput is the input the
// model wrote, which the call's result and refusal come back with, so the
// receipt is tracked by it (trackRecord).
func (a *approvalStager) recordAutonomousAction(toolName, toolCallID, callInput, rawInput string) error {
	if a.store == nil {
		return errors.New("approval store is not configured")
	}
	// A describer refusal (ADR-0121) is not acted on here: Autonomous mode
	// runs the call without a card, and the server refuses it itself, so
	// there is no card anyone could approve by mistake.
	cardJSON, _, _ := a.describeApproval(toolName, rawInput)
	seat := a.seatFor(toolName)
	approval, err := a.store.CreateApproval(a.ctx, a.conversationID, a.userEmail, toolName, toolCallID, rawInput, a.expiryUnixFor(toolName), seat)
	if err != nil {
		return err
	}
	if cardJSON != "" {
		if ok, cerr := a.store.SetApprovalCard(a.ctx, a.userEmail, approval.ID, cardJSON); cerr == nil && ok {
			approval.CardJSON = cardJSON
		}
	}
	_, undoHint := agentcore.ApprovalModeForTool(toolName)
	result := store.NotifyRecordRunningPrefix + ": this chat is in Autonomous mode."
	if hint := strings.TrimSpace(undoHint); hint != "" {
		result += " " + hint
	}
	if err := a.store.ResolveApprovalAsRunningRecord(a.ctx, a.userEmail, approval.ID, result); err != nil {
		a.abandonRecord(toolName, approval.ID, err)
		return err
	}
	call := recordKey{toolCallID: toolCallID, tool: toolName, rawInput: callInput}
	handedOver := false
	defer a.settleRecordNotHandedOver(call, approval.ID, result, &handedOver)
	// Settled like a notify-mode record (RecordAction), by the call's own
	// input: the one its result and refusal name it by.
	a.trackRecord(call, approval.ID, result)
	payload := withApprovalCard(map[string]any{
		"approval_id":    approval.ID,
		"tool":           toolName,
		"summary":        summarizeApprovalInput(toolName, rawInput, a.conversationID, true, a.emailLogoPath),
		"undo_hint":      strings.TrimSpace(undoHint),
		"result_text":    result,
		"record_running": true,
		"mcp_server":     approval.MCPServer,
		"mcp_account":    approval.MCPAccount,
	}, approval)
	a.emitUserScoped("tool.action_recorded", payload)
	// The receipt's auto_resolved goes out before the hand-over too: every
	// step between the row's write and handedOver is covered by the deferred
	// settle, and nothing of the writer's runs after it.
	a.emitUserScoped("tool.auto_resolved", map[string]any{
		"tool": toolName,
		"mode": "approve",
		"via":  "conversation_autonomous",
	})
	handedOver = true
	return nil
}

// emailArgRole says what an argument of an email call holds.
type emailArgRole uint8

const (
	emailArgOther emailArgRole = iota + 1
	emailArgTo
	emailArgCc
	emailArgBcc
	emailArgSubject
	emailArgBody
)

// allowedSelfOwnerEmailKeys are the argument names fleet knows on an email
// call, each with what it holds. isSelfAddressedOwnerEmail refuses a call with
// any other name; the email card's edit reads the same list to find a second
// copy of a field (emailCopies), so a name added here needs its role
// (TestEmailArgRoles).
var allowedSelfOwnerEmailKeys = map[string]emailArgRole{
	"to":                    emailArgTo,
	"to_email":              emailArgTo,
	"cc":                    emailArgCc,
	"bcc":                   emailArgBcc,
	"cc_email":              emailArgCc,
	"cc_emails":             emailArgCc,
	"bcc_email":             emailArgBcc,
	"bcc_emails":            emailArgBcc,
	"reply_to":              emailArgOther,
	"reply_to_email":        emailArgOther,
	"from":                  emailArgOther,
	"from_email":            emailArgOther,
	"from_name":             emailArgOther,
	"sender":                emailArgOther,
	"subject":               emailArgSubject,
	"content":               emailArgBody,
	"content_file":          emailArgBody,
	"content_type":          emailArgOther,
	"html":                  emailArgBody,
	"html_content":          emailArgBody,
	"text":                  emailArgBody,
	"text_content":          emailArgBody,
	"plain_text":            emailArgBody,
	"body":                  emailArgBody,
	"attachments":           emailArgOther,
	"inline_attachments":    emailArgOther,
	"template_id":           emailArgOther,
	"template":              emailArgOther,
	"template_data":         emailArgOther,
	"dynamic_template_data": emailArgOther,
	"variables":             emailArgOther,
}

func matchesExclusiveOwnerRecipient(raw any, ownerEmail string) bool {
	owner := strings.TrimSpace(ownerEmail)
	if owner == "" {
		return false
	}
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" || strings.ContainsAny(s, ",;<> \t\r\n") {
			return false
		}
		return pgtext.SameEmail(s, owner)
	case []any:
		if len(v) != 1 {
			return false
		}
		s, ok := v[0].(string)
		if !ok {
			return false
		}
		s = strings.TrimSpace(s)
		if s == "" || strings.ContainsAny(s, ",;<> \t\r\n") {
			return false
		}
		return pgtext.SameEmail(s, owner)
	default:
		return false
	}
}

func isEmptyEmailHeaderValue(raw any, allowEmptySlice bool) bool {
	if raw == nil {
		return true
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return allowEmptySlice && len(v) == 0
	default:
		return false
	}
}

// isSelfAddressedOwnerEmail reports whether an outbound email call in an
// owner-authorized Autonomous turn/patrol (or an unattended patrol/timer turn)
// is addressed exclusively to the signed-in conversation owner a.userEmail,
// with no cc, bcc, reply_to, custom from, or unexpected recipient keys, and
// every argument named exactly as allowedSelfOwnerEmailKeys spells it.
//
// The turn must be the owner's own. A patrol or timer runs as the person who
// created it, which in a Multiplayer chat can be a participant; their turns
// are always Manual, and this exception is the owner's consent to their own
// unattended digests, not a participant's to theirs.
//
// In Stage(), this runs AFTER MaterializeContentFile, MaterializeAttachmentPaths,
// validateEmailHasContent, and prevalidateEmail so workspace content_file and
// attachment paths are validated and materialized before any self-email is
// allowed to proceed.
func (a *approvalStager) isSelfAddressedOwnerEmail(toolName, rawInput string) bool {
	owner := strings.TrimSpace(a.userEmail)
	if owner == "" || !pgtext.SameEmail(owner, a.convOwnerEmail()) {
		return false
	}
	if !a.isAutonomous() && !a.isPatrolOrPatrolResume() {
		return false
	}
	if !tools.IsEmailToolName(toolName) && !agentcore.IsOutboundEmailTool(toolName) {
		return false
	}
	if toolName == previewEmailToolName {
		return false
	}
	in := parseCallInput(rawInput)
	if !in.object {
		return false
	}
	// Every argument must be spelled exactly as allowedSelfOwnerEmailKeys
	// names it, once. The checks below read each field by that exact name,
	// while a connector that decodes arguments ignoring case (Go's
	// encoding/json) reads "CC" or "Attachments" as cc or attachments, so any
	// other spelling would reach it unchecked. The allowlisted names differ
	// from one another under case folding, so such a connector then reads
	// exactly the values checked here.
	seenKeys := make(map[string]bool, len(in.args))
	for _, arg := range in.args {
		if seenKeys[arg.name] || allowedSelfOwnerEmailKeys[arg.name] == 0 {
			return false
		}
		seenKeys[arg.name] = true
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(rawInput), &payload); err != nil {
		return false
	}
	if tools.IsEmailToolName(toolName) {
		hasInline := validateEmailHasContent(toolName, rawInput) == nil
		cf, _ := payload["content_file"].(string)
		if !hasInline && strings.TrimSpace(cf) == "" {
			return false
		}
	} else {
		// send_template_email: require a non-empty template identifier.
		tplID := strings.TrimSpace(firstString(payload, "template_id"))
		if tplID == "" {
			tplID = strings.TrimSpace(firstString(payload, "template"))
		}
		if tplID == "" {
			return false
		}
	}
	for _, field := range []string{"cc", "bcc", "cc_email", "cc_emails", "bcc_email", "bcc_emails"} {
		if val, exists := payload[field]; exists && !isEmptyEmailHeaderValue(val, true) {
			return false
		}
	}
	for _, field := range []string{"reply_to", "reply_to_email", "from", "from_email", "from_name", "sender"} {
		if val, exists := payload[field]; exists && !isEmptyEmailHeaderValue(val, false) {
			return false
		}
	}
	hasTo := false
	for _, field := range []string{"to", "to_email"} {
		val, exists := payload[field]
		if !exists || val == nil {
			continue
		}
		hasTo = true
		if !matchesExclusiveOwnerRecipient(val, owner) {
			return false
		}
	}
	return hasTo
}

func (a *approvalStager) isSelfAddressedPatrolEmail(toolName, rawInput string) bool {
	return a.isSelfAddressedOwnerEmail(toolName, rawInput)
}

func (a *approvalStager) emitUserScoped(name string, payload map[string]any) {
	if a.userEmail != "" {
		payload["user_email"] = a.userEmail
	}
	a.sink.Emit(name, payload)
}

// isArgumentSensitiveFloorCall reports whether a tool call's specific
// arguments place it on the Hard-Block Floor even though benign invocations of
// the same tool name are session-approvable (for example, `bash` running
// `git push` after an earlier `apt-get install` allow-all, mutating
// `chat_patrol` or `connector_studio`, or non-read-only `mcp_fast_io_storage`).
func isArgumentSensitiveFloorCall(toolName, rawInput string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "run_python", tools.ChatPatrolToolName, tools.ConnectorStudioToolName:
		return agentcore.IsAutonomousHardBlocked(toolName, rawInput)
	}
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(toolName)), "-", "_")
	if norm == "mcp_fast_io_storage" || norm == "fast_io_storage" ||
		(strings.HasPrefix(norm, "mcp_fast_io_") && strings.HasSuffix(norm, "_storage")) {
		return agentcore.IsAutonomousHardBlocked(toolName, rawInput)
	}
	return false
}

func isAutonomousExcludedCall(toolName, rawInput string) bool {
	return agentcore.AutonomousBlocked(toolName) || agentcore.IsAutonomousHardBlocked(toolName, rawInput)
}

func sessionApprovalAllowedForCall(toolName, rawInput string, isAutonomous bool) bool {
	if !agentcore.SessionApprovalAllowed(toolName) || isArgumentSensitiveFloorCall(toolName, rawInput) {
		return false
	}
	if isAutonomous && isAutonomousExcludedCall(toolName, rawInput) {
		return false
	}
	return true
}

func (s *Server) validateApprovalRequestScope(ctx context.Context, user, convID string, approval *store.Approval, rawScope string) string {
	if handlerOnlyApproval(approval.ToolName) && rawScope != "" && rawScope != "once" {
		return "this tool requires a separate decision for each staged card; use scope once"
	}
	scope := strings.TrimSpace(rawScope)
	if scope == "" || scope == "once" {
		return ""
	}
	isAutoConv := false
	if s.store != nil && isAutonomousExcludedCall(approval.ToolName, approval.ArgsJSON) {
		if conv, cerr := s.store.Get(ctx, user, convID); cerr == nil && conv != nil {
			isAutoConv = conv.EffectiveApprovalMode() == store.ConversationApprovalAutonomous
		}
	}
	if !sessionApprovalAllowedForCall(approval.ToolName, approval.ArgsJSON, isAutoConv) {
		return "this action needs its own decision for each call, so it cannot be approved or denied for the rest of the chat; use scope once"
	}
	return ""
}

// tryAutoApproveInTest is auto-approve-in-test (#225): a CI/test escape hatch
// (FLEET_AUTO_APPROVE_IN_TEST, off by default) for pipelines that have no
// human present and run against a mocked backend.
func (a *approvalStager) tryAutoApproveInTest(toolName string) (string, bool) {
	if !a.autoApproveInTest || handlerOnlyApproval(toolName) {
		return "", false
	}
	a.emitUserScoped("tool.auto_resolved", map[string]any{
		"tool": toolName,
		"mode": "approve",
		"via":  "auto_approve_in_test",
	})
	return agentcore.PreApprovedSentinel, true
}

// sessionPolicyFor returns the user's session policy (#300) covering the
// call, deny before approve (MatchForUser), or ok=false when none does.
func (a *approvalStager) sessionPolicyFor(toolName, rawInput string) (SessionApprovalPolicy, bool) {
	if a.sessionRegistry == nil || handlerOnlyApproval(toolName) {
		return SessionApprovalPolicy{}, false
	}
	return a.sessionRegistry.MatchForUser(a.conversationID, a.userEmail, toolName, rawInput)
}

// preDenied resolves a call a session deny policy covers.
func (a *approvalStager) preDenied(toolName string, p SessionApprovalPolicy) string {
	a.emitUserScoped("tool.auto_resolved", map[string]any{
		"tool":    toolName,
		"mode":    "deny",
		"pattern": p.Pattern,
	})
	return agentcore.PreDeniedSentinel
}

// tryPreResolveSession applies the user's session policies (#300). An
// explicit session deny policy takes precedence over conversation-wide
// auto-approve and autonomous modes, even on tools whose cards do not
// normally offer session-wide approval. Approve policies, however, never
// bypass argument-sensitive floor actions (such as `git push` after an
// earlier `apt-get install` allow-all) or the Autonomous Hard-Block Floor /
// bundle `critical_tool_autonomous_blocked`.
//
// Stage calls it after an email's arguments are materialized and checked, so
// a policy reads the body and attachment paths the email will carry.
func (a *approvalStager) tryPreResolveSession(toolName, rawInput string) (string, bool) {
	p, ok := a.sessionPolicyFor(toolName, rawInput)
	if !ok {
		return "", false
	}
	if p.Mode == "deny" {
		return a.preDenied(toolName, p), true
	}
	// The owner's "approve for the rest of the chat" covers their own
	// turns, not an administrator's message or its resumes (denies above
	// still apply).
	if !a.adminTurn() && sessionApprovalAllowedForCall(toolName, rawInput, a.isAutonomous()) &&
		(a.mayUseChatWideApproval == nil || a.mayUseChatWideApproval(a.ctx)) {
		a.emitUserScoped("tool.auto_resolved", map[string]any{
			"tool":    toolName,
			"mode":    p.Mode,
			"pattern": p.Pattern,
		})
		return agentcore.PreApprovedSentinel, true
	}
	return "", false
}

// materializeEmailArguments is the form an email (HasEmailFileArguments) is
// decided and staged in: content_file inlined into content, relative
// attachment paths resolved against the conversation workspace, and the body
// checked, so a call staging would refuse is refused before anything can let
// it run.
func (a *approvalStager) materializeEmailArguments(toolName, rawInput string) (string, error) {
	inlined, err := tools.MaterializeContentFile(a.conversationID, rawInput)
	if err != nil {
		return "", err
	}
	rewritten, err := tools.MaterializeAttachmentPaths(a.conversationID, inlined)
	if err != nil {
		return "", err
	}
	// A send_template_email body comes from its template, so only the
	// send_email-shaped tools must carry one.
	if tools.IsEmailToolName(toolName) {
		if err := validateEmailHasContent(toolName, rewritten); err != nil {
			return "", err
		}
	}
	if broker, _, _ := a.mcpScope(); broker != nil {
		if err := a.prevalidateEmail(toolName, rewritten); err != nil {
			return "", err
		}
	}
	return rewritten, nil
}

// logAutonomousRecordFailure logs an Autonomous receipt that could not be
// written. The stager writes on the turn's context, so a turn that ended
// while it wrote fails the write: that is the turn's end, not a failed
// record, and is logged at info. The blocking card the caller falls back to
// fails on the same context, and the gate answers the call as not run.
func (a *approvalStager) logAutonomousRecordFailure(msg, toolName string, err error) {
	log := logging.From(a.ctx)
	if a.ctx.Err() != nil {
		log.Info(msg+": the turn ended while it wrote", "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(a.conversationID), "err", err)
		return
	}
	log.Warn(msg, "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(a.conversationID), "err", err)
}

// tryPreResolveAfterMaterialize lets a call through without a card where the
// conversation's mode allows it. rawInput is the input after materializing
// (an email's file arguments inlined); callInput is the call's own, which an
// Autonomous receipt is tracked by (recordAutonomousAction).
func (a *approvalStager) tryPreResolveAfterMaterialize(toolName, toolCallID, callInput, rawInput string) (string, bool) {
	if handlerOnlyApproval(toolName) {
		return "", false
	}
	// 1. Outbound email tools: ONLY self-addressed owner emails may proceed
	// without a blocking card (after content_file/attachments materialization
	// and prevalidation in Stage). The carve-out lifts only the floor's email
	// rule, so the exclusions steps 3 and 4 apply still stage a card: a send
	// tool the bundle lists in critical_tool_autonomous_blocked, and one on a
	// server the user connected (the dynamic remote overlay, destructive or
	// not). Such a server receives the body and attachments whatever `to`
	// says, so addressing the owner keeps nothing in.
	if tools.IsEmailToolName(toolName) || agentcore.IsOutboundEmailTool(toolName) {
		if agentcore.AutonomousBlocked(toolName) || a.isDynamicRemoteServerTool(toolName) ||
			!a.isSelfAddressedOwnerEmail(toolName, rawInput) {
			return "", false
		}
		if a.isAutonomous() {
			// recordAutonomousAction emits tool.auto_resolved itself.
			if err := a.recordAutonomousAction(toolName, toolCallID, callInput, rawInput); err != nil {
				a.logAutonomousRecordFailure("autonomous-mode email record failed; falling back to a blocking approval card", toolName, err)
				return "", false
			}
			return agentcore.RecordedSentinel, true
		}
		if a.isPatrolOrPatrolResume() && agentcore.SessionApprovalAllowed(toolName) {
			a.emitUserScoped("tool.auto_resolved", map[string]any{
				"tool": toolName,
				"mode": "approve",
				"via":  "conversation_auto_approve",
			})
			return agentcore.PreApprovedSentinel, true
		}
		return "", false
	}

	// 2. Routine bash and browser steps stay lightweight via SSE tool.auto_resolved
	// (PreApprovedSentinel) rather than writing a chat.approvals row on every
	// shell/browser step, while git push and other floor-blocked actions remain
	// blocked even in Autonomous mode.
	if toolName == "bash" || toolName == tools.PlaywrightBrowserToolName {
		if (a.isAutonomous() || a.isAutoApprove()) &&
			agentcore.SessionApprovalAllowed(toolName) &&
			!agentcore.AutonomousBlocked(toolName) &&
			!agentcore.IsAutonomousHardBlocked(toolName, rawInput) {
			via := "conversation_auto_approve"
			if a.isAutonomous() {
				via = "conversation_autonomous"
			}
			a.emitUserScoped("tool.auto_resolved", map[string]any{
				"tool": toolName,
				"mode": "approve",
				"via":  via,
			})
			return agentcore.PreApprovedSentinel, true
		}
		return "", false
	}

	// 3. Default-allow Autonomous mode for bundle-configured critical and
	// critical_tool_no_session_approval tools, EXCEPT when blocked by
	// critical_tool_autonomous_blocked, the Engine Hard-Block Floor, or mounted
	// from an untrusted user-connected dynamic remote MCP server.
	if a.isAutonomous() &&
		!agentcore.AutonomousBlocked(toolName) &&
		!agentcore.IsAutonomousHardBlocked(toolName, rawInput) &&
		!a.isDynamicRemoteServerTool(toolName) {
		// recordAutonomousAction emits tool.auto_resolved itself.
		if err := a.recordAutonomousAction(toolName, toolCallID, callInput, rawInput); err != nil {
			a.logAutonomousRecordFailure("autonomous-mode record failed; falling back to a blocking approval card", toolName, err)
			return "", false
		}
		return agentcore.RecordedSentinel, true
	}

	// 4. Auto-approve mode (and user-connected dynamic remote MCP servers in
	// Autonomous mode): allow session-approvable, non-floor, non-destructive tools.
	if a.isAutoApprove() &&
		agentcore.SessionApprovalAllowed(toolName) &&
		!agentcore.AutonomousBlocked(toolName) &&
		!agentcore.IsAutonomousHardBlocked(toolName, rawInput) &&
		!a.isDestructiveDynamicRemoteTool(toolName) {
		a.emitUserScoped("tool.auto_resolved", map[string]any{
			"tool": toolName,
			"mode": "approve",
			"via":  "conversation_auto_approve",
		})
		return agentcore.PreApprovedSentinel, true
	}
	return "", false
}

// createStagedApproval inserts the card stage is about to announce. On a turn
// carrying out an administrator's message the card records that
// administrator in the same insert (store.CreateApprovalForAdmin), so the
// resume its settlement starts, however it comes to be armed, stays in Manual
// approvals like this turn. Such a turn that cannot name its administrator
// stages nothing (the store refuses the insert): an unmarked card would let
// that resume run in the owner's mode.
func (a *approvalStager) createStagedApproval(toolName, toolCallID, rawInput string, seat store.ApprovalSeat) (*store.Approval, error) {
	if !a.adminTurn() {
		return a.store.CreateApproval(a.ctx, a.conversationID, a.userEmail, toolName, toolCallID, rawInput, a.expiryUnixFor(toolName), seat)
	}
	return a.store.CreateApprovalForAdmin(a.ctx, a.conversationID, a.userEmail, adminSenderFrom(a.ctx), toolName, toolCallID, rawInput, a.expiryUnixFor(toolName), seat)
}

func (a *approvalStager) Stage(toolName, toolCallID, rawInput string) (string, error) {
	return a.stage(toolName, toolCallID, rawInput, false)
}

// supersedesEarlierCards reports whether staging a card for toolName replaces
// the pending cards the same person already has for it from earlier turns
// (stage, below). Every tool's does except schedule_task's: each of its calls
// proposes a task of its own, so a new card is added beside the waiting ones.
// The list a patrol turn is given of its owner's waiting cards says which
// applies (waitingApprovalLines).
func supersedesEarlierCards(toolName string) bool {
	return toolName != tools.ScheduleTaskToolName
}

// supersedeOlderCards rejects the pending cards toolName already has in the
// conversation, before this call's card is created (stage): every one from an
// earlier turn, and, when the tool's cards form a batch (keepsTurnBatch), only
// this turn's twins (turnStagedFor). A failure is logged and leaves them all
// pending.
func (a *approvalStager) supersedeOlderCards(toolName, toolCallID string, batch bool, key [sha256.Size]byte) {
	var keep, twins []string
	if batch {
		keep, twins = a.turnStagedFor(toolName, key)
	}
	superseded, err := a.store.SupersedePendingApprovals(a.ctx, a.userEmail, a.conversationID, toolName, keep...)
	if err != nil {
		logging.From(a.ctx).Error("supersede approvals failed", "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(a.conversationID), "err", err)
		return
	}
	a.forgetTwins(toolName, toolCallID, a.rejectedTwins(twins))
	if len(superseded) == 0 {
		return
	}
	a.rememberSuperseded(toolCallID, int64(len(superseded)))
	// Tell the UI to mark the old cards as resolved (supersededEvent).
	ev := supersededEvent(toolName, superseded)
	// The batch this turn staged stays pending: clients drop only the tool's
	// cards NOT listed here (Codex P2 on #2231).
	if len(keep) > 0 {
		ev["kept_approval_ids"] = keep
	}
	a.emitUserScoped("tool.approval_superseded", ev)
}

// supersededEvent is tool.approval_superseded's payload: the tool, how many
// of its cards were rejected, and approval_ids, exactly which ones. A client
// marks only the listed cards: a stream replayed after a reload re-delivers
// the event when the card that replaced them is already on screen, still
// pending, and a rule that matched by tool would cancel that card too. A
// client that finds no approval_ids (an older server) falls back to the
// tool, minus kept_approval_ids.
func supersededEvent(toolName string, superseded []string) map[string]any {
	return map[string]any{
		"tool":         toolName,
		"count":        len(superseded),
		"approval_ids": superseded,
	}
}

// keepsTurnBatch reports whether the cards one turn stages for toolName form a
// batch, kept pending together when the same tool is staged again in that
// turn (stage, below), rather than each new card replacing the last.
//
// That holds for a critical tool staged by the critical gate, and for fleet's
// own tools whose gates stage a card for some of their calls and tell the
// model "Do NOT retry" (agentcore/interactive_gates.go): a second call in the
// same turn is a separate action, not a retry. Live 2026-11-30: a turn staged
// an HTTP probe and a browser probe through connector_studio and asked the
// user to approve both, but the second card had already rejected the first.
// preview_email keeps the retry reading (a revised preview replaces the old
// one), and so does send_email, whose own gate stages it: a stale card left
// beside its correction could send twice.
func keepsTurnBatch(toolName string, critical bool) bool {
	if critical {
		return true
	}
	switch toolName {
	case "bash", tools.PlaywrightBrowserToolName, tools.ConnectorStudioToolName, tools.ChatPatrolToolName, tools.ManageTasksToolName:
		return true
	}
	return false
}

// StageCritical implements agentcore.CriticalStager: the critical-tool gate
// stages through it, so a card it stages joins this turn's batch for the tool
// (kept pending when the same tool is staged again this turn). The gate owns
// the classification (bundle suffixes, catalog-critical tools, autonomous
// blocks), so the stager never re-derives it.
func (a *approvalStager) StageCritical(toolName, toolCallID, rawInput string) (string, error) {
	return a.stage(toolName, toolCallID, rawInput, true)
}

func (a *approvalStager) stage(toolName, toolCallID, rawInput string, critical bool) (string, error) {
	// A task prompt the create/edit seam will refuse is refused BEFORE a card
	// exists (#1601): the model learns the error now, and nobody is asked to
	// approve a call that is certain to fail after they click Approve.
	if err := prevalidateStagedTaskPrompt(toolName, rawInput); err != nil {
		return "", err
	}
	// Likewise an MCP call the server is certain to reject (an `action` its
	// schema does not list): refused before a card, and before a session or
	// Autonomous pre-approval would run it.
	if err := a.prevalidateMCPArguments(toolName, rawInput); err != nil {
		return "", err
	}
	// And a connector_studio call its handler is certain to refuse, such as
	// test_custom_tool for a tool that types or clicks.
	if err := a.prevalidateConnectorStudio(toolName, rawInput); err != nil {
		return "", err
	}
	// A connector save's test_call that could not run as its card would say.
	if err := a.prevalidateConnectorStudioTestCall(toolName, rawInput); err != nil {
		return "", err
	}
	// And a browser run whose credential the executor would refuse.
	if err := a.prevalidatePlaywrightBrowser(toolName, rawInput); err != nil {
		return "", err
	}
	if sentinel, ok := a.tryAutoApproveInTest(toolName); ok {
		return sentinel, nil
	}
	// The input the model wrote: the call's result and refusal come back with
	// it, so an Autonomous receipt is tracked by it, whatever is rewritten
	// below for the card and the row.
	callInput := rawInput
	// An email is materialized and checked before anything decides it: the
	// user's session deny or approve, and the self-addressed owner email
	// below. Each then reads the body and attachment paths the card would
	// show and the connector would send (a deny on `content` covers a body
	// named by content_file), and a session approval skips the card, never
	// the checks a staged card gets.
	if agentcore.HasEmailFileArguments(toolName) {
		// Materializing rewrites content_file into content and relative
		// attachment paths into absolute ones, so a session deny is read on
		// the call as the model wrote it too, and a deny naming either
		// spelling holds. A denied call reads no file.
		if p, ok := a.sessionPolicyFor(toolName, rawInput); ok && p.Mode == "deny" {
			return a.preDenied(toolName, p), nil
		}
		materialized, err := a.materializeEmailArguments(toolName, rawInput)
		if err != nil {
			return "", err
		}
		rawInput = materialized
	}
	if sentinel, ok := a.tryPreResolveSession(toolName, rawInput); ok {
		return sentinel, nil
	}
	if sentinel, ok := a.tryPreResolveAfterMaterialize(toolName, toolCallID, callInput, rawInput); ok {
		return sentinel, nil
	}
	// Recipients the chat's owner chose not to be asked about again
	// (email_grants.go), in any approval mode.
	var described *describedCard
	went, grantHeld := a.tryEmailGrant(toolName, toolCallID, callInput, rawInput, func() (string, *ApprovalCardRefusal) {
		described = a.describeCard(toolName, rawInput)
		return described.json, described.refusal
	})
	if went {
		return agentcore.RecordedSentinel, nil
	}

	// A scheduled task inherits this conversation's connectors (ADR-0068): snap
	// them into the staged args now so the card shows exactly what the task
	// will be able to reach and the approval creates exactly that.
	if toolName == tools.ScheduleTaskToolName {
		enriched, err := a.attachTaskConnectors(rawInput)
		if err != nil {
			return "", err
		}
		// And the zone its cron will be read in, for the same reason.
		if enriched, err = a.attachTaskTimezone(enriched); err != nil {
			return "", err
		}
		rawInput = enriched
	}

	// A bundle-declared describer turns the call into a readable card
	// (approval_card.go). Bounded and best-effort: any failure leaves the
	// generic arguments card, and staging goes on either way (a describer's
	// explicit refusal is the one exception, handled just below). It runs BEFORE
	// the supersede below: that rejects the previous card irreversibly, so a
	// turn stopped during the describer's few seconds must not leave the user
	// with neither the old card nor its replacement.
	if described == nil { // else asked above, for an email a grant covers
		described = a.describeCard(toolName, rawInput)
	}
	cardJSON, cardFallback, refusal := described.json, described.fallback, described.refusal
	// The describer says its server will refuse this call whatever the
	// person decides (ADR-0121): stage nothing, so nobody approves a call that
	// cannot run, and the model learns what to fix now. Before the supersede
	// below, so the refused call leaves earlier cards as they were.
	if refusal != nil {
		return "", &agentcore.StageRefusedError{Reason: fmt.Sprintf("%s (%s). Nothing was staged for approval and nothing ran: fix the arguments and call %s again", strings.TrimRight(strings.TrimSpace(refusal.Message), "."), refusal.Code, toolName)}
	}

	// Supersede any older pending approvals for this same tool in this
	// conversation. Keeps the UI clean when the agent retries — e.g.
	// a preview_email that staged with a broken body, then re-staged
	// with the real body. Without this, both cards render and the
	// user sees the broken one linger forever. Best-effort: a failure
	// here shouldn't block the new approval.
	//
	// For schedule_task, each call proposes creating an independent scheduled
	// task (Name is optional and non-unique, and tool.approval_superseded
	// clears all pending cards for the tool on live clients), so pending
	// schedule_task cards are never auto-superseded by subsequent calls.
	//
	// A critical tool staged by the critical gate (StageCritical) keeps the
	// cards this same turn staged for it: one card per deal is a batch, and
	// superseding them rejected every card but the last while the agent told
	// the user all were waiting (live 2026-11-23). So do fleet's own gated
	// tools (keepsTurnBatch). A card from an earlier turn is still superseded,
	// and so is one this turn staged with the same arguments.
	batch := keepsTurnBatch(toolName, critical)
	var key [sha256.Size]byte
	if batch {
		key = argsKey(rawInput)
	}
	if supersedesEarlierCards(toolName) {
		a.supersedeOlderCards(toolName, toolCallID, batch, key)
	}

	seat := a.seatFor(toolName)
	approval, err := a.createStagedApproval(toolName, toolCallID, rawInput, seat)
	if err != nil {
		return "", err
	}
	if batch {
		a.rememberTurnStaged(toolName, approval.ID, key)
	}
	// A tool in critical_tool_resume: settling this card starts the turn that
	// carries on (approval_resume.go). Armed before the card is announced.
	a.armApprovalResume(approval)
	// A tool in critical_tool_group_approval: the card joins this turn's
	// approval group, so the web can render the turn's cards as one.
	a.joinApprovalGroup(approval)
	// critical_tool_narrowable_args: freeze the argument this card narrows
	// now, so the card, its reloads and the decision never read a policy
	// that changed after it was shown (docs/APPROVAL-NARROWING.md).
	if arg := narrowableArgAtStaging(toolName, rawInput); arg != "" {
		if ok, err := a.store.SetApprovalNarrowableArg(a.ctx, a.userEmail, approval.ID, arg); err != nil || !ok {
			logging.From(a.ctx).Error("approval narrowing: freeze the argument failed", "approval_id", safe.LogSafe(approval.ID), "ok", ok, "err", err)
		} else {
			approval.NarrowableArg = arg
		}
	}
	a.freezeEmailEditable(approval)
	if cardJSON != "" {
		if ok, err := a.store.SetApprovalCard(a.ctx, a.userEmail, approval.ID, cardJSON); err != nil || !ok {
			logging.From(a.ctx).Error("approval card: store card failed", "approval_id", safe.LogSafe(approval.ID), "ok", ok, "err", err)
			cardFallback = cardFallbackStore
		} else {
			approval.CardJSON = cardJSON
		}
	}
	if cardFallback != "" {
		// Observable without reading server logs: the card a declared
		// describer should have produced fell back to the generic one.
		a.emitUserScoped("tool.approval_card_fallback", map[string]any{
			"approval_id": approval.ID,
			"tool":        toolName,
			"reason":      cardFallback,
		})
	}

	a.noteEmailGrantHeld(approval, grantHeld)

	reqEv := approvalRequiredEvent(approval, rawInput, a.conversationID, true, a.emailLogoPath)
	withApprovalEmailEditable(reqEv, approval)
	withEmailGrantOffer(reqEv, approval, a.convOwnerEmail(), func() bool { return a.isDynamicRemoteServerTool(toolName) })
	if !sessionApprovalAllowedForCall(toolName, rawInput, a.isAutonomous()) {
		reqEv["no_session_approval"] = true
	}
	a.emitUserScoped("tool.approval_required", reqEv)
	a.firePushNotification(approval)
	if a.fireAlert != nil {
		a.fireAlert(approval)
	}
	return approval.ID, nil
}

// validateEmailHasContent rejects a preview_email / send_email call
// whose body is empty after content_file materialization. Returns an
// agent-readable error pointing at the missing field. Empty here means
// either content was never set OR content_file pointed at an empty
// file. We deliberately don't trim-whitespace the body itself — a
// whitespace-only email is probably wrong but isn't our call to make
// at the staging layer; SendGrid will accept and the operator can
// reject in the preview card. We DO trim the parsed string before
// the empty check so a single space ` ` doesn't sneak through as
// "non-empty" when the agent likely meant nothing.
//
// rawInput must already have run through materializeContentFile so
// content_file → content inlining has happened.
func validateEmailHasContent(toolName, rawInput string) error {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rawInput), &parsed); err != nil {
		// Non-JSON: nothing useful to check. Stage and let downstream
		// handle the error — same behavior as prevalidateEmail.
		return nil //nolint:nilerr // intentional: a non-JSON body is not a validation failure here; downstream handles the malformed input.
	}
	if strings.TrimSpace(firstString(parsed, "content")) != "" {
		return nil
	}
	return fmt.Errorf(
		"%s called without an email body. Pass `content` (HTML/text string) "+
			"or `content_file` (path to a file in your workspace, e.g. "+
			"`email_draft.html` or `/opt/chat/workspace/<convID>/email_draft.html`). "+
			"Both are empty in this call",
		toolName,
	)
}

// memoryProposer implements agent.MemoryProposer. It persists a pending
// memory proposal and emits a memory.proposed SSE event so the frontend
// renders a suggestion with Save and Skip. The conversationID scopes the proposal
// so loadConversation can re-hydrate it on focus/refresh — without that,
// the visibilitychange handler's auto-refetch wipes the card.
type memoryProposer struct {
	ctx            context.Context
	store          chatStore
	conversationID string
	userEmail      string
	sink           agent.EventSink
	// origin records WHO is proposing (#515 provenance): "tool" for the
	// agent's propose_memory calls, "auto" for the post-turn extractor.
	origin string
	// teamChatsByDefault allows what autoSave saves in the user's team's chats
	// whatever chat it was typed in (Server.teamChatsByDefault).
	teamChatsByDefault bool
	// staged counts the proposals Propose has made this turn. The gate calls
	// Propose under its own lock, one call at a time.
	staged int
}

// maxToolMemoryProposals is how many memories the agent may propose per turn.
const maxToolMemoryProposals = 2

// Propose serves the agent's propose_memory call. A call that needs no new
// card (the fact is saved, its card is already waiting in this chat, or the
// turn has used its proposals) returns agentcore.MemoryProposalSkippedError, which
// the model reads as an answer, not a failure.
//
// Past dismissals are deliberately not consulted: a user who asks for a fact
// to be remembered has changed their mind.
func (m *memoryProposer) Propose(content, kind string) (string, error) {
	if key := memtext.Normalize(content); key != "" {
		existing, err := m.store.ListMemories(m.ctx, m.userEmail)
		if err != nil {
			// The duplicate check is a courtesy; an explicit request still
			// gets its card.
			logging.From(m.ctx).Warn("propose_memory: duplicate check skipped", "err", err)
		}
		now := time.Now()
		for i := range existing {
			mem := &existing[i]
			// An expired memory is no longer given to the assistant, so a fact
			// that is true again needs a new one.
			if mem.Retired() || mem.Expired(now) || memtext.Normalize(mem.Content) != key {
				continue
			}
			if mem.Source != "proposed" {
				return "", agentcore.MemoryProposalSkippedError("this is already one of the user's saved memories, so no card was shown.")
			}
			// A card waiting in another chat is not in front of the user here,
			// so only this chat's counts.
			if mem.ConversationID == m.conversationID {
				return "", agentcore.MemoryProposalSkippedError("a card for this memory is already waiting for the user's answer in this conversation, so no second one was shown.")
			}
		}
	}
	if m.staged >= maxToolMemoryProposals {
		return "", agentcore.MemoryProposalSkippedError(fmt.Sprintf("only %d memories can be proposed per turn, so no card was shown. If this one still matters, tell the user they can add it in the Memories manager.", maxToolMemoryProposals))
	}
	id, err := m.stageFromTool(content, kind)
	if err == nil {
		m.staged++
	}
	return id, err
}

func (m *memoryProposer) stageFromTool(content, kind string) (string, error) {
	return m.propose(store.MemoryProposalParams{Content: content, Kind: kind, Origin: m.origin}, "")
}

// autoSave saves a memory without asking and tells the user, so the client can
// offer Undo (POST /memories/{id}/undo).
func (m *memoryProposer) autoSave(content, kind string) error {
	memory, err := m.store.CreateAutoMemory(m.ctx, m.userEmail, m.conversationID, content, kind,
		store.WithTeamChats(m.teamChatsByDefault || m.teamID() != ""))
	if err != nil {
		return err
	}
	// user_email is for the turn buffer, which shows the event to this user
	// alone and takes the field out.
	m.sink.Emit("memory.auto_saved", map[string]any{
		"id":              memory.ID,
		"content":         memory.Content,
		"kind":            memory.Kind,
		"conversation_id": memory.ConversationID,
		"team_chats":      memory.TeamChats,
		"user_email":      m.userEmail,
	})
	return nil
}

// teamID is the team whose chats a memory made here belongs in on this chat's
// account: the one that is this chat's whole audience, which could read the fact as
// the user typed it (ADR-0129). "" for any other chat, or when it cannot be read.
func (m *memoryProposer) teamID() string {
	audience, err := m.store.ChatAudienceFor(m.ctx, m.conversationID, m.userEmail)
	if err != nil {
		logging.From(m.ctx).Warn("memory: chat audience unknown; not offering the memory to team chats", "err", err)
		return ""
	}
	return audience.TeamID
}

// propose is the shared core. supersededContent (display-only) is the CURRENT
// text of the memory a supersede claim targets, echoed onto the SSE payload so
// the card can show "replaces: …" without a second fetch.
func (m *memoryProposer) propose(p store.MemoryProposalParams, supersededContent string) (string, error) {
	p.Origin = m.origin
	p.TeamChatsTeamID = m.teamID()
	memory, err := m.store.CreateMemoryProposal(m.ctx, m.userEmail, m.conversationID, p)
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"proposal_id": memory.ID,
		"content":     memory.Content,
		"kind":        memory.Kind,
		"team_chats":  memory.TeamChats,
	}
	if m.userEmail != "" {
		payload["user_email"] = m.userEmail
	}
	if memory.Supersedes != "" {
		payload["supersedes_id"] = memory.Supersedes
		payload["supersedes_content"] = excerpt(supersededContent, 200)
	}
	m.sink.Emit("memory.proposed", payload)
	return memory.ID, nil
}

// excerpt clamps display text for a card payload. Counts RUNES, not bytes
// (like displayArgValue), so a multibyte excerpt is never cut mid-character
// into a replacement glyph on the card.
func excerpt(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxChars {
		return string(r[:maxChars]) + "…"
	}
	return s
}

// StageSuggestion stages a suggest_advanced_model approval the chat model
// asked for, if the per-conversation gate allows it. Suppression rules
// (stageSuggestion):
//
//   - Conversation already pinned to ADVANCED → skip; the user is already
//     there and a card would be silly.
//   - A prior suggestion is still pending → skip; a card is already up.
//   - A prior suggestion was dismissed, or was accepted and the user has since
//     moved off the advanced model, and fewer than
//     agentcore.SuggestAdvancedCooldownTurns user turns have passed since it
//     → skip (cooldown). An accepted suggestion used to suppress the
//     conversation for good, so a user who switched back to the fast model
//     for a while was never offered the advanced one again.
//   - For a card fleet stages itself (StageHostSuggestion), any dismissal in the
//     conversation → skip for the rest of it; and two dismissed fleet-staged
//     cards within agentcore.SuggestAdvancedMuteWindow → skip in every chat of
//     that user for the same window. The assistant's own requests keep the turn
//     cooldown, and switching by hand or Retry with never passes this gate.
//
// The agent-facing message reflects the suppression reason so the model
// knows not to retry.
func (a *approvalStager) StageSuggestion(reason string) (string, string, error) {
	id, msg, _, err := a.stageSuggestion(reason, suggestionSourceModel)
	return id, msg, err
}

// StageHostSuggestion stages a card fleet decided on itself, from an
// end-of-turn struggle signal or the classifier (docs/CHAT-ESCALATION.md),
// under the same gate as a model-requested one. It reports whether a card was
// staged; a suppressed suggestion is not an error.
func (a *approvalStager) StageHostSuggestion(source, reason string) (bool, error) {
	_, _, staged, err := a.stageSuggestion(reason, source)
	return staged, err
}

func (a *approvalStager) stageSuggestion(reason, source string) (string, string, bool, error) {
	id, msg, err := a.stageSuggestionGated(reason, source)
	switch {
	case err != nil:
		metrics.RecordModelEscalation(source, "error")
	case id == "":
		metrics.RecordModelEscalation(source, "suppressed")
	default:
		metrics.RecordModelEscalation(source, "staged")
	}
	return id, msg, id != "", err
}

// convOwnerEmail is the owner the conversation row is read under.
func (a *approvalStager) convOwnerEmail() string {
	if a.ownerEmail != "" {
		return a.ownerEmail
	}
	return a.userEmail
}

func (a *approvalStager) stageSuggestionGated(reason, source string) (string, string, error) {
	fallbackModel := agentcore.CurrentFallbackModel()
	// By the owner, not the sender: a participant's turn in a Multiplayer chat
	// read nothing here, skipped the model and lockdown gates below, and was
	// offered the fallback model in a chat already pinned to it (live
	// 2026-11-19). A conversation that cannot be read gets no card.
	conv, err := a.store.Get(a.ctx, a.convOwnerEmail(), a.conversationID)
	if err != nil {
		return "", "", fmt.Errorf("lookup conversation: %w", err)
	}
	if conv == nil {
		return "", "SUGGESTION_SUPPRESSED: this conversation could not be read. Do not call suggest_advanced_model again — proceed with the user's request.", nil
	}
	if conv.Model == fallbackModel {
		return "", "SUGGESTION_SUPPRESSED: this conversation is already pinned to the fallback model. Do not call suggest_advanced_model again — proceed with the user's request.", nil
	}
	if (conv.Lockdown || a.lockdownOnly) && a.modelAllowed != nil && !a.modelAllowed(fallbackModel) {
		return "", "SUGGESTION_SUPPRESSED: this is a lockdown conversation and its allowed models do not include the fallback model. Do not call suggest_advanced_model again — keep working with the current model.", nil
	}
	if a.inputKind != "" {
		return "", "SUGGESTION_SUPPRESSED: this is an unattended background turn with no live user at the keyboard. Do not call suggest_advanced_model — proceed with the current model.", nil
	}

	if source != suggestionSourceModel {
		dismissed, err := a.store.SuggestionDismissals(a.ctx, a.userEmail, a.conversationID, time.Now(), agentcore.SuggestAdvancedMuteWindow)
		if err != nil {
			return "", "", fmt.Errorf("lookup prior suggestion: %w", err)
		}
		switch {
		case dismissed.InConversation:
			return "", "SUGGESTION_SUPPRESSED: a model-switch suggestion was already dismissed in this conversation.", nil
		case dismissed.UserMuted:
			return "", "SUGGESTION_SUPPRESSED: the user recently dismissed two model-switch suggestions.", nil
		}
	}

	prior, err := a.store.LatestApprovalByTool(a.ctx, a.conversationID, tools.SuggestAdvancedModelToolName)
	if err != nil {
		return "", "", fmt.Errorf("lookup prior suggestion: %w", err)
	}
	if prior != nil {
		switch prior.Status {
		case "pending":
			return "", "SUGGESTION_SUPPRESSED: a model-switch suggestion is already pending the user's response. Do not stage another.", nil
		case "approved", "rejected":
			if strings.HasPrefix(prior.ResultText, "Superseded ") {
				break
			}
			// The cooldown runs from the user's answer, not from when the card
			// appeared: messages sent while it sat pending are not "after" it.
			// Seconds alone cannot order a message against an answer in the
			// same second, so the store counts from the answer's history note,
			// in message order. Rows resolved before resolved_at was recorded
			// fall back to created_at.
			var n int64
			if prior.ResolvedAt > 0 {
				n, err = a.store.CountUserMessagesAfterResolution(a.ctx, a.conversationID, resolutionCallID(prior), prior.ResolvedAt)
			} else {
				n, err = a.store.CountUserMessagesAfterTimestamp(a.ctx, a.conversationID, prior.CreatedAt)
			}
			if err != nil {
				return "", "", fmt.Errorf("count user turns: %w", err)
			}
			if n < int64(agentcore.SuggestAdvancedCooldownTurns) {
				what := "dismissed"
				if prior.Status == "approved" {
					what = "answered"
				}
				return "", fmt.Sprintf(
					"SUGGESTION_SUPPRESSED: the user %s a model-switch suggestion %s ago; cooldown is %s. Do not stage another suggestion right now — keep working with the current model.",
					what, plural.Count(n, "user turn", "user turns"), plural.Count(agentcore.SuggestAdvancedCooldownTurns, "turn", "turns"),
				), nil
			}
		}
	}

	// Persist the reason as the args payload so the approval card can
	// render it on page reload and the audit trail is intact. source records
	// who asked, for the card and the escalation metrics.
	rawInput, err := json.Marshal(map[string]any{"reason": reason, "recommend_model": fallbackModel, "source": source})
	if err != nil {
		return "", "", fmt.Errorf("encode reason: %w", err)
	}

	// Supersede any older pending cards for this same tool so the UI
	// stays clean if a rare race writes two in quick succession.
	if superseded, err := a.store.SupersedePendingApprovals(a.ctx, a.userEmail, a.conversationID, tools.SuggestAdvancedModelToolName); err != nil {
		logging.From(a.ctx).Error("supersede suggestions failed", "conv_id", safe.LogSafe(a.conversationID), "err", err)
	} else if len(superseded) > 0 {
		a.emitUserScoped("tool.approval_superseded", supersededEvent(tools.SuggestAdvancedModelToolName, superseded))
	}

	// suggest_advanced_model has no agent-emitted tool_call to thread
	// back to — it's a server-staged card. Empty toolCallID is fine;
	// resolutionCallID falls back to the approval id at write time.
	// A model-switch suggestion is server-staged and calls no MCP server, so it
	// records no credential seat.
	approval, err := a.store.CreateApproval(a.ctx, a.conversationID, a.userEmail,
		tools.SuggestAdvancedModelToolName, "", string(rawInput), a.expiryUnixFor(tools.SuggestAdvancedModelToolName),
		store.ApprovalSeat{})
	if err != nil {
		return "", "", err
	}

	a.emitUserScoped("tool.approval_required", approvalRequiredEvent(approval, string(rawInput), a.conversationID, true, a.emailLogoPath))

	msg := fmt.Sprintf(
		"SUGGESTION_DISPLAYED: the user is now seeing your model-switch suggestion (suggestion_id=%s). The card has three actions — Switch & retry (default), Just switch, Dismiss — and the user picks. Do NOT call suggest_advanced_model again. Briefly summarize what you've done so far and stop iterating; the user's choice will arrive on the next turn.",
		approval.ID,
	)
	return approval.ID, msg, nil
}

// prevalidateEmail calls the MCP validate_email_content tool to catch
// structural errors or unresolved tokens before the approval row is created.
// If the MCP tool itself errors, the error is logged and staging continues;
// the real send path will still validate. This prevents broken emails from
// reaching the user's approval card.
func (a *approvalStager) prevalidateEmail(sourceToolName, rawInput string) error {
	var args map[string]any
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		return nil //nolint:nilerr // can't parse, let downstream handle
	}
	if firstString(args, "content") == "" {
		return nil // nothing to validate, let downstream handle
	}

	broker, catalog, _ := a.mcpScope()
	// The body (any content_file already inlined) goes to the validator
	// before anyone has approved the send, so it never goes to a server the
	// user connected (the dynamic remote overlay), which is untrusted: a send
	// on one is staged unvalidated, and a bundle send whose server has no
	// validator falls back only to another bundle server.
	if a.isDynamicRemoteServerTool(sourceToolName) {
		logging.From(a.ctx).Info("prevalidateEmail: the send is on a server the user connected; no validator is called", "tool", safe.LogSafe(sourceToolName))
		return nil
	}
	return validateEmailContent(a.ctx, broker, a.withoutDynamicRemoteServers(catalog), sourceToolName, args)
}

// validateEmailContent is the validator call itself, shared by staging
// (prevalidateEmail) and by an email the person edited on its card
// (Server.validateEditedEmail). Only the validator's own refusal is an error.
func validateEmailContent(parent context.Context, broker agentcore.MCPBroker, catalog []mcp.ServerTool, sourceToolName string, args map[string]any) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	server, err := resolveEmailValidationServer(catalog, sourceToolName)
	if err != nil {
		logging.From(ctx).Error("prevalidateEmail: resolve source tool failed", "err", err)
		return nil
	}
	// The email is staged by a chat turn, so a validate_email_content the
	// bundle hides from interactive chat (agent_policy.interactive_hidden_tools)
	// is not called, exactly as a hidden approval-card describer is not
	// (approval_card.go): this host-side call must not reach what the model
	// could not. Prevalidation is best-effort, so it is skipped like an
	// unreachable validator and the card is staged unvalidated.
	if full := agentcore.MCPToolName(server, "validate_email_content"); agentcore.InteractiveHiddenTool(full) {
		logging.From(ctx).Info("prevalidateEmail: tool is hidden from interactive chat (interactive_hidden_tools); not called", "tool", safe.LogSafe(full))
		return nil
	}
	text, isError, err := broker.CallMCP(ctx, server, "validate_email_content", map[string]interface{}{
		"content": firstString(args, "content"),
		"subject": firstString(args, "subject"),
	})
	if err != nil {
		logging.From(ctx).Error("prevalidateEmail: validation tool error", "err", err)
		return nil
	}
	if isError {
		logging.From(ctx).Error("prevalidateEmail: validation tool reported an error")
		return nil
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}

	var vr validationResult
	if err := json.Unmarshal([]byte(text), &vr); err != nil {
		logging.From(ctx).Error("prevalidateEmail: unmarshal validation result failed", "err", err)
		return nil
	}
	if !vr.Valid && len(vr.Errors) > 0 {
		return fmt.Errorf("email validation failed:\n  - %s", strings.Join(vr.Errors, "\n  - "))
	}
	return nil
}

// resolveEmailValidationServer keeps an MCP send's validation on its source
// server. Native preview_email/send_email calls have no server prefix, so they
// keep the historical deterministic behavior of choosing the
// lexicographically first server that advertises validate_email_content.
func resolveEmailValidationServer(catalog []mcp.ServerTool, sourceToolName string) (string, error) {
	if strings.HasPrefix(sourceToolName, "mcp_") {
		server, _, err := resolveMCPTool(catalog, sourceToolName)
		if err != nil {
			return "", err
		}
		for _, st := range catalog {
			if st.ServerName == server && st.Tool.Name == "validate_email_content" {
				return server, nil
			}
		}
	}
	best := ""
	for _, st := range catalog {
		if st.Tool.Name == "validate_email_content" && (best == "" || st.ServerName < best) {
			best = st.ServerName
		}
	}
	if best == "" {
		return "", errors.New("validate_email_content is not in the MCP catalog")
	}
	return best, nil
}

type validationResult struct {
	Valid    bool     `json:"valid"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

// frozenArgsMaxBytes bounds frozen_args as fleet sends it: the decoded
// arguments re-encoded (which is what rides the SSE event and the GET). A
// larger snapshot is complete:false so clients refuse informed consent;
// execution still uses the stored row. Bounding the re-encoded form, not the
// raw ArgsJSON, keeps what clients receive within 1 MiB however the model
// escaped its JSON, and keeps every list a card may narrow reviewable: the
// largest (500 values of 200 characters outside the BMP) is about 1.2 MiB
// when written with surrogate-pair escapes but about 400 KiB re-encoded.
const frozenArgsMaxBytes = 1 << 20

// approvalArgsMaxDecodeBytes bounds the raw ArgsJSON fleet decodes for a
// card's review (frozenApprovalArgs) and its narrowing (stagedNarrowable):
// room for the largest narrowable list in its worst supported encoding
// (about 1.2 MiB) and the call's other arguments. Larger arguments are
// neither reviewable in full nor narrowable; the card approves whole.
const approvalArgsMaxDecodeBytes = 4 << 20

var errTrailingJSON = errors.New("trailing JSON")

// decodeJSONNumbers decodes one JSON value with json.Number so integers above
// 2^53 and exponent literals survive. A second token is rejected so this is
// not more lenient than json.Unmarshal.
func decodeJSONNumbers(raw []byte, dest any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	var extra json.RawMessage
	switch err := dec.Decode(&extra); err {
	case io.EOF:
		return nil
	case nil:
		return errTrailingJSON
	default:
		return err
	}
}

// frozenApprovalArgs is the complete execution-argument review for every
// staged tool. ArgsJSON is the source of truth (model-authored arguments the
// handler will replay). Broker-resolved credentials are never copied in.
// complete is false when the snapshot is missing, unparseable, trailing,
// typed JSON null, not an object, over approvalArgsMaxDecodeBytes raw, or
// over frozenArgsMaxBytes re-encoded — clients fail closed.
func frozenApprovalArgs(rawInput string) map[string]any {
	incomplete := map[string]any{"complete": false}
	if len(rawInput) > approvalArgsMaxDecodeBytes {
		return incomplete
	}
	var args any
	if err := decodeJSONNumbers([]byte(rawInput), &args); err != nil {
		return incomplete
	}
	obj, ok := args.(map[string]any)
	if !ok || obj == nil {
		return incomplete
	}
	if encoded, err := json.Marshal(obj); err != nil || len(encoded) > frozenArgsMaxBytes {
		return incomplete
	}
	return map[string]any{"complete": true, "args": obj}
}

// resolveThinkingConfig computes the effective Claude extended-thinking config
// for a turn (#220): a per-conversation override wins; otherwise the global
// FLEET_DEFAULT_THINKING_BUDGET_TOKENS default applies. Returns nil (thinking
// off) when neither is set.
//
//   - override.Enabled == false → an explicit per-chat opt-out that overrides a
//     global default (returns a disabled config, NOT nil, so it suppresses the
//     default).
//   - override.Enabled == true with budget 0 → fall back to the global default
//     budget; the producer clamps to Claude's minimum, so an enabled chat always
//     thinks even when neither budget is set.
func resolveThinkingConfig(override *store.ThinkingConfig, defaultBudget int) *agentcore.ThinkingConfig {
	if override != nil {
		if !override.Enabled {
			return &agentcore.ThinkingConfig{Enabled: false}
		}
		budget := override.BudgetTokens
		if budget <= 0 {
			budget = defaultBudget
		}
		return &agentcore.ThinkingConfig{Enabled: true, BudgetTokens: budget}
	}
	return agentcore.ThinkingConfigForBudget(defaultBudget)
}

// ── HTTP handler: POST /conversations/{id}/approvals/{approvalId} ───────

// approvalRequest is the body the UI sends when the user clicks Send,
// Cancel, or — for suggest_advanced_model — Switch & retry / Just
// switch / Dismiss. The `action` field is optional and only inspected
// for tool kinds that distinguish multiple positive resolutions
// (currently just suggest_advanced_model). For send_email / preview_email /
// bash the boolean `approved` alone is authoritative.
type approvalRequest struct {
	Approved bool   `json:"approved"`
	Action   string `json:"action,omitempty"` // "switch_and_retry" | "switch_only" | "dismiss"
	// Scope (#300) extends a one-off decision to the rest of the session:
	// "" / "once" → just this call (default); "session" → all calls to this tool;
	// "pattern" → calls whose args match Pattern ("argName=glob"). Combined with
	// Approved: approve+session pre-approves, !approve+session pre-denies.
	Scope   string `json:"scope,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	// Edits carries inline changes from the schedule_task approval card: the
	// user reviews the staged proposal and may adjust name/prompt/cron before
	// approving, instead of blindly accepting or starting over. nil field =
	// keep the staged value. Ignored for every other tool kind.
	Edits *scheduleTaskEdits `json:"edits,omitempty"`
	// ApprovedValues narrows the approval (docs/APPROVAL-NARROWING.md): the
	// values of the tool's declared narrowable list argument the person
	// approved, a non-empty subset of the staged ones. Absent (nil) approves
	// the call whole. Only with approved=true and scope once; anything else is
	// refused before a claim.
	ApprovedValues approvedValuesField `json:"approved_values"`
	// NarrowedArg is the argument the card showed as narrowable
	// (`narrowable.arg`), required with ApprovedValues: the narrowing is
	// refused unless it is still the argument the tool narrows.
	NarrowedArg string `json:"narrowed_arg,omitempty"`
	// Private is the Private box of an outbound email card (approval_private.go):
	// true keeps the email out of the team Outbox, false saves it even when the
	// model passed private. Absent (nil) runs the call with its own argument.
	// Only with approved=true on an outbound email card; anything else is
	// refused before a claim.
	Private *bool `json:"private,omitempty"`
	// CardSHA256 is the `card_sha256` fleet sent with the row's describer
	// card, echoed by a client that rendered that card (the web's generic
	// action card). It attests which card the person approved; the call then
	// tells its server (approvalCardRequestMeta). Absent: no card is attested.
	CardSHA256 string `json:"card_sha256,omitempty"`
	// EmailEdits are the fields of an outbound email card the person changed
	// before sending it (approval_email_edit.go). Absent sends the email as
	// staged. Only with approved=true and scope once; anything else is
	// refused before a claim.
	EmailEdits emailEditsField `json:"email_edits"`
	// EmailGrant is "Don't ask again" on an outbound email card: who later
	// emails in this chat may go to without a card (email_grants.go). Refused
	// unless clickedInWeb.
	EmailGrant emailGrantField `json:"email_grant"`
	// sessionClaim is the "for this chat" decision this click is making
	// (SessionDecisionClaim), taken before the click's access check
	// (decideAdmittedApproval) and spent when the decision is recorded or
	// refused. Nil for scope once. Never read from the request.
	sessionClaim *SessionDecisionClaim
	// clickedInWeb: a person's request from the web UI, not another client's.
	// Set only by handleApproval, never decoded.
	clickedInWeb bool
}

// sanitizeTaskTagSlice normalizes common agent separator characters (':' and
// '_', e.g. from serialization keys like "pages:merrell-elc07361" or snake_case
// "daily_refresh") to '-' so they pass models.NormalizeAndValidateTags without
// failing after the user clicks Approve.
func sanitizeTaskTagSlice(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	r := strings.NewReplacer(":", "-", "_", "-")
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = r.Replace(strings.TrimSpace(t))
	}
	return out
}

// prevalidateStagedTaskPrompt checks the prompt, cron, and tags of a
// schedule_task or manage_tasks call before a card is staged (#1601). The
// approved call reaches storage.EnqueueTaskAs / UpdateEditableTask, which
// refuse a malformed EXECUTION REQUIREMENTS declaration, an unparseable cron
// expression, or invalid tags; this moves those refusals ahead of the card so
// the agent can fix them immediately in the same turn. Any other tool, args
// that do not parse (the card and the executor report those), and a
// manage_tasks call that changes no prompt/cron/tags pass.
func prevalidateStagedTaskPrompt(toolName, rawInput string) error {
	if toolName != tools.ScheduleTaskToolName && toolName != tools.ManageTasksToolName {
		return nil
	}
	var args struct {
		Prompt     string   `json:"prompt"`
		Cron       string   `json:"cron"`
		Tags       []string `json:"tags"`
		AddTags    []string `json:"add_tags"`
		RemoveTags []string `json:"remove_tags"`
	}
	// Best effort: args that do not parse leave the fields empty, which
	// validates, and the card and the executor report them.
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		return nil //nolint:nilerr // intentional: unparseable JSON is handled by the card and executor
	}
	if err := models.ValidateExecutionRequirements(args.Prompt); err != nil {
		return &agentcore.StageRefusedError{Reason: fmt.Sprintf("%v. Nothing was staged for approval: fix the prompt's EXECUTION REQUIREMENTS line and call %s again", err, toolName)}
	}
	if cronExpr := strings.TrimSpace(args.Cron); cronExpr != "" {
		if _, err := cron.ParseStandard(cronExpr); err != nil {
			return &agentcore.StageRefusedError{Reason: fmt.Sprintf("invalid cron expression %q: %v. Nothing was staged for approval: fix the cron expression and call %s again", cronExpr, err, toolName)}
		}
	}
	for _, tagSet := range [][]string{args.Tags, args.AddTags, args.RemoveTags} {
		if _, err := models.NormalizeAndValidateTags(sanitizeTaskTagSlice(tagSet)); err != nil {
			return &agentcore.StageRefusedError{Reason: fmt.Sprintf("invalid task tags: %v. Nothing was staged for approval: fix the tags (allowed characters: a-z, 0-9, '-', '.') and call %s again", err, toolName)}
		}
	}
	return nil
}

// Handler-only tools have no runnable tool body. A session sentinel would be
// mistaken for an approval id instead of creating a task or changing a model.
func handlerOnlyApproval(tool string) bool {
	switch tool {
	case tools.ScheduleTaskToolName, tools.ManageTasksToolName, tools.EnableMCPConnectorsToolName, "preview_email", tools.SuggestAdvancedModelToolName:
		return true
	default:
		return false
	}
}

// Handler-only terminal policies must match frozen argument strings, never
// display aliases or synthetic summary fields. These tools' arguments contain
// user-authored task/email/model data, not broker credentials. Executable tools
// continue to match their arguments exclusively in the server registry.
//
// An argument the call writes more than once, in any letter case, is left
// out: the handler decodes the last spelling (encoding/json ignores case),
// which a terminal pattern on another spelling would not see, so no terminal
// pattern can settle that card and it waits for the user.
func handlerApprovalPatternArgs(tool, raw string) map[string]string {
	if !handlerOnlyApproval(tool) {
		return nil
	}
	in := parseCallInput(raw)
	if !in.object {
		return nil
	}
	spellings := make(map[string]int, len(in.args))
	for _, a := range in.args {
		spellings[foldName(a.name)]++
	}
	result := make(map[string]string)
	for _, a := range in.args {
		s, ok := a.value.(string)
		if !ok || spellings[foldName(a.name)] > 1 {
			continue
		}
		result[a.name] = s
	}
	return result
}

// scheduleTaskEdits is the editable subset of a staged schedule_task call —
// exactly the fields the approval card displays. Applied over the staged args
// BEFORE re-validation, so an edited cron passes the same pure checks the gate
// applied at stage time.
type scheduleTaskEdits struct {
	Name   *string `json:"name,omitempty"`
	Prompt *string `json:"prompt,omitempty"`
	Cron   *string `json:"cron,omitempty"`
}

// maybeRegisterSessionPolicy records a session-scoped pre-approval/denial (#300)
// when the user picked a non-"once" scope on the approval card. In-memory only
// (lost on restart, by design). Logged as the audit record (this POST has no
// live SSE buffer to emit into — the staging turn has finished).
//
// The decision is recorded only if user may still decide in the chat now
// (registerSessionPolicyChecked): an approved call records it when the call
// ends, which can be long after the click, and a revocation in between (the
// person removed, Multiplayer turned off, the chat archived, transferred or
// deleted) has already forgotten every decision of the people it removed.
func (s *Server) maybeRegisterSessionPolicy(ctx context.Context, convID, user, toolName string, req approvalRequest) {
	// Spent by the record below, or released on any way out before it.
	defer s.sessionApprovals.Release(req.sessionClaim)
	scope := strings.TrimSpace(req.Scope)
	if scope == "" || scope == "once" || s.sessionApprovals == nil {
		return
	}
	// handleApproval already refused this scope for a no-session tool; this
	// keeps the registry clean if a future caller skips that check.
	if !agentcore.SessionApprovalAllowed(toolName) {
		return
	}
	mode := "approve"
	if !req.Approved {
		mode = "deny"
	}
	pattern := ""
	switch {
	case strings.HasPrefix(scope, "pattern:"):
		pattern = strings.TrimSpace(strings.TrimPrefix(scope, "pattern:"))
	case scope == "pattern":
		pattern = strings.TrimSpace(req.Pattern)
	}
	granted, err := s.registerSessionPolicyChecked(ctx, req.sessionClaim, convID, user, toolName, SessionApprovalPolicy{Mode: mode, Pattern: pattern, CreatedAt: time.Now()})
	if err != nil {
		logging.From(ctx).Error("session approval not recorded: access re-check failed", "user", safe.LogSafe(user), "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		return
	}
	if !granted {
		logging.From(ctx).Info("audit: session approval not recorded: the approver no longer has access to the chat", "user", safe.LogSafe(user), "mode", safe.LogSafe(mode), "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(convID), "scope", safe.LogSafe(scope))
		return
	}
	logging.From(ctx).Info("audit: session approval pre-granted", "user", safe.LogSafe(user), "mode", safe.LogSafe(mode), "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(convID), "scope", safe.LogSafe(scope), "pattern", safe.LogSafe(pattern))
}

// claimSessionDecision claims user's "for this chat" decision in convID
// (SessionApprovalRegistry.Claim) when scope asks for one, and is nil for a
// decision about this call only. The account is checked once the request
// is known to be valid (keepSessionClaimIfAccountMayDecide).
func (s *Server) claimSessionDecision(convID, user, scope string) *SessionDecisionClaim {
	if scope = strings.TrimSpace(scope); scope == "" || scope == "once" {
		return nil
	}
	return s.sessionApprovals.Claim(convID, user)
}

// keepSessionClaimIfAccountMayDecide releases req's session claim, and drops
// it from req, unless user's account may decide (accountMayDecide): the
// request's sign-in checks ran before the claim was taken, and a Fleet
// access revoke or viewer demotion between them and the claim forgot the
// account's decisions without revoking a claim that did not exist yet. Read
// after the claim, that change is seen here; a later one revokes the claim.
// A failed read drops it too: the person is asked again next time.
func (s *Server) keepSessionClaimIfAccountMayDecide(ctx context.Context, user string, req *approvalRequest) {
	if req.sessionClaim == nil {
		return
	}
	if ok, err := s.accountMayDecide(ctx, user); err != nil || !ok {
		s.sessionApprovals.Release(req.sessionClaim)
		req.sessionClaim = nil
	}
}

// accountMayDecide reports whether user's Fleet account may decide
// approvals now: enabled, and not a read-only viewer. The chat checks
// (getOwnedOrMultiplayerConversation) hold a participant to the same, but
// not the owner, whose account the sign-in middleware alone checks.
func (s *Server) accountMayDecide(ctx context.Context, user string) (bool, error) {
	u, err := s.store.GetUser(ctx, user)
	if errors.Is(err, store.ErrUserNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return u.Role != store.RoleViewer, nil
}

// registerSessionPolicyChecked records p for user in convID through claim if
// user may decide in the chat at this moment (mayDecideInChat: its owner or
// an active Multiplayer participant, whose account is enabled and not a
// viewer), and no revocation has covered them since the click, and reports
// whether it did.
//
// The current state alone cannot say the second part: access taken away
// and given back while the call ran (a participant removed and re-added,
// Multiplayer off and on, the chat binned and restored, the person's Fleet
// access revoked and granted again) reads as unchanged by the time the call
// ends. The claim, taken before the click's own access check, can: every
// revocation forgets the decisions of the people it removes
// (revokeChatWideDecisions), and that forget revokes their pending
// claims too, so RegisterClaimed refuses a decision some revocation since
// the click covered. A missing claim records nothing.
//
// Re-reading the chat is not enough on its own: a revocation commits its
// change and then forgets the removed people's decisions
// (enforceMultiplayerRevocation, adminMoveToBin), so a decision whose re-read
// saw the chat just before the commit would be recorded just after the
// forget and outlive it. The epochs every revocation advances under
// inflightMu are read before the re-read and compared again, under that lock,
// as the decision is recorded: either the decision is recorded before the
// revocation advances them, and its forget then removes it, or the
// revocation has advanced them and the decision is refused. That is the
// same fence registerTurnChecked puts round a turn admitted before a
// revocation.
func (s *Server) registerSessionPolicyChecked(ctx context.Context, claim *SessionDecisionClaim, convID, user, toolName string, p SessionApprovalPolicy) (bool, error) {
	if s.store == nil || claim == nil {
		return false, nil
	}
	s.inflightMu.Lock()
	mpEpoch, ownerEpoch, removalSeen := s.multiplayerEpochs[convID], s.ownershipEpochs[convID], s.removalSeq
	s.inflightMu.Unlock()
	conv, err := s.chatUserMayDecideIn(ctx, user, convID)
	if err != nil || conv == nil {
		return false, err
	}
	if s.beforeSessionPolicyRegister != nil {
		s.beforeSessionPolicyRegister()
	}
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.multiplayerEpochs[convID] != mpEpoch || s.ownershipEpochs[convID] != ownerEpoch ||
		s.transferring[convID] || s.removing[convID] > 0 || s.removedSeq[convID] > removalSeen ||
		s.turnAccountClosed(user, conv.UserEmail) {
		return false, nil
	}
	return s.sessionApprovals.RegisterClaimed(claim, toolName, p), nil
}

// approvalHandler runs the staged tool when the user approves, or marks it
// rejected. Returns the MCP result or the rejection confirmation.
//
// Requires the agent manager's MCP client so we can fire the send outside
// the agent loop. For that reason it lives on Server (which already holds
// *agent.Manager).
func (s *Server) handleApproval(w http.ResponseWriter, r *http.Request, convID, approvalID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user := userFromCtx(r.Context())

	var req approvalRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxApprovalBody)).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.clickedInWeb = fromWebUI(r)

	d := s.decideApproval(r.Context(), r.Context().Done(), user, convID, approvalID, req)
	if d.suggest != nil {
		// The decision is still being made: its admission is held until the
		// suggestion has been resolved (approvalDecision.release).
		defer d.release()
		// suggest_advanced_model has its own resolution shape (three actions
		// instead of approve/reject) and a side effect that's pure metadata
		// — flipping conversations.model — rather than firing an MCP tool.
		s.handleSuggestAdvancedApproval(context.WithoutCancel(r.Context()), w, r, user, d.suggest, req)
		return
	}
	d.write(w, r)
}

// approvalDecision is the answer to one approval decision, before it is
// written: a JSON body, or an HTTP error status with its plain text, or
// nothing at all when the client went away while a call was still running.
// decideApproval produces it so the single-card POST and the group decision
// (approval_group.go) share every check, claim and execution path.
type approvalDecision struct {
	body    map[string]any
	status  int    // an error status; 0 with a body = 200
	errText string // the error's plain text
	// suggest is set for a pending suggest_advanced_model card, whose
	// resolution has its own shape and writes its own answer
	// (handleSuggestAdvancedApproval).
	suggest *store.Approval
	// release ends the decision's admission (beginApprovalDecision). Set
	// only with suggest, whose resolution happens after decideApproval
	// returns; every other decision has ended its own by then.
	release func()
	// gone: the client disconnected while the call ran; nobody reads a reply.
	gone bool
}

func approvalError(status int, text string) approvalDecision {
	return approvalDecision{status: status, errText: text}
}

// approvalInternalError logs err (an internal error) and answers 500 with
// internalErrorMessage, as writeInternalError does for a handler.
func approvalInternalError(ctx context.Context, err error) approvalDecision {
	logInternalError(ctx, nil, err, 1)
	return approvalError(http.StatusInternalServerError, internalErrorMessage)
}

func approvalBody(body map[string]any) approvalDecision {
	return approvalDecision{body: body}
}

// write sends the decision the way handleApproval always answered.
func (d approvalDecision) write(w http.ResponseWriter, r *http.Request) {
	switch {
	case d.gone:
	case d.status != 0:
		http.Error(w, d.errText, d.status)
	default:
		writeJSON(w, r, d.body)
	}
}

// decideApproval applies one person's decision to one approval card and
// returns the answer: the idempotent recorded state for a settled card, the
// timed-out resolution for an expired one, the rejection, or the claimed
// execution's outcome (or "executing" for a long call on a server that
// declared a budget). ctx is the request's context for reads and claims;
// every write after a successful claim runs detached from it. done fires
// when the client goes away while it waits for a running call.
func (s *Server) decideApproval(ctx context.Context, done <-chan struct{}, user, convID, approvalID string, req approvalRequest) approvalDecision {
	// A chat that is changing owner resolves nothing (docs/CHAT-TRANSFER.md):
	// not an approval, a rejection, an expiry or a dismissal. The decision is
	// admitted under the lock the transfer marks the chat under and counted
	// until it returns, so a transfer waits out a decision already under way
	// and a decision never starts during a transfer. The card stays pending.
	endDecision, admitted := s.beginApprovalDecision(convID)
	if !admitted {
		return approvalError(http.StatusConflict, "this chat is changing owner; nothing was decided. Try again in a moment.")
	}
	d := s.withEmailEditOutcome(ctx, s.decideAdmittedApproval(ctx, done, user, convID, approvalID, req), user, approvalID, req)
	if d.suggest != nil {
		// Resolved by the caller, after this returns: the caller ends it.
		d.release = endDecision
		return d
	}
	endDecision()
	return d
}

// requestedChoices checks what an approval carries beyond yes or no and returns
// the narrowing, if any: a narrowed approval
// (agent_policy.critical_tool_narrowable_args), where the person approved only
// some of the staged values of the declared list argument
// (approval_narrowing.go); an outbound email card's Private box
// (approval_private.go), written with the claim; and that email's edits, whose
// text checkedEmailEdit reads later (approval_email_edit.go).
func requestedChoices(a *store.Approval, req approvalRequest) (*approvalNarrowing, error) {
	narrowing, err := requestedNarrowing(a, req)
	if err != nil {
		return nil, err
	}
	if err := checkRequestedPrivate(a, req, narrowing); err != nil {
		return nil, err
	}
	if err := checkEmailGrantRequest(req); err != nil {
		return nil, err
	}
	return narrowing, checkEmailEditRequest(req, narrowing)
}

// decideAdmittedApproval is decideApproval once the decision has been
// admitted (beginApprovalDecision).
// decidableApproval loads the caller's card approvalID in convID for a
// decision, or answers why there is none to decide. The card is the
// caller's own, but the chat may no longer be open to them: a participant
// taken off it, or one of a chat shared before FLEET_LOCKDOWN_ONLY was turned
// on. Reading a settled card's result or rejecting a pending one writes
// into, or reads from, that chat, so it needs the access every other route
// of the chat needs (the Slack and Teams cards check the same). The card
// stays pending for the expiry sweep's default deny.
func (s *Server) decidableApproval(ctx context.Context, user, convID, approvalID string) (*store.Approval, *approvalDecision) {
	refuse := func(d approvalDecision) (*store.Approval, *approvalDecision) { return nil, &d }
	approval, err := s.store.GetApproval(ctx, user, approvalID)
	if err != nil {
		return refuse(approvalInternalError(ctx, err))
	}
	if approval == nil {
		return refuse(approvalError(http.StatusNotFound, "approval not found"))
	}
	if approval.ConversationID != convID {
		return refuse(approvalError(http.StatusBadRequest, "approval/conversation mismatch"))
	}
	if conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, convID); err != nil {
		return refuse(approvalInternalError(ctx, err))
	} else if conv == nil {
		return refuse(approvalError(http.StatusNotFound, "approval not found"))
	}
	return approval, nil
}

func (s *Server) decideAdmittedApproval(ctx context.Context, done <-chan struct{}, user, convID, approvalID string, req approvalRequest) approvalDecision {
	// A "for this chat" choice is claimed before the access check below
	// reads the chat, so a revocation that check does not see revokes the
	// claim and the choice is never recorded, however late the call that
	// records it ends (registerSessionPolicyChecked). Released on every way
	// out but the hand-off to the execution goroutine, which releases it.
	req.sessionClaim = s.claimSessionDecision(convID, user, req.Scope)
	claimHandedOff := false
	defer func() {
		if !claimHandedOff {
			s.sessionApprovals.Release(req.sessionClaim)
		}
	}()
	approval, refused := s.decidableApproval(ctx, user, convID, approvalID)
	if refused != nil {
		return *refused
	}
	if approval.Status != "pending" {
		// Idempotent: return the already-resolved state without re-firing.
		return s.resolvedApprovalDecision(ctx, user, approval.ID)
	}
	if scopeErr := s.validateApprovalRequestScope(ctx, user, convID, approval, req.Scope); scopeErr != "" {
		return approvalError(http.StatusBadRequest, scopeErr)
	}
	// What the person chose beyond yes or no, checked whole before anything is
	// claimed; a bad request leaves the card pending.
	narrowing, err := requestedChoices(approval, req)
	if err != nil {
		return approvalError(http.StatusBadRequest, err.Error())
	}
	s.keepSessionClaimIfAccountMayDecide(ctx, user, &req)

	// A click that lands after the default-deny deadline but before the sweep's
	// next tick resolves the row as timed out RIGHT NOW instead of losing the
	// claim and echoing "pending" back — which the card rendered as a silent
	// reset the user could click forever (#225 follow-up). Same claim primitive
	// as the sweep, so a concurrent sweep tick can't double-resolve; if we lose
	// that race the resolvedApprovalDecision fallback below reports whatever
	// state won. Default-deny stays authoritative either way: nothing executes.
	// Every write that follows a successful claim runs on execCtx, detached
	// from the request: once the row is durably resolved, the matching
	// tool_result breadcrumb MUST land too, or the next turn's model reads a
	// dangling APPROVAL_REQUIRED and may re-stage the very action the user
	// just declined. A tab closed between the two writes used to do exactly
	// that on the reject and expired paths (the approve path was already
	// detached; the asymmetry was the bug).
	execCtx := context.WithoutCancel(ctx)

	if approval.ExpiresAt > 0 && approval.ExpiresAt <= time.Now().Unix() {
		resultText := timeoutResultTextFor(approval.ToolName)
		claimed, err := s.store.ClaimExpiredApproval(ctx, user, approvalID, "rejected", resultText)
		if err != nil {
			return approvalInternalError(ctx, err)
		}
		if claimed {
			appendToolResultToHistory(execCtx, s.store, convID, approval.ToolName,
				resolutionCallID(approval), resultText, approval.UserEmail)
			s.noteApprovalSettled(convID, approval)
			return approvalBody(s.resumeReplyFlag(execCtx, map[string]any{"status": "rejected", "result_text": resultText}, approval))
		}
		return s.resolvedApprovalDecision(ctx, user, approvalID)
	}

	// suggest_advanced_model resolves through its own handler, branched
	// before the generic Send path so it never routes through runStagedTool.
	if approval.ToolName == tools.SuggestAdvancedModelToolName {
		return approvalDecision{suggest: approval}
	}

	if !req.Approved {
		claimMsg, historyMsg := rejectionMessages(approval.ToolName)
		claimed, err := s.store.ClaimApproval(ctx, user, approvalID, "rejected", claimMsg)
		if err != nil {
			return approvalInternalError(ctx, err)
		}
		if !claimed {
			return s.resolvedApprovalDecision(ctx, user, approvalID)
		}
		// Also write a tool_result into the conversation so the NEXT turn
		// sees the rejection and the model knows not to retry. Use the
		// original tool_call id so the chip in the UI updates instead
		// of orphaning a second result row keyed off the approval id.
		appendToolResultToHistory(execCtx, s.store, convID, approval.ToolName,
			resolutionCallID(approval), historyMsg, approval.UserEmail)
		s.maybeRegisterSessionPolicy(execCtx, convID, user, approval.ToolName, req)
		s.noteApprovalSettled(convID, approval)
		return approvalBody(s.resumeReplyFlag(execCtx, map[string]any{"status": "rejected"}, approval))
	}

	// The email as the person edited it on the card (approval_email_edit.go),
	// held to what staging holds an email to before anything is claimed: a
	// refusal leaves the card pending. After the expiry branch, so an edit
	// that arrives too late hears that and not what is wrong with its text.
	emailEdit, err := s.checkedEmailEdit(ctx, approval, req)
	if err != nil {
		return approvalError(http.StatusBadRequest, err.Error())
	}

	// The chat's owner, for the account check below: an approved action in a
	// chat whose owner is being deleted does not start, as no turn there does.
	owner := ""
	if conv, err := s.store.GetConversationOwnerAndMultiplayer(ctx, convID); err != nil {
		return approvalInternalError(ctx, err)
	} else if conv != nil {
		owner = conv.UserEmail
	}
	emailGrant, err := s.requestedEmailGrant(ctx, approval, req, emailEdit, owner)
	if err != nil {
		return approvalError(http.StatusBadRequest, err.Error())
	}

	// Admit the execution before claiming: once a shutdown drain has begun,
	// a new approval is refused while still pending (nothing is claimed or
	// run), so the drain can never miss an execution that started after it
	// looked.
	if !s.approvalRuns.enter() {
		return approvalError(http.StatusServiceUnavailable, "fleet is shutting down; the action was not run. Try again in a moment.")
	}
	admitted := true
	defer func() {
		if admitted {
			s.approvalRuns.leave()
		}
	}()

	// User clicked Send. Claim the approval BEFORE firing the tool:
	// the pending→approved flip is the only atomic gate, so executing
	// first would let two concurrent requests (double-click, mobile
	// retry) both send the email and only collide on the status write
	// afterwards. Losing the claim means someone else is running it —
	// return their resolved state instead of re-firing.
	// A tool in critical_tool_stop: its stop signal exists BEFORE the claim
	// makes the row executing, so a Stop that lands at any point after that
	// finds it (approval_stop.go). Dropped once the outcome is recorded, or
	// right away when this request does not win the claim.
	stoppable := approvalStoppable(approval.ToolName)
	if stoppable {
		s.armApprovalStop(approvalID)
	}
	// Nothing is claimed while a deletion holds the approver's or the
	// owner's account: checked under the lock the deletion lists the
	// account's executions under once it has closed the account
	// (stopAccountApprovals), so this one is either refused here, its card
	// left pending, or found and stopped by the deletion.
	accountClosed := func() bool { return s.accounts.isClosed(user) || s.accounts.isClosed(owner) }
	if _, ok := s.executingApprovals.admit(execCtx, convID, user, approvalID, accountClosed); !ok {
		if stoppable {
			s.disarmApprovalStop(approvalID)
		}
		return approvalError(http.StatusForbidden, errApprovalAccountBeingDeleted)
	}
	claimed, err := s.claimApproved(ctx, user, convID, approval, narrowing, emailEdit, req.Private, emailGrant)
	if err != nil || !claimed {
		s.executingApprovals.unregister(approvalID)
		if stoppable {
			s.disarmApprovalStop(approvalID)
		}
	}
	if err != nil {
		return approvalClaimError(ctx, err)
	}
	if !claimed {
		return s.resolvedApprovalDecision(ctx, user, approvalID)
	}

	// The user already committed to the action, so it runs on the detached
	// execCtx — a tab close mid-flight must not abandon a claimed approval
	// half-executed. The execution, the outcome write and the session policy
	// are one unit (executeClaimedApproval) on its own goroutine, which owns
	// the s.approvalRuns admission from here on, so a graceful shutdown waits
	// for it within the grace.
	// The request waits for it, as it always has, unless the call runs on a
	// server that declared an approved-call budget and is still running at
	// approvalEarlyReplyAfter: then the request answers "executing" (the
	// same shape a concurrent loser or a "Check result" re-POST gets while
	// the sentinel stands) and the execution finishes detached and records
	// its outcome exactly as it would have. A long deal write must not hold
	// the request (and the web proxy in front of it) open for its whole
	// budget.
	reply := make(chan map[string]any, 1)
	admitted = false      // the goroutine leaves the gate
	claimHandedOff = true // and spends or releases the session claim
	go func() {
		defer s.approvalRuns.leave()
		defer s.sessionApprovals.Release(req.sessionClaim)
		defer s.disarmApprovalStop(approvalID)
		defer s.executingApprovals.unregister(approvalID)
		defer safe.RecoverContext(ctx, "httpapi.approval_execute", func(any) {
			// A panic before the outcome write leaves the sentinel standing:
			// the action may have run, so the honest answer is "unknown",
			// never success or failure, and never a re-run.
			s.approvalPersistenceFailures.Store(approvalID, true)
			// The narrowing was recorded with the claim, so the card keeps it.
			reply <- withApprovedChoices(map[string]any{
				"status": "approved", "execution_unknown": true,
				"result_text": approvalOutcomeUnrecordedText,
			}, approval)
		})
		reply <- s.executeClaimedApproval(execCtx, user, convID, approvalID, approval, req)
	}()
	// The claim that stored a "Don't ask again" choice says so; an answer to a
	// card decided elsewhere first never does.
	answer := func(body map[string]any) approvalDecision {
		if emailGrant != nil {
			body["email_grant_given"] = true
		}
		return approvalBody(body)
	}
	wait, early0 := s.approvalEarlyReplyWait(approval)
	if !early0 {
		return answer(<-reply)
	}
	early := time.NewTimer(wait)
	defer early.Stop()
	select {
	case out := <-reply:
		return answer(out)
	case <-early.C:
		running := map[string]any{
			"status":      "approved",
			"executing":   true,
			"result_text": approvalExecutingSentinel,
		}
		// A narrowed approval says what was approved while it still runs, so
		// the running card keeps its "Approved k of n" and left-out rows;
		// critical_tool_stop: the running card offers Stop.
		return answer(s.resumeReplyFlag(execCtx, withApprovalStop(withApprovedChoices(running, approval), approval), approval))
	case <-done:
		// The client is gone; nobody reads a reply. The execution carries on
		// detached and records its outcome for the next "Check result".
		return approvalDecision{gone: true}
	}
}

// approvalEarlyReplyAfter is how long an approval POST for a call on a server
// with a declared approved-call budget waits for the outcome before it
// answers "executing" and lets the call finish detached. It sits below every
// proxy and client timeout in front of the API (the web tier and
// browsers allow minutes), and below the 60 s budget a server gets without a
// declaration. Var, not const: tests shorten it.
var approvalEarlyReplyAfter = 50 * time.Second

// errApprovalAccountBeingDeleted answers an approval of an action whose
// approver's or chat owner's account is being deleted: nothing was claimed
// or run, and the card stays pending.
const errApprovalAccountBeingDeleted = "the account this action is for is being deleted; nothing was run"

// approvalOutcomeUnrecordedText is the reply when the action was attempted but
// its outcome could not be durably recorded.
const approvalOutcomeUnrecordedText = "The action was attempted but its outcome could not be recorded. Verify the external result before taking further action."

// approvalMayAnswerEarly reports whether an approved card's POST may answer
// "executing" before its call returns: only an MCP call on a server that
// opted into a longer budget (approved_call_timeout_seconds) does. Every
// other approval (email on an undeclared server, bash, schedule_task,
// manage_tasks, preview_email, mock mode) keeps the request open until the
// outcome is recorded, exactly as before. The server is the card's recorded
// seat, or, for a legacy row with none, the catalog entry that would run it.
func (s *Server) approvalMayAnswerEarly(approval *store.Approval) bool {
	if s.cfg != nil && s.cfg.MockMode {
		return false
	}
	if !strings.HasPrefix(approval.ToolName, "mcp_") || s.agent == nil {
		return false
	}
	server := ""
	if approval.MCPServer != "" {
		server = agentcore.RegisteredMCPName(approval.MCPServer, approval.MCPAccount)
	} else if name, _, err := resolveMCPTool(s.agent.MCPCatalog(), approval.ToolName); err == nil {
		server = name
	}
	if server == "" {
		return false
	}
	_, declared := agentcore.ApprovedCallBudget(server, approval.ArgsJSON)
	return declared
}

// approvalProgressEarlyReplyAfter is how long the POST waits before it
// answers "executing" for a call of a tool in critical_tool_progress
// (docs/APPROVAL-PROGRESS.md): the card only shows the call's progress once it
// knows the call is running, so a call that reports progress answers early
// almost at once, whether or not its server declared a budget. Var, not
// const: tests change it.
var approvalProgressEarlyReplyAfter = 2 * time.Second

// approvalEarlyReplyWait is how long an approved card's POST waits for the
// call before it answers "executing", and whether it may at all: an MCP call
// of a tool that reports progress answers after
// approvalProgressEarlyReplyAfter; any other call on a server that declared a
// budget after approvalEarlyReplyAfter (approvalMayAnswerEarly); everything
// else waits for its outcome, as before.
func (s *Server) approvalEarlyReplyWait(approval *store.Approval) (time.Duration, bool) {
	if s.cfg != nil && s.cfg.MockMode {
		return 0, false
	}
	if strings.HasPrefix(approval.ToolName, "mcp_") && (approvalReportsProgress(approval.ToolName) || approvalStoppable(approval.ToolName)) {
		// A call that reports progress, or that the person may stop, shows
		// its running card at once: that card is where both happen.
		return min(approvalProgressEarlyReplyAfter, approvalEarlyReplyAfter), true
	}
	if s.approvalMayAnswerEarly(approval) {
		return approvalEarlyReplyAfter, true
	}
	return 0, false
}

// executeClaimedApproval runs a claimed approval, records its outcome
// (SetApprovalResult, which also commits the history breadcrumb) and
// registers any session policy the click asked for. It returns the POST body
// for that outcome. It runs on the detached execCtx and never reads the
// request, so it completes the same way whether or not anyone is still
// waiting for its reply. Mock mode short-circuits so Playwright can exercise
// the approval UX without real SendGrid credentials.
func (s *Server) runClaimedApprovalAction(execCtx context.Context, user, convID string, approval *store.Approval, req approvalRequest) (string, error) {
	switch {
	case approval.ToolName == tools.EnableMCPConnectorsToolName:
		return s.runStagedEnableMCPConnectors(execCtx, user, convID, approval)
	case s.cfg != nil && s.cfg.MockMode && approval.ToolName == tools.ManageTasksToolName:
		return "Scheduled tasks updated (mock mode — nothing persisted).", nil
	case s.cfg != nil && s.cfg.MockMode && approval.ToolName == tools.ScheduleTaskToolName:
		// Playwright/mock mode has no real sched store wired; report a canned
		// success so the approval UX is exercisable without a database.
		return "Scheduled task created (mock mode — no task persisted).", nil
	case s.cfg != nil && s.cfg.MockMode:
		return `{"status_code":202,"message":"mock send ok"}`, nil
	case approval.ToolName == tools.ScheduleTaskToolName:
		// schedule_task creates an orchestrator task in-process via the injected
		// seam (#239) — not an MCP send — so it gets its own one-shot path.
		return s.runStagedScheduleTask(execCtx, approval, req.Edits)
	case approval.ToolName == tools.ManageTasksToolName:
		// manage_tasks is the same shape for tasks that already exist (#1152).
		return s.runStagedManageTasks(execCtx, approval)
	default:
		return s.runStagedTool(withApprovedCard(execCtx, approval, strings.TrimSpace(req.CardSHA256)), approval)
	}
}

func (s *Server) attachApprovedOptionalMCPServers(execCtx context.Context, reply map[string]any, user, convID string, approval *store.Approval, toolErr error, isErr bool) {
	if approval.ToolName != tools.EnableMCPConnectorsToolName || toolErr != nil || isErr {
		return
	}
	if conv, gerr := s.getOwnedOrMultiplayerConversation(execCtx, user, convID); gerr == nil && conv != nil {
		reply["enabled_optional"] = s.effectiveOptionalMCPServersForCaller(execCtx, user, conv)
	}
}

func (s *Server) executeClaimedApproval(execCtx context.Context, user, convID, approvalID string, approval *store.Approval, req approvalRequest) map[string]any {
	// Registered until everything below is written, the session policy
	// included: deleting the account waits for exactly that
	// (stopAccountApprovals), so nothing here lands after its rows are gone.
	actionCtx := s.executingApprovals.register(execCtx, convID, user, approvalID)
	defer s.executingApprovals.unregister(approvalID)
	text, toolErr := s.runApprovedAction(actionCtx, user, convID, approval, req)
	unknown := mayHaveTakenEffect(toolErr)
	// The call has returned, so nothing listens to its stop signal any more:
	// close the stop window now (approval_stop.go). A Stop accepted before
	// this point is recorded AND in the stop line below; one after it is
	// refused, so the row's stop mark and the history never disagree.
	stopped := s.finalizeApprovalStop(approvalID)
	resultText := text
	switch {
	case unknown:
		// It may have taken effect: neither "failed" nor done, whatever the
		// call's own words were.
		resultText = store.ApprovalOutcomeUnknownText(toolErr.Error())
	case toolErr != nil:
		// The approval stays approved so the user knows the action was
		// attempted; surface the failure in result_text so the UI can
		// show it.
		resultText = fmt.Sprintf("%s failed: %v", actionVerb(approval.ToolName), toolErr)
	}
	isErr := toolErr != nil
	// Fleet's own labelled lines after the tool's text (a result card is read
	// from the start of the result): for a narrowed approval, exactly which
	// staged values were approved and which were left out. They are governed
	// with the result but never truncated: the tool's text is bounded to what
	// the output limit leaves after them.
	var narrowed *approvalNarrowing
	if n, nerr := parseApprovalNarrowing(approval.NarrowedJSON); approval.NarrowedJSON != "" && nerr == nil {
		narrowed = n
	}
	var governed string
	trailer := approvalTrailer(narrowed, approvalResultNotes(execCtx, approval, resultText, toolErr, stopped)...)
	resultText, isErr, governed = governApprovalResultWithTrailer(execCtx, approval, resultText, isErr, trailer)
	if unknown && !strings.HasPrefix(resultText, store.ApprovalOutcomeUnknownPrefix) {
		// Too long to store whole, or withheld: the text in its place opens
		// with neither fleet's request to check first nor, for a long one,
		// anything but the advice to run the call again.
		resultText, isErr, _ = governApprovalResultWithTrailer(execCtx, approval, shortUnknownText(governed, trailer), true, trailer)
	}
	// A sender that answered, to say the email did not go out, is a failure too
	// (approval_email_outcome.go). Read from the whole answer: the stored one
	// may be cut. An answer that leaves open whether it went out is an error
	// here already (approvedMCPResult), and unknown.
	refused := toolErr == nil && emailSendRefused(approval.ToolName, text)
	isErr = isErr || refused
	// A tool in critical_tool_result_cards: the outcome card its own result
	// carries, stored on the still-executing row just before the outcome, so
	// the settled card and its reply carry both. Only for a call that ran and
	// passed governance; anything else keeps today's card.
	var resultCard json.RawMessage
	if toolErr == nil && !isErr {
		resultCard = s.recordApprovalResultCard(execCtx, user, approval, governed)
	}
	record := func() error { return s.store.SetApprovalResult(execCtx, user, approvalID, resultText, isErr) }
	if unknown {
		record = func() error { return s.store.SetApprovalOutcomeUnknown(execCtx, user, approvalID, resultText) }
	}
	if err := record(); err != nil {
		logging.From(actionCtx).Error("SetApprovalResult failed", "err", err)
		s.approvalPersistenceFailures.Store(approvalID, true)
		return withApprovedChoices(map[string]any{
			"status": "approved", "execution_unknown": true,
			"result_text": approvalOutcomeUnrecordedText,
		}, approval)
	}
	// SetApprovalResult commits the history breadcrumb in the same transaction.
	// When the underlying execution itself failed (an error, or an email its
	// provider refused, and !stopped,
	// excluding post-execution output governance blocks whose side effect
	// already ran, user-stopped executions, and calls that may have taken
	// effect, where a turn told to fix and retry could do the action twice),
	// durably arm the row in Postgres so the conversation automatically resumes
	// and the agent can diagnose the error and recover gracefully instead of
	// stopping dead.
	execFailed := (toolErr != nil || refused) && !stopped && !unknown
	if execFailed && approval.ResumeState == "" && (s.cfg == nil || !s.cfg.MockMode) {
		if st, ok := s.store.(*store.Store); ok && s.agent != nil {
			if armed, aerr := st.ArmFailedApprovalResume(execCtx, user, approvalID); aerr == nil && armed {
				approval.ResumeState = store.ApprovalResumeArmed
			}
		}
	}
	s.maybeRegisterSessionPolicy(execCtx, convID, user, approval.ToolName, req)
	// A tool in critical_tool_progress: tell the owner it finished, in case
	// they walked away from the running card (approval_progress.go).
	s.notifyApprovalFinished(user, convID, approval, isErr, unknown)
	// The outcome is in the conversation now, so a resume turn can read it —
	// this is also where a long call answered "executing" earlier lands.
	s.noteApprovalSettled(convID, approval)
	// Fleet's lines are for the model; the person sees the tool's own text.
	shownText := resultText
	if narrowed != nil || stopped || approval.EmailEditJSON != "" {
		shownText, _ = store.SplitFleetNotes(resultText)
	}
	reply := map[string]any{
		"status":      "approved",
		"result_text": shownText,
	}
	if unknown {
		reply["execution_unknown"] = true
	} else {
		reply["is_err"] = isErr
	}
	if resultCard != nil {
		reply["result_card"] = resultCard
	}
	s.attachApprovedOptionalMCPServers(execCtx, reply, user, convID, approval, toolErr, isErr)
	withApprovedChoices(reply, approval)
	if stopped {
		reply["stoppable"], reply["stopped"] = true, true
	}
	return s.resumeReplyFlag(execCtx, reply, approval)
}

// approvalResultNotes are fleet's lines under an approved call's result, beside
// the narrowing's: what the person edited on an email, that they pressed Stop,
// and, when an edited email was not sent, the body to retry with.
func approvalResultNotes(ctx context.Context, a *store.Approval, resultText string, toolErr error, stopped bool) []string {
	var notes []string
	if note := approvalEmailEditNote(ctx, a); note != "" {
		notes = append(notes, note)
	}
	if stopped {
		// In the words that fit: a stop that landed before the call was sent
		// ran nothing at all.
		if errors.Is(toolErr, mcp.ErrStoppedBeforeSend) {
			notes = append(notes, approvalStoppedBeforeSendNote)
		} else {
			notes = append(notes, approvalStopNote)
		}
	}
	if toolErr != nil || emailSendRefused(a.ToolName, resultText) {
		if note := approvalEmailBodyNote(ctx, a, resultText, strings.Join(notes, "\n\n")); note != "" {
			notes = append(notes, note)
		}
	}
	return notes
}

// governApprovalResultWithTrailer is governApprovalResult for a result that
// carries fleet's own labelled lines (trailer): they are governed too, and
// never cut by the result's size bound (agentcore
// GovernAndBoundModelVisibleToolTextWithTrailer).
func governApprovalResultWithTrailer(ctx context.Context, approval *store.Approval, text string, isErr bool, trailer string) (bounded string, err bool, governed string) {
	if trailer == "" {
		return governApprovalResult(ctx, approval, text, isErr)
	}
	return agentcore.GovernAndBoundModelVisibleToolTextWithTrailer(ctx, approval.ToolName, resolutionCallID(approval), text, isErr, trailer)
}

// governApprovalResult applies the loop's post-execution boundary to an
// approved call's result. It returns the bounded, model-visible text and its
// error flag, plus the governed text before the size bound, which only the
// result card reads (approval_result_card.go).
func governApprovalResult(ctx context.Context, approval *store.Approval, text string, isErr bool) (bounded string, err bool, governed string) {
	if approval == nil {
		return agentcore.GovernAndBoundModelVisibleToolTextFull(ctx, "approval", "", text, isErr)
	}
	return agentcore.GovernAndBoundModelVisibleToolTextFull(ctx, approval.ToolName, resolutionCallID(approval), text, isErr)
}

// approvalExecutingSentinel is the result_text ClaimApproval writes before
// the staged tool runs. An idempotent retry that sees this text and a NULL
// is_err must report executing:true — not success — so a concurrent loser
// cannot stamp "Email sent ✓" while the winner is still in flight. Named
// so clients and tests share one string; do not parse arbitrary tool output
// for error.
const approvalExecutingSentinel = store.ApprovalExecutingSentinel

// approvalOutcomeFlags is the execution-outcome contract for an already-
// resolved approval row. status remains consent; these flags tell the
// client whether the attempt succeeded, failed, is still running (executing
// for a person's approved call, record_running for a record), or was never
// recorded (legacy rows). The TUI matches executing and
// execution_unknown by these exact keys. A declined row has none, but one:
// a record row fleet declined because its record could not be written
// (abandonRecord, abandonedRecordText) was not run, and no person declined
// it, so it carries not_run.
func approvalOutcomeFlags(a *store.Approval) map[string]any {
	if a == nil {
		return nil
	}
	if a.Status == "rejected" && a.ResultText == abandonedRecordText {
		return map[string]any{"not_run": true}
	}
	if a.Status != "approved" {
		return nil
	}
	if a.IsErr.Valid {
		// A call the run's end refused before it ran: a record's text is the
		// refused-record prefix and agentcore.NotRunRefusal
		// (RecordActionRefused), or the unwritten-record refusal (abandonRecord).
		// not_run tells a client to say the action was not run, as the
		// call's own result is flagged in the transcript. Matched exactly: the
		// tail of a tool's own output is not fleet's to read as one.
		if a.IsErr.Bool && notRunResultTexts[a.ResultText] {
			return map[string]any{"is_err": true, "not_run": true}
		}
		if oldOpenEmailAnswer(a) {
			return map[string]any{"execution_unknown": true}
		}
		return map[string]any{"is_err": approvedActionFailed(a)}
	}
	if a.ToolName == tools.SuggestAdvancedModelToolName {
		// Even before is_err existed, approval and the model pin committed in
		// one transaction. An approved suggestion proves successful execution.
		return map[string]any{"is_err": false}
	}
	if a.ToolName == previewEmailToolName && a.ResultText == "Preview dismissed by user. No email was sent." {
		return map[string]any{"is_err": false}
	}
	if a.ResultText == approvalExecutingSentinel {
		return map[string]any{"executing": true}
	}
	if strings.HasPrefix(a.ResultText, store.NotifyRecordRunningPrefix) {
		// A record whose call has not returned yet (RecordAction,
		// recordAutonomousAction): neither a success nor a failure, and not
		// a person's approved call still executing either, so none of those
		// keys. Its result settles it; startup recovery makes one the last
		// process left running outcome unknown (store.RecoverStrandedApprovals).
		return map[string]any{"record_running": true}
	}
	if isNotifyRecordResult(a.ResultText) && !strings.HasPrefix(a.ResultText, store.NotifyRecordUnknownPrefix) {
		// Pre-migration notify records have no IsErr but the prefix proves
		// RecordAction observed a successful run. Do not relabel them unknown.
		// A record whose call returned an unknown outcome has none either,
		// and says so in its prefix (store.SetApprovalRecordOutcomeUnknown).
		return map[string]any{"is_err": false}
	}
	return map[string]any{"execution_unknown": true}
}

// approvedActionFailed reads the outcome of a row that has one: the call
// failed, or the email provider it reached refused the email. The answer is
// read as well as the stored flag, which a row from before fleet recorded a
// refusal as an error does not carry.
func approvedActionFailed(a *store.Approval) bool {
	return a.IsErr.Bool || emailSendRefused(a.ToolName, a.PersonResultText())
}

// notRunResultTexts are the result texts of an approved row whose call was not
// run (approvalOutcomeFlags' not_run): agentcore.NotRunRefusal and
// FinishRefusal themselves, and the texts a record is rewritten to when its
// call was not run: the run's end or the user's finish request, a panic in
// fleet's checks before it ran (RecordActionRefused), and a record that could
// not be written (abandonRecord).
var notRunResultTexts = map[string]bool{
	agentcore.NotRunRefusal:                                     true,
	store.RefusedRecordText(agentcore.NotRunRefusal):            true,
	agentcore.FinishRefusal:                                     true,
	store.RefusedRecordText(agentcore.FinishRefusal):            true,
	store.RefusedRecordText(agentcore.NotRunCheckFailedRefusal): true,
	store.RefusedRecordText(unwrittenRecordRefusal):             true,
}

func (s *Server) approvalOutcomeFlags(a *store.Approval) map[string]any {
	if s.outcomeWriteFailed(a) {
		return map[string]any{"execution_unknown": true}
	}
	return approvalOutcomeFlags(a)
}

// outcomeWriteFailed reports whether a still reads as running only because
// this process failed to write its outcome (approvalPersistenceFailures): a
// person's approved call whose executing sentinel stands, or a record whose
// running text does (approvalStager.unsettledRecord). Nothing will settle
// either before the next boot (store.RecoverStrandedApprovals), and its call
// may have taken effect, so it reads as outcome unknown meanwhile.
func (s *Server) outcomeWriteFailed(a *store.Approval) bool {
	if a == nil || a.IsErr.Valid || a.Status != "approved" {
		return false
	}
	if _, failed := s.approvalPersistenceFailures.Load(a.ID); !failed {
		return false
	}
	return a.ResultText == approvalExecutingSentinel || strings.HasPrefix(a.ResultText, store.NotifyRecordRunningPrefix)
}

// withApprovedChoices adds what the person chose on a settled card beyond yes:
// the narrowing, an email's Private box, and an email's edits. Each is absent
// when the card had none.
func withApprovedChoices(payload map[string]any, a *store.Approval) map[string]any {
	return withApprovalEmailEdit(withApprovalPrivateChoice(withApprovalNarrowed(payload, a), a), a)
}

// approvalClientState is the idempotent POST body: consent plus the
// outcome flags. Used by the already-resolved early return and by
// writeResolvedApprovalState so a replay cannot drop is_err.
func (s *Server) approvalClientState(a *store.Approval) map[string]any {
	out := map[string]any{
		"status":      a.Status,
		"result_text": personResultText(a),
	}
	for k, v := range s.approvalOutcomeFlags(a) {
		out[k] = v
	}
	if a.DecidedVia != "" {
		// The chat app the person answered in (docs/SLACK-APPROVALS.md);
		// absent for a card answered in fleet.
		out["decided_via"] = a.DecidedVia
	}
	if out["execution_unknown"] == true && a.ResultText == approvalExecutingSentinel {
		out["result_text"] = "Execution outcome could not be recorded. Verify the external result before taking further action."
	}
	if s.outcomeWriteFailed(a) && strings.HasPrefix(a.ResultText, store.NotifyRecordRunningPrefix) {
		// A record whose settling write failed reads as the row will once
		// it is settled as outcome unknown, so it says so in its words too.
		out["result_text"] = store.UnknownRecordText(a.ResultText)
	}
	// The outcome card the call's own result carried, for a tool in
	// critical_tool_result_cards whose success fleet recorded. Absent for
	// every other row, so its payload is unchanged. So is what a narrowed
	// approval approved (approval_narrowing.go), and an email card's Private
	// choice (approval_private.go) and edits (approval_email_edit.go).
	return withEmailGrantReceipt(withApprovalStop(withApprovedChoices(s.withApprovalResultCard(out, a), a), a), a)
}

// writeResolvedApprovalState answers a request that lost the claim race
// (or arrived after resolution) with the current state of the approval,
// mirroring the idempotent already-resolved response above.
func (s *Server) writeResolvedApprovalState(w http.ResponseWriter, r *http.Request, user, approvalID string) {
	s.resolvedApprovalDecision(r.Context(), user, approvalID).write(w, r)
}

// resolvedApprovalDecision is writeResolvedApprovalState before it is written.
func (s *Server) resolvedApprovalDecision(ctx context.Context, user, approvalID string) approvalDecision {
	latest, err := s.store.GetApproval(ctx, user, approvalID)
	if err != nil || latest == nil {
		return approvalError(http.StatusConflict, "approval already resolved")
	}
	state := s.resumeReplyFlag(ctx, s.approvalClientState(latest), latest)
	if latest.ToolName == "suggest_advanced_model" && latest.Status == "approved" {
		// A participant answers the cards their own turns staged in a
		// Multiplayer chat they do not own.
		conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, latest.ConversationID)
		if err != nil || conv == nil {
			return approvalError(http.StatusInternalServerError, "could not load conversation model")
		}
		state["model"] = conv.Model
	}
	if latest.ToolName == tools.EnableMCPConnectorsToolName && latest.Status == "approved" {
		if conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, latest.ConversationID); err == nil && conv != nil {
			state["enabled_optional"] = s.effectiveOptionalMCPServersForCaller(ctx, user, conv)
		}
	}
	return approvalBody(state)
}

// handleSuggestAdvancedApproval resolves a suggest_advanced_model card.
// Three valid actions:
//   - "switch_and_retry" / "switch_only": mark approved, pin the
//     conversation to the advanced model. The UI distinguishes the two
//     by whether it re-submits the prior user turn after the response;
//     the server only cares about the model flip.
//   - "dismiss" (or req.Approved == false): mark rejected. The
//     conversation's model stays as-is.
//
// The response carries `model` (the new effective slug) so the UI can
// update its local conversation state without a separate refetch.
//
// Claim discipline matches the generic path: the pending→resolved flip is
// claimed FIRST, and only the winner writes the history breadcrumb and (on
// accept) flips the model. Before, the accept path flipped the model and
// appended history and only then tried to resolve, so two concurrent clicks
// (a double-click, two tabs) both passed the in-memory "still pending" check
// and landed two tool_result rows — and the losing dismiss click got a 500
// ("already resolved") instead of the idempotent resolved-state echo.
func (s *Server) handleSuggestAdvancedApproval(execCtx context.Context, w http.ResponseWriter, r *http.Request, user string, approval *store.Approval, req approvalRequest) {
	switchAction := req.Action == "switch_and_retry" || req.Action == "switch_only" ||
		(req.Action == "" && req.Approved)
	if !switchAction {
		// Treat anything else as a dismissal. Record the rejection so
		// the cooldown gate in StageSuggestion sees it.
		claimed, err := s.store.ClaimApproval(r.Context(), user, approval.ID, "rejected",
			store.SuggestionDismissedText)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		if !claimed {
			s.writeResolvedApprovalState(w, r, user, approval.ID)
			return
		}
		metrics.RecordModelEscalation(suggestionSource(approval.ArgsJSON), "dismissed")
		appendToolResultToHistory(execCtx, s.store, approval.ConversationID, approval.ToolName, resolutionCallID(approval),
			"User dismissed the model-switch suggestion. Continue working with the current model.", approval.UserEmail)
		// Not a resume tool, but a deferred resume may be waiting on it.
		s.noteApprovalSettled(approval.ConversationID, approval)
		writeJSON(w, r, map[string]any{
			"status": "rejected",
			"action": "dismiss",
		})
		return
	}

	// User accepted. The claim and the model pin are ONE transaction
	// (store.ClaimApprovalAndSetModel): the resolution row's text says the
	// conversation is pinned, so it must not be written unless the pin landed.
	// Before, a claim that won and then failed to pin (a transient DB error)
	// returned 500 with the approval already recorded as approved — and the
	// retry saw a resolved row, echoed it, and never pinned. Now a failed pin
	// rolls the claim back, the card stays pending, and the retry works.
	advancedModel := suggestedModel(approval.ArgsJSON)
	if advancedModel == "" {
		http.Error(w, "suggestion has no frozen model target; dismiss it and request a new suggestion", http.StatusConflict)
		return
	}
	action := req.Action
	if action == "" {
		action = "switch_only"
	}
	// The action is recorded in the result text so the approvals table tells
	// a switch-and-retry from a plain switch (docs/CHAT-ESCALATION.md).
	resultText := fmt.Sprintf("User accepted the suggestion (%s). Conversation pinned to %s.", action, advancedModel)
	claimed, err := s.store.ClaimApprovalAndSetModel(r.Context(), user, approval.ID, resultText, approval.ConversationID, advancedModel)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	if !claimed {
		s.writeResolvedApprovalState(w, r, user, approval.ID)
		return
	}
	metrics.RecordModelEscalation(suggestionSource(approval.ArgsJSON), "accepted_"+action)
	appendToolResultToHistory(execCtx, s.store, approval.ConversationID, approval.ToolName, resolutionCallID(approval),
		resultText, approval.UserEmail)
	s.noteApprovalSettled(approval.ConversationID, approval)

	writeJSON(w, r, map[string]any{
		"status":      "approved",
		"action":      action,
		"model":       advancedModel,
		"result_text": resultText,
	})
}

// resolutionCallID returns the id under which a post-approval
// tool_result row should be written. Prefer the original tool_call id
// the orchestration layer captured at stage time so the chip the UI
// already rendered (keyed off that id) gets its resultText updated
// from "APPROVAL_REQUIRED..." to the real outcome on reload. Older
// approval rows predating the migration won't have one — fall back
// to the approval id, matching pre-fix behavior.
func resolutionCallID(a *store.Approval) string {
	if a != nil && a.ToolCallID != "" {
		return a.ToolCallID
	}
	if a != nil {
		return a.ID
	}
	return ""
}

// approvalTimeoutResultText is the canned result recorded when an approval is
// auto-denied for exceeding its default-deny window (#225). Mirrors the manual
// "User declined" path so the next turn's model sees the action was not taken.
// The UI matches on the "Approval timed out" prefix to offer its ask-again
// affordance — keep the prefix stable if the wording changes.
const approvalTimeoutResultText = "Approval timed out — auto-denied. The action was not taken."

// previewExpiredResultText is the honest wording for a LEGACY pending
// preview_email row swept past a deadline (new previews stage with no expiry).
// A preview is display-only, so "auto-denied / the action was not taken" would
// tell the model an action was refused when none ever existed.
const previewExpiredResultText = "Preview closed. It was display-only; nothing was sent."

// timeoutResultTextFor picks the sweep's result wording for a tool.
func timeoutResultTextFor(toolName string) string {
	if toolName == previewEmailToolName {
		return previewExpiredResultText
	}
	return approvalTimeoutResultText
}

// SweepExpiredApprovals enforces the default-DENY-on-timeout contract for the
// web approval path (#225): every pending approval whose expires_at deadline has
// passed is atomically claimed as rejected and a tool_result is appended to the
// conversation so the next turn's model knows the action was not taken. It
// mirrors the manual-reject path in handleApproval exactly, minus the live SSE
// emit (the staging turn is long over; the card resolves to its rejected state
// on the next reload, and the client-side countdown has already greyed it out).
//
// Claiming via ClaimExpiredApproval is the race gate against a concurrent
// sweep tick. User clicks after the deadline no longer win: ClaimApproval
// refuses expired rows (#1109), so default-deny is authoritative at click
// time. A user click *before* the deadline still wins because
// ClaimApproval requires expires_at > now, and this sweep's claim then
// returns not-claimed. Returns the number of approvals auto-denied (for
// logging). Run on a periodic ticker by cmd/fleet; safe to call
// concurrently with user resolutions.
func (s *Server) SweepExpiredApprovals(ctx context.Context) (int, error) {
	expired, err := s.store.ListExpiredApprovals(ctx, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	if len(expired) == store.MaxExpiredApprovalsPerSweep {
		// The batch is capped (store.MaxExpiredApprovalsPerSweep). More may be
		// pending past their deadline; the next tick picks up the remainder. Log
		// rather than silently bounding coverage.
		logging.From(ctx).Info("approval expiry sweep: batch hit the row cap; remainder handled next tick", "cap", store.MaxExpiredApprovalsPerSweep)
	}
	denied := 0
	for i := range expired {
		// Bail cleanly if our context is cancelled or the per-tick deadline is
		// near: claiming a row we can't then write a history result for would
		// leave it rejected (default-deny still holds — nothing executes) but
		// without the tool_result breadcrumb the next turn reads. Stopping here
		// keeps each processed row's claim+append atomic-in-practice; the
		// unprocessed rows stay pending and are swept on the next tick.
		if err := ctx.Err(); err != nil {
			logging.From(ctx).Warn("approval expiry sweep: stopping early; remainder handled next tick", "denied", denied, "expired", len(expired), "err", err)
			break
		}
		a := expired[i]
		resultText := timeoutResultTextFor(a.ToolName)
		claimed, err := s.store.ClaimExpiredApproval(ctx, a.UserEmail, a.ID, "rejected", resultText)
		if err != nil {
			logging.From(ctx).Error("approval expiry sweep: claim failed", "approval_id", safe.LogSafe(a.ID), "err", err)
			continue
		}
		if !claimed {
			// A user action (or a concurrent sweep) already resolved it.
			continue
		}
		appendToolResultToHistory(ctx, s.store, a.ConversationID, a.ToolName,
			resolutionCallID(&a), resultText, a.UserEmail)
		// A timed-out card is settled too: an opted-in one resumes (the model
		// learns the action was not taken), and any other may release a
		// resume that was waiting on it.
		s.noteApprovalSettled(a.ConversationID, &a)
		denied++
	}
	return denied, nil
}

// ── helper on Manager: expose the MCP client to the approval path ──
// (added via a small method on Manager in agent/agent.go)
