package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/store"
)

const goodCard = `{
  "title": "Update 2 deals",
  "subtitle": "Raise the floor",
  "items": [
    {"label": "Q4 Video", "id": "PM-123", "link": "https://ssp.example.com/deals/123",
     "changes": [{"label": "Floor", "before": "$2.00", "after": "$2.50"}],
     "flags": [{"code": "deal_active", "label": "Deal is Active"}]},
    {"label": "Q4 Display", "settings": [{"label": "Currency", "value": "USD"}],
     "changes": [{"label": "End date", "after": "2027-01-31"}]}
  ],
  "footer": "Changes apply immediately."
}`

func TestParseApprovalCard(t *testing.T) {
	t.Parallel()

	card, canonical, err := parseApprovalCard([]byte(goodCard))
	if err != nil {
		t.Fatalf("a valid card was refused: %v", err)
	}
	if card.Title != "Update 2 deals" || len(card.Items) != 2 || card.Items[0].Changes[0].Before == nil || card.Items[1].Changes[0].Before != nil {
		t.Fatalf("decoded card = %+v", card)
	}
	// Canonical form round-trips through the parser unchanged.
	if _, again, err := parseApprovalCard(canonical); err != nil || string(again) != string(canonical) {
		t.Fatalf("canonical card did not round-trip: %v\n%s\n%s", err, canonical, again)
	}

	refused := map[string]string{
		"empty":                ``,
		"not json":             `deal updated`,
		"array":                `[{"title":"x","items":[]}]`,
		"unknown top key":      `{"title":"x","items":[],"html":"<b>x</b>"}`,
		"unknown item key":     `{"title":"x","items":[{"label":"a","onclick":"x"}]}`,
		"number value":         `{"title":"x","items":[{"label":"a","changes":[{"label":"Floor","after":2.5}]}]}`,
		"missing title":        `{"items":[]}`,
		"blank title":          `{"title":"  ","items":[]}`,
		"missing items":        `{"title":"x"}`,
		"missing item label":   `{"title":"x","items":[{"id":"1"}]}`,
		"missing after":        `{"title":"x","items":[{"label":"a","changes":[{"label":"Floor","before":"1"}]}]}`,
		"http link":            `{"title":"x","items":[{"label":"a","link":"http://ssp.example.com/1"}]}`,
		"javascript link":      `{"title":"x","items":[{"label":"a","link":"javascript:alert(1)"}]}`,
		"credentialed link":    `{"title":"x","items":[{"label":"a","link":"https://u:p@ssp.example.com/1"}]}`,
		"relative link":        `{"title":"x","items":[{"label":"a","link":"/deals/1"}]}`,
		"bad flag code":        `{"title":"x","items":[{"label":"a","flags":[{"code":"Deal Active!","label":"Active"}]}]}`,
		"control character":    `{"title":"x\u0007","items":[]}`,
		"null setting value":   `{"title":"x","items":[{"label":"a","settings":[{"label":"Currency","value":null}]}]}`,
		"null subtitle":        `{"title":"x","subtitle":null,"items":[]}`,
		"null changes":         `{"title":"x","items":[{"label":"a","changes":null}]}`,
		"null items":           `{"title":"x","items":null}`,
		"bidi override":        `{"title":"x\u202e","items":[]}`,
		"trailing data":        `{"title":"x","items":[]} {"title":"y","items":[]}`,
		"title over the limit": `{"title":"` + strings.Repeat("a", approvalCardMaxTitle+1) + `","items":[]}`,
	}
	for name, raw := range refused {
		t.Run(name, func(t *testing.T) {
			if _, _, err := parseApprovalCard([]byte(raw)); err == nil {
				t.Fatalf("refused card was accepted: %s", raw)
			}
		})
	}

	var many strings.Builder
	many.WriteString(`{"title":"x","items":[`)
	for i := 0; i <= approvalCardMaxItems; i++ {
		if i > 0 {
			many.WriteByte(',')
		}
		many.WriteString(`{"label":"a"}`)
	}
	many.WriteString(`]}`)
	if _, _, err := parseApprovalCard([]byte(many.String())); err == nil || !strings.Contains(err.Error(), "items") {
		t.Fatalf("%d items accepted: %v", approvalCardMaxItems+1, err)
	}
	if _, _, err := parseApprovalCard([]byte(`{"title":"` + strings.Repeat("a", approvalCardMaxBytes) + `","items":[]}`)); err == nil {
		t.Fatal("an over-size card was accepted")
	}
}

// describerBroker answers the describer with a scripted result and records
// what it was asked; block holds the call until the context ends.
type describerBroker struct {
	mu     sync.Mutex
	text   string
	isErr  bool
	err    error
	block  bool
	calls  []string
	args   map[string]any
	budget time.Duration
}

func (b *describerBroker) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	b.mu.Lock()
	b.calls = append(b.calls, server+"."+tool)
	b.args = args
	b.budget, _ = mcp.CallTimeout(ctx)
	block := b.block
	b.mu.Unlock()
	if block {
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	return b.text, b.isErr, b.err
}

func (b *describerBroker) called() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}

// cardStageStore records the card the stager attaches.
type cardStageStore struct {
	stageStore
	card    string
	cardErr error
}

func (s *cardStageStore) SetApprovalCard(_ context.Context, _, _, card string) (bool, error) {
	if s.cardErr != nil {
		return false, s.cardErr
	}
	s.card = card
	return true, nil
}

func describerPolicy(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:       []string{"update_deal", "create_deal"},
		ParallelSafeTools:          []string{"mcp_deals_describe_deal_update"},
		CriticalToolCardDescribers: map[string]string{"update_deal": "describe_deal_update"},
	})
}

var describerCatalog = []mcp.ServerTool{
	{ServerName: "deals", Tool: mcp.Tool{Name: "update_deal"}},
	{ServerName: "deals", Tool: mcp.Tool{Name: "create_deal"}},
	{ServerName: "deals", Tool: mcp.Tool{Name: "describe_deal_update"}},
	{ServerName: "deals_client_a", Tool: mcp.Tool{Name: "update_deal"}},
	{ServerName: "deals_client_a", Tool: mcp.Tool{Name: "describe_deal_update"}},
}

func newDescribingStager(broker agentcore.MCPBroker, st chatStore, sink agent.EventSink) *approvalStager {
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: sink}
	a.BindTurnMCPScope(agent.TurnMCPScope{
		Broker:    broker,
		Catalog:   describerCatalog,
		Selection: agentcore.MCPSelection{{Server: "deals"}, {Server: "deals", Account: "client_a"}},
	})
	return a
}

func eventNamed(sink *eventSink, name string) map[string]any {
	for i, n := range sink.names {
		if n == name {
			ev, _ := sink.payloads[i].(map[string]any)
			return ev
		}
	}
	return nil
}

const describedArgs = `{"deal_id":"PM-123","floor":2.5,"big":12345678901234567890}`

// The happy path: the describer runs on the SAME server with the SAME args,
// bounded, and its canonical card rides the approval row and the live event.
func TestStage_DescriberCard(t *testing.T) {
	describerPolicy(t)
	broker := &describerBroker{text: goodCard}
	st := &cardStageStore{}
	sink := &eventSink{}
	a := newDescribingStager(broker, st, sink)

	id, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs)
	if err != nil || id != "ap-new" {
		t.Fatalf("Stage = %q, %v", id, err)
	}
	if got := broker.called(); len(got) != 1 || got[0] != "deals.describe_deal_update" {
		t.Fatalf("describer calls = %v, want one call of deals.describe_deal_update", got)
	}
	if broker.args["deal_id"] != "PM-123" || broker.args["big"].(json.Number).String() != "12345678901234567890" {
		t.Fatalf("describer args = %v, want the staged arguments unchanged", broker.args)
	}
	if broker.budget != approvalCardDescriberTimeout {
		t.Fatalf("describer call budget = %s, want %s across the broker", broker.budget, approvalCardDescriberTimeout)
	}
	_, canonical, _ := parseApprovalCard([]byte(goodCard))
	if st.card != string(canonical) {
		t.Fatalf("stored card = %s, want the canonical card", st.card)
	}
	ev := eventNamed(sink, "tool.approval_required")
	if raw, ok := ev["card"].(json.RawMessage); !ok || string(raw) != string(canonical) {
		t.Fatalf("approval_required card = %v, want the canonical card", ev["card"])
	}
	if eventNamed(sink, "tool.approval_card_fallback") != nil {
		t.Fatal("a successful describe reported a fallback")
	}
	// The frame still serializes as JSON with the card as an object.
	b, err := json.Marshal(ev)
	if err != nil || !strings.Contains(string(b), `"card":{"title":"Update 2 deals"`) {
		t.Fatalf("approval_required wire = %s err=%v", b, err)
	}
}

// A named-account seat calls the describer on its own registered server, and
// is accepted as a read through its base server's parallel-safe entry.
func TestStage_DescriberOnNamedAccountSeat(t *testing.T) {
	describerPolicy(t)
	broker := &describerBroker{text: goodCard}
	st := &cardStageStore{}
	a := newDescribingStager(broker, st, &eventSink{})
	if _, err := a.Stage("mcp_deals_client_a_update_deal", "call-1", describedArgs); err != nil {
		t.Fatal(err)
	}
	if got := broker.called(); len(got) != 1 || got[0] != "deals_client_a.describe_deal_update" {
		t.Fatalf("describer calls = %v, want the variant server", got)
	}
	if st.card == "" {
		t.Fatal("no card stored for the variant seat")
	}
}

// Every failure stages the generic card (no card on the row or the event)
// and reports why, without failing the stage.
func TestStage_DescriberFallbacks(t *testing.T) {
	prev := approvalCardDescriberTimeout
	approvalCardDescriberTimeout = 50 * time.Millisecond
	t.Cleanup(func() { approvalCardDescriberTimeout = prev })
	describerPolicy(t)
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	cases := []struct {
		name   string
		broker *describerBroker
		store  *cardStageStore
		reason string
	}{
		{"timeout", &describerBroker{block: true}, &cardStageStore{}, cardFallbackTimeout},
		{"transport error", &describerBroker{err: errors.New("server gone")}, &cardStageStore{}, cardFallbackError},
		{"tool error", &describerBroker{text: "deal not found", isErr: true}, &cardStageStore{}, cardFallbackError},
		{"not json", &describerBroker{text: "Updating the deal floor"}, &cardStageStore{}, cardFallbackInvalid},
		{"off schema", &describerBroker{text: `{"title":"x","items":[],"extra":1}`}, &cardStageStore{}, cardFallbackInvalid},
		{"secret in card", &describerBroker{text: `{"title":"x","items":[{"label":"` + secret + `"}]}`}, &cardStageStore{}, cardFallbackRedacted},
		{"store error", &describerBroker{text: goodCard}, &cardStageStore{cardErr: errors.New("db down")}, cardFallbackStore},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &eventSink{}
			a := newDescribingStager(tc.broker, tc.store, sink)
			start := time.Now()
			id, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs)
			if err != nil || id != "ap-new" {
				t.Fatalf("Stage = %q, %v; a describer failure must never block staging", id, err)
			}
			if time.Since(start) > 2*time.Second {
				t.Fatalf("staging waited %s; the describer bound did not hold", time.Since(start))
			}
			if len(tc.broker.called()) != 1 {
				t.Fatalf("describer calls = %v, want exactly one (no retries)", tc.broker.called())
			}
			ev := eventNamed(sink, "tool.approval_required")
			if ev == nil || ev["card"] != nil {
				t.Fatalf("approval_required = %v, want the generic card (no card field)", ev)
			}
			fb := eventNamed(sink, "tool.approval_card_fallback")
			if fb == nil || fb["reason"] != tc.reason || fb["approval_id"] != "ap-new" {
				t.Fatalf("fallback event = %v, want reason %q", fb, tc.reason)
			}
		})
	}
}

// No describer is called when none is declared for the tool, or when the
// declared one cannot be trusted as a read at call time.
func TestStage_DescriberNotCalled(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	cases := []struct {
		name     string
		policy   agentcore.AgentPolicy
		tool     string
		fallback string
	}{
		{"not declared", agentcore.AgentPolicy{
			CriticalToolSuffixes:       []string{"update_deal", "create_deal"},
			ParallelSafeTools:          []string{"mcp_deals_describe_deal_update"},
			CriticalToolCardDescribers: map[string]string{"update_deal": "describe_deal_update"},
		}, "mcp_deals_create_deal", ""},
		{"describer is critical", agentcore.AgentPolicy{
			CriticalToolSuffixes:       []string{"update_deal", "describe_deal_update"},
			ParallelSafeTools:          []string{"mcp_deals_describe_deal_update"},
			CriticalToolCardDescribers: map[string]string{"update_deal": "describe_deal_update"},
		}, "mcp_deals_update_deal", ""},
		{"describer not parallel-safe", agentcore.AgentPolicy{
			CriticalToolSuffixes:       []string{"update_deal"},
			CriticalToolCardDescribers: map[string]string{"update_deal": "describe_deal_update"},
		}, "mcp_deals_update_deal", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agentcore.ConfigureAgentPolicy(tc.policy)
			broker := &describerBroker{text: goodCard}
			sink := &eventSink{}
			a := newDescribingStager(broker, &cardStageStore{}, sink)
			if _, err := a.Stage(tc.tool, "call-1", describedArgs); err != nil {
				t.Fatal(err)
			}
			if got := broker.called(); len(got) != 0 {
				t.Fatalf("describer called: %v", got)
			}
			if ev := eventNamed(sink, "tool.approval_required"); ev == nil || ev["card"] != nil {
				t.Fatalf("approval_required = %v, want the generic card", ev)
			}
		})
	}
}

// The describer is resolved on the staged tool's own server: none there, or
// several candidates, resolve to nothing.
func TestResolveDescriber(t *testing.T) {
	t.Parallel()

	catalog := []mcp.ServerTool{
		{ServerName: "a", Tool: mcp.Tool{Name: "ix_describe_change"}},
		{ServerName: "b", Tool: mcp.Tool{Name: "describe_change"}},
		{ServerName: "c", Tool: mcp.Tool{Name: "x_describe_change"}},
		{ServerName: "c", Tool: mcp.Tool{Name: "y_describe_change"}},
	}
	if got, ok := resolveDescriber(catalog, "a", "describe_change"); !ok || got != "ix_describe_change" {
		t.Errorf("a: %q %v", got, ok)
	}
	if got, ok := resolveDescriber(catalog, "b", "describe_change"); !ok || got != "describe_change" {
		t.Errorf("b: %q %v", got, ok)
	}
	if _, ok := resolveDescriber(catalog, "c", "describe_change"); ok {
		t.Error("c: two candidates must resolve to nothing")
	}
	if _, ok := resolveDescriber(catalog, "d", "describe_change"); ok {
		t.Error("d: another server's describer must not be used")
	}
}

// cardGetStore serves the conversation GET from fixed rows.
type cardGetStore struct {
	chatStore
	pending  []store.Approval
	resolved []store.Approval
}

func (s *cardGetStore) HistoryMark(context.Context, string) (store.HistoryMark, error) {
	return store.HistoryMark{}, nil
}
func (s *cardGetStore) LoadHistory(context.Context, string) ([]agent.HistoryEntry, error) {
	return nil, nil
}
func (s *cardGetStore) ListPendingApprovals(context.Context, string, string) ([]store.Approval, error) {
	return s.pending, nil
}
func (s *cardGetStore) ListResolvedApprovals(context.Context, string, string) ([]store.Approval, error) {
	return s.resolved, nil
}
func (s *cardGetStore) ListExecutingApprovals(context.Context, string, string, string) ([]store.Approval, error) {
	return nil, nil
}
func (s *cardGetStore) ListPendingMemoryProposalsForConversation(context.Context, string, string) ([]store.Memory, error) {
	return nil, nil
}
func (s *cardGetStore) GetBranchOrigin(context.Context, string, string) (*store.BranchOrigin, error) {
	return nil, nil
}
func (s *cardGetStore) ListChatSchedules(context.Context, string, string, bool) ([]store.ChatSchedule, error) {
	return nil, nil
}
func (s *cardGetStore) ListActiveUIAutoSubmits(context.Context, string) ([]store.UIAutoSubmit, error) {
	return nil, nil
}
func (s *cardGetStore) GetAutonomousAcceptance(context.Context, string) (int, bool, error) {
	return 0, false, nil
}

// pending_approvals and resolved_approvals carry the stored card; a row with
// none, or with one that no longer validates, carries no card field.
func TestConversationGet_ApprovalCards(t *testing.T) {
	t.Parallel()

	_, canonical, _ := parseApprovalCard([]byte(goodCard))
	st := &cardGetStore{
		pending: []store.Approval{
			{ID: "p1", ToolName: "mcp_deals_update_deal", ArgsJSON: `{}`, Status: "pending", CardJSON: string(canonical)},
			{ID: "p2", ToolName: "mcp_pages_deploy_page", ArgsJSON: `{}`, Status: "pending"},
			{ID: "p3", ToolName: "mcp_deals_update_deal", ArgsJSON: `{}`, Status: "pending", CardJSON: `{"title":"x","items":[],"html":"<b>"}`},
		},
		resolved: []store.Approval{
			{ID: "r1", ToolName: "mcp_deals_update_deal", ArgsJSON: `{}`, Status: "rejected", ResultText: "User declined this action.", CardJSON: string(canonical)},
		},
	}
	s := &Server{store: st}
	req := httptest.NewRequest(http.MethodGet, "/conversations/c1", nil)
	rec := httptest.NewRecorder()
	s.handleConversationGet(rec, req, "u@e.com", "c1", &store.Conversation{ID: "c1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Pending  []map[string]json.RawMessage `json:"pending_approvals"`
		Resolved []map[string]json.RawMessage `json:"resolved_approvals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Pending) != 3 || len(body.Resolved) != 1 {
		t.Fatalf("got %d pending, %d resolved", len(body.Pending), len(body.Resolved))
	}
	if string(body.Pending[0]["card"]) != string(canonical) {
		t.Errorf("p1 card = %s", body.Pending[0]["card"])
	}
	if _, ok := body.Pending[1]["card"]; ok {
		t.Error("p2 has no card but the payload carries one")
	}
	if _, ok := body.Pending[2]["card"]; ok {
		t.Error("p3's stored card is off-schema and must not reach the client")
	}
	if string(body.Resolved[0]["card"]) != string(canonical) {
		t.Errorf("r1 card = %s", body.Resolved[0]["card"])
	}
}

// The bounded one-card GET (?approval_id=) carries the card on a pending and
// on a resolved row alike (Codex P2 on #1717: the resolved branch dropped it).
func TestConversationApprovalGet_CarriesCard(t *testing.T) {
	t.Parallel()

	_, canonical, _ := parseApprovalCard([]byte(goodCard))
	for _, status := range []string{"pending", "rejected"} {
		t.Run(status, func(t *testing.T) {
			st := &claimStore{approval: store.Approval{ID: "ap1", ConversationID: "c1", UserEmail: "u@e.com",
				ToolName: "mcp_deals_update_deal", ArgsJSON: `{}`, Status: status, CardJSON: string(canonical)}}
			s := &Server{store: st}
			rec := httptest.NewRecorder()
			s.handleConversationApprovalGet(rec, httptest.NewRequest(http.MethodGet, "/conversations/c1?approval_id=ap1", nil), "u@e.com", "c1", "ap1")
			var body map[string][]map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%d %s: %v", rec.Code, rec.Body.String(), err)
			}
			rows := make([]map[string]json.RawMessage, 0, 1)
			rows = append(rows, body["pending_approvals"]...)
			rows = append(rows, body["resolved_approvals"]...)
			if len(rows) != 1 || string(rows[0]["card"]) != string(canonical) {
				t.Fatalf("one-card GET rows = %v, want the card", rows)
			}
		})
	}
}

// A refused card's validation error is logged, and a malformed field may hold
// a credential: the logged text is redacted (Codex P1 on #1717), and the flag
// code error no longer echoes the value at all.
func TestApprovalCardRefusalIsRedactedForLog(t *testing.T) {
	t.Parallel()

	secret := "ghp_" + strings.Repeat("a1B2", 9)
	_, _, err := parseApprovalCard([]byte(`{"title":"x","items":[{"label":"a","flags":[{"code":"` + secret + `","label":"l"}]}]}`))
	if err == nil {
		t.Fatal("a bad flag code was accepted")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error echoes the value: %v", err)
	}
	if got := redactedForLog(errors.New("upstream said " + secret)); strings.Contains(got, secret) {
		t.Fatalf("redactedForLog kept the secret: %q", got)
	}
}

// The loop's per-call gates apply to the describer too (Codex P1 on #1717):
// a persona that does not offer it, or a pre_tool_use hook that matches it
// (which this host-side call cannot run), skips the call and keeps the
// generic card. A hook on another tool, or a persona that offers it, does not.
func TestStage_DescriberHonorsPersonaAndHooks(t *testing.T) {
	describerPolicy(t)
	t.Cleanup(func() { agentcore.ConfigureLifecycleHooks(nil) })
	cases := []struct {
		name    string
		persona *agentcore.PersonaToolPermissions
		hooks   []agentcore.LifecycleHook
		called  bool
	}{
		{"persona denies the describer", &agentcore.PersonaToolPermissions{Deny: []string{"mcp:deals/describe_deal_update"}}, nil, false},
		{"persona allow-list omits it", &agentcore.PersonaToolPermissions{Allow: []string{"mcp:deals/update_deal"}}, nil, false},
		{"persona allow-list offers it", &agentcore.PersonaToolPermissions{Allow: []string{"mcp:deals/*"}}, nil, true},
		{"pre_tool_use hook matches it", nil, []agentcore.LifecycleHook{{ID: "h", Event: agentcore.HookPreToolUse, Matcher: "mcp_deals_*", Command: "true"}}, false},
		{"hook on another tool", nil, []agentcore.LifecycleHook{{ID: "h", Event: agentcore.HookPreToolUse, Matcher: "bash", Command: "true"}}, true},
		{"post_tool_use hook only", nil, []agentcore.LifecycleHook{{ID: "h", Event: agentcore.HookPostToolUse, Matcher: "*", Command: "true"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agentcore.ConfigureLifecycleHooks(tc.hooks)
			broker := &describerBroker{text: goodCard}
			sink := &eventSink{}
			a := &approvalStager{ctx: context.Background(), store: &cardStageStore{}, conversationID: "c1", userEmail: "u@e.com", sink: sink}
			a.BindTurnMCPScope(agent.TurnMCPScope{
				Broker: broker, Catalog: describerCatalog,
				Selection:     agentcore.MCPSelection{{Server: "deals"}},
				PersonaPolicy: tc.persona,
			})
			if _, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs); err != nil {
				t.Fatal(err)
			}
			if got := len(broker.called()) == 1; got != tc.called {
				t.Fatalf("describer called = %v, want %v", got, tc.called)
			}
			if !tc.called {
				if fb := eventNamed(sink, "tool.approval_card_fallback"); fb == nil || fb["reason"] != cardFallbackGated {
					t.Fatalf("fallback = %v, want %q", fb, cardFallbackGated)
				}
			}
		})
	}
}

// A describer the bundle hides from interactive chat
// (agent_policy.interactive_hidden_tools) is not called either: the card is
// staged by a chat turn, which could not call it.
func TestStage_DescriberHiddenFromChatIsNotCalled(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:       []string{"update_deal", "create_deal"},
		ParallelSafeTools:          []string{"mcp_deals_describe_deal_update"},
		CriticalToolCardDescribers: map[string]string{"update_deal": "describe_deal_update"},
		InteractiveHiddenTools:     []string{"describe_deal_update"},
	})
	broker := &describerBroker{text: goodCard}
	sink := &eventSink{}
	a := &approvalStager{ctx: context.Background(), store: &cardStageStore{}, conversationID: "c1", userEmail: "u@e.com", sink: sink}
	a.BindTurnMCPScope(agent.TurnMCPScope{Broker: broker, Catalog: describerCatalog, Selection: agentcore.MCPSelection{{Server: "deals"}}})
	if _, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs); err != nil {
		t.Fatal(err)
	}
	if n := len(broker.called()); n != 0 {
		t.Fatalf("a hidden describer was called %d time(s)", n)
	}
	if fb := eventNamed(sink, "tool.approval_card_fallback"); fb == nil || fb["reason"] != cardFallbackGated {
		t.Fatalf("fallback = %v, want %q", fb, cardFallbackGated)
	}
}

// supersedeOrderStore records whether the describer ran before the previous
// card was superseded (Codex P2 on #1717).
type supersedeOrderStore struct {
	cardStageStore
	broker           *describerBroker
	callsAtSupersede int
}

func (s *supersedeOrderStore) SupersedePendingApprovals(context.Context, string, string, string, ...string) ([]string, error) {
	s.callsAtSupersede = len(s.broker.called())
	return []string{"ap-older"}, nil
}

func TestStage_DescribesBeforeSuperseding(t *testing.T) {
	describerPolicy(t)
	broker := &describerBroker{text: goodCard}
	st := &supersedeOrderStore{broker: broker}
	a := newDescribingStager(broker, st, &eventSink{})
	if _, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs); err != nil {
		t.Fatal(err)
	}
	if st.callsAtSupersede != 1 {
		t.Fatalf("describer calls when the old card was superseded = %d, want 1 (describe first)", st.callsAtSupersede)
	}
}

// link_label names an item's link ("Open in Index Exchange"). It is optional,
// text like any label, and only allowed with a link.
func TestParseApprovalCard_LinkLabel(t *testing.T) {
	t.Parallel()

	with := `{"title":"t","items":[{"label":"A","link":"https://ssp.example.com/d/1","link_label":"Open in Index Exchange"}]}`
	card, canonical, err := parseApprovalCard([]byte(with))
	if err != nil || card.Items[0].LinkLabel != "Open in Index Exchange" || !strings.Contains(string(canonical), `"link_label":"Open in Index Exchange"`) {
		t.Fatalf("link_label refused or dropped: %v %s", err, canonical)
	}
	// A card without it is canonicalised exactly as before (no new key).
	if _, c, err := parseApprovalCard([]byte(goodCard)); err != nil || strings.Contains(string(c), "link_label") {
		t.Fatalf("a card without link_label gained one: %v %s", err, c)
	}
	for name, raw := range map[string]string{
		"no link":      `{"title":"t","items":[{"label":"A","link_label":"Open"}]}`,
		"control char": `{"title":"t","items":[{"label":"A","link":"https://ssp.example.com/d/1","link_label":"Open\u0007"}]}`,
		"too long":     `{"title":"t","items":[{"label":"A","link":"https://ssp.example.com/d/1","link_label":"` + strings.Repeat("x", 201) + `"}]}`,
	} {
		if _, _, err := parseApprovalCard([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A describer may say its server will refuse the call (ADR-0121). The card is
// then never staged: no approval row, no supersede of earlier cards, no
// approval event, and the model gets the describer's message as a refusal.
func TestStage_DescriberRefusalStagesNothing(t *testing.T) {
	describerPolicy(t)
	refusal := `{"title":"This plan couldn't be checked","items":[],"refuse":{"code":"values_sha256_invalid","message":"values_sha256 must be the plan's full 64-character sha256; copy it again from the finalize result."}}`
	broker := &describerBroker{text: refusal}
	st := &supersedeOrderStore{broker: broker}
	sink := &eventSink{}
	a := newDescribingStager(broker, st, sink)

	id, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs)
	var refused *agentcore.StageRefusedError
	if id != "" || !errors.As(err, &refused) {
		t.Fatalf("Stage = %q, %v; want a StageRefusedError and no approval id", id, err)
	}
	for _, want := range []string{"copy it again from the finalize result", "(values_sha256_invalid)", "Nothing was staged for approval and nothing ran", "call mcp_deals_update_deal again"} {
		if !strings.Contains(refused.Reason, want) {
			t.Fatalf("refusal = %q, want it to contain %q", refused.Reason, want)
		}
	}
	if strings.Contains(refused.Reason, "result.. ") || strings.Contains(refused.Reason, "result. (") {
		t.Fatalf("refusal = %q, the message's own full stop must not double up", refused.Reason)
	}
	if st.created != nil {
		t.Fatalf("an approval row was created for a refused call: %+v", st.created)
	}
	if st.callsAtSupersede != 0 {
		t.Fatal("a refused call superseded the earlier cards")
	}
	if st.card != "" {
		t.Fatalf("a refused card was stored: %s", st.card)
	}
	for _, name := range []string{"tool.approval_required", "tool.approval_card_fallback", "tool.approval_superseded"} {
		if eventNamed(sink, name) != nil {
			t.Fatalf("%s was emitted for a refused call", name)
		}
	}
}

// Only a card that passes every check can refuse. An off-schema refusal, a
// bad code, a blank message or a secret in the message falls back to the
// generic card like any other describer failure, and staging goes on.
func TestStage_InvalidDescriberRefusalFallsBack(t *testing.T) {
	describerPolicy(t)
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	cases := map[string]struct {
		text   string
		reason string
	}{
		"bad code":       {`{"title":"x","items":[],"refuse":{"code":"Not Valid!","message":"m"}}`, cardFallbackInvalid},
		"blank message":  {`{"title":"x","items":[],"refuse":{"code":"c","message":"  "}}`, cardFallbackInvalid},
		"unknown key":    {`{"title":"x","items":[],"refuse":{"code":"c","message":"m","retry":true}}`, cardFallbackInvalid},
		"null refuse":    {`{"title":"x","items":[],"refuse":null}`, cardFallbackInvalid},
		"secret message": {`{"title":"x","items":[],"refuse":{"code":"c","message":"key ` + secret + `"}}`, cardFallbackRedacted},
		"tool error":     {`{"title":"x","items":[],"refuse":{"code":"c","message":"m"}}`, cardFallbackError},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			broker := &describerBroker{text: tc.text, isErr: name == "tool error"}
			sink := &eventSink{}
			a := newDescribingStager(broker, &cardStageStore{}, sink)
			id, err := a.Stage("mcp_deals_update_deal", "call-1", describedArgs)
			if err != nil || id != "ap-new" {
				t.Fatalf("Stage = %q, %v; an invalid refusal must not block staging", id, err)
			}
			fb := eventNamed(sink, "tool.approval_card_fallback")
			if fb == nil || fb["reason"] != tc.reason {
				t.Fatalf("fallback event = %v, want reason %q", fb, tc.reason)
			}
		})
	}
}

// A refusal parses (and round-trips) as part of the card schema.
func TestParseApprovalCard_Refuse(t *testing.T) {
	t.Parallel()
	raw := `{"title":"x","items":[],"refuse":{"code":"values_sha256_invalid","message":"Copy the hash again."}}`
	card, canonical, err := parseApprovalCard([]byte(raw))
	if err != nil || card.Refuse == nil || card.Refuse.Code != "values_sha256_invalid" {
		t.Fatalf("parse = %+v, %v", card, err)
	}
	if _, again, err := parseApprovalCard(canonical); err != nil || string(again) != string(canonical) {
		t.Fatalf("refusal card did not round-trip: %v", err)
	}
	if _, canonical, _ := parseApprovalCard([]byte(goodCard)); strings.Contains(string(canonical), "refuse") {
		t.Fatalf("a card without a refusal gained one: %s", canonical)
	}
}
