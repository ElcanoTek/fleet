// Package mcpbroker carries an MCP tool call across a process boundary.
//
// It is the transport behind the agentcore.MCPBroker seam (issue #167): the
// credentialed MCP client and the connector secrets live in one process (the
// broker), and the agent-loop process holds only a Client that forwards each
// CallMCP over a connection. The symmetry mirrors the in-process path exactly —
//
//	mcpTool -> mcpbroker.Client (agentcore.MCPBroker)
//	            -> [conn] -> mcpbroker.Server -> agentcore.MCPBroker (localMCPBroker)
//	            -> *mcp.Client -> the MCP subprocess
//
// so moving the credential boundary out-of-process does NOT fork a second
// MCP-call path: both ends speak the same agentcore.MCPBroker interface; only a
// connection is interposed.
//
// The package is transport-agnostic — Server.Serve and NewClient take any
// io.ReadWriteCloser. Tests connect the two ends with an in-memory net.Pipe
// (no real process); a later step runs the Server in a child process reached over
// a unix-domain socket. The wire format is line-free JSON values (each frame is a
// self-delimiting JSON object) read with a streaming json.Decoder.
package mcpbroker

import "github.com/ElcanoTek/fleet/internal/mcp"

// method names the operation a request carries. The envelope is method-based so
// further operations the broker will own (tool/account discovery, per-run
// authorization scoping, credential reload) slot in as new methods WITHOUT a wire
// break — older/newer peers simply reject an unknown method.
type method string

const (
	// methodCall runs an MCP server.tool and returns the rendered result. It is
	// the credential-bearing operation — the whole reason the broker exists.
	methodCall method = "call"
	// methodPing is a liveness probe used to confirm the broker is up and serving
	// before the first real call (and as a cheap health check).
	methodPing method = "ping"
	// methodCancel asks the server to cancel an in-flight request. Its ID field is
	// the ID of the request to cancel (not a new request); it is fire-and-forget
	// (no response is sent for a cancel).
	methodCancel method = "cancel"
	// methodStop asks the server to STOP an in-flight methodCall cooperatively
	// (mcp.WithStop, docs/APPROVAL-STOP.md): its ID is the call's, it is
	// fire-and-forget, and unlike methodCancel it does not cancel the call's
	// context. The child closes the call's stop signal, so the MCP transport
	// sends notifications/cancelled to the server and keeps waiting for the
	// call's normal answer, which still arrives as the call's final frame.
	methodStop method = "stop"
	// methodListTools returns the discovered MCP tool catalog (server, tool,
	// description, schema). Once the broker owns the credentialed client, the
	// main process can no longer call GetAllTools locally, so it reads the catalog
	// here. Carries no credentials.
	methodListTools method = "list_tools"
	// methodListAccounts returns the provisioned account names for a server (its
	// Server + BaseVars name the seat). Account names are not secret; the broker
	// resolves them against ITS environment (where the secrets live), so the main
	// process need not hold them.
	methodListAccounts method = "list_accounts"
	// methodOpenScope asks the credential-owning process to construct an isolated
	// per-run MCP client from public account selections/task identity or one
	// user's remote-server selector. The response carries an opaque scope ID plus
	// that scope's public tools and skipped remote-server names.
	methodOpenScope method = "scope_open"
	// methodCloseScope releases one isolated per-run MCP client. Scope calls use
	// methodCall with request.Scope set, preserving one call envelope and one
	// agentcore.MCPBroker seam.
	methodCloseScope method = "scope_close"
	// methodReload asks the credential-owning process to re-read its bundle and
	// environment-backed connector configuration. No resolved server definition
	// crosses the wire; the response contains only public names and tool metadata.
	methodReload method = "reload"
	// methodReleaseConversation says a conversation was deleted
	// (request.Conversation), so the processes leased to it end now instead of
	// at their idle timeout (ADR-0131).
	methodReleaseConversation method = "conversation_release"
)

// ToolDescriptor is one entry of the broker's tool catalog — the public shape of
// an MCP tool (no credentials). It mirrors what GetAllTools yields in-process.
type ToolDescriptor struct {
	Server string `json:"server"`
	// CatalogServer is the bundle catalog entry Server was bound from
	// (mcp.ServerTool.CatalogServer); empty means Server.
	CatalogServer string         `json:"catalogServer,omitempty"`
	Tool          string         `json:"tool"`
	Description   string         `json:"description,omitempty"`
	InputSchema   map[string]any `json:"inputSchema,omitempty"`
	Critical      bool           `json:"critical,omitempty"`
}

// ScopeChoice selects one named account for a server. Both fields are public
// configuration identifiers; credential values are resolved only by the broker.
type ScopeChoice struct {
	Server  string `json:"server"`
	Account string `json:"account"`
}

// ScopeSpec is the non-secret input needed to build a per-run MCP client in the
// credential-owning process. Workspace is a path, not workspace contents.
type ScopeSpec struct {
	Selection []ScopeChoice `json:"selection,omitempty"`
	TaskID    string        `json:"taskId,omitempty"`
	Workspace string        `json:"workspace,omitempty"`
	// ConversationID names the conversation whose turn this scope serves. The
	// child may then lease the scope warm stdio processes that an earlier turn
	// of the SAME conversation (and user, workspace, credentials and bundle)
	// used (ADR-0131). It selects a process, never a permission: the scope is
	// authorized from scratch either way. Refused on a task or remote scope.
	ConversationID string `json:"conversationId,omitempty"`
	// Remote selects a per-user hosted-MCP overlay instead of bundle servers.
	// It carries identity and public server names only; connection records,
	// endpoint URLs, and credential values remain broker-side.
	Remote *RemoteScopeSpec `json:"remote,omitempty"`
	// User is the signed-in user of an INTERACTIVE chat turn (ADR-0087): the
	// value the child substitutes for ${FLEET_USER_EMAIL}
	// in this scope's bundle server env. It is data, not authorization — it
	// selects no server, seat or tool — and it is PII, so neither side logs
	// it. nil for every other scope; a scheduled scope (TaskID set) or a
	// remote scope carrying it is refused before backend dispatch, so a task
	// run can never be handed a person's identity.
	User *ScopeUser `json:"user,omitempty"`
	// Policy is the parent's effective, already-decided authorization snapshot
	// for this scope. It can only NARROW: the credential owner intersects it
	// with the gates it re-derives from its own bundle, so a parent-side bug
	// can restrict a scope but never widen one. nil = no parent narrowing.
	Policy *ScopePolicy `json:"policy,omitempty"`
	// ConnectRetryBudgetMs carries what is left of the run's connect-retry
	// allowance (mcp.WithConnectRetry) across the process boundary: the
	// scope's servers retry a fast, transient registration failure within it
	// before they are skipped, and the response's ConnectRetrySpentMs reports
	// what they used. Client.OpenScope fills it from the ctx; 0 (an
	// interactive turn, or a spent allowance) means no retry, so a chat turn
	// never waits on a server that is down.
	ConnectRetryBudgetMs int64 `json:"connectRetryBudgetMs,omitempty"`
}

// ScopePolicy carries the parent's effective gates across the credential
// boundary so the credential owner can enforce them itself (issue #167). It is
// deliberately a snapshot of already-decided SETS, never ambient configuration
// the child would have to re-interpret.
//
// Both fields are public configuration identifiers. Nothing here is a
// credential value, and nothing here is authoritative on its own — the child
// applies its own bundle tool allowlist first and treats these as further
// narrowing.
type ScopePolicy struct {
	// Tools maps a BUNDLE server name to the tool names the parent's gates
	// leave callable on it. Same convention as the in-process Gate-2 allowlist:
	// a missing key, or an empty list, means "the parent adds no narrowing for
	// this server" — it never means "allow everything", because the child's own
	// bundle allowlist still applies underneath.
	Tools map[string][]string `json:"tools,omitempty"`
	// RestrictCredentials switches on Gate-3 ({server, account} pair)
	// enforcement in the child. It is explicit because nil and empty
	// Credentials differ: false means "the run inherits global" (the historical
	// nil allowlist), while true with an empty list denies every call.
	RestrictCredentials bool `json:"restrictCredentials,omitempty"`
	// A2ADepth is the run's inbound A2A delegation depth (#1368), 0 for
	// human-initiated work. The child stamps it on the scope's a2a peer tools
	// as their default depth (the call context cannot cross the stdio
	// boundary) so a delegated task cannot re-delegate past the ceiling. A
	// public integer, never a credential.
	A2ADepth int `json:"a2aDepth,omitempty"`
	// Credentials lists the permitted {server, account} pairs when
	// RestrictCredentials is set.
	Credentials []ScopeChoice `json:"credentials,omitempty"`
}

// ScopeUser is the interactive turn's signed-in user as it crosses to the
// credential owner: the authenticated email only (there is no name — see
// ADR-0087). The parent fills it from the authenticated request; the child
// re-validates it (agentcore.MCPUserIdentity.Sanitized) and treats a value
// that fails as absent.
type ScopeUser struct {
	Email string `json:"email,omitempty"`
}

// RemoteScopeSpec selects one user's hosted MCP connections. FilterEnabled is
// explicit because nil and empty Enabled have different semantics: false means
// all connected servers (scheduled runs), while true with an empty slice means
// none (an interactive conversation with every remote server toggled off).
//
// Accounts pins the seat a connection name mounts (#988): public label per
// name, never a credential. A name without an entry mounts its default seat.
// Exact makes the labels literal ("" = the unlabeled seat) so approval
// re-execution reopens the very seat a card recorded.
//
// HostEgress and HostEgressAllowlist carry the run's network posture
// (tools.HostEgress.Posture: "open", "allowlisted" with its allowlist, or
// "sealed"), which the child's saved browser connectors follow (ADR-0127).
// Anything else, an absent value included, is sealed in the child. The child
// holds no network mode of its own, so it applies the posture as sent, as
// the parent's own playwright_browser does.
type RemoteScopeSpec struct {
	UserEmail           string            `json:"userEmail"`
	FilterEnabled       bool              `json:"filterEnabled,omitempty"`
	Enabled             []string          `json:"enabled,omitempty"`
	Shadowed            []string          `json:"shadowed,omitempty"`
	Accounts            map[string]string `json:"accounts,omitempty"`
	Exact               bool              `json:"exact,omitempty"`
	HostEgress          string            `json:"hostEgress,omitempty"`
	HostEgressAllowlist []string          `json:"hostEgressAllowlist,omitempty"`
}

// ReloadSummary is the public, transport-neutral shape of an MCP catalog
// reload. Server names are configuration identifiers, not credential values.
type ReloadSummary struct {
	Added     []string `json:"added"`
	Removed   []string `json:"removed"`
	Restarted []string `json:"restarted"`
	Unchanged []string `json:"unchanged"`
}

// ReloadResult reports the registry diff and the refreshed public tool catalog.
// Returning both in one response gives the parent one coherent post-reload
// snapshot without exposing the credential-bearing server definitions.
type ReloadResult struct {
	Summary ReloadSummary    `json:"summary"`
	Tools   []ToolDescriptor `json:"tools"`
	// Accounts contains public provisioned seat names keyed by server. The child
	// derives them from its freshly loaded bundle and credential environment.
	Accounts map[string][]string `json:"accounts,omitempty"`
	// Servers is the freshly enabled public bundle catalog. It lets a scrubbed
	// parent refresh gating without re-reading credential-bearing definitions.
	Servers []ServerDescriptor `json:"servers,omitempty"`
	// Connectors is the Tools picker's view of every manifest connector,
	// enabled or not, from the child's fresh bundle read: the child's
	// environment decides "configured", which a scrubbed parent cannot.
	// Names, copy, category and tool allowlist only; never env or values.
	// No omitempty: a bundle with no connectors sends [] (replace the
	// snapshot with nothing), which must stay distinct from an older child
	// that sends no field at all (keep the snapshot).
	Connectors []ConnectorDescriptor `json:"connectors"`
}

// ConnectorDescriptor is one manifest connector's public picker metadata.
type ConnectorDescriptor struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"displayName,omitempty"`
	Description string   `json:"description,omitempty"`
	Category    string   `json:"category,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Configured  bool     `json:"configured,omitempty"`
	Tools       []string `json:"tools,omitempty"`
}

// ServerDescriptor is the non-secret subset of one enabled bundle MCP server
// needed by parent-side gating, roster, and picker metadata.
type ServerDescriptor struct {
	Name             string   `json:"name"`
	ToolAllowlist    []string `json:"toolAllowlist,omitempty"`
	AccountVars      []string `json:"accountVars,omitempty"`
	Optional         bool     `json:"optional,omitempty"`
	DisplayName      string   `json:"displayName,omitempty"`
	Description      string   `json:"description,omitempty"`
	Beta             bool     `json:"beta,omitempty"`
	EnabledByDefault bool     `json:"enabledByDefault,omitempty"`
	DataSources      []string `json:"dataSources,omitempty"`
	UsesWorkspace    bool     `json:"usesWorkspace,omitempty"`
}

// request is a client -> server frame. The server only ever decodes requests; the
// client only ever decodes responses, so the two directions are separate types
// (a streaming json.Decoder reads into one known shape per direction).
type request struct {
	// ID correlates a response to its request, unique per client connection. For a
	// methodCancel frame it is the ID of the in-flight request to cancel.
	ID uint64 `json:"id"`
	// Method selects the operation (methodCall / methodPing / methodCancel).
	Method method `json:"method"`
	// Server / Tool / Args carry the methodCall payload. Credentials are NEVER on
	// the wire — they live only in the broker process and are applied there.
	// Server doubles as the target for methodListAccounts.
	Server string         `json:"server,omitempty"`
	Tool   string         `json:"tool,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	// CallTimeoutMs is the methodCall's per-call budget in milliseconds
	// (mcp.WithCallTimeout), 0 = none. A context value does not cross this
	// pipe, so the parent sends the budget here and the child re-attaches it
	// to the call's context; mcp.Server.callTool then starts it once the call
	// holds its place on the server. Without it a scaled deal_ids batch budget would
	// be dropped at the boundary and every call would run on the parent's
	// outer backstop deadline instead.
	CallTimeoutMs int64 `json:"callTimeoutMs,omitempty"`
	// Progress asks the child to forward the methodCall's MCP progress
	// notifications (mcp.WithProgress) as intermediate response frames with
	// this ID before the final one. Off unless the parent's call context
	// carries a progress sink, so every other call is unchanged.
	Progress bool `json:"progress,omitempty"`
	// Meta carries the methodCall's fleet `_meta` entries (mcp.WithRequestMeta),
	// e.g. that an approved call was narrowed. The child keeps only
	// mcp.RequestMetaPrefix keys and re-attaches them to the call's context,
	// so they reach the request exactly as in-process. Public call metadata,
	// never a credential; absent for every call that carries none.
	Meta map[string]any `json:"meta,omitempty"`
	// Stoppable marks a methodCall whose caller may stop it (mcp.WithStop):
	// the child attaches a stop signal to the call, which a later methodStop
	// frame with this ID closes. Off for every other call.
	Stoppable bool `json:"stoppable,omitempty"`
	// Scope is an opaque broker-issued per-run scope ID. It is set on scoped calls
	// and scope_close; scope_open carries ScopeSpec instead.
	Scope     string    `json:"scope,omitempty"`
	ScopeSpec ScopeSpec `json:"scopeSpec,omitempty"`
	// BaseVars names the env-var bases of a server's credential seat, for
	// methodListAccounts (the broker scans ITS env for <BASE>_<ACCOUNT> variants).
	BaseVars []string `json:"baseVars,omitempty"`
	// Conversation is the methodReleaseConversation target.
	Conversation string `json:"conversation,omitempty"`
	// Trace is the caller's W3C trace context (traceparent/tracestate) and Log
	// its correlation ids (conv_id, turn_id, task_id, run_id, user_id,
	// request_id), so the child's span and log lines for this request join the
	// caller's trace and carry its ids (#2052, telemetry.go). Public
	// identifiers only; absent when the caller has none.
	Trace map[string]string `json:"trace,omitempty"`
	Log   map[string]string `json:"log,omitempty"`
}

// response is a server -> client frame answering a request by ID.
type response struct {
	// ID matches the request this answers.
	ID uint64 `json:"id"`
	// Text is the rendered tool output (the broker side already flattened content
	// blocks + applied the fast.io guard/trim, so the wire carries text, not raw
	// blocks).
	Text string `json:"text,omitempty"`
	// IsError is the MCP tool-level error bit (a successful call that reported a
	// tool error). It is DISTINCT from Err: a tool-level error is not a transport
	// failure, and the client surfaces the two differently — exactly as the
	// in-process path distinguishes them.
	IsError bool `json:"isError,omitempty"`
	// Err is a transport/dispatch-level error string (empty on success). It maps
	// back to a non-nil Go error on the client; an unknown method or a server-side
	// failure to run the call lands here.
	Err string `json:"err,omitempty"`
	// NotSent says a failed methodCall's tool request provably never reached
	// its MCP server (mcp.RequestNotSent), so nothing ran. Err is masked text
	// that cannot say so itself; the client marks the error it returns
	// (mcp.MarkNotSent), so a caller deciding whether a retry could act twice
	// gets the same answer as in-process.
	NotSent bool `json:"notSent,omitempty"`
	// Refused says the MCP server received a failed methodCall's tool
	// request and refused it with an HTTP 4xx (mcp.RequestRefused), so it did
	// not act. The typed status does not survive the masked Err, so the
	// client marks the error it returns (mcp.MarkRefused).
	Refused bool `json:"refused,omitempty"`
	// AuthFailure is set when a failed methodCall ended on the hosted
	// connection's sign-in (mcp.CallAuthError): one of fleet's own fixed
	// values, never a vendor's words. The client rebuilds the typed error, so
	// the parent can tell the user to sign in again without reading text.
	AuthFailure mcp.CallAuthFailure `json:"authFailure,omitempty"`
	// QueueWaitMs is how long a methodCall waited for its turn on its MCP
	// server before it was sent (mcp.WithQueueWait), for the caller's timing.
	QueueWaitMs int64 `json:"queueWaitMs,omitempty"`
	// Tools answers methodListTools; Accounts answers methodListAccounts. Both are
	// public catalog data (no credentials).
	Tools    []ToolDescriptor `json:"tools,omitempty"`
	Accounts []string         `json:"accounts,omitempty"`
	// Scope answers methodOpenScope with the broker-issued opaque ID.
	Scope string `json:"scope,omitempty"`
	// Skipped lists selected remote servers that could not be connected for
	// this scope: the public configuration name and a fixed reason class (see
	// SkippedServer). Failure details stay in the credential-owning process
	// because they may contain resolved URLs.
	Skipped []SkippedServer `json:"skipped,omitempty"`
	// ConnectRetrySpentMs answers methodOpenScope with how much of
	// ScopeSpec.ConnectRetryBudgetMs the scope's connect retries used, so the
	// parent charges it to the run's allowance.
	ConnectRetrySpentMs int64 `json:"connectRetrySpentMs,omitempty"`
	// Reload answers methodReload with the diff and refreshed public catalog.
	Reload *ReloadResult `json:"reload,omitempty"`
	// Progress marks an INTERMEDIATE frame for a methodCall that asked for
	// progress (request.Progress): one MCP progress notification. Such a frame
	// is never the answer; the call's final frame (no Progress) still follows.
	// Public progress text from the tool's server, like Text.
	Progress *mcp.ProgressUpdate `json:"progress,omitempty"`
}

// SkippedServer is one remote server a scope could not mount. Reason is one
// of the agent package's SkipReason* classes ("needs_reauth", "unreachable",
// "seat_not_connected", "overlay_cap"), carried as a plain string because
// this package cannot import agent; it is the only thing about the failure
// that crosses the wire, and it is what lets the parent's prompt say
// "reconnect" only for a login that needs it (F10). An empty Reason reads as
// unknown on the parent side. Server and Account are the public
// {connection name, seat label} the registration Name stood for, so a
// scheduled task's pin by bare connection name can be matched against a
// connection skipped under a labelled default seat (#1656); empty for a
// skip that had no connection behind it (a pinned seat that is not
// connected).
//
// A bundle scope reports here too: every selected server that failed to
// register, with Reason "unreachable". Detail and Transient describe a
// failed registration (agentcore.MCPConnectFailure): a credential-free
// summary of the connect error — never a URL, header or body — and whether
// it was transient. Both are empty for a skip that was not a connect failure
// (a missing token, the overlay cap).
type SkippedServer struct {
	Name      string `json:"name"`
	Reason    string `json:"reason,omitempty"`
	Server    string `json:"server,omitempty"`
	Account   string `json:"account,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Transient bool   `json:"transient,omitempty"`
}
