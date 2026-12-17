// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestDocsIndexIsComplete — docs/README.md promises "every page under docs/,
// A–Z" (it replaced the index that used to live inside AGENTS.md, and it is
// what CONTRIBUTING.md and AGENTS.md now point contributors at). A promise
// like that rots the first time someone adds a page and forgets the row, and
// the reader who then cannot find DEPLOYMENT.md has no way to know the list
// is short. So: every top-level docs/*.md must be linked from docs/README.md.
// ADRs are excluded — docs/adr/ keeps its own index (adr/README.md), which
// the docs index links as a whole.
func TestDocsIndexIsComplete(t *testing.T) {
	root := repoRoot(t)
	index := readFile(t, root, filepath.Join("docs", "README.md"))

	linked := map[string]bool{}
	for _, m := range regexp.MustCompile(`\]\(([^)#\s]+)`).FindAllStringSubmatch(index, -1) {
		linked[strings.TrimPrefix(m[1], "./")] = true
	}

	entries, err := os.ReadDir(filepath.Join(root, "docs"))
	if err != nil {
		t.Fatalf("read docs/: %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".md") || name == "README.md" {
			continue
		}
		if !linked[name] {
			t.Errorf("docs/%s is not linked from docs/README.md — add a row under \"All pages\" (A–Z, with the page's title)", name)
		}
	}
}

// TestADRIndexIsComplete — docs/adr/README.md is the ADR index the docs
// index links as a whole, so TestDocsIndexIsComplete skips ADRs. Nothing
// checked this one, and seventeen records (0016–0028, 0030, 0031, 0048 and
// the second 0012) were missing from it, among them three ADR-0111 superseded. Every
// docs/adr/NNNN-*.md but the template must have a row.
func TestADRIndexIsComplete(t *testing.T) {
	root := repoRoot(t)
	index := readFile(t, root, filepath.Join("docs", "adr", "README.md"))
	entries, err := os.ReadDir(filepath.Join(root, "docs", "adr"))
	if err != nil {
		t.Fatalf("read docs/adr/: %v", err)
	}
	record := regexp.MustCompile(`^(\d{4})-.+\.md$`)
	for _, e := range entries {
		m := record.FindStringSubmatch(e.Name())
		if m == nil || m[1] == "0000" {
			continue
		}
		if !strings.Contains(index, "| ["+m[1]+"]("+e.Name()+") |") {
			t.Errorf("docs/adr/%s has no row in docs/adr/README.md — add one under \"## Index\" (number, title, status)", e.Name())
		}
	}
}

// TestDocsRelativeLinksResolve — a page that is deleted leaves its links
// behind. ADR-0111 removed eight subsystems and deleted their design notes,
// and the docs index, FEATURE-NOTES.md and the README went on linking
// DATASETS.md, EVALS.md and SELF-IMPROVING-MEMORY.md for weeks; nothing
// checked. So every relative inline Markdown link — `[text](path)` — in
// docs/ (every subdirectory, ADRs included), deploy/, each README.md under
// internal/, the built-in fleet-guide skill (the /help guides), the
// top-level READMEs and AGENTS.md must name a file that exists.
//
// Its limits: reference-style links (`[text][ref]` with a `[ref]: path`
// line), a link title (`[text](path "title")`) and anchors (`#section`) are
// not checked, and links inside code (fenced or inline) are examples, not
// links, and are skipped.
func TestDocsRelativeLinksResolve(t *testing.T) {
	root := repoRoot(t)
	files := []string{"README.md", "AGENTS.md", "CONTRIBUTING.md", filepath.Join("web", "AGENTS.md")}
	walk := func(dir string, keep func(name string) bool) {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if !d.IsDir() && keep(d.Name()) {
				rel, _ := filepath.Rel(root, path)
				files = append(files, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s/: %v", dir, err)
		}
	}
	isMarkdown := func(name string) bool { return strings.HasSuffix(name, ".md") }
	walk("docs", isMarkdown)
	walk("deploy", isMarkdown)
	walk(filepath.Join("internal", "clientconfig", "builtin_skills", "fleet-guide"), isMarkdown)
	walk("internal", func(name string) bool { return name == "README.md" })

	fenced := regexp.MustCompile("(?s)```.*?```")
	inline := regexp.MustCompile("`[^`\n]*`")
	link := regexp.MustCompile(`\]\(([^)\s]+)\)`)
	scheme := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	for _, rel := range files {
		text := inline.ReplaceAllString(fenced.ReplaceAllString(readFile(t, root, rel), ""), "")
		for _, m := range link.FindAllStringSubmatch(text, -1) {
			target := m[1]
			if scheme.MatchString(target) || strings.HasPrefix(target, "#") {
				continue
			}
			path, _, _ := strings.Cut(target, "#")
			if path == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(root, filepath.Dir(rel), path)); err != nil {
				t.Errorf("%s links %s, which does not exist — fix the link, or drop it and say the page was deleted", rel, target)
			}
		}
	}
}
