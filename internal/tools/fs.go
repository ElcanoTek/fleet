package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// The model-callable file tools (view_file / write_file / edit_file) execute
// their filesystem operations INSIDE the per-turn sandbox via the sandbox
// FileOp seam (#784), exactly like bash and run_python. Host-side path
// resolution + validation (resolveWorkspacePath / ValidatePath) still runs
// first as defense-in-depth INPUT, but it is no longer the execution
// mechanism: the read/write/edit itself happens in the container, so it
// inherits the runtime (crun/kata/krun), seccomp, dropped caps, cgroups, PID
// and disk limits, and lockdown network posture. A nil sandbox is a programmer
// error (the pool was bypassed) and fails closed — there is no host fallback.

// ── write_file ──

// WriteFileParams are the typed parameters for the write_file tool.
type WriteFileParams struct {
	Path         string `json:"path" description:"The file path to write to."`
	Content      string `json:"content" description:"The content to write to the file."`
	ExpectedHash string `json:"expected_hash,omitempty" description:"Optional guard. The SHA-256 (hex, as returned by view_file/edit_file/write_file) the file must have now, or \"absent\" to write only if no file exists yet. If the file does not match, the write fails and the file is left untouched."`
}

// NewWriteFileTool creates a fantasy.AgentTool for writing files, bound to the
// per-turn sandbox (#784). An overwrite is reported, with the replaced file's
// size and, when it was read, its hash and a bounded diff; expected_hash
// guards it (#1745).
func NewWriteFileTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	return fantasy.NewAgentTool("write_file",
		"Writes content to a file, creating it if it doesn't exist or overwriting it if it does; an overwrite reports the replaced file's size and, when it can be read (a file over 64 MB is hashed only under expected_hash), its SHA-256 and a diff (expected_hash guards it). Relative paths resolve against the per-conversation workspace (same cwd as bash/run_python).",
		func(ctx context.Context, params WriteFileParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			result, err := runWriteFile(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(result), nil
		})
}

func runWriteFile(ctx context.Context, sb *sandbox.Sandbox, params WriteFileParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("write_file requires a sandbox; pool.Take returned nil or was bypassed")
	}
	if params.Path == "" {
		return "", fmt.Errorf("path is required")
	}
	resolved, err := resolveWorkspacePath(ctx, params.Path)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	validPath, err := ValidatePath(resolved)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	root, err := fileOpRoot(ctx, resolved, validPath, true)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	res, err := sb.RunFileOp(ctx, sandbox.FileOpRequest{
		Op:             sandbox.FileOpWrite,
		Path:           validPath,
		Root:           root,
		Data:           []byte(params.Content),
		ExpectedSHA256: params.ExpectedHash,
	})
	if err != nil {
		return "", fileOpError("write", err)
	}
	return writeFileResult(validPath, len(params.Content), res), nil
}

// writeFileResult tells the model what a write did (#1745). A created file
// and an overwritten one read differently, and an overwrite names the hash
// and size of what it replaced, with a bounded diff, so a write that
// destroyed a file the model had forgotten is visible in the transcript.
// When the old entry could not be hashed (not a regular file, or
// unreadable), the executor's note says why.
func writeFileResult(path string, n int, res sandbox.FileOpResult) string {
	var out string
	switch {
	case !res.Replaced:
		out = fmt.Sprintf("Created %s (%d bytes)", path, n)
	case res.OldSHA256 == "":
		out = fmt.Sprintf("Overwrote existing file %s (%d bytes) with %d bytes", path, res.OldSize, n)
	case res.OldSHA256 == res.SHA256:
		out = fmt.Sprintf("Overwrote existing file %s with identical content (%d bytes)", path, n)
	default:
		out = fmt.Sprintf("Overwrote existing file %s (old_sha256 %s, %d bytes) with %d bytes", path, res.OldSHA256, res.OldSize, n)
		if res.DiffNote == "" {
			out += fmt.Sprintf(" (+%d/-%d lines)", res.Added, res.Removed)
		}
	}
	if res.SHA256 != "" {
		out += "\nsha256: " + res.SHA256
	}
	if res.Replaced && res.OldSHA256 != res.SHA256 {
		switch {
		case res.Diff != "":
			out += "\n\n" + res.Diff
		case res.DiffNote != "":
			out += "\n(" + res.DiffNote + ")"
		}
	}
	return out
}

// ── edit_file ──

// EditFileParams are the typed parameters for the edit_file tool.
type EditFileParams struct {
	Path         string `json:"path" description:"The file path to edit."`
	OldText      string `json:"old_text" description:"The exact text to find and replace. Must match EXACTLY ONE location unless replace_all is set — if it matches several, the edit fails and asks for more surrounding context."`
	NewText      string `json:"new_text" description:"The text to replace with."`
	ReplaceAll   bool   `json:"replace_all,omitempty" description:"If true, replace ALL occurrences. If false (default), old_text must match exactly one location or the edit is rejected."`
	ExpectedHash string `json:"expected_hash,omitempty" description:"Optional SHA-256 (hex, as returned by view_file/edit_file/write_file) of the file's current content. If set and the file changed since, the edit fails without modifying it — pass it to guard against clobbering a concurrent change."`
}

// NewEditFileTool creates a fantasy.AgentTool for editing files, bound to the
// per-turn sandbox (#784) with ambiguity/stale/no-op safety (#787).
func NewEditFileTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	return fantasy.NewAgentTool("edit_file",
		"Edits a file by finding and replacing text. old_text must match EXACTLY ONE location (else the edit is rejected — add surrounding context or set replace_all=true); pass expected_hash from a prior view_file to fail safely if the file changed. Returns a unified diff plus the old/new SHA-256. Relative paths resolve against the per-conversation workspace (same cwd as bash/run_python).",
		func(ctx context.Context, params EditFileParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			result, err := runEditFile(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(result), nil
		})
}

func runEditFile(ctx context.Context, sb *sandbox.Sandbox, params EditFileParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("edit_file requires a sandbox; pool.Take returned nil or was bypassed")
	}
	if params.Path == "" {
		return "", fmt.Errorf("path is required")
	}
	if params.OldText == "" {
		return "", fmt.Errorf("old_text is required")
	}
	if params.OldText == params.NewText {
		return "", fmt.Errorf("edit is a no-op (old_text and new_text are identical)")
	}
	if strings.EqualFold(strings.TrimSpace(params.ExpectedHash), sandbox.ExpectAbsent) {
		return "", fmt.Errorf(`expected_hash "absent" is for write_file; edit_file edits a file that exists — pass its sha256 from view_file`)
	}
	resolved, err := resolveWorkspacePath(ctx, params.Path)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	validPath, err := ValidatePathForRead(resolved)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	root, err := fileOpRoot(ctx, resolved, validPath, true)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	res, err := sb.RunFileOp(ctx, sandbox.FileOpRequest{
		Op:             sandbox.FileOpEdit,
		Path:           validPath,
		Root:           root,
		OldText:        params.OldText,
		NewText:        params.NewText,
		ReplaceAll:     params.ReplaceAll,
		ExpectedSHA256: params.ExpectedHash,
	})
	if err != nil {
		return "", fileOpError("edit", err)
	}
	out := fmt.Sprintf("Successfully replaced %s in %s", plural.Count(res.ReplacedCount, "occurrence", "occurrences"), validPath)
	if res.DiffNote == "" {
		out += fmt.Sprintf(" (+%d/-%d lines)", res.Added, res.Removed)
	}
	out += fmt.Sprintf("\nold_sha256: %s\nnew_sha256: %s", res.OldSHA256, res.SHA256)
	switch {
	case res.Diff != "":
		out += "\n\n" + res.Diff
	case res.DiffNote != "":
		out += "\n(" + res.DiffNote + ")"
	}
	return out, nil
}

// validateFileOpReadPath admits the boot-registered supporting-document mounts
// as a narrow read-only capability. Managed deployments intentionally exclude
// client-config directories from the general host AllowedBaseDirs, so routing
// `protocols/...` through ordinary ValidatePathForRead rejects the very
// read-only mounts the sandbox exposes. Resolve the configured symlink, verify
// the final target remains beneath one registered doc root, and never use this
// exception for write/edit.
func validateFileOpReadPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err == nil {
		if resolvedPath, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
			if root := supportingDocRootForPath(resolvedPath); root != "" {
				info, statErr := os.Stat(resolvedPath)
				if statErr != nil {
					return "", fmt.Errorf("cannot access file: %w", statErr)
				}
				if info.IsDir() {
					return "", fmt.Errorf("path is a directory, not a file: %s", path)
				}
				return filepath.Clean(resolvedPath), nil
			}
		} else if os.IsNotExist(evalErr) && pathTargetsSupportingDoc(abs) {
			// A missing file inside a registered supporting-doc mount (e.g.
			// skills/<name>/reference/missing.md) must report "file not found"
			// rather than falling through to ValidatePathForRead, which would
			// reject the supporting-doc symlink as a path security violation.
			return "", fmt.Errorf("error reading file: file not found")
		}
	}
	return ValidatePathForRead(path)
}

// pathTargetsSupportingDoc reports whether a non-existent absolute path lies
// beneath a registered read-only supporting-document root via its deepest
// existing ancestor symlink (without traversing above that root via "..").
func pathTargetsSupportingDoc(abs string) bool {
	cur := filepath.Clean(abs)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		resolved, err := filepath.EvalSymlinks(cur)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return false
		}
		root := supportingDocRootForPath(resolved)
		if root == "" {
			return false
		}
		// Reconstruct the target under the resolved ancestor and confirm it
		// stays within the registered supporting-doc root.
		joined := resolved
		for i := len(tail) - 1; i >= 0; i-- {
			joined = filepath.Join(joined, tail[i])
		}
		return isSubPath(root, filepath.Clean(joined))
	}
}

// ── view_file ──

// ViewFileParams are the typed parameters for the view_file tool.
type ViewFileParams struct {
	Path      string `json:"path" description:"The file path to view."`
	StartLine int    `json:"start_line,omitempty" description:"Optional 1-indexed start line for line-range reading (cannot be combined with byte offset). Returns numbered lines (e.g. L12: ...)."`
	EndLine   int    `json:"end_line,omitempty" description:"Optional 1-indexed inclusive end line for line-range reading (defaults to reading up to limit bytes from start_line)."`
	Offset    int64  `json:"offset,omitempty" description:"The byte offset to start reading from. Defaults to 0. Ignored when start_line/end_line are not set."`
	Limit     int64  `json:"limit,omitempty" description:"The maximum number of bytes to read. Defaults to 65536 (64 KiB), including room for metadata by default. Maximum 10MB."`
}

const (
	ViewFileDefaultLimit       = 64 * 1024
	viewFileMaxLimit     int64 = 10 * 1024 * 1024
)

// NewViewFileTool creates a fantasy.AgentTool for reading file contents, bound
// to the per-turn sandbox (#784).
//
// It is a parallel tool: each read is its own sandbox exec and holds no state.
// fantasy starts a later sequential tool of the same step without waiting for
// parallel ones already running, so a read issued in one step with a write to
// the same file may see the file from before or after that write. It never sees
// half of one: write_file and edit_file replace the file atomically.
func NewViewFileTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	return fantasy.NewParallelAgentTool("view_file",
		"Reads and displays the contents of a file (by byte offset/limit or by 1-indexed start_line/end_line). Use this to examine file contents before editing. Relative paths resolve against the per-conversation workspace (same cwd as bash/run_python), so `protocols/foo.yaml` works.",
		func(ctx context.Context, params ViewFileParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			result, err := runViewFile(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(result), nil
		})
}

func runViewFile(ctx context.Context, sb *sandbox.Sandbox, params ViewFileParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("view_file requires a sandbox; pool.Take returned nil or was bypassed")
	}
	if params.Path == "" {
		return "", fmt.Errorf("path is required")
	}
	lineMode := params.StartLine > 0 || params.EndLine > 0
	if params.StartLine < 0 || params.EndLine < 0 {
		return "", fmt.Errorf("start_line and end_line must be positive 1-indexed line numbers")
	}
	if lineMode && params.Offset > 0 {
		return "", fmt.Errorf("cannot combine start_line/end_line with byte offset; use one or the other")
	}
	if params.StartLine > 0 && params.EndLine > 0 && params.EndLine < params.StartLine {
		return "", fmt.Errorf("end_line (%d) must be >= start_line (%d)", params.EndLine, params.StartLine)
	}
	resolved, err := resolveWorkspacePath(ctx, params.Path)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	validPath, err := validateFileOpReadPath(resolved)
	if err != nil {
		if strings.HasPrefix(err.Error(), "error reading file:") {
			return "", err
		}
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	root, err := fileOpRoot(ctx, resolved, validPath, false)
	if err != nil {
		return "", fmt.Errorf("path validation failed: %w", err)
	}
	limit := params.Limit
	if limit <= 0 {
		// Leave room for both the next offset and the edit hash so a
		// default page survives the outer output boundary intact.
		limit = ViewFileDefaultLimit - 512
	}
	if limit > viewFileMaxLimit {
		limit = viewFileMaxLimit
	}
	res, err := sb.RunFileOp(ctx, sandbox.FileOpRequest{
		Op:        sandbox.FileOpRead,
		Path:      validPath,
		Root:      root,
		Offset:    params.Offset,
		Limit:     limit,
		StartLine: params.StartLine,
		EndLine:   params.EndLine,
	})
	if err != nil {
		return "", fileOpError("view", err)
	}
	if lineMode {
		return formatLineRangeView(params, res, limit)
	}
	totalSize := res.Size
	if params.Offset >= totalSize {
		// offset == size is a clean EOF read (offset += limit paging that
		// lands exactly on the file size), not an error — only an offset
		// strictly past the end signals a caller arithmetic bug.
		if totalSize == 0 || params.Offset == totalSize {
			return "", nil
		}
		return "", fmt.Errorf("offset %d is beyond file size %d", params.Offset, totalSize)
	}
	data := res.Data
	truncated := params.Offset+int64(len(data)) < totalSize
	if truncated {
		// The seam reads a raw BYTE window, so a limit that lands inside a
		// multi-byte rune hands back a split rune: invalid UTF-8 that corrupts
		// the model context and that Postgres rejects when the turn is
		// persisted. Give the trailing partial rune back to the next page
		// instead, and tell the model the exact offset to continue from so
		// its next read starts ON the boundary rather than at offset+limit,
		// which would now begin with the rune's continuation bytes.
		data = trimTrailingPartialRune(data)
	}
	content := string(data)
	if truncated {
		content += fmt.Sprintf("\n... (reading limit of %d bytes reached. Total size: %d bytes. Use offset=%d to read more)", limit, totalSize, params.Offset+int64(len(data)))
	}
	// Content-version trailer (#787): the full-file SHA-256 the model can pass
	// back as edit_file's expected_hash to guard against a stale edit.
	if res.SHA256 != "" {
		content += fmt.Sprintf("\n\n(file metadata: sha256=%s size=%d bytes — pass sha256 as expected_hash to edit_file or write_file to guard against concurrent changes)", res.SHA256, totalSize)
	}
	return content, nil
}

func formatLineRangeView(params ViewFileParams, res sandbox.FileOpResult, limit int64) (string, error) {
	reqStart := params.StartLine
	if reqStart <= 0 {
		reqStart = 1
	}
	if res.TotalLines == 0 {
		if res.SHA256 != "" {
			return fmt.Sprintf("(empty file)\n\n(file metadata: sha256=%s size=%d bytes total_lines=0 — pass sha256 as expected_hash to edit_file or write_file to guard against concurrent changes)", res.SHA256, res.Size), nil
		}
		return "", nil
	}
	if reqStart > res.TotalLines {
		return "", fmt.Errorf("start_line %d is beyond file length (%d lines)", reqStart, res.TotalLines)
	}
	data := res.Data
	if res.Truncated {
		data = trimTrailingPartialRune(data)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	var b strings.Builder
	startNum := res.ReturnedStartLine
	if startNum <= 0 {
		startNum = reqStart
	}
	for i, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		fmt.Fprintf(&b, "L%d: %s\n", startNum+i, line)
	}
	if res.PartialLine {
		fmt.Fprintf(&b, "... (line %d of %d exceeded the %d-byte reading limit and was partially returned; re-read line %d with a larger limit, use byte offset/limit to read the rest of this line, or use start_line=%d to skip to the next line)", res.ReturnedEndLine, res.TotalLines, limit, res.ReturnedEndLine, res.ReturnedEndLine+1)
	} else if res.Truncated {
		nextLine := res.ReturnedEndLine + 1
		fmt.Fprintf(&b, "... (reading limit of %d bytes reached at line %d of %d. Use start_line=%d to read more)", limit, res.ReturnedEndLine, res.TotalLines, nextLine)
	} else if res.ReturnedEndLine > 0 && res.ReturnedEndLine < res.TotalLines {
		fmt.Fprintf(&b, "... (showing lines %d-%d of %d. Use start_line=%d to read more)", startNum, res.ReturnedEndLine, res.TotalLines, res.ReturnedEndLine+1)
	}
	if res.SHA256 != "" {
		fmt.Fprintf(&b, "\n\n(file metadata: sha256=%s size=%d bytes total_lines=%d — pass sha256 as expected_hash to edit_file or write_file to guard against concurrent changes)", res.SHA256, res.Size, res.TotalLines)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// trimTrailingPartialRune drops an incomplete multi-byte rune from the end of a
// byte window cut on an arbitrary byte boundary. It looks back at most
// utf8.UTFMax-1 bytes for the last rune start and cuts there only when the run
// from it is NOT a full rune, so a window that happens to end on a boundary —
// or holds binary that was never UTF-8 — is returned unchanged. A window that
// would become empty is also returned unchanged: the caller asked for a 1-3
// byte page of a multi-byte file, and returning nothing with an unmoved offset
// would loop forever, whereas the split bytes at least make progress.
func trimTrailingPartialRune(data []byte) []byte {
	for i := len(data) - 1; i >= 0 && i >= len(data)-utf8.UTFMax; i-- {
		if !utf8.RuneStart(data[i]) {
			continue
		}
		if i > 0 && !utf8.FullRune(data[i:]) {
			return data[:i]
		}
		break
	}
	return data
}

// fileOpRoot turns host policy into the narrow capability the in-container
// executor receives. Interactive turns are confined to their own conversation
// directory even though Podman bind-mounts the shared workspace root. A
// host-resolved supporting-doc symlink may cross that directory only into one
// of the explicitly registered read-only document mounts. Scheduled worktree
// runs are confined to their forced worktree; unscoped scheduled/CLI calls use
// the most-specific configured allowlist root containing the validated path.
func fileOpRoot(ctx context.Context, resolved, valid string, writable bool) (string, error) {
	validAbs, err := filepath.Abs(valid)
	if err != nil {
		return "", err
	}
	resolvedAbs, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if docsRoot := supportingDocRootForPath(validAbs); writable && docsRoot != "" {
		return "", &PathSecurityError{Path: valid, Reason: "supporting-document mounts are read-only", BaseDir: docsRoot}
	}

	if forced := ForcedWorkingDirFromContext(ctx); forced != "" {
		root, absErr := filepath.Abs(forced)
		if absErr != nil {
			return "", absErr
		}
		if isSubPath(root, validAbs) {
			return root, nil
		}
		// Scheduled and one-shot runs read bundle docs through the same seeded
		// `protocols/...` symlinks as chat (#1290): host validation resolves
		// the symlink into a registered read-only doc mount. Mirror the
		// conversation branch's exception below, with the same narrow shape —
		// the model's UNRESOLVED path must originate beneath the forced root,
		// and the resolved target must land inside a registered mount. It is
		// read-only by construction: the doc-mount check at the top of this
		// function already refused every writable op, and the sandbox anchors
		// those roots as read-only mounts independently.
		if isSubPath(root, resolvedAbs) {
			if docsRoot := supportingDocRootForPath(validAbs); docsRoot != "" {
				return docsRoot, nil
			}
		}
		return "", &PathSecurityError{Path: valid, Reason: "path escapes the scheduled-run worktree", BaseDir: root}
	}

	if convID := ConversationIDFromContext(ctx); convID != "" {
		root, absErr := filepath.Abs(WorkspaceDirForConversation(convID))
		if absErr != nil {
			return "", absErr
		}
		if isSubPath(root, validAbs) {
			return root, nil
		}
		// Host validation resolves a legitimate `protocols/...` (etc.)
		// symlink to the read-only supporting-doc mount. Only honor that
		// exception when the model's unresolved path originated beneath its
		// own workspace and the resolved target is in a registered mount.
		if isSubPath(root, resolvedAbs) {
			if docsRoot := supportingDocRootForPath(validAbs); docsRoot != "" {
				return docsRoot, nil
			}
		}
		return "", &PathSecurityError{Path: valid, Reason: "path escapes the per-conversation workspace", BaseDir: root}
	}

	allowed, err := AllowedBaseDirs()
	if err != nil {
		return "", err
	}
	best := ""
	for _, dir := range allowed {
		abs, absErr := filepath.Abs(dir)
		if absErr == nil && isSubPath(abs, validAbs) && len(abs) > len(best) {
			best = filepath.Clean(abs)
		}
	}
	if best == "" {
		return "", &PathSecurityError{Path: valid, Reason: "path is outside allowed directories"}
	}
	return best, nil
}

func supportingDocRootForPath(path string) string {
	supportingDocDirsMu.RLock()
	defer supportingDocDirsMu.RUnlock()
	best := ""
	for _, root := range supportingDocDirs {
		if isSubPath(root, path) && len(root) > len(best) {
			best = filepath.Clean(root)
		}
	}
	return best
}

// fileOpError maps the sandbox FileOp sentinels back to the exact model-facing
// strings the host-side implementation used before #784, so the tool contract
// is unchanged.
func fileOpError(op string, err error) error {
	switch {
	case errors.Is(err, sandbox.ErrFileOpNotFound):
		if op == "view" || op == "edit" {
			return fmt.Errorf("error reading file: file not found")
		}
		return fmt.Errorf("file not found")
	case errors.Is(err, sandbox.ErrFileOpIsDirectory):
		return fmt.Errorf("%s failed: path is a directory", op)
	case errors.Is(err, sandbox.ErrFileOpOldTextAbsent):
		// The seam may append a CRLF hint; preserve the full message.
		return fmt.Errorf("%s", err.Error())
	case errors.Is(err, sandbox.ErrFileOpAmbiguous), errors.Is(err, sandbox.ErrFileOpStale), errors.Is(err, sandbox.ErrFileOpNoOp):
		// Ambiguous/stale/no-op edits (#787): the seam's message already
		// explains the recovery (add context / set replace_all / re-read).
		return fmt.Errorf("%s", err.Error())
	case errors.Is(err, sandbox.ErrFileOpUnsafePath):
		return fmt.Errorf("%s_file refused an unsafe path change", op)
	case errors.Is(err, sandbox.ErrPoisoned):
		return fmt.Errorf("the sandbox was reset after a cancelled command; retry this %s", op)
	default:
		return fmt.Errorf("%s_file failed: %w", op, err)
	}
}
