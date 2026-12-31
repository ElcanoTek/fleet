package httpapi

// Conversation-owned input queue + mid-turn steering (#785). A submission
// that arrives while a turn is running becomes a durable queue row BEFORE the
// API acknowledges it — never an implicit cancel of the active turn (explicit
// /cancel stays the only Stop). Queued rows drain as ordinary separate turns;
// steer rows are additionally offered to the running turn's PrepareStep
// boundary via the steerMailbox and fall back to a queued turn if the turn
// ends first. There is no long-lived per-conversation goroutine: the drain
// loop is carried by enqueue kicks and turn-completion tail calls, and the
// single-writer guarantee stays where it always was — registerTurn/inflightMu.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/truncate"
)

// steerMailbox is the one-slot handoff between the HTTP layer and the running
// turn's PrepareStep boundary. offer is non-blocking: the DB row stays
// 'queued' until the agentcore boundary Acknowledges (the durable
// queued->injected flip), so a missed or unconsumed offer automatically
// degrades to the durable fallback — the row drains as the next turn.
type steerMailbox struct {
	store    chatStore
	turnID   string
	buf      *turnBuffer
	user     string
	convID   string
	nonOwner bool
	mpEpoch  uint64
	// ownerEpoch is the conversation's ownership epoch when this owner's
	// submission was admitted (revalidateMultiplayerTurnAccess); ownerChecked
	// says it was read. A transfer in between refuses the registration.
	ownerChecked bool
	ownerEpoch   uint64
	// removalSeen is the count of deletes this process had made when the
	// submission's access was rechecked (revalidateMultiplayerTurnAccess),
	// read before the chat is re-read: a delete of the chat after it refuses
	// the registration (removedForTurnLocked).
	removalSeen uint64
	// owner is the conversation's owner when the submission was admitted:
	// the turn is refused while a deletion of the sender's or the owner's
	// account is under way (registerTurnGated, accountGate).
	owner string
	slot  chan agentcore.SteerMessage

	// mu guards stopping and serializes it with Acknowledge's durable flip:
	// while a Send now is stopping this turn (docs/INPUT-QUEUE.md, "Send now
	// interrupts"), no steer can be injected into it, so a row offered to it
	// stays queued and drains as the next turn. stopping counts the Send nows
	// holding the turn: each that gives up (the turn already took its row, or
	// its wait for a write ran out) releases its hold, and steering resumes
	// once none is left.
	mu       sync.Mutex
	stopping int

	// emailGrants: the turn may send on the chat's email grants
	// (chatRequest.mayUseEmailGrants).
	emailGrants atomic.Bool
}

func newSteerMailbox(st chatStore, user, convID, turnID string, buf *turnBuffer) *steerMailbox {
	return &steerMailbox{store: st, turnID: turnID, buf: buf, user: user, convID: convID,
		slot: make(chan agentcore.SteerMessage, 1)}
}

// offer hands a queued steer row to the running turn. A full slot (one
// pending steer at a time) silently leaves the row queued — the durable
// fallback runs it as the next turn.
//
// fromPerson is steerFromPerson: a turn offered anything else asks about every
// email from here on, taken or not, and so does the turn after a card that
// waits in the chat. When that cannot be written the row is not offered.
func (m *steerMailbox) offer(ctx context.Context, id, text, injected string, fromPerson bool) {
	if !fromPerson {
		m.emailGrants.Store(false)
		if err := m.store.EndGrantsOfWaitingCards(ctx, m.user, m.convID); err != nil {
			logging.From(ctx).Error("steer not offered: could not end the email grants of waiting cards", "conv_id", safe.LogSafe(m.convID), "err", err)
			return
		}
	}
	select {
	case m.slot <- agentcore.SteerMessage{ID: id, Text: text, Injected: injected}:
	default:
	}
}

// stopAccepting makes the turn take no more steers: a pending offer is
// dropped (its row stays queued) and every later Poll and Acknowledge refuses.
// It waits for an Acknowledge already flipping a row, so when it returns that
// row is either injected or still queued for good.
func (m *steerMailbox) stopAccepting() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopping++
	select {
	case <-m.slot:
	default:
	}
}

// resumeAccepting releases one stopAccepting hold: a Send now that left the
// turn running. Steering resumes once no Send now holds the turn.
func (m *steerMailbox) resumeAccepting() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping > 0 {
		m.stopping--
	}
}

// Poll implements agentcore.SteerSource.
func (m *steerMailbox) Poll() (agentcore.SteerMessage, bool) {
	m.mu.Lock()
	stopping := m.stopping > 0
	m.mu.Unlock()
	if stopping {
		return agentcore.SteerMessage{}, false
	}
	select {
	case msg := <-m.slot:
		return msg, true
	default:
		return agentcore.SteerMessage{}, false
	}
}

// Acknowledge implements agentcore.SteerSource: the durable queued->injected
// flip, on a fresh context (the turn ctx may be near its deadline). A lost
// race with remove/cancel refuses injection — the message is gone, not
// silently injected after the user deleted it.
func (m *steerMailbox) Acknowledge(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping > 0 {
		return fmt.Errorf("input %s was not injected: a Send now is stopping this turn", id)
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ok, err := m.store.MarkInputInjected(actx, id, m.turnID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("input %s is no longer queued", id)
	}
	m.emitQueueSnapshot()
	return nil
}

func (m *steerMailbox) emitQueueSnapshot() {
	if m.buf == nil {
		return
	}
	qctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	items, err := m.store.ListQueuedInputs(qctx, m.user, m.convID)
	if err != nil {
		return
	}
	m.buf.Emit("queue.updated", map[string]any{"items": queueItemsPayload(items), "user_email": m.user})
}

const multiplayerInputKeyPrefix = "mp-user:"

func effectiveMultiplayerInputID(user, rawID string) string {
	rawID = strings.TrimSpace(rawID)
	user = pgtext.EmailKey(user)
	if rawID == "" || user == "" {
		return rawID
	}
	return multiplayerInputKeyPrefix + user + ":" + rawID
}

func externalClientInputID(storedID string) string {
	if !strings.HasPrefix(storedID, multiplayerInputKeyPrefix) {
		return storedID
	}
	rest := strings.TrimPrefix(storedID, multiplayerInputKeyPrefix)
	if idx := strings.IndexByte(rest, ':'); idx >= 0 {
		return rest[idx+1:]
	}
	return storedID
}

// queueItemsPayload is the wire shape of one queue snapshot (full snapshot on
// every mutation — reattach needs no event sourcing).
func queueItemsPayload(items []store.InputQueueRow) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		preview := truncate.Clamp(it.Message, 160, "…")
		out = append(out, map[string]any{
			"id":              it.ID,
			"client_input_id": externalClientInputID(it.ClientInputID),
			// The submitting client's own identity for the row (#1592), so a
			// browser whose POST response was lost can confirm its input was
			// queued before reporting it sent.
			"submission_id":   it.SubmissionID,
			"mode":            it.Mode,
			"state":           it.State,
			"position":        it.Position,
			"message_preview": preview,
			"has_attachments": it.Attachments != "" && it.Attachments != "[]",
			"created_at":      it.CreatedAt,
			"turn_id":         it.TurnID,
			// When the sender's budget opens again, for a row it holds; 0
			// otherwise.
			"budget_held_until": it.BudgetHeldUntil,
		})
	}
	return out
}

// queueItemsPayloadForBuffer is queueItemsPayload with each row's user_email
// attached so sanitizeTurnEventForViewer can filter a conversation-wide
// queue.updated snapshot (emitted after Stop scope=all) down to the viewing
// user's own rows before stripping user_email on delivery.
func queueItemsPayloadForBuffer(items []store.InputQueueRow) []map[string]any {
	out := queueItemsPayload(items)
	for i, it := range items {
		if i < len(out) {
			out[i]["user_email"] = it.UserEmail
		}
	}
	return out
}

// emitQueueUpdate publishes the queue snapshot into the conversation's live
// buffer, when one is running (nil-safe otherwise — the GET endpoint is the
// authoritative snapshot for idle conversations).
func (s *Server) emitQueueUpdate(ctx context.Context, user, convID string) {
	s.notePublish("queue.updated")
	entry, ok := s.getInflight(convID)
	if !ok || entry.buf == nil {
		return
	}
	items, err := s.store.ListQueuedInputs(ctx, user, convID)
	if err != nil {
		return
	}
	entry.buf.Emit("queue.updated", map[string]any{"items": queueItemsPayloadForBuffer(items), "user_email": user})
}

// maxPendingInputs caps how many still-queued rows one conversation may hold.
// Each row later drains as a full governed turn, so the cap bounds unattended
// LLM spend the same way boot recovery's no-auto-drain rule does.
const maxPendingInputs = 20

// writeQueueAck writes the JSON acknowledgement for an accepted (202) or
// replayed (200) queue row.
//
// position is the row's ordering key, never a place in line: it is allocated
// over every row the conversation still retains (terminal rows included, for
// the retention window) and send-now takes MIN-1, so it says nothing a person
// can use ("queued (position 40)" with nothing ahead). The place in line is
// "ahead" — how many still-queued inputs will drain before this one, 0
// meaning next — counted against the stored row when the ack is written, so
// a replay reports where the input is now. For a steer input it is the place
// in the queue if the running turn does not take it first: a steer row is
// also offered to the running turn, which may inject it ahead of every row
// counted. It is sent only while the row is in line. The ack's row may be a
// moment stale (a drain may have claimed it since, or a Stop by key stamped
// it), so the store re-checks the row in the count's own statement and
// reports "not in line" for anything the drain will not run; that is an
// expected answer, not a failure, and simply leaves ahead out. A failed
// count leaves it out too: the input is already durably accepted, so the ack
// is not withheld over its rank, and a client then names no place at all
// rather than a wrong one.
func (s *Server) writeQueueAck(w http.ResponseWriter, r *http.Request, status int, convID string, row store.InputQueueRow) {
	ctx := r.Context()
	input := map[string]any{
		"id": row.ID, "client_input_id": externalClientInputID(row.ClientInputID),
		"mode": row.Mode, "state": row.State, "position": row.Position,
	}
	// A row the ack already reports as not queued is not in line; only a
	// queued one is worth the count (whose own check is authoritative).
	if row.State == store.InputStateQueued {
		n, inLine, err := s.store.InputsAhead(ctx, row.ID)
		switch {
		case err != nil:
			logging.From(ctx).Error("queue ack: count inputs ahead failed", "conv_id", safe.LogSafe(convID), "err", err)
		case inLine:
			input["ahead"] = n
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	writeJSONStatus(w, r, status, map[string]any{
		"queued":          true,
		"input":           input,
		"conversation_id": convID,
	})
}

// handleBusySubmit is postChat's queue branch: the conversation has a running
// turn, so the submission becomes a durable queue row and the client gets a
// 202 JSON acknowledgement instead of an SSE stream (200 on an idempotent
// replay of an already-accepted input). held reports that a row now holds the
// key (a fresh row or the one a replay found); false means the submission was
// refused and the response says why. accepted is nil, except for a direct
// send that lost its registration to another turn and is queued instead: the
// Stop generations it was accepted under, so a Stop that began since covers
// it (queuedInputStopped).
func (s *Server) handleBusySubmit(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, req chatRequest, accepted *stopGen) (held bool) {
	// The deletes this process had made before the row is queued: a delete
	// of the chat that is under way once the row is in, or that ended since,
	// refuses it below (conversation_removal.go). One that ended before this
	// read has already taken the chat, so the store refuses the row.
	removalSeen := s.currentRemovalSeq()
	attachments := "[]"
	if len(req.Attachments) > 0 {
		if raw, err := json.Marshal(req.Attachments); err == nil {
			attachments = string(raw)
		}
	}
	mode := store.InputModeQueued
	// Steering carries text only: attachments need the full turn-start
	// multimodal path, so a steer submission with attachments downgrades to a
	// queued follow-up (stated in the response). So does one that goes behind
	// inputs a budget held: the running turn would take it before them.
	if strings.EqualFold(req.Mode, "steer") && len(req.Attachments) == 0 && !req.behindHeld {
		mode = store.InputModeSteer
	}
	// The two ids are stored separately and never substituted for each other.
	// client_input_id is the idempotency key and carries the unique index
	// (conversation_id, client_input_id); submission_id is the client's
	// identity for the submission (#1592), which the drained turn reports to
	// /inflight so the browser recognises its OWN turn.
	//
	// Folding one into the other breaks both directions. A caller sending BOTH
	// kept only input_id, so the drained turn echoed the idempotency key as its
	// submission — a value the client never minted — and the client read it as
	// "this turn belongs to someone else" and refused to attach to its own
	// turn, exactly the failure #1592 exists to prevent. And a caller sending
	// only submission_id had its identity written into the idempotency column,
	// making it subject to dedup it never asked for.
	clientID := strings.TrimSpace(req.InputID)
	if clientID == "" {
		clientID = uuid.NewString()
	}
	submissionID := strings.TrimSpace(req.SubmissionID)
	// Depth cap: every queued row later runs as a full governed turn, so an
	// unbounded queue is unbounded unattended LLM spend (a retrying client
	// minting fresh input_ids can enqueue hundreds during one long turn).
	// Idempotent replays of an already-accepted input still pass through —
	// EnqueueInput's conflict path returns the existing row without growing
	// the queue.
	pending, cerr := s.store.CountPendingInputs(r.Context(), conv.ID)
	if cerr != nil {
		// Fail closed: the depth cap is the unattended-spend guard, so a count
		// error must not silently waive it.
		writeInternalError(w, r, cerr)
		return false
	}
	if pending >= maxPendingInputs {
		existing, lerr := s.store.LookupInput(r.Context(), conv.ID, clientID)
		if lerr != nil {
			// Fail closed, and as a 500 rather than the 429 below: a lookup
			// error says nothing about whether this input_id was already
			// accepted, and a false "queue full" would misdirect the client.
			writeInternalError(w, r, lerr)
			return false
		}
		if existing != nil {
			s.writeQueueAck(w, r, http.StatusOK, conv.ID, *existing)
			return true
		}
		http.Error(w, fmt.Sprintf("input queue is full (%d pending); wait for the queue to drain or remove queued inputs", maxPendingInputs), http.StatusTooManyRequests)
		return false
	}
	row, created, err := s.store.EnqueueInput(r.Context(), store.InputQueueRow{
		ID: uuid.NewString(), ConversationID: conv.ID, UserEmail: user,
		ClientInputID: clientID, SubmissionID: submissionID,
		Message: req.Message, Attachments: attachments, Mode: mode,
		ViewContext: encodeQueuedViewContext(req, fromWebUI(r)),
	})
	if errors.Is(err, store.ErrConversationNotFound) {
		// Deleted, or moved to the recycle bin, since the chat was read.
		http.Error(w, "conversation not found", http.StatusNotFound)
		return false
	}
	if err != nil {
		writeInternalError(w, r, err)
		return false
	}
	// The chat's delete (its owner's or an administrator's) began before
	// this check, or ended after removalSeen was read. The row may have
	// landed after the delete cancelled the chat's queue, or while it waits
	// for the stopped turn, so it is taken back rather than acknowledged:
	// it would otherwise wait in the recycle bin, or go with the chat
	// unanswered. Never offered to the running turn as a steer.
	if s.removedSince(conv.ID, removalSeen) {
		if created {
			if werr := s.withdrawQueuedInput(r.Context(), user, conv.ID, row.ID); werr != nil {
				logging.From(r.Context()).Error("withdraw input to a deleted chat failed", "conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(werr.Error()))
			}
		}
		http.Error(w, "conversation not found", http.StatusNotFound)
		return false
	}
	s.cancelConversationAutoSubmits(r.Context(), conv.ID)
	// A Stop naming this key may have landed before the row existed (it
	// found nothing to withdraw and left only the in-memory mark). A queued
	// row can wait longer than the mark lives, so it is withdrawn here, at
	// insert, rather than left for the mark to refuse at launch. The Stop
	// set its mark before looking the row up, so either that lookup saw the
	// row or this check sees the mark.
	//
	// A Stop scope=all that covers the row is the same case: its sweep may
	// have run after the row's acceptance sequence was allocated but before
	// the row committed, and so not seen it. The drain's gate would cancel
	// it at claim, after this submission had been told it was queued; it is
	// withdrawn here instead, and the acknowledgement says so.
	if created && (s.inputKeyStopped(conv.ID, clientID) || s.queuedInputStopped(conv.ID, user, row.AcceptedSeq, accepted)) {
		if rerr := s.withdrawQueuedInput(r.Context(), user, conv.ID, row.ID); rerr != nil {
			// The mark still refuses the launch while it lives.
			logging.From(r.Context()).Error("withdraw stopped input failed", "conv_id", conv.ID, "err", rerr)
		} else {
			row.State = store.InputStateCancelled
		}
	}

	if created && row.Mode == store.InputModeSteer && row.State != store.InputStateCancelled {
		if entry, ok := s.getInflight(conv.ID); ok && entry.IsRunning() && entry.steer != nil && pgtext.SameEmail(entry.steer.user, user) {
			entry.steer.offer(r.Context(), row.ID, req.Message, appendSidePanelBlock("", req.OpenItem), steerFromPerson(row))
		}
	}
	s.emitQueueUpdate(r.Context(), user, conv.ID)
	// Close the submit-vs-completion race: if the running turn finished
	// between our busy check and the durable insert, this kick drains the row
	// immediately instead of leaving it stranded until the next submission.
	s.maybeDrainQueue(conv.ID)

	status := http.StatusAccepted
	if !created {
		status = http.StatusOK
	}
	s.writeQueueAck(w, r, status, conv.ID, row)
	return true
}

// withdrawQueuedInput takes back a row this submission has just queued: it is
// removed while still queued. If a drain claimed it in between, it is
// cancelled durably instead: the drain's bind then finds it no longer running
// and does not launch it, however long its turn preparation takes.
func (s *Server) withdrawQueuedInput(ctx context.Context, user, convID, rowID string) error {
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer wcancel()
	ok, err := s.store.RemoveQueuedInput(wctx, user, convID, rowID)
	if err == nil && !ok {
		err = s.store.MarkInputTerminal(wctx, rowID, store.InputStateCancelled)
	}
	return err
}

// rekickDrainAfter schedules a bounded retry kick for rows that went back to
// 'queued' with no natural kicker (concurrency cap full, transient launch
// failure, race-loser un-claim). Without it those rows stall until the next
// submission; with it the queue self-heals a few seconds later.
func (s *Server) rekickDrainAfter(convID string, d time.Duration) {
	// Tracked so shutdown (and a test's fixture) can cancel a pending re-kick
	// instead of letting it fire against a closed store — this exact timer was
	// the one logging "input queue claim: sql: database is closed" after a test
	// had already finished.
	s.background.After("httpapi.queue_rekick", d, func() { s.maybeDrainQueue(convID) })
}

// beginStopSweep records a Stop scope=all for convID and marks its queue
// sweep as in flight. Everything a Stop needs to say is written under ONE
// inflightMu section, so a drain deciding a claimed row's fate (stopGateForRow)
// sees either none of it or all of it:
//
//   - the Stop boundary (stopEpochs): the input-queue acceptance counter's
//     value at that instant (store.AcceptedInputSeq — a memory read, so the
//     Stop still does no database work before cancelling the turn). Every
//     row accepted before the Stop carries a sequence at or below it, every
//     row accepted after carries a greater one, whatever the wall clock does.
//     It is returned so the caller can bound StopInputsOf to the rows
//     that existed when the Stop began (#1477), and it is the key the launch
//     gate refuses claim-limbo rows by;
//   - the interlock (stopSweeps). Until the matching endStopSweep,
//     maybeDrainQueue defers rather than claims: the Stop cancels the active
//     turn first (so the model stops the instant the button is pressed,
//     whatever the database is doing), and that turn's completion tail-calls
//     the drain, which must not claim the FIFO head ahead of the sweep;
//   - the Stop generation (stopSweepGens), which registerTurnGated compares
//     against the value a drain read when it decided its row was post-Stop.
//
// It returns the turn running at that instant, captured under the same lock,
// so the caller cancels exactly the turn present when the Stop began — not one
// a direct submission registered a moment later. running is false when
// nothing was running.
func (s *Server) beginStopSweep(convID string) (epoch int64, entry inflightEntry, running bool) {
	s.inflightMu.Lock()
	// The boundary is read UNDER the lock: it and the generation must share
	// one linearization point. Read before it, a follow-up accepted after the
	// boundary but before the lock could be claimed, decided post-Stop with
	// the old generation, and then refused at registration once this Stop
	// bumps it — while the sweep, comparing against the boundary, correctly
	// spared it.
	epoch = s.store.AcceptedInputSeq()
	if s.stopEpochs == nil {
		s.stopEpochs = make(map[string]int64)
	}
	if s.stopSweeps == nil {
		s.stopSweeps = make(map[string]int)
	}
	if s.stopSweepGens == nil {
		s.stopSweepGens = make(map[string]uint64)
	}
	s.stopEpochs[convID] = epoch
	s.stopSweeps[convID]++
	s.stopSweepGens[convID]++
	entry, ok := s.inflight[convID]
	s.inflightMu.Unlock()
	return epoch, entry, ok && entry.IsRunning()
}

// beginParticipantStopSweep is beginStopSweep for a multiplayer participant's
// own Stop scope=all (handleNonOwnerConversationCancel). That Stop covers only
// the inputs user sent, so its boundary and generation are recorded for user
// alone (participantStopEpochs, participantStopGens): stopGateForRow and the
// registration gate refuse a pre-Stop input of user's, and no one else's. The
// drain interlock (stopSweeps) is the conversation's, as for the owner's
// Stop, because the drain claims the FIFO head whoever sent it: a drain that
// comes due while the sweep runs is held off until the sweep has stopped
// user's inputs, and endStopSweep replays it.
//
// running reports that a turn user sent was running at that instant (entry),
// captured under the same lock; another sender's turn is not the
// participant's to stop. preparing reports that a launch of user's had read
// its Stop generations and not yet registered (turnPreps): the generation
// bump in this same section makes its registration refuse it, so the Stop
// stops it even when no queue row of it is left for the sweep to count (a
// send with no input_id has none).
func (s *Server) beginParticipantStopSweep(convID, user string) (epoch int64, entry inflightEntry, running, preparing bool) {
	s.inflightMu.Lock()
	// Read under the lock, with the generation, for beginStopSweep's reason.
	epoch = s.store.AcceptedInputSeq()
	if s.participantStopEpochs == nil {
		s.participantStopEpochs = make(map[string]int64)
	}
	if s.participantStopGens == nil {
		s.participantStopGens = make(map[string]uint64)
	}
	if s.stopSweeps == nil {
		s.stopSweeps = make(map[string]int)
	}
	key := participantStopKey(convID, user)
	s.participantStopEpochs[key] = epoch
	s.participantStopGens[key]++
	s.stopSweeps[convID]++
	preparing = s.turnPreps[key] > 0
	entry, ok := s.inflight[convID]
	s.inflightMu.Unlock()
	running = ok && entry.IsRunning() && entry.steer != nil && pgtext.SameEmail(entry.steer.user, user)
	return epoch, entry, running, preparing
}

// participantStopKey keys a participant's Stop record: the conversation and
// the sender's account (pgtext.EmailKey, so every spelling of one address
// shares a record).
func participantStopKey(convID, user string) string {
	return convID + "\x00" + pgtext.EmailKey(user)
}

// endStopSweep releases the interlock taken by beginStopSweep (or
// beginParticipantStopSweep). The last sweep to end replays the drain if one
// was held off while they ran (deferDrainForStopSweep), so a row accepted
// after the Stop (legitimately queued) does not stall until the next
// submission. A sweep that held nothing off kicks nothing: a drain the chat
// did not ask for could claim the next input while the one ahead of it is
// still being prepared (claimed, not yet registered), and the next input
// would then run first.
func (s *Server) endStopSweep(convID string) {
	s.inflightMu.Lock()
	replay := false
	if s.stopSweeps[convID] <= 1 {
		delete(s.stopSweeps, convID)
		replay = s.stopSweepDeferred[convID]
		delete(s.stopSweepDeferred, convID)
	} else {
		s.stopSweeps[convID]--
	}
	s.inflightMu.Unlock()
	if replay {
		s.rekickDrainAfter(convID, 0)
	}
}

// stopSweepPending reports whether a Stop scope=all sweep (the owner's or a
// participant's) is in flight for convID.
func (s *Server) stopSweepPending(convID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.stopSweeps[convID] > 0
}

// deferDrainForStopSweep reports whether a Stop scope=all sweep is in flight
// for convID and, when one is, records in the same critical section that a
// drain was held off, for the last endStopSweep to replay.
func (s *Server) deferDrainForStopSweep(convID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.stopSweeps[convID] == 0 {
		return false
	}
	if s.stopSweepDeferred == nil {
		s.stopSweepDeferred = make(map[string]bool)
	}
	s.stopSweepDeferred[convID] = true
	return true
}

// stopGateForRow decides, atomically under inflightMu, what a drain does with
// the row it has just claimed, given sender (the row's UserEmail) and
// acceptedSeq (its AcceptedSeq). Two Stops cover a row: the owner's Stop
// scope=all (beginStopSweep), which covers every sender's, and the sender's
// own Stop as a multiplayer participant (beginParticipantStopSweep), which
// covers only theirs.
//
//   - stopped=true: a Stop that covers the row began AFTER the row was
//     accepted (its boundary is at or above the row's sequence). The row was
//     in that Stop's swept set; it was only invisible to the sweep because the
//     claim had already moved it off 'queued'. The caller cancels it. The
//     comparison is the same one the sweep uses, so the two never disagree
//     about a row (#1477): no same-second ambiguity remains, because both
//     compare the acceptance sequence, not a timestamp.
//   - stopped=false: the row was accepted after the last Stop that covers it
//     began (or none ever did), so no sweep (in flight or finished) can own
//     it. gen holds those Stops' current generations, read in the same
//     critical section; registerTurnGated refuses the launch only if one of
//     them begins again from here on, which is exactly when the row becomes
//     pre-Stop.
//
// Reading the boundaries and the generations together is what makes this safe
// against a Stop landing between the two: each Stop writes its boundary and
// generation under the same lock, so a drain that sees the new boundary also
// sees the new generation, and one that sees neither is refused at
// registration by the generation.
func (s *Server) stopGateForRow(convID, sender string, acceptedSeq int64) (gen stopGen, stopped bool) {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.stopGateLocked(convID, sender, acceptedSeq)
}

// stopGateLocked is stopGateForRow's decision. The caller holds inflightMu.
func (s *Server) stopGateLocked(convID, sender string, acceptedSeq int64) (gen stopGen, stopped bool) {
	if epoch, ok := s.stopEpochs[convID]; ok && acceptedSeq <= epoch {
		return stopGen{}, true
	}
	if epoch, ok := s.participantStopEpochs[participantStopKey(convID, sender)]; ok && acceptedSeq <= epoch {
		return stopGen{}, true
	}
	return s.currentStopGenLocked(convID, sender), false
}

// currentStopGenLocked reads the Stop generations that cover an input of
// sender's in convID. The caller holds inflightMu.
func (s *Server) currentStopGenLocked(convID, sender string) stopGen {
	return stopGen{conv: s.stopSweepGens[convID], sender: sender, senderGen: s.participantStopGens[participantStopKey(convID, sender)]}
}

// stopGateForLaunch is stopGateForRow for an input about to be launched: one
// the gate lets through is also counted as being prepared (beginTurnPrep), in
// the same critical section, so a Stop that begins from here on both refuses
// it at registration and knows it did. The caller ends prep (endTurnPrep)
// once the launch has registered or given up; prep is nil when stopped.
func (s *Server) stopGateForLaunch(convID, sender string, acceptedSeq int64) (gen stopGen, prep *turnPrep, stopped bool) {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if gen, stopped = s.stopGateLocked(convID, sender, acceptedSeq); stopped {
		return gen, nil, true
	}
	return gen, s.beginTurnPrepLocked(convID, sender), false
}

// turnPrep is one launch counted in turnPreps, from the moment it read its
// Stop generations until it registered or gave up (endTurnPrep).
type turnPrep struct {
	key   string
	ended bool // guarded by inflightMu
}

// beginTurnPrep counts a launch of sender's in convID that has no queue row
// to gate it (a send with no input_id) as being prepared, and returns the
// Stop generations that cover it, read in the same critical section: the
// instant it is accepted. The caller ends prep with endTurnPrep.
func (s *Server) beginTurnPrep(convID, sender string) (stopGen, *turnPrep) {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.currentStopGenLocked(convID, sender), s.beginTurnPrepLocked(convID, sender)
}

func (s *Server) beginTurnPrepLocked(convID, sender string) *turnPrep {
	if s.turnPreps == nil {
		s.turnPreps = make(map[string]int)
	}
	key := participantStopKey(convID, sender)
	s.turnPreps[key]++
	return &turnPrep{key: key}
}

// endTurnPrep ends p's count. Idempotent, and a nil p is a no-op, so a caller
// can both end it at registration and defer it for every other way out.
func (s *Server) endTurnPrep(p *turnPrep) {
	if p == nil {
		return
	}
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if p.ended {
		return
	}
	p.ended = true
	if s.turnPreps[p.key] <= 1 {
		delete(s.turnPreps, p.key)
	} else {
		s.turnPreps[p.key]--
	}
}

// queuedInputStopped reports whether a Stop scope=all covers an input of
// sender's that has just been queued: a Stop that began after the row's
// acceptance sequence was allocated (stopGateLocked), whose sweep may have run
// before the row committed and so not seen it, or, for an input first
// accepted as a direct send (accepted, the generations read then) that lost
// its registration to another turn, a Stop that began since then.
func (s *Server) queuedInputStopped(convID, sender string, acceptedSeq int64, accepted *stopGen) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if _, stopped := s.stopGateLocked(convID, sender, acceptedSeq); stopped {
		return true
	}
	return accepted != nil && s.stopGenMovedLocked(convID, *accepted)
}

// stopGen is what stopGateForRow read for an input it decided was post-Stop,
// and what registration checks it against (stopGenMovedLocked): the
// conversation's Stop generation, which the owner's Stop scope=all moves, and
// the input's sender with their own generation, which only that sender's Stop
// as a multiplayer participant moves.
type stopGen struct {
	conv      uint64
	sender    string
	senderGen uint64
}

// stopGenMovedLocked reports whether a Stop that covers the input g was read
// for has begun since: the owner's, or its sender's own. The caller holds
// inflightMu.
func (s *Server) stopGenMovedLocked(convID string, g stopGen) bool {
	return s.stopSweepGens[convID] != g.conv ||
		s.participantStopGens[participantStopKey(convID, g.sender)] != g.senderGen
}

// queueDrain is one conversation's drain in progress (Server.queueDrains).
type queueDrain struct {
	// again is set by a kick that arrives meanwhile: this drain then looks
	// once more before it ends, so no kick is lost.
	again bool
	// user is the sender of the input being launched ("" while none is).
	user string
}

// maybeDrainQueue starts the conversation's next queued input when no turn is
// running. One drain per conversation at a time, whoever the inputs belong to:
// a chat runs one turn at a time, so a second launch beside the first could
// only overtake it. A kick that finds a drain in progress is handed to it.
//
// Nothing has to free a conversation: the entry goes when the drain returns,
// whatever became of the launch (started, refused by a budget, put back for a
// failed read), and with the process if that dies; boot recovery then puts the
// claimed row back in its place.
func (s *Server) maybeDrainQueue(convID string) {
	s.inflightMu.Lock()
	if d := s.queueDrains[convID]; d != nil {
		d.again = true
		s.inflightMu.Unlock()
		return
	}
	if s.queueDrains == nil {
		s.queueDrains = make(map[string]*queueDrain)
	}
	d := &queueDrain{}
	s.queueDrains[convID] = d
	s.inflightMu.Unlock()
	ended := false
	defer func() {
		if !ended { // a panic: the conversation's next kick must still drain
			s.inflightMu.Lock()
			delete(s.queueDrains, convID)
			s.inflightMu.Unlock()
		}
	}()
	for !ended {
		s.drainQueueOnce(convID, d)
		s.inflightMu.Lock()
		d.user = ""
		if ended = !d.again; ended {
			delete(s.queueDrains, convID)
		}
		d.again = false
		s.inflightMu.Unlock()
	}
}

// drainQueueOnce claims and launches one input. Race-safe against everything
// that is not a drain (maybeDrainQueue admits one): the claim is DB-atomic,
// registerTurn refuses while a turn runs (the loser un-claims), a Stop
// scope=all sweep holds the drain off until it has cancelled the queued set
// (beginStopSweep), a claim that slipped past that check is refused by
// stopGateForRow / registerTurnGated, and each launched turn tail-calls back
// maybeDrainQueue on completion.
func (s *Server) drainQueueOnce(convID string, d *queueDrain) {
	s.notePublish("drain")
	if s.IsDraining() {
		if !s.shuttingDown.Load() && UpdateDrainActive() {
			s.rekickDrainAfter(convID, 3*time.Second)
		}
		return // rows stay durable; boot recovery re-queues, never auto-runs
	}
	if s.presenceLost() {
		s.rekickDrainAfter(convID, 3*time.Second)
		return // no turn starts until the presence lock is held again
	}
	if s.deferDrainForStopSweep(convID) {
		return // a Stop is sweeping the queue; endStopSweep replays this drain
	}
	if entry, ok := s.getInflight(convID); ok && entry.IsRunning() {
		return // its completion tail-call re-kicks
	}
	dctx, cancel := context.WithTimeout(detachedCtx("", convID, ""), 10*time.Second)
	defer cancel()
	claimTurnID := store.ClaimTurnPrefix + uuid.NewString()
	row, err := s.store.ClaimNextQueuedInput(dctx, convID, claimTurnID)
	if err != nil {
		logging.From(dctx).Error("input queue claim failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		return
	}
	if row == nil {
		return
	}
	s.inflightMu.Lock()
	d.user = row.UserEmail
	s.inflightMu.Unlock()
	if !s.launchQueuedTurn(convID, row) {
		// A direct submission won the registerTurn race; put the row back.
		// The winner's completion re-drains it, and the bounded re-kick
		// covers a winner whose tail already ran before our un-claim landed.
		rctx, rcancel := context.WithTimeout(detachedCtx("", convID, ""), 5*time.Second)
		if err := s.store.MarkInputTerminal(rctx, row.ID, store.InputStateQueued); err != nil {
			logging.From(rctx).Error("input queue unclaim failed", "conv_id", safe.LogSafe(convID), "input_id", safe.LogSafe(row.ID), "err", safe.LogSafe(err.Error()))
		}
		rcancel()
		s.rekickDrainAfter(convID, 2*time.Second)
	}
}

// queuedLaunch carries what startTurn needs to run a claimed queue row: the
// row id, its claim placeholder turn id (the guard for every state write
// before BindInputTurn stamps the real one — see MarkClaimedInputTerminal),
// and the Stop generation stopGateForRow read when it decided the row was
// post-Stop.
type queuedLaunch struct {
	rowID, claimTurnID string
	sweepGen           stopGen
	// prep is the launch's count in turnPreps (stopGateForLaunch), ended
	// when it registers or gives up.
	prep *turnPrep
	// inputKey is the input's idempotency key: a Stop naming it refuses
	// the launch (cancelInputTurn).
	inputKey string
}

// launchQueuedTurn runs one claimed queue row as an ordinary turn — the same
// prep, buffer, and runTurnAsync path as a direct submission, so every
// governance and persistence property (#798 included) holds unchanged.
func (s *Server) launchQueuedTurn(convID string, row *store.InputQueueRow) bool {
	// Stop scope=all gate: a row accepted before a Stop that covers it began
	// (the owner's, or its sender's own as a participant) must not launch,
	// even if it was claimed (invisible to the sweep) while the sweep ran. A
	// row accepted after it carries the Stop generations read in the same
	// critical section, and the registration gate refuses the launch only if
	// such a Stop begins from here on.
	sweepGen, prep, stopped := s.stopGateForLaunch(convID, row.UserEmail, row.AcceptedSeq)
	defer s.endTurnPrep(prep)
	if stopped {
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateCancelled)
		// This claim took the place of the next row's: kick the drain again,
		// or an input queued behind it (another participant's, or one
		// accepted after the Stop) waits for the next submission. A sweep
		// still in flight defers the kick, and its end kicks again.
		s.rekickDrainAfter(convID, 0)
		return true
	}
	// A turn fleet would start on its own after an approval
	// (docs/RESUME-AFTER-APPROVAL.md) is never started by a restart. The boot
	// sweep cancels such rows; this refuses one it missed (the sweep failed,
	// or ran out of time), so the guarantee does not depend on the sweep.
	if s.resumeRowFromEarlierProcess(row) {
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateCancelled)
		s.noteDroppedResume(convID, row.ID)
		return true
	}
	// The ROW's owner is authoritative — the drain kick may come from another
	// actor's request path (e.g. a different session's /cancel bookkeeping).
	user := row.UserEmail
	lctx, cancel := context.WithTimeout(detachedCtx("", convID, ""), 15*time.Second)
	defer cancel()
	conv, err := s.getOwnedOrMultiplayerConversation(lctx, user, convID)
	if err != nil {
		// TRANSIENT store failure: the 202-acknowledged input must survive.
		// Back to queued + a bounded re-kick; never cancelled for weather.
		logging.From(lctx).Error("input queue: conversation load failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateQueued)
		s.rekickDrainAfter(convID, 3*time.Second)
		return true
	}
	if conv == nil {
		// Definitively gone (deleted/expired): cancel is honest.
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateCancelled)
		return true
	}
	if !s.admitQueuedForBudget(lctx, convID, row) {
		return true
	}
	if strings.TrimSpace(conv.Model) == "" && !conv.Lockdown {
		defaultModel := agentcore.CurrentDefaultModel()
		if err := s.store.SetModel(lctx, convOwnerEmail(conv, user), convID, defaultModel); err != nil {
			logging.From(lctx).Error("input queue: conversation set default model failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
			s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateQueued)
			s.rekickDrainAfter(convID, 3*time.Second)
			return true
		}
		conv.Model = defaultModel
	}
	// A patrol run starts with its schedule's definition as it is now, not
	// the text it waited in the queue with, so an edit made meanwhile reaches
	// it (including after a claim this function put back for weather).
	if err := s.store.RefreshClaimedPatrolInput(lctx, row); err != nil {
		logging.From(lctx).Error("input queue: patrol definition load failed", "conv_id", safe.LogSafe(convID), "input_id", safe.LogSafe(row.ID), "err", safe.LogSafe(err.Error()))
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateQueued)
		s.rekickDrainAfter(convID, 3*time.Second)
		return true
	}
	var attachments []chatAttachment
	if row.Attachments != "" {
		_ = json.Unmarshal([]byte(row.Attachments), &attachments)
	}
	// Queue-drained turns bypass the HTTP admission middleware (admission
	// happened when the input was accepted); the per-user concurrency cap
	// still applies. A full limiter leaves the row queued for the next kick.
	if s.concurrent != nil && !s.concurrent.Acquire(user) {
		// Cap full (often because the just-completed turn's own slot releases
		// AFTER its tail drain). Re-queue with a bounded re-kick so the row
		// drains once a slot frees instead of stalling until the next submit.
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateQueued)
		s.rekickDrainAfter(convID, 2*time.Second)
		return true
	}
	releaseSlot := func() {
		if s.concurrent != nil {
			s.concurrent.Release(user)
		}
	}

	req := chatRequest{
		ConversationID: convID,
		Message:        row.Message,
		Attachments:    attachments,
		// The drained turn belongs to whoever queued this row, so it carries
		// that submission's identity into /inflight (#1592) — otherwise a
		// client waiting on its queued input could not tell the turn that
		// finally runs it from any other.
		SubmissionID: row.SubmissionID,
	}
	// A submission queued from dashboard view drains with the same note a
	// direct send gets (docs/DASHBOARD-VIEW.md).
	vc := decodeQueuedViewContext(row.ViewContext)
	req.View, req.Board, req.showsAutoSaveNotice = vc.View, vc.Board, vc.Web
	req.OpenItem = vc.OpenItem
	req.webUI, req.resumeGrantsApply = vc.Web, row.GrantsApply
	req.autoSubmitted = strings.HasPrefix(row.ClientInputID, store.UIAutoSubmitClientInputPrefix)
	switch row.Mode {
	case store.InputModeResume:
		// The turn fleet starts after a settled approval card
		// (approval_resume.go): its input is fleet's notice, not the user's.
		// When it carries on an administrator's message, the row names the
		// administrator, and the turn stays in Manual approvals (adminTurn).
		req.inputKind = agent.InputKindApprovalResume
		req.adminSender = row.SenderEmail
	case store.InputModePatrol:
		// The turn fleet starts when an in-chat patrol or timer schedule fires
		// (chat_schedules.go): its input is a patrol header, not a user bubble.
		req.inputKind = agent.InputKindChatPatrol
		req.patrolFullHistory = row.PatrolFullHistory
	case store.InputModeAdmin:
		// A message an administrator sent with the admin tools (ADR-0115):
		// the turn runs as the owner (the row's user) and records the
		// administrator on the entry.
		req.inputKind = agent.InputKindAdminMessage
		req.adminSender = row.SenderEmail
	}
	if !strings.HasPrefix(row.ClientInputID, store.UIAutoSubmitClientInputPrefix) && row.Mode != store.InputModeResume {
		s.cancelConversationAutoSubmits(lctx, convID)
	}
	if !s.startTurn(nil, nil, user, conv, req, &queuedLaunch{rowID: row.ID, claimTurnID: row.TurnID, sweepGen: sweepGen, prep: prep, inputKey: row.ClientInputID}, releaseSlot, nil) {
		releaseSlot()
		return false
	}
	return true
}

// queueTerminalizeRetries and queueTerminalizeRetryDelay bound the retry of
// a failed terminal-state write. A claimed row whose cancel/re-queue write
// fails would otherwise sit at 'running' under a placeholder turn id —
// invisible to the Stop sweep and to future drains — until boot recovery.
const (
	queueTerminalizeRetries    = 3
	queueTerminalizeRetryDelay = 2 * time.Second
)

// terminalizeQueueRow flips a CLAIMED row's state on a fresh context, retrying
// a failed write a bounded number of times on a tracked timer. The write is
// guarded on the claim placeholder (MarkClaimedInputTerminal): if the first
// attempt committed but reported an error, and another drain has since
// re-claimed the row or a turn has bound it, the retry finds no matching row
// and correctly does nothing — it can never flip a live row back to 'queued'.
// A RETRIED write that returns a row to 'queued' re-kicks the drain itself:
// the caller's own kick may already have fired against the still-'running'
// row and found nothing to claim, and no turn is left to provide the
// completion kick.
func (s *Server) terminalizeQueueRow(convID, id, claimTurnID, state string) {
	s.terminalizeQueueRowAttempt(convID, id, claimTurnID, state, queueTerminalizeRetries)
}

func (s *Server) terminalizeQueueRowAttempt(convID, id, claimTurnID, state string, retriesLeft int) {
	ctx, cancel := context.WithTimeout(detachedCtx("", convID, claimTurnID), 5*time.Second)
	defer cancel()
	err := s.store.MarkClaimedInputTerminal(ctx, id, claimTurnID, state)
	if err == nil {
		if state == store.InputStateQueued && retriesLeft < queueTerminalizeRetries {
			s.rekickDrainAfter(convID, 0)
		}
		return
	}
	logging.From(ctx).Error("input queue state transition failed", "input_id", safe.LogSafe(id), "state", safe.LogSafe(state), "retries_left", retriesLeft, "err", err)
	if retriesLeft <= 0 {
		return
	}
	s.background.After("httpapi.queue_terminalize_retry", queueTerminalizeRetryDelay, func() {
		s.terminalizeQueueRowAttempt(convID, id, claimTurnID, state, retriesLeft-1)
	})
}

// handleQueueRoutes serves the queue API under /conversations/{id}/queue:
// GET (snapshot), GET inputs/{input_id} (what became of one input, by the
// caller's idempotency key: lookupInputByKey), DELETE {inputID} (remove),
// POST {inputID}/send-now (promote to the head and interrupt the running
// turn: see interruptForSendNow and docs/INPUT-QUEUE.md, "Send now
// interrupts").
func (s *Server) handleQueueRoutes(w http.ResponseWriter, r *http.Request, user, convID, subArg string) {
	conv, ok := s.conversationOr404(w, r, user, convID, true, "conversation not found")
	if !ok {
		return
	}
	switch {
	case strings.HasPrefix(subArg, "inputs/") && r.Method == http.MethodGet:
		s.lookupInputByKey(w, r, user, conv, strings.TrimPrefix(subArg, "inputs/"))
	case subArg == "" && r.Method == http.MethodGet:
		items, err := s.store.ListQueuedInputs(r.Context(), user, convID)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		writeJSON(w, r, map[string]any{"items": queueItemsPayload(items)})
	case subArg != "" && !strings.Contains(subArg, "/") && r.Method == http.MethodDelete:
		ok, err := s.store.RemoveQueuedInput(r.Context(), user, convID, subArg)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		if !ok {
			http.Error(w, "input is no longer queued", http.StatusConflict)
			return
		}
		s.emitQueueUpdate(r.Context(), user, convID)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(subArg, "/send-now") && r.Method == http.MethodPost:
		inputID := strings.TrimSuffix(subArg, "/send-now")
		// Before the promotion and the interrupt: at the budget's limit the
		// row would not run, and the turn stopped for it would be lost.
		if s.refuseForBudget(w, r, user) {
			return
		}
		start, err := s.releaseBudgetHold(r.Context(), user, convID)
		// Also when this row turns out to be gone: the others it released go
		// on. After the promotion below, so that this one runs first.
		defer start()
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		ok, err := s.store.PromoteQueuedInput(r.Context(), user, convID, inputID)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		if !ok {
			http.Error(w, "input is no longer queued", http.StatusConflict)
			return
		}
		// Send now interrupts the running turn (the promoted row drains next,
		// from the cancelled turn's completion tail). A turn the caller may
		// not stop is left running and the row only moves to the head.
		interrupt := sendNowNoInterrupt
		if entry, running := s.getInflight(convID); running && entry.IsRunning() && mayInterruptTurn(conv, entry, user) {
			interrupt = s.interruptForSendNow(r.Context(), user, convID, inputID, entry)
		}
		// Not interrupted: offer the promoted row to the steer boundary too
		// (the queued->injected flip still gates on the boundary's
		// Acknowledge), only when the active turn belongs to the same sender.
		if entry, running := s.getInflight(convID); interrupt == sendNowNoInterrupt && running && entry.IsRunning() && entry.steer != nil && pgtext.SameEmail(entry.steer.user, user) {
			items, lerr := s.store.ListQueuedInputs(r.Context(), user, convID)
			if lerr == nil {
				for _, it := range items {
					// Only text-only steer rows inject mid-turn: offering a
					// queued row with attachments would silently drop them
					// (steering is text-only; the row drains as a full turn).
					if it.ID == inputID && it.State == store.InputStateQueued &&
						it.Mode == store.InputModeSteer && (it.Attachments == "" || it.Attachments == "[]") {
						entry.steer.offer(r.Context(), it.ID, it.Message, appendSidePanelBlock("", decodeQueuedViewContext(it.ViewContext).OpenItem), steerFromPerson(it))
						break
					}
				}
			}
		}
		s.emitQueueUpdate(r.Context(), user, convID)
		s.maybeDrainQueue(convID)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		writeJSON(w, r, map[string]any{"interrupt": interrupt})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// lookupInputByKey answers GET /conversations/{id}/queue/inputs/{input_id}:
// the state of the caller's own input that holds this idempotency key in this
// conversation (#785), whatever that state is: queued, running, injected,
// completed (its user entry committed: it ran) or cancelled (it never ran,
// and a send of the same key would be answered with this row, not run). It
// is the read-only form of a resend's replay (replayAcceptedInput), for a
// client that must learn what became of a send without sending it again: a
// page reloaded over a held answer no longer has the message to resend, and
// a resend of a key the server never received would run it. 404 means no
// input of the caller's holds the key: never received, or purged after
// FLEET_INPUT_QUEUE_RETENTION_DAYS.
func (s *Server) lookupInputByKey(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, rawID string) {
	clientID := strings.TrimSpace(rawID)
	if clientID == "" || strings.Contains(clientID, "/") || len(clientID) > maxInputIDLen {
		http.Error(w, "invalid input_id", http.StatusBadRequest)
		return
	}
	// The key the send was stored under: a participant's keys are scoped to
	// them in a shared chat, exactly as resolveExistingChatConversation
	// scopes a send's. Ownership can move after the send (a transfer makes a
	// participant the owner, or the reverse), so the other form is tried
	// too, as handleConversationCancelByInputID does: the sender check below
	// keeps either from reading another person's input.
	scoped := effectiveMultiplayerInputID(user, clientID)
	key, other := clientID, scoped
	if (conv.UserEmail != "" && !pgtext.SameEmail(conv.UserEmail, user)) || strings.HasPrefix(clientID, multiplayerInputKeyPrefix) {
		key, other = scoped, clientID
	}
	row, err := s.store.LookupInput(r.Context(), conv.ID, key)
	if err == nil && row == nil && other != key {
		row, err = s.store.LookupInput(r.Context(), conv.ID, other)
	}
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	// Another participant's input is not the caller's to read.
	if row == nil || (row.UserEmail != "" && !pgtext.SameEmail(row.UserEmail, user)) {
		http.Error(w, "no input with this input_id", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	writeJSON(w, r, map[string]any{"input": map[string]any{
		"id": row.ID, "client_input_id": externalClientInputID(row.ClientInputID),
		"submission_id": row.SubmissionID, "mode": row.Mode, "state": row.State,
	}})
}

// What a Send now did to the running turn, as its answer's "interrupt" field
// says: nothing to interrupt (or a turn the caller may not stop), the turn was
// stopped now, or a write the turn is running finishes first and the turn
// stops right after it.
const (
	sendNowNoInterrupt = "none"
	sendNowInterrupted = "now"
	sendNowAfterWrite  = "after_write"
)

// sendNowWriteWaitMax bounds how long a Send now waits for a running write to
// return before it stops the turn: just past the longest an approved MCP call
// may run (agentcore's 30-minute ceiling). A var so tests can shorten it.
var sendNowWriteWaitMax = 31 * time.Minute

// sendNowWritePoll is how often a waiting Send now checks the write. A var so
// tests can shorten it.
var sendNowWritePoll = 100 * time.Millisecond

// mayInterruptTurn reports whether user may stop the running turn with Send
// now: the conversation's owner may (as with Stop), and so may the sender of
// the running turn in a Multiplayer chat; another participant may not.
func mayInterruptTurn(conv *store.Conversation, entry inflightEntry, user string) bool {
	if conv == nil || conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user) {
		return true
	}
	return entry.steer != nil && pgtext.SameEmail(entry.steer.user, user)
}

// interruptForSendNow stops convID's running turn so the promoted row runs
// next. The stop is turn-scoped: the rest of the queue survives, and the
// cancelled turn's completion tail drains the promoted row. What the turn
// already produced stays in the conversation.
//
// The one safe point it waits for is a critical (audit-gated) call the turn
// is running itself (Auto-approve / Autonomous run those inside the turn): a
// write cut off mid-flight has an unknown outcome, so the turn is stopped
// only once that call returns. Every other kind of work (reports, run_python,
// streaming text) stops at once. A call approved on a card already runs
// detached from the turn (docs/APPROVED-CALL-BUDGET.md), so stopping the turn
// never touches it.
//
// The turn first stops taking steers (stopAccepting), so the promoted row can
// never be injected into the turn being stopped, where a cancelled turn would
// complete it unanswered. If the turn had already taken the row in, it is not
// stopped: it is answering that row.
func (s *Server) interruptForSendNow(ctx context.Context, user, convID, inputID string, entry inflightEntry) string {
	if entry.steer != nil {
		entry.steer.stopAccepting()
	}
	// giveUp releases this Send now's hold when the turn keeps running.
	giveUp := func() {
		if entry.steer != nil {
			entry.steer.resumeAccepting()
		}
	}
	if !s.inputStillQueued(ctx, user, convID, inputID) {
		giveUp()
		return sendNowNoInterrupt
	}
	switch s.stopTurnUnlessWriting(convID, entry.turnID) {
	case stopDone:
		return sendNowInterrupted
	case stopWriteInFlight:
		go s.interruptAfterCriticalCalls(convID, entry.turnID, giveUp)
		return sendNowAfterWrite
	default:
		giveUp()
		return sendNowNoInterrupt
	}
}

// inputStillQueued reports whether inputID is still waiting in convID's
// queue (not injected into a turn, claimed or finished). A failed read
// answers true: the interrupt goes ahead, as it would have without the check.
func (s *Server) inputStillQueued(ctx context.Context, user, convID, inputID string) bool {
	items, err := s.store.ListQueuedInputs(ctx, user, convID)
	if err != nil {
		return true
	}
	for _, it := range items {
		if it.ID == inputID {
			return it.State == store.InputStateQueued
		}
	}
	return false
}

// interruptAfterCriticalCalls waits for the turn's critical calls to return,
// then stops the turn if it is still the one running. A turn that ends on its
// own first needs nothing: its completion tail drains the promoted row.
// giveUp runs when the wait runs out with the turn still running, so the
// turn takes steers again.
func (s *Server) interruptAfterCriticalCalls(convID, turnID string, giveUp func()) {
	deadline := time.Now().Add(sendNowWriteWaitMax)
	ticker := time.NewTicker(sendNowWritePoll)
	defer ticker.Stop()
	for {
		<-ticker.C
		if s.stopTurnUnlessWriting(convID, turnID) != stopWriteInFlight {
			return
		}
		if time.Now().After(deadline) || s.shuttingDown.Load() {
			giveUp()
			return
		}
	}
}

// What one attempt to stop a turn for Send now did.
type stopAttempt int

const (
	stopGone          stopAttempt = iota // not running (or a different turn): nothing to stop
	stopDone                             // the turn was cancelled
	stopWriteInFlight                    // a critical call is running: try again once it returns
)

// stopTurnUnlessWriting cancels convID's turn only while it is turnID, can
// still be stopped (no terminal frame yet) and runs no critical call. The
// write check and the cancel are one step under the turn buffer's lock
// (cancelUnlessCriticalCall), so a write cannot start between them. A turn id
// is never reused, so a successor is never hit.
func (s *Server) stopTurnUnlessWriting(convID, turnID string) stopAttempt {
	entry, ok := s.getInflight(convID)
	if !ok || entry.turnID != turnID || !entry.stoppable() {
		return stopGone
	}
	if entry.buf == nil {
		entry.cancel()
		return stopDone
	}
	if entry.buf.cancelUnlessCriticalCall(entry.cancel) {
		return stopDone
	}
	return stopWriteInFlight
}

// steerSourceOrNil avoids the typed-nil interface trap: a nil *steerMailbox
// stored in an agentcore.SteerSource interface would be non-nil to the seam's
// nil checks yet panic on use.
func steerSourceOrNil(m *steerMailbox) agentcore.SteerSource {
	if m == nil {
		return nil
	}
	return m
}

// settleUnqueuedInput gives a key whose direct claim was released for the
// queue, and then refused by it, an outcome: a cancelled row (nothing ran),
// which a resend that was already told "running" finds instead of nothing.
// The refusal itself was already answered; a failed write is retried.
func (s *Server) settleUnqueuedInput(user, convID, key string) {
	id := uuid.NewString()
	try := func() bool {
		ctx, cancel := context.WithTimeout(detachedCtx(user, convID, ""), 5*time.Second)
		defer cancel()
		if _, _, err := s.store.CancelInputKey(ctx, store.InputQueueRow{
			ID: id, ConversationID: convID, UserEmail: user, ClientInputID: key,
		}); err != nil {
			logging.From(ctx).Error("settle unqueued input failed", "conv_id", safe.LogSafe(convID), "err", err)
			return false
		}
		return true
	}
	if !try() {
		// Retried in the background like the other claim settlements: an
		// acknowledged key must not be left with no row.
		s.retryDirectInput(detachedCtx(user, convID, ""), "settle_unqueued", id, 1, directReleaseBackoff, try)
	}
}
