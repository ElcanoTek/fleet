// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package messenger

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

var slot = regexp.MustCompile(`\{[^}]*\}`)

// Every message exists in every language, translated, with the same slots.
func TestLocalesAreComplete(t *testing.T) {
	t.Parallel()
	if len(Languages) != 18 {
		t.Fatalf("%d languages, want fleet's 18", len(Languages))
	}
	en := catalogs["en"]
	// Words these languages really do share with English.
	same := map[string]bool{"cc": true, "bcc": true, "chat": true, "body": true, "title_action": true}
	for _, lang := range Languages {
		if len(catalogs[lang]) != len(en) {
			t.Errorf("%s has %d messages, English %d", lang, len(catalogs[lang]), len(en))
		}
		for key, want := range en {
			got := catalogs[lang][key]
			if strings.TrimSpace(got) == "" {
				t.Errorf("%s: %s is missing", lang, key)
				continue
			}
			if lang != "en" && got == want && !same[key] {
				t.Errorf("%s: %s is still English: %q", lang, key, got)
			}
			a, b := slot.FindAllString(want, -1), slot.FindAllString(got, -1)
			slices.Sort(a)
			slices.Sort(b)
			if !slices.Equal(slices.Compact(a), slices.Compact(b)) {
				t.Errorf("%s: %s has slots %v, English %v", lang, key, b, a)
			}
		}
	}
}

func TestTextFillsSlotsOnceAndFallsBackToEnglish(t *testing.T) {
	t.Parallel()
	if got := Text("en", "title_action", "tool", "{app}", "app", "X"); got != "Run {app}?" {
		t.Errorf("a slot inside a value was filled: %q", got)
	}
	for tag, want := range map[string]string{"pt-BR": "pt", "zh_Hans": "zh", "iw": "he", "": "en", "xx": "en", "DE": "de"} {
		if got := Language(tag); got != want {
			t.Errorf("Language(%q) = %q, want %q", tag, got, want)
		}
	}
}
