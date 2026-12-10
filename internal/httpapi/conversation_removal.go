package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// An owner's delete stops the chat's work before its rows go (QA #2102):
// every path that deletes the caller's own chats (DELETE /conversations/{id},
// and the bulk DELETE /conversations by ids, all_matching or the bare
// "temporary chats" form) goes through deleteOwnConversations. Before, the
// delete removed the rows and left a turn running in the chat — a reply being
// written, or a patrol or timer run — so the turn called the model again and
// its writes then failed on the deleted rows (its journal, its partial
// history), or, with soft delete, landed in the deleted chat.
//
// The order is:
//
//  1. The caller checks the chats are its own (a first read), so a delete of
//     a chat that is not the caller's claims and stops nothing in it.
//  2. beginConversationRemoval waits out a transfer of any of the chats that
//     is under way, then claims them, in one inflightMu section: from here no
//     transfer of them begins (beginTransfer reads the claim under the same
//     lock), so the owner each chat has now is the one it keeps until the
//     delete ends. A claim alone refuses nothing else.
//  3. The set is read again (store.OwnedConversationIDs). A chat that changed
//     owner since the first read is dropped and its claim released: nothing
//     in it was refused or stopped, its new owner's reply, queue and
//     auto-submits included. The chat's own delete and the delete by ids then
//     fail whole, as the store delete would (404, 403); the filtered deletes
//     go on without it. confirm marks the rest as being deleted and notes the
//     ones with a turn that has not finished, in one inflightMu section: no
//     turn registers in them from here on (registerTurnChecked reads the mark
//     under the same lock). A message whose turn is being prepared waits for
//     the delete's outcome instead (registerTurnOnceDecided) and then
//     registers again: refused as the chat being gone if the delete
//     succeeded, started if it failed. A queued input (a follow-up, a patrol
//     run, an approval's continue) does not wait, since its drain may run in
//     a scheduler pass or a finished turn's tail: the drain holds off while
//     the chat is marked (maybeDrainQueue), and a row it had already claimed
//     goes back to the queue. A turn that registered before the mark is among
//     those noted, and so is one whose buffer is already sealed but which is
//     still writing its last rows (its journal backfill, its FinishTurn
//     update).
//  4. stopWork: each noted chat gets the owner's Stop (beginStopSweep, which
//     also holds off the queue drain its turn's end would trigger, then the
//     cancel of a turn still running); everything still queued in the chats
//     (a patrol or timer run waiting its turn among it) and their
//     auto-submits are cancelled in one statement
//     (store.CancelConversationsQueuedWork), and so is an input a drain has
//     claimed but not started, which the drain would otherwise put back. Then it waits, up to
//     conversationRemovalWait, for each noted turn to finish: a stopped turn
//     still commits its partial history, journal and spend, and those writes
//     must land before the rows are deleted, not fail against them.
//  5. The store deletes the chats.
//  6. end (deferred, so a panic cannot leave a chat unable to start a turn):
//     the deleted chats are remembered (removedSeq), so a submission admitted
//     before the delete — it read the chat while it still existed — is
//     refused when its turn would register, and one admitted after re-reads
//     the chat and finds it gone (revalidateMultiplayerTurnAccess). Then the
//     marks, the claims and the drain holds are released, and the chats'
//     drains are kicked again: a queued input held off by the delete runs if
//     the delete failed, and finds its row cancelled or its chat gone if it
//     succeeded.
//
// A patrol or timer that fires after the delete finds no chat to deliver to,
// and the scheduler cancels it (store.DeliverChatScheduleFire: "gone").
//
// An administrator's delete (admin_chats.go: a move to the recycle bin, or a
// permanent delete) goes through the same lifecycle, whoever owns the chat
// (beginAdminRemoval: steps 2 and 3 without the ownership re-read), so a
// message the owner or a participant sent while it ran starts no turn in the
// deleted chat (F-72). The permanent delete keeps the order above; the move
// to the bin moves the chat before step 4, so a failed move stops nothing:
// what waited for its outcome then starts.
//
// Not covered:
//   - As for the owner's Stop, an approved action already being carried out
//     (approval_execute.go) runs to its end; a turn it would start afterwards
//     finds the chat gone.
//   - A chat that is stopped but then not deleted keeps the stop: its reply,
//     its queued runs and its auto-submits are cancelled, and so is an input
//     accepted before the Stop whose launch waited for the delete's outcome
//     (the Stop's gate refuses it); a message with no input record starts.
//     That happens when the store delete
//     fails, when a chat in a filtered bulk delete was pinned (or otherwise
//     kept) between the read and the delete, and when a delete by ids answers
//     403 because one of the chats went in between (a concurrent delete).
//   - A webhook's turn carries no submission record (steer nil), so only the
//     mark refuses it; it registers right after the webhook made its chat.

// conversationRemovalWait bounds how long a delete waits for the turns it
// stopped to finish. Past it the chats are deleted anyway: the turns are
// cancelled, and only their last writes can still fail. A var so tests can
// shorten it.
//
// "Finished" is finishTurn's finishedAt, set once the turn's buffer is sealed
// (its persister drained, the FinishTurn update written): the chat's own last
// writes. The turn's tail also runs the server-wide maintenance pass
// (runPostTurnMaintenance) before that, at most once per
// FLEET_MAINTENANCE_MIN_INTERVAL (5 minutes by default) across all turns, and
// the wait includes it when it falls to this turn. There is no earlier signal
// that the buffer's writes are done.
var conversationRemovalWait = 10 * time.Second

// conversationDeleteTimeout bounds the whole delete once it has begun:
// waiting out a transfer, the ownership re-read, stopping the chats' work
// (the cancellation is one statement on this context), the wait for the
// stopped turns (which also ends with it), and the store delete.
const conversationDeleteTimeout = 2 * time.Minute

// conversationRemovalTransferWait bounds how long a delete waits for a
// transfer of one of its chats that is under way (a transfer holds its mark
// for at most transferWorkspaceWait plus its store write). Past it the delete
// is refused with errDeleteTransferring and nothing is stopped. A var so
// tests can shorten it.
var conversationRemovalTransferWait = 30 * time.Second

// errDeleteTransferring refuses a delete of a chat that has been changing
// owner for longer than conversationRemovalTransferWait (409).
var errDeleteTransferring = errors.New("this chat is changing owner; try again in a moment")

// writeDeleteError answers a failed owner's delete: 409 for
// errDeleteTransferring, anything else through fallback.
func writeDeleteError(w http.ResponseWriter, r *http.Request, err error, fallback func(http.ResponseWriter, *http.Request, error)) {
	if errors.Is(err, errDeleteTransferring) {
		http.Error(w, errDeleteTransferring.Error(), http.StatusConflict)
		return
	}
	fallback(w, r, err)
}

// removalMemory is how long this process remembers that it deleted a chat
// (removedSeq). A submission takes far less between reading the chat and
// registering its turn; past this the entry is dropped, so the memory is
// bounded by the deletes of the last hour.
const removalMemory = time.Hour

// removalRecord is one remembered delete, in the order they were made, so
// they can be forgotten in order (pruneRemovalsLocked).
type removalRecord struct {
	convID string
	seq    uint64
	at     time.Time
}

// deleteOwnConversations deletes ids, conversations user has checked are its
// own, through remove, which is handed the ones that still are once no
// transfer of them can begin and reports the ones it deleted; their work is
// stopped first (see the order above). notAllOwned, when not nil, makes the
// delete all or nothing: if any of ids is no longer user's by then, nothing
// is stopped or deleted and notAllOwned is returned. Once the delete has
// begun, it runs to its end even if the request goes away: an abandoned
// delete would leave the chats stopped but not deleted.
func (s *Server) deleteOwnConversations(ctx context.Context, user string, ids []string, notAllOwned error, remove func(ctx context.Context, owned []string) ([]string, error)) (deleted []string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), conversationDeleteTimeout)
	defer cancel()
	removal, err := s.beginConversationRemoval(ctx, ids)
	if err != nil {
		return nil, err
	}
	defer func() { removal.end(deleted) }()
	owned, err := s.store.OwnedConversationIDs(ctx, user, removal.ids)
	if err != nil {
		return nil, err
	}
	if notAllOwned != nil && len(owned) != len(removal.ids) {
		return nil, notAllOwned
	}
	removal.confirm(owned)
	removal.stopWork(ctx)
	return remove(ctx, removal.ids)
}

// beginAdminRemoval begins an administrator's delete of convID in the same
// lifecycle: a transfer of the chat under way is waited out (as
// beginConversationRemoval does), then the chat is claimed and marked as
// being deleted, whoever owns it, so no transfer begins and no turn registers
// in it from here on. The caller stops the chat's work (stopWork) where its
// delete's order puts that, and must call end once the delete is done,
// whether or not it succeeded.
func (s *Server) beginAdminRemoval(ctx context.Context, convID string) (*conversationRemoval, error) {
	removal, err := s.beginConversationRemoval(ctx, []string{convID})
	if err != nil {
		return nil, err
	}
	removal.confirm(removal.ids)
	return removal, nil
}

// conversationRemoval is a delete under way, from beginConversationRemoval to
// end.
type conversationRemoval struct {
	s *Server
	// ids is the set being deleted, each once: the chats claimed, and once
	// confirmed, the ones still the caller's.
	ids []string
	// confirmed is set once the chats are marked as being deleted (confirm).
	confirmed bool
	// unfinished names the chats whose turn had not finished when they were
	// marked: still running, or sealed and still writing its last rows.
	unfinished []string
	// swept names the chats whose Stop sweep began (stopWork); end releases
	// their drain hold.
	swept []string
}

// beginConversationRemoval claims ids, the caller's own conversations as it
// last read them, for a delete, so that no transfer of them begins. A transfer
// of one of them that is under way is waited out first, up to
// conversationRemovalTransferWait (errDeleteTransferring past it, with
// nothing claimed). The caller must call end once the delete is done, whether
// or not it succeeded.
func (s *Server) beginConversationRemoval(ctx context.Context, ids []string) (*conversationRemoval, error) {
	r := &conversationRemoval{s: s}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			r.ids = append(r.ids, id)
		}
	}
	deadline := time.NewTimer(conversationRemovalTransferWait)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for !r.claimUnlessTransferring() {
		select {
		case <-tick.C:
		case <-deadline.C:
			return nil, errDeleteTransferring
		case <-ctx.Done():
			return nil, errDeleteTransferring
		}
	}
	return r, nil
}

// claimUnlessTransferring claims r's chats, all in one inflightMu section,
// unless one of them is changing owner; it reports whether it claimed them.
func (r *conversationRemoval) claimUnlessTransferring() bool {
	s := r.s
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	for _, id := range r.ids {
		if s.transferring[id] {
			return false
		}
	}
	if s.removalClaims == nil {
		s.removalClaims = make(map[string]int)
	}
	for _, id := range r.ids {
		s.removalClaims[id]++
	}
	return true
}

// confirm narrows the delete to owned, the claimed chats still the caller's,
// releasing the others' claims, and marks the rest as being deleted, noting
// the ones with a turn that has not finished, all in one inflightMu section.
// A turn's buffer is sealed (IsRunning false) before its persister has
// drained and its FinishTurn update is written, so finishedAt, not
// IsRunning, says its writes are done (turnFinished).
func (r *conversationRemoval) confirm(owned []string) {
	keep := make(map[string]bool, len(owned))
	for _, id := range owned {
		keep[id] = true
	}
	s := r.s
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.removing == nil {
		s.removing = make(map[string]int)
	}
	ids := r.ids[:0:0]
	for _, id := range r.ids {
		if !keep[id] {
			releaseCountLocked(s.removalClaims, id)
			continue
		}
		ids = append(ids, id)
		s.removing[id]++
		if entry, ok := s.inflight[id]; ok && entry.finishedAt.IsZero() {
			r.unfinished = append(r.unfinished, id)
		}
	}
	r.ids, r.confirmed = ids, true
}

// releaseCountLocked takes one off m[convID], dropping the entry at zero. The
// caller holds inflightMu.
func releaseCountLocked(m map[string]int, convID string) {
	if m[convID] <= 1 {
		delete(m, convID)
	} else {
		m[convID]--
	}
}

// registerTurnOnceDecided is registerTurnGated for a launch (startTurn), once
// the server says it is taking turns: notTaking is its refusal (shutting down,
// or without the presence lock), and then nothing is registered.
//
// A delete of the chat under way, not decided yet, refuses the registration.
// An administrator's failed move to the recycle bin must lose nothing that was
// being launched (F-72), so neither kind of launch takes that refusal as
// final:
//
//   - A message (no queue row: its sender's request is waiting on it) waits
//     for the delete to end and registers again. A delete that succeeded then
//     refuses the turn as the chat being gone; one that failed refuses
//     nothing. Past conversationDeleteTimeout the refusal stands. The wait
//     can be long, so the server is asked again whether it is still taking
//     turns before the turn registers.
//   - A drained queue row does not wait: its drain runs in its caller's
//     goroutine, a scheduler pass or a finished turn's tail among them, which
//     must not stall behind the delete. It is reported not registered (ok and
//     swept false), as when a direct submission wins the race, so the drain
//     puts the row back in the queue; the delete's end kicks the drain again.
func (s *Server) registerTurnOnceDecided(convID string, cancel context.CancelFunc, steer *steerMailbox, gate *queuedLaunch, submissionID string) (buf *turnBuffer, turnID string, token uint64, ok, swept bool, notTaking error) {
	if err := s.notTakingTurns(); err != nil {
		return nil, "", 0, false, false, err
	}
	buf, turnID, token, ok, swept, deleting := s.registerTurnGated(convID, cancel, steer, gate, submissionID)
	if deleting && gate != nil && gate.rowID != "" {
		return nil, "", 0, false, false, nil
	}
	waitUntil := time.Now().Add(conversationDeleteTimeout)
	for deleting && s.awaitConversationRemoval(convID, waitUntil) {
		if err := s.notTakingTurns(); err != nil {
			return nil, "", 0, false, false, err
		}
		buf, turnID, token, ok, swept, deleting = s.registerTurnGated(convID, cancel, steer, gate, submissionID)
	}
	return buf, turnID, token, ok, swept, nil
}

// awaitConversationRemoval waits, until deadline, for the deletes of convID
// under way (their marks) to end, and reports whether they did: a launch that
// registerTurnChecked refused with deleting then registers again.
func (s *Server) awaitConversationRemoval(convID string, deadline time.Time) bool {
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if !s.removalMarked(convID) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		<-tick.C
	}
}

// removalMarked reports whether a delete of convID has marked it as being
// deleted (confirm) and not ended yet: no turn registers in it, and its queue
// drain holds off until end kicks it again.
func (s *Server) removalMarked(convID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removing[convID] > 0
}

// removalInProgress reports whether the owner or an administrator is
// deleting convID right now (it is claimed, and perhaps marked).
func (s *Server) removalInProgress(convID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removalClaims[convID] > 0
}

// stopWork stops the turns running in the chats, cancels what is queued in
// them, and waits for the noted turns to finish (step 4 above).
func (r *conversationRemoval) stopWork(ctx context.Context) {
	s := r.s
	type stoppedTurn struct {
		convID string
		token  uint64
	}
	stopped := make([]stoppedTurn, 0, len(r.unfinished))
	for _, id := range r.unfinished {
		_, entry, running := s.beginStopSweep(id)
		r.swept = append(r.swept, id)
		if running {
			entry.cancel()
		}
		// Waited for whether it was still running or already sealed: either
		// way its last writes may still be in flight. A turn gone from the
		// registry since (entry.token 0) counts as finished.
		stopped = append(stopped, stoppedTurn{id, entry.token})
	}
	s.cancelRemovedConversationsWork(ctx, r.ids)
	if len(stopped) == 0 {
		return
	}
	deadline := time.NewTimer(conversationRemovalWait)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for _, t := range stopped {
		for !s.turnFinished(t.convID, t.token) {
			select {
			case <-tick.C:
				continue
			case <-deadline.C:
			case <-ctx.Done():
			}
			logging.From(ctx).Warn("delete: a stopped turn has not finished; deleting its chat anyway", "conv_id", safe.LogSafe(t.convID))
			return
		}
	}
}

// cancelRemovedConversationsWork cancels everything queued in ids and their
// auto-submits, and tells the chats' open streams.
func (s *Server) cancelRemovedConversationsWork(ctx context.Context, ids []string) {
	if s.store == nil || len(ids) == 0 {
		return
	}
	changed, autoSubmits, err := s.store.CancelConversationsQueuedWork(ctx, ids)
	if err != nil {
		logging.From(ctx).Error("delete: cancel queued work failed", "chats", len(ids), "err", safe.LogSafe(err.Error()))
		return
	}
	for _, a := range autoSubmits {
		s.emitUIAutoSubmit(nil, a.ConversationID, a)
	}
	for _, id := range changed {
		s.emitQueueUpdate(ctx, "", id)
	}
}

// end finishes the delete: deleted names the conversations the store deleted
// (none when it failed). They are remembered before the marks and claims are
// released, in the same inflightMu section, so no submission admitted before
// the delete registers a turn in one of them afterwards. Then the drain holds
// end, and every marked chat's drain is kicked again (endStopSweep does it for
// the ones it swept): a queued input the mark held off, or put back, would
// otherwise wait for the chat's next submission.
func (r *conversationRemoval) end(deleted []string) {
	s := r.s
	now := time.Now()
	s.inflightMu.Lock()
	if len(deleted) > 0 {
		s.removalSeq++
		if s.removedSeq == nil {
			s.removedSeq = make(map[string]uint64)
		}
		for _, id := range deleted {
			s.removedSeq[id] = s.removalSeq
			s.removals = append(s.removals, removalRecord{convID: id, seq: s.removalSeq, at: now})
		}
	}
	s.pruneRemovalsLocked(now)
	for _, id := range r.ids {
		if r.confirmed {
			releaseCountLocked(s.removing, id)
		}
		releaseCountLocked(s.removalClaims, id)
	}
	s.inflightMu.Unlock()
	swept := make(map[string]bool, len(r.swept))
	for _, id := range r.swept {
		swept[id] = true
		s.endStopSweep(id)
	}
	if !r.confirmed {
		return
	}
	for _, id := range r.ids {
		if !swept[id] {
			s.rekickDrainAfter(id, 0)
		}
	}
}

// pruneRemovalsLocked forgets the deletes older than removalMemory. A chat
// deleted again since keeps its newer entry. The caller holds inflightMu.
func (s *Server) pruneRemovalsLocked(now time.Time) {
	n := 0
	for n < len(s.removals) && now.Sub(s.removals[n].at) > removalMemory {
		rec := s.removals[n]
		if s.removedSeq[rec.convID] == rec.seq {
			delete(s.removedSeq, rec.convID)
		}
		n++
	}
	if n == len(s.removals) {
		s.removals = nil
	} else {
		s.removals = s.removals[n:]
	}
}

// turnFinished reports whether the turn registered for convID under token
// has finished: finishTurn marks it only after the buffer's persister has
// drained, which the buffer's seal alone (IsRunning) does not wait for. A turn
// no longer in the registry, or replaced, has finished too.
func (s *Server) turnFinished(convID string, token uint64) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	cur, ok := s.inflight[convID]
	return !ok || cur.token != token || !cur.finishedAt.IsZero()
}

// removedForTurnLocked reports whether a turn must not register in convID
// because its owner or an administrator is deleting it, or because this
// process deleted it after the submission (steer) read the deletes it knew
// of (revalidateMultiplayerTurnAccess). The caller holds inflightMu.
func (s *Server) removedForTurnLocked(convID string, steer *steerMailbox) bool {
	if s.removing[convID] > 0 {
		return true
	}
	return steer != nil && s.removedSeq[convID] > steer.removalSeen
}

// removedForTurn is removedForTurnLocked, taking inflightMu.
func (s *Server) removedForTurn(convID string, steer *steerMailbox) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removedForTurnLocked(convID, steer)
}

// currentRemovalSeq returns how many deletes this process has made: a
// submission records it before it re-reads its chat (steer.removalSeen).
func (s *Server) currentRemovalSeq() uint64 {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removalSeq
}

// removedHere reports whether this process deleted convID within
// removalMemory: an owner's submission then re-reads the chat before its turn
// registers. An ID can come back (a create retried with the same
// client_request_id after a hard delete makes the chat again), so a remembered
// delete only means "look again", never "gone".
func (s *Server) removedHere(convID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removedSeq[convID] != 0
}

// dropTurnOfGoneChat ends a launch whose turn registerTurnGated refused
// because the chat is going away, and reports whether it did. When the
// sender's or the chat owner's account is being deleted, the input goes with
// the account (dropTurnOfClosedAccount). When the owner deleted the chat, or is
// deleting it, while a message's turn was being prepared, the sender is told
// the chat is gone; a drained queue row is left to the Stop's cancellation in
// startTurn, as the delete stopped the chat. Any other refusal is the caller's.
func (s *Server) dropTurnOfGoneChat(w http.ResponseWriter, user string, conv *store.Conversation, steer *steerMailbox, queued *queuedLaunch, directInputID string, releaseSlot func(), turnCancel context.CancelFunc) bool {
	if s.turnAccountClosed(user, conv.UserEmail) {
		turnCancel()
		s.dropTurnOfClosedAccount(w, conv.ID, queued, directInputID, releaseSlot)
		return true
	}
	if queued != nil || !s.removedForTurn(conv.ID, steer) {
		return false
	}
	turnCancel()
	if releaseSlot != nil {
		releaseSlot()
	}
	if directInputID != "" {
		s.settleDirectInput(directInputID, "")
	}
	if w != nil {
		http.Error(w, "conversation not found", http.StatusNotFound)
	}
	return true
}
