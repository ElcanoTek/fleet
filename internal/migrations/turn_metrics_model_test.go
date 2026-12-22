package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMigration0221TurnMetricsModel upgrades a database whose chat spend rows
// predate the per-turn model: each row of a live chat takes its chat's model
// as it is then (the one the usage report already showed for it, empty for the
// default), a row of a chat already gone keeps NULL, and a later switch of
// the chat no longer moves the row. The down migration drops the column and
// keeps every row.
func TestMigration0221TurnMetricsModel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, before := migrationVersion(t, "_turn_metrics_model")

	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}

	mustExecSQL(t, db, `INSERT INTO chat.conversations (id, user_email, title, model, created_at, updated_at) VALUES
		('paid', 'a@example.com', 't', 'anthropic/claude-opus-4-6', 1, 1),
		('default', 'a@example.com', 't', '', 1, 1)`)
	mustExecSQL(t, db, `INSERT INTO chat.turn_metrics (conversation_id, user_email, completed_at, cost_usd) VALUES
		('paid', 'a@example.com', 1, 50),
		('default', 'a@example.com', 1, 2),
		('gone', 'a@example.com', 1, 3)`)

	if err := migrations.UpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
	// The chat switches to a zero-rated model after the upgrade.
	mustExecSQL(t, db, `UPDATE chat.conversations SET model = 'meta-llama/llama-4-maverick:free' WHERE id = 'paid'`)

	for conv, want := range map[string]sql.NullString{
		"paid":    {String: "anthropic/claude-opus-4-6", Valid: true},
		"default": {String: "", Valid: true},
		"gone":    {},
	} {
		var got sql.NullString
		if err := db.QueryRow(`SELECT model FROM chat.turn_metrics WHERE conversation_id = $1`, conv).Scan(&got); err != nil {
			t.Fatalf("%s: %v", conv, err)
		}
		if got != want {
			t.Errorf("%s: model = %+v, want %+v", conv, got, want)
		}
	}

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM chat.turn_metrics`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("spend rows after the down migration = %d, want 3", n)
	}
	var cols int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'chat' AND table_name = 'turn_metrics' AND column_name = 'model'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if cols != 0 {
		t.Error("turn_metrics.model survived the down migration")
	}
}
