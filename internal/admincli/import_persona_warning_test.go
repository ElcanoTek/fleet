package admincli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A conversation imported onto a persona the bundle does not ship runs on the
// default persona, unless the manifest sets that persona a tool policy, in
// which case its turns keep failing (httpapi.bundlePersonaRunsDefault): the
// import's warning says which.
func TestImportUnknownPersonaWarningSaysWhatTheTurnsDo(t *testing.T) {
	dir := t.TempDir()
	manifest := "personas:\n  - name: narrow\n    tool_permissions:\n      allow:\n        - bash\n"
	if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "personas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "personas", "assistant.yaml"), []byte("name: assistant\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_CLIENT_CONFIG_DIR", dir)

	if err := os.WriteFile(filepath.Join(dir, "personas", "legacy.yml"), []byte("name: legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "personas", "upper.YAML"), []byte("name: upper\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cat := loadChatCatalog(&importStats{})
	if !cat.loaded || !cat.personas["assistant.yaml"] || cat.personas["narrow.yaml"] {
		t.Fatalf("catalog = %+v", cat)
	}
	// Every form a turn loads counts as shipped; a .yml file is not one a
	// turn reads, nor is upper.yaml, the file a turn on "upper" reads, on a
	// case-sensitive file system.
	for p, want := range map[string]bool{
		"assistant": true, "assistant.yaml": true, "personas/assistant.yaml": true,
		"upper.YAML": true, "upper": false,
		"legacy": false, "narrow": false, "gone": false,
	} {
		if got := cat.shipsPersona(p); got != want {
			t.Errorf("shipsPersona(%q) = %v, want %v", p, got, want)
		}
	}
	for _, tc := range []struct {
		persona, want, notWant string
	}{
		{"gone", "will run on the default persona", "will fail"},
		{"narrow", "every turn on those conversations will fail", "default persona"},
		{"personas/narrow.yaml", "every turn on those conversations will fail", "default persona"},
	} {
		got := cat.unknownPersonaWarning(tc.persona, 2)
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.notWant) || !strings.Contains(got, "set on 2 conversations") {
			t.Errorf("%s: warning = %q, want it to say %q", tc.persona, got, tc.want)
		}
	}
	// One conversation: the words agree with 1 (QA #2102: "conversation(s)").
	for persona, want := range map[string]string{
		"gone":   "persona \"gone\" (set on 1 conversation) is not in the loaded bundle's personas/ — that conversation will run on the default persona until the persona is added or the conversation is reassigned",
		"narrow": "persona \"narrow\" (set on 1 conversation) is not in the loaded bundle's personas/, and the manifest sets it a tool policy — every turn on that conversation will fail until the persona file is added or the conversation is reassigned",
	} {
		if got := cat.unknownPersonaWarning(persona, 1); got != want {
			t.Errorf("%s at 1: warning = %q, want %q", persona, got, want)
		}
	}
}
