// Package remotemcp orchestrates the per-user remote (hosted) MCP + OAuth
// feature (#443): adding a server from the GUI, running the OAuth 2.1 + PKCE
// login flow, and handing freshly-refreshed bearer tokens to the agent run
// loop. It ties together internal/store (encrypted persistence + the refresh
// row-lock), internal/mcpoauth (discovery, DCR, token flow, SSRF-safe HTTP),
// and the deployment config (the stable redirect URI).
//
// SECURITY INVARIANTS this package upholds:
//   - Credentials stay host-side. Bearer/refresh tokens live only in this
//     process and the Postgres token store (encrypted). They are returned to
//     the run loop solely as the Authorization header on the host-side MCP HTTP
//     request — never into the sandbox, model context, or logs.
//   - The canonical server URI (mcpoauth.CanonicalResourceURI) is the single
//     identity used for the DB key, the encryption AAD, the OAuth state, the
//     RFC 8707 resource indicator, and broker routing.
//   - Every operation is scoped to the caller's email; one user can never act on
//     another's connection. The OAuth callback additionally requires the
//     completing user to equal the user who initiated the flow.
package remotemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/connstatus"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/mcpoauth"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/store"
)

// ErrDisabled is returned when the feature can't operate: no encryption key, or
// no public base URL to build the OAuth redirect URI from.
var ErrDisabled = errors.New("remote MCP OAuth is not configured")

// ErrCallbackUserMismatch is Complete's error when the signed-in user
// finishing a sign-in is not the one who started it.
var ErrCallbackUserMismatch = errors.New("oauth callback user mismatch")

// CodeExchangeError is Complete's error when the token endpoint did not
// exchange the authorization code for tokens: the request failed, or the
// endpoint refused it (Err is then a *mcpoauth.OAuthError). ServerID and
// EndpointHost (the token endpoint's host name, without a port) say which
// connection and which endpoint, so the log line chat-server writes for a
// refused sign-in can name them without quoting the error's text.
type CodeExchangeError struct {
	ServerID     string
	EndpointHost string
	Err          error
}

func (e *CodeExchangeError) Error() string { return "exchange authorization code: " + e.Err.Error() }

func (e *CodeExchangeError) Unwrap() error { return e.Err }

// ErrManualClientRequired is returned when an authorization server offers no
// dynamic client registration and the user supplied no manual client_id.
var ErrManualClientRequired = errors.New("authorization server does not support dynamic client registration; provide a client_id (and secret) manually")

// ErrClientSecretRequired is returned when the user supplied a manual client_id
// without a secret but the authorization server accepts no public clients: its
// metadata lists no "none" in token_endpoint_auth_methods_supported, and an
// omitted list means client_secret_basic (RFC 8414 §2). Refusing at add time —
// rather than after the vendor's consent screen, where the code exchange fails
// with an error the relay flattens to "authorization_failed" — is what made the
// GitHub verification in #1006 actionable.
var ErrClientSecretRequired = errors.New("this authorization server requires a client secret (it accepts no public clients) — add the OAuth client's secret along with its client ID")

// TokenStore is the slice of *store.Store this package needs (kept narrow so it
// is easy to fake in tests).
type TokenStore interface {
	RemoteMCPEncryptionEnabled() bool
	CreateRemoteMCPServer(ctx context.Context, in store.RemoteMCPServerInput) (*store.RemoteMCPServer, error)
	GetRemoteMCPServer(ctx context.Context, userEmail, id string) (*store.RemoteMCPServer, error)
	ListRemoteMCPServers(ctx context.Context, userEmail string) ([]store.RemoteMCPServer, error)
	DeleteRemoteMCPServer(ctx context.Context, userEmail, id string) error
	LoadServerSecrets(ctx context.Context, server *store.RemoteMCPServer) (clientSecret, registrationToken string, err error)
	GetRemoteMCPAPIKey(ctx context.Context, server *store.RemoteMCPServer) (string, error)
	SetRemoteMCPAPIKey(ctx context.Context, userEmail, id, apiKey string) error
	SetRemoteMCPStatus(ctx context.Context, userEmail, id, status string, detail connstatus.Detail) error
	// Seats (#988).
	SetRemoteMCPDefaultSeat(ctx context.Context, userEmail, id string) error
	RenameRemoteMCPAccount(ctx context.Context, userEmail, id, label string) error
	GetOAuthTokens(ctx context.Context, server *store.RemoteMCPServer) (*store.RemoteMCPTokens, error)
	ClearOAuthTokens(ctx context.Context, userEmail, id string) error
	StoreOAuthTokens(ctx context.Context, server *store.RemoteMCPServer, tokens store.RemoteMCPTokens) error
	EnsureFreshToken(ctx context.Context, server *store.RemoteMCPServer, marginSeconds int64, refreshFn store.RefreshFunc) (string, error)
	ReplaceRejectedToken(ctx context.Context, server *store.RemoteMCPServer, marginSeconds int64, rejected string, refreshFn store.RefreshFunc) (string, error)
	BeginOAuthFlow(ctx context.Context, state, serverID, userEmail, codeVerifier string, ttl time.Duration) error
	ConsumeOAuthFlow(ctx context.Context, state string) (*store.OAuthFlowState, error)
	// Sharing (#443 follow-up).
	ShareRemoteMCPServer(ctx context.Context, ownerEmail, serverID, grantee string) error
	UnshareRemoteMCPServer(ctx context.Context, ownerEmail, serverID, grantee string) error
	ListRemoteMCPSharesByOwner(ctx context.Context, ownerEmail string) (map[string][]string, error)
	ListRemoteMCPServersSharedWith(ctx context.Context, email string) ([]store.RemoteMCPServer, error)
	GetRemoteMCPServerForUse(ctx context.Context, email, id string) (*store.RemoteMCPServer, error)
	// Per-user connector availability prefs (unified connector UX).
	ListConnectorPrefs(ctx context.Context, userEmail string) (map[string]store.ConnectorPref, error)
}

type customConnectorUpdater interface {
	UpdateCustomConnector(ctx context.Context, id string, in store.RemoteMCPServerInput) (*store.RemoteMCPServer, error)
}

type tokenStore = TokenStore

// Config is the deployment configuration for the feature.
type Config struct {
	// PublicBaseURL is the externally-reachable origin of the web app, e.g.
	// "https://fleet.example.com". The OAuth redirect URI is derived from it and
	// must be byte-stable across DCR, authorization, and token requests, so it is
	// taken from config and NEVER reconstructed from request headers.
	PublicBaseURL string
	// CallbackPath is the browser-facing OAuth callback route (on the web
	// app), e.g. "/api/oauth/mcp/callback".
	CallbackPath string
	// ClientName is the human label registered via DCR / shown on consent.
	ClientName string
	// AllowInsecureHTTP permits http:// servers (dev/test only).
	AllowInsecureHTTP bool
	// RefreshMargin refreshes a token expiring within this window. Default 5m.
	RefreshMargin time.Duration
	// FlowTTL bounds how long an in-flight authorization may take. Default 10m.
	FlowTTL time.Duration
	// HTTPTimeout bounds each outbound control-plane request. Default 30s.
	HTTPTimeout time.Duration
	// RefreshTimeout bounds the token refresh held under the DB row lock. Default 10s.
	RefreshTimeout time.Duration
	// HTTPClient overrides the default SSRF-safe HTTP client (tests only). It
	// then serves the MCP data plane too (DataPlaneHTTPClient is ignored when
	// only this is set).
	HTTPClient *http.Client
	// DataPlaneHTTPClient overrides the client the per-run overlay mounts and
	// calls remote MCP servers with (tests only). nil = an SSRF-safe client
	// bounded by each call's context, not by HTTPTimeout.
	DataPlaneHTTPClient *http.Client
}

func (c *Config) withDefaults() {
	if c.CallbackPath == "" {
		c.CallbackPath = "/api/oauth/mcp/callback"
	}
	if c.ClientName == "" {
		c.ClientName = "fleet"
	}
	if c.RefreshMargin <= 0 {
		c.RefreshMargin = 5 * time.Minute
	}
	if c.FlowTTL <= 0 {
		c.FlowTTL = 10 * time.Minute
	}
	if c.HTTPTimeout <= 0 {
		c.HTTPTimeout = 30 * time.Second
	}
	if c.RefreshTimeout <= 0 {
		c.RefreshTimeout = 10 * time.Second
	}
}

// Service is the per-user remote-MCP orchestrator.
type Service struct {
	store      tokenStore
	cfg        Config
	httpClient *http.Client // SSRF-safe; used for all control-plane OAuth requests
	// dataPlaneClient is SSRF-safe too, but carries no fixed timeout: the
	// overlay's MCP JSON-RPC calls are bounded by each call's context (the
	// per-call budget), never by the control plane's HTTPTimeout.
	dataPlaneClient *http.Client

	// observeSecret, when set (SetSecretObserver), receives every
	// runtime-acquired credential so the host process can register it for
	// literal redaction (#1124). Never called with an empty value; never
	// logged here.
	observeSecret SecretObserver
}

// SecretObserver receives credentials the Service acquires at RUNTIME.
//
// scope, when non-empty, names the ROTATING credential set the values belong to
// — one server row, whose OAuth access+refresh pair is replaced wholesale by
// each refresh. rotated says the values REPLACE that scope's previous
// generation, which is what lets the host redactor retire the rotated-out
// secrets after a grace window instead of scanning for every token the process
// has ever held (#1274): without it a broker on hourly-expiry tokens grew its
// literal set by ~2-3 entries per refresh per server, forever. rotated=false
// adds to the scope's CURRENT generation (a secret about to ride a request, a
// bearer returned unchanged) and retires nothing. An empty scope means the
// credential does not rotate on a clock (a static api_key, a client secret
// acquired before its row exists) and is registered for the process lifetime.
//
// fn must be safe for concurrent use and must ONLY register the values for
// redaction — never log, persist or forward them.
type SecretObserver func(scope string, rotated bool, secrets ...string)

// secretScope names the rotating credential set for one server row. The row is
// the right generation boundary: its tokens rotate together, and a rotation for
// one row must never retire another row's (or another user's) literals.
func secretScope(serverID string) string {
	if strings.TrimSpace(serverID) == "" {
		return ""
	}
	return "remotemcp:" + serverID
}

// NewService builds a Service. cfg is normalized; the SSRF-safe HTTP client is
// constructed once. The store must have a token cipher installed for the
// feature to be enabled.
func NewService(st TokenStore, cfg Config) *Service {
	cfg.withDefaults()
	hc := cfg.HTTPClient
	dp := cfg.DataPlaneHTTPClient
	if hc == nil {
		hc = mcpoauth.SafeHTTPClient(cfg.HTTPTimeout)
		if dp == nil {
			dp = mcpoauth.SafeMCPDataPlaneHTTPClient()
		}
	} else if dp == nil {
		dp = hc
	}
	return &Service{store: st, cfg: cfg, httpClient: hc, dataPlaneClient: dp}
}

// SetSecretObserver registers fn to receive every credential this service
// acquires at RUNTIME — minted/refreshed OAuth bearers, rotated refresh
// tokens, sealed api_key secrets — at the moment of acquisition, before the
// credential is used on any request. The credential-owning broker wires it to
// mcpbroker.RegisterSecretLiterals (the main process wires
// agentcore.RegisterSecretLiterals) so a connector echoing its own token into
// an error string is scrubbed by VALUE, like boot-time env secrets (#1124).
// See SecretObserver for the scope/rotated contract. Set during wiring, before
// the service serves traffic (the field itself is not synchronized).
func (s *Service) SetSecretObserver(fn SecretObserver) {
	s.observeSecret = fn
}

// secretSpellings returns the raw secret and every wire spelling a vendor
// could echo it back in — URL query-escaped (mcp.WithQueryParam encodes with
// url.Values, so a space is "+"), the "%20" variant, path-escaped, and
// JSON-string-escaped — so the literal redactors catch an echoed key in a
// vendor's 4xx body (which since F8 can reach the model through the broker)
// as well as in a log line. Spellings identical to the raw value are not
// repeated.
func secretSpellings(v string) []string {
	out := []string{v}
	seen := map[string]bool{v: true}
	add := func(x string) {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	add(url.QueryEscape(v))
	add(strings.ReplaceAll(url.QueryEscape(v), "+", "%20"))
	add(url.PathEscape(v))
	if b, err := json.Marshal(v); err == nil && len(b) >= 2 {
		add(string(b[1 : len(b)-1]))
	}
	return out
}

// noteSecrets registers non-rotating credentials for the process lifetime: a
// static api_key, a client secret or registration token acquired before its
// server row exists. No-op when no observer is registered.
func (s *Service) noteSecrets(values ...string) {
	s.observe("", false, values...)
}

// noteScopedSecrets registers credentials the server row is using RIGHT NOW,
// joining its current generation without superseding anything — so a secret
// still in play can never have its coverage shortened by this call.
func (s *Service) noteScopedSecrets(scope string, values ...string) {
	s.observe(scope, false, values...)
}

// noteRotatedSecrets records a completed rotation: values are the row's
// COMPLETE live set afterwards (fresh access token, fresh refresh token, and
// the client secret that still authenticates it), and everything the row held
// before starts its retirement grace window. Passing an incomplete set would
// start the clock on a live secret, so every caller lists all of them.
func (s *Service) noteRotatedSecrets(scope string, values ...string) {
	s.observe(scope, true, values...)
}

func (s *Service) observe(scope string, rotated bool, values ...string) {
	if s.observeSecret == nil {
		return
	}
	kept := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			kept = append(kept, secretSpellings(v)...)
		}
	}
	// A rotation with nothing to register still has to be reported: it is what
	// retires the previous generation.
	if len(kept) == 0 && !rotated {
		return
	}
	s.observeSecret(scope, rotated, kept...)
}

// Enabled reports whether the feature can operate (encryption key + base URL).
func (s *Service) Enabled() bool {
	return s.store != nil && s.store.RemoteMCPEncryptionEnabled() && strings.TrimSpace(s.cfg.PublicBaseURL) != ""
}

// RedirectURI is the stable, byte-identical callback used everywhere.
func (s *Service) RedirectURI() string {
	return strings.TrimRight(s.cfg.PublicBaseURL, "/") + s.cfg.CallbackPath
}

// AddServerInput is the request to register a new remote MCP server.
type AddServerInput struct {
	Email string
	Name  string
	URL   string
	// Account is the seat label for a further login under an existing Name
	// (#988): "work", "personal". Empty adds (or is) the unlabeled seat.
	Account string
	// AuthMode is "open" for servers that require no Authorization header, or
	// "api_key" for servers authenticated by a static vendor key. Empty and
	// "oauth" retain the discovery + authorization flow.
	AuthMode string
	// Optional manual client credentials for an authorization server without DCR.
	ClientID     string
	ClientSecret string
	// api_key mode only: the key itself (sealed at rest, never echoed back) and
	// the header NAME to send it under ("" = Authorization: Bearer <key>).
	APIKey       string
	APIKeyHeader string
	// APIKeyQuery is the query-parameter NAME to send the key under, for
	// vendors that authenticate in the URL (Browserbase). Mutually exclusive
	// with APIKeyHeader; the transport attaches the key per-request so it
	// never lands in the stored URL.
	APIKeyQuery string
	// APIKeyPrefix is the scheme sent in front of the key under APIKeyHeader
	// ("Token token=" for PagerDuty), declared by the directory entry; the
	// user pastes only the key. Needs APIKeyHeader; never with APIKeyQuery.
	APIKeyPrefix string
}

// SaveError is a failure of the write that saves a server, as opposed to a
// check or a handshake with the vendor before it: only after a SaveError can
// the server have been saved all the same (the database's answer was lost).
type SaveError struct{ err error }

func (e *SaveError) Error() string { return e.err.Error() }
func (e *SaveError) Unwrap() error { return e.err }

func saveError(err error) error {
	if err == nil {
		return nil
	}
	return &SaveError{err}
}

// AddServer validates + canonicalizes the URL and persists the server. OAuth
// adds walk the discovery chain + dynamic client registration (or use manual
// credentials) and land in status login_required — the login flow itself
// proves the connection works. open and api_key adds carry no login step, so
// they are validated NOW with a real MCP handshake (probeServer) and only
// land connected if the server answers; a wrong key or mistyped tenant URL
// fails the add with an actionable error instead of surfacing mid-run. The
// returned ProbeReport carries the tool count (>= 0 for probed adds, -1 when
// no probe ran) and, for api_key adds, whether the key was verified.
func (s *Service) AddServer(ctx context.Context, in AddServerInput) (*store.RemoteMCPServer, ProbeReport, error) {
	if !s.Enabled() {
		return nil, noProbe, ErrDisabled
	}
	canonURL, err := mcpoauth.ValidateServerURL(in.URL, s.cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, noProbe, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, noProbe, errors.New("a name is required")
	}
	// Validate the seat label up front: an OAuth add registers a client at
	// the vendor before the row exists, and a label rejected only at insert
	// would leave that registration dangling.
	if _, err := store.CanonicalRemoteMCPAccount(in.Account); err != nil {
		return nil, noProbe, err
	}
	if in.AuthMode == store.RemoteMCPAuthOpen {
		report, perr := s.probeServer(ctx, canonURL, "", "", "", "")
		if perr != nil {
			return nil, noProbe, fmt.Errorf("could not connect to the MCP server: %w", perr)
		}
		server, cerr := s.store.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
			UserEmail: in.Email, Name: name, Account: in.Account, URL: canonURL,
			Transport: store.RemoteMCPTransportStreamableHTTP,
			Status:    store.RemoteMCPStatusConnected,
			AuthKind:  store.RemoteMCPAuthOpen,
		})
		return server, report, saveError(cerr)
	}
	if in.AuthMode == store.RemoteMCPAuthAPIKey {
		header, verr := validateAPIKeyAuth(in.APIKey, in.APIKeyHeader)
		if verr != nil {
			return nil, noProbe, verr
		}
		query := strings.TrimSpace(in.APIKeyQuery)
		if query != "" {
			if header != "" {
				return nil, noProbe, errors.New("an API key is sent under a header OR a query parameter, not both")
			}
			if !mcp.QueryParamNameOK(query) {
				return nil, noProbe, fmt.Errorf("invalid API key query-parameter name %q", query)
			}
		}
		prefix, perr := validateAPIKeyPrefix(in.APIKeyPrefix, header)
		if perr != nil {
			return nil, noProbe, perr
		}
		// Control-plane acquisition (#1274): the add-time probe sends this key
		// upstream and its failure text is returned to the caller (and logged),
		// so the key is registered for literal redaction before the probe runs.
		// No scope: an api_key does not rotate on a clock, and one manual
		// rotation per user cannot grow the literal set the way token refresh
		// did. There is no row yet either.
		s.noteSecrets(in.APIKey)
		report, perr := s.probeServer(ctx, canonURL, header, query, prefix, in.APIKey)
		if perr != nil {
			// The refusal goes back to the form; it also goes to the host log,
			// redacted, so an operator can see what the vendor answered when a
			// user reports "it says 401" (an EU-region token on the US host and
			// an account-level key read the same to the user).
			logging.From(ctx).Info(agentcore.RedactSecrets(fmt.Sprintf("remote-mcp: add-time probe of %s for %s refused: %s", logSafeURL(canonURL), in.Email, perr.Error())))
			return nil, noProbe, fmt.Errorf("the server did not accept this API key — check the key and try again: %w", perr)
		}
		server, cerr := s.store.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
			UserEmail: in.Email, Name: name, Account: in.Account, URL: canonURL,
			Transport:    store.RemoteMCPTransportStreamableHTTP,
			Status:       store.RemoteMCPStatusConnected,
			AuthKind:     store.RemoteMCPAuthAPIKey,
			APIKey:       in.APIKey,
			APIKeyHeader: header,
			APIKeyQuery:  query,
			APIKeyPrefix: prefix,
		})
		return server, report, saveError(cerr)
	}
	if in.AuthMode != "" && in.AuthMode != store.RemoteMCPAuthOAuth {
		return nil, noProbe, fmt.Errorf("unsupported remote MCP auth mode %q", in.AuthMode)
	}

	disco, err := mcpoauth.Discover(ctx, s.httpClient, canonURL)
	if err != nil {
		return nil, noProbe, fmt.Errorf("discover authorization server: %w", err)
	}

	scopes := strings.Join(disco.RequestedScopes(), " ")

	clientID := strings.TrimSpace(in.ClientID)
	clientSecret := in.ClientSecret
	regToken := ""
	// What this client authenticates with at the token endpoint. Defaults to
	// what the authorization server advertises; dynamic registration may
	// narrow it to the one method the server granted (below).
	authMethods := disco.AS.TokenEndpointAuthMethodsSupported
	if clientID == "" {
		if disco.AS.RegistrationEndpoint == "" {
			return nil, noProbe, ErrManualClientRequired
		}
		reg, rerr := mcpoauth.Register(ctx, s.httpClient, disco.AS.RegistrationEndpoint, s.cfg.ClientName, s.RedirectURI(), scopes, disco.AS.TokenEndpointAuthMethodsSupported)
		if rerr != nil {
			return nil, noProbe, fmt.Errorf("dynamic client registration: %w", rerr)
		}
		clientID = reg.ClientID
		clientSecret = reg.ClientSecret
		regToken = reg.RegistrationAccessToken
		// RFC 7591 §3.2.1 lets the server substitute the client metadata it
		// actually granted, so when it names an effective token-endpoint auth
		// method, that beats the authorization server's advertised list: a
		// server may advertise both Basic and Post and still register this
		// client as post-only, and picking Basic off the list would 401 every
		// exchange and revocation.
		authMethods = reg.EffectiveAuthMethods(authMethods)
	} else if clientSecret == "" && !mcpoauth.PublicClientAllowed(disco.AS.TokenEndpointAuthMethodsSupported) {
		// A bring-your-own client with no secret can only work against an AS
		// that accepts public clients; otherwise the exchange after consent is
		// doomed, so fail here, where the user can still add the secret.
		return nil, noProbe, ErrClientSecretRequired
	}
	// Control-plane acquisition (#1274): a dynamic registration just minted a
	// client secret + registration access token, and a manual add supplied one
	// — credentials this process now holds and whose later use (the login
	// exchange, a registration update) can quote them in an error. No scope:
	// these live for the client REGISTRATION's lifetime, not a token's, and
	// there is no server row to scope them to until the insert below.
	s.noteSecrets(clientSecret, regToken)

	server, err := s.store.CreateRemoteMCPServer(ctx, store.RemoteMCPServerInput{
		UserEmail: in.Email,
		Name:      name,
		Account:   in.Account,
		// The connection URL is what the user typed (canonical): the MCP endpoint
		// fleet dials, the DB key, the AAD, the routing name. The PRM-declared
		// resource travels separately, to the authorization server only — Slack
		// declares its bare origin while serving MCP at /mcp, and adopting that
		// as the URL made every mount dial the root and die on its redirect
		// (#1006).
		URL:                   canonURL,
		Resource:              disco.Resource,
		Transport:             store.RemoteMCPTransportStreamableHTTP,
		Issuer:                disco.AS.Issuer,
		AuthorizationEndpoint: disco.AS.AuthorizationEndpoint,
		TokenEndpoint:         disco.AS.TokenEndpoint,
		RegistrationEndpoint:  disco.AS.RegistrationEndpoint,
		RevocationEndpoint:    disco.AS.RevocationEndpoint,
		Scopes:                scopes,
		AuthMethods:           strings.Join(authMethods, " "),
		ClientID:              clientID,
		ClientSecret:          clientSecret,
		RegistrationToken:     regToken,
	})
	return server, noProbe, saveError(err)
}

// probeServer performs a real MCP handshake — initialize + tools/list, over
// the SSRF-safe client — against url with the given credential, and returns
// what it learned (ProbeReport). It is the add/rotate-time validation for
// connections that have no OAuth login step: without it a wrong key or a
// mistyped tenant URL would be stored as "connected" and only fail mid-run,
// where the error is far from the person who can fix it. With a credential
// the handshake is followed by one read-only tool call, because many vendors
// check the key only there (see ProbeReport). The ephemeral client is closed
// before returning; nothing is registered.
func (s *Service) probeServer(ctx context.Context, url, headerName, queryName, prefix, credential string) (ProbeReport, error) {
	client := mcp.NewClient()
	defer func() { _ = client.Close() }()
	hctx, cancel := probeTimeout(ctx, s.cfg.HTTPTimeout)
	defer cancel()
	if err := client.AddHTTPServerWithOptions(hctx, "verify", url, s.keyClientOptions(headerName, queryName, prefix, credential)); err != nil {
		return ProbeReport{}, err
	}
	tools := client.GetAllTools()
	report := ProbeReport{ToolCount: len(tools)}
	if issues, err := agentcore.CheckMCPToolSchemas(ctx, tools); err == nil {
		report.SchemaIssues = issues
	} else if ctx.Err() != nil {
		return ProbeReport{}, err
	}
	if credential == "" {
		return report, nil
	}
	// The real key: one blind read-only call. Only a definite rejection of
	// the credential fails the add (see ProbeReport); a scope denial or an
	// argument-validation error is not evidence against the key.
	tool := probeTool(client)
	actual := callOutcome{kind: callOK}
	if tool != "" {
		actual = s.blindCall(ctx, client, "verify", tool)
		if isDefiniteKeyRejection(actual) {
			return ProbeReport{}, &keyRejectedError{tool: tool, reason: truncateReason(actual.text)}
		}
	}
	report.CheckedWith = tool
	// The control: the same probe with an invalid key. Only a vendor that
	// answers it differently has shown it checks keys where fleet can see,
	// and only then is the real key's pass a verification.
	report.KeyVerified = s.controlProbe(ctx, url, headerName, queryName, prefix, tool, actual)
	if !report.KeyVerified {
		where := "and offers no read-only tool to try it on"
		if tool != "" {
			where = "or at " + tool
		}
		logging.From(ctx).Warn(agentcore.RedactSecrets(fmt.Sprintf("remote-mcp: %s answered an invalid key the same as the real one at the handshake %s; the key could not be verified now and is checked on first use", logSafeURL(url), where)))
	}
	return report, nil
}

// logSafeURL names a server URL in a host log line without what may carry a
// credential: a remote MCP URL keeps its query string (some vendors take a
// token there, and a user may paste one into the URL itself), so the query,
// any userinfo and the fragment are dropped, the query marked as elided.
// RedactSecrets on the whole line is the second net, for a key the path holds.
func logSafeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[unparseable url]"
	}
	elided := u.RawQuery != "" || u.ForceQuery
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	if elided {
		return u.String() + "?[query elided]"
	}
	return u.String()
}

// validateAPIKeyPrefix vets the scheme a directory entry declares in front of
// the key: it rides a header value, so printable ASCII only, and it needs a
// named header (the default Authorization: Bearer shape already has its
// scheme). Not trimmed — "Token " needs its space.
func validateAPIKeyPrefix(prefix, header string) (string, error) {
	if prefix == "" {
		return "", nil
	}
	if header == "" {
		return "", errors.New("an API key prefix needs a header name (the default Authorization: Bearer shape takes no prefix)")
	}
	if len(prefix) > 64 {
		return "", errors.New("the API key prefix is too long")
	}
	for _, r := range prefix {
		if r < 0x20 || r > 0x7e {
			return "", errors.New("the API key prefix contains characters that cannot be sent in an HTTP header")
		}
	}
	return prefix, nil
}

// validateAPIKeyAuth vets a user-supplied API key + header name before either
// is persisted. The header name must be an RFC 7230 token and must not collide
// with headers the MCP transport itself owns; the key must be a single line of
// visible ASCII (Go's transport would reject anything else at send time, but a
// clear error here beats a mid-run failure). Returns the trimmed header name.
func validateAPIKeyAuth(key, header string) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", errors.New("an API key is required")
	}
	for _, r := range key {
		if r < 0x20 || r > 0x7e {
			return "", errors.New("the API key contains characters that cannot be sent in an HTTP header")
		}
	}
	header = strings.TrimSpace(header)
	if header == "" {
		return "", nil // default: Authorization: Bearer <key>
	}
	for _, r := range header {
		headerOK := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !headerOK {
			return "", fmt.Errorf("invalid API key header name %q", header)
		}
	}
	switch strings.ToLower(header) {
	case "host", "content-length", "content-type", "transfer-encoding", "connection", "mcp-session-id", "accept":
		return "", fmt.Errorf("header %q is reserved by the MCP transport", header)
	}
	return header, nil
}

// SetAPIKey replaces an api_key connection's stored key (rotation / fixing a
// mistyped key) and marks it connected again. Owner-scoped. The new key is
// validated with a real MCP handshake before it replaces the old one — a
// rejected key leaves the stored key untouched — and the probed tool count is
// returned for the UI's confirmation notice.
func (s *Service) SetAPIKey(ctx context.Context, email, serverID, apiKey string) (ProbeReport, error) {
	if !s.Enabled() {
		return ProbeReport{}, ErrDisabled
	}
	if _, err := validateAPIKeyAuth(apiKey, ""); err != nil {
		return ProbeReport{}, err
	}
	server, err := s.store.GetRemoteMCPServer(ctx, email, serverID)
	if err != nil {
		return ProbeReport{}, err
	}
	if server.AuthKind != store.RemoteMCPAuthAPIKey {
		return ProbeReport{}, errors.New("this connection does not use an API key")
	}
	// Same registration as the add-time probe (#1274): the rotated key rides
	// this request and the wrapped failure reaches the caller.
	s.noteSecrets(apiKey)
	if server.Transport == store.RemoteMCPTransportHTTPTools || server.Transport == store.RemoteMCPTransportPlaywright {
		keyToStore := s.mergePlaywrightRotatedKey(ctx, server, apiKey)
		if err := s.store.SetRemoteMCPAPIKey(ctx, email, serverID, keyToStore); err != nil {
			return ProbeReport{}, err
		}
		return ProbeReport{ToolCount: len(server.CustomTools), KeyVerified: false}, nil
	}
	report, err := s.probeServer(ctx, server.URL, server.APIKeyHeader, server.APIKeyQuery, server.APIKeyPrefix, apiKey)
	if err != nil {
		logging.From(ctx).Info(agentcore.RedactSecrets(fmt.Sprintf("remote-mcp: key rotation probe of %s for %s refused: %s", logSafeURL(server.URL), email, err.Error())))
		return ProbeReport{}, fmt.Errorf("the server did not accept this API key — the previous key is unchanged: %w", err)
	}
	return report, s.store.SetRemoteMCPAPIKey(ctx, email, serverID, apiKey)
}

// AddCustomConnectorInput configures a user-owned or shared custom HTTP API
// ("http_tools") or Playwright browser ("playwright") connector.
type AddCustomConnectorInput struct {
	Email        string
	Name         string
	Account      string
	BaseURL      string
	Transport    string // "http_tools" or "playwright"
	AuthMode     string // "open" or "api_key"
	APIKey       string // plaintext secret or JSON credential bundle; sealed in api_key_enc
	APIKeyHeader string
	APIKeyQuery  string
	APIKeyPrefix string
	CustomTools  []store.CustomConnectorTool
	ShareScope   string // "personal" (default) or "everyone" ("*")
}

// AddCustomConnector validates and persists a custom HTTP API ("http_tools") or
// Playwright browser ("playwright") connector in remote_mcp_servers. If a seat
// with the same (email, name, account) already exists and is a custom connector,
// it updates its tools and credentials in place so iterative connector building
// in chat is seamless. updated reports which of the two the save did, as the
// save itself found it (not a lookup made before it), so what the caller tells
// the user matches what was written.
func (s *Service) AddCustomConnector(ctx context.Context, in AddCustomConnectorInput) (server *store.RemoteMCPServer, updated bool, err error) {
	if !s.Enabled() {
		return nil, false, ErrDisabled
	}
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if name == "" {
		return nil, false, errors.New("a connector name is required")
	}
	if !isValidCustomToolIdentifier(name) {
		return nil, false, fmt.Errorf("connector name %q must match ^[a-z0-9][a-z0-9_]{0,48}$", in.Name)
	}
	account, err := store.CanonicalRemoteMCPAccount(in.Account)
	if err != nil {
		return nil, false, err
	}
	canonURL, err := mcpoauth.ValidateServerURL(in.BaseURL, s.cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, false, err
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport != store.RemoteMCPTransportHTTPTools && transport != store.RemoteMCPTransportPlaywright {
		return nil, false, fmt.Errorf("unsupported custom connector transport %q (expected http_tools or playwright)", in.Transport)
	}
	if len(in.CustomTools) == 0 {
		return nil, false, errors.New("at least one custom tool definition is required")
	}

	in = s.inheritExistingCustomAuth(ctx, name, account, canonURL, transport, in)
	authKind, header, query, prefix, err := s.resolveCustomConnectorAuth(in)
	if err != nil {
		return nil, false, err
	}

	regName := agentcore.RegisteredMCPName(name, account)
	customTools, err := s.validateCustomConnectorTools(regName, canonURL, transport, authKind, in.CustomTools)
	if err != nil {
		return nil, false, err
	}

	input := store.RemoteMCPServerInput{
		UserEmail:    in.Email,
		Name:         name,
		Account:      account,
		URL:          canonURL,
		Transport:    transport,
		Status:       store.RemoteMCPStatusConnected,
		AuthKind:     authKind,
		APIKeyHeader: header,
		APIKeyQuery:  query,
		APIKeyPrefix: prefix,
		APIKey:       in.APIKey,
		CustomTools:  customTools,
	}

	server, updated, err = s.upsertCustomConnector(ctx, in.Email, name, account, in.ShareScope, input)
	return server, updated, saveError(err)
}

func sameCustomOrigin(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Hostname() == "" || ub.Hostname() == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

func (s *Service) inheritExistingCustomAuth(ctx context.Context, name, account, canonURL, transport string, in AddCustomConnectorInput) AddCustomConnectorInput {
	if strings.TrimSpace(in.AuthMode) != "" || strings.TrimSpace(in.APIKey) != "" {
		return in
	}
	existingList, err := s.store.ListRemoteMCPServers(ctx, in.Email)
	if err != nil {
		return in
	}
	for _, ex := range existingList {
		// Only on the same transport: a playwright connector stores a JSON
		// bundle (username, password, storage state) where an http_tools one
		// stores the key itself, so neither can use the other's credential.
		if strings.EqualFold(ex.Name, name) && ex.Account == account &&
			ex.Transport == transport &&
			ex.AuthKind == store.RemoteMCPAuthAPIKey &&
			sameCustomOrigin(ex.URL, canonURL) {
			if key, kerr := s.store.GetRemoteMCPAPIKey(ctx, &ex); kerr == nil && strings.TrimSpace(key) != "" {
				in.AuthMode = store.RemoteMCPAuthAPIKey
				in.APIKey = key
				if strings.TrimSpace(in.APIKeyHeader) == "" && strings.TrimSpace(in.APIKeyQuery) == "" {
					in.APIKeyHeader = ex.APIKeyHeader
					in.APIKeyQuery = ex.APIKeyQuery
					if strings.TrimSpace(in.APIKeyPrefix) == "" {
						in.APIKeyPrefix = ex.APIKeyPrefix
					}
				}
			}
			break
		}
	}
	return in
}

func (s *Service) mergePlaywrightRotatedKey(ctx context.Context, server *store.RemoteMCPServer, apiKey string) string {
	if server == nil || server.Transport != store.RemoteMCPTransportPlaywright || strings.HasPrefix(strings.TrimSpace(apiKey), "{") {
		return apiKey
	}
	existing, err := s.store.GetRemoteMCPAPIKey(ctx, server)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(existing), "{") {
		return apiKey
	}
	var bundle map[string]any
	if err := json.Unmarshal([]byte(existing), &bundle); err != nil || len(bundle) == 0 {
		return apiKey
	}
	bundle["password"] = apiKey
	bundle["secret"] = apiKey
	raw, err := json.Marshal(bundle)
	if err != nil {
		return apiKey
	}
	return string(raw)
}

func (s *Service) resolveCustomConnectorAuth(in AddCustomConnectorInput) (authKind, header, query, prefix string, err error) {
	authKind = strings.ToLower(strings.TrimSpace(in.AuthMode))
	if authKind == "" {
		if strings.TrimSpace(in.APIKey) != "" {
			authKind = store.RemoteMCPAuthAPIKey
		} else {
			authKind = store.RemoteMCPAuthOpen
		}
	}
	if authKind == store.RemoteMCPAuthAPIKey {
		header, err = validateAPIKeyAuth(in.APIKey, in.APIKeyHeader)
		if err != nil {
			return "", "", "", "", err
		}
		query = strings.TrimSpace(in.APIKeyQuery)
		if query != "" {
			if header != "" {
				return "", "", "", "", errors.New("an API key is sent under a header OR a query parameter, not both")
			}
			if !mcp.QueryParamNameOK(query) {
				return "", "", "", "", fmt.Errorf("invalid API key query-parameter name %q", query)
			}
		}
		prefix, err = validateAPIKeyPrefix(in.APIKeyPrefix, header)
		if err != nil {
			return "", "", "", "", err
		}
		s.noteSecrets(in.APIKey)
		return authKind, header, query, prefix, nil
	}
	if authKind != store.RemoteMCPAuthOpen {
		return "", "", "", "", fmt.Errorf("custom connectors support auth_mode \"api_key\" or \"open\" (got %q)", authKind)
	}
	return authKind, "", "", "", nil
}

func (s *Service) validateCustomConnectorTools(regName, canonURL, transport, authKind string, tools []store.CustomConnectorTool) ([]store.CustomConnectorTool, error) {
	baseOriginURL, err := url.Parse(canonURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base URL: %w", err)
	}
	baseOrigin := strings.ToLower(baseOriginURL.Scheme) + "://" + strings.ToLower(baseOriginURL.Host)
	requireSameOrigin := authKind == store.RemoteMCPAuthAPIKey

	out := make([]store.CustomConnectorTool, len(tools))
	copy(out, tools)
	seenNames := make(map[string]bool, len(out))
	for i := range out {
		tName, nerr := validateCustomToolName(regName, out[i].Name, i, seenNames)
		if nerr != nil {
			return nil, nerr
		}
		out[i].Name = tName
		normSchema, ierr := validateCustomToolInputSchema(out[i].InputSchema, i, tName)
		if ierr != nil {
			return nil, ierr
		}
		out[i].InputSchema = normSchema
		tURL, uerr := s.validateCustomToolURL(out[i].URL, canonURL, baseOriginURL, baseOrigin, requireSameOrigin, i, tName)
		if uerr != nil {
			return nil, uerr
		}
		out[i].URL = tURL
		if transport == store.RemoteMCPTransportHTTPTools {
			method, merr := normalizeCustomHTTPMethod(out[i].Method, i, tName)
			if merr != nil {
				return nil, merr
			}
			out[i].Method = method
		} else if serr := s.validateCustomPlaywrightSteps(out[i].Steps, canonURL, baseOriginURL, baseOrigin, requireSameOrigin, i, tName); serr != nil {
			return nil, serr
		}
	}
	return out, nil
}

func validateCustomToolInputSchema(raw json.RawMessage, idx int, tName string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("custom_tools[%d] (%s): input_schema must be a JSON object: %w", idx, tName, err)
	}
	if typ, ok := m["type"]; ok {
		s, ok := typ.(string)
		if !ok || s != "object" {
			return nil, fmt.Errorf("custom_tools[%d] (%s): input_schema.type must be \"object\"", idx, tName)
		}
	} else {
		m["type"] = "object"
	}
	if props, ok := m["properties"]; ok && props != nil {
		pm, ok := props.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("custom_tools[%d] (%s): input_schema.properties must be an object", idx, tName)
		}
		for pk, pv := range pm {
			if _, ok := pv.(map[string]any); !ok {
				return nil, fmt.Errorf("custom_tools[%d] (%s): input_schema.properties[%q] must be an object", idx, tName, pk)
			}
		}
	}
	if req, ok := m["required"]; ok && req != nil {
		arr, ok := req.([]any)
		if !ok {
			return nil, fmt.Errorf("custom_tools[%d] (%s): input_schema.required must be an array of strings", idx, tName)
		}
		for _, item := range arr {
			if _, ok := item.(string); !ok {
				return nil, fmt.Errorf("custom_tools[%d] (%s): input_schema.required must contain only strings", idx, tName)
			}
		}
	}
	norm, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("custom_tools[%d] (%s): marshal input_schema: %w", idx, tName, err)
	}
	return norm, nil
}

func validateCustomToolName(regName, rawName string, idx int, seen map[string]bool) (string, error) {
	tName := strings.TrimSpace(rawName)
	if tName == "" {
		return "", fmt.Errorf("custom_tools[%d]: name is required", idx)
	}
	if !isValidCustomToolIdentifier(tName) {
		return "", fmt.Errorf("custom_tools[%d] (%s): name must match ^[a-z0-9][a-z0-9_]{0,48}$", idx, tName)
	}
	if len("mcp_"+regName+"_"+tName) > 64 {
		return "", fmt.Errorf("custom_tools[%d] (%s): full tool name %q exceeds 64 characters", idx, tName, "mcp_"+regName+"_"+tName)
	}
	if seen[tName] {
		return "", fmt.Errorf("custom_tools[%d] (%s): duplicate tool name", idx, tName)
	}
	seen[tName] = true
	return tName, nil
}

func isValidCustomToolIdentifier(name string) bool {
	if len(name) == 0 || len(name) > 49 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLowerOrDigit := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isLowerOrDigit {
			return false
		}
		if !isLowerOrDigit && c != '_' {
			return false
		}
	}
	return true
}

func (s *Service) validateCustomToolURL(rawURL, canonURL string, baseOriginURL *url.URL, baseOrigin string, requireSameOrigin bool, idx int, tName string) (string, error) {
	tURL := strings.TrimSpace(rawURL)
	if tURL == "" {
		tURL = canonURL
	} else if strings.HasPrefix(tURL, "/") {
		tURL = baseOriginURL.Scheme + "://" + baseOriginURL.Host + tURL
	}
	schemeEnd := strings.Index(tURL, "://")
	if schemeEnd <= 0 {
		return "", fmt.Errorf("custom_tools[%d] (%s): url must include http(s):// scheme", idx, tName)
	}
	restAfterScheme := tURL[schemeEnd+3:]
	authority := restAfterScheme
	if slashIdx := strings.IndexAny(restAfterScheme, "/?#"); slashIdx >= 0 {
		authority = restAfterScheme[:slashIdx]
	}
	if strings.ContainsAny(tURL[:schemeEnd]+authority, "{}") {
		return "", fmt.Errorf("custom_tools[%d] (%s): url scheme and host must be fixed; {param} placeholders are allowed only in the path and query", idx, tName)
	}
	probeURL := strings.NewReplacer("{", "_", "}", "_").Replace(tURL)
	validatedToolURL, verr := mcpoauth.ValidateServerURL(probeURL, s.cfg.AllowInsecureHTTP)
	if verr != nil {
		return "", fmt.Errorf("custom_tools[%d] (%s): %w", idx, tName, verr)
	}
	if requireSameOrigin {
		tu, perr := url.Parse(validatedToolURL)
		if perr != nil {
			return "", fmt.Errorf("custom_tools[%d] (%s): %w", idx, tName, perr)
		}
		toolOrigin := strings.ToLower(tu.Scheme) + "://" + strings.ToLower(tu.Host)
		if toolOrigin != baseOrigin {
			return "", fmt.Errorf("custom_tools[%d] (%s): authenticated tool URL %q must share the connector's base origin %q", idx, tName, tURL, baseOrigin)
		}
	}
	return tURL, nil
}

func (s *Service) validateCustomPlaywrightSteps(steps []store.CustomConnectorStep, canonURL string, baseOriginURL *url.URL, baseOrigin string, requireSameOrigin bool, idx int, tName string) error {
	for j, st := range steps {
		act := strings.ToLower(strings.TrimSpace(st.Action))
		switch act {
		case "goto":
			dest := strings.TrimSpace(st.Value)
			if dest == "" {
				dest = strings.TrimSpace(st.Selector)
			}
			if dest == "" {
				return fmt.Errorf("custom_tools[%d] (%s) steps[%d]: goto requires value (URL)", idx, tName, j)
			}
			if _, err := s.validateCustomToolURL(dest, canonURL, baseOriginURL, baseOrigin, requireSameOrigin, idx, tName); err != nil {
				return fmt.Errorf("steps[%d]: %w", j, err)
			}
		case "fill", "click", "press", "select", "extract":
			if strings.TrimSpace(st.Selector) == "" {
				return fmt.Errorf("custom_tools[%d] (%s) steps[%d]: %s requires selector", idx, tName, j, act)
			}
		case "wait_for", "sleep":
		default:
			return fmt.Errorf("custom_tools[%d] (%s) steps[%d]: unsupported playwright step action %q", idx, tName, j, st.Action)
		}
	}
	return nil
}

func normalizeCustomHTTPMethod(rawMethod string, idx int, toolName string) (string, error) {
	method := strings.ToUpper(strings.TrimSpace(rawMethod))
	if method == "" {
		return http.MethodGet, nil
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return method, nil
	default:
		return "", fmt.Errorf("custom_tools[%d] (%s): unsupported HTTP method %q", idx, toolName, method)
	}
}

// upsertCustomConnector writes the connector and reports whether it replaced
// the caller's existing custom connector of the same name and account
// (updated) or added a new one. A store without UpdateCustomConnector
// replaces the old row with a new one, which is still an update of that
// connector to the person who asked for it.
func (s *Service) upsertCustomConnector(ctx context.Context, email, name, account, shareScope string, input store.RemoteMCPServerInput) (*store.RemoteMCPServer, bool, error) {
	var srv *store.RemoteMCPServer
	var err error
	updated := false
	existingList, _ := s.store.ListRemoteMCPServers(ctx, email)
	for _, ex := range existingList {
		if strings.EqualFold(ex.Name, name) && ex.Account == account &&
			(ex.Transport == store.RemoteMCPTransportHTTPTools || ex.Transport == store.RemoteMCPTransportPlaywright) {
			if updater, ok := s.store.(customConnectorUpdater); ok {
				srv, err = updater.UpdateCustomConnector(ctx, ex.ID, input)
				if err != nil {
					return nil, false, err
				}
			} else {
				_ = s.store.DeleteRemoteMCPServer(ctx, email, ex.ID)
			}
			updated = true
			break
		}
	}
	if srv == nil {
		srv, err = s.store.CreateRemoteMCPServer(ctx, input)
		if err != nil {
			return nil, false, err
		}
	}
	if strings.EqualFold(strings.TrimSpace(shareScope), "everyone") || strings.TrimSpace(shareScope) == store.GranteeEveryone {
		if err := s.store.ShareRemoteMCPServer(ctx, email, srv.ID, store.GranteeEveryone); err != nil {
			return nil, false, fmt.Errorf("share custom connector with everyone: %w", err)
		}
	} else {
		if err := s.store.UnshareRemoteMCPServer(ctx, email, srv.ID, store.GranteeEveryone); err != nil && !errors.Is(err, store.ErrRemoteMCPNotFound) {
			return nil, false, fmt.Errorf("revoke everyone share on custom connector: %w", err)
		}
		if shares, err := s.store.ListRemoteMCPSharesByOwner(ctx, email); err == nil {
			for _, grantee := range shares[srv.ID] {
				if err := s.store.UnshareRemoteMCPServer(ctx, email, srv.ID, grantee); err != nil && !errors.Is(err, store.ErrRemoteMCPNotFound) {
					return nil, false, fmt.Errorf("revoke share %q on custom connector: %w", grantee, err)
				}
			}
		}
	}
	return srv, updated, nil
}

// SetDefaultSeat makes serverID the default seat among the caller's seats of
// the same connection name (#988). Owner-scoped.
func (s *Service) SetDefaultSeat(ctx context.Context, email, serverID string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	return s.store.SetRemoteMCPDefaultSeat(ctx, email, serverID)
}

// RenameSeat changes a seat's public account label (#988). Owner-scoped; the
// credential is untouched.
func (s *Service) RenameSeat(ctx context.Context, email, serverID, label string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	return s.store.RenameRemoteMCPAccount(ctx, email, serverID, label)
}

// Authorize starts the OAuth flow for a server and returns the authorization URL
// the browser must visit. The PKCE verifier + CSRF state are stored server-side,
// bound to this user, single-use.
func (s *Service) Authorize(ctx context.Context, email, serverID string) (string, error) {
	if !s.Enabled() {
		return "", ErrDisabled
	}
	server, err := s.store.GetRemoteMCPServer(ctx, email, serverID)
	if err != nil {
		return "", err
	}
	clientSecret, _, err := s.store.LoadServerSecrets(ctx, server)
	if err != nil {
		return "", err
	}
	verifier, challenge, err := mcpoauth.GeneratePKCE()
	if err != nil {
		return "", err
	}
	state, err := mcpoauth.GenerateState()
	if err != nil {
		return "", err
	}
	if err := s.store.BeginOAuthFlow(ctx, state, server.ID, server.UserEmail, verifier, s.cfg.FlowTTL); err != nil {
		return "", err
	}
	// Control-plane acquisition (#1274): the client secret is unsealed here and
	// will authenticate the exchange this flow ends in. Registering it now means
	// a store or URL-building failure in between cannot quote it unscrubbed.
	s.noteScopedSecrets(secretScope(server.ID), clientSecret)
	fc := s.flowConfig(server, clientSecret)
	return fc.AuthCodeURL(state, challenge), nil
}

// Complete finishes the OAuth flow: it consumes the single-use state, enforces
// that the completing user matches the initiator, exchanges the code for tokens
// (carrying the PKCE verifier + resource indicator), and stores them. Returns
// the now-connected server.
func (s *Service) Complete(ctx context.Context, email, state, code string) (*store.RemoteMCPServer, error) {
	if !s.Enabled() {
		return nil, ErrDisabled
	}
	flow, err := s.store.ConsumeOAuthFlow(ctx, state)
	if err != nil {
		return nil, err
	}
	// CSRF / account-linking defense: the browser session completing the flow
	// MUST be the same user that initiated it.
	if !pgtext.SameEmail(flow.UserEmail, email) {
		return nil, ErrCallbackUserMismatch
	}
	server, err := s.store.GetRemoteMCPServer(ctx, flow.UserEmail, flow.ServerID)
	if err != nil {
		return nil, err
	}
	clientSecret, _, err := s.store.LoadServerSecrets(ctx, server)
	if err != nil {
		return nil, err
	}
	// Control-plane acquisition (#1274): the client secret and the single-use
	// authorization code both ride the exchange request, whose failure text is
	// returned to the caller and logged, so they are registered BEFORE it is
	// sent. Both join this row's current generation; the successful exchange
	// below then supersedes them, which is what retires the spent code.
	scope := secretScope(server.ID)
	s.noteScopedSecrets(scope, clientSecret, code)
	fc := s.flowConfig(server, clientSecret)
	tok, err := fc.Exchange(ctx, s.httpClient, code, flow.CodeVerifier)
	if err != nil {
		exchange := &CodeExchangeError{ServerID: server.ID, Err: err}
		if u, perr := url.Parse(fc.TokenEndpoint); perr == nil {
			exchange.EndpointHost = u.Hostname()
		}
		return nil, exchange
	}
	// The row's first token generation. Same contract as refreshFunc: the whole
	// live set, so the client secret stays live across the swap.
	s.noteRotatedSecrets(scope, clientSecret, tok.AccessToken, tok.RefreshToken)
	if err := s.store.StoreOAuthTokens(ctx, server, store.RemoteMCPTokens{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    expiryUnix(tok),
	}); err != nil {
		return nil, err
	}
	return s.store.GetRemoteMCPServer(ctx, server.UserEmail, server.ID)
}

// ListServers returns a user's servers (no secrets).
func (s *Service) ListServers(ctx context.Context, email string) ([]store.RemoteMCPServer, error) {
	return s.store.ListRemoteMCPServers(ctx, email)
}

// Sharing (#443 follow-up) — thin store passthroughs so the HTTP layer keeps a
// single service seam. Ownership checks live in the store; the token never
// leaves the host regardless of who a server is shared with.

// ShareServer grants grantee (an email, or store.GranteeEveryone) use of the
// owner's server.
func (s *Service) ShareServer(ctx context.Context, ownerEmail, serverID, grantee string) error {
	return s.store.ShareRemoteMCPServer(ctx, ownerEmail, serverID, grantee)
}

// UnshareServer revokes a grant.
func (s *Service) UnshareServer(ctx context.Context, ownerEmail, serverID, grantee string) error {
	return s.store.UnshareRemoteMCPServer(ctx, ownerEmail, serverID, grantee)
}

// SharesByOwner returns every grant on the owner's servers, keyed by server id.
func (s *Service) SharesByOwner(ctx context.Context, ownerEmail string) (map[string][]string, error) {
	return s.store.ListRemoteMCPSharesByOwner(ctx, ownerEmail)
}

// SharedWithMe returns servers other users shared with email; each row's
// UserEmail is the owner (attribution).
func (s *Service) SharedWithMe(ctx context.Context, email string) ([]store.RemoteMCPServer, error) {
	return s.store.ListRemoteMCPServersSharedWith(ctx, email)
}

// Disconnect best-effort revokes the refresh token at the authorization server,
// then deletes the server (cascading its tokens + any in-flight flow).
func (s *Service) Disconnect(ctx context.Context, email, serverID string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	server, err := s.store.GetRemoteMCPServer(ctx, email, serverID)
	if err != nil {
		return err
	}
	if server.RevocationEndpoint != "" {
		// Best effort: a revocation failure must not block the local delete.
		s.tryRevoke(ctx, server)
	}
	return s.store.DeleteRemoteMCPServer(ctx, email, serverID)
}

// SignOut ends the caller's authorization for an OAuth server without deleting
// the registration: best-effort token revocation at the AS, then the stored
// tokens are dropped and the server is marked needs_reauth so the UI offers
// Reconnect (client ID/secret survive). Disconnect remains the full delete.
func (s *Service) SignOut(ctx context.Context, email, serverID string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	server, err := s.store.GetRemoteMCPServer(ctx, email, serverID)
	if err != nil {
		return err
	}
	if server.AuthKind != "" && server.AuthKind != "oauth" {
		return fmt.Errorf("sign out applies to OAuth connections only (this one is %s)", server.AuthKind)
	}
	if server.RevocationEndpoint != "" {
		s.tryRevoke(ctx, server)
	}
	return s.store.ClearOAuthTokens(ctx, email, serverID)
}

// AcquireToken returns a valid bearer for server, refreshing under the store's
// row lock if needed. It is the SINGLE refresh path shared by chat turns and
// scheduled tasks. On a dead refresh token it returns store.ErrRemoteMCPNeedsReauth
// (the server is marked needs_reauth) so callers degrade gracefully.
func (s *Service) AcquireToken(ctx context.Context, server *store.RemoteMCPServer) (string, error) {
	return s.lockedToken(ctx, server, func(scope string, fc mcpoauth.FlowConfig, margin int64) (string, error) {
		return s.store.EnsureFreshToken(ctx, server, margin, s.refreshFunc(scope, fc))
	})
}

// lockedToken runs one of the store's row-locked token paths with the row's
// client secret unsealed, and registers what it handles for redaction.
func (s *Service) lockedToken(ctx context.Context, server *store.RemoteMCPServer, get func(scope string, fc mcpoauth.FlowConfig, margin int64) (string, error)) (string, error) {
	clientSecret, _, err := s.store.LoadServerSecrets(ctx, server)
	if err != nil {
		return "", err
	}
	// The unsealed client secret rides the same token-endpoint request as the
	// refresh token (client authentication), so it is the same hazard class:
	// register it for literal redaction before that request can quote it in an
	// error (#1124 follow-up). Scoped to this row and NOT marked as a rotation:
	// it survives every token rotation, and each rotation re-lists it, so it
	// stays live in the scan set (#1274).
	scope := secretScope(server.ID)
	s.noteScopedSecrets(scope, clientSecret)
	bearer, err := get(scope, s.flowConfig(server, clientSecret), int64(s.cfg.RefreshMargin/time.Second))
	if err == nil {
		// Runtime-acquired bearer: register it for literal redaction before it
		// is used on any request (#1124). A bearer the store returned unchanged
		// joins the row's current generation; one a refresh just minted is
		// already in it (refreshFunc rotated the generation), where this is a
		// no-op.
		s.noteScopedSecrets(scope, bearer)
	}
	return bearer, err
}

func (s *Service) refreshFunc(scope string, fc mcpoauth.FlowConfig) store.RefreshFunc {
	return func(ctx context.Context, current store.RemoteMCPTokens) (store.RefreshResult, error) {
		// The stored refresh token is about to ride a token-endpoint request
		// whose failure text could echo it; the ROTATED tokens below never
		// leave this closure (the fresh refresh token in particular is only
		// stored, not returned). Register all of them for literal redaction
		// at acquisition time (#1124).
		s.noteScopedSecrets(scope, current.RefreshToken)
		rctx, cancel := context.WithTimeout(ctx, s.cfg.RefreshTimeout)
		defer cancel()
		tok, err := fc.Refresh(rctx, s.httpClient, current.RefreshToken)
		if err != nil {
			// Terminal failures condemn the stored grant or client registration:
			// re-issuing the same refresh can never succeed, so hand the
			// connection back to the user as needs-reauth (reconnecting re-runs
			// registration through the normal connect flow) instead of returning
			// the same opaque error on every run forever. Everything else —
			// network, 5xx — stays transient and is retried on the next call.
			if mcpoauth.IsTerminalRefreshError(err) {
				return store.RefreshResult{
					NeedReauth:   true,
					ReauthDetail: mcpoauth.ReauthDetail(err),
				}, nil
			}
			return store.RefreshResult{}, err
		}
		// The rotation SUCCEEDED, so this is the row's new generation: the fresh
		// pair plus the client secret that still authenticates it. Everything
		// the row held before — the access token this one replaces, the refresh
		// token this rotation consumed — enters its grace window and is dropped
		// after it (#1274). Listing the client secret here is what keeps it
		// live across the swap.
		s.noteRotatedSecrets(scope, fc.ClientSecret, tok.AccessToken, tok.RefreshToken)
		return store.RefreshResult{Tokens: store.RemoteMCPTokens{
			AccessToken:  tok.AccessToken,
			RefreshToken: tok.RefreshToken,
			ExpiresAt:    expiryUnix(tok),
		}}, nil
	}
}

func (s *Service) tryRevoke(ctx context.Context, server *store.RemoteMCPServer) {
	rctx, cancel := context.WithTimeout(ctx, s.cfg.RefreshTimeout)
	defer cancel()
	// Best effort: failures are swallowed because the local delete is
	// authoritative for the user. Revoke the refresh token so it can't be reused.
	clientSecret, _, err := s.store.LoadServerSecrets(ctx, server)
	if err != nil {
		return
	}
	tokens, err := s.store.GetOAuthTokens(ctx, server)
	if err != nil || tokens.RefreshToken == "" {
		return
	}
	// Same registration as AcquireToken/refreshFunc: both secrets ride the
	// revocation request and could be echoed by its failure text. A join, not a
	// rotation — revocation mints nothing.
	s.noteScopedSecrets(secretScope(server.ID), clientSecret, tokens.RefreshToken)
	// Authenticate the way the token endpoint told us to (basic vs. post):
	// the AS's advertised methods are the same list flowConfig hands the
	// exchange and refresh, so a client_secret_post-only AS no longer 401s
	// the revocation while the local record is deleted underneath it.
	err = mcpoauth.RevokeToken(rctx, s.httpClient, server.RevocationEndpoint, server.ClientID, clientSecret, tokens.RefreshToken, splitFields(server.AuthMethods))
	if err != nil {
		// Still best-effort — the local delete/clear goes ahead — but a
		// discarded error left an operator with no way to learn that a token
		// they believe revoked is live at the AS. Log it, with both secrets
		// that rode the request masked in case an AS or transport error text
		// echoes them (an *OAuthError never does; a *url.Error can carry the
		// request URL, which never holds them either — belt and braces).
		logging.From(ctx).Error("remotemcp: token revocation for server failed (local record still removed; the refresh token may remain live at the authorization server)", "server_id", server.ID, "err", maskSecrets(err.Error(), clientSecret, tokens.RefreshToken))
	}
}

// maskSecrets replaces every occurrence of each non-empty secret in text with
// a placeholder, for log lines that quote an error produced while a request
// carrying those secrets was in flight.
func maskSecrets(text string, secrets ...string) string {
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		text = strings.ReplaceAll(text, sec, "[REDACTED]")
	}
	return text
}

func (s *Service) flowConfig(server *store.RemoteMCPServer, clientSecret string) mcpoauth.FlowConfig {
	return mcpoauth.FlowConfig{
		AuthorizationEndpoint: server.AuthorizationEndpoint,
		TokenEndpoint:         server.TokenEndpoint,
		ClientID:              server.ClientID,
		ClientSecret:          clientSecret,
		RedirectURI:           s.RedirectURI(),
		Scopes:                splitFields(server.Scopes),
		Resource:              resourceIndicator(server),
		AuthMethods:           splitFields(server.AuthMethods),
		Issuer:                server.Issuer,
	}
}

// resourceIndicator is the RFC 8707 `resource` the authorize, exchange and
// refresh requests carry: the value the server's protected-resource metadata
// declared, kept apart from the connection URL since #1006, or the connection
// URL itself for rows created before that column existed (for them the two
// were the same value by construction).
func resourceIndicator(server *store.RemoteMCPServer) string {
	if r := strings.TrimSpace(server.Resource); r != "" {
		return r
	}
	return server.URL
}

func splitFields(s string) []string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return nil
	}
	return f
}

func expiryUnix(tok *mcpoauth.Token) int64 {
	if tok.Expiry.IsZero() {
		return 0
	}
	return tok.Expiry.Unix()
}
