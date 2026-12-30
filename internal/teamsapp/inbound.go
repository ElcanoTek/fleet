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
		// Not cut short with the caller: reading the key list is rationed, and
		// a caller that hangs up must not waste the turn.
		service, ok := a.verify(context.WithoutCancel(r.Context()), r.Header)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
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
		var act activity
		if err := json.Unmarshal(body, &act); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if act.ChannelID != endorsement || act.ServiceURL != service {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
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
			http.Error(w, "this request is from another tenant", http.StatusForbidden)
			return
		}
		next(w, r, act)
	})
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
	personal := ok && act.Conversation.Type == "personal" && !act.Conversation.IsGroup && guid.MatchString(who.MemberID)
	switch {
	case act.Type == "invoke":
		a.press(w, act, who, chat, personal, hub)
	case personal && act.Type == "message" && strings.TrimSpace(act.Text) != "":
		a.answer(w, r, chat, func(ctx context.Context) string { return command(ctx, hub, who, act.Text) })
	case personal && act.Type == "installationUpdate" && act.Action == "add" && !act.ChannelData.Settings.BackgroundInstall:
		a.answer(w, r, chat, func(context.Context) string { return hub.Help() })
	default:
		w.WriteHeader(http.StatusOK)
	}
}

// press answers a button. Teams gives up after five seconds, so the press is
// handed over and decided afterwards; the message shows the result.
func (a *App) press(w http.ResponseWriter, act activity, who messenger.Member, chat address, personal bool, hub messenger.Hub) {
	if act.Name != "adaptiveCard/action" {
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
	if err != nil || !personal || v.Trigger == "automatic" || !ours || (action != messenger.Approve && action != messenger.Reject) ||
		!activityID.MatchString(act.ReplyToID) {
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
