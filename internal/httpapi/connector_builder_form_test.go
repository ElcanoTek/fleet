package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// TestConnectorBuilderCredentialsFormCarriesTheSiteURL keeps the guidance on
// the credentials form in step with resolveSecretForConnectorURL: a vaulted
// secret is used only at a site confirmed in the same form submission (or in a
// chat message after it, when the form named none), so the connector-builder
// skill and the connector_studio and playwright_browser descriptions tell the model to put a URL field on that form,
// and the skill's example form, submitted as written, is one the save can use.
// A model that put the URL only in the card's text had its approved save fail
// and needed a second form and card (#1928 QA round).
func TestConnectorBuilderCredentialsFormCarriesTheSiteURL(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../clientconfig/builtin_skills/connector-builder/SKILL.md")
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	_, step2, ok := strings.Cut(string(raw), "### Step 2")
	if !ok {
		t.Fatal("connector-builder SKILL.md lost its Step 2 heading")
	}
	step2, _, _ = strings.Cut(step2, "### Step 3")

	var rule string
	for line := range strings.SplitSeq(step2, "\n") {
		if strings.HasPrefix(line, "- **Always put the site's URL in the same form") {
			rule = line
			break
		}
	}
	if rule == "" {
		t.Fatal("connector-builder SKILL.md Step 2 lost its \"Always put the site's URL in the same form\" rule")
	}
	for _, want := range []string{"`portal_url`", `"format": "url"`, "`value` prefilled", "`$secret:<field_id>`", "same form submission", "does not count"} {
		if !strings.Contains(rule, want) {
			t.Errorf("Step 2 URL rule does not say %q: %s", want, rule)
		}
	}
	for _, id := range []string{"portal_url", "url", "base_url", "api_url", "login_url"} {
		if !isLikelyURLFieldID(id) {
			t.Errorf("%q, an id the guidance names, no longer counts as a URL field", id)
		}
	}

	for name, desc := range map[string]string{
		"connector_studio":   tools.NewConnectorStudioTool(tools.OpenHostEgress()).Info().Description,
		"playwright_browser": tools.NewPlaywrightBrowserTool(tools.OpenHostEgress()).Info().Description,
	} {
		for _, want := range []string{"'portal_url'", "format='url'", "submission", "does not count"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s description does not say %q", name, want)
			}
		}
	}

	// The example form in Step 2, submitted as written, confirms its own site.
	_, block, ok := strings.Cut(step2, "```json\n")
	if !ok {
		t.Fatal("Step 2 lost its example show_ui form")
	}
	block, _, _ = strings.Cut(block, "```")
	var form struct {
		Components []struct {
			Description string           `json:"description"`
			Children    []map[string]any `json:"children"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(block), &form); err != nil {
		t.Fatalf("parse the Step 2 example form: %v", err)
	}
	submission := map[string]any{}
	var siteURL, secretField string
	for _, sec := range form.Components {
		for _, c := range sec.Children {
			id, _ := c["id"].(string)
			switch {
			case c["format"] == "url":
				siteURL, _ = c["value"].(string)
				submission[id] = siteURL
			case c["format"] == "password":
				secretField = id
				submission[id] = "example-form-secret-4242"
			case c["type"] == "choice":
				submission[id] = c["value"]
			default:
				submission[id] = "alice@acme.com"
			}
		}
	}
	if siteURL == "" || secretField == "" {
		t.Fatalf("Step 2 example form has no prefilled format=url field (%q) or no password field (%q)", siteURL, secretField)
	}

	resolve := func(t *testing.T, formJSON string, values map[string]any) error {
		t.Helper()
		s := &Server{}
		user, convID := "alice@acme.com", "conv-"+t.Name()
		tc, _ := json.Marshal(agent.ToolCallContent{ID: "card-1", Name: "show_ui", Input: formJSON})
		history := []agent.HistoryEntry{{Role: "assistant", Type: "tool_call", Content: tc}}
		body, _ := json.Marshal(values)
		s.vaultUISubmissionSecretsWithHistory(user, convID, "[UI submission] card=card-1 action=connect\n"+string(body), history)
		_, err := s.resolveSecretForConnectorURL(context.Background(), user, convID, "acme_portal", "$secret:"+secretField, strings.TrimSuffix(siteURL, "/")+"/login")
		return err
	}

	t.Run("example form", func(t *testing.T) {
		if err := resolve(t, block, submission); err != nil {
			t.Fatalf("the Step 2 example form does not confirm its own site: %v", err)
		}
	})

	// The same form with the URL only in the section's description: the rule
	// the guidance names is why this one fails.
	t.Run("url only in the description", func(t *testing.T) {
		var spec map[string]any
		if err := json.Unmarshal([]byte(block), &spec); err != nil {
			t.Fatal(err)
		}
		sec := spec["components"].([]any)[0].(map[string]any)
		var kept []any
		for _, c := range sec["children"].([]any) {
			if c.(map[string]any)["format"] != "url" {
				kept = append(kept, c)
			}
		}
		sec["children"] = kept
		sec["description"] = "Enter your login for " + siteURL + "."
		formJSON, _ := json.Marshal(spec)
		values := map[string]any{}
		for k, v := range submission {
			if v != siteURL {
				values[k] = v
			}
		}
		err := resolve(t, string(formJSON), values)
		if err == nil || !strings.Contains(err.Error(), "not authorized for host") {
			t.Fatalf("a form naming its site only in the description resolved the secret (err=%v)", err)
		}
	})
}
