package ms365mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	pkceStoreTTL        = 15 * time.Minute
	pkceStoreMaxEntries = 4096
	pkceStoreMaxPerIP   = 64
)

var defaultLoopbackRedirectPatterns = []string{
	"http://localhost:*",
	"http://127.0.0.1:*",
	"http://[::1]:*",
	"https://localhost:*",
	"https://127.0.0.1:*",
	"https://[::1]:*",
}

type pkceEntry struct {
	clientIP            string // the pkceClientKey bucket, not the raw address
	state               string
	clientCodeChallenge string
	serverCodeVerifier  string
	scope               string
	createdAt           time.Time
}

type pkceStore struct {
	mu            sync.Mutex
	entries       []pkceEntry
	refreshGrants map[string]string
}

func (p *pkceStore) putRefreshGrant(refreshToken, scope string) {
	if strings.TrimSpace(refreshToken) == "" || strings.TrimSpace(scope) == "" {
		return
	}
	key := computeS256Challenge(refreshToken)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refreshGrants == nil {
		p.refreshGrants = make(map[string]string)
	}
	if len(p.refreshGrants) >= pkceStoreMaxEntries {
		for k := range p.refreshGrants {
			delete(p.refreshGrants, k)
			break
		}
	}
	p.refreshGrants[key] = scope
}

func (p *pkceStore) lookupRefreshGrant(refreshToken string) (string, bool) {
	if strings.TrimSpace(refreshToken) == "" {
		return "", false
	}
	key := computeS256Challenge(refreshToken)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refreshGrants == nil {
		return "", false
	}
	scope, ok := p.refreshGrants[key]
	return scope, ok
}

func (p *pkceStore) sweepLocked(now time.Time) {
	kept := p.entries[:0]
	for _, e := range p.entries {
		if now.Sub(e.createdAt) <= pkceStoreTTL {
			kept = append(kept, e)
		}
	}
	p.entries = kept
}

// pkceClientKey is the quota bucket a pending authorization flow counts
// against. An IPv4 client is its own address. An IPv6 client is its /64: a
// single subscriber or host is routinely handed a whole /64 and can rotate
// through its 2^64 addresses at will, so keying on the exact address would
// give one caller an unlimited number of per-client quotas. An IPv4-mapped
// IPv6 address is unmapped first. A value that is not an IP address (no
// RemoteAddr in tests, an unusual proxy) is used as it stands.
func pkceClientKey(clientIP string) string {
	clientIP = strings.TrimSpace(clientIP)
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return clientIP
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

func (p *pkceStore) put(clientIP, state, clientCodeChallenge, serverCodeVerifier, scope string) bool {
	clientKey := pkceClientKey(clientIP)
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()

	p.sweepLocked(now)
	entry := pkceEntry{
		clientIP:            clientKey,
		state:               state,
		clientCodeChallenge: clientCodeChallenge,
		serverCodeVerifier:  serverCodeVerifier,
		scope:               scope,
		createdAt:           now,
	}
	for i := range p.entries {
		if p.entries[i].clientCodeChallenge == clientCodeChallenge ||
			(state != "" && p.entries[i].state == state && p.entries[i].clientIP == clientKey) {
			p.entries[i] = entry
			return true
		}
	}
	if clientKey != "" {
		perClient := 0
		for _, e := range p.entries {
			if e.clientIP == clientKey {
				perClient++
			}
		}
		if perClient >= pkceStoreMaxPerIP {
			return false
		}
	}
	if len(p.entries) >= pkceStoreMaxEntries {
		p.evictForLocked(clientKey)
	}
	p.entries = append(p.entries, entry)
	return true
}

// evictForLocked frees one slot in a full store for a new flow from
// clientKey by dropping the oldest pending flow of the client holding the
// most of them (the caller's own oldest when it is among the largest). The
// global cap therefore never refuses a newcomer: callers who spread a flood
// across many subnets displace their own flows first, and a client with one
// pending sign-in loses it only once every other client is down to one too.
// The per-client cap above still bounds what any single bucket can hold.
func (p *pkceStore) evictForLocked(clientKey string) {
	counts := make(map[string]int, len(p.entries))
	for _, e := range p.entries {
		counts[e.clientIP]++
	}
	largest := 0
	for _, n := range counts {
		largest = max(largest, n)
	}
	// The caller's own bucket goes first when it is among the largest;
	// otherwise the oldest flow across every largest bucket.
	ownBucket := counts[clientKey] == largest
	oldest := -1
	for i, e := range p.entries {
		if ownBucket && e.clientIP != clientKey || counts[e.clientIP] != largest {
			continue
		}
		if oldest < 0 || e.createdAt.Before(p.entries[oldest].createdAt) {
			oldest = i
		}
	}
	if oldest < 0 {
		return
	}
	p.entries = append(p.entries[:oldest], p.entries[oldest+1:]...)
}

func (p *pkceStore) lookupMatchingVerifier(clientCodeVerifier string) (string, string, bool) {
	clientChallenge := computeS256Challenge(clientCodeVerifier)
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()

	p.sweepLocked(now)
	for _, e := range p.entries {
		if e.clientCodeChallenge == clientChallenge {
			return e.serverCodeVerifier, e.scope, true
		}
	}
	return "", "", false
}

func (p *pkceStore) deleteMatchingVerifier(clientCodeVerifier string) {
	clientChallenge := computeS256Challenge(clientCodeVerifier)
	p.mu.Lock()
	defer p.mu.Unlock()

	for i, e := range p.entries {
		if e.clientCodeChallenge == clientChallenge {
			p.entries = append(p.entries[:i], p.entries[i+1:]...)
			return
		}
	}
}

func generatePKCEVerifier() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func computeS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (h *Handler) handleOAuthProtectedResource(w http.ResponseWriter, r *http.Request) {
	baseURL := h.cfg.baseURLForRequest(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 baseURL + "/mcp",
		"authorization_servers":    []string{baseURL},
		"scopes_supported":         h.activeAllowedScopes(),
		"bearer_methods_supported": []string{"header"},
	})
}

func (h *Handler) handleOAuthAuthorizationServer(w http.ResponseWriter, r *http.Request) {
	baseURL := h.cfg.baseURLForRequest(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                baseURL,
		"authorization_endpoint":                baseURL + "/authorize",
		"token_endpoint":                        baseURL + "/token",
		"registration_endpoint":                 baseURL + "/register",
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      h.activeAllowedScopes(),
	})
}

func (h *Handler) allowedRedirectPatterns() []string {
	patterns := make([]string, 0, len(defaultLoopbackRedirectPatterns)+len(h.cfg.AllowedRedirectURIs))
	patterns = append(patterns, defaultLoopbackRedirectPatterns...)
	patterns = append(patterns, h.cfg.AllowedRedirectURIs...)
	return patterns
}

func (h *Handler) clientIPFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if ip := h.cfg.TrustedProxies.ClientIP(r); ip.IsValid() {
		return ip.String()
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		return parsedHost
	}
	return host
}

func (h *Handler) handleDynamicClientRegistration(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_client_metadata",
				"error_description": "Invalid registration JSON payload",
			})
			return
		}
	}
	patterns := h.allowedRedirectPatterns()
	for _, uri := range body.RedirectURIs {
		if !isRedirectURIAllowed(uri, patterns) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_redirect_uri",
				"error_description": fmt.Sprintf("redirect_uri %q is not in the allowed list", uri),
			})
			return
		}
	}
	for _, gt := range body.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_client_metadata",
				"error_description": fmt.Sprintf("Unsupported grant_type %q (supported: authorization_code, refresh_token)", gt),
			})
			return
		}
	}
	for _, rt := range body.ResponseTypes {
		if rt != "code" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_client_metadata",
				"error_description": fmt.Sprintf("Unsupported response_type %q (supported: code)", rt),
			})
			return
		}
	}
	if authMethod := strings.TrimSpace(body.TokenEndpointAuthMethod); authMethod != "" && authMethod != "none" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "invalid_client_metadata",
			"error_description": fmt.Sprintf("Unsupported token_endpoint_auth_method %q (supported: none)", authMethod),
		})
		return
	}
	if body.ClientName == "" {
		body.ClientName = "MCP Client"
	}
	if len(body.RedirectURIs) == 0 {
		body.RedirectURIs = []string{}
	}
	if len(body.GrantTypes) == 0 {
		body.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if len(body.ResponseTypes) == 0 {
		body.ResponseTypes = []string{"code"}
	}
	now := time.Now()
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  fmt.Sprintf("mcp-client-%d", now.UnixMilli()),
		"client_name":                body.ClientName,
		"redirect_uris":              body.RedirectURIs,
		"grant_types":                body.GrantTypes,
		"response_types":             body.ResponseTypes,
		"token_endpoint_auth_method": "none",
		"client_id_issued_at":        now.Unix(),
	})
}

func (h *Handler) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if h.cfg.AttachmentProxy != nil {
		cloned := r.Clone(r.Context())
		if ip := h.clientIPFromRequest(r); ip != "" {
			cloned.Header.Set("X-Ms365-Client-IP", ip)
		}
		h.cfg.AttachmentProxy.ServeHTTP(w, cloned)
		return
	}
	q := r.URL.Query()
	responseType := q.Get("response_type")
	redirectURI := q.Get("redirect_uri")
	scope := q.Get("scope")
	state := q.Get("state")
	codeChallenge := q.Get("code_challenge")
	codeChallengeMethod := q.Get("code_challenge_method")

	if redirectURI == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "invalid_request",
			"error_description": "Missing required parameter: redirect_uri",
		})
		return
	}
	patterns := h.allowedRedirectPatterns()
	if !isRedirectURIAllowed(redirectURI, patterns) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "invalid_request",
			"error_description": fmt.Sprintf("redirect_uri %q is not in the allowed list", redirectURI),
		})
		return
	}
	if responseType != "" && responseType != "code" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "unsupported_response_type",
			"error_description": fmt.Sprintf("Only response_type=code is supported, got %q", responseType),
		})
		return
	}
	if strings.TrimSpace(codeChallenge) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "invalid_request",
			"error_description": "Missing required parameter: code_challenge (PKCE S256 is required)",
		})
		return
	}
	if codeChallengeMethod != "S256" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "invalid_request",
			"error_description": fmt.Sprintf("Only code_challenge_method=S256 is supported, got %q", codeChallengeMethod),
		})
		return
	}

	resolvedScope := h.filterAllowedScopes(scope)

	clientID, tenantID, _, ok := h.cfg.EffectiveCredentials(r.Context())
	if !ok {
		http.NotFound(w, r)
		return
	}
	authBase := strings.TrimRight(h.cfg.AuthBaseURL, "/")
	if authBase == "" {
		authBase = defaultAuthBaseURL
	}
	msAuthURL, err := url.Parse(fmt.Sprintf("%s/%s/oauth2/v2.0/authorize", authBase, url.PathEscape(tenantID)))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":             "server_error",
			"error_description": err.Error(),
		})
		return
	}
	serverVerifier, err := generatePKCEVerifier()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":             "server_error",
			"error_description": err.Error(),
		})
		return
	}
	if !h.pkce.put(h.clientIPFromRequest(r), state, codeChallenge, serverVerifier, resolvedScope) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":             "temporarily_unavailable",
			"error_description": "Too many pending authorization flows; please retry shortly",
		})
		return
	}

	params := url.Values{}
	params.Set("client_id", clientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", redirectURI)
	params.Set("scope", resolvedScope)
	if state != "" {
		params.Set("state", state)
	}
	params.Set("code_challenge", computeS256Challenge(serverVerifier))
	params.Set("code_challenge_method", "S256")
	msAuthURL.RawQuery = params.Encode()
	http.Redirect(w, r, msAuthURL.String(), http.StatusFound) //nolint:gosec // redirect_uri is validated against AllowedRedirectURIs and msAuthURL points to configured AuthBaseURL.
}

func (h *Handler) handleToken(w http.ResponseWriter, r *http.Request) {
	if h.cfg.AttachmentProxy != nil {
		h.cfg.AttachmentProxy.ServeHTTP(w, r)
		return
	}
	vals, err := parseTokenRequestParams(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "invalid_request",
			"error_description": err.Error(),
		})
		return
	}

	grantType := vals.Get("grant_type")
	code := vals.Get("code")
	redirectURI := vals.Get("redirect_uri")
	codeVerifier := vals.Get("code_verifier")
	refreshToken := vals.Get("refresh_token")
	requestedScope := strings.TrimSpace(vals.Get("scope"))

	clientID, tenantID, _, ok := h.cfg.EffectiveCredentials(r.Context())
	if !ok {
		http.NotFound(w, r)
		return
	}
	authBase := strings.TrimRight(h.cfg.AuthBaseURL, "/")
	if authBase == "" {
		authBase = defaultAuthBaseURL
	}
	tokenURL := fmt.Sprintf("%s/%s/oauth2/v2.0/token", authBase, url.PathEscape(tenantID))

	upParams := url.Values{}
	upParams.Set("client_id", clientID)

	switch grantType {
	case "authorization_code":
		if code == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_request",
				"error_description": "Missing required parameter: code",
			})
			return
		}
		if strings.TrimSpace(codeVerifier) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_request",
				"error_description": "Missing required parameter: code_verifier",
			})
			return
		}
		serverVerifier, authorizedScope, ok := h.pkce.lookupMatchingVerifier(codeVerifier)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_grant",
				"error_description": "Invalid or expired code_verifier",
			})
			return
		}
		upParams.Set("grant_type", "authorization_code")
		upParams.Set("code", code)
		upParams.Set("code_verifier", serverVerifier)
		if redirectURI != "" {
			upParams.Set("redirect_uri", redirectURI)
		}
		if authorizedScope == "" {
			authorizedScope = strings.Join(h.activeAllowedScopes(), " ")
		}
		if requestedScope != "" {
			subset, ok := filterAuthorizedScopeSubset(requestedScope, authorizedScope)
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error":             "invalid_scope",
					"error_description": "Requested scope exceeds the authorized grant",
				})
				return
			}
			upParams.Set("scope", subset)
		} else {
			upParams.Set("scope", authorizedScope)
		}
	case "refresh_token":
		if refreshToken == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":             "invalid_request",
				"error_description": "Missing required parameter: refresh_token",
			})
			return
		}
		upParams.Set("grant_type", "refresh_token")
		upParams.Set("refresh_token", refreshToken)
		grantedScope, hasGrantedScope := h.pkce.lookupRefreshGrant(refreshToken)
		if requestedScope != "" {
			if !hasGrantedScope {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error":             "invalid_scope",
					"error_description": "Requested scope cannot be verified against the original refresh grant; omit scope to use the refresh token's bound grant",
				})
				return
			}
			subset, ok := filterAuthorizedScopeSubset(requestedScope, grantedScope)
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error":             "invalid_scope",
					"error_description": "Requested scope exceeds the authorized grant",
				})
				return
			}
			upParams.Set("scope", subset)
		} else if hasGrantedScope {
			upParams.Set("scope", grantedScope)
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":             "unsupported_grant_type",
			"error_description": fmt.Sprintf("Grant type %q is not supported", grantType),
		})
		return
	}

	status, payload, err := h.postTokenToMicrosoft(r.Context(), tokenURL, upParams)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":             "server_error",
			"error_description": err.Error(),
		})
		return
	}
	if grantType == "authorization_code" && status != http.StatusTooManyRequests && status < http.StatusInternalServerError {
		h.pkce.deleteMatchingVerifier(codeVerifier)
	}
	if status == http.StatusOK && payload != nil {
		if rt, ok := payload["refresh_token"].(string); ok && strings.TrimSpace(rt) != "" {
			grantScope := upParams.Get("scope")
			if grantScope == "" {
				if respScope, ok := payload["scope"].(string); ok {
					grantScope = strings.TrimSpace(respScope)
				}
			}
			if grantScope != "" {
				h.pkce.putRefreshGrant(rt, grantScope)
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, payload)
}

func (h *Handler) postTokenToMicrosoft(ctx interface {
	Deadline() (time.Time, bool)
	Done() <-chan struct{}
	Err() error
	Value(any) any
}, tokenURL string, baseParams url.Values) (int, map[string]any, error) {
	send := func(includeSecret bool) (int, map[string]any, string, error) {
		params := url.Values{}
		for k, v := range baseParams {
			params[k] = append([]string(nil), v...)
		}
		if includeSecret && h.cfg.ClientSecret != "" {
			params.Set("client_secret", h.cfg.ClientSecret)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(params.Encode())) //nolint:gosec // tokenURL is constructed from configured AuthBaseURL and TenantID.
		if err != nil {
			return 0, nil, "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := h.httpClient().Do(req) //nolint:gosec // tokenURL is constructed from configured AuthBaseURL and TenantID.
		if err != nil {
			return 0, nil, "", err
		}
		defer resp.Body.Close()
		rawBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var data map[string]any
		if err := json.Unmarshal(rawBytes, &data); err != nil || data == nil {
			data = map[string]any{
				"error":             "upstream_error",
				"error_description": strings.TrimSpace(string(rawBytes)),
			}
		}
		return resp.StatusCode, data, string(rawBytes), nil
	}

	status, data, rawText, err := send(h.cfg.ClientSecret != "")
	if err != nil {
		return 0, nil, err
	}
	if status >= 400 && h.cfg.ClientSecret != "" && isPublicClientError(data, rawText) {
		status, data, _, err = send(false)
		if err != nil {
			return 0, nil, err
		}
	}
	return status, data, nil
}

func isPublicClientError(data map[string]any, rawText string) bool {
	if strings.Contains(rawText, "AADSTS700025") {
		return true
	}
	if codes, ok := data["error_codes"].([]any); ok {
		for _, c := range codes {
			if num, ok := c.(float64); ok && int(num) == 700025 {
				return true
			}
		}
	}
	if desc, ok := data["error_description"].(string); ok && strings.Contains(desc, "AADSTS700025") {
		return true
	}
	return false
}

func parseTokenRequestParams(r *http.Request) (url.Values, error) {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if ct == "application/json" {
		var body map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			return nil, fmt.Errorf("decode JSON token request: %w", err)
		}
		vals := url.Values{}
		for k, v := range body {
			if s, ok := v.(string); ok {
				vals.Set(k, s)
			}
		}
		return vals, nil
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read token request body: %w", err)
	}
	vals, err := url.ParseQuery(string(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("parse form token request: %w", err)
	}
	return vals, nil
}

func (h *Handler) activeAllowedScopes() []string {
	tools, _, ok := h.snapshotCatalog()
	if !ok || len(tools) == 0 {
		return []string{"User.Read", "offline_access", "openid", "profile"}
	}
	needed := map[string]bool{
		"User.Read":      true,
		"offline_access": true,
		"openid":         true,
		"profile":        true,
	}
	for _, t := range tools {
		addToolScopes(needed, t)
	}
	out := make([]string, 0, len(needed))
	for _, s := range DefaultAllowedScopes {
		if needed[s] {
			out = append(out, s)
		}
	}
	return out
}

func addToolScopes(needed map[string]bool, t ToolSpec) {
	isWrite := t.Method != "" && !strings.EqualFold(t.Method, http.MethodGet)
	p := t.PathPattern
	switch {
	case t.Name == "get-mail-attachment-content" || t.Name == "read-mail-text":
		needed["Mail.Read"] = true
	case t.Name == "search-query" || strings.HasPrefix(p, "/search/"):
		addSearchToolScopes(needed)
	case isMailEndpoint(p):
		addMailToolScopes(needed, p, isWrite)
	case strings.HasPrefix(p, "/me/events") || strings.HasPrefix(p, "/me/calendar") || strings.HasPrefix(p, "/me/calendars"):
		needed["Calendars.Read"] = true
		if isWrite {
			needed["Calendars.ReadWrite"] = true
		}
	case strings.HasPrefix(p, "/me/drive") || strings.HasPrefix(p, "/drives/"):
		needed["Files.Read"] = true
		needed["Files.Read.All"] = true
		if isWrite {
			needed["Files.ReadWrite"] = true
		}
	case strings.HasPrefix(p, "/me/contacts"):
		needed["Contacts.Read"] = true
		if isWrite {
			needed["Contacts.ReadWrite"] = true
		}
	case strings.HasPrefix(p, "/me/todo/"):
		needed["Tasks.Read"] = true
		if isWrite {
			needed["Tasks.ReadWrite"] = true
		}
	case strings.HasPrefix(p, "/chats") || strings.HasPrefix(p, "/me/chats") || t.Name == "reply-to-chat-message":
		addChatToolScopes(needed, t.Name, isWrite)
	case strings.HasPrefix(p, "/me/joinedTeams") || strings.HasPrefix(p, "/teams/"):
		addTeamToolScopes(needed, p, isWrite)
	case strings.HasPrefix(p, "/sites"):
		needed["Sites.Read.All"] = true
	case strings.HasPrefix(p, "/me/people"):
		needed["People.Read"] = true
	}
}

func addMailToolScopes(needed map[string]bool, p string, isWrite bool) {
	needed["Mail.Read"] = true
	needed["MailboxSettings.Read"] = true
	if strings.HasSuffix(p, "/sendMail") || strings.HasSuffix(p, "/send") {
		needed["Mail.Send"] = true
		needed["Mail.ReadWrite"] = true
	} else if isWrite {
		needed["Mail.ReadWrite"] = true
	}
}

func addSearchToolScopes(needed map[string]bool) {
	needed["Mail.Read"] = true
	needed["Calendars.Read"] = true
	needed["Files.Read"] = true
	needed["Files.Read.All"] = true
	needed["Sites.Read.All"] = true
	needed["Chat.Read"] = true
	needed["ChannelMessage.Read.All"] = true
	needed["People.Read"] = true
}

func addChatToolScopes(needed map[string]bool, name string, isWrite bool) {
	needed["Chat.Read"] = true
	switch {
	case name == "create-chat":
		needed["Chat.Create"] = true
		needed["Chat.ReadWrite"] = true
	case name == "list-chat-members":
		needed["ChatMember.Read"] = true
	case isWrite:
		needed["ChatMessage.Send"] = true
		needed["Chat.ReadWrite"] = true
	}
}

func addTeamToolScopes(needed map[string]bool, p string, isWrite bool) {
	switch {
	case strings.Contains(p, "/channels") && strings.Contains(p, "/messages"):
		needed["ChannelMessage.Read.All"] = true
		if isWrite {
			needed["ChannelMessage.Send"] = true
		}
	case strings.Contains(p, "/channels"):
		needed["Channel.ReadBasic.All"] = true
	case strings.Contains(p, "/members"):
		needed["TeamMember.Read.All"] = true
	default:
		needed["Team.ReadBasic.All"] = true
	}
}

func (h *Handler) filterAllowedScopes(raw string) string {
	allowed := h.activeAllowedScopes()
	allowedSet := make(map[string]string, len(allowed))
	for _, s := range allowed {
		allowedSet[strings.ToLower(s)] = s
	}
	var filtered []string
	for _, token := range strings.Fields(raw) {
		if canonical, ok := allowedSet[strings.ToLower(token)]; ok {
			filtered = appendUniqueString(filtered, canonical)
		}
	}
	if len(filtered) == 0 {
		return strings.Join(allowed, " ")
	}
	return strings.Join(filtered, " ")
}

func filterAuthorizedScopeSubset(requestedRaw, authorizedRaw string) (string, bool) {
	authorizedSet := make(map[string]string)
	for _, s := range strings.Fields(authorizedRaw) {
		authorizedSet[strings.ToLower(s)] = s
	}
	var subset []string
	for _, token := range strings.Fields(requestedRaw) {
		canonical, ok := authorizedSet[strings.ToLower(token)]
		if !ok {
			return "", false
		}
		subset = appendUniqueString(subset, canonical)
	}
	if len(subset) == 0 {
		return "", false
	}
	return strings.Join(subset, " "), true
}

func isRedirectURIAllowed(redirectURI string, patterns []string) bool {
	if strings.Contains(redirectURI, "#") {
		return false
	}
	parsed, err := url.Parse(redirectURI)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	for _, rawPattern := range patterns {
		pattern := strings.TrimSpace(rawPattern)
		if pattern == "" {
			continue
		}
		if strings.Contains(pattern, ":*") {
			withDummyPort := strings.Replace(pattern, ":*", ":80", 1)
			pp, err := url.Parse(withDummyPort)
			if err != nil {
				continue
			}
			if !strings.EqualFold(parsed.Scheme, pp.Scheme) || !strings.EqualFold(parsed.Hostname(), pp.Hostname()) {
				continue
			}
			if parsed.RawQuery != pp.RawQuery {
				continue
			}
			afterPort := ""
			if idx := strings.Index(pattern, ":*"); idx >= 0 {
				afterPort = pattern[idx+2:]
			}
			if afterPort == "" || afterPort == "/" || parsed.Path == pp.Path {
				return true
			}
			continue
		}
		pp, err := url.Parse(pattern)
		if err != nil || pp.Fragment != "" {
			continue
		}
		if strings.EqualFold(parsed.Scheme, pp.Scheme) &&
			strings.EqualFold(parsed.Hostname(), pp.Hostname()) &&
			effectivePort(parsed) == effectivePort(pp) &&
			parsed.Path == pp.Path &&
			parsed.RawQuery == pp.RawQuery {
			return true
		}
	}
	return false
}

func effectivePort(u *url.URL) string {
	if u == nil {
		return ""
	}
	if p := u.Port(); p != "" {
		if (strings.EqualFold(u.Scheme, "https") && p == "443") || (strings.EqualFold(u.Scheme, "http") && p == "80") {
			return ""
		}
		return p
	}
	if _, p, err := net.SplitHostPort(u.Host); err == nil {
		if (strings.EqualFold(u.Scheme, "https") && p == "443") || (strings.EqualFold(u.Scheme, "http") && p == "80") {
			return ""
		}
		return p
	}
	return ""
}
