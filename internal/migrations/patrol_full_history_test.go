package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMigration0227PatrolFullHistory: every existing patrol gets the default
// (off), and the down migration drops the column and keeps the patrols.
func TestMigration0227PatrolFullHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, before := migrationVersion(t, "_patrol_full_history")

	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}
	insert := func(id, extraCol, extraVal string) {
		mustExecSQL(t, db, `INSERT INTO sched.chat_schedules (id, conversation_id, user_email, title, prompt, cron_expr, timezone, status, next_run_at, created_at, updated_at`+extraCol+`)
			VALUES ('`+id+`', 'c1', 'a@example.com', 'Pacing', 'Check.', '0 9 * * *', 'UTC', 'active', 1, 1, 1`+extraVal+`)`)
	}
	insert("old", "", "")
	if err := migrations.UpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
	insert("new", ", full_history", ", TRUE")
	for id, want := range map[string]bool{"old": false, "new": true} {
		var got bool
		if err := db.QueryRow(`SELECT full_history FROM sched.chat_schedules WHERE id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s: full_history = %v, %v; want %v", id, got, err, want)
		}
	}

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	var cols, kept int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.columns
		WHERE column_name = 'full_history' AND table_schema = 'sched' AND table_name = 'chat_schedules'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sched.chat_schedules`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if cols != 0 || kept != 2 {
		t.Errorf("after down: %d columns and %d patrols, want 0 and 2", cols, kept)
	}
}
