package httpapi

import (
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
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// recordedDownload writes a file into a conversation's workspace folder and
// records it as a Fast.io download, with the folder left untouched for hours
// (past the sweep's grace).
func recordedDownload(t *testing.T, srv *Server, root, convID, name, body string) string {
	t.Helper()
	folder := filepath.Join(root, convID)
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(folder, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	if err := srv.store.DownloadLedger(store.ConversationDownloadScope(convID)).Record(context.Background(), tools.DownloadRecord{
		RelPath: name, SizeBytes: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), SourceClass: tools.DownloadSourceFastIO,
	}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(folder, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

// The hourly pass expires recorded downloads only when an operator set
// FLEET_DOWNLOAD_RETENTION_DAYS; the opportunistic post-turn pass never does;
// and the admin cleanup reports what the same sweep removed.
func TestMaintenanceExpiresRecordedDownloadsOnlyWhenConfigured(t *testing.T) {
	srv, st, raw, _ := maintenanceUploadsFixture(t)
	ctx := context.Background()
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)

	const user = "owner@example.com"
	seedUser(t, st, user)
	conv, err := st.CreateConversation(ctx, user, "Weekly report", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	// A pinned chat never expires as a conversation; its old downloads are
	// exactly what the sweep is for.
	if err := st.SetPinned(ctx, user, conv.ID, true); err != nil {
		t.Fatal(err)
	}
	age := func() {
		t.Helper()
		if _, err := raw.Exec(`UPDATE workspace_downloads SET last_used_at = $1`, time.Now().Add(-30*24*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	report := recordedDownload(t, srv, root, conv.ID, "report__1a2b3c4d.csv", "day,spend\n1,2\n")
	age()

	// Off by default: the hourly pass removes nothing.
	srv.RunMaintenance(ctx)
	if !exists(t, report) {
		t.Fatal("with FLEET_DOWNLOAD_RETENTION_DAYS unset the hourly pass removed a download")
	}

	srv.cfg.DownloadRetentionDays = 14
	// The post-turn pass is the same pass minus the hourly-only steps.
	srv.maintenancePass(ctx, false)
	if !exists(t, report) {
		t.Fatal("the post-turn pass must not run the download sweep")
	}
	srv.RunMaintenance(ctx)
	if exists(t, report) {
		t.Fatal("the hourly pass kept an old recorded Fast.io download with retention on")
	}
	if n, err := st.CountWorkspaceDownloads(ctx); err != nil || n != 0 {
		t.Fatalf("records left = %d (%v)", n, err)
	}

	// "Clean up now" runs the same sweep on the configured window, and says
	// how many files it removed.
	second := recordedDownload(t, srv, root, conv.ID, "report__5e6f7a8b.csv", "day,spend\n3,4\n")
	age()
	cleanup := func() storageCleanupResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/admin/storage/cleanup",
			strings.NewReader(`{"older_than_days":1,"sweep_files":true}`))
		srv.handleAdminStorageCleanup(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cleanup: %d %s", rec.Code, rec.Body.String())
		}
		var got storageCleanupResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	srv.cfg.DownloadRetentionDays = 0
	if got := cleanup(); got.RemovedDownloadFiles != 0 || !exists(t, second) {
		t.Fatalf("with retention off the admin cleanup must leave downloads alone: %+v", got)
	}
	srv.cfg.DownloadRetentionDays = 14
	if got := cleanup(); got.RemovedDownloadFiles != 1 || exists(t, second) {
		t.Fatalf("removed_download_files = %d, want 1", got.RemovedDownloadFiles)
	}
}

// The sweep's "is work running here" question: a conversation with a turn in
// flight, a job with a run at work. A lookup that fails reads as busy.
func TestDownloadScopeBusy(t *testing.T) {
	running, failing := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	srv := &Server{
		cfg: &config.Config{DownloadRetentionDays: 14},
		inflight: map[string]inflightEntry{
			"conv-running":  {},
			"conv-finished": {finishedAt: time.Now()},
		},
		taskLineageRunning: func(_ context.Context, lineage string) (bool, error) {
			if lineage == failing {
				return false, context.DeadlineExceeded
			}
			return lineage == running, nil
		},
	}
	ctx := context.Background()
	for scope, want := range map[string]bool{
		"conv-running":                   true,
		"conv-finished":                  false,
		"conv-idle":                      false,
		store.TaskDownloadScope(running): true,
		store.TaskDownloadScope(failing): true,
		store.TaskDownloadScope("33333333-3333-4333-8333-333333333333"): false,
	} {
		if got := srv.downloadScopeBusy(ctx, scope); got != want {
			t.Errorf("downloadScopeBusy(%q) = %v, want %v", scope, got, want)
		}
	}
	if srv.downloadRetention().Busy == nil {
		t.Error("the sweep's policy must carry the busy check")
	}
}
