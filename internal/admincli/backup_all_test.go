package admincli

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestBackupAllIsOneSnapshot: --db=all is ONE dump of chat, core and sched
// (one pg_dump, one snapshot), restored with --db=all in one transaction; a
// per-store dump carries core too; --db=all refuses a dump that is not a
// whole-fleet one (Codex 4504695164 on #2083); a restore that fails changes
// nothing and names the real cause (#2097).
func TestBackupAllIsOneSnapshot(t *testing.T) {
	t.Parallel()
	for _, b := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not found", b)
		}
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", testdb.MaintenanceDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if cm, sm, ok := pgMajorVersions(ctx, admin); ok && cm != sm {
		t.Skipf("pg_dump major %d != server major %d", cm, sm)
	}
	srcDB, dstDB := testdb.Empty(t), testdb.Empty(t)
	exec := func(dsn, q string) {
		t.Helper()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(srcDB, `CREATE SCHEMA chat; CREATE SCHEMA core; CREATE SCHEMA sched; CREATE SCHEMA other;
		CREATE TABLE core.users (email text PRIMARY KEY); INSERT INTO core.users VALUES ('ops@x.com');
		CREATE TABLE core.schema_versions (version bigint PRIMARY KEY); INSERT INTO core.schema_versions VALUES (177);
		CREATE TABLE chat.sentinel (note text); INSERT INTO chat.sentinel VALUES ('chat-ok');
		CREATE TABLE sched.tasks (created_by text); INSERT INTO sched.tasks VALUES ('ops@x.com');
		CREATE TABLE other.keep (note text)`)

	allDump := filepath.Join(t.TempDir(), "fleet-all.dump")
	dsn, err := dsnFor("all", config.WithSchema(srcDB, config.ChatSchema), config.WithSchema(srcDB, config.SchedSchema))
	if err != nil {
		t.Fatalf("dsnFor all: %v", err)
	}
	if err := runPgDumpAll(ctx, dsn, allDump); err != nil {
		t.Fatalf("dump all: %v", err)
	}
	if got, err := dumpSchemas(ctx, allDump); err != nil || !reflect.DeepEqual(got, []string{"chat", "core", "sched"}) {
		t.Fatalf("all dump holds %v (%v), want [chat core sched]", got, err)
	}
	schedDump := filepath.Join(t.TempDir(), "fleet-sched.dump")
	if err := runPgDump(ctx, config.WithSchema(srcDB, config.SchedSchema), schedDump); err != nil {
		t.Fatalf("dump sched: %v", err)
	}
	if got, err := dumpSchemas(ctx, schedDump); err != nil || !reflect.DeepEqual(got, []string{"core", "sched"}) {
		t.Fatalf("sched dump holds %v (%v), want [core sched] (self-contained)", got, err)
	}

	// --db=all refuses a per-store dump before touching anything.
	exec(dstDB, `CREATE SCHEMA sched; CREATE TABLE sched.tasks (created_by text); INSERT INTO sched.tasks VALUES ('live')`)
	dstChat := config.WithSchema(dstDB, config.ChatSchema)
	if err := runPgRestoreAll(ctx, dstChat, schedDump); err == nil || !strings.Contains(err.Error(), "not a whole-fleet dump") {
		t.Fatalf("restore --db=all of a sched dump = %v, want a refusal", err)
	}
	read := func(q string) string {
		t.Helper()
		db, err := sql.Open("pgx", dstDB)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var s string
		if err := db.QueryRowContext(ctx, q).Scan(&s); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return s
	}
	if got := read(`SELECT string_agg(created_by, ',') FROM sched.tasks`); got != "live" {
		t.Fatalf("a refused restore changed sched: %q", got)
	}

	// The whole fleet, in one go.
	if err := runPgRestoreAll(ctx, dstChat, allDump); err != nil {
		t.Fatalf("restore --db=all: %v", err)
	}
	if got := read(`SELECT note FROM chat.sentinel`) + "|" + read(`SELECT email FROM core.users`) + "|" + read(`SELECT created_by FROM sched.tasks`); got != "chat-ok|ops@x.com|ops@x.com" {
		t.Fatalf("after --db=all: %q", got)
	}
	if got := read(`SELECT count(*)::text FROM pg_namespace WHERE nspname = 'other'`); got != "0" {
		t.Errorf("--db=all restored a schema that is not fleet's")
	}

	assertFailedRestoreChangesNothing(t, dstChat, allDump)

	// A database missing one of the three schemas is no whole-fleet backup:
	// the dump fails and leaves no file (Codex 4505570171).
	partial := testdb.Empty(t)
	exec(partial, `CREATE SCHEMA chat; CREATE SCHEMA sched; CREATE TABLE chat.t (x int); CREATE TABLE sched.t (x int)`)
	partialDump := filepath.Join(t.TempDir(), "fleet-all-partial.dump")
	if err := runPgDumpAll(ctx, config.WithSchema(partial, config.ChatSchema), partialDump); err == nil {
		t.Fatal("a whole-fleet dump of a database without core succeeded")
	}
	if _, err := os.Stat(partialDump); !os.IsNotExist(err) {
		t.Errorf("the failed dump left %s behind (%v)", partialDump, err)
	}

	// --db=all needs both stores in one database.
	if _, err := dsnFor("all", config.WithSchema(srcDB, config.ChatSchema), config.WithSchema(dstDB, config.SchedSchema)); err == nil || !strings.Contains(err.Error(), "different databases") {
		t.Fatalf("dsnFor all across databases = %v, want a refusal", err)
	}
}

// assertFailedRestoreChangesNothing: a restore that fails part way leaves the
// live database at chatDSN as it was, and its error names the side that failed
// (#2097).
func assertFailedRestoreChangesNothing(t *testing.T, chatDSN, allDump string) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("pgx", chatDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Damaged past its table of contents: the --list check passes, and the
	// restore fails while loading.
	raw, err := os.ReadFile(allDump)
	if err != nil {
		t.Fatal(err)
	}
	damaged := filepath.Join(t.TempDir(), "fleet-all-damaged.dump")
	if err := os.WriteFile(damaged, raw[:len(raw)-20], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyDump(ctx, damaged); err != nil {
		t.Fatalf("the damaged dump must reach the restore itself: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO chat.sentinel VALUES ('written-after')`); err != nil {
		t.Fatal(err)
	}
	err = runPgRestoreAll(ctx, chatDSN, damaged)
	if err == nil || !strings.Contains(err.Error(), "damaged dump") || !strings.Contains(err.Error(), "was not changed") {
		t.Fatalf("restore of a damaged dump = %v, want it to blame the dump and say nothing changed", err)
	}
	var got string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(note, ',' ORDER BY note) FROM chat.sentinel`).Scan(&got); err != nil || got != "chat-ok,written-after" {
		t.Fatalf("a failed restore changed the live data: %q (%v)", got, err)
	}

	// A database that is not there: psql's failure, not "pg_restore: signal:
	// killed", which is only this process stopping the other half of the pipe.
	u, err := url.Parse(chatDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/fleet_no_such_database"
	err = runPgRestoreAll(ctx, u.String(), allDump)
	if err == nil || !strings.Contains(err.Error(), "psql could not restore into") || strings.Contains(err.Error(), "killed") {
		t.Fatalf("restore into a missing database = %v, want psql's failure", err)
	}
}

// TestRestoreIsWholeDatabaseOnly (#2049 M6): `fleet restore --db=chat|sched`
// is refused with what to do instead.
func TestRestoreIsWholeDatabaseOnly(t *testing.T) {
	for _, db := range []string{"chat", "sched"} {
		var code int
		out := captureStderr(t, func() { code = cmdRestore([]string{"--db=" + db, "--no-confirm", "x.dump"}) })
		if code != 1 || !strings.Contains(out, "single-store restores are not supported") || !strings.Contains(out, "--db=all") {
			t.Fatalf("restore --db=%s: exit %d, %q", db, code, out)
		}
	}
}
