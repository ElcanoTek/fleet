package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/telemetry"
)

// fileops.go is the sandboxed file-operation seam (#784). The model-callable
// view_file / write_file / edit_file tools used to run os.ReadFile / os.WriteFile
// directly in the Fleet host process, contradicting the ADR-0002 invariant that
// every agent tool call's model-authored local execution runs inside the
// rootless-Podman sandbox. This seam routes those operations through the SAME
// per-turn backend as bash/run_python,
// so runtime selection (crun/kata/krun), seccomp, dropped caps, cgroups, PID and
// disk limits, and the lockdown network posture all apply by construction.
//
// The tool layer still does host-side path validation (resolveWorkspacePath /
// ValidatePath) as defense-in-depth INPUT, then hands an absolute path plus a
// narrow policy root to this seam. The executor enforces that root again with
// dirfd-relative no-follow traversal; execution — the actual read/write/edit —
// happens in the sandbox, not on the host.

// FileOpKind selects the operation RunFileOp performs.
type FileOpKind string

const (
	FileOpRead   FileOpKind = "read"
	FileOpWrite  FileOpKind = "write"
	FileOpEdit   FileOpKind = "edit"
	FileOpList   FileOpKind = "list"
	FileOpSearch FileOpKind = "search"
	// FileOpStream lands a large write chunk by chunk: Data is appended at
	// Offset (0 creates the file) to a hidden partial file whose name must
	// match StreamPartialName, which the last chunk renames to Final without
	// replacing anything. Abort removes the partial file instead. The
	// executor refuses any other name, so this op can never extend or delete
	// a file the agent made.
	FileOpStream   FileOpKind = "stream"
	fileOpBindRoot FileOpKind = "bind_root"
)

// IsReadOnly reports whether k only reads filesystem metadata/contents and may
// therefore run against read-only supporting-document mounts.
func (k FileOpKind) IsReadOnly() bool {
	return k == FileOpRead || k == FileOpList || k == FileOpSearch
}

// FileOpRequest is one file operation dispatched into the sandbox. Path and
// Root must be absolute and already validated by the tool layer; the sandbox
// opens them inside the container, where mounts use the same absolute paths.
type FileOpRequest struct {
	Op   FileOpKind
	Path string
	// Root is the narrow policy scope Path must remain beneath for the entire
	// operation. The executor opens it relative to one of the container's
	// trusted bind-mount roots and walks every descendant with dirfd-relative,
	// no-follow operations. Host-side validation alone cannot provide this
	// guarantee because an agent process in a persistent sandbox can race a
	// checked pathname by replacing an ancestor with a symlink.
	Root string

	// Read. Limit is the window length (0 = to EOF), not a size cap; the
	// helper still streams the whole file through SHA-256. MaxSize > 0 refuses
	// a file whose size exceeds it before reading a byte, so a cap the caller
	// will enforce anyway does not first cost a full hash of a huge file (and,
	// for a big enough one, a file-op timeout that retires the sandbox).
	// StartLine / EndLine (1-indexed, inclusive) select a line range instead
	// of a byte offset when either is > 0.
	Offset    int64
	Limit     int64
	MaxSize   int64
	StartLine int
	EndLine   int

	// List and search.
	Pattern            string
	Include            string
	Literal            bool
	CaseInsensitive    bool
	IncludeHidden      bool
	ContextLines       int
	MaxResults         int
	SupportingDirNames []string

	// Write and stream.
	Data []byte

	// Stream: the plain file name (same directory) the completed partial file
	// is renamed to, and whether to delete the partial file instead. With
	// Final, ExpectedSHA256 is the whole body's hash: the commit is refused if
	// the staged file's content differs (a full re-hash of the file).
	Final string
	Abort bool
	// CommitOnly renames the complete partial file (Offset bytes) to Final
	// without writing: the caller picks the name after the last chunk.
	CommitOnly bool
	// ExpectedCTimeNS chains the steps of a stream: the CTimeNS the previous
	// step returned. The step is refused (ErrFileOpStale) when the partial
	// file's ctime moved since, i.e. something else changed it.
	ExpectedCTimeNS int64

	// Timeout raises this one op's time limit above the default (capped at
	// maxFileOpTimeout), for an op whose cost scales with a file's size, such
	// as hashing a large file.
	Timeout time.Duration

	// Edit.
	OldText    string
	NewText    string
	ReplaceAll bool
	// ExpectedSHA256 is an optional stale-content guard for an edit (#787) or
	// a write (#1745): when set, the op fails (ErrFileOpStale) and leaves the
	// file untouched unless the file's current content hashes to it. Accepts
	// an optional "sha256:" prefix; case-insensitive hex. A write also takes
	// ExpectAbsent: create the file only if nothing exists at Path yet.
	ExpectedSHA256 string

	// testPause/testReadyName provide a deterministic rendezvous for the
	// cancellation and symlink-swap integration tests. They are deliberately
	// unexported and never populated by the tool layer or serialized unless a
	// same-package test sets them.
	testPause     time.Duration
	testReadyName string
	expectedDev   uint64
	expectedIno   uint64
	rootBound     bool
}

// streamPartialRE is the only file name FileOpStream touches (fileops.py
// enforces the same pattern).
var streamPartialRE = regexp.MustCompile(`^\.fleet-download-[0-9a-f]{24}\.partial$`)

// StreamPartialName returns a fresh hidden partial-file name for FileOpStream.
func StreamPartialName() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return ".fleet-download-" + hex.EncodeToString(b[:]) + ".partial", nil
}

// ExpectAbsent is the ExpectedSHA256 value that makes a write create-only
// (#1745): it fails with ErrFileOpStale if anything exists at the path.
const ExpectAbsent = "absent"

// FileOpResult is the outcome of a FileOpRequest.
type FileOpResult struct {
	Data          []byte // read: the bytes read
	Size          int64  // read: total file size; write: bytes written
	ReplacedCount int    // edit: number of occurrences replaced
	// SHA256 is the resulting file's content hash: the full-file hash on read,
	// the written content's hash on write/edit (#787 — the version handle for
	// a later edit's ExpectedSHA256).
	SHA256 string
	// OldSHA256 / Added / Removed / Diff describe an edit (#787), and the file
	// a write replaced (#1745): the old hash, the +/- line counts, and a
	// bounded unified diff. A write leaves OldSHA256 empty when what it
	// replaced was not a regular file.
	OldSHA256 string
	Added     int
	Removed   int
	Diff      string
	// Replaced and OldSize report that a write replaced an existing entry,
	// and that entry's size (#1745). DiffNote says why such a write has no
	// diff (binary content, a file or change over the diff caps), or no old
	// hash either (an old entry that was not a regular file, or could not be
	// read), and why an edit has no diff (a change over the line cap); Added
	// and Removed are then zero.
	Replaced bool
	OldSize  int64
	DiffNote string
	// CTimeNS is the partial file's ctime after a stream step, the
	// ExpectedCTimeNS of the next.
	CTimeNS int64
	// Line-range read metadata (populated when StartLine or EndLine > 0).
	TotalLines        int
	ReturnedStartLine int
	ReturnedEndLine   int
	Truncated         bool
	PartialLine       bool
	// List and search results.
	ListEntries   []FileOpListEntry
	SearchMatches []FileOpSearchMatch
	ScannedFiles  int
	SkippedLarge  int
	rootIdentity  FileOpRootIdentity
}

// FileOpListEntry is one workspace/doc entry returned by FileOpList.
type FileOpListEntry struct {
	Path        string `json:"path"`
	Type        string `json:"type"` // "file" or "dir"
	Size        int64  `json:"size,omitempty"`
	ModTimeUnix int64  `json:"mtime_unix,omitempty"`
}

// FileOpSearchMatch is one matching line returned by FileOpSearch.
type FileOpSearchMatch struct {
	Path   string   `json:"path"`
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

// FileOpRootIdentity is captured inside the selected container runtime before
// the model receives any tools. Later one-shot helpers must observe the same
// directory identity. O_NOFOLLOW alone rejects symlink swaps but cannot detect
// a same-UID process exchanging an entire sibling directory into the trusted
// conversation pathname.
type FileOpRootIdentity struct {
	Dev uint64
	Ino uint64
}

// Typed sentinels so the tool layer can reproduce exact model-facing messages
// regardless of which backend executed the op.
var (
	ErrFileOpNotFound      = errors.New("file not found")
	ErrFileOpIsDirectory   = errors.New("path is a directory")
	ErrFileOpOldTextAbsent = errors.New("old_text not found in file")
	// ErrFileOpAmbiguous: edit_text matched more than one location and
	// replace_all was not set (#787). *FileOpAmbiguousError carries the count.
	ErrFileOpAmbiguous = errors.New("old_text matches multiple locations")
	// ErrFileOpStale: the file is not the one ExpectedSHA256 names (#787, #1745):
	// it changed since, is gone, or (ExpectAbsent) already exists.
	// *FileOpStaleError carries the executor's explanation.
	ErrFileOpStale = errors.New("file content has changed since it was last read")
	// ErrFileOpNoOp: old_text and new_text produce identical content (#787).
	ErrFileOpNoOp       = errors.New("edit is a no-op")
	ErrFileOpUnsafePath = errors.New("file operation path changed or contains a symlink")
	// ErrFileOpTooLarge: a read's file holds more than its MaxSize (checked
	// against the bytes actually read, not only the size fstat reported).
	ErrFileOpTooLarge = errors.New("file exceeds the read size cap")
	// ErrFileOpOutputTooLarge: the helper wrote more than a response to this
	// request can legitimately be. Fleet stopped buffering it.
	ErrFileOpOutputTooLarge = errors.New("fileop helper response exceeded its bound")
)

// fileOpResponseOverhead is the room left for a read response's JSON envelope
// (size, hash, error text) around its base64 payload.
const fileOpResponseOverhead = 64 << 10

// fileOpListSearchMaxOutput caps helper stdout for FileOpList and FileOpSearch.
const fileOpListSearchMaxOutput = 1 << 20

// fileOpOutputBound is the most helper output Fleet buffers for req, or 0 for
// no bound. A read with MaxSize or Limit can return at most that many raw
// bytes, so its response is at most their base64 plus the envelope. Anything
// longer means the helper is not the script Fleet sent (the sandbox is
// model-writable), and buffering it would let the sandbox exhaust Fleet's
// memory.
func fileOpOutputBound(req FileOpRequest) int64 {
	if req.Op == FileOpList || req.Op == FileOpSearch {
		return fileOpListSearchMaxOutput
	}
	if req.Op != FileOpRead {
		return 0
	}
	n := req.MaxSize
	if req.Limit > 0 && (n <= 0 || req.Limit < n) {
		n = req.Limit
	}
	if n <= 0 {
		return 0
	}
	// int64 arithmetic: a caller's Limit can be any int64, and EncodedLen
	// takes an int. Past ~6 EiB the bound saturates instead of wrapping.
	if n > (math.MaxInt64-fileOpResponseOverhead)/4*3 {
		return math.MaxInt64
	}
	return (n+2)/3*4 + fileOpResponseOverhead
}

// fileOpSink collects a helper's stdout up to a bound. Past the bound it
// discards (and still reports a full write, so the pipe copier never stalls
// the helper) and remembers that it overflowed. Mutex-guarded for the same
// abandoned-copier reason as cappedBuffer.
//
// A plain slice rather than a bytes.Buffer: Buffer's doubling can allocate
// nearly twice the bound, and the MCP workspace-file budget (ADR-0088) counts
// on the buffer never exceeding it. Growth here is capped at the bound.
type fileOpSink struct {
	mu       sync.Mutex
	data     []byte
	limit    int64
	prealloc bool
	over     bool
	done     bool
}

// fileOpSinkPreallocMax caps the up-front allocation of a MaxSize read's
// buffer (the MCP workspace-file budget reserved for it already); a larger
// bound grows on demand instead.
const fileOpSinkPreallocMax = 128 << 20

func newFileOpSink(req FileOpRequest) *fileOpSink {
	// Preallocate only for MaxSize reads, whose caller sized MaxSize to the
	// file; a Limit-only read (view_file) of a small file should not reserve
	// its whole window.
	return &fileOpSink{limit: fileOpOutputBound(req), prealloc: req.Op == FileOpRead && req.MaxSize > 0}
}

func (s *fileOpSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.over {
		return len(p), nil
	}
	need := int64(len(s.data)) + int64(len(p))
	if s.limit > 0 && need > s.limit {
		s.over = true
		s.data = nil
		return len(p), nil
	}
	if s.prealloc && s.data == nil && s.limit > 0 && s.limit <= fileOpSinkPreallocMax {
		// The bound is exact for a read with MaxSize (the caller knows the
		// size), so allocate it once: no growth, and no moment where an old
		// and a new buffer are both live.
		s.data = make([]byte, 0, s.limit)
	}
	if s.limit > 0 && need > int64(cap(s.data)) {
		grown := make([]byte, len(s.data), min(max(2*int64(cap(s.data)), need), s.limit))
		copy(grown, s.data)
		s.data = grown
	}
	s.data = append(s.data, p...)
	return len(p), nil
}

// discard drops the collected bytes and any later writes. Every backend
// defers it: an exec copier may outlive the call (a cancelled Kubernetes
// stream), and it must not keep a read's buffer alive after the read's
// budget is released. Decoding copies out of the buffer, so the result never
// aliases it.
func (s *fileOpSink) discard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
	s.data = nil
}

// output returns the collected bytes, or ErrFileOpOutputTooLarge. Later
// writes are dropped, so the returned slice is never mutated.
func (s *fileOpSink) output(op FileOpKind) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
	if s.over {
		return nil, fmt.Errorf("fileop %s: %w (more than %d bytes)", op, ErrFileOpOutputTooLarge, s.limit)
	}
	return s.data, nil
}

// FileOpStaleError carries the executor's explanation of a stale-content
// refusal (#787, #1745): what was expected, what is there, and how to recover.
type FileOpStaleError struct {
	Msg string
}

func (e *FileOpStaleError) Error() string {
	if e.Msg == "" {
		return ErrFileOpStale.Error()
	}
	return e.Msg
}
func (e *FileOpStaleError) Is(target error) bool {
	return target == ErrFileOpStale
}

// FileOpTooLargeError is a read refused by MaxSize. Size is the file size the
// helper's fstat reported when the refusal came from that check, and 0 when
// the file ran over the cap while it was being read. It comes from the
// sandbox, so a caller may use it only to size a later, still-bounded read.
type FileOpTooLargeError struct {
	Size int64
	Msg  string
}

func (e *FileOpTooLargeError) Error() string {
	return fmt.Sprintf("%s (%s)", ErrFileOpTooLarge.Error(), e.Msg)
}
func (e *FileOpTooLargeError) Is(target error) bool {
	return target == ErrFileOpTooLarge
}

// FileOpAmbiguousError carries the match count + the executor's guidance for an
// ambiguous edit so the tool layer can surface both.
type FileOpAmbiguousError struct {
	Count int
	Msg   string
}

func (e *FileOpAmbiguousError) Error() string { return e.Msg }
func (e *FileOpAmbiguousError) Is(target error) bool {
	return target == ErrFileOpAmbiguous
}

//go:embed fileops.py
var fileOpsScript []byte

// RunFileOp dispatches one file operation through the active backend (#784).
// Returns ErrClosed if the sandbox was torn down, ErrPoisoned if a cancelled
// command left it in an unproven state, and one of the typed FileOp sentinels
// for semantic failures (missing file, directory, old_text absent).
func (s *Sandbox) RunFileOp(ctx context.Context, req FileOpRequest) (res FileOpResult, err error) {
	ctx, span := s.startExecSpan(ctx, "fileop."+string(req.Op), 0, len(req.Data))
	defer func() {
		if r := recover(); r != nil {
			telemetry.EndPanicked(span)
			panic(r)
		}
		endFileOpSpan(span, res, err)
	}()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return FileOpResult{}, ErrClosed
	}
	s.mu.Unlock()
	be, err := s.backend(ctx)
	if err != nil {
		return FileOpResult{}, err
	}
	// Read the bound root after backend: a replacement binds it again and
	// the identity to check against is the one that backend reported.
	s.mu.Lock()
	boundRoot := s.fileOpRoot
	boundIdentity := s.fileOpRootIdentity
	s.mu.Unlock()
	if len(req.Path) == 0 || req.Path[0] != '/' {
		return FileOpResult{}, errors.New("fileop path must be absolute")
	}
	if len(req.Root) == 0 || req.Root[0] != '/' {
		return FileOpResult{}, errors.New("fileop root must be absolute")
	}
	inside, err := pathWithin(req.Root, req.Path)
	if err != nil {
		return FileOpResult{}, fmt.Errorf("validate fileop scope: %w", err)
	}
	if !inside {
		return FileOpResult{}, ErrFileOpUnsafePath
	}
	if boundRoot != "" {
		// The tool layer may scope a request to a NARROWER root than the one
		// bound for this turn: git-worktree isolation hands out a sub-tree of
		// it. That scope is a write de-confliction
		// default, not a capability of its own — the blessed capability is the
		// bound root, and a sub-tree of it is by construction inside it. So a
		// root that is the bound root OR lies beneath it is re-anchored at the
		// bound root and carries its identity guard; the container backends
		// then walk from the verified anchor, dirfd-relative and no-follow,
		// down through the sub-tree to the target. Matching the bound root by
		// exact equality alone made every sub-tree view_file/write_file/
		// edit_file fail closed on the podman and kubernetes backends ("writable
		// fileop root was not bound before the turn") while the host executor,
		// which has no such gate, let the tests pass. A root OUTSIDE the bound
		// root (a read-only supporting-doc mount) is left as-is: it is anchored
		// by the backend's own mount table and never writable.
		if inside, werr := pathWithin(boundRoot, req.Root); werr == nil && inside {
			req.Root = boundRoot
			req.rootBound = true
			req.expectedDev = boundIdentity.Dev
			req.expectedIno = boundIdentity.Ino
		}
	}
	return be.runFileOp(ctx, req)
}

// BindFileOpRoot establishes the writable FileOp capability for this sandbox.
// It must be called immediately after a sandbox is assigned to a conversation
// or scheduled run and before any model tool executes. Persistent sandboxes
// retain the first identity; a later turn cannot bless an exchanged directory.
func (s *Sandbox) BindFileOpRoot(ctx context.Context, root string) error {
	abs, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve fileop root: %w", err)
	}
	abs = filepath.Clean(abs)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.fileOpRoot != "" {
		if s.fileOpRoot != abs {
			return fmt.Errorf("sandbox already bound to a different fileop root: %w", ErrFileOpUnsafePath)
		}
		return nil
	}
	if s.impl.poisoned() {
		return ErrPoisoned
	}
	identity, err := s.impl.bindFileOpRoot(ctx, abs)
	if err != nil {
		return err
	}
	if identity.Dev == 0 && identity.Ino == 0 {
		return errors.New("fileop root identity was empty")
	}
	s.fileOpRoot = abs
	s.fileOpRootIdentity = identity
	return nil
}

// pathWithin performs a lexical, component-aware containment check. It is only
// an input sanity check; the security boundary is the executor's dirfd walk.
func pathWithin(root, path string) (bool, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false, err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(filepath.Clean(rootAbs), filepath.Clean(pathAbs))
	if err != nil {
		return false, err
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel), nil
}

// encodeFileOpWire builds the JSON request fileops.py reads. Every backend
// (podman, kubernetes, host) sends it, so a field added here reaches all
// three: the podman and host backends once built their own copies, and a
// field missing from one silently dropped a guard on that backend.
func encodeFileOpWire(req FileOpRequest, anchor string) ([]byte, error) {
	wire := map[string]any{
		"op":     string(req.Op),
		"path":   req.Path,
		"root":   req.Root,
		"anchor": anchor,
	}
	switch req.Op {
	case FileOpRead:
		wire["offset"] = req.Offset
		wire["limit"] = req.Limit
		if req.MaxSize > 0 {
			wire["max_size"] = req.MaxSize
		}
		if req.StartLine > 0 {
			wire["start_line"] = req.StartLine
		}
		if req.EndLine > 0 {
			wire["end_line"] = req.EndLine
		}
	case FileOpList:
		if req.Pattern != "" {
			wire["pattern"] = req.Pattern
		}
		if req.MaxResults > 0 {
			wire["max_results"] = req.MaxResults
		}
		if req.IncludeHidden {
			wire["include_hidden"] = true
		}
		if len(req.SupportingDirNames) > 0 {
			wire["supporting_dir_names"] = req.SupportingDirNames
		}
	case FileOpSearch:
		wire["pattern"] = req.Pattern
		if req.Include != "" {
			wire["include"] = req.Include
		}
		if req.Literal {
			wire["literal"] = true
		}
		if req.CaseInsensitive {
			wire["case_insensitive"] = true
		}
		if req.ContextLines > 0 {
			wire["context_lines"] = req.ContextLines
		}
		if req.MaxResults > 0 {
			wire["max_results"] = req.MaxResults
		}
	case FileOpWrite:
		wire["data_b64"] = base64.StdEncoding.EncodeToString(req.Data)
		if req.ExpectedSHA256 != "" {
			wire["expected_sha256"] = req.ExpectedSHA256
		}
	case FileOpStream:
		if !streamPartialRE.MatchString(filepath.Base(req.Path)) {
			return nil, fmt.Errorf("stream path must be a %s file: %w", "<dir>/.fleet-download-<24 hex>.partial", ErrFileOpUnsafePath)
		}
		if req.Final != "" && (req.Final != filepath.Base(req.Final) || req.Final == "." || req.Final == ".." || strings.HasPrefix(req.Final, ".fleet-")) {
			return nil, fmt.Errorf("stream final name %q must be a plain file name: %w", req.Final, ErrFileOpUnsafePath)
		}
		wire["offset"] = req.Offset
		wire["data_b64"] = base64.StdEncoding.EncodeToString(req.Data)
		wire["final"] = req.Final
		wire["abort"] = req.Abort
		wire["commit_only"] = req.CommitOnly
		if req.ExpectedCTimeNS != 0 {
			wire["expected_ctime_ns"] = req.ExpectedCTimeNS
		}
		if req.ExpectedSHA256 != "" {
			wire["expected_sha256"] = req.ExpectedSHA256
		}
	case FileOpEdit:
		wire["old_b64"] = base64.StdEncoding.EncodeToString([]byte(req.OldText))
		wire["new_b64"] = base64.StdEncoding.EncodeToString([]byte(req.NewText))
		wire["replace_all"] = req.ReplaceAll
		if req.ExpectedSHA256 != "" {
			wire["expected_sha256"] = req.ExpectedSHA256
		}
	case fileOpBindRoot:
		// Root + anchor are the complete request.
	default:
		return nil, fmt.Errorf("unknown fileop %q", req.Op)
	}
	if req.testPause > 0 {
		wire["test_pause_ms"] = req.testPause.Milliseconds()
		wire["test_ready_name"] = req.testReadyName
	}
	if req.rootBound {
		wire["expected_dev"] = req.expectedDev
		wire["expected_ino"] = req.expectedIno
	}
	out, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("marshal fileop: %w", err)
	}
	return out, nil
}

// fileOpResponse is the JSON shape fileops.py writes (shared by both backends;
// the host backend runs the same script logic in-process, see host.go).
type fileOpResponse struct {
	OK                bool                `json:"ok"`
	ErrKind           string              `json:"err_kind"`
	Err               string              `json:"err"`
	DataB64           string              `json:"data_b64"`
	Size              int64               `json:"size"`
	Count             int                 `json:"count"`
	SHA256            string              `json:"sha256"`
	OldSHA256         string              `json:"old_sha256"`
	MatchCount        int                 `json:"match_count"`
	Added             int                 `json:"added"`
	Removed           int                 `json:"removed"`
	Diff              string              `json:"diff"`
	Hint              string              `json:"hint"`
	Replaced          bool                `json:"replaced"`
	OldSize           int64               `json:"old_size"`
	DiffNote          string              `json:"diff_note"`
	Dev               uint64              `json:"dev"`
	Ino               uint64              `json:"ino"`
	CTimeNS           int64               `json:"ctime_ns"`
	TotalLines        int                 `json:"total_lines"`
	ReturnedStartLine int                 `json:"returned_start_line"`
	ReturnedEndLine   int                 `json:"returned_end_line"`
	Truncated         bool                `json:"truncated"`
	PartialLine       bool                `json:"partial_line"`
	Entries           []FileOpListEntry   `json:"entries"`
	Matches           []FileOpSearchMatch `json:"matches"`
	ScannedFiles      int                 `json:"scanned_files"`
	SkippedLarge      int                 `json:"skipped_large"`

	decoded []byte // a streamed read's payload, decoded in place of DataB64
}

// streamedReadPrefix opens a streamed read response (see fileops.py
// _ReadStream).
var streamedReadPrefix = []byte(`{"data_b64":"`)

// maxStreamedTrailerBytes bounds what may follow a streamed payload: the
// helper's trailer is a status, size, hash and at most a short error, so
// anything longer is not the helper's and is refused before it is copied or
// parsed (a replaced helper must not grow a read past its reservation).
const maxStreamedTrailerBytes = 16 << 10

// splitStreamedRead splits a streamed read response into its base64 payload
// (a sub-slice of out, not a copy) and the remaining members as a small JSON
// object of their own.
func splitStreamedRead(out []byte) (payload, rest []byte, ok bool) {
	if !bytes.HasPrefix(out, streamedReadPrefix) {
		return nil, nil, false
	}
	body := out[len(streamedReadPrefix):]
	end := bytes.IndexByte(body, '"')
	if end < 0 || end+1 >= len(body) || body[end+1] != ',' {
		return nil, nil, false
	}
	if len(body)-(end+2) > maxStreamedTrailerBytes {
		return body[:end], nil, true
	}
	rest = append([]byte{'{'}, body[end+2:]...)
	return body[:end], rest, true
}

// decodeFileOpOutput decodes the helper's output for req. A bounded read
// answers in the streamed format, or with a small error raised before it
// started streaming; a larger response that does not split as a streamed
// frame (a prefix alone is not enough) is not the helper's (a
// replaced one could carry a whole file as a JSON string, copied again by
// the decode), so it is refused before it is parsed.
func decodeFileOpOutput(req FileOpRequest, out []byte) (FileOpResult, error) {
	if req.Op == FileOpRead && fileOpOutputBound(req) > 0 && len(out) > fileOpResponseOverhead {
		if _, _, ok := splitStreamedRead(out); !ok {
			return FileOpResult{}, fmt.Errorf("fileop %s: %w (a non-streamed read response of %d bytes)", req.Op, ErrFileOpOutputTooLarge, len(out))
		}
	}
	return decodeFileOpResponse(out)
}

// decodeFileOpResponse maps the executor's JSON envelope into a FileOpResult or
// a typed sentinel error, so every backend surfaces identical semantics.
func decodeFileOpResponse(out []byte) (FileOpResult, error) {
	var resp fileOpResponse
	// A streamed read puts its payload first: {"data_b64":"<base64>",<rest>}.
	// Decode the payload straight from the output buffer, so a large read is
	// never copied into a JSON string as well (ADR-0088 charges a read for the
	// output buffer plus the decoded bytes, nothing more). Base64 contains no
	// quote or backslash, so the first quote ends it; anything else in there
	// fails the base64 decode.
	var streamed []byte
	if payload, rest, ok := splitStreamedRead(out); ok {
		if rest == nil {
			return FileOpResult{}, fmt.Errorf("decode fileop response: trailer exceeds %d bytes", maxStreamedTrailerBytes)
		}
		streamed = payload
		out = rest
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return FileOpResult{}, fmt.Errorf("decode fileop response: %w (raw: %.200s)", err, string(out))
	}
	if streamed != nil {
		if resp.DataB64 != "" {
			return FileOpResult{}, errors.New("decode fileop response: duplicate data_b64")
		}
		if resp.OK {
			data := make([]byte, base64.StdEncoding.DecodedLen(len(streamed)))
			n, err := base64.StdEncoding.Decode(data, streamed)
			if err != nil {
				return FileOpResult{}, fmt.Errorf("decode fileop data: %w", err)
			}
			resp.decoded = data[:n:n]
		}
	}
	if !resp.OK {
		switch resp.ErrKind {
		case "not_found":
			return FileOpResult{}, ErrFileOpNotFound
		case "is_dir":
			return FileOpResult{}, ErrFileOpIsDirectory
		case "old_absent":
			if resp.Hint != "" {
				return FileOpResult{}, fmt.Errorf("%w (%s)", ErrFileOpOldTextAbsent, resp.Hint)
			}
			return FileOpResult{}, ErrFileOpOldTextAbsent
		case "ambiguous":
			return FileOpResult{}, &FileOpAmbiguousError{Count: resp.MatchCount, Msg: resp.Err}
		case "stale":
			return FileOpResult{}, &FileOpStaleError{Msg: resp.Err}
		case "noop":
			return FileOpResult{}, ErrFileOpNoOp
		case "unsafe_path":
			return FileOpResult{}, ErrFileOpUnsafePath
		case "too_large":
			return FileOpResult{}, &FileOpTooLargeError{Size: resp.Size, Msg: resp.Err}
		default:
			return FileOpResult{}, errors.New(resp.Err)
		}
	}
	data := resp.decoded
	if data == nil && resp.DataB64 != "" {
		var derr error
		data, derr = base64.StdEncoding.DecodeString(resp.DataB64)
		if derr != nil {
			return FileOpResult{}, fmt.Errorf("decode fileop data: %w", derr)
		}
	}
	return FileOpResult{
		Data: data, Size: resp.Size, ReplacedCount: resp.Count, SHA256: resp.SHA256,
		OldSHA256: resp.OldSHA256, Added: resp.Added, Removed: resp.Removed, Diff: resp.Diff,
		Replaced: resp.Replaced, OldSize: resp.OldSize, DiffNote: resp.DiffNote,
		CTimeNS:           resp.CTimeNS,
		TotalLines:        resp.TotalLines,
		ReturnedStartLine: resp.ReturnedStartLine,
		ReturnedEndLine:   resp.ReturnedEndLine,
		Truncated:         resp.Truncated,
		PartialLine:       resp.PartialLine,
		ListEntries:       resp.Entries,
		SearchMatches:     resp.Matches,
		ScannedFiles:      resp.ScannedFiles,
		SkippedLarge:      resp.SkippedLarge,
		rootIdentity:      FileOpRootIdentity{Dev: resp.Dev, Ino: resp.Ino},
	}, nil
}
