// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package slackapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/webhooks"
)

const (
	actionPrefix = "fleet_"
	// maxInbound caps a request body. A button press carries the whole message
	// it was on, form-encoded: a full one in a non-Latin script stays well
	// under this.
	maxInbound = 512 << 10
	// replyWithin bounds the work a slash command waits for. Slack shows the
	// person an error after 3 seconds.
	replyWithin = 2 * time.Second
)

// Routes implements messenger.Channel.
func (a *App) Routes(hub messenger.Hub) []messenger.Route {
	return []messenger.Route{
		{Path: "interactions", Handler: a.verified(func(w http.ResponseWriter, _ *http.Request, form url.Values) { a.interaction(w, form, hub) })},
		{Path: "commands", Handler: a.verified(func(w http.ResponseWriter, r *http.Request, form url.Values) { a.command(w, r, form, hub) })},
	}
}

// verified admits a request Slack signed for this app: a POST of bounded size
// whose signature over the raw body matches the app's signing secret and whose
// timestamp is within five minutes. Nothing is parsed before that. The secret
// belongs to one app, so a request another app sent does not pass either.
func (a *App) verified(next func(http.ResponseWriter, *http.Request, url.Values)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInbound))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "could not read request body", http.StatusBadRequest)
			return
		}
		if !webhooks.VerifySlackSignature(body, a.secret, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), a.now()) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "invalid form body", http.StatusBadRequest)
			return
		}
		next(w, r, form)
	})
}

type interactionPayload struct {
	Type string `json:"type"`
	Team *struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID     string `json:"id"`
		TeamID string `json:"team_id"`
	} `json:"user"`
	AppID     string `json:"api_app_id"`
	Container struct {
		Type      string `json:"type"`
		MessageTS string `json:"message_ts"`
		ChannelID string `json:"channel_id"`
	} `json:"container"`
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
}

// interaction answers a button press. Slack needs an empty 200 within three
// seconds, so the press is handed over and decided afterwards.
func (a *App) interaction(w http.ResponseWriter, form url.Values, hub messenger.Hub) {
	var p interactionPayload
	if err := json.Unmarshal([]byte(form.Get("payload")), &p); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	if p.Type != "block_actions" || p.Container.Type != "message" || p.Team == nil || p.Team.ID == "" ||
		(p.User.TeamID != "" && p.User.TeamID != p.Team.ID) {
		w.WriteHeader(http.StatusOK) // nothing of fleet's
		return
	}
	for _, act := range p.Actions {
		name, ours := strings.CutPrefix(act.ActionID, actionPrefix)
		action := messenger.Action(name)
		if !ours || (action != messenger.Approve && action != messenger.Reject) {
			continue // "Open in fleet" is a link; Slack only wants its 200
		}
		if !hub.Click(messenger.Click{
			Who:       messenger.Member{WorkspaceID: p.Team.ID, MemberID: p.User.ID},
			Ref:       messenger.Ref{Place: p.Container.ChannelID, MessageID: p.Container.MessageTS, AppID: p.AppID},
			MessageID: act.Value,
			Action:    action,
		}) {
			// Slack marks the button as failed and the person can press again.
			http.Error(w, "fleet is restarting", http.StatusServiceUnavailable)
			return
		}
		break // one press, one action
	}
	w.WriteHeader(http.StatusOK)
}

// command answers the slash command, which is how a person proves from inside
// Slack that this Slack account is theirs. The answer is visible to them only.
func (a *App) command(w http.ResponseWriter, r *http.Request, form url.Values, hub messenger.Hub) {
	if form.Get("ssl_check") == "1" {
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replyWithin)
	defer cancel()
	ws, err := a.Workspace(ctx)
	if err != nil {
		http.Error(w, "fleet cannot reach Slack", http.StatusServiceUnavailable)
		return
	}
	who := messenger.Member{WorkspaceID: form.Get("team_id"), MemberID: form.Get("user_id"), Name: form.Get("user_name")}
	if who.WorkspaceID != ws.ID || !memberID.MatchString(who.MemberID) {
		http.Error(w, "this request is from another workspace", http.StatusForbidden)
		return
	}
	verb, rest, _ := strings.Cut(strings.TrimSpace(form.Get("text")), " ")
	var text string
	switch strings.ToLower(verb) {
	case "link":
		text = hub.Link(ctx, messenger.LinkAttempt{Member: who, Code: strings.TrimSpace(rest)})
	case "unlink":
		text = hub.Unlink(ctx, who)
	default:
		text = hub.Help()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	raw, _ := encodeJSON(map[string]string{"response_type": "ephemeral", "text": escape(visible(text))})
	_, _ = w.Write(raw)
}
