package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

func TestFindFilesTool_ListAndGlob(t *testing.T) {
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)

	convID := "conv-find-files"
	convDir, err := EnsureWorkspaceDir(convID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(convDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("report.csv", "a,b\n1,2\n")
	mustWrite("nested/metrics.yaml", "metric: revenue\n")
	mustWrite("nested/notes.md", "# Notes\n")
	mustWrite(".git/HEAD", "ref: refs/heads/main\n")
	mustWrite("node_modules/pkg/index.js", "module.exports = {}\n")
	mustWrite(".hidden.txt", "secret\n")

	sb := fsTestSandbox(t)
	ctx := WithConversationID(context.Background(), convID)

	// Immediate listing skips .git, node_modules, and hidden files by default.
	out, err := runFindFiles(ctx, sb, FindFilesParams{})
	if err != nil {
		t.Fatalf("runFindFiles root: %v", err)
	}
	if !strings.Contains(out, "report.csv") || !strings.Contains(out, "nested/") {
		t.Fatalf("root listing missing expected entries:\n%s", out)
	}
	for _, skip := range []string{".git", "node_modules", ".hidden.txt"} {
		if strings.Contains(out, skip) {
			t.Errorf("root listing should skip %q:\n%s", skip, out)
		}
	}

	// Recursive glob finds nested YAML.
	globOut, err := runFindFiles(ctx, sb, FindFilesParams{Pattern: "**/*.yaml"})
	if err != nil {
		t.Fatalf("runFindFiles glob: %v", err)
	}
	if !strings.Contains(globOut, "nested/metrics.yaml") || strings.Contains(globOut, "report.csv") {
		t.Fatalf("unexpected glob output:\n%s", globOut)
	}

	// IncludeHidden surfaces dotfiles while still skipping .git/node_modules.
	hiddenOut, err := runFindFiles(ctx, sb, FindFilesParams{IncludeHidden: true})
	if err != nil {
		t.Fatalf("runFindFiles hidden: %v", err)
	}
	if !strings.Contains(hiddenOut, ".hidden.txt") || strings.Contains(hiddenOut, ".git") {
		t.Fatalf("unexpected hidden listing:\n%s", hiddenOut)
	}

	// Leading-dot glob patterns must preserve the dot (not strip it via lstrip("./")).
	mustWrite(".config/settings.json", `{"ok":true}`)
	dotExact, err := runFindFiles(ctx, sb, FindFilesParams{Pattern: ".hidden.txt"})
	if err != nil {
		t.Fatalf("runFindFiles .hidden.txt: %v", err)
	}
	if !strings.Contains(dotExact, ".hidden.txt") {
		t.Fatalf("expected .hidden.txt match, got:\n%s", dotExact)
	}
	dotNested, err := runFindFiles(ctx, sb, FindFilesParams{Pattern: ".config/*.json"})
	if err != nil {
		t.Fatalf("runFindFiles .config/*.json: %v", err)
	}
	if !strings.Contains(dotNested, ".config/settings.json") {
		t.Fatalf("expected .config/settings.json match, got:\n%s", dotNested)
	}

	// Path-aware glob semantics: src/**/*.go matches 0+ intermediate dirs,
	// while src/*.go stays within a single directory segment.
	mustWrite("src/main.go", "package main\n")
	mustWrite("src/nested/other.go", "package nested\n")
	recGo, err := runFindFiles(ctx, sb, FindFilesParams{Pattern: "src/**/*.go"})
	if err != nil {
		t.Fatalf("runFindFiles src/**/*.go: %v", err)
	}
	if !strings.Contains(recGo, "src/main.go") || !strings.Contains(recGo, "src/nested/other.go") {
		t.Fatalf("src/**/*.go should match both direct and nested files:\n%s", recGo)
	}
	directGo, err := runFindFiles(ctx, sb, FindFilesParams{Pattern: "src/*.go"})
	if err != nil {
		t.Fatalf("runFindFiles src/*.go: %v", err)
	}
	if !strings.Contains(directGo, "src/main.go") || strings.Contains(directGo, "src/nested/other.go") {
		t.Fatalf("src/*.go should match only src/main.go, got:\n%s", directGo)
	}

	// MaxResults caps output and annotates truncation.
	capOut, err := runFindFiles(ctx, sb, FindFilesParams{Pattern: "*", MaxResults: 1})
	if err != nil {
		t.Fatalf("runFindFiles max_results: %v", err)
	}
	if !strings.Contains(capOut, "showing first 1 results") {
		t.Fatalf("expected truncation note:\n%s", capOut)
	}

	// Traversal outside workspace is refused.
	if _, err := runFindFiles(ctx, sb, FindFilesParams{Path: "../"}); err == nil {
		t.Fatal("expected traversal error for ../")
	}

	// Nil sandbox fails closed.
	if _, err := runFindFiles(ctx, nil, FindFilesParams{}); err == nil || !strings.Contains(err.Error(), "requires a sandbox") {
		t.Fatalf("nil sandbox err = %v, want requires a sandbox", err)
	}
}

func TestFindFilesAndViewFile_SupportingDocsAndMissingFile(t *testing.T) {
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)
	// Place skillsRoot outside AllowedBaseDirs (/var/tmp, not /tmp) to mirror
	// production deployments where /opt/fleet/client/skills is outside /var/lib/fleet/workspace.
	skillsRoot, err := os.MkdirTemp("/var/tmp", "fleet-skills-doc-test-")
	if err != nil {
		t.Skipf("create supporting-doc fixture outside host allowlist: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(skillsRoot) })
	SetSupportingDocDirs(map[string]string{"skills": skillsRoot})
	t.Cleanup(func() { SetSupportingDocDirs(nil) })

	if err := os.MkdirAll(filepath.Join(skillsRoot, "ssp-deal-capabilities", "reference"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillsRoot, "ssp-deal-capabilities", "SKILL.md"), []byte("# SSP Deal Capabilities\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	convID := "conv-supporting-docs"
	if _, err := EnsureWorkspaceDir(convID); err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	sb := fsTestSandbox(t)
	ctx := WithConversationID(context.Background(), convID)

	// Listing workspace root surfaces the registered skills/ directory.
	rootList, err := runFindFiles(ctx, sb, FindFilesParams{})
	if err != nil {
		t.Fatalf("runFindFiles root: %v", err)
	}
	if !strings.Contains(rootList, "skills/") {
		t.Fatalf("expected skills/ in root listing:\n%s", rootList)
	}

	// Browsing inside skills/ works through the read-only mount.
	skillList, err := runFindFiles(ctx, sb, FindFilesParams{Path: "skills", Pattern: "**/*.md"})
	if err != nil {
		t.Fatalf("runFindFiles skills: %v", err)
	}
	if !strings.Contains(skillList, "ssp-deal-capabilities/SKILL.md") {
		t.Fatalf("expected SKILL.md in skills listing:\n%s", skillList)
	}

	// Regression: missing file beneath a registered supporting-doc mount must
	// report "file not found", never a misleading "path security violation".
	_, err = runViewFile(ctx, sb, ViewFileParams{Path: "skills/ssp-deal-capabilities/reference/openx.md"})
	if err == nil {
		t.Fatal("expected error for missing supporting-doc file")
	}
	if !strings.Contains(err.Error(), "file not found") || strings.Contains(err.Error(), "path security violation") {
		t.Fatalf("missing supporting-doc err = %q, want file not found (not path security violation)", err.Error())
	}

	// Missing directory under skills/ also reports path not found.
	_, err = runFindFiles(ctx, sb, FindFilesParams{Path: "skills/nonexistent"})
	if err == nil || !strings.Contains(err.Error(), "path not found") || strings.Contains(err.Error(), "path security violation") {
		t.Fatalf("missing supporting-doc dir err = %v, want path not found", err)
	}
}

func TestSearchFilesTool_RegexLiteralContextAndBinarySkip(t *testing.T) {
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)

	convID := "conv-search-files"
	convDir, err := EnsureWorkspaceDir(convID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "alpha.py"), []byte("line1\ndef compute_margin(spend, rev):\n    return rev - spend\nline4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "notes.txt"), []byte("Margin target is 25% [draft]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "binary.bin"), []byte("compute_margin\x00binary"), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := fsTestSandbox(t)
	ctx := WithConversationID(context.Background(), convID)

	// Regex + include filter + context lines; binary file skipped.
	out, err := runSearchFiles(ctx, sb, SearchFilesParams{
		Pattern:      `def\s+compute_\w+`,
		Include:      "*.py",
		ContextLines: 1,
	})
	if err != nil {
		t.Fatalf("runSearchFiles regex: %v", err)
	}
	if !strings.Contains(out, "alpha.py:2: def compute_margin") || !strings.Contains(out, "alpha.py:1- line1") || !strings.Contains(out, "alpha.py:3-     return rev - spend") {
		t.Fatalf("unexpected regex search output:\n%s", out)
	}
	if strings.Contains(out, "binary.bin") {
		t.Fatalf("binary file should be skipped:\n%s", out)
	}

	// Literal + case-insensitive matches regex metacharacters cleanly.
	litOut, err := runSearchFiles(ctx, sb, SearchFilesParams{
		Pattern:         "margin target is 25% [draft]",
		Literal:         true,
		CaseInsensitive: true,
	})
	if err != nil {
		t.Fatalf("runSearchFiles literal: %v", err)
	}
	if !strings.Contains(litOut, "notes.txt:1:") {
		t.Fatalf("expected literal match in notes.txt:\n%s", litOut)
	}

	// Single-file search target works.
	singleOut, err := runSearchFiles(ctx, sb, SearchFilesParams{
		Path:    "alpha.py",
		Pattern: "return",
	})
	if err != nil {
		t.Fatalf("runSearchFiles single file: %v", err)
	}
	if !strings.Contains(singleOut, "alpha.py:3:") {
		t.Fatalf("expected single-file match:\n%s", singleOut)
	}

	// Encoded-byte budget: CJK lines with context_lines=5 must truncate cleanly
	// instead of exceeding the 1 MiB helper stdout cap.
	var cjk strings.Builder
	cjkLine := strings.Repeat("漢", 380)
	for i := 0; i < 260; i++ {
		cjk.WriteString("MATCH ")
		cjk.WriteString(cjkLine)
		cjk.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(convDir, "cjk_big.txt"), []byte(cjk.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	cjkOut, err := runSearchFiles(ctx, sb, SearchFilesParams{
		Path:         "cjk_big.txt",
		Pattern:      "MATCH",
		Literal:      true,
		ContextLines: 5,
		MaxMatches:   200,
	})
	if err != nil {
		t.Fatalf("runSearchFiles CJK encoded-byte budget failed: %v", err)
	}
	if !strings.Contains(cjkOut, "truncated at") {
		t.Fatalf("expected CJK search to truncate cleanly within encoded-byte budget, got len=%d", len(cjkOut))
	}

	// Invalid regex surfaces a clean error.
	if _, err := runSearchFiles(ctx, sb, SearchFilesParams{Pattern: "[unclosed"}); err == nil || !strings.Contains(err.Error(), "invalid regex") {
		t.Fatalf("invalid regex err = %v", err)
	}
}

func TestViewFileTool_LineRangeAndHashRoundTrip(t *testing.T) {
	wsRoot := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", wsRoot)

	convID := "conv-line-range"
	convDir, err := EnsureWorkspaceDir(convID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	body := "first\nsecond\nthird\nfourth\nfifth\n"
	if err := os.WriteFile(filepath.Join(convDir, "sample.txt"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := fsTestSandbox(t)
	ctx := WithConversationID(context.Background(), convID)

	out, err := runViewFile(ctx, sb, ViewFileParams{Path: "sample.txt", StartLine: 2, EndLine: 4})
	if err != nil {
		t.Fatalf("runViewFile line range: %v", err)
	}
	for _, want := range []string{"L2: second", "L3: third", "L4: fourth", "total_lines=5", "Use start_line=5 to read more"} {
		if !strings.Contains(out, want) {
			t.Errorf("line-range output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "L1: first") || strings.Contains(out, "L5: fifth") {
		t.Errorf("line-range output leaked outside requested range:\n%s", out)
	}

	// Full-file sha256 returned in line mode round-trips into edit_file expected_hash.
	sha := extractSHA(t, out)
	if _, err := runEditFile(ctx, sb, EditFileParams{
		Path:         "sample.txt",
		OldText:      "third",
		NewText:      "THIRD",
		ExpectedHash: sha,
	}); err != nil {
		t.Fatalf("edit_file with line-range sha256 failed: %v", err)
	}

	// Partial-line truncation: a single line exceeding limit must NOT tell the
	// caller to skip straight to start_line=2 without warning about the rest of line 1.
	if err := os.WriteFile(filepath.Join(convDir, "longline.txt"), []byte("0123456789abcdef\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	partOut, err := runViewFile(ctx, sb, ViewFileParams{Path: "longline.txt", StartLine: 1, Limit: 8})
	if err != nil {
		t.Fatalf("runViewFile partial line: %v", err)
	}
	if !strings.Contains(partOut, "partially returned") || !strings.Contains(partOut, "re-read line 1 with a larger limit") {
		t.Fatalf("expected partial-line warning, got:\n%s", partOut)
	}

	// Incomplete zero-match search must surface the truncation warning.
	zeroTrunc := formatSearchFilesResult(".", "needle", sandbox.FileOpResult{
		ScannedFiles: 5000,
		Truncated:    true,
	})
	if !strings.Contains(zeroTrunc, "stopped early") || !strings.Contains(zeroTrunc, "additional files remain unsearched") {
		t.Fatalf("expected incomplete-search warning for 0 matches, got:\n%s", zeroTrunc)
	}

	// Unicode line separator U+2028 must NOT split line numbers differently
	// between search_files and view_file(start_line=..., end_line=...).
	if err := os.WriteFile(filepath.Join(convDir, "unicode_sep.txt"), []byte("first\u2028needle\nlast\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uSearch, err := runSearchFiles(ctx, sb, SearchFilesParams{Path: "unicode_sep.txt", Pattern: "needle"})
	if err != nil {
		t.Fatalf("runSearchFiles unicode_sep.txt: %v", err)
	}
	if !strings.Contains(uSearch, "unicode_sep.txt:1:") {
		t.Fatalf("expected needle on LF line 1, got:\n%s", uSearch)
	}
	uView, err := runViewFile(ctx, sb, ViewFileParams{Path: "unicode_sep.txt", StartLine: 1, EndLine: 1})
	if err != nil {
		t.Fatalf("runViewFile unicode_sep.txt line 1: %v", err)
	}
	if !strings.Contains(uView, "L1: first\u2028needle") || !strings.Contains(uView, "total_lines=2") {
		t.Fatalf("expected LF line 1 to contain needle (total_lines=2), got:\n%s", uView)
	}

	// Single multi-chunk line (> _READ_CHUNK) with small limit stays bounded and returns exact prefix.
	bigSingle := strings.Repeat("x", 200*1024)
	if err := os.WriteFile(filepath.Join(convDir, "big_single.txt"), []byte(bigSingle), 0o600); err != nil {
		t.Fatal(err)
	}
	bigOut, err := runViewFile(ctx, sb, ViewFileParams{Path: "big_single.txt", StartLine: 1, Limit: 8})
	if err != nil {
		t.Fatalf("runViewFile big_single.txt: %v", err)
	}
	if !strings.Contains(bigOut, "L1: xxxxxxxx") || !strings.Contains(bigOut, "partially returned") || !strings.Contains(bigOut, "total_lines=1") {
		t.Fatalf("unexpected big_single output:\n%s", bigOut)
	}

	// Validation errors.
	if _, err := runViewFile(ctx, sb, ViewFileParams{Path: "sample.txt", StartLine: 10}); err == nil || !strings.Contains(err.Error(), "beyond file length") {
		t.Fatalf("start_line past EOF err = %v", err)
	}
	if _, err := runViewFile(ctx, sb, ViewFileParams{Path: "sample.txt", StartLine: 2, Offset: 5}); err == nil || !strings.Contains(err.Error(), "cannot combine") {
		t.Fatalf("start_line + offset err = %v", err)
	}
	if _, err := runViewFile(ctx, sb, ViewFileParams{Path: "sample.txt", StartLine: 4, EndLine: 2}); err == nil || !strings.Contains(err.Error(), "must be >=") {
		t.Fatalf("end_line < start_line err = %v", err)
	}
}
