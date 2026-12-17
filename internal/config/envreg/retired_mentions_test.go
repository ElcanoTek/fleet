package envreg

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// retiredNamePattern matches any spelling RetiredAlias reports (ADR-0106) as
// a whole word: DATA_DIR inside FLEET_DATA_DIR does not count.
func retiredNamePattern(t *testing.T, prefixedOnly bool) *regexp.Regexp {
	t.Helper()
	var names []string
	for _, e := range All() {
		for _, n := range RetiredAliasesOf(e.Name) {
			if prefixedOnly && !retiredPrefixed(n) {
				continue
			}
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		t.Fatal("no retired spellings derived")
	}
	sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
	for i, n := range names {
		names[i] = regexp.QuoteMeta(n)
	}
	return regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(` + strings.Join(names, "|") + `)(?:$|[^A-Za-z0-9_])`)
}

// TestNoStringLiteralNamesARetiredAlias — ADR-0106: no help text, usage line,
// error message or other string in non-test Go code may name a removed
// CHAT_/CUTLASS_ spelling (or the bare DATA_DIR), so nothing tells an operator
// to set one. The registry itself (this package) is exempt: it is where the
// retired spellings are recognised. The bare DATA_DIR is left out here: Go
// strings pass "DATA_DIR" as the suffix of FLEET_DATA_DIR (getenvFleet), and
// the legacy-import messages name moc's own data directory.
func TestNoStringLiteralNamesARetiredAlias(t *testing.T) {
	re := retiredNamePattern(t, true)
	root := moduleRoot(t)
	var problems []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch rel {
			case ".git", "web", ".gocache", "vendor", "node_modules", filepath.Join("internal", "config", "envreg"):
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return nil //nolint:nilerr // an unparsable file is the compiler's problem, not this test's
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, uerr := strconv.Unquote(lit.Value)
			if uerr != nil {
				return true
			}
			if m := re.FindStringSubmatch(s); m != nil {
				problems = append(problems, rel+": string literal names "+m[1])
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s, a spelling ADR-0106 removed; name the FLEET_ key", p)
	}
}

// retiredDocExempt are docs that may name a removed spelling: the history.
var retiredDocExempt = map[string]string{
	"FEATURE-NOTES.md":   "historical feature notes, recorded as they shipped",
	"LEGACY-IMPORT.md":   "DATA_DIR there is the legacy moc deployment's own directory, not a fleet setting",
	"CONFIGURATION.md":   "generated from the registry, which names no retired spelling",
	"CONFIG-REGISTRY.md": "the registry's design note; its Removed aliases section documents the removal",
}

// TestDocsDoNotPointAtRetiredAliases — ADR-0106: a paragraph in docs/ (ADRs
// aside) that names a removed spelling must say it was removed or retired,
// so no page tells an operator to set one.
func TestDocsDoNotPointAtRetiredAliases(t *testing.T) {
	re := retiredNamePattern(t, false)
	docs := filepath.Join(moduleRoot(t), "docs")
	err := filepath.WalkDir(docs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "adr" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".md") {
			return nil
		}
		if _, ok := retiredDocExempt[d.Name()]; ok {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(docs, path)
		for _, para := range strings.Split(string(b), "\n\n") {
			m := re.FindStringSubmatch(para)
			if m == nil {
				continue
			}
			lower := strings.ToLower(para)
			if strings.Contains(lower, "removed") || strings.Contains(lower, "retired") || strings.Contains(para, "ADR-0106") {
				continue
			}
			t.Errorf("docs/%s names %s, a spelling ADR-0106 removed, without saying so; name the FLEET_ key", rel, m[1])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// removedNamePattern matches any setting fleet no longer has at all
// (removedSettings: ADR-0108's service token, ADR-0111's and ADR-0112's
// removed features) as a whole word.
func removedNamePattern(t *testing.T) *regexp.Regexp {
	t.Helper()
	names := RemovedSettings()
	if len(names) == 0 {
		t.Fatal("no removed settings listed")
	}
	sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = regexp.QuoteMeta(n)
	}
	return regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(` + strings.Join(quoted, "|") + `)(?:$|[^A-Za-z0-9_])`)
}

// saysRemoved reports whether text says the thing it names is gone. A
// mention that says so is history or a warning; one that does not tells a
// reader the setting still does something.
func saysRemoved(text string) bool {
	lower := strings.ToLower(strings.Join(strings.Fields(text), " "))
	return strings.Contains(lower, "removed") || strings.Contains(lower, "retired") || strings.Contains(lower, "no longer")
}

// listItem matches the first line of a Markdown list item.
var listItem = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s`)

// proseUnits splits Markdown (or a comment) into the units a mention is read
// in: paragraphs, and within them each list item (with its continuation
// lines) and each table row. A paragraph is too coarse: one "removed"
// anywhere in a long list or table would excuse every other line of it.
func proseUnits(text string) []string {
	var units, cur []string
	flush := func() {
		if len(cur) > 0 {
			units = append(units, strings.Join(cur, "\n"))
			cur = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, "|"):
			flush()
			units = append(units, line)
		case listItem.MatchString(line):
			flush()
			cur = append(cur, line)
		default:
			cur = append(cur, line)
		}
	}
	flush()
	return units
}

// sentenceEnd ends a sentence: terminal punctuation, any closing quote or
// bracket, then whitespace.
var sentenceEnd = regexp.MustCompile(`[.!?]["')\]*_]*\s+`)

// unannouncedRemoval returns the first removed setting unit names without
// saying, in the same sentence or the one right after it, that it was
// removed; "" when every mention says so.
func unannouncedRemoval(re *regexp.Regexp, unit string) string {
	text := strings.Join(strings.Fields(unit), " ")
	matches := re.FindAllStringSubmatchIndex(text, -1)
	if matches == nil {
		return ""
	}
	var bounds [][2]int
	start := 0
	for _, e := range sentenceEnd.FindAllStringIndex(text, -1) {
		bounds = append(bounds, [2]int{start, e[1]})
		start = e[1]
	}
	bounds = append(bounds, [2]int{start, len(text)})
	for _, m := range matches {
		i := 0
		for i < len(bounds)-1 && m[2] >= bounds[i][1] {
			i++
		}
		near := text[bounds[i][0]:bounds[i][1]]
		if i+1 < len(bounds) {
			near += " " + text[bounds[i+1][0]:bounds[i+1][1]]
		}
		if !saysRemoved(near) {
			return text[m[2]:m[3]]
		}
	}
	return ""
}

// removedMentionDocExempt are the prose files that may name a removed setting
// without saying so next to the mention.
var removedMentionDocExempt = map[string]string{
	filepath.Join("docs", "FEATURE-NOTES.md"): "historical feature notes, recorded as they shipped",
}

// TestRemovedSettingsAreNamedAsRemoved: a setting in removedSettings reads as
// unset whatever the environment holds, so prose that names one must say it
// is gone, or it tells an operator to set something that does nothing. ADR-0111
// removed eight subsystems and their settings, and their docs went on
// describing FLEET_SELF_IMPROVE_ENABLED and FLEET_TASK_MEMORY_* as live.
//
// Checked: the Markdown under docs/ (ADRs aside: they are the decision
// record), the top-level READMEs and AGENTS.md, deploy/, and the built-in
// skills (the /help guides among them); and every comment group and every
// prose string literal (one with a space in it: a bare name is an identifier
// in a list, such as the broker's strip list) in non-test Go code outside this
// package and the frozen legacy migrations. Each paragraph, list item and
// table row is read on its own (proseUnits), and the sentence naming the
// setting, or the one right after it, must say it was removed.
func TestRemovedSettingsAreNamedAsRemoved(t *testing.T) {
	re := removedNamePattern(t)
	root := moduleRoot(t)
	var problems []string

	checkProse := func(rel, text string) {
		for _, unit := range proseUnits(text) {
			if name := unannouncedRemoval(re, unit); name != "" {
				problems = append(problems, rel+" names "+name)
			}
		}
	}
	mdFiles := []string{"README.md", "AGENTS.md", "CONTRIBUTING.md", filepath.Join("web", "AGENTS.md")}
	for _, dir := range []string{"docs", "deploy", filepath.Join("internal", "clientconfig", "builtin_skills")} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "adr" && dir == "docs" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".md") {
				rel, _ := filepath.Rel(root, path)
				mdFiles = append(mdFiles, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range mdFiles {
		if _, ok := removedMentionDocExempt[rel]; ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		checkProse(rel, string(b))
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch rel {
			case ".git", "web", ".gocache", "vendor", "node_modules", filepath.Join("internal", "config", "envreg"), filepath.Join("internal", "migrations", "sql", "legacy"):
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if perr != nil {
			return nil //nolint:nilerr // an unparsable file is the compiler's problem, not this test's
		}
		for _, cg := range f.Comments {
			for _, unit := range proseUnits(cg.Text()) {
				if name := unannouncedRemoval(re, unit); name != "" {
					problems = append(problems, rel+":"+strconv.Itoa(fset.Position(cg.Pos()).Line)+" comment names "+name)
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, uerr := strconv.Unquote(lit.Value)
			if uerr != nil || !strings.Contains(s, " ") {
				return true
			}
			if name := unannouncedRemoval(re, s); name != "" {
				problems = append(problems, rel+":"+strconv.Itoa(fset.Position(lit.Pos()).Line)+" string literal names "+name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s, a setting fleet no longer has, without saying it was removed; say so, or drop the mention", p)
	}
}

// TestUnannouncedRemovalReadsEachItemAndSentence pins how near a removal
// note must sit to a mention: in its sentence or the next one, inside the
// same list item, table row or paragraph. Go comment groups are read the
// same way.
func TestUnannouncedRemovalReadsEachItemAndSentence(t *testing.T) {
	re := removedNamePattern(t)
	cases := []struct {
		name, text, want string
	}{
		{"same sentence", "FLEET_PHONE_A_FRIEND_MODEL was removed by ADR-0111.", ""},
		{"next sentence", "FLEET_SELF_IMPROVE_ENABLED gated the loop. ADR-0111 removed both.", ""},
		{"two sentences away", "FLEET_SELF_IMPROVE_ENABLED gated the loop. It ran daily. ADR-0111 removed it.", "FLEET_SELF_IMPROVE_ENABLED"},
		{"another list item says removed", "- boot-bound: FLEET_SELF_IMPROVE_ENABLED\n- the old card was removed", "FLEET_SELF_IMPROVE_ENABLED"},
		{"another table row says removed", "| a | FLEET_PHONE_A_FRIEND_ENABLED |\n| b | removed |", "FLEET_PHONE_A_FRIEND_ENABLED"},
		{"continuation line of the same item", "- FLEET_TASK_MEMORY_MAX_KEYS capped the keys;\n  the feature is no longer\n  there.", ""},
		{"comment group", "the reviewer reads FLEET_PHONE_A_FRIEND_MODEL\nper run, falling back to the fallback model.", "FLEET_PHONE_A_FRIEND_MODEL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			for _, unit := range proseUnits(tc.text) {
				if got = unannouncedRemoval(re, unit); got != "" {
					break
				}
			}
			if got != tc.want {
				t.Errorf("unannounced = %q, want %q", got, tc.want)
			}
		})
	}
}
