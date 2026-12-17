package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// deadlineTransport records the deadline each tools/call carried.
type deadlineTransport struct {
	calls     int
	remaining time.Duration
	hasDL     bool
}

func (d *deadlineTransport) Call(ctx context.Context, _ string, _ interface{}) (json.RawMessage, error) {
	d.calls++
	var dl time.Time
	dl, d.hasDL = ctx.Deadline()
	if d.hasDL {
		d.remaining = time.Until(dl)
	}
	return json.RawMessage(`{"content":[{"type":"text","text":"ok"}]}`), nil
}

func (d *deadlineTransport) Notify(context.Context, string, interface{}) error { return nil }
func (d *deadlineTransport) Close() error                                      { return nil }

// TestCallTool_BudgetStartsAfterServerMutex pins that a WithCallTimeout budget
// starts once the call holds the server mutex: time queued behind another call
// on the same server is not charged to the call's own budget.
func TestCallTool_BudgetStartsAfterServerMutex(t *testing.T) {
	tr := &deadlineTransport{}
	srv := &Server{name: "openx_mcp", transport: tr}

	const budget = 2 * time.Second
	const held = 300 * time.Millisecond
	srv.mu.Lock()
	go func() {
		time.Sleep(held)
		srv.mu.Unlock()
	}()
	if _, err := srv.callTool(WithCallTimeout(context.Background(), budget), "ox_merge_deal_domains", nil); err != nil {
		t.Fatalf("callTool: %v", err)
	}
	if !tr.hasDL {
		t.Fatal("transport call carried no deadline; the budget was not applied")
	}
	// Started at lock acquisition: nearly the whole budget remains. Charged
	// from before the wait, it would be at most budget-held.
	if tr.remaining <= budget-held {
		t.Fatalf("remaining budget at the transport = %v; want > %v (budget must start after the mutex wait)", tr.remaining, budget-held)
	}
}

func TestCallTool_NoBudgetAddsNoDeadline(t *testing.T) {
	tr := &deadlineTransport{}
	srv := &Server{name: "openx_mcp", transport: tr}
	if _, err := srv.callTool(context.Background(), "ox_get_deal", nil); err != nil {
		t.Fatalf("callTool: %v", err)
	}
	if tr.hasDL {
		t.Fatalf("no WithCallTimeout budget, but the transport saw a deadline (%v left)", tr.remaining)
	}
	if got := WithCallTimeout(context.Background(), 0); got.Value(callTimeoutKey{}) != nil {
		t.Fatal("WithCallTimeout(0) must attach nothing")
	}
}

// TestCallTool_ExpiredWhileQueuedIsNotSent pins the fail-safe: a call whose
// caller deadline ran out while it waited for the server mutex never reaches
// the transport.
func TestCallTool_ExpiredWhileQueuedIsNotSent(t *testing.T) {
	tr := &deadlineTransport{}
	srv := &Server{name: "openx_mcp", transport: tr}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	srv.mu.Lock()
	go func() {
		time.Sleep(100 * time.Millisecond)
		srv.mu.Unlock()
	}()
	_, err := srv.callTool(WithCallTimeout(ctx, time.Minute), "ox_merge_deal_domains", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("callTool err = %v; want context.DeadlineExceeded", err)
	}
	if tr.calls != 0 {
		t.Fatalf("transport was called %d time(s) on an expired context", tr.calls)
	}
}

// TestHTTPTransport_HonorsLongerCallerDeadlineAndFallback pins the root fix for
// HTTP MCP servers (such as Explorer's 240s EXPLORER_API_MAX_SECONDS or long
// batch calls): a caller context carrying a deadline longer than the fallback
// defaultMCPHTTPTimeout runs to completion instead of being cut short by a
// fixed http.Client.Timeout, while a deadline-free context still gets the
// fallback timeout.
func TestHTTPTransport_HonorsLongerCallerDeadlineAndFallback(t *testing.T) {
	orig := defaultMCPHTTPTimeout
	defaultMCPHTTPTimeout = 40 * time.Millisecond
	t.Cleanup(func() { defaultMCPHTTPTimeout = orig })

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		select {
		case <-time.After(90 * time.Millisecond):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}},
			})
		case <-r.Context().Done():
		}
	}))
	defer ts.Close()

	tr := NewHTTPTransportWithHeaders(ts.URL, nil)

	// 1. No caller deadline -> fallback defaultMCPHTTPTimeout bounds the call.
	if _, err := tr.Call(context.Background(), "tools/call", map[string]any{"name": "search_emails"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline-free call err = %v; want context.DeadlineExceeded from fallback timeout", err)
	}

	// 2. Explicit WithCallTimeout longer than fallback -> runs past 40ms and succeeds.
	srv := &Server{name: "explorer", transport: tr}
	res, err := srv.callTool(WithCallTimeout(context.Background(), 500*time.Millisecond), "search_emails", nil)
	if err != nil {
		t.Fatalf("callTool with 500ms budget failed early: %v", err)
	}
	if len(res.Content) != 1 || res.Content[0].Text != "ok" {
		t.Fatalf("unexpected tool result: %+v", res)
	}
}
