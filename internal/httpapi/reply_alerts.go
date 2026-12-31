package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// The browser notification that a long reply finished, for someone who went to
// do something else (docs/PUSH-NOTIFICATIONS.md).

const (
	// longReply is how long a reply must have run to be worth one: people wait
	// for a short one.
	longReply = 2 * time.Minute
	// replyAlertGrace is how long after the reply fleet looks whether its
	// person saw it. A page showing the chat clears the Ready mark as the
	// reply ends or, having missed that, at its next poll (15 seconds).
	replyAlertGrace = 20 * time.Second
)

// scheduleReplyAlert plans the notification for a reply to user that ran from
// startedAt to finishedAtMs. A restart in the grace period loses it; the Ready
// mark stays.
func (s *Server) scheduleReplyAlert(user, convID string, startedAt time.Time, finishedAtMs int64) {
	if !s.push.Enabled() || time.UnixMilli(finishedAtMs).Sub(startedAt) < longReply {
		return
	}
	s.background.After("httpapi.reply_alert", replyAlertGrace, func() { s.sendReplyAlert(user, convID, finishedAtMs) })
}

func (s *Server) sendReplyAlert(user, convID string, finishedAtMs int64) {
	ctx, cancel := context.WithTimeout(detachedCtx(user, convID, ""), chatPushTimeout)
	defer cancel()
	due, err := s.store.ReplyAlertDue(ctx, user, convID, finishedAtMs)
	if err != nil {
		logging.From(ctx).Error("push: whether a finished reply was seen could not be read; not sending", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		return
	}
	if !due || !s.approvalAlertRecipientCanSignIn(ctx, user) {
		return
	}
	// Deleted since, or no longer theirs to open: the link would lead nowhere.
	conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, convID)
	if err != nil {
		logging.From(ctx).Error("push: the chat of a finished reply could not be read; not sending", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		return
	}
	if conv == nil {
		return
	}
	if err := s.push.NotifyReplyFinished(ctx, user, convID, s.chatPushTitle(ctx, user, convID)); err != nil {
		logging.From(ctx).Error("push: reply-finished notification failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	}
}

type replyAlertPrefs struct {
	Muted bool `json:"muted"`
	// Push is whether this deployment can send browser notifications; without
	// them there is nothing to mute.
	Push bool `json:"push"`
}

// handleReplyAlertPrefs serves GET and PUT /reply-alert-prefs: the caller's
// own switch for the notification.
func (s *Server) handleReplyAlertPrefs(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var body struct {
			Muted *bool `json:"muted"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		if body.Muted == nil {
			http.Error(w, "muted is required", http.StatusBadRequest)
			return
		}
		if err := s.store.SetReplyAlertsMuted(r.Context(), user, *body.Muted); err != nil {
			writeInternalError(w, r, err)
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	muted, err := s.store.ReplyAlertsMuted(r.Context(), user)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, replyAlertPrefs{Muted: muted, Push: s.push.Enabled()})
}
