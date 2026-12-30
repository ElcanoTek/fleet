// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

// Package teamsapp is the Microsoft Teams messenger.Channel: it sends approval
// cards as Adaptive Cards in a person's own chat with the bot, updates them,
// and turns the activities Teams delivers into messenger.Click and link
// attempts (docs/TEAMS-APPROVALS.md). It knows Microsoft's formats, limits and
// tokens, and nothing about approvals, accounts or the store.
//
// The bot is a single-tenant Azure bot. Everything it says or accepts is in a
// personal chat of that one tenant.
package teamsapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	loginURL = "https://login.microsoftonline.com"
	// metadataURL names the keys Teams signs its requests with. Microsoft
	// documents it as static.
	metadataURL = "https://login.botframework.com/v1/.well-known/openidconfiguration"
	// serviceHost is where Teams takes messages in the public cloud. An activity
	// says where to answer it, and fleet sends its token there, so any other
	// host is refused.
	//
	// Microsoft's SDK for Python listed smba.onyx.prod.teams.trafficmanager.net
	// beside it for a week (microsoft/teams.py, pull requests 370 and 415). That
	// name does not resolve (December 2026), and one that is not in use could
	// become somebody else's, so it is not accepted.
	serviceHost = "smba.trafficmanager.net"
	tokenScope  = "https://api.botframework.com/.default" //nolint:gosec // G101: a public scope name, not a credential.

	// callTimeout bounds one request, connection included.
	callTimeout = 10 * time.Second
	maxResponse = 1 << 20
	// A token is replaced this long before it ends; until then a failed
	// replacement does no harm.
	tokenEarly = 5 * time.Minute
	// loginRetry is how long a failed sign-in is remembered.
	loginRetry        = 30 * time.Second
	defaultRetryAfter = 30 * time.Second
	maxRetryAfter     = time.Hour
)

// Config is the Azure bot's identity.
type Config struct {
	AppID        string
	TenantID     string
	ClientSecret string
	// APIURL replaces all of Microsoft's addresses in tests. Only a loopback
	// address is accepted (New).
	APIURL string
}

// Load reads the configuration from the environment.
func Load() Config {
	get := func(name string) string { return strings.TrimSpace(envreg.Get(name)) }
	return Config{
		AppID:        strings.ToLower(get("FLEET_TEAMS_APP_ID")),
		TenantID:     strings.ToLower(get("FLEET_TEAMS_TENANT_ID")),
		ClientSecret: get("FLEET_TEAMS_CLIENT_SECRET"),
		APIURL:       strings.TrimRight(get("FLEET_TEAMS_API_URL"), "/"),
	}
}

// ErrNotConfigured means none of the three values is set: the feature is off.
var ErrNotConfigured = errors.New("teams: not configured")

// App is a connected Teams bot. It implements messenger.Channel.
type App struct {
	appID, tenantID, secret string
	tokenURL                string
	// standIn is the tests' replacement for serviceHost, "" in production.
	standIn string
	client  *http.Client
	keys    *keyring
	now     func() time.Time

	mu sync.Mutex
	// paused says until when Teams asked fleet to leave a chat alone.
	paused map[string]time.Time
	// refusals is when each reason for a 401 was last logged.
	refusals map[string]time.Time

	// signIn is held by the one caller that is getting a token.
	signIn       chan struct{}
	token        string // guarded by mu, like the four below
	tokenRenewAt time.Time
	tokenEndsAt  time.Time
	loginErr     error
	loginErrTill time.Time
}

var _ messenger.Channel = (*App)(nil)

var guid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// New validates cfg. It makes no request.
func New(cfg Config) (*App, error) {
	if cfg.AppID == "" && cfg.TenantID == "" && cfg.ClientSecret == "" {
		return nil, ErrNotConfigured
	}
	if cfg.AppID == "" || cfg.TenantID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("teams: set all of FLEET_TEAMS_APP_ID, FLEET_TEAMS_TENANT_ID and FLEET_TEAMS_CLIENT_SECRET, or none")
	}
	if !guid.MatchString(cfg.AppID) || !guid.MatchString(cfg.TenantID) {
		return nil, errors.New("teams: FLEET_TEAMS_APP_ID and FLEET_TEAMS_TENANT_ID must be ids such as 00000000-0000-0000-0000-000000000000")
	}
	a := &App{
		appID: cfg.AppID, tenantID: cfg.TenantID, secret: cfg.ClientSecret,
		now:    time.Now,
		paused: map[string]time.Time{}, refusals: map[string]time.Time{},
		signIn: make(chan struct{}, 1),
		client: &http.Client{
			Timeout: callTimeout,
			// Credentials go to the named host only: a redirect is an answer,
			// never followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	login, metadata := loginURL, metadataURL
	if cfg.APIURL != "" {
		if err := loopbackOnly(cfg.APIURL); err != nil {
			return nil, err
		}
		a.standIn = cfg.APIURL
		login, metadata = cfg.APIURL+"/login", cfg.APIURL+"/botframework/openidconfiguration"
	}
	a.tokenURL = login + "/" + cfg.TenantID + "/oauth2/v2.0/token"
	a.keys = &keyring{metadataURL: metadata, client: a.client, now: func() time.Time { return a.now() }}
	return a, nil
}

// loopbackOnly accepts http(s)://<loopback IP>[:port][/path] and nothing else,
// so the override cannot send the client secret off this machine.
func loopbackOnly(raw string) error {
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return errors.New("teams: FLEET_TEAMS_API_URL is for tests on this machine and must be an http(s) URL with a loopback IP address, such as http://127.0.0.1:9999/teams")
}

// Name implements messenger.Channel.
func (a *App) Name() string { return "teams" }

// Label implements messenger.Channel.
func (a *App) Label() string { return "Microsoft Teams" }

// Command implements messenger.Channel: a plain message to the bot.
func (a *App) Command(text string) string { return text }

// Workspace implements messenger.Channel: the configured tenant, while fleet
// can sign in to it and has the keys to check what comes from Teams. Both are
// kept, so this asks Microsoft about once an hour; the worker's regular call is
// what keeps them fresh. The tenant's own name would need a directory
// permission, so the app's stands in for it.
func (a *App) Workspace(ctx context.Context) (messenger.Workspace, error) {
	if _, err := a.accessToken(ctx); err != nil {
		return messenger.Workspace{}, err
	}
	if !a.keys.ready(ctx) {
		return messenger.Workspace{}, &messenger.Error{Kind: messenger.Temporary, Code: "no_signing_keys"}
	}
	return messenger.Workspace{ID: a.tenantID, Name: a.Label()}, nil
}

// Send implements messenger.Channel. The address is the person's own chat with
// the bot, learned when they linked; anything else is refused here, so this can
// never post to a group or a channel.
func (a *App) Send(ctx context.Context, to messenger.Recipient, m messenger.Message) (messenger.Ref, error) {
	chat, ok := a.parseAddress(to.Address)
	if !ok || to.WorkspaceID != a.tenantID || !guid.MatchString(to.MemberID) {
		return messenger.Ref{}, &messenger.Error{Kind: messenger.Gone, Code: "not_a_personal_chat"}
	}
	id, err := a.post(ctx, chat, cardActivity(m))
	if err != nil {
		return messenger.Ref{}, err
	}
	return messenger.Ref{Place: chat.String(), MessageID: id, AppID: a.appID}, nil
}

// Update implements messenger.Channel.
func (a *App) Update(ctx context.Context, ref messenger.Ref, m messenger.Message) error {
	chat, ok := a.parseAddress(ref.Place)
	if !ok || !activityID.MatchString(ref.MessageID) {
		return &messenger.Error{Kind: messenger.Gone, Code: "not_a_personal_chat"}
	}
	return a.call(ctx, chat, http.MethodPut, chat.activities()+"/"+url.PathEscape(ref.MessageID), cardActivity(m), nil)
}

// post adds an activity to a chat and returns its id.
func (a *App) post(ctx context.Context, chat address, activity outgoing) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	if err := a.call(ctx, chat, http.MethodPost, chat.activities(), activity, &out); err != nil {
		return "", err
	}
	if !activityID.MatchString(out.ID) {
		return "", &messenger.Error{Kind: messenger.Temporary, Code: "no_message_ref"}
	}
	return out.ID, nil
}

// address is a personal chat: which service holds it, and its id there. It is
// stored as one string (Member.Address, Ref.Place), because an update needs
// both and neither can be derived.
type address struct{ service, conversation string }

func (c address) String() string { return c.service + " " + c.conversation }

func (c address) activities() string {
	return strings.TrimRight(c.service, "/") + "/v3/conversations/" + url.PathEscape(c.conversation) + "/activities"
}

var (
	conversationID = regexp.MustCompile(`^[A-Za-z0-9:_.=+/@-]{1,512}$`)
	activityID     = regexp.MustCompile(`^[A-Za-z0-9:_.=+/@-]{1,256}$`)
	servicePath    = regexp.MustCompile(`^/[A-Za-z0-9/_.-]*$`)
)

// newAddress checks both halves. A group chat's or channel's id starts with
// "19:"; a thread inside the personal chat is named by a suffix, and stands for
// the chat itself.
func (a *App) newAddress(service, conversation string) (address, bool) {
	conversation, _, _ = strings.Cut(conversation, ";")
	if !a.ownService(service) || !conversationID.MatchString(conversation) || strings.HasPrefix(conversation, "19:") {
		return address{}, false
	}
	return address{service, conversation}, true
}

// parseAddress reads a stored address, checking it as if it had just arrived.
func (a *App) parseAddress(s string) (address, bool) {
	service, conversation, _ := strings.Cut(s, " ")
	return a.newAddress(service, conversation)
}

// ownService reports whether fleet may send its token to raw.
func (a *App) ownService(raw string) bool {
	if len(raw) > 512 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		!servicePath.MatchString(u.Path) || strings.Contains(u.Path, "..") || strings.ContainsAny(raw, "# \\") {
		return false
	}
	if a.standIn != "" {
		return strings.HasPrefix(raw, a.standIn+"/")
	}
	return u.Scheme == "https" && u.Host == serviceHost
}

// call makes one request to the service that holds a chat. Every failure is a
// *messenger.Error whose text is safe to log.
func (a *App) call(ctx context.Context, chat address, method, target string, in, out any) error {
	if wait := a.pause(chat); wait > 0 {
		return &messenger.Error{Kind: messenger.Limited, Code: "ratelimited", RetryAfter: wait}
	}
	token, err := a.accessToken(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return &messenger.Error{Kind: messenger.Content, Code: "encode"}
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return &messenger.Error{Kind: messenger.Setup, Code: "request"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token)
	status, header, raw, err := a.do(req)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusUnauthorized:
		a.forgetToken(token) // revoked, perhaps: the next call signs in again
	case http.StatusTooManyRequests:
		// Teams limits a bot in each chat, and does not say when it means the
		// bot as a whole. So one busy chat does not silence the others.
		wait := a.retryAfter(header.Get("Retry-After"))
		a.setPause(chat, wait)
		return &messenger.Error{Kind: messenger.Limited, Code: "ratelimited", RetryAfter: wait}
	}
	if status < 200 || status > 299 {
		return serviceError(status, raw)
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return &messenger.Error{Kind: messenger.Temporary, Code: "bad_response"}
	}
	return nil
}

func (a *App) do(req *http.Request) (int, http.Header, []byte, error) {
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, nil, &messenger.Error{Kind: messenger.Temporary, Code: "network"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return 0, nil, nil, &messenger.Error{Kind: messenger.Temporary, Code: "bad_response"}
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// accessToken returns the bot's token, signing in when there is none or the
// one there is about to end. One caller signs in at a time and the others wait
// for it; a failure is remembered briefly.
func (a *App) accessToken(ctx context.Context) (string, error) {
	if token, done, err := a.keptToken(); done {
		return token, err
	}
	select {
	case a.signIn <- struct{}{}:
		defer func() { <-a.signIn }()
	case <-ctx.Done():
		return "", &messenger.Error{Kind: messenger.Temporary, Code: "network"}
	}
	if token, done, err := a.keptToken(); done {
		return token, err
	}
	token, lifetime, err := a.login(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if err != nil {
		if ctx.Err() == nil {
			a.loginErr, a.loginErrTill = err, now.Add(max(loginRetry, messenger.AsError(err).RetryAfter))
		}
		if a.token != "" && now.Before(a.tokenEndsAt) {
			return a.token, nil
		}
		return "", err
	}
	a.token, a.loginErr = token, nil
	a.tokenEndsAt = now.Add(lifetime)
	a.tokenRenewAt = now.Add(max(lifetime-tokenEarly, lifetime/2))
	return token, nil
}

// keptToken answers from memory; done is false when a sign-in is due.
func (a *App) keptToken() (token string, done bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	failed := a.loginErr != nil && now.Before(a.loginErrTill)
	switch {
	case a.token != "" && (now.Before(a.tokenRenewAt) || (failed && now.Before(a.tokenEndsAt))):
		return a.token, true, nil
	case failed:
		return "", true, a.loginErr
	}
	return "", false, nil
}

func (a *App) forgetToken(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token == token {
		a.token = ""
	}
}

// login gets a token for the bot with its client secret.
func (a *App) login(ctx context.Context) (string, time.Duration, error) {
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {a.appID}, "client_secret": {a.secret}, "scope": {tokenScope}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, &messenger.Error{Kind: messenger.Setup, Code: "request"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, header, raw, err := a.do(req)
	if err != nil {
		return "", 0, err
	}
	if status == http.StatusTooManyRequests { // this one is about the whole bot
		return "", 0, &messenger.Error{Kind: messenger.Limited, Code: "login_ratelimited", RetryAfter: a.retryAfter(header.Get("Retry-After"))}
	}
	var out struct {
		Token   string `json:"access_token"`
		Expires int64  `json:"expires_in"`
		Error   string `json:"error"`
	}
	bad := json.Unmarshal(raw, &out) != nil
	switch {
	case status == http.StatusOK && !bad && out.Token != "" && out.Expires > 0:
		return out.Token, time.Duration(min(out.Expires, 86400)) * time.Second, nil
	case status == http.StatusBadRequest || status == http.StatusUnauthorized:
		// invalid_client: a wrong or expired secret.
		return "", 0, &messenger.Error{Kind: messenger.Setup, Code: "login_" + safeCode(out.Error)}
	}
	return "", 0, &messenger.Error{Kind: messenger.Temporary, Code: fmt.Sprintf("login_http_%d", status)}
}

func (a *App) pause(chat address) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.paused[chat.String()].Sub(a.now())
}

func (a *App) setPause(chat address, d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	maps.DeleteFunc(a.paused, func(_ string, until time.Time) bool { return !until.After(now) })
	if until := now.Add(d); until.After(a.paused[chat.String()]) {
		a.paused[chat.String()] = until
	}
}

// retryAfter reads the header, seconds or an HTTP date.
func (a *App) retryAfter(header string) time.Duration {
	wait := time.Duration(0)
	if secs, err := strconv.Atoi(strings.TrimSpace(header)); err == nil {
		wait = time.Duration(min(secs, int(maxRetryAfter/time.Second))) * time.Second
	} else if at, err := http.ParseTime(header); err == nil {
		wait = at.Sub(a.now())
	}
	if wait <= 0 {
		return defaultRetryAfter
	}
	return min(wait, maxRetryAfter)
}

var errorCode = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

func safeCode(code string) string {
	if !errorCode.MatchString(code) {
		return "unknown"
	}
	return code
}

// serviceError sorts Teams' documented answers by what fleet should do. One it
// does not know is Temporary: retries are bounded, and a wrong guess the other
// way would leave buttons on a settled card.
func serviceError(status int, raw []byte) *messenger.Error {
	code := safeCode(serviceErrorCode(raw))
	kind := messenger.Temporary
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		kind = messenger.Content
	case http.StatusUnauthorized:
		kind = messenger.Setup
	case http.StatusNotFound:
		kind = messenger.Gone
	case http.StatusForbidden:
		switch code {
		case "BotDisabledByAdmin", "BotNotInConversationRoster", "ConversationBlockedByUser", "ForbiddenOperationException", "MessageWritesBlocked":
			kind = messenger.Gone // the app was blocked or removed
		case "InvalidBotApiHost", "NotEnoughPermissions":
			kind = messenger.Setup
		}
	}
	return &messenger.Error{Kind: kind, Code: fmt.Sprintf("http_%d_%s", status, code)}
}

// serviceErrorCode finds the code in either documented form:
// {"error":{"code":"…"}}, and {"errorCode":209,"message":"{\"subCode\":\"…\"}"}.
func serviceErrorCode(raw []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &e)
	if e.Error.Code != "" {
		return e.Error.Code
	}
	var inner struct {
		SubCode string `json:"subCode"`
	}
	_ = json.Unmarshal([]byte(e.Message), &inner)
	return inner.SubCode
}
