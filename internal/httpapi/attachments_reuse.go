package httpapi

// Skipping an upload the server already has (POST /attachments/reuse).
//
// People attach the same large workbook to chat after chat: on Choozle one
// person sent the identical 43.9 MB PMP master thirteen times in five days,
// each a two-minute upload over a slow link that sometimes dropped ("Failed
// to fetch"). Before uploading, the composer now sends each file's SHA-256 and
// size here; for a file this same user already uploaded, the server answers
// with a fresh attachment made from the copy it holds, and the browser sends
// nothing.
//
// The index is per user and lives inside that user's uploads tree
// (<uploads>/<owner digest>/.by-content/<sha256>.json), so:
//
//   - a hash can only ever find the caller's OWN uploads: knowing the hash of
//     someone else's file gets you nothing (the ownership rule of ADR-0058);
//   - the hash is computed by the server from the bytes it received
//     (saveUpload), never taken from the client, so a client cannot plant an
//     entry claiming a hash for different bytes;
//   - account deletion removes it with the rest of the tree, and the
//     attachment sweep ages entries out like any unreferenced upload (an
//     aged-out entry is just a miss: the browser uploads as before).
//
// A hit makes a NEW upload directory with a hard link to the stored file (a
// copy where linking fails), exactly the shape a fresh upload has, so nothing
// downstream (scoping, staging, the sweep's reference check) can tell a reused
// attachment from an uploaded one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// uploadContentIndexDir is the per-user content index directory under the
// user's uploads root. It starts with a dot, which sanitizeFilename strips
// from upload names, and upload directories are random base32 tokens, so it
// can never collide with an upload.
const uploadContentIndexDir = ".by-content"

// maxReuseFiles bounds one reuse request; the composer sends one entry per
// attached file.
const maxReuseFiles = 50

// maxReuseBody caps the JSON body (the route is under the /attachments prefix,
// which bodyLimitMiddleware leaves to the handler).
const maxReuseBody = 64 << 10

// uploadContentEntry is one index file: where the caller's stored copy is and
// what it was when it arrived.
type uploadContentEntry struct {
	// Rel is the stored file relative to the user's uploads root:
	// <token>/<name>.
	Rel string `json:"rel"`
	// Size is the size of the bytes the browser sent (the request size the
	// lookup must match; a sanitized .xlsx can differ on disk).
	Size int64  `json:"size"`
	MIME string `json:"mime,omitempty"`
	// Mode is how saveUpload processed the bytes (uploadMode): a stored copy
	// is reused only under a name processed the same way, so identical bytes
	// sent as .xlsx (sanitized) and as anything else (stored as sent) never
	// stand in for each other.
	Mode string `json:"mode"`
}

// uploadMode is how saveUpload processes a file of this name: "xlsx" files are
// rewritten by sanitizeXLSX, everything else is stored as sent.
func uploadMode(name string) string {
	if strings.EqualFold(filepath.Ext(name), ".xlsx") {
		return "xlsx"
	}
	return "raw"
}

// isSHA256Hex reports whether s is a lowercase hex SHA-256.
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// uploadContentIndexPath is the index file for one hash, and false when sum
// is not a lowercase hex SHA-256. The hex check already rules out separators
// and dots; Base + IsLocal restate that as the barrier CodeQL's
// go/path-injection query recognizes, so the path is provably one file inside
// the user's index directory.
func uploadContentIndexPath(userRoot, sum string) (string, bool) {
	if !isSHA256Hex(sum) {
		return "", false
	}
	name := filepath.Base(sum + ".json")
	if !filepath.IsLocal(name) {
		return "", false
	}
	return filepath.Join(userRoot, uploadContentIndexDir, name), true
}

// recordUploadContent writes (or replaces) the index entry for att, a file
// just stored under userRoot. Best effort: a failure only means a later
// identical upload is sent again, so it is logged and never fails the upload.
func recordUploadContent(ctx context.Context, userRoot string, att uploadedAttachment) {
	if !isSHA256Hex(att.contentSHA256) {
		return
	}
	rel, err := filepath.Rel(userRoot, filepath.FromSlash(att.Path))
	if err != nil || !filepath.IsLocal(rel) {
		return
	}
	if err := writeUploadContentEntry(userRoot, att.contentSHA256, uploadContentEntry{
		Rel: filepath.ToSlash(rel), Size: att.Size, MIME: att.MIME, Mode: uploadMode(att.Name),
	}); err != nil {
		logging.From(ctx).Warn("uploads: content index write failed", "err", safe.LogSafe(err.Error()))
	}
}

// writeUploadContentEntry atomically writes one index entry (temp + rename,
// so a concurrent lookup reads the old entry or the new one, never half).
func writeUploadContentEntry(userRoot, sum string, e uploadContentEntry) error {
	dir := filepath.Join(userRoot, uploadContentIndexDir)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // inside the host-side uploads tree, like the upload dirs
		return fmt.Errorf("mkdir: %w", err)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("close: %w", err)
	}
	dst, ok := uploadContentIndexPath(userRoot, sum)
	if !ok {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("not a sha256: %q", sum)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// lookupUploadContent returns the caller's stored file for sum when it is
// still there, is a regular file inside userRoot, arrived with the given size,
// and was processed the way a file called name would be (uploadMode).
// Anything else is a miss.
func lookupUploadContent(userRoot, sum, name string, size int64) (string, uploadContentEntry, bool) {
	indexPath, ok := uploadContentIndexPath(userRoot, sum)
	if !ok {
		return "", uploadContentEntry{}, false
	}
	b, err := os.ReadFile(indexPath) //nolint:gosec // indexPath is uploadContentIndexPath's hex-checked, Base+IsLocal-gated file inside the caller's own tree
	if err != nil {
		return "", uploadContentEntry{}, false
	}
	var e uploadContentEntry
	if json.Unmarshal(b, &e) != nil || e.Size != size || e.Mode != uploadMode(sanitizeFilename(name)) {
		return "", uploadContentEntry{}, false
	}
	rel := filepath.FromSlash(e.Rel)
	// Exactly <token>/<name>, inside the root, never the index itself.
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if !filepath.IsLocal(rel) || len(parts) != 2 || strings.HasPrefix(parts[0], ".") {
		return "", uploadContentEntry{}, false
	}
	src := filepath.Join(userRoot, rel)
	fi, err := os.Lstat(src)
	if err != nil || !fi.Mode().IsRegular() {
		return "", uploadContentEntry{}, false
	}
	return src, e, true
}

// reuseStoredUpload makes a fresh upload directory for name holding the
// stored file src (a hard link, or a copy where linking fails) and returns its
// attachment metadata.
func reuseStoredUpload(userRoot, src, name string, e uploadContentEntry) (uploadedAttachment, error) {
	token, err := randomToken()
	if err != nil {
		return uploadedAttachment{}, fmt.Errorf("token: %w", err)
	}
	dir := filepath.Join(userRoot, token)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // host-side landing dir, as in saveUpload
		return uploadedAttachment{}, fmt.Errorf("mkdir: %w", err)
	}
	clean := sanitizeFilename(name)
	dst := filepath.Join(dir, clean)
	if err := os.Link(src, dst); err != nil {
		if cerr := copyRegularFile(src, dst); cerr != nil {
			_ = os.Remove(dir)
			return uploadedAttachment{}, fmt.Errorf("link: %w; copy: %w", err, cerr)
		}
	}
	// A reused file is new as far as the age sweep is concerned. (A hard
	// link shares the stored file's times, which is fine: it is in use again.)
	now := time.Now()
	_ = os.Chtimes(dst, now, now)
	return uploadedAttachment{
		Name: clean,
		Path: filepath.ToSlash(dst),
		Size: e.Size,
		MIME: e.MIME,
	}, nil
}

// copyRegularFile copies src to a new file dst (which must not exist).
func copyRegularFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // src comes from lookupUploadContent: a regular file inside the caller's tree
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // dst is inside a fresh random directory
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

type reuseFileRequest struct {
	SHA256 string `json:"sha256"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	// MIME is the type the browser would put on this file's multipart part
	// now (File.type, or application/octet-stream). A fresh upload takes its
	// MIME from that header, so a reused one does too: the same bytes sent as
	// image.bin and then image.png must come back as an image the second time
	// (splitAttachmentsByKind reads it). Empty falls back to the stored MIME.
	MIME string `json:"mime,omitempty"`
}

// maxReuseMIME bounds the stated MIME type (a header value in a fresh upload).
const maxReuseMIME = 255

// postAttachmentReuse answers {"files":[{sha256,name,size},…]} with
// {"attachments":[…]}: one entry per requested file, in order, either the
// attachment metadata a successful upload would have returned or null (not
// held: upload it).
func (s *Server) postAttachmentReuse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxReuseBody)
	var req struct {
		Files []reuseFileRequest `json:"files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if len(req.Files) == 0 || len(req.Files) > maxReuseFiles {
		http.Error(w, fmt.Sprintf("files must list 1 to %d entries", maxReuseFiles), http.StatusBadRequest)
		return
	}
	for _, f := range req.Files {
		if !isSHA256Hex(f.SHA256) || f.Size <= 0 {
			http.Error(w, "each file needs a lowercase hex sha256 and a positive size", http.StatusBadRequest)
			return
		}
		if len(f.MIME) > maxReuseMIME || strings.ContainsAny(f.MIME, "\r\n") {
			http.Error(w, "invalid mime", http.StatusBadRequest)
			return
		}
	}

	user := userFromCtx(r.Context())
	root := userUploadsRoot(s.cfg.EmailAttachmentDir, user)
	out := make([]*uploadedAttachment, len(req.Files))
	reused := 0
	for i, f := range req.Files {
		src, entry, ok := lookupUploadContent(root, f.SHA256, f.Name, f.Size)
		if !ok {
			continue
		}
		// As in postAttachments: nothing is written for an account whose
		// deletion has begun.
		if !s.refuseUnlessAccountFilesWritable(w, r, user) {
			return
		}
		if f.MIME != "" {
			entry.MIME = f.MIME
		}
		att, err := reuseStoredUpload(root, src, f.Name, entry)
		if err != nil {
			// A miss, not a failure: the browser uploads the file instead.
			logging.From(requestContext(r)).Warn("uploads: reuse failed; the browser will upload", "err", safe.LogSafe(err.Error()))
			continue
		}
		// Point the index at the newest copy, which a live message now uses.
		att.contentSHA256 = f.SHA256
		recordUploadContent(requestContext(r), root, att)
		out[i] = &att
		reused++
	}
	if reused > 0 {
		logging.From(requestContext(r)).Info("attachment upload skipped: identical file already held",
			"files", reused, "requested", len(req.Files))
	}
	writeJSON(w, r, map[string]any{"attachments": out})
}
