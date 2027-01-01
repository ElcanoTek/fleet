// Read-only public conversation sharing (#226).
//
// An authenticated owner issues an unguessable share token for one of their
// conversations (POST /conversations/{id}/share) and hands the link to anyone.
// The public GET /shared/{token} returns a read-only snapshot — title, model,
// and the message thread — with the conversation id and author email
// deliberately omitted. The token is 256 bits of crypto/rand: token entropy is
// the confidentiality guarantee, and a per-token rate limit is the abuse gate.
//
// The public endpoint is token-gated (shared secret, so only the trusted Next
// proxy reaches it) but identity-less — the share token in the path is the
// authorization. Revoking (DELETE) NULLs the token; expiry is enforced
// server-side in the store lookup.

package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// sharedReadsPerMinutePerToken bounds GET /shared/{token} per share token —
// generous for real viewers of a popular link, a hard ceiling against scraping
// or DDoS amplification of a single share. Keyed by token (not IP) because the
// endpoint sits behind the web tier — but a bucket is only created AFTER the
// token resolves in the store (#571), mirroring the webhook path's
// create-bucket-after-auth pattern, so an unauthenticated flood of random
// tokens cannot grow the limiter map (memory DoS) and the map stays bounded by
// the number of real share links.
const sharedReadsPerMinutePerToken = 120

// shareTokenBytes is the entropy of a share token before base64url encoding.
// 32 bytes = 256 bits, brute-force infeasible.
const shareTokenBytes = 32

// handleConversationShare issues (or rotates) the public read-only share token
// for a conversation the caller owns. Body is optional:
//
//	{ "expires_at": <unix seconds> }   // omitted / null = never expires
//
// Returns 201 with {"url": "/shared/<token>", "token": "<token>"}.
func (s *Server) handleConversationShare(w http.ResponseWriter, r *http.Request, convID, user string) {
	// Confirm the conversation exists and belongs to the caller before minting a
	// token (Get is user-scoped, so a foreign/unknown id yields nil → 404).
	if _, ok := s.conversationOr404(w, r, user, convID, false, "not found"); !ok {
		return
	}

	var body struct {
		ExpiresAt *int64 `json:"expires_at"`
	}
	// Body is optional; an empty body decodes to the zero value. A MALFORMED
	// body is refused, not ignored: swallowing the error used to mint a
	// non-expiring link for a client that asked for an expiring one — the
	// opposite of the caller's intent, on a security-relevant default.
	if !decodeOptionalJSONBody(w, r, &body) {
		return
	}
	if body.ExpiresAt != nil && *body.ExpiresAt <= time.Now().Unix() {
		http.Error(w, "expires_at must be a unix timestamp in the future", http.StatusBadRequest)
		return
	}

	raw := make([]byte, shareTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		http.Error(w, "token generation failed", http.StatusInternalServerError)
		return
	}
	token := base64.RawURLEncoding.EncodeToString(raw)

	if err := s.store.SetShareToken(r.Context(), user, convID, token, body.ExpiresAt); err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSONStatus(w, r, http.StatusCreated, map[string]any{
		"url":   "/shared/" + token,
		"token": token,
	})
}

// handleConversationUnshare revokes sharing for a conversation the caller owns.
// A non-owned/unknown id is 404 (the ownership pre-check via Get, mirroring the
// share path); for an owned conversation it is idempotent — revoking when
// already unshared still returns 204, so the UI can call it without checking
// current state.
func (s *Server) handleConversationUnshare(w http.ResponseWriter, r *http.Request, convID, user string) {
	if _, ok := s.conversationOr404(w, r, user, convID, false, "not found"); !ok {
		return
	}
	if err := s.store.RevokeShareToken(r.Context(), user, convID); err != nil {
		writeInternalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConversationShareWithTeam toggles a conversation's team-visibility flag
// (#237) — the OWNER opting their thread into (or out of) read-only visibility
// for their team. This is distinct from public share tokens (#226): it names
// the team as its audience, never mints a public link, and is the only path by
// which one teammate's conversation becomes readable by another.
//
// Body: { "visible": bool, "unshared_paths"?: [string], "listed_paths"?: [string] } (visible defaults to
// false = un-share). The ownership check is first, so a non-owned/unknown id
// is 404; the store enforces ADR-0057's pairing, so sharing without a team or
// without a team-shared project to appear in is 409 with the reason.
//
// A team share carries the chat's outputs (ADR-0079). unshared_paths, honored
// only with visible=true, is the share dialog's checklist applied as one
// decision — over exactly the paths the checklist SHOWED (listed_paths): each
// listed path is excluded when it is in unshared_paths and shared otherwise,
// and an exclusion for a path the checklist did not show is left untouched,
// so a file missing on disk (or beyond the discovery bound) when the dialog
// loaded stays held back if it comes back. A client that omits listed_paths
// is taken to have shown the chat's current outputs. It is written BEFORE the flag
// flips, so there is no instant in which the chat is shared with a file the
// owner just unchecked; if the share is then refused (409) the owner's file
// choices are kept, which is harmless — they are theirs and only matter once
// the chat is shared. Omitted, the owner's earlier choices stand, which is
// what makes the fast paths (row pill, card, toast) safe to be one click.
//
// The response reports the state that was STORED plus the file counts the
// toasts quote: shared_files is the outputs now shared — or, for an unshare,
// the outputs that WERE shared and just stopped ("3 shared files stopped being
// shared") — and total_files every output.
func (s *Server) handleConversationShareWithTeam(w http.ResponseWriter, r *http.Request, convID, user string) {
	var body struct {
		Visible       bool      `json:"visible"`
		UnsharedPaths *[]string `json:"unshared_paths"`
		ListedPaths   *[]string `json:"listed_paths"`
	}
	// A malformed body must not fall through to visible=false and silently
	// UN-share the chat the caller was trying to share.
	if !decodeOptionalJSONBody(w, r, &body) {
		return
	}
	conv, ok := s.conversationOr404(w, r, user, convID, false, "not found")
	if !ok {
		return
	}
	if body.Visible && body.UnsharedPaths != nil {
		var listed []string
		if body.ListedPaths != nil {
			listed = *body.ListedPaths
		} else {
			current, _, err := s.ownerOutputs(r.Context(), convID)
			if err != nil {
				writeInternalError(w, r, err)
				return
			}
			for _, o := range current {
				listed = append(listed, o.Path)
			}
		}
		if err := s.store.ApplyOutputChecklist(r.Context(), user, convID, listed, *body.UnsharedPaths); err != nil {
			switch {
			case errors.Is(err, store.ErrInvalidOutputPath):
				http.Error(w, "invalid unshared_paths", http.StatusBadRequest)
			case errors.Is(err, store.ErrTooManyExclusions):
				http.Error(w, err.Error(), http.StatusConflict)
			case errors.Is(err, store.ErrConversationNotFound):
				http.Error(w, "not found", http.StatusNotFound)
			default:
				writeInternalError(w, r, err)
			}
			return
		}
	}
	// A share counts its outputs first and fails closed (nothing shared) if
	// it cannot. An UNSHARE revokes first: the counts are only the toast's
	// "N files stopped being shared", and a slow or failing workspace read
	// must never be the reason a chat stays shared. Exclusions do not change
	// on unshare, so counting afterwards counts the same files.
	var outs []outputFile
	if body.Visible {
		var err error
		if outs, _, err = s.ownerOutputs(r.Context(), convID); err != nil {
			writeInternalError(w, r, err)
			return
		}
	}
	allowUnfiled := s.cfg != nil && s.cfg.LiveTeamChatsSharedByDefault()
	stored, err := s.store.SetConversationTeamVisibleWithOptions(r.Context(), user, convID, body.Visible, allowUnfiled)
	if err != nil {
		// A chat with no team, no team-shared project to appear in, or that
		// is archived cannot be shared — 409 with the store's sentence, which
		// names which it is. This is a refusal of the request, not a server
		// fault.
		if errors.Is(err, store.ErrNoTeamToShareWith) || errors.Is(err, store.ErrNoTeamShareHome) ||
			errors.Is(err, store.ErrArchivedNotShareable) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		// No conversation with this id belongs to the caller → 404, matching
		// the share path.
		if errors.Is(err, store.ErrConversationNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		writeInternalError(w, r, err)
		return
	}
	if body.Visible {
		// Sharing can take access away too: an unfiled Multiplayer chat shared
		// with the owner's team stops admitting participants from other
		// teams. Sharing keeps Multiplayer, so only they lose access: the
		// chat is reconciled against its stored roster, not treated as
		// unshared.
		s.reconcileMultiplayerAccess(r.Context(), convID)
	} else {
		s.enforceMultiplayerRevocation(r.Context(), convID, &store.Conversation{UserEmail: user}, nil)
		countCtx, cancel := context.WithTimeout(r.Context(), unshareCountTimeout)
		var cerr error
		outs, _, cerr = s.ownerOutputs(countCtx, convID)
		cancel()
		if cerr != nil {
			logging.From(r.Context()).Error("share-with-team: count after unsharing failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(cerr.Error()))
			outs = nil // the chat IS unshared; only the count is unknown
		}
	}
	sharedFiles := countShared(outs)
	if stored {
		// Retires this person's getting-started card in the project. Display
		// state: a failure is logged, never a failed share.
		if err := s.store.MarkProjectSharedChat(r.Context(), convID, user); err != nil {
			logging.From(r.Context()).Error("share-with-team: record has_shared_chat failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		}
	} else if !conv.TeamVisible {
		// Unsharing a chat that was not shared stops nothing.
		sharedFiles = 0
	}
	// The STORED state, never the requested one: a client that is told
	// team_visible:true must be able to believe it.
	writeJSON(w, r, map[string]any{
		"team_visible": stored,
		"shared_files": sharedFiles,
		"total_files":  len(outs),
	})
}

// autoShareNewConversationIfConfigured marks a newly created non-lockdown
// conversation as Multiplayer (and team-visible when on a team) when the
// instance has FLEET_TEAM_CHATS_SHARED_BY_DEFAULT /
// team_chats_shared_by_default enabled and the user belongs to a team. It is
// best-effort: a conversation created inside a personal project or by a
// teamless user stays private without failing creation. Chat creation is its
// only caller; a branch is not a new chat here and starts private
// (handleConversationBranch).
func (s *Server) autoShareNewConversationIfConfigured(ctx context.Context, user string, conv *store.Conversation) {
	if conv == nil || conv.Lockdown || s.cfg == nil || !s.cfg.LiveTeamChatsSharedByDefault() {
		return
	}
	u, err := s.store.GetUser(ctx, user)
	if err != nil || u == nil || strings.TrimSpace(u.TeamID) == "" {
		return
	}
	if conv.ProjectID != "" {
		stored, err := s.store.SetConversationTeamVisibleWithOptions(ctx, user, conv.ID, true, true)
		if err != nil {
			if !errors.Is(err, store.ErrNoTeamToShareWith) && !errors.Is(err, store.ErrNoTeamShareHome) && !errors.Is(err, store.ErrArchivedNotShareable) {
				logging.From(ctx).Error("auto-share: share conversation failed", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
			}
			return
		}
		if stored {
			conv.TeamVisible = true
			if err := s.store.MarkProjectSharedChat(ctx, conv.ID, user); err != nil {
				logging.From(ctx).Error("auto-share: record has_shared_chat failed", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
			}
		}
	}
	updated, err := s.store.SetConversationMultiplayer(ctx, user, conv.ID, true, nil, nil)
	if err != nil {
		if !errors.Is(err, store.ErrArchivedNotShareable) && !errors.Is(err, store.ErrConversationNotFound) {
			logging.From(ctx).Error("auto-multiplayer: enable multiplayer failed", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
		}
		return
	}
	if updated != nil {
		conv.Multiplayer = updated.Multiplayer
		conv.TeamVisible = updated.TeamVisible
	}
}

// getOwnedOrMultiplayerConversation resolves a conversation the caller either
// owns or is permitted to participate in via Multiplayer mode (migration 092).
func (s *Server) getOwnedOrMultiplayerConversation(ctx context.Context, user, convID string) (*store.Conversation, error) {
	conv, err := s.store.Get(ctx, user, convID)
	if err != nil || conv != nil {
		return conv, err
	}
	return s.store.GetMultiplayerConversation(ctx, user, convID)
}

// conversationOr404 loads the conversation id for a handler, writing the
// error response itself: a store failure is a 500 carrying the error (the
// server's problem, not a missing row — a Postgres blip must not read as
// "this conversation is gone"), and an unknown or foreign id is a 404 with
// notFound as its body. allowMultiplayer widens the read from the caller's
// own conversations to those they participate in via Multiplayer mode
// (getOwnedOrMultiplayerConversation). ok is false once a response has been
// written.
func (s *Server) conversationOr404(w http.ResponseWriter, r *http.Request, user, id string, allowMultiplayer bool, notFound string) (conv *store.Conversation, ok bool) {
	var err error
	if allowMultiplayer {
		conv, err = s.getOwnedOrMultiplayerConversation(r.Context(), user, id)
	} else {
		conv, err = s.store.Get(r.Context(), user, id)
	}
	if err != nil {
		writeInternalError(w, r, err)
		return nil, false
	}
	if conv == nil {
		http.Error(w, notFound, http.StatusNotFound)
		return nil, false
	}
	return conv, true
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// handleConversationMultiplayerGet serves GET /conversations/{id}/multiplayer:
// returns the conversation's multiplayer state, explicit participant/exclusion
// lists, and resolved active roster. Accessible to the owner and to active
// multiplayer participants.
func (s *Server) handleConversationMultiplayerGet(w http.ResponseWriter, r *http.Request, convID, user string) {
	conv, ok := s.conversationOr404(w, r, user, convID, true, "not found")
	if !ok {
		return
	}
	roster, err := s.store.ListMultiplayerRoster(r.Context(), user, convID)
	if err != nil && !errors.Is(err, store.ErrConversationNotFound) {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{
		"multiplayer":  conv.Multiplayer,
		"team_visible": conv.TeamVisible,
		"owner_email":  conv.UserEmail,
		"is_owner":     pgtext.SameEmail(conv.UserEmail, user),
		"participants": nonNilStrings(conv.MultiplayerParticipants),
		"excluded":     nonNilStrings(conv.MultiplayerExcluded),
		"roster":       nonNilStrings(roster),
	})
}

// handleConversationMultiplayerSet serves POST /conversations/{id}/multiplayer:
// toggles Multiplayer mode (owner-only) and/or adds/removes specific people
// from the multiplayer chat.
func (s *Server) handleConversationMultiplayerSet(w http.ResponseWriter, r *http.Request, convID, user string) {
	var body struct {
		Multiplayer  *bool     `json:"multiplayer"`
		Participants *[]string `json:"participants"`
		Excluded     *[]string `json:"excluded"`
		Add          []string  `json:"add"`
		Remove       []string  `json:"remove"`
	}
	if !decodeOptionalJSONBody(w, r, &body) {
		return
	}
	conv, ok := s.conversationOr404(w, r, user, convID, true, "not found")
	if !ok {
		return
	}
	isOwner := pgtext.SameEmail(conv.UserEmail, user)
	if !isOwner {
		http.Error(w, "only the conversation owner can change multiplayer settings", http.StatusForbidden)
		return
	}
	var partArg, exclArg []string
	if body.Participants != nil {
		partArg = *body.Participants
	}
	if body.Excluded != nil {
		exclArg = *body.Excluded
	}
	// Every list this request writes is checked before the first write, so
	// a refused entry can never leave the first change committed and the
	// second refused (a remove list is not checked: its entries are normalised
	// and then matched exactly against the stored ones).
	if err := store.ValidateAccessEmails(partArg, exclArg, body.Add); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var priorRoster []string
	if conv.Multiplayer {
		priorRoster, _ = s.store.ListMultiplayerRoster(r.Context(), user, convID)
	}
	updated := conv
	// committed records that a write landed; revocation is enforced for it
	// even when a later write of the same request fails.
	committed := false
	enforce := func(state *store.Conversation) ([]string, error) {
		roster, rerr := s.store.ListMultiplayerRoster(r.Context(), user, convID)
		reconcileSeeds := append([]string{}, priorRoster...)
		reconcileSeeds = append(reconcileSeeds, roster...)
		reconcileSeeds = append(reconcileSeeds, conv.MultiplayerParticipants...)
		reconcileSeeds = append(reconcileSeeds, body.Remove...)
		s.enforceMultiplayerRevocation(r.Context(), convID, state, reconcileSeeds)
		return roster, rerr
	}
	fail := func(err error) {
		if committed && updated != nil {
			_, _ = enforce(updated)
		}
		switch {
		case store.IsInputError(err):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, store.ErrArchivedNotShareable):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, store.ErrConversationNotFound):
			http.Error(w, "not found", http.StatusNotFound)
		default:
			writeInternalError(w, r, err)
		}
	}
	if body.Multiplayer != nil || body.Participants != nil || body.Excluded != nil {
		targetMultiplayer := conv.Multiplayer
		if body.Multiplayer != nil {
			targetMultiplayer = *body.Multiplayer
		}
		next, err := s.store.SetConversationMultiplayer(r.Context(), user, convID, targetMultiplayer, partArg, exclArg)
		if err != nil {
			fail(err)
			return
		}
		updated, committed = next, true
	}
	if len(body.Add) > 0 || len(body.Remove) > 0 {
		next, err := s.store.UpdateConversationMultiplayerAccess(r.Context(), user, convID, body.Add, body.Remove)
		if err != nil {
			fail(err)
			return
		}
		updated, committed = next, true
	}
	if updated == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if updated.TeamVisible && updated.ProjectID != "" {
		if err := s.store.MarkProjectSharedChat(r.Context(), convID, conv.UserEmail); err != nil {
			logging.From(r.Context()).Error("multiplayer: record has_shared_chat failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		}
	}
	roster, err := enforce(updated)
	if err != nil {
		if errors.Is(err, store.ErrConversationNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{
		"multiplayer":  updated.Multiplayer,
		"team_visible": updated.TeamVisible,
		"owner_email":  updated.UserEmail,
		"is_owner":     isOwner,
		"participants": nonNilStrings(updated.MultiplayerParticipants),
		"excluded":     nonNilStrings(updated.MultiplayerExcluded),
		"roster":       nonNilStrings(roster),
	})
}

// enforceMultiplayerRevocation cancels any active turn or queued inputs in
// convID belonging to a user who is no longer authorized to participate, and
// detaches live SSE subscribers whose multiplayer access was revoked.
func (s *Server) enforceMultiplayerRevocation(ctx context.Context, convID string, conv *store.Conversation, roster []string) {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ownerEmail, ownerKey, allowed, revokedCandidates := s.buildMultiplayerAllowedSet(qctx, convID, conv, roster)
	s.inflightMu.Lock()
	if s.multiplayerEpochs == nil {
		s.multiplayerEpochs = make(map[string]uint64)
	}
	s.multiplayerEpochs[convID]++
	entry, ok := s.inflight[convID]
	s.inflightMu.Unlock()
	for _, sender := range s.executingApprovals.cancelUnauthorized(convID, ownerEmail, allowed, &s.approvalStops) {
		revokedCandidates[sender] = true
	}
	if ok {
		if entry.buf != nil {
			entry.buf.detachUnauthorizedViewers(ownerEmail, allowed)
		}
		if entry.IsRunning() && entry.steer != nil {
			sender := pgtext.EmailKey(entry.steer.user)
			if sender != "" && !allowed[sender] {
				revokedCandidates[sender] = true
				_ = s.cancelInflightTurn(convID, entry.turnID)
			}
		}
	}
	if s.store != nil {
		s.revokeMultiplayerStoreItems(qctx, convID, ownerKey, allowed, revokedCandidates)
	}
	// Chat-wide decisions: reconciled against the stored state, and those
	// of the people this found without access forgotten whatever it reads.
	s.revokeChatWideDecisions(ctx, chatAccessChange{
		Chats: []string{convID},
		Lost:  map[string][]string{convID: lostAccess(revokedCandidates, allowed)},
	})
}

func (s *Server) buildMultiplayerAllowedSet(qctx context.Context, convID string, conv *store.Conversation, roster []string) (ownerEmail, ownerKey string, allowed, revokedCandidates map[string]bool) {
	multiplayer := false
	if conv != nil {
		ownerEmail = conv.UserEmail
		multiplayer = conv.Multiplayer
	}
	ownerKey = pgtext.EmailKey(ownerEmail)
	allowed = map[string]bool{}
	revokedCandidates = map[string]bool{}
	if ownerKey != "" {
		allowed[ownerKey] = true
	}
	if !multiplayer {
		for _, r := range roster {
			if e := pgtext.EmailKey(r); e != "" && e != ownerKey {
				revokedCandidates[e] = true
			}
		}
		if conv != nil {
			for _, p := range conv.MultiplayerParticipants {
				if e := pgtext.EmailKey(p); e != "" && e != ownerKey {
					revokedCandidates[e] = true
				}
			}
			for _, ex := range conv.MultiplayerExcluded {
				if e := pgtext.EmailKey(ex); e != "" && e != ownerKey {
					revokedCandidates[e] = true
				}
			}
		}
		return ownerEmail, ownerKey, allowed, revokedCandidates
	}
	for _, r := range roster {
		e := pgtext.EmailKey(r)
		if e == "" {
			continue
		}
		if e == ownerKey {
			allowed[e] = true
			continue
		}
		if s.store == nil {
			allowed[e] = true
			continue
		}
		if mc, merr := s.store.GetMultiplayerConversation(qctx, e, convID); merr == nil && mc != nil {
			allowed[e] = true
		} else {
			revokedCandidates[e] = true
		}
	}
	if conv != nil {
		for _, ex := range conv.MultiplayerExcluded {
			if e := pgtext.EmailKey(ex); e != "" && e != ownerKey {
				delete(allowed, e)
				revokedCandidates[e] = true
			}
		}
	}
	return ownerEmail, ownerKey, allowed, revokedCandidates
}

func (s *Server) revokeMultiplayerStoreItems(qctx context.Context, convID, ownerKey string, allowed, revokedCandidates map[string]bool) {
	if items, err := s.store.ListQueuedInputs(qctx, "", convID); err == nil {
		for _, item := range items {
			if item.State != store.InputStateQueued {
				continue
			}
			sender := pgtext.EmailKey(item.UserEmail)
			if sender != "" && !allowed[sender] {
				revokedCandidates[sender] = true
				_, _ = s.store.RemoveQueuedInput(qctx, item.UserEmail, convID, item.ID)
			}
		}
	}
	if approvals, err := s.store.ListPendingApprovals(qctx, "", convID); err == nil {
		for _, a := range approvals {
			sender := pgtext.EmailKey(a.UserEmail)
			if sender != "" && !allowed[sender] {
				revokedCandidates[sender] = true
				_, _ = s.store.ClaimApproval(qctx, a.UserEmail, a.ID, "rejected", "Multiplayer access to this conversation was revoked.")
			}
		}
	}
	if scheds, serr := s.store.ListChatSchedules(qctx, "", convID, false); serr == nil {
		for _, sc := range scheds {
			sender := pgtext.EmailKey(sc.UserEmail)
			if sender != "" && sender != ownerKey && !allowed[sender] {
				revokedCandidates[sender] = true
				_, _ = s.store.CancelChatSchedule(qctx, sc.UserEmail, convID, sc.ID)
			}
		}
	}
	for sender := range revokedCandidates {
		if sender == "" || sender == ownerKey || allowed[sender] {
			continue
		}
		if scheds, serr := s.store.ListChatSchedules(qctx, sender, convID, false); serr == nil {
			for _, sc := range scheds {
				_, _ = s.store.CancelChatSchedule(qctx, sender, convID, sc.ID)
			}
		}
	}
}

func (s *Server) activeMultiplayerAndPendingConvIDsBestEffort(ctx context.Context) []string {
	if s.store == nil {
		return nil
	}
	if lister, ok := s.store.(interface {
		ListActiveMultiplayerAndPendingConversationIDs(context.Context) ([]string, error)
	}); ok {
		ids, _ := lister.ListActiveMultiplayerAndPendingConversationIDs(ctx)
		return ids
	}
	return nil
}

func (s *Server) projectConvIDsBestEffort(ctx context.Context, projectID string) []string {
	if s.store == nil || projectID == "" {
		return nil
	}
	ids, _ := s.store.ListProjectConversationIDs(ctx, projectID)
	return ids
}

func (s *Server) reconcileAllMultiplayerAccess(ctx context.Context, extraConvIDs ...string) {
	seen := make(map[string]bool)
	var convIDs []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			convIDs = append(convIDs, id)
		}
	}
	for _, id := range extraConvIDs {
		add(id)
	}
	s.inflightMu.Lock()
	for id := range s.inflight {
		add(id)
	}
	s.inflightMu.Unlock()
	for _, id := range s.executingApprovals.convIDs() {
		add(id)
	}
	// A chat-wide decision outlives the turn and card that made it.
	for _, id := range s.sessionApprovals.ConvIDs() {
		add(id)
	}
	for _, id := range s.activeMultiplayerAndPendingConvIDsBestEffort(ctx) {
		add(id)
	}
	if len(convIDs) == 0 || s.store == nil {
		return
	}
	for _, convID := range convIDs {
		s.reconcileMultiplayerAccess(ctx, convID)
	}
}

// reconcileMultiplayerAccess takes from convID's running work, cards,
// queued inputs, schedules, streams and chat-wide decisions whatever belongs
// to someone its stored owner, Multiplayer state and roster no longer admit
// (enforceMultiplayerRevocation).
func (s *Server) reconcileMultiplayerAccess(ctx context.Context, convID string) {
	if s.store == nil {
		return
	}
	getter, _ := s.store.(interface {
		GetConversationOwnerAndMultiplayer(context.Context, string) (*store.Conversation, error)
	})
	// Only a chat the lookup finds gone (nil, nil) is treated as gone:
	// enforceMultiplayerRevocation then cancels everything in it. A failed
	// lookup (a database error, or the caller's request ended and took ctx
	// with it) leaves the chat as it is, or a failure would cancel every
	// patrol, approval, queued input and turn in someone else's chat.
	var conv *store.Conversation
	if getter != nil {
		var err error
		if conv, err = getter.GetConversationOwnerAndMultiplayer(ctx, convID); err != nil {
			logging.From(ctx).Warn("multiplayer reconcile: owner lookup failed; chat left as it is", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
			// Chat-wide decisions are still checked: forgetting one
			// costs only a card.
			s.revokeChatWideDecisions(ctx, chatAccessChange{Chats: []string{convID}})
			return
		}
	}
	var roster []string
	if conv != nil && conv.Multiplayer {
		var err error
		// Any error here, even "not found" (the chat went, or changed
		// owner, between the two lookups), leaves the chat as it is: a
		// chat that is gone is found gone by the owner lookup next time.
		if roster, err = s.store.ListMultiplayerRoster(ctx, conv.UserEmail, convID); err != nil {
			logging.From(ctx).Warn("multiplayer reconcile: roster lookup failed; chat left as it is", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
			// Chat-wide decisions are still checked: forgetting one
			// costs only a card.
			s.revokeChatWideDecisions(ctx, chatAccessChange{Chats: []string{convID}})
			return
		}
	}
	s.enforceMultiplayerRevocation(ctx, convID, conv, roster)
}

// unshareCountTimeout bounds the best-effort count an unshare reports after
// it has already revoked the chat.
const unshareCountTimeout = 10 * time.Second

// teamViewResponse is the team-view body: the transcript snapshot plus what a
// teammate needs to render the chat's files and their own branch of it.
type teamViewResponse struct {
	*store.TeamSharedConversation
	// ProjectID / ProjectName are the breadcrumb back to the project home.
	// The snapshot's own ProjectID stays json:"-" (it is read for Branch);
	// this is the deliberate, named exposure — the viewer reached the chat
	// through that project, so its id and name are already theirs to know.
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	// Files is every output: shared ones are live downloads through the
	// team-files route, the rest render as locked names. A withheld file's
	// size and date are zeroed — its NAME is already in the transcript, but
	// nothing else about it was shared.
	Files []outputFile `json:"files"`
	// FilesTruncated is true when the transcript references more distinct
	// files than discovery considers (maxOutputReferences): Files holds the
	// most recent ones only, and the older references render locked.
	FilesTruncated bool `json:"files_truncated"`
	// ViewerBranch is the caller's own most recent branch of this chat, or
	// null — "You branched this", and whether messages arrived since.
	ViewerBranch *store.ViewerBranch `json:"viewer_branch"`
}

// handleConversationTeamView serves GET /conversations/{id}/team-view — the
// read-only transcript of a chat a TEAMMATE shared with the team (ADR-0057).
//
// Same rendering as a public share link, different door: membership of the
// team plus the owner's per-chat opt-in, instead of a capability URL. The
// snapshot carries the owner's email (the viewer is told whose chat this is)
// and the project it lives in, so the viewer's one forward action — Branch —
// can file the fork back into the same project.
//
// Since ADR-0079 it also lists the chat's OUTPUTS with their share state;
// the bytes of a shared one are served by GET /conversations/{id}/team-files,
// which re-checks every gate. Uploads are never outputs and never listed.
//
// A chat the caller may not read is 404, indistinguishable from one that does
// not exist — team membership is never probeable from here.
//
// Conditional (the live view's poll): the ETag is a version from a light
// query under the SAME gate, run BEFORE the transcript is loaded. A matching
// If-None-Match is answered 304 with no body — the poll then costs no history
// load, no output discovery and no JSON. A caller who may not read the chat
// gets the same 404 whatever If-None-Match says. The ETag on a 200 is NOT
// that pre-read: it is the fingerprint of the values the body was actually
// built from (store.TeamViewState). A change that lands while the body is
// built — even one undone again before the next poll — therefore cannot pair
// a body with a tag of some other state: the next poll's cheap fingerprint
// matches the tag only if the current state is the one that body shows.
func (s *Server) handleConversationTeamView(w http.ResponseWriter, r *http.Request, convID, user string) {
	version, err := s.store.TeamViewVersion(r.Context(), user, convID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	if version == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	etag := `W/"tv-` + version + `"`
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if teamViewAfterVersion != nil {
		teamViewAfterVersion()
	}
	snap, err := s.store.GetTeamVisibleConversation(r.Context(), user, convID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	if snap == nil {
		// Unshared between the version read and this one.
		w.Header().Del("ETag")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	excluded, err := s.store.ListOutputExclusions(r.Context(), snap.ID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	files, filesTruncated, err := conversationOutputsCtx(r.Context(), snap.ID, snap.Messages, excluded)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	isOwner := pgtext.SameEmail(snap.OwnerEmail, user)
	if !isOwner {
		for i := range files {
			if !files[i].Shared {
				files[i].Size, files[i].ModifiedAt, files[i].Rev = 0, 0, ""
			}
		}
	}
	resp := teamViewResponse{TeamSharedConversation: snap, ProjectID: snap.ProjectID, Files: files, FilesTruncated: filesTruncated}
	if snap.ProjectID != "" {
		if p, perr := s.store.GetProject(r.Context(), snap.ProjectID); perr == nil && p != nil {
			resp.ProjectName = p.Name
		}
	}
	if !isOwner {
		branches, berr := s.store.ViewerBranches(r.Context(), user, []string{snap.ID})
		if berr != nil {
			writeInternalError(w, r, berr)
			return
		}
		if vb, ok := branches[snap.ID]; ok {
			resp.ViewerBranch = &vb
		}
	}
	served := store.TeamViewState{
		ConvID: convID, Caller: user,
		UpdatedAt: snap.UpdatedAt, Title: snap.Title, Owner: snap.OwnerEmail, Audience: snap.TeamID,
		ProjectID: snap.ProjectID, ProjectName: resp.ProjectName,
		ExclusionsHash: store.ExclusionSetHash(excluded),
	}
	for _, m := range snap.Messages {
		served.MsgCount++
		served.MsgMax = max(served.MsgMax, m.ID)
	}
	if resp.ViewerBranch != nil {
		served.BranchID, served.BranchAt, served.BranchChanged =
			resp.ViewerBranch.ConversationID, resp.ViewerBranch.BranchedAt, resp.ViewerBranch.ChangedSince
	}
	w.Header().Set("ETag", `W/"tv-`+served.Fingerprint()+`"`)
	writeJSON(w, r, resp)
}

// teamViewAfterVersion is a test seam: it runs between the team view's
// version read and the body it builds, where a concurrent change can land.
var teamViewAfterVersion func()

// etagMatches reports whether an If-None-Match header value matches etag,
// using the weak comparison RFC 9110 prescribes for If-None-Match: "*", or
// any listed tag whose opaque part equals etag's, W/ prefix ignored.
func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || strings.TrimPrefix(t, "W/") == want {
			return true
		}
	}
	return false
}

// handleSharedConversation serves the public read-only snapshot for a share
// token. Token-gated (shared secret) but identity-less; the token in the path
// is the authorization. Per-token rate-limited AFTER the token resolves;
// returns 404 for an unknown, revoked, or expired token (indistinguishable, so
// a probe can't tell which).
func (s *Server) handleSharedConversation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := strings.Trim(strings.TrimPrefix(r.URL.Path, "/shared/"), "/")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	// Resolve the token BEFORE consulting the rate limiter (#571): a bucket
	// keyed on an unvalidated, attacker-chosen string is a memory lever (every
	// distinct random token would persist a bucket for up to a day) and
	// throttles nothing, since each fresh token starts a fresh window. Token
	// entropy (256-bit) remains the confidentiality guarantee; the per-token
	// limit below throttles scraping of a link that actually exists.
	conv, err := s.store.GetConversationByShareToken(r.Context(), token, time.Now().Unix())
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if conv == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if ok, _ := s.shareRL.Allow(token); !ok {
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	writeJSON(w, r, conv)
}
