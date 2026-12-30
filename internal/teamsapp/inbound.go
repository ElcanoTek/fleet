// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package teamsapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/safe"
)

const (
	verbPrefix = "fleet_"
	// maxInbound caps a request body. Teams' own limit on a message is about
	// 100 KB.
	maxInbound = 512 << 10
	// answerWithin bounds what a message to the bot sets off. Teams has its
	// answer by then.
	answerWithin = 20 * time.Second
	refusalEvery = time.Minute
)

// Routes implements messenger.Channel: the bot's one messaging endpoint.
func (a *App) Routes(hub messenger.Hub) []messenger.Route {
	return []messenger.Route{{Path: "messages", Handler: a.verified(func(w http.ResponseWriter, r *http.Request, act activity) { a.receive(w, r, act, hub) })}}
}

// activity is what fleet reads of a Bot Framework activity.
type activity struct {
	Type       string `json:"type"`
	Name       string `json:"name"`
	Action     string `json:"action"`
	ChannelID  string `json:"channelId"`
	ServiceURL string `json:"serviceUrl"`
	ReplyToID  string `json:"replyToId"`
	Text       string `json:"text"`
	From       struct {
		Name        string `json:"name"`
		AADObjectID string `json:"aadObjectId"`
	} `json:"from"`
	Conversation struct {
		ID       string `json:"id"`
		Type     string `json:"conversationType"`
		TenantID string `json:"tenantId"`
		IsGroup  bool   `json:"isGroup"`
	} `json:"conversation"`
	ChannelData struct {
		Tenant struct {
			ID string `json:"id"`
		} `json:"tenant"`
		Settings struct {
			BackgroundInstall bool `json:"backgroundInstall"`
		} `json:"settings"`
	} `json:"channelData"`
	Value json.RawMessage `json:"value"`
}

// verified admits an activity Teams signed for this bot and this tenant: a POST
// whose token passes verify, of bounded size, from the channel the key speaks
// for, naming the service address the token names. That address must be one of
// Teams' own, because answers carry fleet's token there.
func (a *App) verified(next func(http.ResponseWriter, *http.Request, activity)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		service, wrong := a.verify(r.Context(), r.Header)
		if wrong != "" {
			a.refuse(w, r, wrong)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInbound))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				ignored(r.Context(), "too_large")
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			ignored(r.Context(), "unreadable_body")
			http.Error(w, "could not read request body", http.StatusBadRequest)
			return
		}
		var act activity
		if err := json.Unmarshal(body, &act); err != nil {
			ignored(r.Context(), "unreadable_body")
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if act.ChannelID != endorsement {
			a.refuse(w, r, "another_channel")
			return
		}
		if act.ServiceURL != service {
			a.refuse(w, r, "another_service_address")
			return
		}
		if !a.ownService(service) {
			host := ""
			if u, err := url.Parse(service); err == nil {
				host = u.Host
			}
			logging.From(r.Context()).Warn("teams: refused a request that names an unknown service address", "host", safe.LogSafe(host))
			http.Error(w, "unknown service address", http.StatusForbidden)
			return
		}
		if !a.ownTenant(act) {
			ignored(r.Context(), "another_tenant")
			http.Error(w, "this request is from another tenant", http.StatusForbidden)
			return
		}
		next(w, r, act)
	})
}

// refuse answers 401 and logs why, each reason at most once a minute: anybody
// can send a request with no good token. The reasons are fixed words.
func (a *App) refuse(w http.ResponseWriter, r *http.Request, reason string) {
	a.mu.Lock()
	now := a.now()
	quiet := now.Sub(a.refusals[reason]) < refusalEvery
	if !quiet {
		a.refusals[reason] = now
	}
	a.mu.Unlock()
	if !quiet {
		logging.From(r.Context()).Warn("teams: refused a request whose token does not check out", "reason", reason)
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// ignored logs that a request Teams signed was not acted on. reason is a fixed
// word, and nothing of the request is logged.
func ignored(ctx context.Context, reason string) {
	logging.From(ctx).Info("teams: ignored a request", "reason", reason)
}

// ownTenant reports whether the activity names the configured tenant, and no
// other.
func (a *App) ownTenant(act activity) bool {
	named := false
	for _, id := range []string{act.ChannelData.Tenant.ID, act.Conversation.TenantID} {
		if id == "" {
			continue
		}
		if !strings.EqualFold(id, a.tenantID) {
			return false
		}
		named = true
	}
	return named
}

// receive sorts a verified activity. Only what one person does in their own
// chat with the bot means anything; the rest is acknowledged and ignored.
func (a *App) receive(w http.ResponseWriter, r *http.Request, act activity, hub messenger.Hub) {
	chat, ok := a.newAddress(act.ServiceURL, act.Conversation.ID)
	who := messenger.Member{
		WorkspaceID: a.tenantID, MemberID: strings.ToLower(act.From.AADObjectID), Name: act.From.Name, Address: chat.String(),
	}
	wrong := ""
	switch {
	case !ok || act.Conversation.Type != "personal" || act.Conversation.IsGroup:
		wrong = "not_a_personal_chat"
	case !guid.MatchString(who.MemberID):
		wrong = "no_person"
	}
	personal := wrong == ""
	switch {
	case act.Type == "invoke":
		a.press(w, r, act, who, chat, wrong, hub)
	case personal && act.Type == "message" && strings.TrimSpace(act.Text) != "":
		a.answer(w, r, chat, func(ctx context.Context) string { return command(ctx, hub, who, act.Text) })
	case personal && act.Type == "installationUpdate" && act.Action == "add" && !act.ChannelData.Settings.BackgroundInstall:
		a.answer(w, r, chat, func(context.Context) string { return hub.Help() })
	default:
		if personal {
			wrong = "nothing_to_do" // an edit, a reaction, a removal, …
		}
		ignored(r.Context(), wrong)
		w.WriteHeader(http.StatusOK)
	}
}

// press answers a button. Teams waits for the answer and what was approved may
// run for minutes, so the press is handed over and decided afterwards; the
// message shows the result. wrong is why the sender may not press, if so.
func (a *App) press(w http.ResponseWriter, r *http.Request, act activity, who messenger.Member, chat address, wrong string, hub messenger.Hub) {
	if act.Name != "adaptiveCard/action" {
		ignored(r.Context(), "another_invoke")
		http.Error(w, "not implemented", http.StatusNotImplemented)
		return
	}
	var v struct {
		// Trigger is "automatic" for a card that refreshes itself, which
		// fleet's do not: nobody pressed anything.
		Trigger string `json:"trigger"`
		Action  struct {
			Verb string     `json:"verb"`
			Data buttonData `json:"data"`
		} `json:"action"`
	}
	err := json.Unmarshal(act.Value, &v)
	name, ours := strings.CutPrefix(v.Action.Verb, verbPrefix)
	action := messenger.Action(name)
	switch {
	case wrong != "":
	case v.Trigger == "automatic":
		wrong = "nobody_pressed"
	case err != nil || !ours || (action != messenger.Approve && action != messenger.Reject):
		wrong = "another_button"
	case !activityID.MatchString(act.ReplyToID):
		wrong = "reply_to_id"
	}
	if wrong != "" {
		ignored(r.Context(), wrong)
		writeInvoke(w, http.StatusBadRequest, "application/vnd.microsoft.error", map[string]string{"code": "BadRequest", "message": "This button does nothing here."})
		return
	}
	if !hub.Click(messenger.Click{
		Who:       messenger.Member{WorkspaceID: who.WorkspaceID, MemberID: who.MemberID},
		Ref:       messenger.Ref{Place: chat.String(), MessageID: act.ReplyToID, AppID: a.appID},
		MessageID: v.Action.Data.ID,
		Action:    action,
	}) {
		// Teams says the app could not be reached and the person can press again.
		http.Error(w, "fleet is restarting", http.StatusServiceUnavailable)
		return
	}
	writeInvoke(w, http.StatusOK, "application/vnd.microsoft.activity.message", messenger.Text(v.Action.Data.Language, "received"))
}

// writeInvoke writes the body Teams requires on every answer to a button.
func writeInvoke(w http.ResponseWriter, status int, kind string, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"statusCode": status, "type": kind, "value": value})
}

// answer acknowledges a message to the bot at once and then sends what say
// returns to the same chat. Teams shows nothing of the HTTP response.
func (a *App) answer(w http.ResponseWriter, r *http.Request, chat address, say func(context.Context) string) {
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
	_ = http.NewResponseController(w).Flush() // where it cannot, Teams waits a little longer

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), answerWithin)
	defer cancel()
	if _, err := a.post(ctx, chat, textActivity(say(ctx))); err != nil {
		logging.From(ctx).Warn("teams: could not answer a message to the bot", "code", messenger.AsError(err).Code)
	}
}

// command is what a person types to the bot: how they prove from inside Teams
// that this Teams account is theirs.
func command(ctx context.Context, hub messenger.Hub, who messenger.Member, text string) string {
	words := strings.Fields(text)
	switch strings.ToLower(words[0]) {
	case "link":
		return hub.Link(ctx, messenger.LinkAttempt{Member: who, Code: strings.Join(words[1:], " ")})
	case "unlink":
		return hub.Unlink(ctx, who)
	}
	return hub.Help()
}
