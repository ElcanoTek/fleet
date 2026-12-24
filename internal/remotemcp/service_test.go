package remotemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/connstatus"
	"github.com/ElcanoTek/fleet/internal/mcpoauth"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/store"
)

// fakeStore is an in-memory tokenStore for exercising service orchestration
// without a database. It does not encrypt (the real encryption is covered by
// the store package tests); it focuses on the service's flow logic.
type fakeStore struct {
	servers map[string]*store.RemoteMCPServer
	tokens  map[string]store.RemoteMCPTokens
	flows   map[string]*store.OAuthFlowState
	// apiKeys: server id -> plaintext key (the real store seals it).
	apiKeys map[string]string
	nextID  int
	// shares: server id -> grantees ('*' or emails), mirroring the real table.
	shares map[string][]string
	// prefs: email -> connector-pref map, mirroring user_connector_prefs.
	prefs map[string]map[string]store.ConnectorPref
	// prefsErr, when set, makes ListConnectorPrefs fail (a DB blip).
	prefsErr error
	// clientSecret is what LoadServerSecrets unseals ("" = public client,
	// the default for every test that doesn't care).
	clientSecret string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		servers: map[string]*store.RemoteMCPServer{},
		tokens:  map[string]store.RemoteMCPTokens{},
		flows:   map[string]*store.OAuthFlowState{},
		apiKeys: map[string]string{},
	}
}

func (f *fakeStore) RemoteMCPEncryptionEnabled() bool { return true }

func (f *fakeStore) CreateRemoteMCPServer(_ context.Context, in store.RemoteMCPServerInput) (*store.RemoteMCPServer, error) {
	f.nextID++
	id := "srv-" + string(rune('a'+f.nextID))
	account, err := store.CanonicalRemoteMCPAccount(in.Account)
	if err != nil {
		return nil, err
	}
	isDefault := true
	for _, other := range f.servers {
		if other.UserEmail == strings.ToLower(in.UserEmail) && other.Name == in.Name {
			if other.Account == account {
				return nil, store.ErrRemoteMCPSeatExists
			}
			if other.IsDefault {
				isDefault = false
			}
		}
	}
	srv := &store.RemoteMCPServer{
		ID: id, UserEmail: strings.ToLower(in.UserEmail), Name: in.Name, Account: account, IsDefault: isDefault, URL: in.URL, Resource: in.Resource,
		Transport: in.Transport, Status: in.Status,
		Issuer: in.Issuer, AuthorizationEndpoint: in.AuthorizationEndpoint, TokenEndpoint: in.TokenEndpoint,
		RegistrationEndpoint: in.RegistrationEndpoint, RevocationEndpoint: in.RevocationEndpoint,
		Scopes: in.Scopes, AuthMethods: in.AuthMethods, ClientID: in.ClientID,
		AuthKind: in.AuthKind, APIKeyHeader: in.APIKeyHeader, APIKeyQuery: in.APIKeyQuery, APIKeyPrefix: in.APIKeyPrefix,
	}
	if srv.Status == "" {
		srv.Status = store.RemoteMCPStatusLoginRequired
	}
	if in.APIKey != "" {
		f.apiKeys[id] = in.APIKey
	}
	f.servers[id] = srv
	cp := *srv
	return &cp, nil
}

func (f *fakeStore) GetRemoteMCPServer(_ context.Context, email, id string) (*store.RemoteMCPServer, error) {
	s, ok := f.servers[id]
	if !ok || !pgtext.SameEmail(s.UserEmail, email) {
		return nil, store.ErrRemoteMCPNotFound
	}
	cp := *s
	return &cp, nil
}

func (f *fakeStore) ListRemoteMCPServers(_ context.Context, email string) ([]store.RemoteMCPServer, error) {
	var out []store.RemoteMCPServer
	for _, s := range f.servers {
		if pgtext.SameEmail(s.UserEmail, email) {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (f *fakeStore) DeleteRemoteMCPServer(_ context.Context, email, id string) error {
	s, ok := f.servers[id]
	if !ok || !pgtext.SameEmail(s.UserEmail, email) {
		return store.ErrRemoteMCPNotFound
	}
	delete(f.servers, id)
	delete(f.tokens, id)
	return nil
}

func (f *fakeStore) LoadServerSecrets(_ context.Context, _ *store.RemoteMCPServer) (string, string, error) {
	return f.clientSecret, "", nil
}

func (f *fakeStore) GetRemoteMCPAPIKey(_ context.Context, srv *store.RemoteMCPServer) (string, error) {
	if _, ok := f.servers[srv.ID]; !ok {
		return "", store.ErrRemoteMCPNotFound
	}
	return f.apiKeys[srv.ID], nil
}

func (f *fakeStore) SetRemoteMCPDefaultSeat(_ context.Context, email, id string) error {
	srv, ok := f.servers[id]
	if !ok || srv.UserEmail != email {
		return store.ErrRemoteMCPNotFound
	}
	for _, other := range f.servers {
		if other.UserEmail == email && other.Name == srv.Name {
			other.IsDefault = other.ID == id
		}
	}
	return nil
}

func (f *fakeStore) RenameRemoteMCPAccount(_ context.Context, email, id, label string) error {
	srv, ok := f.servers[id]
	if !ok || srv.UserEmail != email {
		return store.ErrRemoteMCPNotFound
	}
	account, err := store.CanonicalRemoteMCPAccount(label)
	if err != nil {
		return err
	}
	srv.Account = account
	return nil
}

func (f *fakeStore) SetRemoteMCPStatus(_ context.Context, email, id, status string, detail connstatus.Detail) error {
	srv, ok := f.servers[id]
	if !ok || srv.UserEmail != strings.ToLower(email) {
		return store.ErrRemoteMCPNotFound
	}
	srv.Status, srv.StatusDetail = status, detail.String()
	return nil
}

func (f *fakeStore) SetRemoteMCPAPIKey(_ context.Context, email, id, apiKey string) error {
	s, ok := f.servers[id]
	if !ok || !pgtext.SameEmail(s.UserEmail, email) {
		return store.ErrRemoteMCPNotFound
	}
	if s.AuthKind != store.RemoteMCPAuthAPIKey {
		return errors.New("this connection does not use an API key")
	}
	f.apiKeys[id] = apiKey
	s.Status = store.RemoteMCPStatusConnected
	return nil
}

func (f *fakeStore) GetOAuthTokens(_ context.Context, srv *store.RemoteMCPServer) (*store.RemoteMCPTokens, error) {
	t, ok := f.tokens[srv.ID]
	if !ok {
		return nil, store.ErrRemoteMCPNeedsReauth
	}
	cp := t
	return &cp, nil
}

func (f *fakeStore) ClearOAuthTokens(_ context.Context, email, id string) error {
	srv, ok := f.servers[id]
	if !ok || srv.UserEmail != email {
		return store.ErrRemoteMCPNotFound
	}
	delete(f.tokens, id)
	srv.Status = store.RemoteMCPStatusNeedsReauth
	srv.StatusDetail = "signed out — reconnect to use"
	return nil
}

func (f *fakeStore) StoreOAuthTokens(_ context.Context, srv *store.RemoteMCPServer, t store.RemoteMCPTokens) error {
	f.tokens[srv.ID] = t
	if s := f.servers[srv.ID]; s != nil {
		s.Status = store.RemoteMCPStatusConnected
	}
	return nil
}

func (f *fakeStore) EnsureFreshToken(ctx context.Context, srv *store.RemoteMCPServer, margin int64, fn store.RefreshFunc) (string, error) {
	t, ok := f.tokens[srv.ID]
	if !ok || t.RefreshToken == "" {
		return "", store.ErrRemoteMCPNeedsReauth
	}
	if t.AccessToken != "" && t.ExpiresAt != 0 && t.ExpiresAt-time.Now().Unix() > margin {
		return t.AccessToken, nil
	}
	return f.refresh(ctx, srv, t, fn)
}

func (f *fakeStore) ReplaceRejectedToken(ctx context.Context, srv *store.RemoteMCPServer, _ int64, rejected string, fn store.RefreshFunc) (string, error) {
	t, ok := f.tokens[srv.ID]
	if s := f.servers[srv.ID]; !ok || s == nil || s.Status == store.RemoteMCPStatusNeedsReauth {
		return "", store.ErrRemoteMCPNeedsReauth
	}
	if t.AccessToken != rejected {
		return t.AccessToken, nil
	}
	return f.refresh(ctx, srv, t, fn)
}

func (f *fakeStore) refresh(ctx context.Context, srv *store.RemoteMCPServer, t store.RemoteMCPTokens, fn store.RefreshFunc) (string, error) {
	res, err := fn(ctx, t)
	if err != nil {
		return "", err
	}
	if res.NeedReauth {
		if s := f.servers[srv.ID]; s != nil {
			s.Status = store.RemoteMCPStatusNeedsReauth
			if !res.ReauthDetail.IsZero() {
				s.StatusDetail = res.ReauthDetail.String()
			}
		}
		return "", store.ErrRemoteMCPNeedsReauth
	}
	f.tokens[srv.ID] = res.Tokens
	return res.Tokens.AccessToken, nil
}

func (f *fakeStore) ShareRemoteMCPServer(_ context.Context, owner, id, grantee string) error {
	srv, ok := f.servers[id]
	if !ok || srv.UserEmail != owner {
		return store.ErrRemoteMCPNotFound
	}
	if f.shares == nil {
		f.shares = map[string][]string{}
	}
	f.shares[id] = append(f.shares[id], grantee)
	return nil
}

func (f *fakeStore) UnshareRemoteMCPServer(_ context.Context, owner, id, grantee string) error {
	srv, ok := f.servers[id]
	if !ok || srv.UserEmail != owner {
		return store.ErrRemoteMCPNotFound
	}
	out := f.shares[id][:0]
	found := false
	for _, g := range f.shares[id] {
		if g == grantee {
			found = true
			continue
		}
		out = append(out, g)
	}
	if !found {
		return store.ErrRemoteMCPNotFound
	}
	f.shares[id] = out
	return nil
}

func (f *fakeStore) ListRemoteMCPSharesByOwner(_ context.Context, owner string) (map[string][]string, error) {
	out := map[string][]string{}
	for id, gs := range f.shares {
		if srv, ok := f.servers[id]; ok && srv.UserEmail == owner {
			out[id] = append([]string{}, gs...)
		}
	}
	return out, nil
}

func (f *fakeStore) sharedWith(email string) []*store.RemoteMCPServer {
	var out []*store.RemoteMCPServer
	for id, gs := range f.shares {
		srv, ok := f.servers[id]
		if !ok || srv.UserEmail == email {
			continue
		}
		for _, g := range gs {
			if g == email || g == store.GranteeEveryone {
				out = append(out, srv)
				break
			}
		}
	}
	return out
}

func (f *fakeStore) ListRemoteMCPServersSharedWith(_ context.Context, email string) ([]store.RemoteMCPServer, error) {
	shared := f.sharedWith(email)
	out := make([]store.RemoteMCPServer, 0, len(shared))
	for _, srv := range shared {
		out = append(out, *srv)
	}
	return out, nil
}

func (f *fakeStore) GetRemoteMCPServerForUse(_ context.Context, email, id string) (*store.RemoteMCPServer, error) {
	srv, ok := f.servers[id]
	if !ok {
		return nil, store.ErrRemoteMCPNotFound
	}
	if srv.UserEmail == email {
		cp := *srv
		return &cp, nil
	}
	for _, s2 := range f.sharedWith(email) {
		if s2.ID == id {
			cp := *s2
			return &cp, nil
		}
	}
	return nil, store.ErrRemoteMCPNotFound
}

func (f *fakeStore) ListConnectorPrefs(_ context.Context, email string) (map[string]store.ConnectorPref, error) {
	if f.prefsErr != nil {
		return nil, f.prefsErr
	}
	return f.prefs[strings.ToLower(email)], nil
}

func (f *fakeStore) BeginOAuthFlow(_ context.Context, state, serverID, email, verifier string, _ time.Duration) error {
	f.flows[state] = &store.OAuthFlowState{ServerID: serverID, UserEmail: strings.ToLower(email), CodeVerifier: verifier}
	return nil
}

func (f *fakeStore) ConsumeOAuthFlow(_ context.Context, state string) (*store.OAuthFlowState, error) {
	fl, ok := f.flows[state]
	if !ok {
		return nil, store.ErrOAuthFlowNotFound
	}
	delete(f.flows, state) // single-use
	return fl, nil
}

// oauthTestServer is an MCP server + authorization server in one httptest server.
func oauthTestServer(t *testing.T, refreshBehavior string) *httptest.Server {
	return newOAuthTestServer(t, refreshBehavior, "/mcp", nil)
}

// newOAuthTestServer is oauthTestServer with two knobs: prmResourcePath is what
// the protected-resource metadata declares as `resource`, relative to the
// origin ("" = the bare origin, as Slack's server does), and sawResource, when
// non-nil, receives the `resource` form field of every token request.
func newOAuthTestServer(t *testing.T, refreshBehavior, prmResourcePath string, sawResource *string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	base := srv.URL
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              base + prmResourcePath,
			"authorization_servers": []string{base},
			"scopes_supported":      []string{"mcp:read"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                           base,
			"authorization_endpoint":           base + "/authorize",
			"token_endpoint":                   base + "/token",
			"registration_endpoint":            base + "/register",
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "dyn-client"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if sawResource != nil {
			*sawResource = r.Form.Get("resource")
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-init", "refresh_token": "rt-init", "token_type": "Bearer", "expires_in": 1})
		case "refresh_token":
			switch refreshBehavior {
			case "rotate":
			case "narrow_scope":
				// Models an AS that GRANTED less than fleet requested: asking to
				// refresh the wider requested scope is refused, omitting scope
				// (RFC 6749 §6: "identical to the scope originally granted") works.
				if r.Form.Get("scope") != "" {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_scope"})
					return
				}
			default:
				// Any other behavior is an RFC 6749 §5.2 error code to emit.
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": refreshBehavior})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-refreshed", "refresh_token": "rt-rotated", "token_type": "Bearer", "expires_in": 3600})
		}
	})
	return srv
}

func newTestService(t *testing.T, fs *fakeStore, srv *httptest.Server) *Service {
	t.Helper()
	svc := &Service{
		store:      fs,
		cfg:        Config{PublicBaseURL: "https://fleet.example.com", AllowInsecureHTTP: true},
		httpClient: srv.Client(), // bypass SSRF guard for loopback httptest
	}
	svc.cfg.withDefaults()
	return svc
}

func TestServiceAddAuthorizeComplete(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	if server.ClientID != "dyn-client" {
		t.Errorf("client_id = %q (expected DCR result)", server.ClientID)
	}
	if server.URL != srv.URL+"/mcp" {
		t.Errorf("server URL = %q", server.URL)
	}

	authURL, err := svc.Authorize(ctx, "u@x.com", server.ID)
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if !strings.Contains(authURL, "code_challenge_method=S256") || !strings.Contains(authURL, "resource=") {
		t.Errorf("auth URL missing PKCE/resource: %s", authURL)
	}
	// Exactly one flow stored.
	if len(fs.flows) != 1 {
		t.Fatalf("expected 1 flow, got %d", len(fs.flows))
	}
	var state string
	for k := range fs.flows {
		state = k
	}

	// Wrong user must be rejected.
	if _, err := svc.Complete(ctx, "attacker@x.com", state, "code"); err == nil {
		t.Error("Complete accepted a mismatched user")
	}

	// Re-create the flow (the rejected attempt consumed it).
	authURL, _ = svc.Authorize(ctx, "u@x.com", server.ID)
	_ = authURL
	for k := range fs.flows {
		state = k
	}
	done, err := svc.Complete(ctx, "u@x.com", state, "code-123")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if done.Status != store.RemoteMCPStatusConnected {
		t.Errorf("status = %q", done.Status)
	}
	if fs.tokens[server.ID].AccessToken != "at-init" {
		t.Errorf("stored access token = %q", fs.tokens[server.ID].AccessToken)
	}
}

// The OAuth flow completes only for the account that began it. Two
// addresses strings.EqualFold calls the same (σ and ς; a KELVIN SIGN and k)
// are two accounts; the initiator in other capitals is still the initiator.
func TestCompleteMatchesOnlyTheInitiatingAccount(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	begin := func(email string) (serverID, state string) {
		t.Helper()
		server, _, err := svc.AddServer(ctx, AddServerInput{Email: email, Name: "acme", URL: srv.URL + "/mcp"})
		if err != nil {
			t.Fatalf("AddServer %s: %v", email, err)
		}
		before := map[string]bool{}
		for k := range fs.flows {
			before[k] = true
		}
		if _, err := svc.Authorize(ctx, email, server.ID); err != nil {
			t.Fatalf("Authorize %s: %v", email, err)
		}
		for k := range fs.flows {
			if !before[k] {
				return server.ID, k
			}
		}
		t.Fatalf("Authorize %s stored no flow", email)
		return "", ""
	}

	for _, c := range []struct{ initiator, completer string }{
		{"σ@x.com", "ς@x.com"},
		{"kate@x.com", "Kate@x.com"},
	} {
		_, state := begin(c.initiator)
		if _, err := svc.Complete(ctx, c.completer, state, "code"); !errors.Is(err, ErrCallbackUserMismatch) {
			t.Errorf("%q completing the flow %q began: err %v, want ErrCallbackUserMismatch", c.completer, c.initiator, err)
		}
	}

	serverID, state := begin("mate@x.com")
	done, err := svc.Complete(ctx, "Mate@X.com", state, "code-123")
	if err != nil {
		t.Fatalf("the initiator in capitals could not complete: %v", err)
	}
	if done.ID != serverID || done.Status != store.RemoteMCPStatusConnected {
		t.Errorf("completed server = %s %q, want %s connected", done.ID, done.Status, serverID)
	}
}

// A code exchange that fails says which connection and which token endpoint
// it was, beside the failure itself: chat-server logs those, never the
// failure's text (which can quote the authorization code).
func TestCompleteNamesTheFailedExchange(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()
	server, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "code already redeemed"})
	}))
	t.Cleanup(refusing.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	for _, tc := range []struct {
		name, endpoint, oauthCode string
	}{
		{"refused", refusing.URL + "/token", "invalid_grant"},
		{"unreachable", closed.URL + "/token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs.servers[server.ID].TokenEndpoint = tc.endpoint
			if _, err := svc.Authorize(ctx, "u@x.com", server.ID); err != nil {
				t.Fatalf("Authorize: %v", err)
			}
			var state string
			for k := range fs.flows {
				state = k
			}
			_, err := svc.Complete(ctx, "u@x.com", state, "code-1")
			var exchange *CodeExchangeError
			if !errors.As(err, &exchange) {
				t.Fatalf("err %v, want a *CodeExchangeError", err)
			}
			endpoint, _ := url.Parse(tc.endpoint)
			if want := endpoint.Hostname(); exchange.ServerID != server.ID || exchange.EndpointHost != want {
				t.Errorf("exchange error names %s at %s, want %s at %s", exchange.ServerID, exchange.EndpointHost, server.ID, want)
			}
			if !strings.HasPrefix(err.Error(), "exchange authorization code: ") {
				t.Errorf("err text %q lost its prefix", err)
			}
			var refusal *mcpoauth.OAuthError
			if got := errors.As(err, &refusal); got != (tc.oauthCode != "") || (got && refusal.Code != tc.oauthCode) {
				t.Errorf("OAuthError %v in %v, want code %q", refusal, err, tc.oauthCode)
			}
		})
	}
}

// mcpProbeServer is a minimal streamable-HTTP MCP server for the add-time
// validation probe: it answers initialize and tools/list (toolCount tools),
// accepts notifications, and — when keyHeader is set — rejects any request
// whose keyHeader value is not in validKeys with a 401, which is how a vendor
// rejects a bad API key. It also records whether any OAuth discovery path
// (/.well-known/*) was ever requested.
func mcpProbeServer(t *testing.T, toolCount int, keyHeader string, validKeys map[string]bool, sawDiscovery *bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ".well-known") {
			*sawDiscovery = true
			http.NotFound(w, r)
			return
		}
		if keyHeader != "" && !validKeys[r.Header.Get(keyHeader)] {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.ID == nil {
			// A notification (notifications/initialized) — acknowledge, no body.
			w.WriteHeader(http.StatusAccepted)
			return
		}
		resp := map[string]any{"jsonrpc": "2.0", "id": *req.ID}
		switch req.Method {
		case "initialize":
			resp["result"] = map[string]any{"protocolVersion": "2024-11-05"}
		case "tools/list":
			tools := make([]map[string]any, toolCount)
			for i := range tools {
				tools[i] = map[string]any{"name": fmt.Sprintf("tool_%d", i), "description": "test tool"}
			}
			resp["result"] = map[string]any{"tools": tools}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
}

func TestServiceAddOpenServerProbesWithoutOAuthDiscovery(t *testing.T) {
	fs := newFakeStore()
	sawDiscovery := false
	srv := mcpProbeServer(t, 3, "", nil, &sawDiscovery)
	defer srv.Close()
	svc := newTestService(t, fs, srv)

	server, toolCount, err := svc.AddServer(context.Background(), AddServerInput{
		Email: "u@x.com", Name: "aws-knowledge", URL: srv.URL, AuthMode: "open",
	})
	if err != nil {
		t.Fatalf("AddServer(open): %v", err)
	}
	if sawDiscovery {
		t.Fatal("open server add ran OAuth discovery; the probe must be a plain MCP handshake")
	}
	if server.Status != store.RemoteMCPStatusConnected || server.Issuer != "" {
		t.Errorf("open server = %+v, want connected without an OAuth issuer", server)
	}
	if toolCount.ToolCount != 3 {
		t.Errorf("probed tool count = %d, want 3", toolCount.ToolCount)
	}
	bearer, err := svc.AcquireTokenByID(context.Background(), "u@x.com", server.ID)
	if err != nil || bearer != "" {
		t.Errorf("AcquireTokenByID(open) = %q, %v; want empty bearer, nil", bearer, err)
	}

	// A server that doesn't answer the handshake never becomes a connection.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not an MCP server", http.StatusNotFound)
	}))
	defer dead.Close()
	if _, _, err := svc.AddServer(context.Background(), AddServerInput{
		Email: "u@x.com", Name: "dead", URL: dead.URL, AuthMode: "open",
	}); err == nil {
		t.Error("AddServer(open) stored a server that failed the validation handshake")
	}
}

func TestServiceAddAPIKeyServerValidatesKey(t *testing.T) {
	fs := newFakeStore()
	sawDiscovery := false
	srv := mcpProbeServer(t, 5, "X-API-Key", map[string]bool{"sk-live-123": true, "sk-live-456": true}, &sawDiscovery)
	defer srv.Close()
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	// Missing key is rejected before anything is stored.
	if _, _, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "zapier", URL: srv.URL, AuthMode: "api_key",
	}); err == nil {
		t.Fatal("AddServer(api_key) accepted an empty key")
	}
	// A reserved / malformed header name is rejected.
	for _, h := range []string{"Host", "Content-Length", "X Bad Header", "X-Key\r\nEvil: 1"} {
		if _, _, err := svc.AddServer(ctx, AddServerInput{
			Email: "u@x.com", Name: "zapier", URL: srv.URL, AuthMode: "api_key", APIKey: "sk-1", APIKeyHeader: h,
		}); err == nil {
			t.Errorf("AddServer(api_key) accepted header %q", h)
		}
	}
	// A key with control characters can never be sent as a header value.
	if _, _, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "zapier", URL: srv.URL, AuthMode: "api_key", APIKey: "sk\r\nEvil: 1",
	}); err == nil {
		t.Error("AddServer(api_key) accepted a key with CRLF")
	}
	// A key the server rejects fails the add with an actionable error and
	// stores nothing — the whole point of the validation handshake.
	if _, _, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "zapier", URL: srv.URL, AuthMode: "api_key",
		APIKey: "sk-wrong", APIKeyHeader: "X-API-Key",
	}); err == nil || !strings.Contains(err.Error(), "did not accept this API key") {
		t.Fatalf("AddServer(api_key, wrong key) = %v; want key-rejected error", err)
	}
	if len(fs.servers) != 0 {
		t.Fatalf("a rejected key stored %d server(s); want none", len(fs.servers))
	}

	server, toolCount, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "zapier", URL: srv.URL, AuthMode: "api_key",
		APIKey: "sk-live-123", APIKeyHeader: "X-API-Key",
	})
	if err != nil {
		t.Fatalf("AddServer(api_key): %v", err)
	}
	if sawDiscovery {
		t.Fatal("api_key add ran OAuth discovery; the probe must be a plain MCP handshake")
	}
	if server.Status != store.RemoteMCPStatusConnected || server.AuthKind != store.RemoteMCPAuthAPIKey {
		t.Errorf("api_key server = %+v, want connected with auth_kind api_key", server)
	}
	if server.APIKeyHeader != "X-API-Key" {
		t.Errorf("api_key header = %q", server.APIKeyHeader)
	}
	if toolCount.ToolCount != 5 {
		t.Errorf("probed tool count = %d, want 5", toolCount.ToolCount)
	}

	// The run loop's credential path returns the key itself.
	cred, err := svc.AcquireTokenByID(ctx, "u@x.com", server.ID)
	if err != nil || cred != "sk-live-123" {
		t.Errorf("AcquireTokenByID(api_key) = %q, %v; want the key, nil", cred, err)
	}

	// Rotation validates the NEW key first: a rejected key leaves the stored
	// key untouched; an accepted one replaces it. Owner-scoped throughout.
	if _, err := svc.SetAPIKey(ctx, "u@x.com", server.ID, "sk-wrong"); err == nil ||
		!strings.Contains(err.Error(), "previous key is unchanged") {
		t.Fatalf("SetAPIKey(wrong key) = %v; want key-rejected error", err)
	}
	if cred, _ := svc.AcquireTokenByID(ctx, "u@x.com", server.ID); cred != "sk-live-123" {
		t.Errorf("stored key after rejected rotation = %q, want the original", cred)
	}
	rotatedCount, err := svc.SetAPIKey(ctx, "u@x.com", server.ID, "sk-live-456")
	if err != nil {
		t.Fatalf("SetAPIKey: %v", err)
	}
	if rotatedCount.ToolCount != 5 {
		t.Errorf("rotation tool count = %d, want 5", rotatedCount.ToolCount)
	}
	if cred, _ := svc.AcquireTokenByID(ctx, "u@x.com", server.ID); cred != "sk-live-456" {
		t.Errorf("rotated key = %q", cred)
	}
	if _, err := svc.SetAPIKey(ctx, "other@x.com", server.ID, "steal"); !errors.Is(err, store.ErrRemoteMCPNotFound) {
		t.Errorf("SetAPIKey by non-owner = %v, want not-found", err)
	}
	if _, err := svc.SetAPIKey(ctx, "u@x.com", server.ID, ""); err == nil {
		t.Error("SetAPIKey accepted an empty key")
	}
}

func TestServiceAcquireTokenRefreshes(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server := connectAndStale(t, svc, fs, srv)
	bearer, err := svc.AcquireToken(ctx, server)
	if err != nil {
		t.Fatalf("AcquireToken: %v", err)
	}
	if bearer != "at-refreshed" {
		t.Errorf("bearer = %q, want refreshed token", bearer)
	}
}

func TestServiceAcquireTokenNeedsReauth(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "invalid_grant")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server := connectAndStale(t, svc, fs, srv)
	_, err := svc.AcquireToken(ctx, server)
	if err == nil {
		t.Fatal("expected needs-reauth error")
	}
	server, _ = svc.store.GetRemoteMCPServer(ctx, "u@x.com", server.ID)
	if server.Status != store.RemoteMCPStatusNeedsReauth {
		t.Errorf("status = %q, want needs_reauth", server.Status)
	}
}

// A grantee's call that finds the owner's bearer refused renews or retires the
// OWNER's row, whatever the stored expiry says.
func TestServiceReplacesARejectedCredential(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		wantErr   bool
		wantState string
	}{
		{"rotate", false, store.RemoteMCPStatusConnected},
		{"invalid_grant", true, store.RemoteMCPStatusNeedsReauth},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			fs := newFakeStore()
			srv := oauthTestServer(t, tc.mode)
			svc := newTestService(t, fs, srv)
			ctx := context.Background()
			server := connectAndStale(t, svc, fs, srv)
			tok := fs.tokens[server.ID]
			tok.ExpiresAt = time.Now().Add(time.Hour).Unix() // looks fresh
			fs.tokens[server.ID] = tok
			if _, err := svc.RenewRejectedCredential(ctx, "mate@x.com", server.ID, tok.AccessToken); !errors.Is(err, store.ErrRemoteMCPNotFound) {
				t.Fatalf("a stranger renewed the connection: %v", err)
			}
			if err := svc.ShareServer(ctx, "u@x.com", server.ID, "mate@x.com"); err != nil {
				t.Fatal(err)
			}

			got, err := svc.RenewRejectedCredential(ctx, "mate@x.com", server.ID, tok.AccessToken)
			if tc.wantErr != (err != nil) || (err == nil && (got == "" || got == tok.AccessToken)) {
				t.Fatalf("renew = %q, %v", got, err)
			}
			if state := fs.servers[server.ID].Status; state != tc.wantState {
				t.Fatalf("status = %s, want %s", state, tc.wantState)
			}
			if tc.wantErr {
				return
			}
			detail := connstatus.Detailf("refused twice")
			if _, err := svc.RetireRejectedCredential(ctx, "mate@x.com", server.ID, got, detail); !errors.Is(err, store.ErrRemoteMCPNeedsReauth) {
				t.Fatalf("retire: %v", err)
			}
			if row := fs.servers[server.ID]; row.Status != store.RemoteMCPStatusNeedsReauth || row.StatusDetail != detail.String() {
				t.Fatalf("row = %s %q", row.Status, row.StatusDetail)
			}
		})
	}
}

// Sharing (#443 follow-up): shared servers resolve for the grantee's runs with
// owner attribution, an own-name collision wins over a shared server, and the
// token minted for a shared server is the OWNER's.
func TestResolverIncludesSharedServers(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	// Owner connects a server, then shares it with mate.
	owned, _, _ := svc.AddServer(ctx, AddServerInput{Email: "owner@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	authURL, _ := svc.Authorize(ctx, "owner@x.com", owned.ID)
	_ = authURL
	var state string
	for k := range fs.flows {
		state = k
	}
	if _, err := svc.Complete(ctx, "owner@x.com", state, "c"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if err := svc.ShareServer(ctx, "owner@x.com", owned.ID, "mate@x.com"); err != nil {
		t.Fatalf("share: %v", err)
	}

	conns, err := svc.ConnectedServersForUser(ctx, "mate@x.com")
	if err != nil {
		t.Fatalf("connected for mate: %v", err)
	}
	if len(conns) != 1 || conns[0].Name != "acme" || conns[0].Owner != "owner@x.com" {
		t.Fatalf("mate should see the shared server with owner attribution, got %+v", conns)
	}

	// The grantee can mint a token — it is the owner's token, brokered host-side.
	bearer, err := svc.AcquireTokenByID(ctx, "mate@x.com", owned.ID)
	if err != nil {
		t.Fatalf("acquire via share: %v", err)
	}
	if bearer == "" {
		t.Fatal("empty bearer")
	}
	// An ungranted user cannot.
	if _, err := svc.AcquireTokenByID(ctx, "other@x.com", owned.ID); err == nil {
		t.Error("ungranted user acquired a token")
	}

	// Name collision: mate's OWN server named acme wins; the shared one is skipped.
	mates, _, _ := svc.AddServer(ctx, AddServerInput{Email: "mate@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	authURL, _ = svc.Authorize(ctx, "mate@x.com", mates.ID)
	_ = authURL
	for k := range fs.flows {
		state = k
	}
	if _, err := svc.Complete(ctx, "mate@x.com", state, "c"); err != nil {
		t.Fatalf("Complete mate: %v", err)
	}
	conns, _ = svc.ConnectedServersForUser(ctx, "mate@x.com")
	if len(conns) != 1 || conns[0].ID != mates.ID || conns[0].Owner != "" {
		t.Fatalf("own server must win the name collision, got %+v", conns)
	}
}

// TestResolverFailsClosedWhenPrefsUnreadable: with the connector prefs
// unreadable the resolver cannot know which servers the user switched OFF, so
// it mounts none this run (and does not fail the run). The old fallback kept
// the default — enabled — and mounted every connected server through a DB blip.
func TestResolverFailsClosedWhenPrefsUnreadable(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	owned, _, _ := svc.AddServer(ctx, AddServerInput{Email: "owner@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	if _, err := svc.Authorize(ctx, "owner@x.com", owned.ID); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	var state string
	for k := range fs.flows {
		state = k
	}
	if _, err := svc.Complete(ctx, "owner@x.com", state, "c"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	conns, err := svc.ConnectedServersForUser(ctx, "owner@x.com")
	if err != nil || len(conns) != 1 {
		t.Fatalf("baseline: conns=%+v err=%v", conns, err)
	}

	fs.prefsErr = errors.New("connection reset by peer")
	conns, err = svc.ConnectedServersForUser(ctx, "owner@x.com")
	if err != nil {
		t.Fatalf("a prefs read failure must not fail the run: %v", err)
	}
	if len(conns) != 0 {
		t.Fatalf("prefs unreadable: want no remote connectors mounted, got %+v", conns)
	}
}

// Seats (#988): the resolver returns every connected seat under a name with
// its label and default flag, and shadows a shared seat only by its exact
// (name, account) registration — a shared "acme/work" coexists with the
// grantee's own unlabeled "acme".
func TestResolverReturnsSeatsAndShadowsBySeat(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()
	complete := func(email string, id string) {
		t.Helper()
		if _, err := svc.Authorize(ctx, email, id); err != nil {
			t.Fatalf("authorize: %v", err)
		}
		var state string
		for k := range fs.flows {
			state = k
		}
		if _, err := svc.Complete(ctx, email, state, "c"); err != nil {
			t.Fatalf("complete: %v", err)
		}
	}

	plain, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	work, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "acme", Account: "Work", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("add labeled: %v", err)
	}
	if _, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "acme", Account: "no spaces?", URL: srv.URL + "/mcp"}); !errors.Is(err, store.ErrRemoteMCPAccountInvalid) {
		t.Fatalf("bad label err = %v", err)
	}
	complete("u@x.com", plain.ID)
	complete("u@x.com", work.ID)

	conns, err := svc.ConnectedServersForUser(ctx, "u@x.com")
	if err != nil || len(conns) != 2 {
		t.Fatalf("connected = %+v, err %v", conns, err)
	}
	byID := map[string]agent.RemoteMCPConn{}
	for _, c := range conns {
		byID[c.ID] = c
	}
	if c := byID[plain.ID]; c.Account != "" || !c.Default {
		t.Fatalf("unlabeled seat = %+v, want default", c)
	}
	if c := byID[work.ID]; c.Account != "work" || c.Default {
		t.Fatalf("labeled seat = %+v, want work non-default", c)
	}
	if err := svc.SetDefaultSeat(ctx, "u@x.com", work.ID); err != nil {
		t.Fatalf("set default: %v", err)
	}
	conns, _ = svc.ConnectedServersForUser(ctx, "u@x.com")
	for _, c := range conns {
		if (c.ID == work.ID) != c.Default {
			t.Fatalf("default did not move to work: %+v", conns)
		}
	}

	// Owner shares only the work seat with mate, who owns an unlabeled acme.
	if err := svc.ShareServer(ctx, "u@x.com", work.ID, "mate@x.com"); err != nil {
		t.Fatalf("share: %v", err)
	}
	mine, _, _ := svc.AddServer(ctx, AddServerInput{Email: "mate@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	complete("mate@x.com", mine.ID)
	conns, _ = svc.ConnectedServersForUser(ctx, "mate@x.com")
	if len(conns) != 2 {
		t.Fatalf("mate should see own acme + shared acme/work, got %+v", conns)
	}
	for _, c := range conns {
		switch c.ID {
		case mine.ID:
			if c.Owner != "" || !c.Default {
				t.Fatalf("mate's own seat = %+v, want own default", c)
			}
		case work.ID:
			if c.Owner != "u@x.com" || c.Default {
				t.Fatalf("shared seat = %+v, want owner-attributed and NOT default under a name mate owns", c)
			}
		default:
			t.Fatalf("unexpected conn %+v", c)
		}
	}
}

// SignOut ends the authorization but keeps the registration: tokens gone,
// status needs_reauth, server row (and its client credentials) intact. Only
// OAuth connections can sign out — an api_key connection's key IS its
// registration, so the action is rejected.
func TestSignOutKeepsRegistration(t *testing.T) {
	fs := newFakeStore()
	as := oauthTestServer(t, "")
	svc := newTestService(t, fs, as)
	ctx := context.Background()
	const email = "user@elcano.com"

	srv, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: email, Name: "acme", URL: as.URL + "/mcp", AuthKind: "oauth",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := fs.StoreOAuthTokens(ctx, srv, store.RemoteMCPTokens{AccessToken: "at", RefreshToken: "rt"}); err != nil {
		t.Fatalf("tokens: %v", err)
	}

	if err := svc.SignOut(ctx, email, srv.ID); err != nil {
		t.Fatalf("SignOut: %v", err)
	}
	got, err := fs.GetRemoteMCPServer(ctx, email, srv.ID)
	if err != nil {
		t.Fatalf("server deleted by sign out: %v", err)
	}
	if got.Status != store.RemoteMCPStatusNeedsReauth {
		t.Errorf("status = %q, want needs_reauth", got.Status)
	}
	if _, terr := fs.GetOAuthTokens(ctx, got); terr == nil {
		t.Error("tokens survived sign out")
	}

	key, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: email, Name: "keyed", URL: as.URL + "/mcp", AuthKind: "api_key",
	})
	if err != nil {
		t.Fatalf("create api_key: %v", err)
	}
	if err := svc.SignOut(ctx, email, key.ID); err == nil {
		t.Error("SignOut on api_key connection must be rejected")
	}
}

// Query-authenticated vendors (Browserbase's ?browserbaseApiKey=…): the key is
// attached by the transport per-request — accepted by the vendor, absent from
// the stored URL, and never sent as a header.
func TestAddServerAPIKeyQueryParam(t *testing.T) {
	var sawHeaderKey bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-BB-Key") != "" || strings.Contains(r.Header.Get("Authorization"), "bb-live") {
			sawHeaderKey = true
		}
		if r.URL.Query().Get("browserbaseApiKey") != "bb-live-123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		resp := map[string]any{"jsonrpc": "2.0", "id": *req.ID}
		switch req.Method {
		case "initialize":
			resp["result"] = map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "stagehand-api", "version": "0"},
			}
		case "tools/list":
			resp["result"] = map[string]any{"tools": []map[string]any{
				{"name": "browserbase_navigate", "inputSchema": map[string]any{"type": "object"}},
				{"name": "browserbase_screenshot", "inputSchema": map[string]any{"type": "object"}},
			}}
		default:
			resp["result"] = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)

	fs := newFakeStore()
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	// header+query together is a config contradiction — reject.
	if _, _, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "browserbase", URL: srv.URL, AuthMode: "api_key",
		APIKey: "bb-live-123", APIKeyHeader: "X-BB-Key", APIKeyQuery: "browserbaseApiKey",
	}); err == nil {
		t.Fatal("AddServer accepted header+query api key config")
	}
	// Malformed parameter names never reach a request line.
	for _, q := range []string{"bad name", "k=v", "a&b", "x?y"} {
		if _, _, err := svc.AddServer(ctx, AddServerInput{
			Email: "u@x.com", Name: "browserbase", URL: srv.URL, AuthMode: "api_key",
			APIKey: "bb-live-123", APIKeyQuery: q,
		}); err == nil {
			t.Errorf("AddServer accepted query param name %q", q)
		}
	}
	// A wrong key fails the validation probe and stores nothing.
	if _, _, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "browserbase", URL: srv.URL, AuthMode: "api_key",
		APIKey: "bb-wrong", APIKeyQuery: "browserbaseApiKey",
	}); err == nil || !strings.Contains(err.Error(), "did not accept this API key") {
		t.Fatalf("wrong key: err = %v, want key-rejected", err)
	}
	if len(fs.servers) != 0 {
		t.Fatalf("rejected key stored %d server(s)", len(fs.servers))
	}

	server, toolCount, err := svc.AddServer(ctx, AddServerInput{
		Email: "u@x.com", Name: "browserbase", URL: srv.URL, AuthMode: "api_key",
		APIKey: "bb-live-123", APIKeyQuery: "browserbaseApiKey",
	})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	if toolCount.ToolCount != 2 {
		t.Errorf("toolCount = %d, want 2", toolCount.ToolCount)
	}
	if server.Status != store.RemoteMCPStatusConnected {
		t.Errorf("status = %q, want connected", server.Status)
	}
	if strings.Contains(server.URL, "bb-live-123") || strings.Contains(server.URL, "browserbaseApiKey") {
		t.Errorf("stored URL carries the credential: %q", server.URL)
	}
	if server.APIKeyQuery != "browserbaseApiKey" {
		t.Errorf("APIKeyQuery = %q", server.APIKeyQuery)
	}
	if sawHeaderKey {
		t.Error("the key leaked into a request header")
	}
}

// expireStoredAccessToken marks the server's access token already expired so
// the next AcquireToken must refresh. Prefer this over sleeping out expires_in:
// the default RefreshMargin is 5m, so a 1s token is already inside the window,
// but mutating ExpiresAt makes the test's intent (stale token) independent of
// that default and of wall-clock time.
func expireStoredAccessToken(t *testing.T, fs *fakeStore, serverID string) {
	t.Helper()
	tok, ok := fs.tokens[serverID]
	if !ok {
		t.Fatalf("no tokens stored for %s", serverID)
	}
	tok.ExpiresAt = 1
	fs.tokens[serverID] = tok
}

// connectAndStale drives Add → Authorize → Complete against the fake AS and
// expires the access token, leaving the server one AcquireToken away from a
// refresh. Returns the reloaded server row.
func connectAndStale(t *testing.T, svc *Service, fs *fakeStore, srv *httptest.Server) *store.RemoteMCPServer {
	t.Helper()
	ctx := context.Background()
	server, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "acme", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	if _, err := svc.Authorize(ctx, "u@x.com", server.ID); err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	var state string
	for k := range fs.flows {
		state = k
	}
	if _, err := svc.Complete(ctx, "u@x.com", state, "c"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	expireStoredAccessToken(t, fs, server.ID)
	server, _ = svc.store.GetRemoteMCPServer(ctx, "u@x.com", server.ID)
	return server
}

// invalid_client on refresh means the authorization server no longer recognizes
// our client registration. Re-issuing the same refresh can never succeed, so the
// connection must land in needs_reauth — where the UI offers a reconnect that
// re-runs registration — instead of returning the same opaque error on every run
// forever.
func TestServiceAcquireTokenInvalidClientNeedsReauth(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "invalid_client")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server := connectAndStale(t, svc, fs, srv)
	if _, err := svc.AcquireToken(ctx, server); !errors.Is(err, store.ErrRemoteMCPNeedsReauth) {
		t.Fatalf("AcquireToken = %v, want ErrRemoteMCPNeedsReauth", err)
	}
	server, _ = svc.store.GetRemoteMCPServer(ctx, "u@x.com", server.ID)
	if server.Status != store.RemoteMCPStatusNeedsReauth {
		t.Errorf("status = %q, want needs_reauth", server.Status)
	}
	// The reason names the client, not a made-up expiry.
	if !strings.Contains(server.StatusDetail, "no longer recognizes this client") {
		t.Errorf("status detail = %q, want it to name the client registration", server.StatusDetail)
	}
}

// A 5xx at the token endpoint is transient: the connection must stay connected
// and be retried, NOT be pushed into needs_reauth (which would make a blip cost
// the user a manual reconnect).
func TestServiceAcquireTokenTransientErrorKeepsConnection(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "temporarily_unavailable")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server := connectAndStale(t, svc, fs, srv)
	if _, err := svc.AcquireToken(ctx, server); err == nil {
		t.Fatal("expected a transient refresh error")
	} else if errors.Is(err, store.ErrRemoteMCPNeedsReauth) {
		t.Fatalf("transient failure was treated as terminal: %v", err)
	}
	server, _ = svc.store.GetRemoteMCPServer(ctx, "u@x.com", server.ID)
	if server.Status == store.RemoteMCPStatusNeedsReauth {
		t.Error("a transient refresh failure must not force a reconnect")
	}
}

// End-to-end for the scope fallback: an AS that granted a narrower scope than
// fleet requested refuses a refresh carrying the requested scope. Refresh drops
// the parameter and retries, so the connection keeps working instead of wedging.
func TestServiceAcquireTokenRecoversFromNarrowedScope(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "narrow_scope")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server := connectAndStale(t, svc, fs, srv)
	if server.Scopes == "" {
		t.Fatal("fixture precondition: server has no requested scopes, so the fallback is untested")
	}
	bearer, err := svc.AcquireToken(ctx, server)
	if err != nil {
		t.Fatalf("AcquireToken: %v", err)
	}
	if bearer != "at-refreshed" {
		t.Errorf("bearer = %q, want at-refreshed", bearer)
	}
	server, _ = svc.store.GetRemoteMCPServer(ctx, "u@x.com", server.ID)
	if server.Status == store.RemoteMCPStatusNeedsReauth {
		t.Error("a recoverable narrowed scope must not force a reconnect")
	}
}

// The #1124 secret-observer contract: every runtime-acquired credential — the
// stored refresh token about to ride a token-endpoint request, the rotated
// access/refresh pair, the returned bearer, an unsealed api_key — is offered to
// the observer at acquisition time, so the credential-owning broker can
// register it for literal redaction (mcpbroker.RegisterSecretLiteral) before
// the credential is used anywhere an error string could echo it.
func TestServiceSecretObserverSeesRuntimeCredentials(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	var mu sync.Mutex
	seen := map[string]bool{}
	svc.SetSecretObserver(func(_ string, _ bool, secrets ...string) {
		mu.Lock()
		defer mu.Unlock()
		for _, secret := range secrets {
			if secret == "" {
				t.Error("observer must never receive an empty value")
			}
			seen[secret] = true
		}
	})

	// OAuth path: the stale access token forces a refresh through the real
	// refreshFunc, which rotates rt-init → (at-refreshed, rt-rotated). The
	// unsealed client secret rides the same token request, so it must be
	// registered too.
	fs.clientSecret = "cs-unsealed-fixture"
	server := connectAndStale(t, svc, fs, srv)
	bearer, err := svc.AcquireTokenByID(ctx, "u@x.com", server.ID)
	if err != nil || bearer != "at-refreshed" {
		t.Fatalf("AcquireTokenByID = %q, %v; want at-refreshed", bearer, err)
	}
	mu.Lock()
	for _, want := range []string{"rt-init", "at-refreshed", "rt-rotated", "cs-unsealed-fixture"} {
		if !seen[want] {
			t.Errorf("observer never saw %q", want)
		}
	}
	mu.Unlock()

	// api_key path: the unsealed key is registered the same way.
	keyed, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: "u@x.com", Name: "keyed", URL: srv.URL + "/mcp", AuthKind: "api_key",
	})
	if err != nil {
		t.Fatalf("create api_key server: %v", err)
	}
	if err := fs.SetRemoteMCPAPIKey(ctx, "u@x.com", keyed.ID, "sk-unsealed-fixture-key"); err != nil {
		t.Fatalf("set api key: %v", err)
	}
	cred, err := svc.AcquireTokenByID(ctx, "u@x.com", keyed.ID)
	if err != nil || cred != "sk-unsealed-fixture-key" {
		t.Fatalf("AcquireTokenByID(api_key) = %q, %v", cred, err)
	}
	mu.Lock()
	if !seen["sk-unsealed-fixture-key"] {
		t.Error("observer never saw the unsealed api_key")
	}
	mu.Unlock()
}

// With no observer registered every acquisition path must behave exactly as
// before — noteSecrets is a no-op, not a nil-dereference.
func TestServiceNoSecretObserverIsHarmless(t *testing.T) {
	fs := newFakeStore()
	srv := oauthTestServer(t, "rotate")
	svc := newTestService(t, fs, srv)

	server := connectAndStale(t, svc, fs, srv)
	bearer, err := svc.AcquireTokenByID(context.Background(), "u@x.com", server.ID)
	if err != nil || bearer != "at-refreshed" {
		t.Fatalf("AcquireTokenByID = %q, %v; want at-refreshed", bearer, err)
	}
}

// manualClientTestServer is an MCP resource server + authorization server with
// NO dynamic client registration — the GitHub shape (#1006). authMethods is
// what its metadata advertises as token_endpoint_auth_methods_supported; nil
// omits the field, which RFC 8414 §2 defines as client_secret_basic.
func manualClientTestServer(t *testing.T, authMethods []string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	base := srv.URL
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              base + "/mcp",
			"authorization_servers": []string{base},
			"scopes_supported":      []string{"repo"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		meta := map[string]any{
			"issuer":                           base,
			"authorization_endpoint":           base + "/authorize",
			"token_endpoint":                   base + "/token",
			"code_challenge_methods_supported": []string{"S256"},
		}
		if authMethods != nil {
			meta["token_endpoint_auth_methods_supported"] = authMethods
		}
		_ = json.NewEncoder(w).Encode(meta)
	})
	return srv
}

// TestServiceAddManualClientWithoutSecret locks the add-time guard that turned
// the GitHub failure in #1006 into an actionable error: a manual client_id
// with no secret is refused unless the AS advertises public clients ("none").
// Before it, the add succeeded, the user completed the consent screen, and
// the exchange failed with a message the relay flattened to
// "authorization_failed".
func TestServiceAddManualClientWithoutSecret(t *testing.T) {
	cases := []struct {
		name        string
		authMethods []string
		secret      string
		wantErr     error
	}{
		{"metadata omits auth methods (RFC 8414 default = basic) → secret required", nil, "", ErrClientSecretRequired},
		{"metadata lists only secret-based methods → secret required", []string{"client_secret_post", "client_secret_basic"}, "", ErrClientSecretRequired},
		{"metadata lists none → public client allowed", []string{"none", "client_secret_basic"}, "", nil},
		{"secret supplied → allowed regardless of metadata", nil, "shh", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeStore()
			srv := manualClientTestServer(t, tc.authMethods)
			svc := newTestService(t, fs, srv)
			server, _, err := svc.AddServer(context.Background(), AddServerInput{
				Email: "u@x.com", Name: "gh", URL: srv.URL + "/mcp",
				ClientID: "Iv1.manual", ClientSecret: tc.secret,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("AddServer err = %v, want %v", err, tc.wantErr)
				}
				if len(fs.servers) != 0 {
					t.Fatalf("a refused add must leave no row behind, got %d", len(fs.servers))
				}
				return
			}
			if err != nil {
				t.Fatalf("AddServer: %v", err)
			}
			if server.ClientID != "Iv1.manual" || server.Status != store.RemoteMCPStatusLoginRequired {
				t.Fatalf("server = %+v, want the manual client stored and awaiting login", server)
			}
		})
	}
}

// Without a manual client_id the DCR-less AS still yields the older, distinct
// error — the two guards must not shadow each other.
func TestServiceAddManualClientRequiredStillWinsWithoutClientID(t *testing.T) {
	fs := newFakeStore()
	srv := manualClientTestServer(t, nil)
	svc := newTestService(t, fs, srv)
	_, _, err := svc.AddServer(context.Background(), AddServerInput{Email: "u@x.com", Name: "gh", URL: srv.URL + "/mcp"})
	if !errors.Is(err, ErrManualClientRequired) {
		t.Fatalf("err = %v, want ErrManualClientRequired", err)
	}
}

// TestServiceAddKeepsTypedEndpointWhenPRMDeclaresOrigin: Slack's PRM declares
// `resource: https://mcp.slack.com` — the bare origin — while its MCP endpoint
// is /mcp, and the origin root answers every request with a redirect the
// SSRF-safe client refuses. Adopting the declared value as the CONNECTION URL
// authorized cleanly and then failed every mount (#1006). The typed endpoint
// must stay the connection URL; the PRM value is kept as the RFC 8707
// indicator and is what the authorize URL and the token request carry.
func TestServiceAddKeepsTypedEndpointWhenPRMDeclaresOrigin(t *testing.T) {
	fs := newFakeStore()
	var sawResource string
	srv := newOAuthTestServer(t, "rotate", "", &sawResource) // PRM resource = origin
	svc := newTestService(t, fs, srv)
	ctx := context.Background()

	server, _, err := svc.AddServer(ctx, AddServerInput{Email: "u@x.com", Name: "slack", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	if server.URL != srv.URL+"/mcp" {
		t.Fatalf("connection URL = %q, want the typed endpoint %q (the PRM's origin must not replace it)", server.URL, srv.URL+"/mcp")
	}
	origin, err := mcpoauth.CanonicalResourceURI(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if server.Resource != origin {
		t.Fatalf("resource indicator = %q, want the PRM-declared origin %q", server.Resource, origin)
	}

	authURL, err := svc.Authorize(ctx, "u@x.com", server.ID)
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("resource"); got != origin {
		t.Errorf("authorize resource=%q, want %q", got, origin)
	}
	state := u.Query().Get("state")
	if _, err := svc.Complete(ctx, "u@x.com", state, "code-1"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if sawResource != origin {
		t.Errorf("token request resource=%q, want %q", sawResource, origin)
	}
}

// A row created before the resource column existed carries ” and keeps
// sending its URL, which for those rows IS the PRM-declared value.
func TestResourceIndicatorFallsBackToURL(t *testing.T) {
	if got := resourceIndicator(&store.RemoteMCPServer{URL: "https://mcp.acme.com/mcp"}); got != "https://mcp.acme.com/mcp" {
		t.Errorf("fallback = %q", got)
	}
	if got := resourceIndicator(&store.RemoteMCPServer{URL: "https://mcp.slack.com/mcp", Resource: " https://mcp.slack.com "}); got != "https://mcp.slack.com" {
		t.Errorf("declared = %q", got)
	}
}

func TestOverlayServersForUserIncludesLoginRequiredAndNeedsReauth(t *testing.T) {
	fs := newFakeStore()
	as := oauthTestServer(t, "")
	svc := newTestService(t, fs, as)
	ctx := context.Background()
	const email = "user@elcano.com"

	ms365, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: email, Name: "microsoft-365", URL: as.URL + "/mcp", AuthKind: "oauth",
	})
	if err != nil {
		t.Fatalf("create login_required: %v", err)
	}
	signedOut, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: email, Name: "notion", URL: as.URL + "/mcp", AuthKind: "oauth", Status: store.RemoteMCPStatusNeedsReauth,
	})
	if err != nil {
		t.Fatalf("create needs_reauth: %v", err)
	}
	connected, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: email, Name: "github", URL: as.URL + "/mcp", AuthKind: "oauth", Status: store.RemoteMCPStatusConnected,
	})
	if err != nil {
		t.Fatalf("create connected: %v", err)
	}

	// ConnectedServersForUser returns only connected seats.
	ready, err := svc.ConnectedServersForUser(ctx, email)
	if err != nil {
		t.Fatalf("ConnectedServersForUser: %v", err)
	}
	if len(ready) != 1 || ready[0].ID != connected.ID || ready[0].NeedsReauth {
		t.Fatalf("ConnectedServersForUser = %+v, want only github (NeedsReauth=false)", ready)
	}

	// OverlayServersForUser returns connected seats plus login_required and needs_reauth seats marked NeedsReauth=true.
	all, err := svc.OverlayServersForUser(ctx, email)
	if err != nil {
		t.Fatalf("OverlayServersForUser: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("OverlayServersForUser = %+v, want 3 entries", all)
	}
	byID := map[string]agent.RemoteMCPConn{}
	for _, c := range all {
		byID[c.ID] = c
	}
	if !byID[ms365.ID].NeedsReauth {
		t.Errorf("login_required microsoft-365 NeedsReauth = false, want true")
	}
	if !byID[signedOut.ID].NeedsReauth {
		t.Errorf("needs_reauth notion NeedsReauth = false, want true")
	}
	if byID[connected.ID].NeedsReauth {
		t.Errorf("connected github NeedsReauth = true, want false")
	}

	// When a teammate shares a connected seat with the same (name, account) as
	// the user's own needs_reauth seat, OverlayServersForUser prefers the
	// usable connected shared seat rather than shadowing it with the expired row.
	sharedNotion, err := fs.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: "owner@elcano.com", Name: "notion", URL: as.URL + "/mcp", AuthKind: "oauth", Status: store.RemoteMCPStatusConnected,
	})
	if err != nil {
		t.Fatalf("create shared notion: %v", err)
	}
	if err := svc.ShareServer(ctx, "owner@elcano.com", sharedNotion.ID, email); err != nil {
		t.Fatalf("share notion: %v", err)
	}
	allWithShared, err := svc.OverlayServersForUser(ctx, email)
	if err != nil {
		t.Fatalf("OverlayServersForUser with shared: %v", err)
	}
	byIDShared := map[string]agent.RemoteMCPConn{}
	for _, c := range allWithShared {
		byIDShared[c.ID] = c
	}
	if _, stillHasExpired := byIDShared[signedOut.ID]; stillHasExpired {
		t.Errorf("expected expired owned notion seat %s to be replaced by connected shared seat", signedOut.ID)
	}
	if got, ok := byIDShared[sharedNotion.ID]; !ok || got.NeedsReauth || got.Owner != "owner@elcano.com" {
		t.Errorf("shared notion seat = %+v (ok=%v), want connected shared seat from owner@elcano.com", got, ok)
	}
}

// TestNewServiceSplitsControlAndDataPlaneClients: the control plane (OAuth,
// discovery, connect-time probes) keeps Config.HTTPTimeout, while the client
// the per-run overlay mounts and calls remote MCP servers with has no fixed
// timeout — each call's own budget bounds it. One shared 30s client cut every
// remote tool call off at 30s ("Client.Timeout exceeded while awaiting
// headers"), however long the call was allowed to run.
func TestNewServiceSplitsControlAndDataPlaneClients(t *testing.T) {
	t.Parallel()
	svc := NewService(newFakeStore(), Config{PublicBaseURL: "https://fleet.example.com"})
	if got := svc.SafeHTTPClient().Timeout; got != 30*time.Second {
		t.Errorf("control-plane Timeout = %v, want the 30s default", got)
	}
	dp := svc.MCPDataPlaneHTTPClient()
	if dp == nil || dp == svc.SafeHTTPClient() {
		t.Fatal("data plane must have its own client")
	}
	if dp.Timeout != 0 {
		t.Errorf("data-plane Timeout = %v, want none", dp.Timeout)
	}

	// A test-injected HTTPClient serves both planes unless one is given.
	hc := &http.Client{}
	if got := NewService(newFakeStore(), Config{HTTPClient: hc}).MCPDataPlaneHTTPClient(); got != hc {
		t.Error("an injected HTTPClient should also serve the data plane")
	}
	dp2 := &http.Client{}
	if got := NewService(newFakeStore(), Config{HTTPClient: hc, DataPlaneHTTPClient: dp2}).MCPDataPlaneHTTPClient(); got != dp2 {
		t.Error("an injected DataPlaneHTTPClient should win")
	}
}
