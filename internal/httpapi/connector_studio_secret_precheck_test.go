package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The password the tests submit. It must never appear in a refusal.
const precheckPassword = "pw-precheck-1928-value"

// secretPrecheck is a turn stager over a conversation whose history and
// credential vault the test fills as the chat would: a form submission is
// vaulted (vaultUISubmissionSecretsWithHistoryAndOwner) and then lands in the
// history, and a chat message lands in the history.
type secretPrecheck struct {
	a      *approvalStager
	st     *precheckStore
	s      *Server
	chat   *fakeChatStore
	convID string
}

func newSecretPrecheck(t *testing.T) *secretPrecheck {
	t.Helper()
	chat := newFakeChatStore()
	conv, err := chat.CreateConversation(context.Background(), precheckUser, "Build Connector", "default", "", false)
	if err != nil {
		t.Fatal(err)
	}
	st := &precheckStore{stageStore: stageStore{chatStore: chat}}
	s := &Server{store: st, remoteMCP: remotemcp.NewService(newMemRemoteMCPStore(), remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})}
	a := &approvalStager{
		ctx: context.Background(), store: st, conversationID: conv.ID, userEmail: precheckUser, sink: &eventSink{},
		connectorStudioRefusal: func(c context.Context, p tools.ConnectorStudioParams, kept map[string]bool) error {
			return s.connectorStudioCertainRefusal(c, precheckUser, conv.ID, p, kept)
		},
		playwrightBrowserRefusal: func(c context.Context, p tools.PlaywrightBrowserParams) error {
			return s.playwrightBrowserCertainRefusal(c, precheckUser, conv.ID, p)
		},
	}
	return &secretPrecheck{a: a, st: st, s: s, chat: chat, convID: conv.ID}
}

// submit is the user submitting a show_ui form with these values (a JSON
// object); a "password" field is vaulted.
func (h *secretPrecheck) submit(t *testing.T, values string) {
	t.Helper()
	msg := h.s.vaultUISubmissionSecretsWithHistoryAndOwner(precheckUser, precheckUser, h.convID, tools.UISubmissionPrefix+" card=call_form action=submit "+values, nil)
	if strings.Contains(msg, precheckPassword) {
		t.Fatalf("the submission was not vaulted: %s", msg)
	}
	h.say(t, msg)
}

// say is a user chat message.
func (h *secretPrecheck) say(t *testing.T, text string) {
	t.Helper()
	raw, err := json.Marshal(agent.TextContent{Text: text, SenderEmail: precheckUser})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.chat.AppendHistory(context.Background(), h.convID, []agent.HistoryEntry{{Role: "user", Type: "text", Content: raw}}); err != nil {
		t.Fatal(err)
	}
}

// saveAndTest is the create_custom_connector call from the #1928 rerun: a
// playwright connector for the site, its login tool, and a test_call.
const saveAndTestCall = `{"action":"create_custom_connector","name":"herokuapp","url":"https://the-internet.herokuapp.com",` +
	`"transport":"playwright","username_ref":"tomsmith","password_ref":"$secret:password","share_scope":"personal",` +
	`"custom_tools":[{"name":"read_secure_area","description":"Log in and read the secure area.","steps":[` +
	`{"action":"goto","value":"https://the-internet.herokuapp.com/login"},{"action":"fill","selector":"#username","value":"{{USERNAME}}"},` +
	`{"action":"fill","selector":"#password","value":"{{PASSWORD}}"},{"action":"click","selector":"button[type=submit]"},` +
	`{"action":"extract","selector":"#flash","mode":"text"}]}],` +
	`"test_call":{"tool_name":"read_secure_area","tool_args":{}}}`

func (h *secretPrecheck) wantRefused(t *testing.T, tool, raw string, wants ...string) string {
	t.Helper()
	id, err := h.a.Stage(tool, "call-1", raw)
	var refused *agentcore.StageRefusedError
	if !errors.As(err, &refused) || id != "" {
		t.Fatalf("Stage = %q, %v; want a StageRefusedError", id, err)
	}
	if h.st.created != nil {
		t.Fatalf("a card was staged for a call whose credential cannot be used: %+v", h.st.created)
	}
	for _, want := range append(wants, "Nothing was staged for approval and nothing ran") {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), precheckPassword) {
		t.Fatalf("the refusal carries the secret: %q", err)
	}
	return err.Error()
}

func (h *secretPrecheck) wantStaged(t *testing.T, tool, raw string) {
	t.Helper()
	if id, err := h.a.Stage(tool, "call-1", raw); err != nil || id != "ap-new" || h.st.created == nil {
		t.Fatalf("Stage = %q, %v; want the card staged as before", id, err)
	}
}

// The #1928 rerun: the credentials form had no URL field, and the user named
// the site only before it. The save card was approved and then failed,
// because the password was not confirmed for the site. Now the save is
// refused when it is staged, with the words that tell the model what to ask
// for, and no card is shown.
func TestStageRefusesASaveWhosePasswordIsNotConfirmedForTheSite(t *testing.T) {
	t.Parallel()
	h := newSecretPrecheck(t)
	h.say(t, "Build a connector for https://the-internet.herokuapp.com/login")
	h.submit(t, `{"username":"tomsmith","password":"`+precheckPassword+`","share_scope":"personal"}`)

	h.wantRefused(t, tools.ConnectorStudioToolName, saveAndTestCall,
		`the vaulted secret from the "password" field is not authorized for host "https://the-internet.herokuapp.com"`,
		"a URL field (for example portal_url, format url) prefilled with https://the-internet.herokuapp.com",
		"ask the user to send that full https:// URL in a chat message",
	)
	// Checking recorded nothing: the site is still not confirmed, and the
	// run refuses the same call with the same words.
	if ok, bound := h.s.uiSecrets.isFieldOriginAllowed(precheckUser, h.convID, "password", "https://the-internet.herokuapp.com"); ok || bound {
		t.Fatalf("the stage check changed the vault: allowed=%v bound=%v", ok, bound)
	}
	var p tools.ConnectorStudioParams
	if err := json.Unmarshal([]byte(saveAndTestCall), &p); err != nil {
		t.Fatal(err)
	}
	stageErr := h.s.playwrightCredentialRefusal(context.Background(), precheckUser, h.convID, p.URL, p)
	if _, runErr := h.s.resolvePlaywrightCredentials(context.Background(), precheckUser, h.convID, p.URL, p); runErr == nil || stageErr == nil || runErr.Error() != stageErr.Error() {
		t.Fatalf("run refusal %v, stage refusal %v; want the same refusal", runErr, stageErr)
	}
}

// A form that carried a URL field for the site confirms it: the save is
// staged exactly as before.
func TestStageStagesASaveWhosePasswordCameWithAURLField(t *testing.T) {
	t.Parallel()
	h := newSecretPrecheck(t)
	h.submit(t, `{"portal_url":"https://the-internet.herokuapp.com/login","username":"tomsmith","password":"`+precheckPassword+`"}`)
	h.wantStaged(t, tools.ConnectorStudioToolName, saveAndTestCall)
}

// So does the user naming the URL in a chat message after the submission.
// Staging only reads that message; the run records it when it resolves the
// password, as before.
func TestStageStagesASaveAfterTheUserNamesTheURLInChat(t *testing.T) {
	t.Parallel()
	h := newSecretPrecheck(t)
	h.submit(t, `{"username":"tomsmith","password":"`+precheckPassword+`"}`)
	h.say(t, "It is https://the-internet.herokuapp.com/login")
	h.wantStaged(t, tools.ConnectorStudioToolName, saveAndTestCall)
	if ok, bound := h.s.uiSecrets.isFieldOriginAllowed(precheckUser, h.convID, "password", "https://the-internet.herokuapp.com"); ok || bound {
		t.Fatalf("staging recorded the chat URL: allowed=%v bound=%v", ok, bound)
	}
	got, err := h.s.resolveSecretForURL(context.Background(), precheckUser, h.convID, "$secret:password", "https://the-internet.herokuapp.com/login")
	if err != nil || got != precheckPassword {
		t.Fatalf("the run did not resolve the password: %v", err)
	}
}

// A field the form bound to another site can be confirmed for this one only
// by a new form, and the refusal says so: a chat message does not count for
// it, at staging or on execution.
func TestStageRefusesAPasswordConfirmedForAnotherSite(t *testing.T) {
	t.Parallel()
	h := newSecretPrecheck(t)
	h.submit(t, `{"portal_url":"https://other.example.com","username":"tomsmith","password":"`+precheckPassword+`"}`)
	h.say(t, "Use it on https://the-internet.herokuapp.com/login")
	msg := h.wantRefused(t, tools.ConnectorStudioToolName, saveAndTestCall,
		`the vaulted secret from the "password" field is not authorized for host "https://the-internet.herokuapp.com": the user confirmed it for another site`,
		"Show a new show_ui form with the credential field and a URL field",
	)
	if strings.Contains(msg, "chat message") {
		t.Fatalf("the refusal offers a chat message, which cannot confirm this field: %q", msg)
	}
}

// A reference to a field the vault does not hold (never submitted, or
// expired) cannot run either: refused with the handler's words.
func TestStageRefusesASecretThatWasNeverSubmitted(t *testing.T) {
	t.Parallel()
	h := newSecretPrecheck(t)
	h.wantRefused(t, tools.ConnectorStudioToolName, saveAndTestCall,
		`no vaulted secret from the "password" field: it was never submitted or has expired`)
}

// Every connector_studio action that sends a vaulted secret somewhere gets
// the same check against the place it sends it; connect_mcp also accepts the
// operator catalog's URL for the connector, as its handler does.
func TestStageChecksTheSecretOfEveryConnectorStudioAction(t *testing.T) {
	t.Parallel()
	const notAuthorized = `the vaulted secret from the "password" field is not authorized for host "https://the-internet.herokuapp.com"`
	for _, tc := range []struct{ raw, want string }{
		{`{"action":"probe_http","url":"https://the-internet.herokuapp.com/api","secret_ref":"$secret:password"}`, notAuthorized},
		{`{"action":"connect_mcp","name":"acme","url":"https://the-internet.herokuapp.com/mcp","secret_ref":"$secret:password"}`, notAuthorized},
		{`{"action":"probe_browser","url":"https://the-internet.herokuapp.com/login","password_ref":"$secret:password","steps":[{"action":"fill","selector":"#password","value":"{{PASSWORD}}"}]}`, notAuthorized},
		{`{"action":"start_copilot_session","url":"https://the-internet.herokuapp.com/login","password_ref":"$secret:password"}`, notAuthorized},
		// A goto step elsewhere is checked as well, as the handler checks it.
		{`{"action":"probe_browser","url":"https://portal.acme.example","password_ref":"$secret:password","steps":[{"action":"goto","value":"https://the-internet.herokuapp.com/login"},{"action":"click","selector":"#go"}]}`, notAuthorized},
	} {
		h := newSecretPrecheck(t)
		h.submit(t, `{"portal_url":"https://portal.acme.example","password":"`+precheckPassword+`"}`)
		h.wantRefused(t, tools.ConnectorStudioToolName, tc.raw, tc.want)
	}

	// The catalog's URL for the connector it names.
	h := newSecretPrecheck(t)
	h.s.clientConfig = &clientconfig.Bundle{RemoteMCPCatalog: []clientconfig.RemoteMCPCatalogEntry{{Name: "acme", URL: "https://the-internet.herokuapp.com/mcp"}}}
	h.submit(t, `{"password":"`+precheckPassword+`"}`)
	h.wantStaged(t, tools.ConnectorStudioToolName, `{"action":"connect_mcp","name":"acme","url":"https://the-internet.herokuapp.com/mcp","secret_ref":"$secret:password"}`)

	// A live session that is gone is left to the handler.
	h = newSecretPrecheck(t)
	h.wantStaged(t, tools.ConnectorStudioToolName, `{"action":"probe_browser","session_id":"sess-gone","password_ref":"$secret:password","steps":[{"action":"click","selector":"#go"}]}`)
}

// playwright_browser resolves its credentials with the same rule, so a run
// that types an unconfirmed password is refused before its card too.
func TestStageRefusesAPlaywrightBrowserRunWithAnUnconfirmedPassword(t *testing.T) {
	t.Parallel()
	const run = `{"url":"https://the-internet.herokuapp.com/login","password_ref":"$secret:password","steps":[{"action":"fill","selector":"#password","value":"{{PASSWORD}}"},{"action":"click","selector":"button"}]}`

	h := newSecretPrecheck(t)
	h.submit(t, `{"password":"`+precheckPassword+`"}`)
	h.wantRefused(t, tools.PlaywrightBrowserToolName, run, `the vaulted secret from the "password" field is not authorized for host "https://the-internet.herokuapp.com"`)

	h = newSecretPrecheck(t)
	h.submit(t, `{"site_url":"https://the-internet.herokuapp.com","password":"`+precheckPassword+`"}`)
	h.wantStaged(t, tools.PlaywrightBrowserToolName, run)

	// Steps in a session that is gone are left to the executor.
	h = newSecretPrecheck(t)
	h.wantStaged(t, tools.PlaywrightBrowserToolName, `{"action":"steps","session_id":"sess-gone","password_ref":"$secret:password","steps":[{"action":"click","selector":"button"}]}`)
}

// The stage check and the run cannot disagree: for each vault state and
// target, secretUseRefusal refuses exactly when resolveSecretForURL does,
// with the same words, and checking first changes neither answer.
func TestSecretUseRefusalMatchesTheRun(t *testing.T) {
	t.Parallel()
	type step struct{ submit, say string }
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"form without a url", []step{{submit: `{"password":"` + precheckPassword + `"}`}}},
		{"form with a url field", []step{{submit: `{"portal_url":"https://a.example.com/login","password":"` + precheckPassword + `"}`}}},
		{"form with a url value", []step{{submit: `{"notes":"https://b.example.com","password":"` + precheckPassword + `"}`}}},
		{"chat after the form", []step{{submit: `{"password":"` + precheckPassword + `"}`}, {say: "use https://a.example.com and https://b.example.com"}}},
		{"chat before the form", []step{{say: "https://a.example.com"}, {submit: `{"password":"` + precheckPassword + `"}`}}},
		{"chat after a bound form", []step{{submit: `{"portal_url":"https://b.example.com","password":"` + precheckPassword + `"}`}, {say: "https://a.example.com"}}},
		{"nothing submitted", nil},
	} {
		for _, target := range []string{"https://a.example.com/x", "https://b.example.com/x", "http://a.example.com/x", ""} {
			for _, ref := range []string{"$secret:password", "password", "$secret:", "plain-value"} {
				h := newSecretPrecheck(t)
				for _, st := range tc.steps {
					if st.submit != "" {
						h.submit(t, st.submit)
					} else {
						h.say(t, st.say)
					}
				}
				ctx := context.Background()
				stageErr := h.s.secretUseRefusal(ctx, precheckUser, h.convID, "", ref, target, nil)
				_, runErr := h.s.resolveSecretForURL(ctx, precheckUser, h.convID, ref, target)
				if (stageErr == nil) != (runErr == nil) || (stageErr != nil && stageErr.Error() != runErr.Error()) {
					t.Errorf("%s, %s at %q: stage %v, run %v", tc.name, ref, target, stageErr, runErr)
				}
				// After the run recorded what it read, the stage check still agrees.
				if again := h.s.secretUseRefusal(ctx, precheckUser, h.convID, "", ref, target, nil); (again == nil) != (runErr == nil) {
					t.Errorf("%s, %s at %q: stage after the run %v, run %v", tc.name, ref, target, again, runErr)
				}
			}
		}
	}
}

// On a live session the credential goes to the origin the session started
// on, whatever url the call names (TestLiveSessionCredentialsResolveForTheSessionOrigin),
// and staging checks that same origin: steps on a session started on the
// confirmed site are staged even when the url names another site, and steps
// on a session started elsewhere are refused even when the url names the
// confirmed one. Runs against the stub worker, so it runs in CI.
//
// Not parallel: stubSessionWorker sets PATH.
func TestStageChecksALiveSessionsCredentialAtItsStartOrigin(t *testing.T) {
	const user = precheckUser
	stubSessionWorker(t)
	s, conv := newLiveSessionTestServer(t, user, precheckPassword, "https://a.example.com", false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h := s.newConnectorStudioHandler(conv, user)
	onA := startTestCopilotSession(ctx, t, h, user, "https://a.example.com/form", false)
	onB := startTestCopilotSession(ctx, t, h, user, "https://b.example.com/form", false)
	fill := []playwrightrunner.Step{{Action: "fill", Selector: "#pw", Value: "{{PASSWORD}}"}}

	for _, tc := range []struct {
		name, sessionID, url string
		refused              bool
	}{
		{"session on the confirmed site, url elsewhere", onA, "https://b.example.com/login", false},
		{"session elsewhere, url on the confirmed site", onB, "https://a.example.com/login", true},
	} {
		csErr := s.connectorStudioCertainRefusal(ctx, user, conv.ID, tools.ConnectorStudioParams{
			Action: tools.ConnectorStudioActionProbeBrowser, SessionID: tc.sessionID, URL: tc.url, PasswordRef: "$secret:password", Steps: fill,
		}, nil)
		pwErr := s.playwrightBrowserCertainRefusal(ctx, user, conv.ID, tools.PlaywrightBrowserParams{
			Action: "steps", SessionID: tc.sessionID, URL: tc.url, PasswordRef: "$secret:password", Steps: fill,
		})
		for tool, err := range map[string]error{"probe_browser": csErr, "playwright_browser": pwErr} {
			if !tc.refused {
				if err != nil {
					t.Errorf("%s, %s: refused %v, want it staged", tc.name, tool, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), `not authorized for host "https://b.example.com"`) {
				t.Errorf("%s, %s: err = %v, want the secret refused for the session's site", tc.name, tool, err)
			}
		}
	}
}

// One call can send a credential to several URLs (its url and each goto
// step's), and the run records a chat-confirmed URL on the first check, which
// the later checks then read. The stage check, which records nothing, gives
// the same answer for the whole call.
func TestPlaywrightCredentialRefusalMatchesTheRun(t *testing.T) {
	t.Parallel()
	steps := func(urls ...string) []tools.ConnectorStudioToolSpec {
		st := make([]playwrightrunner.Step, 0, len(urls))
		for _, u := range urls {
			st = append(st, playwrightrunner.Step{Action: "goto", Value: u})
		}
		return []tools.ConnectorStudioToolSpec{{Name: "read", Steps: st}}
	}
	for _, setup := range []struct{ name, submit, say string }{
		{"chat after the form", `{"password":"` + precheckPassword + `"}`, "it is https://a.example.com"},
		{"url field", `{"portal_url":"https://a.example.com","password":"` + precheckPassword + `"}`, ""},
		{"no url anywhere", `{"password":"` + precheckPassword + `"}`, ""},
	} {
		for _, p := range []tools.ConnectorStudioParams{
			{URL: "https://a.example.com", PasswordRef: "$secret:password", CustomTools: steps("https://a.example.com/login")},
			{URL: "https://a.example.com", PasswordRef: "$secret:password", CustomTools: steps("https://b.example.com/login")},
			{URL: "https://a.example.com", UsernameRef: "$secret:password", PasswordRef: "$secret:password", SecretRef: "plain", CustomTools: steps("https://a.example.com/x", "https://a.example.com/y")},
			{URL: "", PasswordRef: "$secret:password"},
		} {
			h := newSecretPrecheck(t)
			h.submit(t, setup.submit)
			if setup.say != "" {
				h.say(t, setup.say)
			}
			ctx := context.Background()
			stageErr := h.s.playwrightCredentialRefusal(ctx, precheckUser, h.convID, p.URL, p)
			_, runErr := h.s.resolvePlaywrightCredentials(ctx, precheckUser, h.convID, p.URL, p)
			if (stageErr == nil) != (runErr == nil) || (stageErr != nil && stageErr.Error() != runErr.Error()) {
				t.Errorf("%s, %+v: stage %v, run %v", setup.name, p, stageErr, runErr)
			}
		}
	}
}
