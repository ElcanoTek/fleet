package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func uploadAs(t *testing.T, s *Server, user, name string, content []byte) uploadedAttachment {
	t.Helper()
	body, ct := multipartBody(t, map[string][]byte{name: content})
	req := httptest.NewRequestWithContext(asUser(context.Background(), user), http.MethodPost, "/attachments", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	s.postAttachments(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Attachments []uploadedAttachment `json:"attachments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Attachments) != 1 {
		t.Fatalf("decode upload: %v (%s)", err, rec.Body.String())
	}
	return resp.Attachments[0]
}

func reuseAs(t *testing.T, s *Server, user string, files []reuseFileRequest) (int, []*uploadedAttachment) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(asUser(context.Background(), user), http.MethodPost, "/attachments/reuse", bytes.NewReader(b))
	rec := httptest.NewRecorder()
	s.postAttachmentReuse(rec, req)
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var resp struct {
		Attachments []*uploadedAttachment `json:"attachments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode reuse: %v (%s)", err, rec.Body.String())
	}
	return rec.Code, resp.Attachments
}

// TestAttachmentReuse_SameUserSameBytesSkipsTheUpload: the second time a user
// attaches identical bytes the server hands back a fresh attachment of the
// same content (new path, the name given this time), in request order, with
// misses as null.
func TestAttachmentReuse_SameUserSameBytesSkipsTheUpload(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	const alice = "alice@example.com"
	content := []byte("deal,site\n1,example.com\n")
	first := uploadAs(t, s, alice, "master.csv", content)

	code, got := reuseAs(t, s, alice, []reuseFileRequest{
		{SHA256: sha256Hex([]byte("never uploaded")), Name: "other.csv", Size: 14},
		{SHA256: sha256Hex(content), Name: "master (1).csv", Size: int64(len(content))},
	})
	if code != http.StatusOK || len(got) != 2 {
		t.Fatalf("reuse = %d, %d entries", code, len(got))
	}
	if got[0] != nil {
		t.Errorf("unknown content was reused: %#v", got[0])
	}
	hit := got[1]
	if hit == nil {
		t.Fatal("identical content was not reused")
	}
	if hit.Path == first.Path {
		t.Errorf("reuse returned the original path %q; want a fresh upload directory", hit.Path)
	}
	if hit.Name != "master (1).csv" || hit.Size != int64(len(content)) {
		t.Errorf("reuse meta = %#v", hit)
	}
	b, err := os.ReadFile(filepath.FromSlash(hit.Path))
	if err != nil || !bytes.Equal(b, content) {
		t.Fatalf("reused file = %q, %v", b, err)
	}
	// The reused attachment is the caller's like any upload.
	if v := s.validateAttachments(context.Background(), alice, []chatAttachment{{Name: hit.Name, Path: hit.Path}}); len(v) != 1 {
		t.Errorf("reused attachment does not validate for its owner: %#v", v)
	}
	// And the original copy going away does not break the next reuse: the
	// index points at the newest copy.
	if err := os.Remove(filepath.FromSlash(first.Path)); err != nil {
		t.Fatal(err)
	}
	if _, again := reuseAs(t, s, alice, []reuseFileRequest{{SHA256: sha256Hex(content), Name: "m.csv", Size: int64(len(content))}}); again[0] == nil {
		t.Error("reuse missed after the first copy was removed")
	}
}

// TestAttachmentReuse_NeverAcrossUsers: knowing the hash of another user's
// upload finds nothing (the ownership rule of ADR-0058).
func TestAttachmentReuse_NeverAcrossUsers(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	content := []byte("private")
	uploadAs(t, s, "alice@example.com", "a.txt", content)
	_, got := reuseAs(t, s, "bob@example.com", []reuseFileRequest{{SHA256: sha256Hex(content), Name: "a.txt", Size: int64(len(content))}})
	if len(got) != 1 || got[0] != nil {
		t.Fatalf("bob reused alice's upload: %#v", got)
	}
}

// TestAttachmentReuse_SizeMustMatch: the size the browser states must be the
// size that arrived, or it is a miss.
func TestAttachmentReuse_SizeMustMatch(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	content := []byte("abc")
	uploadAs(t, s, "a@example.com", "a.txt", content)
	_, got := reuseAs(t, s, "a@example.com", []reuseFileRequest{{SHA256: sha256Hex(content), Name: "a.txt", Size: 4}})
	if got[0] != nil {
		t.Fatalf("size mismatch was reused: %#v", got[0])
	}
}

// TestAttachmentReuse_IndexCannotPointOutside: a tampered index entry naming
// a path outside the user's tree (or the index itself) is a miss, never a read.
func TestAttachmentReuse_IndexCannotPointOutside(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	const user = "a@example.com"
	root := userUploadsRoot(s.cfg.EmailAttachmentDir, user)
	outside := filepath.Join(s.cfg.EmailAttachmentDir, "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256Hex([]byte("secret"))
	for _, rel := range []string{"../../secret.txt", ".by-content/" + sum + ".json", "a/b/c"} {
		if err := writeUploadContentEntry(root, sum, uploadContentEntry{Rel: rel, Size: 6, Mode: "raw"}); err != nil {
			t.Fatal(err)
		}
		_, got := reuseAs(t, s, user, []reuseFileRequest{{SHA256: sum, Name: "x", Size: 6}})
		if got[0] != nil {
			t.Errorf("rel %q was reused: %#v", rel, got[0])
		}
	}
}

func TestAttachmentReuse_RejectsBadRequests(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	for name, files := range map[string][]reuseFileRequest{
		"empty":     {},
		"bad hash":  {{SHA256: "../../etc/passwd", Name: "x", Size: 1}},
		"uppercase": {{SHA256: strings.ToUpper(sha256Hex([]byte("x"))), Name: "x", Size: 1}},
		"no size":   {{SHA256: sha256Hex([]byte("x")), Name: "x"}},
	} {
		if code, _ := reuseAs(t, s, "a@example.com", files); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
}

// TestPostAttachments_IndexesTheBytesReceived: the index is keyed by the hash
// of what the browser sent, computed by the server.
func TestPostAttachments_IndexesTheBytesReceived(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	const user = "a@example.com"
	content := []byte("hello")
	att := uploadAs(t, s, user, "h.txt", content)
	root := userUploadsRoot(s.cfg.EmailAttachmentDir, user)
	src, e, ok := lookupUploadContent(root, sha256Hex(content), "h.txt", int64(len(content)))
	if !ok || filepath.ToSlash(src) != att.Path || e.Size != int64(len(content)) {
		t.Fatalf("lookup = %q %#v %v; want %q", src, e, ok, att.Path)
	}
}

// TestAttachmentReuse_ProcessingModeMustMatch: bytes stored as sent are never
// reused for a .xlsx name (which would skip sanitizeXLSX), and a sanitized
// .xlsx copy is never reused for any other name (Codex review on #2316).
func TestAttachmentReuse_ProcessingModeMustMatch(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	const user = "a@example.com"
	content := []byte("PK not really a workbook")
	uploadAs(t, s, user, "book.zip", content)
	_, got := reuseAs(t, s, user, []reuseFileRequest{
		{SHA256: sha256Hex(content), Name: "book.xlsx", Size: int64(len(content))},
		{SHA256: sha256Hex(content), Name: "book.ZIP", Size: int64(len(content))},
	})
	if got[0] != nil {
		t.Errorf("raw copy reused for an .xlsx name: %#v", got[0])
	}
	if got[1] == nil {
		t.Error("raw copy not reused for another raw name")
	}
	if m := uploadMode("Report.XLSX"); m != "xlsx" {
		t.Errorf("uploadMode(.XLSX) = %q", m)
	}
}

// TestAttachmentReuse_TakesTheMIMEStatedNow: a reused attachment carries the
// MIME the browser states for this send, as a fresh upload would (Codex
// review on #2316): PNG bytes first sent as image.bin come back as image/png.
func TestAttachmentReuse_TakesTheMIMEStatedNow(t *testing.T) {
	t.Parallel()
	s := attachmentServerFixture(t, 1<<20)
	const user = "a@example.com"
	content := []byte("\x89PNG not really")
	uploadAs(t, s, user, "image.bin", content)
	_, got := reuseAs(t, s, user, []reuseFileRequest{{SHA256: sha256Hex(content), Name: "image.png", Size: int64(len(content)), MIME: "image/png"}})
	if got[0] == nil || got[0].MIME != "image/png" {
		t.Fatalf("reuse = %#v, want MIME image/png", got[0])
	}
	if code, _ := reuseAs(t, s, user, []reuseFileRequest{{SHA256: sha256Hex(content), Name: "x", Size: 1, MIME: "a\nb"}}); code != http.StatusBadRequest {
		t.Errorf("MIME with a newline: status %d, want 400", code)
	}
}
