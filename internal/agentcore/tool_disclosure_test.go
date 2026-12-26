package agentcore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/tools"
)

type discInput struct {
	X string `json:"x"`
}

func discNative(n int) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("native_%d", i)
		out[i] = fantasy.NewAgentTool(name, "core tool "+name,
			func(_ context.Context, _ discInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				return fantasy.NewTextResponse("ok"), nil
			})
	}
	return out
}

// fakeBroker records the last dispatched MCP call and returns a canned result,
// so the disclosure tool_call path can be verified end-to-end.
type fakeBroker struct {
	lastServer, lastTool, lastArgs string
}

func (f *fakeBroker) CallMCP(_ context.Context, server, tool string, args map[string]any) (string, bool, error) {
	raw, _ := json.Marshal(args)
	f.lastServer, f.lastTool, f.lastArgs = server, tool, string(raw)
	return "called " + server + "/" + tool, false, nil
}

func discMCPTools(n int) []mcp.ServerTool {
	out := make([]mcp.ServerTool, n)
	verbs := []string{"slack_send_message Send a message to a Slack channel",
		"jira_create_issue Create a Jira issue ticket",
		"stripe_refund_charge Refund a Stripe payment"}
	for i := 0; i < n; i++ {
		text := verbs[i%len(verbs)]
		name := strings.Fields(text)[0] + "_" + itoaDisc(i)
		out[i] = mcp.ServerTool{ServerName: "srv", Tool: mcp.Tool{
			Name:        name,
			Description: strings.SplitN(text, " ", 2)[1],
			InputSchema: map[string]interface{}{"type": "object"},
		}}
	}
	return out
}

func itoaDisc(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func toolNamesOf(ts []fantasy.AgentTool) map[string]bool {
	m := map[string]bool{}
	for _, t := range ts {
		m[t.Info().Name] = true
	}
	return m
}

// TestDisclosureBelowThresholdUnchanged: a small roster registers every MCP
// tool directly, no bridges (#506 "small catalogs unchanged").
func TestDisclosureBelowThresholdUnchanged(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "128")
	got, _, err := buildFantasyTools(context.Background(), discNative(3), discMCPTools(5), &fakeBroker{}, nil, nil, nil, nil, toolBuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	names := toolNamesOf(got)
	if names["tool_search"] || names["tool_call"] {
		t.Fatal("bridges must NOT register below threshold")
	}
	if len(got) != 8 { // 3 native + 5 mcp
		t.Fatalf("want 8 tools, got %d", len(got))
	}
}

// TestDisclosureAboveThresholdDefers: a big roster stays under the ceiling by
// deferring MCP tools behind the 3 bridges; core stays direct.
func TestDisclosureAboveThresholdDefers(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "20")
	got, _, err := buildFantasyTools(context.Background(), discNative(3), discMCPTools(200), &fakeBroker{}, nil, nil, nil, nil, toolBuildConfig{})
	if err != nil {
		t.Fatalf("a 200-tool catalog must not error: %v", err)
	}
	if len(got) > maxToolsPerRequest {
		t.Fatalf("deferred roster still exceeds ceiling: %d", len(got))
	}
	names := toolNamesOf(got)
	for _, b := range []string{"tool_search", "tool_describe", "tool_call"} {
		if !names[b] {
			t.Fatalf("bridge %s missing", b)
		}
	}
	for i := 0; i < 3; i++ {
		if !names[fmt.Sprintf("native_%d", i)] {
			t.Fatalf("core native_%d must stay direct", i)
		}
	}
	// No raw MCP tool should be directly registered (they are mcp_<srv>_<tool>).
	for n := range names {
		if strings.HasPrefix(n, "mcp_srv_") {
			t.Fatalf("MCP tool %s should be deferred, not direct", n)
		}
	}
}

// TestDisclosureSearchDescribeCall exercises the full bridge flow end-to-end,
// verifying a deferred call still routes through the broker.
func TestDisclosureSearchDescribeCall(t *testing.T) {
	broker := &fakeBroker{}
	reg := newDeferredToolRegistry(mcpToolsFrom(discMCPTools(60), broker))

	// search finds the stripe refund tool.
	search := reg.searchTool()
	sresp, _ := search.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"refund a stripe payment"}`})
	if sresp.IsError || !strings.Contains(sresp.Content, "mcp_srv_stripe_refund_charge") {
		t.Fatalf("search: %+v", sresp)
	}
	// pick the exact name from the results.
	name := firstStripe(sresp.Content)
	if name == "" {
		t.Fatalf("no stripe tool in results:\n%s", sresp.Content)
	}
	// describe returns its schema.
	dresp, _ := reg.describeTool().Run(context.Background(), fantasy.ToolCall{Input: `{"name":"` + name + `"}`})
	if dresp.IsError || !strings.Contains(dresp.Content, "JSON Schema") {
		t.Fatalf("describe: %+v", dresp)
	}
	// call dispatches through the broker with the real tool name.
	cresp, _ := reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-9", Input: `{"name":"` + name + `","arguments":{"amount":10}}`})
	if cresp.IsError {
		t.Fatalf("call: %+v", cresp)
	}
	// The advertised name is mcp_srv_<tool>; the broker receives the underlying
	// tool name + server, so a deferred call routes exactly like a direct one.
	if broker.lastServer != "srv" || !strings.HasPrefix(broker.lastTool, "stripe_refund_charge") {
		t.Fatalf("deferred call must route to the real tool via broker: got %s/%s", broker.lastServer, broker.lastTool)
	}
	if !strings.HasSuffix(name, broker.lastTool) {
		t.Fatalf("advertised name %q should end with the underlying tool %q", name, broker.lastTool)
	}
	if !strings.Contains(broker.lastArgs, "amount") {
		t.Fatalf("args not forwarded: %q", broker.lastArgs)
	}
	// The provider-facing schema must describe the nested arguments as an
	// object. json.RawMessage used to reflect as []byte → array of integers,
	// which made schema-following models emit arguments:[{...}] (#606).
	info := reg.callTool().Info()
	argsSchema, ok := info.Parameters["arguments"].(map[string]any)
	if !ok || argsSchema["type"] != "object" {
		t.Fatalf("tool_call arguments schema = %#v, want object", info.Parameters["arguments"])
	}
	// unknown name → clear error.
	if r, _ := reg.callTool().Run(context.Background(), fantasy.ToolCall{Input: `{"name":"nope"}`}); !r.IsError {
		t.Fatal("unknown tool_call must error")
	}
}

// TestDisclosureDescribeShowsRequiredAndCallEnforcesIt is the #1006 catalog
// audit regression: Stripe's every API tool marks `stripe_context` and
// `livemode` required, tool_describe printed the properties map without the
// required list, and a deferred-mode model omitted them; Stripe answered
// HTTP 422, which the broker then masked as "credential-owner call failed" (F8 has since let a 4xx through), and the
// model told the user to reconnect. tool_describe must show `required`, and
// tool_call must refuse the incomplete call BEFORE the broker, naming what is
// missing.
func TestDisclosureDescribeShowsRequiredAndCallEnforcesIt(t *testing.T) {
	broker := &fakeBroker{}
	stripe := mcp.ServerTool{ServerName: "stripe", Tool: mcp.Tool{
		Name:        "stripe_api_search",
		Description: "Search for Stripe API operations",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"intent":         map[string]interface{}{"type": "string"},
				"stripe_context": map[string]interface{}{"type": "string"},
				"livemode":       map[string]interface{}{"type": "boolean"},
				"limit":          map[string]interface{}{"type": "integer"},
			},
			"required": []interface{}{"intent", "stripe_context", "livemode"},
		},
	}}
	loose := mcp.ServerTool{ServerName: "stripe", Tool: mcp.Tool{
		Name:        "list_accounts",
		Description: "List accounts",
		InputSchema: map[string]interface{}{"type": "object"},
	}}
	reg := newDeferredToolRegistry(mcpToolsFrom([]mcp.ServerTool{stripe, loose}, broker))
	const name = "mcp_stripe_stripe_api_search"

	// describe: the schema carries the required list, and the summary line names it.
	dresp, _ := reg.describeTool().Run(context.Background(), fantasy.ToolCall{Input: `{"name":"` + name + `"}`})
	if dresp.IsError {
		t.Fatalf("describe: %+v", dresp)
	}
	for _, want := range []string{`"required": [`, `"stripe_context"`, `"livemode"`, "Required arguments: intent, stripe_context, livemode."} {
		if !strings.Contains(dresp.Content, want) {
			t.Errorf("describe output lacks %q:\n%s", want, dresp.Content)
		}
	}
	// a tool without a required list says so and prints no required key.
	lresp, _ := reg.describeTool().Run(context.Background(), fantasy.ToolCall{Input: `{"name":"mcp_stripe_list_accounts"}`})
	if lresp.IsError || !strings.Contains(lresp.Content, "Required arguments: none.") || strings.Contains(lresp.Content, `"required"`) {
		t.Errorf("describe of a tool without required: %+v", lresp)
	}

	// call missing two required arguments: refused, both named, broker untouched.
	cresp, _ := reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-1", Input: `{"name":"` + name + `","arguments":{"intent":"get balance"}}`})
	if !cresp.IsError || !strings.Contains(cresp.Content, "stripe_context, livemode") || !strings.Contains(cresp.Content, "Parameters (JSON Schema)") {
		t.Fatalf("incomplete call must be refused naming the missing arguments: %+v", cresp)
	}
	if broker.lastTool != "" {
		t.Fatalf("broker reached with an incomplete call: %s/%s", broker.lastServer, broker.lastTool)
	}
	// a JSON null counts as missing.
	nresp, _ := reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-2", Input: `{"name":"` + name + `","arguments":{"intent":"x","stripe_context":"acct_1","livemode":null}}`})
	if !nresp.IsError || !strings.Contains(nresp.Content, "livemode") || strings.Contains(nresp.Content, "stripe_context,") {
		t.Fatalf("null required argument must be reported as missing, and only it: %+v", nresp)
	}
	// complete call dispatches.
	ok, _ := reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-3", Input: `{"name":"` + name + `","arguments":{"intent":"x","stripe_context":"acct_1","livemode":false}}`})
	if ok.IsError || broker.lastTool != "stripe_api_search" || !strings.Contains(broker.lastArgs, "acct_1") {
		t.Fatalf("complete call must dispatch: %+v (broker %s/%s %s)", ok, broker.lastServer, broker.lastTool, broker.lastArgs)
	}
	// optional arguments are never demanded.
	if m := missingRequiredArguments([]string{"a"}, nil, json.RawMessage(`{"a":1,"b":2}`)); m != nil {
		t.Errorf("missing = %v, want none", m)
	}
	// an unparsable object is left to the dispatch path to report.
	if m := missingRequiredArguments([]string{"a"}, nil, json.RawMessage(`{not json`)); m != nil {
		t.Errorf("unparsable args must not be judged here: %v", m)
	}
}

// TestDisclosureRequiredNullableArgumentAcceptsNull: JSON Schema's `required`
// means present, so a required property whose own schema admits null
// (`type: ["string","null"]`, `nullable: true`, an `anyOf` arm, an `enum`
// member) must accept an explicit null through the deferred path exactly as
// the direct path would — catalog size may not change which valid calls
// execute. Only a null for a property that does NOT admit it is refused.
func TestDisclosureRequiredNullableArgumentAcceptsNull(t *testing.T) {
	broker := &fakeBroker{}
	tool := mcp.ServerTool{ServerName: "crm", Tool: mcp.Tool{
		Name:        "upsert_contact",
		Description: "Upsert a contact",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"email":    map[string]interface{}{"type": "string"},
				"phone":    map[string]interface{}{"type": []interface{}{"string", "null"}},
				"owner":    map[string]interface{}{"type": "string", "nullable": true},
				"tier":     map[string]interface{}{"anyOf": []interface{}{map[string]interface{}{"type": "string"}, map[string]interface{}{"type": "null"}}},
				"source":   map[string]interface{}{"enum": []interface{}{"web", "import", nil}},
				"unstated": map[string]interface{}{},
				"anything": true,
			},
			"required": []interface{}{"email", "phone", "owner", "tier", "source", "unstated", "anything", "undeclared"},
		},
	}}
	reg := newDeferredToolRegistry(mcpToolsFrom([]mcp.ServerTool{tool}, broker))
	const name = "mcp_crm_upsert_contact"

	// every nullable property null, plus the two whose schema says nothing: dispatches.
	resp, _ := reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-1", Input: `{"name":"` + name + `","arguments":{"email":"a@b.c","phone":null,"owner":null,"tier":null,"source":null,"unstated":null,"anything":null,"undeclared":null}}`})
	if resp.IsError || broker.lastTool != "upsert_contact" {
		t.Fatalf("nullable required arguments set to null must dispatch: %+v (broker %s)", resp, broker.lastTool)
	}
	// the one non-nullable property null: refused, and only it is named.
	broker.lastTool = ""
	resp, _ = reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-2", Input: `{"name":"` + name + `","arguments":{"email":null,"phone":null,"owner":"x","tier":"gold","source":"web","unstated":1,"anything":1,"undeclared":1}}`})
	if !resp.IsError || !strings.Contains(resp.Content, "did not receive: email.") || broker.lastTool != "" {
		t.Fatalf("null for a non-nullable required argument must be refused naming only it: %+v (broker %s)", resp, broker.lastTool)
	}
	// absent is still missing whatever the schema says about null.
	resp, _ = reg.callTool().Run(context.Background(), fantasy.ToolCall{ID: "tc-3", Input: `{"name":"` + name + `","arguments":{"email":"a@b.c","owner":null,"tier":null,"source":null,"unstated":null,"anything":null,"undeclared":null}}`})
	if !resp.IsError || !strings.Contains(resp.Content, "did not receive: phone.") {
		t.Fatalf("an absent nullable required argument is still missing: %+v", resp)
	}

	for schema, want := range map[string]bool{
		`{"type":"string"}`:                                        false,
		`{"type":"null"}`:                                          true,
		`{"type":["integer","null"]}`:                              true,
		`{"nullable":true}`:                                        true,
		`{"nullable":false,"type":"string"}`:                       false,
		`{"enum":["a","b"]}`:                                       false,
		`{"enum":["a",null]}`:                                      true,
		`{"const":null}`:                                           true,
		`{"oneOf":[{"type":"string"},{"type":"null"}]}`:            true,
		`{"anyOf":[{"type":"string"},{"type":"integer"}]}`:         false,
		`{"allOf":[{"type":["string","null"]},{"minLength":1}]}`:   true,
		`{"allOf":[{"type":"string"},{"type":["string","null"]}]}`: false,
		// an unconstrained schema accepts anything, null included.
		`{}`:                  true,
		`{"description":"x"}`: true,
		// keywords apply conjunctively: a nullable type does not override an
		// enum, const or not that excludes null, and oneOf needs exactly one arm.
		`{"type":["string","null"],"enum":["x"]}`:                  false,
		`{"type":["string","null"],"enum":["x",null]}`:             true,
		`{"nullable":true,"enum":["x"]}`:                           false,
		`{"type":["string","null"],"const":"x"}`:                   false,
		`{"type":["string","null"],"not":{"const":null}}`:          false,
		`{"not":{"type":"null"}}`:                                  false,
		`{"not":{"type":"string"}}`:                                true,
		`{"oneOf":[{"type":"null"},{"type":["string","null"]}]}`:   false,
		`{"anyOf":[{"type":"null"},{"type":["string","null"]}]}`:   true,
		`{"type":["string","null"],"allOf":[{"enum":["x",null]}]}`: true,
		`{"type":["string","null"],"allOf":[{"enum":["x"]}]}`:      false,
		// a construct fleet does not evaluate locally is never grounds to
		// refuse: the vendor gets the call and decides.
		`{"$ref":"#/$defs/x"}`:                                                   true,
		`{"oneOf":[{"$ref":"#/$defs/x"},{"type":"null"}]}`:                       true,
		`{"oneOf":[{"$ref":"#/$defs/x"},{"type":"string"}]}`:                     true,
		`{"anyOf":[{"$ref":"#/$defs/x"},{"type":"string"}]}`:                     true,
		`{"allOf":[{"$ref":"#/$defs/x"},{"type":["string","null"]}]}`:            true,
		`{"not":{"$ref":"#/$defs/x"}}`:                                           true,
		`{"if":{"type":"string"},"then":{"minLength":1},"else":{"type":"null"}}`: true,
		// ...but a sibling that plainly refuses null still decides, and two
		// arms that plainly admit it still break oneOf.
		`{"$ref":"#/$defs/x","type":"string"}`:                                        false,
		`{"oneOf":[{"$ref":"#/$defs/x"},{"type":"null"},{"type":["string","null"]}]}`: false,
		`{"allOf":[{"$ref":"#/$defs/x"},{"type":"string"}]}`:                          false,
	} {
		var m map[string]any
		if err := json.Unmarshal([]byte(schema), &m); err != nil {
			t.Fatal(err)
		}
		if got := schemaAdmitsNull(m); got != want {
			t.Errorf("schemaAdmitsNull(%s) = %v, want %v", schema, got, want)
		}
	}
	if !schemaAdmitsNull(nil) {
		t.Error("a property with no schema cannot be judged and must admit null")
	}
	// JSON Schema's boolean schemas: `true` accepts every value, `false` none.
	if !schemaAdmitsNull(true) || schemaAdmitsNull(false) {
		t.Error("boolean schema true must admit null and false must not")
	}
	if !schemaAdmitsNull(map[string]any{"anyOf": []any{false, true}}) {
		t.Error("an anyOf arm of boolean true must admit null")
	}
}

func findTool(ts []fantasy.AgentTool, name string) fantasy.AgentTool {
	for _, t := range ts {
		if t.Info().Name == name {
			return t
		}
	}
	return nil
}

// TestDisclosure_PersonaDenyGovernsDeferredTools is the #570 regression: with
// tool disclosure active (roster > threshold), a persona deny must keep the
// tool out of the deferred registry entirely — not directly registered, absent
// from tool_search/tool_describe, and rejected by tool_call BEFORE the broker
// is reached. Gate-4 must govern the deferred set exactly as it governs the
// registered roster: disclosure changes visibility, not governance.
func TestDisclosure_PersonaDenyGovernsDeferredTools(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "5")
	const denied = "mcp_srv_stripe_refund_charge_2"
	broker := &fakeBroker{}
	obs := &recordingObserver{}
	policy := PersonaToolPermissions{Deny: []string{"mcp:srv/stripe_refund_charge_2"}}
	got, _, err := buildFantasyTools(context.Background(), discNative(3), discMCPTools(20), broker, nil, nil, nil, nil,
		toolBuildConfig{personaName: "p", personaPolicy: &policy, observer: obs})
	if err != nil {
		t.Fatal(err)
	}
	names := toolNamesOf(got)
	if !names["tool_search"] || !names["tool_call"] {
		t.Fatalf("disclosure should be active (bridges registered), got %v", names)
	}
	if names[denied] {
		t.Fatalf("persona-denied tool %s was directly registered", denied)
	}
	// tool_search must not disclose the denied tool.
	sresp, _ := findTool(got, "tool_search").Run(context.Background(), fantasy.ToolCall{Input: `{"query":"refund a stripe payment","limit":50}`})
	if sresp.IsError {
		t.Fatalf("search: %+v", sresp)
	}
	if strings.Contains(sresp.Content, denied+":") {
		t.Fatalf("persona-denied tool leaked into tool_search results:\n%s", sresp.Content)
	}
	// A sibling stripe tool (not denied) proves the search itself works.
	if !strings.Contains(sresp.Content, "mcp_srv_stripe_refund_charge_5") {
		t.Fatalf("permitted sibling tool missing from search results:\n%s", sresp.Content)
	}
	// tool_describe must not reveal its schema.
	dresp, _ := findTool(got, "tool_describe").Run(context.Background(), fantasy.ToolCall{Input: `{"name":"` + denied + `"}`})
	if !dresp.IsError {
		t.Fatalf("tool_describe revealed a persona-denied tool: %+v", dresp)
	}
	// tool_call must reject it without ever reaching the broker.
	cresp, _ := findTool(got, "tool_call").Run(context.Background(), fantasy.ToolCall{ID: "tc-1", Input: `{"name":"` + denied + `","arguments":{}}`})
	if !cresp.IsError {
		t.Fatalf("tool_call dispatched a persona-denied tool: %+v", cresp)
	}
	if broker.lastTool != "" {
		t.Fatalf("broker was reached for a persona-denied tool: %s/%s", broker.lastServer, broker.lastTool)
	}
	// The suppression is audited like any Gate-4 block.
	blocked := obs.blocked()
	if len(blocked) != 1 || blocked[0]["tool"] != denied || blocked[0]["reason"] != "deny" {
		t.Fatalf("expected one persona_tool_blocked audit event for %s, got %v", denied, blocked)
	}
}

// TestDisclosure_PersonaDenyAllMCPSkipsBridges: when the persona denies the
// entire deferrable set, no registry remains and therefore no bridges register —
// the roster degrades to the direct path with zero MCP surface, rather than
// advertising bridges over an empty index.
func TestDisclosure_PersonaDenyAllMCPSkipsBridges(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "5")
	policy := PersonaToolPermissions{Deny: []string{"mcp:srv/*"}}
	got, _, err := buildFantasyTools(context.Background(), discNative(4), discMCPTools(20), &fakeBroker{}, nil, nil, nil, nil,
		toolBuildConfig{personaName: "p", personaPolicy: &policy, observer: &recordingObserver{}})
	if err != nil {
		t.Fatal(err)
	}
	names := toolNamesOf(got)
	if names["tool_search"] || names["tool_describe"] || names["tool_call"] {
		t.Fatalf("bridges must not register when the persona denied every deferrable tool: %v", names)
	}
	if len(got) != 4 { // just the native core
		t.Fatalf("want 4 native tools, got %d: %v", len(got), names)
	}
}

// TestDisclosure_PersonaFilterBelowThresholdUnchanged: below the threshold the
// persona filter applies to the directly-registered MCP tools exactly as
// before #570 — denied tool absent, siblings present, no bridges.
func TestDisclosure_PersonaFilterBelowThresholdUnchanged(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "128")
	policy := PersonaToolPermissions{Deny: []string{"mcp:srv/stripe_refund_charge_2"}}
	got, _, err := buildFantasyTools(context.Background(), discNative(2), discMCPTools(5), &fakeBroker{}, nil, nil, nil, nil,
		toolBuildConfig{personaName: "p", personaPolicy: &policy, observer: &recordingObserver{}})
	if err != nil {
		t.Fatal(err)
	}
	names := toolNamesOf(got)
	if names["tool_search"] || names["tool_call"] {
		t.Fatal("bridges must NOT register below threshold")
	}
	if names["mcp_srv_stripe_refund_charge_2"] {
		t.Fatal("persona-denied tool registered directly below threshold")
	}
	if len(got) != 6 { // 2 native + 5 mcp - 1 denied
		t.Fatalf("want 6 tools, got %d: %v", len(got), names)
	}
}

// TestDisclosureCallRepairsLegacySingletonArray locks in rolling-deploy
// compatibility for calls generated from the old, incorrect array schema.
func TestDisclosureCallRepairsLegacySingletonArray(t *testing.T) {
	broker := &fakeBroker{}
	reg := newDeferredToolRegistry(mcpToolsFrom(discMCPTools(3), broker))
	name := "mcp_srv_stripe_refund_charge_2"

	resp, err := reg.callTool().Run(context.Background(), fantasy.ToolCall{
		ID:    "legacy-1",
		Input: `{"name":"` + name + `","arguments":[{"amount":25}]}`,
	})
	if err != nil || resp.IsError {
		t.Fatalf("legacy singleton-array call should recover: resp=%+v err=%v", resp, err)
	}
	if broker.lastArgs != `{"amount":25}` {
		t.Fatalf("repaired arguments = %q, want object", broker.lastArgs)
	}
}

func TestDisclosureCallRejectsNonObjectArguments(t *testing.T) {
	reg := newDeferredToolRegistry(mcpToolsFrom(discMCPTools(3), &fakeBroker{}))
	name := "mcp_srv_stripe_refund_charge_2"
	for _, args := range []string{`[]`, `[{"amount":1},{"amount":2}]`, `"bad"`} {
		resp, err := reg.callTool().Run(context.Background(), fantasy.ToolCall{
			Input: `{"name":"` + name + `","arguments":` + args + `}`,
		})
		if err != nil || !resp.IsError || !strings.Contains(resp.Content, "arguments must be a JSON object") {
			t.Fatalf("arguments %s: resp=%+v err=%v", args, resp, err)
		}
	}
}

// mcpToolsFrom builds the *mcpTool wrappers a real buildFantasyTools would
// defer, so the registry test dispatches through the genuine broker path.
func mcpToolsFrom(sts []mcp.ServerTool, broker MCPBroker) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, len(sts))
	for i, st := range sts {
		out[i] = &mcpTool{serverName: st.ServerName, tool: st.Tool, broker: broker, policy: nil}
	}
	return out
}

func TestDisclosureSearchAndDescribeAreParallelSafe(t *testing.T) {
	reg := newDeferredToolRegistry(mcpToolsFrom(discMCPTools(3), &fakeBroker{}))
	if !reg.searchTool().Info().Parallel {
		t.Fatal("tool_search should be parallel-safe")
	}
	if !reg.describeTool().Info().Parallel {
		t.Fatal("tool_describe should be parallel-safe")
	}
}

func firstStripe(listing string) string {
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "- "))
		if strings.HasPrefix(line, "mcp_srv_stripe_refund_charge") {
			return strings.SplitN(line, ":", 2)[0]
		}
	}
	return ""
}

func TestDisclosureSearchClampsMultibyteUTF8OnRuneBoundary(t *testing.T) {
	// Place a 3-byte UTF-8 em-dash ("—", \xe2\x80\x94) starting at byte 158 of
	// the whitespace-collapsed description so a raw s[:160] slice would split
	// the rune in half and cause boundModelVisibleToolResponse to suppress the
	// entire tool_search listing as invalid-UTF-8 binary_suppressed=true.
	prefix := strings.Repeat("a", 146) + " dimensions " // 158 ASCII bytes
	desc := prefix + "— including advertiser and deal metrics for reporting"
	if len(prefix) != 158 {
		t.Fatalf("fixture prefix len = %d, want 158", len(prefix))
	}
	reg := newDeferredToolRegistry(mcpToolsFrom([]mcp.ServerTool{{
		ServerName: "triplelift",
		Tool: mcp.Tool{
			Name:        "tl_advertiser_report",
			Description: desc,
			InputSchema: map[string]any{"type": "object"},
		},
	}}, &fakeBroker{}))

	wrapped := BoundModelOutputTools([]fantasy.AgentTool{reg.searchTool()})[0]
	resp, err := wrapped.Run(context.Background(), fantasy.ToolCall{
		ID:    "search-utf8",
		Name:  "tool_search",
		Input: `{"query":"reporting dimensions metrics","limit":25}`,
	})
	if err != nil {
		t.Fatalf("tool_search Run: %v", err)
	}
	if strings.Contains(resp.Content, "binary_suppressed") || !strings.Contains(resp.Content, "mcp_triplelift_tl_advertiser_report") {
		t.Fatalf("tool_search output was falsely suppressed as binary: %s", resp.Content)
	}
}

// TestAgentcoreToolTextNamesNoRemovedTool is the agentcore half of the tools
// package's TestNativeToolTextNamesNoRemovedTool: the tools agentcore builds
// itself — confirm_audit (wired and the stub) and the tool_search /
// tool_describe / tool_call disclosure bridge — must not name, or be
// registered under, a tool ADR-0111 removed.
func TestAgentcoreToolTextNamesNoRemovedTool(t *testing.T) {
	roster := append([]fantasy.AgentTool{
		buildConfirmAuditTool(&orchestrationState{}),
		buildConfirmAuditPolicyTool(nil),
	}, newDeferredToolRegistry(nil).bridgeTools()...)
	for _, problem := range tools.RemovedToolMentions(roster) {
		t.Error(problem)
	}
}

func TestDisclosureSchemaBudgetAndSearch(t *testing.T) {
	catalog := discMCPTools(5)
	for i := range catalog {
		catalog[i].Tool.Description = "lookup records"
		catalog[i].Tool.InputSchema = map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}, "optional": map[string]any{"type": "string", "description": strings.Repeat("long ", 2000)}}, "required": []any{"id"}}
	}
	reg := newDeferredToolRegistry(mcpToolsFrom(catalog, &fakeBroker{}))
	r, _ := reg.searchTool().Run(t.Context(), fantasy.ToolCall{Input: `{"query":"lookup"}`})
	if strings.Count(r.Content, "required: id (integer)") != 3 {
		t.Fatal(r.Content)
	}
	r, _ = reg.callTool().Run(t.Context(), fantasy.ToolCall{Input: `{"name":"mcp_srv_slack_send_message_0","arguments":{}}`})
	_, schema, _ := strings.Cut(r.Content, "Parameters (JSON Schema):\n")
	if !r.IsError || !json.Valid([]byte(schema)) || len(schema) > 4096 || !strings.Contains(schema, "integer") || strings.Contains(schema, "optional") {
		t.Fatal(r.Content)
	}
}

func TestToolCall_DispatchesToolSearchAndToolDescribe(t *testing.T) {
	reg := newDeferredToolRegistry(mcpToolsFrom(discMCPTools(5), &fakeBroker{}))

	sresp, err := reg.callTool().Run(t.Context(), fantasy.ToolCall{
		ID:    "tc-search",
		Name:  toolNameToolCall,
		Input: `{"name":"tool_search","arguments":{"query":"slack"}}`,
	})
	if err != nil {
		t.Fatalf("tool_call(tool_search) error: %v", err)
	}
	if sresp.IsError || !strings.Contains(sresp.Content, "mcp_srv_slack_send_message_0") {
		t.Fatalf("tool_call(tool_search) = %+v, want matching slack tool", sresp)
	}

	dresp, err := reg.callTool().Run(t.Context(), fantasy.ToolCall{
		ID:    "tc-describe",
		Name:  toolNameToolCall,
		Input: `{"name":"tool_describe","arguments":{"name":"mcp_srv_slack_send_message_0"}}`,
	})
	if err != nil {
		t.Fatalf("tool_call(tool_describe) error: %v", err)
	}
	if dresp.IsError || !strings.Contains(dresp.Content, "Parameters (JSON Schema):") {
		t.Fatalf("tool_call(tool_describe) = %+v, want tool schema", dresp)
	}
}
