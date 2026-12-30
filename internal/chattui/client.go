package chattui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

// Event is one parsed SSE frame from POST /chat. Name is the `event:` field
// (conversation, turn.started, reasoning.delta, text.delta, text.replace,
// tool.call, tool.result, turn.completed, …); Data is the decoded JSON
// `data:` object.
type Event struct {
	ID   string
	Name string
	Data map[string]any
}

// Str returns Data[key] as a string ("" when absent/non-string).
func (e Event) Str(key string) string {
	if v, ok := e.Data[key].(string); ok {
		return v
	}
	return ""
}

// Strs returns Data[key] as a string set (empty when absent): a JSON array of
// strings, e.g. tool.approval_superseded's kept_approval_ids.
func (e Event) Strs(key string) map[string]bool {
	out := map[string]bool{}
	if list, ok := e.Data[key].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok && s != "" {
				out[s] = true
			}
		}
	}
	return out
}

// Client streams turns from a running fleet server's POST /chat.
type Client struct {
	cfg     Config
	emailMu sync.Mutex
	http    *http.Client

	// defaultModel is the workspace default slug adopted from GET /client-config
	// when the operator passed no --model. It is sent ONLY on turns that start a
	// new conversation (empty convID): resuming an existing thread must leave the
	// conversation's stored model untouched (an empty request model means "no
	// opinion, keep what's stored" server-side).
	defaultModel             string
	conversationModels       map[string]string
	serverModelConversations map[string]bool
}

// NewClient builds a Client. The HTTP client has NO overall timeout — a turn can
// legitimately stream for minutes; cancellation is via the request context
// (Ctrl+C / a new turn), and a per-attempt dial/idle bound lives in the transport.
func NewClient(cfg Config) *Client {
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: 0},
	}
}

// AdoptDefaultModel records the workspace default slug (see defaultModel).
func (c *Client) AdoptDefaultModel(slug string) { c.defaultModel = strings.TrimSpace(slug) }

// EffectiveModel reports what the next NEW conversation would run on: the
// explicit --model//model when set, else the adopted workspace default.
func (c *Client) EffectiveModel() string {
	if strings.TrimSpace(c.cfg.Model) != "" {
		return c.cfg.Model
	}
	return c.defaultModel
}

// turnModel sends explicit operator overrides, never cached server selections.
// Accepting a suggestion hands this conversation back to its stored pin until
// /model explicitly overrides it again. Workspace defaults apply to new threads.
func (c *Client) turnModel(convID string) string {
	if convID != "" && (c.serverModelConversations[convID] || c.cfg.ModelNewConversationsOnly) {
		return ""
	}
	if strings.TrimSpace(c.cfg.Model) != "" {
		return c.cfg.Model
	}
	if strings.TrimSpace(convID) == "" {
		return c.defaultModel
	}
	return ""
}

func (c *Client) displayModel(convID string) string {
	if model := c.conversationModels[convID]; convID != "" && model != "" {
		return model
	}
	return c.turnModel(convID)
}

// inputIDScope declares user-unique keys when the caller says its keys are
// (Config.InputIDsUserUnique) and this turn carries one.
func (c *Client) inputIDScope(inputID string) string {
	if c.cfg.InputIDsUserUnique && strings.TrimSpace(inputID) != "" {
		return "user"
	}
	return ""
}

// setAuthHeaders applies the credential every chattui request carries: the
// user API key, whose account the server acts as (ADR-0108). It is a header,
// never a URL/query value, so it cannot land in access logs. No header names
// the user: the key does.
func (c *Client) setAuthHeaders(req *http.Request) {
	req.Header.Set("X-API-Key", c.cfg.APIKey)
	req.Header.Set("X-Fleet-Client", orDefault(c.cfg.ClientName, "fleet-chat"))
}

// who names the account in a message: the expected email, else "this key".
func (c *Client) who() string {
	if email := c.Email(); email != "" {
		return email
	}
	return "this API key's account"
}

// turnRequest is the subset of the server's chatRequest the TUI sends.
type turnRequest struct {
	Message        string `json:"message"`
	ConversationID string `json:"conversation_id,omitempty"`
	Model          string `json:"model,omitempty"`
	Persona        string `json:"persona,omitempty"`
	// InputID is the server's idempotency key (#785): a re-POST of the same
	// id is answered with the input already accepted instead of a new one.
	InputID string `json:"input_id,omitempty"`
	// SubmissionID names this submission (#1592). It is set to the input_id,
	// so /inflight echoes it on the turn it started and a caller that lost
	// the answer can find that turn without resubmitting.
	// InputIDScope "user" tells the server these input_ids are unique per
	// user, so a first submission's resend is looked up across conversations.
	InputIDScope string `json:"input_id_scope,omitempty"`
	SubmissionID string `json:"submission_id,omitempty"`
	// EnabledOptional seeds a NEW conversation's optional connectors, as the
	// web chat's opening request does; the server ignores it on a resumed one.
	EnabledOptional []string `json:"enabled_optional,omitempty"`
}

// QueuedError is POST /chat's queue acknowledgement: the conversation already
// had a running turn (typically started from another surface), so the server
// durably QUEUED this message to run after it (#785) instead of streaming a
// turn. It is not a failure — the message will run — but this call has no
// stream to follow.
type QueuedError struct {
	ConversationID string
	InputID        string
	// Position is the row's ordering key, not a place in line: it is
	// allocated over every input the conversation still retains (finished
	// ones included, for the queue's retention window), and send-now can
	// make it zero or negative. Ahead is the place in line — how many queued inputs
	// run before this one, 0 meaning next — and nil when the server sent
	// none (an older server, a failed count, or an input not queued).
	Position int
	Ahead    *int
	// Mode and State are the input row's: a replay of an input_id the
	// server already accepted reports where that input is now — still
	// queued, running, completed, or cancelled (nothing ran). Mode "direct"
	// is a submission that started its turn directly (not a queue item).
	Mode  string
	State string
	// Replay is true when the server answered 200 (an idempotent replay of
	// an input it had already accepted) rather than 202 (queued just now).
	Replay bool
}

// Replayed reports whether this acknowledgement is for an input the server had
// already accepted under the same key, rather than one it just queued: the
// server's 200 says so, including for an input still queued; mode and state
// cover a server that does not distinguish the two.
func (e *QueuedError) Replayed() bool {
	return e.Replay || e.Mode == "direct" || (e.State != "" && e.State != "queued")
}

func (e *QueuedError) Error() string {
	switch e.State {
	case "running", "injected":
		// The row settles after its turn's stream ends (normally a moment
		// later; after a failed settlement write, not until boot recovery),
		// so a finished turn can still be reported running. Only a
		// replay reports this state, and fleet chat sends no input_id, so it
		// never gets one (fleet acp words its own note); the text is kept
		// accurate for any StreamInput caller that prints the error.
		return "this message is already running or has finished (it was accepted earlier)"
	case "completed":
		return "this message already ran (it was accepted earlier)"
	case "cancelled":
		return "this message was accepted earlier but did not run"
	}
	return "a turn is already running in this conversation, so the message was queued and will run after it" + e.RunsAfterSuffix()
}

// The two suffixes below name a queued input's place in line from Ahead, in
// the two sentence shapes the clients use; both are "" when the server
// reported no place, which is left unsaid rather than guessed (Position is
// not one). "it" in the sentences they complete is the running turn, so a
// count is phrased as other queued messages, never as "ahead of it".

// RunsAfterSuffix completes "...was queued and will run after it":
// " (next in line)", " and 1 other queued message", " and 2 other queued
// messages", or "".
func (e *QueuedError) RunsAfterSuffix() string {
	switch {
	case e.Ahead == nil || *e.Ahead < 0:
		return ""
	case *e.Ahead == 0:
		return " (next in line)"
	default:
		return " and " + otherQueued(*e.Ahead)
	}
}

// StillQueuedSuffix completes "this message is already queued from an
// earlier attempt": " (next in line)", ", with 2 other queued messages ahead
// of it", or "".
func (e *QueuedError) StillQueuedSuffix() string {
	switch {
	case e.Ahead == nil || *e.Ahead < 0:
		return ""
	case *e.Ahead == 0:
		return " (next in line)"
	default:
		return ", with " + otherQueued(*e.Ahead) + " ahead of it"
	}
}

func otherQueued(n int) string {
	if n == 1 {
		return "1 other queued message"
	}
	return fmt.Sprintf("%d other queued messages", n)
}

// StatusError is a non-2xx answer to POST /chat, or a refusal CheckIdentity
// found before any turn was sent. Code lets a caller tell an auth failure
// (401/403) from any other refusal without matching on text; the message never
// carries the token.
type StatusError struct {
	Code int
	msg  string
}

func (e *StatusError) Error() string { return e.msg }

// Stream POSTs a turn and invokes onEvent for every SSE frame until the stream
// ends, the turn completes, or ctx is cancelled. It returns the (possibly new)
// conversation id observed on the `conversation` event so the caller can keep
// the thread going. A non-2xx response is returned as an error carrying the
// status + a short body excerpt (never the token).
func (c *Client) Stream(ctx context.Context, message, convID string, onEvent func(Event)) (string, error) {
	return c.StreamInput(ctx, message, convID, "", onEvent)
}

// StreamInput is Stream with an idempotency key (inputID, "" = none): a
// retried POST carrying the same id cannot start or queue the message twice.
func (c *Client) StreamInput(ctx context.Context, message, convID, inputID string, onEvent func(Event)) (string, error) {
	id, _, err := c.streamTurn(ctx, message, convID, inputID, onEvent, false)
	return id, err
}

// StreamTurn is StreamInput for a caller that needs the turn's outcome when
// the turn ends, not when its stream does. The server keeps a turn's stream
// open past its terminal frame for its post-turn work: by default, titling a
// conversation after its first turn, a model call of a few seconds; with
// memory auto-indexing on, mining every turn for memories too. StreamTurn
// returns as soon as the terminal frame has been handed to onEvent, with that
// frame's outcome, and reads the rest of the stream in the background without
// passing it on; rest closes when the stream has ended (or ctx ends it). The
// outcome is StreamInput's, except when a second terminal frame follows the
// first (a turn.error the server sends if its post-turn work fails after the
// turn completed): StreamInput reports the last, StreamTurn the first, the
// outcome of the turn itself. The server counts the turn as running
// until then, so a message posted to the conversation before rest closes is
// queued behind it. ctx must outlive the call for that read: cancelling it
// ends the read, and closes rest, at once. For an outcome without a stream
// (a queue acknowledgement, a refusal, a stream that ended before its
// terminal frame), rest is already closed.
func (c *Client) StreamTurn(ctx context.Context, message, convID, inputID string, onEvent func(Event)) (string, <-chan struct{}, error) {
	return c.streamTurn(ctx, message, convID, inputID, onEvent, true)
}

// noRest is the rest of a stream that has nothing left to read.
var noRest = func() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// streamTurn posts a turn and reads its stream. early makes it StreamTurn:
// it returns at the terminal frame and reads the rest in the background.
// Otherwise it is StreamInput: it reads the stream to its end first.
func (c *Client) streamTurn(ctx context.Context, message, convID, inputID string, onEvent func(Event), early bool) (string, <-chan struct{}, error) {
	var connectors []string
	if convID == "" && (c.cfg.DefaultConnectors || len(c.cfg.Connectors) > 0) {
		var err error
		if connectors, err = c.newConversationConnectors(ctx); err != nil {
			return convID, noRest, err
		}
	}
	body, err := json.Marshal(turnRequest{
		Message:         message,
		ConversationID:  convID,
		Model:           c.turnModel(convID),
		Persona:         c.cfg.Persona,
		InputID:         inputID,
		SubmissionID:    inputID,
		InputIDScope:    c.inputIDScope(inputID),
		EnabledOptional: connectors,
	})
	if err != nil {
		return convID, noRest, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.ServerURL+"/chat", bytes.NewReader(body))
	if err != nil {
		return convID, noRest, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	c.setAuthHeaders(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return convID, noRest, fmt.Errorf("connect %s: %w", c.cfg.ServerURL, err)
	}
	readsBody := false // the stream's reader closes the body instead
	defer func() {
		if !readsBody {
			_ = resp.Body.Close()
		}
	}()

	// A queue acknowledgement is JSON, not a stream: 202 for a newly queued
	// message, 200 for an idempotent replay of one already accepted.
	if resp.StatusCode == http.StatusAccepted ||
		(resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")) {
		var ack struct {
			Queued         bool   `json:"queued"`
			ConversationID string `json:"conversation_id"`
			Input          struct {
				ID       string `json:"id"`
				Position int    `json:"position"`
				Ahead    *int   `json:"ahead"`
				Mode     string `json:"mode"`
				State    string `json:"state"`
			} `json:"input"`
		}
		derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ack)
		if derr == nil && ack.Queued {
			id := orDefault(ack.ConversationID, convID)
			return id, noRest, &QueuedError{ConversationID: id, InputID: ack.Input.ID, Position: ack.Input.Position, Ahead: ack.Input.Ahead, Mode: ack.Input.Mode, State: ack.Input.State, Replay: resp.StatusCode == http.StatusOK}
		}
		// An unreadable acknowledgement (the connection closed mid-body) is not
		// a refusal: fleet may well have queued the message. Report it as a
		// transport failure — an unknown outcome — never as a definite status.
		return convID, noRest, fmt.Errorf("server accepted the request (%d) but its acknowledgement was unreadable: %v", resp.StatusCode, orDefault(errString(derr), "not a queue acknowledgement"))
	}
	if resp.StatusCode != http.StatusOK {
		return convID, noRest, c.refusal(resp)
	}

	newConvID := convID
	// The server names a new conversation on the response headers before any
	// frame (#1591), so a stream that dies before the `conversation` frame
	// still leaves the caller holding the id of the turn it started. Surface it
	// as a `conversation` event too, so callers that track the id from events
	// (the TUI, `fleet acp`) learn it at the same moment.
	if hdr := strings.TrimSpace(resp.Header.Get("X-Fleet-Conversation-Id")); hdr != "" && convID == "" {
		newConvID = hdr
		onEvent(Event{Name: "conversation", Data: map[string]any{"id": hdr}})
	}
	// The turn is named on the headers too; surfaced as a synthetic
	// `turn.identified` event (renderers ignore it) for callers that must
	// address this exact turn later, such as a targeted Stop.
	if hdr := strings.TrimSpace(resp.Header.Get("X-Fleet-Turn-Id")); hdr != "" {
		onEvent(Event{Name: "turn.identified", Data: map[string]any{"turn_id": hdr}})
	}
	type outcome struct {
		convID string
		err    error
	}
	// Buffered: read reports once, early or at the stream's end, and never
	// waits for the report to be taken.
	result := make(chan outcome, 1)
	rest := make(chan struct{})
	// parse reads the stream to its end. Early, it sends the outcome on result
	// as the terminal frame is handled, and reports that it did (sent);
	// otherwise it returns the outcome.
	parse := func() (o outcome, sent bool) {
		terminalSeen, reported := false, false
		var terminalErr error
		perr := parseSSE(resp.Body, func(ev Event) {
			if reported {
				return // the turn has ended: the rest of the stream is dropped
			}
			if ev.Name == "conversation" {
				if id := ev.Str("id"); id != "" {
					newConvID = id
				}
			}
			switch ev.Name {
			case "turn.completed":
				terminalSeen = true
			case "turn.cancelled":
				terminalSeen = true
				terminalErr = context.Canceled
			case "turn.error":
				terminalSeen = true
				terminalErr = fmt.Errorf("turn failed: %s", orDefault(ev.Str("message"), "the server reported an error"))
			case "turn.model_required":
				terminalSeen = true
				terminalErr = fmt.Errorf("turn requires another model: %s", orDefault(ev.Str("message"), "select a different model and retry"))
			}
			onEvent(ev)
			if early && terminalSeen {
				reported = true
				result <- outcome{newConvID, terminalErr}
			}
		})
		// A terminal event is authoritative: turn.completed is emitted only
		// after the canonical history commit, so a transport close racing just
		// afterward must not downgrade that committed outcome to cancellation
		// or read failure.
		switch {
		case reported:
			return outcome{}, true
		case terminalErr != nil:
			return outcome{newConvID, terminalErr}, false
		case terminalSeen:
			return outcome{newConvID, nil}, false
		case ctx.Err() != nil:
			return outcome{newConvID, ctx.Err()}, false
		case perr != nil:
			return outcome{newConvID, perr}, false
		}
		return outcome{newConvID, fmt.Errorf("stream ended before a terminal turn event")}, false
	}
	// read parses the stream, then closes it and rest, before an outcome it
	// did not report early: a caller handed that outcome finds rest closed.
	read := func() {
		o, sent := parse()
		_ = resp.Body.Close()
		close(rest)
		if !sent {
			result <- o
		}
	}
	readsBody = true
	if early {
		go read()
	} else {
		read()
	}
	o := <-result
	return o.convID, rest, o.err
}

// attachFrozenArgsRaw replaces frozen_args with the exact JSON bytes so
// json.Number decoding can preserve integers above 2^53. Other event fields
// keep the default float64 mapping.
func attachFrozenArgsRaw(m map[string]any, raw []byte) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return
	}
	fa, ok := envelope["frozen_args"]
	if !ok || len(fa) == 0 || string(fa) == "null" {
		return
	}
	m["frozen_args"] = fa
}

// refusal turns a non-2xx answer (POST /chat's, or GET /me's in
// CheckIdentity) into a *StatusError with fix-it text, so a refusal reads the
// same whichever request met it. The excerpt is quoted to the user, and
// `fleet acp` hands it to an ACP client that may write it to a log. fleet
// never echoes the token, but a proxy in between might (a debug page dumping
// request headers), so it is redacted once here, before any branch quotes the
// body.
func (c *Client) refusal(resp *http.Response) *StatusError {
	const excerptCap = 512
	excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, excerptCap))
	// The excerpt is quoted to the user, and `fleet acp` hands it to an ACP
	// client that may write it to a log. fleet never echoes the token, but a
	// proxy in between might (a debug page dumping request headers), so
	// redact it once here, before any branch quotes the body.
	excerpt = redactToken(excerpt, c.cfg.APIKey, len(excerpt) == excerptCap)
	msg := strings.TrimSpace(string(excerpt))
	switch resp.StatusCode {
	case http.StatusForbidden:
		return &StatusError{Code: resp.StatusCode, msg: forbiddenMessage(c.who(), excerpt)}
	case http.StatusUnauthorized:
		return &StatusError{Code: resp.StatusCode, msg: fmt.Sprintf("not authorized (%d) for %s: %s", resp.StatusCode, c.who(), unauthorizedText(excerpt, msg))}
	case http.StatusBadRequest:
		// A 400 is fleet refusing the request itself (a body over the chat
		// server's 1 MB cap, an empty message, a model lockdown mode refuses),
		// not who sent it: a key always names its account, so there is no
		// identity 400 for `fleet chat` or `fleet acp` to meet. So it is
		// quoted as a rejection, never as "not authorized".
		if msg == "" {
			return &StatusError{Code: resp.StatusCode, msg: "server rejected the request (400)"}
		}
		return &StatusError{Code: resp.StatusCode, msg: "server rejected the request (400): " + msg}
	case http.StatusPaymentRequired:
		// The sender's budget is at its limit: the body's error says whose and
		// until when, and nothing was sent.
		var budget struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(excerpt, &budget) == nil && budget.Error != "" {
			msg = budget.Error
		}
		return &StatusError{Code: resp.StatusCode, msg: "not sent: " + msg}
	default:
		return &StatusError{Code: resp.StatusCode, msg: fmt.Sprintf("server returned %d: %s", resp.StatusCode, msg)}
	}
}

// forbiddenPrefix opens every 403 text (forbiddenMessage, readOnlyMessage).
const forbiddenPrefix = "server rejected the request (403)"

// forbiddenMessage turns a 403 from POST /chat (or GET /me) into fix-it text,
// keyed on the body each fleet refusal writes: the key check answers
// {"error":"not_a_user_key"} for a key that names no user,
// membershipMiddleware {"error":"not_a_member"} for a key whose account is
// not an enabled user and {"error":"key_predates_account"} for a key bound to
// an earlier account under its email, rejectViewerWrites
// {"error":"read_only"} for a viewer,
// and the IP filter a plain-text "Access denied" (it is the outermost
// middleware and /healthz skips it, so Ping passes and only CheckIdentity and
// the turn fail). Advice is given only for a body that names its cause.
// Anything else — a reverse proxy's page, a refusal added later — is quoted
// as a short excerpt rather than guessed at. The IP-filter text keeps that
// filter's uniformity: it does not say which list matched, because the server
// deliberately does not say either. No branch ever includes the key value.
func forbiddenMessage(email string, body []byte) string {
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	switch refusal.Error {
	case "not_a_member":
		return fmt.Sprintf("%s: %s is not an enabled fleet user; an admin can add it with `fleet chat user add <email> --password -`, or use a user key for a provisioned account", forbiddenPrefix, email)
	case "read_only":
		return readOnlyMessage(email)
	case "not_a_user_key":
		return forbiddenPrefix + ": this API key names no user; the chat API takes a user key (`fleet sched apikey create <name> --type user --user <you@example.com>`)"
	case "key_predates_account":
		return fmt.Sprintf("%s: this API key was minted for an earlier account under %s, or before that account existed; an admin can mint a new key for the account with `fleet sched apikey create <name> --type user --user <email>`", forbiddenPrefix, email)
	}
	switch text := strings.TrimSpace(string(body)); text {
	case "Access denied":
		return forbiddenPrefix + ": the server's IP access control (FLEET_IP_ALLOWLIST / FLEET_IP_DENYLIST) does not admit this client's address; connect from an admitted address, or ask an admin to admit this one"
	case "":
		return forbiddenPrefix
	default:
		return forbiddenPrefix + ": " + shortExcerpt(text, 160)
	}
}

// unauthorizedText is a 401 body as fix-it text: the server's JSON refusals
// carry a "message" naming the fix (a retired token, a missing, invalid or
// expired key); anything else is quoted.
func unauthorizedText(body []byte, msg string) string {
	var refusal struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &refusal) == nil && refusal.Message != "" {
		return refusal.Message
	}
	return msg
}

// readOnlyMessage is the viewer's refusal text, in one place for both ways it
// is met: a turn's 403 {"error":"read_only"} (forbiddenMessage), and the
// viewer role CheckIdentity reads off GET /me before any turn is sent.
func readOnlyMessage(email string) string {
	return fmt.Sprintf("%s: %s has the read-only viewer role and cannot send messages; an admin can change it with `fleet chat user role %s --role member`", forbiddenPrefix, email, email)
}

// redactToken replaces every whole occurrence of token in a quoted response
// body with "[redacted]". When the read filled its cap (truncated), a token can
// also be cut off at the end, where the whole-token match cannot see it, so the
// longest suffix that is a proper prefix of the token is dropped too; trimming
// a few legitimate bytes from an already-cut excerpt costs nothing. An empty
// token is skipped: ReplaceAll with an empty old value would insert the
// placeholder between every byte.
func redactToken(excerpt []byte, token string, truncated bool) []byte {
	if token == "" {
		return excerpt
	}
	excerpt = bytes.ReplaceAll(excerpt, []byte(token), []byte("[redacted]"))
	if truncated {
		for n := len(token) - 1; n > 0; n-- {
			if bytes.HasSuffix(excerpt, []byte(token[:n])) {
				return excerpt[:len(excerpt)-n]
			}
		}
	}
	return excerpt
}

// shortExcerpt collapses whitespace to single spaces and caps the result at
// limit runes, so a refusal body quoted into an error (a proxy's HTML error
// page, say) stays one short line instead of flooding the terminal.
func shortExcerpt(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}

// parseSSE reads a text/event-stream and calls fn for each complete frame. It
// handles multi-line `data:` (joined with "\n"), `id:`, and `event:` (default
// "message"), and ignores comments (`:`-prefixed heartbeats). A frame whose data
// is not valid JSON is delivered with a nil Data map (still useful for its Name).
func parseSSE(r io.Reader, fn func(Event)) error {
	sc := bufio.NewScanner(r)
	// Allow long frames (a big tool result or text block in one data line).
	// A 1 MiB frozen object, its summary and handler-only pattern arguments can
	// each expand sixfold under JSON escaping. Budget all three plus metadata.
	sc.Buffer(make([]byte, 0, 64*1024), 24*1024*1024)

	var id, name string
	var data strings.Builder
	flush := func() {
		if name == "" && data.Len() == 0 {
			return
		}
		ev := Event{ID: id, Name: name}
		if ev.Name == "" {
			ev.Name = "message"
		}
		if data.Len() > 0 {
			raw := []byte(data.String())
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil {
				attachFrozenArgsRaw(m, raw)
				ev.Data = m
			}
		}
		fn(ev)
		id, name = "", ""
		data.Reset()
	}

	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "": // frame boundary
			flush()
		case strings.HasPrefix(line, ":"): // comment/heartbeat
			continue
		case strings.HasPrefix(line, "id:"):
			id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	flush() // a final frame not terminated by a blank line
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read stream: %w", err)
	}
	return nil
}

// DefaultModel fetches the workspace's advertised default model slug from
// GET /client-config — the same endpoint the web model picker reads — so a
// `fleet chat` with no --model lands on the same model a new web chat would
// instead of dying on the server's "frontend must send a model" rejection
// (#provider-aware model selection makes an empty slug a hard error).
func (c *Client) DefaultModel(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.ServerURL+"/client-config", nil)
	if err != nil {
		return "", err
	}
	c.setAuthHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("client-config returned %d", resp.StatusCode)
	}
	var body struct {
		Models struct {
			DefaultModel string `json:"default_model"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", fmt.Errorf("decode client-config: %w", err)
	}
	return strings.TrimSpace(body.Models.DefaultModel), nil
}

// ResolveApproval approves (or denies) a staged approval card: POST
// /conversations/{convID}/approvals/{approvalID} with {"approved": bool} — the
// exact call the web approval card's Send/Cancel buttons make. On approve the
// server runs the staged tool and returns its outcome; the returned strings are
// the resolution status ("approved"/"rejected") and the tool's result text.
func (c *Client) ResolveApproval(ctx context.Context, convID, approvalID string, approved bool) (string, string, error) {
	status, result, _, err := c.ResolveApprovalWithOptions(ctx, convID, approvalID, ApprovalDecision{Approved: approved})
	return status, result, err
}

// ApprovalDecision uses the existing governed web approval endpoint.
type ApprovalDecision struct {
	Approved bool           `json:"approved"`
	Scope    string         `json:"scope,omitempty"`
	Pattern  string         `json:"pattern,omitempty"`
	Edits    *ScheduleEdits `json:"edits,omitempty"`
}

type ScheduleEdits struct {
	Name   *string `json:"name,omitempty"`
	Prompt *string `json:"prompt,omitempty"`
	Cron   *string `json:"cron,omitempty"`
}

type approvalRunningError struct{}

func (approvalRunningError) Error() string {
	return "approval execution is still running; retry to retrieve its outcome"
}

func (c *Client) ResolveApprovalWithOptions(ctx context.Context, convID, approvalID string, decision ApprovalDecision) (string, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 11*time.Minute)
	defer cancel()
	body, err := json.Marshal(decision)
	if err != nil {
		return "", "", "", err
	}
	url := c.cfg.ServerURL + "/conversations/" + url.PathEscape(convID) + "/approvals/" + url.PathEscape(approvalID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	c.setAuthHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("connect %s: %w", c.cfg.ServerURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", "", "", fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(excerpt)))
	}
	var out struct {
		Status           string `json:"status"`
		ResultText       string `json:"result_text"`
		Model            string `json:"model"`
		IsErr            bool   `json:"is_err"`
		Executing        bool   `json:"executing"`
		ExecutionUnknown bool   `json:"execution_unknown"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return "", "", "", fmt.Errorf("decode approval response: %w", err)
	}
	if out.Executing {
		// Consent has been claimed, but the detached server action has not
		// finished. Retain the card for an idempotent status retry, not success.
		return "", out.ResultText, "", approvalRunningError{}
	}
	if out.ExecutionUnknown {
		// What the server says about it: that the action may have taken
		// effect, to look it up first, and the cause.
		if text := strings.TrimSpace(out.ResultText); text != "" {
			return out.Status, out.ResultText, "", fmt.Errorf("approval was recorded, but whether the action ran is not known: %s", text)
		}
		return out.Status, out.ResultText, "", fmt.Errorf("approval was recorded, but its execution outcome is unavailable")
	}
	if out.IsErr || (decision.Approved && out.Status != "approved") || (!decision.Approved && out.Status != "rejected") {
		return out.Status, out.ResultText, out.Model, fmt.Errorf("approval resolved as %q: %s", out.Status, out.ResultText)
	}
	return out.Status, out.ResultText, out.Model, nil
}

// Cancel stops the conversation's in-flight turn server-side: POST
// /conversations/{convID}/cancel with scope "turn" — the web Stop button's
// call, narrowed so follow-ups already queued on the conversation still run.
// turnID ("" = whichever turn is running) targets one turn: the server cancels
// it only while it is the running turn, so a Stop for a turn that already
// ended can never hit a successor. A targeted Stop that found its turn no
// longer running returns ErrTurnNotRunning: nothing was stopped, and the
// turn's own outcome is what happened.
// Aborting the Stream context alone does not stop the turn: the server
// deliberately detaches a turn from its HTTP request so a dropped connection
// cannot kill work mid-flight. The caller's ctx may already be cancelled, so
// Cancel uses its own short deadline rather than inheriting it.
func (c *Client) Cancel(convID, turnID string) error {
	payload := []byte(`{"scope":"turn"}`)
	id := strings.TrimSpace(turnID)
	if id != "" {
		payload, _ = json.Marshal(map[string]string{"scope": "turn", "turn_id": id})
	}
	err := c.postCancel(convID, payload)
	var se *StatusError
	if id != "" && errors.As(err, &se) && se.Code == http.StatusConflict {
		return ErrTurnNotRunning
	}
	return err
}

// ErrStopUnconfirmed is a targeted Stop's answer when fleet sent the cancel
// but the turn had not confirmed it (by its terminal frame) in time: it may
// have been stopped, or may have completed anyway.
var ErrStopUnconfirmed = errors.New("fleet sent the Stop, but the turn has not confirmed it yet")

// ErrTurnNotRunning is Cancel's answer when the named turn had already ended,
// and CancelInput's when the input had already finished: the Stop cancelled
// nothing.
var ErrTurnNotRunning = errors.New("the turn had already ended; nothing was stopped")

// CancelInput stops one input by its idempotency key (the input_id it was
// submitted with), wherever it is: withdrawn if still queued, cancelled if its
// turn runs, and refused if its turn has not registered yet. The server does
// this atomically with turn registration, so a caller whose answer was lost
// can stop its own input without knowing which state it reached. An input
// that had already finished returns ErrTurnNotRunning.
func (c *Client) CancelInput(convID, inputID string) error {
	payload, _ := json.Marshal(map[string]string{"scope": "turn", "input_id": strings.TrimSpace(inputID)})
	err := c.postCancel(convID, payload)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusConflict {
		return ErrTurnNotRunning // the input had already finished: nothing was stopped
	}
	return err
}

func (c *Client) postCancel(convID string, payload []byte) error {
	if strings.TrimSpace(convID) == "" {
		return nil // no conversation yet → nothing is running server-side
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u := c.cfg.ServerURL + "/conversations/" + url.PathEscape(convID) + "/cancel"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.setAuthHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect %s: %w", c.cfg.ServerURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		return ErrStopUnconfirmed // sent, but the turn has not confirmed it yet
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &StatusError{Code: resp.StatusCode, msg: fmt.Sprintf("cancel returned %d: %s", resp.StatusCode, strings.TrimSpace(string(excerpt)))}
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Ping reports whether the server's /healthz answers quickly — a fast, friendly
// preflight so `fleet chat` can say "server not reachable" instead of hanging on
// the first turn. Best-effort; never returns the token.
//
// /healthz also answers 503 {"status":"degraded"} while one model's circuit
// breaker is open (a provider incident, a delisted model). Turns still run
// then, falling back to another model, so that answer counts as reachable:
// refusing to open a session over it would lock the user out of a working
// server. The answer counts only with fleet's X-Fleet-Active-Turns and
// X-Fleet-Active-Approvals headers on it (as the update idle gate requires),
// so a 503 from some other server in the way is still reported. /healthz
// rather than /livez because a proxy in front of the chat API
// (fleet-buzz-gateway, docs/ACP.md) may forward only the paths `fleet acp`
// has always called; that gateway passes response headers through.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.ServerURL+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("fleet server not reachable at %s (is it running? `fleet status`): %w", c.cfg.ServerURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable && fleetHealthzHeaders(resp.Header) && healthzProviderDegraded(resp.Body) {
		return nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("fleet server health check returned %d", resp.StatusCode)
	}
	return nil
}

// fleetHealthzHeaders reports whether a response carries the work counters
// fleet's /healthz sets on every answer.
func fleetHealthzHeaders(h http.Header) bool {
	for _, name := range []string{"X-Fleet-Active-Turns", "X-Fleet-Active-Approvals"} {
		if n, err := strconv.Atoi(strings.TrimSpace(h.Get(name))); err != nil || n < 0 {
			return false
		}
	}
	return true
}

// healthzProviderDegraded reports whether a /healthz body is the server's
// open-circuit answer, {"status":"degraded",...}.
func healthzProviderDegraded(body io.Reader) bool {
	var v struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 4<<10)).Decode(&v); err != nil {
		return false
	}
	return v.Status == "degraded"
}

// roleViewer is the read-only role's name on GET /me (store.RoleViewer: this
// package talks to the server over HTTP and does not import the store).
const roleViewer = "viewer"

// CheckIdentity asks the server, before any turn is sent, whether it would
// take turns from this client's user and token, so a refusal can be reported
// when a session opens rather than on its first message. GET /me passes the
// same IP filter, shared-token check and membership check as POST /chat, so
// a 401 or 403 there is the refusal the first turn would get, in the same
// words (refusal). The viewer role is the one refusal /me cannot answer with —
// rejectViewerWrites stops only writes — so it is read off the role /me
// reports, and given the text a turn's read_only 403 gets (readOnlyMessage),
// as a 403.
//
// Any other answer is not a verdict on the identity, and returns nil so the
// session opens and its first turn reports whatever is wrong: a 404 (a server
// older than /me: `fleet acp` may be a newer binary than the server), a 5xx,
// a 400, a 429, and a 200 whose body is unreadable (the checks in front of the
// handler passed, so the user is admitted; only the role is unknown, and a
// viewer's first turn still gets the read_only refusal). An unreachable
// server (refused, unresolvable, or silent past the check's 10s bound) is an
// error worded like a turn's ("connect <url>: …"). A quoted body is redacted
// and capped as a turn's is, and no branch includes the token.
func (c *Client) CheckIdentity(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.ServerURL+"/me", nil)
	if err != nil {
		return err
	}
	c.setAuthHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect %s: %w", c.cfg.ServerURL, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return c.refusal(resp)
	case http.StatusOK:
		var me struct {
			Email string `json:"email"`
			Role  string `json:"role"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&me) != nil {
			return nil
		}
		// The key names the account; --email / $FLEET_USER_EMAIL only says
		// which account the caller expects, so a key for another one is
		// refused before any turn runs as the wrong person.
		got := pgtext.EmailKey(me.Email)
		c.emailMu.Lock()
		expect := c.cfg.Email
		if expect == "" {
			c.cfg.Email = got
		}
		c.emailMu.Unlock()
		if expect != "" && got != "" && got != expect {
			return &StatusError{Code: http.StatusForbidden, msg: fmt.Sprintf("%s: this API key acts as %s, not %s; use a key for %s, or drop --email/$FLEET_USER_EMAIL", forbiddenPrefix, got, expect, expect)}
		}
		if me.Role == roleViewer {
			return &StatusError{Code: http.StatusForbidden, msg: readOnlyMessage(c.who())}
		}
	}
	return nil
}

// Email is the account the client acts as: the expected one, or the one
// CheckIdentity read off GET /me ("" before that).
func (c *Client) Email() string {
	c.emailMu.Lock()
	defer c.emailMu.Unlock()
	return c.cfg.Email
}
