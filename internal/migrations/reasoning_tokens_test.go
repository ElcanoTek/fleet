package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMigration0226ReasoningTokens: spend rows from before the migration keep
// NULL (not measured) in both ledgers, a new row holds its count, and the down
// migration drops the columns and keeps every row.
func TestMigration0226ReasoningTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, before := migrationVersion(t, "_reasoning_tokens")

	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}
	const oldTask, newTask = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"
	mustExecSQL(t, db, `INSERT INTO chat.turn_metrics (conversation_id, user_email, completed_at) VALUES ('old', 'a@example.com', 1)`)
	mustExecSQL(t, db, `INSERT INTO sched.task_iterations (task_id, iteration_number, started_at, status) VALUES ('`+oldTask+`', 1, now(), 'passed')`)

	if err := migrations.UpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
	mustExecSQL(t, db, `INSERT INTO chat.turn_metrics (conversation_id, user_email, completed_at, reasoning_tokens) VALUES ('new', 'a@example.com', 1, 7)`)
	mustExecSQL(t, db, `INSERT INTO sched.task_iterations (task_id, iteration_number, started_at, status, reasoning_tokens) VALUES ('`+newTask+`', 1, now(), 'passed', 7)`)

	want := map[string]sql.NullInt64{"old": {}, "new": {Int64: 7, Valid: true}}
	for name, query := range map[string]string{
		"chat.turn_metrics":     `SELECT conversation_id, reasoning_tokens FROM chat.turn_metrics`,
		"sched.task_iterations": `SELECT CASE task_id::text WHEN '` + oldTask + `' THEN 'old' ELSE 'new' END, reasoning_tokens FROM sched.task_iterations`,
	} {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			var key string
			var got sql.NullInt64
			if err := rows.Scan(&key, &got); err != nil {
				t.Fatal(err)
			}
			n++
			if got != want[key] {
				t.Errorf("%s %s: reasoning_tokens = %+v, want %+v", name, key, got, want[key])
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		if n != 2 {
			t.Errorf("%s: %d rows, want 2", name, n)
		}
	}

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	var cols, kept int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.columns
		WHERE column_name = 'reasoning_tokens' AND table_schema IN ('chat', 'sched')`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM chat.turn_metrics) + (SELECT count(*) FROM sched.task_iterations)`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if cols != 0 || kept != 4 {
		t.Errorf("after down: %d reasoning_tokens columns and %d spend rows, want 0 and 4", cols, kept)
	}
}
