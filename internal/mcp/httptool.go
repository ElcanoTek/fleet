package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/itchyny/gojq"

	"github.com/ElcanoTek/fleet/internal/netguard"
	"github.com/ElcanoTek/fleet/internal/redact"
)

// Inline HTTP tools — lightweight REST API tools a client-config bundle declares
// in the manifest's http_tools[] section WITHOUT standing up a full MCP server
// (issue #261). They are registered onto this credentialed *mcp.Client as a single
// SYNTHETIC server (HTTPToolServerName, "_http") so they flow through the SAME
// host-side seam every MCP tool funnels through: discovery via GetAllTools, dispatch
// via CallToolOn, and the agentcore MCPBroker (policy gate, output
// redaction, isError mapping, critical-tool gate). No new governance path is forked.
//
// SECURITY — the credential boundary is identical to an HTTP MCP server's: the
// tool's secrets arrive as already-resolved request Headers (the caller resolved
// ${ENV_VAR} from the HOST env), so they live only in THIS process (the host-side
// manager, or the out-of-process mcp-broker under issue #167) and are written
// directly onto the outbound request. They are never returned in a tool result,
// never logged here, and never enter the sandbox or the model context. The model
// supplies only the declared input params (substituted into the URL/body) and sees
// only the (downstream-redacted) response body.
//
// NETWORK — the request is dialed through the shared netguard SSRF classifier
// (httpToolDialContext), the same guard every other host-side fetch uses: an
// inline tool reaches PUBLIC hosts only. The bundle author fixes the scheme and
// host at Load (a {param} token is refused there), but a redirect's destination
// is the remote's choice, and this process holds every connector credential —
// so loopback, RFC 1918, link-local (cloud metadata) and the rest of the
// blocklist are refused on the origin and on every hop. An internal service an
// operator wants the agent to reach belongs behind an MCP server, not an
// http_tool.

// HTTPToolServerName is the synthetic MCP-server name inline HTTP tools register
// under. Mirrors clientconfig.HTTPToolServerName (kept in sync; the two packages
// do not import each other).
const HTTPToolServerName = "_http"

// httpToolClientTimeout bounds a single inline-HTTP-tool request. Per the issue
// spec: 30s, redirects followed (credential headers are dropped when a hop
// leaves the original origin — stripHeadersOnCrossOriginRedirect).
const httpToolClientTimeout = 30 * time.Second

// errHTTPToolBlockedAddress is what the guarded dialer returns for a target
// that resolves into a range the SSRF classifier refuses. Like mcpoauth's
// counterpart it names the class, not the address, so an error surfaced to the
// model does not double as a scanner.
var errHTTPToolBlockedAddress = errors.New("http tool: connection to a private, loopback, or link-local address is not allowed")

// httpToolDialContext is the dial function the inline-HTTP-tool client uses.
// Production keeps the netguard SSRF guard: the request runs in the
// credential-owning process with the tool's resolved secrets on it, and while
// the bundle author fixes the scheme and host (clientconfig.validateHTTPTools
// refuses a {param} token there), the DESTINATION of a redirect is chosen by
// the remote — an endpoint that 302s to 169.254.169.254 or an internal service
// would otherwise be fetched host-side, and stripping the headers on the hop
// does not stop the fetch itself. Guarding every dial (the origin and each hop)
// is what does; it also matches the posture of every other host-side fetch
// (web_fetch, download_url, remotemcp). Tests exercising the tool against local
// httptest servers (loopback) substitute a plain dialer.
var httpToolDialContext = guardedDialContext(netguard.IsBlockedIP)

// guardedDialContext returns the netguard resolve-then-dial guard with this
// package's dialer settings and blocked-address error. isBlocked is a parameter
// only so a test can admit its loopback origin while still refusing the
// redirect target.
func guardedDialContext(isBlocked func(net.IP) bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return netguard.DialContext(&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}, isBlocked, errHTTPToolBlockedAddress)
}

// HTTPToolSpec is one inline HTTP tool to register, in the credential-bearing
// runtime shape: Headers already carry their resolved values (the caller expanded
// ${ENV_VAR} host-side). The mcp package keeps its own struct rather than importing
// internal/config so it stays dependency-free; the caller translates.
type HTTPToolSpec struct {
	Name         string
	Description  string
	Method       string // canonical upper-case verb (validated upstream)
	URL          string // may contain {param} tokens
	Headers      map[string]string
	BodyTemplate string // may contain {param} tokens; sent for POST/PUT/PATCH
	InputSchema  map[string]interface{}
	ResponseJQ   string // optional jq program over a JSON response body
}

// AddHTTPTools registers each spec as a tool on the synthetic HTTPToolServerName
// server. It is additive and idempotent at the server level: repeated calls append
// to the same synthetic server's tool list (a re-load in a single session must not
// drop earlier tools). A spec with an empty name is skipped. No network call is
// made here — registration is local; the request runs only when the tool is called.
func (c *Client) AddHTTPTools(specs []HTTPToolSpec) {
	if len(specs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	server, ok := c.servers[HTTPToolServerName]
	if !ok {
		server = &Server{
			name:      HTTPToolServerName,
			transport: &httpToolTransport{tools: map[string]HTTPToolSpec{}},
		}
		c.servers[HTTPToolServerName] = server
	}
	tr, ok := server.transport.(*httpToolTransport)
	if !ok {
		// The synthetic server name is reserved for this transport; if something
		// else claimed it, refuse to corrupt it.
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, spec := range specs {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			continue
		}
		schema := spec.InputSchema
		if schema == nil {
			// Advertise a well-formed empty object schema for a no-parameter tool so
			// the model is handed a valid JSON Schema.
			schema = map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
		}
		tool := Tool{
			Name:        name,
			Description: spec.Description,
			InputSchema: schema,
		}
		// Re-registering a name (the documented mid-session re-load) updates
		// the catalog entry in place: the spec map already overwrote, so an
		// unconditional append handed the model N duplicate catalog entries
		// after N reloads (#1108).
		if _, exists := tr.tools[name]; exists {
			tr.tools[name] = spec
			for i := range server.tools {
				if server.tools[i].Name == name {
					server.tools[i] = tool
					break
				}
			}
			continue
		}
		tr.tools[name] = spec
		server.tools = append(server.tools, tool)
	}
}

// httpToolTransport implements Transport for the synthetic "_http" server. It does
// NOT speak JSON-RPC over a pipe/socket: it answers the MCP methods the client's
// Server.initialize + Server.callTool path issues (initialize / tools/list are
// never routed here because AddHTTPTools populates Server.tools directly and does
// not call initialize; tools/call is the live path) by executing the named tool's
// REST request in-process. Keeping it behind the Transport interface is what lets
// these tools reuse Server.callTool, the broker, and the whole governance stack
// unchanged.
type httpToolTransport struct {
	// mu guards tools. AddHTTPTools writes under Client.mu, but Call runs
	// under Server.mu only (Client.mu is released before dispatch), so a
	// documented mid-session reload registering tools concurrently with an
	// in-flight _http call is a concurrent map read+write — a fatal runtime
	// error in the process that brokers every credential — without this.
	mu    sync.RWMutex
	tools map[string]HTTPToolSpec
	// client is built once, on first use (clientOnce): concurrent first calls
	// on the same synthetic server must not race to assign it.
	clientOnce sync.Once
	client     *http.Client
	// refuseRedactedArgs is set on a custom connector's tools (the model
	// fills in their arguments, credentials included): an argument carrying
	// the redaction placeholder is refused rather than sent. A bundle's
	// _http tools take their credentials from host env headers and may
	// legitimately send text that quotes redacted output.
	refuseRedactedArgs bool
}

// Call handles the one method the registration path drives at runtime: tools/call.
// Other methods are not used (initialize/tools/list are short-circuited by
// AddHTTPTools writing Server.tools directly), so they return an explicit error
// rather than silently succeeding.
func (t *httpToolTransport) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if method != "tools/call" {
		return nil, fmt.Errorf("http tool transport: unsupported method %q", method)
	}
	p, ok := params.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("http tool transport: malformed tools/call params")
	}
	name, _ := p[jsonRPCFieldName].(string)
	t.mu.RLock()
	spec, ok := t.tools[name]
	t.mu.RUnlock()
	if !ok {
		return nil, MarkNotSent(fmt.Errorf("http tool not found: %s", name))
	}
	args, _ := p["arguments"].(map[string]interface{})
	if t.refuseRedactedArgs {
		switch {
		case httpSpecCarriesMarkerOrVaultRef(spec):
			return json.Marshal(&ToolResult{
				Content: []ContentBlock{{Type: "text", Text: redact.SavedConnectorMarkerRefusal}},
				IsError: true,
			})
		case redact.ContainsMarker(args):
			return json.Marshal(&ToolResult{
				Content: []ContentBlock{{Type: "text", Text: redact.MarkerArgumentRefusal}},
				IsError: true,
			})
		case redact.ContainsVaultReference(args):
			return json.Marshal(&ToolResult{
				Content: []ContentBlock{{Type: "text", Text: redact.VaultReferenceArgumentRefusal}},
				IsError: true,
			})
		}
	}

	result, err := executeHTTPTool(ctx, t.httpClient(), spec, args)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func httpSpecCarriesMarkerOrVaultRef(spec HTTPToolSpec) bool {
	has := func(s string) bool {
		return strings.Contains(s, redact.MarkerPrefix) || strings.Contains(s, redact.VaultReferencePrefix)
	}
	if has(spec.URL) || has(spec.BodyTemplate) {
		return true
	}
	for k, v := range spec.Headers {
		if has(k) || has(v) {
			return true
		}
	}
	return false
}

// Notify is a no-op: inline HTTP tools have no JSON-RPC lifecycle.
func (t *httpToolTransport) Notify(context.Context, string, interface{}) error { return nil }

// Close is a no-op: there is no subprocess or socket to tear down.
func (t *httpToolTransport) Close() error { return nil }

// httpClient lazily builds the bounded client (30s timeout; redirects followed
// but the tool's resolved credential headers are stripped on a cross-origin
// hop — see stripHeadersOnCrossOriginRedirect) the first time a tool is
// invoked. The Transport dials through httpToolDialContext, so the origin AND
// every redirect hop are refused when they resolve to an internal address —
// http.DefaultTransport would have followed a 30x straight to cloud metadata.
func (t *httpToolTransport) httpClient() *http.Client {
	t.clientOnce.Do(func() {
		if t.client == nil {
			t.client = newHTTPToolClient(httpToolDialContext)
		}
	})
	return t.client
}

func validateFixedURLOrigin(rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	schemeEnd := strings.Index(rawURL, "://")
	if schemeEnd <= 0 {
		return fmt.Errorf("http tool: url must include http(s):// scheme")
	}
	rest := rawURL[schemeEnd+3:]
	authority := rest
	if slashIdx := strings.IndexAny(rest, "/?#"); slashIdx >= 0 {
		authority = rest[:slashIdx]
	}
	if strings.ContainsAny(rawURL[:schemeEnd]+authority, "{}") {
		return fmt.Errorf("http tool: url scheme and host must be fixed; {param} placeholders are allowed only in the path and query")
	}
	return nil
}

// newHTTPToolClient builds the inline-HTTP-tool client around dial. Split out
// from httpClient so a test can hand it a dialer that admits loopback.
func newHTTPToolClient(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	return &http.Client{
		Timeout: httpToolClientTimeout,
		Transport: &http.Transport{
			DialContext:           dial,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          20,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
		CheckRedirect: stripHeadersOnCrossOriginRedirect,
	}
}

// executeHTTPTool runs one inline HTTP tool and returns it as a ToolResult. The
// flow: substitute {param} tokens into the URL (percent-encoded) and body
// (JSON-escaped for a JSON body, raw otherwise — see bodyMode), apply the
// resolved auth/static headers, execute with the bounded client, then
// render the response. A non-2xx is NOT a transport error — it is returned to the
// model as a "status <N>: <body>" text result (isError) so the model can reason
// about the failure (matching the issue's acceptance criteria). When response_jq
// is set and the body is valid JSON, the jq program filters/transforms it first.
func executeHTTPTool(ctx context.Context, client *http.Client, spec HTTPToolSpec, args map[string]interface{}) (*ToolResult, error) {
	if err := validateFixedURLOrigin(spec.URL); err != nil {
		return nil, MarkNotSent(err)
	}
	reqURL := substituteTokens(spec.URL, args, substModeURL)

	var body io.Reader
	if spec.BodyTemplate != "" {
		body = strings.NewReader(substituteTokens(spec.BodyTemplate, args, bodyMode(spec)))
	}

	req, err := http.NewRequestWithContext(ctx, spec.Method, reqURL, body)
	if err != nil {
		return nil, MarkNotSent(fmt.Errorf("build request: %w", err))
	}
	for k, v := range spec.Headers {
		req.Header.Set(k, v)
	}

	resp, err := netguard.Do(client, req)
	if err != nil {
		return nil, markUnsent(fmt.Errorf("http request failed: %w", err))
	}
	defer resp.Body.Close()

	// Capped like every other transport in this package (#1108): {param}
	// values are model-controlled, and this runs in the credential-owning
	// process, so an endpoint that echoes or paginates by parameter must not
	// be able to steer it into buffering a multi-GB body.
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, int64(httpResponseCaptureCap)+1))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}
	if len(respBody) > httpResponseCaptureCap {
		return nil, fmt.Errorf("response body exceeds the %d-byte capture cap", httpResponseCaptureCap)
	}

	out := string(respBody)
	// Apply the jq filter only when the body is valid JSON; a non-JSON body (an
	// HTML error page, plain text) is passed through verbatim. The jq program was
	// syntax-checked at Load (clientconfig.validateHTTPTools), so a parse failure
	// here is unexpected and is reported rather than silently dropping the filter.
	if jqProgram := strings.TrimSpace(spec.ResponseJQ); jqProgram != "" {
		if filtered, ok, jqErr := applyResponseJQ(jqProgram, respBody); jqErr != nil {
			return nil, jqErr
		} else if ok {
			out = filtered
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Surface the failure to the model (isError) instead of erroring the call,
		// so it can reason about and recover from a 4xx/5xx.
		return &ToolResult{
			Content: []ContentBlock{{Type: "text", Text: fmt.Sprintf("status %d: %s", resp.StatusCode, out)}},
			IsError: true,
		}, nil
	}

	return &ToolResult{Content: []ContentBlock{{Type: "text", Text: out}}}, nil
}

// applyResponseJQ runs program over body when body is valid JSON. ok is false (no
// error) when the body is not JSON — the caller then passes the raw body through.
// Multiple jq outputs are newline-joined; scalars/objects are rendered as compact
// JSON.
func applyResponseJQ(program string, body []byte) (out string, ok bool, err error) {
	// nosemgrep: go.lang.security.deserialization.unsafe-deserialization-interface.go-unsafe-deserialization-interface -- interface{} is REQUIRED here, not a shortcut: the value is handed straight to a jq program, which operates on arbitrary JSON by definition. A concrete struct cannot express "whatever shape the response had".
	var input interface{}
	if jsonErr := json.Unmarshal(body, &input); jsonErr != nil {
		//nolint:nilerr // intentional: a non-JSON body is not an error — ok=false signals "pass the raw body through unfiltered" (response_jq applies only to JSON, per the issue spec).
		return "", false, nil
	}
	q, parseErr := gojq.Parse(program)
	if parseErr != nil {
		return "", false, fmt.Errorf("response_jq parse: %w", parseErr)
	}
	var results []string
	iter := q.Run(input)
	for {
		v, more := iter.Next()
		if !more {
			break
		}
		if e, isErr := v.(error); isErr {
			return "", false, fmt.Errorf("response_jq eval: %w", e)
		}
		switch s := v.(type) {
		case string:
			results = append(results, s)
		default:
			b, mErr := json.Marshal(v)
			if mErr != nil {
				return "", false, fmt.Errorf("response_jq render: %w", mErr)
			}
			results = append(results, string(b))
		}
	}
	return strings.Join(results, "\n"), true, nil
}

// substMode selects how a substituted {param} value is escaped for the context
// it is inserted into. Every context escapes for ITS OWN structure — the model
// controls the values, so an unescaped context is an injection surface (#600).
type substMode int

const (
	// substModeURL percent-encodes the value so a param can't inject
	// path/query structure into the request URL.
	substModeURL substMode = iota
	// substModeJSONBody JSON-string-escapes the value so a param can't break
	// out of the template's quoting and inject fields into a JSON body (#600):
	// `x","admin":true` becomes `x\",\"admin\":true` inside the author's
	// quotes. Non-string values are rendered as their JSON encoding (so a
	// number stays a bare 7 and never gains quotes the template didn't write).
	substModeJSONBody
	// substModeRawBody inserts the value verbatim — the pre-#600 behavior,
	// kept for non-JSON bodies where the template author owns the framing
	// (e.g. a form-encoded or plain-text body).
	substModeRawBody
)

// bodyMode picks the substitution mode for spec's body template: JSON-escaped
// when the body is JSON, raw otherwise. A declared Content-Type header is
// authoritative; without one the template is sniffed (first non-space byte '{'
// or '[') so the common undeclared-JSON case is safe by default. An author who
// wants raw interpolation opts out by declaring a non-JSON Content-Type.
func bodyMode(spec HTTPToolSpec) substMode {
	for k, v := range spec.Headers {
		if strings.EqualFold(k, "Content-Type") {
			if strings.Contains(strings.ToLower(v), "json") {
				return substModeJSONBody
			}
			return substModeRawBody
		}
	}
	t := strings.TrimSpace(spec.BodyTemplate)
	if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		return substModeJSONBody
	}
	return substModeRawBody
}

// substituteTokens replaces {param} tokens in tmpl with args[param], escaped
// per mode (see substMode).
//
// A "{...}" run is treated as a token ONLY when its content is a valid token name
// (ASCII letters, digits, underscore). This is what keeps a JSON body_template safe:
// the literal braces of `{"channel":"{channel}"}` are not token names, so only the
// real {channel} placeholder is substituted. A valid-looking token with no matching
// arg is left intact rather than blanked, so a stray "{foo}" survives.
func substituteTokens(tmpl string, args map[string]interface{}, mode substMode) string {
	if !strings.Contains(tmpl, "{") {
		return tmpl
	}
	var sb strings.Builder
	for i := 0; i < len(tmpl); {
		if tmpl[i] != '{' {
			sb.WriteByte(tmpl[i])
			i++
			continue
		}
		end := strings.IndexByte(tmpl[i:], '}')
		if end < 0 {
			// No closing brace: emit the rest verbatim.
			sb.WriteString(tmpl[i:])
			break
		}
		key := tmpl[i+1 : i+end]
		if v, present := args[key]; present && isTokenName(key) {
			sb.WriteString(renderTokenValue(v, mode))
			i += end + 1
			continue
		}
		// Not a substitutable token (literal brace, or a token with no arg): emit
		// the opening '{' and resume scanning AFTER it so a nested real token like
		// the inner {channel} in `{"x":"{channel}"}` is still found.
		sb.WriteByte('{')
		i++
	}
	return sb.String()
}

// renderTokenValue renders one arg value for its substitution context.
//
// In JSON-body mode EVERY value is passed through a JSON-string escape, so no
// model-supplied value can carry an unescaped `"` or `\` into the body: a
// string arg escapes to exactly what the author's surrounding quotes expect; a
// number/bool escapes to itself (their JSON encoding has nothing to escape), so
// an unquoted `{count}` position keeps working; a map/slice arg escapes to its
// JSON text with the structural quotes escaped — usable in a quoted position,
// and merely INVALID (rejected downstream, never injected) in an unquoted one.
// Fail-closed: a crafted value can at worst break the request, not extend it.
func renderTokenValue(v interface{}, mode substMode) string {
	if mode == substModeJSONBody {
		s, ok := v.(string)
		if !ok {
			if b, err := json.Marshal(v); err == nil {
				s = string(b)
			} else {
				// Unmarshalable value (cannot arrive via JSON tools/call args);
				// escape the %v rendering rather than dropping the token.
				s = fmt.Sprintf("%v", v)
			}
		}
		// json.Marshal of a string cannot fail; strip the surrounding quotes —
		// the template author supplies their own ("{param}").
		b, _ := json.Marshal(s)
		return string(b[1 : len(b)-1])
	}
	s := fmt.Sprintf("%v", v)
	if mode == substModeURL {
		s = url.QueryEscape(s)
	}
	return s
}

// isTokenName reports whether s is a non-empty run of ASCII letters, digits, and
// underscores — the shape a {param} placeholder must have to be substituted. This
// is what disambiguates a real placeholder from a JSON object's literal braces.
func isTokenName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			continue
		}
		return false
	}
	return true
}
