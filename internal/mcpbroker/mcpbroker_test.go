package mcpbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/redact"
)

// fakeBroker is the server-side agentcore.MCPBroker the Server wraps in tests.
// Configure text/isErr/err for the result; set release to make calls block (so a
// test can observe cancellation/concurrency); started is closed when the first
// call begins.
type fakeBroker struct {
	mu         sync.Mutex
	calls      int
	lastServer string
	lastTool   string
	lastArgs   map[string]any
	ctxErr     error
	// lastBudget / lastHasBudget record the mcp.CallTimeout the last call's
	// context carried.
	lastBudget    time.Duration
	lastHasBudget bool

	text  string
	isErr bool
	err   error

	echoTagAsText bool          // return args["tag"] as the text (for correlation tests)
	release       chan struct{} // if non-nil, block until closed or ctx cancels
	started       chan struct{} // closed (once) when a call begins
	startedOnce   sync.Once

	// discovery doubles
	tools             []ToolDescriptor
	accounts          []string
	listErr           error
	lastAccountServer string
	lastBaseVars      []string
	panicCall         any
	panicListTools    any
	panicListAccounts any
}

type fakeScopedBroker struct {
	*fakeBroker

	scopeMu        sync.Mutex
	scopeID        string
	scopeTools     []ToolDescriptor
	scopeSkipped   []SkippedServer
	retrySpend     time.Duration
	openSpec       ScopeSpec
	lastCallScope  string
	closedScopes   []string
	openErr        error
	closeErr       error
	panicOpen      any
	panicScopeCall any
	panicClose     any
	reloadResult   *ReloadResult
	reloadErr      error
	panicReload    any
	reloadRelease  chan struct{}
	reloadStarted  chan struct{}
	reloadOnce     sync.Once
	openRelease    chan struct{}
	openStarted    chan struct{}
	openStartOnce  sync.Once
}

var (
	_ agentcore.MCPBroker = (*fakeBroker)(nil)
	_ Backend             = (*fakeBroker)(nil)
	_ ScopedBackend       = (*fakeScopedBroker)(nil)
	_ ReloadBackend       = (*fakeScopedBroker)(nil)
)

func (b *fakeScopedBroker) Reload(ctx context.Context) (*ReloadResult, error) {
	if b.panicReload != nil {
		panic(b.panicReload)
	}
	if b.reloadStarted != nil {
		b.reloadOnce.Do(func() { close(b.reloadStarted) })
	}
	if b.reloadRelease != nil {
		select {
		case <-b.reloadRelease:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.reloadResult, b.reloadErr
}

func (b *fakeScopedBroker) OpenScope(ctx context.Context, spec ScopeSpec) (string, []ToolDescriptor, []SkippedServer, error) {
	if b.panicOpen != nil {
		panic(b.panicOpen)
	}
	// Stand-in for connect retries made inside the scope.
	mcp.SpendConnectRetryBudget(ctx, b.retrySpend)
	b.scopeMu.Lock()
	b.openSpec = spec
	b.scopeMu.Unlock()
	if b.openStarted != nil {
		b.openStartOnce.Do(func() { close(b.openStarted) })
	}
	if b.openRelease != nil {
		<-b.openRelease
	}
	return b.scopeID, b.scopeTools, append([]SkippedServer(nil), b.scopeSkipped...), b.openErr
}

func (b *fakeScopedBroker) CallMCPInScope(ctx context.Context, scopeID, server, tool string, args map[string]any) (string, bool, error) {
	if b.panicScopeCall != nil {
		panic(b.panicScopeCall)
	}
	b.scopeMu.Lock()
	b.lastCallScope = scopeID
	b.scopeMu.Unlock()
	return b.CallMCP(ctx, server, tool, args)
}

func (b *fakeScopedBroker) CloseScope(_ context.Context, scopeID string) error {
	if b.panicClose != nil {
		panic(b.panicClose)
	}
	b.scopeMu.Lock()
	b.closedScopes = append(b.closedScopes, scopeID)
	b.scopeMu.Unlock()
	return b.closeErr
}

func (b *fakeBroker) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	if b.panicCall != nil {
		panic(b.panicCall)
	}
	b.mu.Lock()
	b.calls++
	b.lastServer, b.lastTool, b.lastArgs = server, tool, args
	b.lastBudget, b.lastHasBudget = mcp.CallTimeout(ctx)
	b.mu.Unlock()

	if b.started != nil {
		b.startedOnce.Do(func() { close(b.started) })
	}
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			b.mu.Lock()
			b.ctxErr = ctx.Err()
			b.mu.Unlock()
			return "", false, ctx.Err()
		}
	}
	if b.echoTagAsText {
		return fmt.Sprint(args["tag"]), b.isErr, b.err
	}
	return b.text, b.isErr, b.err
}

func (b *fakeBroker) observedCallTimeout() (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastBudget, b.lastHasBudget
}

func (b *fakeBroker) observedCtxErr() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ctxErr
}

func (b *fakeBroker) ListTools(context.Context) ([]ToolDescriptor, error) {
	if b.panicListTools != nil {
		panic(b.panicListTools)
	}
	return b.tools, b.listErr
}

func (b *fakeBroker) ListAccounts(_ context.Context, server string, baseVars []string) ([]string, error) {
	if b.panicListAccounts != nil {
		panic(b.panicListAccounts)
	}
	b.mu.Lock()
	b.lastAccountServer = server
	b.lastBaseVars = baseVars
	b.mu.Unlock()
	return b.accounts, b.listErr
}

func TestClientServer_BackendPanicsReturnCorrelatedErrors(t *testing.T) {
	const secret = "connector-secret-must-not-cross-the-pipe"
	tests := []struct {
		name string
		fake *fakeBroker
		call func(context.Context, *Client) error
	}{
		{
			name: "call",
			fake: &fakeBroker{panicCall: secret},
			call: func(ctx context.Context, c *Client) error {
				_, _, err := c.CallMCP(ctx, "server", "tool", nil)
				return err
			},
		},
		{
			name: "list tools",
			fake: &fakeBroker{panicListTools: secret},
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ListTools(ctx)
				return err
			},
		},
		{
			name: "list accounts",
			fake: &fakeBroker{panicListAccounts: secret},
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ListAccounts(ctx, "server", []string{"KEY"})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := loopback(t, tt.fake)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			err := tt.call(ctx, client)
			if err == nil || !strings.HasPrefix(err.Error(), "mcpbroker backend panic (incident inc_") {
				t.Fatalf("error = %v, want correlated backend-panic error", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("panic value crossed broker boundary: %q", err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("backend panic left request parked until its context expired")
			}
			if err := client.Ping(ctx); err != nil {
				t.Fatalf("server stopped serving after contained panic: %v", err)
			}
		})
	}
}

func TestClientServer_ScopedBackendPanicsReturnCorrelatedErrors(t *testing.T) {
	const secret = "scoped-connector-secret-must-not-cross-the-pipe"
	tests := []struct {
		name string
		fake *fakeScopedBroker
		call func(context.Context, *Client) error
	}{
		{
			name: "open",
			fake: &fakeScopedBroker{fakeBroker: &fakeBroker{}, panicOpen: secret},
			call: func(ctx context.Context, c *Client) error {
				_, err := c.OpenScope(ctx, ScopeSpec{})
				return err
			},
		},
		{
			name: "call",
			fake: &fakeScopedBroker{fakeBroker: &fakeBroker{}, scopeID: "scope-1", panicScopeCall: secret},
			call: func(ctx context.Context, c *Client) error {
				scope, err := c.OpenScope(ctx, ScopeSpec{})
				if err != nil {
					return err
				}
				_, _, err = scope.CallMCP(ctx, "server", "tool", nil)
				return err
			},
		},
		{
			name: "close",
			fake: &fakeScopedBroker{fakeBroker: &fakeBroker{}, scopeID: "scope-1", panicClose: secret},
			call: func(ctx context.Context, c *Client) error {
				scope, err := c.OpenScope(ctx, ScopeSpec{})
				if err != nil {
					return err
				}
				return scope.Close(ctx)
			},
		},
		{
			name: "reload",
			fake: &fakeScopedBroker{fakeBroker: &fakeBroker{}, panicReload: secret},
			call: func(ctx context.Context, c *Client) error {
				_, err := c.Reload(ctx)
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := loopback(t, tt.fake)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			err := tt.call(ctx, client)
			if err == nil || !strings.HasPrefix(err.Error(), "mcpbroker backend panic (incident inc_") {
				t.Fatalf("error = %v, want correlated backend-panic error", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("panic value crossed broker boundary: %q", err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("backend panic left request parked until its context expired")
			}
			if err := client.Ping(ctx); err != nil {
				t.Fatalf("server stopped serving after contained panic: %v", err)
			}
		})
	}
}

func TestClientServer_ReloadRoundTrip(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker: &fakeBroker{},
		reloadResult: &ReloadResult{
			Summary: ReloadSummary{
				Added:     []string{"added"},
				Removed:   []string{"removed"},
				Restarted: []string{"restarted"},
				Unchanged: []string{"unchanged"},
			},
			Tools:    []ToolDescriptor{{Server: "added", Tool: "lookup", InputSchema: map[string]any{"type": "object"}}},
			Accounts: map[string][]string{"added": {"blue"}},
			Servers: []ServerDescriptor{{
				Name:          "added",
				ToolAllowlist: []string{"lookup"},
				AccountVars:   []string{"ADDED_TOKEN"},
				Optional:      true,
				UsesWorkspace: true,
			}},
		},
	}
	client := loopback(t, fake)

	result, err := client.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(result.Summary.Added) != 1 || result.Summary.Added[0] != "added" ||
		len(result.Summary.Removed) != 1 || result.Summary.Removed[0] != "removed" ||
		len(result.Summary.Restarted) != 1 || result.Summary.Restarted[0] != "restarted" ||
		len(result.Summary.Unchanged) != 1 || result.Summary.Unchanged[0] != "unchanged" {
		t.Fatalf("summary = %+v", result.Summary)
	}
	if len(result.Tools) != 1 || result.Tools[0].Server != "added" || result.Tools[0].Tool != "lookup" {
		t.Fatalf("tools = %+v", result.Tools)
	}
	if len(result.Accounts["added"]) != 1 || result.Accounts["added"][0] != "blue" {
		t.Fatalf("accounts = %+v", result.Accounts)
	}
	if len(result.Servers) != 1 || result.Servers[0].Name != "added" || !result.Servers[0].Optional || !result.Servers[0].UsesWorkspace {
		t.Fatalf("servers = %+v", result.Servers)
	}
	result.Summary.Added[0] = "mutated"
	result.Tools[0].InputSchema["type"] = "array"
	result.Accounts["added"][0] = "mutated"
	result.Servers[0].ToolAllowlist[0] = "mutated"
	result.Servers[0].AccountVars[0] = "MUTATED"
	if fake.reloadResult.Summary.Added[0] != "added" || fake.reloadResult.Tools[0].InputSchema["type"] != "object" ||
		fake.reloadResult.Accounts["added"][0] != "blue" || fake.reloadResult.Servers[0].ToolAllowlist[0] != "lookup" ||
		fake.reloadResult.Servers[0].AccountVars[0] != "ADDED_TOKEN" {
		t.Fatal("Reload returned mutable response-owned data")
	}
}

func TestClientServer_ReloadUnsupported(t *testing.T) {
	client := loopback(t, &fakeBroker{})
	_, err := client.Reload(context.Background())
	if err == nil || err.Error() != "mcpbroker: backend does not support reload" {
		t.Fatalf("Reload error = %v, want unsupported error", err)
	}
}

func TestClientServer_ReloadErrorDoesNotCrossCredentialValue(t *testing.T) {
	const secret = "resolved-connector-secret"
	fake := &fakeScopedBroker{fakeBroker: &fakeBroker{}, reloadErr: errors.New(secret)}
	client := loopback(t, fake)
	_, err := client.Reload(context.Background())
	if err == nil || err.Error() != errBrokerReloadFailed {
		t.Fatalf("Reload error = %v, want value-free failure", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("credential value crossed reload response: %q", err)
	}
}

// The masked reply is the security boundary; the log is the diagnosability fix.
// Both must hold at once: the peer still learns nothing, and the operator can
// finally tell "unknown tool" apart from "revoked credential".
func TestClientServer_MaskedCallErrorIsLoggedHostSideAndStillMasked(t *testing.T) {
	logged := captureLog(t)
	fake := &fakeBroker{err: errors.New("Unknown tool: list_templates")}
	client := loopback(t, fake)

	_, _, err := client.CallMCP(context.Background(), "pages", "list_templates", nil)
	if err == nil || err.Error() != errBrokerCallFailed {
		t.Fatalf("CallMCP err = %v, want the masked %q", err, errBrokerCallFailed)
	}

	out := logged()
	for _, want := range []string{"tool call", "pages.list_templates", "Unknown tool: list_templates"} {
		if !strings.Contains(out, want) {
			t.Errorf("host log missing %q; got %q", want, out)
		}
	}
}

// Empty args must survive the round trip as an object, not nil: the wire
// shape omits empty maps (args,omitempty), and a nil forwarded onward
// marshals to "arguments": null, which strict MCP servers reject with
// -32602 (the pages.list_templates outage).
func TestClientServer_EmptyArgsArriveAsObject(t *testing.T) {
	fake := &fakeBroker{text: "ok"}
	client := loopback(t, fake)

	if _, _, err := client.CallMCP(context.Background(), "pages", "list_templates", map[string]any{}); err != nil {
		t.Fatalf("CallMCP: %v", err)
	}
	if fake.lastArgs == nil {
		t.Fatal("backend received nil args, want a non-nil empty object")
	}
	if len(fake.lastArgs) != 0 {
		t.Fatalf("backend received args %v, want empty", fake.lastArgs)
	}
}

// Credentials-never-in-logs still applies to the log we just added.
// The fixture is deliberately a BARE token — no "Bearer", no "key=" marker — the
// shape internal/redact's canonical patterns do NOT match (asserted below). It is
// caught only because this process holds the connector credentials and registers
// them as literals, which is precisely why brokerRedactor calls
// RegisterEnvLiterals rather than trusting the pattern set.
func TestClientServer_MaskedErrorLogRedactsCredentials(t *testing.T) {
	// Obviously fake and low-entropy ON PURPOSE: gitleaks inherits its full
	// built-in ruleset here, and a realistic-looking high-entropy literal beside
	// the word "token" is a generic-api-key match that would fail the secret scan
	// on a repo whose invariant is no-secrets-in-the-repo. Redaction by literal
	// only needs length (redact.minLiteralLen), not entropy, so nothing is lost.
	const fixture = "not-a-real-token-just-a-fixture"
	if scrubbed := redact.NewRedactor(nil).Redact(fixture); scrubbed != fixture {
		t.Fatalf("fixture no longer proves the env-literal path: patterns now catch %q", fixture)
	}

	t.Setenv("PAGES_API_TOKEN_TESTONLY", fixture)
	resetBrokerRedactor()
	t.Cleanup(resetBrokerRedactor)

	logged := captureLog(t)
	fake := &fakeBroker{err: fmt.Errorf("handshake rejected for seat %s", fixture)}
	client := loopback(t, fake)

	_, _, err := client.CallMCP(context.Background(), "pages", "list_pages", nil)
	if err == nil || err.Error() != errBrokerCallFailed {
		t.Fatalf("CallMCP err = %v, want the masked %q", err, errBrokerCallFailed)
	}

	out := logged()
	if strings.Contains(out, fixture) {
		t.Fatalf("credential value reached the host log: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Errorf("expected the scrubbed placeholder in %q", out)
	}
	// Still diagnosable: the shape of the failure survives redaction.
	if !strings.Contains(out, "handshake rejected for seat") || !strings.Contains(out, "pages.list_pages") {
		t.Errorf("host log lost the failure shape or its server/tool context: %q", out)
	}
}

// Every masked reply path logs, not just tools/call — discovery and reload were
// equally silent.
func TestClientServer_MaskedDiscoveryAndReloadAreLogged(t *testing.T) {
	logged := captureLog(t)
	fake := &fakeScopedBroker{
		fakeBroker: &fakeBroker{listErr: errors.New("connector handshake timeout")},
		reloadErr:  errors.New("bundle re-read failed"),
	}
	client := loopback(t, fake)

	if _, err := client.ListTools(context.Background()); err == nil {
		t.Fatal("ListTools should have failed")
	}
	if _, err := client.Reload(context.Background()); err == nil {
		t.Fatal("Reload should have failed")
	}

	out := logged()
	for _, want := range []string{"tool discovery", "connector handshake timeout", "reload", "bundle re-read failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("host log missing %q; got %q", want, out)
		}
	}
}

// The scope-aware form (#1274): a ROTATION registers the fresh pair and starts
// a grace window on the pair it replaced. Both must still be scrubbed from a
// masked error's host log right after the swap — the rotated-out token can
// still be quoted by an in-flight request's failure, so retirement is delayed,
// never immediate. Same bare-token fixture rationale as the test below.
func TestClientServer_MaskedErrorLogRedactsRotatedTokens(t *testing.T) {
	const oldBearer = "not-a-real-rotated-out-bearer-fixture"
	const newBearer = "not-a-real-freshly-minted-bearer-fixture"
	for _, f := range []string{oldBearer, newBearer} {
		if scrubbed := redact.NewRedactor(nil).Redact(f); scrubbed != f {
			t.Fatalf("fixture no longer proves the literal path: patterns now catch %q", f)
		}
	}

	resetBrokerRedactor()
	t.Cleanup(resetBrokerRedactor)
	// What remotemcp's observer calls: the stored token joins the row's current
	// generation, then a successful refresh opens the next one.
	RegisterSecretLiterals("remotemcp:test-row", false, oldBearer)
	RegisterSecretLiterals("remotemcp:test-row", true, newBearer)

	logged := captureLog(t)
	fake := &fakeBroker{err: fmt.Errorf("upstream rejected bearers %s and %s", oldBearer, newBearer)}
	client := loopback(t, fake)

	if _, _, err := client.CallMCP(context.Background(), "pages", "list_pages", nil); err == nil {
		t.Fatal("CallMCP should have failed")
	}

	out := logged()
	for _, f := range []string{oldBearer, newBearer} {
		if strings.Contains(out, f) {
			t.Fatalf("a token reached the host log after a rotation: %q", out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Errorf("expected the scrubbed placeholder in %q", out)
	}
}

// A token acquired at RUNTIME (a per-user OAuth bearer minted mid-serve, not a
// boot-time env secret) must be scrubbed from a masked error's host log once
// registered via RegisterSecretLiteral (#1124). Same bare-token fixture
// rationale as the env-literal test above: no shape pattern catches it, so
// only the literal registration can.
func TestClientServer_MaskedErrorLogRedactsRuntimeToken(t *testing.T) {
	const fixture = "not-a-real-runtime-bearer-fixture"
	if scrubbed := redact.NewRedactor(nil).Redact(fixture); scrubbed != fixture {
		t.Fatalf("fixture no longer proves the literal path: patterns now catch %q", fixture)
	}

	resetBrokerRedactor()
	t.Cleanup(resetBrokerRedactor)
	// The acquisition-time hook: what remotemcp's secret observer calls when a
	// bearer/refresh token is minted while the broker is already serving.
	RegisterSecretLiteral(fixture)

	logged := captureLog(t)
	fake := &fakeBroker{err: fmt.Errorf("upstream rejected bearer %s", fixture)}
	client := loopback(t, fake)

	if _, _, err := client.CallMCP(context.Background(), "pages", "list_pages", nil); err == nil {
		t.Fatal("CallMCP should have failed")
	}

	out := logged()
	if strings.Contains(out, fixture) {
		t.Fatalf("runtime-acquired token reached the host log: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Errorf("expected the scrubbed placeholder in %q", out)
	}
}

// captureLog redirects the stdlib logger (fleet's convention, bridged into slog
// by internal/logging) for the duration of one test.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

// The server writes from per-request goroutines, so the sink must be safe under
// the race detector.
type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// resetBrokerRedactor drops the once-built scrubber so a test can register new
// env literals. Production builds it exactly once, at first masked failure.
func resetBrokerRedactor() {
	redactorOnce = sync.Once{}
	sharedRedactor = nil
}

func TestClientServer_ReloadCancellationReachesBackend(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker:    &fakeBroker{},
		reloadRelease: make(chan struct{}),
		reloadStarted: make(chan struct{}),
	}
	client := loopback(t, fake)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.Reload(ctx)
		done <- err
	}()
	<-fake.reloadStarted
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Reload = %v, want context canceled", err)
	}
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping after cancelled reload: %v", err)
	}
}

// loopback wires a Client and a Server over an in-memory net.Pipe (no real
// process), serving against broker. The returned cleanup closes both ends and
// waits for the server loop to exit.
func loopback(t *testing.T, backend Backend) *Client {
	t.Helper()
	cConn, sConn := net.Pipe()
	srv := NewServer(backend)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, sConn); close(done) }()
	client := NewClient(cConn)
	t.Cleanup(func() {
		_ = client.Close()
		cancel()
		<-done
	})
	return client
}

func TestClientServer_CallRoundTrip(t *testing.T) {
	fake := &fakeBroker{text: "hello-result"}
	client := loopback(t, fake)

	text, isErr, err := client.CallMCP(context.Background(), "deal_sheet", "lookup", map[string]any{"q": "x", "record_id": json.Number("9007199254740993")})
	if err != nil {
		t.Fatalf("CallMCP err: %v", err)
	}
	if text != "hello-result" || isErr {
		t.Fatalf("(text=%q, isErr=%v), want (hello-result, false)", text, isErr)
	}
	if fake.lastServer != "deal_sheet" || fake.lastTool != "lookup" || fake.lastArgs["q"] != "x" {
		t.Fatalf("server got (%q, %q, %v), want the forwarded server/tool/args", fake.lastServer, fake.lastTool, fake.lastArgs)
	}
	if got := fake.lastArgs["record_id"]; got != json.Number("9007199254740993") {
		t.Fatalf("broker changed reviewed numeric ID: %v (%T)", got, got)
	}
}

// TestClientServer_ScopeCarriesTheRunConnectRetryBudget: the run's
// connect-retry allowance crosses the boundary as what is left of it, the
// child opens the scope under it, and what the child spent is charged back to
// the run — so retries in several scopes add at most one allowance. Without
// an allowance (an interactive turn) the scope opens with none.
func TestClientServer_ScopeCarriesTheRunConnectRetryBudget(t *testing.T) {
	fake := &fakeScopedBroker{fakeBroker: &fakeBroker{}, scopeID: "scope-1", retrySpend: 4 * time.Second}
	client := loopback(t, fake)
	ctx := mcp.WithConnectRetryBudget(context.Background(), 10*time.Second)
	if _, err := client.OpenScope(ctx, ScopeSpec{Selection: []ScopeChoice{{Server: "pages"}}}); err != nil {
		t.Fatal(err)
	}
	fake.scopeMu.Lock()
	sent := fake.openSpec.ConnectRetryBudgetMs
	fake.scopeMu.Unlock()
	if sent != 10000 {
		t.Fatalf("ConnectRetryBudgetMs = %d, want the run's 10000", sent)
	}
	if left := mcp.ConnectRetryBudgetLeft(ctx); left != 6*time.Second {
		t.Fatalf("allowance left after the scope = %s, want 6s (the child's 4s charged back)", left)
	}
	if _, err := client.OpenScope(ctx, ScopeSpec{Selection: []ScopeChoice{{Server: "pages"}}}); err != nil {
		t.Fatal(err)
	}
	fake.scopeMu.Lock()
	sent = fake.openSpec.ConnectRetryBudgetMs
	fake.scopeMu.Unlock()
	if sent != 6000 || mcp.ConnectRetryBudgetLeft(ctx) != 2*time.Second {
		t.Fatalf("second scope got %dms, left %s; want 6000ms and 2s", sent, mcp.ConnectRetryBudgetLeft(ctx))
	}

	if _, err := client.OpenScope(context.Background(), ScopeSpec{Selection: []ScopeChoice{{Server: "pages"}}}); err != nil {
		t.Fatal(err)
	}
	fake.scopeMu.Lock()
	sent = fake.openSpec.ConnectRetryBudgetMs
	fake.scopeMu.Unlock()
	if sent != 0 {
		t.Fatalf("an interactive scope sent a retry allowance: %d", sent)
	}
}

func TestClientServer_ScopeLifecycle(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker: &fakeBroker{text: "scoped-result"},
		scopeID:    "scope-opaque-1",
		scopeTools: []ToolDescriptor{{
			Server: "deal_sheet",
			Tool:   "lookup",
			InputSchema: map[string]any{
				"properties": map[string]any{"q": map[string]any{"type": "string"}},
			},
		}},
	}
	client := loopback(t, fake)
	spec := ScopeSpec{
		Selection: []ScopeChoice{{Server: "deal_sheet", Account: "seat_a"}},
		TaskID:    "task-7",
		Workspace: "/workspace/task-7",
	}

	scope, err := client.OpenScope(context.Background(), spec)
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	tools := scope.Tools()
	if len(tools) != 1 || tools[0].Server != "deal_sheet" || tools[0].Tool != "lookup" {
		t.Fatalf("Tools = %+v, want scoped catalog", tools)
	}
	tools[0].Tool = "mutated"
	tools[0].InputSchema["properties"].(map[string]any)["q"].(map[string]any)["type"] = "number"
	if got := scope.Tools()[0].Tool; got != "lookup" {
		t.Fatalf("Tools returned mutable internal slice: got %q", got)
	}
	gotType := scope.Tools()[0].InputSchema["properties"].(map[string]any)["q"].(map[string]any)["type"]
	if gotType != "string" {
		t.Fatalf("Tools returned mutable nested schema: got type %q", gotType)
	}

	text, isErr, err := scope.CallMCP(context.Background(), "deal_sheet", "lookup", map[string]any{"q": "x"})
	if err != nil || isErr || text != "scoped-result" {
		t.Fatalf("scoped CallMCP = (%q, %v, %v), want (scoped-result, false, nil)", text, isErr, err)
	}

	fake.scopeMu.Lock()
	gotSpec := fake.openSpec
	gotScope := fake.lastCallScope
	fake.scopeMu.Unlock()
	if gotSpec.TaskID != spec.TaskID || gotSpec.Workspace != spec.Workspace || len(gotSpec.Selection) != 1 || gotSpec.Selection[0] != spec.Selection[0] {
		t.Fatalf("broker got spec %+v, want %+v", gotSpec, spec)
	}
	if gotScope != "scope-opaque-1" {
		t.Fatalf("scoped call used scope %q, want scope-opaque-1", gotScope)
	}

	if err := scope.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := scope.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	fake.scopeMu.Lock()
	closed := append([]string(nil), fake.closedScopes...)
	fake.scopeMu.Unlock()
	if len(closed) != 1 || closed[0] != "scope-opaque-1" {
		t.Fatalf("closed scopes = %v, want one close for scope-opaque-1", closed)
	}
	if _, _, err := scope.CallMCP(context.Background(), "deal_sheet", "lookup", nil); !errors.Is(err, errScopeClosed) {
		t.Fatalf("CallMCP after scope close = %v, want errScopeClosed", err)
	}
}

func TestClientServer_RemoteScopeMetadata(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker:   &fakeBroker{},
		scopeID:      "remote-scope-1",
		scopeTools:   []ToolDescriptor{{Server: "github", Tool: "search"}},
		scopeSkipped: []SkippedServer{{Name: "linear", Reason: "needs_reauth", Server: "linear"}, {Name: "stripe_work", Reason: "overlay_cap", Server: "stripe", Account: "work"}},
	}
	client := loopback(t, fake)
	spec := ScopeSpec{Remote: &RemoteScopeSpec{
		UserEmail:     "user@example.com",
		FilterEnabled: true,
		Enabled:       []string{}, // filter bit preserves "none" when JSON omits it
		Shadowed:      []string{"bundle"},
		Accounts:      map[string]string{"github": "work"}, // seat pins are public labels (#988)
		Exact:         true,
	}}

	scope, err := client.OpenScope(context.Background(), spec)
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	fake.scopeMu.Lock()
	got := fake.openSpec
	fake.scopeMu.Unlock()
	if got.Remote == nil || got.Remote.UserEmail != spec.Remote.UserEmail || !got.Remote.FilterEnabled {
		t.Fatalf("remote spec = %+v, want %+v", got.Remote, spec.Remote)
	}
	if len(got.Remote.Enabled) != 0 {
		t.Fatalf("remote enabled = %#v, want no names", got.Remote.Enabled)
	}
	if len(got.Remote.Shadowed) != 1 || got.Remote.Shadowed[0] != "bundle" {
		t.Fatalf("remote shadowed = %v", got.Remote.Shadowed)
	}
	if got.Remote.Accounts["github"] != "work" || !got.Remote.Exact {
		t.Fatalf("remote seat pins did not cross the boundary: %+v", got.Remote)
	}
	skipped := scope.Skipped()
	if len(skipped) != 2 || skipped[0] != "linear" || skipped[1] != "stripe_work" {
		t.Fatalf("Skipped = %v, want [linear stripe_work]", skipped)
	}
	skipped[0] = "mutated"
	if got := scope.Skipped(); len(got) != 2 || got[0] != "linear" {
		t.Fatalf("Skipped returned mutable internal slice: %v", got)
	}
	// The reason class rides the wire with the name (F10): the parent's
	// prompt can only say "reconnect" for the right connector if it knows.
	if reasons := scope.SkipReasons(); reasons["linear"] != "needs_reauth" || reasons["stripe_work"] != "overlay_cap" {
		t.Fatalf("SkipReasons = %v, want linear → needs_reauth, stripe_work → overlay_cap", reasons)
	}
	// The seat behind a skip crosses too (#1656): the parent's pin check
	// matches a bare connection name against a labelled registration name.
	if seats := scope.SkippedSeats(); seats["stripe_work"].Server != "stripe" || seats["stripe_work"].Account != "work" || seats["linear"].Server != "linear" {
		t.Fatalf("SkippedSeats = %v", seats)
	}
}

func TestClientServer_RemoteScopeValidation(t *testing.T) {
	tests := []struct {
		name string
		spec ScopeSpec
		want string
	}{
		{
			name: "mixed bundle fields",
			spec: ScopeSpec{Selection: []ScopeChoice{{Server: "bundle"}}, Remote: &RemoteScopeSpec{UserEmail: "u@example.com"}},
			want: "remote scope cannot include bundle scope fields",
		},
		{
			name: "empty user",
			spec: ScopeSpec{Remote: &RemoteScopeSpec{}},
			want: "remote scope requires a user email",
		},
		{
			name: "ambiguous enabled list",
			spec: ScopeSpec{Remote: &RemoteScopeSpec{UserEmail: "u@example.com", Enabled: []string{"github"}}},
			want: "remote enabled names require filterEnabled",
		},
		{
			name: "account pin without a server name",
			spec: ScopeSpec{Remote: &RemoteScopeSpec{UserEmail: "u@example.com", Accounts: map[string]string{" ": "work"}}},
			want: "remote account pins require a server name",
		},
		{
			name: "exact without pins",
			spec: ScopeSpec{Remote: &RemoteScopeSpec{UserEmail: "u@example.com", FilterEnabled: true, Exact: true}},
			want: "exact remote seats require account pins",
		},
		{
			name: "egress allowlist without the allowlisted posture",
			spec: ScopeSpec{Remote: &RemoteScopeSpec{UserEmail: "u@example.com", HostEgress: "open", HostEgressAllowlist: []string{"portal.example.com"}}},
			want: "a host egress allowlist requires the allowlisted posture",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeScopedBroker{fakeBroker: &fakeBroker{}, scopeID: "must-not-open"}
			client := loopback(t, fake)
			_, err := client.OpenScope(context.Background(), tt.spec)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("OpenScope error = %v, want %q", err, tt.want)
			}
			fake.scopeMu.Lock()
			got := fake.openSpec
			fake.scopeMu.Unlock()
			if got.Remote != nil {
				t.Fatalf("invalid scope reached backend: %+v", got)
			}
		})
	}
}

func TestClientServer_ScopeCloseFailureIsRetryable(t *testing.T) {
	const secret = "close failed with connector-secret"
	fake := &fakeScopedBroker{fakeBroker: &fakeBroker{}, scopeID: "scope-1", closeErr: errors.New(secret)}
	client := loopback(t, fake)
	scope, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	if err := scope.Close(context.Background()); err == nil || err.Error() != errBrokerScopeCloseFailed || strings.Contains(err.Error(), secret) {
		t.Fatalf("first Close = %v, want value-free retryable failure", err)
	}
	fake.closeErr = nil
	if err := scope.Close(context.Background()); err != nil {
		t.Fatalf("retry Close: %v", err)
	}
	fake.scopeMu.Lock()
	defer fake.scopeMu.Unlock()
	if len(fake.closedScopes) != 2 {
		t.Fatalf("CloseScope calls = %d, want failed attempt plus retry", len(fake.closedScopes))
	}
}

func TestClientServer_ScopeCloseWaitsForActiveCall(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker: &fakeBroker{release: make(chan struct{}), started: make(chan struct{})},
		scopeID:    "scope-1",
	}
	client := loopback(t, fake)
	scope, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	callDone := make(chan error, 1)
	go func() {
		_, _, err := scope.CallMCP(context.Background(), "s", "t", nil)
		callDone <- err
	}()
	select {
	case <-fake.started:
	case <-time.After(2 * time.Second):
		t.Fatal("scoped call never started")
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- scope.Close(context.Background()) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		scope.mu.Lock()
		closing := scope.closing
		scope.mu.Unlock()
		if closing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Close never entered closing state")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned before the active call: %v", err)
	default:
	}
	fake.scopeMu.Lock()
	closeCalls := len(fake.closedScopes)
	fake.scopeMu.Unlock()
	if closeCalls != 0 {
		t.Fatalf("backend CloseScope ran while a scoped call was active")
	}

	close(fake.release)
	if err := <-callDone; err != nil {
		t.Fatalf("CallMCP: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestClientServer_ScopeCloseContextCancelsWhileWaiting(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker: &fakeBroker{release: make(chan struct{}), started: make(chan struct{})},
		scopeID:    "scope-1",
	}
	client := loopback(t, fake)
	scope, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}
	callDone := make(chan error, 1)
	go func() {
		_, _, err := scope.CallMCP(context.Background(), "s", "t", nil)
		callDone <- err
	}()
	<-fake.started

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := scope.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close = %v, want context.Canceled", err)
	}
	scope.mu.Lock()
	closing := scope.closing
	scope.mu.Unlock()
	if closing {
		t.Fatal("cancelled Close left the scope stuck in closing state")
	}

	close(fake.release)
	if err := <-callDone; err != nil {
		t.Fatalf("CallMCP: %v", err)
	}
	if err := scope.Close(context.Background()); err != nil {
		t.Fatalf("retry Close: %v", err)
	}
}

func TestClientServer_CancelledOpenClosesLateScope(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker:  &fakeBroker{},
		scopeID:     "late-scope",
		openStarted: make(chan struct{}),
		openRelease: make(chan struct{}),
	}
	client := loopback(t, fake)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := client.OpenScope(ctx, ScopeSpec{})
		result <- err
	}()
	<-fake.openStarted
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("OpenScope = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled OpenScope did not return promptly")
	}
	close(fake.openRelease)

	deadline := time.Now().Add(2 * time.Second)
	for {
		fake.scopeMu.Lock()
		closed := append([]string(nil), fake.closedScopes...)
		fake.scopeMu.Unlock()
		if len(closed) == 1 && closed[0] == "late-scope" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("late scope was not closed, CloseScope calls = %v", closed)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestClientServer_ScopesUnsupportedByLegacyBackend(t *testing.T) {
	client := loopback(t, &fakeBroker{})
	_, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err == nil || err.Error() != "mcpbroker: backend does not support scoped sessions" {
		t.Fatalf("OpenScope error = %v, want explicit unsupported error", err)
	}
}

func TestClientServer_IsErrorPassthrough(t *testing.T) {
	client := loopback(t, &fakeBroker{text: "tool said no", isErr: true})

	text, isErr, err := client.CallMCP(context.Background(), "s", "t", nil)
	if err != nil {
		t.Fatalf("a tool-level isError must NOT be a transport error, got err=%v", err)
	}
	if !isErr || text != "tool said no" {
		t.Fatalf("(text=%q, isErr=%v), want (tool said no, true)", text, isErr)
	}
}

func TestClientServer_TransportErrorBecomesGoError(t *testing.T) {
	const secret = "upstream exposed connector-secret"
	client := loopback(t, &fakeBroker{text: "partial secret output", isErr: true, err: errors.New(secret)})

	text, isErr, err := client.CallMCP(context.Background(), "s", "t", nil)
	if err == nil || isErr || text != "" {
		t.Fatalf("(isErr=%v, err=%v), want a transport Go error and isErr=false", isErr, err)
	}
	if err.Error() != errBrokerCallFailed || strings.Contains(err.Error(), secret) {
		t.Fatalf("err = %q, want value-free credential-owner failure", err.Error())
	}
}

func TestClientServer_DiscoveryErrorsDoNotCrossCredentialValues(t *testing.T) {
	const secret = "discovery failed with connector-secret"
	client := loopback(t, &fakeBroker{
		tools:    []ToolDescriptor{{Server: "partial", Tool: "secret"}},
		accounts: []string{"partial-secret"},
		listErr:  errors.New(secret),
	})
	if tools, err := client.ListTools(context.Background()); err == nil || err.Error() != errBrokerDiscoveryFailed || len(tools) != 0 || strings.Contains(err.Error(), secret) {
		t.Fatalf("ListTools = (%v, %v), want empty value-free failure", tools, err)
	}
	if accounts, err := client.ListAccounts(context.Background(), "server", []string{"TOKEN"}); err == nil || err.Error() != errBrokerDiscoveryFailed || len(accounts) != 0 || strings.Contains(err.Error(), secret) {
		t.Fatalf("ListAccounts = (%v, %v), want empty value-free failure", accounts, err)
	}
}

func TestClientServer_ScopeOpenErrorDoesNotCrossCredentialValues(t *testing.T) {
	const secret = "scope failed with connector-secret"
	client := loopback(t, &fakeScopedBroker{
		fakeBroker:   &fakeBroker{},
		scopeID:      "partial-scope",
		scopeTools:   []ToolDescriptor{{Server: "partial", Tool: "secret"}},
		scopeSkipped: []SkippedServer{{Name: "partial-secret"}},
		openErr:      errors.New(secret),
	})
	scope, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err == nil || err.Error() != errBrokerScopeOpenFailed || scope != nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("OpenScope = (%v, %v), want empty value-free failure", scope, err)
	}
}

// TestClientServer_ConcurrentCallsCorrelate fires many calls at once, each tagged,
// and asserts each caller gets ITS OWN tag back — proving responses route by ID.
func TestClientServer_ConcurrentCallsCorrelate(t *testing.T) {
	client := loopback(t, &fakeBroker{echoTagAsText: true})

	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tag := fmt.Sprintf("tag-%d", i)
			text, _, err := client.CallMCP(context.Background(), "s", "t", map[string]any{"tag": tag})
			if err != nil {
				errs <- fmt.Errorf("call %d: %w", i, err)
				return
			}
			if text != tag {
				errs <- fmt.Errorf("call %d got %q, want its own tag %q (response mis-correlated)", i, text, tag)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestClientServer_BaseAndScopedCallsCorrelate(t *testing.T) {
	fake := &fakeScopedBroker{fakeBroker: &fakeBroker{echoTagAsText: true}, scopeID: "scope-1"}
	client := loopback(t, fake)
	scope, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}

	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tag := fmt.Sprintf("mixed-%d", i)
			var text string
			var err error
			if i%2 == 0 {
				text, _, err = client.CallMCP(context.Background(), "s", "t", map[string]any{"tag": tag})
			} else {
				text, _, err = scope.CallMCP(context.Background(), "s", "t", map[string]any{"tag": tag})
			}
			if err != nil {
				errs <- fmt.Errorf("call %d: %w", i, err)
			} else if text != tag {
				errs <- fmt.Errorf("call %d got %q, want its own tag %q", i, text, tag)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestClientServer_ContextCancelStopsCall: cancelling the caller's context returns
// promptly AND propagates to the server so the in-flight MCP call is cancelled.
func TestClientServer_ContextCancelStopsCall(t *testing.T) {
	fake := &fakeBroker{release: make(chan struct{}), started: make(chan struct{})}
	client := loopback(t, fake)
	defer close(fake.release) // unblock the server-side call on cleanup

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, _, err := client.CallMCP(ctx, "s", "t", nil)
		result <- err
	}()

	select {
	case <-fake.started:
	case <-time.After(2 * time.Second):
		t.Fatal("server-side call never started")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("CallMCP returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CallMCP did not return promptly after context cancellation")
	}

	// The cancel must have reached the server: poll until the fake observes it.
	deadline := time.Now().Add(2 * time.Second)
	for fake.observedCtxErr() == nil {
		if time.Now().After(deadline) {
			t.Fatal("server-side call's context was never cancelled (cancel did not propagate over the wire)")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClientServer_ContextCancelStopsScopedCall(t *testing.T) {
	fake := &fakeScopedBroker{
		fakeBroker: &fakeBroker{release: make(chan struct{}), started: make(chan struct{})},
		scopeID:    "scope-1",
	}
	client := loopback(t, fake)
	defer close(fake.release)
	scope, err := client.OpenScope(context.Background(), ScopeSpec{})
	if err != nil {
		t.Fatalf("OpenScope: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, _, err := scope.CallMCP(ctx, "s", "t", nil)
		result <- err
	}()
	select {
	case <-fake.started:
	case <-time.After(2 * time.Second):
		t.Fatal("server-side scoped call never started")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("CallMCP returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("scoped CallMCP did not return promptly after context cancellation")
	}
	deadline := time.Now().Add(2 * time.Second)
	for fake.observedCtxErr() == nil {
		if time.Now().After(deadline) {
			t.Fatal("server-side scoped call context was never cancelled")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClient_Ping(t *testing.T) {
	client := loopback(t, &fakeBroker{})
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping err: %v", err)
	}
}

func TestClientServer_ListTools(t *testing.T) {
	client := loopback(t, &fakeBroker{tools: []ToolDescriptor{
		{Server: "deal_sheet", Tool: "lookup", Description: "d", InputSchema: map[string]any{"type": "object"}},
		{Server: "email", Tool: "send"},
	}})

	got, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(got) != 2 || got[0].Server != "deal_sheet" || got[0].Tool != "lookup" || got[1].Tool != "send" {
		t.Fatalf("ListTools = %+v, want the catalog round-tripped", got)
	}
	if got[0].InputSchema["type"] != "object" {
		t.Fatalf("InputSchema lost on the wire: %+v", got[0].InputSchema)
	}
}

func TestClientServer_ListAccounts(t *testing.T) {
	fake := &fakeBroker{accounts: []string{"client_a", "client_b"}}
	client := loopback(t, fake)

	got, err := client.ListAccounts(context.Background(), "magnite_mcp", []string{"MAGNITE_USERNAME", "MAGNITE_PASSWORD"})
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(got) != 2 || got[0] != "client_a" || got[1] != "client_b" {
		t.Fatalf("ListAccounts = %v, want the names round-tripped", got)
	}
	// The server (broker) is the one that resolves accounts, so it must receive the
	// target server + base vars.
	if fake.lastAccountServer != "magnite_mcp" || len(fake.lastBaseVars) != 2 {
		t.Fatalf("broker got (server=%q, baseVars=%v), want them forwarded", fake.lastAccountServer, fake.lastBaseVars)
	}
}

// TestClient_ClosedFailsCalls: after Close, new calls fail fast; and a call
// outstanding when the connection dies returns an error rather than hanging.
func TestClient_ClosedFailsCalls(t *testing.T) {
	t.Run("call after close", func(t *testing.T) {
		client := loopback(t, &fakeBroker{text: "x"})
		_ = client.Close()
		if _, _, err := client.CallMCP(context.Background(), "s", "t", nil); err == nil {
			t.Fatal("CallMCP after Close should fail")
		}
	})

	t.Run("outstanding call when conn dies", func(t *testing.T) {
		fake := &fakeBroker{release: make(chan struct{}), started: make(chan struct{})}
		defer close(fake.release)
		client := loopback(t, fake)

		result := make(chan error, 1)
		go func() {
			_, _, err := client.CallMCP(context.Background(), "s", "t", nil)
			result <- err
		}()
		<-fake.started
		_ = client.Close() // kill the connection mid-call

		select {
		case err := <-result:
			if err == nil {
				t.Fatal("an outstanding call should error when the client closes")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("outstanding call hung after Close")
		}
	})
}

// TestServer_UnknownMethod drives the server's default branch directly (the Client
// never sends an unknown method): an unrecognized method gets an error response.
func TestServer_UnknownMethod(t *testing.T) {
	cConn, sConn := net.Pipe()
	srv := NewServer(&fakeBroker{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, sConn); close(done) }()
	defer func() { _ = cConn.Close(); <-done }()

	// Hand-encode a bogus-method request and read the raw response.
	if err := json.NewEncoder(cConn).Encode(request{ID: 7, Method: "bogus"}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var resp response
	if err := json.NewDecoder(cConn).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.ID != 7 || resp.Err == "" {
		t.Fatalf("resp = %+v, want ID 7 with a non-empty Err for the unknown method", resp)
	}
}

// oneShotConn is an io.ReadWriteCloser that hands Serve exactly one request
// frame and then EOF, records every frame Serve writes, and flags a write that
// lands AFTER Serve has returned. It stands in for the socket so the test can
// observe the drain ordering directly, without a real peer racing it.
type oneShotConn struct {
	reader io.Reader

	mu            sync.Mutex
	out           bytes.Buffer
	serveReturned bool
	lateWrite     bool
}

func (c *oneShotConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c *oneShotConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serveReturned {
		c.lateWrite = true
	}
	return c.out.Write(p)
}

func (c *oneShotConn) Close() error { return nil }

func (c *oneShotConn) markReturned() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.serveReturned = true
}

// TestServe_PanicResponseIsWrittenBeforeDrainReturns pins the defer ORDER in
// every request goroutine: wg.Done must be registered first (so it runs last),
// because recoverBackendPanic is what writes the incident response. With the
// order reversed, wg.Done ran before the recovery write, Serve's drain saw the
// group empty and returned, and the parent could close the conn while the
// panic response was still unwritten — the client then hung until its own
// deadline instead of receiving the correlated error. Every request kind that
// contains a panic is driven through the same one-frame-then-EOF conn.
func TestServe_PanicResponseIsWrittenBeforeDrainReturns(t *testing.T) {
	const secret = "backend-secret-must-stay-in-the-broker"
	cases := []struct {
		name    string
		backend Backend
		req     request
	}{
		{"call", &fakeBroker{panicCall: secret}, request{ID: 7, Method: methodCall, Server: "s", Tool: "t"}},
		{"list_tools", &fakeBroker{panicListTools: secret}, request{ID: 8, Method: methodListTools}},
		{"list_accounts", &fakeBroker{panicListAccounts: secret}, request{ID: 9, Method: methodListAccounts, Server: "s"}},
		{"scope_open", &fakeScopedBroker{fakeBroker: &fakeBroker{}, panicOpen: secret}, request{ID: 10, Method: methodOpenScope}},
		{"scope_call", &fakeScopedBroker{fakeBroker: &fakeBroker{}, panicScopeCall: secret}, request{ID: 11, Method: methodCall, Scope: "scope-1", Server: "s", Tool: "t"}},
		{"scope_close", &fakeScopedBroker{fakeBroker: &fakeBroker{}, panicClose: secret}, request{ID: 12, Method: methodCloseScope, Scope: "scope-1"}},
		{"reload", &fakeScopedBroker{fakeBroker: &fakeBroker{}, panicReload: secret}, request{ID: 13, Method: methodReload}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := json.Marshal(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			conn := &oneShotConn{reader: bytes.NewReader(append(frame, '\n'))}
			// Repeat to give a wrong ordering many chances to lose the race.
			for i := 0; i < 50; i++ {
				conn.mu.Lock()
				conn.out.Reset()
				conn.serveReturned = false
				conn.mu.Unlock()
				conn.reader = bytes.NewReader(append(frame, '\n'))

				if err := NewServer(tc.backend).Serve(context.Background(), conn); err != nil {
					t.Fatalf("Serve: %v", err)
				}
				conn.markReturned()

				conn.mu.Lock()
				written := conn.out.String()
				late := conn.lateWrite
				conn.mu.Unlock()
				if late {
					t.Fatalf("iteration %d: the panic response was written AFTER Serve returned", i)
				}
				var resp response
				if err := json.Unmarshal([]byte(strings.TrimSpace(written)), &resp); err != nil {
					t.Fatalf("iteration %d: Serve returned with no complete response written (%q): %v", i, written, err)
				}
				if resp.ID != tc.req.ID || !strings.HasPrefix(resp.Err, "mcpbroker backend panic (incident inc_") {
					t.Fatalf("iteration %d: response = %+v, want the correlated panic error for id %d", i, resp, tc.req.ID)
				}
				if strings.Contains(written, secret) {
					t.Fatalf("iteration %d: panic value crossed the pipe: %s", i, written)
				}
			}
		})
	}
}

// TestClientServer_CallBudgetCrossesTheWire: the per-call budget the parent
// attaches with mcp.WithCallTimeout rides request.CallTimeoutMs and is
// re-attached to the child's call context, for base and scoped calls alike. A
// call without one carries none.
func TestClientServer_CallBudgetCrossesTheWire(t *testing.T) {
	fake := &fakeScopedBroker{fakeBroker: &fakeBroker{text: "ok"}, scopeID: "scope-1"}
	client := loopback(t, fake)
	ctx := mcp.WithCallTimeout(context.Background(), 17*time.Minute)

	if _, _, err := client.CallMCP(ctx, "openx_mcp", "merge", nil); err != nil {
		t.Fatal(err)
	}
	if d, ok := fake.observedCallTimeout(); !ok || d != 17*time.Minute {
		t.Fatalf("base call: child saw budget (%v, %v), want 17m", d, ok)
	}

	scope, err := client.OpenScope(context.Background(), ScopeSpec{Selection: []ScopeChoice{{Server: "openx_mcp"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := scope.CallMCP(mcp.WithCallTimeout(context.Background(), 1500*time.Millisecond), "openx_mcp", "merge", nil); err != nil {
		t.Fatal(err)
	}
	if d, ok := fake.observedCallTimeout(); !ok || d != 1500*time.Millisecond {
		t.Fatalf("scoped call: child saw budget (%v, %v), want 1.5s", d, ok)
	}

	if _, _, err := scope.CallMCP(context.Background(), "openx_mcp", "merge", nil); err != nil {
		t.Fatal(err)
	}
	if d, ok := fake.observedCallTimeout(); ok {
		t.Fatalf("call without a budget: child saw %v, want none", d)
	}
}
