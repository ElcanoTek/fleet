package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/admission"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/mcp"
)

// recordingSink is an EventSink that captures every emitted (event, payload) so
// a test can assert the SSE event vocabulary RunTurn produces.
type recordingSink struct {
	mu     sync.Mutex
	events []recordedEvent
	// onEmit, when set, sees each event right after it is recorded, on the
	// emitting goroutine, so a test can act at an exact point of the turn.
	onEmit func(event string, payload any)
}

type recordedEvent struct {
	name    string
	payload any
}

func (r *recordingSink) Emit(event string, payload any) {
	r.mu.Lock()
	r.events = append(r.events, recordedEvent{event, payload})
	onEmit := r.onEmit
	r.mu.Unlock()
	if onEmit != nil {
		onEmit(event, payload)
	}
}

func (r *recordingSink) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.events))
	for i, e := range r.events {
		out[i] = e.name
	}
	return out
}

func (r *recordingSink) has(name string) bool {
	for _, n := range r.names() {
		if n == name {
			return true
		}
	}
	return false
}

// newFakeLLMManager builds a real *Manager wired to the wire-compatible fake LLM
// (reached via OPENROUTER_BASE_URL, so no real key) with MockMode=true, which
// gives a host-mode sandbox pool — no podman or sandbox image required. This is
// the always-on (provider-free, DB-free) seam from issue #49: it exercises the
// genuine Manager.RunTurn assembly (prompt + sandbox + model + history →
// agentcore.Run), not a mock of it.
func newFakeLLMManager(t *testing.T, fake *fakellm.Server) *Manager {
	return newFakeLLMManagerWithOptions(t, fake, nil)
}

func newFakeLLMManagerWithOptions(t *testing.T, fake *fakellm.Server, apply func(*ManagerOptions)) *Manager {
	return newFakeLLMManagerWithHandler(t, fake.Handler(), apply)
}

// newFakeLLMManagerWithHandler is the same seam with the provider handler
// exposed, for tests that need to observe the request fleet sends the model
// (wrap fake.Handler() in a recorder). The resolver caches its provider at
// construction, so the recorder must be in place before New.
func newFakeLLMManagerWithHandler(t *testing.T, h http.Handler, apply func(*ManagerOptions)) *Manager {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	t.Setenv("OPENROUTER_API_KEY", "test-key")
	t.Setenv("OPENROUTER_BASE_URL", ts.URL+"/api/v1")

	// Minimal in-repo-free prompt bundle: buildSystemPrompt requires a chat.md
	// and a persona YAML; protocols may be empty.
	dir := t.TempDir()
	workspaceRoot := filepath.Join(dir, "workspace")
	t.Setenv("FLEET_WORKSPACE_ROOT", workspaceRoot)
	if err := os.MkdirAll(workspaceRoot, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	writePromptFile(t, filepath.Join(dir, "system_prompts", "chat.md"), "# Test system prompt\n\nBe brief.\n")
	writePromptFile(t, filepath.Join(dir, "personas", "generic.yaml"), "name: Generic\n")
	if err := os.MkdirAll(filepath.Join(dir, "protocols"), 0o755); err != nil {
		t.Fatalf("mkdir protocols: %v", err)
	}

	cfg := &config.Config{
		MockMode:         true, // → host-mode sandbox pool (no podman)
		OpenRouterAPIKey: "test-key",
		PersonaDefault:   "generic",
		WorkspaceRoot:    workspaceRoot,
	}
	opts := ManagerOptions{
		Config:           cfg,
		PersonasDir:      filepath.Join(dir, "personas"),
		ProtocolsDir:     filepath.Join(dir, "protocols"),
		SkillsDir:        filepath.Join(dir, "skills"),
		SystemPromptsDir: filepath.Join(dir, "system_prompts"),
		// Exercise the admission path on every fake-LLM turn (never saturated at 4
		// slots, so it must be transparent — and the slot must be released after).
		Limiter: admission.New(4, 1),
	}
	if apply != nil {
		apply(&opts)
	}
	mgr, err := New(opts)
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	return mgr
}

func writePromptFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestManagerRunTurn_TextOnly drives a complete interactive turn through the real
// Manager.RunTurn against the fake LLM: it asserts the streamed event vocabulary,
// the assembled final text, and the returned history — all with no external
// provider and no database.
func TestManagerRunTurn_TextOnly(t *testing.T) {
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.TextStep("hello from the fake llm"),
	}})
	mgr := newFakeLLMManager(t, fake)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sink := &recordingSink{}
	res, err := mgr.RunTurn(ctx, TurnInput{
		UserMessage: "hi",
		Model:       "anthropic/claude-opus-4.8",
	}, sink)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	if !strings.Contains(res.FinalText, "hello from the fake llm") {
		t.Errorf("FinalText = %q, want it to contain the fake reply", res.FinalText)
	}
	if res.Model != "anthropic/claude-opus-4.8" {
		t.Errorf("resolved Model = %q", res.Model)
	}
	// The turn must stream the core vocabulary the SSE layer relies on.
	for _, want := range []string{"turn.started", "text.delta", "turn.completed"} {
		if !sink.has(want) {
			t.Errorf("missing %q event; saw %v", want, sink.names())
		}
	}
	// History tail must carry at least the user turn + the assistant reply so
	// the next turn can replay it.
	if len(res.NewHistory) < 2 {
		t.Fatalf("NewHistory = %d entries, want >= 2 (user + assistant)", len(res.NewHistory))
	}
	if res.NewHistory[0].Role != "user" {
		t.Errorf("first history entry role = %q, want user", res.NewHistory[0].Role)
	}
	// The admission slot the turn held must be released once it returns.
	if n := mgr.limiter.InFlight(); n != 0 {
		t.Errorf("limiter still holds %d slot(s) after the turn; release leaked", n)
	}
}

type inertMCPBroker struct{}

func (inertMCPBroker) CallMCP(context.Context, string, string, map[string]any) (string, bool, error) {
	return "", false, nil
}

func TestNew_RejectsIncompleteMCPBrokerInjection(t *testing.T) {
	tests := []struct {
		name string
		opts ManagerOptions
		want string
	}{
		{
			name: "scope opener without base broker",
			opts: ManagerOptions{OpenMCPScope: func(context.Context, agentcore.MCPSelection, MCPScopePolicy, string, string, agentcore.MCPUserIdentity) (*MCPScope, error) {
				return nil, nil
			}},
			want: "open MCP scope requires MCP broker",
		},
		{
			name: "broker without explicit catalog",
			opts: ManagerOptions{MCPBroker: inertMCPBroker{}},
			want: "MCP broker requires an explicit MCP catalog",
		},
		{
			name: "reload seam without broker",
			opts: ManagerOptions{ReloadMCP: func(context.Context) (*MCPReloadResult, error) {
				return nil, nil
			}},
			want: "MCP reload seam requires MCP broker",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.Config = &config.Config{}
			_, err := New(tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestManagerRunTurn_OpensAndClosesScopedMCP(t *testing.T) {
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("done")}})
	var (
		gotSelection agentcore.MCPSelection
		gotWorkspace string
		gotUser      agentcore.MCPUserIdentity
		closed       bool
	)
	mgr := newFakeLLMManagerWithOptions(t, fake, func(opts *ManagerOptions) {
		opts.ServerSpecs = map[string]MCPServerSpec{
			"mandatory":    {Enabled: true},
			"optional_on":  {Enabled: true, Optional: true},
			"optional_off": {Enabled: true, Optional: true},
		}
		opts.MCPBroker = inertMCPBroker{}
		opts.MCPCatalog = []mcp.ServerTool{}
		opts.OpenMCPScope = func(_ context.Context, selection agentcore.MCPSelection, _ MCPScopePolicy, _, workspace string, user agentcore.MCPUserIdentity) (*MCPScope, error) {
			gotUser = user
			gotSelection = append(agentcore.MCPSelection(nil), selection...)
			gotWorkspace = workspace
			return &MCPScope{
				Broker:  inertMCPBroker{},
				Catalog: []mcp.ServerTool{},
				Close: func(context.Context) error {
					closed = true
					return nil
				},
			}, nil
		}
	})
	if mgr.mcpClient != nil {
		t.Fatal("injected broker mode constructed a credentialed local MCP client")
	}

	_, err := mgr.RunTurn(context.Background(), TurnInput{
		UserMessage:               "hi",
		Model:                     "anthropic/claude-opus-4.8",
		ConversationID:            "scope-test",
		OptionalMCPServersEnabled: []string{"optional_on"},
		MCPAccountDefaults:        map[string]string{"mandatory": "primary", "optional_on": "backup"},
		// A second account of the opted-in server is its own scope entry; one
		// for a server that is off is not.
		MCPExtraAccounts: map[string][]string{"optional_on": {"second"}, "optional_off": {"x"}},
		MCPUser:          agentcore.NewMCPUserIdentity("elyse@example.com"),
	}, &recordingSink{})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	// ADR-0087: the turn's signed-in sender reaches the scope opener, which is
	// what carries it to the credential owner for ${FLEET_USER_EMAIL}.
	if gotUser != (agentcore.MCPUserIdentity{Email: "elyse@example.com"}) {
		t.Errorf("scope user = %+v, want the turn's signed-in sender", gotUser)
	}
	want := agentcore.MCPSelection{
		{Server: "mandatory", Account: "primary"},
		{Server: "optional_on", Account: "backup"},
		{Server: "optional_on", Account: "second"},
	}
	if !reflect.DeepEqual(gotSelection, want) {
		t.Fatalf("scope selection = %#v, want %#v", gotSelection, want)
	}
	if gotWorkspace == "" || !strings.Contains(gotWorkspace, "scope-test") {
		t.Errorf("scope workspace = %q, want conversation workspace", gotWorkspace)
	}
	if !closed {
		t.Error("turn returned without closing its MCP scope")
	}
}

func TestManagerScopeCleanupIgnoresCancelledTurnContext(t *testing.T) {
	closeCtxErr := errors.New("scope was not closed")
	mgr := &Manager{
		openMCPScope: func(context.Context, agentcore.MCPSelection, MCPScopePolicy, string, string, agentcore.MCPUserIdentity) (*MCPScope, error) {
			return &MCPScope{
				Broker: inertMCPBroker{},
				Close: func(ctx context.Context) error {
					closeCtxErr = ctx.Err()
					return nil
				},
			}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, _, cleanup, err := mgr.openTurnMCPScope(ctx, nil, MCPScopePolicy{}, "", "/workspace", agentcore.MCPUserIdentity{})
	if err != nil {
		t.Fatalf("openTurnMCPScope: %v", err)
	}
	cancel()
	cleanup()
	if closeCtxErr != nil {
		t.Fatalf("scope close inherited cancelled turn context: %v", closeCtxErr)
	}
}

func TestManagerRunTurn_ScopeOpenFailureFailsClosed(t *testing.T) {
	fake := fakellm.New()
	mgr := newFakeLLMManager(t, fake)
	wantErr := errors.New("broker unavailable")
	mgr.openMCPScope = func(context.Context, agentcore.MCPSelection, MCPScopePolicy, string, string, agentcore.MCPUserIdentity) (*MCPScope, error) {
		return nil, wantErr
	}
	committed := false
	_, err := mgr.RunTurn(context.Background(), TurnInput{
		UserMessage: "hi",
		Model:       "anthropic/claude-opus-4.8",
		CommitUser: func(context.Context, HistoryEntry) error {
			committed = true
			return nil
		},
	}, &recordingSink{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("RunTurn error = %v, want scope-open failure", err)
	}
	if committed {
		t.Error("user history committed even though MCP scope preflight failed")
	}
	if hits := fake.Hits("__default__"); hits != 0 {
		t.Errorf("provider received %d request(s) after MCP scope failure", hits)
	}
}

// TestManagerRunTurn_AtCapacity verifies the interactive admission gate: when the
// shared limiter has no free slot, RunTurn waits briefly then returns ErrAtCapacity
// (which the HTTP layer surfaces as a clean turn.error) rather than hanging or
// over-subscribing the box. Uses a bare Manager — RunTurn rejects before it touches
// the model/sandbox, so no fake-LLM harness is needed.
func TestManagerRunTurn_AtCapacity(t *testing.T) {
	lim := admission.New(1, 0) // one slot, no reserve
	held, ok := lim.AcquireInteractive(context.Background().Done())
	if !ok {
		t.Fatal("setup: could not take the only slot")
	}
	defer held()

	orig := interactiveAdmitWait
	interactiveAdmitWait = 20 * time.Millisecond // don't make the test wait the real 5s
	defer func() { interactiveAdmitWait = orig }()

	mgr := &Manager{config: &config.Config{PersonaDefault: "generic"}, limiter: lim}

	start := time.Now()
	_, err := mgr.RunTurn(context.Background(), TurnInput{UserMessage: "hi"}, &recordingSink{})
	if !errors.Is(err, ErrAtCapacity) {
		t.Fatalf("RunTurn on a full box: got err=%v, want ErrAtCapacity", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("RunTurn blocked %v before rejecting; should give up after ~interactiveAdmitWait", elapsed)
	}
}

// TestManagerRunTurn_ToolCallUsesSandbox proves the sandbox wiring is live: the
// fake LLM calls the bash tool, RunTurn executes it in the (host-mode) sandbox,
// and the tool result — carrying the command's real stdout — flows back as a
// tool.result event and into the model's next step. Skips if bash is absent.
func TestManagerRunTurn_ToolCallUsesSandbox(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found; skipping sandbox tool-call exercise")
	}
	const probe = "sandbox-probe-7f3a"
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("call_1", "echo "+probe),
		fakellm.TextStep("the command ran"),
	}})
	mgr := newFakeLLMManager(t, fake)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sink := &recordingSink{}
	res, err := mgr.RunTurn(ctx, TurnInput{
		UserMessage: "run the probe",
		Model:       "anthropic/claude-opus-4.8",
	}, sink)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	for _, want := range []string{"tool.call", "tool.result", "turn.completed"} {
		if !sink.has(want) {
			t.Errorf("missing %q event; saw %v", want, sink.names())
		}
	}
	// The probe string must appear somewhere in the recorded tool.result payload,
	// proving the bash tool actually executed in the sandbox (not a stub).
	if !sandboxProbeEcho(sink, probe) {
		t.Errorf("tool.result did not carry the executed command's output %q; events=%v", probe, sink.names())
	}
	if strings.TrimSpace(res.FinalText) == "" {
		t.Error("FinalText empty after tool-call turn")
	}
}

// sandboxProbeEcho reports whether any recorded event payload contains the probe
// string (the executed command's stdout).
func sandboxProbeEcho(sink *recordingSink, probe string) bool {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, e := range sink.events {
		if containsProbe(e.payload, probe) {
			return true
		}
	}
	return false
}

func containsProbe(payload any, probe string) bool {
	switch v := payload.(type) {
	case string:
		return strings.Contains(v, probe)
	case map[string]any:
		for _, val := range v {
			if containsProbe(val, probe) {
				return true
			}
		}
	}
	return false
}
