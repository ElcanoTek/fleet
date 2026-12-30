package httpapi

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/teamsapp"
)

// Teams on the same machinery as Slack (approval_messenger_test.go holds what
// is true of every app): the real adapter, routes, store and decideApproval,
// with a stand-in for Microsoft's services.

const (
	teamsTestApp    = "11111111-2222-3333-4444-555555555555"
	teamsTestTenant = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	teamsOwnerID    = "99999999-8888-7777-6666-555555555555"
	teamsOtherID    = "99999999-8888-7777-6666-000000000000"
	teamsTestSecret = "placeholder-client-secret"
	teamsTestToken  = "placeholder-teams-token"
)

var teamsTestKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
})

type teamsCall struct {
	method, path, body string
}

// buttons are the verbs on the card, and the data they carry.
func (c teamsCall) buttons() (verbs []string, data any) {
	var out struct {
		Attachments []struct {
			Content struct {
				Body []struct {
					Actions []struct {
						Type, Verb string
						Data       any
					}
				}
			}
		}
	}
	_ = json.Unmarshal([]byte(c.body), &out)
	for _, a := range out.Attachments {
		for _, e := range a.Content.Body {
			for _, b := range e.Actions {
				if b.Verb == "" {
					verbs = append(verbs, "open")
					continue
				}
				verbs, data = append(verbs, strings.TrimPrefix(b.Verb, "fleet_")), b.Data
			}
		}
	}
	return verbs, data
}

type fakeTeams struct {
	*httptest.Server
	mu    sync.Mutex
	calls []teamsCall
}

func (f *fakeTeams) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b64 := base64.RawURLEncoding.EncodeToString
	switch {
	case strings.HasPrefix(r.URL.Path, "/login/"):
		_, _ = io.WriteString(w, `{"expires_in":3600,"access_token":"`+teamsTestToken+`"}`)
	case r.URL.Path == "/botframework/openidconfiguration":
		_, _ = fmt.Fprintf(w, `{"issuer":"https://api.botframework.com","jwks_uri":"%s/botframework/keys","id_token_signing_alg_values_supported":["RS256"]}`, f.URL)
	case r.URL.Path == "/botframework/keys":
		_, _ = fmt.Fprintf(w, `{"keys":[{"kty":"RSA","kid":"k","n":"%s","e":"AQAB","endorsements":["msteams"]}]}`, b64(teamsTestKey().N.Bytes()))
	default:
		f.mu.Lock()
		defer f.mu.Unlock()
		// Read as a person does: without the marks that let a long word wrap.
		f.calls = append(f.calls, teamsCall{r.Method, r.URL.Path, strings.ReplaceAll(string(raw), "\u200b", "")})
		_, _ = fmt.Fprintf(w, `{"id":"%d"}`, len(f.calls))
	}
}

func (f *fakeTeams) all(method string) (out []teamsCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.method == method && strings.Contains(c.body, `"attachments"`) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTeams) lastText() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1].body
}

type teamsFixture struct {
	*slackFixture
	teams *fakeTeams
}

// newTeamsFixture has both apps connected, Slack first.
func newTeamsFixture(t *testing.T) *teamsFixture {
	t.Helper()
	f := &teamsFixture{slackFixture: newSlackFixture(t), teams: &fakeTeams{}}
	f.teams.Server = httptest.NewServer(f.teams)
	t.Cleanup(f.teams.Close)
	app, err := teamsapp.New(teamsapp.Config{AppID: teamsTestApp, TenantID: teamsTestTenant, ClientSecret: teamsTestSecret, APIURL: f.teams.URL})
	if err != nil {
		t.Fatal(err)
	}
	WithApprovalMessenger(app)(f.s)
	f.h = f.s.Routes()
	return f
}

func (f *teamsFixture) round() {
	for _, m := range f.s.messengers {
		m.round(context.Background())
	}
}

func (f *teamsFixture) deliver(member string, activity map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	enc := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	service := f.teams.URL + "/service/"
	token := enc(map[string]any{"alg": "RS256", "kid": "k"}) + "." +
		enc(map[string]any{"iss": "https://api.botframework.com", "aud": teamsTestApp, "exp": time.Now().Unix() + 600, "serviceurl": service})
	sum := sha256.Sum256([]byte(token))
	sig, err := rsa.SignPKCS1v15(rand.Reader, teamsTestKey(), crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	whole := map[string]any{
		"channelId": "msteams", "serviceUrl": service, "from": map[string]any{"name": "Avery", "aadObjectId": member},
		"conversation": map[string]any{"conversationType": "personal", "tenantId": teamsTestTenant, "id": "a:" + member},
	}
	for k, v := range activity {
		whole[k] = v
	}
	raw, _ := json.Marshal(whole)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/teams/messages", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+token+"."+base64.RawURLEncoding.EncodeToString(sig))
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	f.s.background.wg.Wait()
	return rec
}

func (f *teamsFixture) say(member, text string) string {
	f.t.Helper()
	if rec := f.deliver(member, map[string]any{"type": "message", "text": text}); rec.Code != 200 {
		f.t.Fatalf("%q: %d %s", text, rec.Code, rec.Body)
	}
	return f.teams.lastText()
}

func (f *teamsFixture) teamsCode(account string) string {
	f.t.Helper()
	rec := do(f.t, f.h, http.MethodPost, "/approval-messengers/teams/code", map[string]any{"language": "en"}, account)
	var out struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !strings.HasPrefix(out.Command, "link ") {
		f.t.Fatalf("code: %d %s", rec.Code, rec.Body)
	}
	return out.Command
}

func (f *teamsFixture) linkTeams(account, member string) {
	f.t.Helper()
	if got := f.say(member, f.teamsCode(account)); !strings.Contains(got, "Linked.") {
		f.t.Fatalf("link: %s", got)
	}
}

// pressCard presses Approve.
func (f *teamsFixture) pressCard(member, id string, card teamsCall) *httptest.ResponseRecorder {
	f.t.Helper()
	_, data := card.buttons()
	return f.deliver(member, map[string]any{"type": "invoke", "name": "adaptiveCard/action", "replyToId": id,
		"value": map[string]any{"trigger": "manual", "action": map[string]any{"type": "Action.Execute", "verb": "fleet_approve", "data": data}}})
}

// sentCard is the one card sent so far, and its id.
func (f *teamsFixture) sentCard() (teamsCall, string) {
	f.t.Helper()
	f.round()
	f.teams.mu.Lock()
	defer f.teams.mu.Unlock()
	var found teamsCall
	id := ""
	for i, c := range f.teams.calls {
		if c.method == http.MethodPost && strings.Contains(c.body, `"attachments"`) {
			if id != "" {
				f.t.Fatal("more than one card")
			}
			found, id = c, fmt.Sprint(i+1)
		}
	}
	if id == "" {
		f.t.Fatal("no card")
	}
	return found, id
}

func (f *teamsFixture) lastCard() teamsCall {
	f.t.Helper()
	f.round()
	all := f.teams.all(http.MethodPut)
	if len(all) == 0 {
		f.t.Fatal("the card was not updated")
	}
	return all[len(all)-1]
}

// A request to the Teams address is answered like one to any address fleet does
// not have.
func TestTeamsApprovals_AbsentWithoutABot(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t) // Slack only
	answer := func(path string) string {
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}")))
		return fmt.Sprint(rec.Code, rec.Body)
	}
	if got, none := answer("/webhooks/teams/messages"), answer("/webhooks/nothing/messages"); got != none || !strings.HasPrefix(got, "4") {
		t.Errorf("%s, want %s", got, none)
	}
	rec := do(t, f.h, http.MethodGet, "/approval-messengers", nil, slackOwner)
	if strings.Contains(rec.Body.String(), "teams") {
		t.Errorf("%s", rec.Body)
	}
}

// A code links the Teams account that sent it, once, and only the one it was
// made for: a Slack code is no Teams code.
func TestTeamsLink_NeedsBothSidesAndWorksOnce(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	code := f.teamsCode(slackOwner)
	if got := f.say(teamsOwnerID, f.code("other@x")); !strings.Contains(got, "not valid") {
		t.Errorf("a code for Slack: %s", got)
	}
	if got := f.say(teamsOwnerID, code); !strings.Contains(got, "Linked.") {
		t.Fatalf("%s", got)
	}
	if got := f.say(teamsOtherID, code); !strings.Contains(got, "not valid") {
		t.Errorf("second use: %s", got)
	}
	rec := do(t, f.h, http.MethodGet, "/approval-messengers", nil, slackOwner)
	wantAll(t, rec.Body.String(), `"name":"teams"`, `"label":"Microsoft Teams"`, `"member_name":"Avery"`)
	if got := f.say(teamsOwnerID, "unlink"); !strings.Contains(got, "Unlinked.") {
		t.Errorf("%s", got)
	}
}

func TestTeamsClick_ApprovesOnceAndOnlyForItsPerson(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	f.linkTeams(slackOwner, teamsOwnerID)
	f.linkTeams("other@x", teamsOtherID)
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	card, id := f.sentCard()
	if card.path != "/service/v3/conversations/a:"+teamsOwnerID+"/activities" {
		t.Fatalf("sent to %s", card.path)
	}
	wantAll(t, card.body, "alice@client.example", "bob@client.example", "Q4 numbers", "Hello Alice,", "the numbers are ready.", "desk@x", `"lang":"en"`)
	if verbs, _ := card.buttons(); fmt.Sprint(verbs) != "[approve reject open]" {
		t.Fatalf("buttons %v", verbs)
	}
	// Another linked person, with the very same button data.
	f.pressCard(teamsOtherID, id, card)
	if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
		t.Fatalf("another person decided: %s", got.Status)
	}
	for range 2 {
		if rec := f.pressCard(teamsOwnerID, id, card); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"statusCode":200`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if got := f.approval(a.ID); got.Status != "approved" || f.broker.count() != 1 {
		t.Fatalf("%s, ran %d times", got.Status, f.broker.count())
	}
	last := f.lastCard()
	wantAll(t, last.body, "Approved in Microsoft Teams. It ran.")
	if verbs, _ := last.buttons(); fmt.Sprint(verbs) != "[open]" {
		t.Errorf("buttons %v", verbs)
	}
}

// Somebody who linked both apps gets both messages, and the first answer
// settles both.
func TestTeamsAndSlack_TheFirstAnswerSettlesBoth(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	f.link(slackOwner, "U00OWNER")
	f.linkTeams(slackOwner, teamsOwnerID)
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	card, id := f.sentCard()
	sent := f.slack.all("chat.postMessage")
	if len(sent) != 1 {
		t.Fatalf("%d messages in Slack", len(sent))
	}
	f.press(slackPress{action: "reject", at: sent[0]})
	if got := f.approval(a.ID); got.Status != "rejected" {
		t.Fatal(got.Status)
	}
	last := f.lastCard()
	wantAll(t, last.body, "Rejected in Slack.")
	if verbs, _ := last.buttons(); fmt.Sprint(verbs) != "[open]" {
		t.Errorf("Teams keeps %v", verbs)
	}
	f.pressCard(teamsOwnerID, id, card)
	if got := f.approval(a.ID); got.Status != "rejected" || f.broker.count() != 0 {
		t.Fatalf("a later press in Teams: %s, ran %d", got.Status, f.broker.count())
	}
}

// Both messages of one card, pressed at the same moment.
func TestTeamsAndSlack_AtTheSameTimeRunOnce(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	f.link(slackOwner, "U00OWNER")
	f.linkTeams(slackOwner, teamsOwnerID)
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	card, id := f.sentCard()
	dm := f.slack.all("chat.postMessage")[0]
	var wg sync.WaitGroup
	wg.Go(func() { f.pressCard(teamsOwnerID, id, card) })
	wg.Go(func() { f.press(slackPress{action: "approve", at: dm}) })
	wg.Wait()
	f.s.background.wg.Wait()
	if got := f.approval(a.ID); got.Status != "approved" || f.broker.count() != 1 {
		t.Fatalf("%s, ran %d times", got.Status, f.broker.count())
	}
}

// A locked-down chat sends a link and none of its content, to Teams too; and a
// card already there loses its content when the link ends.
func TestTeamsMessage_LockdownAndUnlink(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	f.linkTeams(slackOwner, teamsOwnerID)
	conv, err := f.st.CreateConversation(context.Background(), slackOwner, "Budget chat", "victoria", "m1", true)
	if err != nil {
		t.Fatal(err)
	}
	f.convID = conv.ID
	f.stage("mcp_mail_send_email", slackEmailArgs)
	card, _ := f.sentCard()
	verbs, _ := card.buttons()
	if fmt.Sprint(verbs) != "[open]" || strings.Contains(card.body, "alice") || strings.Contains(card.body, "Budget chat") {
		t.Fatalf("%v %s", verbs, card.body)
	}

	g := newTeamsFixture(t)
	g.linkTeams(slackOwner, teamsOwnerID)
	g.stage("mcp_mail_send_email", slackEmailArgs)
	g.sentCard()
	g.say(teamsOwnerID, "unlink")
	last := g.lastCard()
	wantAll(t, last.body, "no longer linked")
	if verbs, _ := last.buttons(); len(verbs) != 0 || strings.Contains(last.body, "alice") {
		t.Fatalf("%v %s", verbs, last.body)
	}
}

// The largest email Teams is given stays whole; one line more loses Approve.
func TestTeamsMessage_LongEmail(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	ch := f.s.messengers[1].ch
	if ch.Name() != "teams" {
		t.Fatal(ch.Name())
	}
	fits := func(n int) bool {
		return ch.Fits(messenger.Message{Title: "t", Fields: []messenger.Field{{Label: "Message", Value: strings.Repeat("An ordinary paragraph of an ordinary email, one line of it as people write them.\n", n)}}})
	}
	if !fits(150) || fits(400) {
		t.Errorf("about 12,000 characters should fit (%v) and 32,000 should not (%v)", fits(150), fits(400))
	}
	f.linkTeams(slackOwner, teamsOwnerID)
	long, _ := json.Marshal(map[string]any{"to_email": "alice@client.example", "subject": "s", "content_type": "text/plain", "content": strings.Repeat("a long line of text\n", 4000)})
	f.stage("mcp_mail_send_email", string(long))
	card, _ := f.sentCard()
	verbs, _ := card.buttons()
	if fmt.Sprint(verbs) != "[reject open]" {
		t.Errorf("buttons %v", verbs)
	}
	wantAll(t, card.body, "cannot be shown in full")
}

// An email edited on its card in fleet: the card in Teams shows the email that
// was approved, not the one that was asked for.
func TestTeamsMessage_EditedInFleet(t *testing.T) {
	t.Parallel()
	f := newTeamsFixture(t)
	f.linkTeams(slackOwner, teamsOwnerID)
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	freezeEmailEditable(context.Background(), f.st, a, f.s.agent.MCPCatalog())
	card, _ := f.sentCard()
	wantAll(t, card.body, "alice@client.example", "Q4 numbers")
	rec := do(t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID, map[string]any{"approved": true, "scope": "once",
		"email_edits": map[string]any{"to": "carol@client.example", "cc": "", "subject": "Q4 figures", "body": "Hello Carol,\nthe figures are ready."}}, slackOwner)
	if rec.Code != http.StatusOK || f.broker.count() != 1 {
		t.Fatalf("edit: %d %s (%d sent)", rec.Code, rec.Body, f.broker.count())
	}
	last := f.lastCard()
	wantAll(t, last.body, "Approved in Fleet. It ran.", "This is the approved version.", "carol@client.example", "Q4 figures", "the figures are ready")
	for _, gone := range []string{"alice@", "bob@", "Q4 numbers", "the numbers are ready", "[fleet]"} {
		if strings.Contains(last.body, gone) {
			t.Errorf("%q is still on the card: %s", gone, last.body)
		}
	}
}

// What the card can show whole has Approve: a plain letter in HTML, a file with
// its size. A designed letter, and a word that would run off the card, do not.
func TestTeamsMessage_ApproveOnlyWhenItIsAllThere(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	for name, tc := range map[string]struct {
		args, buttons string
		shows         []string
	}{
		"a plain letter": {`{"to_email":"a@x","subject":"s","content":"<p>Hello <b>Alice</b>,</p><p>see you *soon*</p>","content_type":"text/html"}`,
			"[approve reject open]", []string{"Hello Alice,", "see you *soon*", "Formatting and images are not shown here."}},
		"a designed letter": {`{"to_email":"a@x","subject":"s","content":"<table bgcolor='#ddd'><tr><td>Hello</td></tr></table>","content_type":"text/html"}`,
			"[reject open]", []string{"cannot be shown in full"}},
		"a file": {`{"to_email":"a@x","subject":"s","content":"a","attachments":["report.pdf"]}`,
			"[approve reject open]", []string{"report.pdf (2.0 KB)"}},
		"an endless word": {`{"to_email":"a@x","subject":"` + strings.Repeat("ب", 300) + `","content":"a"}`,
			"[reject open]", []string{"cannot be shown in full"}},
	} {
		f := newTeamsFixture(t)
		f.linkTeams(slackOwner, teamsOwnerID)
		if err := os.MkdirAll(filepath.Join(root, f.convID), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f.convID, "report.pdf"), make([]byte, 2048), 0o600); err != nil {
			t.Fatal(err)
		}
		a := f.stage("mcp_mail_send_email", tc.args)
		card, id := f.sentCard()
		if verbs, _ := card.buttons(); fmt.Sprint(verbs) != tc.buttons {
			t.Errorf("%s: buttons %v, want %s", name, verbs, tc.buttons)
		}
		wantAll(t, card.body, tc.shows...)
		if strings.HasPrefix(tc.buttons, "[approve") {
			continue
		}
		// A hand-made Approve on it does nothing either.
		f.pressCard(teamsOwnerID, id, card)
		if got := f.approval(a.ID); got.Status != "pending" || f.broker.count() != 0 {
			t.Errorf("%s: %s, ran %d", name, got.Status, f.broker.count())
		}
	}
}

// A decided message that does not hold all of the request says so.
func TestTeamsMessage_SaysWhenItIsShortened(t *testing.T) {
	t.Parallel()
	const says = "Not all of it is shown here."
	for name, tc := range map[string]struct {
		content string
		want    bool
	}{"whole": {"Hello", false}, "long": {strings.Repeat("A long line. ", 4000), true}} {
		f := newTeamsFixture(t)
		f.linkTeams(slackOwner, teamsOwnerID)
		a := f.stage("mcp_mail_send_email", `{"to_email":"alice@client.example","subject":"s","content":"`+tc.content+`"}`)
		card, _ := f.sentCard()
		if strings.Contains(card.body, says) {
			t.Errorf("%s: a waiting card says it", name)
		}
		if rec := do(t, f.h, http.MethodPost, "/conversations/"+f.convID+"/approvals/"+a.ID, map[string]any{"approved": true, "scope": "once"}, slackOwner); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		last := f.lastCard()
		wantAll(t, last.body, "Approved in Fleet. It ran.", "alice@client.example")
		if got := strings.Contains(last.body, says); got != tc.want {
			t.Errorf("%s: says it %v, want %v", name, got, tc.want)
		}
	}
}

// Nothing of the message, the person or the credentials is logged.
func TestTeamsLogsCarryNoContent(t *testing.T) {
	logs := captureLogs(t)
	f := newTeamsFixture(t)
	f.linkTeams(slackOwner, teamsOwnerID)
	a := f.stage("mcp_mail_send_email", slackEmailArgs)
	card, id := f.sentCard()
	f.pressCard(teamsOtherID, id, card)
	f.teams.Close() // the update fails
	f.pressCard(teamsOwnerID, id, card)
	f.round()
	if got := f.approval(a.ID); got.Status != "approved" {
		t.Fatal(got.Status)
	}
	logs.mu.Lock()
	out := logs.buf.String()
	logs.mu.Unlock()
	if !strings.Contains(out, "approval answered from a chat app") {
		t.Fatalf("no audit line in %q", out)
	}
	for _, word := range []string{teamsTestToken, teamsTestSecret, teamsOwnerID, teamsOtherID, "Avery", "alice@client.example", "Q4 numbers", "numbers are ready", "Budget chat"} {
		if strings.Contains(out, word) {
			t.Errorf("the log carries %q", word)
		}
	}
}
