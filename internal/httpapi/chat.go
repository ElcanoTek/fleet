// Chat SSE turn path: POST /chat plus the shared turn-launch pipeline
// (startTurn), the detached turn goroutine (runTurnAsync) and the post-turn
// retention sweeps. Split out of server.go (#1127); the inflight-turn registry
// these build on (registerTurn/finishTurn) stays in server.go with the Server
// struct.

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/telemetry"
	"go.opentelemetry.io/otel/trace"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// ── /chat (SSE) ────────────────────────────────────────────────────────────

// errTurnPanicked is the chat.turn span's error for a turn whose goroutine
// panicked (the recovery emits turn.error); only its class reaches the span.
var errTurnPanicked = errors.New("chat turn panicked")

type chatRequest struct {
	ConversationID string `json:"conversation_id"` // if empty, a new one is created
	Message        string `json:"message"`
	Persona        string `json:"persona"`
	// Title names a new conversation (ignored on an existing one). It is
	// provisional: the web client sends the message's opening words, which
	// the first-turn auto-title replaces. A name that must stay is given to
	// POST /conversations with keep_title (docs/CONVERSATION-TITLES.md).
	Title string `json:"title"`
	// Model is the per-turn OpenRouter slug. On a new conversation it gets
	// persisted; on an existing one it overrides whatever was stored. Empty
	// = use whatever the conversation already has, or the configured default.
	Model string `json:"model"`
	// BaseModel is the server-stored model slug an open browser tab passively
	// hydrated for this conversation before the user sent the message (omitted
	// whenever the user explicitly picked a model). If a server-side model
	// rollout or another tab updated conv.Model in the meantime and Model still
	// equals BaseModel, the stale echo is ignored so conv.Model is preserved.
	BaseModel string `json:"base_model,omitempty"`
	// Attachments carries the metadata returned by a prior POST /attachments
	// call. Paths are re-validated against the uploads root before use; any
	// entry that fails validation is silently dropped.
	Attachments []chatAttachment `json:"attachments,omitempty"`
	// EnabledOptional seeds the optional MCP server opt-in list on a
	// brand-new conversation so the Tools picker's pre-chat selections
	// take effect on the very first turn. Honored only when no
	// ConversationID is provided. Unknown / non-optional names are
	// dropped silently (same rules as POST /mcp-servers).
	EnabledOptional []string `json:"enabled_optional,omitempty"`
	// MCPAccounts seeds the per-conversation credential-seat overrides
	// (#988; server name → account label) alongside EnabledOptional, so a
	// seat picked before the first message sticks. Same rules as POST
	// /conversations/{id}/mcp-servers: an unknown seat fails the request.
	MCPAccounts map[string]mcpAccountChoice `json:"mcp_accounts,omitempty"`
	// Lockdown mirrors createConversationRequest.Lockdown — honored
	// only when no ConversationID is provided (lockdown is set once
	// at conversation creation and immutable thereafter).
	Lockdown bool `json:"lockdown,omitempty"`
	// AutoApprove seeds or updates the per-conversation auto-approve toggle
	// when provided on a chat turn; ApprovalMode selects the three-level
	// approval posture ("manual", "auto", or "autonomous") directly.
	AutoApprove  *bool   `json:"auto_approve,omitempty"`
	ApprovalMode *string `json:"approval_mode,omitempty"`
	// InputID is the caller's idempotency key (#785): a re-POST of the same
	// (conversation, input_id) while queued returns the existing item instead
	// of duplicating the input. Empty = server-generated.
	InputID string `json:"input_id,omitempty"`
	// InputIDScope "user" declares that the caller's input_ids are unique
	// per user, not just per conversation. Only then is a first submission
	// (no conversation yet) looked up by (user, input_id), so a resend whose
	// answer was lost before any header finds the conversation it already
	// started. Without it the key stays conversation-scoped, as documented,
	// so a client that numbers keys per conversation is never answered with
	// another conversation's replay.
	InputIDScope string `json:"input_id_scope,omitempty"`
	// Mode selects what a submission does when a turn is already running
	// (#785): "queue" (default) runs it as the next turn; "steer" offers it
	// to the running turn's next step boundary, falling back to queue if the
	// turn ends first. Ignored when the conversation is idle.
	Mode string `json:"mode,omitempty"`
	// SubmissionID is this POST's own identity (#1592) — NOT an idempotency
	// key (that is InputID). The server stamps it on the turn it starts for
	// this submission, where /inflight echoes it back, and stores it in the
	// queue row's own submission_id column when the submission queues instead
	// — never in client_input_id, which is the idempotency key. It exists
	// because a client whose acknowledgement was lost in transit has no other
	// evidence separating "the turn the server started for me" from "a turn
	// that was already running": the turn id is new either way, and startTurn
	// exposes a turn before its user message commits, so the transcript agrees
	// with both readings. Empty = the caller wants no such echo.
	SubmissionID string `json:"submission_id,omitempty"`
	// View names the layout the sender is reading the chat in. "dashboard"
	// (docs/DASHBOARD-VIEW.md) adds a short note to the turn's injected
	// context so the agent keeps the board's panels current; any other value
	// is ignored. It is a presentation hint only: it grants nothing and
	// changes no tool, approval or limit.
	View string `json:"view,omitempty"`
	// Board lists the panels on the sender's dashboard board, in board order,
	// so the agent knows which card to update when the user says "refresh
	// that chart" — including a card the user pinned, which has no panel key
	// of its own. Read only with View "dashboard"; bounded and sanitized by
	// dashboardBoardLines. Display metadata the user's own browser derived
	// from this conversation's transcript: it grants nothing.
	Board []dashboardBoardPanel `json:"board,omitempty"`
	// OpenItem is what the sender has open in the side panel beside the chat
	// (docs/SIDE-PANEL.md), so "make the title shorter" can be resolved to it.
	// Bounded and sanitized by sidePanelNote; it grants nothing.
	OpenItem *sidePanelItem `json:"open_item,omitempty"`

	// inputKind is set only by the server, never decoded from a request (it
	// is unexported, so encoding/json cannot fill it): agent.
	// InputKindApprovalResume when the queue drains a 'resume' row, i.e. a
	// turn fleet started itself after an approval card was settled
	// (docs/RESUME-AFTER-APPROVAL.md). Message is then fleet's labelled
	// notice, not the user's words.
	inputKind string
	// patrolFullHistory is the firing schedule's full_history.
	patrolFullHistory bool
	// adminSender is the administrator whose message the turn carries out
	// (ADR-0115): who wrote an admin message (a queue row of mode 'admin'),
	// or whose message a resume turn carries on (a 'resume' row naming them).
	// The turn runs as the chat's owner in Manual approvals (adminTurn); an
	// admin message also records the administrator on the entry
	// (admin_email). Server-set only.
	adminSender string
	// showsAutoSaveNotice: the client that sent this message shows
	// memory.auto_saved with an Undo (clientShowsAutoSaveNotice). False asks
	// about every memory instead. Server-set only.
	showsAutoSaveNotice bool
	// autoSubmitted: the server's countdown submitted this show_ui card, not
	// a person (store.UIAutoSubmitClientInputPrefix). Server-set only.
	autoSubmitted bool
	// behindHeld: the sender has inputs in this chat that a budget held, so
	// this one goes behind them (goBehindHeld). Server-set only.
	behindHeld bool
	// webUI: a signed-in person's browser sent it (fromWebUI), not an API key
	// or another client. Server-set only.
	webUI bool
	// resumeGrantsApply, on a resume: the turns it carries on could use the
	// chat's email grants (store.InputQueueRow.GrantsApply). Server-set only.
	resumeGrantsApply bool
}

// typedByUser reports a turn whose message a signed-in person wrote for the
// assistant: not one fleet or an administrator started, and not a show_ui form
// submission, whose values the assistant may have prefilled and a countdown
// may have sent.
func (r *chatRequest) typedByUser() bool {
	return r.inputKind == "" && r.adminSender == "" &&
		!strings.HasPrefix(strings.TrimSpace(r.Message), uiSubmissionPrefix)
}

// attended reports a turn a person sent and can answer a question about: one
// they typed (directly or from their queue) or a card they submitted
// themselves. Not one fleet or an administrator started (a patrol or timer, a
// resume, an admin message), and not a card the server's countdown submitted.
func (r *chatRequest) attended() bool {
	return r.inputKind == "" && r.adminSender == "" && !r.autoSubmitted
}

// conversationIDHeaderName names the conversation a POST /chat response is
// streaming, on the response headers rather than only in the first SSE frame
// (#1591).
//
// A brand-new chat posts under a client-side pending key and learns its real
// id from the `conversation` frame. If the stream dies between the response
// headers and that frame, the browser holds no id the server knows: /inflight
// and the persisted transcript are both keyed by conversation id, so the whole
// recovery chain has nothing to ask about and the tab shows a failed turn over
// an answer that is being written to the database. The id is known the moment
// the turn registers, which is before any frame is written, so saying it here
// costs nothing and closes the window.
const conversationIDHeaderName = "X-Fleet-Conversation-Id"

// turnIDHeaderName names the turn a POST /chat response is streaming, beside
// the conversation header and for the same reason: it is known the moment the
// turn registers, so a client that must address THIS turn later (a targeted
// Stop, `fleet acp`) never has to wait for the turn.started frame.
const turnIDHeaderName = "X-Fleet-Turn-Id"

// applyTurnModelOverride handles postChat's per-turn model override on an
// existing conversation: if the caller passed a NEW non-empty slug, persist it
// so the next reload reflects the user's choice. An empty reqModel is treated
// as "no opinion, keep whatever's stored" — otherwise a transient state race on
// the client (new-chat reset, reload before the `conversation` event rehydrates
// selectedModel) silently wipes the stored override and the next turn quietly
// falls back to the server primary. To explicitly clear the override, the
// dedicated PATCH /conversations/{id}/model endpoint can send "".
//
// Lockdown model allow-list (#568): the override must pass the SAME guard as
// PATCH /conversations/{id}/model and conversation create — otherwise this
// would be the one path that lets a lockdown conversation persist and run a
// model the operator excluded from FLEET_LOCKDOWN_ALLOWED_MODELS. Reports false
// after writing the HTTP error; the caller must return without running the turn.
func (s *Server) applyTurnModelOverride(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, reqModel string) bool {
	if reqModel == "" {
		return true
	}
	if s.lockdownApplies(conv.Lockdown) && !s.cfg.LockdownAllows(reqModel) {
		// A model the operator excluded is refused, never quietly swapped for
		// another one: a caller that asked for a specific model and got a turn
		// on a different one was told nothing, and a deliberate API client has
		// no way to learn that this deployment forbids the slug it sends
		// (#1588).
		//
		// A bare 400 was not enough on its own, which is why this path spent a
		// release ignoring the slug instead. A lockdown picker only ever offers
		// allow-listed models, so a disallowed slug usually means a browser is
		// echoing something the server itself told it before the list — or the
		// tiers behind it — moved, and refusing that browser with nothing but
		// "no" leaves it looping on a stale slug until the user reloads the
		// page. So the refusal NAMES the model to use instead
		// (lockdownCorrectedModel): an API client gets a real error carrying
		// the answer, and the web adopts that slug and retries the turn once.
		//
		// Both halves are stateless on purpose. The alternative considered and
		// rejected was a per-conversation memo of the exact pre-migration slug:
		// it could not survive a process restart, could not speak for a second
		// tab, and lost the first hop when a conversation was migrated twice.
		// Correcting the client from the allow-list needs no memory at all.
		// The invariant is untouched either way: a disallowed model is never
		// persisted and never runs.
		//
		// What deliberately does NOT reach here: postChat maps a client's echo
		// of the conversation's OWN stored slug to "no opinion" (reqModel ==
		// conv.Model → ""), so a conversation whose persisted model was
		// delisted still migrates on the launch path
		// (reconcileLockdownModelCtx) rather than 400ing at its owner.
		next := s.lockdownCorrectedModel(conv)
		logging.From(r.Context()).Warn("lockdown: refused a disallowed model from the client and offered the lockdown default", "conv_id", safe.LogSafe(conv.ID), "requested", safe.LogSafe(reqModel), "offered", safe.LogSafe(next))
		writeLockdownModelRefusal(w, r, next)
		return false
	}
	if reqModel != conv.Model {
		if err := s.store.SetModel(r.Context(), convOwnerEmail(conv, user), conv.ID, reqModel); err != nil {
			writeInternalError(w, r, err)
			return false
		}
		conv.Model = reqModel
	}
	return true
}

func convOwnerEmail(conv *store.Conversation, fallback string) string {
	if conv != nil && conv.UserEmail != "" {
		return conv.UserEmail
	}
	return fallback
}

func (s *Server) applyTurnConversationFlags(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, autoApprove *bool, approvalMode *string) bool {
	var parsedMode string
	if approvalMode != nil {
		var ok bool
		parsedMode, ok = store.ParseConversationApprovalMode(*approvalMode)
		if !ok {
			http.Error(w, "invalid approval_mode: must be manual, auto, or autonomous", http.StatusBadRequest)
			return false
		}
	}
	ownerEmail := convOwnerEmail(conv, user)
	isOwner := pgtext.SameEmail(ownerEmail, user)
	if approvalMode != nil && isOwner && parsedMode == store.ConversationApprovalAutonomous {
		if !s.requireAutonomousAcceptance(w, r, ownerEmail) {
			return false
		}
	}
	// Sending a message to an archived conversation un-archives it (#282)
	// mirroring how replying to an archived email brings it back to the inbox.
	if conv.ArchivedAt != nil {
		if _, err := s.store.SetArchived(r.Context(), ownerEmail, conv.ID, false); err != nil {
			writeInternalError(w, r, err)
			return false
		}
		conv.ArchivedAt = nil
	}
	if approvalMode != nil && isOwner && parsedMode != conv.EffectiveApprovalMode() {
		if err := s.store.SetApprovalMode(r.Context(), ownerEmail, conv.ID, parsedMode); err != nil {
			writeInternalError(w, r, err)
			return false
		}
		conv.ApprovalMode = parsedMode
		conv.AutoApprove = parsedMode != store.ConversationApprovalManual
		if parsedMode != store.ConversationApprovalAutonomous {
			s.cancelConversationAutoSubmits(r.Context(), conv.ID)
		}
	} else if approvalMode == nil && autoApprove != nil && *autoApprove != conv.AutoApprove && isOwner {
		if err := s.store.SetAutoApprove(r.Context(), ownerEmail, conv.ID, *autoApprove); err != nil {
			writeInternalError(w, r, err)
			return false
		}
		conv.AutoApprove = *autoApprove
		if *autoApprove {
			if conv.EffectiveApprovalMode() != store.ConversationApprovalAutonomous {
				conv.ApprovalMode = store.ConversationApprovalAuto
			}
		} else {
			conv.ApprovalMode = store.ConversationApprovalManual
			s.cancelConversationAutoSubmits(r.Context(), conv.ID)
		}
	}
	return true
}

// lockdownModelRefusalCode is the machine-readable marker on the body of a
// refused lockdown model override. A client keys its self-correction off this
// rather than off the prose, which is free to change.
const lockdownModelRefusalCode = "lockdown_model_not_allowed"

// writeLockdownModelRefusal answers a refused lockdown model override with 400
// AND, when there is one, the slug the caller should adopt (#1588) — so the
// refusal carries its own remedy instead of being a dead end the caller can
// only escape by reloading the page. The body stays a superset of the plain
// error text every other lockdown guard writes: `error` is the same sentence,
// `code` identifies the refusal, `model` is the correction.
func writeLockdownModelRefusal(w http.ResponseWriter, r *http.Request, model string) {
	body := map[string]any{
		"error": "model not allowed in lockdown mode",
		"code":  lockdownModelRefusalCode,
	}
	if model != "" {
		body["model"] = model
	}
	writeJSONStatus(w, r, http.StatusBadRequest, body)
}

// lockdownCorrectedModel names the model a refused override should be replaced
// with: the conversation's own when the allow-list still permits it, otherwise
// the lockdown default its next turn launch would migrate it to anyway
// (reconcileLockdownModelCtx). It is NEVER a slug the allow-list forbids —
// handing one back would put a retrying client straight into the loop this
// mechanism exists to break — so an operator list with no literal slug at all
// yields "" and the refusal carries no correction: the caller must choose.
func (s *Server) lockdownCorrectedModel(conv *store.Conversation) string {
	if s.cfg.LockdownAllows(conv.Model) {
		return conv.Model
	}
	return lockdownDefaultSlug(s.cfg.LockdownModels())
}

// lockdownDefaultSlug picks the slug a delisted lockdown conversation is moved
// to: the first LITERAL entry of the allow-list. A glob (`anthropic/*`) names a
// family, not a model, so it is skipped rather than persisted as a model; an
// operator list made only of globs yields "" and the conversation is left to
// the guard.
func lockdownDefaultSlug(allowed []string) string {
	for _, slug := range allowed {
		slug = strings.TrimSpace(slug)
		if slug == "" || strings.ContainsAny(slug, "*?[") {
			continue
		}
		return slug
	}
	return ""
}

// lockdownApplies reports whether a conversation whose persisted lockdown flag
// is convLockdown runs under Lockdown: that flag (set at creation, immutable)
// OR the server-wide FLEET_LOCKDOWN_ONLY switch. The switch matters for a
// conversation created before the operator turned it on, whose own flag is
// still false: create and POST /chat persist the OR, but nothing rewrites the
// rows that already exist, so every decision about how a turn runs or which
// model it may use asks here rather than reading conv.Lockdown alone.
func (s *Server) lockdownApplies(convLockdown bool) bool {
	return convLockdown || (s.cfg != nil && s.cfg.LockdownOnly)
}

// reconcileLockdownModelCtx moves a lockdown conversation whose PERSISTED model is
// no longer on the allow-list onto the lockdown default — the first entry of
// config.LockdownModels — and persists that choice. A conversation pins its
// model at creation and the manager re-validates it on every turn, so without
// this step every lockdown chat created before the allow-list changed (the
// operator narrowed FLEET_LOCKDOWN_ALLOWED_MODELS, the shipped tier defaults
// moved on an upgrade, or an admin overrode a tier in Settings) would fail each
// turn with "model not allowed in lockdown mode" until the user found the
// picker. This is a migration IN FRONT of the guard, not a bypass of it: the
// manager still rejects whatever it is handed if it is not allow-listed, and
// the explicit per-turn override in postChat still 400s on a disallowed slug.
// A glob-only list (no literal slug to move to) is left to the guard; a list
// that merely STARTS with a glob moves to its first literal slug.
// reconcileLockdownModelCtx is the migration itself. It runs on the shared
// launch path (startTurn), so a direct submission and a queue-drained
// follow-up (#785) get the same treatment, and the `conversation` event the
// launching turn emits carries the new model to the client. Idempotent — a
// conversation already on an allowed model is untouched.
func (s *Server) reconcileLockdownModelCtx(ctx context.Context, user string, conv *store.Conversation) error {
	if !s.lockdownApplies(conv.Lockdown) || conv.Model == "" || s.cfg.LockdownAllows(conv.Model) {
		return nil
	}
	next := lockdownDefaultSlug(s.cfg.LockdownModels())
	if next == "" {
		return nil
	}
	if err := s.store.SetModel(ctx, convOwnerEmail(conv, user), conv.ID, next); err != nil {
		return err
	}
	logging.From(ctx).Info("lockdown: conversation moved off a model no longer allow-listed to the lockdown default", "conv_id", safe.LogSafe(conv.ID), "from", safe.LogSafe(conv.Model), "to", safe.LogSafe(next))
	conv.Model = next
	return nil
}

func (s *Server) postChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Draining (#278): once graceful shutdown begins, admit no new turns — the
	// client should retry against a healthy instance. In-flight turns keep going.
	if s.IsDraining() {
		http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
		return
	}
	user := userFromCtx(r.Context())

	var req chatRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	req.showsAutoSaveNotice, req.webUI = clientShowsAutoSaveNotice(r), fromWebUI(r)
	// Judged without U+0000, which the stored text loses: a message of nothing
	// but 0x00 bytes is empty.
	if strings.TrimSpace(pgtext.Content(req.Message)) == "" {
		http.Error(w, "message is required", http.StatusBadRequest)
		return
	}
	// The key is indexed (btree entries have a size limit), so it is bounded
	// here rather than left to fail as a database error: a UUID, or fleet
	// acp's hashed keys, fit many times over.
	if len(req.InputID) > maxInputIDLen || len(req.SubmissionID) > maxInputIDLen {
		http.Error(w, fmt.Sprintf("input_id and submission_id are limited to %d bytes", maxInputIDLen), http.StatusBadRequest)
		return
	}

	// Resolve conversation: find existing, or create new.
	var (
		conv *store.Conversation
		err  error
	)
	// unlockFirst releases a user-scoped key's lock (lockUserScopedKey)
	// once its key is claimed; deferred too, for every earlier return.
	unlockFirst := func() {}
	defer func() { unlockFirst() }()
	reqModel := strings.TrimSpace(req.Model)
	if req.ConversationID != "" {
		var ok bool
		conv, unlockFirst, ok = s.resolveExistingChatConversation(w, r, user, &req, reqModel)
		if !ok {
			return
		}
	} else {
		// A first submission's resend (same input_id, still no conversation id
		// because the original response was lost before any header) must find
		// the input it already accepted — before this would create a second
		// conversation and run the prompt again there.
		unlock, handled := s.recoverFirstSubmission(w, r, user, req)
		if handled {
			return
		}
		unlockFirst = unlock
		if s.refuseForBudget(w, r, user) {
			return
		}
		persona := strings.TrimSpace(req.Persona)
		if persona == "" {
			persona = s.cfg.PersonaDefault
		}
		persona, err = s.checkConversationPersona(r.Context(), user, persona)
		if err != nil {
			s.userPersonaError(w, r, err)
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			// Instant heuristic title (#302): a real noun-phrase name with zero
			// I/O so the sidebar shows something meaningful immediately; the
			// async LLM titler may upgrade it (unless the user locks it).
			title = agent.HeuristicTitle(req.Message)
		}
		lockdown := req.Lockdown || s.cfg.LockdownOnly
		if lockdown {
			if !s.cfg.LockdownAvailable() {
				http.Error(w, "lockdown is unavailable on this server (no sandbox image configured)", http.StatusBadRequest)
				return
			}
			if reqModel != "" && !s.cfg.LockdownAllows(reqModel) {
				http.Error(w, "model not allowed in lockdown mode", http.StatusBadRequest)
				return
			}
		}
		if req.ApprovalMode != nil {
			parsedMode, ok := store.ParseConversationApprovalMode(*req.ApprovalMode)
			if !ok {
				http.Error(w, "invalid approval_mode: must be manual, auto, or autonomous", http.StatusBadRequest)
				return
			}
			if parsedMode == store.ConversationApprovalAutonomous && !s.requireAutonomousAcceptance(w, r, user) {
				return
			}
		}
		conv, err = s.store.CreateConversation(r.Context(), user, title, persona, reqModel, lockdown)
		if err != nil {
			if !writeAccountGone(w, err) {
				writeInternalError(w, r, err)
			}
			return
		}
		// Seed the optional MCP server opt-in list (and seat overrides, #988)
		// from the chat request so pre-chat Tools picker selections take
		// effect on this first turn.
		if !s.seedConversationMCP(w, r, user, conv, req.EnabledOptional, req.MCPAccounts, req.AutoApprove, req.ApprovalMode) {
			s.rollbackCreatedConversation(user, conv.ID)
			return
		}
		s.autoShareNewConversationIfConfigured(r.Context(), user, conv)
	}

	// Vault any password/secret fields from a `[UI submission]` card before the
	// message is queued, claimed, persisted, or sent to the LLM.
	req.Message = s.vaultUISubmissionSecrets(r.Context(), user, conv.ID, req.Message)
	// Cancel any pending show_ui auto-submit countdown whenever a new user
	// message or manual card submission arrives. Fail closed if cancellation
	// fails so an obsolete auto-submit cannot race a manual submission.
	if err := s.cancelConversationAutoSubmitsErr(r.Context(), conv.ID); err != nil {
		logging.From(r.Context()).Error("postChat: cancel pending auto-submits failed", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
		http.Error(w, "failed to cancel pending auto-submit", http.StatusInternalServerError)
		return
	}

	// Busy path (#785): a running turn, or one about to start from the queue,
	// means this submission QUEUES — never an implicit cancel. The row is durable before the 202 acknowledgement;
	// steer-mode rows are additionally offered to the running turn's next
	// step boundary. Explicit /cancel remains the only Stop.
	if s.mustQueue(conv.ID, req) {
		s.handleBusySubmit(w, r, user, conv, req, nil)
		return
	}

	// Concurrent-turn admission: cap simultaneous in-flight turns per user so one
	// user can't hold every worker slot with parallel long turns. The slot is
	// held for the turn GOROUTINE's lifetime (released in the goroutine below),
	// not just this HTTP handler's — postChat returns as soon as the turn is
	// launched, but the work continues in the background.
	releaseSlot, admitted := s.admitConcurrentTurn(w, r, user)
	if !admitted {
		return
	}

	// A direct turn claims its input_id before it launches, in the same
	// table and unique index as queued inputs, so a caller whose stream was
	// lost can resend the same key and get the input it already started back
	// instead of a second run (model spend and tool side effects included).
	// The replay lookup above answers most repeats; the claim is what closes
	// the race between two concurrent submissions of one key.
	direct, handled := s.claimDirectInput(w, r, user, conv, req, releaseSlot)
	unlockFirst() // the key is claimed (or answered): later sends find it
	if handled {
		return
	}
	if direct == nil {
		// A send with no input_id has no claim row, so the instant it is
		// accepted is now: a Stop scope=all that covers its sender and
		// begins while its turn is prepared refuses it at registration, as
		// it refuses a claimed input, and counts it as stopped.
		gen, prep := s.beginTurnPrep(conv.ID, user)
		direct = &directClaim{sweepGen: gen, prep: prep}
	}
	defer s.endTurnPrep(direct.prep)

	if !s.startTurn(w, r, user, conv, req, nil, releaseSlot, direct) {
		// A concurrent submission won the registerTurn race between our busy
		// check and now; the input must not be lost — queue it instead. The
		// direct claim is released first, or the queue insert would find it
		// and answer with a "running" row that no turn is running. If the
		// release cannot be confirmed the submission fails rather than being
		// acknowledged: an acknowledgement of that row would promise a run
		// that nothing will ever perform.
		releaseSlot()
		// The key's lock again, for the release and the queue insert: a
		// concurrent user-scoped send must find this input's row, not the
		// gap between the two.
		relock := s.lockUserScopedKey(user, req)
		defer relock()
		if !s.releaseDirectInput(user, conv.ID, direct) {
			http.Error(w, "the message could not be queued behind the running turn; send it again", http.StatusServiceUnavailable)
			return
		}
		// Queued under the Stop generations it was accepted with: a Stop
		// that began since covers it, though its row is new.
		if !s.handleBusySubmit(w, r, user, conv, req, &direct.sweepGen) && direct.key != "" {
			// The queue refused it (full, or a store error). A concurrent
			// resend may already have been told the claim is running, so the
			// key must not be left without an outcome: it is settled
			// "cancelled" (nothing ran), which a resend reads as safe to send
			// again, rather than vanishing.
			s.settleUnqueuedInput(user, conv.ID, strings.TrimSpace(req.InputID))
		}
	}
}

func (s *Server) resolveExistingChatConversation(w http.ResponseWriter, r *http.Request, user string, req *chatRequest, reqModel string) (conv *store.Conversation, unlockFirst func(), ok bool) {
	unlockFirst = func() {}
	conv, ok = s.conversationOr404(w, r, user, req.ConversationID, true, "conversation not found")
	if !ok {
		return nil, unlockFirst, false
	}
	if strings.TrimSpace(req.InputID) != "" &&
		((conv.UserEmail != "" && !pgtext.SameEmail(conv.UserEmail, user)) || strings.HasPrefix(strings.TrimSpace(req.InputID), multiplayerInputKeyPrefix)) {
		req.InputID = effectiveMultiplayerInputID(user, req.InputID)
	}
	unlockFirst = s.lockUserScopedKey(user, *req)
	if s.replayAcceptedInput(w, r, user, conv.ID, *req) {
		return nil, unlockFirst, false
	}
	// After the replay, which only reads back an input already accepted, and
	// before anything about the chat changes.
	if s.refuseForBudget(w, r, user) {
		return nil, unlockFirst, false
	}
	if req.behindHeld, ok = s.goBehindHeld(w, r, user, conv.ID); !ok {
		return nil, unlockFirst, false
	}
	baseModel := strings.TrimSpace(req.BaseModel)
	if reqModel == conv.Model || (conv.Model != "" && baseModel != "" && reqModel == baseModel && conv.Model != baseModel) {
		reqModel = ""
	}
	if !s.applyTurnModelOverride(w, r, user, conv, reqModel) || !s.applyTurnConversationFlags(w, r, user, conv, req.AutoApprove, req.ApprovalMode) {
		return nil, unlockFirst, false
	}
	return conv, unlockFirst, true
}

func (s *Server) maybeSetPlaceholderTurnTitle(ctx context.Context, user string, conv *store.Conversation, historyLen int, message string, userWords bool) {
	if historyLen != 0 || conv.Title != defaultConversationTitle || conv.TitleLocked || !userWords {
		return
	}
	nextTitle := agent.HeuristicTitle(message)
	if nextTitle == "" || nextTitle == conv.Title {
		return
	}
	if err := s.store.UpdateTitle(ctx, convOwnerEmail(conv, user), conv.ID, nextTitle); err == nil {
		conv.Title = nextTitle
	}
}

func (s *Server) applyInitialTurnPersona(ctx context.Context, user string, conv *store.Conversation, historyLen int, reqPersona string, userWords bool, fail func(int, error)) bool {
	if historyLen != 0 || !userWords {
		return true
	}
	ownerEmail := convOwnerEmail(conv, user)
	if !pgtext.SameEmail(ownerEmail, user) {
		return true
	}
	persona := strings.TrimSpace(reqPersona)
	if persona == "" || persona == conv.Persona {
		return true
	}
	persona, err := s.checkConversationPersona(ctx, user, persona)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrUserPersonaInvalid) {
			status = http.StatusBadRequest
		}
		fail(status, err)
		return false
	}
	if persona == conv.Persona {
		return true
	}
	if err := s.store.SetPersona(ctx, ownerEmail, conv.ID, persona); err != nil {
		fail(http.StatusInternalServerError, fmt.Errorf("update conversation persona: %w", err))
		return false
	}
	conv.Persona = persona
	return true
}

func (s *Server) prepareRegisteredTurn(ctx context.Context, user string, conv *store.Conversation, historyLen int, req chatRequest, turnToken uint64, turnCancel context.CancelFunc, fail func(int, error)) bool {
	abort := func(status int, err error) {
		turnCancel()
		s.finishTurn(conv.ID, turnToken)
		s.maybeDrainQueue(conv.ID)
		fail(status, err)
	}
	if !s.applyInitialTurnPersona(ctx, user, conv, historyLen, req.Persona, req.inputKind == "", abort) {
		return false
	}
	if err := s.activateTurnPrivateWorkspace(conv, user); err != nil {
		// The detail can name host paths: log it (a link refusal is already
		// logged by the opener), answer with a fixed message.
		if !errors.Is(err, tools.ErrWorkspaceDirLink) {
			logging.From(ctx).Error("chat: isolate conversation workspace failed", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
		}
		abort(http.StatusInternalServerError, fmt.Errorf("isolate conversation workspace: %w", errWorkspaceUnavailable))
		return false
	}
	return true
}

// attachTurnPersister attaches the turn_events persister.
func (s *Server) attachTurnPersister(ctx context.Context, buf *turnBuffer, user, convID string) {
	// WithoutCancel: the turn outlives the request, but its log lines keep
	// the request's correlation attributes.
	persistCtx, persistCancelAttach := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	if err := buf.attachPersister(persistCtx, s.store); err != nil {
		logging.From(ctx).Error("attachPersister failed", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(convID), "err", err)
	}
	persistCancelAttach()
}

// admitActiveTurnOrAbort increments activeTurns and activeTurnCount and then
// re-checks IsDraining() so no turn can launch after the /healthz in-memory
// counter was observed as zero while draining.
func (s *Server) admitActiveTurnOrAbort(convID string, buf *turnBuffer, turnToken uint64, turnCancel context.CancelFunc, fail func(int, error)) bool {
	s.activeTurns.Add(1)
	s.activeTurnCount.Add(1)
	if !s.IsDraining() {
		return true
	}
	s.activeTurnCount.Add(-1)
	s.activeTurns.Done()
	turnCancel()
	if buf != nil {
		buf.Emit("turn.cancelled", map[string]any{"reason": "server_draining"})
	}
	s.finishTurn(convID, turnToken)
	s.maybeDrainQueue(convID)
	fail(http.StatusServiceUnavailable, errServerShuttingDown)
	return false
}

// startTurn runs one accepted input as a full turn: history + context prep,
// buffer registration, prompt assembly, and the detached run goroutine. It is
// the shared launch path for direct submissions (w/r set; the response
// attaches to the buffer) and queue-drained inputs (#785; w/r nil, queueRowID
// set). Returns false ONLY when registerTurn refused because a turn is
// already running — every other failure is handled (responded/logged)
// internally. releaseSlot is released by the turn goroutine on completion;
// on false the caller releases it. direct is a direct submission's
// idempotency claim (nil for none, and always nil for a queue drain): gated
// against a Stop like a drained row, bound to the turn once it registers
// (the turn is dropped if that fails), released if the turn never launches,
// and settled when it ends.
func (s *Server) startTurn(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, req chatRequest, queued *queuedLaunch, releaseSlot func(), direct *directClaim) bool {
	queueRowID := ""
	// gate carries the Stop generation the launch is checked against: a
	// drained row's, or a direct claim's (both are accepted inputs).
	gate := queued
	if queued != nil {
		queueRowID = queued.rowID
	}
	directInputID := ""
	if direct != nil {
		directInputID = direct.id
		gate = &queuedLaunch{sweepGen: direct.sweepGen, prep: direct.prep, inputKey: direct.key}
	}
	reqCtx := context.Background()
	if r != nil {
		reqCtx = r.Context()
	}
	fail := func(status int, err error) {
		// The turn goroutine never launches on this path, so the concurrency
		// slot admitted before startTurn must be released HERE (the original
		// pre-#785 flow errored before admission; the extraction inverted it).
		releaseSlot()
		if w != nil {
			// Settled cancelled, not deleted: a concurrent resend may
			// already have been told this claim is running, and it must
			// then find an outcome ("did not run"), not a missing row.
			if directInputID != "" {
				s.settleDirectInput(directInputID, "")
			}
			http.Error(w, failureTextSkip(reqCtx, r, status, err, 1), status)
			return
		}
		logging.From(reqCtx).Error("queued turn launch failed", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", err)
		s.patrolLaunchFailed(reqCtx, queued, user, req.inputKind)
		s.terminalizeQueueRow(conv.ID, queued.rowID, queued.claimTurnID, store.InputStateQueued)
		// No turn launched, so no completion tail will re-drain: without an
		// explicit re-kick a 202-acknowledged row stalls until the next
		// submission on this conversation (possibly forever).
		s.rekickDrainAfter(conv.ID, 3*time.Second)
	}
	// Load history before we even allocate a buffer — if this errors, the
	// client never sees a partial SSE stream.
	history, err := s.store.LoadHistory(reqCtx, conv.ID)
	if err != nil {
		fail(http.StatusInternalServerError, err)
		return true
	}
	// The cards the conversation is showing are read from every sender's
	// turns, before the replay drops the ones this sender did not send
	// (appendConversationCardsBlock).
	fullHistory := history
	history = redactHistoryForSender(history, user, conv.UserEmail)
	req.Message = s.vaultUISubmissionSecretsWithHistory(user, conv.ID, req.Message, history)

	// The project's instructions, the memories the turn may use and, for an
	// in-chat patrol turn, the approval cards waiting on the sender. AFTER the
	// history: memoriesForTurn relies on that order.
	projectInstructions, memories, waitingApprovals, err := s.turnStandingContext(reqCtx, user, conv, req)
	if err != nil {
		fail(http.StatusInternalServerError, err)
		return true
	}

	// Detach the turn's lifecycle from the SSE connection. r.Context()
	// dies the moment the HTTP request goes away (browser tab closed,
	// phone screen locks, mobile network blip), but the agent might
	// have 90 seconds of useful work to do. We run the agent in a
	// goroutine publishing into a per-turn event buffer; this HTTP
	// response simply Attaches to the buffer and streams from it. A
	// later GET /conversations/{id}/stream can attach to the same
	// buffer and pick up where this one left off via Last-Event-ID.
	//
	// Explicit cancellation (the Stop button) routes through
	// POST /conversations/{id}/cancel, which fires the cancel func we
	// register here.
	// Shutting down, or (presenceLost) a CLI account deletion may hold the
	// presence lock: no turn starts, and a drained row goes back to the
	// queue to be tried again.
	if err := s.notTakingTurns(); err != nil {
		fail(http.StatusServiceUnavailable, err)
		return true
	}
	steer := newSteerMailbox(s.store, user, conv.ID, "", nil)
	steer.emailGrants.Store(req.mayUseEmailGrants())
	steer.owner = conv.UserEmail
	if !s.revalidateMultiplayerTurnAccess(reqCtx, user, conv, steer, queued, releaseSlot, fail) {
		return true
	}
	turnCtx, turnCancel := context.WithTimeout(context.Background(), s.turnTimeout())
	buf, turnID, turnToken, ok, swept := s.registerTurnGated(conv.ID, turnCancel, steer, gate, strings.TrimSpace(req.SubmissionID))
	turnCtx = turnContext(turnCtx, reqCtx, conv.ID, turnID, user)
	if swept {
		if s.dropTurnOfGoneChat(w, user, conv, steer, queued, directInputID, releaseSlot, turnCancel) {
			// The sender's or the chat owner's account is being deleted, or
			// the owner is deleting the chat: nothing starts.
			return true
		}
		if queued == nil {
			// A Stop scope=all began while this direct claim's turn was
			// being prepared, or a Stop named its key: the claim belongs to
			// the stopped set, so it is cancelled, never launched.
			turnCancel()
			releaseSlot()
			s.cancelStoppedDirectInput(w, directInputID)
			return true
		}
		// A Stop scope=all began after this drain decided its row was
		// post-Stop (it may still be sweeping, or have finished while we
		// were loading the conversation and history), and the drained row
		// was already claimed, so the sweep could not see it. It belongs to
		// the swept set: cancel it here rather than un-claim it — an
		// un-claimed row would outlive the sweep and launch on the re-kick.
		turnCancel()
		// The user's admission slot goes back FIRST: nothing below needs it,
		// and both writes are best-effort store calls that a slow or
		// unreachable database could stall — the slot must not be held for
		// that long, or repeats of this race exhaust the per-user cap while
		// no turn is running. terminalizeQueueRow bounds its own context (and
		// retries); the queue refresh gets a bounded one here.
		if releaseSlot != nil {
			releaseSlot()
		}
		s.terminalizeQueueRow(conv.ID, queued.rowID, queued.claimTurnID, store.InputStateCancelled)
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(reqCtx), 3*time.Second)
		s.emitQueueUpdate(qctx, user, conv.ID)
		qcancel()
		// This claim took the place of the next input's (another sender's,
		// or one accepted after the Stop), and no turn will tail-call the
		// drain: kick it, or that input waits for the next submission.
		s.rekickDrainAfter(conv.ID, 0)
		return true
	}
	if !ok {
		turnCancel()
		return false
	}
	// Bind the mailbox to its turn identity now that registerTurn minted it.
	// The run goroutine (the only Poll consumer) has not launched yet, so no
	// injection can precede the binding.
	steer.turnID, steer.buf = turnID, buf
	if bound, stopped := s.bindDirectInput(directInputID, turnID); !bound && stopped {
		// A Stop cancelled the claim durably before its turn could start:
		// nothing ran, and the caller is told so (409), not invited to retry.
		turnCancel()
		s.finishTurn(conv.ID, turnToken)
		releaseSlot()
		s.maybeDrainQueue(conv.ID) // no turn goroutine will run the completion-tail drain
		http.Error(w, "a Stop in this conversation cancelled this message before it started", http.StatusConflict)
		return true
	} else if !bound {
		// Fail closed: an unbound claim cannot be matched to this turn's
		// durable record, so a crash would settle it "never ran" and let a
		// resend run the input again. The turn is dropped before it runs.
		turnCancel()
		s.finishTurn(conv.ID, turnToken)
		s.maybeDrainQueue(conv.ID) // no turn goroutine will run the completion-tail drain
		fail(http.StatusInternalServerError, errTurnNotRecorded)
		return true
	}
	if !s.bindQueuedInputIf(queued, turnID) {
		// The row is no longer running: a Stop cancelled it durably
		// after the drain claimed it. Its turn must not run.
		turnCancel()
		s.finishTurn(conv.ID, turnToken)
		if releaseSlot != nil {
			releaseSlot()
		}
		// No turn goroutine will run the completion-tail drain, and a
		// row queued behind this registered turn deferred to it.
		s.maybeDrainQueue(conv.ID)
		return true
	}

	if !s.prepareRegisteredTurn(reqCtx, user, conv, len(history), req, turnToken, turnCancel, fail) {
		return true
	}

	// Track the goroutine on activeTurns BEFORE attaching the persister or
	// emitting metadata events so graceful shutdown (DrainTurns) and external
	// update drains never seal a half-initialized turn as completed.
	if !s.admitActiveTurnOrAbort(conv.ID, buf, turnToken, turnCancel, fail) {
		s.restoreTurnPrivateWorkspace(conv, user)
		return true
	}

	// Wire incremental persistence so a crash mid-turn leaves a
	// recoverable ledger in turn_events. Non-fatal — if the DB is
	// flaky, live streaming still works; crash recovery just won't.
	s.attachTurnPersister(turnCtx, buf, user, conv.ID)
	s.startPatrolTurn(turnCtx, buf, queued, user, req.inputKind, turnID)

	// Attachment metadata (if any) is re-validated server-side, then split
	// by kind. Images flow into the model as multimodal vision input via
	// TurnInput.ImageAttachments; other files are staged into this
	// conversation's workspace and referenced by path, so view_file / bash /
	// run_python can reach them. Both kinds are named in the injected block
	// below so the agent sees what arrived.
	// Validated against the CALLER's own uploads subtree: naming another
	// user's upload path is a rejection, not a read (ADR-0058).
	validAttachments := s.validateAttachments(turnCtx, user, req.Attachments)
	imageAttachments, otherAttachments := splitAttachmentsByKind(validAttachments)
	// Copy non-image attachments into THIS conversation's workspace and
	// advertise those paths (ADR-0058). The uploads root is control-plane
	// state no sandbox mounts on either backend, so the staged copy is what
	// makes an attachment readable at all — and a path in one conversation's
	// workspace is not a path another conversation's turn was ever handed.
	// Images are exempt: their bytes reach the model host-side as vision
	// input, never through a sandbox read.
	otherAttachments = stageAttachmentsIntoWorkspace(turnCtx,
		userUploadsRoot(s.cfg.EmailAttachmentDir, user), conv.ID, otherAttachments)
	// Everything appended from here on is SERVER-INJECTED context, not
	// something the user typed: it is accumulated separately, persisted in its
	// own column (migration 056), and joined to the user's text only for the
	// provider call (agent.ComposeUserMessage). That split is what keeps a
	// branch copy — and the transcript's user bubble — free of the owner's
	// attachment paths and the admin's library listing. Chaining the SAME
	// appenders from an empty base preserves their byte layout, so
	// text+injected recomposes exactly the string this used to build.
	injected := appendAttachmentsBlock("", imageAttachments, otherAttachments)
	// Surface files persisted from earlier turns. The agent's run_python
	// kernel resets each turn but its workspace dir doesn't — without this,
	// a report downloaded on turn 1 gets forgotten by turn 4 even though
	// it's still on disk. Empty workspaces (first turn) skip the block, and
	// follow-up turns skip re-injecting an identical post-compaction inventory
	// (patrol wakes always re-announce).
	injected = appendWorkspaceInventoryBlockIfChanged(injected, tools.WorkspaceDirForConversation(conv.ID), req.inputKind, history)
	// A teammate's branch, on its first turn only: which shared files came
	// with it, and that the copied transcript's other file mentions did not
	// (ADR-0079). Without it the agent tries to open a withheld file the
	// transcript links to.
	injected = s.appendBranchFilesBlock(turnCtx, injected, conv.ID)
	// Note: the cross-chat shared file library (docs/SHARED-FILES.md) is
	// announced once in system-prompt Layer 1 (agent.ManagerOptions.SharedFilesPrompt)
	// rather than appended to every user turn, so it hits prompt caching across
	// turns/users and does not clutter plain chat messages with injected context.
	// The blocks below read the USER's words (handles, a /skill line,
	// connector hints). A resume turn's input is fleet's own notice, so they
	// have nothing to read there and are skipped.
	userWords := req.inputKind == ""
	// Composer context handles (#517, opt-in): expand any `@url:<url>` /
	// `@file:"path"` in the user's message into the turn context. A no-op when
	// disabled; failures degrade to notices so the turn always proceeds.
	if userWords {
		injected = s.applyContextHandles(turnCtx, injected, req.Message, conv.ID)
		// Explicit skill invocation (#513 phase 1): a message whose first line starts
		// with "/<skill-name>" (exact match against the bundle roster) gets a block
		// appended telling the agent to read that skill's SKILL.md now. Because the
		// block is persisted with the user message (as its injected context), the
		// transcript still records which skill was invoked. Unknown "/tokens" are
		// ignored — no block, no error.
		injected = s.applySkillInvocation(turnCtx, user, injected, req.Message)
		// Connector auto-recommendation (#512, opt-in): if the message is relevant to
		// an Optional connector the user hasn't enabled, note it so the agent can
		// suggest connecting it via /settings/connections (never auto-connecting).
		// "Enabled" is judged against the conversation's PERSISTED opt-in list —
		// the set the turn runs with — not only the creation-time request seed,
		// which later turns never carry.
		injected = s.applyConnectorRecommendations(injected, req.Message, s.effectiveOptionalMCPServersForCaller(turnCtx, user, conv), req.EnabledOptional)
		injected = appendMultiplayerSenderBlock(injected, conv, user)
		injected = appendDashboardViewBlock(injected, req.View, req.Board)
		injected = appendSidePanelBlock(injected, req.OpenItem)
	}
	// A patrol turn, or a turn in a multiplayer chat outside dashboard view,
	// is told which cards the chat is showing: its own replay may not hold
	// the turns that drew them.
	injected = appendConversationCardsBlock(injected, req.inputKind, fullHistory)
	// A patrol turn is also told which approval cards are still waiting on
	// its owner, so it neither repeats a staged action nor reports it done.
	injected = appendWaitingApprovalsBlock(injected, req.inputKind, waitingApprovals, time.Now())

	// Lockdown model migration, at the last moment before the client can be
	// TOLD about it: every fallible preparation above (history, memories,
	// turn registration) has succeeded, and the `conversation` event below
	// carries conv.Model to the browser, so a stored model that fell off the
	// allow-list is replaced only on a turn that actually launches. Migrating
	// earlier and then failing a preparation would leave the browser echoing
	// a slug the server had already replaced — a transient 500 turned into
	// 400s until reload. A failed write here is logged and the turn goes on
	// with the stored model; the manager's own guard then decides.
	if err := s.reconcileLockdownModelCtx(turnCtx, user, conv); err != nil {
		logging.From(turnCtx).Warn("lockdown: model migration write failed, running with the stored model", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
	}

	// If this conversation was materialized before its first message (for
	// example via Share in the composer on an empty draft) and still carries the
	// placeholder "New conversation" title without a manual rename, give it a
	// heuristic title from the admitted opening message right before emitting
	// the `conversation` event so a rejected turn never mutates the title.
	s.maybeSetPlaceholderTurnTitle(turnCtx, user, conv, len(history), req.Message, userWords)

	// Prime the buffer with the metadata events so a late reattach
	// still sees conversation identity + turn id in its replay. The
	// `user.message` event is replay-only — reattach reconstructs the
	// user bubble from it so the chat doesn't appear as just a stranded
	// "Thinking…" indicator with no question above it.
	effectiveMode := s.effectiveOwnerApprovalMode(turnCtx, convOwnerEmail(conv, user), conv)
	buf.Emit("conversation", map[string]any{
		"id":            conv.ID,
		"title":         conv.Title,
		"persona":       conv.Persona,
		"model":         conv.Model,
		"auto_approve":  effectiveMode != store.ConversationApprovalManual,
		"approval_mode": effectiveMode,
	})
	turnStarted := map[string]any{
		"turn_id": turnID,
		"persona": s.turnStartedPersona(conv),
	}
	// The turn's root span starts here, before turn.started, so a turn with
	// no request to continue (a queue drain) still publishes its trace. From
	// here on the turn always launches; runTurnAsync ends the span.
	turnCtx = startChatTurnSpan(turnCtx, conv.ID, turnID)
	// The trace this turn's spans join (#2052), when tracing is on, so a
	// client or an operator can go from the turn to its trace.
	if traceID := telemetry.TraceID(turnCtx); traceID != "" {
		turnStarted["trace_id"] = traceID
	}
	if queueRowID != "" {
		// Queue-drained turns carry their input id so clients correlate the
		// chip that just left the queue with the turn that runs it.
		turnStarted["input_id"] = queueRowID
		turnStarted["queued"] = true
	}
	// A turn fleet started itself (docs/RESUME-AFTER-APPROVAL.md): the client
	// renders its input as a notice, not as the user's message.
	buf.Emit("turn.started", withInputKind(turnStarted, "input_kind", req.inputKind))
	// `text` is what the USER typed; `injected_context` is the server-derived
	// suffix, carried as its own field so a client renders it outside the user
	// bubble (or not at all) instead of as words the user wrote. Reload agrees
	// with the live stream: the conversation GET splits the same two halves.
	// Omitted when empty so the common turn's frame does not grow.
	// Not the user's words when fleet started the turn: the same marker the
	// persisted entry carries (TextContent.Kind), so a reattach renders the
	// notice row the reload path renders.
	userEvent := buildUserMessageEvent(req.Message, req.inputKind, injected, conv, userWords, user, req.adminSender)
	buf.Emit("user.message", userEvent)
	if queueRowID != "" {
		// Same reason as the metadata events above: seed the queue snapshot so
		// a client that attaches to THIS turn learns the queue's current shape
		// from the replay. It cannot have learned it from the previous turn —
		// that buffer was already sealed when this drain was kicked, so the
		// settle-time queue.updated had no subscribers — and the row this turn
		// is running has since moved queued -> running, which is the
		// difference between a chip offering send-now/remove and an inert one.
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(reqCtx), 3*time.Second)
		s.emitQueueUpdate(qctx, user, conv.ID)
		qcancel()
	}

	// Run the turn in a goroutine so the buffer stays alive even if
	// this HTTP response disconnects. turnCtx is intentionally NOT
	// derived from r.Context(): the turn must outlive the HTTP request.
	//
	// releaseSlot must run exactly once, and BEFORE the tail drain — the
	// completing turn's own slot is what the next drained turn needs, and a
	// deferred-only release would deterministically starve the queue at cap.
	var releasedOnce sync.Once
	releaseOnce := func() { releasedOnce.Do(releaseSlot) }
	convSnapshot := cloneConversationSnapshot(conv)
	turnCtx = withAdminSender(turnCtx, req.adminSender)
	// Deliberate: the turn must outlive the HTTP request (see the detachment
	// comment above); Stop routes through /cancel.
	go func() {
		defer func() {
			s.activeTurnCount.Add(-1)
			s.activeTurns.Done()
		}()
		defer releaseOnce()
		// The sender is the authenticated user (postChat), or the user whose
		// queued row this drain launched — either way a person who signed in
		// and sent this turn, so their identity reaches the turn's MCP scope
		// for ${FLEET_USER_EMAIL} (ADR-0087). Conversations have exactly one
		// owner and store.Get is owner-scoped, so this is also the owner.
		buf.patrolFullHistory = req.patrolFullHistory
		s.runTurnAsync(turnCtx, turnCancel, buf, turnToken, convSnapshot, user, req.Message, injected, req.inputKind, req.typedByUser(), req.attended(), req.showsAutoSaveNotice, history, memories, projectInstructions, toAgentImageAttachments(imageAttachments), steer, agentcore.NewMCPUserIdentity(user))
		// The turn (and its deferred finishTurn) is done: settle this turn's
		// queue rows against the durable #798 record — the drained row
		// completes only if its user entry committed (a pre-commit failure
		// re-queues it; a 202-acknowledged input is never silently lost),
		// and uncommitted injected steers return to the queue unless a tool
		// dispatched after their injection (#823: the model may have acted on
		// the steer; re-running it could duplicate side effects, so those
		// rows cancel instead).
		requeued, cancelledSteers, serr := s.settleTurnInputs(buf, turnID, queueRowID)
		if directInputID != "" {
			s.settleDirectInput(directInputID, turnID)
		}
		if serr != nil {
			logging.From(turnCtx).Error("settle turn inputs failed", "turn_id", safe.LogSafe(turnID), "err", serr)
		}
		if cancelledSteers > 0 {
			logging.From(turnCtx).Warn("input queue: cancelled injected steers of a failed turn — tools dispatched after injection, re-running could duplicate side effects (#823)", "cancelled", cancelledSteers, "turn_id", safe.LogSafe(turnID))
		}
		s.emitQueueUpdate(context.WithoutCancel(reqCtx), user, conv.ID)
		releaseOnce()
		if requeued > 0 {
			// The re-queued row may be the FIFO head an immediate drain would
			// re-claim into the same pre-commit failure; waiting out the
			// bounded re-kick breaks livelock.
			s.rekickDrainAfter(conv.ID, 3*time.Second)
		} else {
			s.maybeDrainQueue(conv.ID)
		}
	}()

	if w != nil && r != nil {
		// Name the conversation on the response headers, before Attach writes
		// them (#1591). A brand-new chat's POST is the one request whose caller
		// does not yet know which conversation it is talking about, and the
		// `conversation` frame below can be lost with the socket; the header
		// arrives with the response itself, so a stream that dies immediately
		// still leaves the browser holding an id the recovery chain can probe.
		w.Header().Set(conversationIDHeaderName, conv.ID)
		w.Header().Set(turnIDHeaderName, turnID)
		// Attach this HTTP response as the initial subscriber. Blocks until
		// the turn finishes or the client disconnects. The client's declared SSE
		// capabilities (#194) filter which event types it receives; absent header =
		// full stream.
		caps := parseClientCapabilities(r.Header.Get(clientCapabilitiesHeaderName))
		if err := buf.AttachForViewer(r.Context(), 0, w, caps, user, conv.UserEmail); err != nil && !errors.Is(err, context.Canceled) {
			logging.From(turnCtx).Error("Attach failed", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", err)
		}
	}
	return true
}

// withInputKind sets frame[key] to a non-empty input kind
// (agent.InputKindApprovalResume) and leaves an ordinary turn's frame as it
// was.
func withInputKind(frame map[string]any, key, kind string) map[string]any {
	if kind != "" {
		frame[key] = kind
	}
	return frame
}

func appendMultiplayerSenderBlock(injected string, conv *store.Conversation, user string) string {
	if conv != nil && conv.Multiplayer && user != "" {
		return injected + "\n\n[Multiplayer chat: message sent by " + user + "]"
	}
	return injected
}

func buildUserMessageEvent(message, inputKind, injected string, conv *store.Conversation, userWords bool, user, adminSender string) map[string]any {
	_ = userWords
	// created_at (Unix seconds) is when the turn started, the time the stored
	// user entry carries: a viewer that attaches later, or to a turn someone
	// else or a patrol started, shows when the message was sent, not when the
	// frame was replayed.
	userEvent := withInputKind(map[string]any{"text": message, "created_at": time.Now().Unix()}, "kind", inputKind)
	if injected != "" {
		userEvent["injected_context"] = injected
	}
	if conv != nil && (conv.Multiplayer || (conv.UserEmail != "" && !pgtext.SameEmail(conv.UserEmail, user))) && user != "" {
		userEvent["sender_email"] = user
	}
	if adminSender != "" && inputKind == agent.InputKindAdminMessage {
		// Not sender_email: the turn is the owner's (see TextContent.AdminEmail).
		// Only the message's own entry names its writer (adminEmailForTurn); a
		// resume carrying it on is fleet's notice.
		userEvent["admin_email"] = adminSender
	}
	return userEvent
}

// seedConversationMCP persists a brand-new conversation's pre-chat Tools
// picker state: the optional-server opt-in list and the per-connector seat
// overrides (#988). The opt-in list is intersected with the whitelist (bundle
// catalog + the caller's remote servers — the picker lists both as
// toggleable) so a bad frontend can't persist garbage (mirrors POST
// /conversations/{id}/mcp-servers); a seat the user does not hold is a 400
// rather than a silent drop. Returns false after writing an error response.
func (s *Server) seedConversationMCP(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, enabledOptional []string, mcpAccounts map[string]mcpAccountChoice, autoApprove *bool, approvalMode *string) bool {
	var parsedMode string
	if approvalMode != nil {
		var ok bool
		parsedMode, ok = store.ParseConversationApprovalMode(*approvalMode)
		if !ok {
			http.Error(w, "invalid approval_mode: must be manual, auto, or autonomous", http.StatusBadRequest)
			return false
		}
		if parsedMode == store.ConversationApprovalAutonomous && !s.requireAutonomousAcceptance(w, r, user) {
			return false
		}
	}
	if enabledOptional != nil {
		clean := cleanOptionalServerNames(enabledOptional, s.optionalServerWhitelist(r.Context(), user))
		if len(clean) > 0 || len(conv.OptionalMCPServersEnabled) > 0 {
			if err := s.store.SetOptionalMCPServers(r.Context(), user, conv.ID, clean); err != nil {
				writeInternalError(w, r, err)
				return false
			}
		}
		conv.OptionalMCPServersEnabled = clean
	}
	if len(mcpAccounts) > 0 {
		accounts, verr := s.cleanMCPAccounts(r.Context(), user, mcpAccounts)
		if verr != nil {
			http.Error(w, verr.Error(), http.StatusBadRequest)
			return false
		}
		if len(accounts) > 0 {
			if err := s.store.SetConversationMCPAccounts(r.Context(), user, conv.ID, accounts); err != nil {
				writeInternalError(w, r, err)
				return false
			}
			conv.MCPAccounts = accounts
		}
	}
	if approvalMode != nil {
		if parsedMode != store.ConversationApprovalManual {
			if err := s.store.SetApprovalMode(r.Context(), user, conv.ID, parsedMode); err != nil {
				writeInternalError(w, r, err)
				return false
			}
		}
		conv.ApprovalMode = parsedMode
		conv.AutoApprove = parsedMode != store.ConversationApprovalManual
	} else if autoApprove != nil && *autoApprove {
		if err := s.store.SetAutoApprove(r.Context(), user, conv.ID, true); err != nil {
			writeInternalError(w, r, err)
			return false
		}
		conv.AutoApprove = true
		conv.ApprovalMode = store.ConversationApprovalAuto
	}
	return true
}

// turnStore is the store a turn commits its history through: the server's,
// unless the launcher set buf.userCommitStore (see webhookCommitStore).
func (s *Server) turnStore(buf *turnBuffer) chatStore {
	if buf.userCommitStore != nil {
		return buf.userCommitStore
	}
	return s.store
}

// runTurnAsync executes the agent turn, persists the result, emits the
// optional title_updated event, and then finishes the buffer. Lives in
// its own goroutine so the HTTP POST can disconnect without killing
// generation.
// chatTurnSpanKey carries a turn's chat.turn root span, started by the launch
// path before turn.started and ended by runTurnAsync.
type chatTurnSpanKey struct{}

// startChatTurnSpan starts the turn's chat.turn root span under ctx (the
// request's trace, when there is one) and returns ctx carrying it.
func startChatTurnSpan(ctx context.Context, convID, turnID string) context.Context {
	ctx, span := telemetry.Start(ctx, "chat.turn", trace.WithAttributes(
		telemetry.AttrConvID.String(convID),
		telemetry.AttrTurnID.String(turnID),
	))
	return context.WithValue(ctx, chatTurnSpanKey{}, span)
}

// chatTurnSpan returns the chat.turn span startChatTurnSpan put on ctx.
func chatTurnSpan(ctx context.Context) (trace.Span, bool) {
	span, ok := ctx.Value(chatTurnSpanKey{}).(trace.Span)
	return span, ok
}

// turnContext gives a turn's detached context the identity of what started
// it (#2052): the turn's context is detached from the request's lifetime, not
// from its identity. Every log line of the turn carries conv_id, turn_id,
// user_id and the ids the starting request carried (request_id), and the
// turn's spans continue the request's trace. parent may be a request-less
// context (a queue drain): the turn's own ids are still set.
func turnContext(turnCtx, parent context.Context, convID, turnID, user string) context.Context {
	turnCtx = logging.WithAttrs(turnCtx, logging.Attrs(parent)...)
	turnCtx = logging.WithTurn(turnCtx, convID, turnID)
	turnCtx = logging.WithUser(turnCtx, user)
	return telemetry.ContextWithRemoteParent(turnCtx, parent)
}

// recordTurnSpend writes the turn's turn_metrics row — what per-principal
// budgets, the admin dashboard and usage analytics read — and the per-model
// cost/token counters (#176). runTurnAsync calls it once per turn: for a
// completed turn, a cancelled one (flagged as such; a Stop before the first
// completion records a zero-usage row), and a turn that ended in an error
// after the provider billed it (a provider failure after paid steps, a
// history save that failed). model is the model the turn ran on
// (spendModel), which the row keeps so the usage report names the turn's
// model even after the chat switches. Its own context: turnCtx may already be cancelled
// by a Stop, and the row must still land.
func (s *Server) recordTurnSpend(turnCtx context.Context, convID, user, model string, res *TurnResult) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(turnCtx), 10*time.Second)
	defer cancel()
	if err := s.store.RecordTurn(ctx, store.TurnMetric{
		ConversationID:      convID,
		UserEmail:           user,
		CompletedAt:         time.Now().Unix(),
		CostUSD:             res.CostUSD,
		PromptTokens:        res.PromptTokens,
		CompletionTokens:    res.CompletionTokens,
		CachedTokens:        res.CachedTokens,
		CacheCreationTokens: res.CacheCreationTokens,
		ReasoningTokens:     res.ReasoningTokens,
		Cancelled:           res.Cancelled,
		Model:               model,
	}); err != nil {
		logging.From(turnCtx).Error("RecordTurn failed", "err", err)
	}
	metrics.RecordTurnUsage(res.Model, res.CostUSD, res.PromptTokens, res.CompletionTokens, res.CachedTokens)
}

// spendModel is the model a turn's spend row names: the conversation's
// model the turn launched on, in the form the chat stores it (the form its
// earlier rows, the pinned models and the task side use), unless the turn
// finished on another model (a patrol's fallback, a model failover). Then
// the model that served it is the one that billed it, and its row says so:
// paid fallback spend filed under a zero-rated chat model would be counted
// as included (F-81).
func spendModel(turnModel string, res *TurnResult) string {
	if res != nil && res.FellBack && strings.TrimSpace(res.Model) != "" {
		return res.Model
	}
	return turnModel
}

func (s *Server) runTurnAsync(
	turnCtx context.Context,
	turnCancel context.CancelFunc,
	buf *turnBuffer,
	turnToken uint64,
	conv *store.Conversation,
	// userInput is what the user typed; injectedContext is this turn's
	// server-derived suffix (attachment manifest, workspace inventory, shared
	// library, expanded handles, skill note, connector hints). They travel
	// separately all the way into TurnInput: the run loop joins them for the
	// provider call and persists them in separate columns (ADR-0058).
	user, userInput, injectedContext string,
	// inputKind marks a turn fleet started itself (agent.TurnInput.InputKind);
	// "" for a turn the user typed.
	inputKind string,
	// mineMemories says a person typed userInput to the assistant, so the
	// memory auto-indexer may look in it for facts about them. Each caller
	// states it: inputKind alone does not (a webhook's payload has none).
	mineMemories bool,
	// attended is agent.TurnInput.Attended. Each caller states it, for the
	// same reason: a webhook turn's inputKind is empty too.
	attended bool,
	// showsAutoSaveNotice is chatRequest's: whether what is mined may be
	// saved without a card.
	showsAutoSaveNotice bool,
	history []agent.HistoryEntry,
	memories []string,
	projectInstructions string,
	imageAttachments []agent.ImageAttachment,
	steer *steerMailbox,
	// mcpUser is the signed-in user who sent this turn, for the bundle's
	// ${FLEET_USER_EMAIL} env token (ADR-0087); zero for a turn nobody signed
	// in sent (a webhook trigger), which drops those keys.
	mcpUser agentcore.MCPUserIdentity,
) {
	// Turn-start timestamp, for the turn's tool-call audit rows whose call
	// never reached a tool (every other row carries the call's own start; see
	// deriveToolCallEntries).
	startedAt := time.Now()
	startedAtUnix := startedAt.Unix()
	buf.inputKind = inputKind
	// The shared turn boundary (#2052): whatever launched the turn (a /chat
	// request, a queue drain, a webhook), its log lines carry conv_id,
	// turn_id and user_id. Re-attaching replaces, never duplicates.
	turnCtx = logging.WithTurn(turnCtx, conv.ID, buf.turnID)
	turnCtx = logging.WithUser(turnCtx, user)
	// The turn's root span (#2052): the agent loop, model, tool, sandbox,
	// broker and DB spans of this turn are its descendants. The launch path
	// started it before emitting turn.started (startChatTurnSpan); one that
	// did not gets it here. Ended last (the first defer), so it covers the
	// cleanup the deferred calls below do, and records the turn's failure
	// (turnErr) — a user's Stop is not one.
	turnSpan, ok := chatTurnSpan(turnCtx)
	if !ok {
		turnCtx = startChatTurnSpan(turnCtx, conv.ID, buf.turnID)
		turnSpan, _ = chatTurnSpan(turnCtx)
	}
	var turnErr error
	defer func() { telemetry.End(turnSpan, turnErr) }()
	// Order matters: finishTurn must seal the buffer and schedule
	// retention AFTER title_updated has been emitted. turnCancel runs
	// first to release any resources the agent still holds.
	defer s.finishTurn(conv.ID, turnToken)
	defer s.restoreTurnPrivateWorkspace(conv, user)
	defer turnCancel()
	// This goroutine is intentionally detached from the HTTP request, so an
	// unrecovered panic here would crash the whole single-host process. Recover
	// so a panic fails only THIS turn. Registered after the cleanup defers, so it
	// runs FIRST on unwind: emit a terminal error, then turnCancel + finishTurn
	// seal the buffer and the user sees an error instead of a stuck "Thinking…".
	defer safe.RecoverContext(turnCtx, "httpapi.runTurnAsync", func(any) {
		turnErr = errTurnPanicked
		// One terminal frame per turn. A panic after the turn already
		// emitted its own (in the post-turn work: the ledger, the title,
		// memory indexing, escalation) leaves that frame the turn's last: a
		// second one would mark a reply the user saw finish as failed, and
		// Finish, which records the LAST terminal frame, would store the turn
		// as an error although its history committed complete.
		if buf.terminalOutcome() == "" {
			buf.Emit("turn.error", map[string]any{"message": errTurnFailed.Error()})
		}
	})

	// The live turn bar's first snapshot: the engine's own starts with its first
	// model call, after the turn's sandbox and connectors are up.
	buf.Emit(agentcore.EventTurnProgress, map[string]any{})

	// Mock mode: short-circuit the LLM loop with a scripted stream for
	// Playwright + CI. Skips history replay + provider call entirely.
	if s.cfg.MockMode {
		if err := runMockTurn(turnCtx, s.turnStore(buf), conv, buf.turnID, userInput, buf); err != nil {
			turnErr = err
			logging.From(turnCtx).Error("runMockTurn error", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", err)
		}
		sweepCtx, cancel := context.WithTimeout(context.WithoutCancel(turnCtx), 10*time.Second)
		defer cancel()
		s.sweepRetention(sweepCtx)
		return
	}

	// Availability layer (unified connector UX): drop opted-in servers the
	// user has since disabled on the connections page, and carry their default
	// credential-account seats into the turn.
	optionalEnabled, accountDefaults, extraAccounts := s.applyConnectorPrefs(turnCtx, user, s.effectiveOptionalMCPServersForCaller(turnCtx, user, conv), conv.MCPAccounts)

	// User-authored skills (docs/SKILLS.md phase 2): sync the caller's active
	// skills into this conversation's workspace and hand the roster to the
	// prompt builder. Best-effort — a failure runs the turn without them.
	userSkills := s.materializeUserSkills(turnCtx, user, conv.ID)

	// Durable turn journal + gated terminal commit (#798). The journal writer
	// runs inside the agent loop (tool intent before dispatch, governed result
	// before the next provider step); the commit pair brackets the turn: the
	// user entry commits before the first provider call, and the terminal
	// projection commits before turn.completed / turn.cancelled is advertised.
	// The escalation classifier (docs/CHAT-ESCALATION.md) runs alongside the
	// turn so it never delays the reply; escalateAfterTurn reads its answer.
	check := s.startStruggleCheck(conv, history, userInput, inputKind)
	// Every exit that does not reach escalateAfterTurn (a failed turn, a
	// recovered panic) still counts the request already sent, once.
	checkHandedOff := false
	defer func() {
		if !checkHandedOff {
			s.discardStruggleCheck(check)
		}
	}()

	journal := newTurnJournalWriter(s.store, buf.turnID)
	commits := &turnCommits{store: s.turnStore(buf), convID: conv.ID, turnID: buf.turnID, journal: journal,
		// The user row's id the moment it is stored, in the same frame the
		// finished turn sends with every row (below). A turn that fails after
		// this sends no other, and without the id its prompt could not be
		// named for Edit or Retry to delete.
		onUserCommitted: func(id int64) {
			buf.promptRow.Store(id)
			buf.Emit("history.persisted", map[string]any{
				"entries": []map[string]any{{"id": id, "role": "user"}},
			})
		},
		onTerminalCommitted: func() { buf.replyStored.Store(true) },
	}
	turnCtx, turnPersona, personaLayer, turnStager, availableOptional, senderEmail, injectedContext := s.prepareTurnExecutionContext(
		turnCtx, conv, user, inputKind, userInput, injectedContext, buf, commits.hasCommittedUser,
	)
	if steer != nil { // a webhook turn has none: it asks about every email
		turnStager.mayUseEmailGrants = steer.emailGrants.Load
	}
	// The model the turn runs on, kept for its spend row: conv.Model can be
	// changed for the chat's next turn while this one runs.
	turnModel := conv.Model
	onReplyStored := func() {
		// Only a webhook's turn has no steer mailbox.
		if replyIsForSomeone(inputKind, steer == nil) {
			finishedAt := time.Now().UnixMilli()
			s.markReplyReady(turnCtx, user, conv.ID, commits.lastID(), finishedAt)
			s.scheduleReplyAlert(user, conv.ID, startedAt, finishedAt)
		}
	}
	res, err := s.agent.RunTurn(turnCtx, TurnInput{
		UserMessage:                 userInput,
		InjectedContext:             injectedContext,
		Persona:                     turnPersona,
		UserPersona:                 personaLayer,
		Model:                       turnModel,
		History:                     history,
		Memories:                    memories,
		ProjectInstructions:         projectInstructions,
		ConversationID:              conv.ID,
		UserEmail:                   user,
		OptionalMCPServersEnabled:   optionalEnabled,
		AvailableOptionalMCPServers: availableOptional,
		MCPAccountDefaults:          accountDefaults,
		MCPExtraAccounts:            extraAccounts,
		UserSkills:                  userSkills,
		SkillProposer:               &skillProposer{ctx: turnCtx, store: s.store, user: user},
		Lockdown:                    s.lockdownApplies(conv.Lockdown),
		ImageAttachments:            imageAttachments,
		UploadsRoot:                 userUploadsRoot(s.cfg.EmailAttachmentDir, user),
		ThinkingConfig:              resolveThinkingConfig(conv.ThinkingConfig, s.cfg.DefaultThinkingBudgetTokens),
		ApprovalStager:              turnStager,
		MemoryProposer: &memoryProposer{
			ctx:            turnCtx,
			store:          s.store,
			conversationID: conv.ID,
			userEmail:      user,
			sink:           buf,
			origin:         "tool",
		},
		TurnJournal:    journal,
		CommitUser:     commits.commitUser,
		CommitTerminal: commits.commitTerminal,
		OnReplyStored:  onReplyStored,
		SteerSource:    steerSourceOrNil(steer),
		Finish:         buf.finish,
		LiveProgress:   true,
		InputKind:      inputKind,
		Attended:       attended,
		// A patrol run leaves a record for the next one, and is sent the whole
		// chat when its schedule says so (patrol_sleep.go).
		PatrolFullHistory: buf.patrolFullHistory,
		PatrolSleep:       s.patrolSleep(user, conv.ID, inputKind, journal),
		SenderEmail:       senderEmail,
		AdminEmail:        adminEmailForTurn(turnCtx, inputKind),
		MCPUser:           mcpUser,
		// A connector the turn went without because its sign-in has expired:
		// a patrol run says so in its result.
		OnConnectorNeedsSignIn: buf.patrol.needsSignIn,
	}, buf)
	buf.patrol.engineReturned(turnCtx.Err(), err)
	s.cancelAutoSubmitsIfTurnStopped(turnCtx, conv.ID)
	// The turn's spend is recorded exactly once, whichever way it ended: a
	// completed or cancelled turn always, and a turn that ended in an error
	// whenever its run was billed (RunTurn returns that usage with the error).
	// A finished turn records it inline below, as soon as its persistence
	// starts, so the row does not wait behind the post-turn work (title,
	// memory indexing, escalation) that follows. A failed turn records it
	// from this defer, after its terminal frame below is emitted (a slow
	// store never holds that back) and before finishTurn seals the buffer;
	// the defer also covers a panic anywhere after this point.
	spendRecorded := false
	recordSpend := func() {
		if spendRecorded {
			return
		}
		spendRecorded = true
		s.recordTurnSpend(turnCtx, conv.ID, user, spendModel(turnModel, res), res)
	}
	if err == nil || res.Billed() {
		defer recordSpend()
	}
	if err != nil {
		// No card for a failed turn; the deferred drain above counts the
		// classifier request already sent.
		// The resilience layer inside RunTurn emits `turn.model_required`
		// itself on any non-cancellation failure (see agent/resilience.go).
		// Avoid emitting a redundant — and misleading — `turn.error` in
		// that case; the frontend already has the structured reason and
		// model slug it needs.
		if errors.Is(err, context.Canceled) && turnCtx.Err() != nil {
			// A Stop cancelled the turn before the engine could report it
			// cancelled itself (preflight, say — e.g. while the turn's MCP
			// scope was still opening): advertise the cancellation, not an
			// error. A Stop is confirmed only by turn.cancelled, so a
			// turn.error here would read as a failure of the turn's own —
			// and so would an "error" log line, which is what operators grep.
			logging.From(turnCtx).Info("RunTurn cancelled before it finished", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
			buf.Emit("turn.cancelled", map[string]any{"reason": "cancelled", "user_email": user})
			return
		}
		turnErr = err
		logging.From(turnCtx).Error("RunTurn error", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
		if !errors.Is(err, ErrModelSelectionRequired) {
			buf.Emit("turn.error", map[string]any{"message": turnErrorMessage(err), "user_email": user})
		}
		// The rows a failed turn did store, named like a finished turn's
		// (below), so the client that followed it knows them for its own.
		if entries := commits.failedTurnEntries(); entries != nil {
			buf.Emit("history.persisted", map[string]any{"entries": entries})
		}
		return
	}

	// Persist with a fresh context. turnCtx may already be cancelled if
	// the turn ended via Stop; RunTurn handles that gracefully and
	// returns a partial TurnResult, but the DB writes below need a
	// live context. A 10s budget is plenty for Postgres + a small
	// title generation; if anything in the persist path takes longer
	// than that something's actually wrong and timing out is the right
	// call.
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(turnCtx), 10*time.Second)
	defer persistCancel()

	// Canonical history was committed INSIDE RunTurn (#798): the user entry
	// before the first provider call, the rest transactionally before the
	// terminal event was advertised. Here we only tell the live stream which
	// DB rows this turn's messages became, so the client can backfill
	// Message.dbId without a reload — the Branch button (#454) only renders
	// for persisted messages. Emitted after turn.completed and before
	// finishTurn seals the buffer, so live AND replayed streams carry it.
	if userID, ids := commits.persisted(); userID > 0 {
		buf.Emit("history.persisted", map[string]any{
			"entries": historyPersistedEntries(res.NewHistory, append([]int64{userID}, ids...)),
		})
	}

	// Tool-call audit ledger (#224): derive one row per tool call from the same
	// accumulated history we just persisted, so the choke point is the existing
	// event flow rather than a new instrumentation point in the hot loop. Args
	// are redacted before insertion (see deriveToolCallEntries). Best-effort: a
	// failure is logged but never fails the turn — the ledger is observability,
	// not a turn-blocking dependency.
	if entries := deriveToolCallEntries(res.NewHistory, conv.ID, buf.turnID, user, startedAtUnix, buf.toolTimingsSnapshot(), buf.cardStaged); len(entries) > 0 {
		if err := s.store.RecordToolCalls(persistCtx, entries); err != nil {
			logging.From(turnCtx).Error("RecordToolCalls failed", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", err)
		}
	}

	// The finished turn's spend, now (see recordSpend above), plus a
	// turn-timeout counter (#176) when the turn ended because its wall-clock
	// deadline fired (as opposed to a user Stop, which cancels turnCtx without
	// a deadline error).
	recordSpend()
	if errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
		metrics.RecordTurnTimeout("interactive")
	}

	// First-turn auto-title: on the opening turn, summarize the exchange
	// into a 5-7 word sidebar title. Emits via the buffer so both the
	// initial client and any reattach see it.
	// A chat whose title is locked (a kept title at create, a rename before
	// the turn) is not titled at all, which saves the titling model's call;
	// a rename during the turn is caught by UpdateTitle's guard below.
	if s.cfg.LiveAutoTitle() && len(history) == 0 && !conv.TitleLocked && !res.Cancelled && strings.TrimSpace(res.FinalText) != "" {
		// Independent of persistCtx (and the request — this whole goroutine
		// is detached): titling makes its own LLM call, and sharing persistCtx's
		// 10s budget would let it starve the post-turn sweep below. The wait
		// never blocks the user — the title lands via buf.Emit + reattach. 18s
		// is wide margin over the default titling model's ~2-3s (SuggestTitle's
		// own 20s deadline is the backstop); a slower configured model that
		// overruns just leaves the default title in place.
		titleCtx, cancel := context.WithTimeout(context.WithoutCancel(turnCtx), 18*time.Second)
		title := s.agent.SuggestTitle(titleCtx, userInput, res.FinalText)
		cancel()
		if title != "" {
			// UpdateTitle is locked-guarded (#302): if the user manually renamed
			// the conversation mid-turn it returns ErrTitleLocked — a benign skip,
			// not an error, and we must NOT emit the overwrite to the sidebar.
			switch err := s.store.UpdateTitle(persistCtx, convOwnerEmail(conv, user), conv.ID, title); {
			case err == nil:
				buf.Emit("conversation.title_updated", map[string]any{
					"id":    conv.ID,
					"title": title,
				})
			case errors.Is(err, store.ErrTitleLocked):
				// user renamed it; leave their name in place.
			default:
				logging.From(turnCtx).Error("auto-title UpdateTitle failed", "err", err)
			}
		}
	}

	// Auto-archive (#282): file away unpinned conversations untouched for
	// FLEET_AUTO_ARCHIVE_AFTER_DAYS. Runs before the sweep so freshly archived
	// rows are exempt from the cap eviction on the same pass. Disabled (no-op)
	// unless the operator opts in (default 0). Opportunistic, like the sweep.
	if s.cfg.AutoArchiveAfterDays > 0 {
		if n, err := s.store.AutoArchiveOlderThan(persistCtx,
			time.Duration(s.cfg.AutoArchiveAfterDays)*24*time.Hour); err != nil {
			logging.From(turnCtx).Error("post-turn auto-archive error", "err", err)
		} else if n > 0 {
			logging.From(turnCtx).Info("auto-archive: conversations archived", "count", n)
		}
	}

	// Reclaim expired conversations, terminal input-queue rows, aged-out turn
	// ledgers, attachment files and orphaned workspace dirs. Rate-gated (see
	// maintenance.go): this is the prompt-cleanup optimization, and cmd/fleet's
	// maintenance ticker is the guarantee that it happens on an idle box too.
	// Pending/running/injected queue work and running turns are never
	// retention-eligible.
	s.runPostTurnMaintenance(persistCtx)

	// Conversation memory auto-indexing (#234): when enabled, mine the user's
	// message for durable facts and surface each NEW one as a memory PROPOSAL — the
	// SAME seam the propose_memory tool uses, so nothing is written live without
	// the user's Save (or their opt-in to automatic saving, ADR-0128). Runs LAST
	// so the drain-critical sweeps above never wait on its LLM call, and its context is derived from turnCtx (not Background) so a
	// shutdown/Stop force-cancel propagates into the in-flight extraction rather
	// than pinning the drain. Best-effort: any error is swallowed. Skips
	// cancelled/empty turns. On by default (ADR-0111);
	// FLEET_MEMORY_AUTOINDEX_ENABLED or the admin setting turns it off.
	// Only a turn a person typed is mined: a webhook payload, a patrol, a
	// resume notice or an administrator's message says nothing by the user.
	if s.cfg.LiveMemoryAutoIndexEnabled() && mineMemories && !res.Cancelled && strings.TrimSpace(res.FinalText) != "" {
		memCtx, memCancel := context.WithTimeout(turnCtx, 30*time.Second)
		s.autoIndexMemories(memCtx, buf, conv, user, userInput, showsAutoSaveNotice)
		memCancel()
	}

	// Offer the advanced model if the turn struggled or the user is pushing
	// back (docs/CHAT-ESCALATION.md). LAST, so the stream closes right after a
	// card lands: until it closes the client counts the turn as streaming and
	// would hold a Switch & retry click (ChatTranscript queues it). The
	// classifier has been running since the turn began, so this rarely waits.
	// Its own context: persistCtx's 10s budget may be spent by now.
	escCtx, escCancel := context.WithTimeout(context.WithoutCancel(turnCtx), 10*time.Second)
	checkHandedOff = true
	s.escalateAfterTurn(escCtx, buf, conv, user, history, res, check)
	escCancel()
}

func (s *Server) prepareTurnExecutionContext(
	turnCtx context.Context,
	conv *store.Conversation,
	user, inputKind, userInput, injectedContext string,
	buf *turnBuffer,
	userCommitted func() bool,
) (
	context.Context,
	string,
	*agent.UserPersonaLayer,
	*approvalStager,
	[]agent.OptionalServerInfo,
	string,
	string,
) {
	turnCtx = tools.WithChatPatrolHandler(turnCtx, s.newChatPatrolHandler(conv, user, buf))
	turnCtx = tools.WithSharedFileWriteHandler(turnCtx, s.newSharedFileWriteHandler(conv, user))
	turnCtx = tools.WithDownloadLedger(turnCtx, tools.WorkspaceDirForConversation(conv.ID), s.store.DownloadLedger(store.ConversationDownloadScope(conv.ID)))
	turnCtx = tools.WithManageTasksShowHandler(turnCtx, s.newManageTasksShowHandler(user))
	turnCtx = tools.WithPersonaStudioHandler(turnCtx, s.newPersonaStudioHandler(user))
	turnCtx = tools.WithConnectorStudioHandler(turnCtx, s.newConnectorStudioHandler(conv, user))
	turnCtx = tools.WithPlaywrightBrowserContext(turnCtx, s.newPlaywrightBrowserContext(conv, user))

	var turnPersona string
	var personaLayer *agent.UserPersonaLayer
	if pgtext.SameEmail(conv.UserEmail, user) || conv.UserEmail == "" {
		turnPersona, personaLayer = s.resolveTurnPersona(turnCtx, conv)
	} else {
		callerConv := *conv
		callerConv.UserEmail = user
		turnPersona, personaLayer = s.resolveTurnPersona(turnCtx, &callerConv)
	}

	turnStager := s.newTurnStager(turnCtx, conv, user, buf)
	turnStager.inputKind = inputKind
	var availableOptional []agent.OptionalServerInfo
	if !unattendedTurn(turnCtx, inputKind) {
		availableOptional = s.availableOptionalConnectorsForUser(turnCtx, user, conv.MCPAccounts)
		turnCtx = tools.WithEnableMCPConnectorsHandler(turnCtx, s.newEnableMCPConnectorsHandler(conv, user, buf, turnStager, availableOptional))
	}
	// Wired on patrol turns too: a patrol refreshes dashboard panels with
	// show_ui, and a card it replaces or supersedes must stop that card's
	// countdown like any other turn's would. The handler itself never arms a
	// countdown on a patrol turn.
	turnCtx = tools.WithShowUIDisplayedHandler(turnCtx, s.newShowUIDisplayedHandler(conv, user, inputKind, userInput, buf, turnStager, userCommitted))
	senderEmail := ""
	if conv.Multiplayer || (conv.UserEmail != "" && !pgtext.SameEmail(conv.UserEmail, user)) {
		senderEmail = user
	}
	promptConv := conv
	if s.store != nil && conv != nil && conv.ID != "" {
		if latest, lerr := s.store.Get(turnCtx, convOwnerEmail(conv, user), conv.ID); lerr == nil && latest != nil {
			cp := *conv
			cp.AutoApprove = latest.AutoApprove
			cp.ApprovalMode = latest.ApprovalMode
			promptConv = &cp
		}
	}
	injectedContext = s.appendTurnApprovalModeContext(turnCtx, injectedContext, promptConv, user, inputKind)
	return turnCtx, turnPersona, personaLayer, turnStager, availableOptional, senderEmail, injectedContext
}

func (s *Server) appendTurnApprovalModeContext(ctx context.Context, injectedContext string, conv *store.Conversation, user, inputKind string) string {
	ownerEmail := convOwnerEmail(conv, user)
	if conv == nil || !pgtext.SameEmail(ownerEmail, user) {
		return injectedContext
	}
	if adminTurn(ctx, inputKind) {
		// The stager runs an administrator's message, and every resume
		// carrying it on, in Manual whatever the chat's mode
		// (approvalStager.effectiveApprovalMode), so no note promises the
		// model otherwise.
		return injectedContext
	}
	var note string
	switch s.effectiveOwnerApprovalMode(ctx, ownerEmail, conv) {
	case store.ConversationApprovalAutonomous:
		if unattendedTurn(ctx, inputKind) {
			note = "[Conversation approval mode: autonomous. Bundle-configured critical tools and self-addressed emails to the owner run without asking and record receipt cards in chat; external emails/chats/invites, recurring schedules, connector_studio probes/writes, destructive storage/permission actions, bundle-blocked tools, and git push still stage an approval card.]"
		} else {
			note = "[Conversation approval mode: autonomous. Bundle-configured critical tools, optional connectors, self-addressed emails to the owner, and eligible prefilled show_ui forms (after a 10s server countdown) run without asking and record receipt cards in chat; external emails/chats/invites, recurring schedules (schedule_task, manage_tasks, chat_patrol create/update), connector_studio probes/writes, destructive storage/permission actions, bundle-blocked tools, and git push still stage an approval card.]"
		}
	case store.ConversationApprovalAuto:
		note = "[Conversation approval mode: auto. Routine session-approvable workspace tools run without approval cards; per-call external writes, emails, schedules, and engine-floor actions still stage an approval card unless the owner switches this chat to Autonomous mode.]"
	default:
		return injectedContext
	}
	if injectedContext == "" {
		return note
	}
	return injectedContext + "\n\n" + note
}

// revalidateOwnerTurnAccess guards an owner's submission against a transfer
// of the chat (docs/CHAT-TRANSFER.md), or a delete of it
// (conversation_removal.go), that lands between the moment the conversation
// was loaded and the moment the turn registers. It records the
// conversation's ownership epoch on the steer mailbox (the delete count is
// recorded by revalidateMultiplayerTurnAccess); registerTurnGated refuses the
// turn if a transfer or a delete has happened since. A chat this process has
// transferred or deleted before is also re-read, in case that committed
// before they were recorded. A chat neither transferred nor deleted here
// costs two map reads.
func (s *Server) revalidateOwnerTurnAccess(
	ctx context.Context,
	user string,
	conv *store.Conversation,
	steer *steerMailbox,
	queued *queuedLaunch,
	releaseSlot func(),
	fail func(int, error),
) bool {
	epoch := s.currentOwnershipEpoch(conv.ID)
	if steer != nil {
		steer.ownerChecked, steer.ownerEpoch = true, epoch
	}
	if epoch == 0 && !s.removedHere(conv.ID) {
		return true
	}
	rechecked, err := s.getOwnedOrMultiplayerConversation(ctx, user, conv.ID)
	if err != nil {
		fail(http.StatusInternalServerError, err)
		return false
	}
	if rechecked != nil && pgtext.SameEmail(rechecked.UserEmail, user) {
		return true
	}
	if queued != nil {
		if releaseSlot != nil {
			releaseSlot()
		}
		s.terminalizeQueueRow(conv.ID, queued.rowID, queued.claimTurnID, store.InputStateCancelled)
		return false
	}
	fail(http.StatusNotFound, errors.New("conversation not found"))
	return false
}

// newTurnStager builds the approval stager for one chat turn. The post-turn
// escalation check builds a second one with a fresh context, so both stage
// cards on the same stream under the same timeouts.
func (s *Server) newTurnStager(ctx context.Context, conv *store.Conversation, user string, buf *turnBuffer) *approvalStager {
	ownerEmail := convOwnerEmail(conv, user)
	isOwner := pgtext.SameEmail(ownerEmail, user)
	initialMode := store.ConversationApprovalManual
	if isOwner {
		initialMode = s.effectiveOwnerApprovalMode(ctx, ownerEmail, conv)
	}
	return &approvalStager{
		ctx:             ctx,
		store:           s.store,
		conversationID:  conv.ID,
		userEmail:       user,
		ownerEmail:      ownerEmail,
		sink:            buf,
		mcpBroker:       s.agent.MCPBroker(),
		mcpCatalog:      s.agent.MCPCatalog(),
		sessionRegistry: s.sessionApprovals,
		mayUseChatWideApproval: func(c context.Context) bool {
			return s.mayUseChatWideApproval(c, user, conv.ID)
		},
		// Live (admin Features panel > env, #225): read per turn at stager
		// construction so an edit governs the next staged card, no restart.
		globalTimeoutSeconds: s.cfg.LiveApprovalTimeoutSeconds(),
		convTimeoutSeconds:   conv.ApprovalTimeoutSeconds,
		convAutoApprove:      isOwner && conv.AutoApprove,
		convApprovalMode:     initialMode,
		liveAutoApprove: func(c context.Context) bool {
			if !isOwner {
				return false
			}
			latest, err := s.store.Get(c, ownerEmail, conv.ID)
			if err != nil || latest == nil {
				return false
			}
			return latest.AutoApprove
		},
		liveApprovalMode: func(c context.Context) string {
			if !isOwner {
				return store.ConversationApprovalManual
			}
			latest, err := s.store.Get(c, ownerEmail, conv.ID)
			if err != nil || latest == nil {
				return store.ConversationApprovalManual
			}
			return s.effectiveOwnerApprovalMode(c, ownerEmail, latest)
		},
		autoApproveInTest: s.cfg.AutoApproveInTest,
		push:              s.push,
		chatPushTitle:     s.chatPushTitle,
		connectorName:     s.connectorDisplayName,
		fireAlert: func(approval *store.Approval) {
			s.fireApprovalAlerts(approval, ownerEmail, conv.Title)
			s.announceApproval(approval)
		},
		bg:                  &s.background,
		persistenceFailures: &s.approvalPersistenceFailures,
		taskConnectors:      s.chatTaskConnectorsFor(user, conv.ID),
		taskTimezone:        s.taskTimezone,
		emailLogoPath:       s.emailLogoPath(),
		connectorStudioRefusal: func(c context.Context, p tools.ConnectorStudioParams, kept map[string]bool) error {
			return s.connectorStudioCertainRefusal(c, user, conv.ID, p, kept)
		},
		playwrightBrowserRefusal: func(c context.Context, p tools.PlaywrightBrowserParams) error {
			return s.playwrightBrowserCertainRefusal(c, user, conv.ID, p)
		},
		groupID:      buf.turnID,
		modelAllowed: s.cfg.LockdownAllows,
		lockdownOnly: s.cfg.LockdownOnly,
		inputKind:    buf.inputKind,
	}
}

func (s *Server) revalidateMultiplayerTurnAccess(
	ctx context.Context,
	user string,
	conv *store.Conversation,
	steer *steerMailbox,
	queued *queuedLaunch,
	releaseSlot func(),
	fail func(int, error),
) bool {
	if steer != nil {
		// Read before the chat is re-read below (or, for the owner, before
		// revalidateOwnerTurnAccess decides whether to): a delete that ends
		// after this refuses the registration, one that ended before is
		// found by the re-read (conversation_removal.go).
		steer.removalSeen = s.currentRemovalSeq()
	}
	if conv == nil || conv.UserEmail == "" {
		return true
	}
	if pgtext.SameEmail(conv.UserEmail, user) {
		return s.revalidateOwnerTurnAccess(ctx, user, conv, steer, queued, releaseSlot, fail)
	}
	steer.nonOwner = true
	steer.mpEpoch = s.currentMultiplayerEpoch(conv.ID)
	rechecked, err := s.getOwnedOrMultiplayerConversation(ctx, user, conv.ID)
	if err != nil {
		fail(http.StatusInternalServerError, err)
		return false
	}
	if rechecked == nil {
		if queued != nil {
			if releaseSlot != nil {
				releaseSlot()
			}
			s.terminalizeQueueRow(conv.ID, queued.rowID, queued.claimTurnID, store.InputStateCancelled)
			return false
		}
		fail(http.StatusNotFound, errors.New("conversation not found"))
		return false
	}
	return true
}
