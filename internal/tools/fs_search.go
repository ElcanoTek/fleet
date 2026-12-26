package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// FindFilesToolName and SearchFilesToolName are the canonical names of the
// parallel read-only workspace exploration tools (modeled after Crush's
// ls/glob/grep and Codex/Claude Code's Glob/Grep).
const (
	FindFilesToolName   = "find_files"
	SearchFilesToolName = "search_files"
)

// FindFilesParams are the typed parameters for find_files.
type FindFilesParams struct {
	Path          string `json:"path,omitempty" description:"Directory to list or search relative to the workspace (default '.'). Read-only doc trees like 'protocols', 'skills', 'personas', and 'shared' work too."`
	Pattern       string `json:"pattern,omitempty" description:"Optional glob pattern to match files recursively (e.g. '*.csv', '**/*.yaml', '*report*'). Omit to list immediate entries in path."`
	MaxResults    int    `json:"max_results,omitempty" description:"Maximum entries to return (default 100, max 500)."`
	IncludeHidden bool   `json:"include_hidden,omitempty" description:"Set true to include dotfiles and hidden directories (default false)."`
}

// NewFindFilesTool returns a parallel-safe, read-only tool that lists a
// directory or finds files by glob inside the per-turn sandbox.
func NewFindFilesTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	const desc = "Lists files and directories in the workspace or finds files matching a glob pattern (e.g. '*.csv', '**/*.yaml'). Runs in parallel inside the sandbox without spawning bash; skips .git, node_modules, __pycache__, and .venv by default. Pass path='protocols', 'skills', 'personas', or 'shared' to browse those read-only directories."
	return fantasy.NewParallelAgentTool(FindFilesToolName, desc,
		func(ctx context.Context, params FindFilesParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			out, err := runFindFiles(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(out), nil
		})
}

// SearchFilesParams are the typed parameters for search_files.
type SearchFilesParams struct {
	Pattern         string `json:"pattern" description:"Regular expression (or literal string when literal=true) to search for."`
	Path            string `json:"path,omitempty" description:"File or directory to search relative to the workspace (default '.'). Read-only doc trees like 'protocols', 'skills', and 'shared' work too."`
	Include         string `json:"include,omitempty" description:"Optional filename glob filter (e.g. '*.py', '*.md', '*.yaml', '*.csv')."`
	Literal         bool   `json:"literal,omitempty" description:"If true, match pattern as a literal substring instead of a regular expression."`
	CaseInsensitive bool   `json:"case_insensitive,omitempty" description:"If true, perform a case-insensitive search."`
	ContextLines    int    `json:"context_lines,omitempty" description:"Optional lines of context before and after each match (0-5, default 0)."`
	MaxMatches      int    `json:"max_matches,omitempty" description:"Maximum matching lines to return (default 50, max 200)."`
}

// NewSearchFilesTool returns a parallel-safe, read-only content search tool
// backed by the per-turn sandbox FileOp seam.
func NewSearchFilesTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	const desc = "Searches file contents in the workspace (or a single file, or read-only directories like 'protocols', 'skills', 'shared') by regex or literal string, returning path:line matches. Runs in parallel inside the sandbox without spawning bash; skips binary files, files over 2 MiB, and .git/node_modules/__pycache__/.venv. Pair with view_file(start_line=..., end_line=...) to inspect surrounding lines."
	return fantasy.NewParallelAgentTool(SearchFilesToolName, desc,
		func(ctx context.Context, params SearchFilesParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			out, err := runSearchFiles(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(out), nil
		})
}

func runFindFiles(ctx context.Context, sb *sandbox.Sandbox, params FindFilesParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("%s requires a sandbox; pool.Take returned nil or was bypassed", FindFilesToolName)
	}
	target := strings.TrimSpace(params.Path)
	if target == "" {
		target = "."
	}
	resolved, err := resolveWorkspacePath(ctx, target)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	validPath, err := validateFileOpDirPath(resolved, true)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	root, err := fileOpRoot(ctx, resolved, validPath, false)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	var docNames []string
	if filepath.Clean(validPath) == filepath.Clean(root) && supportingDocRootForPath(validPath) == "" {
		docNames = registeredSupportingDocNames()
	}
	res, err := sb.RunFileOp(ctx, sandbox.FileOpRequest{
		Op:                 sandbox.FileOpList,
		Path:               validPath,
		Root:               root,
		Pattern:            strings.TrimSpace(params.Pattern),
		MaxResults:         params.MaxResults,
		IncludeHidden:      params.IncludeHidden,
		SupportingDirNames: docNames,
	})
	if err != nil {
		return "", fileOpError("list", err)
	}
	return formatFindFilesResult(target, params.Pattern, res), nil
}

func runSearchFiles(ctx context.Context, sb *sandbox.Sandbox, params SearchFilesParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("%s requires a sandbox; pool.Take returned nil or was bypassed", SearchFilesToolName)
	}
	if params.Pattern == "" {
		return "", fmt.Errorf("pattern is required")
	}
	target := strings.TrimSpace(params.Path)
	if target == "" {
		target = "."
	}
	resolved, err := resolveWorkspacePath(ctx, target)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	validPath, err := validateFileOpDirPath(resolved, false)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	root, err := fileOpRoot(ctx, resolved, validPath, false)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	res, err := sb.RunFileOp(ctx, sandbox.FileOpRequest{
		Op:              sandbox.FileOpSearch,
		Path:            validPath,
		Root:            root,
		Pattern:         params.Pattern,
		Include:         strings.TrimSpace(params.Include),
		Literal:         params.Literal,
		CaseInsensitive: params.CaseInsensitive,
		ContextLines:    params.ContextLines,
		MaxResults:      params.MaxMatches,
	})
	if err != nil {
		return "", fileOpError("search", err)
	}
	return formatSearchFilesResult(target, params.Pattern, res), nil
}

// validateFileOpDirPath validates a read-only target for find_files (requireDir
// = true) or search_files (requireDir = false, accepting a file or directory).
// Like validateFileOpReadPath, it admits registered supporting-document mounts
// as a narrow read-only capability and reports missing paths beneath them as
// not found rather than a path security violation.
func validateFileOpDirPath(path string, requireDir bool) (string, error) {
	abs, err := filepath.Abs(path)
	if err == nil {
		if resolvedPath, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
			if root := supportingDocRootForPath(resolvedPath); root != "" {
				info, statErr := os.Stat(resolvedPath)
				if statErr != nil {
					return "", fmt.Errorf("cannot access path: %w", statErr)
				}
				if requireDir && !info.IsDir() {
					return "", fmt.Errorf("path is not a directory: %s", path)
				}
				return filepath.Clean(resolvedPath), nil
			}
		} else if os.IsNotExist(evalErr) && pathTargetsSupportingDoc(abs) {
			return "", fmt.Errorf("path not found: %s", path)
		}
	}
	validPath, err := ValidatePath(path)
	if err != nil {
		return "", err
	}
	info, statErr := os.Stat(validPath)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return "", fmt.Errorf("path not found: %s", path)
		}
		return "", fmt.Errorf("cannot access path: %w", statErr)
	}
	if requireDir && !info.IsDir() {
		return "", fmt.Errorf("path is not a directory: %s", path)
	}
	return validPath, nil
}

func registeredSupportingDocNames() []string {
	supportingDocDirsMu.RLock()
	defer supportingDocDirsMu.RUnlock()
	if len(supportingDocDirs) == 0 {
		return nil
	}
	names := make([]string, 0, len(supportingDocDirs))
	for name := range supportingDocDirs {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func formatFindFilesResult(target, pattern string, res sandbox.FileOpResult) string {
	if len(res.ListEntries) == 0 {
		if res.Truncated {
			return fmt.Sprintf("No files matching %q found in %s before traversal stopped early (depth or result limit reached; narrow with a more specific path).", pattern, target)
		}
		if strings.TrimSpace(pattern) != "" {
			return fmt.Sprintf("No files matching %q found in %s.", pattern, target)
		}
		return fmt.Sprintf("Directory %s is empty.", target)
	}
	var b strings.Builder
	for _, e := range res.ListEntries {
		if e.Type == "dir" {
			fmt.Fprintf(&b, "%s/\n", e.Path)
		} else {
			fmt.Fprintf(&b, "%s (%s)\n", e.Path, formatCompactBytes(e.Size))
		}
	}
	if res.Truncated {
		fmt.Fprintf(&b, "\n(showing first %d results; narrow with a more specific path or pattern)", len(res.ListEntries))
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatSearchFilesResult(target, pattern string, res sandbox.FileOpResult) string {
	if len(res.SearchMatches) == 0 {
		var details []string
		if res.Truncated {
			details = append(details, fmt.Sprintf("search stopped early after scanning %d files — additional files remain unsearched; narrow with path or include glob", res.ScannedFiles))
		} else {
			details = append(details, fmt.Sprintf("scanned %d files", res.ScannedFiles))
		}
		if res.SkippedLarge > 0 {
			details = append(details, fmt.Sprintf("skipped %d files >2 MiB", res.SkippedLarge))
		}
		return fmt.Sprintf("No matches for %q in %s (%s).", pattern, target, strings.Join(details, "; "))
	}
	var b strings.Builder
	for i, m := range res.SearchMatches {
		if i > 0 && (len(m.Before) > 0 || len(res.SearchMatches[i-1].After) > 0) {
			b.WriteString("--\n")
		}
		for j, line := range m.Before {
			lineNum := m.Line - len(m.Before) + j
			fmt.Fprintf(&b, "%s:%d- %s\n", m.Path, lineNum, line)
		}
		fmt.Fprintf(&b, "%s:%d: %s\n", m.Path, m.Line, m.Text)
		for j, line := range m.After {
			fmt.Fprintf(&b, "%s:%d- %s\n", m.Path, m.Line+j+1, line)
		}
	}
	var notes []string
	if res.Truncated {
		notes = append(notes, fmt.Sprintf("truncated at %d matches; narrow with path or include glob", len(res.SearchMatches)))
	}
	if res.SkippedLarge > 0 {
		notes = append(notes, fmt.Sprintf("skipped %d files >2 MiB", res.SkippedLarge))
	}
	if len(notes) > 0 {
		fmt.Fprintf(&b, "\n(%s)", strings.Join(notes, "; "))
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatCompactBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
