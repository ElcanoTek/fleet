// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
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
// runs. Each entry names the file, the exact text allowed in it and why; the
// check fails on an entry without a reason or one no literal uses.
var hedgedPluralAllowed = []hedgedPluralAllowance{
	{"internal/playwrightrunner/runner.go", ".join(s)", "JavaScript source run by the Playwright runner"},
	{"internal/playwrightrunner/session.go", ".join(s)", "JavaScript source run by the Playwright session"},
}

type hedgedPluralAllowance struct {
	path, text, why string
}

// TestNoHedgedPluralsInGoStrings fails on a Go string literal that hedges a
// noun's number, so a message says "1 task" and "2 tasks" rather than "1
// task(s)" (QA #2102). Test files are not read: their text is for the
// person running them.
func TestNoHedgedPluralsInGoStrings(t *testing.T) {
	for _, problem := range hedgedPluralProblems(t, repoRoot(t), hedgedPluralRoots, hedgedPluralAllowed) {
		t.Error(problem)
	}
}

// TestHedgedPluralProblems runs the check on a small tree: what it refuses
// and what it lets through.
func TestHedgedPluralProblems(t *testing.T) {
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
	allowed := []hedgedPluralAllowance{
		{"internal/playwrightrunner/runner.go", ".join(s)", "JavaScript source"},
		// The text is in the file, but in code, not in a string literal.
		{"internal/a/a.go", "len(s)", "not a string"},
		{"cmd/x/main.go", "server(s)", ""},
	}
	got := hedgedPluralProblems(t, root, hedgedPluralRoots, allowed)
	want := []string{
		`cmd/x/main.go: the allowlist entry for "server(s)" gives no reason; say why the text is not a hedged word`,
		`internal/a/a.go: no string literal holds the allowlist entry "len(s)"; remove it`,
		`internal/a/a.go:5: "%d task(s) already exist" hedges a plural; choose the words by the count (internal/plural, or one message for 1 and one for more)`,
		`internal/a/a.go:6: "%d match(es)" hedges a plural; choose the words by the count (internal/plural, or one message for 1 and one for more)`,
		`internal/a/a.go:7: "two entr(ies)" hedges a plural; choose the words by the count (internal/plural, or one message for 1 and one for more)`,
		// Only .join(s) is allowed there: push(s) is not on the list.
		`internal/playwrightrunner/runner.go:3: "a.join(s); b.push(s)" hedges a plural; choose the words by the count (internal/plural, or one message for 1 and one for more)`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// hedgedPluralProblems lists, sorted, each string literal under roots
// (non-test Go files) that hedges a plural, as "path:line: text …", and each
// allowlist entry without a reason or that no literal used.
func hedgedPluralProblems(t *testing.T, root string, roots []string, allowed []hedgedPluralAllowance) []string {
	t.Helper()
	var out []string
	used := make([]bool, len(allowed))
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
				for i, a := range allowed {
					if a.path == rel && strings.Contains(words, a.text) {
						used[i] = true
						words = strings.ReplaceAll(words, a.text, "")
					}
				}
				if hedgedPlural.MatchString(words) {
					shown := text
					if len(shown) > 120 {
						shown = shown[:120] + "…"
					}
					out = append(out, fmt.Sprintf("%s:%d: %q hedges a plural; choose the words by the count (internal/plural, or one message for 1 and one for more)", rel, fset.Position(lit.Pos()).Line, shown))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, a := range allowed {
		if strings.TrimSpace(a.why) == "" {
			out = append(out, fmt.Sprintf("%s: the allowlist entry for %q gives no reason; say why the text is not a hedged word", a.path, a.text))
		}
		if !used[i] {
			out = append(out, fmt.Sprintf("%s: no string literal holds the allowlist entry %q; remove it", a.path, a.text))
		}
	}
	slices.Sort(out)
	return out
}

// hedgedPluralScriptAllowed are matches in scripts that are code, not words.
// Each entry names the file, the exact text allowed in it and why; the check
// fails on an entry without a reason or one no line uses.
var hedgedPluralScriptAllowed = []hedgedPluralAllowance{
	{"internal/clientconfig/builtin_skills/data-profiler/scripts/profile.py", "float(s)", "Python code: float() called on the variable s"},
}

// shellOrPythonShebang is the #! line of a script without an extension.
var shellOrPythonShebang = regexp.MustCompile(`^#!.*\b(?:sh|bash|dash|zsh|python[0-9.]*)\b`)

// TestNoHedgedPluralsInScripts is TestNoHedgedPluralsInGoStrings for the
// text outside Go that people read: every tracked shell script and Python
// file (the operator scripts, the CI helpers, the skill scripts whose output
// the model reads), the Makefile, the workflows, and the JavaScript tools
// outside the browser app (web/src, whose messages npm run
// check:localizations reads). It fails on a line that hedges a noun's
// number, so a script prints "1 commit" and "2 commits" rather than "1
// commit(s)" (QA #2102): scripts/lib/plural.sh in shell, a conditional
// elsewhere. A line that is only a comment is not read.
func TestNoHedgedPluralsInScripts(t *testing.T) {
	root := repoRoot(t)
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("git ls-files unavailable: %v", err)
	}
	files := hedgedPluralScriptFiles(root, strings.Split(strings.TrimRight(string(out), "\x00"), "\x00"))
	if len(files) < 50 {
		t.Fatalf("only %d scripts found to check; the file selection no longer recognizes them", len(files))
	}
	for _, problem := range scriptHedgedPluralProblems(t, root, files, hedgedPluralScriptAllowed) {
		t.Error(problem)
	}
}

// TestScriptHedgedPluralProblems runs the script check on a small tree: which
// files it reads, what it refuses and what it lets through.
func TestScriptHedgedPluralProblems(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"scripts/a.sh": "#!/usr/bin/env bash\n" +
			"# a comment may say file(s)\n" +
			"echo \"removed ${n} file(s)\"\n" +
			"echo \"an http(s) URL\"\n" +
			"echo \"$(plural \"$n\" file)\"   # a trailing comment is read: entr(ies)\n",
		"tools/b.py": "# a comment may say file(s)\n" +
			"x = float(s)\n" +
			"print(\"%d match(es)\" % n)\n" +
			"    '''a docstring is read: one box(es)'''\n",
		"Makefile":                      "# file(s)\nall:\n\t@echo \"built $$n target(s)\"\n",
		".github/workflows/ci.yml":      "# finding(s)\njobs:\n  x:\n    steps:\n      - run: |\n          # finding(s)\n          echo \"$n finding(s)\"\n",
		"tools/run":                     "#!/bin/sh\necho \"$n host(s)\"\n",
		"tools/LICENSE":                 "a word(s) in a file that is not a script\n",
		"docs/README.md":                "the file(s)\n",
		"internal/x/testdata/server.py": "print('%d tool(s)')\n",
		"web/notes.yml":                 "text: the file(s)\n",
		"web/tools/gate.cjs": "// a comment may say file(s)\n/**\n * and so may this: entr(ies)\n */\n" +
			"console.log(`${n} advisory(ies)`);\n",
		"web/src/app/page.js": "label = `${n} card(s)`;\n",
	}
	listed := make([]string, 0, len(files)+1)
	for name, text := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		listed = append(listed, name)
	}
	// A tracked symlink to a directory is listed but is not a script.
	if err := os.Symlink("x", filepath.Join(root, "internal", "link")); err != nil {
		t.Fatal(err)
	}
	listed = append(listed, "internal/link")
	slices.Sort(listed)

	selected := hedgedPluralScriptFiles(root, listed)
	wantFiles := []string{".github/workflows/ci.yml", "Makefile", "scripts/a.sh", "tools/b.py", "tools/run", "web/tools/gate.cjs"}
	if !slices.Equal(selected, wantFiles) {
		t.Errorf("files read: %v, want %v", selected, wantFiles)
	}

	allowed := []hedgedPluralAllowance{
		{"tools/b.py", "float(s)", "Python code"},
		{"tools/b.py", "len(s)", "never used"},
		{"tools/run", "host(s)", ""},
	}
	got := scriptHedgedPluralProblems(t, root, selected, allowed)
	hint := " hedges a plural; choose the words by the count (plural in scripts/lib/plural.sh, a conditional elsewhere)"
	want := []string{
		`.github/workflows/ci.yml:7: "echo \"$n finding(s)\""` + hint,
		`Makefile:3: "@echo \"built $$n target(s)\""` + hint,
		`scripts/a.sh:3: "echo \"removed ${n} file(s)\""` + hint,
		`scripts/a.sh:5: "echo \"$(plural \"$n\" file)\"   # a trailing comment is read: entr(ies)"` + hint,
		`tools/b.py: no line holds the allowlist entry "len(s)"; remove it`,
		`tools/b.py:3: "print(\"%d match(es)\" % n)"` + hint,
		`tools/b.py:4: "'''a docstring is read: one box(es)'''"` + hint,
		`tools/run: the allowlist entry for "host(s)" gives no reason; say why the text is not a hedged word`,
		"web/tools/gate.cjs:5: \"console.log(`${n} advisory(ies)`);\"" + hint,
	}
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// hedgedPluralScriptFiles keeps, from the tracked files listed, the ones
// people read the text of when they run them: shell (*.sh, *.bash, or a file
// with no extension whose #! line names a shell), Python (*.py, or a python
// #! line), Makefiles, the GitHub workflows, and JavaScript outside web/src.
// testdata is left out, as in the Go check: those files only feed tests.
func hedgedPluralScriptFiles(root string, listed []string) []string {
	var out []string
	for _, rel := range listed {
		if rel == "" || strings.Contains("/"+rel, "/testdata/") || strings.Contains("/"+rel, "/node_modules/") {
			continue
		}
		base := path.Base(rel)
		switch ext := path.Ext(rel); {
		case ext == ".sh" || ext == ".bash" || ext == ".py" || ext == ".mk" || base == "Makefile":
		case strings.HasPrefix(rel, ".github/workflows/") && (ext == ".yml" || ext == ".yaml"):
		case (ext == ".js" || ext == ".cjs" || ext == ".mjs") && !strings.HasPrefix(rel, "web/src/"):
		case ext == "" && hasScriptShebang(filepath.Join(root, filepath.FromSlash(rel))):
		default:
			continue
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, rel)
	}
	return out
}

// hasScriptShebang reports whether the file at p starts with a shell or
// Python #! line.
func hasScriptShebang(p string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	line, _ := bufio.NewReader(f).ReadString('\n')
	return shellOrPythonShebang.MatchString(line)
}

// scriptHedgedPluralProblems lists, sorted, each line of files (paths under
// root) that hedges a plural, as "path:line: text …", and each allowlist
// entry without a reason or that no line used. A line that is only a
// comment is not read: one that starts with # (or is a #! line), and in
// JavaScript one that starts with //, /* or *.
func scriptHedgedPluralProblems(t *testing.T, root string, files []string, allowed []hedgedPluralAllowance) []string {
	t.Helper()
	var out []string
	used := make([]bool, len(allowed))
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		comments := []string{"#"}
		if ext := path.Ext(rel); ext == ".js" || ext == ".cjs" || ext == ".mjs" {
			comments = []string{"//", "/*", "*"}
		}
		for i, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimLeft(line, " \t")
			if slices.ContainsFunc(comments, func(c string) bool { return strings.HasPrefix(trimmed, c) }) {
				continue
			}
			words := httpOrHTTPS.ReplaceAllString(line, "")
			for j, a := range allowed {
				if a.path == rel && strings.Contains(words, a.text) {
					used[j] = true
					words = strings.ReplaceAll(words, a.text, "")
				}
			}
			if hedgedPlural.MatchString(words) {
				shown := strings.TrimSpace(line)
				if len(shown) > 120 {
					shown = shown[:120] + "…"
				}
				out = append(out, fmt.Sprintf("%s:%d: %q hedges a plural; choose the words by the count (plural in scripts/lib/plural.sh, a conditional elsewhere)", rel, i+1, shown))
			}
		}
	}
	for i, a := range allowed {
		if strings.TrimSpace(a.why) == "" {
			out = append(out, fmt.Sprintf("%s: the allowlist entry for %q gives no reason; say why the text is not a hedged word", a.path, a.text))
		}
		if !used[i] {
			out = append(out, fmt.Sprintf("%s: no line holds the allowlist entry %q; remove it", a.path, a.text))
		}
	}
	slices.Sort(out)
	return out
}
