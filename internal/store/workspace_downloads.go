package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/reclaim"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The download record (chat.workspace_downloads, migration 0219; ADR-0125):
// one row per file download_url saved into a chat's or a job's workspace
// folder. download_url reads it to find an earlier copy of the same content
// (tools.DownloadLedger), and SweepWorkspaceDownloads reads it to remove
// recorded downloads that can be fetched again once they are old.
//
// The rows are written only here, from the host process. Nothing a sandbox
// writes into its folder is read as a record, so a file is never removed
// because of something a run wrote; and a row is still treated as a claim to
// verify, not as authority: every path is re-checked and the file is hashed
// before it is removed.

// workspaceTasksScopePrefix starts the scope of a job folder,
// <workspace root>/tasks/<lineage> (tools.TaskWorkspaceDir).
const workspaceTasksScopePrefix = tools.TaskWorkspacesDirName + "/"

// maxDownloadRelPath bounds a recorded path. Linux refuses a longer path
// anyway; the bound keeps a pathological record out of the table.
const maxDownloadRelPath = 4096

// ConversationDownloadScope is the download-record scope of a conversation's
// workspace folder, <workspace root>/<conversation id>.
func ConversationDownloadScope(conversationID string) string { return conversationID }

// TaskDownloadScope is the download-record scope of a job's workspace
// folder, <workspace root>/tasks/<lineage>.
func TaskDownloadScope(lineage string) string { return workspaceTasksScopePrefix + lineage }

// validDownloadScope reports whether scope names a folder a download record
// may belong to: a UUID-named directory directly under the workspace root (a
// conversation's), or tasks/<UUID> (a job's). Everything else under the root
// (mcp-runs, the shared library, worktrees, anything put there by hand) is
// never a scope.
func validDownloadScope(scope string) bool {
	if lineage, ok := strings.CutPrefix(scope, workspaceTasksScopePrefix); ok {
		return looksLikeConversationID(lineage)
	}
	return looksLikeConversationID(scope)
}

// validDownloadRelPath reports whether rel can name a file inside a scope
// folder: a clean, relative, forward-slash path with no "." or ".."
// component. It is checked when a record is written AND when one is read
// back for removal, so a row that somehow held "../x" or an absolute path
// could not reach outside the folder (the removal also goes through an
// os.Root opened on the folder, which refuses that on its own).
func validDownloadRelPath(rel string) bool {
	if rel == "" || len(rel) > maxDownloadRelPath || strings.ContainsAny(rel, "\\\x00") {
		return false
	}
	if path.IsAbs(rel) || path.Clean(rel) != rel {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return filepath.IsLocal(filepath.FromSlash(rel))
}

func validSHA256Hex(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// scopedDownloadLedger is tools.DownloadLedger over the rows of one scope.
type scopedDownloadLedger struct {
	s     *Store
	scope string
}

// DownloadLedger returns the download record of one workspace folder
// (ConversationDownloadScope / TaskDownloadScope) for download_url, or nil
// for a scope that cannot name such a folder: the tool then records nothing.
func (s *Store) DownloadLedger(scope string) tools.DownloadLedger {
	if s == nil || !validDownloadScope(scope) {
		return nil
	}
	return scopedDownloadLedger{s: s, scope: scope}
}

// SameContent lists the recorded files directly in relDir whose recorded
// content matches, and marks them used now, in one statement. The mark is what
// keeps the retention sweep off a file a download is about to reuse: the
// sweep removes a file only while holding its row with the last use still
// before the cutoff (expireDownload), so whichever of the two comes first,
// the other sees it.
func (l scopedDownloadLedger) SameContent(ctx context.Context, relDir, sha256Hex string, size int64) ([]string, error) {
	rows, err := l.s.db.QueryContext(ctx, `
		UPDATE workspace_downloads SET last_used_at = $5
		 WHERE scope = $1 AND dir = $2 AND sha256 = $3 AND size_bytes = $4
		RETURNING rel_path`, l.scope, relDir, sha256Hex, size, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	slices.Sort(out)
	return out, rows.Err()
}

// Record writes the row of a file download_url saved, or refreshes the row
// of one it just verified identical to a new download: the file counts as
// used now, and its first saved time is kept while its content is the same.
// The source is kept too, except that a Fast.io download of the same bytes
// replaces a plain URL: the file is then known to be in Fast.io storage.
func (l scopedDownloadLedger) Record(ctx context.Context, rec tools.DownloadRecord) error {
	if !validDownloadRelPath(rec.RelPath) {
		return fmt.Errorf("download record: %q is not a path inside the folder", rec.RelPath)
	}
	if rec.SizeBytes < 0 || !validSHA256Hex(rec.SHA256) {
		return errors.New("download record: bad size or sha256")
	}
	if rec.SourceClass != tools.DownloadSourceFastIO && rec.SourceClass != tools.DownloadSourceURL {
		return fmt.Errorf("download record: unknown source class %q", rec.SourceClass)
	}
	now := time.Now().Unix()
	_, err := l.s.db.ExecContext(ctx, `
		INSERT INTO workspace_downloads
		       (scope, rel_path, dir, size_bytes, sha256, source_class, source_host, saved_at, last_used_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		ON CONFLICT (scope, rel_path) DO UPDATE SET
		       size_bytes   = EXCLUDED.size_bytes,
		       sha256       = EXCLUDED.sha256,
		       last_used_at = EXCLUDED.last_used_at,
		       saved_at     = CASE WHEN workspace_downloads.sha256 = EXCLUDED.sha256
		                            AND workspace_downloads.size_bytes = EXCLUDED.size_bytes
		                           THEN workspace_downloads.saved_at ELSE EXCLUDED.saved_at END,
		       source_class = CASE WHEN workspace_downloads.sha256 = EXCLUDED.sha256
		                            AND workspace_downloads.size_bytes = EXCLUDED.size_bytes
		                            AND EXCLUDED.source_class <> $9
		                           THEN workspace_downloads.source_class ELSE EXCLUDED.source_class END,
		       source_host  = CASE WHEN workspace_downloads.sha256 = EXCLUDED.sha256
		                            AND workspace_downloads.size_bytes = EXCLUDED.size_bytes
		                            AND EXCLUDED.source_class <> $9
		                           THEN workspace_downloads.source_host ELSE EXCLUDED.source_host END`,
		l.scope, rec.RelPath, path.Dir(rec.RelPath), rec.SizeBytes, rec.SHA256,
		rec.SourceClass, strings.ToLower(rec.SourceHost), now, tools.DownloadSourceFastIO)
	return err
}

// Forget drops the row of one file.
func (l scopedDownloadLedger) Forget(ctx context.Context, relPath string) error {
	_, err := l.s.db.ExecContext(ctx,
		`DELETE FROM workspace_downloads WHERE scope = $1 AND rel_path = $2`, l.scope, relPath)
	return err
}

// DownloadRetention is the policy SweepWorkspaceDownloads applies.
type DownloadRetention struct {
	// MaxAge is how long after its last use (the download that wrote it, or
	// the latest one found identical to it) a recorded download is kept.
	// Zero or negative removes nothing.
	MaxAge time.Duration
	// RefetchableHosts are the URL hosts an operator declared durable
	// archives (config.DownloadRefetchableHosts): "host" or "*.suffix",
	// lower-case. Downloads from any other host are never removed. Fast.io
	// handle downloads can always be fetched again.
	RefetchableHosts []string
	// Busy reports whether work is running in a scope's folder right now: a
	// chat turn for a conversation scope, a run of the job for a
	// tasks/<lineage> scope. The sweep removes nothing from a busy folder,
	// and asks again immediately before each removal. Nil means only the
	// modification-time grace protects a folder at work.
	Busy func(ctx context.Context, scope string) bool
}

// refetchable reports whether a record's source can serve the file again.
// An unknown class is not: the default is to keep.
func (p DownloadRetention) refetchable(class, host string) bool {
	switch class {
	case tools.DownloadSourceFastIO:
		return true
	case tools.DownloadSourceURL:
		return DownloadHostMatches(p.RefetchableHosts, host)
	}
	return false
}

// DownloadHostMatches reports whether host matches one of patterns: an exact
// host, or "*.suffix" for any host that ends in ".suffix" (the bare suffix
// itself does not match).
func DownloadHostMatches(patterns []string, host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	for _, p := range patterns {
		if suffix, ok := strings.CutPrefix(p, "*"); ok {
			if len(suffix) > 1 && suffix[0] == '.' && len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
				return true
			}
			continue
		}
		if p != "" && p == host {
			return true
		}
	}
	return false
}

// DownloadSweepResult is what one SweepWorkspaceDownloads pass did.
type DownloadSweepResult struct {
	// RemovedFiles and FreedBytes count the downloads removed from disk.
	RemovedFiles int
	FreedBytes   int64
	// ForgottenRecords counts rows dropped without removing anything: the
	// file or its folder was already gone, or the file no longer held the
	// recorded bytes.
	ForgottenRecords int
}

// downloadSweepBatch is how many rows one read of the expiry scan returns.
const downloadSweepBatch = 500

// SweepWorkspaceDownloads is the retention pass over the download record.
//
// It always drops the rows of folders that no longer exist (a deleted chat,
// a finished job's reclaimed folder), so the table follows the disk.
//
// With a positive MaxAge it then removes a file when ALL of these hold:
//
//   - a row records it, in a chat folder or a tasks/<lineage> folder;
//   - the row was last used more than MaxAge ago;
//   - its source can serve it again (DownloadRetention.refetchable);
//   - its folder, and the directory holding it, were not modified within
//     reclaim.Grace (the wait the other workspace sweeps give a live run);
//   - the path leads to a regular file through real directories only, with
//     no symbolic link at any component (tools.OpenNoFollow), inside a
//     folder opened without following a link (tools.OpenWorkspaceDir);
//   - the file still has the recorded size AND the recorded SHA-256, hashed
//     now. A file an agent edited, appended to or replaced is kept, and its
//     row dropped, whatever its timestamps say.
//
// A file with no row — anything an agent wrote, a connector's file, an
// upload — is never looked at. A row whose file is missing is dropped. The
// removal goes through the os.Root of the folder, so even a row holding a
// hostile path could not remove anything outside it.
//
// A missing workspace root (an unmounted volume) is "nothing to do": no row
// is dropped on the strength of a root that is not there.
func (s *Store) SweepWorkspaceDownloads(ctx context.Context, workspaceRoot string, policy DownloadRetention) (DownloadSweepResult, error) {
	var res DownloadSweepResult
	if s == nil || strings.TrimSpace(workspaceRoot) == "" {
		return res, nil
	}
	if info, err := os.Stat(workspaceRoot); err != nil || !info.IsDir() {
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("stat %s: %w", workspaceRoot, err)
	}
	// A root with nothing in it is what a volume that failed to mount looks
	// like (the mount point exists, the data does not): every folder would
	// seem gone. No row is dropped on the strength of that.
	if empty, err := dirIsEmpty(workspaceRoot); err != nil || empty {
		return res, err
	}
	var errs []error
	if err := s.forgetVanishedDownloadScopes(ctx, workspaceRoot, &res); err != nil {
		errs = append(errs, err)
	}
	if ctx.Err() == nil {
		if err := s.forgetMissingDownloads(ctx, workspaceRoot, &res); err != nil {
			errs = append(errs, err)
		}
	}
	if policy.MaxAge > 0 && ctx.Err() == nil {
		if err := s.expireWorkspaceDownloads(ctx, workspaceRoot, policy, &res); err != nil {
			errs = append(errs, err)
		}
	}
	return res, errors.Join(errs...)
}

// forgetVanishedDownloadScopes drops the rows of every scope whose folder
// does not exist (or cannot be a scope at all).
func (s *Store) forgetVanishedDownloadScopes(ctx context.Context, workspaceRoot string, res *DownloadSweepResult) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT scope FROM workspace_downloads`)
	if err != nil {
		return fmt.Errorf("list download scopes: %w", err)
	}
	var scopes []string
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			_ = rows.Close()
			return err
		}
		scopes = append(scopes, scope)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	for _, scope := range scopes {
		if ctx.Err() != nil {
			break
		}
		if validDownloadScope(scope) {
			if _, err := root.Lstat(filepath.FromSlash(scope)); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		n, err := s.forgetDownloadScope(ctx, scope)
		if err != nil {
			errs = append(errs, fmt.Errorf("forget download records of %s: %w", scope, err))
			continue
		}
		res.ForgottenRecords += n
	}
	return errors.Join(errs...)
}

// dirIsEmpty reports whether the directory at path has no entry.
func dirIsEmpty(path string) (bool, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return false, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer d.Close()
	_, err = d.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

// downloadMissingBatch is how many rows one pass checks for a file that is
// gone. The check resumes where the last pass stopped (an in-memory cursor,
// so a restart starts over), which walks the whole table over a few passes
// without any pass reading all of it.
const downloadMissingBatch = 2000

// forgetMissingDownloads drops rows whose file no longer exists, whatever
// the retention setting: an agent deletes what it downloaded, and with the
// sweep off nothing else would ever drop those rows. Only a plain "no such
// file" through real directories counts; a path that errors any other way
// (a link on the way, a permission) keeps its row. A row used within the
// grace is left for later, and the delete repeats the row's content and
// last use, so a record written again in the meantime stays.
func (s *Store) forgetMissingDownloads(ctx context.Context, workspaceRoot string, res *DownloadSweepResult) error {
	s.downloadMissingMu.Lock()
	afterScope, afterRel := s.downloadMissingAfter[0], s.downloadMissingAfter[1]
	s.downloadMissingMu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT scope, rel_path, sha256, last_used_at
		  FROM workspace_downloads
		 WHERE (scope, rel_path) > ($1, $2)
		 ORDER BY scope, rel_path
		 LIMIT $3`, afterScope, afterRel, downloadMissingBatch)
	if err != nil {
		return fmt.Errorf("read download records: %w", err)
	}
	type row struct {
		scope, rel, sha string
		used            int64
	}
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.scope, &r.rel, &r.sha, &r.used); err != nil {
			_ = rows.Close()
			return err
		}
		batch = append(batch, r)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	next := [2]string{}
	if len(batch) == downloadMissingBatch {
		next = [2]string{batch[len(batch)-1].scope, batch[len(batch)-1].rel}
	}
	s.downloadMissingMu.Lock()
	s.downloadMissingAfter = next
	s.downloadMissingMu.Unlock()

	root, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	recent := time.Now().Add(-reclaim.Grace).Unix()
	var errs []error
	for _, r := range batch {
		if ctx.Err() != nil {
			break
		}
		if r.used > recent || !validDownloadScope(r.scope) || !validDownloadRelPath(r.rel) {
			continue
		}
		if _, err := root.Lstat(filepath.Join(filepath.FromSlash(r.scope), filepath.FromSlash(r.rel))); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		// Gone because its folder is gone is the other pruner's business,
		// and a folder that cannot be read proves nothing.
		if info, err := root.Lstat(filepath.FromSlash(r.scope)); err != nil || !info.IsDir() {
			continue
		}
		del, err := s.db.ExecContext(ctx, `
			DELETE FROM workspace_downloads
			 WHERE scope = $1 AND rel_path = $2 AND sha256 = $3 AND last_used_at = $4`,
			r.scope, r.rel, r.sha, r.used)
		if err != nil {
			errs = append(errs, fmt.Errorf("drop download record %s/%s: %w", r.scope, r.rel, err))
			continue
		}
		if n, _ := del.RowsAffected(); n > 0 {
			res.ForgottenRecords++
		}
	}
	return errors.Join(errs...)
}

func (s *Store) forgetDownloadScope(ctx context.Context, scope string) (int, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM workspace_downloads WHERE scope = $1`, scope)
	if err != nil {
		return 0, err
	}
	n, err := r.RowsAffected()
	return int(n), err
}

// DownloadKeepMarker is the name of an entry at the top of a chat's or a
// job's folder that opts the whole folder out of download retention: while
// anything by that name exists there, the sweep removes nothing from the
// folder. A source can overwrite or delete what it served, so "can be
// fetched again" is a statement about the source, never a proof that these
// bytes still exist anywhere else; a job that needs its old snapshots says
// so with this marker. The sandbox can create it, and that is fine: it can
// only make the sweep keep more.
const DownloadKeepMarker = ".fleet-keep-downloads"

// downloadDirQuiet reports whether a directory was last modified more than
// the grace ago. Unlike reclaim.Settled, a time in the future is NOT quiet:
// that rule exists so a directory with a forged time cannot escape an orphan
// sweep, and here the cautious reading is the other one. A folder whose
// clock says "later" keeps its downloads.
func downloadDirQuiet(info fs.FileInfo, now time.Time) bool {
	return info.IsDir() && !info.ModTime().After(now.Add(-reclaim.Grace))
}

// taskScopeLock holds the reclaim.TaskDirs lock of a tasks/<lineage> scope,
// the one a scheduled run holds while it makes its job folder and the task
// workspace sweep holds while it removes one. A conversation scope has no
// such lock; the returned func is then a no-op.
func taskScopeLock(scope string) (unlock func()) {
	if lineage, ok := strings.CutPrefix(scope, workspaceTasksScopePrefix); ok {
		return reclaim.TaskDirs.Lock(reclaim.TaskWorkspaceKey(lineage))
	}
	return func() {}
}

// expiringDownload is one row of the expiry scan.
type expiringDownload struct {
	scope, rel, sha, class, host string
	size                         int64
}

// forgetExpiring drops the row of d unless a download used it since the scan
// read it (same content, last use still before the cutoff): a refreshed row
// describes a file that is in use again and stays.
func (s *Store) forgetExpiring(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, d expiringDownload, cutoff int64,
) (bool, error) {
	r, err := q.ExecContext(ctx, `
		DELETE FROM workspace_downloads
		 WHERE scope = $1 AND rel_path = $2 AND sha256 = $3 AND size_bytes = $4 AND last_used_at < $5`,
		d.scope, d.rel, d.sha, d.size, cutoff)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// expireWorkspaceDownloads walks the rows last used before the cutoff in
// (scope, rel_path) order, a batch at a time, and applies expireDownload to
// each one whose source can serve it again.
func (s *Store) expireWorkspaceDownloads(ctx context.Context, workspaceRoot string, policy DownloadRetention, res *DownloadSweepResult) error {
	cutoff := time.Now().Add(-policy.MaxAge).Unix()
	var errs []error
	var folder *downloadScopeDir
	defer func() { folder.close() }()
	afterScope, afterRel := "", ""
	for ctx.Err() == nil {
		batch, err := s.expiringDownloads(ctx, cutoff, afterScope, afterRel)
		if err != nil {
			errs = append(errs, fmt.Errorf("read expiring downloads: %w", err))
			break
		}
		for _, d := range batch {
			if ctx.Err() != nil {
				break
			}
			afterScope, afterRel = d.scope, d.rel
			if !policy.refetchable(d.class, d.host) {
				continue
			}
			if folder == nil || folder.scope != d.scope {
				folder.close()
				folder = openDownloadScopeDir(ctx, workspaceRoot, d.scope, policy.Busy)
			}
			if folder.skip {
				continue
			}
			outcome, freed, err := s.expireDownload(ctx, folder, d, cutoff)
			if err != nil {
				errs = append(errs, fmt.Errorf("download %s/%s: %w", d.scope, d.rel, err))
			}
			switch outcome {
			case downloadRemoved:
				// Its row went in the same transaction as the file.
				res.RemovedFiles++
				res.FreedBytes += freed
			case downloadStale:
				dropped, err := s.forgetExpiring(ctx, s.db, d, cutoff)
				if err != nil {
					errs = append(errs, fmt.Errorf("drop download record %s/%s: %w", d.scope, d.rel, err))
				} else if dropped {
					res.ForgottenRecords++
				}
			case downloadKept:
			}
		}
		if len(batch) < downloadSweepBatch {
			break
		}
	}
	return errors.Join(errs...)
}

func (s *Store) expiringDownloads(ctx context.Context, cutoff int64, afterScope, afterRel string) ([]expiringDownload, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT scope, rel_path, size_bytes, sha256, source_class, source_host
		  FROM workspace_downloads
		 WHERE last_used_at < $1 AND (scope, rel_path) > ($2, $3)
		 ORDER BY scope, rel_path
		 LIMIT $4`, cutoff, afterScope, afterRel, downloadSweepBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []expiringDownload
	for rows.Next() {
		var d expiringDownload
		if err := rows.Scan(&d.scope, &d.rel, &d.size, &d.sha, &d.class, &d.host); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// downloadScopeDir is one scope's folder, opened for the expiry pass. skip
// means its rows are left alone this pass: the folder is missing (the next
// pass drops its rows), is not a real directory, was modified within the
// grace, or its scope cannot name a folder.
type downloadScopeDir struct {
	scope string
	dir   *tools.WorkspaceDir
	skip  bool
	// settled remembers, per directory inside the folder, whether it was
	// quiet when this pass first looked at it. Removing a file modifies its
	// directory, so asking again would make the pass's own first removal
	// look like a run at work and leave every other file there for later.
	settled map[string]bool
	busy    func(context.Context, string) bool
}

// keepsDownloads reports whether the folder opts out of expiry now: anything
// named DownloadKeepMarker at its top, or a top that cannot be asked.
func (f *downloadScopeDir) keepsDownloads() bool {
	_, err := f.dir.Lstat(DownloadKeepMarker)
	return !errors.Is(err, fs.ErrNotExist)
}

// isBusy asks the policy whether work is running in this folder now.
func (f *downloadScopeDir) isBusy(ctx context.Context) bool {
	return f.busy != nil && f.busy(ctx, f.scope)
}

// parentSettled reports whether the directory at rel (inside the folder) had
// not been modified within the grace when this pass first looked at it.
func (f *downloadScopeDir) parentSettled(rel string) bool {
	if quiet, seen := f.settled[rel]; seen {
		return quiet
	}
	info, err := f.dir.Stat(rel)
	quiet := err == nil && downloadDirQuiet(info, time.Now())
	if f.settled == nil {
		f.settled = map[string]bool{}
	}
	f.settled[rel] = quiet
	return quiet
}

func (f *downloadScopeDir) close() {
	if f != nil && f.dir != nil {
		_ = f.dir.Close()
	}
}

func openDownloadScopeDir(ctx context.Context, workspaceRoot, scope string, busy func(context.Context, string) bool) *downloadScopeDir {
	f := &downloadScopeDir{scope: scope, skip: true, busy: busy}
	if !validDownloadScope(scope) || f.isBusy(ctx) {
		return f
	}
	// One name at a time below the root, refusing a symbolic link at each
	// level (a link is logged there): a folder swapped for a link is never
	// followed to wherever it points.
	dir, err := tools.OpenWorkspaceDir(ctx, workspaceRoot, filepath.Join(workspaceRoot, filepath.FromSlash(scope)))
	if err != nil {
		return f
	}
	info, err := dir.Stat(".")
	if err != nil || !downloadDirQuiet(info, time.Now()) {
		_ = dir.Close()
		return f
	}
	f.dir = dir
	if f.keepsDownloads() {
		_ = dir.Close()
		f.dir = nil
		return f
	}
	f.skip = false
	return f
}

type downloadOutcome int

const (
	// downloadKept: nothing changed; the row stays for a later pass.
	downloadKept downloadOutcome = iota
	// downloadStale: the row no longer describes a file to remove (missing,
	// edited, behind a link): drop the row, touch nothing.
	downloadStale
	// downloadRemoved: the file was removed.
	downloadRemoved
)

// expireDownload removes one recorded download if it still is exactly what
// was recorded. See SweepWorkspaceDownloads for the rules.
//
// The removal and the row's deletion are one transaction that first locks
// the row on the condition that its last use is still before the cutoff. A
// download_url call that is about to reuse the file marks the row used
// before it looks at the file (scopedDownloadLedger.SameContent): if it got
// there first the lock finds no row and the file stays; if the sweep got
// there first the call waits for the lock, finds the row gone, and saves a
// fresh copy.
func (s *Store) expireDownload(ctx context.Context, folder *downloadScopeDir, d expiringDownload, cutoff int64) (downloadOutcome, int64, error) {
	if !validDownloadRelPath(d.rel) {
		return downloadStale, 0, nil
	}
	rel := filepath.FromSlash(d.rel)
	f, info, err := tools.OpenNoFollow(folder.dir.Root, rel)
	if err != nil {
		if isTransientOpenError(err) {
			return downloadKept, 0, err
		}
		// Missing, a directory, a link at some component, or a file swapped
		// while it was opened: not the file download_url wrote any more.
		return downloadStale, 0, nil
	}
	defer f.Close()
	if info.Size() != d.size {
		return downloadStale, 0, nil
	}
	// The directory holding the file: a run that is writing beside it right
	// now modified it moments ago. Left for a later pass, like a new job
	// directory is by the workspace sweeps.
	if parent := filepath.Dir(rel); parent != "." && !folder.parentSettled(parent) {
		return downloadKept, 0, nil
	}
	sum, grew, err := hashOpenFile(ctx, f, d.size)
	if err != nil {
		return downloadKept, 0, err
	}
	if grew || sum != d.sha {
		return downloadStale, 0, nil
	}
	// What the descriptor that was hashed looks like now: the name must
	// still lead to exactly this, unchanged since before the hash.
	hashed, err := f.Stat()
	if err != nil || hashed.Size() != info.Size() || !hashed.ModTime().Equal(info.ModTime()) {
		return downloadKept, 0, nil
	}
	if beforeDownloadRemove != nil {
		beforeDownloadRemove(d.rel)
	}
	// A job folder's removal holds the lock a run holds while it sets the
	// folder up, and asks once more whether work is running in the folder: a
	// run's task row is live before it takes that lock.
	defer taskScopeLock(d.scope)()
	if folder.isBusy(ctx) || folder.keepsDownloads() {
		return downloadKept, 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return downloadKept, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var held int
	err = tx.QueryRowContext(ctx, `
		SELECT 1 FROM workspace_downloads
		 WHERE scope = $1 AND rel_path = $2 AND sha256 = $3 AND size_bytes = $4 AND last_used_at < $5
		   FOR UPDATE`, d.scope, d.rel, d.sha, d.size, cutoff).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		// Used again, or recorded anew, since the scan read it.
		return downloadKept, 0, nil
	}
	if err != nil {
		return downloadKept, 0, err
	}
	// The row goes first (inside the transaction, undone if the file stays),
	// so that nothing slow stands between the identity check and the unlink.
	if _, err := s.forgetExpiring(ctx, tx, d, cutoff); err != nil {
		return downloadKept, 0, err
	}
	if beforeDownloadUnlink != nil {
		beforeDownloadUnlink(d.rel)
	}
	// The opt-out is asked for once more, here, so that a marker created
	// while the pass is under way stops it at the very next file.
	if folder.keepsDownloads() {
		return downloadKept, 0, nil
	}
	// The name must still be the file that was hashed: a file moved into its
	// place since then is not removed in its stead. Two system calls apart.
	now, err := folder.dir.Lstat(rel)
	if err != nil || !os.SameFile(hashed, now) || now.Size() != hashed.Size() || !now.ModTime().Equal(hashed.ModTime()) {
		return downloadKept, 0, nil
	}
	if err := folder.dir.Remove(rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return downloadStale, 0, nil
		}
		return downloadKept, 0, err
	}
	// The file is gone. Should this commit fail, the row outlives it and a
	// later pass drops it as a record of a missing file.
	if err := tx.Commit(); err != nil {
		return downloadRemoved, info.Size(), err
	}
	return downloadRemoved, info.Size(), nil
}

// beforeDownloadRemove is a test seam run in expireDownload after the file
// was hashed and before its row is locked, its name checked again and the
// file removed; nil in production.
var beforeDownloadRemove func(rel string)

// beforeDownloadUnlink is a test seam run after the row was deleted inside
// the transaction and before the file's identity is checked the last time.
var beforeDownloadUnlink func(rel string)

// isTransientOpenError reports an open failure that says nothing about the
// file itself, so the row is kept and the error reported.
func isTransientOpenError(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// hashOpenFile returns the SHA-256 of the first size bytes of f, and whether
// f holds more than that. It never reads past size+1 bytes, so a file a
// sandbox keeps appending to cannot hold the pass: such a file has changed,
// and the caller keeps it. It gives up when ctx ends: a pass that runs out
// of time keeps the file for the next one.
func hashOpenFile(ctx context.Context, f *os.File, size int64) (sum string, grew bool, err error) {
	h := sha256.New()
	r := io.LimitReader(f, size+1)
	buf := make([]byte, 1<<20)
	var read int64
	for {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		n, err := r.Read(buf)
		read += int64(n)
		if read > size {
			return "", true, nil
		}
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(h.Sum(nil)), false, nil
		}
		if err != nil {
			return "", false, err
		}
	}
}

// CountWorkspaceDownloads returns how many download records exist (tests and
// diagnostics).
func (s *Store) CountWorkspaceDownloads(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM workspace_downloads`).Scan(&n)
	return n, err
}
