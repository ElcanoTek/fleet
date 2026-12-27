package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcpoauth"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/secretbox"
	"github.com/ElcanoTek/fleet/internal/store"
)

// Per-user remote (hosted) MCP server + OAuth endpoints (#443). Every handler
// is behind auth+membership, so userFromCtx is a provisioned user's email. The
// service enforces per-user scoping and never returns secrets in any response.

// remoteMCPEnabled reports whether the feature is usable; handlers short-circuit
// with a clear 503 otherwise so the UI can render "not configured".
func (s *Server) remoteMCPReady(w http.ResponseWriter) bool {
	if s.remoteMCP == nil || !s.remoteMCP.Enabled() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"remote_mcp_disabled","detail":"remote MCP OAuth is not configured on this server (set FLEET_MCP_OAUTH_ENCRYPTION_KEY and FLEET_PUBLIC_BASE_URL)"}`))
		return false
	}
	return true
}

type addRemoteMCPRequest struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	AuthMode string `json:"auth,omitempty"`
	// Account is the seat label for a further login under an existing name
	// (#988); empty adds the unlabeled seat.
	Account string `json:"account,omitempty"`
	// Optional manual client credentials for an AS without dynamic registration.
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	// api_key mode: the key is write-only (sealed at rest, never in a response);
	// the header is the NAME to send it under ("" = Authorization: Bearer).
	APIKey       string `json:"api_key,omitempty"`
	APIKeyHeader string `json:"api_key_header,omitempty"`
	APIKeyQuery  string `json:"api_key_query,omitempty"`
	// APIKeyPrefix is the scheme the directory entry declares in front of the
	// key under api_key_header; the form forwards it, the user never types it.
	APIKeyPrefix string `json:"api_key_prefix,omitempty"`
}

// probedServerResponse is the add reply for a connection the service
// validated with a real handshake: the row plus what the probe learned.
// key_verified is present only for api_key connections (see
// remotemcp.ProbeReport); open and OAuth adds carry no key to verify.
type probedServerResponse struct {
	*store.RemoteMCPServer
	ToolCount   int   `json:"tool_count"`
	KeyVerified *bool `json:"key_verified,omitempty"`
}

func keyVerifiedField(authKind string, report remotemcp.ProbeReport) *bool {
	if authKind != store.RemoteMCPAuthAPIKey {
		return nil
	}
	v := report.KeyVerified
	return &v
}

// remoteMCPServers handles GET (list) and POST (add) on /remote-mcp-servers.
func (s *Server) remoteMCPServers(w http.ResponseWriter, r *http.Request) {
	if !s.remoteMCPReady(w) {
		return
	}
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
		servers, err := s.remoteMCP.ListServers(r.Context(), user)
		if err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		if servers == nil {
			servers = []store.RemoteMCPServer{}
		}
		// Sharing decorations: the grants on the user's own servers (owner-only
		// management surface) and the servers others shared WITH them (usable in
		// their runs; read-only here, with the owner named for attribution).
		shares, err := s.remoteMCP.SharesByOwner(r.Context(), user)
		if err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		sharedRows, err := s.remoteMCP.SharedWithMe(r.Context(), user)
		if err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		// The directory as it is served (effectiveRemoteCatalog): own rows
		// carry its drift (F13) — a shared row carries none, since only the
		// owner can act on it — and both carry its card copy.
		catalog := s.effectiveRemoteCatalog(r.Context())
		sharedWithMe := make([]sharedServerView, 0, len(sharedRows))
		for _, m := range sharedRows {
			dn, d := catalogCopyFor(catalog, m.Transport, m.Name, m.URL)
			sharedWithMe = append(sharedWithMe, sharedServerView{RemoteMCPServer: m, Owner: m.UserEmail, DisplayName: dn, Description: d})
		}
		views := make([]remoteServerView, 0, len(servers))
		for _, row := range servers {
			dn, d := catalogCopyFor(catalog, row.Transport, row.Name, row.URL)
			views = append(views, remoteServerView{RemoteMCPServer: row, CatalogDrift: driftFromCatalog(row, catalog), DisplayName: dn, Description: d})
		}
		writeJSON(w, r, map[string]any{
			"servers":        views,
			"shares":         shares,
			"shared_with_me": sharedWithMe,
		})
	case http.MethodPost:
		var req addRemoteMCPRequest
		if !decodeJSONBody(w, r, &req) {
			return
		}
		if err := s.checkRemoteMCPNameCollision(req.Name); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		clientID := req.ClientID
		clientSecret := req.ClientSecret
		if strings.TrimSpace(clientID) == "" && s.clientConfig != nil {
			if cid, csec, ok := operatorOAuthClientFor(req.Name, req.URL, req.AuthMode, s.clientConfig.RemoteMCPCatalog); ok {
				clientID = cid
				clientSecret = csec
			}
		}
		server, report, err := s.remoteMCP.AddServer(r.Context(), remotemcp.AddServerInput{
			Email:        user,
			Name:         req.Name,
			Account:      req.Account,
			URL:          req.URL,
			AuthMode:     req.AuthMode,
			ClientID:     clientID,
			ClientSecret: clientSecret,
			APIKey:       req.APIKey,
			APIKeyHeader: req.APIKeyHeader,
			APIKeyQuery:  req.APIKeyQuery,
			APIKeyPrefix: req.APIKeyPrefix,
		})
		if err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		// Probed adds (open/api_key) validated the connection with a real MCP
		// handshake; surface the observed tool count so the UI can confirm
		// "connected — N tools" instead of a bare "added", and for api_key
		// adds whether the key itself was proven (a read-only tool call) or
		// only the reachability — the card words its confirmation on that.
		if report.ToolCount >= 0 {
			writeJSON(w, r, probedServerResponse{server, report.ToolCount, keyVerifiedField(server.AuthKind, report)})
			return
		}
		writeJSON(w, r, server)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// remoteMCPServerByID handles DELETE /remote-mcp-servers/{id},
// POST /remote-mcp-servers/{id}/authorize, POST .../{id}/default and
// PUT .../{id}/account (#988 seats), plus the share/key/signout sub-routes.
func (s *Server) remoteMCPServerByID(w http.ResponseWriter, r *http.Request) {
	if !s.remoteMCPReady(w) {
		return
	}
	user := userFromCtx(r.Context())
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/remote-mcp-servers/"), "/")
	if rest == "" {
		http.Error(w, "server id required", http.StatusBadRequest)
		return
	}
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	sub := ""
	if len(parts) == 2 {
		sub = parts[1]
	}

	switch {
	case sub == "shares" && r.Method == http.MethodPost:
		var req shareRequest
		if !decodeJSONBody(w, r, &req) {
			return
		}
		if err := s.remoteMCP.ShareServer(r.Context(), user, id, req.Grantee); err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(sub, "shares/") && r.Method == http.MethodDelete:
		grantee, err := url.PathUnescape(strings.TrimPrefix(sub, "shares/"))
		if err != nil || grantee == "" {
			http.Error(w, "grantee required", http.StatusBadRequest)
			return
		}
		if err := s.remoteMCP.UnshareServer(r.Context(), user, id, grantee); err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case sub == "key" && r.Method == http.MethodPut:
		// Rotate / correct an api_key connection's key. Write-only: the key is
		// sealed at rest and never appears in any response. The new key is
		// validated with a real MCP handshake before it replaces the old one;
		// the probed tool count comes back for the UI's confirmation notice.
		var req struct {
			APIKey string `json:"api_key"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		report, err := s.remoteMCP.SetAPIKey(r.Context(), user, id, req.APIKey)
		if err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		writeJSON(w, r, struct {
			OK          bool  `json:"ok"`
			ToolCount   int   `json:"tool_count"`
			KeyVerified *bool `json:"key_verified,omitempty"`
		}{true, report.ToolCount, keyVerifiedField(store.RemoteMCPAuthAPIKey, report)})
	case sub == "default" && r.Method == http.MethodPost:
		// Make this seat the default among the caller's seats of the same
		// connection name (#988). Owner-only; idempotent.
		if err := s.remoteMCP.SetDefaultSeat(r.Context(), user, id); err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case sub == "account" && r.Method == http.MethodPut:
		// Rename a seat's public label (#988). The credential is untouched.
		var req struct {
			Account string `json:"account"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		if err := s.remoteMCP.RenameSeat(r.Context(), user, id, req.Account); err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case sub == "signout" && r.Method == http.MethodPost:
		if err := s.remoteMCP.SignOut(r.Context(), user, id); err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case sub == "authorize" && r.Method == http.MethodPost:
		authURL, err := s.remoteMCP.Authorize(r.Context(), user, id)
		if err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		writeJSON(w, r, map[string]any{"redirect_url": authURL})
	case sub == "" && r.Method == http.MethodDelete:
		if err := s.remoteMCP.Disconnect(r.Context(), user, id); err != nil {
			s.remoteMCPError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// shareRequest grants use of a connection to another user on this box
// ("grantee" is a user email, or "*" for everyone).
type shareRequest struct {
	Grantee string `json:"grantee"`
}

// sharedServerView is a server another user shared with the caller: the normal
// row plus the owner's email for attribution (UserEmail itself never
// serializes).
type sharedServerView struct {
	store.RemoteMCPServer
	Owner string `json:"owner"`
	// The directory card's label and sentence (catalogCopyFor), as on the
	// owner's own rows; absent for a server added by hand.
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
}

type oauthCallbackRequest struct {
	State string `json:"state"`
	Code  string `json:"code"`
	// Error carries an OAuth error code (e.g. access_denied) the AS returned to
	// the redirect instead of a code — the user declined or the AS rejected.
	Error string `json:"error,omitempty"`
}

// remoteMCPOAuthCallback completes an OAuth flow. The browser-facing web-tier
// callback route relays the AS's redirect (code + state, or an error) here; we
// never expose chat-server to the browser directly. The completing user (the
// request principal) must equal the user who initiated the flow — enforced in the
// service via the stored, single-use state.
func (s *Server) remoteMCPOAuthCallback(w http.ResponseWriter, r *http.Request) {
	if !s.remoteMCPReady(w) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user := userFromCtx(r.Context())
	var req oauthCallbackRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.Error != "" {
		// The user declined or the AS errored; surface it without treating it as a
		// server failure.
		writeJSONStatus(w, r, http.StatusBadRequest, map[string]any{"error": "authorization_failed", "detail": req.Error})
		return
	}
	if req.State == "" || req.Code == "" {
		http.Error(w, "missing state or code", http.StatusBadRequest)
		return
	}
	server, err := s.remoteMCP.Complete(r.Context(), user, req.State, req.Code)
	if err != nil {
		logOAuthCallbackRefused(r.Context(), user, err)
		s.remoteMCPError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"ok": true, "server_id": server.ID, "name": server.Name, "status": server.Status})
}

// logOAuthCallbackRefused writes the one line an administrator reads when a
// person reports that a connection's sign-in "couldn't be completed": the
// page they saw says only that (the gateway sends authorization_failed for
// every refusal here), and nothing else recorded why. Every value is fleet's
// own: reason is one of oauthCallbackRefusalReason's, oauth_error one of
// loggedOAuthErrorCodes or "other", and the rest are the connection's id,
// the token endpoint's host and an HTTP status. Never the error's text, the
// provider's error_description or a response body: those can carry what the
// provider echoed of the request, the authorization code among it. A database
// failure is logged as an internal error already (writeInternalErrorFromHelper),
// and ErrDisabled is a configuration the page words itself.
func logOAuthCallbackRefused(ctx context.Context, user string, err error) {
	if errors.Is(err, remotemcp.ErrDisabled) || IsDatabaseError(err) {
		return
	}
	attrs := []any{"user", safe.LogSafe(user), "reason", oauthCallbackRefusalReason(err)}
	var exchange *remotemcp.CodeExchangeError
	if errors.As(err, &exchange) {
		attrs = append(attrs, "server_id", safe.LogSafe(exchange.ServerID), "endpoint_host", loggedEndpointHost(exchange.EndpointHost))
	}
	var refusal *mcpoauth.OAuthError
	if errors.As(err, &refusal) {
		attrs = append(attrs, "oauth_error", loggedOAuthErrorCode(refusal.Code), "http_status", refusal.HTTPStatus)
	}
	logging.From(ctx).Warn("remote-mcp: oauth callback refused", attrs...)
}

// oauthCallbackRefusalReason names why Complete refused a sign-in.
func oauthCallbackRefusalReason(err error) string {
	var refusal *mcpoauth.OAuthError
	var exchange *remotemcp.CodeExchangeError
	switch {
	case errors.Is(err, store.ErrOAuthFlowNotFound):
		return "flow_expired_or_used"
	case errors.Is(err, remotemcp.ErrCallbackUserMismatch):
		return "user_mismatch"
	case errors.Is(err, store.ErrRemoteMCPNotFound):
		return "server_gone"
	case errors.Is(err, store.ErrUserNotFound):
		return "account_gone"
	case errors.As(err, &refusal):
		// The token endpoint answered with an OAuth error.
		return "exchange_refused"
	case errors.As(err, &exchange):
		// The token request failed otherwise: the endpoint could not be
		// reached, or its answer was not a token.
		return "exchange_transport"
	default:
		return "other"
	}
}

// loggedOAuthErrorCodes are the token-endpoint error codes the refusal line
// names as the provider sent them: RFC 6749 §5.2's, RFC 8707's
// invalid_target, and GitHub's own spellings. Any other code is logged as
// "other": the provider writes that field, so a value of its choosing does
// not go into the log.
var loggedOAuthErrorCodes = []string{
	"invalid_request", "invalid_client", "invalid_grant", "unauthorized_client",
	"unsupported_grant_type", "invalid_scope", "invalid_target",
	"bad_verification_code", "incorrect_client_credentials", "redirect_uri_mismatch",
}

// asciiHostName is a host name the refusal line writes as it is: letters,
// digits, hyphens and dots, at most 253 characters (a DNS name's limit).
var asciiHostName = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)

// loggedEndpointHost is the token endpoint's host for the refusal line, or
// "invalid": the host comes from the provider's metadata, so one written
// with other characters (bidirectional controls, other scripts, an address
// in brackets) or longer than a host name can be is not written to the log.
func loggedEndpointHost(host string) string {
	if !asciiHostName.MatchString(host) {
		return "invalid"
	}
	return host
}

// tokenHTTPStatusCode is the code mcpoauth gives a refusal whose body named
// none (http_<status>).
var tokenHTTPStatusCode = regexp.MustCompile(`^http_[1-5][0-9]{2}$`)

func loggedOAuthErrorCode(code string) string {
	if slices.Contains(loggedOAuthErrorCodes, code) || tokenHTTPStatusCode.MatchString(code) {
		return code
	}
	return "other"
}

// remoteMCPError maps service/store errors to HTTP statuses. fleet's own error
// text is non-secret (the service never embeds tokens in errors), but the
// default branch below relays a WRAPPED upstream failure — a discovery, DCR or
// add-time probe error whose text comes from the vendor and can quote the
// credential we just sent it (an echoed Authorization header, a URL carrying a
// query-parameter key). Those credentials are registered as redaction literals
// at acquisition (remotemcp's control-plane observer, #1274), so run the
// relayed text through the process-wide scrubber: it is the redactor that sees
// this error string, and pattern-matching alone would miss a novel bare token.
func (s *Server) remoteMCPError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case writeAccountGone(w, err):
	case errors.Is(err, store.ErrRemoteMCPNotFound):
		http.Error(w, "remote MCP server not found", http.StatusNotFound)
	case errors.Is(err, store.ErrOAuthFlowNotFound):
		http.Error(w, "authorization session expired or already used — start the connection again", http.StatusConflict)
	case errors.Is(err, store.ErrRemoteMCPNeedsReauth):
		http.Error(w, "this connection needs to be re-authorized", http.StatusConflict)
	case errors.Is(err, secretbox.ErrWrongKey):
		// The reader is the connection's owner, not the operator: no env names.
		http.Error(w, "this connection's saved credential cannot be read on this server (its encryption key changed, for example after a restore) — remove the connection and add it again, or ask your administrator to put the previous key back", http.StatusConflict)
	case errors.Is(err, store.ErrRemoteMCPSeatExists):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrRemoteMCPAccountInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, remotemcp.ErrManualClientRequired):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, remotemcp.ErrClientSecretRequired):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, remotemcp.ErrDisabled):
		http.Error(w, "remote MCP OAuth is not configured", http.StatusServiceUnavailable)
	case IsDatabaseError(err):
		writeInternalErrorFromHelper(w, r, err)
	default:
		// Discovery / DCR / network / bad-URL failures: a 400 keeps it
		// actionable (the user can fix the URL or try a different server),
		// with any credential redacted.
		http.Error(w, agentcore.RedactSecrets(err.Error()), http.StatusBadRequest)
	}
}

// operatorOAuthClientFor looks up an operator-provisioned OAuth client for a
// directory entry when the user submits a one-click OAuth add (empty ClientID).
// The requested URL must canonicalize to the catalog entry's own URL (or one of
// its declared URLVariants) so a custom "Add remote server" request that reuses
// a catalog name with an arbitrary third-party URL can never receive or seal
// the operator's OAuth client credentials.
func operatorOAuthClientFor(name, rawURL, authMode string, catalog []clientconfig.RemoteMCPCatalogEntry) (clientID, clientSecret string, ok bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", false
	}
	auth := strings.ToLower(strings.TrimSpace(authMode))
	if auth != "" && auth != store.RemoteMCPAuthOAuth {
		return "", "", false
	}
	canonURL, err := mcpoauth.CanonicalResourceURI(strings.TrimSpace(rawURL))
	if err != nil {
		return "", "", false
	}
	for i := range catalog {
		e := catalog[i]
		if strings.TrimSpace(e.Name) != name {
			continue
		}
		cid, csec, found := e.EffectiveOAuthClient()
		if !found {
			return "", "", false
		}
		if !catalogEntryMatchesURL(e, canonURL) {
			return "", "", false
		}
		return cid, csec, true
	}
	return "", "", false
}

func catalogEntryMatchesURL(e clientconfig.RemoteMCPCatalogEntry, canonURL string) bool {
	rawTemplate := strings.TrimSpace(e.URL)
	if strings.Contains(rawTemplate, "{") {
		if tenantTemplateMatchesURL(rawTemplate, canonURL) {
			return true
		}
	} else if c, err := mcpoauth.CanonicalResourceURI(rawTemplate); err == nil && c == canonURL {
		return true
	}
	return onListedVariant(catalogURLVariants(e.URLVariants), canonURL)
}

// tenantTemplateMatchesURL reports whether canonURL is a concrete instantiation
// of an https:// catalog URL template carrying {placeholder} tokens (such as
// "https://mcp.dev.azure.com/{organization}"). The template's host must end
// with a literal registrable domain suffix (never a bare "{host}" placeholder)
// and each {placeholder} matches a single non-empty DNS label or path segment,
// except a path placeholder whose name ends in "_path" (Salesforce's
// {server_path}: "platform/sobject-reads" or "sandbox/platform/sobject-reads"),
// which matches one or more non-empty segments. A "." or ".." segment never
// matches, so no placeholder can climb out of the template's fixed path prefix.
func tenantTemplateMatchesURL(rawTemplate, canonURL string) bool {
	if !strings.HasPrefix(rawTemplate, "https://") {
		return false
	}
	rest := strings.TrimPrefix(rawTemplate, "https://")
	slash := strings.IndexByte(rest, '/')
	hostTpl := rest
	pathTpl := ""
	if slash >= 0 {
		hostTpl = rest[:slash]
		pathTpl = strings.TrimRight(rest[slash:], "/")
	}
	if hostTpl == "" || strings.HasSuffix(hostTpl, "}") {
		return false
	}
	// Require a fixed literal domain suffix after any subdomain placeholder,
	// separated by a DNS label boundary (".").
	literalHost := hostTpl
	if idx := strings.LastIndexByte(hostTpl, '}'); idx >= 0 {
		suffix := hostTpl[idx+1:]
		if !strings.HasPrefix(suffix, ".") {
			return false
		}
		literalHost = strings.TrimPrefix(suffix, ".")
	}
	if !strings.Contains(literalHost, ".") {
		return false
	}
	hostPattern, ok := templatePartToRegex(strings.ToLower(hostTpl), func(string) string { return `[a-z0-9-]+` })
	if !ok {
		return false
	}
	pathPattern, ok := templatePartToRegex(pathTpl, func(name string) string {
		if strings.HasSuffix(name, "_path") {
			return `[^/?#@]+(?:/[^/?#@]+)*`
		}
		return `[^/?#@]+`
	})
	if !ok {
		return false
	}
	re, err := regexp.Compile(`^https://` + hostPattern + pathPattern + `$`)
	if err != nil {
		return false
	}
	return re.MatchString(canonURL) && !hasDotSegment(canonURL)
}

// hasDotSegment reports whether rawURL's path carries a "." or ".." segment,
// escaped or not (%2e%2e). A server could resolve one against the template's
// fixed prefix, so a URL that has one is never an instantiation of a template.
func hasDotSegment(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return true
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if s, err := url.PathUnescape(seg); err != nil || s == "." || s == ".." {
			return true
		}
	}
	return false
}

func templatePartToRegex(part string, placeholderPattern func(name string) string) (string, bool) {
	var sb strings.Builder
	for len(part) > 0 {
		open := strings.IndexByte(part, '{')
		if open < 0 {
			if strings.ContainsRune(part, '}') {
				return "", false
			}
			sb.WriteString(regexp.QuoteMeta(part))
			break
		}
		if strings.ContainsRune(part[:open], '}') {
			return "", false
		}
		sb.WriteString(regexp.QuoteMeta(part[:open]))
		part = part[open+1:]
		closeIdx := strings.IndexByte(part, '}')
		if closeIdx <= 0 {
			return "", false
		}
		sb.WriteString(placeholderPattern(part[:closeIdx]))
		part = part[closeIdx+1:]
	}
	return sb.String(), true
}
