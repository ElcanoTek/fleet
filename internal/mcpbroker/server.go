package mcpbroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// Backend is what a Server serves: the credential-bearing MCP call seam plus the
// read-only discovery the main process can no longer do for itself once the broker
// owns the client — the tool catalog and the provisioned account names. The broker
// process implements it over the real credentialed *mcp.Client + creds; tests fake
// it. CallMCP is the SAME agentcore.MCPBroker the in-process loop uses (no second
// governed call path, issue #167); discovery returns only public catalog data.
type Backend interface {
	agentcore.MCPBroker
	// ListTools returns the discovered tool catalog (public shape, no credentials).
	ListTools(ctx context.Context) ([]ToolDescriptor, error)
	// ListAccounts returns the account names provisioned for server, resolved
	// against the broker's environment from the seat's base var names.
	ListAccounts(ctx context.Context, server string, baseVars []string) ([]string, error)
}

// ScopedBackend optionally extends Backend with isolated per-run MCP clients.
// The production credential owner implements this interface when scoped clients
// are available; older backends continue serving unscoped calls and receive a
// clear error if a peer requests a scope.
type ScopedBackend interface {
	// OpenScope returns public discovery metadata only. skipped carries remote
	// server names and a reason class, never connection errors or
	// credential-bearing details.
	OpenScope(ctx context.Context, spec ScopeSpec) (scopeID string, tools []ToolDescriptor, skipped []SkippedServer, err error)
	// CallMCPInScope must reject unknown scope IDs. CloseScope must coordinate
	// with calls that reached the backend before it, because cancellation replies
	// to the client before a connector necessarily observes its cancelled context.
	CallMCPInScope(ctx context.Context, scopeID, server, tool string, args map[string]any) (string, bool, error)
	CloseScope(ctx context.Context, scopeID string) error
}

// ReloadBackend optionally extends Backend with child-owned configuration
// reload. The request intentionally carries no server definitions: the backend
// re-reads them where connector credentials live and returns public metadata.
type ReloadBackend interface {
	Reload(ctx context.Context) (*ReloadResult, error)
}

// LeaseBackend optionally extends Backend with processes kept warm between a
// conversation's scopes. ReleaseConversation ends the ones leased to id.
type LeaseBackend interface {
	ReleaseConversation(ctx context.Context, id string) error
}

// Server answers mcpbroker requests by running each against a Backend — the end
// that holds the connector secrets and the MCP subprocesses. A Client in another
// process reaches it over a connection.
type Server struct {
	backend Backend
}

const (
	errBrokerCallFailed       = "mcpbroker: credential-owner call failed"
	errBrokerDiscoveryFailed  = "mcpbroker: credential-owner discovery failed"
	errBrokerScopeOpenFailed  = "mcpbroker: credential-owner scope open failed"
	errBrokerScopeCloseFailed = "mcpbroker: credential-owner scope close failed"
	errBrokerReloadFailed     = "mcpbroker: credential-owner reload failed"
	errBrokerReleaseFailed    = "mcpbroker: credential-owner conversation release failed"
)

// NewServer returns a Server that dispatches requests to backend.
func NewServer(backend Backend) *Server {
	return &Server{backend: backend}
}

// Serve reads requests from conn and answers them until conn closes, the decoder
// hits a fatal error, or ctx is cancelled. Each call runs in its own goroutine
// (with a context the matching methodCancel — or ctx — can cancel) so one slow MCP
// call never blocks other requests multiplexed on the same connection. Responses
// are written under a mutex because a json.Encoder is not safe for concurrent use.
//
// Serve closes conn when ctx is cancelled (the only way to unblock a parked
// Decode); it otherwise leaves the conn to the caller. It returns nil on a clean
// peer hangup (EOF) or ctx cancellation, and the decode error otherwise.
// progressForwardInterval bounds how often the child forwards one call's
// progress notifications to the parent: a chatty server cannot flood the
// connection, and the latest update still arrives (mcp.ThrottleProgress).
const progressForwardInterval = 250 * time.Millisecond

// decoderResetBytes is how much a connection's decoder may read before Serve
// replaces it (see the loop in Serve).
const decoderResetBytes = 1 << 20

// countingReader counts the bytes read through it. Only Serve's read loop
// touches it, so it needs no lock.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (s *Server) Serve(ctx context.Context, conn io.ReadWriteCloser) error {
	counted := &countingReader{r: conn}
	dec := json.NewDecoder(counted)
	// Arguments are consent-bound JSON: never round record IDs through float64.
	dec.UseNumber()
	enc := json.NewEncoder(conn)

	var writeMu sync.Mutex
	write := func(resp response) {
		writeMu.Lock()
		defer writeMu.Unlock()
		// Best-effort: a write error means the conn is gone, which the read loop
		// will observe too — no separate error path needed.
		_ = enc.Encode(resp)
	}

	var mu sync.Mutex
	inflight := make(map[uint64]context.CancelFunc)
	// stops holds the stop signal of each in-flight stoppable call
	// (request.Stoppable), closed by a methodStop frame and dropped when the
	// call ends.
	stops := &callStops{m: make(map[uint64]chan struct{})}
	var wg sync.WaitGroup

	// spawn runs one request's handler on its own goroutine and writes the
	// response fn returns. It owns the bookkeeping every async arm shares:
	// the WaitGroup the drain waits on, the panic recovery that answers with
	// an incident response, and — when cancellable — the request's context,
	// registered in inflight (synchronously, before the next frame is read,
	// so a methodCancel for it always finds it) and released when fn ends.
	// A non-cancellable request runs on Serve's ctx and ignores methodCancel.
	spawn := func(req request, location string, cancellable bool, fn func(context.Context) response) {
		runCtx, cancel := ctx, context.CancelFunc(func() {})
		if cancellable {
			runCtx, cancel = context.WithCancel(ctx)
			mu.Lock()
			inflight[req.ID] = cancel
			mu.Unlock()
		}
		wg.Add(1)
		go func() {
			// wg.Done is registered FIRST so it runs LAST: deferred calls
			// unwind LIFO, and the recovery below writes the incident
			// response — that write must land before the drain in Serve
			// sees the group empty, or Serve can return with the panic
			// response still unwritten.
			defer wg.Done()
			// The request's server span, under the caller's propagated
			// trace context, with its correlation ids on the context
			// (telemetry.go, #2052). It ends AFTER the panic recovery
			// below (LIFO), and the recovery hands it the incident
			// response it wrote, so a backend panic is exported as a
			// failed span, not a success.
			spanCtx, span := startServeSpan(runCtx, req, location)
			var resp response
			defer func() { endServeSpan(span, resp) }()
			defer recoverBackendPanic(spanCtx, location, req.ID, func(r response) {
				resp = r
				write(r)
			})
			defer func() {
				if cancellable {
					mu.Lock()
					delete(inflight, req.ID)
					mu.Unlock()
				}
				cancel()
			}()
			resp = fn(spanCtx)
			write(resp)
		}()
	}

	// Unblock a parked Decode when ctx is cancelled by closing the conn.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stop:
		}
	}()

	for {
		// A json.Decoder never shrinks its buffer, so one large call (a
		// multi-MiB workspace-file argument, ADR-0088) would otherwise pin
		// a buffer that size for the life of the connection. After a large
		// frame, carry the decoder's unread bytes into a fresh decoder and
		// let the big buffer go.
		if counted.n > decoderResetBytes {
			dec = json.NewDecoder(io.MultiReader(dec.Buffered(), counted))
			dec.UseNumber()
			counted.n = 0
		}
		var req request
		if err := dec.Decode(&req); err != nil {
			// Drain: cancel everything still running, then wait so we never leak a
			// goroutine writing to a dead conn past Serve's return.
			mu.Lock()
			for _, cancel := range inflight {
				cancel()
			}
			mu.Unlock()
			wg.Wait()
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return err
		}

		switch req.Method {
		case methodPing:
			write(response{ID: req.ID})

		case methodCancel:
			// The frame's ID names the in-flight request to stop.
			mu.Lock()
			if cancel, ok := inflight[req.ID]; ok {
				cancel()
			}
			mu.Unlock()

		case methodStop:
			// The frame's ID names the in-flight call to stop cooperatively:
			// its stop signal closes, its context does not.
			stops.stop(req.ID)

		case methodCall:
			var stopCh <-chan struct{}
			if req.Stoppable {
				stopCh = stops.add(req.ID)
			}
			spawn(req, "mcpbroker.call", true, func(callCtx context.Context) response {
				defer stops.drop(req.ID)
				return s.call(callCtx, req, stopCh, write)
			})

		case methodListTools:
			// Discovery runs on Serve's ctx and is not cancellable by frame.
			spawn(req, "mcpbroker.list_tools", false, func(ctx context.Context) response {
				tools, err := s.backend.ListTools(ctx)
				resp := response{ID: req.ID}
				if err != nil {
					logMasked(ctx, "tool discovery", "", err)
					resp.Err = errBrokerDiscoveryFailed
				} else {
					resp.Tools = tools
				}
				return resp
			})

		case methodListAccounts:
			spawn(req, "mcpbroker.list_accounts", false, func(ctx context.Context) response {
				accounts, err := s.backend.ListAccounts(ctx, req.Server, req.BaseVars)
				resp := response{ID: req.ID}
				if err != nil {
					logMasked(ctx, "account discovery", req.Server, err)
					resp.Err = errBrokerDiscoveryFailed
				} else {
					resp.Accounts = accounts
				}
				return resp
			})

		case methodOpenScope:
			spawn(req, "mcpbroker.scope_open", true, func(callCtx context.Context) response {
				resp := response{ID: req.ID}
				scoped, ok := s.backend.(ScopedBackend)
				if !ok {
					resp.Err = "mcpbroker: backend does not support scoped sessions"
					return resp
				}
				resp.Scope, resp.Tools, resp.Skipped, resp.ConnectRetrySpentMs, resp.Err = openScope(callCtx, scoped, req.ScopeSpec)
				return resp
			})

		case methodCloseScope:
			if req.Scope == "" {
				write(response{ID: req.ID, Err: "mcpbroker: scope_close requires a scope ID"})
				continue
			}
			spawn(req, "mcpbroker.scope_close", true, func(callCtx context.Context) response {
				resp := response{ID: req.ID}
				if scoped, ok := s.backend.(ScopedBackend); ok {
					if err := scoped.CloseScope(callCtx, req.Scope); err != nil {
						logMasked(callCtx, "scope close", req.Scope, err)
						resp.Err = errBrokerScopeCloseFailed
					}
				} else {
					resp.Err = "mcpbroker: backend does not support scoped sessions"
				}
				return resp
			})

		case methodReload:
			spawn(req, "mcpbroker.reload", true, func(callCtx context.Context) response {
				resp := response{ID: req.ID}
				if reloadable, ok := s.backend.(ReloadBackend); ok {
					result, err := reloadable.Reload(callCtx)
					switch {
					case err != nil:
						// Reload errors can embed resolved URLs, headers, or subprocess
						// environment values. Unlike ordinary tool output, none of that is
						// permitted to cross from the credential owner to the parent.
						logMasked(callCtx, "reload", "", err)
						resp.Err = errBrokerReloadFailed
					case result == nil:
						resp.Err = "mcpbroker: backend returned an empty reload result"
					default:
						resp.Reload = result
					}
				} else {
					resp.Err = "mcpbroker: backend does not support reload"
				}
				return resp
			})

		case methodReleaseConversation:
			spawn(req, "mcpbroker.conversation_release", true, func(callCtx context.Context) response {
				resp := response{ID: req.ID}
				if leasing, ok := s.backend.(LeaseBackend); ok {
					if err := leasing.ReleaseConversation(callCtx, req.Conversation); err != nil {
						logMasked(callCtx, "conversation release", "", err)
						resp.Err = errBrokerReleaseFailed
					}
				}
				return resp
			})

		default:
			write(response{ID: req.ID, Err: "mcpbroker: unknown method " + string(req.Method)})
		}
	}
}

// call runs one methodCall against the backend and returns its final
// response; progress frames, when requested, are written as they arrive.
func (s *Server) call(callCtx context.Context, req request, stopCh <-chan struct{}, write func(response)) response {
	// Args arrives nil when the peer's empty map crossed the wire
	// (args,omitempty drops it); forward an object, not null.
	if req.Args == nil {
		req.Args = map[string]any{}
	}
	// Re-attach the parent's per-call budget (request.CallTimeoutMs):
	// mcp.Server.callTool starts it once it holds its place on the server.
	runCtx := mcp.WithCallTimeout(callCtx, time.Duration(req.CallTimeoutMs)*time.Millisecond)
	// Re-attach the parent's fleet `_meta` entries (request.Meta);
	// WithRequestMeta keeps only the fleet/ namespace.
	runCtx = mcp.WithRequestMeta(runCtx, req.Meta)
	// A stoppable call (request.Stoppable): a methodStop frame
	// closes this signal, and the MCP transport then asks the
	// server to stop (mcp.WithStop).
	runCtx = mcp.WithStop(runCtx, stopCh)
	// The parent listens for progress (request.Progress): forward
	// the call's progress notifications as intermediate frames,
	// throttled, and stop before the final frame so none follows it.
	stopProgress := func() {}
	if req.Progress {
		var push func(mcp.ProgressUpdate)
		push, stopProgress = mcp.ThrottleProgress(progressForwardInterval, func(u mcp.ProgressUpdate) {
			write(response{ID: req.ID, Progress: &u})
		})
		runCtx = mcp.WithProgress(runCtx, push)
	}
	var queueWait atomic.Int64
	runCtx = mcp.WithQueueWait(runCtx, func(d time.Duration) { queueWait.Add(int64(d)) })
	var text string
	var isErr bool
	var err error
	if req.Scope == "" {
		text, isErr, err = s.backend.CallMCP(runCtx, req.Server, req.Tool, req.Args)
	} else if scoped, ok := s.backend.(ScopedBackend); ok {
		text, isErr, err = scoped.CallMCPInScope(runCtx, req.Scope, req.Server, req.Tool, req.Args)
	} else {
		stopProgress()
		return response{ID: req.ID, Err: "mcpbroker: backend does not support scoped sessions"}
	}
	stopProgress()
	resp := response{ID: req.ID, QueueWaitMs: time.Duration(queueWait.Load()).Milliseconds()}
	if err != nil {
		// Operational errors can embed connector stderr, URLs, headers,
		// or provider detail. Discard both the error and any partial text;
		// only successful tool output — and, since F8, a vendor's own
		// bounded, scrubbed 4xx or JSON-RPC answer (describeCallError) —
		// may cross the credential boundary. The full detail is logged
		// host-side first (redacted) so the failure is diagnosable here
		// instead of nowhere — see logMasked.
		resp.Err = describeCallError(err)
		resp.NotSent = mcp.RequestNotSent(err)
		resp.Refused = mcp.RequestRefused(err)
		if auth := hostedAuthError(err); auth != nil {
			resp.AuthFailure = auth.Failure
		}
		if resp.Err == errBrokerCallFailed {
			logMasked(callCtx, "tool call", req.Server+"."+req.Tool, err)
		} else {
			logPassed(callCtx, "tool call", req.Server+"."+req.Tool, err, resp.Err)
		}
	} else {
		resp.Text = text
		resp.IsError = isErr
	}
	return resp
}

// openScope opens one scope on the backend. A spec carrying a connect-retry
// allowance (ScopeSpec.ConnectRetryBudgetMs) opens it under that allowance,
// and the returned spentMs is what its retries used.
func openScope(ctx context.Context, backend ScopedBackend, spec ScopeSpec) (id string, tools []ToolDescriptor, skipped []SkippedServer, spentMs int64, errText string) {
	if err := validateScopeSpec(spec); err != nil {
		return "", nil, nil, 0, err.Error()
	}
	ctx = mcp.WithConnectRetryBudget(ctx, time.Duration(spec.ConnectRetryBudgetMs)*time.Millisecond)
	id, tools, skipped, err := backend.OpenScope(ctx, spec)
	spentMs = mcp.ConnectRetrySpent(ctx).Milliseconds()
	if err != nil {
		logMasked(ctx, "scope open", "", err)
		return "", nil, nil, spentMs, errBrokerScopeOpenFailed
	}
	if id == "" {
		return "", nil, nil, spentMs, "mcpbroker: backend returned an empty scope ID"
	}
	return id, tools, skipped, spentMs, ""
}

func validateScopeSpec(spec ScopeSpec) error {
	// A signed-in user belongs to an interactive turn only (ADR-0087). A
	// scheduled scope is identified by its task, and no person is at the
	// keyboard of a task run, so a spec carrying both is a parent bug that
	// would hand a task someone's identity: refuse it rather than pick one.
	if spec.User != nil && spec.TaskID != "" {
		return errors.New("mcpbroker: a scheduled (task) scope cannot carry a signed-in user")
	}
	// Leasing belongs to a chat conversation's own bundle servers.
	if spec.ConversationID != "" && (spec.TaskID != "" || spec.Remote != nil) {
		return errors.New("mcpbroker: only a conversation's bundle scope can carry a conversation ID")
	}
	if spec.Remote == nil {
		return nil
	}
	if len(spec.Selection) != 0 || spec.TaskID != "" || spec.Workspace != "" || spec.User != nil {
		return errors.New("mcpbroker: remote scope cannot include bundle scope fields")
	}
	if strings.TrimSpace(spec.Remote.UserEmail) == "" {
		return errors.New("mcpbroker: remote scope requires a user email")
	}
	if !spec.Remote.FilterEnabled && len(spec.Remote.Enabled) != 0 {
		return errors.New("mcpbroker: remote enabled names require filterEnabled")
	}
	for name := range spec.Remote.Accounts {
		if strings.TrimSpace(name) == "" {
			return errors.New("mcpbroker: remote account pins require a server name")
		}
	}
	if spec.Remote.Exact && len(spec.Remote.Accounts) == 0 {
		return errors.New("mcpbroker: exact remote seats require account pins")
	}
	if len(spec.Remote.HostEgressAllowlist) != 0 && spec.Remote.HostEgress != "allowlisted" {
		return errors.New("mcpbroker: a host egress allowlist requires the allowlisted posture")
	}
	return nil
}

// recoverBackendPanic contains a panic in one broker request and, critically,
// completes that request with a value-free error. Recovering without replying
// leaves the parent Client blocked until its context expires. The incident ID
// correlates the in-band error with safe's structured event while the recovered
// value (which may contain connector material) never crosses the broker pipe.
//
// ctx is the request's, with the parent's correlation (request.Correlation):
// the panic event carries its conv_id, turn_id, run_id and request_id.
func recoverBackendPanic(ctx context.Context, location string, requestID uint64, write func(response)) {
	if recovered := recover(); recovered != nil {
		event := safe.EmitPanicWithMetadataContext(ctx, safe.PanicMetadata{
			Location: location,
			Boundary: "mcpbroker",
		}, recovered, nil)
		write(response{
			ID:  requestID,
			Err: fmt.Sprintf("mcpbroker backend panic (incident %s)", event.IncidentID),
		})
	}
}

// callStops is the stop signal of each in-flight stoppable methodCall, by
// request id (request.Stoppable): a methodStop frame closes one, and the call
// drops it when it ends.
type callStops struct {
	mu sync.Mutex
	m  map[uint64]chan struct{}
}

// add registers a stoppable call and returns its signal.
func (c *callStops) add(id uint64) <-chan struct{} {
	ch := make(chan struct{})
	c.mu.Lock()
	c.m[id] = ch
	c.mu.Unlock()
	return ch
}

// stop closes a call's signal once; an unknown id (finished, or never
// stoppable) is ignored.
func (c *callStops) stop(id uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.m[id]; ok {
		close(ch)
		delete(c.m, id)
	}
}

// drop forgets a call that ended.
func (c *callStops) drop(id uint64) {
	c.mu.Lock()
	delete(c.m, id)
	c.mu.Unlock()
}
