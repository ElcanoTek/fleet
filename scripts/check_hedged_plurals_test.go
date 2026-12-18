// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// hedgedPluralRoots hold the Go code whose string literals people read: the
// operator CLI's output, HTTP errors the browser shows (and translates), the
// doctor's details, task errors in the Operations Center, and the tool
// results and prompts the model reads.
var hedgedPluralRoots = []string{"internal", "cmd"}

// hedgedPlural is a noun hedged for every count: "task(s)", "match(es)",
// "entr(ies)". It reads wrong at 1 and at 2 alike, and Spanish and
// Portuguese copy it ("tarea(s)", "1 vez/veces"). A message chooses its words
// by its count instead (internal/plural, or an if/else per message).
var hedgedPlural = regexp.MustCompile(`\p{L}\((?:s|es|ies)\)`)

// httpOrHTTPS is "http(s)": a scheme, not a count.
var httpOrHTTPS = regexp.MustCompile(`(?i)\bhttps?\(s\)`)

// hedgedPluralAllowed are literals that are not words: code another program
// runs. Each entry names the file, the exact text allowed in it and why.
var hedgedPluralAllowed = []struct {
	path, text, why string
}{
	{"internal/playwrightrunner/runner.go", ".join(s)", "JavaScript source run by the Playwright runner"},
	{"internal/playwrightrunner/session.go", ".join(s)", "JavaScript source run by the Playwright session"},
}

// TestNoHedgedPluralsInGoStrings fails on a Go string literal that hedges a
// noun's number, so a message says "1 task" and "2 tasks" rather than "1
// task(s)" (QA #2102). Test files are not read: their text is for the
// person running them.
func TestNoHedgedPluralsInGoStrings(t *testing.T) {
	root := repoRoot(t)
	findings := hedgedPluralFindings(t, root, hedgedPluralRoots)
	for _, f := range findings {
		t.Errorf("%s hedges a plural; choose the words by the count (internal/plural, or one message for 1 and one for more)", f)
	}
	// The allowlist must not outlive what it allows.
	for _, a := range hedgedPluralAllowed {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(a.path)))
		if err != nil || !strings.Contains(string(data), a.text) {
			t.Errorf("hedgedPluralAllowed: %s no longer holds %q; remove the entry", a.path, a.text)
		}
	}
}

// TestHedgedPluralFindings runs the check on a small tree: what it refuses
// and what it lets through.
func TestHedgedPluralFindings(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"internal/a/a.go": "package a\n\nimport \"fmt\"\n\n" +
			"var _ = fmt.Sprintf(\"%d task(s) already exist\", 1)\n" +
			"var _ = \"%d match(es)\"\n" +
			"var _ = `two entr(ies)`\n" +
			"var _ = \"an http(s) URL or HTTPS(s)\"\n" +
			"var _ = \"1 task already exists\"\n" +
			"func f(s string) int { return len(s) }\n",
		"internal/a/a_test.go":                "package a\n\nvar _ = \"%d task(s)\"\n",
		"internal/playwrightrunner/runner.go": "package playwrightrunner\n\nconst js = `a.join(s); b.push(s)`\n",
		"cmd/x/main.go":                       "package main\n\nfunc main() { println(\"%d server(s)\") }\n",
	}
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := hedgedPluralFindings(t, root, hedgedPluralRoots)
	want := []string{
		`cmd/x/main.go:3: "%d server(s)"`,
		`internal/a/a.go:5: "%d task(s) already exist"`,
		`internal/a/a.go:6: "%d match(es)"`,
		`internal/a/a.go:7: "two entr(ies)"`,
		// Only .join(s) is allowed there: push(s) is not on the list.
		"internal/playwrightrunner/runner.go:3: \"a.join(s); b.push(s)\"",
	}
	if !slices.Equal(got, want) {
		t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// hedgedPluralFindings lists each string literal under roots (non-test Go
// files) that hedges a plural, as "path:line: text", sorted.
func hedgedPluralFindings(t *testing.T, root string, roots []string) []string {
	t.Helper()
	var out []string
	for _, dir := range roots {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			fset := token.NewFileSet()
			file, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return perr
			}
			ast.Inspect(file, func(node ast.Node) bool {
				lit, ok := node.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, uerr := strconv.Unquote(lit.Value)
				if uerr != nil {
					return true
				}
				words := httpOrHTTPS.ReplaceAllString(text, "")
				for _, a := range hedgedPluralAllowed {
					if a.path == rel {
						words = strings.ReplaceAll(words, a.text, "")
					}
				}
				if hedgedPlural.MatchString(words) {
					shown := text
					if len(shown) > 120 {
						shown = shown[:120] + "…"
					}
					out = append(out, rel+":"+strconv.Itoa(fset.Position(lit.Pos()).Line)+": "+strconv.Quote(shown))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}
