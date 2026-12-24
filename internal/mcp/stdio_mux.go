package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
)

// Multiplexed stdio (docs/MCP-CONCURRENCY.md). A stdio server is sent several
// JSON-RPC requests at once unless its bundle entry says max_concurrent_calls:
// 1. Its transport keeps one dedicated reader that hands each response to the
// call whose id it carries, in whatever order they come back. A server that
// opted out keeps StdioTransport's one-call-at-a-time path.

// MaxConcurrentCallsLimit is the largest max_concurrent_calls a server may
// declare.
const MaxConcurrentCallsLimit = 16

// DefaultMaxConcurrentCalls is how many calls a stdio server is sent at once
// when its manifest entry omits max_concurrent_calls.
const DefaultMaxConcurrentCalls = 4

// EffectiveMaxConcurrentCalls resolves a stdio server's max_concurrent_calls
// (ServerDef.MaxConcurrentCalls) to the number of calls it is sent at once:
// omitted (0) is the default, 1 is the explicit opt-out to one call at a time,
// and nothing exceeds MaxConcurrentCallsLimit. Everything that depends on the
// value resolves it here, so "omitted" and "the default, spelled out" are the
// same server.
func EffectiveMaxConcurrentCalls(n int) int {
	if n <= 0 {
		return DefaultMaxConcurrentCalls
	}
	return min(n, MaxConcurrentCallsLimit)
}

// muxProgressBuffer is how many progress updates one call may have waiting.
// Progress is advisory: past it an update is dropped rather than letting one
// slow listener hold up the reader every call shares.
const muxProgressBuffer = 32

// stopReasonAbandoned is the reason of the notifications/cancelled sent for a
// call whose caller gave up (cancelled, or out of time).
const stopReasonAbandoned = "caller gave up waiting"

// muxStdioTransport runs several calls at once over one stdio subprocess.
//
// stderr is NOT attributed to a call: one pipe carries the output of every
// call in flight, and nothing on a line says whose it is. Its lines are logged
// for the connector alone (StdioTransport attributes them because it runs one
// call at a time).
type muxStdioTransport struct {
	// proc owns the subprocess and its pipes. Its own Call/Notify are never
	// used; proc.reader belongs to readLoop, and proc.writeLocked (with
	// proc.broken) to whoever holds writeMu.
	proc *StdioTransport
	// writeMu serialises whole request lines onto stdin.
	writeMu ctxMutex

	mu      sync.Mutex
	nextID  int
	pending map[int]*muxCall
	// abandoned holds the requests whose callers gave up and whose responses
	// have not arrived. The process may still be working on them (or be
	// wedged), so the first call to find the server otherwise idle restarts
	// it: the serial transport's rule for a cancelled call, without killing
	// the siblings. Each keeps its call's concurrency slot, because the
	// process is still doing the work the slot bounds (callSlot).
	abandoned map[int]*callSlot
	broken    bool
	killTimer *time.Timer

	readerDone chan struct{}
}

// callSlot is one call's place under max_concurrent_calls (Server.slots). It
// has one owner at a time: the call that took it, or, once that call is
// abandoned, the transport. sync.Once makes a second release harmless, since
// the owner's several reasons to let go can coincide.
type callSlot struct {
	slots chan struct{}
	once  sync.Once
	// handedOver is set by abandon and read by done, both on the call's own
	// goroutine.
	handedOver bool
}

// done ends the call's own use of the slot. A slot handed to the transport is
// not the call's to release.
func (c *callSlot) done() {
	if c != nil && !c.handedOver {
		c.release()
	}
}

func (c *callSlot) release() {
	if c != nil {
		c.once.Do(func() { <-c.slots })
	}
}

type callSlotKey struct{}

func withCallSlot(ctx context.Context, slot *callSlot) context.Context {
	if slot == nil {
		return ctx
	}
	return context.WithValue(ctx, callSlotKey{}, slot)
}

// muxCall is one request waiting for its response.
type muxCall struct {
	progress chan stdioResponse // nil when the caller does not listen
	done     chan muxResult     // buffered 1: delivery never blocks the reader
}

type muxResult struct {
	response stdioResponse
	err      error
}

func newMuxStdioTransport(proc *StdioTransport) *muxStdioTransport {
	t := &muxStdioTransport{
		proc:       proc,
		pending:    map[int]*muxCall{},
		abandoned:  map[int]*callSlot{},
		readerDone: make(chan struct{}),
	}
	go t.readLoop()
	return t
}

// readLoop is the transport's one stdout reader. It ends when the stream
// does, failing every call still in flight.
func (t *muxStdioTransport) readLoop() {
	defer close(t.readerDone)
	for {
		line, discarded, err := readCappedLine(t.proc.reader, stdioResponseCaptureCap)
		if err != nil {
			t.failAll(err, true)
			return
		}
		if discarded > 0 {
			t.failOversized(line, discarded)
			continue
		}
		var response stdioResponse
		if json.Unmarshal(line, &response) != nil {
			continue // a stray print on stdout
		}
		if len(response.Result) == 0 && len(response.Error) == 0 {
			if response.Method != "" {
				t.offerProgress(response)
			}
			continue
		}
		t.deliver(response.ID.IntValue, muxResult{response: response})
	}
}

// deliver hands a result to the call waiting under id. A response nobody
// waits for is a late answer to an abandoned call, whose slot it frees, or a
// stray: dropped.
func (t *muxStdioTransport) deliver(id int, res muxResult) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.abandoned[id].release()
	delete(t.abandoned, id)
	if c, ok := t.pending[id]; ok {
		delete(t.pending, id)
		c.done <- res
	}
}

// offerProgress offers a server notification to every listening call; each
// keeps only the ones carrying its own progress token (deliverProgress).
func (t *muxStdioTransport) offerProgress(n stdioResponse) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.pending {
		if c.progress == nil {
			continue
		}
		select {
		case c.progress <- n:
		default:
		}
	}
}

// breakLocked marks the transport unusable. No request is sent to this process
// again: the next call replaces it first. So the slots its abandoned requests
// hold are freed, or that next call could never get in.
func (t *muxStdioTransport) breakLocked() {
	t.broken = true
	for _, slot := range t.abandoned {
		slot.release()
	}
}

// failAll fails every call in flight with err. dead marks the transport
// unusable, so the next call restarts the server.
func (t *muxStdioTransport) failAll(err error, dead bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if dead {
		t.breakLocked()
	}
	for id, c := range t.pending {
		delete(t.pending, id)
		c.done <- muxResult{err: err}
	}
}

// failOversized fails the call an over-long response line answers. The id
// normally precedes the result, so it survives in the kept prefix; when it
// does not, the response cannot be attributed, and every call in flight is
// failed rather than leaving one of them to wait out its deadline. The process
// may still be working on all but one of them, so it is replaced.
func (t *muxStdioTransport) failOversized(prefix []byte, discarded int64) {
	err := fmt.Errorf("MCP stdio: response line exceeded %d bytes (%d bytes discarded) and was dropped — narrow the query or page the tool's results", stdioResponseCaptureCap, discarded)
	if id, ok := leadingResponseID(prefix); ok {
		t.deliver(id, muxResult{err: err})
		return
	}
	t.failAll(err, true)
}

// leadingResponseID reads the id of a truncated JSON-RPC message, when it
// comes before the member that was cut.
func leadingResponseID(prefix []byte) (int, bool) {
	dec := json.NewDecoder(bytes.NewReader(prefix))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, false
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, false
		}
		if key == "id" {
			var id JSONRPCID
			if dec.Decode(&id) != nil {
				return 0, false
			}
			return id.IntValue, id.IntValue > 0
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return 0, false
		}
	}
	return 0, false
}

// usable refuses a call on a transport whose process is gone or must be
// replaced. The refusal is marked not sent, so the server layer restarts the
// process and replays the call.
func (t *muxStdioTransport) usable() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.abandoned) > 0 && len(t.pending) == 0 {
		t.breakLocked()
	}
	if t.broken {
		return MarkNotSent(errTransportDesynced)
	}
	return nil
}

// reusable reports whether the process is healthy and has no work left over
// from a call that was given up on.
func (t *muxStdioTransport) reusable() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.broken && len(t.abandoned) == 0 && len(t.pending) == 0
}

func (t *muxStdioTransport) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if err := t.usable(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.nextID++
	id := t.nextID
	t.mu.Unlock()
	line, err := EncodeJSONLine(map[string]interface{}{
		jsonRPCFieldJSONRPC: jsonRPCVersion,
		"id":                id,
		"method":            method,
		"params":            params,
	})
	if err != nil {
		return nil, err
	}
	c := &muxCall{done: make(chan muxResult, 1)}
	if ProgressSink(ctx) != nil {
		c.progress = make(chan stdioResponse, muxProgressBuffer)
	}
	if err := t.send(ctx, id, c, line); err != nil {
		return nil, err
	}

	stop := StopSignal(ctx)
	for {
		select {
		case <-ctx.Done():
			slot, _ := ctx.Value(callSlotKey{}).(*callSlot)
			t.abandon(id, slot)
			return nil, ctx.Err()
		case <-stop:
			stop = nil
			go t.sendCancelled(ctx, id, StopReasonByUser)
		case n := <-c.progress:
			deliverProgress(ctx, n.Method, n.Params)
		case res := <-c.done:
			// The progress that came before the response is still queued.
			for len(c.progress) > 0 {
				n := <-c.progress
				deliverProgress(ctx, n.Method, n.Params)
			}
			return res.result()
		}
	}
}

func (r muxResult) result() (json.RawMessage, error) {
	if r.err != nil {
		return nil, r.err
	}
	if e := r.response.Error; len(e) > 0 && string(e) != nullString {
		rpcErr := &RPCError{}
		if err := rpcErr.UnmarshalJSON(e); err != nil {
			return nil, fmt.Errorf("MCP error (unparseable): %s", string(e))
		}
		return nil, rpcErr
	}
	return r.response.Result, nil
}

// send registers c under id and writes its request. On an error c is not
// registered; the error says whether the request may have been delivered.
func (t *muxStdioTransport) send(ctx context.Context, id int, c *muxCall, line []byte) error {
	if err := lockWithContext(ctx, &t.writeMu); err != nil {
		return MarkNotSent(fmt.Errorf("MCP stdio: request not sent; cancelled while another request was being written: %w", err))
	}
	defer t.writeMu.Unlock()
	// The send boundary: a call stopped or cancelled before it is never sent.
	if stoppedBeforeSend(ctx) {
		return ErrStoppedBeforeSend
	}
	if err := ctx.Err(); err != nil {
		return MarkNotSent(err)
	}
	// Registered before the write, so the reader can never see the response
	// first; and under the lock that broken is set under, so a stream that
	// ended is either seen here or fails this call too.
	t.mu.Lock()
	if t.broken {
		t.mu.Unlock()
		return MarkNotSent(errTransportDesynced)
	}
	t.pending[id] = c
	t.mu.Unlock()
	if err := t.proc.writeLocked(ctx, line); err != nil {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
		t.poison()
		return err
	}
	return nil
}

// poison retires the stream after a write that did not complete: part of a
// line may sit in the pipe, so nothing more can be written. Calls already in
// flight can still be answered; a process that neither answers nor exits
// within the close grace is killed, which ends the reader and fails them.
func (t *muxStdioTransport) poison() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.breakLocked()
	if t.killTimer == nil && t.proc.cmd.Process != nil {
		t.killTimer = time.AfterFunc(stdioCloseGrace, func() { _ = t.proc.cmd.Process.Kill() })
	}
}

// abandon gives up on a call: its response, if one still comes, is dropped,
// and the server is told to stop working on it. Until then the request keeps
// its slot, so the process never works on more than max_concurrent_calls.
//
// When every slot is held this way no call is left to notice, and none could
// get in to restart the process, so it is given up on here.
func (t *muxStdioTransport) abandon(id int, slot *callSlot) {
	t.mu.Lock()
	_, waiting := t.pending[id]
	if waiting {
		delete(t.pending, id)
		t.abandoned[id] = slot
		if slot != nil {
			slot.handedOver = true
			held := 0
			for _, s := range t.abandoned {
				if s != nil {
					held++
				}
			}
			if t.broken || held == cap(slot.slots) {
				t.breakLocked()
			}
		}
	}
	t.mu.Unlock()
	if waiting {
		go t.sendCancelled(context.Background(), id, stopReasonAbandoned)
	}
}

// sendCancelled sends notifications/cancelled for request id, best effort. It
// writes on its own goroutine and never poisons the stream: a process that
// has stopped reading holds only this goroutine, until it is restarted.
func (t *muxStdioTransport) sendCancelled(ctx context.Context, id int, reason string) {
	lockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopNotifyTimeout)
	defer cancel()
	if lockWithContext(lockCtx, &t.writeMu) != nil {
		return
	}
	defer t.writeMu.Unlock()
	if t.proc.broken {
		return
	}
	if _, err := t.proc.stdin.Write(append(cancelledNotification(id, reason), '\n')); err != nil {
		logging.From(ctx).Warn("MCP stdio: could not send the cancellation for request", "mcp_request_id", id, "err", err)
	}
}

func (t *muxStdioTransport) Notify(ctx context.Context, method string, params interface{}) error {
	line, err := EncodeJSONLine(map[string]interface{}{
		jsonRPCFieldJSONRPC: jsonRPCVersion,
		"method":            method,
		"params":            params,
	})
	if err != nil {
		return err
	}
	if err := lockWithContext(ctx, &t.writeMu); err != nil {
		return err
	}
	defer t.writeMu.Unlock()
	if err := t.usable(); err != nil {
		return errTransportDesynced
	}
	if err := t.proc.writeLocked(ctx, line); err != nil {
		t.poison()
		return err
	}
	return nil
}

// Close ends the subprocess and waits for the reader, so no call is left
// waiting on a transport that will never answer.
func (t *muxStdioTransport) Close() error {
	t.mu.Lock()
	t.breakLocked()
	if t.killTimer != nil {
		t.killTimer.Stop()
	}
	t.mu.Unlock()
	err := t.proc.Close()
	<-t.readerDone
	return err
}

// errServerRetired is the refusal of a server a reload or shutdown retired.
var errServerRetired = errors.New("was retired (removed by a reload or client shutdown)")
