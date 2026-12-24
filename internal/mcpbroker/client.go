package mcpbroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ElcanoTek/fleet/internal/telemetry"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
)

// errClientClosed is returned for calls made on, or outstanding when, a Client
// whose connection has closed (peer hangup, transport error, or Close).
var errClientClosed = errors.New("mcpbroker: client connection closed")

var errScopeClosed = errors.New("mcpbroker: scope closed")

const abandonedScopeCloseTimeout = 3 * time.Second

// Client forwards agentcore.MCPBroker calls to a Server over a connection. It is a
// drop-in MCPBroker for the agent loop: the loop calls CallMCP exactly as it would
// the in-process localMCPBroker, but the credentialed work runs in the Server's
// process. Requests multiplex over the one connection, correlated by ID; a single
// background goroutine reads responses and hands each to the waiting caller.
//
// A Client is safe for concurrent use.
type Client struct {
	enc  *json.Encoder
	out  io.Writer // the connection, for sendLive's per-frame encoders
	conn io.Closer
	done chan struct{} // closed when the connection dies or Close is called

	writeMu sync.Mutex    // serializes frame writes (json.Encoder is not concurrency-safe)
	nextID  atomic.Uint64 // per-connection request IDs

	mu      sync.Mutex
	pending map[uint64]chan response
	// progress holds the sink of each pending methodCall that asked for
	// progress frames (mcp.WithProgress on the caller's context).
	progress map[uint64]func(mcp.ProgressUpdate)
	closed   bool
	closeErr error
}

var _ agentcore.MCPBroker = (*Client)(nil)

// NewClient starts a Client that reads responses from conn in the background. The
// caller owns conn's lifetime, but Close() (or a transport error) tears the reader
// down and fails any outstanding/subsequent calls.
func NewClient(conn io.ReadWriteCloser) *Client {
	c := &Client{
		enc:      json.NewEncoder(conn),
		out:      conn,
		conn:     conn,
		done:     make(chan struct{}),
		pending:  make(map[uint64]chan response),
		progress: make(map[uint64]func(mcp.ProgressUpdate)),
	}
	go c.readLoop(conn)
	return c
}

// CallMCP runs server.tool on the broker over the wire, returning the rendered
// text, the tool-level isError bit, and a transport error — the same triple the
// in-process localMCPBroker returns, so the Client is interchangeable with it. The
// tool-level isError (resp.Err == "") stays distinct from a transport error.
func (c *Client) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	return c.callMCP(ctx, "", server, tool, args)
}

func (c *Client) callMCP(ctx context.Context, scope, server, tool string, args map[string]any) (text string, isErr bool, err error) {
	// The parent's span for the delegated call; the child's mcpbroker.call
	// span continues it (stampCorrelation in roundtrip).
	ctx, span := startClientSpan(ctx, "mcpbroker.call", server, tool, scope)
	defer func() {
		if r := recover(); r != nil {
			telemetry.EndPanicked(span)
			panic(r)
		}
		if err == nil && isErr {
			// A tool-level error is no transport error, but the call still
			// failed: mark the span the way the child's mcpbroker.call span
			// and the agent's tool.call span are marked (endServeSpan).
			endToolErrorSpan(span)
			return
		}
		telemetry.End(span, err)
	}()
	req := request{
		ID:     c.nextID.Add(1),
		Method: methodCall,
		Scope:  scope,
		Server: server,
		Tool:   tool,
		Args:   args,
	}
	// The per-call budget rides the context in-process; carry it on the wire
	// so the child's mcp.Server.callTool still applies it (CallTimeoutMs).
	if d, ok := mcp.CallTimeout(ctx); ok {
		req.CallTimeoutMs = max(d.Milliseconds(), 1)
	}
	// So does a progress sink: the child forwards the call's progress
	// notifications as intermediate frames, which readLoop hands to it.
	req.Progress = mcp.ProgressSink(ctx) != nil
	// And the call's fleet `_meta` entries (mcp.WithRequestMeta).
	req.Meta = mcp.RequestMeta(ctx)
	// And whether the caller may stop it: roundtrip forwards the stop signal
	// as a methodStop frame once the call has been sent.
	req.Stoppable = mcp.StopSignal(ctx) != nil
	resp, err := c.roundtrip(ctx, req)
	if err != nil {
		return "", false, err
	}
	mcp.NoteQueueWait(ctx, time.Duration(resp.QueueWaitMs)*time.Millisecond)
	if resp.Err != "" {
		// The child's transport refused a call already stopped: keep the
		// sentinel, so the caller knows nothing was sent.
		if resp.Err == mcp.ErrStoppedBeforeSend.Error() {
			return resp.Text, resp.IsError, mcp.ErrStoppedBeforeSend
		}
		callErr := errors.New(resp.Err)
		if auth := mcp.NewCallAuthError(resp.AuthFailure, server); auth != nil {
			callErr = auth
		}
		if resp.NotSent {
			return resp.Text, resp.IsError, mcp.MarkNotSent(callErr)
		}
		if resp.Refused {
			return resp.Text, resp.IsError, mcp.MarkRefused(callErr)
		}
		return resp.Text, resp.IsError, callErr
	}
	return resp.Text, resp.IsError, nil
}

// Scope is an isolated per-run MCP client owned by the broker process. Its ID is
// opaque to the caller; Scope implements the same agentcore.MCPBroker seam as
// Client while attaching that ID to every call.
//
// A Scope is safe for concurrent use. Close waits for its active calls, prevents
// new calls, and may be retried if the close request fails.
type Scope struct {
	client  *Client
	id      string
	tools   []ToolDescriptor
	skipped []SkippedServer

	mu        sync.Mutex
	active    int
	closing   bool
	closed    bool
	drained   chan struct{}
	closeGate chan struct{}
}

var _ agentcore.MCPBroker = (*Scope)(nil)

// OpenScope asks the broker to construct a per-run client from spec. Spec carries
// public account/server names, task identity, or a remote user's email only;
// connector credential values never cross this connection.
func (c *Client) OpenScope(ctx context.Context, spec ScopeSpec) (*Scope, error) {
	// The run's connect-retry allowance (mcp.WithConnectRetry) crosses as what
	// is left of it, and what the child spent is charged back, so the retry
	// adds at most mcp.MaxConnectRetryBudget to the run across every scope.
	if spec.ConnectRetryBudgetMs == 0 {
		spec.ConnectRetryBudgetMs = mcp.ConnectRetryBudgetLeft(ctx).Milliseconds()
	}
	resp, err := c.roundtrip(ctx, request{
		ID:        c.nextID.Add(1),
		Method:    methodOpenScope,
		ScopeSpec: spec,
	})
	if err != nil {
		return nil, err
	}
	mcp.SpendConnectRetryBudget(ctx, time.Duration(resp.ConnectRetrySpentMs)*time.Millisecond)
	if resp.Err != "" {
		return nil, errors.New(resp.Err)
	}
	if resp.Scope == "" {
		return nil, errors.New("mcpbroker: scope_open returned an empty scope ID")
	}
	return &Scope{
		client:    c,
		id:        resp.Scope,
		tools:     cloneToolDescriptors(resp.Tools),
		skipped:   append([]SkippedServer(nil), resp.Skipped...),
		closeGate: make(chan struct{}, 1),
	}, nil
}

// CallMCP runs server.tool within this scope.
func (s *Scope) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return "", false, mcp.MarkNotSent(errScopeClosed)
	}
	s.active++
	s.mu.Unlock()
	defer s.finishCall()
	return s.client.callMCP(ctx, s.id, server, tool, args)
}

func (s *Scope) finishCall() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	if s.active == 0 && s.closing && s.drained != nil {
		close(s.drained)
		s.drained = nil
	}
}

// Tools returns the public tool catalog discovered for this scope.
func (s *Scope) Tools() []ToolDescriptor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneToolDescriptors(s.tools)
}

// ConnectFailures returns the skipped servers whose registration failed while
// the scope opened, with the credential-free detail and transient flag the
// child reported (SkippedServer). Nil when every selected server connected.
func (s *Scope) ConnectFailures() []agentcore.MCPConnectFailure {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []agentcore.MCPConnectFailure
	for _, sk := range s.skipped {
		if sk.Detail == "" {
			continue
		}
		out = append(out, agentcore.MCPConnectFailure{Server: sk.Name, Detail: sk.Detail, Transient: sk.Transient})
	}
	return out
}

// Skipped returns public server names that were selected but unavailable
// while the scope opened: remote servers that could not be mounted, and the
// bundle servers of a bundle scope that failed to register.
func (s *Scope) Skipped() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.skipped))
	for _, sk := range s.skipped {
		names = append(names, sk.Name)
	}
	return names
}

// SkippedSeats returns, per skipped registration name, the public connection
// and seat it stood for (see SkippedServer); nil when none carried one.
func (s *Scope) SkippedSeats() map[string]agentcore.MCPChoice {
	s.mu.Lock()
	defer s.mu.Unlock()
	var seats map[string]agentcore.MCPChoice
	for _, sk := range s.skipped {
		if sk.Server == "" {
			continue
		}
		if seats == nil {
			seats = map[string]agentcore.MCPChoice{}
		}
		seats[sk.Name] = agentcore.MCPChoice{Server: sk.Server, Account: sk.Account}
	}
	return seats
}

// SkipReasons returns the reason class per skipped name (see SkippedServer),
// nil when nothing was skipped.
func (s *Scope) SkipReasons() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.skipped) == 0 {
		return nil
	}
	reasons := make(map[string]string, len(s.skipped))
	for _, sk := range s.skipped {
		if sk.Reason != "" {
			reasons[sk.Name] = sk.Reason
		}
	}
	return reasons
}

func cloneToolDescriptors(src []ToolDescriptor) []ToolDescriptor {
	dst := make([]ToolDescriptor, len(src))
	for i, tool := range src {
		dst[i] = tool
		if tool.InputSchema != nil {
			dst[i].InputSchema = cloneJSONObject(tool.InputSchema)
		}
	}
	return dst
}

func cloneJSONObject(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = cloneJSONValue(value)
	}
	return dst
}

func cloneJSONValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return cloneJSONObject(value)
	case []any:
		dst := make([]any, len(value))
		for i := range value {
			dst[i] = cloneJSONValue(value[i])
		}
		return dst
	default:
		return value
	}
}

// Close releases this scope in the broker. A failed close leaves the scope open
// so callers can retry; a successful close is idempotent locally.
func (s *Scope) Close(ctx context.Context) error {
	select {
	case s.closeGate <- struct{}{}:
		defer func() { <-s.closeGate }()
	case <-ctx.Done():
		return ctx.Err()
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closing = true
	var drained <-chan struct{}
	if s.active > 0 {
		s.drained = make(chan struct{})
		drained = s.drained
	}
	s.mu.Unlock()

	if drained != nil {
		select {
		case <-drained:
		case <-ctx.Done():
			s.reopenAfterCloseFailure()
			return ctx.Err()
		}
	}

	resp, err := s.client.roundtrip(ctx, request{
		ID:     s.client.nextID.Add(1),
		Method: methodCloseScope,
		Scope:  s.id,
	})
	if err != nil {
		s.reopenAfterCloseFailure()
		return err
	}
	if resp.Err != "" {
		s.reopenAfterCloseFailure()
		return errors.New(resp.Err)
	}
	s.mu.Lock()
	s.closed = true
	s.closing = false
	s.mu.Unlock()
	return nil
}

func (s *Scope) reopenAfterCloseFailure() {
	s.mu.Lock()
	s.closing = false
	s.drained = nil
	s.mu.Unlock()
}

// Ping confirms the Server is up and serving. It returns nil on a reply, or the
// transport/context error otherwise.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.roundtrip(ctx, request{ID: c.nextID.Add(1), Method: methodPing})
	if err != nil {
		return err
	}
	if resp.Err != "" {
		return errors.New(resp.Err)
	}
	return nil
}

// ReleaseConversation tells the broker a conversation was deleted, so the
// processes it kept warm for it end.
func (c *Client) ReleaseConversation(ctx context.Context, id string) error {
	resp, err := c.roundtrip(ctx, request{ID: c.nextID.Add(1), Method: methodReleaseConversation, Conversation: id})
	if err != nil {
		return err
	}
	if resp.Err != "" {
		return errors.New(resp.Err)
	}
	return nil
}

// ListTools returns the broker's discovered tool catalog — the public catalog the
// main process advertises to the loop once the broker (not the main process) owns
// the credentialed client.
func (c *Client) ListTools(ctx context.Context) ([]ToolDescriptor, error) {
	resp, err := c.roundtrip(ctx, request{ID: c.nextID.Add(1), Method: methodListTools})
	if err != nil {
		return nil, err
	}
	if resp.Err != "" {
		return nil, errors.New(resp.Err)
	}
	return resp.Tools, nil
}

// ListAccounts returns the account names provisioned for server (resolved by the
// broker against its environment from the seat's base var names).
func (c *Client) ListAccounts(ctx context.Context, server string, baseVars []string) ([]string, error) {
	resp, err := c.roundtrip(ctx, request{
		ID:       c.nextID.Add(1),
		Method:   methodListAccounts,
		Server:   server,
		BaseVars: baseVars,
	})
	if err != nil {
		return nil, err
	}
	if resp.Err != "" {
		return nil, errors.New(resp.Err)
	}
	return resp.Accounts, nil
}

// Reload asks the credential-owning process to re-read and apply its connector
// catalog. The request contains no configuration or credential values; the
// result is a public diff plus the refreshed public tool catalog.
func (c *Client) Reload(ctx context.Context) (*ReloadResult, error) {
	resp, err := c.roundtrip(ctx, request{ID: c.nextID.Add(1), Method: methodReload})
	if err != nil {
		return nil, err
	}
	if resp.Err != "" {
		return nil, errors.New(resp.Err)
	}
	if resp.Reload == nil {
		return nil, errors.New("mcpbroker: reload returned an empty result")
	}
	result := *resp.Reload
	result.Tools = cloneToolDescriptors(resp.Reload.Tools)
	result.Summary.Added = append([]string(nil), resp.Reload.Summary.Added...)
	result.Summary.Removed = append([]string(nil), resp.Reload.Summary.Removed...)
	result.Summary.Restarted = append([]string(nil), resp.Reload.Summary.Restarted...)
	result.Summary.Unchanged = append([]string(nil), resp.Reload.Summary.Unchanged...)
	result.Accounts = cloneAccounts(resp.Reload.Accounts)
	result.Servers = cloneServerDescriptors(resp.Reload.Servers)
	return &result, nil
}

func cloneServerDescriptors(src []ServerDescriptor) []ServerDescriptor {
	dst := make([]ServerDescriptor, len(src))
	for i, server := range src {
		dst[i] = server
		dst[i].ToolAllowlist = append([]string(nil), server.ToolAllowlist...)
		dst[i].AccountVars = append([]string(nil), server.AccountVars...)
	}
	return dst
}

func cloneAccounts(src map[string][]string) map[string][]string {
	if src == nil {
		return nil
	}
	dst := make(map[string][]string, len(src))
	for server, accounts := range src {
		dst[server] = append([]string(nil), accounts...)
	}
	return dst
}

// Close tears down the reader and fails outstanding calls, then closes the conn.
func (c *Client) Close() error {
	c.fail(errClientClosed)
	return c.conn.Close()
}

// roundtrip registers a pending slot, sends the request, and waits for its reply,
// the caller's ctx, or the connection dying — whichever comes first. On ctx
// cancellation it best-effort tells the server to cancel the in-flight call.
func (c *Client) roundtrip(ctx context.Context, req request) (response, error) {
	stampCorrelation(ctx, &req)
	ch := make(chan response, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		// Nothing was written for this request.
		return response{}, mcp.MarkNotSent(err)
	}
	c.pending[req.ID] = ch
	if req.Progress {
		c.progress[req.ID] = mcp.ProgressSink(ctx)
	}
	c.mu.Unlock()

	if sent, err := c.sendLive(ctx, req); !sent {
		c.discard(req.ID)
		if errors.Is(err, mcp.ErrStoppedBeforeSend) {
			// A stoppable call stopped before its frame was written is never
			// sent (docs/APPROVAL-STOP.md).
			return response{}, mcp.ErrStoppedBeforeSend
		}
		if err == nil {
			// Cancelled while queued for the write lock: nothing went out,
			// so there is nothing for the child to cancel or retain.
			return response{}, mcp.MarkNotSent(ctx.Err())
		}
		// sendLive reports the frame was not written.
		return response{}, mcp.MarkNotSent(fmt.Errorf("mcpbroker: send: %w", err))
	}

	// A stoppable call (request.Stoppable): its stop signal becomes ONE
	// methodStop frame, sent after the call itself, and the wait goes on for
	// the call's answer.
	var stop <-chan struct{}
	if req.Stoppable {
		stop = mcp.StopSignal(ctx)
	}
	for {
		select {
		case resp := <-ch:
			return resp, nil
		case <-stop:
			stop = nil
			_ = c.send(request{ID: req.ID, Method: methodStop})
		case <-ctx.Done():
			// Best-effort: ask the server to stop the in-flight call so it doesn't keep
			// running an MCP request whose result nobody will read.
			_ = c.send(request{ID: req.ID, Method: methodCancel})
			switch req.Method {
			case methodOpenScope:
				// Keep this pending slot alive: cancellation can race the backend creating
				// the scope. If a late response owns an ID, release it instead of losing
				// the only handle and leaking its subprocesses until broker shutdown.
				//nolint:gosec // cleanup must outlive the request context that triggered it.
				go c.closeAbandonedScope(ch)
			case methodCall:
				// The child still holds req.Args until it answers: the call may
				// be queued behind another on its MCP server, or unwinding. Keep
				// the pending slot and tell the caller's argument hold (if any)
				// that the arguments are still live, so a workspace-file window
				// stays charged until the child's final response — or the
				// connection's death — proves it let go (ADR-0088). The cancel
				// frame above makes that prompt: a queued call gives up its wait,
				// an in-flight one unwinds on its context.
				letGo := mcp.RetainArguments(ctx)
				go func() {
					select {
					case <-ch:
					case <-c.done:
					}
					c.discard(req.ID)
					letGo()
				}()
			default:
				c.discard(req.ID)
			}
			return response{}, ctx.Err()
		case <-c.done:
			return response{}, c.closedErr()
		}
	}
}

func (c *Client) closeAbandonedScope(ch <-chan response) {
	select {
	case resp := <-ch:
		if resp.Scope == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), abandonedScopeCloseTimeout)
		defer cancel()
		_, _ = c.roundtrip(ctx, request{
			ID:     c.nextID.Add(1),
			Method: methodCloseScope,
			Scope:  resp.Scope,
		})
	case <-c.done:
	}
}

// sendLive writes req unless ctx has ended before its first byte goes out:
// another frame may hold the write lock a while, and marshalling a request
// that carries a multi-MiB workspace-file window takes time too. A request
// whose caller already gave up must never reach the child (a
// side-effecting tool would run for nobody), so the check sits in the
// writer, after the encoder has marshalled and just before it writes. sent
// reports whether any of req was written; a write error is returned with
// sent false.
func (c *Client) sendLive(ctx context.Context, req request) (sent bool, err error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	// A stoppable call whose stop signal fired while it waited for the
	// write lock is never sent: checked here, at the send boundary, so a
	// Stop pressed while another frame held the lock is honoured too.
	if req.Stoppable && mcp.StoppedBeforeSend(ctx) {
		return false, mcp.ErrStoppedBeforeSend
	}
	// A fresh encoder per frame: json.Encoder keeps its first write error
	// and returns it from every later Encode, so a refusal must not reach
	// the shared one.
	if err := json.NewEncoder(&liveWriter{w: c.out, ctx: ctx}).Encode(req); err != nil {
		if errors.Is(err, errCallerGone) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// errCallerGone is liveWriter's refusal to start a frame for a caller whose
// context has ended.
var errCallerGone = errors.New("mcpbroker: caller gone before the request was written")

// liveWriter refuses a frame's first write once ctx has ended; json.Encoder
// marshals the whole frame first and then writes it once, so nothing of a
// refused frame reaches the connection. Used under Client.writeMu.
type liveWriter struct {
	w     io.Writer
	ctx   context.Context
	wrote bool
}

func (g *liveWriter) Write(p []byte) (int, error) {
	if !g.wrote {
		if g.ctx.Err() != nil {
			return 0, errCallerGone
		}
		g.wrote = true
	}
	return g.w.Write(p)
}

func (c *Client) send(req request) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.enc.Encode(req)
}

func (c *Client) discard(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	delete(c.progress, id)
	c.mu.Unlock()
}

func (c *Client) readLoop(r io.Reader) {
	dec := json.NewDecoder(r)
	for {
		var resp response
		if err := dec.Decode(&resp); err != nil {
			c.fail(err)
			return
		}
		if resp.Progress != nil {
			// An intermediate progress frame: hand it to the call's sink and
			// keep the pending slot for the final frame. The sink runs on
			// this goroutine, so it must not block (mcp.WithProgress).
			c.mu.Lock()
			sink := c.progress[resp.ID]
			c.mu.Unlock()
			if sink != nil {
				sink(*resp.Progress)
			}
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[resp.ID]
		if ok {
			delete(c.pending, resp.ID)
		}
		delete(c.progress, resp.ID)
		c.mu.Unlock()
		if ok {
			ch <- resp // ch is buffered(1) and used once — never blocks
		}
	}
}

// fail marks the client closed (idempotent) and broadcasts via done so every
// waiter unblocks. Outstanding pending slots are abandoned — their waiters return
// through the done branch, and the map is GC'd with the Client.
func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	if err == nil || errors.Is(err, io.EOF) {
		c.closeErr = errClientClosed
	} else {
		c.closeErr = err
	}
	close(c.done)
}

func (c *Client) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeErr != nil {
		return c.closeErr
	}
	return errClientClosed
}
