package fakellm_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openrouter"

	"github.com/ElcanoTek/fleet/internal/fakellm"
)

// rewriteRoundTripper swaps every outbound request's scheme+host to the fake's
// origin, mirroring fleet's OPENROUTER_BASE_URL seam (internal/agentcore/
// provider.go). This drives the REAL fantasy wire path against the fake.
type rewriteRoundTripper struct {
	target string
}

func (rt *rewriteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(rt.target)
	clone := req.Clone(req.Context())
	clone.URL.Scheme = u.Scheme
	clone.URL.Host = u.Host
	clone.Host = u.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func httpClientWith(rt http.RoundTripper) *http.Client { return &http.Client{Transport: rt} }

func newProvider(t *testing.T, base string) fantasy.Provider {
	t.Helper()
	p, err := openrouter.New(
		openrouter.WithAPIKey("sk-or-fake"),
		openrouter.WithHTTPClient(httpClientWith(&rewriteRoundTripper{target: base})),
	)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	return p
}

func TestFakeLLM_TextTurn(t *testing.T) {
	srv := fakellm.New().Scenario("t", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.TextStep("hello world from fake"),
	}})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	provider := newProvider(t, ts.URL)
	model, err := provider.LanguageModel(context.Background(), "anthropic/claude-opus-4.8")
	if err != nil {
		t.Fatalf("language model: %v", err)
	}

	agent := fantasy.NewAgent(model)
	res, err := agent.Generate(context.Background(), fantasy.AgentCall{
		Prompt: "say hi [[scenario:t]]",
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	got := res.Response.Content.Text()
	if !strings.Contains(got, "hello world from fake") {
		t.Fatalf("text turn: got %q, want it to contain the canned reply", got)
	}
}

// "[[quote:TEXT]]" answers with the earlier line that holds TEXT, as the model
// was sent it, so a live spec can read the model's own context.
func TestFakeLLM_Quote(t *testing.T) {
	ts := httptest.NewServer(fakellm.New().Handler())
	defer ts.Close()
	model, err := newProvider(t, ts.URL).LanguageModel(context.Background(), "anthropic/claude-opus-4.8")
	if err != nil {
		t.Fatal(err)
	}
	for prompt, want := range map[string]string{
		"what was sent? [[quote:sent to]]": "FAKELLM_QUOTE: It was sent to bob.",
		"what was sent? [[quote:no such]]": "FAKELLM_QUOTE: nothing in this conversation says that.",
	} {
		res, err := fantasy.NewAgent(model).Generate(context.Background(), fantasy.AgentCall{
			Messages: []fantasy.Message{fantasy.NewUserMessage("Queued.\nIt was sent to bob.\nDone.")},
			Prompt:   prompt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(res.Response.Content.Text()); got != want {
			t.Errorf("%s: got %q, want %q", prompt, got, want)
		}
	}
}

// "[[mail:...]]" sends one email per message that carries it: the turn after
// it, and one whose message has no marker, only answer.
func TestFakeLLM_Mail(t *testing.T) {
	ts := httptest.NewServer(fakellm.New().Handler())
	defer ts.Close()
	post := func(messages string) string {
		res, err := http.Post(ts.URL+"/api/v1/chat/completions", "application/json", strings.NewReader(`{"model":"m","stream":true,"messages":[`+messages+`]}`))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const ask = `{"role":"user","content":"send it [[mail:ann@client.example cc:bea@client.example]]"}`
	if got := post(ask); !strings.Contains(got, "mcp_fakemail_send_email") || !strings.Contains(got, "bea@client.example") {
		t.Errorf("the message that asks: %s", got)
	}
	if got := post(`{"role":"user","content":"[[mail:ann@client.example odd]]"}`); !strings.Contains(got, "eve@else.example") {
		t.Errorf("an odd subject: %s", got)
	}
	if got := post(`{"role":"user","content":"[[mail:ann@client.example rejected]]"}`); !strings.Contains(got, "Weekly numbers REJECTED") {
		t.Errorf("an email the provider refuses: %s", got)
	}
	for name, after := range map[string]string{
		"after the call":   `,{"role":"assistant","content":""},{"role":"tool","content":"sent"}`,
		"the next message": `,{"role":"user","content":"The card was approved."}`,
	} {
		if got := post(ask + after); strings.Contains(got, "send_email") || !strings.Contains(got, "FAKELLM_MAIL_DONE") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestFakeLLM_Echo(t *testing.T) {
	// An "[[echo:TEXT]]" marker streams back exactly TEXT, turn-independently and
	// without a registered scenario — the deterministic, distinct-reply seam the
	// live conversation-management specs use to give each chat its own title.
	srv := fakellm.New()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	provider := newProvider(t, ts.URL)
	model, err := provider.LanguageModel(context.Background(), "anthropic/claude-opus-4.8")
	if err != nil {
		t.Fatalf("language model: %v", err)
	}

	agent := fantasy.NewAgent(model)
	res, err := agent.Generate(context.Background(), fantasy.AgentCall{
		Prompt: "make a chat [[echo:Keep this chat]]",
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	got := strings.TrimSpace(res.Response.Content.Text())
	if got != "Keep this chat" {
		t.Fatalf("echo: got %q, want exactly %q", got, "Keep this chat")
	}
	if srv.Hits("__echo__") < 1 {
		t.Fatalf("echo: expected the echo path to be hit, got %d", srv.Hits("__echo__"))
	}
}

func TestFakeLLM_ToolLoop(t *testing.T) {
	// turn 0 → call the "echo" tool; turn 1 → final text. Proves the full
	// multi-turn loop works over the real wire: the fake emits a tool_call,
	// fantasy executes the registered tool, appends the tool result, re-calls,
	// and the fake (now seeing one assistant turn) returns the final text.
	srv := fakellm.New().Scenario("loop", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "c1", Name: "echo", Arguments: `{"text":"PING"}`}),
		fakellm.TextStep("the tool returned its echo, loop complete"),
	}})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	provider := newProvider(t, ts.URL)
	model, err := provider.LanguageModel(context.Background(), "anthropic/claude-opus-4.8")
	if err != nil {
		t.Fatalf("language model: %v", err)
	}

	var toolRan bool
	echo := fantasy.NewAgentTool("echo", "echoes input",
		func(_ context.Context, p struct {
			Text string `json:"text"`
		}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			toolRan = true
			return fantasy.NewTextResponse("ECHO:" + p.Text), nil
		})

	agent := fantasy.NewAgent(model, fantasy.WithTools(echo))
	res, err := agent.Generate(context.Background(), fantasy.AgentCall{
		Prompt: "do the loop [[scenario:loop]]",
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !toolRan {
		t.Fatalf("tool loop: the echo tool was never executed")
	}
	got := res.Response.Content.Text()
	if !strings.Contains(got, "loop complete") {
		t.Fatalf("tool loop: final text %q missing expected marker", got)
	}
	if srv.Hits("loop") < 2 {
		t.Fatalf("tool loop: expected >=2 requests (tool turn + final turn), got %d", srv.Hits("loop"))
	}
}

func TestFakeLLM_InjectedError(t *testing.T) {
	// 4xx, not 5xx: the OpenRouter client retries server errors, and a 500
	// here used to spend the full 30s deadline in backoff before failing.
	// The assertion is "the fake can inject an error", not "500s are retried".
	srv := fakellm.New().Scenario("boom", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.StatusStep(http.StatusBadRequest),
	}})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	provider := newProvider(t, ts.URL)
	model, err := provider.LanguageModel(context.Background(), "anthropic/claude-opus-4.8")
	if err != nil {
		t.Fatalf("language model: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	agent := fantasy.NewAgent(model)
	_, err = agent.Generate(ctx, fantasy.AgentCall{
		Prompt: "trigger error [[scenario:boom]]",
	})
	if err == nil {
		t.Fatalf("injected 400: expected an error, got nil")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("injected 400: client retried until the deadline instead of failing on the status: %v", err)
	}
}

// TestKeyEndpointAuthContract pins /api/v1/key on the seam: 401 with
// OpenRouter's error shape when no Bearer token is sent, 200 with metadata
// when one is. `fleet validate-config`'s model_api check probes this path
// (#1264), so the seam serving it — with real auth semantics — is what keeps
// that check meaningful in E2E ladders.
func TestKeyEndpointAuthContract(t *testing.T) {
	srv := httptest.NewServer(fakellm.New().Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/key")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no auth: status %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/key", nil)
	req.Header.Set("Authorization", "Bearer sk-or-v1-not-a-real-key")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("with bearer: status %d, want 200", resp2.StatusCode)
	}
}

// A scenario with SizedPromptTokens reports prompt_tokens that grow with the
// request, through the real fantasy wire path; any other reports the fixed 10.
func TestFakeLLM_SizedPromptTokens(t *testing.T) {
	srv := fakellm.New().
		Scenario("sized", fakellm.Scenario{SizedPromptTokens: true, Steps: []fakellm.Step{fakellm.TextStep("ok")}}).
		Scenario("fixed", fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("ok")}})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	model, err := newProvider(t, ts.URL).LanguageModel(context.Background(), "anthropic/claude-opus-4.8")
	if err != nil {
		t.Fatalf("language model: %v", err)
	}
	inputTokens := func(prompt string) int64 {
		t.Helper()
		res, err := fantasy.NewAgent(model).Generate(context.Background(), fantasy.AgentCall{Prompt: prompt})
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		return res.TotalUsage.InputTokens + res.TotalUsage.CacheReadTokens
	}
	short := inputTokens("[[scenario:sized]] hi")
	long := inputTokens("[[scenario:sized]] " + strings.Repeat("d", 40_000))
	if long-short < 9_900 || long-short > 10_100 {
		t.Fatalf("40,000 more characters reported %d more prompt tokens, want about 10,000", long-short)
	}
	if fixed := inputTokens("[[scenario:fixed]] " + strings.Repeat("d", 40_000)); fixed != 10 {
		t.Fatalf("a scenario without SizedPromptTokens reported %d prompt tokens, want the fixed 10", fixed)
	}
}
