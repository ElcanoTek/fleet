package admincli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

// fakeDefinitionStore is an in-memory definitionStore for DB-free tests of the
// definition export/import CLI seam.
type fakeDefinitionStore struct {
	tasks   []*models.Task
	byName  map[string]*models.Task
	added   []*models.Task
	updated []*models.Task
}

func newFakeDefinitionStore(tasks ...*models.Task) *fakeDefinitionStore {
	f := &fakeDefinitionStore{byName: map[string]*models.Task{}}
	for _, t := range tasks {
		f.tasks = append(f.tasks, t)
		if t.Name != "" {
			f.byName[t.Name] = t
		}
	}
	return f
}

func (f *fakeDefinitionStore) ListTasksForExport(_ context.Context, _ []uuid.UUID, _ bool) ([]*models.Task, error) {
	return f.tasks, nil
}
func (f *fakeDefinitionStore) FindTaskIDsByName(_ context.Context, names []string) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	for _, n := range names {
		if t, ok := f.byName[n]; ok {
			out[n] = t.ID
		}
	}
	return out, nil
}
func (f *fakeDefinitionStore) GetTaskByName(_ context.Context, name string) (*models.Task, error) {
	if t, ok := f.byName[name]; ok {
		return t, nil
	}
	return nil, nil
}
func (f *fakeDefinitionStore) AddTaskWithContext(_ context.Context, t *models.Task) (*models.Task, error) {
	if t.ID == uuid.Nil {
		t.ID = uuid.New()
	}
	f.added = append(f.added, t)
	f.tasks = append(f.tasks, t)
	if t.Name != "" {
		f.byName[t.Name] = t
	}
	return t, nil
}

// ReplaceTaskDefinition mimics the storage seam's contract (#1104): editable
// (pending/scheduled) rows only, definition-only overlay via the SHARED
// models.OverlayTaskDefinition, dispatch state re-derived — so the DB-free CLI
// tests exercise the same refusal and overlay semantics as the real store.
func (f *fakeDefinitionStore) ReplaceTaskDefinition(_ context.Context, taskID uuid.UUID, tc models.TaskCreate) (*models.Task, error) {
	for _, ex := range f.tasks {
		if ex.ID != taskID {
			continue
		}
		if ex.Status != models.TaskStatusPending && ex.Status != models.TaskStatusScheduled {
			return nil, storage.ErrTaskNotEditable
		}
		if err := models.OverlayTaskDefinition(ex, tc); err != nil {
			return nil, err
		}
		ex.Status, ex.ScheduledFor = models.DeriveDispatchState(ex.TriggerType, ex.RunIf, ex.ScheduledFor)
		f.updated = append(f.updated, ex)
		if ex.Name != "" {
			f.byName[ex.Name] = ex
		}
		return ex, nil
	}
	return nil, sql.ErrNoRows
}

func TestExportTaskDefinitions_JSON(t *testing.T) {
	t.Parallel()

	orig := &models.Task{ID: uuid.New(), Name: "daily", Prompt: "do it", Recurrence: "0 9 * * *", Priority: 3}
	st := newFakeDefinitionStore(orig)
	var buf bytes.Buffer
	n, err := exportTaskDefinitions(context.Background(), st, &buf, "json", nil, false)
	if err != nil || n != 1 {
		t.Fatalf("export n=%d err=%v", n, err)
	}
	var env models.TaskExportEnvelope
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Version != models.TaskExportVersion || len(env.Tasks) != 1 {
		t.Fatalf("envelope = %+v", env)
	}
	if env.Tasks[0].Name != "daily" || env.Tasks[0].Recurrence != "0 9 * * *" {
		t.Errorf("record = %+v", env.Tasks[0])
	}
}

func TestExportTaskDefinitions_YAML(t *testing.T) {
	t.Parallel()

	orig := &models.Task{ID: uuid.New(), Name: "weekly", Prompt: "report", Recurrence: "0 9 * * MON"}
	st := newFakeDefinitionStore(orig)
	var buf bytes.Buffer
	if _, err := exportTaskDefinitions(context.Background(), st, &buf, "yaml", nil, false); err != nil {
		t.Fatalf("export yaml: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("name: weekly")) {
		t.Errorf("yaml missing name: %s", buf.String())
	}
}

func TestImportTaskDefinitions_CreateAndConflict(t *testing.T) {
	t.Parallel()

	env := models.TaskExportEnvelope{
		Version: models.TaskExportVersion,
		Tasks: []models.TaskExportRecord{
			{Name: "alpha", Prompt: "a", Recurrence: "0 9 * * *"},
			{Name: "beta", Prompt: "b", Recurrence: "0 10 * * *"},
		},
	}
	body, _ := json.Marshal(env)

	// Fresh store → both created.
	st := newFakeDefinitionStore()
	resp, err := importTaskDefinitions(context.Background(), st, bytes.NewReader(body), "", false, models.TaskImportConflictError)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if resp.Created != 2 || len(st.added) != 2 {
		t.Fatalf("resp = %+v, added = %d", resp, len(st.added))
	}

	// conflict=error → error when a name collides.
	st2 := newFakeDefinitionStore(&models.Task{ID: uuid.New(), Name: "alpha", Prompt: "old", Recurrence: "0 9 * * *"})
	if _, err := importTaskDefinitions(context.Background(), st2, bytes.NewReader(body), "", false, models.TaskImportConflictError); err == nil || err.Error() != "1 task already exists: alpha" {
		t.Fatalf("conflict=error should abort on collision with %q, got %v", "1 task already exists: alpha", err)
	}
	// Two collisions: the words agree with 2, and the names are listed in
	// order (QA #2102: "1 task(s) already exist").
	st2b := newFakeDefinitionStore(
		&models.Task{ID: uuid.New(), Name: "beta", Prompt: "old", Recurrence: "0 10 * * *"},
		&models.Task{ID: uuid.New(), Name: "alpha", Prompt: "old", Recurrence: "0 9 * * *"},
	)
	if _, err := importTaskDefinitions(context.Background(), st2b, bytes.NewReader(body), "", false, models.TaskImportConflictError); err == nil || err.Error() != "2 tasks already exist: alpha, beta" {
		t.Fatalf("conflict=error should abort on collisions with %q, got %v", "2 tasks already exist: alpha, beta", err)
	}

	// conflict=skip → alpha skipped, beta created.
	st3 := newFakeDefinitionStore(&models.Task{ID: uuid.New(), Name: "alpha", Prompt: "old", Recurrence: "0 9 * * *"})
	resp, err = importTaskDefinitions(context.Background(), st3, bytes.NewReader(body), "", false, models.TaskImportConflictSkip)
	if err != nil {
		t.Fatalf("skip: %v", err)
	}
	if resp.Created != 1 || resp.Skipped != 1 {
		t.Fatalf("skip resp = %+v", resp)
	}
	if st3.byName["alpha"].Prompt != "old" {
		t.Error("skip must not mutate alpha")
	}

	// conflict=replace → alpha replaced in place, beta created.
	st4 := newFakeDefinitionStore(&models.Task{ID: uuid.New(), Name: "alpha", Prompt: "old", Recurrence: "0 9 * * *", Status: models.TaskStatusScheduled, AttemptCount: 7})
	resp, err = importTaskDefinitions(context.Background(), st4, bytes.NewReader(body), "", false, models.TaskImportConflictReplace)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if resp.Replaced != 1 || resp.Created != 1 {
		t.Fatalf("replace resp = %+v", resp)
	}
	alpha := st4.byName["alpha"]
	if alpha.Prompt != "a" {
		t.Errorf("replace did not update alpha: %+v", alpha)
	}
	if alpha.AttemptCount != 7 {
		t.Errorf("replace clobbered runtime state: attempt=%d", alpha.AttemptCount)
	}
	// The dispatch state is re-derived from the record (#1104): the record has no
	// scheduled_for, so alpha is pending (immediately dispatchable) — exactly what
	// CLI-importing the record fresh would produce — and never left wedged as
	// scheduled with a NULL scheduled_for.
	if alpha.Status != models.TaskStatusPending || alpha.ScheduledFor != nil {
		t.Errorf("replace must re-derive dispatch state: status=%s scheduled_for=%v", alpha.Status, alpha.ScheduledFor)
	}

	// conflict=replace onto a LEASED task → refused per-record (#1104): the
	// definition write must never rewind a claimed run's status/lease into a
	// second execution.
	leased := &models.Task{ID: uuid.New(), Name: "alpha", Prompt: "old", Status: models.TaskStatusLeased, AttemptCount: 1}
	st6 := newFakeDefinitionStore(leased)
	resp, err = importTaskDefinitions(context.Background(), st6, bytes.NewReader(body), "", false, models.TaskImportConflictReplace)
	if err != nil {
		t.Fatalf("replace leased: %v", err)
	}
	if resp.Errors != 1 || resp.Replaced != 0 {
		t.Fatalf("replace leased resp = %+v, want the colliding record errored", resp)
	}
	if leased.Prompt != "old" || leased.Status != models.TaskStatusLeased {
		t.Errorf("refused replace must leave the leased task untouched: %+v", leased)
	}

	// dry_run → no writes, plan returned.
	st5 := newFakeDefinitionStore()
	resp, err = importTaskDefinitions(context.Background(), st5, bytes.NewReader(body), "", true, models.TaskImportConflictError)
	if err != nil {
		t.Fatalf("dry_run: %v", err)
	}
	if !resp.DryRun || resp.Created != 2 || len(st5.added) != 0 {
		t.Fatalf("dry_run resp = %+v, added = %d", resp, len(st5.added))
	}
}

func TestImportTaskDefinitions_RejectsUnknownVersion(t *testing.T) {
	t.Parallel()

	st := newFakeDefinitionStore()
	body := []byte(`{"version":"99","tasks":[]}`)
	if _, err := importTaskDefinitions(context.Background(), st, bytes.NewReader(body), "", false, models.TaskImportConflictError); err == nil {
		t.Fatal("expected unknown-version error")
	}
}

func TestImportTaskDefinitions_RejectsIntraBatchDupe(t *testing.T) {
	t.Parallel()

	st := newFakeDefinitionStore()
	env := models.TaskExportEnvelope{Version: models.TaskExportVersion, Tasks: []models.TaskExportRecord{
		{Name: "dup", Prompt: "a", Recurrence: "0 9 * * *"},
		{Name: "dup", Prompt: "b", Recurrence: "0 10 * * *"},
	}}
	body, _ := json.Marshal(env)
	if _, err := importTaskDefinitions(context.Background(), st, bytes.NewReader(body), "", false, models.TaskImportConflictSkip); err == nil {
		t.Fatal("expected intra-batch dupe error")
	}
}

// TestExportImportDefinitions_DB is the end-to-end proof against the real sched
// DB (gated on DATABASE_URL — the sched-suite convention; skips when absent).
func TestExportImportDefinitions_DB(t *testing.T) {
	database := fleetEnv(t).SchedDB(t)
	ctx := context.Background()

	st := storage.New()
	st.SetDatabase(database)

	// Seed a named recurring task.
	future := time.Now().Add(48 * time.Hour).UTC()
	seed := models.NewTask(models.TaskCreate{Name: "db-roundtrip", Prompt: "db def round-trip", Recurrence: "0 8 * * *", ScheduledFor: &future})
	seed.Status = models.TaskStatusScheduled
	if _, err := st.AddTaskWithContext(ctx, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Export to JSON.
	var buf bytes.Buffer
	if _, err := exportTaskDefinitions(ctx, st, &buf, "json", nil, false); err != nil {
		t.Fatalf("export: %v", err)
	}

	// Wipe, then import the export back.
	fleetdb.DeleteRows(t, database, "logs", "tasks", "core.users")
	resp, err := importTaskDefinitions(ctx, st, bytes.NewReader(buf.Bytes()), "", false, models.TaskImportConflictError)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if resp.Created != 1 {
		t.Fatalf("import created = %d, want 1", resp.Created)
	}
	got, err := st.GetTaskByName(ctx, "db-roundtrip")
	if err != nil || got == nil {
		t.Fatalf("reload: %v", got)
	}
	if got.Prompt != "db def round-trip" || got.Recurrence != "0 8 * * *" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	// Importing the SAME export again with conflict=error must 409-equivalent
	// (error) since the name now exists.
	if _, err := importTaskDefinitions(ctx, st, bytes.NewReader(buf.Bytes()), "", false, models.TaskImportConflictError); err == nil {
		t.Fatal("re-import with conflict=error should fail on collision")
	}
	// conflict=replace updates in place.
	resp, err = importTaskDefinitions(ctx, st, bytes.NewReader(buf.Bytes()), "", false, models.TaskImportConflictReplace)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if resp.Replaced != 1 {
		t.Fatalf("replace: Replaced = %d, want 1", resp.Replaced)
	}
	_ = strings.TrimSpace
}
