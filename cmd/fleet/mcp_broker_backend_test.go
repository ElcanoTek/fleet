package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/connstatus"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/mcpbroker"
	"github.com/ElcanoTek/fleet/internal/ms365mcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

const brokerScopeServerScript = `
import json, os, sys
def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n"); sys.stdout.flush()
for line in sys.stdin:
    if not line.strip():
        continue
    req = json.loads(line)
    rid, method = req.get("id"), req.get("method")
    if method == "initialize":
        send({"jsonrpc":"2.0","id":rid,"result":{"capabilities":{}}})
    elif method == "tools/list":
        send({"jsonrpc":"2.0","id":rid,"result":{"tools":[
            {"name":"identity","description":"test identity",
             "inputSchema":{"type":"object","properties":{}}}]}})
    elif method == "tools/call":
        text = "|".join([
            os.environ.get("TEST_SCOPE_TOKEN", "<unset>"),
            os.environ.get("TEST_TASK_ID", "<unset>"),
            os.environ.get("TEST_WORKSPACE", "<unset>"),
        ])
        send({"jsonrpc":"2.0","id":rid,"result":{"content":[{"type":"text","text":text}]}})
    elif rid is not None:
        send({"jsonrpc":"2.0","id":rid,"result":{}})
`

func newBrokerBackendForScopeTest(t *testing.T) *brokerBackend {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
	client := mcp.NewClient()
	return &brokerBackend{
		MCPBroker: agentcore.NewLocalMCPBroker(client),
		client:    client,
		bases: map[string]agentcore.MCPServerBase{
			"acct": {
				Command: "python3",
				Args:    []string{"-u", "-c", brokerScopeServerScript},
				BaseEnv: map[string]string{
					"TEST_SCOPE_TOKEN": "default-seat",
					"TEST_TASK_ID":     "${FLEET_TASK_ID}",
					"TEST_WORKSPACE":   "${FLEET_WORKSPACE}",
				},
			},
		},
		enabled: map[string]bool{"acct": true},
		scopes:  make(map[string]*brokerScope),
	}
}

func TestBrokerBackend_ScopeOwnsAccountTaskAndWorkspace(t *testing.T) {
	b := newBrokerBackendForScopeTest(t)
	t.Cleanup(func() { _ = b.Close() })
	t.Setenv("TEST_SCOPE_TOKEN_CLIENT_A", "account-a-token")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	id, tools, _, err := b.OpenScope(ctx, mcpbroker.ScopeSpec{
		Selection: []mcpbroker.ScopeChoice{{Server: "acct", Account: "client_a"}},
		TaskID:    "task-7",
		Workspace: "/tmp/fleet-scope-workspace",
	})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	if id == "" {
		t.Fatal("OpenScope returned an empty ID")
	}
	if len(tools) != 1 || tools[0].Server != "acct_client_a" || tools[0].Tool != "identity" {
		t.Fatalf("tools = %+v, want account-variant catalog", tools)
	}

	text, isErr, err := b.CallMCPInScope(ctx, id, "acct_client_a", "identity", nil)
	if err != nil || isErr {
		t.Fatalf("CallMCPInScope = (%q, %v, %v)", text, isErr, err)
	}
	if strings.TrimSpace(text) != "account-a-token|task-7|/tmp/fleet-scope-workspace" {
		t.Fatalf("identity = %q, want account/task/workspace scoped values", text)
	}

	if err := b.CloseScope(ctx, id); err != nil {
		t.Fatalf("CloseScope: %v", err)
	}
	if err := b.CloseScope(ctx, id); err != nil {
		t.Fatalf("idempotent CloseScope: %v", err)
	}
	_, _, err = b.CallMCPInScope(ctx, id, "acct_client_a", "identity", nil)
	if err == nil || !strings.Contains(err.Error(), "unknown scope") {
		t.Fatalf("call after close = %v, want unknown-scope error", err)
	}
}

func TestBrokerBackend_OpenScopeRefusesUnknownServer(t *testing.T) {
	t.Parallel()

	b := newBrokerBackendForScopeTest(t)
	t.Cleanup(func() { _ = b.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, _, _, err := b.OpenScope(ctx, mcpbroker.ScopeSpec{
		Selection: []mcpbroker.ScopeChoice{{Server: "missing"}},
	})
	if err == nil {
		t.Fatal("OpenScope accepted an unknown server")
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.scopes) != 0 {
		t.Fatalf("failed open leaked %d scope(s)", len(b.scopes))
	}
}

func TestBrokerBackend_RemoteScopeFailsWhenDisabled(t *testing.T) {
	t.Parallel()

	b := newBrokerBackendForScopeTest(t)
	t.Cleanup(func() { _ = b.Close() })
	_, _, _, err := b.OpenScope(context.Background(), mcpbroker.ScopeSpec{
		Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com"},
	})
	if err == nil || err.Error() != "remote MCP OAuth is not configured in broker" {
		t.Fatalf("OpenScope error = %v, want explicit disabled error", err)
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.scopes) != 0 {
		t.Fatalf("disabled remote open leaked %d scope(s)", len(b.scopes))
	}
}

type brokerRemoteResolver struct {
	conns    []agent.RemoteMCPConn
	listErr  error
	token    string
	tokenErr error
	mu       sync.Mutex // mounts run concurrently
	asked    []string
}

func (r *brokerRemoteResolver) ConnectedServersForUser(context.Context, string) ([]agent.RemoteMCPConn, error) {
	return append([]agent.RemoteMCPConn(nil), r.conns...), r.listErr
}

func (r *brokerRemoteResolver) AcquireTokenByID(_ context.Context, _, id string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, id)
	return r.token, r.tokenErr
}

func (*brokerRemoteResolver) SafeHTTPClient() *http.Client         { return http.DefaultClient }
func (*brokerRemoteResolver) MCPDataPlaneHTTPClient() *http.Client { return http.DefaultClient }

func TestBrokerBackend_RemoteScopeOwnsCredentialedClient(t *testing.T) {
	t.Parallel()

	const token = "test-remote-bearer"
	var sawBearer atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") == "Bearer "+token {
			sawBearer.Store(true)
		}
		body, _ := io.ReadAll(req.Body)
		var rpc struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(body, &rpc); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(rpc.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := map[string]any{}
		switch rpc.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "echo", "inputSchema": map[string]any{"type": "object"}}, {"name": "boom", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			var params struct {
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.Unmarshal(body, &params)
			if params.Params.Name == "boom" {
				// A vendor refusing a call over its arguments, Stripe-style.
				http.Error(w, `{"error":{"message":"Missing required parameter: stripe_context"}}`, http.StatusUnprocessableEntity)
				return
			}
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "remote-ok"}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
	}))
	t.Cleanup(srv.Close)

	b := newBrokerBackendForScopeTest(t)
	b.remoteMCP = &brokerRemoteResolver{
		conns: []agent.RemoteMCPConn{{ID: "remote-id", Name: "remote", URL: srv.URL}},
		token: token,
	}
	t.Cleanup(func() { _ = b.Close() })

	id, tools, skipped, err := b.OpenScope(context.Background(), mcpbroker.ScopeSpec{
		Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com"},
	})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	names := map[string]bool{}
	for _, tl := range tools {
		if tl.Server == "remote" {
			names[tl.Tool] = true
		}
	}
	if len(tools) != 2 || !names["echo"] || !names["boom"] {
		t.Fatalf("tools = %+v, want remote.echo and remote.boom", tools)
	}
	// A hosted vendor's 4xx answer is marked so the broker may pass it
	// (ADR-0075); the vendor's wording survives inside the marker.
	if _, _, cerr := b.CallMCPInScope(context.Background(), id, "remote", "boom", nil); cerr == nil {
		t.Fatal("boom should fail")
	} else {
		var hosted *mcpbroker.HostedCallError
		var hs *mcp.HTTPStatusError
		if !errors.As(cerr, &hosted) || !errors.As(cerr, &hs) || hs.StatusCode != 422 || !strings.Contains(cerr.Error(), "stripe_context") {
			t.Fatalf("remote-scope call error = %v (%T); want a HostedCallError wrapping the vendor's 422", cerr, cerr)
		}
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v", skipped)
	}
	publicMetadata, err := json.Marshal(struct {
		Tools   []mcpbroker.ToolDescriptor
		Skipped []mcpbroker.SkippedServer
	}{Tools: tools, Skipped: skipped})
	if err != nil {
		t.Fatalf("marshal public metadata: %v", err)
	}
	if strings.Contains(string(publicMetadata), token) {
		t.Fatal("remote bearer reached public scope metadata")
	}
	text, isErr, err := b.CallMCPInScope(context.Background(), id, "remote", "echo", nil)
	if err != nil || isErr || strings.TrimSpace(text) != "remote-ok" {
		t.Fatalf("CallMCPInScope = (%q, %v, %v)", text, isErr, err)
	}
	if !sawBearer.Load() {
		t.Fatal("child-owned remote client did not attach its bearer")
	}
	if err := b.CloseScope(context.Background(), id); err != nil {
		t.Fatalf("CloseScope: %v", err)
	}
}

func TestBrokerBackend_RemoteScopePreservesFilterAndSkippedSemantics(t *testing.T) {
	t.Parallel()

	b := newBrokerBackendForScopeTest(t)
	resolver := &brokerRemoteResolver{
		conns:    []agent.RemoteMCPConn{{ID: "dead-id", Name: "dead", URL: "https://dead.example.com"}},
		tokenErr: errors.New("needs reauth"),
	}
	b.remoteMCP = resolver
	t.Cleanup(func() { _ = b.Close() })

	// Interactive explicit-none: no connection or token attempt, but the scope
	// still opens so its lifecycle is identical to a populated remote overlay.
	id, tools, skipped, err := b.OpenScope(context.Background(), mcpbroker.ScopeSpec{
		Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com", FilterEnabled: true},
	})
	if err != nil || len(tools) != 0 || len(skipped) != 0 || len(resolver.asked) != 0 {
		t.Fatalf("filtered empty scope = (tools=%v skipped=%v asked=%v err=%v)", tools, skipped, resolver.asked, err)
	}
	if err := b.CloseScope(context.Background(), id); err != nil {
		t.Fatalf("CloseScope: %v", err)
	}

	// Scheduled all-connected: the unavailable token is attempted and its public
	// server name is surfaced, while the underlying error remains child-side.
	_, tools, skipped, err = b.OpenScope(context.Background(), mcpbroker.ScopeSpec{
		Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com"},
	})
	if err != nil || len(tools) != 0 || len(skipped) != 1 || skipped[0].Name != "dead" {
		t.Fatalf("all-connected scope = (tools=%v skipped=%v err=%v)", tools, skipped, err)
	}
	// The reason class crosses with the name (F10): a token failure that is
	// not the store's needs-reauth sentinel is "unreachable", never "reconnect".
	if skipped[0].Reason != agent.SkipReasonUnknown {
		t.Fatalf("skipped reason = %q, want %q (a non-sentinel token error says nothing about the login)", skipped[0].Reason, agent.SkipReasonUnknown)
	}
	if skipped[0].Server != "dead" {
		t.Fatalf("skipped server = %q, want the connection behind the skip (#1656)", skipped[0].Server)
	}
	if len(resolver.asked) != 1 || resolver.asked[0] != "dead-id" {
		t.Fatalf("token attempts = %v, want [dead-id]", resolver.asked)
	}
}

func TestBrokerBackend_RemoteScopeErrorIsValueFree(t *testing.T) {
	t.Parallel()

	b := newBrokerBackendForScopeTest(t)
	const sensitiveDetail = "database-detail-must-not-cross-broker"
	b.remoteMCP = &brokerRemoteResolver{listErr: errors.New(sensitiveDetail)}
	t.Cleanup(func() { _ = b.Close() })

	_, _, _, err := b.OpenScope(context.Background(), mcpbroker.ScopeSpec{
		Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com"},
	})
	if err == nil || err.Error() != "remote MCP scope unavailable" {
		t.Fatalf("OpenScope error = %v, want value-free remote error", err)
	}
	if strings.Contains(err.Error(), sensitiveDetail) {
		t.Fatal("resolver detail crossed the broker boundary")
	}
}

func TestOpenMCPBrokerRemoteStore(t *testing.T) {
	t.Parallel()

	if st, resolver, err := openMCPBrokerRemoteStore(&config.Config{}); err != nil || st != nil || resolver != nil {
		t.Fatalf("disabled store = (%v, %v, %v), want nils", st, resolver, err)
	}
	t.Run("refuses chat and sched sharing one schema before open", func(t *testing.T) {
		// Two DSNs to one database with no schema each would put both stores
		// in public; the resolved one-database layout gives each its schema.
		const sameDSN = "postgres://db.example.com/shared"
		st, resolver, err := openMCPBrokerRemoteStore(&config.Config{
			DatabaseURL:           sameDSN,
			SchedDatabaseURL:      sameDSN,
			PublicBaseURL:         "https://fleet.example.com",
			MCPOAuthEncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		})
		if err == nil || st != nil || resolver != nil || !strings.Contains(err.Error(), "its own schema") {
			t.Fatalf("shared schema check = (%v, %v, %v), want the distinct-stores refusal", st, resolver, err)
		}
	})

	dsn := fleetdb.New(t).ChatDSN()
	pool := config.DBPoolConfig{
		MaxOpenConns:    2,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
		ConnectTimeout:  5 * time.Second,
	}
	st, resolver, err := openMCPBrokerRemoteStore(&config.Config{
		DatabaseURL:           dsn,
		ChatDBPool:            pool,
		PublicBaseURL:         "https://fleet.example.com",
		MCPOAuthEncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatalf("openMCPBrokerRemoteStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if resolver == nil || !st.RemoteMCPEncryptionEnabled() {
		t.Fatal("enabled broker store did not install the remote resolver and cipher")
	}
	if got := st.PoolStats().MaxOpenConnections; got != pool.MaxOpenConns {
		t.Fatalf("broker store max connections = %d, want %d", got, pool.MaxOpenConns)
	}
}

func TestMCPBrokerRemoteConfigured(t *testing.T) {
	for _, prefix := range []string{"FLEET_", "CHAT_", "CUTLASS_"} {
		t.Setenv(prefix+"MCP_OAUTH_ENCRYPTION_KEY", "")
		t.Setenv(prefix+"PUBLIC_BASE_URL", "")
	}
	if mcpBrokerRemoteConfigured() {
		t.Fatal("empty remote environment reported configured")
	}
	t.Setenv("FLEET_MCP_OAUTH_ENCRYPTION_KEY", "configured-placeholder")
	if mcpBrokerRemoteConfigured() {
		t.Fatal("encryption key without public base URL reported configured")
	}
	// The removed CHAT_ spelling (ADR-0106) does not count: config.Load
	// does not read it either.
	t.Setenv("CHAT_PUBLIC_BASE_URL", "https://fleet.example.com")
	if mcpBrokerRemoteConfigured() {
		t.Fatal("a removed CHAT_ base URL spelling reported configured")
	}
	t.Setenv("FLEET_PUBLIC_BASE_URL", "https://fleet.example.com")
	if !mcpBrokerRemoteConfigured() {
		t.Fatal("complete canonical remote environment reported disabled")
	}
}

func TestBrokerBackend_CloseReapsOutstandingScopes(t *testing.T) {
	t.Parallel()

	b := newBrokerBackendForScopeTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	id, _, _, err := b.OpenScope(ctx, mcpbroker.ScopeSpec{
		Selection: []mcpbroker.ScopeChoice{{Server: "acct"}},
	})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	b.mu.RLock()
	remaining := len(b.scopes)
	b.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("Close left %d scope(s)", remaining)
	}
	if _, _, err := b.CallMCPInScope(ctx, id, "acct", "identity", nil); err == nil {
		t.Fatal("closed backend retained an outstanding scope")
	}
}

func TestBrokerBackend_ReloadRefreshesFutureScopesAndPreservesActiveScope(t *testing.T) {
	b := newBrokerBackendForScopeTest(t)
	t.Cleanup(func() { _ = b.Close() })
	t.Setenv("TEST_SCOPE_TOKEN_BLUE", "reloaded-account-token")
	b.reloadConfig = func() (*config.Config, error) {
		return &config.Config{MCPServers: map[string]config.MCPServerConfig{
			"acct": {
				Type:    "stdio",
				Command: "python3",
				Args:    []string{"-u", "-c", brokerScopeServerScript},
				Env: map[string]string{
					"TEST_SCOPE_TOKEN": "reloaded-seat",
					"TEST_TASK_ID":     "${FLEET_TASK_ID}",
					"TEST_WORKSPACE":   "${FLEET_WORKSPACE}",
				},
				Enabled:     true,
				AccountVars: []string{"TEST_SCOPE_TOKEN"},
			},
		}}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	oldID, _, _, err := b.OpenScope(ctx, mcpbroker.ScopeSpec{Selection: []mcpbroker.ScopeChoice{{Server: "acct"}}})
	if err != nil {
		t.Fatalf("OpenScope before reload: %v", err)
	}
	result, err := b.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(result.Summary.Added) != 1 || result.Summary.Added[0] != "acct" {
		t.Fatalf("reload summary = %+v, want acct added", result.Summary)
	}
	if len(result.Tools) != 1 || result.Tools[0].Server != "acct" || result.Tools[0].Tool != "identity" {
		t.Fatalf("reload tools = %+v, want refreshed acct.identity", result.Tools)
	}
	if len(result.Accounts["acct"]) != 1 || result.Accounts["acct"][0] != "blue" {
		t.Fatalf("reload accounts = %+v, want acct:[blue]", result.Accounts)
	}
	if len(result.Servers) != 1 || result.Servers[0].Name != "acct" || len(result.Servers[0].AccountVars) != 1 ||
		result.Servers[0].AccountVars[0] != "TEST_SCOPE_TOKEN" || !result.Servers[0].UsesWorkspace {
		t.Fatalf("reload servers = %+v, want public acct metadata", result.Servers)
	}

	oldText, _, err := b.CallMCPInScope(ctx, oldID, "acct", "identity", nil)
	if err != nil {
		t.Fatalf("old scope call: %v", err)
	}
	if strings.TrimSpace(oldText) != "default-seat|<unset>|<unset>" {
		t.Fatalf("old scope changed across reload: %q", oldText)
	}

	newID, _, _, err := b.OpenScope(ctx, mcpbroker.ScopeSpec{Selection: []mcpbroker.ScopeChoice{{Server: "acct"}}})
	if err != nil {
		t.Fatalf("OpenScope after reload: %v", err)
	}
	newText, _, err := b.CallMCPInScope(ctx, newID, "acct", "identity", nil)
	if err != nil {
		t.Fatalf("new scope call: %v", err)
	}
	if strings.TrimSpace(newText) != "reloaded-seat|<unset>|<unset>" {
		t.Fatalf("new scope did not use reloaded bases: %q", newText)
	}
}

// TestBrokerBackend_RemoteScopeSavedBrowserConnectorFollowsPosture: the
// child mounts a user's saved browser connector under the network posture the
// parent sent with the remote scope (ADR-0127). A scope opened without one (an
// older parent, a forgotten field) is sealed: the tool refuses before any
// browser starts. Before this the child mounted saved browser tools with no
// posture at all, so a Lockdown conversation's or a sealed task's saved
// browser connector drove a host-side browser anywhere.
func TestBrokerBackend_RemoteScopeSavedBrowserConnectorFollowsPosture(t *testing.T) {
	t.Parallel()

	b := newBrokerBackendForScopeTest(t)
	b.remoteMCP = &brokerRemoteResolver{conns: []agent.RemoteMCPConn{{
		ID: "portal-id", Name: "portal", URL: "https://portal.example.com/", Transport: "playwright",
		CustomTools: []agent.RemoteMCPCustomTool{{Name: "read_page", Steps: []agent.RemoteMCPCustomStep{{Action: "extract", Selector: "body"}}}},
	}}}
	t.Cleanup(func() { _ = b.Close() })

	id, _, _, err := b.OpenScope(context.Background(), mcpbroker.ScopeSpec{
		Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com"},
	})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	t.Cleanup(func() { _ = b.CloseScope(context.Background(), id) })
	text, isError, err := b.CallMCPInScope(context.Background(), id, "portal", "read_page", nil)
	if err != nil || !isError || !strings.Contains(text, "no network access") {
		t.Fatalf("saved browser tool in a scope without a posture = (%q, %v, %v), want the sealed refusal", text, isError, err)
	}
}

// The posture as the child reads it from the wire: what the parent's
// tools.HostEgress.Posture sends comes back unchanged, and anything else is
// sealed.
func TestRemoteScopeEgressDecodesThePostureOrSeals(t *testing.T) {
	t.Parallel()
	allowlisted := tools.HostEgressFor(false, "allowlisted", []string{"portal.example.com"})
	posture, list := allowlisted.Posture()
	got := remoteScopeEgress(mcpbroker.RemoteScopeSpec{HostEgress: posture, HostEgressAllowlist: list})
	if got.Sealed() || !got.Restricted() || got.BrowserHostPolicy()("portal.example.com:443") != nil || got.BrowserHostPolicy()("other.example.com:443") == nil {
		t.Fatalf("allowlisted posture did not round-trip: %+v", got)
	}
	if open := remoteScopeEgress(mcpbroker.RemoteScopeSpec{HostEgress: tools.HostEgressPostureOpen}); open.Restricted() {
		t.Fatal("the open posture decoded as restricted")
	}
	for _, p := range []string{"", "sealed", "lockdown", "OPEN"} {
		if e := remoteScopeEgress(mcpbroker.RemoteScopeSpec{HostEgress: p}); !e.Sealed() {
			t.Errorf("posture %q decoded as not sealed", p)
		}
	}
}

// refusedGrantResolver is a user's Microsoft 365 connection whose grant is
// dead: every renewal says it needs its owner.
type refusedGrantResolver struct {
	brokerRemoteResolver
	renewals atomic.Int32
}

func (r *refusedGrantResolver) RenewRejectedCredential(context.Context, string, string, string) (string, error) {
	r.renewals.Add(1)
	return "", store.ErrRemoteMCPNeedsReauth
}

func (r *refusedGrantResolver) RetireRejectedCredential(context.Context, string, string, string, connstatus.Detail) (string, error) {
	return "", store.ErrRemoteMCPNeedsReauth
}

// The child owns the token, so the child's scope is where a Microsoft 365
// sign-in refused mid-run is renewed and, when it cannot be, where the calls
// stop. Not parallel: the active handler is process-wide.
func TestBrokerBackend_RemoteScopeStopsOnADeadMicrosoftSignIn(t *testing.T) {
	var graphCalls atomic.Int32
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		graphCalls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(graph.Close)
	var handler http.Handler
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(front.Close)
	h := ms365mcp.NewHandler(ms365mcp.Config{ClientID: "c", PublicURL: front.URL, GraphBaseURL: graph.URL})
	handler = h
	ms365mcp.RegisterActiveHandler(h)
	t.Cleanup(func() { ms365mcp.RegisterActiveHandler(nil) })

	resolver := &refusedGrantResolver{brokerRemoteResolver: brokerRemoteResolver{
		conns: []agent.RemoteMCPConn{{ID: "ms", Name: "m365", URL: front.URL + "/mcp"}},
		token: "test-dead-bearer",
	}}
	b := newBrokerBackendForScopeTest(t)
	b.remoteMCP = resolver
	t.Cleanup(func() { _ = b.Close() })
	id, _, skipped, err := b.OpenScope(context.Background(), mcpbroker.ScopeSpec{Remote: &mcpbroker.RemoteScopeSpec{UserEmail: "user@example.com"}})
	if err != nil || len(skipped) != 0 {
		t.Fatalf("OpenScope: %v, skipped %v", err, skipped)
	}
	for i := range 5 {
		_, _, cerr := b.CallMCPInScope(context.Background(), id, "m365", "list-mail-messages", nil)
		var hosted *mcpbroker.HostedCallError
		var auth *mcp.CallAuthError
		if !errors.As(cerr, &hosted) || !errors.As(cerr, &auth) || auth.Failure != mcp.CallAuthReauthRequired {
			t.Fatalf("call %d: err = %v, want a hosted reauth-required error", i, cerr)
		}
		if mcp.RequestNotSent(cerr) != (i > 0) {
			t.Fatalf("call %d: not sent = %t", i, i == 0)
		}
	}
	if graphCalls.Load() != 1 || resolver.renewals.Load() != 1 {
		t.Fatalf("graph calls = %d, renewals = %d, want 1 and 1", graphCalls.Load(), resolver.renewals.Load())
	}
}
