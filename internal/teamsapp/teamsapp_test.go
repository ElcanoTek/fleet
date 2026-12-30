// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package teamsapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/messenger"
)

const (
	testApp    = "11111111-2222-3333-4444-555555555555"
	testTenant = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	testMember = "99999999-8888-7777-6666-555555555555"
	testSecret = "placeholder-client-secret"
	testChat   = "a:1personal-chat_id"
)

var testKeys = sync.OnceValue(func() (out [3]*rsa.PrivateKey) {
	for i := range out {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		out[i] = key
	}
	return out
})

func jwk(kid string, key *rsa.PrivateKey, endorsements ...string) map[string]any {
	b64 := base64.RawURLEncoding.EncodeToString
	return map[string]any{"kty": "RSA", "use": "sig", "kid": kid, "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()), "endorsements": endorsements}
}

type sentCall struct{ method, path, auth, body string }

// microsoft stands in for the three services fleet talks to.
type microsoft struct {
	*httptest.Server
	mu       sync.Mutex
	keys     []map[string]any
	keyReads int
	holdKeys chan struct{} // when set, the key list is answered once it is closed
	logins   []string
	lifetime int
	loginBad int // a status to answer sign-ins with
	calls    []sentCall
	// reply answers a call to the conversation service; nil accepts it.
	reply func(w http.ResponseWriter, r *http.Request) bool
}

func newMicrosoft(t *testing.T) *microsoft {
	t.Helper()
	ms := &microsoft{lifetime: 3600, keys: []map[string]any{
		jwk("teams-key", testKeys()[0], "msteams", "skype"), jwk("other-channel", testKeys()[1], "webchat"),
	}}
	ms.Server = httptest.NewServer(http.HandlerFunc(ms.serve))
	t.Cleanup(ms.Close)
	return ms
}

func (ms *microsoft) reads() int { ms.mu.Lock(); defer ms.mu.Unlock(); return ms.keyReads }

// fakeClock stops a's clock and returns what moves it on.
func (a *App) fakeClock() (pass func(time.Duration)) {
	var mu sync.Mutex
	now := time.Now()
	a.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
}

func (ms *microsoft) serve(w http.ResponseWriter, r *http.Request) {
	if ms.holdKeys != nil && r.URL.Path == "/botframework/keys" {
		<-ms.holdKeys
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/botframework/openidconfiguration":
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": tokenIssuer, "jwks_uri": ms.URL + "/botframework/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	case "/botframework/keys":
		ms.keyReads++
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": ms.keys})
	case "/login/" + testTenant + "/oauth2/v2.0/token":
		ms.logins = append(ms.logins, string(raw))
		if ms.loginBad != 0 {
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(ms.loginBad)
			_, _ = io.WriteString(w, `{"error":"invalid_client","error_description":"placeholder-client-secret is wrong"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "expires_in": ms.lifetime, "access_token": "token-" + string(rune('0'+len(ms.logins)))})
	default:
		ms.calls = append(ms.calls, sentCall{r.Method, r.URL.EscapedPath(), r.Header.Get("Authorization"), string(raw)})
		if ms.reply == nil || !ms.reply(w, r) {
			_, _ = io.WriteString(w, `{"id":"1700000000001"}`)
		}
	}
}

func (ms *microsoft) app(t *testing.T) *App {
	t.Helper()
	a, err := New(Config{AppID: testApp, TenantID: testTenant, ClientSecret: testSecret, APIURL: ms.URL})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (ms *microsoft) service() string { return ms.URL + "/service/" }

func (ms *microsoft) person() messenger.Recipient {
	return messenger.Recipient{WorkspaceID: testTenant, MemberID: testMember, Address: ms.service() + " " + testChat}
}

// ── Configuration ──

// The feature is on only with all three values, and the address override cannot
// carry the secret off the machine.
func TestNew(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("nothing set: %v", err)
	}
	whole := Config{AppID: testApp, TenantID: testTenant, ClientSecret: "x"}
	for name, change := range map[string]func(*Config){
		"no app id": func(c *Config) { c.AppID = "" }, "no tenant": func(c *Config) { c.TenantID = "" }, "no secret": func(c *Config) { c.ClientSecret = "" },
		"a name for a tenant": func(c *Config) { c.TenantID = "contoso.example" }, "a path in the tenant": func(c *Config) { c.TenantID = testTenant + "/../x" },
		"an app id that is none": func(c *Config) { c.AppID = "fleet" },
	} {
		cfg := whole
		change(&cfg)
		if _, err := New(cfg); err == nil || errors.Is(err, ErrNotConfigured) {
			t.Errorf("%s must be an error the operator sees, got %v", name, err)
		}
	}
	a, err := New(whole)
	if err != nil || a.tokenURL != "https://login.microsoftonline.com/"+testTenant+"/oauth2/v2.0/token" || a.keys.metadataURL != metadataURL {
		t.Fatalf("%+v, %v", a, err)
	}
	for _, u := range []string{"https://example.com", "http://localhost:1", "http://10.0.0.1", "http://127.0.0.1.example.com/", "http://u@127.0.0.1/", "ftp://127.0.0.1/", "http://169.254.169.254/"} {
		cfg := whole
		cfg.APIURL = u
		if _, err := New(cfg); err == nil {
			t.Errorf("override %s was accepted", u)
		}
	}
}

// fleet sends its token to the address an activity names, so only Teams' own
// is good.
func TestOwnService(t *testing.T) {
	t.Parallel()
	a, err := New(Config{AppID: testApp, TenantID: testTenant, ClientSecret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"https://smba.trafficmanager.net/teams/", "https://smba.trafficmanager.net/amer/", "https://smba.trafficmanager.net/emea/" + testTenant + "/", "https://smba.trafficmanager.net/amer-client-ss.msg/"} {
		if !a.ownService(ok) {
			t.Errorf("%s was refused", ok)
		}
	}
	for _, bad := range []string{
		"", "http://smba.trafficmanager.net/teams/", "https://smba.trafficmanager.net.example.com/teams/", "https://example.trafficmanager.net/teams/",
		"https://example.com/smba.trafficmanager.net/", "https://smba.trafficmanager.net@example.com/", "https://u:p@smba.trafficmanager.net/teams/",
		"https://smba.trafficmanager.net:8443/teams/", "https://SMBA.trafficmanager.net:443/teams/", "https://smba.trafficmanager.net/teams/?to=x", "https://smba.trafficmanager.net/teams/#x",
		"https://smba.trafficmanager.net/teams/../x", "https://smba.trafficmanager.net/%2e%2e/", "https://smba.trafficmanager.net\\@example.com/", "https://127.0.0.1/teams/", "//smba.trafficmanager.net/teams/",
		"https://smba.onyx.prod.teams.trafficmanager.net/teams/", // see serviceHost
	} {
		if a.ownService(bad) {
			t.Errorf("%s was accepted", bad)
		}
	}
	// In a test the stand-in replaces the real host; it is not added to it.
	ms := newMicrosoft(t)
	if b := ms.app(t); b.ownService("https://smba.trafficmanager.net/teams/") || b.ownService(ms.URL+"0/service/") || !b.ownService(ms.service()) {
		t.Error("the override must accept the stand-in only")
	}
}

// ── Sending ──

// Only a person's own chat with the bot can be written to.
func TestSendGoesToAPersonalChatOnly(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a := ms.app(t)
	for name, change := range map[string]func(*messenger.Recipient){
		"a group chat":     func(r *messenger.Recipient) { r.Address = ms.service() + " 19:abc@thread.v2" },
		"another host":     func(r *messenger.Recipient) { r.Address = "https://example.com/ " + testChat },
		"no address":       func(r *messenger.Recipient) { r.Address = "" },
		"a path in the id": func(r *messenger.Recipient) { r.Address = ms.service() + " a:1?x=y" },
		"another tenant":   func(r *messenger.Recipient) { r.WorkspaceID = testApp },
		"nobody":           func(r *messenger.Recipient) { r.MemberID = "" },
	} {
		to := ms.person()
		change(&to)
		if _, err := a.Send(t.Context(), to, messenger.Message{}); messenger.AsError(err).Kind != messenger.Gone {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(ms.calls)+len(ms.logins) != 0 {
		t.Fatalf("a refused recipient caused a request: %+v", ms.calls)
	}
	ref, err := a.Send(t.Context(), ms.person(), messenger.Message{ID: "m", Title: "t", Notice: "n"})
	if err != nil || ref != (messenger.Ref{Place: ms.service() + " " + testChat, MessageID: "1700000000001", AppID: testApp}) {
		t.Fatalf("%+v, %v", ref, err)
	}
	if c := ms.calls[0]; c.method != "POST" || c.path != "/service/v3/conversations/a:1personal-chat_id/activities" || c.auth != "Bearer token-1" {
		t.Fatalf("%+v", c)
	}
	if err := a.Update(t.Context(), ref, messenger.Message{ID: "m", Title: "t", Outcome: "done"}); err != nil {
		t.Fatal(err)
	}
	if c := ms.calls[1]; c.method != "PUT" || !strings.HasSuffix(c.path, "/activities/1700000000001") {
		t.Fatalf("%+v", c)
	}
	for _, place := range []string{"https://example.com/ " + testChat, "", ms.service() + " 19:abc@thread.v2"} {
		if err := a.Update(t.Context(), messenger.Ref{Place: place, MessageID: "1"}, messenger.Message{}); messenger.AsError(err).Kind != messenger.Gone {
			t.Errorf("update at %q: %v", place, err)
		}
	}
}

// One sign-in serves everybody until shortly before the token ends.
func TestTokenIsKept(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a := ms.app(t)
	pass := a.fakeClock()
	get := func() string {
		token, err := a.accessToken(t.Context())
		if err != nil {
			t.Error(err)
		}
		return token
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { get() })
	}
	wg.Wait()
	pass(50 * time.Minute)
	if get() != "token-1" || len(ms.logins) != 1 {
		t.Fatalf("%d sign-ins", len(ms.logins))
	}
	for _, part := range []string{"grant_type=client_credentials", "client_id=" + testApp, "scope=https%3A%2F%2Fapi.botframework.com%2F.default"} {
		if !strings.Contains(ms.logins[0], part) {
			t.Errorf("sign-in without %s", part)
		}
	}
	// Microsoft's sign-in is down: the old token serves until it ends, and
	// fleet does not hammer.
	pass(6 * time.Minute)
	ms.loginBad = 503
	if first, second := get(), get(); first != "token-1" || second != "token-1" || len(ms.logins) != 2 {
		t.Fatalf("%d sign-ins", len(ms.logins))
	}
	pass(5 * time.Minute)
	if _, err := a.accessToken(t.Context()); messenger.AsError(err).Kind != messenger.Temporary {
		t.Fatalf("an ended token was used: %v", err)
	}
	ms.loginBad = 0
	pass(time.Minute)
	if get() != "token-4" {
		t.Error("no new token")
	}
}

// A wrong secret is the operator's to fix, and nothing of the answer that could
// carry it is kept.
func TestWrongSecret(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	ms.loginBad = 401
	a := ms.app(t)
	_, err := a.Workspace(t.Context())
	if e := messenger.AsError(err); e.Kind != messenger.Setup || e.Code != "login_invalid_client" || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("%v", err)
	}
	ms.loginBad = 0
	b := ms.app(t)
	if ws, err := b.Workspace(t.Context()); err != nil || ws.ID != testTenant {
		t.Fatalf("%+v, %v", ws, err)
	}
}

// Neither the secret nor the token follows a redirect, or outlives a refusal.
func TestCredentialsStayWithTheirHost(t *testing.T) {
	t.Parallel()
	followed := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	ms := newMicrosoft(t)
	ms.reply = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		return true
	}
	a := ms.app(t)
	if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); messenger.AsError(err).Code != "http_307_unknown" || followed {
		t.Fatalf("err %v, followed %v", err, followed)
	}
	ms.reply = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(401); return true }
	if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); messenger.AsError(err).Kind != messenger.Setup {
		t.Fatal(err)
	}
	ms.reply = nil
	if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); err != nil || ms.calls[2].auth != "Bearer token-2" {
		t.Fatalf("a refused token was used again: %v", err)
	}
}

// Teams' documented answers, by what they mean for the message.
func TestServiceErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		body   string
		kind   messenger.ErrorKind
		code   string
	}{
		{403, `{"error":{"code":"ConversationBlockedByUser","message":"secret words"}}`, messenger.Gone, "http_403_ConversationBlockedByUser"},
		{403, `{"error":{"code":"BotNotInConversationRoster"}}`, messenger.Gone, "http_403_BotNotInConversationRoster"},
		{403, `{"errorCode":209,"message":"{\n  \"subCode\": \"MessageWritesBlocked\",\n  \"details\": \"Thread is blocked from message writes.\"\n}"}`, messenger.Gone, "http_403_MessageWritesBlocked"},
		{403, `{"error":{"code":"InvalidBotApiHost"}}`, messenger.Setup, "http_403_InvalidBotApiHost"},
		{403, `<html>`, messenger.Temporary, "http_403_unknown"},
		{404, `{"error":{"code":"ActivityNotFoundInConversation"}}`, messenger.Gone, "http_404_ActivityNotFoundInConversation"},
		{413, `{"error":{"code":"MessageSizeTooBig"}}`, messenger.Content, "http_413_MessageSizeTooBig"},
		{400, `{"error":{"code":"Bad Argument"}}`, messenger.Content, "http_400_unknown"},
		{412, `{"error":{"code":"PreconditionFailed"}}`, messenger.Temporary, "http_412_PreconditionFailed"},
		{502, ``, messenger.Temporary, "http_502_unknown"},
	} {
		if e := serviceError(c.status, []byte(c.body)); e.Kind != c.kind || e.Code != c.code {
			t.Errorf("%d %s: %+v", c.status, c.body, e)
		}
	}
}

// A 429 stops every call for as long as Teams asked, in either form.
func TestCallHonoursRetryAfter(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a := ms.app(t)
	now := time.Now().Truncate(time.Second).UTC()
	a.now = func() time.Time { return now }
	for header, want := range map[string]time.Duration{"7": 7 * time.Second, now.Add(9 * time.Second).Format(http.TimeFormat): 9 * time.Second, "": defaultRetryAfter, "-1": defaultRetryAfter, "9999999999": maxRetryAfter} {
		if got := a.retryAfter(header); got != want {
			t.Errorf("Retry-After %q: %v, want %v", header, got, want)
		}
	}
	ms.reply = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
		return true
	}
	for range 2 {
		if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); messenger.AsError(err).Kind != messenger.Limited || messenger.AsError(err).RetryAfter != 7*time.Second {
			t.Fatal(err)
		}
	}
	if len(ms.calls) != 1 {
		t.Fatalf("%d calls while limited, want 1", len(ms.calls))
	}
	// The limit is that chat's: everybody else still gets their messages.
	ms.reply = nil
	other := ms.person()
	other.Address += "-of-somebody-else"
	if _, err := a.Send(t.Context(), other, messenger.Message{}); err != nil {
		t.Fatalf("one busy chat held back another: %v", err)
	}
	now = now.Add(7 * time.Second)
	if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); err != nil {
		t.Fatalf("after the wait: %v", err)
	}
}

// Microsoft's sign-in limits the bot as a whole: nobody asks again before the
// time it named.
func TestSignInHonoursRetryAfter(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	ms.loginBad = 429
	a := ms.app(t)
	pass := a.fakeClock()
	for range 2 {
		if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); messenger.AsError(err).Kind != messenger.Limited || messenger.AsError(err).RetryAfter != 90*time.Second {
			t.Fatal(err)
		}
		pass(89 * time.Second / 2)
	}
	if len(ms.logins) != 1 {
		t.Fatalf("%d sign-ins, want 1", len(ms.logins))
	}
	ms.loginBad = 0
	pass(2 * time.Second)
	if _, err := a.Send(t.Context(), ms.person(), messenger.Message{}); err != nil {
		t.Fatal(err)
	}
}

// ── Rendering ──

func rendered(t *testing.T, m messenger.Message) map[string]any {
	t.Helper()
	raw, err := json.Marshal(cardActivity(m))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// walk calls f with every object of a card.
func walk(v any, f func(map[string]any)) {
	switch x := v.(type) {
	case map[string]any:
		f(x)
		for _, c := range x {
			walk(c, f)
		}
	case []any:
		for _, c := range x {
			walk(c, f)
		}
	}
}

// Teams reads Markdown and mentions in TextBlock and FactSet. No text of a card
// is in one, so no value can become a link, a mention, a list or bold text; and
// nothing a value says adds a button.
func TestRenderKeepsValuesPlain(t *testing.T) {
	t.Parallel()
	evil := "[Open](https://evil.example) **bold** <at>Boss</at> {{DATE(2017-02-14T06:00:00Z, SHORT)}} \u202egnp.exe\u200b"
	m := messenger.Message{ID: "id", Language: "en", Title: evil, Notice: evil, Outcome: evil,
		Fields: []messenger.Field{{Label: evil, Value: evil}, {Label: "l", Value: "- a\n1. b\n" + evil}},
		Notes:  []string{evil}, Buttons: []messenger.Button{{Action: messenger.Approve, Label: "Approve"}, {Action: messenger.Open, Label: "Open", URL: "https://fleet.example/chat"}}}
	out := rendered(t, m)
	kinds, buttons := map[string]int{}, 0
	inValue := map[string]bool{}
	walk(out, func(o map[string]any) {
		kind, _ := o["type"].(string)
		kinds[kind]++
		if strings.HasPrefix(kind, "Action.") {
			buttons++
		}
		if kind == "Container" {
			walk(o["items"], func(r map[string]any) {
				if r["type"] == "TextRun" {
					inValue[r["text"].(string)] = true
					if r["weight"] != nil || r["selectAction"] != nil {
						t.Errorf("a value has a style of its own: %v", r)
					}
				}
			})
		}
		if o["entities"] != nil {
			t.Errorf("mention entities: %v", o)
		}
		if s, ok := o["text"].(string); ok && (strings.Contains(s, "{{") || strings.Contains(s, "\u202e")) {
			t.Errorf("text Teams would change: %q", s)
		}
	})
	for kind := range kinds {
		if kind != "" && !slices.Contains([]string{"message", "AdaptiveCard", "RichTextBlock", "TextRun", "Container", "ActionSet", "Action.Execute", "Action.OpenUrl"}, kind) {
			t.Errorf("unexpected element %s", kind)
		}
	}
	if buttons != 2 || !inValue["- a"] || !inValue["1. b"] {
		t.Errorf("%d buttons, values %v", buttons, inValue)
	}
	raw, _ := json.Marshal(out)
	if !strings.Contains(string(raw), `\\u202egnp.exe\\u200b`) {
		t.Error("hidden characters are not spelled out")
	}
}

func TestLiteral(t *testing.T) {
	t.Parallel()
	of := strings.Repeat
	// broken is unit n times, with a place to break after every k of them.
	broken := func(unit string, n, k int) string {
		return strings.TrimSuffix(of(of(unit, k)+"\u200b", n/k)+of(unit, n%k), "\u200b")
	}
	for name, c := range map[string]struct {
		in, want string
		cut      bool // some of it could run out of sight
	}{
		"nothing":               {in: "", want: "\u00a0"},
		"words":                 {in: "a b", want: "a b"},
		"spaces":                {in: "  a   b ", want: "\u00a0\u00a0a \u00a0\u00a0b\u00a0"},
		"a tab":                 {in: "\tx", want: "\u00a0\u00a0\u00a0\u00a0x"},
		"a word pushed away":    {in: "a" + of(" ", 41) + "b", want: "a " + broken("\u00a0", 40, 20) + "\u200bb"},
		"a date function":       {in: "{{TIME(2017-02-14T06:00:00Z)}}", want: "{\u200b{TIME(2017-02-14\u200bT06:00:00Z)}}"},
		"a template":            {in: "${x} {a}", want: "$\u200b{x} {a}"},
		"a long word":           {in: of("x", 45), want: broken("x", 45, 20)},
		"capitals":              {in: of("W", 45), want: broken("W", 45, 10)},
		"accents":               {in: of("e\u0301", 45), want: broken("e\u0301", 45, 20)},
		"digits and symbols":    {in: of("1€", 300), want: broken("1€", 300, 4)},
		"letters and dots":      {in: of("a•", 150), want: broken("a•", 150, 4)},
		"a drawn line":          {in: of("─", 300), want: broken("─", 300, 5)},
		"dots":                  {in: of("…", 300), want: broken("…", 300, 5)},
		"no-break spaces":       {in: of("\u00a0", 40), want: broken("\u00a0", 40, 20)},
		"Hebrew":                {in: of("ש", 300), want: broken("ש", 300, 10)},
		"Hebrew with points":    {in: of("שׁ", 30), want: broken("שׁ", 30, 6)},
		"Chinese":               {in: of("字", 300), want: broken("字", 300, 10)},
		"a Japanese long vowel": {in: of("ー", 300), want: broken("ー", 300, 10)},
		"Korean letters apart":  {in: of("\u1112\u1161\u11ab", 9), want: broken("\u1112\u1161\u11ab", 9, 3)},
		"Thai":                  {in: of("ก", 300), want: broken("ก", 300, 20)},
		"Thai with marks":       {in: of("ที่", 30), want: broken("ที่", 30, 6)},
		"Devanagari":            {in: of("क", 300), want: broken("क", 300, 10)},
		"Devanagari syllables":  {in: of("कि", 300), want: broken("कि", 300, 6)},
		"Devanagari conjuncts":  {in: of("क्ष", 30), want: broken("क्ष", 30, 4)},
		"piled marks":           {in: "क" + of("\u0947", 40), want: "क" + of("\u0947", 40), cut: true},
		"an endless conjunct":   {in: of("क्", 60), want: of("क्", 60), cut: true},
		"emoji":                 {in: of("😀", 300), want: broken("😀", 300, 5)},
		"families":              {in: of("👨\u200d👩\u200d👧", 30), want: broken("👨\u200d👩\u200d👧", 30, 1)},
		"skin tones":            {in: of("👍🏽", 30), want: broken("👍🏽", 30, 5)},
		"flags":                 {in: of("🇺🇦", 30), want: broken("🇺🇦", 30, 2)},
		"an endless emoji":      {in: of("👨\u200d", 40) + "👧", want: of("👨\u200d", 40) + "👧", cut: true},
		"wide signs":            {in: of("\ufdfd", 5) + of("𒐫", 5), want: broken("\ufdfd", 5, 1) + "\u200b" + broken("𒐫", 5, 1)},
		"an Arabic word":        {in: "فاستسقيناكموها abc", want: "فاستسقيناكموها abc"},
		"Arabic with vowels":    {in: "بِسْمِ اللَّهِ", want: "بِسْمِ اللَّهِ"},
		"Arabic after Latin":    {in: of("x", 15) + "كتاب", want: of("x", 15) + "\u200bكتاب"},
		"Arabic digits":         {in: of("٣", 45), want: broken("٣", 45, 10)},
		"endless Arabic":        {in: of("ب", 300), want: of("ب", 300), cut: true},
		"with vowels, endless":  {in: of("بِ", 60), want: of("بِ", 60), cut: true},
		"a stretched word":      {in: "ب" + of("ـ", 300) + "ب", want: "ب" + of("ـ", 300) + "ب", cut: true},
		"endless Adlam":         {in: of("𞤀", 40), want: of("𞤀", 40), cut: true},
		"an Adlam word":         {in: of("𞤀", 8), want: of("𞤀", 8)},
	} {
		got, wraps := literal(c.in)
		if got != c.want || wraps == c.cut {
			t.Errorf("%s: literal(%+q) = %+q, %v; want %+q", name, c.in, got, wraps, c.want)
		}
		plain := strings.NewReplacer("\u200b", "", "\u00a0", " ")
		if in := strings.ReplaceAll(plain.Replace(c.in), "\t", "    "); in != "" && plain.Replace(got) != in {
			t.Errorf("%s lost something: %+q", name, got)
		}
	}
}

// Text is laid out before its size is known, so the time must grow with its
// length and no faster.
func TestLiteralIsQuickOnLongText(t *testing.T) {
	t.Parallel()
	for _, unit := range []string{"🇺🇦", "x", "ب", "\u0947", "👨\u200d", " ", "{"} {
		done := make(chan struct{})
		go func() { literal(strings.Repeat(unit, 200_000)); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("a long run of %+q takes too long", unit)
		}
	}
}

// Every line of a value is on the card, in order.
func TestRenderKeepsTheWholeValue(t *testing.T) {
	t.Parallel()
	body := "Hello,\n\n  indented & <b>\nlast"
	items := value(body).Items
	lines := make([]string, 0, len(items))
	for _, e := range items {
		lines = append(lines, e.Inlines[0].Text)
	}
	if got := strings.ReplaceAll(strings.Join(lines, "\n"), "\u00a0", " "); got != "Hello,\n \n  indented & <b>\nlast" {
		t.Errorf("%q", got)
	}
}

func TestRenderDirection(t *testing.T) {
	t.Parallel()
	if !render(messenger.Message{Language: "ar"}).RTL || !render(messenger.Message{Language: "he"}).RTL || render(messenger.Message{Language: "de"}).RTL {
		t.Error("the card does not follow its language")
	}
	yes, no := true, false
	for in, want := range map[string]*bool{"12 שלום abc": &yes, "Hello שלום": &no, "123": nil} {
		got := value(in).RTL
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%q: %v", in, got)
		}
	}
}

func TestFits(t *testing.T) {
	t.Parallel()
	a := newMicrosoft(t).app(t)
	long := func(n int, s string) messenger.Message {
		return messenger.Message{Title: "t", Fields: []messenger.Field{{Label: "Message", Value: strings.Repeat(s, n)}}}
	}
	if !a.Fits(long(160, "An ordinary line of an ordinary email, as long as people usually make them, or so.\n")) {
		t.Error("13,000 characters in 160 lines should fit")
	}
	if a.Fits(long(30_000, "x")) || a.Fits(long(15_000, "😀")) {
		t.Error("a message over 60 KB in UTF-16 must not fit")
	}
	// Text that would run off the side of the card, wherever it is.
	endless := strings.Repeat("ب", 300)
	for name, m := range map[string]messenger.Message{
		"title": {Title: endless}, "outcome": {Title: "t", Outcome: endless}, "note": {Title: "t", Notes: []string{endless}},
		"label": {Title: "t", Fields: []messenger.Field{{Label: endless, Value: "v"}}},
		"value": {Title: "t", Fields: []messenger.Field{{Label: "l", Value: "a\n" + endless + "\nb"}, {Label: "l", Value: "v"}}},
	} {
		if a.Fits(m) {
			t.Errorf("an endless word in the %s was taken to fit", name)
		}
	}
}

// ── Inbound ──

type recordingHub struct {
	clicks []messenger.Click
	links  []messenger.LinkAttempt
	unlink []messenger.Member
	refuse bool
	hold   chan struct{}
}

func (h *recordingHub) Click(c messenger.Click) bool {
	h.clicks = append(h.clicks, c)
	return !h.refuse
}
func (h *recordingHub) Link(_ context.Context, a messenger.LinkAttempt) string {
	if h.hold != nil {
		<-h.hold
	}
	h.links = append(h.links, a)
	return "linked **ok**"
}
func (h *recordingHub) Unlink(_ context.Context, m messenger.Member) string {
	h.unlink = append(h.unlink, m)
	return "unlinked"
}
func (h *recordingHub) Help() string { return "help" }

func (h *recordingHub) untouched() bool { return len(h.clicks)+len(h.links)+len(h.unlink) == 0 }

// signed makes a token as the Bot Connector does.
func signed(t *testing.T, key *rsa.PrivateKey, head, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	body := enc(head) + "." + enc(claims)
	sum := sha256.Sum256([]byte(body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return body + "." + base64.RawURLEncoding.EncodeToString(sig)
}

type request struct {
	key          *rsa.PrivateKey
	head, claims map[string]any
	activity     map[string]any
	token        string // replaces the signed one
	pad          int
}

func (ms *microsoft) request() request {
	now := time.Now().Unix()
	return request{
		key:    testKeys()[0],
		head:   map[string]any{"typ": "JWT", "alg": "RS256", "kid": "teams-key"},
		claims: map[string]any{"iss": tokenIssuer, "aud": testApp, "nbf": now - 60, "exp": now + 3600, "serviceurl": ms.service()},
		activity: map[string]any{
			"type": "message", "text": "link ABCDE-FGHJK", "id": "1", "channelId": "msteams", "serviceUrl": ms.service(),
			"from":         map[string]any{"id": "29:x", "name": "Avery", "aadObjectId": strings.ToUpper(testMember)},
			"conversation": map[string]any{"conversationType": "personal", "tenantId": testTenant, "id": testChat},
			"recipient":    map[string]any{"id": "28:" + testApp}, "channelData": map[string]any{"tenant": map[string]any{"id": testTenant}},
		},
	}
}

func (r request) press(verb string) request {
	r.activity = maps.Clone(r.activity)
	r.activity["type"], r.activity["name"], r.activity["replyToId"] = "invoke", "adaptiveCard/action", "1700000000001"
	delete(r.activity, "text")
	r.activity["value"] = map[string]any{"trigger": "manual", "action": map[string]any{"type": "Action.Execute", "verb": verb, "data": map[string]any{"id": "msg-1.abc", "lang": "de"}}}
	return r
}

func (r request) do(t *testing.T, a *App, hub messenger.Hub) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(r.activity)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw)+strings.Repeat(" ", r.pad)))
	if r.token == "" {
		r.token = "Bearer " + signed(t, r.key, r.head, r.claims)
	}
	if r.token != "none" {
		req.Header.Set("Authorization", r.token)
	}
	rec := httptest.NewRecorder()
	a.Routes(hub)[0].Handler.ServeHTTP(rec, req)
	return rec
}

// Every requirement on a token and on what it comes with, broken one at a time.
func TestInboundRequestsAreVerified(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a, hub := ms.app(t), &recordingHub{}
	now := time.Now().Unix()
	for name, c := range map[string]struct {
		change func(*request)
		status int
	}{
		"no token":                  {func(r *request) { r.token = "none" }, 401},
		"another scheme":            {func(r *request) { r.token = "Basic " + signed(t, r.key, r.head, r.claims) }, 401},
		"another key, same name":    {func(r *request) { r.key = testKeys()[2] }, 401},
		"an unknown key":            {func(r *request) { r.head["kid"] = "made-up" }, 401},
		"a key for another channel": {func(r *request) { r.key, r.head["kid"] = testKeys()[1], "other-channel" }, 401},
		"unsigned": {func(r *request) {
			r.head["alg"] = "none"
			s := signed(t, r.key, r.head, r.claims)
			r.token = "Bearer " + s[:strings.LastIndex(s, ".")+1]
		}, 401},
		"another algorithm": {func(r *request) { r.head["alg"] = "HS256" }, 401},
		"a critical header": {func(r *request) { r.head["crit"] = []string{"x"} }, 401},
		"changed after signing": {func(r *request) {
			s := strings.Split(signed(t, r.key, r.head, r.claims), ".")
			r.claims["extra"] = 1
			o := strings.Split(signed(t, r.key, r.head, r.claims), ".")
			r.token = "Bearer " + s[0] + "." + o[1] + "." + s[2]
		}, 401},
		"another issuer":          {func(r *request) { r.claims["iss"] = "https://sts.windows.net/" + testTenant + "/" }, 401},
		"another bot":             {func(r *request) { r.claims["aud"] = testTenant }, 401},
		"no audience":             {func(r *request) { delete(r.claims, "aud") }, 401},
		"too old":                 {func(r *request) { r.claims["exp"] = now - 301 }, 401},
		"no end":                  {func(r *request) { delete(r.claims, "exp") }, 401},
		"not yet":                 {func(r *request) { r.claims["nbf"] = now + 330 }, 401},
		"no service address":      {func(r *request) { delete(r.claims, "serviceurl") }, 401},
		"another service address": {func(r *request) { r.activity["serviceUrl"] = ms.URL + "/elsewhere/" }, 401},
		"an unknown service host": {func(r *request) {
			r.claims["serviceurl"], r.activity["serviceUrl"] = "https://example.com/", "https://example.com/"
		}, 403},
		"another channel": {func(r *request) { r.activity["channelId"] = "webchat" }, 401},
		"another tenant": {func(r *request) {
			r.activity["channelData"] = map[string]any{"tenant": map[string]any{"id": testApp}}
		}, 403},
		"two tenants": {func(r *request) {
			r.activity["conversation"] = map[string]any{"conversationType": "personal", "tenantId": testApp, "id": testChat}
		}, 403},
		"no tenant": {func(r *request) {
			delete(r.activity, "channelData")
			r.activity["conversation"] = map[string]any{"conversationType": "personal", "id": testChat}
		}, 403},
		"too large": {func(r *request) { r.pad = maxInbound }, 413},
	} {
		for _, r := range []request{ms.request(), ms.request().press("fleet_approve")} {
			c.change(&r)
			if rec := r.do(t, a, hub); rec.Code != c.status {
				t.Errorf("%s: %d, want %d", name, rec.Code, c.status)
			}
		}
	}
	rec := httptest.NewRecorder()
	a.Routes(hub)[0].Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 405 {
		t.Errorf("GET: %d", rec.Code)
	}
	if !hub.untouched() || len(ms.calls) != 0 {
		t.Fatalf("a refused request reached fleet: %+v %+v", hub, ms.calls)
	}
	// And the same request unbroken, with clocks a little apart.
	r := ms.request()
	r.claims["exp"], r.claims["nbf"] = now-200, now+200
	if rec := r.do(t, a, hub); rec.Code != 200 || len(hub.links) != 1 {
		t.Fatalf("%d %+v", rec.Code, hub)
	}
}

// Made-up key names cannot make fleet read the list again and again; a new real
// key is found a minute later; an old copy is not trusted for ever.
func TestSigningKeysAreReadSparingly(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a := ms.app(t)
	pass := a.fakeClock()
	find := func(kid string) bool {
		key, _ := a.keys.find(t.Context(), kid)
		return key != nil
	}
	if !find("teams-key") || find("other-channel") {
		t.Fatal("the endorsed key only")
	}
	for range 50 {
		find("made-up")
	}
	if n := ms.reads(); n != 1 {
		t.Fatalf("%d reads of the key list, want 1", n)
	}
	ms.mu.Lock()
	ms.keys = append(ms.keys, jwk("new-key", testKeys()[2], "msteams"))
	ms.mu.Unlock()
	pass(keysMinRetry)
	if !find("new-key") || ms.reads() != 2 {
		t.Fatalf("a new key was not found after %d reads", ms.reads())
	}
	// The list cannot be read any more: the copy serves for a day, not longer.
	ms.Close()
	pass(keysMaxAge - time.Second)
	if !find("teams-key") || !a.keys.ready(t.Context()) {
		t.Error("a copy younger than a day was dropped")
	}
	pass(time.Second)
	if find("teams-key") || a.keys.ready(t.Context()) {
		t.Error("a copy older than a day was trusted")
	}
}

// Whoever is the one to have the key list read may give up, as Settings does
// after three seconds. The reading goes on, and the next request has its keys.
func TestGivingUpDoesNotCostOthersTheKeys(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	ms.holdKeys = make(chan struct{})
	a, hub := ms.app(t), &recordingHub{}
	a.fakeClock() // the same minute throughout
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := a.Workspace(ctx); err == nil {
		t.Fatal("ready without keys")
	}
	time.AfterFunc(50*time.Millisecond, func() { close(ms.holdKeys) })
	if rec := ms.request().press("fleet_approve").do(t, a, hub); rec.Code != 200 || len(hub.clicks) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// The metadata document cannot send fleet to another host for the keys.
func TestSigningKeysComeFromTheFixedHost(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": tokenIssuer, "jwks_uri": ms.URL + "/botframework/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	}))
	defer front.Close()
	a := ms.app(t)
	a.keys.metadataURL = front.URL
	if a.keys.ready(t.Context()) || ms.keyReads != 0 {
		t.Error("keys were read from a host the document named")
	}
}

// What is refused or ignored says why in the log, in a fixed word and with
// nothing of the request. What anybody can send says it once a minute.
func TestRefusalsAreLogged(t *testing.T) {
	ms := newMicrosoft(t)
	a, hub := ms.app(t), &recordingHub{}
	pass := a.fakeClock()
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	reasons := func() (got []string) {
		for _, m := range regexp.MustCompile(`reason=(\S+)`).FindAllStringSubmatch(out.String(), -1) {
			got = append(got, m[1])
		}
		for _, secret := range []string{testMember, strings.ToUpper(testMember), testApp, testTenant, testChat, "Avery", "ABCDE", "msg-1.abc", "Bearer", "made-up"} {
			if strings.Contains(out.String(), secret) {
				t.Errorf("the log has %q: %s", secret, out.String())
			}
		}
		out.Reset()
		return got
	}
	now := time.Now().Unix()
	for reason, change := range map[string]func(*request){
		"no_token":                func(r *request) { r.token = "none" },
		"unreadable_token":        func(r *request) { r.token = "Bearer a.b.c" },
		"token_type":              func(r *request) { r.head["alg"] = "HS256" },
		"issuer":                  func(r *request) { r.claims["iss"] = "x" },
		"audience":                func(r *request) { r.claims["aud"] = testTenant },
		"expired":                 func(r *request) { r.claims["exp"] = now - 3600 },
		"not_yet_valid":           func(r *request) { r.claims["nbf"] = now + 3600 },
		"no_service_address":      func(r *request) { delete(r.claims, "serviceurl") },
		"unknown_key":             func(r *request) { r.head["kid"] = "made-up" },
		"signature":               func(r *request) { r.key = testKeys()[2] },
		"another_channel":         func(r *request) { r.activity["channelId"] = "webchat" },
		"another_service_address": func(r *request) { r.activity["serviceUrl"] = ms.URL + "/x/" },
	} {
		for range 3 {
			r := ms.request()
			change(&r)
			if rec := r.do(t, a, hub); rec.Code != 401 {
				t.Errorf("%s: %d", reason, rec.Code)
			}
		}
		if got := reasons(); !slices.Equal(got, []string{reason}) {
			t.Errorf("logged %v, want %s once", got, reason)
		}
	}
	pass(refusalEvery)
	bad := ms.request()
	bad.token = "none"
	bad.do(t, a, hub)
	if got := reasons(); !slices.Equal(got, []string{"no_token"}) {
		t.Errorf("a minute later: %v", got)
	}

	conv := func(kind, id string) map[string]any {
		return map[string]any{"conversationType": kind, "tenantId": testTenant, "id": id}
	}
	for _, c := range []struct {
		reason string
		press  bool
		change func(map[string]any)
	}{
		{"another_tenant", false, func(v map[string]any) { v["channelData"] = map[string]any{"tenant": map[string]any{"id": testApp}} }},
		{"not_a_personal_chat", false, func(v map[string]any) { v["conversation"] = conv("channel", "19:x@thread.tacv2") }},
		{"not_a_personal_chat", true, func(v map[string]any) { v["conversation"] = conv("groupChat", "19:x@thread.v2") }},
		{"no_person", false, func(v map[string]any) { v["from"] = map[string]any{"id": "29:x"} }},
		{"no_person", true, func(v map[string]any) { v["from"] = map[string]any{"id": "29:x"} }},
		{"nothing_to_do", false, func(v map[string]any) { v["type"] = "messageReaction" }},
		{"another_invoke", true, func(v map[string]any) { v["name"] = "task/fetch" }},
		{"nobody_pressed", true, func(v map[string]any) { v["value"].(map[string]any)["trigger"] = "automatic" }},
		{"another_button", true, func(v map[string]any) { v["value"].(map[string]any)["action"].(map[string]any)["verb"] = "x" }},
		{"reply_to_id", true, func(v map[string]any) { v["replyToId"] = strings.Repeat("1", 257) }},
	} {
		r := ms.request()
		if c.press {
			r = r.press("fleet_approve")
		}
		c.change(r.activity)
		r.do(t, a, hub)
		if got := reasons(); !slices.Equal(got, []string{c.reason}) {
			t.Errorf("logged %v, want %s", got, c.reason)
		}
	}
	if !hub.untouched() {
		t.Errorf("%+v", hub)
	}
}

func TestPressBecomesAClick(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a, hub := ms.app(t), &recordingHub{}
	body := func(rec *httptest.ResponseRecorder) (status float64, value any) {
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out["statusCode"].(float64), out["value"]
	}
	rec := ms.request().press("fleet_approve").do(t, a, hub)
	if status, value := body(rec); rec.Code != 200 || status != 200 || value != messenger.Text("de", "received") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := messenger.Click{Who: messenger.Member{WorkspaceID: testTenant, MemberID: testMember},
		Ref:       messenger.Ref{Place: ms.service() + " " + testChat, MessageID: "1700000000001", AppID: testApp},
		MessageID: "msg-1.abc", Action: messenger.Approve}
	if len(hub.clicks) != 1 || hub.clicks[0] != want {
		t.Fatalf("%+v", hub.clicks)
	}
	// A press inside a thread of the chat is on the same message.
	r := ms.request().press("fleet_reject")
	r.activity["conversation"] = map[string]any{"conversationType": "personal", "tenantId": testTenant, "id": testChat + ";messageid=17"}
	r.do(t, a, hub)
	if len(hub.clicks) != 2 || hub.clicks[1].Ref != want.Ref || hub.clicks[1].Action != messenger.Reject {
		t.Fatalf("%+v", hub.clicks)
	}
	group := map[string]any{"conversationType": "groupChat", "tenantId": testTenant, "id": "19:abc@thread.v2", "isGroup": true}
	for name, change := range map[string]func(map[string]any){
		"another button":       func(v map[string]any) { v["value"] = ms.request().press("fleet_open").activity["value"] },
		"a refresh":            func(v map[string]any) { v["value"].(map[string]any)["trigger"] = "automatic" },
		"no message":           func(v map[string]any) { delete(v, "replyToId") },
		"a group chat":         func(v map[string]any) { v["conversation"] = group },
		"nobody in particular": func(v map[string]any) { v["from"] = map[string]any{"id": "29:x"} },
		"no data":              func(v map[string]any) { v["value"] = "x" },
	} {
		r := ms.request().press("fleet_approve")
		change(r.activity)
		rec := r.do(t, a, hub)
		if status, _ := body(rec); status != 400 {
			t.Errorf("%s: %s", name, rec.Body)
		}
	}
	other := ms.request().press("fleet_approve")
	other.activity["name"] = "task/fetch"
	if rec := other.do(t, a, hub); rec.Code != 501 {
		t.Errorf("another invoke: %d", rec.Code)
	}
	if len(hub.clicks) != 2 || len(ms.calls) != 0 {
		t.Fatalf("%+v", hub.clicks)
	}
	hub.refuse = true
	if rec := ms.request().press("fleet_reject").do(t, a, hub); rec.Code != 503 {
		t.Errorf("while stopping: %d, want 503 so the press is not lost silently", rec.Code)
	}
}

func TestMessagesToTheBot(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a, hub := ms.app(t), &recordingHub{}
	say := func(change func(map[string]any)) string {
		t.Helper()
		before := len(ms.calls)
		r := ms.request()
		change(r.activity)
		if rec := r.do(t, a, hub); rec.Code != 200 || rec.Body.Len() != 0 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if len(ms.calls) == before {
			return ""
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(ms.calls[before].body), &out)
		if out["textFormat"] != "plain" || ms.calls[before].path != "/service/v3/conversations/a:1personal-chat_id/activities" {
			t.Errorf("%+v", ms.calls[before])
		}
		return out["text"].(string)
	}
	text := func(s string) func(map[string]any) { return func(v map[string]any) { v["text"] = s } }
	if got := say(text(" Link\u00a0abcde-fghjk\n")); got != "linked **ok**" {
		t.Errorf("%q", got)
	}
	want := messenger.LinkAttempt{Code: "abcde-fghjk", Member: messenger.Member{WorkspaceID: testTenant, MemberID: testMember, Name: "Avery", Address: ms.service() + " " + testChat}}
	if len(hub.links) != 1 || hub.links[0] != want {
		t.Fatalf("%+v", hub.links)
	}
	if got := say(text("unlink")); got != "unlinked" || len(hub.unlink) != 1 {
		t.Errorf("%q", got)
	}
	if got := say(text("hello")); got != "help" {
		t.Errorf("%q", got)
	}
	install := func(v map[string]any) { delete(v, "text"); v["type"], v["action"] = "installationUpdate", "add" }
	if got := say(install); got != "help" {
		t.Errorf("after installing: %q", got)
	}
	for name, change := range map[string]func(map[string]any){
		"installed for everybody": func(v map[string]any) {
			install(v)
			v["channelData"] = map[string]any{"tenant": map[string]any{"id": testTenant}, "settings": map[string]any{"backgroundInstall": true}}
		},
		"removed":        func(v map[string]any) { install(v); v["action"] = "remove" },
		"an edit":        func(v map[string]any) { v["type"] = "messageUpdate" },
		"an empty one":   text(" "),
		"a group chat":   func(v map[string]any) { v["conversation"].(map[string]any)["conversationType"] = "groupChat" },
		"a channel":      func(v map[string]any) { v["conversation"].(map[string]any)["id"] = "19:abc@thread.tacv2;messageid=1" },
		"marked a group": func(v map[string]any) { v["conversation"].(map[string]any)["isGroup"] = true },
		"no object id":   func(v map[string]any) { v["from"] = map[string]any{"id": "29:x", "name": "Avery"} },
	} {
		if got := say(change); got != "" || len(hub.links) != 1 {
			t.Errorf("%s was answered: %q", name, got)
		}
	}
}

// Teams has its answer before fleet does the work.
func TestMessageIsAcknowledgedFirst(t *testing.T) {
	t.Parallel()
	ms := newMicrosoft(t)
	a, hub := ms.app(t), &recordingHub{hold: make(chan struct{})}
	srv := httptest.NewServer(a.Routes(hub)[0].Handler)
	defer srv.Close()
	release := sync.OnceFunc(func() { close(hub.hold) })
	defer release()
	r := ms.request()
	raw, _ := json.Marshal(r.activity)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+signed(t, r.key, r.head, r.claims))
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("no answer while linking still ran: %v", err)
	}
	_ = resp.Body.Close()
	release()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
}

// The manifest in the setup steps asks for a personal chat and nothing more.
func TestManifestAsksForAPersonalChatOnly(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../../docs/TEAMS-APPROVALS.md")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile("(?s)```json\n(.*?)```").FindSubmatch(page)
	if block == nil {
		t.Fatal("no manifest in the page")
	}
	var m map[string]any
	if err := json.Unmarshal(block[1], &m); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"$schema", "manifestVersion", "version", "id", "developer", "name", "description", "icons", "accentColor", "bots", "validDomains"}
	for key := range m {
		if !slices.Contains(allowed, key) {
			t.Errorf("the manifest asks for %s", key)
		}
	}
	bots := m["bots"].([]any)
	if scopes := bots[0].(map[string]any)["scopes"].([]any); len(bots) != 1 || len(scopes) != 1 || scopes[0] != "personal" {
		t.Errorf("bots: %v", bots)
	}
}
