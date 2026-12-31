package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/netguard"
	"github.com/ElcanoTek/fleet/internal/safe"
)

const (
	// DefaultMCPHTTPTimeout is the fallback timeout for HTTP requests to MCP
	// servers when the caller supplies no context deadline. Sized to match the
	// agent loop's 5-minute toolCallTimeout (above Explorer's 240s
	// EXPLORER_API_MAX_SECONDS), while calls carrying an explicit context
	// deadline (WithCallTimeout, approved cards, long batches) honor their own
	// deadline instead of being cut short by a fixed http.Client.Timeout.
	DefaultMCPHTTPTimeout = 5 * time.Minute

	// MaxToolsPerServer bounds the number of tools a single MCP server may
	// advertise in tools/list so an untrusted connector cannot flood catalog
	// discovery or schema validation with tens of thousands of definitions.
	MaxToolsPerServer = 512

	// MaxToolsListBytes bounds the raw tools/list JSON-RPC result payload from a
	// single MCP server (separate from the 64 MiB tools/call capture cap).
	MaxToolsListBytes = 4 * 1024 * 1024

	// nullString is the string representation of a JSON null
	nullString = "null"

	// mcpProtocolVersion is the Model Context Protocol revision fleet
	// announces during the `initialize` handshake. Every fast.io/SSP/email
	// MCP server in this repo speaks 2024-11-05; keep this pinned until
	// the entire fleet supports a newer revision.
	mcpProtocolVersion = "2024-11-05"

	// jsonRPCVersion is the JSON-RPC envelope version every transport
	// emits. Defined once so the stdio call path, the HTTP call path, and
	// future transports stay in lockstep.
	jsonRPCVersion = "2.0"

	// jsonRPCFieldName is the JSON object key MCP and JSON-RPC payloads
	// use for the "name" field. Hoisted because the literal repeats
	// across the initialize handshake and the tools/call payload.
	jsonRPCFieldName = "name"

	// jsonRPCFieldJSONRPC is the envelope's `jsonrpc` field name used by
	// every JSON-RPC request map this package emits.
	jsonRPCFieldJSONRPC = "jsonrpc"

	// jsonRPCFieldProtocolVersion is the `protocolVersion` key used in
	// MCP `initialize` request and response payloads.
	jsonRPCFieldProtocolVersion = "protocolVersion"
)

// Client represents an MCP client that can connect to servers via stdio or HTTP
type Client struct {
	servers map[string]*Server
	mu      sync.RWMutex

	// reloadMu serializes Reload (#218) so two concurrent reloads can't both
	// build a server for the same name and leak the loser's transport, and can't
	// interleave their map swaps. It is NOT held during a tool call — only across
	// a reload's diff+swap+drain.
	reloadMu sync.Mutex

	// attached names the servers this Client serves but does not own
	// (AttachServer). Guarded by mu.
	attached map[string]bool
}

// Server represents a connection to an MCP server
type Server struct {
	// mu protects transport and retired; callers may give up waiting. A
	// server that takes one call at a time holds it exclusively for the
	// whole call. One that takes calls concurrently (concurrent) holds it
	// shared, while a restart, a reload and a close stay exclusive: they
	// wait for the calls in flight and hold back new ones.
	mu        ctxMutex
	name      string
	transport Transport
	// toolsMu guards tools separately from mu: initialize reassigns the slice
	// during a mid-call stdio restart (which holds mu for the whole restart,
	// network round-trip included), while catalog readers (GetAllTools and
	// friends) hold only Client.mu. Guarding reads with mu would block every
	// catalog snapshot behind a hung restart; a dedicated RWMutex makes the
	// assignment race-free without coupling readers to restart latency.
	toolsMu sync.RWMutex
	tools   []Tool

	// def is the descriptor this server was built from, retained so a hot
	// reload (#218) can diff the live server against a new manifest and decide
	// unchanged / restart, and so a dead stdio server (def.Command set) can be
	// respawned with the same command, args, env and dir. Empty for the
	// synthetic inline-http-tools server.
	def ServerDef

	// concurrent says calls may overlap on this server: an HTTP server, where
	// each call is a request of its own, or a stdio server that did not opt
	// out with ServerDef.MaxConcurrentCalls 1. slots then bounds the stdio calls in
	// flight; nil = no bound of its own. Both are set once, by buildServer.
	concurrent bool
	slots      chan struct{}

	// retired is set under mu when a reload (#218) removes or replaces this
	// server, or when Client.Close shuts it down (#1108) — in both cases after
	// any in-flight call drains and before/as its transport is closed. callTool
	// refuses a call to a retired server, so a caller that captured this
	// *Server just before the registry swap (or racing shutdown) can't
	// resurrect a killed stdio subprocess via the dead-transport restart path
	// (which would leak an unreachable, credential-holding process).
	retired bool
}

// Transport interface for different MCP connection types
type Transport interface {
	Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error)
	// Notify sends a JSON-RPC notification (no id, no response expected) — used
	// for the MCP lifecycle's notifications/initialized.
	Notify(ctx context.Context, method string, params interface{}) error
	Close() error
}

// Tool represents an MCP tool
type Tool struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"inputSchema"`
	// Annotations are the server's own hints about the tool's behaviour
	// (MCP 2025-03-26 §tools.annotations). They are advisory — a server may
	// omit or misstate them — and fleet uses them only where a wrong hint
	// costs nothing: the add-time key probe (internal/remotemcp) prefers a
	// tool the server marks read-only for its one verification call. Nil
	// when the server sent none.
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
	// Critical marks a custom connector tool (such as a POST/PUT/PATCH/DELETE
	// HTTP tool or a mutating Playwright tool) as requiring human approval in
	// interactive chat and confirm_audit in scheduled runs, scoped to the
	// specific server/run that mounted it.
	Critical bool `json:"critical,omitempty"`
}

// ToolAnnotations mirrors the MCP tool annotation object. Every hint is a
// pointer so "absent" and "false" stay distinguishable.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// ToolResult represents the result of a tool call
type ToolResult struct {
	Content []ContentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// RPCError represents a JSON-RPC error that can be unmarshaled from either
// a string or an object with code/message fields.
// Some MCP servers (e.g., Adverity) return errors as plain strings like "Unauthorized"
// instead of the standard {code, message} object format.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Raw     string `json:"-"` // Original JSON for debugging
	// HTTPStatus is the non-2xx status the error arrived under, 0 when it
	// came on a 2xx (or over stdio). The JSON-RPC error is what callers
	// branch on; the status is kept so a classifier can still tell a 503
	// whose body happens to be a JSON-RPC error from a server's own refusal.
	HTTPStatus int `json:"-"`
}

// HTTPStatusError is what the HTTP transport returns when a server answers a
// JSON-RPC call with a non-2xx status and a body that is not a JSON-RPC
// response. Vendors put the actionable reason there as plain text — GitHub's
// remote MCP server answers a dead bearer with
// `401 unauthorized: AuthenticateToken authentication failed` — and before
// this type existed the transport tried to decode that body as JSON-RPC and
// reported "invalid character 'u' looking for beginning of value" instead,
// which left the GitHub verification in #1006 blind to a plain credential
// rejection. Body is the first line of the response, bounded, so the error
// names the reason without becoming a transcript.
type HTTPStatusError struct {
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("MCP http: HTTP %d %s", e.StatusCode, http.StatusText(e.StatusCode))
	}
	return fmt.Sprintf("MCP http: HTTP %d %s: %s", e.StatusCode, http.StatusText(e.StatusCode), e.Body)
}

// Unauthorized reports whether the server refused the request's credential.
// A caller holding a STORED credential (the per-user remote-MCP overlay) uses
// it to record that the connection needs re-authorization instead of
// retrying the same dead token every turn.
func (e *HTTPStatusError) Unauthorized() bool { return e.StatusCode == http.StatusUnauthorized }

// httpStatusBodyCap bounds how much of a non-2xx body is read for the error:
// enough for the vendor's one-line reason, never a page.
const httpStatusBodyCap = 4 * 1024

// httpStatusResponse handles a non-2xx answer to a JSON-RPC call. Servers do
// sometimes carry a JSON-RPC error object on a 4xx/5xx, and callers inspect
// those (method-not-found, invalid params), so a body that IS a JSON-RPC
// response keeps its existing parse; anything else becomes an HTTPStatusError
// carrying the status and the body's first line.
func (t *HTTPTransport) httpStatusResponse(ctx context.Context, resp *http.Response, wantID int) (json.RawMessage, error) {
	// Keep the first httpStatusBodyCap bytes for the error message while the
	// decoder streams the whole body: the two must not share one bound. The
	// first version of this path decoded only that head, so a JSON-RPC body
	// longer than 4 KiB on a non-2xx became "unparsable" — and Google's Drive
	// MCP server answers tools/list with HTTP 403 and a complete 43-tool
	// result when the project has not enabled the drivemcp service (#1006),
	// which left the server unmountable where every fleet before the status
	// check would have honored the body.
	head := &headCapture{max: httpStatusBodyCap}
	br := bufio.NewReader(io.TeeReader(resp.Body, head))
	if first, err := peekNonSpace(br); err == nil && first == '{' {
		// A JSON-RPC response is identified by its version member or by
		// answering our request id — not by merely having an "error" key,
		// which a Google-style REST error ({"error":{"code":403,…}}) also
		// has and which must stay an HTTPStatusError with its own text.
		if env, derr := decodeJSONRPCEnvelope(br); derr == nil && (env.JSONRPC != "" || env.ID.matchesInt(wantID)) {
			t.noteStatusBodyMismatch(ctx, resp.StatusCode, env)
			result, ierr := interpretJSONRPC(env, wantID)
			var rpcErr *RPCError
			var unattributed *UnattributedResponseError
			switch {
			case errors.As(ierr, &rpcErr):
				rpcErr.HTTPStatus = resp.StatusCode
			case errors.As(ierr, &unattributed):
				unattributed.HTTPStatus = resp.StatusCode
			}
			return result, ierr
		}
	}
	// The head holds only what the peek or the decoder pulled through the tee
	// so far — for a plain-text body that is one bufio fill, i.e. one Read. A
	// server (or proxy) that flushes its reason in pieces would leave the quoted
	// line cut at the first chunk, so drain up to the cap through br before
	// quoting: headCapture stops at httpStatusBodyCap regardless, so this reads
	// at most that much more and restores the whole-first-line guarantee the
	// pre-tee io.ReadAll(io.LimitReader(...)) gave.
	_, _ = io.Copy(io.Discard, io.LimitReader(br, int64(httpStatusBodyCap)))
	return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Body: quoteStatusBody(head.buf)}
}

// noteStatusBodyMismatch logs — once per transport, so a chatty server does
// not flood the host log — that the server answered a non-2xx status with a
// JSON-RPC RESULT. The body wins: it is the protocol-level answer, and every
// fleet before the status check honored it. The disagreement is still worth
// one line, because for Google's Workspace MCP servers it is the visible
// symptom of a project that has not enabled the *mcp.googleapis.com service
// (or is not enrolled in the Developer Preview); the tool calls that follow
// carry the real "the caller does not have permission".
func (t *HTTPTransport) noteStatusBodyMismatch(ctx context.Context, status int, env *jsonrpcEnvelope) {
	if len(env.Result) == 0 || string(env.Result) == nullString {
		return
	}
	t.mu.Lock()
	logged := t.statusMismatchLogged
	t.statusMismatchLogged = true
	t.mu.Unlock()
	if logged {
		return
	}
	logging.From(ctx).Warn("MCP http: server answered a non-2xx HTTP status with a JSON-RPC result; honoring the body (the status is out of spec — for a Google Workspace MCP server, check that the project has enabled the *mcp.googleapis.com service)", "status", status, "status_text", http.StatusText(status))
}

// headCapture is an io.Writer that keeps only the first max bytes written
// through it, so an error message can quote the start of a body the decoder
// streamed past without the body being held in memory twice.
type headCapture struct {
	buf []byte
	max int
}

func (h *headCapture) Write(p []byte) (int, error) {
	if room := h.max - len(h.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		h.buf = append(h.buf, p[:room]...)
	}
	return len(p), nil
}

// peekNonSpace consumes leading JSON whitespace and reports the next byte
// without consuming it.
func peekNonSpace(br *bufio.Reader) (byte, error) {
	for {
		b, err := br.Peek(1)
		if err != nil {
			return 0, err
		}
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = br.ReadByte()
		default:
			return b[0], nil
		}
	}
}

// quoteStatusBody turns a bounded non-2xx response head into a single-line
// summary for HTTPStatusError.Body: plain-text bodies keep only their first
// line, while pretty-printed JSON error objects (whose first line is bare "{")
// have their whitespace collapsed first so fields like "message" survive.
func quoteStatusBody(b []byte) string {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return firstLine([]byte(strings.Join(strings.Fields(string(trimmed)), " ")))
	}
	return firstLine(trimmed)
}

// firstLine returns the first line of b, whitespace-collapsed and bounded, for
// an error message.
func firstLine(b []byte) string {
	line := string(b)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	line = strings.Join(strings.Fields(line), " ")
	const maxLine = 200
	if len(line) > maxLine {
		line = line[:maxLine] + "…"
	}
	return line
}

// UnmarshalJSON implements custom unmarshaling to handle both string and object error formats.
func (e *RPCError) UnmarshalJSON(data []byte) error {
	// Store raw JSON for debugging
	e.Raw = string(data)

	// Try to unmarshal as object first (standard JSON-RPC format)
	var objError struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &objError); err == nil && (objError.Code != 0 || objError.Message != "") {
		e.Code = objError.Code
		e.Message = objError.Message
		return nil
	}

	// Try to unmarshal as string (non-standard but used by some servers)
	var strError string
	if err := json.Unmarshal(data, &strError); err == nil {
		e.Code = 0 // Unknown code
		e.Message = strError
		return nil
	}

	// Fallback: use raw JSON as message
	e.Code = 0
	e.Message = string(data)
	return nil
}

// Error implements the error interface
func (e *RPCError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("MCP error (%d): %s", e.Code, e.Message)
	}
	return fmt.Sprintf("MCP error: %s", e.Message)
}

// JSONRPCID represents a JSON-RPC ID that can be either a string or a number.
// Per JSON-RPC 2.0 spec, id can be String, Number, or Null.
// Some servers (e.g., Adverity) return string IDs like "1" instead of numeric 1.
type JSONRPCID struct {
	StringValue string
	IntValue    int
	IsString    bool
}

// UnmarshalJSON implements custom unmarshaling to handle both string and number IDs.
func (id *JSONRPCID) UnmarshalJSON(data []byte) error {
	// Try to unmarshal as number first (most common)
	var numID int
	if err := json.Unmarshal(data, &numID); err == nil {
		id.IntValue = numID
		id.StringValue = fmt.Sprintf("%d", numID)
		id.IsString = false
		return nil
	}

	// Try to unmarshal as string
	var strID string
	if err := json.Unmarshal(data, &strID); err == nil {
		id.StringValue = strID
		id.IsString = true
		// Try to parse as int for comparison purposes
		if _, err := fmt.Sscanf(strID, "%d", &id.IntValue); err != nil {
			id.IntValue = 0 // Non-numeric string ID
		}
		return nil
	}

	// Fallback: store raw as string
	id.StringValue = string(data)
	id.IsString = true
	return nil
}

// String returns the string representation of the ID for comparison/logging.
func (id JSONRPCID) String() string {
	return id.StringValue
}

// matchesInt reports whether the ID equals the given integer request id,
// tolerating servers that echo numeric ids back as strings. Non-numeric
// string ids parse to IntValue 0 and can never match (request ids start
// at 1).
func (id JSONRPCID) matchesInt(want int) bool {
	return id.IntValue == want
}

// MarshalJSON implements JSON marshaling.
func (id JSONRPCID) MarshalJSON() ([]byte, error) {
	if id.IsString {
		return json.Marshal(id.StringValue)
	}
	return json.Marshal(id.IntValue)
}

// NewClient creates a new MCP client
func NewClient() *Client {
	return &Client{
		servers: make(map[string]*Server),
	}
}

// AddStdioServer adds a stdio-based MCP server. dir is the working directory the
// subprocess launches in (the client-config bundle root, so relative `mcp/*.py`
// args resolve there); "" inherits the caller's cwd.
func (c *Client) AddStdioServer(ctx context.Context, name, command string, args []string, env map[string]string, dir string) error {
	return c.AddStdioServerDef(ctx, ServerDef{Name: name, Command: command, Args: args, Env: env, Dir: dir})
}

// AddStdioServerDef is AddStdioServer for a full descriptor, which can also
// say how many calls the server takes at once (ServerDef.MaxConcurrentCalls).
func (c *Client) AddStdioServerDef(ctx context.Context, def ServerDef) error {
	server, err := StartStdioServer(ctx, def)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.servers[def.Name] = server
	c.mu.Unlock()

	return nil
}

// HTTPServerOptions configures an HTTP MCP server registration. It exists for
// the per-user remote-MCP path (#443): those servers are user-supplied, so they
// must dial through an SSRF-safe HTTP client (HTTPClient) and carry a per-user
// bearer (Headers). The bundle's operator-configured HTTP servers pass only
// Headers (and TLS), keeping the default client.
type HTTPServerOptions struct {
	// Headers are sent with every request (e.g. Authorization: Bearer <token>).
	Headers map[string]string
	// HTTPClient overrides the default client — pass the SSRF-safe client for
	// user-supplied URLs. nil = the default bounded client.
	HTTPClient *http.Client
	// TLS, when non-nil, hardens the handshake (CA pinning / mTLS / public-key
	// pin) for an operator-configured server (#280). Ignored when HTTPClient is
	// set (that caller already owns the full client). nil = default system TLS.
	TLS *TLSOptions
}

// AddHTTPServerWithOptions adds an HTTP-based MCP server with full control over
// the headers and the underlying HTTP client.
func (c *Client) AddHTTPServerWithOptions(ctx context.Context, name, url string, opts HTTPServerOptions) error {
	// The def is retained for hot-reload diffing (#218). The per-user SSRF
	// client (opts.HTTPClient) case is never manifest-reloaded, so leaving its
	// def http-shaped is harmless.
	server, err := buildServer(ctx, ServerDef{Name: name, URL: url, Headers: opts.Headers, TLS: opts.TLS}, opts.HTTPClient)
	if err != nil {
		return wrapBuildError(err, "failed to create http transport", "failed to initialize server")
	}

	c.mu.Lock()
	c.servers[name] = server
	c.mu.Unlock()

	return nil
}

// ServerTool pairs an MCP tool with the name of the server that provides it.
type ServerTool struct {
	ServerName string
	// CatalogServer is the bundle catalog entry the server was bound from
	// (ServerDef.CatalogName): "pages" for the named-account seat registered
	// as "pages_acct2". Empty means ServerName.
	CatalogServer string
	Tool          Tool
	// RemoteOverlay marks a tool provided by a per-user hosted remote MCP
	// overlay rather than the deployment's bundle catalog, so bundle-only
	// post-processing (such as minting fleet-download:// handles for bundled
	// connectors) never trusts a user-mounted server sharing the same name.
	RemoteOverlay bool
}

// HasServer reports whether a server is registered with the given name.
func (c *Client) HasServer(name string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.servers[name]
	return ok
}

// GetAllTools returns all tools from all connected servers, preserving server
// names. Servers come in sorted-name order and each server's tools in its own
// tools/list order, so the same set of servers always yields the same slice.
// That order reaches the model's tool roster, which the prompt-cache contract
// requires to be byte-stable turn to turn (docs/PROMPT-CACHE-CONTRACT.md);
// ranging the map directly reshuffled it on every new client.
func (c *Client) GetAllTools() []ServerTool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	names := make([]string, 0, len(c.servers))
	for name := range c.servers {
		names = append(names, name)
	}
	sort.Strings(names)
	var allTools []ServerTool
	for _, name := range names {
		server := c.servers[name]
		for _, tool := range server.toolsSnapshot() {
			allTools = append(allTools, ServerTool{
				ServerName:    server.name,
				CatalogServer: server.def.CatalogName(),
				Tool:          tool,
			})
		}
	}
	return allTools
}

// CallToolOn calls toolName on the named server. This is the
// collision-proof routing path: the agent layer registers tools as
// mcp_<server>_<tool> precisely because bare names overlap across
// servers, so the dispatch must carry the server name too.
func (c *Client) CallToolOn(ctx context.Context, serverName, toolName string, arguments map[string]interface{}) (*ToolResult, error) {
	c.mu.RLock()
	server, ok := c.servers[serverName]
	c.mu.RUnlock()
	if !ok {
		return nil, MarkNotSent(fmt.Errorf("MCP server not found: %s", serverName))
	}
	return server.callTool(ctx, toolName, arguments)
}

// Close closes all server connections. Each server is retired under its own
// mutex — mirroring reload's drainAndClose — because just closing transports
// left a race (#1108): an in-flight callTool whose transport died while Close
// ran matched isTransportDeadError and restartLocked respawned a credentialed
// subprocess AFTER Close returned, with nothing left to ever close it (broker
// mode's process-group SIGKILL contains that; in-process mode leaked it).
// Taking Server.mu waits for the in-flight call — bounded, since every
// transport Call respects its context — then closes whatever transport that
// call left behind (a restarted one included), and retired refuses every
// later call instead of respawning.
func (c *Client) Close() error {
	// A server this Client does not own keeps running; only the calls made
	// through this Client have to end first.
	for _, s := range c.detachServers() {
		s.mu.Lock()
		s.mu.Unlock() //nolint:staticcheck // SA2001: the empty section IS the drain
	}

	c.mu.RLock()
	servers := make([]*Server, 0, len(c.servers))
	for _, server := range c.servers {
		servers = append(servers, server)
	}
	c.mu.RUnlock()

	// Retire concurrently, matching Reload's drain: one server with a long
	// in-flight call (or a hung child eating the full stdioCloseGrace) must
	// not delay shutting down the others.
	var (
		wg     sync.WaitGroup
		errsMu sync.Mutex
		errs   []error
	)
	for _, server := range servers {
		wg.Add(1)
		go func(s *Server) {
			defer wg.Done()
			s.mu.Lock()
			defer s.mu.Unlock()
			s.retired = true
			if err := s.transport.Close(); err != nil {
				errsMu.Lock()
				errs = append(errs, err)
				errsMu.Unlock()
			}
		}(server)
	}
	wg.Wait()

	if len(errs) > 0 {
		return fmt.Errorf("errors closing servers: %v", errs)
	}
	return nil
}

func (s *Server) initialize(ctx context.Context) error {
	// Call initialize method
	result, err := s.transport.Call(ctx, "initialize", map[string]interface{}{
		jsonRPCFieldProtocolVersion: mcpProtocolVersion,
		"capabilities":              map[string]interface{}{},
		"clientInfo": map[string]string{
			jsonRPCFieldName: "fleet",
			"version":        "1.0.0",
		},
	})
	if err != nil {
		return fmt.Errorf("initialize call failed: %w", err)
	}

	// Validate the negotiated protocol version. A mismatch is not fatal (the
	// spec lets a server answer with a version it supports), but surface it so
	// an incompatible server is visible rather than silently discarded.
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(result, &initResult); err == nil &&
		initResult.ProtocolVersion != "" && initResult.ProtocolVersion != mcpProtocolVersion {
		logging.From(ctx).Info("MCP: server negotiated a protocolVersion other than the one the client pinned", "name", s.name, "negotiated", initResult.ProtocolVersion, "pinned", mcpProtocolVersion)
	}

	// MCP lifecycle: the client MUST send notifications/initialized after the
	// initialize result and before any other request. Lenient (FastMCP) servers
	// tolerate its absence, but a strict/third-party server is within spec to
	// reject tools/list or tools/call until it arrives.
	if err := s.transport.Notify(ctx, "notifications/initialized", map[string]interface{}{}); err != nil {
		return fmt.Errorf("notifications/initialized failed: %w", err)
	}

	// List available tools
	toolsResult, err := s.transport.Call(ctx, "tools/list", map[string]interface{}{})
	if err != nil {
		return fmt.Errorf("tools/list call failed: %w", err)
	}
	if len(toolsResult) > MaxToolsListBytes {
		return fmt.Errorf("tools/list response is %d bytes (max %d)", len(toolsResult), MaxToolsListBytes)
	}

	var toolsResponse struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(toolsResult, &toolsResponse); err != nil {
		return fmt.Errorf("failed to parse tools response: %w", err)
	}
	if len(toolsResponse.Tools) > MaxToolsPerServer {
		return fmt.Errorf("tools/list returned %d tools (max %d)", len(toolsResponse.Tools), MaxToolsPerServer)
	}

	s.toolsMu.Lock()
	s.tools = toolsResponse.Tools
	s.toolsMu.Unlock()
	return nil
}

// toolsSnapshot returns the server's current tool slice under the tools lock.
// Catalog readers must use this instead of touching s.tools directly — a
// mid-call stdio restart reassigns the slice concurrently (see toolsMu).
func (s *Server) toolsSnapshot() []Tool {
	s.toolsMu.RLock()
	defer s.toolsMu.RUnlock()
	return s.tools
}

// callTimeoutKey carries a per-call budget that starts when the call holds the
// server mutex (WithCallTimeout).
type callTimeoutKey struct{}

// WithCallTimeout attaches a per-call budget that Server.callTool applies only
// once it holds the server lock. A serial server's lock is held for a whole call, so a
// deadline set by the caller BEFORE the call also spends whatever time the call
// waits behind another call on the same server; this budget is what the
// transport call itself gets. A non-positive d attaches nothing.
func WithCallTimeout(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, callTimeoutKey{}, d)
}

// CallTimeout returns the per-call budget WithCallTimeout attached to ctx, if
// any. A context value does not cross a process boundary, so a transport that
// forwards the call elsewhere (the out-of-process MCP broker) reads it here,
// carries it on its own wire, and re-attaches it with WithCallTimeout on the
// side that reaches Server.callTool.
func CallTimeout(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(callTimeoutKey{}).(time.Duration)
	return d, ok && d > 0
}

// admit waits until this call may use the server: for a free slot when the
// server bounds its concurrent calls, then for the lock, shared or exclusive.
// It gives up when ctx ends, holding nothing. The caller ends its use of the
// slot (nil when there is no bound) with done, and releases the lock.
func (s *Server) admit(ctx context.Context) (*callSlot, error) {
	var slot *callSlot
	if s.slots != nil {
		select {
		case s.slots <- struct{}{}:
			slot = &callSlot{slots: s.slots}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.concurrent {
		if err := rlockWithContext(ctx, &s.mu); err != nil {
			slot.done()
			return nil, err
		}
		return slot, nil
	}
	if err := lockWithContext(ctx, &s.mu); err != nil {
		slot.done()
		return nil, err
	}
	return slot, nil
}

func (s *Server) callTool(ctx context.Context, name string, arguments map[string]interface{}) (*ToolResult, error) {
	// Hold the server lock for the entire call+restart sequence to prevent
	// concurrent callers from using a half-restarted transport: exclusively
	// on a server that takes one call at a time, shared on one that takes
	// several (Server.mu). Wait for it with ctx: a call queued behind a slow
	// one must be able to give up — and let go of its arguments, which can be
	// a multi-MiB base64 workspace-file window charged until this returns
	// (ADR-0088) — when it is cancelled.
	queued := time.Now()
	slot, err := s.admit(ctx)
	if err != nil {
		return nil, MarkNotSent(fmt.Errorf("MCP server %s: %s was not sent; the call was cancelled while it waited for the server's previous call: %w", s.name, name, err))
	}
	// Unless the call is abandoned: its request then keeps the slot.
	defer slot.done()
	ctx = withCallSlot(ctx, slot)
	unlock := s.mu.Unlock
	if s.concurrent {
		unlock = s.mu.RUnlock
	}
	// unlock changes when a concurrent server is restarted (restartDead).
	defer func() { unlock() }()
	NoteQueueWait(ctx, time.Since(queued))

	// The caller's deadline may have run out while this call waited for the
	// lock. Refuse before writing anything: a request sent on a dead context
	// can reach a stdio server in a write/cancel race (and marks the transport
	// broken), so a deal write could land with the caller already gone.
	if err := ctx.Err(); err != nil {
		return nil, MarkNotSent(fmt.Errorf("MCP server %s: %s was not sent; the call's deadline expired while it waited for the server's previous call: %w", s.name, name, err))
	}
	if d, ok := CallTimeout(ctx); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}

	// A reload (#218) or Client.Close (#1108) may have retired this server
	// (closed its transport, removed it from service) between a caller capturing
	// the *Server and reaching here. Refuse rather than call a closed transport —
	// for a stdio server that would otherwise trip the dead-transport restart
	// path and spawn an orphaned, unreachable subprocess. Both retirers set
	// `retired` under this same lock, held exclusively, so a call already in
	// flight when retirement lands completes first (and the retirer closes
	// whatever transport it leaves behind).
	if s.retired {
		return nil, MarkNotSent(fmt.Errorf("MCP server %s %w", s.name, errServerRetired))
	}

	// A nil arguments map marshals to "arguments": null, which strict MCP
	// servers reject with -32602 (arguments must be an object when present).
	// Empty args arrive as nil after a JSON round-trip that drops empty maps.
	if arguments == nil {
		arguments = map[string]interface{}{}
	}

	params := map[string]interface{}{
		jsonRPCFieldName: name,
		"arguments":      arguments,
	}
	// A caller listening for progress (WithProgress) opts in per the MCP
	// spec: the request carries _meta.progressToken, and the transport hands
	// that token's notifications/progress to the caller's sink.
	if pctx, meta, ok := withProgressToken(ctx); ok {
		ctx = pctx
		params["_meta"] = meta
	}
	// A caller that may stop the call (WithStop) says so, so the server knows
	// this client keeps reading for the response after it cancels.
	if StopSignal(ctx) != nil {
		ctx = WithRequestMeta(ctx, map[string]any{CooperativeCancelMetaKey: true})
	}
	// Fleet's own `_meta` entries for this call (WithRequestMeta), e.g. that
	// an approved call was narrowed. Only `fleet/` keys, so they never
	// replace the progress token.
	if extra := RequestMeta(ctx); len(extra) > 0 {
		meta, _ := params["_meta"].(map[string]any)
		if meta == nil {
			meta = make(map[string]any, len(extra))
		}
		for k, v := range extra {
			meta[k] = v
		}
		params["_meta"] = meta
	}
	transport := s.transport
	result, err := transport.Call(ctx, "tools/call", params)
	if err != nil {
		// Every failure below is marked with whether THIS request reached
		// the server (RequestNotSent), decided from the error of the call
		// itself — never from a phrase in the combined text, which can
		// belong to the restart's own initialize.
		//
		// If this is a stdio server and the error looks like a broken pipe / EOF,
		// try to restart the server process and retry the call once.
		if s.def.Command != "" && isTransportDeadError(err) {
			logging.From(ctx).Warn("MCP server appears dead; attempting restart", "name", s.name, "err", safe.LogSafe(err.Error()))
			held, restartErr := s.restartDead(ctx, transport)
			unlock = held
			if restartErr != nil {
				return nil, restartFailedError(err, restartErr)
			}
			// Only replay the call when the request provably never reached
			// the server (write failure, or a transport poisoned by an
			// earlier cancelled call). A read-side death (EOF after the
			// request was written) means the server may have already
			// executed the call — blindly re-sending a non-idempotent tool
			// like send_email or a deal-create would double-execute it.
			if !callNotSent(err) {
				return nil, markDelivery(fmt.Errorf(
					"MCP server %s died while executing %s and was restarted; the call's outcome is UNKNOWN — "+
						"verify whether the action took effect (e.g. query for the created object or sent email) "+
						"before re-issuing it: %w", s.name, name, err), false)
			}
			logging.From(ctx).Warn("MCP server restarted successfully, retrying tool call (request was never delivered)", "name", s.name)
			result, err = s.transport.Call(ctx, "tools/call", params)
			if err != nil {
				return nil, markDelivery(fmt.Errorf("tool call failed after server restart: %w", err), callNotSent(err))
			}
		} else {
			return nil, markDelivery(err, callNotSent(err))
		}
	}

	var toolResult ToolResult
	if err := json.Unmarshal(result, &toolResult); err != nil {
		return nil, fmt.Errorf("failed to parse tool result: %w", err)
	}

	return &toolResult, nil
}

// restartDead replaces the transport a call found dead, and returns how the
// caller now releases the server lock it held.
//
// A server that takes one call at a time is restarted under the exclusive
// lock the call already holds. On one that takes several, the call gives up
// its shared lock and waits for the exclusive one, so the siblings on the
// same dead process finish failing first; whichever of them gets here first
// restarts it, and the rest find a live transport. The lock is then
// downgraded, so the replayed calls overlap again.
func (s *Server) restartDead(ctx context.Context, dead Transport) (unlock func(), err error) {
	if !s.concurrent {
		return s.mu.Unlock, s.restartLocked(ctx)
	}
	s.mu.RUnlock()
	if err := lockWithContext(ctx, &s.mu); err != nil {
		return func() {}, err
	}
	if s.retired {
		return s.mu.Unlock, errServerRetired
	}
	if s.transport == dead {
		if err := s.restartLocked(ctx); err != nil {
			return s.mu.Unlock, err
		}
	}
	s.mu.downgrade()
	return s.mu.RUnlock, nil
}

// restartLocked closes the current transport and creates a new one.
// Caller must hold s.mu exclusively.
func (s *Server) restartLocked(ctx context.Context) error {
	if s.def.Command == "" {
		return fmt.Errorf("restart not supported for non-stdio servers")
	}

	// Close the old transport (ignore errors — it's already broken).
	_ = s.transport.Close()

	transport, err := newStdioServerTransport(s.def)
	if err != nil {
		return fmt.Errorf("failed to create new transport: %w", err)
	}
	s.transport = transport

	if err := s.initialize(ctx); err != nil {
		_ = transport.Close()
		return fmt.Errorf("failed to reinitialize server: %w", err)
	}

	logging.From(ctx).Info("MCP server restarted and reinitialized", "name", s.name, "tools", len(s.toolsSnapshot()))
	return nil
}

// errStdioTransportDead is the sentinel message for a transport poisoned by
// a cancelled call. isTransportDeadError matches on it so the restart path
// in Server.callTool kicks in. StdioTransport.Call marks the error it
// returns not sent: a transport poisoned before any write means the request
// for the NEXT call never reached the server (safe to replay after restart).
const errStdioTransportDead = "stdio transport marked dead after cancelled call"

// errStdioWriteFailed is the text of a request whose write failed before
// reaching the server. The text is for people; whether the request was sent
// is the error's mark (MarkNotSent), never this text, which a server's own
// error body could quote.
const errStdioWriteFailed = "stdio write failed (request not delivered)"

// errStdioWriteInterrupted is the text of a write the call's context
// interrupted: part or all of the request may have reached the server.
const errStdioWriteInterrupted = "stdio write interrupted by cancellation (the request may have reached the server)"

// errTransportDesynced marks a stdio transport whose previous call was
// cancelled mid-read: the subprocess may still write the old response,
// so the request/response stream can no longer be trusted. The next
// caller sees this error, which routes through the normal dead-transport
// restart path (fresh subprocess, clean stream).
//
// Its message is errStdioTransportDead, so the substring-matching
// isTransportDeadError recognizes it even when it has been wrapped and the
// sentinel identity is lost, while callers that still hold the unwrapped
// error can match it precisely with errors.Is.
var errTransportDesynced = errors.New(errStdioTransportDead)

// restartFailedError is a tool call whose transport died (err) and whose
// restart failed too (restartErr). Whether the tool request was delivered
// comes from err alone: restartErr is about the fresh process's initialize,
// whose own "request not delivered" says nothing about the tool request —
// which, after a read-side death, the old server may well have executed.
func restartFailedError(err, restartErr error) error {
	return markDelivery(fmt.Errorf("tool call failed and server restart also failed: original=%w, restart=%w", err, restartErr), callNotSent(err))
}

// callNotSent reports whether a transport's error for one request says
// that request never reached the server. Only the transport's own mark
// counts (MarkNotSent at the source — StdioTransport's failed write and
// poisoned-transport refusal, an HTTP request that never got a connection, a
// tool not found, a stop before send), never
// the error's text: an HTTP transport's error carries the server's response
// body, which can say anything, "request not delivered" included.
func callNotSent(err error) bool {
	return RequestNotSent(err)
}

// isTransportDeadError returns true if the error indicates the transport
// connection is broken (pipe, EOF, process exit, desync after cancel).
// Application-level JSON-RPC errors never count: a tool error whose
// message happens to contain "EOF" (e.g. a Python parse traceback) must
// not kill and restart a healthy subprocess.
//
// Detection is layered (#1108). Sentinel and stdlib identities come first:
// the exec pipe errors this path actually sees keep their wrap chain intact
// (*fs.PathError → syscall.Errno / os.ErrClosed, io.EOF from the reader), so
// errors.Is matches them exactly. A small set of precise string forms backs
// that up for errors whose chain was flattened (fmt.Errorf with %v, an error
// rebuilt from a message). The old bare "eof" substring match is gone — it
// classified ANY message containing those three letters (e.g. "whereof") as
// a dead transport and restarted a healthy subprocess; EOF now only matches
// as a standalone word, the exact way io.EOF renders.
func isTransportDeadError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return false
	}
	if errors.Is(err, errTransportDesynced) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, os.ErrProcessDone) {
		return true
	}
	errStr := err.Error()
	lower := strings.ToLower(errStr)
	return strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "process already finished") ||
		strings.Contains(lower, "file already closed") ||
		strings.Contains(lower, "transport marked dead") ||
		containsEOFToken(errStr)
}

// containsEOFToken reports whether s contains "EOF" as a standalone word —
// the exact rendering of io.EOF and its stdlib wrappers ("EOF",
// "unexpected EOF"), including when the wrap chain was flattened into a
// plain string. Deliberately case-sensitive and word-bounded so an
// application message that merely contains the letters ("EOFError: bad
// CSV", "whereof") can never be misread as a dead transport.
func containsEOFToken(s string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], "EOF")
		if j < 0 {
			return false
		}
		j += i
		leftOK := j == 0 || !isWordByte(s[j-1])
		rightOK := j+3 == len(s) || !isWordByte(s[j+3])
		if leftOK && rightOK {
			return true
		}
		i = j + 3
	}
}

// isWordByte reports whether c is an ASCII letter, digit, or underscore —
// the byte classes that would glue "EOF" into a larger identifier.
func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// StdioTransport implements Transport for stdio-based MCP servers
type StdioTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	reader *bufio.Reader
	// stderr logs the subprocess's stderr line by line through slog;
	// Close flushes its last partial line once the process is reaped.
	stderr *logging.StderrLogger
	mu     sync.Mutex
	nextID int

	// broken is set when a call is cancelled while a response may still
	// be in flight. Once true, the stream framing can't be trusted (the
	// stale response would be read as the answer to the next request),
	// so every subsequent Call fails fast with errTransportDesynced and
	// the server layer restarts the subprocess.
	broken bool
}

// NewStdioTransportInDir spawns an MCP server subprocess. When dir != "" the
// subprocess is launched with cmd.Dir = dir, so relative
// command args (e.g. a bundle's `mcp/foo.py`) resolve against the bundle root
// rather than the fleet process cwd (which under systemd is /opt/fleet, NOT the
// /opt/fleet/client bundle checkout — see internal/clientconfig).
func NewStdioTransportInDir(command string, args []string, env map[string]string, dir string) (*StdioTransport, error) {
	return newStdioTransport("", command, args, env, dir)
}

// newStdioTransport is NewStdioTransportInDir with the connector name its
// stderr lines are attributed to.
func newStdioTransport(name, command string, args []string, env map[string]string, dir string) (*StdioTransport, error) {
	cmd := exec.Command(command, args...) //nolint:noctx,gosec // MCP server command comes from trusted config and is intentionally long-running
	cmd.Dir = dir                         // empty => inherit the caller's cwd (exec.Command's default)

	// Set environment variables with extended PATH for uvx, npx, etc.
	homedir, err := os.UserHomeDir()
	if err != nil {
		// Fallback if UserHomeDir fails, though unlikely
		homedir = envreg.Get("HOME")
	}
	if homedir == "" {
		homedir = "/root" // Sensible default for container if all else fails
	}

	pathEnv := homedir + "/.local/bin:/workspace/go/bin:/usr/local/bin:/usr/bin:/bin"
	cmd.Env = append(cmd.Env, "PATH="+pathEnv)
	cmd.Env = append(cmd.Env, "HOME="+homedir)
	// Suppress Python warnings that pollute stdout
	cmd.Env = append(cmd.Env, "PYTHONWARNINGS=ignore")
	// Ensure Python subprocesses use UTF-8 encoding for STDIO transport.
	// Without these, Python defaults to ASCII in minimal environments,
	// causing UnicodeEncodeError when API responses contain non-ASCII
	// characters (e.g. \xa0 non-breaking spaces from some upstream APIs).
	cmd.Env = append(cmd.Env, "LANG=C.UTF-8")
	cmd.Env = append(cmd.Env, "LC_ALL=C.UTF-8")
	cmd.Env = append(cmd.Env, "PYTHONIOENCODING=utf-8")
	connectorEnv := make([]string, 0, len(env))
	for k, v := range env {
		connectorEnv = append(connectorEnv, k+"="+v)
	}
	cmd.Env = append(cmd.Env, connectorEnv...)
	// The connector's own secret-named variables (its API key, its token)
	// are what it is likeliest to echo on stderr; make sure the log redactor
	// knows them by value. Duplicates are free.
	logging.RegisterEnvLiterals(connectorEnv)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	// Log the subprocess's stderr so import errors / Python tracebacks land
	// in journalctl. Previously this was swallowed, which turned every
	// "missing dep" failure into an opaque "initialize call failed: EOF"
	// message that was nearly impossible to debug from prod. Each line is a
	// slog record attributed to the connector and scrubbed by the log
	// redactor: a connector that echoes its token or an auth header to
	// stderr must not have it copied verbatim into the log (in broker mode
	// this process's stderr is forwarded into the parent's FLEET_LOG_FILE).
	stderr := logging.NewStderrLogger(slog.String("connector", name))
	cmd.Stderr = stderr
	// stderr is a pipe drained by exec's copier goroutine, which Wait joins.
	// A grandchild (uvx, npx) that inherited the pipe and outlives the
	// server would hold it open and block Wait — and Close — forever;
	// WaitDelay bounds that.
	cmd.WaitDelay = stdioStderrWaitDelay

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	return &StdioTransport{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		reader: bufio.NewReader(stdout),
		stderr: stderr,
	}, nil
}

// newStdioServerTransport starts def's subprocess with the transport its
// MaxConcurrentCalls asks for.
func newStdioServerTransport(def ServerDef) (Transport, error) {
	proc, err := newStdioTransport(def.Name, def.Command, def.Args, def.Env, def.Dir)
	if err != nil {
		return nil, err
	}
	if EffectiveMaxConcurrentCalls(def.MaxConcurrentCalls) > 1 {
		return newMuxStdioTransport(proc), nil
	}
	return proc, nil
}

// stdioStderrWaitDelay is cmd.WaitDelay for a stdio server: how long Wait
// waits, after the process exits, for its stderr pipe to drain.
const stdioStderrWaitDelay = 2 * time.Second

// stdioResponseCaptureCap bounds how many bytes of a single stdout line from a
// stdio MCP server are held in host memory. In broker mode the subprocess runs
// host-side, so one response line — a connector returning a giant query result
// or a fetched page — was previously buffered whole before any downstream
// truncation applied, letting a single data-driven oversized response OOM the
// fleet process. Same 64 MiB ceiling as the sandbox bridge's response cap
// (bridgeResponseCaptureCap, itself pinned to BashOutputCaptureCap); bytes past
// it are drained and counted (see readCappedLine) rather than stored.
const stdioResponseCaptureCap = 64 * 1024 * 1024

// readCappedLine reads one newline-terminated line from r, keeping at most
// limit bytes and draining-but-counting the rest. Duplicated by hand from
// internal/sandbox's readCappedLine (bridge path) — this package imports no
// internal packages and the sandbox is the container runtime, so the 15 lines
// are copied rather than depended on; keep the two in sync. Draining to the
// delimiter keeps the stream framed for the next response even when a line
// overflows the cap. The returned data includes the newline when it fell
// within the cap; err mirrors bufio.Reader.ReadBytes (nil means the delimiter
// was found).
func readCappedLine(r *bufio.Reader, limit int) (data []byte, discarded int64, err error) {
	for {
		frag, ferr := r.ReadSlice('\n')
		keep := limit - len(data)
		if keep > len(frag) {
			keep = len(frag)
		}
		if keep > 0 {
			// ReadSlice's bytes are only valid until the next read — copy.
			data = append(data, frag[:keep]...)
		}
		discarded += int64(len(frag) - keep)
		if errors.Is(ferr, bufio.ErrBufferFull) {
			continue
		}
		return data, discarded, ferr
	}
}

func (t *StdioTransport) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	// The connector's stderr during this call is this call's: calls on one
	// transport are serialised by t.mu, so one attribution at a time is
	// exact. Cleared (after the logger's grace window) when the call ends.
	t.stderr.Attribute(ctx)
	defer t.stderr.ClearAttribution()

	if t.broken {
		// Refused before anything is written: this request never left.
		return nil, MarkNotSent(errTransportDesynced)
	}

	t.nextID++
	id := t.nextID

	request := map[string]interface{}{
		jsonRPCFieldJSONRPC: jsonRPCVersion,
		"id":                id,
		"method":            method,
		"params":            params,
	}

	requestLine, err := EncodeJSONLine(request)
	if err != nil {
		return nil, err
	}

	// A stoppable call stopped before it reaches the pipe is never sent
	// (docs/APPROVAL-STOP.md): checked here, at the send boundary.
	if stoppedBeforeSend(ctx) {
		return nil, ErrStoppedBeforeSend
	}

	// Write request. Failures carry a distinct marker: a write error means
	// the request never reached the server, so Server.callTool may safely
	// retry it after a restart — unlike a read-side failure, where the
	// server may have executed the call before dying.
	if err := t.writeLocked(ctx, requestLine); err != nil {
		return nil, err
	}

	type result struct {
		line      []byte
		discarded int64
		err       error
	}

	// Read lines until the response whose id matches this request.
	// Servers may interleave notifications (no id) or log junk between
	// responses; matching on id is what keeps one request from consuming
	// another's answer. One read goroutine is in flight at a time, and a
	// new one is only spawned after the previous delivered into its
	// buffered channel — so cancelling mid-read leaves at most one
	// orphaned reader, and the broken flag guarantees no future Call
	// races it on t.reader before the transport is restarted.
	// A caller that may stop the call (WithStop): when the signal fires, send
	// the spec's notifications/cancelled for this request, once, and keep
	// reading for its response (docs/APPROVAL-STOP.md).
	stop := StopSignal(ctx)
	for {
		resultChan := make(chan result, 1)
		go func() {
			line, discarded, err := readCappedLine(t.reader, stdioResponseCaptureCap)
			resultChan <- result{line, discarded, err}
		}()

		var line []byte
		var res result
		for got := false; !got; {
			select {
			case <-ctx.Done():
				// The subprocess may still write the response for this
				// request; the orphaned goroutine above may consume an
				// arbitrary later line. Poison the transport so the next
				// call restarts the subprocess instead of reading garbage.
				t.broken = true
				return nil, ctx.Err()
			case <-stop:
				stop = nil
				if err := t.writeLocked(ctx, append(cancelledNotification(id, StopReasonByUser), '\n')); err != nil {
					logging.From(ctx).Warn("MCP stdio: could not send the stop for request", "mcp_request_id", id, "err", err)
				}
			case res = <-resultChan:
				got = true
			}
		}
		if res.err != nil {
			return nil, res.err
		}
		if res.discarded > 0 {
			// The line overran the cap, so its JSON cannot be parsed —
			// fail this call loudly rather than hand anyone a truncated
			// response. The reader drained to the newline, so the stream
			// is still framed and the transport stays usable: no broken
			// flag, and the message must not match isTransportDeadError's
			// markers (the subprocess is healthy — a restart would fix
			// nothing). If the oversized line was an interleaved
			// notification rather than this call's response, the real
			// response is consumed by a later call's id match and
			// discarded there — defined either way.
			return nil, fmt.Errorf("MCP stdio: response line exceeded %d bytes (%d bytes discarded) and was dropped — narrow the query or page the tool's results", stdioResponseCaptureCap, res.discarded)
		}
		line = res.line

		var response stdioResponse
		if err := json.Unmarshal(line, &response); err != nil {
			// Not JSON-RPC (e.g. a stray library print on stdout) — skip
			// it and keep reading rather than misattributing it to this
			// call or aborting the whole request.
			continue
		}

		// Server-initiated notification/request (carries a method, no
		// matching result/error for us): skip it, after handing a progress
		// notification for this call to the caller's sink (WithProgress).
		if response.Method != "" && len(response.Result) == 0 && len(response.Error) == 0 {
			deliverProgress(ctx, response.Method, response.Params)
			continue
		}

		// Server-initiated notification (no id, no result/error): skip.
		if len(response.Result) == 0 && len(response.Error) == 0 {
			continue
		}

		// A response for a different request id — stale leftover or a
		// misbehaving server. Never hand it to this caller.
		if !response.ID.matchesInt(id) {
			logging.From(ctx).Info("MCP stdio: discarding response for another request id", "response_id", response.ID.String(), "want_id", id)
			continue
		}

		if len(response.Error) > 0 && string(response.Error) != nullString {
			rpcErr := &RPCError{}
			if err := rpcErr.UnmarshalJSON(response.Error); err != nil {
				return nil, fmt.Errorf("MCP error (unparseable): %s", string(response.Error))
			}
			return nil, rpcErr
		}

		return response.Result, nil
	}
}

// Notify writes a JSON-RPC notification (no id, no response read) to the
// subprocess. The write honors ctx like Call's does: even a small
// notification blocks forever against a full pipe whose child stopped
// reading stdin.
func (t *StdioTransport) Notify(ctx context.Context, method string, params interface{}) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.broken {
		return errTransportDesynced
	}
	msg := map[string]interface{}{
		jsonRPCFieldJSONRPC: jsonRPCVersion,
		"method":            method,
		"params":            params,
	}
	line, err := EncodeJSONLine(msg)
	if err != nil {
		return err
	}
	return t.writeLocked(ctx, line)
}

// EncodeJSONLine encodes v as one newline-terminated JSON value, the stdio
// framing. It produces the same bytes as json.Marshal plus '\n', but without
// the extra whole-request copy that appending the newline to Marshal's
// exactly-sized result made. A tools/call can carry a multi-MiB base64
// argument (MCP workspace-file references, ADR-0088), and that copy was
// charged to the workspace-file budget.
func EncodeJSONLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeLocked writes b to the subprocess's stdin, honoring ctx. The write
// runs in a goroutine with a select on ctx.Done() — the same pattern as the
// read side — because a write to a full pipe (64 KiB kernel buffer) against
// a child that stopped reading stdin blocks forever, and model-authored
// tools/call arguments easily exceed 64 KiB. Without this, one wedged
// connector cascaded (#1108): Server.callTool holds Server.mu for the whole
// call, so every future call to that server hung; drainAndClose blocked on
// that mutex; and Reload blocked in its drain while holding reloadMu —
// permanently disabling hot-reload, un-cancellable from the parent.
//
// On timeout/cancel the transport is poisoned (broken): part of the request
// may already sit in the pipe, so the stream framing can't be trusted, and
// the orphaned writer may still complete later. The next Call fails fast
// with errTransportDesynced and the server layer restarts the subprocess —
// whose teardown closes stdin, which also unblocks the orphaned writer.
// A write that failed before the context ended is marked not sent
// (MarkNotSent): the child never received the full request line, so a
// post-restart replay is double-execution-safe. A write the context
// interrupted is not: see the cancellation branch. Caller must hold t.mu.
func (t *StdioTransport) writeLocked(ctx context.Context, b []byte) error {
	writeDone := make(chan error, 1)
	go func() {
		_, err := t.stdin.Write(b)
		writeDone <- err
	}()
	select {
	case <-ctx.Done():
		// Both select cases can be ready when cancellation races a
		// fast write; Go picks one at random. A completed write must
		// not be reported as not sent — the child has the full line
		// and may execute the call, and "not sent" invites re-issuing
		// a non-idempotent tool. Drain writeDone non-blockingly: a
		// finished write keeps its honest outcome (success falls
		// through to the read side's ctx handling).
		select {
		case err := <-writeDone:
			if err != nil {
				return MarkNotSent(fmt.Errorf("%s: %w", errStdioWriteFailed, err))
			}
			return nil
		default:
		}
		t.broken = true
		// The write goroutine still holds b — the whole request line, which
		// can carry a multi-MiB argument — while it is blocked on a wedged
		// server. The transport is unusable now anyway (broken forces a
		// restart), so close stdin: the write fails, the goroutine exits and
		// b is freed instead of living as long as the wedged server.
		_ = t.stdin.Close()
		// Not "not sent": the write was still in progress, so part of
		// the line — possibly all of it but the trailing newline, which
		// a line reader hands over at EOF once stdin closes — may have
		// reached the child. Whether it ran is unknown.
		return markDelivery(fmt.Errorf("%s: %w", errStdioWriteInterrupted, ctx.Err()), false)
	case err := <-writeDone:
		if err != nil {
			return MarkNotSent(fmt.Errorf("%s: %w", errStdioWriteFailed, err))
		}
		return nil
	}
}

// stdioResponse is the JSON-RPC envelope read off a stdio MCP server's
// stdout. Method is populated on server-initiated notifications/requests so
// Call can skip them while waiting for its own response.
type stdioResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      JSONRPCID       `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// stdioCloseGrace is how long Close waits for a server to exit on stdin
// EOF before killing it. Close is called with the per-server mutex held
// (restart path) and from shutdown, so it must be bounded: a child hung
// mid-tool-call would otherwise wedge every future call on that server
// and stall process shutdown into systemd's SIGKILL.
var stdioCloseGrace = 3 * time.Second

func (t *StdioTransport) Close() error {
	if t.stdin != nil {
		_ = t.stdin.Close()
	}
	if t.cmd.Process == nil {
		return nil
	}

	// Give the child a grace period to exit on stdin EOF (the polite MCP
	// shutdown), then kill. Wait must be running before the kill so the
	// process is always reaped.
	done := make(chan error, 1)
	go func() { done <- t.cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(stdioCloseGrace):
		_ = t.cmd.Process.Kill()
		err = <-done
	}
	// Wait has joined the stderr copier: nothing more can arrive, so the
	// last unterminated line (a crash mid-traceback) is logged now.
	if t.stderr != nil {
		_ = t.stderr.Close()
	}
	return err
}

// HTTPTransport implements Transport for HTTP-based MCP servers
type HTTPTransport struct {
	// statusMismatchLogged makes the "non-2xx status with a JSON-RPC result"
	// warning fire once per transport (guarded by mu), not once per call.
	statusMismatchLogged bool
	url                  string
	headers              map[string]string
	client               *http.Client
	nextID               int
	mu                   sync.Mutex
	sessionID            string // MCP session ID captured from initialize response
}

// defaultMCPHTTPTimeout is DefaultMCPHTTPTimeout as a var so tests can shrink
// the deadline-free fallback without waiting minutes.
var defaultMCPHTTPTimeout = DefaultMCPHTTPTimeout

func NewHTTPTransportWithHeaders(url string, headers map[string]string) *HTTPTransport {
	return &HTTPTransport{
		url:     url,
		headers: headers,
		client: &http.Client{
			// Per-request deadlines ride httpReq's context (either the caller's
			// deadline from WithCallTimeout / approved-card budget, or the
			// DefaultMCPHTTPTimeout fallback applied in Call and Notify) so a
			// fixed Client.Timeout never truncates a longer caller budget.
			// headers may carry a resolved bearer/API key; never forward it to
			// a host a 30x names (stdlib only strips Authorization/Cookie).
			CheckRedirect: stripHeadersOnCrossOriginRedirect,
		},
	}
}

func (t *HTTPTransport) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultMCPHTTPTimeout)
		defer cancel()
	}
	t.mu.Lock()
	t.nextID++
	id := t.nextID
	sessionID := t.sessionID // Capture under lock
	t.mu.Unlock()

	request := map[string]interface{}{
		jsonRPCFieldJSONRPC: jsonRPCVersion,
		"id":                id,
		"method":            method,
		"params":            params,
	}

	requestBytes, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(requestBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	// MCP servers (especially Adverity) require Accept header with both JSON and SSE
	httpReq.Header.Set("Accept", "application/json, text/event-stream")

	// Include MCP session ID if we have one (required after initialize)
	if sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}

	// Apply custom headers (e.g., for authentication)
	// Custom headers can override defaults if needed
	for key, value := range t.headers {
		httpReq.Header.Set(key, value)
	}

	// A caller that may stop the call (WithStop): the cancellation is its own
	// POST on the session, sent while this call is still waiting for its
	// response, however the server answers (an SSE stream, or one JSON body
	// that arrives only when the work is done). It is sent only once the
	// whole tools/call request has been written, so it cannot overtake the
	// call it cancels.
	if stop := StopSignal(ctx); stop != nil {
		wrote := make(chan struct{})
		var wroteOnce sync.Once
		httpReq = httpReq.WithContext(httptrace.WithClientTrace(httpReq.Context(), &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					wroteOnce.Do(func() { close(wrote) })
				}
			},
		}))
		done := make(chan struct{})
		defer close(done)
		go t.notifyStopHTTP(ctx, stop, wrote, done, id)
	}

	// A stoppable call stopped before it is sent is never sent
	// (docs/APPROVAL-STOP.md): checked here, at the send boundary.
	if stoppedBeforeSend(ctx) {
		return nil, ErrStoppedBeforeSend
	}
	resp, err := netguard.Do(t.client, httpReq)
	if err != nil {
		return nil, markUnsent(err)
	}
	defer resp.Body.Close()

	// Capture MCP session ID from response (try multiple header name variants)
	t.captureSessionID(resp.Header)

	// A non-2xx status is the server's verdict on the request itself — a
	// refused credential, a missing route, an outage — and must be reported
	// as such, not fed to the JSON-RPC decoder as if it were a result.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return t.httpStatusResponse(ctx, resp, id)
	}

	// Handle SSE (Server-Sent Events) responses
	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(contentType, "text/event-stream") {
		return t.parseSSEResponse(ctx, resp.Body, id)
	}

	// Handle standard JSON responses
	return t.parseJSONResponse(resp.Body, id)
}

// Notify POSTs a JSON-RPC notification (no id) and discards the (typically
// empty / 202 Accepted) response. Used for notifications/initialized.
func (t *HTTPTransport) Notify(ctx context.Context, method string, params interface{}) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultMCPHTTPTimeout)
		defer cancel()
	}
	t.mu.Lock()
	sessionID := t.sessionID
	t.mu.Unlock()

	msg := map[string]interface{}{
		jsonRPCFieldJSONRPC: jsonRPCVersion,
		"method":            method,
		"params":            params,
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	for key, value := range t.headers {
		httpReq.Header.Set(key, value)
	}
	resp, err := t.client.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	t.captureSessionID(resp.Header)
	// A notification has no response body; drain (bounded — the bytes are
	// discarded, but time inside the client timeout shouldn't be burned on a
	// server streaming garbage past the response cap). The head is kept so a
	// refusal can quote its reason.
	head := &headCapture{max: httpStatusBodyCap}
	_, _ = io.Copy(io.Discard, io.TeeReader(io.LimitReader(resp.Body, int64(httpResponseCaptureCap)), head))
	if resp.StatusCode >= 400 {
		// Typed like a refused request, so a 503 here is transient to
		// IsTransientConnectError (and retried) and a 401 is Unauthorized. A
		// plain error hid both: one vendor 503 on notifications/initialized
		// failed a registration that a retry would have completed (#1683).
		return fmt.Errorf("notification %s: %w", method, &HTTPStatusError{StatusCode: resp.StatusCode, Body: quoteStatusBody(head.buf)})
	}
	return nil
}

// captureSessionID extracts MCP session ID from response headers
// Tries multiple header name variants as servers may use different casing
func (t *HTTPTransport) captureSessionID(headers http.Header) {
	// Try common session ID header names
	sessionHeaders := []string{
		"Mcp-Session-Id",
		"MCP-Session-Id",
		"mcp-session-id",
		"X-Mcp-Session-Id",
	}

	for _, headerName := range sessionHeaders {
		if value := headers.Get(headerName); value != "" {
			t.mu.Lock()
			t.sessionID = value
			t.mu.Unlock()
			return
		}
	}

	// Also try case-insensitive search
	for key, values := range headers {
		if strings.EqualFold(key, "mcp-session-id") && len(values) > 0 {
			t.mu.Lock()
			t.sessionID = values[0]
			t.mu.Unlock()
			return
		}
	}
}

// httpResponseCaptureCap bounds how many bytes of an HTTP or SSE MCP
// response body are held in host memory — the same 64 MiB ceiling as the
// stdio path's stdioResponseCaptureCap (#1108). The 2-minute client timeout
// bounds duration, not bytes: without this cap a hostile or buggy server —
// including a user-supplied remote one (#443), which remotemcp.probeServer
// and the per-run overlay both route through this transport — could stream
// gigabytes into the credential-owning process within the timeout and OOM
// it. A var (not const) only so tests can exercise the bound without
// allocating 64 MiB; production code never reassigns it.
var httpResponseCaptureCap = stdioResponseCaptureCap

// parseJSONResponse parses a standard JSON-RPC response, reading at most
// httpResponseCaptureCap bytes; past the cap the call fails with a clean
// per-call error instead of buffering the body unbounded. wantID is the
// JSON-RPC id of the request this response answers: a mismatch is rejected
// (the stdio path matches ids the same way) rather than misattributed.
func (t *HTTPTransport) parseJSONResponse(body io.Reader, wantID int) (json.RawMessage, error) {
	env, err := decodeJSONRPCEnvelope(body)
	if err != nil {
		return nil, err
	}
	return interpretJSONRPC(env, wantID)
}

// jsonrpcEnvelope is the wire shape of one JSON-RPC response.
type jsonrpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      JSONRPCID       `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// decodeJSONRPCEnvelope streams one JSON-RPC response out of body, reading at
// most httpResponseCaptureCap bytes; past the cap it fails with a clean
// per-call error instead of buffering the body unbounded.
func decodeJSONRPCEnvelope(body io.Reader) (*jsonrpcEnvelope, error) {
	var response jsonrpcEnvelope
	// N is cap+1 so "hit the cap" is distinguishable from "read exactly cap
	// bytes of valid JSON": a decode failure with the limiter exhausted means
	// the body overran the ceiling, not that its JSON was malformed.
	limited := &io.LimitedReader{R: body, N: int64(httpResponseCaptureCap) + 1}
	if err := json.NewDecoder(limited).Decode(&response); err != nil {
		if limited.N <= 0 {
			return nil, fmt.Errorf("MCP http: response exceeded %d bytes and was dropped — narrow the query or page the tool's results", httpResponseCaptureCap)
		}
		return nil, err
	}
	return &response, nil
}

// interpretJSONRPC turns a decoded envelope into the call's result or error:
// a response that does not answer wantID is never attributed as its result,
// and an error member becomes an *RPCError callers can inspect.
func interpretJSONRPC(response *jsonrpcEnvelope, wantID int) (json.RawMessage, error) {
	if !response.ID.matchesInt(wantID) {
		// A server that cannot attribute a request answers with id:null
		// (or a wrong id), and its error member is the only diagnostic
		// it offers. The call still fails — a response that doesn't
		// match the request id must never be attributed as its result —
		// but surface that error text so the operator debugs the
		// server's real complaint, not a phantom id mismatch.
		if len(response.Error) > 0 && string(response.Error) != nullString {
			return nil, newUnattributedResponseError(response.ID.String(), wantID, response.Error)
		}
		return nil, fmt.Errorf("MCP http: response id %s does not match request id %d", response.ID.String(), wantID)
	}

	if len(response.Error) > 0 && string(response.Error) != nullString {
		rpcErr := &RPCError{}
		if err := rpcErr.UnmarshalJSON(response.Error); err != nil {
			return nil, fmt.Errorf("MCP error (unparseable): %s", string(response.Error))
		}
		return nil, rpcErr
	}

	return response.Result, nil
}

// parseSSEResponse parses a Server-Sent Events (SSE) stream and extracts the
// JSON-RPC response whose id matches wantID. SSE format: lines like
// "event: message" and "data: {json...}"; data: lines are accumulated until
// a complete JSON-RPC response is found. The whole stream is read through a
// limiter at httpResponseCaptureCap (#1108) — which also bounds dataBuffer's
// total growth, since it only accumulates bytes read from the stream — so an
// endless or oversized stream fails this call cleanly instead of growing
// host memory; a single SSE line is additionally capped at 10MB by the
// scanner. Responses carrying a different id (an interleaved stale event)
// are skipped, mirroring the stdio path's id matching.
func (t *HTTPTransport) parseSSEResponse(ctx context.Context, body io.Reader, wantID int) (json.RawMessage, error) {
	limited := &io.LimitedReader{R: body, N: int64(httpResponseCaptureCap) + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024) // allow up to 10MB per SSE line
	var dataBuffer strings.Builder
	var foundData bool

	for scanner.Scan() {
		line := scanner.Text()

		// Skip event: lines and empty lines that don't end an event
		if strings.HasPrefix(line, "event:") {
			continue
		}

		// Handle data: lines
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimPrefix(line, "data:")
			data = strings.TrimSpace(data)
			if data != "" {
				dataBuffer.WriteString(data)
				foundData = true
			}
			continue
		}

		// Empty line signals end of event - try to parse accumulated data
		if line == "" && foundData {
			jsonData := dataBuffer.String()
			if jsonData != "" {
				result, err := t.tryParseJSONRPCFromSSE(ctx, jsonData, wantID)
				if err == nil {
					return result, nil
				}
				// Check if this is an RPC error (valid response with error field)
				// vs a parse failure. RPC errors should be returned immediately.
				var rpcErr *RPCError
				if errors.As(err, &rpcErr) {
					return nil, rpcErr
				}
				// If parsing failed (not a JSON-RPC response, or a response to a
				// different request id), continue reading more events — after
				// handing a progress notification for this call to the
				// caller's sink (WithProgress).
				deliverProgressJSON(ctx, []byte(jsonData))
			}
			// Reset for next event
			dataBuffer.Reset()
			foundData = false
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("SSE read error: %w", err)
	}

	// The limiter ran dry before a matching response completed: the stream
	// overran the cap. Fail loudly rather than hand back a truncated tail
	// (the scanner sees the cut as a plain EOF, so without this check the
	// error would be a misleading "no valid JSON-RPC response").
	if limited.N <= 0 {
		return nil, fmt.Errorf("MCP http: SSE response exceeded %d bytes without a complete JSON-RPC response and was dropped — narrow the query or page the tool's results", httpResponseCaptureCap)
	}

	// Try parsing any remaining data
	if foundData && dataBuffer.Len() > 0 {
		return t.tryParseJSONRPCFromSSE(ctx, dataBuffer.String(), wantID)
	}

	return nil, fmt.Errorf("no valid JSON-RPC response found in SSE stream")
}

// tryParseJSONRPCFromSSE attempts to parse a JSON-RPC response to request
// wantID from SSE data. A well-formed response (result or error) whose id
// differs from wantID returns a plain error so the SSE loop skips it and
// keeps reading — the same treatment stdio gives a stale response line —
// rather than attributing another request's result (or error) to this call.
func (t *HTTPTransport) tryParseJSONRPCFromSSE(ctx context.Context, jsonData string, wantID int) (json.RawMessage, error) {
	var response struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      JSONRPCID       `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}

	if err := json.Unmarshal([]byte(jsonData), &response); err != nil {
		return nil, err
	}

	// Verify this is a JSON-RPC response (has result or error)
	if len(response.Result) == 0 && len(response.Error) == 0 {
		return nil, fmt.Errorf("not a JSON-RPC response")
	}

	// Never hand this caller a response for a different request — checked
	// before the error branch so a stale error isn't returned as this call's.
	if !response.ID.matchesInt(wantID) {
		logging.From(ctx).Info("MCP http: discarding SSE response for another request id", "response_id", response.ID.String(), "want_id", wantID)
		return nil, fmt.Errorf("JSON-RPC response id %s does not match request id %d", response.ID.String(), wantID)
	}

	if len(response.Error) > 0 && string(response.Error) != nullString {
		rpcErr := &RPCError{}
		if err := rpcErr.UnmarshalJSON(response.Error); err != nil {
			return nil, fmt.Errorf("MCP error (unparseable): %s", string(response.Error))
		}
		return nil, rpcErr
	}

	return response.Result, nil
}

func (t *HTTPTransport) Close() error {
	return nil
}
