package tools

import (
	"context"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// The download ledger: what download_url saved into one chat's or one job's
// workspace folder (ADR-0125, docs/DOWNLOAD_URL.md).
//
// download_url names a file after the URL string it was asked for, and reuses
// an earlier file only under that name. A signed link is different on every
// request and a Fast.io link reaches the model as a fresh fleet-download://
// handle every time (download_url_handle.go), so a recurring job saved the
// same report again under a new name on every run. The ledger lets the tool
// find an earlier copy by content instead: it is asked for the files of one
// directory recorded with the body's SHA-256 and size, and the tool hashes
// such a file again, in the sandbox, before it reuses it. The record is the
// index, never the proof.
//
// The ledger is host-side state (a table, store.DownloadLedger): a sandbox
// mounts its folder read-write, so a record kept in the folder could be made
// to name any file. The same rows tell the maintenance pass which files it
// may remove once they can be fetched again (store.SweepWorkspaceDownloads).
//
// The seam lives here, like the other per-turn handlers, because the tools
// package sits below the store in the import graph. No ledger on the context
// (a unit test, `fleet task run`, a worktree run) means download_url behaves
// as it did before: nothing is recorded and only same-URL reuse applies.

// Source classes of a recorded download. The class and the host are what the
// retention policy reads to decide whether a file can be fetched again.
const (
	// DownloadSourceFastIO is a download through a fleet-download:// handle:
	// Fleet resolved it from a Fast.io connector answer, so the file is in
	// Fast.io storage and a later run can ask the connector for it again.
	DownloadSourceFastIO = "fastio"
	// DownloadSourceURL is any other URL. Its host is recorded so an operator
	// can name the hosts that are durable archives.
	DownloadSourceURL = "url"
)

// DownloadRecord is one file download_url saved, as the ledger keeps it.
type DownloadRecord struct {
	// RelPath is the file's path inside the ledger's folder, with forward
	// slashes and no "." or ".." component.
	RelPath     string
	SizeBytes   int64
	SHA256      string
	SourceClass string
	// SourceHost is the lower-cased host of the requested URL for
	// DownloadSourceURL, and empty for a Fast.io handle.
	SourceHost string
}

// DownloadLedger records the downloads of ONE workspace folder (a chat's, or
// a job's tasks/<lineage>). Paths are relative to that folder, with forward
// slashes.
type DownloadLedger interface {
	// SameContent returns the recorded files directly in relDir ("." for the
	// folder itself) whose recorded content has this SHA-256 and size, and
	// marks them used now, so retention does not remove one while the caller
	// is about to reuse it. The caller verifies a file before it trusts the
	// answer.
	SameContent(ctx context.Context, relDir, sha256Hex string, size int64) ([]string, error)
	// Record stores (or refreshes) the record of a file just saved or just
	// verified identical to a download.
	Record(ctx context.Context, rec DownloadRecord) error
	// Forget drops the record of a file that is gone or no longer holds the
	// recorded content.
	Forget(ctx context.Context, relPath string) error
}

type downloadLedgerKey struct{}

type downloadLedgerBinding struct {
	dir    string
	ledger DownloadLedger
}

// WithDownloadLedger attaches the ledger of the workspace folder at scopeDir
// (an absolute path; compared with download destinations, never opened) to
// ctx. A nil ledger or an empty scopeDir leaves ctx untouched.
func WithDownloadLedger(ctx context.Context, scopeDir string, ledger DownloadLedger) context.Context {
	if ledger == nil || strings.TrimSpace(scopeDir) == "" {
		return ctx
	}
	abs, err := filepath.Abs(scopeDir)
	if err != nil {
		return ctx
	}
	return context.WithValue(ctx, downloadLedgerKey{}, downloadLedgerBinding{dir: filepath.Clean(abs), ledger: ledger})
}

// DownloadLedgerDir returns the folder whose ledger ctx carries, or "" when it
// carries none.
func DownloadLedgerDir(ctx context.Context) string {
	b, _ := ctx.Value(downloadLedgerKey{}).(downloadLedgerBinding)
	return b.dir
}

// dirDownloadLedger is a ledger narrowed to one directory of its folder: the
// directory a download is landing in.
type dirDownloadLedger struct {
	ledger DownloadLedger
	relDir string // "." for the folder itself
}

// downloadLedgerAt returns the context's ledger narrowed to validDir (the
// validated destination directory), or nil when there is no ledger or the
// directory is outside the ledger's folder: a download somewhere else in the
// allowed directories is not recorded, so nothing there is ever reused by
// content or removed by retention.
func downloadLedgerAt(ctx context.Context, validDir string) *dirDownloadLedger {
	b, ok := ctx.Value(downloadLedgerKey{}).(downloadLedgerBinding)
	if !ok {
		return nil
	}
	rel, ok := relInside(b.dir, validDir)
	if !ok {
		// validDir comes out of ValidatePath with symlinks resolved; a
		// workspace root that is itself a symlink (operator configuration)
		// then differs from the folder path only by that prefix.
		resolved, err := filepath.EvalSymlinks(b.dir)
		if err != nil {
			return nil
		}
		if rel, ok = relInside(resolved, validDir); !ok {
			return nil
		}
	}
	return &dirDownloadLedger{ledger: b.ledger, relDir: filepath.ToSlash(rel)}
}

// relInside returns target relative to base when target is base or beneath it.
func relInside(base, target string) (string, bool) {
	rel, err := filepath.Rel(base, target)
	if err != nil || (rel != "." && !filepath.IsLocal(rel)) {
		return "", false
	}
	return rel, true
}

// downloadContentCandidates bounds how many recorded files one download
// hashes while looking for an identical copy. Records of one directory with
// one SHA-256 are copies of the same body, so more than a couple only exist
// when earlier ones were changed or removed.
const downloadContentCandidates = 4

// downloadLedgerTimeout bounds every call to the ledger. The ledger is a
// database, and a download worked before there was one: a database that
// stalls must cost a download a few seconds at most, never hang or fail it.
// A call that times out is treated like no ledger at all. A variable so
// tests can shorten it.
var downloadLedgerTimeout = 5 * time.Second

// isPlainFileName reports whether name is one path component that can name a
// file in a directory.
func isPlainFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`) && filepath.IsLocal(name)
}

// reuseByContent wraps a destination chooser: when next found no earlier
// download of the same URL to reuse, an identical file recorded in the same
// directory under any name is reused instead, so the new copy is discarded.
// The ledger only names candidates. Each one is hashed again through the
// sandbox, and one that is missing or no longer holds the recorded bytes has
// its record dropped, so the index never points at a deleted or edited file
// twice. A ledger or probe failure never fails the download: it lands under
// the name next picked. A nil ledger returns next unchanged.
func (l *dirDownloadLedger) reuseByContent(ctx context.Context, sb *sandbox.Sandbox, dir, validDir string, next func(string, int64) (streamTarget, error)) func(string, int64) (streamTarget, error) {
	if l == nil {
		return next
	}
	return func(sum string, size int64) (streamTarget, error) {
		// Asked before next looks at any file: the ledger marks the files it
		// names as used now, which is what keeps the retention sweep from
		// removing one of them (an earlier download of this same URL among
		// them) between the moment it is verified here and the result.
		lctx, cancel := context.WithTimeout(ctx, downloadLedgerTimeout)
		names, lerr := l.ledger.SameContent(lctx, l.relDir, sum, size)
		cancel()
		target, err := next(sum, size)
		if err != nil || target.Reuse {
			return target, err
		}
		if lerr != nil {
			logging.From(ctx).Warn("download_url: reading the download record failed; saving a new copy", "err", lerr)
			return target, nil
		}
		for i, rel := range names {
			if i == downloadContentCandidates {
				break
			}
			name := path.Base(rel)
			if !isPlainFileName(name) || path.Dir(rel) != l.relDir {
				continue
			}
			candidate := filepath.Join(validDir, name)
			exists, existing, perr := sandboxFileSHA256(ctx, sb, filepath.Join(dir, name), candidate, size)
			if perr != nil {
				continue
			}
			if exists && existing == sum {
				return streamTarget{Path: candidate, Reuse: true, ByContent: true}, nil
			}
			l.forget(ctx, name)
		}
		return target, nil
	}
}

// saved records the file a download ended on and returns the note for its
// result: empty unless an identical file under another name was reused. A
// Fast.io handle download (protected) is recorded as such, any other with the
// requested URL's host. A nil ledger records nothing.
func (l *dirDownloadLedger) saved(ctx context.Context, target streamTarget, size int64, sum string, protected bool, host string) string {
	if l == nil {
		return ""
	}
	sourceClass, sourceHost := DownloadSourceURL, strings.ToLower(host)
	if protected {
		sourceClass, sourceHost = DownloadSourceFastIO, ""
	}
	l.record(ctx, filepath.Base(target.Path), size, sum, sourceClass, sourceHost)
	if target.ByContent {
		return downloadReusedByContentNote
	}
	return ""
}

// record stores the record of name, a file in the ledger's directory that
// download_url just wrote or just verified identical to a download.
// Best-effort: a download that cannot be recorded still succeeded; the file
// is then simply never reused by content or expired.
func (l *dirDownloadLedger) record(ctx context.Context, name string, size int64, sum, sourceClass, sourceHost string) {
	if !isPlainFileName(name) {
		return
	}
	// The download's own context may be at its deadline; the record is one
	// short write and should not be lost to that. It gets a deadline of its
	// own instead.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), downloadLedgerTimeout)
	defer cancel()
	if err := l.ledger.Record(lctx, DownloadRecord{
		RelPath:     path.Join(l.relDir, name),
		SizeBytes:   size,
		SHA256:      sum,
		SourceClass: sourceClass,
		SourceHost:  sourceHost,
	}); err != nil {
		logging.From(ctx).Warn("download_url: recording the download failed", "err", err)
	}
}

func (l *dirDownloadLedger) forget(ctx context.Context, name string) {
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), downloadLedgerTimeout)
	defer cancel()
	if err := l.ledger.Forget(lctx, path.Join(l.relDir, name)); err != nil {
		logging.From(ctx).Warn("download_url: dropping a stale download record failed", "err", err)
	}
}
