// Conversation branching (#454).
//
// An authenticated owner forks one of their conversations at a chosen message
// (POST /conversations/{id}/branch) into a NEW independent conversation that
// copies the parent's messages up to that point, then diverges. The branch is a
// normal conversation (it appears in the sidebar like any other) with lineage
// metadata recording where it came from; the parent is untouched.

package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// handleConversationBranch forks a conversation the caller can READ at
// branch_point_message_id into a new conversation they own. Body:
//
//	{ "branch_point_message_id": <messages.id>, "title": "optional name" }
//
// Returns 201 with the new conversation. 404 if the parent isn't readable/known,
// 400 for a missing/invalid branch point.
//
// Readable is the caller's own conversation, or a teammate's chat its owner
// shared with the team (ADR-0057) — branching is how a member builds on a
// colleague's thread, and it needs no write access to the original: the fork is
// a copy the brancher owns outright.
func (s *Server) handleConversationBranch(w http.ResponseWriter, r *http.Request, parentConvID, user string) {
	// Confirm the parent exists and is readable before forking (Get is
	// user-scoped, so a foreign/unknown id yields nil). Also gives us the
	// parent title for the default branch name.
	parentTitle := ""
	// shared is set when the parent is a TEAMMATE's chat: the branch then
	// carries the parent's shared outputs as the brancher's own copies.
	var shared *store.TeamSharedConversation
	parent, err := s.store.Get(r.Context(), user, parentConvID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	switch {
	case parent != nil:
		parentTitle = parent.Title
	default:
		var serr error
		// The gate and the row only: BranchConversation copies the messages
		// with its own narrowed read, and the file half reads just what
		// discovery needs — neither wants the whole transcript loaded here.
		shared, serr = s.store.GetTeamVisibleConversationMeta(r.Context(), user, parentConvID)
		if serr != nil {
			writeInternalError(w, r, serr)
			return
		}
		if shared == nil {
			mp, merr := s.store.GetMultiplayerConversation(r.Context(), user, parentConvID)
			if merr != nil {
				writeInternalError(w, r, merr)
				return
			}
			if mp == nil {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			shared = &store.TeamSharedConversation{
				ID:         mp.ID,
				OwnerEmail: mp.UserEmail,
				Title:      mp.Title,
				Persona:    mp.Persona,
				Model:      mp.Model,
				ProjectID:  mp.ProjectID,
				Lockdown:   mp.Lockdown,
				UpdatedAt:  mp.UpdatedAt,
			}
		}
		parentTitle = shared.Title
	}

	var body struct {
		BranchPointMessageID int64  `json:"branch_point_message_id"`
		Title                string `json:"title"`
	}
	// Refuse a malformed body outright rather than letting it decode to the
	// zero value and surface as the misleading "must be a positive message id".
	if !decodeOptionalJSONBody(w, r, &body) {
		return
	}
	if body.BranchPointMessageID <= 0 {
		http.Error(w, "branch_point_message_id must be a positive message id", http.StatusBadRequest)
		return
	}

	title := strings.TrimSpace(body.Title)
	if title == "" {
		// A branch copies history, so the auto-titler (which only fires on an
		// empty first turn) won't rename it — give it a sensible default derived
		// from the parent.
		if base := strings.TrimSpace(parentTitle); base != "" {
			title = base + " (branch)"
		} else {
			title = "Branch"
		}
	}

	branch, err := s.store.BranchConversation(r.Context(), user, parentConvID, body.BranchPointMessageID, title)
	if err != nil {
		switch {
		case writeAccountGone(w, err):
		case errors.Is(err, store.ErrBranchPointNotFound):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "not found", http.StatusNotFound)
		default:
			writeInternalError(w, r, err)
		}
		return
	}
	if shared != nil {
		// The "seen" high-water mark is the branch point the copy actually
		// used, not the source's newest message: the copy took exactly the
		// source messages with id <= the branch point, so every source
		// message above it — one sent before this POST but after the
		// teammate's last poll as much as one that lands mid-copy — is
		// genuinely not in the branch and must report "added messages since
		// you branched". (BranchConversation has verified the point is a
		// message of this source, so it is a real source id.)
		branch.BranchOrigin = s.carrySharedFilesIntoBranch(r.Context(), shared, branch, body.BranchPointMessageID)
	}
	// No autoShareNewConversationIfConfigured here: a branch starts as "Only
	// you" whatever its source was and whatever team_chats_shared_by_default
	// says. The per-instance default is for NEW chats (docs/MULTIPLAYER-CHAT.md);
	// a branch is a copy of a conversation whose sharing someone already
	// chose, and it stays private until its owner shares it (ADR-0057 §5) —
	// the branch of an "Only you" chat must not come out as a Multiplayer chat
	// the team can open, nor a teammate's branch filed into a team project.
	// The branch copies its parent's own lockdown flag; under
	// FLEET_LOCKDOWN_ONLY it is a Lockdown chat whatever that flag says, and
	// the response describes it so, as every other response that describes
	// a chat does (presentConversations).
	branch.Lockdown = s.lockdownApplies(branch.Lockdown)
	writeJSONStatus(w, r, http.StatusCreated, branch)
}

// carrySharedFilesIntoBranch is the file half of a teammate's branch
// (ADR-0079): every output the owner has SHARED at this moment is copied into
// the new branch's workspace at the same relative path — so the links in the
// copied transcript resolve against the brancher's own workspace — and the
// origin is recorded so the branch can say where it came from and the agent
// in it can be told which files it actually has.
//
// The copies are the brancher's from the first byte: later unshares, edits or
// deletions by the owner never reach them. Outputs the owner unchecked are
// recorded as withheld; their names stay in the transcript, as locked names.
// The owner's OWN branch is untouched by this — it already reads their
// workspace through their own history and needs no copy.
//
// Every OTHER workspace reference in the transcript the branch does not have
// a copy of — an upload (never copied, never shared), a presented file that
// is missing on disk, one past the copy budget — is recorded as withheld too,
// so the branch renders it as a locked name rather than a live link that
// 404s against the brancher's workspace.
//
// sourceHighWater is the branch point the copy used (every source message
// above it is not in the branch); it is recorded verbatim, never re-read from
// the source.
//
// Best-effort past the branch itself: the conversation already exists, so a
// failure here is logged and the branch is returned without (some of) its
// files rather than turned into an error the user cannot act on.
func (s *Server) carrySharedFilesIntoBranch(ctx context.Context, src *store.TeamSharedConversation, branch *store.Conversation, sourceHighWater int64) *store.BranchOrigin {
	origin := store.BranchOrigin{
		SourceConversationID: src.ID,
		SourceOwnerEmail:     src.OwnerEmail,
		SourceTitle:          src.Title,
		BranchedAt:           branch.CreatedAt,
		CopiedFiles:          []store.BranchFile{},
		WithheldFiles:        []string{},
		SourceMaxMessageID:   sourceHighWater,
	}
	// The branch is already committed, so everything below runs on a context
	// detached from the request's cancellation, bounded on its own: a client
	// that gave up (or a proxy that timed out) mid-copy must not turn into a
	// branch whose files silently "did not come" — or one with copied files
	// but no origin (no banner, no locked names, links that 404).
	copyCtx, cancelCopy := context.WithTimeout(context.WithoutCancel(ctx), branchCopyTimeout)
	defer cancelCopy()
	// Only what the branch actually copied: the source messages up to and
	// including the branch point. A reply after it is not in the branch, so
	// its files are neither copied nor named as withheld.
	history, err := s.discoveryHistory(copyCtx, src.ID, sourceHighWater)
	// discoveryFailed fails the origin CLOSED: with no history (or no
	// outputs/exclusions) nothing was copied and no reference could be named
	// as withheld, so an empty withheld list would read as "every reference
	// is live". Marking it truncated makes the web lock every reference that
	// is neither a copied file nor in the branch's own workspace.
	var outsTruncated, discoveryFailed bool
	if err != nil {
		discoveryFailed = true
		logging.From(ctx).Error("branch files: history failed", "src_id", safe.LogSafe(src.ID), "err", safe.LogSafe(err.Error()))
	} else {
		var outs []outputFile
		outs, outsTruncated, err = s.outputsFromHistory(copyCtx, src.ID, history)
		if err != nil {
			discoveryFailed = true
			logging.From(ctx).Error("branch files: outputs failed", "src_id", safe.LogSafe(src.ID), "err", safe.LogSafe(err.Error()))
		} else {
			// Re-checked before every file: the copy can take a while, and
			// an owner who stops sharing (or archives) mid-copy has closed
			// the door for the files not yet copied, while one who unticks
			// a single file has closed it for that file. A failed re-check
			// fails closed.
			gate := func(p string) branchCopyDecision {
				ok, gerr := s.store.CanTeamRead(copyCtx, branch.UserEmail, src.ID)
				if gerr == nil && !ok {
					mp, merr := s.store.GetMultiplayerConversation(copyCtx, branch.UserEmail, src.ID)
					if merr != nil {
						gerr = merr
					} else if mp != nil {
						ok = true
					}
				}
				if gerr != nil {
					logging.From(ctx).Warn("branch files: re-check failed", "src_id", safe.LogSafe(src.ID), "err", safe.LogSafe(gerr.Error()))
				}
				if gerr != nil || !ok {
					return branchCopyClosed
				}
				excluded, gerr := s.store.ListOutputExclusions(copyCtx, src.ID)
				if gerr != nil {
					logging.From(ctx).Warn("branch files: re-check exclusions failed", "src_id", safe.LogSafe(src.ID), "err", safe.LogSafe(gerr.Error()))
					return branchCopyClosed
				}
				if excluded[p] {
					return branchCopySkip
				}
				return branchCopyFile
			}
			origin.CopiedFiles, origin.WithheldFiles = copySharedOutputsIntoBranch(copyCtx, src.ID, branch.ID, outs, gate)
		}
	}
	var refsTruncated bool
	origin.WithheldFiles, refsTruncated = withholdUncopiedReferences(history, origin.CopiedFiles, origin.WithheldFiles)
	origin.WithheldTruncated = discoveryFailed || outsTruncated || refsTruncated
	// The origin write gets its own budget: a copy that used all of
	// branchCopyTimeout must still be able to record what it did.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), branchOriginRecordTimeout)
	defer cancel()
	if err := s.store.RecordBranchOrigin(recordCtx, branch.ID, origin); err != nil {
		logging.From(ctx).Error("branch files: record origin failed", "branch_id", safe.LogSafe(branch.ID), "err", safe.LogSafe(err.Error()))
	}
	// Both computed per read, exactly as GetBranchOrigin does, so the POST
	// answer and every later read of the branch agree: whether the brancher
	// can still team-view the source (the banner's read-only link back), and
	// whether the link opens it live instead. The brancher reached the source
	// through one door or the other, not necessarily the team one — an
	// invited Multiplayer participant from another team cannot team-view it.
	// A failed read answers false: the link then narrows (live → read-only →
	// none), never widens.
	if ok, err := s.store.CanTeamRead(recordCtx, branch.UserEmail, src.ID); err == nil {
		origin.SourceStillShared = ok
	}
	if mp, err := s.store.GetMultiplayerConversation(recordCtx, branch.UserEmail, src.ID); err == nil {
		origin.SourceMultiplayer = mp != nil
	}
	return &origin
}

// branchOriginRecordTimeout bounds the detached origin write above.
const branchOriginRecordTimeout = 10 * time.Second

// branchCopyTimeout bounds the detached discovery + file copy above. Past it
// the remaining files are withheld (named in the branch, not copied) — the
// copy observes it between chunks and abandons a read stuck on a stalled
// filesystem (copyOneOutput) — and a discovery it cut short records the
// origin as truncated (fail closed).
var branchCopyTimeout = 2 * time.Minute // a var so tests can shrink it

// withholdUncopiedReferences appends to withheld every workspace path the
// transcript's assistant replies link or embed that was neither copied nor
// already withheld — uploads, presented files missing on disk, anything a
// failed listing never reached. Paths are in resolveWorkspaceRelPath's
// decoded, "/"-joined form, the same form the web's workspacePathFromHref
// produces, so the branch's WithheldFilesContext matches them.
//
// Bounded like discovery itself: only the maxOutputReferences most recent
// distinct references are considered, so the list persisted in
// conversation_branch_origins stays bounded however long the transcript is.
// truncated reports that older references were not considered; the branch
// records it (BranchOrigin.WithheldTruncated) and the web then treats a
// reference in neither list as withheld unless the branch's own workspace has
// the file.
func withholdUncopiedReferences(history []agent.HistoryEntry, copied []store.BranchFile, withheld []string) (_ []string, truncated bool) {
	have := make(map[string]bool, len(copied)+len(withheld))
	for _, c := range copied {
		have[c.Path] = true
	}
	for _, p := range withheld {
		have[p] = true
	}
	refs, truncated := boundedPresentedPaths(history, true)
	for _, p := range refs {
		if !have[p] {
			have[p] = true
			withheld = append(withheld, p)
		}
	}
	return withheld, truncated
}
