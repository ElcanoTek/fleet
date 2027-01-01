// The extracted bodies of the /conversations/{id} sub-route actions the
// conversationByID dispatcher (conversations.go) routes through its
// (sub, method) table. Split out of the former ~630-line switch (#1127); each
// method keeps its branch's exact response semantics. The mcp-servers pair
// lives in mcp_servers.go with the rest of the catalog surfaces.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// handleConversationGet serves GET /conversations/{id}: the conversation row
// plus its full history, pending and resolved approval cards, and pending
// memory proposals — everything a reload needs to re-hydrate the transcript.
// ?omit_history=1 skips LoadHistory so a terminal approval review does not
// have to download an unbounded transcript before POSTing a decision.
// ?limit / ?before / ?from read a window of the history instead of all of it
// (history_window.go, docs/CHAT-HISTORY-WINDOW.md).
func (s *Server) isAcceptedAutonomousConversation(ctx context.Context, conv *store.Conversation) bool {
	if conv == nil || conv.EffectiveApprovalMode() != store.ConversationApprovalAutonomous {
		return false
	}
	return s.hasAcceptedAutonomous(ctx, conv.UserEmail)
}

func (s *Server) sanitizeConversationForViewer(
	ctx context.Context,
	user string,
	isOwner, autonomousAccepted bool,
	conv *store.Conversation,
) *store.Conversation {
	if conv == nil {
		return nil
	}
	if !isOwner {
		sanitized := *conv
		sanitized.OptionalMCPServersEnabled = nil
		sanitized.Labels = nil
		sanitized.ShareToken = ""
		sanitized.ParentConversationID = ""
		sanitized.AutoApprove = false
		sanitized.ApprovalMode = ""
		return &sanitized
	}
	clampMode := !autonomousAccepted && conv.EffectiveApprovalMode() == store.ConversationApprovalAutonomous
	if len(conv.OptionalMCPServersEnabled) == 0 && !clampMode {
		return conv
	}
	sanitized := *conv
	if len(sanitized.OptionalMCPServersEnabled) > 0 {
		sanitized.OptionalMCPServersEnabled = s.effectiveOptionalMCPServersForCaller(ctx, user, conv)
	}
	if clampMode {
		sanitized.ApprovalMode = store.ConversationApprovalAuto
		sanitized.AutoApprove = true
	}
	return &sanitized
}

func (s *Server) cancelAutoSubmitsOrFail(ctx context.Context, w http.ResponseWriter, convID string) bool {
	if err := s.cancelConversationAutoSubmitsErr(ctx, convID); err != nil {
		http.Error(w, "failed to cancel pending auto-submit", http.StatusInternalServerError)
		return false
	}
	return true
}

func applyCallNoSessionFlag(card map[string]any, toolName, rawInput string, isAutonomousConv bool) {
	if !sessionApprovalAllowedForCall(toolName, rawInput, isAutonomousConv) {
		card["no_session_approval"] = true
	}
}

// withViewerPin returns a copy of a conversation somebody else owns whose
// pinned flag is the viewer's own pin on it (as in the shared listing), not
// the owner's. A failed read is "not pinned": the flag only places a row in
// the rail.
func (s *Server) withViewerPin(ctx context.Context, viewer string, conv *store.Conversation) *store.Conversation {
	shown := *conv
	shown.Pinned = false
	if pinned, err := s.store.SharedPinned(ctx, viewer, conv.ID); err == nil {
		shown.Pinned = pinned
	}
	return &shown
}

func (s *Server) loadConversationHistoryForGet(ctx context.Context, id, user, owner string, omitHistory, windowed bool, window historyWindowRequest) ([]historyEntryResponse, *historyPage, error) {
	if omitHistory {
		return []historyEntryResponse{}, nil, nil
	}
	if windowed {
		return loadHistoryPage(ctx, s.store, id, user, owner, window)
	}
	history, err := s.store.LoadHistory(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	// historyForParticipant: the owner's own entries carry
	// `injected_context`; another multiplayer participant's are omitted
	// so their attachment paths are not exposed.
	return historyForParticipant(history, user, owner), nil, nil
}

// maxSentInputsAsked bounds the ?sent= keys one conversation read answers for.
const maxSentInputsAsked = 100

// sentInputs answers ?sent=<input_id> (repeatable) of the conversation read:
// what became of each of the caller's sends, by the input_id it was sent with.
// A key without an entry is a send the server never took. nil: none was asked
// about. Both key forms are looked up, as lookupInputByKey does.
func (s *Server) sentInputs(ctx context.Context, user, convID string, asked []string) (map[string]store.SentInput, error) {
	if len(asked) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, 2*min(len(asked), maxSentInputsAsked))
	for _, raw := range asked[:min(len(asked), maxSentInputsAsked)] {
		// A key Postgres would refuse is one no send was stored under.
		if key := strings.TrimSpace(raw); key != "" && len(key) <= maxInputIDLen && utf8.ValidString(key) && pgtext.Content(key) == key {
			keys = append(keys, key, effectiveMultiplayerInputID(user, key))
		}
	}
	rows, err := s.store.SentInputs(ctx, user, convID, keys)
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.SentInput, len(rows))
	for key, in := range rows {
		out[externalClientInputID(key)] = in
	}
	return out, nil
}

func (s *Server) formatPendingApprovalCards(ctx context.Context, pending []store.Approval, id, owner string, approvalIndex, isAutonomousConv, ownPrivate bool) []map[string]any {
	// Shape pending approvals the same way tool.approval_required
	// events do, so the frontend reuses its render path.
	approvals := make([]map[string]any, 0, len(pending))
	for _, a := range pending {
		if approvalIndex {
			approvals = append(approvals, map[string]any{"approval_id": a.ID})
			continue
		}
		card := approvalClientFields(a.ToolName, a.ArgsJSON, id, ownPrivate, s.emailLogoPath())
		applyCallNoSessionFlag(card, a.ToolName, a.ArgsJSON, isAutonomousConv)
		if summary, ok := card["summary"].(map[string]any); ok {
			card["summary"] = withBrowserSessionSite(summary, a.ToolName, a.ArgsJSON, a.UserEmail)
		}
		card["approval_id"] = a.ID
		card["tool"] = a.ToolName
		// Re-hydrate the countdown on reload (#225); 0 = no expiry.
		card["expires_at"] = a.ExpiresAt
		// Re-hydrate the seat badge (#167 residual 2); empty account
		// means the default bundle seat and renders no badge.
		card["mcp_server"] = a.MCPServer
		card["mcp_account"] = a.MCPAccount
		// Anchors the card to the message holding this tool_call so a
		// reload places it where the live stream did (last-assistant
		// fallback when empty — older rows, promote cards).
		card["tool_call_id"] = a.ToolCallID
		// The describer's readable card, when one was produced at staging.
		withApprovalCard(card, &a)
		// The turn's approval group, for a tool in critical_tool_group_approval.
		withApprovalGroup(card, &a)
		// The argument frozen at staging that the person may narrow.
		withApprovalNarrowable(card, &a)
		// What the person may edit on an outbound email.
		withApprovalEmailEditable(card, &a)
		withEmailGrantOffer(card, &a, owner, func() bool { return s.isRemoteConnectionName(ctx, a.UserEmail, a.MCPServer) })
		approvals = append(approvals, card)
	}
	return approvals
}

func (s *Server) handleConversationGet(w http.ResponseWriter, r *http.Request, user, id string, conv *store.Conversation) {
	isAutonomousConv := s.isAcceptedAutonomousConversation(r.Context(), conv)
	if approvalID := r.URL.Query().Get("approval_id"); approvalID != "" {
		s.handleConversationApprovalGetWithMode(w, r, user, id, approvalID, conv, isAutonomousConv)
		return
	}
	omitHistory := r.URL.Query().Get("omit_history") == "1"
	// A windowed read (?limit / ?before / ?from, history_window.go) returns a
	// suffix of the history; without those parameters the whole history is
	// read, as every caller before the window existed expects.
	window, windowed, werr := parseHistoryWindow(r.URL.Query())
	if werr != nil {
		http.Error(w, werr.Error(), http.StatusBadRequest)
		return
	}
	// Read before the history, so a turn that commits in between leaves the
	// mark behind what the response holds (the client reads the chat once more
	// than it had to), never ahead of it (it would miss that turn). It only
	// helps a later comparison, so a failed read leaves the key out and the
	// chat still opens.
	var mark *store.HistoryMark
	if !omitHistory {
		if m, err := s.store.HistoryMark(r.Context(), id); err == nil {
			mark = &m
		} else if r.Context().Err() == nil {
			logging.From(r.Context()).Warn("conversation: history mark not read", "conv_id", safe.LogSafe(id), "err", safe.LogSafe(err.Error()))
		}
	}
	historyPayload, page, err := s.loadConversationHistoryForGet(r.Context(), id, user, conv.UserEmail, omitHistory, windowed, window)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	// Read after the history: a send stored in between is then named by a row
	// the history does not hold yet, and the client keeps its own copy. A read
	// that fails fails the request, unlike the mark's: only a tab re-reading a
	// chat it shows asks, and it must not guess what became of a message.
	sent, err := s.sentInputs(r.Context(), user, id, r.URL.Query()["sent"])
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	pending, err := s.store.ListPendingApprovals(r.Context(), user, id)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	var approvals []map[string]any
	s.withCardPreviewFiles(conv, user, func(ownPrivate bool) {
		approvals = s.formatPendingApprovalCards(r.Context(), pending, id, conv.UserEmail, r.URL.Query().Get("approval_index") == "1", isAutonomousConv, ownPrivate)
	})
	// Resolved approvals re-hydrate too, so the transcript keeps the shape
	// it had live: the "Email sent ✓" outcome card, a timed-out card, and —
	// load-bearing for notify mode (#1153) — the "ran without asking" record
	// with its undo hint, whose only other delivery is an SSE stream the
	// away-from-page user (notify's entire audience) was not watching.
	var resolved []store.Approval
	settlementOnly := r.URL.Query().Get("settlement_only") == "1"
	if settlementOnly {
		resolved, err = s.store.ListExecutingApprovals(r.Context(), user, id, approvalExecutingSentinel)
	} else {
		resolved, err = s.store.ListResolvedApprovals(r.Context(), user, id)
		if err == nil {
			resolved, err = s.includeExecutingApprovals(r.Context(), user, id, resolved)
		}
	}
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	var resolvedCards []map[string]any
	s.withCardPreviewFiles(conv, user, func(ownPrivate bool) {
		resolvedCards = s.formatResolvedApprovalCards(resolved, id, settlementOnly, ownPrivate)
	})
	if r.URL.Query().Get("approval_index") == "1" {
		writeJSON(w, r, map[string]any{"pending_approvals": approvals, "resolved_approvals": resolvedCards})
		return
	}
	// Pending memory proposals — same pattern as approvals. Without
	// these, the visibilitychange/focus auto-refetch in chat-experience
	// wipes the Save/Don't-Save card every time the user clicks away
	// and back.
	pendingMems, err := s.store.ListPendingMemoryProposalsForConversation(r.Context(), user, id)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	// Resolve supersede-claim targets so re-hydrated cards can render
	// "replaces: …" — one user-scoped list lookup covers every claim.
	var byID map[string]store.Memory
	for _, m := range pendingMems {
		if m.Supersedes == "" {
			continue
		}
		all, err := s.store.ListMemories(r.Context(), user)
		if err != nil {
			break // display-only enrichment; the card still renders without it
		}
		byID = make(map[string]store.Memory, len(all))
		for _, mm := range all {
			byID[mm.ID] = mm
		}
		break
	}
	memProposals := make([]map[string]any, 0, len(pendingMems))
	for _, m := range pendingMems {
		entry := map[string]any{
			"proposal_id": m.ID,
			"content":     m.Content,
			"kind":        m.Kind,
			"team_chats":  m.TeamChats,
		}
		if m.Supersedes != "" {
			entry["supersedes_id"] = m.Supersedes
			if t, ok := byID[m.Supersedes]; ok {
				entry["supersedes_content"] = excerpt(t.Content, 200)
			}
		}
		memProposals = append(memProposals, entry)
	}
	// A teammate's branch carries where it came from and which shared files
	// were copied in (ADR-0079) — the branch banner and its "Your copy"
	// labels. Display data: a failed read degrades to no banner.
	isOwner := pgtext.SameEmail(conv.UserEmail, user) || conv.UserEmail == ""
	if !isOwner {
		conv = s.withViewerPin(r.Context(), user, conv)
	}
	var origin *store.BranchOrigin
	if isOwner {
		var oerr error
		origin, oerr = s.store.GetBranchOrigin(r.Context(), user, id)
		if oerr != nil {
			logging.From(r.Context()).Warn("conversation get: branch origin lookup failed", "conv_id", safe.LogSafe(id), "err", safe.LogSafe(oerr.Error()))
			origin = nil
		}
	}
	conv.BranchOrigin = origin
	schedules, serr := s.store.ListChatSchedules(r.Context(), user, id, false)
	if serr != nil || schedules == nil {
		schedules = []store.ChatSchedule{}
	}
	autonomousAccepted := s.hasAcceptedAutonomous(r.Context(), user)
	conv = s.sanitizeConversationForViewer(r.Context(), user, isOwner, autonomousAccepted, conv)
	if lockdown := s.lockdownApplies(conv.Lockdown); lockdown != conv.Lockdown {
		presented := *conv // conv may be the caller's; the response gets a copy
		presented.Lockdown = lockdown
		conv = &presented
	}
	var uiAutoSubmits []store.UIAutoSubmit
	if isAutonomousConv {
		var err error
		uiAutoSubmits, err = s.store.ListActiveUIAutoSubmits(r.Context(), id)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
	}
	if uiAutoSubmits == nil {
		uiAutoSubmits = []store.UIAutoSubmit{}
	}
	body := map[string]any{
		"conversation":             conv,
		"branch_origin":            origin,
		"history":                  historyPayload,
		"pending_approvals":        approvals,
		"resolved_approvals":       resolvedCards,
		"pending_memory_proposals": memProposals,
		"schedules":                browserChatSchedules(schedules),
		// The note an administrator pinned to this chat (ADR-0117), or null.
		// It lives outside the history, so the model never reads it.
		"admin_note":                s.adminNoteForConversation(r.Context(), id),
		"ui_autosubmits":            uiAutoSubmits,
		"autonomous_accepted":       autonomousAccepted,
		"autonomous_policy_version": store.CurrentAutonomousPolicyVersion,
	}
	// What GET /conversations/{id}/inflight is compared with later.
	if mark != nil {
		body["history_mark"] = mark
	}
	if sent != nil {
		body["sent"] = sent
	}
	// Only a windowed read names its page.
	if page != nil {
		body["history_page"] = page
	}
	writeJSON(w, r, body)
}

// formatResolvedApprovalCards shapes settled approvals for a reload, with the
// same outcome keys as the approval POST. ownPrivate is
// summarizeApprovalInput's.
func (s *Server) formatResolvedApprovalCards(resolved []store.Approval, id string, settlementOnly, ownPrivate bool) []map[string]any {
	resolvedCards := make([]map[string]any, 0, len(resolved))
	for _, a := range resolved {
		if settlementOnly {
			if s.approvalOutcomeFlags(&a)["executing"] == true {
				resolvedCards = append(resolvedCards, map[string]any{
					"approval_id": a.ID, "tool": a.ToolName, "executing": true,
				})
			}
			continue
		}
		card := map[string]any{
			"approval_id":  a.ID,
			"tool":         a.ToolName,
			"summary":      summarizeApprovalInput(a.ToolName, a.ArgsJSON, id, ownPrivate, s.emailLogoPath()),
			"status":       a.Status,
			"result_text":  personResultText(&a),
			"mcp_server":   a.MCPServer,
			"mcp_account":  a.MCPAccount,
			"tool_call_id": a.ToolCallID,
			// True for a notify-mode record (#1153): the card says the tool
			// already ran without asking, not that the user approved it.
			"recorded": isNotifyRecordResult(a.ResultText),
		}
		withApprovalCard(card, &a)
		withApprovalGroup(card, &a)
		// Same executing / is_err / execution_unknown keys as the approval
		// POST so a reload (and the TUI's resolved_approvals ingest) cannot
		// green-stamp an in-flight sentinel or a failed run.
		for k, v := range s.approvalClientState(&a) {
			card[k] = v
		}
		// An executing call of a tool in critical_tool_progress: its latest
		// progress, and the flag that makes a reloaded card keep polling.
		s.withApprovalProgress(card, &a)
		if card["executing"] == true && resumesAfterApproval(a.ToolName) {
			// Still running, and fleet will continue the task when it lands
			// (docs/RESUME-AFTER-APPROVAL.md): a reloaded client keeps
			// following the conversation for that turn.
			card["resume_after_approval"] = true
		}
		resolvedCards = append(resolvedCards, card)
	}
	return resolvedCards
}

// handleConversationApprovalGet bounds one-shot review to the requested card;
// unrelated pending email bodies must not block a small action's settlement.
func (s *Server) handleConversationApprovalGet(w http.ResponseWriter, r *http.Request, user, convID, approvalID string) {
	s.handleConversationApprovalGetWithMode(w, r, user, convID, approvalID, nil, false)
}

// conv, when known, decides what the card's email preview may inline
// (withCardPreviewFiles); without it no private image is.
func (s *Server) handleConversationApprovalGetWithMode(w http.ResponseWriter, r *http.Request, user, convID, approvalID string, conv *store.Conversation, isAutonomousConv bool) {
	a, err := s.store.GetApproval(r.Context(), user, approvalID)
	if err != nil {
		http.Error(w, "could not load approval", http.StatusInternalServerError)
		return
	}
	if a == nil || a.ConversationID != convID {
		http.Error(w, "approval not found", http.StatusNotFound)
		return
	}
	pending, resolved := []map[string]any{}, []map[string]any{}
	if a.Status == "pending" {
		var card map[string]any
		if conv != nil {
			s.withCardPreviewFiles(conv, user, func(ownPrivate bool) {
				card = approvalRequiredEvent(a, a.ArgsJSON, convID, ownPrivate, s.emailLogoPath())
			})
		} else {
			card = approvalRequiredEvent(a, a.ArgsJSON, convID, false, s.emailLogoPath())
		}
		applyCallNoSessionFlag(card, a.ToolName, a.ArgsJSON, isAutonomousConv)
		withApprovalEmailEditable(card, a)
		if conv != nil {
			withEmailGrantOffer(card, a, conv.UserEmail, func() bool { return s.isRemoteConnectionName(r.Context(), a.UserEmail, a.MCPServer) })
		}
		pending = append(pending, card)
	} else {
		card := s.approvalClientState(a)
		card["approval_id"], card["tool"] = a.ID, a.ToolName
		withApprovalCard(card, a)
		withApprovalGroup(card, a)
		s.withApprovalProgress(card, a)
		// A running card of a tool in critical_tool_progress or
		// critical_tool_stop settles here, through the web's poll, not
		// through its POST: so a settled answer says resume exactly as the
		// POST and its replays do (docs/RESUME-AFTER-APPROVAL.md), or the
		// open tab never follows the turn fleet starts, such as the recovery
		// a call that failed after its early "executing" answer arms. A
		// running answer is left as it was: the tab acts on the settle only.
		if card["executing"] != true {
			card = s.resumeReplyFlag(r.Context(), card, a)
		}
		resolved = append(resolved, card)
	}
	writeJSON(w, r, map[string]any{"pending_approvals": pending, "resolved_approvals": resolved})
}

func (s *Server) includeExecutingApprovals(ctx context.Context, user, convID string, resolved []store.Approval) ([]store.Approval, error) {
	executing, err := s.store.ListExecutingApprovals(ctx, user, convID, approvalExecutingSentinel)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(resolved))
	for _, a := range resolved {
		seen[a.ID] = true
	}
	for _, a := range executing {
		if !seen[a.ID] {
			resolved = append(resolved, a)
		}
	}
	return resolved, nil
}

// handleConversationDelete serves DELETE /conversations/{id}: the owner's
// delete. The chat's work is stopped before its rows go
// (deleteOwnConversations), so the ownership check comes first: a delete of
// a chat that is not the caller's is a 404 and stops nothing in it.
func (s *Server) handleConversationDelete(w http.ResponseWriter, r *http.Request, user, id string) {
	conv, err := s.store.Get(r.Context(), user, id)
	if err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	if conv == nil {
		writeConversationMutationError(w, r, store.ErrConversationNotFound)
		return
	}
	if _, err := s.deleteOwnConversations(r.Context(), user, []string{id}, store.ErrConversationNotFound, func(ctx context.Context, _ []string) ([]string, error) {
		if err := s.store.Delete(ctx, user, id); err != nil {
			return nil, err
		}
		return []string{id}, nil
	}); err != nil {
		writeDeleteError(w, r, err, writeConversationMutationError)
		return
	}
	// The delete ran to its end even if the client went away; so does this.
	s.enforceMultiplayerRevocation(context.WithoutCancel(r.Context()), id, &store.Conversation{UserEmail: user}, nil)
	s.removeConversationPrivateStash(id)
	// Reclaim the conversation's persistent run_python sandbox (#213), if any,
	// and its in-memory session pre-approvals (#300).
	s.releasePersistentSandbox(id)
	s.revokeChatWideDecisions(r.Context(), chatAccessChange{Gone: []string{id}})
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationTruncate serves POST /conversations/{id}/truncate.
//
// Retry/regenerate: drop every message after the latest user turn
// so the next turn regenerates the assistant tail from scratch.
// With ?mode=edit_last&row=<id> the user turn whose user row is <id> goes
// too, up to the next turn (store.TruncateUserTurn): Edit and Retry re-send
// that prompt as a new turn. With &after=<id> instead, row <id> stays and the
// rest of its turn goes: a message steered into a running turn is re-sent as
// a turn of its own after the turn's opening prompt <id>. The client names
// the row because only a stored prompt has one; a prompt the server never
// stored (refused, or failed before it committed its input) has none, so the
// client sends no truncate for it. Deleting "the latest user turn" by
// position instead deleted the turn before an unstored prompt for good
// (F-110). Exactly one of row and after is required in this mode.
//
// Only the chat's owner may truncate it, as only the owner is offered Edit
// and Retry (docs/MULTIPLAYER-CHAT.md, "No re-send of a teammate's turn"); a
// Multiplayer participant gets the same 404 as anyone else. The ownership
// check comes first, because the truncate looks up the chat's user messages
// and cancels its auto-submit countdowns before it deletes anything: a caller
// who may not truncate the chat gets the 404 and changes nothing in it.
// TruncateAfter and TruncateUserTurn check ownership again before they
// delete, for a chat handed to someone else in between.
func (s *Server) handleConversationTruncate(w http.ResponseWriter, r *http.Request, user, id string) {
	if _, ok := s.conversationOr404(w, r, user, id, false, "conversation not found"); !ok {
		return
	}
	// The re-send this makes room for would be refused at the budget's limit,
	// and the turn it replaces would be gone: refuse before deleting anything.
	if s.refuseForBudget(w, r, user) {
		return
	}
	q := r.URL.Query()
	if q.Get("mode") == "edit_last" {
		rawRow, rawAfter := q.Get("row"), q.Get("after")
		keepRow := rawAfter != ""
		raw := rawRow
		if keepRow {
			raw = rawAfter
		}
		row, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || row <= 0 || (rawRow != "" && rawAfter != "") {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if !s.cancelAutoSubmitsOrFail(r.Context(), w, id) {
			return
		}
		if err := s.store.TruncateUserTurn(r.Context(), user, id, row, keepRow); err != nil {
			writeConversationMutationError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pivot, err := s.store.MaxMessageIDForRole(r.Context(), id, "user")
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	if !s.cancelAutoSubmitsOrFail(r.Context(), w, id) {
		return
	}
	if err := s.store.TruncateAfter(r.Context(), user, id, pivot); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationPin serves POST /conversations/{id}/pin.
//
// On the caller's own chat it sets the chat's pin. On a chat somebody else
// owns and shared with the caller (a team chat, a Multiplayer chat they take
// part in) it sets the CALLER's pin on it instead (store.SetSharedPin): the
// chat moves to the top of the caller's list and nothing changes for its
// owner. Any other ID is the same 404 either way.
func (s *Server) handleConversationPin(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		Pinned bool `json:"pinned"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	err := s.store.SetPinned(r.Context(), user, id, req.Pinned)
	if errors.Is(err, store.ErrConversationNotFound) {
		err = s.store.SetSharedPin(r.Context(), user, id, req.Pinned)
		if errors.Is(err, store.ErrTooManySharedPins) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	}
	if err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationArchive serves POST /conversations/{id}/archive.
//
// Soft-archive / unarchive (#282). Archiving hides the conversation
// from the default sidebar (and unpins it); unarchiving restores it.
func (s *Server) handleConversationArchive(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		Archived bool `json:"archived"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	cancelledAutoSubmits, err := s.store.SetArchived(r.Context(), user, id, req.Archived)
	if err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	if req.Archived {
		s.enforceMultiplayerRevocation(r.Context(), id, &store.Conversation{UserEmail: user}, nil)
		// Archiving paused the chat's patrols and timers and cancelled its
		// auto-submit countdowns (store.SetArchived); tell a tab following a
		// turn in flight so its Patrol bar shows them paused and its cards
		// stop counting down. An idle tab has no stream to hear this on: the
		// archiving page re-reads the chat once this 204 lands (toggleArchive).
		if conv, err := s.store.Get(r.Context(), user, id); err == nil && conv != nil {
			s.emitPatrolUpdate(r.Context(), user, id, nil, conv.AutoApprove, conv.EffectiveApprovalMode())
		}
		s.emitCancelledAutoSubmits(r.Context(), user, id, cancelledAutoSubmits, len(cancelledAutoSubmits) > 0)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationRefile serves POST /conversations/{id}/project.
//
// Re-file the conversation into a project, or unfile it (#509
// follow-up): body {"project_id": "..."} — empty unfiles. Membership
// is enforced exactly like project-bound creation (404 for missing
// AND non-member, so project ids don't leak membership state).
// Re-filing binds the project's instructions + shared memory from
// the next turn on; it does NOT retro-apply the project's curated
// connectors or default persona/model (those are creation-time
// inheritances — see SetConversationProject).
func (s *Server) handleConversationRefile(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		ProjectID string `json:"project_id"`
		// ExpectedProjectID, when present, makes the move conditional: it
		// happens only while the chat is still filed there ("" = unfiled),
		// else 409. An undo sends it so it never overwrites a newer move.
		ExpectedProjectID *string `json:"expected_project_id"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.ProjectID != "" {
		if p := s.projectForMember(w, r, user, req.ProjectID); p == nil {
			return
		}
	}
	// The store reports a conversation that is not there — or not this
	// caller's — as ErrConversationNotFound; writeConversationMutationError
	// turns that into the 404 every sibling mutation answers, instead of a
	// 500 that told the client the server was at fault.
	var err error
	if req.ExpectedProjectID != nil {
		err = s.store.SetConversationProjectIf(r.Context(), user, id, req.ProjectID, *req.ExpectedProjectID)
	} else {
		err = s.store.SetConversationProject(r.Context(), user, id, req.ProjectID)
	}
	if errors.Is(err, store.ErrConversationMoved) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	if updated, gerr := s.store.Get(r.Context(), user, id); gerr == nil && updated != nil && !updated.Multiplayer {
		s.enforceMultiplayerRevocation(r.Context(), id, updated, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationRename serves POST /conversations/{id}/rename.
func (s *Server) handleConversationRename(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		Title string `json:"title"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		http.Error(w, "title required", http.StatusBadRequest)
		return
	}
	// Cap by bytes at a rune boundary (capBytes), never title[:200]: a
	// byte-slice through a multi-byte character yields invalid UTF-8, which
	// Postgres rejects — so a long non-ASCII title used to 500 on rename.
	title = capBytes(title, titleMaxBytes)
	// A manual rename sets the title AND locks it (#302) so the background
	// auto-titler never overwrites the user's chosen name.
	if err := s.store.RenameTitle(r.Context(), user, id, title); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	// If a turn is mid-flight (e.g. the user renames DURING first-turn
	// auto-titling), push the manual name over the live SSE buffer so the
	// sidebar reflects it immediately and isn't left showing a now-superseded
	// auto-title. The DB is already authoritative (the lock makes the manual
	// name win); this just keeps the screen in sync without a reload. When no
	// turn is live, no stale auto-title emit can arrive, so no emit is needed.
	if entry, ok := s.getInflight(id); ok && entry.buf != nil {
		entry.buf.Emit("conversation.title_updated", map[string]any{"id": id, "title": title})
	}
	writeJSON(w, r, struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}{ID: id, Title: title})
}

// handleConversationModel serves POST /conversations/{id}/model. It is
// deliberately NOT adapted through withOwnedConversation: its ownership check
// historically runs only when a non-empty model must be validated against the
// lockdown allow-list, and answers via http.NotFound ("404 page not found")
// rather than the other branches' plain-text 404 bodies — both preserved
// verbatim here.
func (s *Server) handleConversationModel(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		Model string `json:"model"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	model := strings.TrimSpace(req.Model)
	ownerEmail := user
	if model != "" {
		conv, ok := s.conversationOr404(w, r, user, id, true, "404 page not found")
		if !ok {
			return
		}
		if s.lockdownApplies(conv.Lockdown) && !s.cfg.LockdownAllows(model) {
			http.Error(w, "model not allowed in lockdown mode", http.StatusBadRequest)
			return
		}
		ownerEmail = convOwnerEmail(conv, user)
	}
	err := s.store.SetModel(r.Context(), ownerEmail, id, model)
	if errors.Is(err, store.ErrConversationNotFound) && model == "" {
		if mpConv, mpErr := s.store.GetMultiplayerConversation(r.Context(), user, id); mpErr == nil && mpConv != nil {
			err = s.store.SetModel(r.Context(), mpConv.UserEmail, id, model)
		}
	}
	if err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleApprovalTimeoutGet serves GET /conversations/{id}/approval-timeout.
//
// Per-conversation approval default-deny window override (#225).
// approval_timeout_seconds == null means "use the global default".
func (s *Server) handleApprovalTimeoutGet(w http.ResponseWriter, r *http.Request, _, _ string, conv *store.Conversation) {
	writeJSON(w, r, map[string]any{
		"approval_timeout_seconds": conv.ApprovalTimeoutSeconds,
		"default_seconds":          s.cfg.LiveApprovalTimeoutSeconds(),
	})
}

// handleApprovalTimeoutSet serves POST /conversations/{id}/approval-timeout.
//
// Set or clear the per-conversation override (#225). A null/omitted
// value clears it back to the global default; a positive value (bounded
// to a sane range) sets the per-chat window. Zero/negative is rejected
// rather than silently meaning "no timeout" — an explicit error avoids an
// accidental instant-deny.
func (s *Server) handleApprovalTimeoutSet(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		ApprovalTimeoutSeconds *int `json:"approval_timeout_seconds"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.ApprovalTimeoutSeconds != nil {
		v := *req.ApprovalTimeoutSeconds
		if v <= 0 || v > maxApprovalTimeoutSeconds {
			http.Error(w, "approval_timeout_seconds must be between 1 and 604800, or null to clear", http.StatusBadRequest)
			return
		}
	}
	if err := s.store.SetApprovalTimeout(r.Context(), user, id, req.ApprovalTimeoutSeconds); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAutoApproveGet serves GET /conversations/{id}/auto-approve.
func (s *Server) handleAutoApproveGet(w http.ResponseWriter, r *http.Request, _, _ string, conv *store.Conversation) {
	writeJSON(w, r, map[string]any{
		"auto_approve":  conv.AutoApprove,
		"approval_mode": conv.EffectiveApprovalMode(),
	})
}

// handleAutoApproveSet serves POST /conversations/{id}/auto-approve.
// Accepts either explicit approval_mode ("manual" | "auto" | "autonomous") or
// legacy boolean auto_approve.
func (s *Server) handleAutoApproveSet(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		AutoApprove  *bool   `json:"auto_approve"`
		ApprovalMode *string `json:"approval_mode"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.ApprovalMode != nil {
		mode, ok := store.ParseConversationApprovalMode(*req.ApprovalMode)
		if !ok {
			http.Error(w, "invalid approval_mode: must be manual, auto, or autonomous", http.StatusBadRequest)
			return
		}
		if mode == store.ConversationApprovalAutonomous && !s.requireAutonomousAcceptance(w, r, user) {
			return
		}
		if err := s.store.SetApprovalMode(r.Context(), user, id, mode); err != nil {
			writeConversationMutationError(w, r, err)
			return
		}
		if mode != store.ConversationApprovalAutonomous {
			// SetApprovalMode already cancelled active ui_autosubmits and queued
			// autosubmit:* rows atomically inside its database transaction; notify
			// live SSE/queue listeners best-effort without turning a committed
			// mode update into a false 500.
			s.cancelConversationAutoSubmits(r.Context(), id)
			s.emitQueueUpdate(r.Context(), user, id)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	enabled := false
	if req.AutoApprove != nil {
		enabled = *req.AutoApprove
	}
	if err := s.store.SetAutoApprove(r.Context(), user, id, enabled); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	if !enabled {
		s.cancelConversationAutoSubmits(r.Context(), id)
		s.emitQueueUpdate(r.Context(), user, id)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleThinkingConfigGet serves GET /conversations/{id}/thinking_config.
//
// Per-conversation Claude extended-thinking override (#220). A null
// thinking_config means "inherit the global default".
func (s *Server) handleThinkingConfigGet(w http.ResponseWriter, r *http.Request, _, _ string, conv *store.Conversation) {
	writeJSON(w, r, map[string]any{
		"thinking_config":       conv.ThinkingConfig,
		"default_budget_tokens": s.cfg.DefaultThinkingBudgetTokens,
	})
}

// handleThinkingConfigPut serves PUT /conversations/{id}/thinking_config.
//
// Set the per-conversation override (#220). budget_tokens must be 0 (use
// the global default budget) or within Claude's [1024, 100000] window;
// an out-of-window non-zero value is rejected rather than silently clamped
// so the caller gets a clear signal. enabled=false stores an explicit
// opt-out that overrides a global default; DELETE clears back to inherit.
func (s *Server) handleThinkingConfigPut(w http.ResponseWriter, r *http.Request, user, id string) {
	var req struct {
		Enabled      bool `json:"enabled"`
		BudgetTokens int  `json:"budget_tokens"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.BudgetTokens != 0 && (req.BudgetTokens < agentcore.MinThinkingBudgetTokens || req.BudgetTokens > agentcore.MaxThinkingBudgetTokens) {
		http.Error(w, fmt.Sprintf("budget_tokens must be 0 or between %d and %d", agentcore.MinThinkingBudgetTokens, agentcore.MaxThinkingBudgetTokens), http.StatusBadRequest)
		return
	}
	if err := s.store.SetThinkingConfig(r.Context(), user, id, &store.ThinkingConfig{Enabled: req.Enabled, BudgetTokens: req.BudgetTokens}); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleThinkingConfigDelete serves DELETE /conversations/{id}/thinking_config.
//
// Clear the override → inherit the global default (#220).
func (s *Server) handleThinkingConfigDelete(w http.ResponseWriter, r *http.Request, user, id string) {
	if err := s.store.SetThinkingConfig(r.Context(), user, id, nil); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationExport serves GET /conversations/{id}/export.
//
// JSON export of the full conversation (metadata + history).
// Returned as a downloadable attachment so the browser triggers
// a Save dialog; reuses the same fields as GET /conversations/{id}.
func (s *Server) handleConversationExport(w http.ResponseWriter, r *http.Request, user, id string, conv *store.Conversation) {
	history, err := s.store.LoadHistory(r.Context(), id)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	isOwner := pgtext.SameEmail(conv.UserEmail, user) || conv.UserEmail == ""
	exportConv := conv
	exportHistory := redactHistoryForSender(history, user, conv.UserEmail)
	historyPayload := historyForParticipant(history, user, conv.UserEmail)
	if !isOwner {
		sanitized := *conv
		sanitized.OptionalMCPServersEnabled = nil
		sanitized.Labels = nil
		sanitized.ShareToken = ""
		sanitized.ParentConversationID = ""
		sanitized.MCPAccounts = nil
		sanitized.AutoApprove = false
		sanitized.ApprovalMode = ""
		exportConv = &sanitized
	} else if len(conv.OptionalMCPServersEnabled) > 0 {
		sanitized := *conv
		sanitized.OptionalMCPServersEnabled = s.effectiveOptionalMCPServersForCaller(r.Context(), user, conv)
		exportConv = &sanitized
	}
	exportedAt := time.Now().UTC()
	// Every format below is served as an attachment, so the browser saves the
	// file instead of rendering it — which matters for the HTML format, whose
	// body carries model- and tool-authored text. nosniff pins that: the
	// browser may not re-type a download into something it would execute.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// ?include=full adds the agent's working trail (reasoning, tool calls and
	// results, compaction summaries) to a RENDERED transcript; the default is
	// the readable conversation alone. JSON is unaffected: it is the archival
	// shape and always carries every entry.
	scope := parseExportScope(r.URL.Query().Get("include"))
	// ?format selects the artifact: a web page a non-technical reader can open
	// and print, a Markdown document they can paste anywhere, or the raw JSON.
	// The default stays json so existing callers of this endpoint are unmoved.
	switch strings.ToLower(r.URL.Query().Get("format")) {
	case "html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set(
			"Content-Disposition",
			fmt.Sprintf(`attachment; filename="%s"`, exportFilename(exportConv.Title, exportConv.ID, "html", "chat")),
		)
		_, _ = io.WriteString(w, renderConversationHTML(exportConv, exportHistory, exportedAt, scope))
	case "markdown", "md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set(
			"Content-Disposition",
			fmt.Sprintf(`attachment; filename="%s"`, exportFilename(exportConv.Title, exportConv.ID, "md", "chat")),
		)
		_, _ = io.WriteString(w, renderConversationMarkdown(exportConv, exportHistory, exportedAt, scope))
	default:
		body := map[string]any{
			"conversation": exportConv,
			// historyForParticipant, so the ARCHIVAL shape really does carry
			// every field of the caller's own entries while another sender's
			// injected_context is omitted.
			"history":     historyPayload,
			"exported_at": exportedAt.Format(time.RFC3339),
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set(
			"Content-Disposition",
			fmt.Sprintf(`attachment; filename="%s"`, exportFilename(conv.Title, conv.ID, "json", "chat")),
		)
		writeJSON(w, r, body)
	}
}

// inputStop is what a targeted Stop (by turn_id or input_id) did.
type inputStop int

const (
	inputStopped         inputStop = iota // confirmed stopped, or it never ran and will not (204)
	inputFinished                         // it had already run: nothing was stopped (409)
	inputStopUnconfirmed                  // the cancel was sent; its outcome is not yet known (202)
)

// stopFromTurn maps a turn Stop onto the targeted-Stop answer.
func stopFromTurn(t turnStop) inputStop {
	switch t {
	case turnStopped:
		return inputStopped
	case turnStopUnconfirmed:
		return inputStopUnconfirmed
	default:
		return inputFinished
	}
}

// writeStopResult answers a targeted Stop: 204 stopped, 409 nothing to stop
// (with finishedMsg), 202 cancel sent but not yet confirmed by the turn.
func writeStopResult(w http.ResponseWriter, res inputStop, finishedMsg string) {
	switch res {
	case inputFinished:
		http.Error(w, finishedMsg, http.StatusConflict)
	case inputStopUnconfirmed:
		http.Error(w, "the Stop was sent, but the turn has not confirmed it yet", http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleConversationCancel serves POST /conversations/{id}/cancel.
//
// Explicit Stop button. Owner-scoped by default (scope=all / scope=turn), while
func decodeConversationCancelBody(r *http.Request) (scope, turnID, inputID string) {
	scope = "all"
	if r.Body == nil {
		return scope, "", ""
	}
	var body struct {
		Scope   string `json:"scope"`
		TurnID  string `json:"turn_id"`
		InputID string `json:"input_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
		if strings.EqualFold(body.Scope, "turn") {
			scope = "turn"
		}
		turnID = strings.TrimSpace(body.TurnID)
		inputID = strings.TrimSpace(body.InputID)
	}
	return scope, turnID, inputID
}

// a non-owner multiplayer participant may stop their own input by `input_id`
// (or cancel the active turn via `turn_id` / `scope=turn` without sweeping
// other participants' queued inputs).
func (s *Server) handleConversationCancel(w http.ResponseWriter, r *http.Request, user, id string, conv *store.Conversation) {
	isOwner := conv == nil || conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user)
	scope, turnID, inputID := decodeConversationCancelBody(r)
	if len(inputID) > maxInputIDLen {
		http.Error(w, fmt.Sprintf("input_id is limited to %d bytes", maxInputIDLen), http.StatusBadRequest)
		return
	}
	if inputID != "" {
		s.handleConversationCancelByInputID(w, r, user, id, inputID, isOwner)
		return
	}
	if turnID != "" {
		if !isOwner {
			entry, ok := s.getInflight(id)
			if !ok || entry.turnID != turnID || entry.steer == nil || !pgtext.SameEmail(entry.steer.user, user) {
				http.Error(w, "only the conversation owner or the active turn's sender can stop this turn", http.StatusForbidden)
				return
			}
		}
		stopped := s.cancelInflightTurn(id, turnID)
		if !s.cancelAutoSubmitsOrFail(r.Context(), w, id) {
			return
		}
		writeStopResult(w, stopFromTurn(stopped), "the named turn is not running")
		return
	}
	if !isOwner {
		s.handleNonOwnerConversationCancel(w, r, user, id, scope)
		return
	}
	if scope == "all" {
		epoch, entry, running := s.beginStopSweep(id)
		defer s.endStopSweep(id)
		if running {
			entry.cancel()
		}
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer qcancel()
		if n, err := s.store.StopInputsOf(qctx, "", id, epoch); err != nil {
			logging.From(r.Context()).Error("stop inputs failed", "conv_id", id, "err", err)
		} else if n > 0 {
			s.emitQueueUpdate(qctx, "", id)
		}
		if !s.cancelAutoSubmitsOrFail(qctx, w, id) {
			return
		}
	} else {
		s.cancelInflight(id)
		if !s.cancelAutoSubmitsOrFail(r.Context(), w, id) {
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleConversationCancelByInputID(w http.ResponseWriter, r *http.Request, user, id, inputID string, isOwner bool) {
	if !isOwner {
		mpInputID := effectiveMultiplayerInputID(user, inputID)
		existing, err := s.store.LookupInput(r.Context(), id, mpInputID)
		if err != nil {
			http.Error(w, "the input could not be withdrawn from the queue", http.StatusInternalServerError)
			return
		}
		if existing != nil {
			inputID = mpInputID
		} else {
			rawExisting, err := s.store.LookupInput(r.Context(), id, inputID)
			if err != nil {
				http.Error(w, "the input could not be withdrawn from the queue", http.StatusInternalServerError)
				return
			}
			if rawExisting != nil {
				if !pgtext.SameEmail(rawExisting.UserEmail, user) {
					http.Error(w, "only the conversation owner or the message sender can cancel this input", http.StatusForbidden)
					return
				}
			} else {
				inputID = mpInputID
			}
		}
	}
	res, ok := s.stopInput(r.Context(), user, id, inputID)
	if !ok {
		http.Error(w, "the input could not be withdrawn from the queue", http.StatusInternalServerError)
		return
	}
	if isOwner && !s.cancelAutoSubmitsOrFail(r.Context(), w, id) {
		return
	}
	writeStopResult(w, res, "the input had already finished")
}

// handleNonOwnerConversationCancel is a multiplayer participant's Stop. It
// stops only the participant's own work: their running turn and, for
// scope=all, every input of theirs accepted before the Stop that has not
// finished. It is refused (403) when none of that exists, since the rest of
// the chat is the owner's to stop.
//
// scope=all takes the participant's Stop boundary first
// (beginParticipantStopSweep), for the owner's Stop's reasons: the cancelled
// turn's completion drain is held off until the sweep has run, so it cannot
// launch the participant's queued follow-up ahead of it, and an input of
// theirs whose turn is still being prepared (claimed by a drain, or sent
// directly) is refused at registration, however long that preparation takes.
// The sweep (StopInputsOf) cancels their inputs that have not started and
// marks the ones the cancelled turn was running as stopped, so its
// settlement cancels them rather than return them to the queue.
func (s *Server) handleNonOwnerConversationCancel(w http.ResponseWriter, r *http.Request, user, id, scope string) {
	if scope != "all" {
		if entry, ok := s.getInflight(id); ok && entry.IsRunning() && entry.steer != nil && pgtext.SameEmail(entry.steer.user, user) {
			_ = s.cancelInflightTurn(id, entry.turnID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "only the conversation owner can stop another user's turns in this conversation", http.StatusForbidden)
		return
	}
	epoch, entry, running, preparing := s.beginParticipantStopSweep(id, user)
	defer s.endStopSweep(id)
	if running {
		entry.cancel()
	}
	qctx, qcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer qcancel()
	stopped, err := s.store.StopInputsOf(qctx, user, id, epoch)
	ownWork := running || preparing
	switch {
	case err != nil && !ownWork:
		// Whether the participant had anything to stop is unknown, so the
		// Stop is neither confirmed nor refused. The Stop boundary still
		// refuses their pre-Stop inputs at launch.
		writeInternalError(w, r, err)
		return
	case err != nil:
		logging.From(r.Context()).Error("stop participant's inputs failed", "conv_id", id, "err", err)
	case stopped > 0:
		s.emitQueueUpdate(qctx, user, id)
	}
	if !ownWork && stopped == 0 {
		http.Error(w, "only the conversation owner can stop another user's turns in this conversation", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stopInput stops one input by its idempotency key (see
// handleConversationCancel). The turn side is atomic with registration
// (cancelInputTurn). A row still queued is also withdrawn, since a queued
// row can outwait the in-memory mark, and a claimed row whose turn is still
// being prepared is cancelled durably (its bind is then refused), as is a
// drained row whose bound turn stopped before its user entry committed (its
// settlement would re-queue it) — here when the turn confirms the stop, and
// by that settlement itself when it does not in time (stoppedByKey). A claim
// that changes under the Stop is read again. A steer
// already injected into a running turn cannot be taken back out of it, so its
// row is cancelled first (or the turn's settlement would return it to the
// queue) and then the turn carrying it is stopped. ok false means a store
// write failed and the input may run on.
//
// finished reports that the input had already finished — it ran to
// completion, or its turn ended and only its settlement is pending — so the
// Stop stopped nothing and the caller can say so rather than report a
// cancellation.
func (s *Server) stopInput(ctx context.Context, user, convID, key string) (res inputStop, ok bool) {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// The intent goes on the key's row durably BEFORE the turn is cancelled,
	// so the turn's settlement — and boot recovery, if this process dies
	// first — cancels an uncommitted row rather than re-queue it. A failed
	// write does not hold the Stop back (the in-memory record still covers
	// this process), but the Stop cannot be reported as landed.
	intentErr := s.store.MarkInputStopRequested(qctx, convID, key)
	if intentErr != nil {
		logging.From(ctx).Error("cancel input intent failed", "conv_id", safe.LogSafe(convID), "err", intentErr)
	}
	turn := s.cancelInputTurn(convID, key)
	settled := false // the key's row is already terminal: the mark has nothing left to refuse
	defer func() {
		if intentErr != nil {
			ok = false
		}
		if ok && (res == inputFinished || settled) {
			s.clearInputKeyMark(convID, key) // left in place it would cancel a later reuse of the key
		}
	}()
	for attempt := 1; ; attempt++ {
		var retry bool
		res, ok, settled, retry = s.stopInputRow(qctx, user, convID, key, turn)
		if !retry {
			return res, ok
		}
		if attempt == stopInputAttempts {
			// The key's row kept changing under the Stop. The mark stays in
			// force and refuses a launch; the Stop is not confirmed.
			return inputStopUnconfirmed, true
		}
	}
}

// stopInputAttempts bounds how often stopInput re-reads a key whose row
// changed under it (a direct claim released between the lookup and the
// cancel).
const stopInputAttempts = 3

// stopInputRow is one pass of stopInput over the key's current row. settled
// reports that the row was already terminal (cancelled), and retry that the
// row changed under the pass, so the key must be read again.
func (s *Server) stopInputRow(qctx context.Context, user, convID, key string, turn turnStop) (res inputStop, ok, settled, retry bool) {
	row, err := s.store.LookupInput(qctx, convID, key)
	if err != nil {
		logging.From(qctx).Error("cancel input lookup failed", "conv_id", safe.LogSafe(convID), "err", err)
		return inputStopped, false, false, false
	}
	if row == nil {
		// Nothing holds the key yet: its submission may still be in transit.
		// Take the key with a cancelled row, so the late submission is
		// answered "cancelled" rather than run, even once the mark is gone.
		held, created, err := s.store.CancelInputKey(qctx, store.InputQueueRow{
			ID: uuid.NewString(), ConversationID: convID, UserEmail: user, ClientInputID: key,
		})
		if err != nil {
			logging.From(qctx).Error("cancel input key failed", "conv_id", safe.LogSafe(convID), "err", err)
			return inputStopped, false, false, false
		}
		if created {
			return inputStopped, true, false, false
		}
		row = &held // the submission's row landed first: stop it below
	}
	if row != nil && row.Mode != store.InputModeDirect && row.State == store.InputStateQueued {
		removed, err := s.store.RemoveQueuedInput(qctx, user, convID, row.ID)
		if err != nil {
			logging.From(qctx).Error("cancel input withdraw failed", "conv_id", safe.LogSafe(convID), "err", err)
			return inputStopped, false, false, false
		}
		if removed {
			s.emitQueueUpdate(qctx, user, convID)
			return inputStopped, true, false, false
		}
		// It left the queue between the lookup and the withdrawal: a drained
		// row is covered by the mark, an injected steer is handled below.
		if row, err = s.store.LookupInput(qctx, convID, key); err != nil {
			logging.From(qctx).Error("cancel input lookup failed", "conv_id", safe.LogSafe(convID), "err", err)
			return inputStopped, false, false, false
		}
	}
	if row != nil && row.State == store.InputStateRunning {
		// Claimed, and maybe still being prepared (a direct claim, a drained
		// row): cancel it durably too, so its bind is refused even if the
		// in-memory mark is evicted or expires first. The store guards on
		// "not yet bound" — a bound row's turn may have run, and the Stop
		// above already cancelled that turn.
		cancelled, err := s.store.CancelUnlaunchedInput(qctx, row.ID)
		if err != nil {
			logging.From(qctx).Error("cancel unlaunched input failed", "conv_id", safe.LogSafe(convID), "err", err)
			return inputStopped, false, false, false
		}
		if cancelled && row.Mode != store.InputModeDirect {
			s.emitQueueUpdate(qctx, user, convID)
		}
		if cancelled {
			return inputStopped, true, false, false
		}
		if row.TurnID == "" || strings.HasPrefix(row.TurnID, store.ClaimTurnPrefix) {
			// Unbound when read, yet not cancelled: the claim changed under
			// the Stop (released for a re-queue, settled, or bound), so what
			// it is now must be read again — it is no evidence the input
			// finished.
			return inputStopped, true, false, true
		}
		// Not cancelled here means the row is bound to its turn, and a
		// turn binds only after it registered, so the Stop above found it
		// running — its terminal frame says what the cancel did — unless
		// it had already ended (settlement pending: finished).
		if turn == turnStopped && row.Mode != store.InputModeDirect {
			// Stopped: a drained row's settlement would return it to the
			// queue if the stop landed before its user entry committed, so
			// cancel it durably — guarded, so an input that ran is left
			// for the settlement to record completed. (A direct claim's
			// settlement never re-queues.)
			cancelled, err := s.store.CancelStoppedDrain(qctx, row.ID, row.TurnID)
			if err != nil {
				logging.From(qctx).Error("cancel stopped drain failed", "conv_id", safe.LogSafe(convID), "err", err)
				return inputStopped, false, false, false
			}
			if cancelled {
				s.emitQueueUpdate(qctx, user, convID)
			}
		}
		return stopFromTurn(turn), true, false, false
	}
	if row != nil && row.State == store.InputStateCompleted {
		return inputFinished, true, false, false // it ran; there was nothing left to stop
	}
	if row != nil && row.State == store.InputStateCancelled {
		return inputStopped, true, true, false // already cancelled: the row itself refuses it
	}
	if row != nil && row.State == store.InputStateInjected {
		// The model cannot un-read an injected steer, so the turn carrying it
		// is what is stopped. If that turn had already ended, nothing was
		// stopped: say so (finished) and leave the row to the turn's own
		// settlement, which records whether the steer ran.
		switch s.cancelSteerTurn(convID, row.TurnID, row.ID) {
		case turnNotStopped:
			return inputFinished, true, false, false
		case turnStopUnconfirmed:
			// Not known to be stopped, so the row is left as it is: its
			// turn's settlement cancels it unless it committed (the Stop
			// recorded it on the turn), and records the outcome.
			return inputStopUnconfirmed, true, false, false
		case turnStopped:
			// Stopped: cancel the row below.
		}
		// Stopped. Cancel the row too, or the cancelled turn's settlement
		// could return it to the queue — guarded, so a settlement that
		// already recorded it completed (it ran) is never overwritten. A
		// re-queued copy a drain claims first is refused by the key's mark.
		if _, err := s.store.CancelStoppedSteer(qctx, row.ID); err != nil {
			logging.From(qctx).Error("cancel injected input failed", "conv_id", safe.LogSafe(convID), "err", err)
			return inputStopped, false, false, false
		}
		s.emitQueueUpdate(qctx, user, convID)
	}
	return inputStopped, true, false, false
}
