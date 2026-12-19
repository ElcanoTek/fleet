// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The user guides (docs/USER-GUIDES.md) are ONE document with two readers:
//
//   - internal/clientconfig/builtin_skills/fleet-guide/*.md — what the built-in
//     `fleet-guide` skill hands the agent when a user asks how fleet works.
//   - web/src/app/help/guides/*.md — what /help renders in the app.
//
// Neither direction of linking is available: go:embed cannot reach outside its
// own package, and Turbopack refuses to build through a symlink that leaves the
// Next project root. So the web tree keeps a verbatim copy, and this test is
// what keeps a copy from quietly becoming a fork — the failure mode being an
// assistant that confidently cites a page the user is not reading.
//
// The skill's copy is the source of truth; `make sync-guides` refreshes the
// other one.
func TestUserGuidesAreInSync(t *testing.T) {
	root := repoRoot(t)
	const (
		skillDir = "internal/clientconfig/builtin_skills/fleet-guide"
		webDir   = "web/src/app/help/guides"
	)

	// The user guides are canonical English only (see AGENTS.md and
	// docs/USER-GUIDES.md): UI chrome is localized in all 18 languages, while
	// the long-form guides live once in English so they cannot fork or drift
	// across partial locale subsets, and the assistant answers in the user's
	// language from the canonical English source. Reject any nested locale
	// directory in either tree.
	guides := guideMarkdownFiles(t, filepath.Join(root, skillDir))
	if len(guides) == 0 {
		t.Fatalf("no guide Markdown found under %s — did the fleet-guide skill move?", skillDir)
	}

	for _, name := range guides {
		if strings.ContainsRune(filepath.ToSlash(name), '/') {
			t.Errorf("%s/%s is in a subdirectory; user guides are canonical English only (no per-locale forks — see AGENTS.md and docs/USER-GUIDES.md)", skillDir, name)
			continue
		}
		want := readFile(t, root, filepath.Join(skillDir, name))
		got, err := os.ReadFile(filepath.Join(root, webDir, name))
		if err != nil {
			t.Errorf("%s/%s is missing (the /help page reads it): run `make sync-guides`", webDir, name)
			continue
		}
		if string(got) != want {
			t.Errorf("%s/%s has drifted from %s/%s — edit the skill's copy, then run `make sync-guides`",
				webDir, name, skillDir, name)
		}
	}

	// The reverse direction: a guide added to the web tree alone would render
	// in the app and be invisible to the assistant.
	webGuides := guideMarkdownFiles(t, filepath.Join(root, webDir))
	known := map[string]bool{}
	for _, name := range guides {
		known[name] = true
	}
	for _, name := range webGuides {
		if strings.ContainsRune(filepath.ToSlash(name), '/') {
			t.Errorf("%s/%s is in a subdirectory; user guides are canonical English only (no per-locale forks — see AGENTS.md and docs/USER-GUIDES.md)", webDir, name)
			continue
		}
		if !known[name] {
			t.Errorf("%s/%s has no counterpart in %s — a guide the app shows but the assistant cannot read; add it to the skill",
				webDir, name, skillDir)
		}
	}
}

func guideMarkdownFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir {
				rel, _ := filepath.Rel(dir, path)
				t.Errorf("%s/%s is a subdirectory; user guides are canonical English only (no per-locale forks — see AGENTS.md and docs/USER-GUIDES.md)", dir, rel)
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".md") || entry.Name() == "SKILL.md" {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("read guide Markdown under %s: %v", dir, err)
	}
	return files
}
