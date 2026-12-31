package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/emailgrant"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/principal"
	"github.com/ElcanoTek/fleet/internal/store"
)

// These tests cover emails that go without a card (email_grants.go,
// docs/EMAIL-GRANTS.md): which turns, calls and recipients may, and who may
// allow them.

const (
	grantUser = "alice@example.com"
	grantMate = "bob@example.com"
	grantTool = "mcp_ses_outbound_send_email"
)

func grantCatalog() []mcp.ServerTool {
	return []mcp.ServerTool{
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_email", InputSchema: editSchema}},
		{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "send_template_email"}},
		{ServerName: "other", Tool: mcp.Tool{Name: "send_email"}},
		{ServerName: "mine", Tool: mcp.Tool{Name: "send_email"}},
	}
}

func toArgs(to string) string {
	return fmt.Sprintf(`{"to_email":%q,"subject":"Numbers","content":"Hello."}`, to)
}

// allowEmails gives the chat's owner grants for tool in the chat, as the claim
// of an approval that carried them does.
func allowEmails(t *testing.T, st *store.Store, convID, tool string, entries ...emailgrant.Entry) {
	t.Helper()
	allowEmailsOf(t, st, grantUser, convID, tool, entries...)
}

func allowEmailsOf(t *testing.T, st *store.Store, user, convID, tool string, entries ...emailgrant.Entry) {
	t.Helper()
	ctx := context.Background()
	seat := store.ApprovalSeat{Server: strings.TrimSuffix(strings.TrimPrefix(tool, "mcp_"), "_send_email")}
	a, err := st.CreateApproval(ctx, convID, user, tool, "call-grant", toArgs("x@client.example"), 0, seat)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := st.ClaimApprovalWithEmailGrant(ctx, user, a.ID, approvalExecutingSentinel, "", nil, store.EmailGrantChoice{Entries: entries})
	if err != nil || !ok {
		t.Fatalf("grant: %v %v", ok, err)
	}
}

func address(v string) emailgrant.Entry {
	return emailgrant.Entry{Kind: emailgrant.KindAddress, Value: v}
}
func domain(v string) emailgrant.Entry {
	return emailgrant.Entry{Kind: emailgrant.KindDomain, Value: v}
}

// sendingEngine is a turn whose model sends one email.
type sendingEngine struct {
	fakeEngine
	// before runs inside the turn, before the email.
	before func(TurnInput)
	stages chan string
}

func (e *sendingEngine) MCPCatalog() []mcp.ServerTool { return grantCatalog() }

func (e *sendingEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	if e.before != nil {
		e.before(in)
	}
	a := in.ApprovalStager.(*approvalStager)
	a.BindTurnMCPScope(agent.TurnMCPScope{Broker: &validatorLogBroker{}, Catalog: grantCatalog()})
	got, err := a.Stage(grantTool, "call-1", toArgs("ann@client.example"))
	if err != nil {
		got = "error: " + err.Error()
	}
	e.stages <- got
	return e.fakeEngine.RunTurn(ctx, in, sink)
}

// Only a turn that acts as the person who gave the grant, on their own word,
// may use it. Each case runs the real path from the request or queue row to
// the staged email.
func TestEmailGrant_OnlyTheOwnersOwnTurns(t *testing.T) {
	session := principal.Principal{Email: grantUser, AuthMethod: principal.MethodSession}
	queued := func(mode string, change func(*store.InputQueueRow)) func(*testing.T, *Server, string) {
		return func(t *testing.T, s *Server, convID string) {
			row := store.InputQueueRow{ConversationID: convID, UserEmail: grantUser, ClientInputID: "in-" + convID, Mode: mode, Message: "send it",
				ViewContext: encodeQueuedViewContext(chatRequest{}, true)}
			if change != nil {
				change(&row)
			}
			if _, _, err := s.concreteStore(t).EnqueueInput(context.Background(), row); err != nil {
				t.Fatal(err)
			}
			s.maybeDrainQueue(convID)
		}
	}
	post := func(p principal.Principal, client string) func(*testing.T, *Server, string) {
		return func(t *testing.T, s *Server, convID string) {
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, chatRequestFrom(p, client, fmt.Sprintf(`{"conversation_id":%q,"message":"send it"}`, convID)))
			if w.Code != http.StatusOK {
				t.Fatalf("POST /chat = %d %s", w.Code, w.Body.String())
			}
		}
	}
	steer := func(row store.InputQueueRow) func(TurnInput, *Server, string) {
		return func(_ TurnInput, s *Server, convID string) {
			entry, _ := s.getInflight(convID)
			entry.steer.offer(context.Background(), "steered", "and also", "", steerFromPerson(row))
		}
	}
	for _, tc := range []struct {
		name   string
		start  func(*testing.T, *Server, string)
		during func(TurnInput, *Server, string)
		goes   bool
	}{
		{name: "their message from the web", start: post(session, ""), goes: true},
		{name: "their queued message from the web", start: queued(store.InputModeQueued, nil), goes: true},
		{name: "their patrol", start: queued(store.InputModePatrol, nil), goes: true},
		{name: "a resume of such a turn", start: queued(store.InputModeResume, func(r *store.InputQueueRow) { r.GrantsApply = true }), goes: true},
		{name: "steered by them from the web", start: post(session, ""), goes: true,
			during: steer(store.InputQueueRow{ViewContext: encodeQueuedViewContext(chatRequest{}, true)})},

		{name: "their API key", start: post(principal.Principal{Email: grantUser, AuthMethod: principal.MethodAPIKey}, "")},
		{name: "another client", start: post(session, "fleet-chat")},
		{name: "a message queued by another client", start: queued(store.InputModeQueued, func(r *store.InputQueueRow) { r.ViewContext = "" })},
		{name: "a card a countdown submitted", start: queued(store.InputModeQueued, func(r *store.InputQueueRow) {
			r.ClientInputID = store.UIAutoSubmitClientInputPrefix + "c"
		})},
		{name: "an administrator's message", start: queued(store.InputModeAdmin, func(r *store.InputQueueRow) { r.SenderEmail = "root@example.com" })},
		{name: "a resume of another turn", start: queued(store.InputModeResume, nil)},
		{name: "a resume of an administrator's message", start: queued(store.InputModeResume, func(r *store.InputQueueRow) {
			r.GrantsApply, r.SenderEmail = true, "root@example.com"
		})},
		{name: "steered by another client", start: post(session, ""), during: steer(store.InputQueueRow{})},
		{name: "another participant's message", start: queued(store.InputModeQueued, func(r *store.InputQueueRow) { r.UserEmail = grantMate })},
		{name: "another participant's patrol", start: queued(store.InputModePatrol, func(r *store.InputQueueRow) { r.UserEmail = grantMate })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := serverFixture(t)
			seedUsers(t, s, grantUser, grantMate)
			eng := &sendingEngine{stages: make(chan string, 4)}
			s.agent = eng
			st := s.concreteStore(t)
			ctx := context.Background()
			conv, err := st.CreateConversation(ctx, grantUser, "t", "victoria", "any/model", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.SetConversationMultiplayer(ctx, grantUser, conv.ID, true, []string{grantMate}, nil); err != nil {
				t.Fatal(err)
			}
			allowEmails(t, st, conv.ID, grantTool, address("ann@client.example"))
			if tc.during != nil {
				eng.before = func(in TurnInput) { tc.during(in, s, conv.ID) }
			}
			tc.start(t, s, conv.ID)
			select {
			case got := <-eng.stages:
				if goes := got == agentcore.RecordedSentinel; goes != tc.goes || strings.HasPrefix(got, "error") {
					t.Errorf("Stage = %q, want it to go: %v", got, tc.goes)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("no turn ran")
			}
			s.activeTurns.Wait()
		})
	}
}

// emailingEngine has the model email someone before its reply.
type emailingEngine struct {
	turnEngine
	stage func(*approvalStager) (string, error)
	got   chan string
}

func (e *emailingEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	a := in.ApprovalStager.(*approvalStager)
	a.BindTurnMCPScope(agent.TurnMCPScope{Broker: &validatorLogBroker{}, Catalog: grantCatalog()})
	got, err := e.stage(a)
	if err != nil {
		got = "error: " + err.Error()
	}
	e.got <- got
	return e.turnEngine.RunTurn(ctx, in, sink)
}

// A patrol run's result is about its turn (docs/PATROL-ALERTS.md), whatever
// became of its email: one that went without a card, went and failed, waits on
// a card or was refused leaves a run that finished, counts as no failure and
// alerts nobody.
func TestEmailGrant_APatrolRunKeepsItsResult(t *testing.T) {
	args := toArgs("ann@client.example")
	for _, tc := range []struct {
		name    string
		goes    bool
		pending int
		stage   func(*approvalStager) (string, error)
	}{
		{name: "sent", goes: true, stage: func(a *approvalStager) (string, error) {
			got, err := a.Stage(grantTool, "call-1", args)
			a.RecordActionResult(grantTool, "call-1", args, `{"status_code":202}`, agentcore.ActionSucceeded)
			return got, err
		}},
		{name: "failed at the email service", goes: true, stage: func(a *approvalStager) (string, error) {
			got, err := a.Stage(grantTool, "call-1", args)
			a.RecordActionResult(grantTool, "call-1", args, `{"error":"no"}`, agentcore.ActionFailed)
			return got, err
		}},
		{name: "needs a card", pending: 1, stage: func(a *approvalStager) (string, error) {
			return a.Stage(grantTool, "call-1", toArgs("bob@else.example"))
		}},
		{name: "refused", stage: func(a *approvalStager) (string, error) {
			a.sessionRegistry = NewSessionApprovalRegistry()
			a.sessionRegistry.RegisterForUser(a.conversationID, resumeTestUser, grantTool, SessionApprovalPolicy{Mode: "deny"})
			return a.Stage(grantTool, "call-1", args)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPatrolAlertHarness(t, "Send the client the numbers.")
			allowEmailsOf(t, h.s.concreteStore(t), resumeTestUser, h.sched.ConversationID, grantTool, address("ann@client.example"))
			eng := &emailingEngine{turnEngine: h.s.agent, stage: tc.stage, got: make(chan string, 4)}
			h.s.agent = eng
			sc := h.slot()
			if got := <-eng.got; (got == agentcore.RecordedSentinel) != tc.goes || strings.HasPrefix(got, "error") {
				t.Errorf("Stage = %q, want it to go: %v", got, tc.goes)
			}
			if sc.LastResult != "succeeded" || sc.LastCause != "" || sc.FailedRuns != 0 || sc.AlertUnseen || len(h.allEmails()) != 0 {
				t.Errorf("the run reads %+v with %d alerts", sc, len(h.mail.all()))
			}
			cards, err := h.s.store.ListPendingApprovals(context.Background(), resumeTestUser, sc.ConversationID)
			if err != nil || len(cards) != tc.pending {
				t.Errorf("%d cards wait, %v; want %d", len(cards), err, tc.pending)
			}
		})
	}
}

// A webhook's turn has no mailbox and so no say in the matter: the stager of a
// turn nothing marked never uses a grant.
func TestEmailGrant_AWebhookTurnAsks(t *testing.T) {
	eng := &sendingEngine{stages: make(chan string, 1)}
	srv := newWebhookServer(t, eng, newFakeChatStore())
	seen := make(chan bool, 1)
	eng.before = func(in TurnInput) {
		a := in.ApprovalStager.(*approvalStager)
		seen <- a.mayUseEmailGrants != nil && a.mayUseEmailGrants()
		a.store = &cardStageStore{}
	}
	body := []byte(`{"title":"x"}`)
	postWebhook(t, srv, "gh", body, map[string]string{"X-Hub-Signature-256": hmacSig("hmac-signing-secret", body)})
	if <-seen {
		t.Fatal("a webhook's turn may use email grants")
	}
	if got := <-eng.stages; got == agentcore.RecordedSentinel {
		t.Error("a webhook's email went without a card")
	}
	srv.activeTurns.Wait()
}

// grantStager is a stager of the owner's own turn in a new chat.
func grantStager(t *testing.T, s *Server) (*approvalStager, *eventSink) {
	t.Helper()
	conv, err := s.concreteStore(t).CreateConversation(context.Background(), grantUser, "t", "victoria", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	sink := &eventSink{}
	a := &approvalStager{
		ctx: context.Background(), store: s.store, conversationID: conv.ID, userEmail: grantUser, sink: sink,
		mayUseEmailGrants: func() bool { return true },
	}
	a.BindTurnMCPScope(agent.TurnMCPScope{Broker: &validatorLogBroker{}, Catalog: grantCatalog(), DynamicRemoteServers: map[string]bool{"mine": true}})
	return a, sink
}

// Which calls go. Every "asks" case is one thing about the email or the call
// that is not plainly what the person allowed.
func TestEmailGrant_WhichEmailsGo(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	st := s.concreteStore(t)
	ann, client := address("ann@client.example"), domain("client.example")
	for _, tc := range []struct {
		name   string
		grants []emailgrant.Entry
		tool   string
		args   string
		change func(*approvalStager)
		policy agentcore.AgentPolicy
		goes   bool
	}{
		{name: "the address", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"), goes: true},
		{name: "the address in capitals", grants: []emailgrant.Entry{ann}, args: toArgs("Ann@Client.Example"), goes: true},
		{name: "the domain", grants: []emailgrant.Entry{client}, args: toArgs("anyone@client.example"), goes: true},
		{name: "with the owner copied", grants: []emailgrant.Entry{ann}, args: `{"to_email":"ann@client.example","cc_emails":["alice@example.com"],"subject":"s","content":"c"}`, goes: true},
		{name: "Autonomous mode", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"), goes: true,
			change: func(a *approvalStager) { a.convApprovalMode = store.ConversationApprovalAutonomous }},

		{name: "a second recipient", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example, carl@client.example")},
		{name: "a Cc outside", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","cc_emails":["x@else.example"],"subject":"s","content":"c"}`},
		{name: "a Bcc outside", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","bcc_emails":["x@else.example"],"subject":"s","content":"c"}`},
		{name: "a reply-to outside", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","reply_to":"x@else.example","subject":"s","content":"c"}`},
		{name: "a custom sender", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","from_email":"boss@example.com","subject":"s","content":"c"}`},
		{name: "a subdomain", grants: []emailgrant.Entry{client}, args: toArgs("ann@mail.client.example")},
		{name: "a look-alike domain", grants: []emailgrant.Entry{client}, args: toArgs("ann@c1ient.example")},
		{name: "a domain ending the same", grants: []emailgrant.Entry{client}, args: toArgs("ann@notclient.example")},
		{name: "a display name", grants: []emailgrant.Entry{ann}, args: toArgs("Ann <ann@client.example>")},
		{name: "an argument it does not know", grants: []emailgrant.Entry{ann}, args: `{"to_email":"ann@client.example","subject":"s","content":"c","headers":{"Cc":"x@else.example"}}`},
		{name: "a private email under an ordinary grant", grants: []emailgrant.Entry{ann}, args: `{"to_email":"ann@client.example","subject":"s","content":"c","private":true}`},
		{name: "no grant", args: toArgs("ann@client.example")},
		{name: "only to the owner", grants: []emailgrant.Entry{ann}, args: toArgs(grantUser)},
		{name: "a line break in the subject", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","subject":"Hi\r\nBcc: eve@else.example","content":"c"}`},
		{name: "a line break in the content type", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","subject":"s","content":"c","content_type":"text/plain\r\nBcc: eve@else.example"}`},
		{name: "a body that is an object", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","subject":"s","content":"c","body":{"toRecipients":["eve@else.example"]}}`},
		{name: "a template with recipients", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","subject":"s","content":"c","template":{"cc":"eve@else.example"}}`},
		{name: "a template", grants: []emailgrant.Entry{client}, args: `{"to_email":"ann@client.example","subject":"s","content":"c","template_id":"welcome"}`},
		{name: "an address that routes on", grants: []emailgrant.Entry{client}, args: toArgs("eve%else.example@client.example")},
		{name: "another tool of the same server", grants: []emailgrant.Entry{ann}, tool: "mcp_ses_outbound_send_template_email", args: `{"to_email":"ann@client.example","template_id":"t"}`},
		{name: "another connector", grants: []emailgrant.Entry{ann}, tool: "mcp_other_send_email", args: toArgs("ann@client.example")},
		{name: "another account", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"), change: func(a *approvalStager) {
			a.mcpSeats = map[string]store.ApprovalSeat{"ses_outbound": {Server: "ses_outbound", Account: "second"}}
		}},
		{name: "a turn that may not", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"),
			change: func(a *approvalStager) { a.mayUseEmailGrants = func() bool { return false } }},
		{name: "carrying on an administrator's message", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"),
			change: func(a *approvalStager) { a.ctx = withAdminSender(a.ctx, "root@example.com") }},
		{name: "a chat that is someone else's", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"),
			change: func(a *approvalStager) { a.ownerEmail = grantMate }},
		{name: "a tool the bundle keeps to a decision per call", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"),
			policy: agentcore.AgentPolicy{CriticalToolSuffixes: []string{"send_email"}, CriticalToolNoSessionApproval: []string{"send_email"}}},
		{name: "a tool the bundle keeps out of unattended use", grants: []emailgrant.Entry{ann}, args: toArgs("ann@client.example"),
			policy: agentcore.AgentPolicy{CriticalToolSuffixes: []string{"send_email"}, CriticalToolAutonomousBlocked: []string{"send_email"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agentcore.ConfigureAgentPolicy(tc.policy)
			a, sink := grantStager(t, s)
			if len(tc.grants) > 0 {
				allowEmails(t, st, a.conversationID, grantTool, tc.grants...)
			}
			if tc.change != nil {
				tc.change(a)
			}
			tool := tc.tool
			if tool == "" {
				tool = grantTool
			}
			got, err := a.Stage(tool, "call-1", tc.args)
			if err != nil {
				t.Fatal(err)
			}
			card := eventNamed(sink, "tool.approval_required")
			if goes := got == agentcore.RecordedSentinel; goes != tc.goes {
				t.Fatalf("Stage = %q, want it to go: %v", got, tc.goes)
			}
			if tc.goes != (card == nil) && tc.name != "only to the owner" {
				t.Errorf("card shown = %v", card != nil)
			}
		})
	}
}

// Every name fleet knows for a To, Cc or Bcc argument (allowedSelfOwnerEmailKeys)
// is one a grant has to cover. A name added there and not to emailgrant is
// unknown to it, and an email with it asks.
func TestEmailGrant_EveryRecipientArgumentCounts(t *testing.T) {
	entries := []emailgrant.Entry{address("ann@client.example")}
	covered := func(extra string) bool {
		email, ok := emailgrant.Parse(`{"subject":"s"` + extra + `}`)
		if !ok {
			return false
		}
		_, ok = email.CoveredBy(entries, grantUser)
		return ok
	}
	if !covered(`,"to_email":"ann@client.example"`) {
		t.Fatal("the allowed email asks")
	}
	for name, role := range allowedSelfOwnerEmailKeys {
		to := `,"to_email":"ann@client.example"`
		if name == "to_email" {
			to = `,"to":"ann@client.example"`
		}
		switch role {
		case emailArgTo, emailArgCc, emailArgBcc:
			if covered(to + `,"` + name + `":"x@else.example"`) {
				t.Errorf("%s: a recipient outside the grant went without a card", name)
			}
		case emailArgOther, emailArgSubject, emailArgBody:
		default:
			t.Errorf("%s: a new kind of argument (%d): say here whether it can add a recipient", name, role)
		}
		if covered(to + `,"` + name + `s_":"x@else.example"`) {
			t.Errorf("%ss_: an unknown argument went without a card", name)
		}
	}
}

// A user-connected server's tool can never be allowed, even with a row that
// says so.
func TestEmailGrant_NotOnAServerTheUserConnected(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	a, _ := grantStager(t, s)
	allowEmails(t, s.concreteStore(t), a.conversationID, "mcp_mine_send_email", address("ann@client.example"))
	if got, err := a.Stage("mcp_mine_send_email", "call-1", toArgs("ann@client.example")); err != nil || got == agentcore.RecordedSentinel {
		t.Fatalf("Stage = %q, %v: want a card", got, err)
	}
}

// The person's own "deny all" for the tool outranks a grant.
func TestEmailGrant_ASessionDenyWins(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	a, _ := grantStager(t, s)
	allowEmails(t, s.concreteStore(t), a.conversationID, grantTool, address("ann@client.example"))
	a.sessionRegistry = NewSessionApprovalRegistry()
	a.sessionRegistry.RegisterForUser(a.conversationID, grantUser, grantTool, SessionApprovalPolicy{Mode: "deny"})
	if got, err := a.Stage(grantTool, "call-1", toArgs("ann@client.example")); err != nil || got != agentcore.PreDeniedSentinel {
		t.Fatalf("Stage = %q, %v: want it denied", got, err)
	}
}

// The bundle's email check still runs, and refuses, before a grant is read.
func TestEmailGrant_TheEmailIsStillChecked(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	a, sink := grantStager(t, s)
	allowEmails(t, s.concreteStore(t), a.conversationID, grantTool, address("ann@client.example"))
	got, err := a.Stage(grantTool, "call-1", `{"to_email":"ann@client.example","subject":"s","content_file":"missing.html"}`)
	if got == agentcore.RecordedSentinel || eventNamed(sink, "tool.action_recorded") != nil {
		t.Fatalf("Stage = %q, %v: an email whose file is missing went", got, err)
	}
}

// The receipt says what went and on which grants, live, after the call, and
// after a reload.
func TestEmailGrant_LeavesAReceipt(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	st := s.concreteStore(t)
	a, sink := grantStager(t, s)
	allowEmails(t, st, a.conversationID, grantTool, address("ann@client.example"), domain("client.example"), address("carl@else.example"))
	args := toArgs("bea@client.example, carl@else.example")
	if got, err := a.Stage(grantTool, "call-1", args); err != nil || got != agentcore.RecordedSentinel {
		t.Fatalf("Stage = %q, %v", got, err)
	}
	ev := eventNamed(sink, "tool.action_recorded")
	id, _ := ev["approval_id"].(string)
	want := []string{"address carl@else.example", "domain client.example"}
	names := func(v any) []string {
		used, _ := v.([]store.UsedEmailGrant)
		var out []string
		for _, g := range used {
			if g.ID != "" {
				out = append(out, g.Kind+" "+g.Value)
			}
		}
		return out
	}
	if got := names(ev["email_grants"]); !reflect.DeepEqual(got, want) || ev["record_running"] != true {
		t.Fatalf("live receipt = %v", ev)
	}
	if strings.Contains(fmt.Sprint(ev["result_text"]), "@") {
		t.Errorf("the record text names a recipient: %v", ev["result_text"])
	}
	a.RecordActionResult(grantTool, "call-1", args, `{"status_code":202}`, agentcore.ActionSucceeded)
	card := reloadedCard(t, s, grantUser, id, a.conversationID)
	if got := names(card["email_grants"]); !reflect.DeepEqual(got, want) || card["recorded"] != true || card["is_err"] != false {
		t.Errorf("reloaded receipt = %v", card)
	}
}

// The tool's card describer is a call to the connector: an email no grant
// covers is described once, for its card, and one that goes, once for its
// receipt. A covered email held at the limit reuses the answer.
func TestEmailGrant_DescribesACardOnce(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:       []string{"send_email"},
		ParallelSafeTools:          []string{"mcp_ses_outbound_describe_email"},
		CriticalToolCardDescribers: map[string]string{"send_email": "describe_email"},
	})
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	a, sink := grantStager(t, s)
	broker := &describerBroker{text: goodCard}
	a.BindTurnMCPScope(agent.TurnMCPScope{Broker: broker, Catalog: append(grantCatalog(), mcp.ServerTool{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "describe_email"}})})
	allowEmails(t, s.concreteStore(t), a.conversationID, grantTool, address("ann@client.example"))
	n := 0
	stage := func(to string) string {
		t.Helper()
		n++
		before := len(broker.called())
		got, err := a.Stage(grantTool, fmt.Sprintf("call-%d", n), toArgs(to))
		if err != nil {
			t.Fatal(err)
		}
		if calls := len(broker.called()) - before; calls != 1 {
			t.Errorf("email %d to %s: described %d times, want once", n, to, calls)
		}
		return got
	}
	if stage("bob@client.example") == agentcore.RecordedSentinel {
		t.Fatal("an uncovered email went")
	}
	for range store.EmailGrantDailyLimit {
		if stage("ann@client.example") != agentcore.RecordedSentinel {
			t.Fatal("a covered email asked")
		}
	}
	if ev := eventNamed(sink, "tool.action_recorded"); ev["card"] == nil {
		t.Errorf("the receipt has no card: %v", ev)
	}
	if stage("ann@client.example") == agentcore.RecordedSentinel {
		t.Error("the limit let one more go")
	}
}

// grantMailbox is the mailbox of a turn that may use the chat's email grants.
func grantMailbox(s *Server, convID string) *steerMailbox {
	box := &steerMailbox{store: s.store, user: grantUser, convID: convID, slot: make(chan agentcore.SteerMessage, 1)}
	box.emailGrants.Store(true)
	return box
}

// A card carries whether its turn could use the grants, for the turn that
// starts once it is answered. A message from another client during the turn ends
// that for the cards already waiting, also for one written at that moment.
func TestEmailGrant_AMessageFromElsewhereReachesWaitingCards(t *testing.T) {
	card := func(t *testing.T, s *Server, a *approvalStager) *store.Approval {
		t.Helper()
		row, err := s.concreteStore(t).CreateApproval(context.Background(), a.conversationID, grantUser, "mcp_other_publish", "call-1", `{}`, 0, store.ApprovalSeat{Server: "other"})
		if err != nil {
			t.Fatal(err)
		}
		a.armApprovalResume(row)
		if row.ResumeState != store.ApprovalResumeArmed {
			t.Fatal("the card is not armed")
		}
		return row
	}
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *Server, *approvalStager, *steerMailbox) *store.Approval
		want bool
	}{
		{name: "none came", want: true, run: func(t *testing.T, s *Server, a *approvalStager, _ *steerMailbox) *store.Approval {
			return card(t, s, a)
		}},
		{name: "one from the web", want: true, run: func(t *testing.T, s *Server, a *approvalStager, box *steerMailbox) *store.Approval {
			row := card(t, s, a)
			box.offer(context.Background(), "row-1", "Also this.", "", true)
			return row
		}},
		{name: "after the card", run: func(t *testing.T, s *Server, a *approvalStager, box *steerMailbox) *store.Approval {
			row := card(t, s, a)
			box.offer(context.Background(), "row-1", "Also this.", "", false)
			return row
		}},
		{name: "while the card is written", run: func(t *testing.T, s *Server, a *approvalStager, box *steerMailbox) *store.Approval {
			asked := 0
			a.mayUseEmailGrants = func() bool {
				if asked++; asked == 2 {
					box.emailGrants.Store(false) // and the mailbox went over the cards before this one was there
				}
				return box.emailGrants.Load()
			}
			return card(t, s, a)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := serverFixture(t)
			seedUsers(t, s, grantUser)
			a, _ := grantStager(t, s)
			a.inputKind = agent.InputKindChatPatrol
			box := grantMailbox(s, a.conversationID)
			a.mayUseEmailGrants = box.emailGrants.Load
			row := tc.run(t, s, a, box)
			ctx, st := context.Background(), s.concreteStore(t)
			if ok, err := st.ClaimApproval(ctx, grantUser, row.ID, "rejected", "User declined this action."); err != nil || !ok {
				t.Fatal(ok, err)
			}
			out, err := st.ClaimApprovalResume(ctx, store.ApprovalResumeRequest{ConversationID: a.conversationID})
			if err != nil || out.Input == nil {
				t.Fatalf("ClaimApprovalResume = %+v, %v", out, err)
			}
			if out.Input.GrantsApply != tc.want {
				t.Errorf("the turn after the card may use the grants: %v, want %v", out.Input.GrantsApply, tc.want)
			}
		})
	}
}

type noGrantEndStore struct{ chatStore }

func (noGrantEndStore) EndGrantsOfWaitingCards(context.Context, string, string) error {
	return errors.New("connection reset")
}

// When the waiting cards cannot be told, the turn does not take the message:
// it stays in the queue and runs as a turn of its own.
func TestEmailGrant_AMessageIsNotTakenWhenTheCardsCannotBeTold(t *testing.T) {
	s := serverFixture(t)
	box := grantMailbox(s, "c1")
	box.store = noGrantEndStore{s.store}
	box.offer(context.Background(), "row-1", "Also this.", "", false)
	if msg, ok := box.Poll(); ok || box.emailGrants.Load() {
		t.Errorf("Poll = %+v, %v, may use the grants: %v", msg, ok, box.emailGrants.Load())
	}
}

// steeringBroker is a describer during whose call a message from another client
// reaches the turn.
type steeringBroker struct {
	describerBroker
	box *steerMailbox
}

func (b *steeringBroker) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	b.box.offer(ctx, "row-1", "Also this.", "", false)
	return b.describerBroker.CallMCP(ctx, server, tool, args)
}

// A turn that a message from another client reaches asks from that moment, also
// for the email whose card is being described just then.
func TestEmailGrant_AMessageFromElsewhereDuringTheCheck(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:       []string{"send_email"},
		ParallelSafeTools:          []string{"mcp_ses_outbound_describe_email"},
		CriticalToolCardDescribers: map[string]string{"send_email": "describe_email"},
	})
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	a, sink := grantStager(t, s)
	box := grantMailbox(s, a.conversationID)
	a.mayUseEmailGrants = box.emailGrants.Load
	broker := &steeringBroker{describerBroker: describerBroker{text: goodCard}, box: box}
	a.BindTurnMCPScope(agent.TurnMCPScope{Broker: broker, Catalog: append(grantCatalog(), mcp.ServerTool{ServerName: "ses_outbound", Tool: mcp.Tool{Name: "describe_email"}})})
	allowEmails(t, s.concreteStore(t), a.conversationID, grantTool, address("ann@client.example"))
	if got, err := a.Stage(grantTool, "call-1", toArgs("ann@client.example")); err != nil || got == agentcore.RecordedSentinel {
		t.Fatalf("Stage = %q, %v; want a card", got, err)
	}
	if calls := len(broker.called()); calls != 1 {
		t.Errorf("described %d times, want once", calls)
	}
	if eventNamed(sink, "tool.action_recorded") != nil || eventNamed(sink, "tool.approval_required") == nil {
		t.Errorf("events %v, want only the card", sink.names)
	}
}

// lostCommitStore writes a receipt and then reports that it did not.
type lostCommitStore struct {
	chatStore
	id string
}

func (s *lostCommitStore) ClaimEmailGrantSend(ctx context.Context, in store.EmailGrantSend) (*store.Approval, string, error) {
	a, held, err := s.chatStore.ClaimEmailGrantSend(ctx, in)
	if err != nil || a == nil {
		return a, held, err
	}
	s.id = a.ID
	return a, held, errors.New("connection reset")
}

// A receipt whose write reported an error may be there all the same. Its email
// does not go, the card asks, and the row does not go on saying it is running
// or count toward the day.
func TestEmailGrant_AReceiptThatReportedAnError(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	st := s.concreteStore(t)
	a, sink := grantStager(t, s)
	allowEmails(t, st, a.conversationID, grantTool, address("ann@client.example"))
	lost := &lostCommitStore{chatStore: a.store}
	a.store = lost
	if got, err := a.Stage(grantTool, "call-1", toArgs("ann@client.example")); err != nil || got == agentcore.RecordedSentinel {
		t.Fatalf("Stage = %q, %v; want a card", got, err)
	}
	if eventNamed(sink, "tool.action_recorded") != nil || eventNamed(sink, "tool.approval_required") == nil {
		t.Errorf("events %v, want only the card", sink.names)
	}
	row, err := st.GetApproval(context.Background(), grantUser, lost.id)
	if err != nil || row.ResultText != store.RefusedRecordText(unwrittenRecordRefusal) || !row.IsErr.Bool {
		t.Fatalf("the unwritten receipt reads %+v, %v", row, err)
	}
	a.store = lost.chatStore
	for i := range store.EmailGrantDailyLimit {
		if got, err := a.Stage(grantTool, fmt.Sprintf("later-%d", i), toArgs("ann@client.example")); err != nil || got != agentcore.RecordedSentinel {
			t.Fatalf("email %d after it: Stage = %q, %v", i+1, got, err)
		}
	}
}

// Past the daily limit the card is back, and says why, live and on a reload.
func TestEmailGrant_TheLimitBringsTheCardBack(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser)
	st := s.concreteStore(t)
	a, sink := grantStager(t, s)
	allowEmails(t, st, a.conversationID, grantTool, address("ann@client.example"))
	for i := range store.EmailGrantDailyLimit {
		if got, err := a.Stage(grantTool, fmt.Sprintf("call-%d", i), toArgs("ann@client.example")); err != nil || got != agentcore.RecordedSentinel {
			t.Fatalf("email %d: Stage = %q, %v", i+1, got, err)
		}
	}
	id, err := a.Stage(grantTool, "call-last", toArgs("ann@client.example"))
	ev := eventNamed(sink, "tool.approval_required")
	if err != nil || ev == nil || ev["email_grant_held"] != store.EmailGrantHeldLimit {
		t.Fatalf("Stage = %q, %v; card %v", id, err, ev)
	}
	row, err := st.GetApproval(context.Background(), grantUser, id)
	if err != nil {
		t.Fatal(err)
	}
	s.agent = &fakeEngine{}
	card := s.formatPendingApprovalCards(context.Background(), []store.Approval{*row}, a.conversationID, grantUser, false, false, true)[0]
	if card["email_grant_held"] != store.EmailGrantHeldLimit || card["email_grant_offer"] == nil {
		t.Errorf("reloaded card = %v", card)
	}
}

// What a card offers to allow, and which cards offer nothing.
func TestEmailGrant_WhatACardOffers(t *testing.T) {
	row := func(change func(*store.Approval)) store.Approval {
		a := store.Approval{ID: "a", UserEmail: grantUser, ToolName: grantTool, MCPServer: "ses_outbound", Status: "pending",
			ArgsJSON: `{"to_email":"Ann@client.example","cc_emails":["alice@example.com","bea@client.example"],"reply_to":"team@client.example","subject":"s","content":"c"}`}
		if change != nil {
			change(&a)
		}
		return a
	}
	offer := func(a store.Approval, owner string, connected bool) any {
		return withEmailGrantOffer(map[string]any{}, &a, owner, func() bool { return connected })["email_grant_offer"]
	}
	want := map[string]any{"owner": grantUser, "addresses": []string{"ann@client.example", "bea@client.example"}, "domains": []string{"client.example"}, "reply_to": []string{"team@client.example"}}
	if got := offer(row(nil), grantUser, false); !reflect.DeepEqual(got, want) {
		t.Errorf("offer = %v, want %v", got, want)
	}
	for name, got := range map[string]any{
		"another participant's email": offer(row(nil), grantMate, false),
		"a server the user connected": offer(row(nil), grantUser, true),
		"a settled card":              offer(row(func(a *store.Approval) { a.Status = "approved" }), grantUser, false),
		"no connector recorded":       offer(row(func(a *store.Approval) { a.MCPServer = "" }), grantUser, false),
		"the inline HTTP tools":       offer(row(func(a *store.Approval) { a.MCPServer = mcp.HTTPToolServerName }), grantUser, false),
		"a custom sender":             offer(row(func(a *store.Approval) { a.ArgsJSON = `{"to":"x@y.example","from":"z@y.example"}` }), grantUser, false),
		"a template sender":           offer(row(func(a *store.Approval) { a.ToolName = "mcp_ses_outbound_send_template_email" }), grantUser, false),
		"a preview":                   offer(row(func(a *store.Approval) { a.ToolName = "preview_email" }), grantUser, false),
	} {
		if got != nil {
			t.Errorf("%s offers %v", name, got)
		}
	}
}

// grantDecision posts a decision on a pending email card of alice's.
func grantDecision(t *testing.T, p principal.Principal, args, body string) (code int, reply string, st *store.Store, convID string, sent map[string]any) {
	t.Helper()
	s := serverFixture(t)
	seedUsers(t, s, grantUser, grantMate)
	child := &editChild{verdict: `{"valid":true}`}
	ns := narrowServer(t, s.store, child)
	s.agent = ns.agent
	s.sessionApprovals = NewSessionApprovalRegistry()
	s.agent.(*approvalEngine).catalog = grantCatalog()
	st = s.concreteStore(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, grantUser, "t", "victoria", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, grantUser, conv.ID, true, []string{grantMate}, nil); err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateApproval(ctx, conv.ID, p.Email, grantTool, "call-1", args, 0, store.ApprovalSeat{Server: "ses_outbound"})
	if err != nil {
		t.Fatal(err)
	}
	freezeEmailEditable(ctx, st, a, grantCatalog()) // as staging does
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleApproval(w, r.WithContext(principal.With(r.Context(), p)), conv.ID, a.ID)
	return w.Code, w.Body.String(), st, conv.ID, child.args
}

func grantList(t *testing.T, st *store.Store, user string) []string {
	t.Helper()
	list, err := st.ListEmailGrants(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(list))
	for _, g := range list {
		out = append(out, g.Kind+" "+g.Value)
	}
	return out
}

// Pressing Send with the choice sends the email and stores the choice; with
// edits, it is about the email as edited.
func TestEmailGrant_GivenWithSend(t *testing.T) {
	web := principal.Principal{Email: grantUser, AuthMethod: principal.MethodSession}
	for name, tc := range map[string]struct {
		args, body string
		want       []string
	}{
		"address": {toArgs("Ann@client.example"), `{"approved":true,"scope":"once","email_grant":{"addresses":["ann@client.example"]}}`, []string{"address ann@client.example"}},
		"domain":  {toArgs("ann@client.example"), `{"approved":true,"email_grant":{"domains":["client.example"]}}`, []string{"domain client.example"}},
		"edited": {toArgs("alcie@client.example"), `{"approved":true,"email_edits":{"to":"bea@client.example"},"email_grant":{"addresses":["bea@client.example"]}}`,
			[]string{"address bea@client.example"}},
		"private as staged": {`{"to_email":"ann@client.example","subject":"s","content":"c","private":true}`, `{"approved":true,"private":true,"email_grant":{"addresses":["ann@client.example"]}}`,
			[]string{"address ann@client.example"}},
		// The assistant's next email has the subject it wrote, not this one.
		"subject edited to one a later email could not have": {toArgs("ann@client.example"), `{"approved":true,"email_edits":{"subject":"Numbers \u200d"},"email_grant":{"addresses":["ann@client.example"]}}`,
			[]string{"address ann@client.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, reply, st, _, sent := grantDecision(t, web, tc.args, tc.body)
			if code != 200 || sent == nil || replyOf(t, []byte(reply))["email_grant_given"] != true {
				t.Fatalf("POST = %d %s, sent %v", code, reply, sent)
			}
			if got := grantList(t, st, grantUser); !slices.Equal(got, tc.want) {
				t.Errorf("allowed %v, want %v", got, tc.want)
			}
		})
	}
}

// Every request that may not allow anything is refused before anything is
// claimed: no email, no grant, the card still waiting.
func TestEmailGrant_RefusedChoices(t *testing.T) {
	web := principal.Principal{Email: grantUser, AuthMethod: principal.MethodSession}
	ann := toArgs("ann@client.example")
	choice := `{"approved":true,"scope":"once","email_grant":{"addresses":["ann@client.example"]}}`
	for name, tc := range map[string]struct {
		who        principal.Principal
		args, body string
	}{
		"an API key":                  {principal.Principal{Email: grantUser, AuthMethod: principal.MethodAPIKey}, ann, choice},
		"another participant":         {principal.Principal{Email: grantMate, AuthMethod: principal.MethodSession}, ann, choice},
		"for every call":              {web, ann, `{"approved":true,"scope":"session","email_grant":{"addresses":["ann@client.example"]}}`},
		"with a refusal":              {web, ann, `{"approved":false,"email_grant":{"addresses":["ann@client.example"]}}`},
		"someone the card lacks":      {web, ann, `{"approved":true,"email_grant":{"addresses":["ann@client.example","eve@else.example"]}}`},
		"a domain the card lacks":     {web, ann, `{"approved":true,"email_grant":{"domains":["else.example"]}}`},
		"a parent domain":             {web, toArgs("ann@mail.client.example"), `{"approved":true,"email_grant":{"domains":["client.example"]}}`},
		"a public mail domain":        {web, toArgs("ann@gmail.com"), `{"approved":true,"email_grant":{"domains":["gmail.com"]}}`},
		"not everyone on the email":   {web, toArgs("ann@client.example, bea@client.example"), choice},
		"nobody":                      {web, ann, `{"approved":true,"email_grant":{}}`},
		"null":                        {web, ann, `{"approved":true,"email_grant":null}`},
		"an unknown field":            {web, ann, `{"approved":true,"email_grant":{"addresses":["ann@client.example"],"all":true}}`},
		"the staged one, once edited": {web, ann, `{"approved":true,"email_edits":{"to":"bea@client.example"},"email_grant":{"addresses":["ann@client.example"]}}`},
		"with Private ticked":         {web, ann, `{"approved":true,"private":true,"email_grant":{"addresses":["ann@client.example"]}}`},
		"with Private unticked":       {web, `{"to_email":"ann@client.example","subject":"s","content":"c","private":true}`, `{"approved":true,"private":false,"email_grant":{"addresses":["ann@client.example"]}}`},
		"a shared ending":             {web, toArgs("ann@github.io"), `{"approved":true,"email_grant":{"domains":["github.io"]}}`},
		"a display name":              {web, toArgs("Ann <ann@client.example>"), choice},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, reply, st, convID, sent := grantDecision(t, tc.who, tc.args, tc.body)
			if code != http.StatusBadRequest || sent != nil {
				t.Errorf("POST = %d %s, sent %v; want 400 and nothing sent", code, reply, sent)
			}
			if got := slices.Concat(grantList(t, st, grantUser), grantList(t, st, grantMate)); len(got) != 0 {
				t.Errorf("allowed %v", got)
			}
			pending, err := st.ListPendingApprovals(context.Background(), tc.who.Email, convID)
			if err != nil || len(pending) != 1 {
				t.Errorf("%d pending cards, %v; want the card still waiting", len(pending), err)
			}
		})
	}
}

// A decision made in code (a group, a chat app, the CLI) is not a click in the
// web UI, and a request body cannot claim to be one.
func TestEmailGrant_OnlyHandleApprovalMarksAWebClick(t *testing.T) {
	var req approvalRequest
	if err := json.Unmarshal([]byte(`{"approved":true,"clickedInWeb":true,"clicked_in_web":true,"email_grant":{"addresses":["a@b.example"]}}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.clickedInWeb || checkEmailGrantRequest(req) == nil {
		t.Error("a request body marked itself as a click in the web UI")
	}
	req.clickedInWeb = true
	if err := checkEmailGrantRequest(req); err != nil {
		t.Errorf("a web click was refused: %v", err)
	}
}

// The person's own list, and removing from it: nobody else's, from any of
// their clients, and at once for a turn that is running.
func TestEmailGrant_ListAndRemove(t *testing.T) {
	s := serverFixture(t)
	seedUsers(t, s, grantUser, grantMate)
	st := s.concreteStore(t)
	a, _ := grantStager(t, s)
	allowEmails(t, st, a.conversationID, grantTool, address("ann@client.example"))
	h := s.Routes()
	list := func(user string) []any {
		rec := adminDo(t, h, user, http.MethodGet, "/email-grants", "")
		if rec.Code != 200 {
			t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
		}
		grants, _ := replyOf(t, rec.Body.Bytes())["grants"].([]any)
		return grants
	}
	mine := list(grantUser)
	if len(mine) != 1 || len(list(grantMate)) != 0 {
		t.Fatalf("listed %v", mine)
	}
	g := mine[0].(map[string]any)
	id := g["id"].(string)
	if g["value"] != "ann@client.example" || g["conversation_id"] != a.conversationID || g["mcp_server"] != "ses_outbound" || g["tool"] != grantTool {
		t.Errorf("grant = %v", g)
	}
	if rec := adminDo(t, h, grantMate, http.MethodDelete, "/email-grants/"+id, ""); rec.Code != http.StatusNoContent || len(list(grantUser)) != 1 {
		t.Fatalf("another person's DELETE = %d; grants left %d", rec.Code, len(list(grantUser)))
	}
	if got, err := a.Stage(grantTool, "call-1", toArgs("ann@client.example")); err != nil || got != agentcore.RecordedSentinel {
		t.Fatalf("Stage = %q, %v", got, err)
	}
	for range 2 {
		if rec := adminDo(t, h, grantUser, http.MethodDelete, "/email-grants/"+id, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE = %d", rec.Code)
		}
	}
	if got, err := a.Stage(grantTool, "call-2", toArgs("ann@client.example")); err != nil || got == agentcore.RecordedSentinel {
		t.Errorf("after removing, Stage = %q, %v: want a card", got, err)
	}
	if left := list(grantUser); len(left) != 0 {
		t.Errorf("still listed: %v", left)
	}
}
