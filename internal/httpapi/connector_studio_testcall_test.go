package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Save and test (ADR-0124): one approval card covers a connector save and one
// test run of a tool the same call defines. These tests pin what that card
// says, that only the save and exactly the shown call run, and that nothing
// else is approved by it.

// saveAndTestEngine reopens an approved hosted connection the way the agent
// manager does (agent.Manager.OpenApprovalRemoteMCPScope): an overlay over
// the connection service mounting exactly the staged {name, account} seat.
type saveAndTestEngine struct {
	*fakeEngine
	rmcp    *remotemcp.Service
	pool    *sandbox.Pool    // the fleet-wide network mode an approved card reads
	catalog []mcp.ServerTool // the bundle's servers
	mu      sync.Mutex
	opened  []string
	egress  []tools.HostEgress // the posture each reopened seat was given
}

func (e *saveAndTestEngine) MCPCatalog() []mcp.ServerTool { return e.catalog }

func (e *saveAndTestEngine) SandboxPool() *sandbox.Pool { return e.pool }

func (e *saveAndTestEngine) OpenApprovalRemoteMCPScope(ctx context.Context, email, server, account string, egress tools.HostEgress) (*agent.RemoteMCPOverlay, error) {
	e.mu.Lock()
	e.opened = append(e.opened, server+"/"+account)
	e.egress = append(e.egress, egress)
	e.mu.Unlock()
	return agent.BuildRemoteMCPOverlay(ctx, e.rmcp, email, nil, agent.RemoteMCPSelection{
		Filter:   true,
		Enabled:  map[string]bool{server: true},
		Accounts: map[string]string{server: account},
		Exact:    true,
		Egress:   egress,
	})
}

// saveAndTestStore records the outcome executeClaimedApproval writes: the
// approval's result text is the tool_result the next turn (a resume turn
// included) reads.
type saveAndTestStore struct {
	*fakeChatStore
	result  string
	isErr   bool
	unknown bool
}

func (s *saveAndTestStore) SetApprovalResult(_ context.Context, _, _, text string, isErr bool) error {
	s.result, s.isErr = text, isErr
	return nil
}

func (s *saveAndTestStore) SetApprovalOutcomeUnknown(_ context.Context, _, _, text string) error {
	s.result, s.unknown = text, true
	return nil
}

type upstreamCall struct {
	method, path, body, auth string
}

type saveAndTestFixture struct {
	s        *Server
	st       *saveAndTestStore
	engine   *saveAndTestEngine
	conv     *store.Conversation
	upstream *httptest.Server
	mu       sync.Mutex
	calls    []upstreamCall
	fail     int // the status the upstream fails with; 0 = it works
}

func (f *saveAndTestFixture) received() []upstreamCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]upstreamCall(nil), f.calls...)
}

const saveTestUser = "admin@example.com"

func newSaveAndTestFixture(t *testing.T) *saveAndTestFixture {
	t.Helper()
	f := &saveAndTestFixture{}
	f.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, upstreamCall{method: r.Method, path: r.URL.Path, body: string(b), auth: r.Header.Get("Authorization")})
		fail := f.fail
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail != 0 {
			w.WriteHeader(fail)
			_, _ = w.Write([]byte(`{"error":"login form changed"}`))
			return
		}
		_, _ = w.Write([]byte(`{"archived":true,"note":"You logged into a secure area!"}`))
	}))
	t.Cleanup(f.upstream.Close)
	rmcp := remotemcp.NewService(newMemRemoteMCPStore(), remotemcp.Config{
		PublicBaseURL:     "https://fleet.example.com",
		AllowInsecureHTTP: true,
		HTTPClient:        f.upstream.Client(),
	})
	f.st = &saveAndTestStore{fakeChatStore: newFakeChatStore()}
	f.conv, _ = f.st.CreateConversation(context.Background(), saveTestUser, "Build Connector", "default", "", false)
	// An open deployment: an approved connector_studio card reads the
	// fleet-wide network mode from the sandbox pool (ADR-0127).
	pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost})
	t.Cleanup(pool.Close)
	f.engine = &saveAndTestEngine{fakeEngine: &fakeEngine{}, rmcp: rmcp, pool: pool}
	f.s = &Server{cfg: &config.Config{}, store: f.st, remoteMCP: rmcp, agent: f.engine, sessionApprovals: NewSessionApprovalRegistry()}
	f.s.uiSecrets.put(saveTestUser, f.conv.ID, "api_key", "sk-live-secret-token-777")
	f.s.uiSecrets.allowOrigin(saveTestUser, f.conv.ID, f.upstream.URL)
	return f
}

// args is a create_custom_connector call defining two tools: a GET read and a
// POST (critical: its direct calls stage a card of their own). extra is
// spliced in as further top-level members.
func (f *saveAndTestFixture) args(extra string) string {
	base := `{"action":"create_custom_connector","name":"acme_ads","url":"` + f.upstream.URL + `","transport":"http_tools","secret_ref":"$secret:api_key",` +
		`"custom_tools":[` +
		`{"name":"list_campaigns","description":"List campaigns.","method":"GET","url":"` + f.upstream.URL + `/v1/campaigns"},` +
		`{"name":"archive_item","description":"Archive one item.","method":"POST","url":"` + f.upstream.URL + `/v1/archive","body":"{\"id\":\"{id}\"}",` +
		`"input_schema":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}}]`
	if extra != "" {
		base += "," + extra
	}
	return base + "}"
}

func (f *saveAndTestFixture) approval(args string) *store.Approval {
	return &store.Approval{
		ID:             "ap-save",
		ConversationID: f.conv.ID,
		UserEmail:      saveTestUser,
		ToolName:       tools.ConnectorStudioToolName,
		ToolCallID:     "call-save",
		ArgsJSON:       args,
		Status:         "approved",
		ResultText:     approvalExecutingSentinel,
	}
}

func (f *saveAndTestFixture) run(t *testing.T, args string) map[string]any {
	t.Helper()
	a := f.approval(args)
	return f.s.executeClaimedApproval(context.Background(), saveTestUser, f.conv.ID, a.ID, a, approvalRequest{Approved: true})
}

func (f *saveAndTestFixture) savedConnectors(t *testing.T) int {
	t.Helper()
	conns, err := f.s.remoteMCP.ConnectedServersForUser(context.Background(), saveTestUser)
	if err != nil {
		t.Fatal(err)
	}
	return len(conns)
}

// The approval runs the save and then exactly the one test call the card
// showed, on the connector just saved, through the approved-call path (the
// saved connection's seat, its sealed credential). Both results go back
// together as the approval's outcome, which is what the next turn reads.
func TestSaveAndTest_ApprovalRunsTheSaveThenTheFrozenTestCall(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	reply := f.run(t, f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-12345678901234567890"}}`))

	if reply["is_err"] != false {
		t.Fatalf("reply = %#v, want a success", reply)
	}
	calls := f.received()
	if len(calls) != 1 {
		t.Fatalf("upstream calls = %+v, want exactly the one test call", calls)
	}
	if c := calls[0]; c.method != http.MethodPost || c.path != "/v1/archive" || c.body != `{"id":"c-12345678901234567890"}` {
		t.Fatalf("test call = %+v, want POST /v1/archive with the staged id", c)
	}
	if calls[0].auth != "Bearer sk-live-secret-token-777" {
		t.Fatalf("test call auth = %q, want the connection's sealed credential", calls[0].auth)
	}
	if len(f.engine.opened) != 1 || f.engine.opened[0] != "acme_ads/" {
		t.Fatalf("opened seats = %v, want the saved connection's own seat", f.engine.opened)
	}
	if f.st.isErr {
		t.Fatalf("recorded outcome is an error: %s", f.st.result)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(f.st.result), &out); err != nil {
		t.Fatalf("recorded outcome is not the combined JSON: %v\n%s", err, f.st.result)
	}
	if out["status"] != "connected" || out["name"] != "acme_ads" {
		t.Fatalf("outcome lost the save result: %#v", out)
	}
	run, _ := out["test_run"].(map[string]any)
	if run["status"] != "ok" || run["tool"] != "mcp_acme_ads_archive_item" || !strings.Contains(run["output"].(string), "secure area") {
		t.Fatalf("test_run = %#v, want the tool's own output", run)
	}
	if f.savedConnectors(t) != 1 {
		t.Fatal("the connector was not saved")
	}
}

// A save that fails runs no test, and its error is the approval's outcome as
// before.
func TestSaveAndTest_FailedSaveRunsNoTest(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	// A tool URL on another origin: the save refuses it.
	args := strings.Replace(f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`), f.upstream.URL+"/v1/archive", "https://other.example.com/v1/archive", 1)
	reply := f.run(t, args)
	if reply["is_err"] != true || !strings.Contains(f.st.result, "save custom connector") {
		t.Fatalf("reply = %#v, outcome = %q, want the save's error", reply, f.st.result)
	}
	if strings.Contains(f.st.result, "test run") {
		t.Fatalf("outcome mentions a test run after a failed save: %q", f.st.result)
	}
	if calls := f.received(); len(calls) != 0 {
		t.Fatalf("upstream calls = %+v, want none", calls)
	}
	if len(f.engine.opened) != 0 {
		t.Fatalf("a seat was opened for a test after a failed save: %v", f.engine.opened)
	}
}

// A test the API refuses fails the approval; one it answered with a 500 may
// have acted, so its outcome is unknown. Both say the connector was saved.
func TestSaveAndTest_FailedTestSaysTheConnectorWasSaved(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]struct {
		field, says string
	}{
		http.StatusUnprocessableEntity: {"is_err", "the connector was saved, but its test run failed"},
		http.StatusInternalServerError: {"execution_unknown", "the connector was saved, but its test run ended without a clear result"},
	} {
		f := newSaveAndTestFixture(t)
		f.fail = status
		reply := f.run(t, f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`))
		if reply[want.field] != true || f.st.unknown != (want.field == "execution_unknown") {
			t.Fatalf("%d: reply = %#v, want %s", status, reply, want.field)
		}
		for _, w := range []string{want.says, "mcp_acme_ads_archive_item", "login form changed", `"status": "connected"`} {
			if !strings.Contains(f.st.result, w) {
				t.Fatalf("%d: outcome %q lacks %q", status, f.st.result, w)
			}
		}
		if f.savedConnectors(t) != 1 {
			t.Fatal("the connector should stay saved when its test fails")
		}
	}
}

// A save without test_call runs and reads exactly as it always did.
func TestSaveAndTest_SaveWithoutTestCallIsUnchanged(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	reply := f.run(t, f.args(""))
	if reply["is_err"] != false {
		t.Fatalf("reply = %#v, want a success", reply)
	}
	if calls := f.received(); len(calls) != 0 {
		t.Fatalf("upstream calls = %+v, want none for a plain save", calls)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(f.st.result), &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["test_run"]; ok || out["status"] != "connected" {
		t.Fatalf("plain save outcome = %#v, want the save result alone", out)
	}
	// And its card is the one a save always had.
	if got, want := summarizeApprovalInput(tools.ConnectorStudioToolName, f.args(""), "", true, ""), summarizeBrowserFallback(tools.ConnectorStudioToolName, f.args("")); !jsonEqual(got, want) {
		t.Fatalf("plain save card changed:\n got %#v\nwant %#v", got, want)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// The card says plainly that approving saves AND test-runs, names the tool,
// and shows the test's arguments whole under Details (numbers as written);
// a plain credential is hidden there too.
func TestSaveAndTest_CardNamesTheSaveAndTheTest(t *testing.T) {
	t.Parallel()
	raw := `{"action":"create_custom_connector","name":"The_Internet_Login","url":"https://the-internet.herokuapp.com/login","transport":"playwright","password_ref":"plain-pw-xx",` +
		`"custom_tools":[{"name":"login_and_get_secure_area","description":"Log in.","url":"https://the-internet.herokuapp.com/login","steps":[{"action":"goto","value":"https://the-internet.herokuapp.com/login"}]}],` +
		`"TEST_CALL":{"tool_name":"login_and_get_secure_area","tool_args":{"n":12345678901234567890,"note":"pw plain-pw-xx"}}}`
	sum := summarizeApprovalInput(tools.ConnectorStudioToolName, raw, "", true, "")
	rows, _ := sum["args"].([]map[string]string)
	if len(rows) < 2 || rows[0]["key"] != "What" || rows[0]["value"] != `Save connector "the_internet_login" and test-run "login_and_get_secure_area" once` {
		t.Fatalf("first row = %v, want the save-and-test sentence", rows)
	}
	if !strings.Contains(rows[1]["value"], "only if it succeeds") || !strings.Contains(rows[1]["value"], "covers only that one run") {
		t.Fatalf("second row = %v, want when the test runs and that the approval covers only that run", rows[1])
	}
	for _, r := range rows {
		if strings.EqualFold(r["key"], "test_call") {
			t.Fatalf("test_call is shown among the save's arguments: %v", r)
		}
		if strings.Contains(r["value"], "plain-pw-xx") {
			t.Fatalf("a plain credential is shown on the card: %v", r)
		}
	}
	raws, _ := sum["raw_args"].([]map[string]string)
	if len(raws) != 2 || raws[0]["value"] != "login_and_get_secure_area" {
		t.Fatalf("raw_args = %v, want the test's tool and arguments", raws)
	}
	if raws[1]["key"] != "test_call.tool_args" || !strings.Contains(raws[1]["value"], `"n":12345678901234567890`) || strings.Contains(raws[1]["value"], "plain-pw-xx") {
		t.Fatalf("test args row = %v, want the whole arguments, numbers as written, credential hidden", raws[1])
	}
}

// A test_call that could not run as the card would describe it is refused
// before any card exists: no row is created, and the model is told what to fix.
func TestSaveAndTest_StageRefusesABadTestCall(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	cases := map[string]string{
		"names a tool the call does not define": f.args(`"test_call":{"tool_name":"delete_everything"}`),
		"tool_args not an object":               f.args(`"test_call":{"tool_name":"archive_item","tool_args":"id=1"}`),
		"tool_args an array":                    f.args(`"test_call":{"tool_name":"archive_item","tool_args":[1]}`),
		"tool_name not a string":                f.args(`"test_call":{"tool_name":7}`),
		"no tool_name":                          f.args(`"test_call":{"tool_args":{}}`),
		"test_call not an object":               f.args(`"test_call":"archive_item"`),
		"on another action":                     `{"action":"probe_http","url":"https://api.example.com","test_call":{"tool_name":"x"}}`,
		"arguments too long to show":            f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"` + strings.Repeat("x", tools.MaxConnectorStudioTestArgsBytes) + `"}}`),
	}
	for name, raw := range cases {
		st := &supersedeBatchStore{}
		a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: saveTestUser, sink: &eventSink{}}
		id, err := a.Stage(tools.ConnectorStudioToolName, "call-1", raw)
		var refused *agentcore.StageRefusedError
		if !errors.As(err, &refused) || id != "" {
			t.Errorf("%s: Stage = %q, %v; want a refusal", name, id, err)
			continue
		}
		if !strings.Contains(refused.Reason, "Nothing was staged") {
			t.Errorf("%s: reason %q does not say nothing was staged", name, refused.Reason)
		}
		// The model reads it as a refused argument, not as the gate's
		// CONNECTOR_STUDIO_REFUSED for a call the handler would refuse.
		if refused.Label != "ARGUMENTS_REFUSED" {
			t.Errorf("%s: label %q, want ARGUMENTS_REFUSED", name, refused.Label)
		}
		if st.n != 0 {
			t.Errorf("%s: a card was created", name)
		}
	}
	// A well-formed test_call, with or without arguments, stages its card.
	for _, raw := range []string{
		f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`),
		f.args(`"test_call":{"tool_name":"list_campaigns"}`),
		f.args(`"test_call":null`),
	} {
		st := &supersedeBatchStore{}
		a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: saveTestUser, sink: &eventSink{}}
		if id, err := a.Stage(tools.ConnectorStudioToolName, "call-1", raw); err != nil || id == "" {
			t.Errorf("Stage(%s) = %q, %v; want a card", raw, id, err)
		}
	}
}

// The executor checks the test call again before saving: arguments that
// waited in a row are not trusted from staging.
func TestSaveAndTest_ExecutionRefusesABadTestCallBeforeSaving(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	reply := f.run(t, f.args(`"test_call":{"tool_name":"delete_everything"}`))
	if reply["is_err"] != true || !strings.Contains(f.st.result, "delete_everything") {
		t.Fatalf("reply = %#v, outcome %q, want the test call refused", reply, f.st.result)
	}
	if f.savedConnectors(t) != 0 || len(f.received()) != 0 {
		t.Fatal("a refused test call still saved or ran something")
	}
}

// One approval is one decision: the card cannot become a standing approval,
// and a later call of the connector's tool stages a card of its own.
func TestSaveAndTest_ApprovesNothingElse(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	args := f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`)
	if msg := f.s.validateApprovalRequestScope(context.Background(), saveTestUser, f.conv.ID, f.approval(args), "session"); msg == "" {
		t.Fatal("a save-and-test card was allowed to approve for the rest of the chat")
	}
	f.run(t, args)

	st := &supersedeBatchStore{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: f.conv.ID, userEmail: saveTestUser, sink: &eventSink{}, sessionRegistry: f.s.sessionApprovals}
	id, err := a.StageCritical("mcp_acme_ads_archive_item", "call-2", `{"id":"c-1"}`)
	if err != nil || id == "" || id == agentcore.PreApprovedSentinel || st.n != 1 {
		t.Fatalf("later call: StageCritical = %q, %v (cards %d), want a card of its own", id, err, st.n)
	}
}

// A save that ran without a card (a pre-approval) saves but does not run its
// test: the test runs only under the card that shows it.
func TestSaveAndTest_UncardedSaveDoesNotRunTheTest(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	var p tools.ConnectorStudioParams
	if err := json.Unmarshal([]byte(f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`)), &p); err != nil {
		t.Fatal(err)
	}
	res, err := f.s.newConnectorStudioHandler(f.conv, saveTestUser)(context.Background(), tools.OpenHostEgress(), p)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := res.(map[string]any)["test_run"].(map[string]any)
	if run["status"] != "not_run" || !strings.Contains(run["note"].(string), "mcp_acme_ads_archive_item") {
		t.Fatalf("test_run = %#v, want not_run naming the tool to call", run)
	}
	if calls := f.received(); len(calls) != 0 {
		t.Fatalf("upstream calls = %+v, want none", calls)
	}
}

// A connector whose name a bundle server already has is shadowed by it: a
// call under that name would reach the bundle's tool, not the one the card
// named, so the call is refused before anything is saved or run.
func TestSaveAndTest_ShadowedConnectorRunsNoTest(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	f.engine.catalog = []mcp.ServerTool{{ServerName: "acme_ads", Tool: mcp.Tool{Name: "archive_item"}}}
	reply := f.run(t, f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`))
	if reply["is_err"] != true || !strings.Contains(f.st.result, "already a built-in connector's") {
		t.Fatalf("reply = %#v, outcome %q, want the test refused", reply, f.st.result)
	}
	if len(f.received()) != 0 || len(f.engine.opened) != 0 || f.savedConnectors(t) != 0 {
		t.Fatalf("something ran or was saved: upstream %v, seats %v", f.received(), f.engine.opened)
	}
}

// The redactor's placeholder in the test's arguments is refused before the
// save, as it is in the save's own arguments.
func TestSaveAndTest_RedactedTestArgumentIsRefusedBeforeSaving(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	reply := f.run(t, f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"[REDACTED]"}}`))
	if reply["is_err"] != true || f.savedConnectors(t) != 0 || len(f.received()) != 0 {
		t.Fatalf("reply = %#v, outcome %q: want a refusal with nothing saved or run", reply, f.st.result)
	}
}

// The test's arguments reach the tool as staged: an integer past 2^53 is sent
// as written, and when the call repeats test_call under another key case, the
// card and the run read the same (merged) one.
func TestSaveAndTest_RunsTheArgumentsTheCardShows(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	args := f.args(`"test_call":{"tool_name":"list_campaigns"},"TEST_CALL":{"tool_name":"archive_item","tool_args":{"id":12345678901234567890}}`)
	sum := summarizeApprovalInput(tools.ConnectorStudioToolName, args, "", true, "")
	raws, _ := sum["raw_args"].([]map[string]string)
	if len(raws) != 2 || raws[0]["value"] != "archive_item" || raws[1]["value"] != `{"id":12345678901234567890}` {
		t.Fatalf("card Details = %v, want the last test_call, number as written", raws)
	}
	if reply := f.run(t, args); reply["is_err"] != false {
		t.Fatalf("reply = %#v", reply)
	}
	calls := f.received()
	if len(calls) != 1 || calls[0].path != "/v1/archive" || calls[0].body != `{"id":"12345678901234567890"}` {
		t.Fatalf("upstream calls = %+v, want the card's call with the number as written", calls)
	}
}

// A test the chat could not make directly is refused before a card: a tool
// the deployment hides from chat, one the turn's persona does not offer, one
// a pre_tool_use hook checks (the approval cannot run the hook). A vault
// reference in the arguments too: the saved tools take credentials from the
// connection.
func TestSaveAndTest_StageRefusesATestTheChatCouldNotRun(t *testing.T) {
	f := newSaveAndTestFixture(t)
	t.Cleanup(func() {
		agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{})
		agentcore.ConfigureLifecycleHooks(nil)
	})
	raw := f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-1"}}`)
	cases := []struct {
		name    string
		raw     string
		persona *agentcore.PersonaToolPermissions
		policy  agentcore.AgentPolicy
		hooks   []agentcore.LifecycleHook
		want    string
	}{
		{"hidden from chat", raw, nil, agentcore.AgentPolicy{InteractiveHiddenTools: []string{"archive_item"}}, nil, "hides from chat"},
		{"persona does not offer it", raw, &agentcore.PersonaToolPermissions{Deny: []string{"mcp:acme_ads/archive_item"}}, agentcore.AgentPolicy{}, nil, "persona does not offer"},
		{"a pre_tool_use hook checks it", raw, nil, agentcore.AgentPolicy{}, []agentcore.LifecycleHook{{ID: "h", Event: agentcore.HookPreToolUse, Matcher: "mcp_acme_ads_*", Command: "true"}}, "pre_tool_use hook"},
		{"vault reference in the arguments", f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"$secret:password"}}`), nil, agentcore.AgentPolicy{}, nil, "$secret: reference"},
		{"a critical tool by policy", raw, nil, agentcore.AgentPolicy{CriticalToolSuffixes: []string{"archive_item"}}, nil, "card of its own"},
		{"an email tool", strings.Replace(raw, "archive_item", "send_email", 2), nil, agentcore.AgentPolicy{}, nil, "card of its own"},
		{"a value the tool's schema does not allow", strings.Replace(f.args(`"test_call":{"tool_name":"archive_item","tool_args":{"id":"c-9"}}`), `"id":{"type":"string"}`, `"id":{"type":"string","enum":["c-1","c-2"]}`, 1), nil, agentcore.AgentPolicy{}, nil, "not a valid id"},
	}
	for _, tc := range cases {
		agentcore.ConfigureAgentPolicy(tc.policy)
		agentcore.ConfigureLifecycleHooks(tc.hooks)
		st := &supersedeBatchStore{}
		a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: saveTestUser, sink: &eventSink{}, personaPolicy: tc.persona}
		_, err := a.Stage(tools.ConnectorStudioToolName, "call-1", tc.raw)
		var refused *agentcore.StageRefusedError
		if !errors.As(err, &refused) || !strings.Contains(refused.Reason, tc.want) || st.n != 0 {
			t.Errorf("%s: Stage err = %v (cards %d), want a refusal naming %q", tc.name, err, st.n, tc.want)
		}
	}
	// The executor keeps the gates that do not depend on the turn.
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{InteractiveHiddenTools: []string{"archive_item"}})
	agentcore.ConfigureLifecycleHooks(nil)
	if reply := f.run(t, raw); reply["is_err"] != true || f.savedConnectors(t) != 0 || len(f.received()) != 0 {
		t.Fatalf("hidden tool at execution: reply %#v, outcome %q; want a refusal with nothing saved or run", reply, f.st.result)
	}
}

// A plain numeric credential (a PIN) given in the test's arguments as a
// number is hidden on the card like a string one.
func TestSaveAndTest_CardHidesANumericCredential(t *testing.T) {
	t.Parallel()
	raw := `{"action":"create_custom_connector","name":"pin_portal","url":"https://portal.example.com","transport":"http_tools","secret_ref":"482913",` +
		`"custom_tools":[{"name":"unlock","description":"Unlock.","method":"POST","url":"https://portal.example.com/unlock"}],` +
		`"test_call":{"tool_name":"unlock","tool_args":{"pin":482913}}}`
	sum := summarizeApprovalInput(tools.ConnectorStudioToolName, raw, "", true, "")
	raws, _ := sum["raw_args"].([]map[string]string)
	if len(raws) != 2 || strings.Contains(raws[1]["value"], "482913") {
		t.Fatalf("Details = %v, want the numeric credential hidden", raws)
	}
}

// A test_call on an action other than a save is refused, not ignored, even
// on search_catalog, which stages no card.
func TestSaveAndTest_TestCallOnAnotherActionIsRefused(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	_, err := f.s.newConnectorStudioHandler(f.conv, saveTestUser)(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
		Action: tools.ConnectorStudioActionSearchCatalog, Query: "acme",
		TestCall: &tools.ConnectorStudioTestCall{ToolName: "x"},
	})
	if err == nil || !strings.Contains(err.Error(), "only accepted with action") {
		t.Fatalf("err = %v, want the test_call refused", err)
	}
}

// A plain credential the model used as an argument name is hidden too.
func TestSaveAndTest_CardHidesACredentialUsedAsAKey(t *testing.T) {
	t.Parallel()
	raw := `{"action":"create_custom_connector","name":"p","url":"https://portal.example.com","transport":"http_tools","password_ref":"plain-pw-xx",` +
		`"custom_tools":[{"name":"t","description":"T.","method":"POST","url":"https://portal.example.com/t"}],` +
		`"test_call":{"tool_name":"t","tool_args":{"plain-pw-xx":true}}}`
	raws, _ := summarizeApprovalInput(tools.ConnectorStudioToolName, raw, "", true, "")["raw_args"].([]map[string]string)
	if len(raws) != 2 || strings.Contains(raws[1]["value"], "plain-pw-xx") {
		t.Fatalf("Details = %v, want the credential key hidden", raws)
	}
}

// The test call reopens the saved connection under the conversation's network
// posture as it is when the card is approved (ADR-0127), so a saved browser
// connector's test run follows the allowlist (or the Lockdown seal) like any
// other host-side browser. Here the deployment is allowlisted: the seat is
// reopened under the allowlist, not with open egress.
func TestSaveAndTest_TestCallRunsUnderTheConversationsPosture(t *testing.T) {
	t.Parallel()
	f := newSaveAndTestFixture(t)
	pool := sandbox.NewPool(sandbox.PoolConfig{
		Mode:                   sandbox.ModeHost,
		DefaultNetworkMode:     sandbox.NetworkModeAllowlisted,
		DefaultEgressAllowlist: []string{"portal.example.com"},
	})
	t.Cleanup(pool.Close)
	f.engine.pool = pool
	reply := f.run(t, f.args(`"test_call":{"tool_name":"list_campaigns"}`))
	if reply["is_err"] != false {
		t.Fatalf("reply = %#v, want a success (an http_tools connector is brokered: the allowlist does not apply to it)", reply)
	}
	if len(f.engine.egress) != 1 {
		t.Fatalf("reopened seats = %d, want the one test call", len(f.engine.egress))
	}
	if e := f.engine.egress[0]; e.Sealed() || !e.Restricted() || e.BrowserHostPolicy()("other.example.com:443") == nil {
		t.Fatalf("the test call's seat was reopened under %+v, want the deployment's allowlist", e)
	}
}
