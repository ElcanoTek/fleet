package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// precheckStore stages cards like stageStore and lists the conversation's
// waiting cards from pending.
type precheckStore struct {
	stageStore
	pending []store.Approval
}

func (s *precheckStore) ListPendingApprovals(context.Context, string, string) ([]store.Approval, error) {
	return s.pending, nil
}

const precheckUser = "builder@example.com"

// newPrecheckStager is a turn stager wired as newTurnStager wires it, for a
// user with two saved custom connectors: a Playwright one whose login tool
// types and clicks, and an HTTP one with a POST tool. extra seats are saved
// beside them.
func newPrecheckStager(t *testing.T, extra ...store.RemoteMCPServer) (*approvalStager, *precheckStore, *Server) {
	t.Helper()
	mem := newMemRemoteMCPStore()
	for _, in := range []store.RemoteMCPServerInput{
		{UserEmail: precheckUser, Name: "acme_portal", URL: "https://portal.acme.example", Transport: store.RemoteMCPTransportPlaywright, Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
			CustomTools: []store.CustomConnectorTool{
				{Name: "login", URL: "https://portal.acme.example/login", Steps: []store.CustomConnectorStep{{Action: "goto"}, {Action: "fill", Selector: "#user", Value: "{{USERNAME}}"}, {Action: "click", Selector: "#go"}}},
				{Name: "read_dashboard", Steps: []store.CustomConnectorStep{{Action: "goto"}, {Action: "extract", Selector: "main", Mode: "text"}}},
			}},
		{UserEmail: precheckUser, Name: "acme_api", URL: "https://api.acme.example", Transport: store.RemoteMCPTransportHTTPTools, Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
			CustomTools: []store.CustomConnectorTool{
				{Name: "archive_item", Method: "post", URL: "https://api.acme.example/archive"},
				{Name: "list_items", URL: "https://api.acme.example/items"},
			}},
	} {
		if _, err := mem.CreateRemoteMCPServer(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	for i := range extra {
		row := extra[i]
		if row.IsDefault { // one default seat per name, as the store keeps it
			for _, other := range mem.servers {
				if other.Name == row.Name {
					other.IsDefault = false
				}
			}
		}
		mem.servers[row.ID] = &row
	}
	st := &precheckStore{}
	s := &Server{store: st, remoteMCP: remotemcp.NewService(mem, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})}
	a := &approvalStager{
		ctx: context.Background(), store: st, conversationID: "c1", userEmail: precheckUser, sink: &eventSink{},
		connectorStudioRefusal: func(c context.Context, p tools.ConnectorStudioParams, kept map[string]bool) error {
			return s.connectorStudioCertainRefusal(c, precheckUser, "c1", p, kept)
		},
	}
	return a, st, s
}

// workSeat is a second, labeled acme_portal seat whose login tool only reads.
func workSeat(isDefault bool, steps ...store.CustomConnectorStep) store.RemoteMCPServer {
	if len(steps) == 0 {
		steps = []store.CustomConnectorStep{{Action: "goto"}, {Action: "extract", Selector: "main"}}
	}
	return store.RemoteMCPServer{ID: "srv-acme_portal-work", UserEmail: precheckUser, Name: "acme_portal", Account: "work", IsDefault: isDefault,
		URL: "https://portal.acme.example", Transport: store.RemoteMCPTransportPlaywright, Status: store.RemoteMCPStatusConnected, AuthKind: store.RemoteMCPAuthOpen,
		CustomTools: []store.CustomConnectorTool{{Name: "login", Steps: steps}}}
}

// test_custom_tool for a saved tool that types and clicks is refused when the
// call is staged, not after the user approves it: test_custom_tool would refuse
// it on execution whatever they decided. Live 2026-12-01 the user approved
// such a card and it then failed. The refusal names the call to make instead
// and does not claim a card exists.
func TestStageRefusesTestCustomToolForAMutatingToolBeforeACard(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ raw, want string }{
		{`{"action":"test_custom_tool","name":"acme_portal","tool_name":"login"}`, "call mcp_acme_portal_login directly"},
		{`{"action":"verify_tool","name":"acme_portal","tool_name":"mcp_acme_portal_login"}`, "call mcp_acme_portal_login directly"},
		{`{"action":"test_custom_tool","name":"acme_api","tool_name":"archive_item"}`, `"archive_item" uses HTTP POST`},
	} {
		a, st, _ := newPrecheckStager(t)
		id, err := a.Stage(tools.ConnectorStudioToolName, "call-1", tc.raw)
		var refused *agentcore.StageRefusedError
		if !errors.As(err, &refused) || id != "" {
			t.Fatalf("%s: Stage = %q, %v; want a StageRefusedError", tc.raw, id, err)
		}
		if st.created != nil {
			t.Fatalf("%s: a card was staged for a call that cannot run", tc.raw)
		}
		for _, want := range []string{tc.want, "only runs read-only tools", "Do not call test_custom_tool for it again", "goes through its own approval check", "Nothing was staged for approval and nothing ran"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: refusal %q lacks %q", tc.raw, err, want)
			}
		}
	}
}

// Everything the stored connectors do not settle is staged exactly as before:
// a read-only tool, a tool or connector that is not saved yet, a seat whose
// login only reads, and a mutating tool while a card that stays pending
// would update its connector (approved first, it could make the tool
// read-only).
func TestStageStagesTestCustomToolItCannotRuleOut(t *testing.T) {
	t.Parallel()

	const login = `{"action":"test_custom_tool","name":"acme_portal","tool_name":"login"}`
	update := `{"action":"update_connector","name":"ACME_PORTAL","custom_tools":[{"name":"login"}]}`
	for _, tc := range []struct {
		raw     string
		pending []store.Approval
		extra   []store.RemoteMCPServer
	}{
		{raw: `{"action":"test_custom_tool","name":"acme_portal","tool_name":"read_dashboard"}`},
		{raw: `{"action":"test_custom_tool","name":"acme_api","tool_name":"list_items"}`},
		{raw: `{"action":"test_custom_tool","name":"acme_portal","tool_name":"not_saved_yet"}`},
		{raw: `{"action":"test_custom_tool","name":"new_portal","tool_name":"login"}`},
		{raw: `{"action":"test_custom_tool","name":"acme_portal","account":"work","tool_name":"login"}`},
		// Two seats, and the run could mount the one whose login only reads.
		{raw: login, extra: []store.RemoteMCPServer{workSeat(false)}},
		// Another participant's waiting update (a shared connector's owner):
		// this staging does not supersede it.
		{raw: login, pending: []store.Approval{{ID: "ap-1", UserEmail: "owner@example.com", ToolName: tools.ConnectorStudioToolName, Status: "pending", ArgsJSON: update}}},
	} {
		a, st, _ := newPrecheckStager(t, tc.extra...)
		st.pending = tc.pending
		id, err := a.Stage(tools.ConnectorStudioToolName, "call-1", tc.raw)
		if err != nil || id != "ap-new" || st.created == nil {
			t.Fatalf("%s: Stage = %q, %v; want the card staged as before", tc.raw, id, err)
		}
	}

	// An update this turn staged stays pending beside the test card, so the
	// test is staged too.
	a, st, _ := newPrecheckStager(t)
	if _, err := a.Stage(tools.ConnectorStudioToolName, "call-1", update); err != nil {
		t.Fatal(err)
	}
	st.pending = []store.Approval{*st.created}
	st.created = nil
	if id, err := a.Stage(tools.ConnectorStudioToolName, "call-2", login); err != nil || st.created == nil {
		t.Fatalf("test after this turn's update: Stage = %q, %v; want a card", id, err)
	}
}

// An update card the user left waiting in an earlier turn does not keep the
// test on a card: staging the test would supersede it, so the test could only
// fail. The refusal leaves that card as it was, so it says the answer reads
// the tool as saved now and names both ways forward: approve that update and
// test again, or call the tool directly. It does not tell the model never to
// test the tool again, since the update may make it read-only.
func TestStageRefusesTestCustomToolDespiteAnEarlierTurnUpdate(t *testing.T) {
	t.Parallel()

	a, st, _ := newPrecheckStager(t)
	st.pending = []store.Approval{{ID: "ap-old", UserEmail: precheckUser, ToolName: tools.ConnectorStudioToolName, Status: "pending",
		ArgsJSON: `{"action":"update_connector","name":"acme_portal","custom_tools":[{"name":"login"}]}`}}
	_, err := a.Stage(tools.ConnectorStudioToolName, "call-1", `{"action":"test_custom_tool","name":"acme_portal","tool_name":"login"}`)
	var refused *agentcore.StageRefusedError
	if !errors.As(err, &refused) || st.created != nil {
		t.Fatalf("Stage err = %v (card staged: %v); want a refusal", err, st.created != nil)
	}
	for _, want := range []string{
		`as connector "acme_portal" is saved now`,
		`An earlier change to connector "acme_portal" is still waiting for the user's approval`,
		"ask the user to approve that change first, then call test_custom_tool again",
		"otherwise call mcp_acme_portal_login directly",
		"Nothing was staged for approval and nothing ran",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "Do not call test_custom_tool for it again") {
		t.Fatalf("refusal %q forbids a test the waiting update may make possible", err)
	}

	// The same user's earlier card for another connector changes nothing here.
	a, st, _ = newPrecheckStager(t)
	st.pending = []store.Approval{{ID: "ap-old", UserEmail: precheckUser, ToolName: tools.ConnectorStudioToolName, Status: "pending",
		ArgsJSON: `{"action":"update_connector","name":"acme_api","custom_tools":[{"name":"list_items"}]}`}}
	_, err = a.Stage(tools.ConnectorStudioToolName, "call-1", `{"action":"test_custom_tool","name":"acme_portal","tool_name":"login"}`)
	if err == nil || !strings.Contains(err.Error(), "Do not call test_custom_tool for it again") || strings.Contains(err.Error(), "An earlier change") {
		t.Fatalf("refusal %v; want the plain refusal", err)
	}
}

// With several seats that all refuse, the refusal names the seat an unpinned
// run mounts (the default one), so the tool it says to call exists.
func TestTestCustomToolRefusalNamesTheMountedSeat(t *testing.T) {
	t.Parallel()

	clicks := store.CustomConnectorStep{Action: "click", Selector: "#go"}
	a, _, _ := newPrecheckStager(t, workSeat(true, clicks))
	_, err := a.Stage(tools.ConnectorStudioToolName, "call-1", `{"action":"test_custom_tool","name":"acme_portal","tool_name":"login"}`)
	if err == nil || !strings.Contains(err.Error(), "call mcp_acme_portal_work_login directly") {
		t.Fatalf("refusal %v does not name the default seat's tool", err)
	}
}

// The handler refuses the same Playwright tool on execution, with the same
// words: the stage-time refusal only moves that answer earlier.
func TestTestCustomToolHandlerRefusesTheSameTool(t *testing.T) {
	t.Parallel()

	_, _, s := newPrecheckStager(t)
	_, err := s.connectorStudioTestCustomTool(context.Background(), tools.OpenHostEgress(), precheckUser, tools.ConnectorStudioParams{Action: tools.ConnectorStudioActionTestCustomTool, Name: "acme_portal", ToolName: "login"})
	if err == nil || !strings.Contains(err.Error(), "call mcp_acme_portal_login directly") {
		t.Fatalf("handler err = %v; want the test_custom_tool refusal", err)
	}
}

// The other refusals the handler gives from the arguments and the server's
// configuration alone are moved before the card too, with the handler's own
// wording; the ones that depend on state that can change while a card waits
// are not.
func TestStageRefusesCertainConnectorStudioRefusalsBeforeACard(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ raw, want string }{
		{`{"action":"probe_http","url":"https://api.acme.example/items","method":"POST"}`, "only supports read-only GET or HEAD"},
		{`{"action":"probe_http","url":"http://api.acme.example/items"}`, "invalid url"},
		{`{"action":"probe_browser","url":"ftp://portal.acme.example","steps":[{"action":"click","selector":"#go"}]}`, "unsupported URL scheme"},
		{`{"action":"start_copilot_session","url":"https://user:pw@portal.acme.example"}`, "must not embed userinfo"},
		{`{"action":"create_custom_connector","name":"acme_x","url":"https://x.example"}`, errNoCustomTools.Error()},
		{`{"action":"create_custom_connector","name":"acme_x","transport":"grpc","custom_tools":[{"name":"a"}]}`, "transport must be"},
		{`{"action":"test_custom_tool","name":"acme_portal"}`, errTestCustomToolArgs.Error()},
		{`{"action":"probe_http","url":"https://api.acme.example/items","headers":{"X-Key":"[REDACTED]"}}`, tools.ErrRedactionMarkerArgument.Error()},
		// The vault holds no such field (connector_studio_secret_precheck_test.go has the rest).
		{`{"action":"probe_http","url":"https://api.acme.example/items","secret_ref":"$secret:api_key"}`, `no vaulted secret from the "api_key" field`},
	} {
		a, st, _ := newPrecheckStager(t)
		_, err := a.Stage(tools.ConnectorStudioToolName, "call-1", tc.raw)
		var refused *agentcore.StageRefusedError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), tc.want) || st.created != nil {
			t.Fatalf("%s: Stage err = %v (card staged: %v); want a refusal containing %q", tc.raw, err, st.created != nil, tc.want)
		}
	}

	for _, raw := range []string{
		`{"action":"probe_browser","session_id":"sess-1","steps":[{"action":"click","selector":"#go"}]}`, // the live session is the handler's to check
		`{"action":"create_custom_connector","name":"acme_x","share_scope":"everyone","custom_tools":[{"name":"a","url":"https://x.example"}]}`,
		`{"action":"connect_mcp","name":"slack","url":"https://mcp.slack.com/mcp"}`,
	} {
		a, st, _ := newPrecheckStager(t)
		if id, err := a.Stage(tools.ConnectorStudioToolName, "call-1", raw); err != nil || id != "ap-new" || st.created == nil {
			t.Fatalf("%s: Stage = %q, %v; want the card staged as before", raw, id, err)
		}
	}
}

// With remote MCP off, the actions that need it are refused at once.
func TestStageRefusesConnectorActionsWhenRemoteMCPIsOff(t *testing.T) {
	t.Parallel()

	s := &Server{}
	for _, tc := range []struct{ raw, want string }{
		{`{"action":"connect_mcp","name":"slack","url":"https://mcp.slack.com/mcp"}`, errRemoteMCPNotConfigured.Error()},
		{`{"action":"create_custom_connector","name":"a","custom_tools":[{"name":"t"}]}`, errCustomConnectorsOff.Error()},
		{`{"action":"test_custom_tool","name":"a","tool_name":"t"}`, errRemoteMCPNotConfigured.Error()},
	} {
		st := &precheckStore{}
		a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{},
			connectorStudioRefusal: func(c context.Context, p tools.ConnectorStudioParams, kept map[string]bool) error {
				return s.connectorStudioCertainRefusal(c, "u@e.com", "c1", p, kept)
			}}
		if _, err := a.Stage(tools.ConnectorStudioToolName, "call-1", tc.raw); err == nil || !strings.Contains(err.Error(), tc.want) || st.created != nil {
			t.Fatalf("%s: Stage err = %v; want %q and no card", tc.raw, err, tc.want)
		}
	}
}
