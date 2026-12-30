// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package slackapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/messenger"
)

const testSecret = "placeholder-signing-secret"

func testApp(t *testing.T, api http.HandlerFunc) *App {
	t.Helper()
	cfg := Config{BotToken: "placeholder-bot-token", SigningSecret: testSecret}
	if api != nil {
		srv := httptest.NewServer(api)
		t.Cleanup(srv.Close)
		cfg.APIURL = srv.URL
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// The feature is on only with both credentials, and the address override
// cannot carry the token off the machine.
func TestNew(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("no credentials: %v", err)
	}
	for _, cfg := range []Config{{BotToken: "x"}, {SigningSecret: "x"}} {
		if _, err := New(cfg); err == nil || errors.Is(err, ErrNotConfigured) {
			t.Errorf("half a setup must be an error the operator sees, got %v", err)
		}
	}
	a, err := New(Config{BotToken: "x", SigningSecret: "y"})
	if err != nil || a.base != "https://slack.com/api" {
		t.Fatalf("base %v, %v", a, err)
	}
	for _, u := range []string{"https://example.com/api", "http://localhost:1/api", "http://10.0.0.1/api", "http://127.0.0.1.example.com/", "http://u@127.0.0.1/", "ftp://127.0.0.1/", "http://169.254.169.254/"} {
		if _, err := New(Config{BotToken: "x", SigningSecret: "y", APIURL: u}); err == nil {
			t.Errorf("override %s was accepted", u)
		}
	}
	for _, u := range []string{"http://127.0.0.1:9/api", "http://[::1]:9"} {
		if _, err := New(Config{BotToken: "x", SigningSecret: "y", APIURL: u}); err != nil {
			t.Errorf("override %s: %v", u, err)
		}
	}
}

// A redirect is not followed: the token goes to one host.
func TestCallDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	followed := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	if _, err := a.Workspace(context.Background()); messenger.AsError(err).Code != "http_307" || followed {
		t.Fatalf("err %v, followed %v", err, followed)
	}
}

// A 429 stops every call for as long as Slack asked.
func TestCallHonoursRetryAfter(t *testing.T) {
	t.Parallel()
	calls := 0
	a := testApp(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	now := time.Unix(1_800_000_000, 0)
	a.now = func() time.Time { return now }
	ref := messenger.Ref{Place: "D1", MessageID: "1.1"}
	for range 2 {
		e := messenger.AsError(a.Update(context.Background(), ref, messenger.Message{Title: "t"}))
		if e.Kind != messenger.Limited || e.RetryAfter != 7*time.Second {
			t.Fatalf("got %+v", e)
		}
	}
	if calls != 1 {
		t.Fatalf("%d calls while limited, want 1", calls)
	}
	now = now.Add(7 * time.Second)
	if err := a.Update(context.Background(), ref, messenger.Message{Title: "t"}); err != nil || calls != 2 {
		t.Fatalf("after the wait: %v, %d calls", err, calls)
	}
}

// Only a person can be written to, never a channel.
func TestSendGoesToAMemberOnly(t *testing.T) {
	t.Parallel()
	var sent map[string]any
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = io.WriteString(w, `{"ok":true,"channel":"D9","ts":"5.5","message":{"app_id":"A1"}}`)
	})
	for _, to := range []string{"C012345", "G012345", "D012345", "#general", "@alice", "", "u012345"} {
		if _, err := a.Send(context.Background(), messenger.Recipient{MemberID: to}, messenger.Message{}); messenger.AsError(err).Kind != messenger.Gone {
			t.Errorf("%q: %v", to, err)
		}
	}
	if sent != nil {
		t.Fatalf("a refused recipient was sent to: %v", sent)
	}
	ref, err := a.Send(context.Background(), messenger.Recipient{MemberID: "U012345"}, messenger.Message{ID: "m", Title: "t", Notice: "n"})
	if err != nil || ref != (messenger.Ref{Place: "D9", MessageID: "5.5", AppID: "A1"}) || sent["channel"] != "U012345" {
		t.Fatalf("ref %+v err %v sent %v", ref, err, sent)
	}
	if sent["parse"] != "none" || sent["link_names"] != false || sent["unfurl_links"] != false {
		t.Errorf("Slack may still build links: %v", sent)
	}
}

// ── Rendering ──

func rendered(t *testing.T, m messenger.Message) string {
	t.Helper()
	raw, err := encodeJSON(render(m))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// No value can become a link, a mention, bold text, a new block or a button.
func TestRenderEscapesEveryValue(t *testing.T) {
	t.Parallel()
	evil := "<https://evil.example|Open> <!channel> <@U1> *bold* `x` & \u202egnp.exe\u200b"
	m := messenger.Message{ID: "id", Title: evil, Notice: evil, Outcome: evil,
		Fields: []messenger.Field{{Label: evil, Value: evil}, {Label: "long*" + evil, Value: evil + "\n" + evil}},
		Notes:  []string{evil}, Buttons: []messenger.Button{{Action: messenger.Approve, Label: evil}}}
	var walk func(v any, kind string)
	walk = func(v any, kind string) {
		switch x := v.(type) {
		case map[string]any:
			k, _ := x["type"].(string)
			if s, ok := x["text"].(string); ok {
				if strings.ContainsAny(s, "<>") || strings.ContainsAny(s, "\u202e\u200b") {
					t.Errorf("unescaped %s: %q", k, s)
				}
				if k == "mrkdwn" && strings.Count(s, "*") != 2 {
					t.Errorf("a value reached bold text: %q", s)
				}
				if k == "mrkdwn" && x["verbatim"] != true {
					t.Errorf("not verbatim: %q", s)
				}
			}
			for _, c := range x {
				walk(c, k)
			}
		case []any:
			for _, c := range x {
				walk(c, kind)
			}
		}
	}
	var blocks any
	if err := json.Unmarshal([]byte(rendered(t, m)), &blocks); err != nil {
		t.Fatal(err)
	}
	walk(blocks, "")
	if got := rendered(t, m); !strings.Contains(got, `\\u202e`) || strings.Count(got, `"type":"button"`) != 1 {
		t.Errorf("hidden characters are not spelled out, or a button appeared: %s", got)
	}
	if p := testApp(t, nil).payload("D1", "", m); strings.ContainsAny(p.Text, "<>") {
		t.Errorf("notification text: %q", p.Text)
	}
}

func TestVisibleSpellsOutWhatIsNotSeen(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"rm\r -rf x": `rm\u000d -rf x`, "a\r\nb": "a\nb", "a\n\tb": "a\n\tb", "a\r": `a\u000d`, "a\x00\x7fb": `a\u0000\u007fb`,
		"a\u00adb": `a\u00adb`, "a\u034fb": `a\u034fb`, "a\u115fb": `a\u115fb`, "a\u180eb": `a\u180eb`, "a\u200bb": `a\u200bb`,
		"a\u2028b": `a\u2028b`, "a\u2062b": `a\u2062b`, "a\u206ab": `a\u206ab`, "a\u2800b": `a\u2800b`, "a\u202eb": `a\u202eb`,
		"a\u3164b": `a\u3164b`, "a\uffa0b": `a\uffa0b`, "a\U000e0041b": `a\ue0041b`, "a\U000e0100b": `a\ue0100b`, "a\ufe01b": `a\ufe01b`,
		// Joiners and the emoji mark: only where they do something.
		"a\u200cb": `a\u200cb`, "a\u200db": `a\u200db`, "a\ufe0fb": `a\ufe0fb`, "1\ufe0f": `1\ufe0f`, "\u2800\ufe0f": `\u2800\ufe0f`,
		"می\u200cخواهم": "می\u200cخواهم", "می\u200c x": `می\u200c x`, "क्\u200dष": "क्\u200dष", "ന്\u200d": "ന്\u200d",
		"\u2764\ufe0f": "\u2764\ufe0f", "\u2764\ufe0f\ufe0f": "\u2764\ufe0f" + `\ufe0f`, "1\ufe0f\u20e3": "1\ufe0f\u20e3",
		"👩\u200d💻": "👩\u200d💻", "👩🏽\u200d💻": "👩🏽\u200d💻", "🏳\ufe0f\u200d🌈": "🏳\ufe0f\u200d🌈", "👩\u200dx": `👩\u200dx`,
		"\u0600\u0661": "\u0600\u0661", "café naïve 中文 שלום": "café naïve 中文 שלום",
	} {
		if got := visible(in); got != want {
			t.Errorf("visible(%+q) = %+q, want %+q", in, got, want)
		}
	}
}

// The whole value is there however it is cut, and the cuts respect Slack's
// limits.
func TestRenderKeepsTheWholeValue(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("A line of an email & more <b>.\n", 220)
	blocks := render(messenger.Message{ID: "x", Title: "t", Fields: []messenger.Field{{Label: "Message", Value: body}}})
	var got strings.Builder
	for _, b := range blocks[2:] {
		if n := utf8.RuneCountInString(b.Text.Text); n > maxSection {
			t.Errorf("a section of %d characters", n)
		}
		if !b.Expand {
			t.Error("a body section would hide behind See more")
		}
		got.WriteString(b.Text.Text)
	}
	if got.String() != escape(body) {
		t.Error("the body was changed by cutting it")
	}
}

func TestFits(t *testing.T) {
	t.Parallel()
	a := testApp(t, nil)
	field := func(n int) messenger.Message {
		return messenger.Message{Title: "t", Fields: []messenger.Field{{Label: "Message", Value: strings.Repeat("x", n)}}}
	}
	if !a.Fits(field(9000)) {
		t.Error("9,000 characters should fit")
	}
	if a.Fits(field(13000)) {
		t.Error("13,000 characters must not fit")
	}
	if a.Fits(messenger.Message{Title: strings.Repeat("x", 151)}) {
		t.Error("a cut title must not count as shown")
	}
	many := messenger.Message{Title: "t"}
	for range 30 {
		many.Fields = append(many.Fields, messenger.Field{Label: "l", Value: "a\nb"})
	}
	if a.Fits(many) {
		t.Error("more than 50 blocks must not fit")
	}
}

// ── Inbound ──

type recordingHub struct {
	clicks []messenger.Click
	links  []messenger.LinkAttempt
	unlink []messenger.Member
	refuse bool
}

func (h *recordingHub) Click(c messenger.Click) bool {
	h.clicks = append(h.clicks, c)
	return !h.refuse
}
func (h *recordingHub) Link(_ context.Context, a messenger.LinkAttempt) string {
	h.links = append(h.links, a)
	return "linked <ok>"
}
func (h *recordingHub) Unlink(_ context.Context, m messenger.Member) string {
	h.unlink = append(h.unlink, m)
	return "unlinked"
}
func (h *recordingHub) Help() string { return "help" }

func sign(secret, body string, at time.Time) (ts, sig string) {
	ts = strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	return ts, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func post(a *App, hub messenger.Hub, route, body, secret string, at time.Time) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ts, sig := sign(secret, body, at)
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", sig)
	rec := httptest.NewRecorder()
	for _, r := range a.Routes(hub) {
		if r.Path == route {
			r.Handler.ServeHTTP(rec, req)
		}
	}
	return rec
}

func pressBody(action string) string {
	return url.Values{"payload": {`{"type":"block_actions","team":{"id":"T1"},"user":{"id":"U012345","team_id":"T1"},"api_app_id":"A1",
		"container":{"type":"message","message_ts":"5.5","channel_id":"D9"},"actions":[{"action_id":"` + action + `","value":"msg-1"}]}`}}.Encode()
}

func TestInteractionBecomesAClick(t *testing.T) {
	t.Parallel()
	a, hub := testApp(t, nil), &recordingHub{}
	if rec := post(a, hub, "interactions", pressBody("fleet_approve"), testSecret, time.Now()); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	want := messenger.Click{Who: messenger.Member{WorkspaceID: "T1", MemberID: "U012345"}, Ref: messenger.Ref{Place: "D9", MessageID: "5.5", AppID: "A1"}, MessageID: "msg-1", Action: messenger.Approve}
	if len(hub.clicks) != 1 || hub.clicks[0] != want {
		t.Fatalf("%+v", hub.clicks)
	}
	// A link button and a button of some other app are acknowledged only.
	for _, id := range []string{"fleet_open", "other_approve", "fleet_everything"} {
		if rec := post(a, hub, "interactions", pressBody(id), testSecret, time.Now()); rec.Code != 200 {
			t.Errorf("%s: %d", id, rec.Code)
		}
	}
	if len(hub.clicks) != 1 {
		t.Fatalf("%+v", hub.clicks)
	}
	hub.refuse = true
	if rec := post(a, hub, "interactions", pressBody("fleet_reject"), testSecret, time.Now()); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("while stopping: %d, want 503 so the press is not lost silently", rec.Code)
	}
}

// Nothing unsigned, wrongly signed, old, changed or oversized gets through.
func TestInboundRequestsAreVerified(t *testing.T) {
	t.Parallel()
	a, hub := testApp(t, nil), &recordingHub{}
	body := pressBody("fleet_approve")
	now := time.Now()
	for _, route := range []string{"interactions", "commands"} {
		if rec := post(a, hub, route, body, "another-secret", now); rec.Code != 401 {
			t.Errorf("%s wrong secret: %d", route, rec.Code)
		}
		if rec := post(a, hub, route, body, testSecret, now.Add(-6*time.Minute)); rec.Code != 401 {
			t.Errorf("%s six minutes old: %d", route, rec.Code)
		}
		if rec := post(a, hub, route, body, testSecret, now.Add(6*time.Minute)); rec.Code != 401 {
			t.Errorf("%s from the future: %d", route, rec.Code)
		}
		if rec := post(a, hub, route, body+"&x="+strings.Repeat("y", maxInbound), testSecret, now); rec.Code != 413 {
			t.Errorf("%s oversized: %d", route, rec.Code)
		}
	}
	for _, r := range a.Routes(hub) {
		unsigned := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		rec := httptest.NewRecorder()
		r.Handler.ServeHTTP(rec, unsigned)
		if rec.Code != 401 {
			t.Errorf("%s unsigned: %d", r.Path, rec.Code)
		}
		ts, sig := sign(testSecret, body, now)
		changed := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body+"&a=b"))
		changed.Header.Set("X-Slack-Request-Timestamp", ts)
		changed.Header.Set("X-Slack-Signature", sig)
		rec = httptest.NewRecorder()
		r.Handler.ServeHTTP(rec, changed)
		if rec.Code != 401 {
			t.Errorf("%s changed after signing: %d", r.Path, rec.Code)
		}
		rec = httptest.NewRecorder()
		r.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != 405 {
			t.Errorf("%s GET: %d", r.Path, rec.Code)
		}
	}
	if len(hub.clicks)+len(hub.links)+len(hub.unlink) != 0 {
		t.Fatalf("an unverified request reached fleet: %+v", hub)
	}
}

func TestCommand(t *testing.T) {
	t.Parallel()
	a := testApp(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"team_id":"T1","team":"Acme"}`)
	})
	hub := &recordingHub{}
	form := func(team, user, text string) string {
		return url.Values{"team_id": {team}, "user_id": {user}, "user_name": {"alice"}, "command": {"/fleet"}, "text": {text}}.Encode()
	}
	rec := post(a, hub, "commands", form("T1", "U012345", " link  ABCDE-FGHJK "), testSecret, time.Now())
	var out map[string]string
	if json.Unmarshal(rec.Body.Bytes(), &out) != nil || out["response_type"] != "ephemeral" || out["text"] != "linked &lt;ok&gt;" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(hub.links) != 1 || hub.links[0].Code != "ABCDE-FGHJK" || hub.links[0].MemberID != "U012345" || hub.links[0].Name != "alice" {
		t.Fatalf("%+v", hub.links)
	}
	post(a, hub, "commands", form("T1", "U012345", "unlink"), testSecret, time.Now())
	if len(hub.unlink) != 1 {
		t.Fatalf("%+v", hub.unlink)
	}
	if rec := post(a, hub, "commands", form("T1", "U012345", "what"), testSecret, time.Now()); !strings.Contains(rec.Body.String(), "help") {
		t.Errorf("%s", rec.Body)
	}
	// Another workspace, or something that is not a person.
	for _, body := range []string{form("T2", "U012345", "link X"), form("T1", "B012345", "link X")} {
		if rec := post(a, hub, "commands", body, testSecret, time.Now()); rec.Code != 403 {
			t.Errorf("%d for %s", rec.Code, body)
		}
	}
	if len(hub.links) != 1 {
		t.Fatalf("%+v", hub.links)
	}
}
