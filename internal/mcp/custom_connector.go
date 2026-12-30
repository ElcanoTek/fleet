package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/redact"
)

// AddHTTPToolsOnServer registers inline HTTP tools under a named server (for
// example a user-owned or shared custom "http_tools" connector in
// remote_mcp_servers) so they appear as mcp_<serverName>_<toolName> and flow
// through the exact same MCP governance, policy, and secret-redaction pipeline.
func (c *Client) AddHTTPToolsOnServer(serverName string, specs []HTTPToolSpec, httpClient ...*http.Client) error {
	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		return fmt.Errorf("server name is required")
	}
	if len(specs) == 0 {
		return fmt.Errorf("at least one HTTP tool spec is required")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, exists := c.servers[serverName]; exists && existing != nil {
		_ = existing.transport.Close()
	}

	tr := &httpToolTransport{tools: make(map[string]HTTPToolSpec, len(specs)), refuseRedactedArgs: true}
	if len(httpClient) > 0 && httpClient[0] != nil {
		// Preserve newHTTPToolClient's redirect policy (follow redirects while
		// stripping credential headers on cross-origin hops) even when the caller
		// passes an httpClient configured with a custom DialContext.
		dial := httpToolDialContext
		if ht, ok := httpClient[0].Transport.(*http.Transport); ok && ht != nil && ht.DialContext != nil {
			dial = ht.DialContext
		}
		tr.client = newHTTPToolClient(dial)
	}
	server := &Server{
		name:      serverName,
		transport: tr,
	}
	for _, spec := range specs {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			continue
		}
		critical := HTTPToolMethodCritical(spec.Method)
		if spec.Method == "" {
			spec.Method = "GET"
		} else {
			spec.Method = strings.ToUpper(strings.TrimSpace(spec.Method))
		}
		schema := spec.InputSchema
		if schema == nil {
			schema = map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
		}
		tr.tools[name] = spec
		server.tools = append(server.tools, Tool{
			Name:        name,
			Description: spec.Description,
			InputSchema: schema,
			Critical:    critical,
		})
	}
	if len(server.tools) == 0 {
		return fmt.Errorf("no valid HTTP tools in connector %q", serverName)
	}
	c.servers[serverName] = server
	return nil
}

// PlaywrightToolSpec defines a single declarative Playwright browser tool inside
// a custom "playwright" connector. Credentials are already resolved host-side.
type PlaywrightToolSpec struct {
	Name        string
	Description string
	URL         string
	Steps       []playwrightrunner.Step
	Credentials playwrightrunner.Credentials
	InputSchema map[string]interface{}
}

// PlaywrightEgress is the network posture a saved browser connector's runs
// follow: its Chromium runs on the host, outside the sandbox (ADR-0127). The
// caller builds it from the run's posture (agent.RemoteMCPSelection.Egress).
type PlaywrightEgress struct {
	// Refusal, when set, refuses every call before a browser starts: the run
	// has no outside network.
	Refusal error
	// HostPolicy, when set, is checked by the guard proxy on every connection
	// the browser opens (playwrightrunner.HostPolicy); nil admits every
	// address the SSRF guard does.
	HostPolicy playwrightrunner.HostPolicy
}

// AddPlaywrightToolsOnServer registers declarative Playwright browser tools
// under a named server so they appear as mcp_<serverName>_<toolName>. Every
// call of them runs under egress.
func (c *Client) AddPlaywrightToolsOnServer(serverName string, specs []PlaywrightToolSpec, egress PlaywrightEgress) error {
	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		return fmt.Errorf("server name is required")
	}
	if len(specs) == 0 {
		return fmt.Errorf("at least one Playwright tool spec is required")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, exists := c.servers[serverName]; exists && existing != nil {
		_ = existing.transport.Close()
	}

	tr := &playwrightToolTransport{tools: make(map[string]PlaywrightToolSpec, len(specs)), egress: egress}
	server := &Server{
		name:      serverName,
		transport: tr,
	}
	for _, spec := range specs {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			continue
		}
		schema := spec.InputSchema
		if schema == nil {
			schema = map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
		}
		tr.tools[name] = spec
		server.tools = append(server.tools, Tool{
			Name:        name,
			Description: spec.Description,
			InputSchema: schema,
			Critical:    IsPlaywrightToolSpecCritical(spec),
		})
	}
	if len(server.tools) == 0 {
		return fmt.Errorf("no valid Playwright tools in connector %q", serverName)
	}
	c.servers[serverName] = server
	return nil
}

// playwrightMutatingSteps and playwrightWriteVerbs decide which saved
// playwright tools are critical: a step that changes the page, or a name that
// starts or ends with a write verb. connector_studio's test_custom_tool refuses
// a critical tool, and the connector-builder skill lists both sets so the
// model calls such a tool directly instead of staging a test that cannot run
// (TestConnectorBuilderSkillNamesCriticalPlaywrightRules keeps them in step).
var (
	playwrightMutatingSteps = []string{"fill", "click", "press", "select"}
	playwrightWriteVerbs    = []string{"create", "update", "delete", "remove", "destroy", "submit", "write"}
)

// HTTPToolMethodCritical reports whether a custom HTTP tool with this method
// is registered as critical: anything but GET, in any case and spacing. An
// empty method is GET; a blank one is not. connector_studio's test_custom_tool
// reads it to refuse such a tool before an approval card is staged, so both
// agree on which tools are read-only.
func HTTPToolMethodCritical(method string) bool {
	return method != "" && !strings.EqualFold(strings.TrimSpace(method), "GET")
}

// IsPlaywrightToolSpecCritical reports whether a custom Playwright tool is
// registered as critical: a step that types, clicks, presses or selects, or a
// name that starts or ends with a write verb. Only Name and Steps are read:
// connector_studio's stager reads it from a saved tool to refuse
// test_custom_tool before an approval card is staged.
func IsPlaywrightToolSpecCritical(spec PlaywrightToolSpec) bool {
	for _, st := range spec.Steps {
		if slices.Contains(playwrightMutatingSteps, strings.ToLower(strings.TrimSpace(st.Action))) {
			return true
		}
	}
	lower := strings.ToLower(strings.TrimSpace(spec.Name))
	for _, verb := range playwrightWriteVerbs {
		if lower == verb || strings.HasPrefix(lower, verb+"_") || strings.HasSuffix(lower, "_"+verb) {
			return true
		}
	}
	return false
}

type playwrightToolTransport struct {
	mu     sync.RWMutex
	tools  map[string]PlaywrightToolSpec
	egress PlaywrightEgress
}

func (t *playwrightToolTransport) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if method != "tools/call" {
		return nil, fmt.Errorf("playwright tool transport: unsupported method %q", method)
	}
	p, ok := params.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("playwright tool transport: malformed tools/call params")
	}
	name, _ := p[jsonRPCFieldName].(string)
	t.mu.RLock()
	spec, ok := t.tools[name]
	t.mu.RUnlock()
	if !ok {
		return nil, MarkNotSent(fmt.Errorf("playwright tool not found: %s", name))
	}
	args, _ := p["arguments"].(map[string]interface{})
	switch {
	case playwrightSpecCarriesMarkerOrVaultRef(spec):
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
	case t.egress.Refusal != nil:
		return json.Marshal(&ToolResult{
			Content: []ContentBlock{{Type: "text", Text: t.egress.Refusal.Error()}},
			IsError: true,
		})
	}

	runRes, err := playwrightrunner.Run(ctx, playwrightrunner.RunRequest{
		URL:         spec.URL,
		Steps:       spec.Steps,
		Credentials: spec.Credentials,
		Args:        args,
		HostPolicy:  t.egress.HostPolicy,
	})
	if errors.Is(err, playwrightrunner.ErrCutOff) {
		// Its steps may have run (delivery.go): not the tool's own answer.
		return nil, fmt.Errorf("playwright browser error: %w", err)
	}
	if err != nil {
		return json.Marshal(&ToolResult{
			Content: []ContentBlock{{Type: "text", Text: fmt.Sprintf("playwright browser error: %v", err)}},
			IsError: true,
		})
	}
	outBytes, err := json.MarshalIndent(runRes, "", "  ")
	if err != nil {
		return nil, err
	}
	return json.Marshal(&ToolResult{
		Content: []ContentBlock{{Type: "text", Text: string(outBytes)}},
	})
}

func (t *playwrightToolTransport) Notify(context.Context, string, interface{}) error { return nil }
func (t *playwrightToolTransport) Close() error                                      { return nil }

func playwrightSpecCarriesMarkerOrVaultRef(spec PlaywrightToolSpec) bool {
	has := func(s string) bool {
		return strings.Contains(s, redact.MarkerPrefix) || strings.Contains(s, redact.VaultReferencePrefix)
	}
	if has(spec.URL) || playwrightrunner.CredentialsCarryMarkerOrVaultRef(spec.Credentials) {
		return true
	}
	for _, st := range spec.Steps {
		if has(st.Selector) || has(st.Value) || has(st.Attribute) {
			return true
		}
	}
	return false
}
