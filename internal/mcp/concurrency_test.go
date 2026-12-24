package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
)

func TestCtxMutex_SharedExclusiveAndCancel(t *testing.T) {
	t.Parallel()
	var m ctxMutex
	bg := context.Background()
	for range 2 {
		if err := rlockWithContext(bg, &m); err != nil {
			t.Fatalf("two shared holders must coexist: %v", err)
		}
	}
	if m.TryLock() {
		t.Fatal("exclusive lock taken over shared holders")
	}
	// A waiting writer holds back a later reader; when it gives up, the
	// reader it was holding back gets in.
	writerCtx, giveUp := context.WithCancel(bg)
	writer := make(chan error, 1)
	go func() { writer <- lockWithContext(writerCtx, &m) }()
	waitFor(t, "the writer to queue", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return len(m.waiters) == 1 })
	reader := make(chan error, 1)
	go func() { reader <- rlockWithContext(bg, &m) }()
	waitFor(t, "the reader to queue behind it", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return len(m.waiters) == 2 })
	giveUp()
	if err := <-writer; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled writer = %v", err)
	}
	if err := <-reader; err != nil {
		t.Fatalf("reader = %v", err)
	}
	m.RUnlock()
	m.RUnlock()
	m.RUnlock()
	if !m.TryLock() {
		t.Fatal("lock not free after every release")
	}
	m.downgrade()
	if err := rlockWithContext(bg, &m); err != nil || m.TryLock() {
		t.Fatal("a downgraded lock must be shared")
	}
}

// TestCtxMutex_Stress races grants against cancellations: the lock must stay
// exclusive, and end up free with an empty queue.
func TestCtxMutex_Stress(t *testing.T) {
	t.Parallel()
	var m ctxMutex
	var readers, writers atomic.Int32
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range 300 {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration((g*i)%5)*20*time.Microsecond)
				if g%4 == 0 {
					if lockWithContext(ctx, &m) == nil {
						if writers.Add(1) != 1 || readers.Load() != 0 {
							t.Error("exclusive lock was shared")
						}
						writers.Add(-1)
						m.Unlock()
					}
				} else if rlockWithContext(ctx, &m) == nil {
					readers.Add(1)
					if writers.Load() != 0 {
						t.Error("shared lock held beside an exclusive one")
					}
					readers.Add(-1)
					m.RUnlock()
				}
				cancel()
			}
		})
	}
	wg.Wait()
	if !m.TryLock() || len(m.waiters) != 0 {
		t.Fatalf("lock leaked: %d waiters", len(m.waiters))
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// httpFixture is an HTTP MCP server whose tools/call runs handle.
func httpFixture(t *testing.T, handle func()) *Client {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		result := map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "tools": []any{}}
		switch req.Method {
		case "tools/call":
			handle()
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}
		case "initialize", "tools/list":
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(ts.Close)
	c := NewClient()
	if err := c.AddHTTPServerWithOptions(context.Background(), "h", ts.URL, HTTPServerOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestHTTPServer_CallsOverlap pins the shared lock: four slow calls to one
// HTTP server take about as long as one.
func TestHTTPServer_CallsOverlap(t *testing.T) {
	t.Parallel()
	const slow = time.Second
	c := httpFixture(t, func() { time.Sleep(slow) })
	start := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := c.CallToolOn(context.Background(), "h", "x", nil); err != nil {
				t.Errorf("call: %v", err)
			}
		})
	}
	wg.Wait()
	if took := time.Since(start); took > 2*slow+slow/2 {
		t.Fatalf("four 1s calls took %v; they ran one after another", took)
	}
}

// TestHTTPServer_CloseDrainsAndBlocksNewCalls pins the exclusive side: Close
// waits for calls in flight, a call queued behind it can still give up, and
// calls after it are refused as not sent.
func TestHTTPServer_CloseDrainsAndBlocksNewCalls(t *testing.T) {
	t.Parallel()
	entered, finish := make(chan struct{}, 8), make(chan struct{})
	c := httpFixture(t, func() { entered <- struct{}{}; <-finish })
	c.mu.RLock()
	server := c.servers["h"]
	c.mu.RUnlock()

	inFlight := make(chan error, 2)
	for range 2 {
		go func() { _, err := server.callTool(context.Background(), "x", nil); inFlight <- err }()
	}
	<-entered
	<-entered
	closed := make(chan struct{})
	go func() { defer close(closed); drainAndClose(server) }()
	waitFor(t, "the close to queue", func() bool {
		server.mu.mu.Lock()
		defer server.mu.mu.Unlock()
		return len(server.mu.waiters) == 1
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := server.callTool(ctx, "x", nil); !errors.Is(err, context.DeadlineExceeded) || !RequestNotSent(err) {
		t.Fatalf("call queued behind a close = %v, want a not-sent deadline error", err)
	}
	select {
	case <-closed:
		t.Fatal("close did not wait for the calls in flight")
	default:
	}
	close(finish)
	for range 2 {
		if err := <-inFlight; err != nil {
			t.Errorf("a call in flight at close failed: %v", err)
		}
	}
	<-closed
	if _, err := server.callTool(context.Background(), "x", nil); !errors.Is(err, errServerRetired) || !RequestNotSent(err) {
		t.Fatalf("call after close = %v, want retired and not sent", err)
	}
}

func startMux(t *testing.T, limit int) *Server {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	s, err := StartStdioServer(context.Background(), ServerDef{
		Name: "mux", Command: python, Args: []string{"testdata/mux_server.py"}, MaxConcurrentCalls: limit,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func muxText(ctx context.Context, s *Server, tool, text string) (string, error) {
	res, err := s.callTool(ctx, tool, map[string]any{"text": text})
	if err != nil {
		return "", err
	}
	return res.Content[0].Text, nil
}

// muxDirect makes a call past the server's slots, for a test that needs the
// fixture to act while every slot is taken.
func muxDirect(t *testing.T, mux *muxStdioTransport, tool, text string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := mux.Call(ctx, "tools/call", map[string]any{"name": tool, "arguments": map[string]any{"text": text}})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var res ToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	return res.Content[0].Text
}

type muxAnswer struct {
	text string
	err  error
}

func muxGo(ctx context.Context, s *Server, tool, text string) <-chan muxAnswer {
	out := make(chan muxAnswer, 1)
	go func() {
		got, err := muxText(ctx, s, tool, text)
		out <- muxAnswer{got, err}
	}()
	return out
}

func waitHeld(t *testing.T, s *Server, n int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%d held calls", n), func() bool {
		got, err := muxText(context.Background(), s, "held", "")
		return err == nil && got == fmt.Sprint(n)
	})
}

// TestMuxStdio_AnswersOutOfOrder frees held calls in the reverse of the order
// they were made: each must get its own answer.
func TestMuxStdio_AnswersOutOfOrder(t *testing.T) {
	t.Parallel()
	s := startMux(t, 8)
	bg := context.Background()
	calls := make([]<-chan muxAnswer, 0, 5)
	for i := range 5 {
		calls = append(calls, muxGo(bg, s, "hold", fmt.Sprint("call-", i)))
	}
	waitHeld(t, s, 5)
	for i := 4; i >= 0; i-- {
		want := fmt.Sprint("call-", i)
		if _, err := muxText(bg, s, "free", want); err != nil {
			t.Fatal(err)
		}
		if got := <-calls[i]; got.err != nil || got.text != want {
			t.Fatalf("call %d answered %+v, want %q", i, got, want)
		}
	}
}

// TestMuxStdio_BoundAndCancel checks the semaphore, that a caller waiting for
// a slot can give up without its request being sent, and that a cancelled
// call takes nothing down with it: the sibling is answered, the late answer
// is dropped, and the process is told.
func TestMuxStdio_BoundAndCancel(t *testing.T) {
	t.Parallel()
	s := startMux(t, 3)
	bg := context.Background()
	mux := s.transport.(*muxStdioTransport)
	sibling := muxGo(bg, s, "hold", "sibling")
	ctx, cancel := context.WithCancel(bg)
	doomed := muxGo(ctx, s, "hold", "doomed")
	waitHeld(t, s, 2)
	third := muxGo(bg, s, "hold", "third")
	waitFor(t, "every slot to fill", func() bool { return len(s.slots) == 3 })

	shortCtx, stop := context.WithTimeout(bg, 30*time.Millisecond)
	defer stop()
	if _, err := muxText(shortCtx, s, "held", ""); !errors.Is(err, context.DeadlineExceeded) || !RequestNotSent(err) {
		t.Fatalf("a fourth call = %v, want it to give up unsent", err)
	}

	cancel()
	if got := <-doomed; !errors.Is(got.err, context.Canceled) || RequestNotSent(got.err) {
		t.Fatalf("cancelled call = %+v, want cancelled and possibly delivered", got)
	}
	waitFor(t, "the cancellation to reach the server", func() bool {
		return muxDirect(t, mux, "cancels", "") != "[]"
	})
	if mux.reusable() {
		t.Error("a server still working on an abandoned call must not be reused")
	}
	for _, text := range []string{"doomed", "sibling", "third"} { // doomed's answer is now late
		muxDirect(t, mux, "free", text)
	}
	if got := <-sibling; got.err != nil || got.text != "sibling" {
		t.Fatalf("sibling = %+v", got)
	}
	if got := <-third; got.err != nil || got.text != "third" {
		t.Fatalf("third = %+v", got)
	}
	waitFor(t, "the late answer to be dropped", mux.reusable)
	if s.transport != Transport(mux) {
		t.Error("the cancelled call restarted the server under its siblings")
	}
}

// TestMuxStdio_AbandonedCallKeepsItsSlot pins the bound on what the PROCESS
// works on. With two slots, one call running and one cancelled but still being
// worked on, a third call waits until the cancelled one is answered or the
// process is replaced.
func TestMuxStdio_AbandonedCallKeepsItsSlot(t *testing.T) {
	t.Parallel()
	bg := context.Background()
	setup := func(t *testing.T) (s *Server, mux *muxStdioTransport, one, three <-chan muxAnswer, cancelOne func()) {
		s = startMux(t, 2)
		mux = s.transport.(*muxStdioTransport)
		oneCtx, cancelOne := context.WithCancel(bg)
		t.Cleanup(cancelOne)
		one = muxGo(oneCtx, s, "hold", "one")
		twoCtx, cancelTwo := context.WithCancel(bg)
		two := muxGo(twoCtx, s, "hold", "two")
		waitFor(t, "both calls to run", func() bool { return muxDirect(t, mux, "held", "") == "2" })
		cancelTwo()
		if got := <-two; !errors.Is(got.err, context.Canceled) {
			t.Fatalf("call two = %+v, want cancelled", got)
		}

		short, stop := context.WithTimeout(bg, 50*time.Millisecond)
		defer stop()
		if _, err := muxText(short, s, "hold", "early"); !errors.Is(err, context.DeadlineExceeded) || !RequestNotSent(err) {
			t.Fatalf("a call beside the running and the abandoned one = %v, want it to wait, unsent", err)
		}
		three = muxGo(bg, s, "held", "")
		select {
		case got := <-three:
			t.Fatalf("call three ran beside the running and the abandoned one: %+v", got)
		case <-time.After(50 * time.Millisecond):
		}
		return s, mux, one, three, cancelOne
	}
	answer := func(t *testing.T, c <-chan muxAnswer) muxAnswer {
		t.Helper()
		select {
		case got := <-c:
			return got
		case <-time.After(20 * time.Second):
			t.Fatal("the call is stuck")
			return muxAnswer{}
		}
	}
	noSlotsLeft := func(t *testing.T, s *Server) {
		t.Helper()
		waitFor(t, "every slot to be free", func() bool { return len(s.slots) == 0 })
	}

	t.Run("until its answer arrives", func(t *testing.T) {
		t.Parallel()
		s, mux, one, three, _ := setup(t)
		muxDirect(t, mux, "free", "two")
		if got := answer(t, three); got.err != nil || got.text != "1" {
			t.Fatalf("call three = %+v, want it to run beside call one alone", got)
		}
		muxDirect(t, mux, "free", "one")
		if got := answer(t, one); got.err != nil || got.text != "one" {
			t.Fatalf("call one = %+v", got)
		}
		if s.transport != Transport(mux) {
			t.Error("the process was replaced")
		}
		noSlotsLeft(t, s)
	})
	t.Run("until the process dies", func(t *testing.T) {
		t.Parallel()
		s, mux, one, three, _ := setup(t)
		if err := mux.proc.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if got := answer(t, one); got.err == nil || RequestNotSent(got.err) {
			t.Errorf("call one = %+v, want an outcome-unknown failure", got)
		}
		if got := answer(t, three); got.err != nil || got.text != "0" {
			t.Fatalf("call three = %+v, want it to run on a new process", got)
		}
		noSlotsLeft(t, s)
	})
	t.Run("until every slot is abandoned", func(t *testing.T) {
		t.Parallel()
		s, mux, one, three, cancelOne := setup(t)
		cancelOne()
		if got := answer(t, one); !errors.Is(got.err, context.Canceled) {
			t.Fatalf("call one = %+v, want cancelled", got)
		}
		if got := answer(t, three); got.err != nil || got.text != "0" {
			t.Fatalf("call three = %+v, want it to run on a new process", got)
		}
		if s.transport == Transport(mux) {
			t.Error("the process with nothing but abandoned calls was kept")
		}
		noSlotsLeft(t, s)
	})
	t.Run("until the server is closed", func(t *testing.T) {
		t.Parallel()
		s, mux, one, three, _ := setup(t)
		closed := make(chan error, 1)
		go func() { closed <- s.Close() }()
		muxDirect(t, mux, "free", "one") // Close waits for the running call
		if got := answer(t, one); got.err != nil {
			t.Errorf("call one = %+v, want its answer", got)
		}
		<-closed
		if got := answer(t, three); !errors.Is(got.err, errServerRetired) && got.err != nil {
			t.Errorf("call three = %+v, want it answered or refused as retired", got)
		}
		noSlotsLeft(t, s)
	})
}

// TestCallSlot_ReleasedOnce: a slot's release reasons can coincide, and only
// the first may give a place back.
func TestCallSlot_ReleasedOnce(t *testing.T) {
	t.Parallel()
	slots := make(chan struct{}, 2)
	slots <- struct{}{}
	slots <- struct{}{}
	slot := &callSlot{slots: slots}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(slot.release)
	}
	wg.Wait()
	slot.done()
	if len(slots) != 1 {
		t.Fatalf("%d slots taken, want 1: one release must free one slot", len(slots))
	}
}

// TestMuxStdio_CrashFailsEveryCall crashes the process under held calls: all
// of them fail as outcome-unknown, none hangs, and the server is restarted
// once for all of them.
func TestMuxStdio_CrashFailsEveryCall(t *testing.T) {
	t.Parallel()
	s := startMux(t, 8)
	dead := s.transport
	bg := context.Background()
	calls := make([]<-chan muxAnswer, 0, 5)
	for i := range 4 {
		calls = append(calls, muxGo(bg, s, "hold", fmt.Sprint(i)))
	}
	waitHeld(t, s, 4)
	calls = append(calls, muxGo(bg, s, "crash", ""))
	for i, c := range calls {
		select {
		case got := <-c:
			if got.err == nil || RequestNotSent(got.err) || !strings.Contains(got.err.Error(), "UNKNOWN") {
				t.Errorf("call %d = %+v, want an outcome-unknown failure", i, got)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("call %d is stuck after the crash", i)
		}
	}
	if s.transport == dead {
		t.Fatal("the server was not restarted")
	}
	if got, err := muxText(bg, s, "held", ""); err != nil || got != "0" {
		t.Fatalf("call after the restart = %q, %v", got, err)
	}
}

// TestMuxStdio_StderrIsNotAttributedToACall runs two calls that each write to
// stderr. Their lines are logged for the connector, with neither call's ids.
func TestMuxStdio_StderrIsNotAttributedToACall(t *testing.T) {
	var out lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(logging.NewHandler("json", &out, slog.LevelDebug)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	s := startMux(t, 4)
	a := muxGo(logging.WithTurn(t.Context(), "conv-a", "turn-a"), s, "log", "line of a")
	b := muxGo(logging.WithTurn(t.Context(), "conv-b", "turn-b"), s, "log", "line of b")
	waitHeld(t, s, 2)
	for _, text := range []string{"line of a", "line of b"} {
		if _, err := muxText(t.Context(), s, "free", text); err != nil {
			t.Fatal(err)
		}
	}
	if x, y := <-a, <-b; x.err != nil || y.err != nil {
		t.Fatalf("calls failed: %v %v", x.err, y.err)
	}
	found := map[string]bool{}
	waitFor(t, "both stderr lines", func() bool {
		for raw := range strings.Lines(out.String()) {
			var m map[string]any
			if json.Unmarshal([]byte(raw), &m) != nil || m["msg"] != logging.StderrLineMessage {
				continue
			}
			if m["connector"] != "mux" || m[logging.KeyConvID] != nil || m[logging.KeyTurnID] != nil {
				t.Fatalf("stderr line carries a call's ids: %v", m)
			}
			found[fmt.Sprint(m["line"])] = true
		}
		return found["line of a"] && found["line of b"]
	})
}

func TestEffectiveMaxConcurrentCalls(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]int{
		-1: DefaultMaxConcurrentCalls, 0: DefaultMaxConcurrentCalls, 1: 1, 2: 2,
		MaxConcurrentCallsLimit: MaxConcurrentCallsLimit, MaxConcurrentCallsLimit + 1: MaxConcurrentCallsLimit,
	} {
		if got := EffectiveMaxConcurrentCalls(n); got != want {
			t.Errorf("EffectiveMaxConcurrentCalls(%d) = %d, want %d", n, got, want)
		}
	}
}

// TestStdioServer_DefaultIsConcurrent pins that a server whose entry omits
// max_concurrent_calls works on four calls at once, and no more.
func TestStdioServer_DefaultIsConcurrent(t *testing.T) {
	t.Parallel()
	s := startMux(t, 0)
	mux, ok := s.transport.(*muxStdioTransport)
	if !ok || !s.concurrent || cap(s.slots) != 4 {
		t.Fatalf("transport %T, concurrent %v, %d slots; want the multiplexed transport with 4", s.transport, s.concurrent, cap(s.slots))
	}
	texts := []string{"a", "b", "c", "d"}
	calls := make([]<-chan muxAnswer, 0, len(texts))
	for _, text := range texts {
		calls = append(calls, muxGo(t.Context(), s, "hold", text))
	}
	waitFor(t, "four calls to be worked on at once", func() bool { return muxDirect(t, mux, "held", "") == "4" })

	shortCtx, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if _, err := muxText(shortCtx, s, "held", ""); !errors.Is(err, context.DeadlineExceeded) || !RequestNotSent(err) {
		t.Fatalf("a fifth call = %v, want it to give up unsent", err)
	}
	for i, text := range texts {
		muxDirect(t, mux, "free", text)
		if got := <-calls[i]; got.err != nil || got.text != text {
			t.Errorf("call %s answered %+v", text, got)
		}
	}
}

// TestStdioServer_OneStaysSerial pins the opt-out: max_concurrent_calls 1
// keeps the one-call-at-a-time transport and lock, so a second call is not
// sent while the first is being worked on.
func TestStdioServer_OneStaysSerial(t *testing.T) {
	t.Parallel()
	s := startMux(t, 1)
	if _, serial := s.transport.(*StdioTransport); !serial || s.concurrent || s.slots != nil {
		t.Fatalf("transport %T, concurrent %v, slots %v; want the serial transport", s.transport, s.concurrent, s.slots)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := muxGo(ctx, s, "hold", "first")
	waitFor(t, "the first call to take the server", func() bool {
		if s.mu.TryLock() {
			s.mu.Unlock()
			return false
		}
		return true
	})
	shortCtx, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if _, err := muxText(shortCtx, s, "held", ""); !errors.Is(err, context.DeadlineExceeded) || !RequestNotSent(err) {
		t.Errorf("a second call = %v, want it to give up unsent", err)
	}
	cancel()
	if got := <-first; !errors.Is(got.err, context.Canceled) {
		t.Errorf("first call = %+v, want cancelled", got)
	}
}

// TestReload_MaxConcurrentCalls pins what a reload makes of the key: omitted
// and the default spelled out are the same server, which keeps running, while
// a change to or from 1 restarts it with the other transport.
func TestReload_MaxConcurrentCalls(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	c := NewClient()
	t.Cleanup(func() { _ = c.Close() })
	def := ServerDef{Name: "mux", Command: python, Args: []string{"testdata/mux_server.py"}}
	if err := c.AddStdioServerDef(t.Context(), def); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		limit     int
		restarted bool
		slots     int
	}{{4, false, 4}, {0, false, 4}, {1, true, 0}, {1, false, 0}, {0, true, 4}} {
		def.MaxConcurrentCalls = step.limit
		before := c.servers["mux"]
		sum, err := c.Reload(t.Context(), []ServerDef{def})
		if err != nil {
			t.Fatal(err)
		}
		after := c.servers["mux"]
		if got := len(sum.Restarted) == 1; got != step.restarted || (after != before) != step.restarted {
			t.Errorf("reload to %d: %+v, want restarted=%v", step.limit, sum, step.restarted)
		}
		if cap(after.slots) != step.slots {
			t.Errorf("reload to %d: %d slots, want %d", step.limit, cap(after.slots), step.slots)
		}
	}
}

func TestLeadingResponseID(t *testing.T) {
	t.Parallel()
	for prefix, want := range map[string]int{
		`{"jsonrpc":"2.0","id":7,"result":{"content":[{"te`: 7,
		`{"id":3,"result":"aaaa`:                            3,
		`{"result":{"content":"aaaa`:                        0,
		`{"id":null,"result":"aa`:                           0,
		`garbage`:                                           0,
	} {
		if got, ok := leadingResponseID([]byte(prefix)); got != want || ok != (want > 0) {
			t.Errorf("%s: id = %d, %v; want %d", prefix, got, ok, want)
		}
	}
}

// TestAttachedServerOutlivesItsClient pins lease ownership: a Client that
// closes leaves an attached server running for the next one, and its queue
// wait is reported to the call that queued.
func TestAttachedServerOutlivesItsClient(t *testing.T) {
	t.Parallel()
	s := startMux(t, 1)
	first, second := NewClient(), NewClient()
	first.AttachServer(s)
	if _, err := first.CallToolOn(context.Background(), "mux", "held", nil); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := first.CallToolOn(context.Background(), "mux", "held", nil); err == nil {
		t.Error("a closed client still reaches the server")
	}
	second.AttachServer(s)
	s.mu.Lock()
	var waited atomic.Int64
	done := make(chan error, 1)
	go func() {
		_, err := second.CallToolOn(WithQueueWait(context.Background(), func(d time.Duration) { waited.Add(int64(d)) }), "mux", "held", nil)
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	s.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatalf("second client: %v", err)
	}
	if time.Duration(waited.Load()) < 10*time.Millisecond {
		t.Errorf("queue wait = %v, want the time the lock was held", time.Duration(waited.Load()))
	}
	if err := s.Ping(context.Background(), 5*time.Second); err != nil {
		t.Errorf("ping: %v", err)
	}
}
