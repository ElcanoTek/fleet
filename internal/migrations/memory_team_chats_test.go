package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMigration0224MemoryTeamChats: every existing conversation with messages,
// branch provenance, or a webhook delivery is conservatively marked
// outside_input = TRUE (because multiplayer owner-stamps cannot distinguish
// synthetic admin/webhook turns), empty conversations stay FALSE, no existing
// memory is allowed in team chats, and the down migration keeps the rows.
func TestMigration0224MemoryTeamChats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, before := migrationVersion(t, "_memory_team_chats")
	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}

	const mine = `{"text":"hi","sender_email":"a@example.com"}`
	const adminStamped = `{"text":"admin note","sender_email":"a@example.com","admin_email":"boss@example.com"}`
	chats := []struct {
		id       string
		messages []string
		outside  bool
	}{
		{"empty", nil, false},
		// Even owner-stamped multiplayer history is marked conservatively
		// because synthetic admin/webhook turns carry the owner's stamp too.
		{"mine", []string{mine, mine}, true},
		{"admin", []string{adminStamped}, true},
		{"unstamped", []string{mine, `{"text":"hi"}`}, true},
		{"mate", []string{mine, `{"text":"hi","sender_email":"b@example.com"}`}, true},
		{"nul", []string{`{"text":"a\u0000b"}`}, true},
		{"branch", nil, true},
		{"webhook", nil, true},
	}
	for _, c := range chats {
		mustExecSQL(t, db, `INSERT INTO chat.conversations (id, user_email, title, multiplayer, created_at, updated_at)
			VALUES ('`+c.id+`', 'a@example.com', 't', TRUE, 1, 1)`)
		for _, m := range c.messages {
			if _, err := db.Exec(`INSERT INTO chat.messages (conversation_id, role, type, content, created_at)
				VALUES ($1, 'user', 'text', $2, 1), ($1, 'assistant', 'text', '{"text":"ok"}', 1)`, c.id, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	mustExecSQL(t, db, `INSERT INTO chat.conversation_branch_origins (conversation_id, source_conversation_id, source_owner_email, branched_at)
		VALUES ('branch', 'x', 'b@example.com', 1)`)
	mustExecSQL(t, db, `INSERT INTO chat.webhook_deliveries (slug, delivery_key, conversation_id, created_at)
		VALUES ('hook', 'k1', 'webhook', 1)`)
	mustExecSQL(t, db, `INSERT INTO chat.memories (id, user_email, content, created_at, updated_at) VALUES ('m', 'a@example.com', 'c', 1, 1)`)

	if err := migrations.UpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
	for _, c := range chats {
		var got bool
		if err := db.QueryRow(`SELECT outside_input FROM chat.conversations WHERE id = $1`, c.id).Scan(&got); err != nil || got != c.outside {
			t.Errorf("%s: outside_input = %t (%v), want %t", c.id, got, err, c.outside)
		}
	}
	var team string
	if err := db.QueryRow(`SELECT team_chats_team_id FROM chat.memories WHERE id = 'm'`).Scan(&team); err != nil || team != "" {
		t.Errorf("existing memory: team %q, %v", team, err)
	}

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM chat.conversations`).Scan(&n); err != nil || n != len(chats) {
		t.Errorf("%d chats after the down migration (%v), want %d", n, err, len(chats))
	}
}
