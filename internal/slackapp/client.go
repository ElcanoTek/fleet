// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

// Package slackapp is the Slack messenger.Channel: it posts approval cards as
// direct messages, updates them, and turns Slack's signed button and
// slash-command requests into messenger.Click and link attempts
// (docs/SLACK-APPROVALS.md). It knows Slack's API, limits and formats, and
// nothing about approvals, accounts or the store.
//
// It uses two bot scopes, chat:write and commands, and three API methods:
// auth.test, chat.postMessage and chat.update. Requests go to one fixed host.
package slackapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/messenger"
)

const (
	apiURL = "https://slack.com/api"
	// callTimeout bounds one API call, connection included.
	callTimeout = 10 * time.Second
	// maxResponse bounds what is read of an answer. chat.postMessage echoes the
	// message, which is itself bounded (maxBlocksText).
	maxResponse = 1 << 20
	// defaultRetryAfter is used for a 429 that names no time; maxRetryAfter
	// bounds one that names a silly one.
	defaultRetryAfter = 30 * time.Second
	maxRetryAfter     = time.Hour
	// workspaceRetry is how long a failed auth.test is remembered.
	workspaceRetry = 30 * time.Second
)

// Config is the Slack app's credentials.
type Config struct {
	BotToken      string
	SigningSecret string
	// APIURL replaces Slack's API address in tests. Only a loopback address is
	// accepted (New).
	APIURL string
}

// Load reads the configuration from the environment.
func Load() Config {
	return Config{
		BotToken:      strings.TrimSpace(envreg.Get("FLEET_SLACK_BOT_TOKEN")),
		SigningSecret: strings.TrimSpace(envreg.Get("FLEET_SLACK_SIGNING_SECRET")),
		APIURL:        strings.TrimRight(strings.TrimSpace(envreg.Get("FLEET_SLACK_API_URL")), "/"),
	}
}

// ErrNotConfigured means neither credential is set: the feature is off.
var ErrNotConfigured = errors.New("slack: not configured")

// App is a connected Slack app. It implements messenger.Channel.
type App struct {
	token  string
	secret string
	base   string
	client *http.Client
	now    func() time.Time

	mu          sync.Mutex
	pausedUntil time.Time
	workspace   messenger.Workspace
	wsErr       error
	wsErrUntil  time.Time
}

var _ messenger.Channel = (*App)(nil)

// New validates cfg. It makes no request.
func New(cfg Config) (*App, error) {
	if cfg.BotToken == "" && cfg.SigningSecret == "" {
		return nil, ErrNotConfigured
	}
	if cfg.BotToken == "" || cfg.SigningSecret == "" {
		return nil, errors.New("slack: set both FLEET_SLACK_BOT_TOKEN and FLEET_SLACK_SIGNING_SECRET, or neither")
	}
	base := apiURL
	if cfg.APIURL != "" {
		if err := loopbackOnly(cfg.APIURL); err != nil {
			return nil, err
		}
		base = cfg.APIURL
	}
	return &App{
		token:  cfg.BotToken,
		secret: cfg.SigningSecret,
		base:   base,
		now:    time.Now,
		client: &http.Client{
			Timeout: callTimeout,
			// The credential goes to the one host only: a redirect is an
			// answer, never followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// loopbackOnly accepts http(s)://<loopback IP>[:port][/path] and nothing else,
// so the override cannot send the bot token off this machine.
func loopbackOnly(raw string) error {
	refuse := errors.New("slack: FLEET_SLACK_API_URL is for tests on this machine and must be an http(s) URL with a loopback IP address, such as http://127.0.0.1:9999/api")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return refuse
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return refuse
	}
	return nil
}

// Name implements messenger.Channel.
func (a *App) Name() string { return "slack" }

// Label implements messenger.Channel.
func (a *App) Label() string { return "Slack" }

// Command implements messenger.Channel. The command's name is set in the app
// manifest (docs/SLACK-APPROVALS.md).
func (a *App) Command(text string) string { return "/fleet " + text }

// Workspace implements messenger.Channel: the workspace the bot token was
// issued for, from auth.test. A failure is remembered briefly so a burst of
// callers makes one request.
func (a *App) Workspace(ctx context.Context) (messenger.Workspace, error) {
	a.mu.Lock()
	ws, err, until := a.workspace, a.wsErr, a.wsErrUntil
	a.mu.Unlock()
	if ws.ID != "" {
		return ws, nil
	}
	if err != nil && a.now().Before(until) {
		return messenger.Workspace{}, err
	}
	var out struct {
		TeamID string `json:"team_id"`
		Team   string `json:"team"`
	}
	err = a.call(ctx, "auth.test", struct{}{}, &out)
	if err == nil && out.TeamID == "" {
		err = &messenger.Error{Kind: messenger.Setup, Code: "no_team"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			a.wsErr, a.wsErrUntil = err, a.now().Add(workspaceRetry)
		}
		return messenger.Workspace{}, err
	}
	a.workspace, a.wsErr = messenger.Workspace{ID: out.TeamID, Name: out.Team}, nil
	return a.workspace, nil
}

// Send implements messenger.Channel. The channel argument of chat.postMessage
// is the member's own id, which Slack resolves to the direct message with the
// bot; anything else is refused here, so this can never post to a channel.
func (a *App) Send(ctx context.Context, to messenger.Recipient, m messenger.Message) (messenger.Ref, error) {
	if !memberID.MatchString(to.MemberID) {
		return messenger.Ref{}, &messenger.Error{Kind: messenger.Gone, Code: "not_a_member_id"}
	}
	var out struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
		Message struct {
			AppID string `json:"app_id"`
		} `json:"message"`
	}
	if err := a.call(ctx, "chat.postMessage", a.payload(to.MemberID, "", m), &out); err != nil {
		return messenger.Ref{}, err
	}
	if out.Channel == "" || out.TS == "" {
		return messenger.Ref{}, &messenger.Error{Kind: messenger.Temporary, Code: "no_message_ref"}
	}
	return messenger.Ref{Place: out.Channel, MessageID: out.TS, AppID: out.Message.AppID}, nil
}

// Update implements messenger.Channel.
func (a *App) Update(ctx context.Context, ref messenger.Ref, m messenger.Message) error {
	return a.call(ctx, "chat.update", a.payload(ref.Place, ref.MessageID, m), nil)
}

type outgoing struct {
	Channel     string  `json:"channel"`
	TS          string  `json:"ts,omitempty"`
	Text        string  `json:"text"`
	Blocks      []block `json:"blocks"`
	Parse       string  `json:"parse"`
	LinkNames   bool    `json:"link_names"`
	UnfurlLinks bool    `json:"unfurl_links"`
	UnfurlMedia bool    `json:"unfurl_media"`
}

func (a *App) payload(channel, ts string, m messenger.Message) outgoing {
	notice := m.Notice
	if m.Outcome != "" {
		notice = m.Outcome
	}
	// Text is what a notification and a screen reader show in place of the
	// blocks. It carries no request content.
	return outgoing{Channel: channel, TS: ts, Text: escape(visible(oneLine(notice))), Blocks: render(m), Parse: "none"}
}

// call makes one API request. Every failure is a *messenger.Error whose text
// is safe to log.
func (a *App) call(ctx context.Context, method string, in, out any) error {
	if wait := a.pause(); wait > 0 {
		return &messenger.Error{Kind: messenger.Limited, Code: "ratelimited", RetryAfter: wait}
	}
	body, err := encodeJSON(in)
	if err != nil {
		return &messenger.Error{Kind: messenger.Content, Code: "encode"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/"+method, bytes.NewReader(body))
	if err != nil {
		return &messenger.Error{Kind: messenger.Setup, Code: "request"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.client.Do(req)
	if err != nil {
		return &messenger.Error{Kind: messenger.Temporary, Code: "network"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		wait := retryAfter(resp.Header.Get("Retry-After"))
		a.setPause(wait)
		return &messenger.Error{Kind: messenger.Limited, Code: "ratelimited", RetryAfter: wait}
	}
	if resp.StatusCode != http.StatusOK {
		return &messenger.Error{Kind: messenger.Temporary, Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return &messenger.Error{Kind: messenger.Temporary, Code: "bad_response"}
	}
	var head struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &head) != nil {
		return &messenger.Error{Kind: messenger.Temporary, Code: "bad_response"}
	}
	if !head.OK {
		return apiError(head.Error)
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return &messenger.Error{Kind: messenger.Temporary, Code: "bad_response"}
	}
	return nil
}

func (a *App) pause() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pausedUntil.Sub(a.now())
}

func (a *App) setPause(d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if until := a.now().Add(d); until.After(a.pausedUntil) {
		a.pausedUntil = until
	}
}

func retryAfter(header string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || secs <= 0 {
		return defaultRetryAfter
	}
	return min(time.Duration(secs)*time.Second, maxRetryAfter)
}

var (
	// memberID is a Slack user id: U… or, on Enterprise Grid, W….
	memberID  = regexp.MustCompile(`^[UW][A-Z0-9]{2,30}$`)
	errorCode = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
)

// apiError sorts Slack's documented error codes by what fleet should do. An
// unknown one is Temporary: retries are bounded, and a wrong guess the other
// way would leave buttons on a settled card.
func apiError(code string) *messenger.Error {
	if !errorCode.MatchString(code) {
		code = "unknown"
	}
	kind := messenger.Temporary
	switch code {
	case "ratelimited", "rate_limited":
		return &messenger.Error{Kind: messenger.Limited, Code: code, RetryAfter: defaultRetryAfter}
	case "invalid_blocks", "invalid_blocks_format", "msg_blocks_too_long", "msg_too_long", "no_text",
		"markdown_text_conflict", "too_many_attachments":
		kind = messenger.Content
	case "channel_not_found", "message_not_found", "cant_update_message", "edit_window_closed", "is_archived",
		"is_inactive", "user_not_found", "user_disabled", "cannot_dm_bot", "messages_tab_disabled", "not_in_channel",
		"restricted_action":
		kind = messenger.Gone
	case "invalid_auth", "not_authed", "account_inactive", "token_revoked", "token_expired", "missing_scope",
		"no_permission", "not_allowed_token_type", "access_denied", "ekm_access_denied", "org_login_required",
		"team_access_not_granted", "enterprise_is_restricted", "deprecated_endpoint", "method_deprecated":
		kind = messenger.Setup
	}
	return &messenger.Error{Kind: kind, Code: code}
}

// encodeJSON is json.Marshal without Go's HTML escaping, which would make the
// size fleet measures differ from the text Slack counts.
func encodeJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
