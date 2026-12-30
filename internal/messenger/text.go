// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package messenger

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"
)

// The messages fleet writes in a chat app, in fleet's 18 interface languages
// (docs/LOCALIZATION.md). The app has no page that could load the web's
// catalogs, so the server holds these itself. A person's messages use the
// interface language their browser had when they linked, and follow it when
// they change it.
//
//go:embed locales/*.json
var localeFiles embed.FS

// Languages are the interface languages, English first.
var Languages = []string{"en", "es", "pt", "de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"}

var catalogs = loadCatalogs()

func loadCatalogs() map[string]map[string]string {
	out := make(map[string]map[string]string, len(Languages))
	for _, l := range Languages {
		raw, err := localeFiles.ReadFile("locales/" + l + ".json")
		if err != nil {
			panic(fmt.Sprintf("messenger: locale %s: %v", l, err)) // embedded at build time
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			panic(fmt.Sprintf("messenger: locale %s: %v", l, err))
		}
		out[l] = m
	}
	return out
}

// Language returns the supported language a tag such as "pt-BR" names, or "en".
func Language(tag string) string {
	base, _, _ := strings.Cut(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(tag)), "_", "-"), "-")
	if base == "iw" {
		base = "he"
	}
	for _, l := range Languages {
		if l == base {
			return l
		}
	}
	return "en"
}

// Text returns message key in lang with its {slots} filled from pairs
// ("app", "Fleet", …). A slot's value is inserted as it is, once: braces in a
// value are not read as slots.
func Text(lang, key string, pairs ...string) string {
	msg, ok := catalogs[Language(lang)][key]
	if !ok {
		msg = catalogs["en"][key]
	}
	args := make([]string, 0, len(pairs))
	for i := 0; i+1 < len(pairs); i += 2 {
		args = append(args, "{"+pairs[i]+"}", pairs[i+1])
	}
	return strings.NewReplacer(args...).Replace(msg)
}
