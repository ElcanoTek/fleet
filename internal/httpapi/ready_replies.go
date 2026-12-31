package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// The "Ready" mark in the sidebar (docs/READY-REPLIES.md): a reply finished in
// a chat its person has not looked at since.

const readyReplyWriteTimeout = 3 * time.Second

// replyIsForSomeone reports a turn whose reply a person is waiting for: one
// they sent, or the one that carries their chat on after an approval. A patrol
// run has its own results and alerts (docs/PATROL-ALERTS.md), and a webhook's
// turn was sent by nobody.
func replyIsForSomeone(inputKind string, fromWebhook bool) bool {
	return inputKind != agent.InputKindChatPatrol && !fromWebhook
}

// markReplyReady records that a reply to user finished in convID. The turn
// calls it with the reply stored and turn.completed not yet sent, so a client
// told that the reply is done finds the mark. Best effort: a lost mark never
// fails a reply.
func (s *Server) markReplyReady(turnCtx context.Context, user, convID string, lastMessageID, finishedAtMs int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(turnCtx), readyReplyWriteTimeout)
	defer cancel()
	if err := s.store.MarkReplyReady(ctx, user, convID, store.ReadyReply{FinishedAt: finishedAtMs, LastMessageID: lastMessageID}); err != nil {
		logging.From(turnCtx).Warn("marking a finished reply as ready failed", "conv_id", safe.LogSafe(convID), "err", err)
	}
}

// handleReadyReplies serves GET /ready-replies: {"ready": {chat id:
// {finished_at (unix ms), last_message_id}}}, the caller's own marks only.
func (s *Server) handleReadyReplies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ready, err := s.store.ListReadyReplies(r.Context(), userFromCtx(r.Context()))
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"ready": ready})
}

type readyReplySeenBody struct {
	ConversationID string `json:"conversation_id"`
	// Through is the finish time the client showed or was shown (unix ms). A
	// reply that finished after it stays marked.
	Through int64 `json:"through"`
}

// handleReadyReplySeen serves POST /ready-replies/seen: the caller looked at
// the chat, so its mark clears on every page and device they use.
func (s *Server) handleReadyReplySeen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body readyReplySeenBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ConversationID)
	if id == "" || body.Through <= 0 {
		http.Error(w, "conversation_id and through are required", http.StatusBadRequest)
		return
	}
	if err := s.store.ClearReplyReady(r.Context(), userFromCtx(r.Context()), id, body.Through); err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]bool{"ok": true})
}
