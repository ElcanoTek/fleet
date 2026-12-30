package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/webpush"
)

// Telling a patrol's person that its runs go wrong (docs/PATROL-ALERTS.md).
// The app always shows it (the schedule's own row); a browser notification and
// an email go out on top, for someone who is not looking.

// personMailer emails one person (*notify.Notifier).
type personMailer interface {
	ReplyEnabled() bool
	SendToPerson(ctx context.Context, to, subject, body string) error
}

// patrolCauseText is why a run went wrong, in fleet's own words. A closed set:
// what a provider or a connector answered never reaches a notification. The
// browser shows the same sentences in the reader's language
// (web/src/app/shared/lib/patrolHealth.ts, web/public/sw.js).
var patrolCauseText = map[string]string{
	models.PatrolCauseConnectorSignIn:   "A connector needs signing in again.",
	models.PatrolCauseModelUnavailable:  "The AI model did not answer.",
	models.PatrolCauseCredits:           "The AI provider account is out of credits.",
	models.PatrolCauseContextTooLarge:   "The chat has grown too long for its model.",
	models.PatrolCauseModelError:        "The AI model refused the request.",
	models.PatrolCauseModelNotAvailable: "The chat's model is no longer available.",
	models.PatrolCauseTimeLimit:         "The run reached its time limit.",
	models.PatrolCauseCostLimit:         "The run reached its cost limit.",
	models.PatrolCauseBlocked:           "A safety check stopped the run.",
	models.PatrolCauseCouldNotStart:     "The run could not start.",
	models.PatrolCauseInternal:          "Something went wrong during the run.",
}

func patrolCauseSentence(cause string) string {
	if text, ok := patrolCauseText[cause]; ok {
		return text
	}
	return patrolCauseText[models.PatrolCauseInternal]
}

// dispatchPatrolAlert sends one alert, off the turn's own path: a slow push
// service or mail server delays nothing.
func (s *Server) dispatchPatrolAlert(a store.PatrolAlert) {
	push, mail := s.push.Enabled(), s.mailer != nil && s.mailer.ReplyEnabled()
	if !push && !mail {
		return
	}
	s.background.Go("httpapi.patrol_alert", func() {
		ctx, cancel := context.WithTimeout(detachedCtx(a.UserEmail, a.ConversationID, ""), time.Minute)
		defer cancel()
		if !s.approvalAlertRecipientCanSignIn(ctx, a.UserEmail) {
			return
		}
		muted, err := s.store.PatrolAlertsMuted(ctx, a.UserEmail)
		if err != nil {
			// The alert is about something nobody is watching: send it
			// rather than lose it with the setting unread.
			logging.From(ctx).Warn("patrol alert: reading the mute failed; sending", "err", safe.LogSafe(err.Error()))
		}
		if muted {
			return
		}
		reason := patrolCauseSentence(a.Cause)
		if push {
			if err := s.push.NotifyPatrolAlert(ctx, a.UserEmail, a.ConversationID, a.Kind, a.Timer, a.Title, reason); err != nil {
				logging.From(ctx).Error("patrol alert: notification failed", "err", safe.LogSafe(err.Error()))
			}
		}
		if mail {
			subject, body := s.patrolAlertEmail(a, reason)
			if err := s.mailer.SendToPerson(ctx, a.UserEmail, subject, body); err != nil {
				logging.From(ctx).Error("patrol alert: email failed", "err", mailErrorForLog(err))
			}
		}
	})
}

// mailErrorForLog says why an email was not sent. A mail server's refusal often
// repeats the recipient's address, so only its code is kept.
func mailErrorForLog(err error) string {
	var refused *textproto.Error
	if errors.As(err, &refused) {
		return fmt.Sprintf("the mail server answered %d", refused.Code)
	}
	return safe.LogSafe(err.Error())
}

// patrolAlertEmail renders the email. English: the server does not know the
// person's language, which lives in their browser.
func (s *Server) patrolAlertEmail(a store.PatrolAlert, reason string) (subject, body string) {
	app := s.approvalAlertAppName()
	// The notification's title without its leading sign.
	_, subject, _ = strings.Cut(webpush.PatrolAlertTitle(a.Kind, a.Timer, strings.Join(strings.Fields(a.Title), " ")), " ")

	lines := []string{subject, "", reason}
	switch {
	case a.Kind == models.PatrolAlertPaused:
		lines = append(lines, "", "Its scheduled runs kept failing, so "+app+" paused it. Once the cause is fixed, open the chat and choose Resume.")
	case a.Timer:
	case a.Kind == models.PatrolAlertProblem:
		lines = append(lines, "", "The run finished without that connector. "+patrolWhatNext(a))
	default:
		next := patrolWhatNext(a)
		if !a.Paused && !a.Ended {
			next += " You will not be told again unless it is paused or fails again after a good run."
		}
		lines = append(lines, "", next)
	}
	// A link only when it is one an email can open.
	if link := s.approvalAlertChatURL(a.ConversationID); strings.HasPrefix(link, "http") {
		lines = append(lines, "", "Open the chat: "+link)
	}
	lines = append(lines, "", "To stop these emails, turn off Patrol alerts in "+app+" under Settings, General.")
	return "[" + app + "] " + subject, strings.Join(lines, "\r\n")
}

// patrolWhatNext says what becomes of a patrol whose run went wrong, when
// fleet did not pause it.
func patrolWhatNext(a store.PatrolAlert) string {
	switch {
	case a.Ended:
		return "This was the patrol's last run."
	case a.Paused:
		return "The patrol is paused, so it does not run on its schedule."
	default:
		return "The patrol goes on with its schedule."
	}
}

type patrolsSeenBody struct {
	IDs []string `json:"ids"`
}

// maxPatrolsSeen bounds one request; the Patrols page lists at most this many.
const maxPatrolsSeen = 500

// handlePatrolsSeen serves POST /patrols/seen: the caller has looked at these
// patrols of theirs, so the sidebar stops marking them.
func (s *Server) handlePatrolsSeen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body patrolsSeenBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if len(body.IDs) > maxPatrolsSeen {
		http.Error(w, "too many patrols", http.StatusBadRequest)
		return
	}
	n, err := s.store.MarkPatrolAlertsSeen(r.Context(), userFromCtx(r.Context()), body.IDs)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]int{"seen": n})
}

type patrolAlertPrefs struct {
	Muted bool `json:"muted"`
	// Push and Email are the channels this deployment can send on; with
	// neither there is nothing to mute.
	Push  bool `json:"push"`
	Email bool `json:"email"`
}

// handlePatrolAlertPrefs serves GET and PUT /patrol-alert-prefs: the caller's
// own switch for the notifications and emails about their patrols.
func (s *Server) handlePatrolAlertPrefs(w http.ResponseWriter, r *http.Request) {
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
		if err := s.store.SetPatrolAlertsMuted(r.Context(), user, *body.Muted); err != nil {
			writeInternalError(w, r, err)
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	muted, err := s.store.PatrolAlertsMuted(r.Context(), user)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, patrolAlertPrefs{Muted: muted, Push: s.push.Enabled(), Email: s.mailer != nil && s.mailer.ReplyEnabled()})
}
