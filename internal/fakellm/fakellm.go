// Package fakellm implements a small, wire-compatible fake of the OpenRouter
// chat-completions API for deterministic end-to-end testing.
//
// It speaks the exact OpenAI/OpenRouter chat-completions wire format the fantasy
// library (and the underlying charmbracelet/openai-go SDK) expects, including
//
//   - POST /api/v1/chat/completions with stream:true SSE responses,
//   - assistant tool_calls deltas (function name + JSON arguments),
//   - a terminal choice carrying a non-empty finish_reason (required: fantasy
//     treats finish_reason:"" with no tool calls as a truncated stream and
//     retries), and a final usage-only chunk, then data: [DONE],
//   - GET /api/v1/models returning a tiny canned catalogue,
//   - POST /api/alpha/decisions, the Decisions API the chat escalation
//     classifier calls (see handleDecisions for its marker).
//
// Fleet is pointed at it by exporting OPENROUTER_BASE_URL=<server URL> (see
// internal/agentcore/provider.go). The real provider, SSE parser, tool loop,
// scheduler, worker pool and Podman sandbox all run unchanged; only the LLM
// origin is swapped, so a spec can drive a genuine multi-turn tool loop.
//
// # Scripting
//
// The server is driven by Scenarios keyed by a marker the caller embeds in the
// prompt: the text "[[scenario:NAME]]" anywhere in any message selects the
// scenario NAME. A Scenario is an ordered list of Steps; the server picks the
// step matching the current turn index, which it derives deterministically from
// the conversation so far (the number of assistant turns already present in the
// request). So:
//
//	turn 0 → Step 0 (e.g. emit a bash tool_call),
//	fleet runs bash in the real sandbox, appends the result, re-calls →
//	turn 1 → Step 1 (e.g. emit a run_python tool_call),
//	fleet runs python, re-calls →
//	turn 2 → Step 2 (final assistant text).
//
// A step can also inject an error status (429/500) to exercise fleet's
// retry/backoff path. When no marker matches, DefaultScenario is used.
//
// For the common "give this conversation a distinct, predictable reply" case
// there is a lighter seam than a scenario: an "[[echo:TEXT]]" marker makes every
// request carrying it stream back exactly TEXT, turn-independently. Two chats
// seeded with different echoes get different first-assistant replies — and so
// different sidebar titles — which the live conversation-management specs rely
// on to tell conversations apart.
//
// An "[[quote:TEXT]]" marker answers with the earlier line of the conversation
// that holds TEXT, so a spec can check what the model was sent.
//
// An "[[mail:ADDRESSES]]" marker sends one email per message that carries it,
// so a spec can have the same chat email different people, turn after turn.
package fakellm

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// StepKind enumerates what a single scripted model turn does.
type StepKind string

const (
	// StepToolCalls emits one or more assistant tool_calls and finishes with
	// finish_reason:"tool_calls", so fleet executes the tools and re-calls.
	StepToolCalls StepKind = "tool_calls"
	// StepText emits assistant text and finishes with finish_reason:"stop",
	// ending the agent turn.
	StepText StepKind = "text"
	// StepStatus replies with a non-2xx HTTP status (e.g. 429, 500) before any
	// streaming, exercising fleet's retry/backoff path.
	StepStatus StepKind = "status"
)

// ToolCall is one assistant tool invocation to emit in a StepToolCalls.
type ToolCall struct {
	// ID is the tool_call_id fleet echoes back on the tool result message. A
	// stable, unique value per call keeps the loop unambiguous.
	ID string
	// Name is the tool to invoke (e.g. "bash", "run_python"). Must match a tool
	// fleet registers for the turn.
	Name string
	// Arguments is the JSON-encoded argument object for the tool (a string, per
	// the OpenAI wire format).
	Arguments string
}

// Step is one scripted model turn.
type Step struct {
	Kind StepKind
	// Text is the assistant message for StepText. On a StepToolCalls step it
	// is optional narration streamed ahead of the calls ("Let me check the
	// deal."), the way real models introduce a tool call.
	Text string
	// ToolCalls are the calls to emit for StepToolCalls.
	ToolCalls []ToolCall
	// Status is the HTTP status code for StepStatus (e.g. 429, 500).
	Status int
	// StatusBody is the optional response body for StepStatus.
	StatusBody string
	// Delay sleeps before the step responds (StepStatus and the streaming steps
	// use it to simulate latency).
	Delay time.Duration
}

// Scenario is an ordered list of steps, one per model turn.
type Scenario struct {
	Steps []Step
	// NonStreaming optionally scripts auxiliary Generate calls separately from
	// the streaming worker conversation. Reviewers receive a fresh transcript
	// carrying the same scenario marker, but must not restart its tool loop.
	NonStreaming *Step
	// SizedPromptTokens reports each request's prompt_tokens as its messages'
	// characters / 4, the way a real provider's count grows with the history,
	// instead of the fixed defaultPromptTokens. A scheduled run's resend-budget
	// checkpoint fires on that count, so a scenario that must reach the budget
	// sets it.
	SizedPromptTokens bool
}

// defaultPromptTokens is the prompt_tokens every response reports unless its
// scenario sets SizedPromptTokens.
const defaultPromptTokens = 10

// sizedPromptTokens is a request's prompt size at about 4 characters a token:
// every message's raw content (text, or the content-part array), as sent.
func sizedPromptTokens(msgs []chatMessage) int {
	chars := 0
	for _, m := range msgs {
		chars += len(m.Content)
	}
	return max(1, chars/4)
}

// scenarioMarker matches "[[scenario:NAME]]" in a prompt. NAME is any run of
// non-"]" characters.
var scenarioMarker = regexp.MustCompile(`\[\[scenario:([^\]]+)\]\]`)

// echoMarker matches "[[echo:TEXT]]" in a prompt. Unlike a scenario (which is
// turn-indexed and shared), an echo is a deterministic, turn-INDEPENDENT reply:
// every completion request whose messages contain the marker streams back
// exactly TEXT as the assistant text. This gives a spec a stable, DISTINCT
// reply per conversation without registering a scenario — useful when a journey
// needs to tell two conversations apart (e.g. the sidebar titles each chat from
// its first assistant reply, so two distinct echoes yield two distinct titles).
// The last marker in the message list wins, so an edited/resent turn echoes its
// new text. An echo marker takes precedence over any scenario marker.
var echoMarker = regexp.MustCompile(`\[\[echo:([^\]]+)\]\]`)

// quoteMarker matches "[[quote:TEXT]]" in a prompt: the reply is the earlier
// line of the conversation that holds TEXT, as the model was sent it. A live
// spec uses it to check what the model reads in its next turn (a card's
// outcome, say). The reply starts with FAKELLM_QUOTE, so it cannot be mistaken
// for the same text elsewhere on the page.
var quoteMarker = regexp.MustCompile(`\[\[quote:([^\]]+)\]\]`)

// mailMarker matches "[[mail:to]]" or "[[mail:to cc:copy]]", with commas
// between addresses. " odd" at the end gives a subject that has a line break in
// it, " rejected" one the connector answers as a provider that refused the
// email. The turn whose message carries it calls send_email on the
// live suite's mail connector (cmd/fake-mail) once, then answers with
// FAKELLM_MAIL_DONE; a turn after it that carries none (fleet's own turn after
// an approval) only answers.
var mailMarker = regexp.MustCompile(`\[\[mail:([^\] ]+)(?: cc:([^\] ]+))?( odd| rejected)?\]\]`)

// Server is the configured fake. It is safe for concurrent use.
type Server struct {
	mu        sync.RWMutex
	scenarios map[string]Scenario
	defaultSc Scenario
	models    []string

	// hits counts requests per scenario for assertions/debugging.
	hits map[string]int
	// toolsSeen records, per scenario, the union of tool names advertised across
	// that scenario's requests — so a spec can assert a tool WAS or WAS NOT in
	// the roster the runtime offered.
	toolsSeen map[string]map[string]bool
}

// New returns a Server with a sensible DefaultScenario (single canned reply)
// and a tiny model catalogue. Register more scenarios with Scenario().
func New() *Server {
	return &Server{
		scenarios: map[string]Scenario{},
		defaultSc: Scenario{Steps: []Step{{
			Kind: StepText,
			Text: "fake-llm default reply.",
		}}},
		models: []string{
			"z-ai/glm-5.2",
			"anthropic/claude-fable-5",
			// The compiled-in tiers first, so the fake catalog always lists
			// whatever the defaults currently are.
			agentcore.DefaultCoreModel,
			agentcore.DefaultMaxModel,
			"anthropic/claude-opus-5.5",
			"openai/gpt-6-luna",
			"openai/gpt-5.6-luna-pro",
			"openai/gpt-5.6-luna",
			"anthropic/claude-opus-5",
			"deepseek/deepseek-v4.1-flash",
			"openai/gpt-5.6-sol",
			"anthropic/claude-opus-4.8",
			"anthropic/claude-sonnet-4.6",
			"moonshotai/kimi-k2.6",
			"google/gemini-3.8-flash",
			"google/gemini-3.7-flash",
			"google/gemini-3.5-flash",
			"openai/gpt-5.2",
		},
		hits:      map[string]int{},
		toolsSeen: map[string]map[string]bool{},
	}
}

// Scenario registers (or replaces) a named scenario. Returns the server for
// chaining.
func (s *Server) Scenario(name string, sc Scenario) *Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scenarios[name] = sc
	return s
}

// SetDefault overrides the fallback scenario used when no marker matches.
func (s *Server) SetDefault(sc Scenario) *Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaultSc = sc
	return s
}

// Hits returns how many chat-completions requests selected the given scenario.
func (s *Server) Hits(name string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hits[name]
}

// SawTool reports whether any request that selected the given scenario
// advertised a tool with the given name (union across the scenario's requests).
func (s *Server) SawTool(scenario, tool string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.toolsSeen[scenario][tool]
}

// Handler returns the http.Handler. Mount it on any server/listener.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/chat/completions", s.handleChat)
	mux.HandleFunc("/api/v1/models", s.handleModels)
	mux.HandleFunc("/api/v1/key", handleKey)
	mux.HandleFunc("/api/alpha/decisions", handleDecisions)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	return mux
}

// ── chat-completions wire types (request side; only the fields we read) ──

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	// Tools carries only what SawTool needs: each entry's function name.
	Tools []chatTool `json:"tools"`
}

type chatTool struct {
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	var req chatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "decode body", http.StatusBadRequest)
		return
	}

	// An echo marker short-circuits scenario selection with a deterministic,
	// turn-independent reply (see echoMarker). This keeps simple "give this
	// conversation a distinct, predictable reply" journeys from needing a
	// registered scenario.
	if text, ok := echoText(req.Messages); ok {
		s.mu.Lock()
		s.hits["__echo__"]++
		s.mu.Unlock()
		if !req.Stream {
			s.jsonText(w, req.Model, text, defaultPromptTokens)
			return
		}
		s.streamText(w, r, req.Model, text, 0, defaultPromptTokens)
		return
	}

	if text, ok := quoteText(req.Messages); ok {
		if !req.Stream {
			s.jsonText(w, req.Model, text, defaultPromptTokens)
			return
		}
		s.streamText(w, r, req.Model, text, 0, defaultPromptTokens)
		return
	}

	name, sc := s.selectScenario(req.Messages)
	turn := assistantTurns(req.Messages)
	if mail, ok := mailScenario(req.Messages); ok && req.Stream { // not the chat's title
		name, sc, turn = "__mail__", mail, 0
	}
	s.mu.Lock()
	s.hits[name]++
	if len(req.Tools) > 0 {
		seen := s.toolsSeen[name]
		if seen == nil {
			seen = map[string]bool{}
			s.toolsSeen[name] = seen
		}
		for _, tl := range req.Tools {
			if tl.Function.Name != "" {
				seen[tl.Function.Name] = true
			}
		}
	}
	s.mu.Unlock()

	step := stepForTurn(sc, turn)
	if !req.Stream && sc.NonStreaming != nil {
		step = *sc.NonStreaming
	}
	promptTokens := defaultPromptTokens
	if sc.SizedPromptTokens {
		promptTokens = sizedPromptTokens(req.Messages)
	}

	switch step.Kind {
	case StepStatus:
		if step.Delay > 0 {
			sleepCtx(r, step.Delay)
		}
		code := step.Status
		if code == 0 {
			code = http.StatusInternalServerError
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		bodyText := step.StatusBody
		if bodyText == "" {
			bodyText = fmt.Sprintf(`{"error":{"message":"fake-llm injected %d","type":"server_error","code":%d}}`, code, code)
		}
		_, _ = io.WriteString(w, bodyText)
		return
	case StepToolCalls:
		if !req.Stream {
			s.jsonToolCalls(w, req.Model, step.Text, step.ToolCalls, promptTokens)
			return
		}
		s.streamToolCalls(w, r, req.Model, step.Text, step.ToolCalls, step.Delay, promptTokens)
		return
	default: // StepText (and any unrecognized kind falls back to text)
		if !req.Stream {
			s.jsonText(w, req.Model, step.Text, promptTokens)
			return
		}
		s.streamText(w, r, req.Model, step.Text, step.Delay, promptTokens)
		return
	}
}

// selectScenario finds the first "[[scenario:NAME]]" marker across all message
// contents and returns the matching scenario; falls back to the default.
func (s *Server) selectScenario(msgs []chatMessage) (string, Scenario) {
	for _, m := range msgs {
		text := contentText(m.Content)
		if mt := scenarioMarker.FindStringSubmatch(text); mt != nil {
			name := strings.TrimSpace(mt[1])
			s.mu.RLock()
			sc, ok := s.scenarios[name]
			s.mu.RUnlock()
			if ok {
				return name, sc
			}
			// Marker named an unknown scenario: surface it as a distinct key so
			// a spec sees the miss rather than silently getting the default.
			return name, s.defaultScenario()
		}
	}
	return "__default__", s.defaultScenario()
}

// echoText returns the text of the LAST "[[echo:TEXT]]" marker across all
// message contents, if any. Last-wins so an edited/resent user turn echoes its
// new text rather than the original. The returned text is trimmed of
// surrounding whitespace.
func echoText(msgs []chatMessage) (string, bool) {
	var found string
	var ok bool
	for _, m := range msgs {
		text := contentText(m.Content)
		for _, mt := range echoMarker.FindAllStringSubmatch(text, -1) {
			found = strings.TrimSpace(mt[1])
			ok = true
		}
	}
	return found, ok
}

// quoteText answers the newest "[[quote:TEXT]]" marker: the last line before the
// message that carries it which holds TEXT, or a fixed sentence when there is
// none.
func quoteText(msgs []chatMessage) (string, bool) {
	for asked := len(msgs) - 1; asked >= 0; asked-- {
		mt := quoteMarker.FindStringSubmatch(contentText(msgs[asked].Content))
		if mt == nil {
			continue
		}
		found := "FAKELLM_QUOTE: nothing in this conversation says that."
		for _, m := range msgs[:asked] {
			for line := range strings.Lines(contentText(m.Content)) {
				if strings.Contains(line, mt[1]) {
					found = "FAKELLM_QUOTE: " + strings.TrimSpace(line)
				}
			}
		}
		return found, true
	}
	return "", false
}

// mailScenario is what a mailMarker asks for next: the email while nothing has
// followed the message that carries it, and the closing text from then on.
func mailScenario(msgs []chatMessage) (Scenario, bool) {
	var mt []string
	asked := 0
	last := false
	for i, m := range msgs {
		found := mailMarker.FindStringSubmatch(contentText(m.Content))
		switch {
		case m.Role == "user" && found != nil:
			mt, asked, last = found, i, true
		case m.Role != "system":
			last = false
		}
	}
	if mt == nil {
		return Scenario{}, false
	}
	if !last {
		return Scenario{Steps: []Step{TextStep("FAKELLM_MAIL_DONE")}}, true
	}
	args := map[string]any{"to_email": mt[1], "subject": "Weekly numbers", "content": "Hello,\n\nAll went well this week."}
	if mt[2] != "" {
		args["cc_emails"] = strings.Split(mt[2], ",")
	}
	switch mt[3] {
	case " odd":
		args["subject"] = "Weekly numbers\r\nBcc: eve@else.example"
	case " rejected":
		args["subject"] = "Weekly numbers REJECTED"
	}
	raw, _ := json.Marshal(args)
	return Scenario{Steps: []Step{ToolStep(ToolCall{
		ID: fmt.Sprintf("call_mail_%d", asked), Name: "mcp_fakemail_send_email", Arguments: string(raw),
	})}}, true
}

func (s *Server) defaultScenario() Scenario {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.defaultSc
}

// stepForTurn returns the step for the given turn index, clamping to the last
// step (so a longer-than-scripted loop keeps replying with the final step
// rather than panicking).
func stepForTurn(sc Scenario, turn int) Step {
	if len(sc.Steps) == 0 {
		return Step{Kind: StepText, Text: "fake-llm: empty scenario."}
	}
	if turn >= len(sc.Steps) {
		return sc.Steps[len(sc.Steps)-1]
	}
	return sc.Steps[turn]
}

// assistantTurns counts how many assistant messages are already in the request.
// fantasy appends one assistant message per completed model turn before
// re-calling, so this is the deterministic 0-based index of the turn the model
// is now producing.
func assistantTurns(msgs []chatMessage) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "assistant" {
			n++
		}
	}
	return n
}

// contentText extracts plain text from a message content value, which may be a
// JSON string or an array of content parts ({type:"text",text:"..."}).
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				b.WriteString(p.Text)
				b.WriteByte('\n')
			}
		}
		return b.String()
	}
	return ""
}
