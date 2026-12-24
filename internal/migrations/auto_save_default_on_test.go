package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMigration0225AutoSaveDefaultOn: new rows start with auto_save_preferences
// enabled, existing opt-out rows keep FALSE, and down restores DEFAULT FALSE.
func TestMigration0225AutoSaveDefaultOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, before := migrationVersion(t, "_auto_save_preferences_default_on")

	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}
	mustExecSQL(t, db, `INSERT INTO core.users (email, password_hash, created_at, updated_at) VALUES
		('opted-out@example.com', 'x', 1, 1), ('fresh@example.com', 'x', 1, 1), ('after-down@example.com', 'x', 1, 1)`)
	mustExecSQL(t, db, `INSERT INTO chat.user_memory_prefs (user_email, auto_save_preferences, updated_at)
		VALUES ('opted-out@example.com', FALSE, 1)`)

	if err := migrations.UpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
	mustExecSQL(t, db, `INSERT INTO chat.user_memory_prefs (user_email, updated_at) VALUES ('fresh@example.com', 2)`)

	var optedOut, fresh bool
	if err := db.QueryRow(`SELECT auto_save_preferences FROM chat.user_memory_prefs WHERE user_email = 'opted-out@example.com'`).Scan(&optedOut); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT auto_save_preferences FROM chat.user_memory_prefs WHERE user_email = 'fresh@example.com'`).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if optedOut {
		t.Error("existing opted-out user was flipped to true")
	}
	if !fresh {
		t.Error("new row defaulted auto_save_preferences = false, want true")
	}

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	mustExecSQL(t, db, `INSERT INTO chat.user_memory_prefs (user_email, updated_at) VALUES ('after-down@example.com', 3)`)
	var afterDown bool
	if err := db.QueryRow(`SELECT auto_save_preferences FROM chat.user_memory_prefs WHERE user_email = 'after-down@example.com'`).Scan(&afterDown); err != nil {
		t.Fatal(err)
	}
	if afterDown {
		t.Error("after down: new row defaulted auto_save_preferences = true, want false")
	}
}
