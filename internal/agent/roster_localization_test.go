package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOptionalNativeInfoLocalized: the Tools picker and the tools library
// show a built-in optional connector's name and sentence through the
// browser's catalogs (bundleText, which falls back to the engine's
// translations), as they do a bundle's. Image generation's were missing, so
// Spanish and Portuguese showed them in English (QA #2102).
func TestOptionalNativeInfoLocalized(t *testing.T) {
	t.Parallel()
	info := optionalNativeImageGenInfo()
	for _, language := range []string{"es", "pt"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app", "lib", "i18n", language+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatal(err)
		}
		for _, message := range []string{info.DisplayName, info.Description} {
			if strings.TrimSpace(catalog[message]) == "" {
				t.Errorf("%s has no translation of the built-in optional connector's %q", language, message)
			}
		}
	}
}
