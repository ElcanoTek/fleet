package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/netguard"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// aimedTransport sends requests for one host to another once it is aimed: a
// remote MCP server is initialized first, then goes away.
type aimedTransport struct {
	base http.RoundTripper
	from string
	to   atomic.Pointer[url.URL]
}

func (a *aimedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if to := a.to.Load(); to != nil && req.URL.Host == a.from {
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host, req.Host = to.Scheme, to.Host, ""
	}
	return a.base.RoundTrip(req)
}

// Every way an approved call can lose its other side, over real connections,
// for each kind of outbound call: nothing could be sent, so the call failed
// and the chat continues by itself, or it may have been received, so its
// outcome is unknown and nothing starts.
func TestApprovedCall_LostConnectionDecidesTheContinue(t *testing.T) {
	policy := agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal", "ops_send"}}
	h := newResumeHarness(t, policy, 30*time.Millisecond)

	var received atomic.Int32
	take := func(r *http.Request) { _, _ = io.Copy(io.Discard, r.Body); received.Add(1) }
	drop := func(_ http.ResponseWriter, r *http.Request) { take(r); panic(http.ErrAbortHandler) }
	serve := func(f http.HandlerFunc) string {
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	untrusted := httptest.NewTLSServer(http.HandlerFunc(drop))
	t.Cleanup(untrusted.Close)
	redirectTo := func(target string) string {
		return serve(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/two" {
				drop(w, r)
			}
			take(r)
			http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		})
	}
	const unsent, open = "failed", "unknown"
	for _, sc := range []struct {
		name, url, want string
		guarded         bool
		received        int32 // 0 for what never arrives
	}{
		{name: "refused port", url: gone.URL, want: unsent},
		{name: "unresolvable name", url: "http://nothing.invalid", want: unsent},
		{name: "unresolvable name, guarded", url: "http://nothing.invalid", guarded: true, want: unsent},
		{name: "blocked address", url: serve(drop), guarded: true, want: unsent},
		{name: "TLS failure", url: untrusted.URL, want: unsent},
		{name: "reads it, then closes", url: serve(drop), want: open, received: 1},
		{name: "502 after reading it", url: serve(func(w http.ResponseWriter, r *http.Request) {
			take(r)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}), want: open, received: 1},
		{name: "redirect, then closes", url: redirectTo("/two"), want: open, received: 1},
		{name: "redirect to a refused port", url: redirectTo(gone.URL), want: open, received: 1},
	} {
		dial := (&net.Dialer{}).DialContext
		if sc.guarded {
			dial = netguard.DialContext(&net.Dialer{}, netguard.IsBlockedIP, errors.New("that address is not allowed"))
		}
		client := func() *http.Client { return &http.Client{Transport: &http.Transport{DialContext: dial}} }
		for _, kind := range []struct {
			name  string
			tool  string
			setup func(t *testing.T)
		}{
			{"inline HTTP", resumeToolA, func(t *testing.T) {
				c := mcp.NewClient()
				if err := c.AddHTTPToolsOnServer("deals", []mcp.HTTPToolSpec{{Name: "update_deal", Method: http.MethodPost, URL: sc.url + "/deals", BodyTemplate: `{"id":"{deal_id}"}`}}, client()); err != nil {
					t.Fatal(err)
				}
				h.s.agent.(*resumeEngine).broker = agentcore.NewLocalMCPBroker(c)
			}},
			{"remote MCP", resumeToolA, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req struct {
						ID     json.RawMessage `json:"id"`
						Method string          `json:"method"`
					}
					_ = json.NewDecoder(r.Body).Decode(&req)
					result := `{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"deals","version":"1"}}`
					switch req.Method {
					case "tools/list":
						result = `{"tools":[{"name":"update_deal","inputSchema":{"type":"object"}}]}`
					case "notifications/initialized":
						w.WriteHeader(http.StatusAccepted)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":`+result+`}`)
				}))
				defer srv.Close()
				from, to := mustURL(t, srv.URL), mustURL(t, sc.url)
				aim := &aimedTransport{base: http.DefaultTransport, from: from.Host}
				c := mcp.NewClient()
				if err := c.AddHTTPServerWithOptions(t.Context(), "deals", srv.URL, mcp.HTTPServerOptions{HTTPClient: &http.Client{Transport: aim}}); err != nil {
					t.Fatal(err)
				}
				aim.base = client().Transport
				aim.to.Store(to)
				h.s.agent.(*resumeEngine).broker = agentcore.NewLocalMCPBroker(c)
			}},
			{"A2A", "mcp__a2a_ops_send", func(*testing.T) {
				c := mcp.NewClient()
				c.AddA2APeers([]mcp.A2APeerSpec{{Name: "ops", RPCURL: sc.url + "/a2a", MaxDepth: 3, AllowPrivate: !sc.guarded}})
				e := h.s.agent.(*resumeEngine)
				e.broker, e.catalog = agentcore.NewLocalMCPBroker(c), append(e.catalog, mcp.ServerTool{ServerName: mcp.A2AToolServerName, Tool: mcp.Tool{Name: "ops_send"}})
			}},
			{"probe_http", tools.ConnectorStudioToolName, func(*testing.T) {
				h.s.remoteMCP = remotemcp.NewService(newMemRemoteMCPStore(), remotemcp.Config{PublicBaseURL: "https://fleet.example.com", AllowInsecureHTTP: true, HTTPClient: client()})
			}},
		} {
			t.Run(kind.name+"/"+sc.name, func(t *testing.T) {
				kind.setup(t)
				want, arrives := sc.want, sc.received > 0
				args := `{"deal_id":"D1","message":"move the launch"}`
				if kind.tool == tools.ConnectorStudioToolName {
					// It only reads (GET), so a lost answer leaves nothing open.
					want = unsent
					args = `{"action":"probe_http","url":"` + sc.url + `/deals"}`
				}
				ctx := context.Background()
				conv := h.conversation()
				if _, err := h.s.store.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
					histEntry("user", "text", agent.TextContent{Text: "Go ahead."}),
					histEntry("assistant", "tool_call", agent.ToolCallContent{ID: "call_1", Name: kind.tool, Input: args}),
					histEntry("tool", "tool_result", agent.ToolResultContent{ID: "call_1", Name: kind.tool, Text: "APPROVAL_REQUIRED"}),
				}); err != nil {
					t.Fatal(err)
				}
				stager := &approvalStager{ctx: ctx, store: h.s.store, conversationID: conv.ID, userEmail: resumeTestUser, sink: discardSink{}}
				id, err := stager.Stage(kind.tool, "call_1", args)
				if err != nil {
					t.Fatal(err)
				}
				received.Store(0)
				if kind.tool == tools.ConnectorStudioToolName && sc.name == "502 after reading it" {
					t.Skip("a probe that got an answer succeeded")
				}
				out := h.resolve(conv.ID, id, true)
				if got := received.Load() > 0; got != arrives {
					t.Fatalf("the other side received it: %v, want %v", got, arrives)
				}
				row, err := h.s.store.GetApproval(ctx, resumeTestUser, id)
				if err != nil {
					t.Fatal(err)
				}
				if want == open {
					if out["execution_unknown"] != true || out["is_err"] != nil || out["resume"] == true || row.IsErr.Valid || row.ResumeState != "" {
						t.Fatalf("answer = %v, row %v, resume %q; want an unknown outcome and nothing started", out, row.IsErr, row.ResumeState)
					}
					select {
					case res := <-h.decisions:
						t.Fatalf("unexpected resume decision: %+v", res)
					case <-time.After(100 * time.Millisecond):
					}
					return
				}
				if out["is_err"] != true || out["execution_unknown"] != nil || !row.IsErr.Bool {
					t.Fatalf("answer = %v; want a failure, nothing was done", out)
				}
				if res := h.decision(); res.Input == nil {
					t.Fatalf("decision = %+v, want a continue turn", res)
				}
				h.idle(conv.ID)
			})
		}
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// The save's own lost answer leaves a connector that may exist; what failed
// before it, and what only read, leaves nothing. Read at the handlers, which
// also take secrets out of the text.
func TestConnectorSave_LostAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/down") {
			panic(http.ErrAbortHandler)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(vendor.Close)
	custom := tools.ConnectorStudioParams{Name: "acme", URL: vendor.URL, CustomTools: []tools.ConnectorStudioToolSpec{{Name: "list", Method: "GET", URL: vendor.URL + "/items"}}}
	secret := "sk-live-" + strings.Repeat("7", 24) //gitleaks:allow made-up test value
	for _, tc := range []struct {
		name    string
		saveErr error
		params  tools.ConnectorStudioParams
		connect bool
		text    string
		unknown bool
	}{
		{"custom connector, its save lost", fmt.Errorf("key %s: %w", secret, context.DeadlineExceeded), custom, false, "save custom connector: ", true},
		{"custom connector, its save refused", errors.New("name taken"), custom, false, "save custom connector: name taken", false},
		{"connect, the vendor never answered", nil, tools.ConnectorStudioParams{Name: "acme", URL: vendor.URL + "/down", AuthMode: "open"}, true, "connect MCP server: ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := &failingSaveStore{memRemoteMCPStore: newMemRemoteMCPStore(), err: tc.saveErr}
			s := &Server{store: newFakeChatStore(), remoteMCP: remotemcp.NewService(st, remotemcp.Config{
				PublicBaseURL: "https://fleet.example.com", AllowInsecureHTTP: true, HTTPClient: vendor.Client(), HTTPTimeout: time.Second,
			})}
			run := s.connectorStudioCreateCustom
			if tc.connect {
				run = s.connectorStudioConnectMCP
			}
			_, err := run(t.Context(), "alice@x.com", nil, tc.params)
			if err == nil || !strings.HasPrefix(err.Error(), tc.text) {
				t.Fatalf("err = %v, want %q", err, tc.text)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the text shows the secret: %v", err)
			}
			if got := mayHaveTakenEffect(localActionError(err)); got != tc.unknown {
				t.Errorf("may have taken effect = %v, want %v: %v", got, tc.unknown, err)
			}
		})
	}
}

// failingSaveStore answers every new row with err.
type failingSaveStore struct {
	*memRemoteMCPStore
	err error
}

func (s *failingSaveStore) CreateRemoteMCPServer(ctx context.Context, in store.RemoteMCPServerInput) (*store.RemoteMCPServer, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.memRemoteMCPStore.CreateRemoteMCPServer(ctx, in)
}
