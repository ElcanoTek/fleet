// The /conversations collection (list / create / bulk ops) and the
// /conversations/{id} sub-route dispatcher, split out of server.go (#1127).
// The dispatcher's per-action bodies live in conversation_actions.go (and
// mcp_servers.go for the Tools-picker pair); withOwnedConversation carries the
// ownership-check framing the old switch repeated per branch.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// ── /conversations ─────────────────────────────────────────────────────────

type createConversationRequest struct {
	// ClientRequestID is an optional idempotency key: a create retried with
	// the same key (its reply was lost) returns the conversation the first
	// one made instead of making another. See conversationCreateKey.
	ClientRequestID string `json:"client_request_id,omitempty"`
	// Title names the chat. Empty means the placeholder
	// defaultConversationTitle. Without KeepTitle it is a stand-in that the
	// first exchange's automatic title replaces.
	Title string `json:"title"`
	// KeepTitle keeps Title as the chat's name: it is locked (title_locked,
	// as a manual rename locks it), so the first-turn automatic title never
	// replaces it, and capped at titleMaxBytes like a rename. Ignored for an
	// empty title or the placeholder. Opt-in, so a client that sends a
	// stand-in title (a draft excerpt, a translated placeholder) without it
	// keeps the old behaviour. docs/CONVERSATION-TITLES.md.
	KeepTitle bool   `json:"keep_title,omitempty"`
	Persona   string `json:"persona"`
	Model     string `json:"model"`
	// Lockdown, when true, marks this conversation as locked-down: the
	// agent loop forces a per-turn container sandbox and the model slug
	// is restricted to FLEET_LOCKDOWN_ALLOWED_MODELS. Frontend exposes
	// this as a "New lockdown chat" affordance. Server rejects when
	// CHAT_LOCKDOWN_ENABLED is false.
	Lockdown bool `json:"lockdown,omitempty"`
	// ProjectID binds the conversation to a project/space (#509): membership
	// is validated and the project's default persona/model + curated
	// connector selection are inherited (explicit request values win).
	ProjectID string `json:"project_id,omitempty"`
	// Seed, when non-empty, is appended as the conversation's first user
	// message WITHOUT running a turn — pre-loaded context the user's first
	// real message will build on. The orchestrator's "Discuss this run"
	// bridge uses it to open a chat seeded with a scheduled run's
	// transcript digest (docs/DISCUSS-RUN.md). Clamped server-side to
	// seedMaxChars; the tail is kept (the end of a transcript — the
	// result — matters more than the beginning).
	Seed string `json:"seed,omitempty"`
	// EnabledOptional, MCPAccounts, and AutoApprove seed pre-chat composer
	// selections when a draft conversation is materialized before its first
	// message turn (for example, when the user clicks Share in the composer on
	// a brand-new chat).
	EnabledOptional []string                    `json:"enabled_optional,omitempty"`
	MCPAccounts     map[string]mcpAccountChoice `json:"mcp_accounts,omitempty"`
	AutoApprove     *bool                       `json:"auto_approve,omitempty"`
	ApprovalMode    *string                     `json:"approval_mode,omitempty"`
}

// defaultConversationTitle is the name of a chat created without one until its
// first exchange names it (maybeSetPlaceholderTurnTitle, then the first-turn
// auto-title).
const defaultConversationTitle = "New conversation"

// titleMaxBytes caps a title a person chose (a rename, a kept title at
// create), cut at a rune boundary (capBytes).
const titleMaxBytes = 200

// seedMaxChars bounds a seeded first message so a pathological caller can't
// preload a conversation past any sane context budget. The proactive context
// compaction in agentcore handles the rest.
const seedMaxChars = 48_000

// clampSeed enforces seedMaxChars, keeping the TAIL: transcripts end with the
// outcome, and the outcome is what a discussion seed is for.
func clampSeed(seed string) string {
	if len(seed) <= seedMaxChars {
		return seed
	}
	return "[…seed truncated…]\n" + seed[len(seed)-seedMaxChars:]
}

func (s *Server) rollbackCreatedConversation(user, convID string) {
	if convID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(detachedCtx(user, convID, ""), 5*time.Second)
	defer cancel()
	if err := s.store.Delete(ctx, user, convID); err != nil {
		logging.From(ctx).Error("rollback created conversation failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	}
}

func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request, user string) {
	// ?archived=true returns the archived conversations (the collapsed
	// "Archived" sidebar section, #282); default returns active ones.
	// ?label= (repeatable, AND semantics) restricts to conversations
	// carrying every listed label (#258).
	q := r.URL.Query()
	// ?scope=team returns the conversations same-team members have shared
	// (team_visible), read-only (#237) — the manager/teammate view. It is a
	// distinct, opt-in read path: it never mixes the caller's private
	// conversations in, and a caller with no team gets 400.
	if q.Get("scope") == "team" {
		list, err := s.store.ListTeamConversations(r.Context(), user)
		if errors.Is(err, store.ErrNoTeam) {
			http.Error(w, "no team", http.StatusBadRequest)
			return
		}
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		s.presentConversations(list)
		writeJSON(w, r, map[string]any{"conversations": list})
		return
	}
	// ?scope=shared returns all conversations shared with the caller via
	// Multiplayer mode or team visibility (migration 092), even when the
	// caller has not joined a named team.
	if q.Get("scope") == "shared" {
		list, err := s.store.ListSharedAndMultiplayerConversations(r.Context(), user)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		s.presentConversations(list)
		writeJSON(w, r, map[string]any{"conversations": list})
		return
	}
	list, err := s.store.ListFiltered(r.Context(), user, store.ListFilter{
		ArchivedOnly: q.Get("archived") == "true",
		Labels:       labelFilter(q),
	})
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	s.presentConversations(list)
	autonomousAccepted := s.hasAcceptedAutonomous(r.Context(), user)
	for i := range list {
		if len(list[i].OptionalMCPServersEnabled) > 0 {
			list[i].OptionalMCPServersEnabled = s.effectiveOptionalMCPServersForCaller(r.Context(), user, &list[i])
		}
		if !autonomousAccepted && list[i].EffectiveApprovalMode() == store.ConversationApprovalAutonomous {
			list[i].ApprovalMode = store.ConversationApprovalAuto
			list[i].AutoApprove = true
		}
	}
	writeJSON(w, r, map[string]any{"conversations": list})
}

// presentConversations sets each chat's Lockdown to whether it runs under
// Lockdown (lockdownApplies), not its own flag alone, before a response
// describes it: the browser offers a chat's controls (share, transfer, patrol
// target, model picker) by that field, and a chat created before
// FLEET_LOCKDOWN_ONLY was turned on is a Lockdown chat all the same.
func (s *Server) presentConversations(list []store.Conversation) {
	for i := range list {
		list[i].Lockdown = s.lockdownApplies(list[i].Lockdown)
	}
}

// labelFilter is the ?label= filter of the chat list and of the all_matching
// bulk delete (#258, #279): every label= value, empty ones dropped. A chat
// must carry every label named; none named is no filter. Both read it here
// so the delete removes only chats the same filter lists, and of those only
// the temporary ones (store.DeleteAllMatching).
func labelFilter(q url.Values) []string {
	var labels []string
	for _, l := range q["label"] {
		if l != "" {
			labels = append(labels, l)
		}
	}
	return labels
}

func (s *Server) listOrCreateConversations(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
		s.handleListConversations(w, r, user)
	case http.MethodDelete:
		// Bulk delete (#279). Two modes, mutually exclusive:
		//
		//   • targeted:  { "conversation_ids": [...], "confirm": true }
		//     deletes exactly those IDs (max 100). A foreign or unknown ID
		//     aborts the whole request with 403 and deletes nothing.
		//
		//   • all_matching: { "all_matching": true, "confirm": true }
		//     with an optional ?label= query filter, which is the list's:
		//     repeatable, and a chat must carry every label named
		//     (labelFilter). Requires confirm:true so an accidental bulk
		//     wipe can't fire. It deletes only temporary chats, keeping what
		//     "Delete temporary chats" keeps (archived, pinned, project,
		//     shared, Multiplayer, scheduled), so with no filter it is
		//     exactly DeleteAllUnpinned.
		//
		// A request with neither conversation_ids nor all_matching falls
		// back to the legacy DeleteAllUnpinned path (back-compat for older
		// clients that issued a bare DELETE /conversations), preserving the
		// historical affordance.
		//
		// Every mode deletes only the caller's own chats, and stops what is
		// running in them first (deleteOwnConversations): the set is read,
		// or for the targeted mode its ownership checked, before anything is
		// stopped. Once the chats are deleted, the clean-up after runs to its
		// end on cleanupCtx even if the client has gone: the delete itself
		// does (deleteOwnConversations), and a clean-up on a cancelled
		// context would read every chat it looks up as failed.
		var req struct {
			ConversationIDs []string `json:"conversation_ids"`
			AllMatching     bool     `json:"all_matching"`
			Confirm         bool     `json:"confirm"`
		}
		// Empty body (io.EOF) is the legacy bare DELETE → DeleteAllUnpinned.
		// Any other decode error is a client that *intended* a targeted bulk
		// delete but sent malformed / truncated JSON — refuse with 400 rather
		// than wipe every unpinned conversation (#1110).
		if !decodeOptionalJSONBody(w, r, &req) {
			return
		}

		switch {
		case req.AllMatching:
			// Filter-based bulk delete. confirm:true is mandatory so a stray
			// request can't wipe a user's history.
			if !req.Confirm {
				http.Error(w, `"confirm": true required for all_matching bulk delete`, http.StatusBadRequest)
				return
			}
			if len(req.ConversationIDs) > 0 {
				http.Error(w, "conversation_ids is mutually exclusive with all_matching", http.StatusBadRequest)
				return
			}
			priorIDs := s.activeMultiplayerAndPendingConvIDsBestEffort(r.Context())
			labels := labelFilter(r.URL.Query())
			ids, err := s.store.MatchingConversationIDs(r.Context(), user, labels)
			if err != nil {
				writeInternalError(w, r, err)
				return
			}
			deleted, err := s.deleteOwnConversations(r.Context(), user, ids, nil, func(ctx context.Context, owned []string) ([]string, error) {
				return s.store.DeleteAllMatching(ctx, user, labels, owned)
			})
			if err != nil {
				writeDeleteError(w, r, err, writeInternalErrorFromHelper)
				return
			}
			cleanupCtx := context.WithoutCancel(r.Context())
			s.reconcileAllMultiplayerAccess(cleanupCtx, priorIDs...)
			s.sweepOrphanPrivateWorkspaceStashes(cleanupCtx, false)
			s.forgetSessionApprovals(deleted)
			writeJSON(w, r, map[string]any{"deleted": len(deleted)})
		case len(req.ConversationIDs) > 0:
			// Targeted bulk delete by explicit ID list.
			if len(req.ConversationIDs) > 100 {
				http.Error(w, "max 100 conversation_ids per request", http.StatusBadRequest)
				return
			}
			owned, err := s.store.OwnsConversations(r.Context(), user, req.ConversationIDs)
			if err != nil {
				writeInternalError(w, r, err)
				return
			}
			if !owned {
				http.Error(w, "one or more conversation IDs not owned by caller", http.StatusForbidden)
				return
			}
			n := 0
			_, err = s.deleteOwnConversations(r.Context(), user, req.ConversationIDs, store.ErrForeignConversation, func(ctx context.Context, _ []string) ([]string, error) {
				var derr error
				if n, derr = s.store.DeleteByIDs(ctx, user, req.ConversationIDs); derr != nil {
					return nil, derr
				}
				return req.ConversationIDs, nil
			})
			if errors.Is(err, store.ErrForeignConversation) {
				http.Error(w, "one or more conversation IDs not owned by caller", http.StatusForbidden)
				return
			}
			if err != nil {
				writeDeleteError(w, r, err, writeInternalErrorFromHelper)
				return
			}
			// Reclaim each deleted conversation's persistent run_python sandbox
			// (#213). The filter-based bulk paths (DeleteAllMatching /
			// DeleteAllUnpinned) leave theirs to the pool's idle reaper.
			cleanupCtx := context.WithoutCancel(r.Context())
			for _, cid := range req.ConversationIDs {
				s.enforceMultiplayerRevocation(cleanupCtx, cid, &store.Conversation{UserEmail: user}, nil)
				s.removeConversationPrivateStash(cid)
				s.releasePersistentSandbox(cid)
				s.sessionApprovals.Forget(cid)
			}
			writeJSON(w, r, map[string]any{"deleted": n})
		default:
			// Legacy bare DELETE /conversations → DeleteAllUnpinned.
			priorIDs := s.activeMultiplayerAndPendingConvIDsBestEffort(r.Context())
			ids, err := s.store.TemporaryConversationIDs(r.Context(), user)
			if err != nil {
				writeInternalError(w, r, err)
				return
			}
			deleted, err := s.deleteOwnConversations(r.Context(), user, ids, nil, func(ctx context.Context, owned []string) ([]string, error) {
				return s.store.DeleteAllUnpinned(ctx, user, owned)
			})
			if err != nil {
				writeDeleteError(w, r, err, writeInternalErrorFromHelper)
				return
			}
			cleanupCtx := context.WithoutCancel(r.Context())
			s.reconcileAllMultiplayerAccess(cleanupCtx, priorIDs...)
			s.sweepOrphanPrivateWorkspaceStashes(cleanupCtx, false)
			s.forgetSessionApprovals(deleted)
			writeJSON(w, r, map[string]any{"deleted": len(deleted)})
		}
	case http.MethodPost:
		s.createConversation(w, r, user)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// createConversation handles POST /conversations: a new chat, optionally in a
// project, with its connector seed and an optional first message. With a
// client_request_id it is idempotent: the key decides the new conversation's
// ID (store.ConversationIDForCreateKey), so a create retried after its reply
// was lost answers with the chat the first attempt made — the chat and its
// key are bound by the same INSERT, with nothing for a crash to separate. A
// key whose chat was soft-deleted is refused (409): retry with a new one.
// Under hard delete the ID is free again, so a stale retry makes a new chat;
// see docs/PATROL-LAUNCHPAD.md for that and the other known limit.
func (s *Server) createConversation(w http.ResponseWriter, r *http.Request, user string) {
	var req createConversationRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.ClientRequestID)
	if key != "" {
		if len(key) > 128 {
			http.Error(w, "client_request_id must be at most 128 characters", http.StatusBadRequest)
			return
		}
		// The key decides the conversation's ID, so a retry lands on the
		// same row: already made means answer with it.
		id := store.ConversationIDForCreateKey(user, key)
		if existing, err := s.store.Get(r.Context(), user, id); err != nil {
			writeInternalError(w, r, err)
			return
		} else if existing != nil {
			writeJSON(w, r, existing)
			return
		}
		r = r.WithContext(store.WithNewConversationID(r.Context(), id))
	}
	persona := strings.TrimSpace(req.Persona)
	if persona != "" {
		var err error
		if persona, err = s.checkConversationPersona(r.Context(), user, persona); err != nil {
			s.userPersonaError(w, r, err)
			return
		}
	}
	title := strings.TrimSpace(req.Title)
	// createReq carries the title lock to the create call only.
	createReq := r
	if req.KeepTitle && title != "" && title != defaultConversationTitle {
		title = capBytes(title, titleMaxBytes)
		createReq = r.WithContext(store.WithLockedTitle(r.Context()))
	}
	if title == "" {
		title = defaultConversationTitle
	}
	lockdown := req.Lockdown || s.cfg.LockdownOnly
	if lockdown && !s.cfg.LockdownAvailable() {
		http.Error(w, "lockdown is unavailable on this server (no sandbox image configured)", http.StatusBadRequest)
		return
	}
	model := strings.TrimSpace(req.Model)
	if lockdown && model != "" && !s.cfg.LockdownAllows(model) {
		http.Error(w, "model not allowed in lockdown mode", http.StatusBadRequest)
		return
	}
	if len(req.MCPAccounts) > 0 {
		if _, err := s.cleanMCPAccounts(r.Context(), user, req.MCPAccounts); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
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
	conv, ok := s.createConversationForRequest(w, createReq, user, req.ProjectID, title, persona, model, lockdown)
	if !ok {
		return
	}
	if !s.seedConversationMCP(w, r, user, conv, req.EnabledOptional, req.MCPAccounts, req.AutoApprove, req.ApprovalMode) {
		s.rollbackCreatedConversation(user, conv.ID)
		return
	}
	// Optional seed (docs/DISCUSS-RUN.md): persist one user text message
	// without running a turn, so the next real turn sees it as history.
	// Best-effort ordering is NOT acceptable here — a discussion opened
	// on a missing seed is an empty chat with a misleading title — so a
	// failed append fails the request and rolls back the created row.
	if seed := strings.TrimSpace(req.Seed); seed != "" {
		content, err := json.Marshal(map[string]any{"text": clampSeed(seed)})
		if err == nil {
			_, err = s.store.AppendHistory(r.Context(), conv.ID,
				[]agent.HistoryEntry{{Role: "user", Type: "text", Content: content}})
		}
		if err != nil {
			s.rollbackCreatedConversation(user, conv.ID)
			writeInternalError(w, r, err)
			return
		}
	}
	s.autoShareNewConversationIfConfigured(r.Context(), user, conv)
	writeJSON(w, r, conv)
}

// bulkPatchConversations handles PATCH /conversations/bulk (#279): applies the
// same additive mutation (pinned / labels) to up to 100 conversations in a
// single transaction. A nil pointer in `changes` (an omitted field) means
// "leave untouched"; a non-nil pointer — including an empty labels slice —
// overwrites the stored value. A foreign or unknown ID returns 403 and rolls
// the whole transaction back so nothing is partially mutated.
func (s *Server) bulkPatchConversations(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	var req struct {
		ConversationIDs []string `json:"conversation_ids"`
		Changes         struct {
			Pinned *bool    `json:"pinned"`
			Labels []string `json:"labels"`
		} `json:"changes"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if len(req.ConversationIDs) == 0 || len(req.ConversationIDs) > 100 {
		http.Error(w, "conversation_ids must be 1–100 items", http.StatusBadRequest)
		return
	}
	// At least one change must be supplied — a bare PATCH with an empty changes
	// object is a no-op the caller almost certainly didn't intend.
	if req.Changes.Pinned == nil && req.Changes.Labels == nil {
		http.Error(w, "changes must include at least one of pinned, labels", http.StatusBadRequest)
		return
	}
	// Bound + normalize the label metadata (#258) before persisting.
	if err := normalizeAndValidateLabels(req.Changes.Labels); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	n, err := s.store.BulkPatch(r.Context(), user, req.ConversationIDs, req.Changes.Pinned, req.Changes.Labels)
	if errors.Is(err, store.ErrForeignConversation) {
		http.Error(w, "one or more conversation IDs not owned by caller", http.StatusForbidden)
		return
	}
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"updated": n})
}

// conversationOrder handles GET and PUT /conversations/order: the orders the
// caller has given their chats in the rail, by scope ("pinned", or
// "project:<id>" for their chats in a project). GET returns every saved
// order; PUT replaces one scope's and answers with what was kept (only the
// caller's own live chats in that scope; see store.SetChatOrder).
func (s *Server) conversationOrder(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
		orders, err := s.store.ChatOrders(r.Context(), user)
		if err != nil {
			http.Error(w, "could not read your chat order", http.StatusInternalServerError)
			return
		}
		writeJSON(w, r, map[string]any{"orders": orders})
	case http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var req struct {
			Scope           string   `json:"scope"`
			ConversationIDs []string `json:"conversation_ids"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		if len(req.ConversationIDs) > store.MaxChatOrder {
			http.Error(w, fmt.Sprintf("conversation_ids must be at most %d items", store.MaxChatOrder), http.StatusBadRequest)
			return
		}
		kept, err := s.store.SetChatOrder(r.Context(), user, req.Scope, req.ConversationIDs)
		if errors.Is(err, store.ErrBadChatOrderScope) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			if !writeAccountGone(w, err) {
				http.Error(w, "could not save your chat order", http.StatusInternalServerError)
			}
			return
		}
		writeJSON(w, r, map[string]any{"scope": req.Scope, "conversation_ids": kept})
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// /conversations/{id}
// /conversations/{id}/pin
// /conversations/{id}/messages//
func (s *Server) conversationByID(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	rest := strings.TrimPrefix(r.URL.Path, "/conversations/")
	if rest == "" {
		http.Error(w, "conversation id required", http.StatusBadRequest)
		return
	}
	parts := strings.SplitN(rest, "/", 3)
	id := parts[0]
	sub := ""
	subArg := ""
	if len(parts) >= 2 {
		sub = parts[1]
	}
	if len(parts) == 3 {
		subArg = parts[2]
	}

	// Bulk patch (#279): PATCH /conversations/bulk applies the same additive
	// mutation (pinned / labels) to multiple conversations in a single
	// transaction. Routed here because /conversations/bulk falls under the
	// /conversations/ prefix; "bulk" is a reserved pseudo-id, never a UUID, so
	// it can't collide with a real conversation.
	if rest == "bulk" && r.Method == http.MethodPatch {
		s.bulkPatchConversations(w, r)
		return
	}

	// The rail's chat orders (docs/CHAT-ORDER.md): GET/PUT
	// /conversations/order. Another reserved pseudo-id, like "bulk".
	if rest == "order" {
		s.conversationOrder(w, r)
		return
	}

	// Which of the caller's chats have a turn running (handleRunningTurns):
	// GET /conversations/inflight, a reserved pseudo-id like "order". The
	// per-chat probe is /conversations/{id}/inflight.
	if rest == "inflight" && r.Method == http.MethodGet {
		s.handleRunningTurns(w, r)
		return
	}

	if (sub == "approvals" || sub == "approval-groups") && subArg != "" {
		s.conversationApprovalRoute(w, r, user, id, sub, subArg)
		return
	}

	// Stream reattach + inflight probe — see handleStream/handleInflight.
	if sub == "stream" && r.Method == http.MethodGet {
		s.handleStream(w, r, id)
		return
	}
	if sub == "inflight" && r.Method == http.MethodGet {
		s.handleInflight(w, r, id)
		return
	}

	// Per-turn outcome (#1593) — GET /conversations/{id}/turns/{turnID}.
	// /inflight answers a question about the CONVERSATION; this one answers
	// about a named turn, which is what a client holding an open slot needs.
	if sub == "turns" && subArg != "" && r.Method == http.MethodGet {
		s.handleTurnOutcome(w, r, id, subArg)
		return
	}

	// Cursor-paginated turn-event read path (#189) — see handleTurnEventsPage.
	if sub == "events" && r.Method == http.MethodGet {
		s.handleTurnEventsPage(w, r, id)
		return
	}

	// Workspace file fetch — `GET /conversations/{id}/workspace/<path>`
	// streams a file from the conversation's per-turn workspace dir so
	// markdown image references like `![](spend_chart.png)` written by
	// the agent during run_python actually render in the chat UI.
	if sub == "workspace" && r.Method == http.MethodGet {
		s.handleWorkspaceFile(w, r, id, subArg)
		return
	}

	if sub == "autosubmit" && subArg == "pause" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		withOwnedOrMultiplayerConversation("conversation not found", (*Server).handleConversationAutoSubmitPause)(s, w, r, user, id)
		return
	}

	// Sub-resources that dispatch on (method, subArg) internally:
	// outputs (ADR-0079), queue (#785), and schedules (migration 086).
	if s.handleSubresourceWithArg(w, r, user, id, sub, subArg) {
		return
	}

	// Everything else is a (sub, method)-keyed action. The table replaces the
	// former ~630-line switch: its cases were mutually exclusive on exactly
	// these pairs, so a lookup preserves the match behavior — including the
	// 405 for an unmatched pair — while keeping this dispatcher's complexity
	// flat as sub-routes accumulate.
	if h, ok := conversationSubroutes[conversationSubroute{sub: sub, method: r.Method}]; ok {
		h(s, w, r, user, id)
		return
	}
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// conversationSubroute keys one /conversations/{id}/<sub> action by its path
// segment and HTTP method. sub "" is the bare item route.
type conversationSubroute struct {
	sub    string
	method string
}

// conversationSubrouteHandler is the uniform signature conversationByID's
// dispatch table calls every action through. Handlers that predate the table
// and take (convID, user) in another order are adapted by small closures in
// the table itself.
type conversationSubrouteHandler func(s *Server, w http.ResponseWriter, r *http.Request, user, id string)

// ownedConversationHandler is an action body that runs only after
// withOwnedOrMultiplayerConversation resolved the caller's conversation: the
// access gate has already passed and conv is non-nil.
type ownedConversationHandler func(s *Server, w http.ResponseWriter, r *http.Request, user, id string, conv *store.Conversation)

// withOwnedOrMultiplayerConversation adapts an ownedConversationHandler for
// routes that both the conversation owner and allowed Multiplayer participants
// (migration 092) may use.
func withOwnedOrMultiplayerConversation(notFound string, handler ownedConversationHandler) conversationSubrouteHandler {
	return func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		conv, ok := s.conversationOr404(w, r, user, id, true, notFound)
		if !ok {
			return
		}
		handler(s, w, r, user, id, conv)
	}
}

// writeConversationMutationError answers a failed per-conversation store
// mutation (delete, pin, archive, rename, model, …). The store reports "no
// such conversation for this caller" with store.ErrConversationNotFound; that
// is the caller's problem (404), not the server's, so it must not be reported
// as a 500 — which is what every sibling did before this helper, leaving the
// client unable to tell a stale tab from an outage. Everything else is a
// genuine fault.
func writeConversationMutationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrConversationNotFound) {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	if errors.Is(err, store.ErrProjectNotAccessible) {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	writeInternalErrorFromHelper(w, r, err)
}

// conversationSubroutes maps each (sub, method) pair the old conversationByID
// switch matched to its action. Entries reference only functions (method
// expressions or literals), so initialization is file-order-independent.
var conversationSubroutes = map[conversationSubroute]conversationSubrouteHandler{
	{sub: "", method: http.MethodGet}:          withOwnedOrMultiplayerConversation("not found", (*Server).handleConversationGet),
	{sub: "", method: http.MethodDelete}:       (*Server).handleConversationDelete,
	{sub: "truncate", method: http.MethodPost}: (*Server).handleConversationTruncate,
	{sub: "pin", method: http.MethodPost}:      (*Server).handleConversationPin,
	// "Got it" on the note an administrator pinned to the chat (ADR-0117).
	{sub: "admin-note", method: http.MethodPost}:        withOwnedOrMultiplayerConversation("not found", (*Server).handleConversationAdminNoteAck),
	{sub: "admin-note", method: http.MethodGet}:         withOwnedOrMultiplayerConversation("not found", (*Server).handleConversationAdminNoteGet),
	{sub: "archive", method: http.MethodPost}:           (*Server).handleConversationArchive,
	{sub: "project", method: http.MethodPost}:           (*Server).handleConversationRefile,
	{sub: "rename", method: http.MethodPost}:            (*Server).handleConversationRename,
	{sub: "model", method: http.MethodPost}:             (*Server).handleConversationModel,
	{sub: "approval-timeout", method: http.MethodGet}:   withOwnedOrMultiplayerConversation("not found", (*Server).handleApprovalTimeoutGet),
	{sub: "approval-timeout", method: http.MethodPost}:  (*Server).handleApprovalTimeoutSet,
	{sub: "auto-approve", method: http.MethodGet}:       withOwnedOrMultiplayerConversation("not found", (*Server).handleAutoApproveGet),
	{sub: "auto-approve", method: http.MethodPost}:      (*Server).handleAutoApproveSet,
	{sub: "thinking_config", method: http.MethodGet}:    withOwnedOrMultiplayerConversation("not found", (*Server).handleThinkingConfigGet),
	{sub: "thinking_config", method: http.MethodPut}:    (*Server).handleThinkingConfigPut,
	{sub: "thinking_config", method: http.MethodDelete}: (*Server).handleThinkingConfigDelete,
	// Fork this conversation at a chosen message into a new conversation (#454).
	{sub: "branch", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationBranch(w, r, id, user)
	},
	// Synthesize a recurring-task proposal from this chat + stage it as a
	// schedule_task approval card (#455).
	{sub: "promote-to-task", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handlePromoteToTask(w, r, id, user)
	},
	// Distill this chat into a prompt-library draft the user reviews and
	// saves client-side via the orchestrator's POST /prompts.
	{sub: "suggest-prompt", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleSuggestPrompt(w, r, id, user)
	},
	// Issue (or rotate) a public read-only share token (#226).
	{sub: "share", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationShare(w, r, id, user)
	},
	// Revoke sharing for this conversation (#226).
	{sub: "share", method: http.MethodDelete}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationUnshare(w, r, id, user)
	},
	// Opt this conversation in/out of team visibility (#237). Owner-only.
	{sub: "share-with-team", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationShareWithTeam(w, r, id, user)
	},
	// Multiplayer mode & participant management (migration 092).
	{sub: "multiplayer", method: http.MethodGet}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationMultiplayerGet(w, r, id, user)
	},
	{sub: "multiplayer", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationMultiplayerSet(w, r, id, user)
	},
	// Hand the chat to another person (docs/CHAT-TRANSFER.md). Owner or
	// admin; the handler gates it, because an admin does not own the chat.
	{sub: "transfer", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationTransfer(w, r, id, user)
	},
	// Read a TEAMMATE's team-shared chat, read-only (ADR-0057). Deliberately
	// NOT behind withOwnedConversation: this is the one conversation route a
	// non-owner may reach, and its own two gates (shared team_id + the
	// owner's per-chat opt-in) live in the store.
	{sub: "team-view", method: http.MethodGet}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleConversationTeamView(w, r, id, user)
	},
	// Where a team link should land this caller (ADR-0079): owner / open /
	// not_on_team / not_shared. Not owner-gated — it is how a non-owner is
	// routed — and it reveals nothing beyond the status.
	{sub: "team-link", method: http.MethodGet}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleTeamLink(w, r, user, id)
	},
	{sub: "mcp-servers", method: http.MethodGet}:  withOwnedOrMultiplayerConversation("not found", (*Server).handleConversationMCPServersGet),
	{sub: "mcp-servers", method: http.MethodPost}: withOwnedOrMultiplayerConversation("conversation not found", (*Server).handleConversationMCPServersSet),
	{sub: "export", method: http.MethodGet}:       withOwnedOrMultiplayerConversation("not found", (*Server).handleConversationExport),
	{sub: "cancel", method: http.MethodPost}:      withOwnedOrMultiplayerConversation("conversation not found", (*Server).handleConversationCancel),
	{sub: "finish", method: http.MethodPost}:      withOwnedOrMultiplayerConversation("conversation not found", (*Server).handleConversationFinish),
	{sub: "summarize", method: http.MethodPost}: func(s *Server, w http.ResponseWriter, r *http.Request, user, id string) {
		s.handleSummarize(w, r, user, id)
	},
}

// conversationApprovalRoute serves a card's routes under
// /conversations/{id}: a decision (approvals/{approvalId}), Stop on a
// running approved call (approvals/{approvalId}/stop, docs/APPROVAL-STOP.md)
// and one decision for a turn's grouped cards (approval-groups/{groupId},
// docs/GROUPED-APPROVALS.md).
//
// They act on the chat the card was staged in, so they take the access every
// other route of the chat takes before anything about a card is read: a
// participant taken off the chat, or one of a chat shared before
// FLEET_LOCKDOWN_ONLY was turned on, gets 404 whether or not the card exists
// or is pending, and learns nothing from a group's or a choice's validation.
// The card is theirs (every handler scopes it to the caller); the chat no
// longer is.
func (s *Server) conversationApprovalRoute(w http.ResponseWriter, r *http.Request, user, id, sub, subArg string) {
	if _, ok := s.conversationOr404(w, r, user, id, true, "approval not found"); !ok {
		return
	}
	if sub == "approval-groups" {
		s.handleApprovalGroup(w, r, id, subArg)
		return
	}
	if approvalID, ok := strings.CutSuffix(subArg, "/stop"); ok && approvalID != "" && !strings.Contains(approvalID, "/") {
		s.handleApprovalStop(w, r, id, approvalID)
		return
	}
	s.handleApproval(w, r, id, subArg)
}

// forgetSessionApprovals forgets the approve/deny-for-this-chat decisions of
// every deleted chat, and those a running call would still record
// (SessionApprovalRegistry.Forget), so a chat an administrator later
// restores from the recycle bin brings none back.
func (s *Server) forgetSessionApprovals(convIDs []string) {
	for _, id := range convIDs {
		s.sessionApprovals.Forget(id)
	}
}
