package mcp

import (
	"os"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
)

// TestConnectorBuilderSkillNamesCriticalPlaywrightRules keeps the
// connector-builder skill's test_custom_tool paragraph in step with
// isPlaywrightToolSpecCritical: test_custom_tool refuses a critical tool, so
// the skill names every step and write verb that makes a playwright tool
// critical, and the model calls such a tool directly instead of staging a
// test card that can never run (#1928 QA round).
func TestConnectorBuilderSkillNamesCriticalPlaywrightRules(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../clientconfig/builtin_skills/connector-builder/SKILL.md")
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	var para string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(line, "`test_custom_tool` runs read-only tools only") {
			para = line
			break
		}
	}
	if para == "" {
		t.Fatal("connector-builder SKILL.md lost its \"`test_custom_tool` runs read-only tools only\" paragraph")
	}
	for _, step := range playwrightMutatingSteps {
		if !strings.Contains(para, "`"+step+"`") {
			t.Errorf("skill paragraph does not name the %q step that makes a playwright tool critical", step)
		}
		if !isPlaywrightToolSpecCritical(PlaywrightToolSpec{Name: "read", Steps: []playwrightrunner.Step{{Action: step}}}) {
			t.Errorf("a %q step no longer makes a playwright tool critical", step)
		}
	}
	for _, verb := range playwrightWriteVerbs {
		if !strings.Contains(para, "`"+verb+"`") {
			t.Errorf("skill paragraph does not name the write verb %q", verb)
		}
	}
	if !strings.Contains(para, "mcp_<name>_<tool>") {
		t.Error("skill paragraph no longer tells the model to call the connector's own tool directly")
	}
}
