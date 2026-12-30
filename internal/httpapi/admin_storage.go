// Admin storage management — operator-facing disk visibility + cleanup.
//
// GET  /admin/storage          — byte accounting for the chat-data trees
//                                (attachment uploads, orchestrator temp
//                                uploads, per-conversation workspaces),
//                                host-disk headroom, conversation counts,
//                                and the largest workspaces with owner/
//                                pinned context.
// POST /admin/storage/cleanup  — reclaim disk now: delete old unpinned
//                                conversations (same protections as the
//                                TTL sweep — pinned/archived/shared/
//                                project chats are never touched), sweep
//                                aged uploads + temp files, and remove
//                                orphaned workspace dirs.
//
// Both are admin-gated at route registration. The GET walks the data
// trees on every call; on the single-box deployments fleet targets these
// trees are tens of GB at most, so a request-time walk beats maintaining
// a byte ledger.

package httpapi

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/diskguard"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// storageCleanupDefaultDays is the idle cutoff the panel pre-fills: old
// enough that nobody is likely mid-thought, comfortably past the default
// 14-day TTL (which, being turn-triggered historically, may not have run).
const storageCleanupDefaultDays = 30

type storageTreeStats struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

type storageWorkspaceRow struct {
	ConversationID string `json:"conversation_id"`
	Bytes          int64  `json:"bytes"`
	// Title/UserEmail empty + Orphaned true when no live conversation row
	// matches the directory (it will be removed by the next orphan sweep).
	Title     string `json:"title,omitempty"`
	UserEmail string `json:"user_email,omitempty"`
	Pinned    bool   `json:"pinned"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	Orphaned  bool   `json:"orphaned"`
}

type storageResponse struct {
	// Host-disk numbers for the filesystem holding DataDir. Zero values
	// when statfs fails (non-fatal — the tree numbers still render).
	DiskTotalBytes     int64 `json:"disk_total_bytes"`
	DiskAvailableBytes int64 `json:"disk_available_bytes"`

	Uploads     storageTreeStats `json:"uploads"`
	TempUploads storageTreeStats `json:"temp_uploads"`
	Workspaces  storageTreeStats `json:"workspaces"`

	ConversationsTotal     int `json:"conversations_total"`
	ConversationsPinned    int `json:"conversations_pinned"`
	ConversationsProtected int `json:"conversations_protected"`
	// ReclaimableConversations counts what a cleanup at DefaultDays would
	// delete, so the panel can say "cleanup would remove N chats" before
	// the operator commits.
	ReclaimableConversations int `json:"reclaimable_conversations"`
	DefaultDays              int `json:"default_days"`

	LargestWorkspaces []storageWorkspaceRow `json:"largest_workspaces"`

	// UploadReferences is how far the record of which chats use which
	// uploads has got (store.BackfillMessageUploads, after an upgrade). Until
	// it is complete no upload is removed, by the hourly pass or by a
	// cleanup, and the panel says so. Absent when it cannot be read.
	UploadReferences *store.MessageUploadsBackfill `json:"upload_references,omitempty"`
}

func (s *Server) handleAdminStorage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx := r.Context()
	resp := storageResponse{DefaultDays: storageCleanupDefaultDays}
	resp.Uploads = duTree(ctx, filepath.Join(s.cfg.EmailAttachmentDir, store.AttachmentUploadsDir))
	resp.TempUploads = duUploadsTree(ctx, filepath.Join(s.cfg.DataDir, "temp_uploads"))

	// One walk of the workspace tree, not two: the total and the per-conversation
	// rows come from the same pass, so opening the panel no longer sizes every
	// workspace twice.
	workspaceRoot := tools.WorkspaceDirForConversation("")
	resp.Workspaces, resp.LargestWorkspaces = s.workspaceUsage(r, workspaceRoot, 10)
	if stashStats := duTree(ctx, filepath.Join(s.cfg.EmailAttachmentDir, store.AttachmentPrivateStashDir)); stashStats.Bytes > 0 || stashStats.Files > 0 {
		resp.Workspaces.Bytes += stashStats.Bytes
		resp.Workspaces.Files += stashStats.Files
	}

	if total, avail, err := diskUsage(s.cfg.DataDir); err == nil {
		resp.DiskTotalBytes = total
		resp.DiskAvailableBytes = avail
	}

	if state, err := s.store.MessageUploadsBackfillState(ctx); err != nil {
		logging.From(ctx).Error("admin storage: upload reference state failed", "err", err)
	} else {
		resp.UploadReferences = &state
	}

	cutoff := time.Now().AddDate(0, 0, -storageCleanupDefaultDays)
	if stats, err := s.store.StorageConversationStats(r.Context(), cutoff); err != nil {
		logging.From(ctx).Error("admin storage: conversation stats failed", "err", err)
	} else {
		resp.ConversationsTotal = stats.Total
		resp.ConversationsPinned = stats.Pinned
		resp.ConversationsProtected = stats.Protected
		resp.ReclaimableConversations = stats.ReclaimableAtCutoff
	}

	writeJSON(w, r, resp)
}

// maxStorageCleanupDays is the largest cutoff a storage cleanup accepts:
// 100 years, which spares everything a deployment can hold. The bound is
// what keeps the cutoff a real age: past 106751 days, days*24h overflows
// time.Duration, wraps negative or tiny, and the "older than" line lands
// in the future or minutes ago, so the cleanup would delete recent work.
// The web form (StoragePanel.tsx) uses the same number.
const maxStorageCleanupDays = 36500

type storageCleanupRequest struct {
	// OlderThanDays is the idle cutoff for both the conversation delete and
	// the file sweeps. Required, 1 to maxStorageCleanupDays: there is no
	// "wipe everything right now" setting, recent work is always spared.
	OlderThanDays int `json:"older_than_days"`
	// DeleteConversations removes unpinned/unarchived/unshared/non-project
	// conversations idle past the cutoff (and then their workspace dirs).
	DeleteConversations bool `json:"delete_conversations"`
	// SweepFiles removes attachment uploads + orchestrator temp files older
	// than the cutoff.
	SweepFiles bool `json:"sweep_files"`
}

type storageCleanupResponse struct {
	DeletedConversations int `json:"deleted_conversations"`
	RemovedUploadFiles   int `json:"removed_upload_files"`
	RemovedTempFiles     int `json:"removed_temp_files"`
	RemovedWorkspaces    int `json:"removed_workspaces"`
	// RemovedDownloadFiles counts recorded downloads the download retention
	// sweep removed (FLEET_DOWNLOAD_RETENTION_DAYS; always 0 while it is off).
	RemovedDownloadFiles   int   `json:"removed_download_files"`
	BytesFreed             int64 `json:"bytes_freed"`
	RemainingUploadsBytes  int64 `json:"remaining_uploads_bytes"`
	RemainingTempBytes     int64 `json:"remaining_temp_bytes"`
	RemainingWorkspaceByte int64 `json:"remaining_workspaces_bytes"`
}

func (s *Server) handleAdminStorageCleanup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req storageCleanupRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.OlderThanDays < 1 || req.OlderThanDays > maxStorageCleanupDays {
		http.Error(w, fmt.Sprintf("older_than_days must be between 1 and %d", maxStorageCleanupDays), http.StatusBadRequest)
		return
	}
	if !req.DeleteConversations && !req.SweepFiles {
		http.Error(w, "nothing to do: enable delete_conversations and/or sweep_files", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	uploadsDir := filepath.Join(s.cfg.EmailAttachmentDir, store.AttachmentUploadsDir)
	stashDir := filepath.Join(s.cfg.EmailAttachmentDir, store.AttachmentPrivateStashDir)
	tempDir := filepath.Join(s.cfg.DataDir, "temp_uploads")
	workspaceRoot := tools.WorkspaceDirForConversation("")
	before := duTree(ctx, uploadsDir).Bytes + duUploadsTree(ctx, tempDir).Bytes + duTree(ctx, workspaceRoot).Bytes + duTree(ctx, stashDir).Bytes

	var resp storageCleanupResponse
	age := time.Duration(req.OlderThanDays) * 24 * time.Hour

	if req.DeleteConversations {
		n, err := s.store.DeleteUnpinnedOlderThan(r.Context(), time.Now().Add(-age))
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		resp.DeletedConversations = n
	}

	// Reap orphan conversation workspaces and finished task / mcp-run workspaces.
	removed, err := s.store.SweepOrphanWorkspaces(r.Context(), workspaceRoot)
	if err != nil {
		logging.From(ctx).Error("admin storage cleanup: workspace sweep failed", "err", err)
	}
	s.sweepOrphanPrivateWorkspaceStashes(r.Context(), true)
	resp.RemovedWorkspaces += removed

	if s.sweepTaskWorkspaces != nil {
		taskRemoved, terr := s.sweepTaskWorkspaces(r.Context(), workspaceRoot, age)
		if terr != nil {
			logging.From(ctx).Error("admin storage cleanup: task workspace sweep failed", "err", terr)
		}
		resp.RemovedWorkspaces += taskRemoved
	}

	if req.SweepFiles {
		// The operator's cutoff applies to uploads nothing uses any more: an
		// upload a chat that still exists refers to stays, however old.
		// A partial failure still counts what WAS removed.
		n, err := store.SweepAttachments(uploadsDir, age, store.AttachmentKeeper(ctx, s.store, s.cfg.EmailAttachmentDir))
		if err != nil {
			logging.From(ctx).Error("admin storage cleanup: attachment sweep failed", "err", err)
		}
		resp.RemovedUploadFiles = n
		// The hourly download retention sweep, run now, on its OWN window
		// (FLEET_DOWNLOAD_RETENTION_DAYS) and not the operator's cutoff: it
		// removes files from chats and jobs that are kept, so it stays off
		// here whenever it is off there.
		resp.RemovedDownloadFiles = s.sweepWorkspaceDownloads(ctx, workspaceRoot).RemovedFiles
		// The scheduler's sweep, with the operator's cutoff as its window:
		// the input files of kept jobs stay, and an upload goes with its
		// sidecars, which (like the panel's totals) are not counted.
		if s.tempUploadSweeper != nil {
			resp.RemovedTempFiles = s.tempUploadSweeper(ctx, tempDir, age)
		}
	}

	resp.RemainingUploadsBytes = duTree(ctx, uploadsDir).Bytes
	resp.RemainingTempBytes = duUploadsTree(ctx, tempDir).Bytes
	resp.RemainingWorkspaceByte = duTree(ctx, workspaceRoot).Bytes + duTree(ctx, stashDir).Bytes
	if freed := before - (resp.RemainingUploadsBytes + resp.RemainingTempBytes + resp.RemainingWorkspaceByte); freed > 0 {
		resp.BytesFreed = freed
	}

	logging.From(ctx).Info("admin storage cleanup: done", "deleted_conversations", resp.DeletedConversations, "removed_workspaces", resp.RemovedWorkspaces, "removed_upload_files", resp.RemovedUploadFiles, "removed_temp_files", resp.RemovedTempFiles, "removed_download_files", resp.RemovedDownloadFiles, "bytes_freed", resp.BytesFreed)
	writeJSON(w, r, resp)
}

// workspaceUsage sizes the per-conversation workspace tree in ONE pass and
// returns both the whole-tree total and the top n directories by bytes,
// enriched with conversation title/owner/pinned so the operator knows what they
// are looking at before cleaning up.
//
// Returning both from one walk is the point: the panel previously walked the
// tree once for the total and then again, directory by directory, for the rows.
func (s *Server) workspaceUsage(r *http.Request, root string, n int) (storageTreeStats, []storageWorkspaceRow) {
	ctx := r.Context()
	total := storageTreeStats{Path: root}
	entries, err := os.ReadDir(root)
	if err != nil {
		return total, nil
	}
	rows := make([]storageWorkspaceRow, 0, len(entries))
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		if !e.IsDir() {
			// Loose files at the root still count toward the tree total even
			// though they are not a conversation workspace.
			if info, statErr := e.Info(); statErr == nil && info.Mode().IsRegular() {
				total.Bytes += info.Size()
				total.Files++
			}
			continue
		}
		sub := duWorkspaceDir(ctx, root, e.Name())
		total.Bytes += sub.Bytes
		total.Files += sub.Files
		// Only conversation workspace directories (UUID-named) belong in the
		// per-conversation LargestWorkspaces breakdown; system subdirectories
		// such as "tasks", "mcp-runs", "mcp-shared", and "shared" still count
		// toward total.Bytes/total.Files but are never conversation IDs.
		if sub.Bytes == 0 || !store.LooksLikeConversationID(e.Name()) {
			continue
		}
		rows = append(rows, storageWorkspaceRow{ConversationID: e.Name(), Bytes: sub.Bytes})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Bytes > rows[j].Bytes })
	if len(rows) > n {
		rows = rows[:n]
	}

	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].ConversationID
	}
	meta, err := s.store.ConversationStorageMetaByIDs(ctx, ids)
	if err != nil {
		logging.From(ctx).Error("admin storage: workspace meta failed", "err", err)
		return total, rows
	}
	for i := range rows {
		if m, ok := meta[rows[i].ConversationID]; ok {
			rows[i].Title = m.Title
			rows[i].UserEmail = m.UserEmail
			rows[i].Pinned = m.Pinned
			rows[i].UpdatedAt = m.UpdatedAt
		} else {
			rows[i].Orphaned = true
		}
	}
	return total, rows
}

// diskUsage returns total/available bytes for the filesystem holding path.
// Delegates to diskguard.Usage so the admin panel, the Prometheus gauges and
// the backpressure decision all read the same number the same way — three
// copies of this statfs used to live in three packages, free to drift.
//
// A statfs on the DATA DIR, not "/", so the numbers reflect the mount the
// uploads actually fill.
func diskUsage(path string) (total, available int64, err error) {
	t, a, err := diskguard.Usage(path)
	if err != nil {
		return 0, 0, err
	}
	return int64(t), int64(a), nil //nolint:gosec // G115: single-box disk sizes fit int64
}

// duTree walks a directory tree summing regular-file sizes. Missing dirs
// are zero, not errors — fresh boxes haven't created these trees yet.
//
// ctx-aware: these walks run inside an HTTP handler over trees that can hold
// tens of thousands of files, so a client that has already given up (or a
// shutdown) must stop the walk rather than pin a request goroutine to the end
// of it. A cancelled walk returns the partial total, which is the right answer
// for a display that is about to be discarded anyway.
func duTree(ctx context.Context, dir string) storageTreeStats {
	return walkTree(ctx, dir, false)
}

// duUploadsTree is duTree for the temp_uploads staging tree, leaving out its
// dot-directories: they hold per-upload bookkeeping (".checksums", ".uploaders"
// sidecars), not uploads, so they are neither counted as files nor sized.
func duUploadsTree(ctx context.Context, dir string) storageTreeStats {
	return walkTree(ctx, dir, true)
}

// walkTree is duTree's walk; skipDotDirs leaves out every directory below dir
// whose name starts with a dot.
func walkTree(ctx context.Context, dir string, skipDotDirs bool) storageTreeStats {
	out := storageTreeStats{Path: dir}
	walk := out.countingWalk(ctx)
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if skipDotDirs && err == nil && d.IsDir() && path != dir && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		return walk(path, d, err)
	})
	return out
}

// duWorkspaceDir is duTree for one directory directly under the workspace
// root (a conversation's, or tasks/, shared/, …). A sandbox can replace any of
// them with a symbolic link, so the directory is opened without following
// one (a link counts as nothing, and the opener logs it) and the walk goes
// through that open directory (tools.WalkNoFollow: no link descended, names
// that are not UTF-8 counted too).
func duWorkspaceDir(ctx context.Context, root, name string) storageTreeStats {
	out := storageTreeStats{Path: filepath.Join(root, name)}
	dir, err := tools.OpenWorkspaceDir(ctx, root, out.Path)
	if err != nil {
		return out
	}
	defer dir.Close()
	walk := out.countingWalk(ctx)
	_ = tools.WalkNoFollow(dir.Root, func(rel string, d fs.DirEntry, _ *os.Root, err error) error {
		return walk(rel, d, err)
	})
	return out
}

// countingWalk returns the walk function duTree and duWorkspaceDir share: it
// adds every regular file's size to out and stops when ctx is done.
func (out *storageTreeStats) countingWalk(ctx context.Context) fs.WalkDirFunc {
	// Checking ctx on every entry would cost an atomic load per file; every
	// few hundred entries bounds the overrun to microseconds of work.
	const ctxCheckEvery = 256
	seen := 0
	return func(_ string, d fs.DirEntry, err error) error {
		seen++
		if seen%ctxCheckEvery == 0 && ctx.Err() != nil {
			return filepath.SkipAll
		}
		if err != nil {
			return nil //nolint:nilerr // per-entry errors (vanished file, perms) must not abort the accounting walk
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			out.Bytes += info.Size()
			out.Files++
		}
		return nil
	}
}
