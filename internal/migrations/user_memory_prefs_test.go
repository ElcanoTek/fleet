package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMigration0223UserMemoryPrefs: a row starts with suggestions on and
// saving without a click off, follows its account's address, goes with the
// account, and the down migration leaves the memories themselves alone.
func TestMigration0223UserMemoryPrefs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, before := migrationVersion(t, "_user_memory_prefs")

	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}
	mustExecSQL(t, db, `INSERT INTO core.users (email, password_hash, created_at, updated_at) VALUES
		('a@example.com', 'x', 1, 1), ('b@example.com', 'x', 1, 1)`)
	mustExecSQL(t, db, `INSERT INTO chat.memories (id, user_email, content, created_at, updated_at) VALUES ('m', 'a@example.com', 'c', 1, 1)`)
	if err := migrations.UpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}

	mustExecSQL(t, db, `INSERT INTO chat.user_memory_prefs (user_email, updated_at) VALUES ('a@example.com', 1), ('b@example.com', 1)`)
	if _, err := db.Exec(`INSERT INTO chat.user_memory_prefs (user_email, updated_at) VALUES ('nobody@example.com', 1)`); err == nil {
		t.Error("a row for no account was accepted")
	}
	mustExecSQL(t, db, `UPDATE core.users SET email = 'c@example.com' WHERE email = 'a@example.com'`)
	mustExecSQL(t, db, `DELETE FROM core.users WHERE email = 'b@example.com'`)
	var email string
	var suggest, save bool
	if err := db.QueryRow(`SELECT user_email, auto_suggest, auto_save_preferences FROM chat.user_memory_prefs`).Scan(&email, &suggest, &save); err != nil {
		t.Fatal(err)
	}
	if email != "c@example.com" || !suggest || save {
		t.Errorf("row = %s suggest=%t save=%t, want c@example.com with suggestions on and saving off", email, suggest, save)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM chat.user_memory_prefs`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows (err %v), want 1: the deleted account's row must go", rows, err)
	}

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	var table sql.NullString
	var memories int
	if err := db.QueryRow(`SELECT to_regclass('chat.user_memory_prefs')::text, (SELECT count(*) FROM chat.memories)`).Scan(&table, &memories); err != nil {
		t.Fatal(err)
	}
	if table.Valid || memories != 1 {
		t.Errorf("after down: table %v, %d memories; want no table and 1", table, memories)
	}
}
