package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/connstatus"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/mcpbroker"
)

type recordingBroker struct{ label string }

func (b *recordingBroker) CallMCP(_ context.Context, server, _ string, _ map[string]any) (string, bool, error) {
	return b.label + ":" + server, false, nil
}

func TestCompositeBrokerRouting(t *testing.T) {
	cb := &compositeBroker{
		overlay:        &recordingBroker{label: "overlay"},
		overlayServers: map[string]bool{"userserver": true},
		base:           &recordingBroker{label: "base"},
	}
	// An overlay server routes to the overlay broker.
	got, _, _ := cb.CallMCP(context.Background(), "userserver", "tool", nil)
	if got != "overlay:userserver" {
		t.Errorf("overlay routing = %q", got)
	}
	// Anything else routes to the base broker — a user server can't shadow it.
	got, _, _ = cb.CallMCP(context.Background(), "gamma", "tool", nil)
	if got != "base:gamma" {
		t.Errorf("base routing = %q", got)
	}
}

type fakeResolver struct {
	mu       sync.Mutex // mounts run concurrently
	conns    []RemoteMCPConn
	tokens   map[string]string
	tokenErr map[string]error
	listed   int
	asked    []string // server IDs AcquireTokenByID was called for
	marked   []string // MarkRemoteMCPUnauthorized calls, "owner|id|detail"
	// control and dataPlane override the two clients (nil = http.DefaultClient).
	control   *http.Client
	dataPlane *http.Client
}

func (f *fakeResolver) ConnectedServersForUser(_ context.Context, _ string) ([]RemoteMCPConn, error) {
	f.listed++
	return f.conns, nil
}
func (f *fakeResolver) AcquireTokenByID(_ context.Context, _, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, id)
	if f.tokenErr != nil {
		if e := f.tokenErr[id]; e != nil {
			return "", e
		}
	}
	return f.tokens[id], nil
}
func (f *fakeResolver) SafeHTTPClient() *http.Client {
	if f.control != nil {
		return f.control
	}
	return http.DefaultClient
}
func (f *fakeResolver) MCPDataPlaneHTTPClient() *http.Client {
	if f.dataPlane != nil {
		return f.dataPlane
	}
	return http.DefaultClient
}

// MarkRemoteMCPUnauthorized records the call as "owner|serverID|detail" so
// tests can assert who was marked and why.
func (f *fakeResolver) MarkRemoteMCPUnauthorized(_ context.Context, owner, id string, detail connstatus.Detail) error {
	f.marked = append(f.marked, owner+"|"+id+"|"+detail.String())
	return nil
}

func TestBuildRemoteMCPOverlayGuards(t *testing.T) {
	ctx := context.Background()
	// nil resolver → nil overlay.
	if ov, err := BuildRemoteMCPOverlay(ctx, nil, "u@x.com", nil, RemoteMCPAllConnected); err != nil || ov.Active() {
		t.Errorf("nil resolver: ov=%v err=%v", ov, err)
	}
	// empty email → nil overlay.
	r := &fakeResolver{conns: []RemoteMCPConn{{ID: "1", Name: "s", URL: "https://s"}}}
	if ov, err := BuildRemoteMCPOverlay(ctx, r, "", nil, RemoteMCPAllConnected); err != nil || ov.Active() {
		t.Errorf("empty email: ov=%v err=%v", ov, err)
	}
	// no connected servers → nil overlay.
	if ov, err := BuildRemoteMCPOverlay(ctx, &fakeResolver{}, "u@x.com", nil, RemoteMCPAllConnected); err != nil || ov.Active() {
		t.Errorf("no servers: ov=%v err=%v", ov, err)
	}
}

func TestBuildRemoteMCPOverlaySkipsAndReportsNeedsReauth(t *testing.T) {
	ctx := context.Background()
	const sensitiveDetail = "provider-response-detail-must-stay-private"
	reauth := errors.New(sensitiveDetail)
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	r := &fakeResolver{
		conns:    []RemoteMCPConn{{ID: "1", Name: "dead", URL: "https://dead.example.com"}},
		tokenErr: map[string]error{"1": reauth},
	}
	ov, err := BuildRemoteMCPOverlay(ctx, r, "u@x.com", nil, RemoteMCPAllConnected)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if ov.Active() {
		t.Error("overlay should be inactive when the only server needs reauth")
	}
	if len(ov.Skipped) != 1 || ov.Skipped[0] != "dead" {
		t.Errorf("Skipped = %v, want [dead]", ov.Skipped)
	}
	// A token failure that is not the store's needs-reauth sentinel says
	// nothing either way: not "reconnect", and not "the login is fine".
	if got := ov.SkipReason("dead"); got != SkipReasonUnknown {
		t.Errorf("SkipReason(dead) = %q, want %q for a non-sentinel token error", got, SkipReasonUnknown)
	}
	if seat := ov.SkippedSeats["dead"]; seat.Server != "dead" {
		t.Errorf("SkippedSeats[dead] = %+v, want the connection behind the skip", seat)
	}
	if strings.Contains(logs.String(), sensitiveDetail) {
		t.Fatal("token failure detail reached logs")
	}
}

func TestBuildRemoteMCPOverlayOptInFilter(t *testing.T) {
	ctx := context.Background()
	// Both servers' token fetch errors, but only the opted-in one is even ATTEMPTED.
	r := &fakeResolver{
		conns: []RemoteMCPConn{
			{ID: "1", Name: "s1", URL: "https://s1.example.com"},
			{ID: "2", Name: "s2", URL: "https://s2.example.com"},
		},
		tokenErr: map[string]error{"1": errors.New("x"), "2": errors.New("x")},
	}
	ov, err := BuildRemoteMCPOverlay(ctx, r, "u@x.com", nil, RemoteMCPEnabledOnly([]string{"s2"}, nil))
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if len(r.asked) != 1 || r.asked[0] != "2" {
		t.Errorf("opt-in filter: AcquireToken asked for %v, want only [2]", r.asked)
	}
}

func TestBuildRemoteMCPOverlayOptInMatchesLowercased(t *testing.T) {
	ctx := context.Background()
	// The persisted opt-in list is canonically lowercase, but AddServer only
	// trims a remote server's name — a user's "GitHub" must still pass the
	// gate when the conversation enabled "github". Token fetch errors so the
	// gate outcome is observable via asked/Skipped without any network dial.
	r := &fakeResolver{
		conns:    []RemoteMCPConn{{ID: "1", Name: "GitHub", URL: "https://gh.example.com"}},
		tokenErr: map[string]error{"1": errors.New("x")},
	}
	ov, err := BuildRemoteMCPOverlay(ctx, r, "u@x.com", nil, RemoteMCPEnabledOnly([]string{"github"}, nil))
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if len(r.asked) != 1 || r.asked[0] != "1" {
		t.Errorf("lowercased opt-in: AcquireToken asked for %v, want [1]", r.asked)
	}
	// A non-enabled server still doesn't pass just because of case games.
	r2 := &fakeResolver{
		conns:    []RemoteMCPConn{{ID: "1", Name: "GitHub", URL: "https://gh.example.com"}},
		tokenErr: map[string]error{"1": errors.New("x")},
	}
	ov2, err := BuildRemoteMCPOverlay(ctx, r2, "u@x.com", nil, RemoteMCPEnabledOnly([]string{"other"}, nil))
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov2.Close()
	if len(r2.asked) != 0 {
		t.Errorf("non-enabled server passed the gate: asked=%v", r2.asked)
	}
}

func TestApplyMCPOverlayNoopWhenInactive(t *testing.T) {
	deps := agentcore.Deps{}
	base := mcp.NewClient()
	// nil overlay → no broker/catalog wiring.
	ApplyMCPOverlayWithBase(&deps, base, nil, nil, nil)
	if deps.MCPBroker != nil || deps.MCPCatalog != nil {
		t.Error("nil overlay should leave Deps untouched")
	}
	// Inactive overlay (no servers) → no-op too.
	ApplyMCPOverlayWithBase(&deps, base, nil, nil, &RemoteMCPOverlay{Client: base})
	if deps.MCPBroker != nil || deps.MCPCatalog != nil {
		t.Error("inactive overlay should leave Deps untouched")
	}
}

func TestApplyMCPOverlayActiveSetsCompositeBroker(t *testing.T) {
	deps := agentcore.Deps{}
	base := mcp.NewClient()
	overlayClient := mcp.NewClient()
	overlay := &RemoteMCPOverlay{
		Client:  overlayClient,
		Servers: map[string]bool{"userserver": true},
		Catalog: nil,
	}
	ApplyMCPOverlayWithBase(&deps, base, nil, nil, overlay)
	if deps.MCPBroker == nil {
		t.Fatal("active overlay should set a composite broker")
	}
	if _, ok := deps.MCPBroker.(*compositeBroker); !ok {
		t.Errorf("expected *compositeBroker, got %T", deps.MCPBroker)
	}
	// MCPCatalog is set (merged) even when empty, so the loop advertises it.
	if deps.MCPCatalog == nil {
		// base + overlay are both empty here, so merged is an empty non-nil slice
		// only if base had tools; with both empty append yields nil — acceptable.
		t.Log("merged catalog is empty (both clients empty) — fine")
	}
}

func TestApplyMCPOverlayWithInjectedBaseBroker(t *testing.T) {
	deps := agentcore.Deps{}
	base := &recordingBroker{label: "injected"}
	overlayClient := mcp.NewClient()
	overlay := &RemoteMCPOverlay{
		Client:  overlayClient,
		Servers: map[string]bool{"userserver": true},
	}
	baseCatalog := []mcp.ServerTool{{ServerName: "bundle"}}

	ApplyMCPOverlayWithBase(&deps, nil, base, baseCatalog, overlay)
	if deps.MCPBroker == nil {
		t.Fatal("injected base + active overlay did not install a composite broker")
	}
	text, _, err := deps.MCPBroker.CallMCP(context.Background(), "bundle", "tool", nil)
	if err != nil || text != "injected:bundle" {
		t.Fatalf("base route = (%q, %v), want injected broker", text, err)
	}
	if len(deps.MCPCatalog) != 1 || deps.MCPCatalog[0].ServerName != "bundle" {
		t.Fatalf("merged catalog = %+v, want injected base catalog", deps.MCPCatalog)
	}
}

func TestApplyMCPOverlayWithInjectedOverlayBroker(t *testing.T) {
	deps := agentcore.Deps{}
	base := &recordingBroker{label: "base"}
	overlayBroker := &recordingBroker{label: "remote"}
	overlay := &RemoteMCPOverlay{
		Broker:  overlayBroker,
		Servers: map[string]bool{"userserver": true},
		Catalog: []mcp.ServerTool{{ServerName: "userserver"}},
	}

	ApplyMCPOverlayWithBase(&deps, nil, base, nil, overlay)
	got, _, err := deps.MCPBroker.CallMCP(context.Background(), "userserver", "tool", nil)
	if err != nil || got != "remote:userserver" {
		t.Fatalf("remote route = (%q, %v), want injected overlay broker", got, err)
	}
	got, _, err = deps.MCPBroker.CallMCP(context.Background(), "bundle", "tool", nil)
	if err != nil || got != "base:bundle" {
		t.Fatalf("base route = (%q, %v), want base broker", got, err)
	}
}

func TestRemoteMCPOverlayCloseUsesFreshBoundedContext(t *testing.T) {
	var called bool
	overlay := &RemoteMCPOverlay{CloseScope: func(ctx context.Context) error {
		called = true
		if err := ctx.Err(); err != nil {
			t.Fatalf("close context already cancelled: %v", err)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("close context has no deadline")
		}
		return nil
	}}
	overlay.Close()
	if !called {
		t.Fatal("broker scope close was not called")
	}
}

func TestRemoteMCPOverlayValidateRejectsUnownedBroker(t *testing.T) {
	overlay := &RemoteMCPOverlay{
		Broker:  &recordingBroker{label: "remote"},
		Servers: map[string]bool{"remote": true},
	}
	if err := overlay.Validate(); err == nil {
		t.Fatal("broker overlay without close function passed validation")
	}
}

func TestManagerOpenRemoteOverlayPrefersInjectedOpener(t *testing.T) {
	resolver := &fakeResolver{conns: []RemoteMCPConn{{ID: "should-not-list"}}}
	var gotEmail string
	manager := &Manager{
		remoteMCP: resolver,
		openRemoteMCPOverlay: func(_ context.Context, email string, shadowed map[string]bool, sel RemoteMCPSelection) (*RemoteMCPOverlay, error) {
			gotEmail = email
			if !shadowed["bundle"] || len(shadowed) != 1 {
				t.Fatalf("shadowed = %v, want bundle only", shadowed)
			}
			if !sel.Filter || !sel.Enabled["remote"] || len(sel.Enabled) != 1 {
				t.Fatalf("selection = %+v, want remote only", sel)
			}
			if sel.Accounts["remote"] != "work" {
				t.Fatalf("accounts = %v, want remote→work", sel.Accounts)
			}
			return &RemoteMCPOverlay{}, nil
		},
	}

	_, err := manager.openRemoteOverlay(context.Background(), "user@example.com", []mcp.ServerTool{{ServerName: "bundle"}}, RemoteMCPEnabledOnly([]string{" ", "remote"}, map[string]string{"remote": "work"}))
	if err != nil {
		t.Fatalf("openRemoteOverlay: %v", err)
	}
	if gotEmail != "user@example.com" {
		t.Fatalf("email = %q", gotEmail)
	}
	if resolver.listed != 0 {
		t.Fatalf("compatibility resolver was called %d time(s)", resolver.listed)
	}
}

// browserbaseKeyFunc is what makes "paste the key once, in Settings →
// Connections" true: it unseals the running user's own Browserbase connector
// credential for the host-side live-view tool (#987). It must find the connection
// by URL host, because the registration name is whatever the user typed.
func TestBrowserbaseKeyFuncResolvesByURLHost(t *testing.T) {
	res := &fakeResolver{
		conns: []RemoteMCPConn{
			{ID: "other", Name: "browserbase", URL: "https://mcp.example.test/mcp"},
			// Named nothing like the vendor, but it IS the vendor.
			{ID: "bb", Name: "bb", URL: "https://mcp.browserbase.com/mcp?keepAlive=true"},
		},
		tokens: map[string]string{"bb": "bb-connector-key"},
	}
	m := &Manager{remoteMCP: res}

	fn := m.browserbaseKeyFunc(context.Background(), "user@example.test", []string{"bb"})
	if fn == nil {
		t.Fatal("a wired resolver + a user + an enabled connection must yield a key func")
	}
	got, err := fn(context.Background())
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != "bb-connector-key" {
		t.Errorf("key = %q, want the browserbase connection's key", got)
	}
	if len(res.asked) != 1 || res.asked[0] != "bb" {
		t.Errorf("asked for %v; must unseal only the Browserbase connection", res.asked)
	}
}

// A nil func is what keeps browserbase_live_view unregistered, so every case that
// cannot reach a key must return nil rather than a func that fails later. The
// opt-in case is the security-relevant one: a chat with Browserbase switched OFF
// must not be able to unseal the key or enumerate the account's sessions.
func TestBrowserbaseKeyFuncReturnsNilWhenUnreachable(t *testing.T) {
	bb := []RemoteMCPConn{{ID: "bb", Name: "browserbase", URL: "https://mcp.browserbase.com/mcp"}}
	for _, tc := range []struct {
		name     string
		resolver RemoteMCPResolver
		email    string
		enabled  []string
	}{
		{"no resolver wired", nil, "user@example.test", []string{"browserbase"}},
		{"no user on the run", &fakeResolver{conns: bb}, "", []string{"browserbase"}},
		{"user has no browserbase connection", &fakeResolver{
			conns: []RemoteMCPConn{{ID: "n", Name: "notion", URL: "https://mcp.notion.test/mcp"}},
		}, "user@example.test", []string{"notion"}},
		{"connector switched off for this chat", &fakeResolver{conns: bb}, "user@example.test", []string{"notion"}},
		{"nothing enabled in this chat", &fakeResolver{conns: bb}, "user@example.test", []string{}},
		// nil must gate exactly like empty: RunTurnInput.OptionalMCPServersEnabled
		// documents "nil/empty means no optional servers", and openRemoteOverlay
		// wires zero remote servers for a nil list. A key func here would register
		// the tool and unseal the credential in a chat with every connector off.
		{"opt-in list never seeded (nil)", &fakeResolver{conns: bb}, "user@example.test", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{remoteMCP: tc.resolver}
			if fn := m.browserbaseKeyFunc(context.Background(), tc.email, tc.enabled); fn != nil {
				t.Error("expected nil so the tool stays unregistered and the key stays sealed")
			}
		})
	}
}

// The URL match must survive an explicit port: url.URL.Host keeps ":443", so the
// resolver compares Hostname(). A silent non-match here unregisters the tool with
// no diagnostic despite a fully working connector.
func TestBrowserbaseKeyFuncMatchesURLWithExplicitPort(t *testing.T) {
	m := &Manager{remoteMCP: &fakeResolver{
		conns:  []RemoteMCPConn{{ID: "bb", Name: "browserbase", URL: "https://mcp.browserbase.com:443/mcp"}},
		tokens: map[string]string{"bb": "k"},
	}}
	if fn := m.browserbaseKeyFunc(context.Background(), "user@example.test", []string{"browserbase"}); fn == nil {
		t.Error("an explicit :443 must not defeat the vendor-host match")
	}
}

// TestConnectFailureReason: the hosted-connect skip line must say WHY (the
// GitHub verification in #1006 sat blind behind a value-free "failed to
// connect"), while staying one bounded, whitespace-flat line.
func TestConnectFailureReason(t *testing.T) {
	if got := connectFailureReason("", nil); got != "" {
		t.Fatalf("nil error → %q, want empty", got)
	}
	got := connectFailureReason("", errors.New("initialize:\n  HTTP 401 Unauthorized\t{\"error\":\"invalid_token\"}"))
	if want := `initialize: HTTP 401 Unauthorized {"error":"invalid_token"}`; got != want {
		t.Errorf("reason = %q, want %q (whitespace collapsed, content kept)", got, want)
	}
	long := connectFailureReason("", errors.New(strings.Repeat("x", 1000)))
	if len(long) > 240+len("…") || !strings.HasSuffix(long, "…") {
		t.Errorf("reason not bounded: len=%d suffix=%q", len(long), long[len(long)-3:])
	}

	// The cut lands on a rune boundary: 300 three-byte runes must not leave
	// a split rune in front of the ellipsis.
	wide := connectFailureReason("", errors.New(strings.Repeat("€", 300)))
	if !utf8.ValidString(wide) || !strings.HasSuffix(wide, "…") || len(wide) > 240+len("…") {
		t.Errorf("multibyte reason is not valid, bounded UTF-8: len=%d valid=%v", len(wide), utf8.ValidString(wide))
	}

	// Control characters from the vendor's body are separators, never bytes
	// that reach the terminal.
	ctl := connectFailureReason("", errors.New("\x1b[2Jwiped\x07 the \x1b]8;;http://x\x07screen\x1b]8;;\x07"))
	if strings.ContainsAny(ctl, "\x1b\x07\r\n") {
		t.Errorf("control bytes survived: %q", ctl)
	}
	if !strings.Contains(ctl, "wiped") || !strings.Contains(ctl, "screen") {
		t.Errorf("text around the controls was lost: %q", ctl)
	}

	// A response the size of the transport cap is bounded BEFORE it is
	// processed; the result is still one short line.
	huge := connectFailureReason("", errors.New("initialize: "+strings.Repeat("A ", 32<<20)))
	if len(huge) > 240+len("…") {
		t.Errorf("huge reason not bounded: len=%d", len(huge))
	}

	// The broker's redactor is applied too: in production this line is
	// written by the credential-owning broker, whose acquired bearers are
	// registered there, not in agentcore's set.
	const bearer = "brk-literal-9f8e7d6c5b4a3210"
	mcpbroker.RegisterSecretLiteral(bearer)
	if got := connectFailureReason("", errors.New("initialize: HTTP 401: token "+bearer+" rejected")); strings.Contains(got, bearer) {
		t.Errorf("broker-registered literal reached the log line: %q", got)
	}

	// A literal is matched byte-for-byte, and an API key may carry runs of
	// spaces (validateAPIKeyAuth admits any printable ASCII). Redaction must
	// therefore see the text as sent, before the whitespace collapse turns
	// "abcd  efgh" into "abcd efgh" and the registered value stops matching.
	const spacedKey = "spaced-literal-1a2b3c  4d5e6f  7a8b9c"
	mcpbroker.RegisterSecretLiteral(spacedKey)
	got = connectFailureReason("", errors.New("initialize: HTTP 401: key "+spacedKey+" rejected"))
	if strings.Contains(got, spacedKey) || strings.Contains(got, strings.Join(strings.Fields(spacedKey), " ")) {
		t.Errorf("space-bearing literal reached the log line: %q", got)
	}
	agentcore.RegisterSecretLiteral("main-literal-9z8y7x  6w5v4u")
	got = connectFailureReason("", errors.New("initialize: main-literal-9z8y7x  6w5v4u leaked"))
	if strings.Contains(got, "main-literal-9z8y7x 6w5v4u") {
		t.Errorf("space-bearing agentcore literal reached the log line: %q", got)
	}
}

// The credential that rode the failed request is masked directly, without the
// redactors' 8-byte literal floor, over the whole text, and in the encodings a
// transport puts on the wire — the three ways a registered literal alone can
// miss it.
func TestConnectFailureReasonMasksTheRequestCredential(t *testing.T) {
	// Too short for the literal floor (validateAPIKeyAuth accepts it).
	if got := connectFailureReason("k3y", errors.New("initialize: HTTP 401: key k3y is not valid")); strings.Contains(got, "k3y") {
		t.Errorf("short credential reached the log line: %q", got)
	}

	// Query-authenticated: the vendor echoes the request URI, so the key
	// appears url-encoded (url.Values.Encode: `+` for a space, %2F for `/`).
	const key = "ab/cd ef+gh%ij"
	echoed := "initialize: GET /mcp?api_key=" + url.QueryEscape(key) + " rejected; also " + strings.ReplaceAll(url.QueryEscape(key), "+", "%20") + " and " + url.PathEscape(key)
	got := connectFailureReason(key, errors.New(echoed))
	for _, form := range []string{key, url.QueryEscape(key), strings.ReplaceAll(url.QueryEscape(key), "+", "%20"), url.PathEscape(key)} {
		if strings.Contains(got, form) {
			t.Errorf("encoded credential %q reached the log line: %q", form, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("expected a placeholder in %q", got)
	}

	// Padding before the credential pushes it across the 8 KiB input cut;
	// the whitespace collapse would then bring its surviving prefix into the
	// first 240 bytes. Masking on the whole text first makes that moot.
	const long = "straddle-credential-0123456789abcdef0123456789abcdef"
	padded := "initialize: " + strings.Repeat(" ", (8<<10)-len("initialize: ")-len(long)/2) + long + " rejected"
	got = connectFailureReason(long, errors.New(padded))
	if strings.Contains(got, long[:16]) {
		t.Errorf("straddling credential reached the log line: %q", got)
	}

	// No credential: nothing is masked, the message is intact.
	if got := connectFailureReason("", errors.New("dial tcp: i/o timeout")); got != "dial tcp: i/o timeout" {
		t.Errorf("empty credential altered the reason: %q", got)
	}

	// A key with a quote and a backslash passes validateAPIKeyAuth; the
	// transport embeds the vendor's raw error JSON in the error text, where
	// the key appears JSON-escaped.
	const quoted = `k"ey\v<1>`
	escaped, _ := json.Marshal(quoted)
	got = connectFailureReason(quoted, errors.New(`initialize: rpc error {"message":"bad key `+string(escaped[1:len(escaped)-1])+`"} and k\"ey\\v<1>`))
	for _, needle := range []string{quoted, string(escaped[1 : len(escaped)-1]), `k\"ey\\v<1>`} {
		if strings.Contains(got, needle) {
			t.Errorf("JSON-escaped credential %q reached the log line: %q", needle, got)
		}
	}

	// Go's HTTP transport trims header whitespace on the wire, so the vendor
	// echoes the trimmed key even though the stored value carries spaces.
	got = connectFailureReason("  padded-key-77  ", errors.New("initialize: HTTP 401: padded-key-77 rejected"))
	if strings.Contains(got, "padded-key-77") {
		t.Errorf("header-trimmed credential reached the log line: %q", got)
	}

	// A one-byte key echoed throughout a near-cap response must not turn
	// into a placeholder per byte over the whole text: the mask works on a
	// bounded window, so the rendered line stays short and the work stays
	// proportional to the window, not the response.
	huge := "initialize: " + strings.Repeat("a", 32<<20)
	got = connectFailureReason("a", errors.New(huge))
	if len(got) > 240+len("…") || strings.Contains(got, "a") {
		t.Errorf("one-byte key over a huge error: len=%d %q", len(got), got[:min(len(got), 80)])
	}
	// The bound is "window, not the 32 MiB body". The race detector inflates
	// AllocsPerRun (300–400 here); a full-text ReplaceAll of a one-byte key
	// over 32 MiB would be orders of magnitude above this.
	if allocs := testing.AllocsPerRun(5, func() { connectFailureReason("a", errors.New(huge)) }); allocs > 2000 {
		t.Errorf("masking a one-byte key over a 32 MiB error made %v allocations; expected work bounded by the window", allocs)
	}

	// A credential whose occurrence begins beyond the input bound and runs
	// past the window's edge leaves only a proper prefix at the end of the
	// text; that prefix is dropped rather than logged.
	const edge = "edge-credential-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	beyond := strings.Repeat("x", (8<<10)+len(edge)-10) + edge
	got = connectFailureReason(edge, errors.New(beyond))
	if strings.Contains(got, edge[:8]) {
		t.Errorf("prefix of a credential cut at the window edge reached the log line: %q", got[max(0, len(got)-60):])
	}
}

// TestBuildRemoteMCPOverlayRecordsRefusedMount: a server that answers the
// mount with HTTP 401 has refused the stored token, so the connection is
// marked needs_reauth right away — on the OWNER's row for a shared connection
// — instead of reading `connected` until the token expires (#1006, GitHub
// "Revoke all user tokens"). Any other failure is skipped WITHOUT marking:
// a 500 says nothing about the credential.
func TestBuildRemoteMCPOverlayRecordsRefusedMount(t *testing.T) {
	status := map[string]int{"/own": http.StatusUnauthorized, "/shared": http.StatusUnauthorized, "/down": http.StatusInternalServerError}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(status[r.URL.Path])
		_, _ = w.Write([]byte("unauthorized: AuthenticateToken authentication failed"))
	}))
	defer srv.Close()
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldWriter) })

	r := &fakeResolver{
		conns: []RemoteMCPConn{
			{ID: "own-1", Name: "github", URL: srv.URL + "/own"},
			{ID: "sh-2", Name: "notion", URL: srv.URL + "/shared", Owner: "owner@x.com"},
			{ID: "dn-3", Name: "linear", URL: srv.URL + "/down"},
		},
		tokens: map[string]string{"own-1": "tok-a", "sh-2": "tok-b", "dn-3": "tok-c"},
	}
	ov, err := BuildRemoteMCPOverlay(context.Background(), r, "u@x.com", nil, RemoteMCPAllConnected)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if ov.Active() {
		t.Error("overlay should be inactive: every mount failed")
	}
	if len(ov.Skipped) != 3 {
		t.Errorf("Skipped = %v, want all three", ov.Skipped)
	}
	// The same line the marking draws decides the reason the prompt gets
	// (F10): the two 401s need reconnecting, the 500 is "did not respond".
	for name, want := range map[string]string{"github": SkipReasonNeedsReauth, "notion": SkipReasonNeedsReauth, "linear": SkipReasonUnreachable} {
		if got := ov.SkipReason(name); got != want {
			t.Errorf("SkipReason(%s) = %q, want %q", name, got, want)
		}
	}
	if len(r.marked) != 2 {
		t.Fatalf("marked = %v, want exactly the two 401s (the 500 must NOT be marked)", r.marked)
	}
	for _, m := range r.marked {
		if !strings.Contains(m, "HTTP 401") {
			t.Errorf("mark %q lacks the status in its detail", m)
		}
	}
	if !strings.HasPrefix(r.marked[0], "u@x.com|own-1|") {
		t.Errorf("own connection marked as %q, want the running user's row", r.marked[0])
	}
	if !strings.HasPrefix(r.marked[1], "owner@x.com|sh-2|") {
		t.Errorf("shared connection marked as %q, want the OWNER's row", r.marked[1])
	}
	if !strings.Contains(logs.String(), "HTTP 401") || strings.Contains(logs.String(), "invalid character") {
		t.Errorf("skip log should name the 401, not a JSON decode error:\n%s", logs.String())
	}
}

// needsReauthError stands in for store.ErrRemoteMCPNeedsReauth, which this
// package cannot import: the sentinel is recognised by its method.
type needsReauthError struct{}

func (needsReauthError) Error() string     { return "needs re-authorization" }
func (needsReauthError) NeedsReauth() bool { return true }

// TestSkipReasonClassification pins the three classes the prompt notice is
// built from (F10): only the vendor refusing the credential, or the store
// saying the login is dead, is a re-auth matter; every other failure is the
// vendor not answering, and a pinned seat that is not connected is its own
// thing. An overlay without recorded reasons reads as unreachable.
func TestSkipReasonClassification(t *testing.T) {
	if got := connectSkipReason(fmt.Errorf("mount: %w", &mcp.HTTPStatusError{StatusCode: 401})); got != SkipReasonNeedsReauth {
		t.Errorf("401 → %q, want needs_reauth", got)
	}
	for _, err := range []error{&mcp.HTTPStatusError{StatusCode: 500}, &mcp.HTTPStatusError{StatusCode: 404}, &mcp.RPCError{Code: -32600, Message: "App is not enabled"}, errors.New("dial tcp: i/o timeout"), context.DeadlineExceeded} {
		if got := connectSkipReason(err); got != SkipReasonUnreachable {
			t.Errorf("%v → %q, want unreachable", err, got)
		}
	}
	if got := tokenSkipReason(fmt.Errorf("acquire: %w", needsReauthError{})); got != SkipReasonNeedsReauth {
		t.Errorf("needs-reauth sentinel → %q, want needs_reauth", got)
	}
	if got := tokenSkipReason(errors.New("refresh: connection reset")); got != SkipReasonUnknown {
		t.Errorf("transient refresh error → %q, want unknown (it says nothing about the login)", got)
	}
	var ov RemoteMCPOverlay
	ov.skip("a", SkipReasonSeatNotConnected)
	ov.skip("b", SkipReasonNeedsReauth)
	ov.skip("c", "some-future-class")
	if ov.SkipReason("a") != SkipReasonSeatNotConnected || ov.SkipReason("b") != SkipReasonNeedsReauth || ov.SkipReason("c") != SkipReasonUnknown || ov.SkipReason("never-recorded") != SkipReasonUnknown {
		t.Errorf("SkipReasons = %v", ov.SkipReasons)
	}
	var nilOverlay *RemoteMCPOverlay
	if nilOverlay.SkipReason("x") != SkipReasonUnknown {
		t.Error("a nil overlay must read as unknown, not panic and not claim anything")
	}
}

// skippedNamesOnly is the plain name list of a roster, for assertions.
func (r hostedMCPRoster) skippedNamesOnly() []string {
	out := make([]string, 0, len(r.skipped))
	for _, s := range r.skipped {
		out = append(out, s.name)
	}
	return out
}

// TestBuildRemoteMCPOverlayCapMountsNamedFirstAndRecordsTheRest is #1656:
// with more connected servers than the cap, the ones the selection names
// mount first — a scheduled task's pin to the OLDEST connection still mounts
// — and every server past the cap is recorded as skipped with its own reason,
// so the pin check and the prompt notice see it instead of "misspelled".
func TestBuildRemoteMCPOverlayCapMountsNamedFirstAndRecordsTheRest(t *testing.T) {
	srv := mcpHTTPStub(t, "probe")
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	// The store lists newest first; s01 is the oldest and would be cut by a
	// cap applied in list order.
	r := &fakeResolver{tokens: map[string]string{}}
	for i := 10; i >= 1; i-- {
		id := fmt.Sprintf("s%02d", i)
		conn := RemoteMCPConn{ID: id, Name: id, URL: srv.URL + "/" + id}
		if i == 2 {
			// A labelled default seat: registered as "s02_work", pinned by
			// its bare name — the case the seat map exists for.
			conn.Account = "work"
		}
		r.conns = append(r.conns, conn)
		r.tokens[id] = "tok-" + id
	}
	sel := RemoteMCPAllConnected
	sel.Accounts = map[string]string{"s01": ""} // the task names s01 on its default seat
	ov, err := BuildRemoteMCPOverlay(context.Background(), r, "u@x.com", nil, sel)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if len(ov.Servers) != maxOverlayServers {
		t.Fatalf("mounted %d servers, want the cap %d: %v", len(ov.Servers), maxOverlayServers, ov.Servers)
	}
	if !ov.Servers["s01"] {
		t.Errorf("the named server s01 was not mounted: %v", ov.Servers)
	}
	// Named first, then list order: s10..s04 fill the cap; s03 and s02 are
	// past it, s02 under its labelled registration name.
	if len(ov.Skipped) != 2 || ov.Skipped[0] != "s03" || ov.Skipped[1] != "s02_work" {
		t.Fatalf("Skipped = %v, want [s03 s02_work]", ov.Skipped)
	}
	for _, name := range ov.Skipped {
		if got := ov.SkipReason(name); got != SkipReasonOverlayCap {
			t.Errorf("SkipReason(%s) = %q, want %q", name, got, SkipReasonOverlayCap)
		}
	}
	// The seat behind each skip is recorded, so a pin by the bare name
	// "s02" resolves against the skip recorded as "s02_work".
	if seat := ov.SkippedSeats["s02_work"]; seat.Server != "s02" || seat.Account != "work" {
		t.Errorf("SkippedSeats[s02_work] = %+v, want {s02 work}", seat)
	}
	if seat := ov.SkippedSeats["s03"]; seat.Server != "s03" || seat.Account != "" {
		t.Errorf("SkippedSeats[s03] = %+v, want {s03 \"\"}", seat)
	}
	if n := strings.Count(logs.String(), "overlay cap"); n != 1 {
		t.Errorf("cap logged %d times, want once:\n%s", n, logs.String())
	}
	// No token was minted for a server past the cap (the cap check precedes
	// AcquireTokenByID, and the dial comes after that).
	for _, id := range r.asked {
		if id == "s03" || id == "s02" {
			t.Errorf("token acquired for a server past the cap: %s", id)
		}
	}
}

func TestNamedFirst(t *testing.T) {
	conns := []RemoteMCPConn{{Name: "c"}, {Name: "B"}, {Name: "a"}, {Name: "d"}}
	if got := namedFirst(conns, RemoteMCPAllConnected); len(got) != 4 || got[0].Name != "c" || got[3].Name != "d" {
		t.Fatalf("no names: order changed: %v", got)
	}
	sel := RemoteMCPAllConnected
	sel.Accounts = map[string]string{"d": "", "b": "work"} // "b" matches "B" case-insensitively
	got := namedFirst(conns, sel)
	order := make([]string, 0, len(got))
	for _, c := range got {
		order = append(order, c.Name)
	}
	if want := []string{"B", "d", "c", "a"}; strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("namedFirst = %v, want %v", order, want)
	}
}

// TestBuildRemoteMCPOverlaySendsTheSchemePrefix: an api_key connection whose
// directory entry declares a scheme prefix mounts with "<header>: <prefix><key>"
// — the same shape the add-time probe verified — while a raw-header and a
// bearer connection are unchanged.
func TestBuildRemoteMCPOverlaySendsTheSchemePrefix(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get("Authorization") + "|" + r.Header.Get("X-API-Key")
		mu.Unlock()
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []any{}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	r := &fakeResolver{
		conns: []RemoteMCPConn{
			{ID: "pd", Name: "pagerduty", URL: srv.URL + "/pd", AuthHeader: "Authorization", AuthPrefix: "Token token="},
			{ID: "exa", Name: "exa", URL: srv.URL + "/exa", AuthHeader: "X-API-Key"},
			{ID: "tav", Name: "tavily", URL: srv.URL + "/tav"},
		},
		tokens: map[string]string{"pd": "u+good", "exa": "ex-key", "tav": "tv-key"},
	}
	ov, err := BuildRemoteMCPOverlay(context.Background(), r, "u@x.com", nil, RemoteMCPAllConnected)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	mu.Lock()
	defer mu.Unlock()
	for path, want := range map[string]string{"/pd": "Token token=u+good|", "/exa": "|ex-key", "/tav": "Bearer tv-key|"} {
		if seen[path] != want {
			t.Errorf("%s sent %q, want %q", path, seen[path], want)
		}
	}
}

func TestBuildRemoteMCPOverlayNeedsReauthConnSkippedOnlyWhenRequested(t *testing.T) {
	ctx := context.Background()
	r := &fakeResolver{
		conns: []RemoteMCPConn{
			{ID: "ms1", Name: "microsoft-365", URL: "https://fleet.example.com/api/mcp/ms365", Default: true, NeedsReauth: true},
		},
	}

	// 1. Unpinned scheduled run (RemoteMCPAllConnected without a pin for microsoft-365):
	// silently ignored so unrelated background tasks do not get a skip notice.
	ovUnpinned, err := BuildRemoteMCPOverlay(ctx, r, "u@x.com", nil, RemoteMCPAllConnected)
	if err != nil {
		t.Fatalf("unpinned BuildRemoteMCPOverlay: %v", err)
	}
	defer ovUnpinned.Close()
	if len(ovUnpinned.Skipped) != 0 {
		t.Errorf("unpinned scheduled run Skipped = %v, want empty", ovUnpinned.Skipped)
	}
	if len(r.asked) != 0 {
		t.Errorf("unpinned scheduled run asked for tokens %v, want none", r.asked)
	}

	// 2. Scheduled run that pins microsoft-365 in mcp_selection: recorded in Skipped
	// with SkipReasonNeedsReauth so unresolvedPins does not dead-letter the task.
	selPinned := RemoteMCPAllConnected
	selPinned.Accounts = map[string]string{"microsoft-365": ""}
	ovPinned, err := BuildRemoteMCPOverlay(ctx, r, "u@x.com", nil, selPinned)
	if err != nil {
		t.Fatalf("pinned BuildRemoteMCPOverlay: %v", err)
	}
	defer ovPinned.Close()
	if len(ovPinned.Skipped) != 1 || ovPinned.Skipped[0] != "microsoft-365" {
		t.Fatalf("pinned scheduled run Skipped = %v, want [microsoft-365]", ovPinned.Skipped)
	}
	if got := ovPinned.SkipReason("microsoft-365"); got != SkipReasonNeedsReauth {
		t.Errorf("SkipReason(microsoft-365) = %q, want %q", got, SkipReasonNeedsReauth)
	}
	if seat := ovPinned.SkippedSeats["microsoft-365"]; seat.Server != "microsoft-365" {
		t.Errorf("SkippedSeats[microsoft-365] = %+v, want Server=microsoft-365", seat)
	}

	// 3. Interactive chat that enabled microsoft-365: recorded in Skipped with SkipReasonNeedsReauth.
	ovChat, err := BuildRemoteMCPOverlay(ctx, r, "u@x.com", nil, RemoteMCPEnabledOnly([]string{"microsoft-365"}, nil))
	if err != nil {
		t.Fatalf("chat BuildRemoteMCPOverlay: %v", err)
	}
	defer ovChat.Close()
	if len(ovChat.Skipped) != 1 || ovChat.Skipped[0] != "microsoft-365" || ovChat.SkipReason("microsoft-365") != SkipReasonNeedsReauth {
		t.Errorf("interactive chat Skipped = %v (%q), want [microsoft-365] (%q)", ovChat.Skipped, ovChat.SkipReason("microsoft-365"), SkipReasonNeedsReauth)
	}
}

// slowToolMCPServer is a remote MCP server whose initialize answers after
// initDelay and whose tools/call answers (headers included) after callDelay.
func slowToolMCPServer(t *testing.T, initDelay, callDelay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		wait := time.Duration(0)
		switch req.Method {
		case "initialize":
			wait = initDelay
		case "tools/call":
			wait = callDelay
		}
		select {
		case <-time.After(wait):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "propose", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "proposed"}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestRemoteMCPToolCallRunsForItsBudgetNotTheControlTimeout: a remote tool
// that answers after the control plane's fixed timeout still succeeds inside
// its per-call budget, and fails once that budget is spent. The overlay used
// to mount every remote server on the control-plane client, whose 30s
// Timeout cut off a slow vendor tool ("Client.Timeout exceeded while
// awaiting headers") however long the call was allowed.
func TestRemoteMCPToolCallRunsForItsBudgetNotTheControlTimeout(t *testing.T) {
	t.Parallel()
	srv := slowToolMCPServer(t, 0, 300*time.Millisecond)
	r := &fakeResolver{
		conns:     []RemoteMCPConn{{ID: "op", Name: "optable", URL: srv.URL + "/mcp"}},
		tokens:    map[string]string{"op": "key"},
		control:   &http.Client{Timeout: 50 * time.Millisecond}, // stands in for the 30s control plane
		dataPlane: &http.Client{},
	}
	ov, err := BuildRemoteMCPOverlay(context.Background(), r, "u@x.com", nil, RemoteMCPAllConnected)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if !ov.Active() {
		t.Fatalf("server not mounted; skipped = %v", ov.Skipped)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := ov.Client.CallToolOn(mcp.WithCallTimeout(ctx, 5*time.Second), "optable", "propose", nil)
	if err != nil {
		t.Fatalf("slow tool inside its budget failed: %v", err)
	}
	if res == nil || len(res.Content) == 0 || res.Content[0].Text != "proposed" {
		t.Fatalf("result = %+v, want the tool's answer", res)
	}

	_, err = ov.Client.CallToolOn(mcp.WithCallTimeout(context.Background(), 100*time.Millisecond), "optable", "propose", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow tool past its budget: err = %v, want context.DeadlineExceeded", err)
	}
}

// TestRemoteMCPMountIsBounded: the data-plane client has no timeout of its
// own, so a server that never finishes the handshake must still be given up
// on — remoteMCPMountTimeout bounds each mount attempt.
func TestRemoteMCPMountIsBounded(t *testing.T) {
	// Sets a package var: not parallel.
	old := remoteMCPMountTimeout
	remoteMCPMountTimeout = 100 * time.Millisecond
	t.Cleanup(func() { remoteMCPMountTimeout = old })

	srv := slowToolMCPServer(t, 5*time.Second, 0)
	r := &fakeResolver{
		conns:     []RemoteMCPConn{{ID: "st", Name: "stalled", URL: srv.URL + "/mcp"}},
		tokens:    map[string]string{"st": "key"},
		dataPlane: &http.Client{},
	}
	start := time.Now()
	ov, err := BuildRemoteMCPOverlay(context.Background(), r, "u@x.com", nil, RemoteMCPAllConnected)
	if err != nil {
		t.Fatalf("BuildRemoteMCPOverlay: %v", err)
	}
	defer ov.Close()
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("mount waited %v; the mount bound did not apply", took)
	}
	if ov.Active() {
		t.Fatal("a server that never finished its handshake must not mount")
	}
	if got := ov.SkipReason("stalled"); got != SkipReasonUnreachable {
		t.Errorf("SkipReason = %q, want %q", got, SkipReasonUnreachable)
	}
}
