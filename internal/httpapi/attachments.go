package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/accountdelete"
	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Per-file size cap fallback, used only if the config carries no value.
// The real limit is cfg.UploadMaxBytes (FLEET_UPLOAD_MAX_BYTES, default
// 1 GiB) — generous on purpose, since the SweepAttachments TTL reclaims
// uploads no message refers to (and those of chats that are gone) and the
// only real constraint is disk pressure on the host.
const defaultMaxUploadBytes int64 = 1 << 30 // 1 GiB

// uploadedAttachment is the per-file metadata we return to the caller
// (the web tier), which echoes it back in the next /chat request.
type uploadedAttachment struct {
	Name string `json:"name"` // display name, sanitized
	Path string `json:"path"` // server-relative path we trust later
	Size int64  `json:"size"`
	MIME string `json:"mime,omitempty"`

	// contentSHA256 is the SHA-256 of the bytes the browser sent (before any
	// sanitizing rewrite), for the per-user content index
	// (attachments_reuse.go). Never serialized.
	contentSHA256 string
}

// userUploadsRoot is the uploads subtree belonging to one user:
// <EmailAttachmentDir>/uploads/<sha256(email) truncated>/.
//
// The per-user segment is what makes containment double as an OWNERSHIP check
// (ADR-0058). Before it, uploads/ was one flat tree of random tokens and
// validateAttachments confined a claimed path only to that root — so any
// authenticated caller who learned a path (a copied message, an export, a
// branched transcript) could name another user's upload in their OWN /chat
// request and have fleet stage it, or read an image's bytes straight into
// their model context. Confining to the caller's own subtree instead makes
// that a rejection rather than a read.
//
// The segment is a hash, not the address: the uploads tree is world-readable
// to the host user and shows up in operator `du` output and backups, and
// there is no reason for it to enumerate who uses the box. Truncated to 32 hex
// chars — this is a namespace separator, not a secret, and the containment
// check never trusts it as one (the caller never supplies the segment; the
// server derives it from the authenticated identity).
//
// An empty identity hashes to its own bucket rather than to the uploads root,
// so a caller with no email still cannot reach anyone else's subtree. That is
// a test-only shape: every route reaching here sits behind the auth + member
// middleware, which refuses a request whose principal names no user.
//
// The segment is accountdelete.Digest, the one digest account deletion and its
// maintenance sweep remove by.
func userUploadsRoot(baseDir, userEmail string) string {
	return filepath.Join(baseDir, store.AttachmentUploadsDir, accountdelete.Digest(userEmail))
}

// postAttachments accepts one-or-more files via multipart/form-data under the
// "files" field and stashes them under
// <EmailAttachmentDir>/uploads/<user>/<token>/. A fresh random token per
// upload keeps paths unguessable and prevents collisions; the per-user segment
// above is what makes a path from one user unusable by another. The existing
// SweepAttachments loop walks the whole tree, so the extra level needs no
// extra wiring.
func (s *Server) postAttachments(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	maxBytes := s.cfg.UploadMaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxUploadBytes
	}
	// multipart has both per-part and total request caps; we set the
	// request cap to (maxBytes * 2) to allow a couple of big files per
	// request while still refusing truly abusive uploads. This is the only
	// cap: the web tier (internal/webui) streams the body through untouched
	// (ADR-0091; the Next.js tier it replaced capped at 2 GB one hop earlier).
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes*2)

	// One line per upload, success or not: a large upload over a slow or
	// unreliable link used to fail ("Failed to fetch" in the browser) without
	// leaving any trace on the box (Choozle, 2026-12-04). The owner is logged
	// as its uploads digest, never the address.
	started := time.Now()
	uploadLog := logging.From(requestContext(r)).With(
		"owner", accountdelete.Digest(userFromCtx(r.Context())),
		"content_length", r.ContentLength,
	)

	// 32 MiB in-memory threshold — anything larger spills to a temp file,
	// which we then stream into the final destination. The overall request
	// size is capped by http.MaxBytesReader above.
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		// Tripping the request cap mid-parse surfaces as a generic parse
		// error; report it as the size problem it actually is instead of
		// an opaque 400 the composer can't explain to the user.
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			uploadLog.Warn("attachment upload refused: over the request limit", "elapsed_ms", time.Since(started).Milliseconds())
			http.Error(w, fmt.Sprintf("upload is over this server's %s combined request limit — attach fewer files at once", humanSize(mbe.Limit)), http.StatusRequestEntityTooLarge)
			return
		}
		// Usually the connection dropped mid-body (the browser then shows
		// "Failed to fetch" and never sees this 400).
		uploadLog.Warn("attachment upload failed while reading the body",
			"elapsed_ms", time.Since(started).Milliseconds(),
			"err", safe.LogSafe(err.Error()))
		http.Error(w, "parse multipart: "+err.Error(), http.StatusBadRequest)
		return
	}
	// The multipart temp files are this request's; remove them once the
	// handler is done (they were already copied into place).
	defer func() { _ = r.MultipartForm.RemoveAll() }()

	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		http.Error(w, "no files provided (use field name 'files')", http.StatusBadRequest)
		return
	}

	// Per-caller subtree, derived from the authenticated identity (never from
	// anything in the request body) — see userUploadsRoot.
	user := userFromCtx(r.Context())
	baseDir := userUploadsRoot(s.cfg.EmailAttachmentDir, user)
	// Reading the body can take long; the account may have begun to be
	// deleted meanwhile. Nothing is written for it then, not even the
	// directory (accountFilesWritable), and each file is checked again.
	if !s.refuseUnlessAccountFilesWritable(w, r, user) {
		return
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil { //nolint:gosec // host-side upload landing area, readable by the host user only
		writeInternalError(w, r, err)
		return
	}

	// Validate every size up front so an oversize file mid-batch doesn't
	// leave earlier files orphaned on disk (they'd sit until the TTL
	// sweep) while the client is told the whole request failed.
	for _, fh := range files {
		if fh.Size > maxBytes {
			http.Error(w, fmt.Sprintf("%q is %s — over this server's %s per-file upload limit", fh.Filename, humanSize(fh.Size), humanSize(maxBytes)), http.StatusRequestEntityTooLarge)
			return
		}
	}

	out := make([]uploadedAttachment, 0, len(files))
	for _, fh := range files {
		if !s.refuseUnlessAccountFilesWritable(w, r, user) {
			return
		}
		att, err := saveUpload(baseDir, fh)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		recordUploadContent(requestContext(r), baseDir, att)
		out = append(out, att)
	}

	uploadLog.Info("attachment upload received",
		"files", len(out),
		"elapsed_ms", time.Since(started).Milliseconds())
	writeJSON(w, r, map[string]any{"attachments": out})
}

// saveUpload copies one multipart file into its own random subdirectory
// under baseDir and returns the metadata the client should attach to the
// follow-up /chat call.
func saveUpload(baseDir string, fh *multipart.FileHeader) (uploadedAttachment, error) {
	token, err := randomToken()
	if err != nil {
		return uploadedAttachment{}, fmt.Errorf("token: %w", err)
	}
	dir := filepath.Join(baseDir, token)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // host-side landing dir; the staged copy in the conversation workspace is what a sandbox reads
		return uploadedAttachment{}, fmt.Errorf("mkdir: %w", err)
	}

	name := sanitizeFilename(fh.Filename)
	dst := filepath.Join(dir, name)

	src, err := fh.Open()
	if err != nil {
		return uploadedAttachment{}, fmt.Errorf("open upload: %w", err)
	}
	defer src.Close()

	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // dst is filepath.Join(dir, sanitized name) — both controlled by us
	if err != nil {
		return uploadedAttachment{}, fmt.Errorf("create: %w", err)
	}
	sum := sha256.New()
	if _, err := io.Copy(f, io.TeeReader(src, sum)); err != nil {
		_ = f.Close()
		_ = os.Remove(dst)
		return uploadedAttachment{}, fmt.Errorf("copy: %w", err)
	}
	if err := f.Close(); err != nil {
		return uploadedAttachment{}, fmt.Errorf("close: %w", err)
	}
	if strings.EqualFold(filepath.Ext(name), ".xlsx") {
		if err := sanitizeXLSX(dst); err != nil {
			_ = os.Remove(dst)
			return uploadedAttachment{}, fmt.Errorf("sanitize xlsx: %w", err)
		}
	}

	mime := ""
	if ct := fh.Header.Get("Content-Type"); ct != "" {
		mime = ct
	}

	return uploadedAttachment{
		Name:          name,
		Path:          filepath.ToSlash(dst),
		Size:          fh.Size,
		MIME:          mime,
		contentSHA256: hex.EncodeToString(sum.Sum(nil)),
	}, nil
}

// sanitizeFilename strips any directory components the client might have
// included, drops control characters, and falls back to a timestamped
// default if nothing usable remains. The file is scoped by a random dir
// token so collisions are already impossible — this is purely cosmetic.
func sanitizeFilename(name string) string {
	// Strip any path the client included (Windows and POSIX).
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	// Drop leading dots so we don't create hidden files.
	name = strings.TrimLeft(name, ".")

	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20, r == 0x7f:
			// control chars → skip
		case r == ':', r == '*', r == '?', r == '"', r == '<', r == '>', r == '|':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := b.String()
	if out == "" {
		out = fmt.Sprintf("upload-%d", time.Now().UnixNano())
	}
	// Keep filenames short enough for most filesystems. Cap by bytes at a
	// rune boundary (capBytes), never out[:n]: a byte slice through a
	// multi-byte character yields invalid UTF-8, which Postgres rejects when
	// the path is persisted — so a long non-ASCII upload name used to 500.
	if len(out) > 200 {
		ext := filepath.Ext(out)
		if len(ext) > 20 {
			ext = ""
		}
		out = capBytes(out, 200-len(ext)) + ext
	}
	return out
}

// randomToken returns 16 bytes of randomness as a lowercase base32 string
// (no padding). Short enough to fit in a path, long enough that two
// concurrent uploads never collide.
func randomToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	return strings.ToLower(enc.EncodeToString(buf)), nil
}

// ── chat-request side: validation + prompt augmentation ─────────────────

// chatAttachment is the metadata the browser echoes back to /chat after a
// successful /attachments upload. We re-validate every path against the
// uploads root so a compromised client can't point the agent at arbitrary
// files on disk.
type chatAttachment struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	MIME string `json:"mime,omitempty"`
}

// toAgentImageAttachments adapts validated chatAttachment metadata into the
// shape RunTurn expects. Both types are intentionally different so changes
// to the wire-level struct (HTTP layer) don't ripple into the agent package.
func toAgentImageAttachments(atts []chatAttachment) []agent.ImageAttachment {
	if len(atts) == 0 {
		return nil
	}
	out := make([]agent.ImageAttachment, 0, len(atts))
	for _, a := range atts {
		mime := strings.TrimSpace(strings.ToLower(a.MIME))
		if mime == "" {
			if mt := tools.ImageMIMEFromName(a.Name); mt != "" {
				mime = mt
			}
		}
		out = append(out, agent.ImageAttachment{
			Path:      a.Path,
			MediaType: mime,
			Name:      a.Name,
		})
	}
	return out
}

// splitAttachmentsByKind partitions the validated set into images (those
// the agent should see as multimodal vision input) and others (which still
// flow through the legacy markdown reference path so view_file etc. can
// reach them). MIME comes from the upload Content-Type when present, with
// extension fallback so a curl client that omits the header doesn't lose
// vision routing.
func splitAttachmentsByKind(atts []chatAttachment) (images []chatAttachment, others []chatAttachment) {
	for _, a := range atts {
		mime := strings.TrimSpace(strings.ToLower(a.MIME))
		if mime == "" {
			if mt := tools.ImageMIMEFromName(a.Name); mt != "" {
				mime = mt
			}
		}
		if tools.IsImageMIME(mime) {
			a.MIME = mime
			images = append(images, a)
		} else {
			others = append(others, a)
		}
	}
	return images, others
}

// validateAttachments drops any entries whose path isn't a regular file
// sitting under THIS CALLER's uploads subtree
// (<EmailAttachmentDir>/uploads/<user>/, see userUploadsRoot). Returns the
// accepted subset. Silent on rejections — logging is enough; the agent just
// won't see them.
//
// The per-user root is the ownership gate (ADR-0058): a path is accepted only
// if the caller is the user who uploaded it, so learning another user's upload
// path — from a copied message, an export, a branched transcript — no longer
// lets a request pull that file into the caller's turn (neither staged for the
// sandbox nor read host-side as vision input).
//
// Uploads written before the per-user segment existed sit at
// uploads/<token>/… and therefore no longer validate for anyone. They are
// TTL-swept ephemera whose only lifetime is between POST /attachments and the
// next /chat call, so the blast radius is a message in flight across a
// restart: the composer's file is dropped exactly as any other unvalidatable
// entry is, and re-attaching it works.
func (s *Server) validateAttachments(ctx context.Context, userEmail string, atts []chatAttachment) []chatAttachment {
	if len(atts) == 0 {
		return nil
	}
	root, err := filepath.Abs(userUploadsRoot(s.cfg.EmailAttachmentDir, userEmail))
	if err != nil {
		return nil
	}
	root = filepath.Clean(root)

	accepted := make([]chatAttachment, 0, len(atts))
	for _, a := range atts {
		if a.Path == "" {
			continue
		}
		abs, err := filepath.Abs(a.Path)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		// Confine the path to the caller's uploads root: filepath.Rel splits off the
		// remainder below root, and filepath.IsLocal rejects a "../" escape
		// that Rel would otherwise hand back with a nil error. Everything
		// after the guard uses ONLY the vetted remainder rejoined to the
		// trusted root — never the raw client value — so the path handed to
		// os.Stat is derived from sanitized data (this is also the shape
		// CodeQL's path-injection query recognizes; Join(root, rel) is
		// byte-identical to abs whenever the guard passes). rel == "." —
		// the uploads dir itself — passes IsLocal but is dropped below by
		// !IsRegular.
		rel, relErr := filepath.Rel(root, abs)
		if relErr != nil || !filepath.IsLocal(rel) {
			// %q, not %s: a.Path here is the RAW client-supplied string on the
			// branch where containment just FAILED, so it is hostile by
			// construction. %q escapes CR/LF and cannot forge a log entry.
			logging.From(ctx).Warn("attachment rejected (outside the caller's own uploads root)", "path", safe.LogSafe(a.Path))
			continue
		}
		abs = filepath.Join(root, rel)
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() {
			// %q for the same reason as above: still the pre-validation client string.
			logging.From(ctx).Error("attachment rejected (stat failed)", "path", safe.LogSafe(a.Path), "err", err)
			continue
		}
		a.Path = filepath.ToSlash(abs)
		if a.Size <= 0 {
			a.Size = info.Size()
		}
		accepted = append(accepted, a)
	}
	return accepted
}

// appendAttachmentsBlock tacks a short, LLM-facing markdown section onto the
// turn's injected context describing each attachment. Image attachments are
// flagged as already-attached vision input so the agent doesn't waste a
// view_file call on raw image bytes; non-image files keep absolute paths so
// view_file or downstream tools can reach them. The agent's system prompt
// tells it what to do with this section.
//
// The non-image paths are the STAGED copies in this conversation's workspace
// (stageAttachmentsIntoWorkspace) on both sandbox backends, so the trailer
// describes the workspace lifetime rather than the uploads-area TTL: the
// uploads tree is control-plane state no sandbox can resolve (ADR-0058).
func appendAttachmentsBlock(message string, images, others []chatAttachment) string {
	if len(images) == 0 && len(others) == 0 {
		return message
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(message, "\n"))
	if len(images) > 0 {
		b.WriteString("\n\n---\n**User attached images** (already provided to you as vision input — examine them directly; do NOT call view_file on these):\n")
		for _, a := range images {
			fmt.Fprintf(&b, "- `%s` (%s)\n", a.Name, humanSize(a.Size))
		}
	}
	if len(others) > 0 {
		b.WriteString("\n\n---\n**User attached files:**\n")
		for _, a := range others {
			fmt.Fprintf(&b, "- `%s` (%s, %s)\n", a.Name, humanSize(a.Size), a.Path)
		}
		b.WriteString("\nThese files are saved in this conversation's workspace (the `attachments/` subdirectory) and live as long as the conversation does. If the user wants to keep a file beyond that, offer to persist it via `mcp_fast_io_upload`.\n")
	}
	return b.String()
}

// ── per-conversation attachment staging ──────────────────────────────────

// stageAttachmentsIntoWorkspace copies validated non-image attachments into
// <conversation workspace>/attachments/ — the one tree every sandbox sees on
// both backends (the podman workspace bind mount; the kubernetes workspace
// claim) — and rewrites each entry's Path to the staged copy.
//
// This is the reachability mechanism AND the scoping boundary (ADR-0058,
// docs/ATTACHMENT-SCOPING.md). The uploads root is mounted into no sandbox at
// all, so an uploads path resolves nowhere inside one: knowing another user's
// upload path is no longer enough to read it, and each turn reads through a
// path in the conversation it belongs to.
//
// Inputs are expected from validateAttachments, but the stager does not TRUST
// its caller: each entry's Path is re-confined to uploadsRoot with the same
// Rel + IsLocal + rejoin barrier validateAttachments uses (also the shape
// CodeQL's path-injection query recognizes), so a future call site that skips
// validation cannot turn the copy source into an arbitrary host read.
//
// Idempotent for the queue-drain case, and keyed on the UPLOAD, not on the
// filename: each staged copy lives in a directory named for a digest of its
// source path below the uploads root, which is that upload's random token plus
// its owner segment. A drained row echoes the same attachment metadata a live
// submit already staged, resolves to the same directory, and the existing copy
// is reused.
//
// Reuse used to be keyed on name + size, and that was wrong in a way the agent
// could not see: re-upload a corrected CSV with the same filename and the same
// byte count — an edited value, a swapped column — and the "already staged"
// branch handed back the OLD file. The turn's prompt named the new attachment
// and the model read the previous one, silently. Two different uploads are two
// different tokens, so they can no longer collide however alike their bytes;
// two references to one upload always resolve to the same copy.
//
// Per-entry failures degrade rather than fail the turn: the entry keeps its
// uploads path and the error is logged. That degradation now FAILS CLOSED
// rather than falling back to the original bytes — nothing mounts the uploads
// root, so the agent gets a not-found on that path and says so, instead of
// reading a file through a tree no conversation owns.
func stageAttachmentsIntoWorkspace(ctx context.Context, uploadsRoot, convID string, atts []chatAttachment) []chatAttachment {
	if len(atts) == 0 {
		return atts
	}
	root, err := filepath.Abs(uploadsRoot)
	if err != nil {
		logging.From(ctx).Warn("attachment staging: resolve uploads root failed (attachments keep uploads paths)", "err", err)
		return atts
	}
	root = filepath.Clean(root)
	// The sandbox can rename its workspace, or any child of it, and leave a
	// symlink in its place. The conversation directory is opened without
	// following a link and every host write goes through that open root, so
	// no swap — of the directory itself or of anything inside it, including
	// during the copy — can redirect staging into another conversation or
	// host files.
	ws, err := tools.EnsureConversationDir(ctx, convID)
	if err != nil {
		if !errors.Is(err, tools.ErrWorkspaceDirLink) { // a link refusal is logged by the opener
			logging.From(ctx).Warn("attachment staging: workspace dir failed (attachments keep uploads paths)", "conv_id", safe.LogSafe(convID), "err", err)
		}
		return atts
	}
	defer ws.Close()
	workspace := ws.Root
	convDir := tools.WorkspaceDirForConversation(convID)
	dir := "attachments"
	// 0o755 like every workspace dir: the sandbox uid (1000) must read it.
	if err := workspace.MkdirAll(dir, 0o755); err != nil {
		logging.From(ctx).Warn("attachment staging: mkdir failed (attachments keep uploads paths)", "dir", safe.LogSafe(dir), "err", err)
		return atts
	}
	out := make([]chatAttachment, 0, len(atts))
	for _, a := range atts {
		src, ok := confineToRoot(root, a.Path)
		if !ok {
			// %q + CR/LF strip: on this branch Path is by definition a value
			// that failed containment, so treat it as hostile in the log too.
			logging.From(ctx).Info("attachment staging: attachment is outside the uploads root (kept unstaged)", "path", safe.LogSafe(a.Path))
			out = append(out, a)
			continue
		}
		dst, err := stageOneAttachment(workspace, dir, root, src, a)
		if err != nil {
			logging.From(ctx).Warn("attachment staging: staging failed (this attachment keeps its uploads path)", "name", safe.LogSafe(a.Name), "err", err)
			out = append(out, a)
			continue
		}
		a.Path = filepath.ToSlash(filepath.Join(convDir, dst))
		out = append(out, a)
	}
	return out
}

// confineToRoot re-derives path from trusted parts: the remainder below root
// (rejected unless local) rejoined to root — byte-identical to the input
// whenever the guard passes, never derived from the raw value when it fails.
func confineToRoot(root, path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, filepath.Clean(abs))
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.Join(root, rel), true
}

// uploadSlug is the per-upload directory name a staged copy lives under: a
// short digest of the attachment's path RELATIVE to the uploads root, which is
// `<owner digest>/<random token>/<name>` (or, for an upload written before the
// per-owner segment existed, `<random token>/<name>`).
//
// Hashing the relative path rather than reading the token out of it keeps this
// independent of that layout — a future uploads shape changes the digest, not
// this function — and keeps the owner segment out of the workspace, where it
// would be a user identifier sitting in a directory the model can list.
//
// 12 hex characters of SHA-256. The input is a server-generated random token,
// not attacker-chosen text, and the only cost of a collision would be a reused
// staged copy between two uploads; 48 bits is far past the point where that is
// reachable within one conversation's attachments.
func uploadSlug(root, src string) string {
	rel, err := filepath.Rel(root, src)
	if err != nil {
		rel = src // never happens: the caller confined src to root
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(rel)))
	return hex.EncodeToString(sum[:6])
}

// stageOneAttachment places one attachment (src already confined to the
// uploads root by the caller) under dir and returns the staged path. See
// stageAttachmentsIntoWorkspace for the naming rules.
//
// The staged path is `<dir>/<upload slug>/<sanitized name>`. The slug is what
// makes reuse safe: it identifies the UPLOAD, so the "already staged" branch
// can only ever return a copy of the very bytes being staged. Two uploads that
// share a filename land in different directories and neither clobbers nor
// shadows the other, so the numbered-variant dance is gone with the collision
// that needed it.
func stageOneAttachment(workspace *os.Root, dir, root, src string, a chatAttachment) (string, error) {
	name := sanitizeFilename(a.Name)
	// sanitizeFilename already stripped separators and leading dots; the
	// IsLocal check restates that as the barrier CodeQL's path-injection
	// query recognizes, so the Join below is provably confined to dir.
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("attachment name is unusable as a staged filename")
	}
	slug := uploadSlug(root, src)
	stageDir := filepath.Join(dir, slug)
	if err := workspace.MkdirAll(stageDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir staged dir: %w", err)
	}
	dst := filepath.Join(stageDir, name)
	if info, err := workspace.Lstat(dst); err == nil {
		if info.Mode().IsRegular() {
			// Same upload, same name: this IS the copy, whatever its size —
			// a queue drain replaying the row, or the same attachment sent
			// twice. Nothing else can reach this path.
			return dst, nil
		}
		return "", fmt.Errorf("staged path is occupied by a non-regular file")
	}
	if err := copyAttachment(workspace, src, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			// Lost the race to a concurrent stager for the SAME upload, which
			// is writing the same bytes to the same path. Its copy is ours.
			info, statErr := workspace.Lstat(dst)
			if statErr == nil && info.Mode().IsRegular() {
				return dst, nil
			}
		}
		return "", err
	}
	return dst, nil
}

// copyAttachment copies src (confined to the uploads root by the caller) to a
// fresh dst. O_EXCL so a concurrent stager can never interleave writes into
// one file; 0o644 so the sandbox uid can read it through the claim.
func copyAttachment(workspace *os.Root, src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // src re-derived by confineToRoot (Rel + IsLocal + rejoin against the uploads root)
	if err != nil {
		return fmt.Errorf("open source: %w", err)
	}
	defer in.Close()
	out, err := workspace.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err // undecorated: the caller inspects os.ErrExist
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = workspace.Remove(dst)
		return fmt.Errorf("copy: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = workspace.Remove(dst)
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

// maxWorkspaceInventoryEntries caps how many persisted-file rows we surface
// at the top of a turn. The point is to remind the agent which downloads /
// generated artifacts from previous turns are still on disk; in pathological
// cases (an agent that wrote hundreds of intermediate CSVs) we don't want
// to flood every subsequent user message. 50 covers normal usage and keeps
// the block well under a kilobyte of text.
const maxWorkspaceInventoryEntries = 50

const workspaceInventoryHeader = "\n\n---\n**Workspace files persisted from earlier turns**"

// workspaceInventoryBlock renders the workspace inventory block for
// workspaceDir, or "" when the workspace does not exist or holds no regular
// non-empty files.
func workspaceInventoryBlock(workspaceDir string) string {
	if workspaceDir == "" {
		return ""
	}
	// Listed through the directory opened without following a symbolic link
	// at its own name: the sandbox can replace the conversation directory
	// with one, and the names of whatever it points at must not reach the
	// model.
	dir, err := tools.OpenDirNoFollow(context.Background(), workspaceDir)
	if err != nil {
		// First turn of a brand-new conversation: the dir doesn't exist
		// yet. Stay silent — there's nothing to surface. (A directory that
		// is a symbolic link is refused and logged by the opener.)
		return ""
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return ""
	}

	files := make([]workspaceFile, 0, len(entries))
	for _, e := range entries {
		// Type() returns the dirent type without a stat() syscall. We
		// only want regular files: directories (none expected at the
		// top level), symlinks (structural — see above), pipes, etc.
		// all skip.
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() == 0 {
			continue
		}
		files = append(files, workspaceFile{name: name, size: info.Size(), modTime: info.ModTime()})
	}
	if len(files) == 0 {
		return ""
	}

	// Newest first — a long chat's recent downloads matter more to the
	// next turn than its earliest scratch CSVs.
	sort.SliceStable(files, func(i, j int) bool {
		return files[i].modTime.After(files[j].modTime)
	})

	var b strings.Builder
	b.WriteString(workspaceInventoryHeader)
	b.WriteString(" (still on disk in this chat's scratch dir; reference them by name in `bash`/`run_python` without re-downloading; to give the user a download link, write a markdown link to the bare filename — `[name](name)` — never a `sandbox:` or absolute path):\n")
	overflow := 0
	if len(files) > maxWorkspaceInventoryEntries {
		overflow = len(files) - maxWorkspaceInventoryEntries
		files = files[:maxWorkspaceInventoryEntries]
	}
	for _, f := range files {
		fmt.Fprintf(&b, "- `%s` (%s)\n", f.name, humanSize(f.size))
	}
	if overflow > 0 {
		fmt.Fprintf(&b, "- …and %d more — use `bash ls` to enumerate the full list.\n", overflow)
	}
	return b.String()
}

// appendWorkspaceInventoryBlock lists files currently sitting in the
// per-conversation workspace and appends them to the user message.
func appendWorkspaceInventoryBlock(message, workspaceDir string) string {
	block := workspaceInventoryBlock(workspaceDir)
	if block == "" {
		return message
	}
	return strings.TrimRight(message, "\n") + block
}

// extractWorkspaceInventoryBlock extracts the workspace-inventory section from
// an earlier turn's InjectedContext, or "" when none is present.
func extractWorkspaceInventoryBlock(injected string) string {
	idx := strings.Index(injected, workspaceInventoryHeader)
	if idx < 0 {
		return ""
	}
	rest := injected[idx:]
	// The next appended block starts with "\n\n---\n" or "\n\n[". Search after
	// workspaceInventoryHeader itself so we don't match its own leading marker.
	search := rest[len(workspaceInventoryHeader):]
	end := len(rest)
	for _, sep := range []string{"\n\n---\n", "\n\n["} {
		if i := strings.Index(search, sep); i >= 0 && len(workspaceInventoryHeader)+i < end {
			end = len(workspaceInventoryHeader) + i
		}
	}
	return strings.TrimRight(rest[:end], "\n")
}

// hasTurnSummaryCompactions reports whether a turn_summary history entry
// recorded any automatic context-window compactions (which drop earlier user
// messages during replay without creating a standalone "summary" entry).
func hasTurnSummaryCompactions(entry agent.HistoryEntry) bool {
	if entry.Type != "turn_summary" || len(entry.Content) == 0 {
		return false
	}
	var ts agent.TurnSummaryContent
	if err := json.Unmarshal(entry.Content, &ts); err != nil {
		// Fail open on re-announcing if a summary payload is unreadable.
		return true
	}
	return len(ts.Compactions) > 0
}

// appendWorkspaceInventoryBlockIfChanged appends the workspace inventory block
// only when the active post-compaction history does not already carry the exact
// same inventory on its most recent workspace-inventory turn. Cold-waking
// patrols always re-announce (carry-forward wakes may omit older turns), and
// both manual ("summary") and automatic ("turn_summary" with Compactions)
// compactions stop the scan so the inventory is re-announced afterward.
func appendWorkspaceInventoryBlockIfChanged(message, workspaceDir, inputKind string, history []agent.HistoryEntry) string {
	block := workspaceInventoryBlock(workspaceDir)
	if block == "" {
		return message
	}
	if inputKind == agent.InputKindChatPatrol {
		return strings.TrimRight(message, "\n") + block
	}
	want := strings.TrimRight(block, "\n")
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Type == "summary" || hasTurnSummaryCompactions(history[i]) {
			break // earlier turns were compacted away; re-announce
		}
		if history[i].Role != "user" || history[i].Type != "text" || history[i].InjectedContext == "" {
			continue
		}
		if prev := extractWorkspaceInventoryBlock(history[i].InjectedContext); prev != "" {
			if prev == want {
				return message
			}
			break // most recent inventory differed; re-announce
		}
	}
	return strings.TrimRight(message, "\n") + block
}

type workspaceFile struct {
	name    string
	size    int64
	modTime time.Time
}

func humanSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
	}
}
