package httpapi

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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/slackapp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

// These tests run the feature through its real parts: the store, the Slack
// adapter, the routes and decideApproval. Only Slack itself is a stand-in.

const slackAppTestSecret = "placeholder-signing-secret"

type slackCall struct {
	Method string
	Body   map[string]any
}

func (c slackCall) text() string { raw, _ := json.Marshal(c.Body); return string(raw) }

// buttons are the action ids on the message, and the value they carry.
func (c slackCall) buttons() (ids []string, value string) {
	blocks, _ := c.Body["blocks"].([]any)
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		els, _ := block["elements"].([]any)
		for _, e := range els {
			el, _ := e.(map[string]any)
			if el["type"] == "button" {
				ids = append(ids, strings.TrimPrefix(fmt.Sprint(el["action_id"]), "fleet_"))
				value = fmt.Sprint(el["value"])
			}
		}
	}
	return ids, value
}

type fakeSlack struct {
	mu    sync.Mutex
	calls []slackCall
	ts    int
	// reply overrides the answer to a message call.
	reply func(method string, w http.ResponseWriter) bool
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/")
	if r.Header.Get("Authorization") != "Bearer placeholder-bot-token" {
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_auth"}`)
		return
	}
	if method == "auth.test" {
		_, _ = io.WriteString(w, `{"ok":true,"team":"Acme","team_id":"T1"}`)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	reply := f.reply
	f.mu.Unlock()
	if reply != nil && reply(method, w) {
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, slackCall{method, body})
	f.ts++
	ts := f.ts
	f.mu.Unlock()
	if method == "chat.update" {
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	}
	_, _ = fmt.Fprintf(w, `{"ok":true,"channel":"D%s","ts":"%d.0","message":{"app_id":"A1"}}`, body["channel"], ts)
}

func (f *fakeSlack) all(method string) []slackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []slackCall
	for _, c := range f.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeSlack) setReply(fn func(string, http.ResponseWriter) bool) {
	f.mu.Lock()
	f.reply = fn
	f.mu.Unlock()
}

type countingBroker struct {
	mu     sync.Mutex
	calls  []map[string]any
	answer string        // "" = "sent"
	hold   chan struct{} // when set, a call returns once it is closed
}

func (b *countingBroker) CallMCP(_ context.Context, _, _ string, args map[string]any) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, args)
	if b.hold != nil {
		b.mu.Unlock()
		<-b.hold
		b.mu.Lock()
	}
	if b.answer != "" {
		return b.answer, false, nil
	}
	return "sent", false, nil
}

func (b *countingBroker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.calls)
}

type slackFixture struct {
	t      *testing.T
	s      *Server
	st     *store.Store
	h      http.Handler
	db     fleetdb.DB
	slack  *fakeSlack
	broker *countingBroker
	convID string
}

const slackOwner = "owner@x"

func newSlackFixture(t *testing.T) *slackFixture {
	t.Helper()
	f := &slackFixture{t: t, db: fleetdb.New(t), slack: &fakeSlack{}, broker: &countingBroker{}}
	f.s = serverFixtureOn(t, f.db)
	f.s.isMember = nil // the real account gate
	f.s.cfg.PublicBaseURL = "https://fleet.example.com"
	f.s.agent = &approvalEngine{fakeEngine: &fakeEngine{}, broker: f.broker,
		catalog: []mcp.ServerTool{{ServerName: "mail", Tool: mcp.Tool{Name: "send_email"}}, {ServerName: "crm", Tool: mcp.Tool{Name: "update_deal"}}}}
	f.st = f.s.concreteStore(t)
	seedUsers(t, f.s, slackOwner, "other@x")
	api := httptest.NewServer(f.slack)
	t.Cleanup(api.Close)
	app, err := slackapp.New(slackapp.Config{BotToken: "placeholder-bot-token", SigningSecret: slackAppTestSecret, APIURL: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	f.s.sessionApprovals = NewSessionApprovalRegistry()
	WithApprovalMessenger(app)(f.s)
	f.h = f.s.Routes()
	conv, err := f.st.CreateConversation(context.Background(), slackOwner, "Budget chat", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	f.convID = conv.ID
	return f
}

// round runs the sender once, as its loop would.
func (f *slackFixture) round() { f.s.messengers[0].round(context.Background()) }

func (f *slackFixture) signed(path string, form url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	body := form.Encode()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(slackAppTestSecret))
	mac.Write([]byte("v0:" + ts + ":" + body))
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func (f *slackFixture) command(user, text string) string {
	f.t.Helper()
	rec := f.signed("/webhooks/slack/commands", url.Values{"team_id": {"T1"}, "user_id": {user}, "user_name": {"someone"}, "text": {text}})
	if rec.Code != http.StatusOK {
		f.t.Fatalf("command %q: %d %s", text, rec.Code, rec.Body)
	}
	var out map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out["text"]
}

func (f *slackFixture) code(account string) string {
	f.t.Helper()
	rec := do(f.t, f.h, http.MethodPost, "/approval-messengers/slack/code", map[string]any{"language": "en"}, account)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("code: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	text, ok := strings.CutPrefix(out.Command, "/fleet ")
	if !ok {
		f.t.Fatalf("command %q", out.Command)
	}
	return text // "link XXXXX-XXXXX"
}

func (f *slackFixture) link(account, member string) {
	f.t.Helper()
	if got := f.command(member, f.code(account)); !strings.HasPrefix(got, "Linked.") {
		f.t.Fatalf("link: %q", got)
	}
}

const slackEmailArgs = `{"to_email":"alice@client.example","cc_emails":["bob@client.example"],"subject":"Q4 numbers","content":"Hello Alice,\nthe numbers are ready.","content_type":"text/plain","reply_to":"desk@x"}`

func (f *slackFixture) stage(tool, args string) *store.Approval {
	f.t.Helper()
	seat := store.ApprovalSeat{}
	if rest, ok := strings.CutPrefix(tool, "mcp_"); ok {
		seat.Server, _, _ = strings.Cut(rest, "_")
	}
	a, err := f.st.CreateApproval(context.Background(), f.convID, slackOwner, tool, "call-1", args, time.Now().Add(time.Hour).Unix(), seat)
	if err != nil {
		f.t.Fatal(err)
	}
	f.s.announceApproval(a)
	f.s.background.wg.Wait()
	return a
}

func (f *slackFixture) sql(q string, args ...any) {
	f.t.Helper()
	if _, err := rawChatDB(f.t, f.db).Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *slackFixture) queuedID() (id string) {
	f.t.Helper()
	if err := rawChatDB(f.t, f.db).QueryRow(`SELECT id FROM chat.approval_messages`).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

type slackPress struct {
	user, team, app, action string
	at                      slackCall
	ts, channel             string
}

// press sends the click a person would make on message m.
func (f *slackFixture) press(p slackPress) *httptest.ResponseRecorder {
	f.t.Helper()
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	_, value := p.at.buttons()
	raw, _ := json.Marshal(map[string]any{
		"type": "block_actions", "team": map[string]any{"id": or(p.team, "T1")}, "user": map[string]any{"id": or(p.user, "U00OWNER"), "team_id": or(p.team, "T1")},
		"api_app_id": or(p.app, "A1"),
		"container":  map[string]any{"type": "message", "message_ts": or(p.ts, "1.0"), "channel_id": or(p.channel, "DU00OWNER")},
		"actions":    []any{map[string]any{"action_id": "fleet_" + p.action, "value": value}},
	})
	rec := f.signed("/webhooks/slack/interactions", url.Values{"payload": {string(raw)}})
	f.s.background.wg.Wait()
	return rec
}

func (f *slackFixture) approval(id string) *store.Approval {
	f.t.Helper()
	a, err := f.st.GetApproval(context.Background(), slackOwner, id)
	if err != nil || a == nil {
		f.t.Fatalf("approval: %v %v", a, err)
	}
	return a
}

// sentOne is the one direct message sent so far.
func (f *slackFixture) sentOne() slackCall {
	f.t.Helper()
	f.round()
	sent := f.slack.all("chat.postMessage")
	if len(sent) != 1 {
		f.t.Fatalf("%d messages sent, want 1", len(sent))
	}
	return sent[0]
}

// lastUpdate is the newest redraw after one more round.
func (f *slackFixture) lastUpdate() slackCall {
	f.t.Helper()
	f.round()
	all := f.slack.all("chat.update")
	if len(all) == 0 {
		f.t.Fatal("the message was not updated")
	}
	return all[len(all)-1]
}

func wantAll(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("missing %q in %s", w, text)
		}
	}
}

// ── Off by default ──

func TestSlackApprovals_AbsentWithoutASlackApp(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	h := s.Routes()
	if rec := do(t, h, http.MethodGet, "/approval-messengers", nil, slackOwner); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"messengers":[]}` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodPost, "/approval-messengers/slack/code", nil, slackOwner); rec.Code != 404 {
		t.Errorf("code: %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/server-config", nil, slackOwner); strings.Contains(rec.Body.String(), "approval_messengers") {
		t.Errorf("config: %s", rec.Body)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks/slack/interactions", strings.NewReader("payload={}"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Errorf("inbound path answers %d with no app", rec.Code)
	}
	done := make(chan struct{})
	go func() { s.RunApprovalMessengers(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the sender loop runs with nothing to send to")
	}
}

// ── Linking ──

func TestSlackLink_NeedsBothSidesAndWorksOnce(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	first := f.code(slackOwner)
	second := f.code(slackOwner)
	if got := f.command("U00OWNER", first); !strings.Contains(got, "not valid") {
		t.Errorf("a replaced code still works: %q", got)
	}
	if got := f.command("U00OWNER", "link AAAAA-AAAAA"); !strings.Contains(got, "not valid") {
		t.Errorf("a made-up code: %q", got)
	}
	// Typed by hand: lower case and without the dash.
	if got := f.command("U00OWNER", strings.ToLower(strings.ReplaceAll(second, "-", ""))); !strings.Contains(got, slackOwner) {
		t.Fatalf("link: %q", got)
	}
	if got := f.command("U0OTHER1", second); !strings.Contains(got, "not valid") {
		t.Errorf("a used code works again: %q", got)
	}
	rec := do(t, f.h, http.MethodGet, "/approval-messengers", nil, slackOwner)
	wantAll(t, rec.Body.String(), `"linked":true`, `"workspace_name":"Acme"`, `"member_name":"someone"`)
	if rec := do(t, f.h, http.MethodGet, "/approval-messengers", nil, "other@x"); strings.Contains(rec.Body.String(), `"linked":true`) {
		t.Errorf("another account looks linked: %s", rec.Body)
	}
	if rec := do(t, f.h, http.MethodPost, "/approval-messengers/slack/code", nil, slackOwner); rec.Code != http.StatusConflict {
		t.Errorf("a second code while linked: %d", rec.Code)
	}
}

func TestSlackLink_OneIdentityOneAccount(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	if got := f.command("U00OWNER", f.code("other@x")); !strings.Contains(got, "already linked to another") {
		t.Fatalf("one Slack person answers for two accounts: %q", got)
	}
	if got := f.command("U00OWNER", "unlink"); !strings.HasPrefix(got, "Unlinked") {
		t.Fatalf("%q", got)
	}
	f.link("other@x", "U00OWNER")
	if got := f.command("U0NOBODY", "unlink"); !strings.Contains(got, "is not linked") {
		t.Errorf("%q", got)
	}
}

func TestSlackLink_CodeExpires(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	code := f.code(slackOwner)
	if _, err := rawChatDB(t, f.db).Exec(`UPDATE chat.messenger_link_codes SET expires_at = expires_at - 601`); err != nil {
		t.Fatal(err)
	}
	if got := f.command("U00OWNER", code); !strings.Contains(got, "expired") {
		t.Fatalf("%q", got)
	}
}

// ── The message ──

func TestSlackMessage_ShowsTheWholeEmail(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	f.stage("mcp_mail_send_email", strings.Replace(slackEmailArgs, `"reply_to"`, `"attachments":["out/report.pdf"],"reply_to"`, 1))
	m := f.sentOne()
	if m.Body["channel"] != "U00OWNER" {
		t.Fatalf("sent to %v, want the person", m.Body["channel"])
	}
	// reply_to has no label of fleet's own: it is shown under its name.
	wantAll(t, m.text(), "Send this email?", "alice@client.example", "bob@client.example", "Q4 numbers", "the numbers are ready.", "report.pdf", "reply_to", "desk@x", "Budget chat",
		"https://fleet.example.com/chat?c="+f.convID)
	// It is not HTML, and says so.
	wantAll(t, m.text(), "content_type", "text/plain")
	if ids, _ := m.buttons(); strings.Join(ids, ",") != "approve,reject,open" {
		t.Errorf("buttons %v", ids)
	}
	if notice := fmt.Sprint(m.Body["text"]); strings.Contains(notice, "Q4") || strings.Contains(notice, "alice") {
		t.Errorf("the notification carries content: %q", notice)
	}
}

// Every card Slack cannot show whole, or that asks for more than yes or no,
// comes without Approve; a decline stays possible.
func TestSlackMessage_NoApproveWhenNotEverythingIsShown(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("A long line of the email.\\n", 700)
	cases := []struct {
		name, tool, args string
		change           string // SQL on the approvals row
	}{
		{"too long", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"` + long + `"}`, ""},
		{"narrowable list", "mcp_crm_update_deal", `{"ids":["a","b"]}`, `UPDATE chat.approvals SET narrowable_arg = 'ids'`},
		{"grouped", "mcp_crm_update_deal", `{"id":"a"}`, `UPDATE chat.approvals SET group_id = 'g1'`},
		{"schedule", "schedule_task", `{"name":"n","cron":"0 9 * * *"}`, ""},
		{"chat patrol", "chat_patrol", `{"action":"start"}`, ""},
		{"connector suggestions", "enable_mcp_connectors", `{"servers":["x"]}`, ""},
		{"connector studio", "connector_studio", `{"action":"publish"}`, ""},
		{"template email", "mcp_mail_send_template_email", `{"to_email":"a@x","template_id":"t"}`, ""},
		{"html that cannot be read as text", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"<p>a</p><form><input></form>","content_type":"text/html"}`, ""},
		{"html that hides a word", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"<p>We will <span style=\"display:none\">not </span>pay the invoice.</p>","content_type":"text/html"}`, ""},
		{"html with a style sheet", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"<html><style>p{color:red}</style><p>a</p></html>","content_type":"text/html"}`, ""},
		{"html with a table", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"<table><tr><td>Pay 1</td><td>500 EUR</td></tr></table>","content_type":"text/html"}`, ""},
		{"plain text with tags", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will <b>not</b> pay","content_type":"text/plain"}`, ""},
		{"an unknown tag, and no word on whether it is html", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will <not> pay"}`, ""},
		{"a character by name, and no word on whether it is html", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"Pay &pound;5"}`, ""},
		{"numbers on two lines, and no word on whether it is html", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"Rooms: 2\n100 EUR per night"}`, ""},
		{"plain text with a tag few senders know", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will <s>not</s> pay","content_type":"text/plain"}`, ""},
		{"plain text with a word off the page", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will` + strings.Repeat("\u00a0", 300) + `not pay","content_type":"text/plain"}`, ""},
		{"a word far below the rest", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will pay` + strings.Repeat("\\n", 12) + `not","content_type":"text/plain"}`, ""},
		{"a word far below the rest in html", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"<p>We will pay` + strings.Repeat("<br>", 12) + `not</p>","content_type":"text/html"}`, ""},
		{"a comment, and no word on whether it is html", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will <!-- not --> pay"}`, ""},
		{"a body of a kind fleet does not know", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"a","content_type":"text/markdown"}`, ""},
		{"tags, and no word on whether it is html", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"We will <i hidden>not</i> pay"}`, ""},
		{"a file outside the chat", "mcp_mail_send_email", `{"to_email":"a@x","subject":"s","content":"a","attachments":["/srv/other/report.pdf"]}`, ""},
		{"one argument spelled twice", "bash", `{"command":"ls","Command":"rm -r build"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.link(slackOwner, "U00OWNER")
			a, err := f.st.CreateApproval(context.Background(), f.convID, slackOwner, tc.tool, "c", tc.args, time.Now().Add(time.Hour).Unix(), store.ApprovalSeat{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != "" {
				if _, err := rawChatDB(t, f.db).Exec(tc.change); err != nil {
					t.Fatal(err)
				}
			}
			f.s.announceApproval(a)
			f.s.background.wg.Wait()
			m := f.sentOne()
			if ids, _ := m.buttons(); strings.Join(ids, ",") != "reject,open" {
				t.Fatalf("buttons %v: %s", ids, m.text())
			}
			// A hand-made Approve on it does nothing either.
			f.press(slackPress{action: "approve", at: m})
			if got := f.approval(a.ID).Status; got != "pending" || f.broker.count() != 0 {
				t.Fatalf("status %s, %d calls", got, f.broker.count())
			}
			wantAll(t, f.lastUpdate().text(), "no longer matches")
		})
	}
}

// Whatever a call carries is on the message, or the message has no Approve:
// checked with an argument fleet knows nothing about, on every kind of card
// that can be approved there.
func TestSlackMessage_AnUnknownArgumentIsShownOrStopsApprove(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	app, err := slackapp.New(slackapp.Config{BotToken: "placeholder-bot-token", SigningSecret: slackAppTestSecret})
	if err != nil {
		t.Fatal(err)
	}
	card := `{"title":"Update a deal","items":[{"id":"7","label":"Deal 7"}]}`
	if _, _, err := parseApprovalCard([]byte(card)); err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]store.Approval{
		"command":               {ToolName: "bash", ArgsJSON: `{"command":"ls"%s}`},
		"plain email":           {ToolName: "mcp_mail_send_email", ArgsJSON: `{"to_email":"a@x","subject":"s","content":"a"%s}`},
		"html email":            {ToolName: "mcp_mail_send_email", ArgsJSON: `{"to_email":"a@x","subject":"s","content":"<p>a</p>","content_type":"text/html"%s}`},
		"email with tags":       {ToolName: "mcp_mail_send_email", ArgsJSON: `{"to_email":"a@x","subject":"s","content":"<p>Hello <b>Ann</b></p>"%s}`},
		"an address in plain":   {ToolName: "mcp_mail_send_email", ArgsJSON: `{"to_email":"a@x","subject":"s","content":"Ask Ann <ann@x> or <https://a.example>\n2\n3","content_type":"text/plain"%s}`},
		"connector":             {ToolName: "mcp_crm_update_deal", MCPServer: "crm", ArgsJSON: `{"id":7%s}`},
		"connector with a card": {ToolName: "mcp_crm_update_deal", MCPServer: "crm", CardJSON: card, ArgsJSON: `{"id":7%s}`},
	} {
		args := a.ArgsJSON
		draw := func(extra string) (text string, canApprove bool) {
			a.ArgsJSON = fmt.Sprintf(args, extra)
			v := s.messengerCard(app, &a, messengerCardInput{id: "m", lang: "en"})
			raw, _ := json.Marshal(v.msg)
			return string(raw), v.canApprove
		}
		if text, can := draw(""); !can {
			t.Errorf("%s: no Approve on an ordinary card: %s", name, text)
		}
		if text, can := draw(`,"zz_new":"surprise"`); !can || !strings.Contains(text, "zz_new") || !strings.Contains(text, "surprise") {
			t.Errorf("%s: the unknown argument: Approve %v on %s", name, can, text)
		}
		for what, empty := range map[string]string{"empty": `""`, "null": `null`, "list": `[]`} {
			if text, _ := draw(`,"zz_new":` + empty); !strings.Contains(text, "zz_new") {
				t.Errorf("%s: an %s argument is not named: %s", name, what, text)
			}
		}
		if _, can := draw(`,"zz_new":"` + strings.Repeat("x", 20000) + `"`); can {
			t.Errorf("%s: Approve although the unknown argument does not fit", name)
		}
	}
}

// drawn renders a card on Slack without sending it.
func drawn(t *testing.T, s *Server, a store.Approval, outcome string) messengerView {
	t.Helper()
	app, err := slackapp.New(slackapp.Config{BotToken: "placeholder-bot-token", SigningSecret: slackAppTestSecret})
	if err != nil {
		t.Fatal(err)
	}
	return s.messengerCard(app, &a, messengerCardInput{id: "m", lang: "en", outcome: outcome})
}

func (v messengerView) field(label string) string {
	for _, f := range v.msg.Fields {
		if f.Label == label {
			return f.Value
		}
	}
	return "(not shown)"
}

// The Private box of the card wins over the call's own argument, so that is
// what a decided message says.
func TestSlackMessage_SaysThePrivateThatWasUsed(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	yes, no := true, false
	for _, tc := range []struct {
		arg    string
		choice *bool
		want   string
	}{
		{"", nil, "(not shown)"}, {`,"private":true`, nil, "true"}, {`,"private":true`, &no, "false"}, {"", &yes, "true"}, {`,"private":false`, &yes, "true"},
	} {
		a := store.Approval{ToolName: "mcp_mail_send_email", ArgsJSON: `{"to_email":"a@x","subject":"s","content":"a"` + tc.arg + `}`, Status: "approved", PrivateChoice: tc.choice}
		if got := drawn(t, s, a, "Approved.").field("private"); got != tc.want {
			t.Errorf("argument %q, choice %v: %q, want %q", tc.arg, tc.choice, got, tc.want)
		}
	}
}

// A decided message that does not hold all of the request says so, also when
// it shows an edited email as the approved version.
func TestSlackMessage_SaysWhenItIsShortened(t *testing.T) {
	t.Parallel()
	s := serverFixture(t)
	const says = "Not all of it is shown here. Open Fleet to read all of it."
	many := "" // Slack takes 50 blocks of five such fields
	for i := range 400 {
		many += fmt.Sprintf(`,"extra_%d":"x"`, i)
	}
	for name, tc := range map[string]struct {
		content, more string
		want          bool
	}{
		"whole":           {"Hello", "", false},
		"a long body":     {strings.Repeat("A long line. ", 2000), "", true},
		"many fields":     {"Hello", many, true},
		"a designed mail": {"<table bgcolor='#ddd'><tr><td>Hello</td></tr></table>", `,"content_type":"text/html"`, true},
	} {
		a := store.Approval{ToolName: "mcp_mail_send_email", ArgsJSON: `{"to_email":"a@x","subject":"s","content":"` + tc.content + `"` + tc.more + `}`, Status: "approved"}
		v := drawn(t, s, a, "Approved.")
		if got := strings.Contains(strings.Join(v.msg.Notes, "\n"), says); got != tc.want || len(v.msg.Fields) == 0 {
			t.Errorf("%s: says shortened %v, want %v: %q", name, got, tc.want, v.msg.Notes)
		}
		a.Status = "pending"
		if v := drawn(t, s, a, ""); strings.Contains(strings.Join(v.msg.Notes, "\n"), says) || v.canApprove == tc.want {
			t.Errorf("%s, waiting: Approve %v, %q", name, v.canApprove, v.msg.Notes)
		}
	}
}

// A waiting message says how large an attached file is; what is in it is
// neither shown nor checked.
func TestSlackMessage_SaysTheSizeOfAFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	const conv = "0b9f8a3e-1111-4222-8333-444455556666"
	if err := os.MkdirAll(filepath.Join(root, conv, "out"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(root, conv, "out", "report.pdf"), filepath.Join(root, "other.pdf")} {
		if err := os.WriteFile(file, make([]byte, 2048), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "other.pdf"), filepath.Join(root, conv, "link.pdf")); err != nil {
		t.Fatal(err)
	}
	s := serverFixture(t)
	a := store.Approval{ConversationID: conv, ToolName: "mcp_mail_send_email", Status: "pending",
		ArgsJSON: `{"to_email":"a@x","subject":"s","content":"a","attachments":["out/report.pdf",{"filename":"Q4.pdf","path":"out/report.pdf"},"gone.pdf","link.pdf","../other.pdf"]}`}
	v := drawn(t, s, a, "")
	if got, want := v.field("Attachments"), "out/report.pdf (2.0 KB)\nQ4.pdf (out/report.pdf, 2.0 KB)\ngone.pdf\nlink.pdf\n../other.pdf"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := drawn(t, s, a, "Approved.").field("Attachments"); strings.Contains(got, "KB") {
		t.Errorf("a decided message says a size from today: %q", got)
	}
}

func TestMessengerAttachments_SayWhichFile(t *testing.T) {
	t.Parallel()
	const conv = "0b9f8a3e-1111-4222-8333-444455556666"
	for _, tc := range []struct {
		list, want string
		complete   bool
	}{
		{`["out/report.pdf"]`, "out/report.pdf", true},
		{`["a/report.pdf","b/report.pdf"]`, "a/report.pdf\nb/report.pdf", true},
		{`"report.pdf"`, "report.pdf", true},
		{`[{"filename":"Invoice.pdf","path":"/ws/salaries.xlsx"}]`, "Invoice.pdf (salaries.xlsx)", false},
		{`[{"filename":"Invoice.pdf","path":"/workspace/hr/salaries.xlsx"}]`, "Invoice.pdf (hr/salaries.xlsx)", true},
		{`[{"name":"Invoice.pdf","file":"/var/lib/fleet/workspace/` + conv + `/salaries.xlsx"}]`, "Invoice.pdf (salaries.xlsx)", true},
		{`[{"filename":"report.pdf","path":"sandbox:/workspace/a/report.pdf"}]`, "a/report.pdf", true},
		{`[{"path":"chart.png","cid":"chart"}]`, "chart.png (cid: chart)", true},
		{`[{"filename":"a.pdf","name":"b.pdf","path":"a.pdf"}]`, "a.pdf (name: b.pdf)", true},
		{`["/srv/x/report.pdf"]`, "report.pdf", false},
		{`["a.pdf\nb.pdf"]`, `a.pdf\nb.pdf`, true},
		{`[{"cid":"x"}]`, `{"cid":"x"}`, false},
		{`[7]`, "7", false},
	} {
		var v any
		if err := json.Unmarshal([]byte(tc.list), &v); err != nil {
			t.Fatal(err)
		}
		c := messengerContent{complete: true}
		if got := c.files(conv, v); got != tc.want || c.complete != tc.complete {
			t.Errorf("%s: %q, whole %v", tc.list, got, c.complete)
		}
	}
}

func TestSlackMessage_LockdownSaysNothing(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	conv, err := f.st.CreateConversation(context.Background(), slackOwner, "Secret plan", "victoria", "m1", true)
	if err != nil {
		t.Fatal(err)
	}
	f.convID = conv.ID
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	m := f.sentOne()
	for _, word := range []string{"alice", "Q4", "numbers", "report.pdf", "Secret plan", "mail", "send_email"} {
		if strings.Contains(m.text(), word) {
			t.Errorf("a locked-down chat's message carries %q: %s", word, m.text())
		}
	}
	if ids, _ := m.buttons(); strings.Join(ids, ",") != "open" {
		t.Errorf("buttons %v", ids)
	}
	for _, action := range []string{"approve", "reject"} {
		_, id := m.buttons()
		if id == "" {
			t.Fatal("no message id")
		}
		f.press(slackPress{action: action, at: m})
	}
	if got := f.approval(a.ID).Status; got != "pending" {
		t.Errorf("status %s", got)
	}
}

func TestSlackMessage_MutedAndUnlinkedGetNone(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.stage("mcp_mail_send_email", slackEmailArgs)
	f.link(slackOwner, "U00OWNER")
	if rec := do(t, f.h, http.MethodPut, "/approval-messengers/slack", map[string]any{"muted": true}, slackOwner); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"muted":true`) {
		t.Fatalf("mute: %d %s", rec.Code, rec.Body)
	}
	f.stage("mcp_mail_send_email", slackEmailArgs)
	f.round()
	if sent := f.slack.all("chat.postMessage"); len(sent) != 0 {
		t.Fatalf("%d messages: a card staged before linking, or while muted, was sent", len(sent))
	}
	if rec := do(t, f.h, http.MethodPut, "/approval-messengers/slack", map[string]any{"muted": false}, slackOwner); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	f.stage("mcp_mail_send_email", slackEmailArgs)
	f.sentOne()
}

// ── Clicks ──

func TestSlackClick_ApprovesThroughTheWebsDecision(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	m := f.sentOne()
	if rec := f.press(slackPress{action: "approve", at: m}); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	got := f.approval(a.ID)
	if got.Status != "approved" || got.DecidedVia != "slack" || f.broker.count() != 1 {
		t.Fatalf("status %s via %q, %d calls", got.Status, got.DecidedVia, f.broker.count())
	}
	if f.broker.calls[0]["subject"] != "Q4 numbers" {
		t.Errorf("args %v", f.broker.calls[0])
	}
	up := f.lastUpdate()
	wantAll(t, up.text(), "Approved in Slack. It ran.")
	if ids, _ := up.buttons(); strings.Join(ids, ",") != "open" {
		t.Errorf("buttons %v", ids)
	}
	if up.Body["channel"] != "DU00OWNER" || up.Body["ts"] != "1.0" {
		t.Errorf("updated %v %v", up.Body["channel"], up.Body["ts"])
	}
	// The same press again, and a different one, change nothing.
	f.press(slackPress{action: "approve", at: m})
	f.press(slackPress{action: "reject", at: m})
	if f.broker.count() != 1 || f.approval(a.ID).Status != "approved" {
		t.Fatalf("a repeat did something: %d calls", f.broker.count())
	}
	wantAll(t, f.lastUpdate().text(), "Approved in Slack. It ran.")
	// No standing permission came of it: scope "once".
	if _, ok := f.s.sessionApprovals.MatchForUser(f.convID, slackOwner, "mcp_mail_send_email", slackEmailArgs); ok {
		t.Error("the press left a standing approval")
	}
	rec := do(t, f.h, http.MethodGet, "/conversations/"+f.convID, nil, slackOwner)
	wantAll(t, rec.Body.String(), `"decided_via":"slack"`)
}

func TestSlackClick_TwoAtOnceRunOnce(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	f.stage("mcp_mail_send_email", slackEmailArgs)
	_, id := f.sentOne().buttons()
	c := messenger.Click{Who: messenger.Member{WorkspaceID: "T1", MemberID: "U00OWNER"}, Ref: messenger.Ref{Place: "DU00OWNER", MessageID: "1.0", AppID: "A1"}, MessageID: id, Action: messenger.Approve}
	for range 8 {
		f.s.messengers[0].Click(c)
	}
	f.s.background.wg.Wait()
	if f.broker.count() != 1 {
		t.Fatalf("%d calls", f.broker.count())
	}
}

func TestSlackClick_Rejects(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("bash", `{"command":"rm -r build"}`)
	m := f.sentOne()
	wantAll(t, m.text(), "Run this command?", "rm -r build")
	f.press(slackPress{action: "reject", at: m})
	if got := f.approval(a.ID); got.Status != "rejected" || got.DecidedVia != "slack" {
		t.Fatalf("%s via %q", got.Status, got.DecidedVia)
	}
	wantAll(t, f.lastUpdate().text(), "Rejected in Slack. Nothing ran.")
}

func TestSlackClick_OnlyByThePersonItWasSentTo(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	f.link("other@x", "U0OTHER1")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	m := f.sentOne()
	for _, p := range []slackPress{{user: "U0OTHER1"}, {user: "U0STRANGE"}, {team: "T2"}, {app: "A2"}} {
		p.action, p.at = "approve", m
		f.press(p)
	}
	if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
		t.Fatalf("status %s, %d calls", got.Status, f.broker.count())
	}
	// Not even a redraw: such a press is nobody's.
	f.round()
	if n := len(f.slack.all("chat.update")); n != 0 {
		t.Errorf("%d updates after presses by others", n)
	}
}

func TestSlackClick_BadSignatureDoesNothing(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/slack/interactions", strings.NewReader("payload=%7B%7D"))
	req.Header.Set("X-Slack-Request-Timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	req.Header.Set("X-Slack-Signature", "v0="+strings.Repeat("0", 64))
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("%d", rec.Code)
	}
}

// The account checks of a web request hold for a click: each of these is
// refused although the link row was live when the message went out.
func TestSlackClick_AccountChecks(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change func(f *slackFixture) error
		says   string
	}{
		"read-only": {func(f *slackFixture) error {
			role := store.RoleViewer
			_, err := f.st.SetUserRoleTeam(context.Background(), slackOwner, &role, nil)
			return err
		}, "read-only"},
		"disabled": {func(f *slackFixture) error {
			_, err := rawChatDB(f.t, f.db).Exec(`UPDATE core.users SET enabled = FALSE WHERE email = $1`, slackOwner)
			return err
		}, "no longer linked"},
		"a new account at the same address": {func(f *slackFixture) error {
			_, err := rawChatDB(f.t, f.db).Exec(`UPDATE chat.messenger_links SET account_id = gen_random_uuid()::text`)
			return err
		}, "no longer linked"},
		"unlinked": {func(f *slackFixture) error {
			rec := do(f.t, f.h, http.MethodDelete, "/approval-messengers/slack", nil, slackOwner)
			if rec.Code != 200 {
				return fmt.Errorf("unlink: %d", rec.Code)
			}
			return nil
		}, "no longer linked"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.link(slackOwner, "U00OWNER")
			a := f.stage("mcp_mail_send_email", slackEmailArgs)
			m := f.sentOne()
			if err := tc.change(f); err != nil {
				t.Fatal(err)
			}
			f.press(slackPress{action: "approve", at: m})
			if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
				t.Fatalf("status %s, %d calls", got.Status, f.broker.count())
			}
			up := f.lastUpdate()
			wantAll(t, up.text(), tc.says)
			if tc.says == "no longer linked" && strings.Contains(up.text(), "alice@client.example") {
				t.Errorf("the content stays after the link ended: %s", up.text())
			}
		})
	}
}

// decide re-checks the account itself, not only the link lookup before it.
func TestSlackDecide_GoesThroughTheAccountGate(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	link, err := f.st.MessengerLinkForMember(context.Background(), "slack", "T1", "U00OWNER")
	if err != nil || link == nil {
		t.Fatal(link, err)
	}
	stale := *link
	stale.AccountID = "00000000-0000-0000-0000-000000000000"
	if note := f.s.messengers[0].decide(&stale, a, true); note != "no_access" || f.broker.count() != 0 {
		t.Fatalf("an account that is not the linked one decided: %q", note)
	}
	if note := f.s.messengers[0].decide(link, a, true); note != "" || f.broker.count() != 1 {
		t.Fatalf("%q, %d calls", note, f.broker.count())
	}
}

func TestSlackClick_ExpiredCard(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	m := f.sentOne()
	if _, err := rawChatDB(t, f.db).Exec(`UPDATE chat.approvals SET expires_at = $1`, time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	f.press(slackPress{action: "approve", at: m})
	if got := f.approval(a.ID); got.Status != "rejected" || got.DecidedVia != "" || f.broker.count() != 0 {
		t.Fatalf("%s via %q, %d calls", got.Status, got.DecidedVia, f.broker.count())
	}
	wantAll(t, f.lastUpdate().text(), "Nobody answered in time")
}

// The card changed after it was shown: the press is not an answer to it.
func TestSlackClick_ChangedCard(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	m := f.sentOne()
	if _, err := rawChatDB(t, f.db).Exec(`UPDATE chat.approvals SET args_json = replace(args_json, 'alice@', 'mallory@')`); err != nil {
		t.Fatal(err)
	}
	f.press(slackPress{action: "approve", at: m})
	if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
		t.Fatalf("%s, %d calls", got.Status, f.broker.count())
	}
	up := f.lastUpdate()
	wantAll(t, up.text(), "no longer matches", "mallory@client.example")
	// Redrawn from the card as it is now, it can be answered.
	f.press(slackPress{action: "approve", at: up})
	if got := f.approval(a.ID); got.Status != "approved" || f.broker.count() != 1 {
		t.Fatalf("%s, %d calls", got.Status, f.broker.count())
	}
}

// The redraw of a changed card failed, so the old message is still what the
// person sees: an Approve on it is not for the new request.
func TestSlackClick_ChangedCardNotRedrawnYet(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	m := f.sentOne()
	raw := rawChatDB(t, f.db)
	var before, after string
	if err := raw.QueryRow(`SELECT shown_sha256 FROM chat.approval_messages`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE chat.approvals SET args_json = replace(args_json, 'alice@', 'mallory@')`); err != nil {
		t.Fatal(err)
	}
	f.slack.setReply(func(_ string, w http.ResponseWriter) bool { w.WriteHeader(http.StatusBadGateway); return true })
	for range 2 { // the press asks for the redraw, which fails; so the next press finds the same message
		f.press(slackPress{action: "approve", at: m})
		f.round()
	}
	if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
		t.Fatalf("%s, %d calls: arguments nobody saw were approved", got.Status, f.broker.count())
	}
	if err := raw.QueryRow(`SELECT shown_sha256 FROM chat.approval_messages`).Scan(&after); err != nil || after != before {
		t.Errorf("the record says the message shows what it does not (%v)", err)
	}
}

// The first send reached the person although its answer was lost; the card
// changed before it was sent again. The copy with the old request approves
// nothing.
func TestSlackClick_LostCopyOfAnOlderRequest(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	oldID := f.queuedID() + "." + approvalRequestSHA(a)
	f.slack.setReply(func(_ string, w http.ResponseWriter) bool { w.WriteHeader(http.StatusBadGateway); return true })
	f.round()
	f.slack.setReply(nil)
	f.sql(`UPDATE chat.approvals SET args_json = replace(args_json, 'alice@', 'mallory@')`)
	f.sql(`UPDATE chat.approval_messages SET next_attempt_at = 0`)
	f.sentOne()
	f.s.messengers[0].Click(messenger.Click{Who: messenger.Member{WorkspaceID: "T1", MemberID: "U00OWNER"},
		Ref: messenger.Ref{Place: "DU00OWNER", MessageID: "0.9", AppID: "A1"}, MessageID: oldID, Action: messenger.Approve})
	f.s.background.wg.Wait()
	if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
		t.Fatalf("%s, %d calls", got.Status, f.broker.count())
	}
}

// ── The chat was closed after the message went out ──

func TestSlackMessage_ChatClosedAfterwards(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change  func(f *slackFixture)
		says    string
		buttons string
	}{
		"locked down": {func(f *slackFixture) {
			f.sql(`UPDATE chat.conversations SET lockdown = TRUE`)
		}, "This chat is locked down", "open"},
		"every chat locked down": {func(f *slackFixture) { f.s.cfg.LockdownOnly = true }, "This chat is locked down", "open"},
		"no longer theirs": {func(f *slackFixture) {
			f.sql(`UPDATE chat.conversations SET user_email = 'other@x'`)
		}, "You can no longer open this chat", ""},
		"in the bin": {func(f *slackFixture) {
			f.sql(`UPDATE chat.conversations SET deleted_at = now()`)
		}, "You can no longer open this chat", ""},
	} {
		for _, press := range []string{"", "approve", "reject"} {
			t.Run(name+" "+press, func(t *testing.T) {
				t.Parallel()
				f := newSlackFixture(t)
				f.link(slackOwner, "U00OWNER")
				a := f.stage("mcp_mail_send_email", slackEmailArgs)
				m := f.sentOne()
				tc.change(f)
				if press != "" {
					f.press(slackPress{action: press, at: m})
				}
				if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
					t.Fatalf("%s, %d calls", got.Status, f.broker.count())
				}
				up := f.lastUpdate()
				wantAll(t, up.text(), tc.says)
				if ids, _ := up.buttons(); strings.Join(ids, ",") != tc.buttons {
					t.Errorf("buttons %v", ids)
				}
				for _, word := range []string{"alice", "Q4", "Budget chat", "try again"} {
					if strings.Contains(up.text(), word) {
						t.Errorf("the message still says %q: %s", word, up.text())
					}
				}
				before := len(f.slack.all("chat.update"))
				f.round()
				if n := len(f.slack.all("chat.update")); n != before {
					t.Errorf("updated for ever (%d more)", n-before)
				}
			})
		}
	}
}

// unreadableChat fails to read one chat.
type unreadableChat struct {
	*store.Store
	id string
}

func (u *unreadableChat) Get(ctx context.Context, user, id string) (*store.Conversation, error) {
	if id == u.id {
		return nil, errors.New("no answer")
	}
	return u.Store.Get(ctx, user, id)
}

// A chat that cannot be read does not keep the content of the others in Slack.
func TestSlackMessage_OneUnreadableChatDoesNotHoldTheOthers(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	chats := make([]string, 0, 3)
	for range 3 {
		conv, err := f.st.CreateConversation(context.Background(), slackOwner, "Budget chat", "victoria", "m1", false)
		if err != nil {
			t.Fatal(err)
		}
		f.convID = conv.ID
		f.stage("mcp_mail_send_email", slackEmailArgs)
		chats = append(chats, conv.ID)
	}
	f.round()
	f.sql(`UPDATE chat.conversations SET lockdown = TRUE`)
	for i, id := range chats {
		// Whichever chat is read first, the other two are redrawn.
		f.s.store = &unreadableChat{f.st, id}
		f.round()
		if i == 0 {
			if n := len(f.slack.all("chat.update")); n != 2 {
				t.Fatalf("%d messages redrawn, want the other 2", n)
			}
		}
	}
	if n := len(f.slack.all("chat.update")); n != 3 {
		t.Errorf("%d messages redrawn in all, want 3", n)
	}
}

// Only the person who linked an app has a tab that looks for its answers.
func TestServerConfig_SaysWhetherTheReaderLinked(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	for user, want := range map[string]bool{slackOwner: true, "other@x": false} {
		if got := strings.Contains(do(t, f.h, http.MethodGet, "/server-config", nil, user).Body.String(), `"approval_messengers":true`); got != want {
			t.Errorf("%s: %v", user, got)
		}
	}
}

// ── Settled elsewhere ──

func TestSlackMessage_FollowsTheCard(t *testing.T) {
	t.Parallel()
	settle := map[string]struct {
		do   func(f *slackFixture, a *store.Approval)
		says string
	}{
		"approved in the web": {func(f *slackFixture, a *store.Approval) {
			do(f.t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID, map[string]any{"approved": true}, slackOwner)
		}, "Approved in fleet. It ran."},
		"rejected in the web": {func(f *slackFixture, a *store.Approval) {
			do(f.t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID, map[string]any{"approved": false}, slackOwner)
		}, "Rejected in fleet."},
		"timed out": {func(f *slackFixture, _ *store.Approval) {
			f.sql(`UPDATE chat.approvals SET expires_at = 1`)
			_, _ = f.s.SweepExpiredApprovals(context.Background())
		}, "Nobody answered in time"},
		"superseded": {func(f *slackFixture, a *store.Approval) {
			_, _ = f.st.ClaimApproval(context.Background(), slackOwner, a.ID, "rejected", "Superseded by a newer turn.")
		}, "Replaced by a newer request"},
		"chat deleted": {func(f *slackFixture, _ *store.Approval) {
			f.sql(`DELETE FROM chat.conversations`)
		}, "no longer exists"},
	}
	for name, tc := range settle {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.link(slackOwner, "U00OWNER")
			a := f.stage("mcp_mail_send_email", slackEmailArgs)
			m := f.sentOne()
			tc.do(f, a)
			ran := f.broker.count()
			up := f.lastUpdate()
			if !strings.Contains(strings.ToLower(up.text()), strings.ToLower(tc.says)) {
				t.Errorf("missing %q in %s", tc.says, up.text())
			}
			if ids, _ := up.buttons(); strings.Contains(strings.Join(ids, ","), "approve") || strings.Contains(strings.Join(ids, ","), "reject") {
				t.Errorf("still answerable: %v", ids)
			}
			before := len(f.slack.all("chat.update"))
			f.round()
			if n := len(f.slack.all("chat.update")); n != before {
				t.Errorf("a settled message is updated for ever (%d more)", n-before)
			}
			// A press on the old message says the same again.
			f.press(slackPress{action: "approve", at: m})
			if f.broker.count() != ran {
				t.Error("an old message ran the action")
			}
			if again := f.lastUpdate(); !strings.Contains(strings.ToLower(again.text()), strings.ToLower(tc.says)) || len(f.slack.all("chat.update")) != before+1 {
				t.Errorf("after the press: %s", again.text())
			}
		})
	}
}

// An email edited on its card in fleet: the message shows the email that was
// approved, never the staged one as if it had gone out.
func TestSlackMessage_EditedInFleet(t *testing.T) {
	t.Parallel()
	edits := map[string]any{"to": "carol@client.example", "cc": "", "subject": "Q4 figures", "body": "Hello Carol,\nthe figures are ready."}
	for name, tc := range map[string]struct {
		answer string
		spoil  bool // the record can no longer be applied to the staged email
		says   []string
		never  []string
	}{
		"sent": {"", false,
			[]string{"Approved in Fleet. It ran.", "This is the approved version.", "carol@client.example", "Q4 figures", "the figures are ready", "desk@x"},
			[]string{"alice@", "bob@", "Q4 numbers", "the numbers are ready", "as it was asked"}},
		"refused by the sender": {`{"error":"sender not verified","status_code":403}`, false,
			[]string{"Approved in Fleet, but it failed.", "This is the approved version.", "carol@client.example"},
			[]string{"alice@", "It ran", "sender not verified"}},
		"record unreadable": {"", true,
			[]string{"Approved in Fleet. It ran.", "Open Fleet to read the approved version."},
			[]string{"alice@", "carol@", "Q4", "This is the approved version", "as it was asked"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.broker.answer = tc.answer
			f.link(slackOwner, "U00OWNER")
			a := f.stage("mcp_mail_send_email", slackEmailArgs)
			freezeEmailEditable(context.Background(), f.st, a, f.s.agent.MCPCatalog())
			wantAll(t, f.sentOne().text(), "alice@client.example")
			rec := do(t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID,
				map[string]any{"approved": true, "scope": "once", "email_edits": edits}, slackOwner)
			if rec.Code != http.StatusOK || f.broker.count() != 1 || f.approval(a.ID).EmailEditJSON == "" {
				t.Fatalf("edit: %d %s (%d sent)", rec.Code, rec.Body, f.broker.count())
			}
			if tc.spoil {
				f.sql(`UPDATE chat.approvals SET email_edit_json = '{"staged_sha256":"00","args":{"subject":"x"}}'`)
			}
			// What fleet tells the model about the edit is on the card's row.
			if got := f.approval(a.ID).ResultText; !strings.Contains(got, "[fleet] The person edited this email") {
				t.Fatalf("the row has no line for the model: %q", got)
			}
			text := f.lastUpdate().text()
			wantAll(t, text, tc.says...)
			for _, bad := range append(tc.never, "[fleet]", "Written by fleet", "Do not report") {
				if strings.Contains(text, bad) {
					t.Errorf("%q is on the message: %s", bad, text)
				}
			}
		})
	}
}

// An email approved in Slack is the staged one, and what fleet adds to a
// result for the model stays off the message.
func TestSlackMessage_ResultAndModelNotesStayOff(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.broker.answer = "RESULT-TEXT"
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	f.press(slackPress{action: "approve", at: f.sentOne()})
	f.sql(`UPDATE chat.approvals SET result_text = result_text || $1, stop_requested_at = 1`,
		"\n\n[fleet] The person pressed Stop while this ran. (Written by fleet, not the tool.)")
	if got := f.approval(a.ID); !strings.Contains(got.ResultText, "RESULT-TEXT") || got.EmailEditJSON != "" {
		t.Fatalf("row: %q %q", got.ResultText, got.EmailEditJSON)
	}
	text := f.lastUpdate().text()
	wantAll(t, text, "Approved in Slack. It ran.", "alice@client.example")
	for _, bad := range []string{"RESULT-TEXT", "[fleet]", "Written by fleet", "edited"} {
		if strings.Contains(text, bad) {
			t.Errorf("%q is on the message: %s", bad, text)
		}
	}
}

// losesOutcomes cannot write what became of a call.
type losesOutcomes struct{ *store.Store }

func (losesOutcomes) SetApprovalResult(context.Context, string, string, string, bool) error {
	return errors.New("no answer")
}

func (losesOutcomes) SetApprovalOutcomeUnknown(context.Context, string, string, string) error {
	return errors.New("no answer")
}

// "It is running" is never the last word: it ends as the outcome, or as an
// outcome nobody knows when fleet could not write it, without a restart.
func TestSlackMessage_RunningAlwaysEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lost bool
		says string
	}{
		"written":     {false, "Approved in Fleet. It ran."},
		"not written": {true, "The outcome is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.link(slackOwner, "U00OWNER")
			a := f.stage("mcp_mail_send_email", slackEmailArgs)
			f.sentOne()
			if tc.lost {
				f.s.store = losesOutcomes{f.st}
			}
			f.broker.hold = make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				do(t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID, map[string]any{"approved": true}, slackOwner)
			}()
			for f.broker.count() == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			wantAll(t, f.lastUpdate().text(), "It is running.")
			before := len(f.slack.all("chat.update"))
			f.round()
			if n := len(f.slack.all("chat.update")); n != before {
				t.Errorf("redrawn %d times while it runs", n-before)
			}
			close(f.broker.hold)
			<-done
			up := f.lastUpdate()
			wantAll(t, up.text(), tc.says)
			if ids, _ := up.buttons(); strings.Join(ids, ",") != "open" {
				t.Errorf("buttons %v", ids)
			}
			before = len(f.slack.all("chat.update"))
			f.round()
			if n := len(f.slack.all("chat.update")); n != before {
				t.Errorf("a settled message is redrawn")
			}
		})
	}
}

// ── Slack in trouble ──

func TestSlackDown_StagingAndDecidingGoOn(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	entered := make(chan struct{}, 8)
	f.slack.setReply(func(string, http.ResponseWriter) bool { entered <- struct{}{}; <-hold; return false })
	start := time.Now()
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("staging took %s while Slack hung", d)
	}
	sending := make(chan struct{})
	go func() { f.round(); close(sending) }()
	<-entered
	if rec := do(t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID, map[string]any{"approved": true}, slackOwner); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	if f.broker.count() != 1 {
		t.Fatalf("%d calls", f.broker.count())
	}
	f.slack.setReply(nil)
	release()
	<-sending
	wantAll(t, f.lastUpdate().text(), "It ran.")
}

func TestSlackErrors_RetryLimitAndShorten(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	raw := rawChatDB(t, f.db)
	row := func() (state string, attempts int, next int64) {
		if err := raw.QueryRow(`SELECT state, attempts, next_attempt_at FROM chat.approval_messages`).Scan(&state, &attempts, &next); err != nil {
			t.Fatal(err)
		}
		return
	}
	now := time.Now().Unix()
	f.slack.setReply(func(_ string, w http.ResponseWriter) bool { w.WriteHeader(http.StatusBadGateway); return true })
	f.stage("mcp_mail_send_email", slackEmailArgs)
	f.round()
	if state, attempts, next := row(); state != "queued" || attempts != 1 || next < now+5 {
		t.Fatalf("after a 502: %s %d %d", state, attempts, next-now)
	}
	// Slack refuses the blocks: the person still gets a message with a link.
	f.sql(`UPDATE chat.approval_messages SET next_attempt_at = 0`)
	first := true
	f.slack.setReply(func(_ string, w http.ResponseWriter) bool {
		if !first {
			return false
		}
		first = false
		_, _ = io.WriteString(w, `{"ok":false,"error":"msg_blocks_too_long"}`)
		return true
	})
	f.round()
	m := f.sentOne()
	if ids, _ := m.buttons(); strings.Join(ids, ",") != "reject,open" || strings.Contains(m.text(), "alice") {
		t.Fatalf("buttons %v: %s", ids, m.text())
	}
}

// Slack took the message but the answer was lost, so it is sent twice: a
// press on either works, and both end up settled.
func TestSlackLostAnswer_BothCopiesWork(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	var lost string
	f.slack.setReply(func(_ string, w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	})
	f.round()
	f.slack.setReply(nil)
	raw := rawChatDB(t, f.db)
	if err := raw.QueryRow(`UPDATE chat.approval_messages SET next_attempt_at = 0 RETURNING id`).Scan(&lost); err != nil {
		t.Fatal(err)
	}
	m := f.sentOne()
	// The press lands on the copy fleet has no record of.
	f.press(slackPress{action: "approve", at: m, ts: "0.9"})
	if f.approval(a.ID).Status != "approved" || f.broker.count() != 1 {
		t.Fatalf("%d calls", f.broker.count())
	}
	f.round()
	seen := map[string]bool{}
	for _, up := range f.slack.all("chat.update") {
		if strings.Contains(up.text(), "It ran.") {
			seen[fmt.Sprint(up.Body["ts"])] = true
		}
	}
	if !seen["0.9"] || !seen["1.0"] {
		t.Fatalf("updated %v, want both copies", seen)
	}
}

// A card fleet stopped before announcing is picked up by the sender.
func TestSlackCatchUp(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	if _, err := f.st.CreateApproval(context.Background(), f.convID, slackOwner, "bash", "c", `{"command":"ls"}`, 0, store.ApprovalSeat{}); err != nil {
		t.Fatal(err)
	}
	f.round()
	if n := len(f.slack.all("chat.postMessage")); n != 0 {
		t.Fatalf("%d messages about a card still being staged", n)
	}
	if _, err := rawChatDB(t, f.db).Exec(`UPDATE chat.messenger_links SET created_at = created_at - 60`); err != nil {
		t.Fatal(err)
	}
	if _, err := rawChatDB(t, f.db).Exec(`UPDATE chat.approvals SET created_at = created_at - 30`); err != nil {
		t.Fatal(err)
	}
	f.sentOne()
}

// Nothing of the message, the people or the credentials is logged.
func TestSlackLogsCarryNoContent(t *testing.T) {
	logs := captureLogs(t)
	f := newSlackFixture(t)
	f.link(slackOwner, "U00OWNER")
	f.slack.setReply(func(_ string, w http.ResponseWriter) bool { w.WriteHeader(500); return true })
	f.stage("mcp_mail_send_email", slackEmailArgs)
	f.round()
	f.slack.setReply(nil)
	f.sql(`UPDATE chat.approval_messages SET next_attempt_at = 0`)
	m := f.sentOne()
	f.press(slackPress{action: "approve", at: m})
	f.lastUpdate()
	logs.mu.Lock()
	out := logs.buf.String()
	logs.mu.Unlock()
	if !strings.Contains(out, "approval answered from a chat app") {
		t.Fatalf("no audit line in %q", out)
	}
	for _, word := range []string{"placeholder-bot-token", slackAppTestSecret, "alice@client.example", "Q4 numbers", "numbers are ready", "report.pdf", "Budget chat"} {
		if strings.Contains(out, word) {
			t.Errorf("the log carries %q", word)
		}
	}
}
