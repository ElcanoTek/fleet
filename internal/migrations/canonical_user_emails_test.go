package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/testdb"
)

// canonicalUserEmailChildren are the tables whose rows 0218 rewrites with
// their chat, each with an insert of one row in chat $2 naming the person $1
// ($3 makes the row's own id unique).
var canonicalUserEmailChildren = []struct{ table, insert string }{
	{"sched.chat_schedules", `INSERT INTO sched.chat_schedules (id, conversation_id, user_email, prompt, next_run_at, created_at, updated_at) VALUES ($3, $2, $1, 'p', 1, 1, 1)`},
	{"chat.chat_input_queue", `INSERT INTO chat.chat_input_queue (id, conversation_id, user_email, client_input_id, message, mode, state, position, created_at, updated_at) VALUES ($3, $2, $1, $3, 'm', 'queued', 'completed', 1, 1, 1)`},
	{"chat.approvals", `INSERT INTO chat.approvals (id, conversation_id, user_email, tool_name, args_json, created_at) VALUES ($3, $2, $1, 'tool', '{}', 1)`},
	{"chat.ui_autosubmits", `INSERT INTO chat.ui_autosubmits (id, conversation_id, user_email, call_id, action_id, values_json, deadline_ms, status, created_at_ms, updated_at_ms) VALUES ($3, $2, $1, $3, 'a', '{}', 1, 'fired', 1, 1)`},
	{"chat.memories", `INSERT INTO chat.memories (id, conversation_id, user_email, content, created_at, updated_at) VALUES ($3, $2, $1, 'm', 1, 1)`},
	{"chat.tool_call_log", `INSERT INTO chat.tool_call_log (conversation_id, turn_id, user_email, tool_name, started_at) VALUES ($2, $3, $1, 'tool', 1)`},
	{"chat.escalation_events", `INSERT INTO chat.escalation_events (conversation_id, turn_id, user_email, created_at, source, signal) VALUES ($2, $3, $1, 1, 'signal', 'long_turn')`},
}

// TestMigration0218CanonicalUserEmails: a chat whose owner a webhook trigger
// stored in the form its bundle wrote it is rewritten to the account's key,
// exactly as pgtext.EmailKey keys it, with every row in it that names its
// owner — when that account already existed when the chat was created. A chat
// older than the account (one a deleted account under the same email left
// behind, #563), a chat of no account, a row naming someone else, a memory of
// no chat and a value Postgres cannot key exactly as Go does (a non-ASCII
// letter, a look-alike of an ASCII one, a control character) keep their form.
// Spend rows are rewritten whatever their chat. The down migration leaves the
// rewritten values in place.
func TestMigration0218CanonicalUserEmails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	version, before := migrationVersion(t, "_canonical_user_emails")
	if err := migrations.UpTo(ctx, db, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}

	// Each case is one chat, created at second 200, owned by owner, with one
	// row in every child table and one spend row naming child. account, when
	// set, is created at accountAt.
	const chatAt = 200
	cases := []struct {
		name                            string
		account                         string
		accountAt                       int64
		owner, child                    string
		wantOwner, wantChild, wantSpend string
	}{
		{name: "capitals, account older than the chat", account: "alice@example.com", accountAt: 100,
			owner: "Alice@Example.com", child: "Alice@Example.com",
			wantOwner: "alice@example.com", wantChild: "alice@example.com", wantSpend: "alice@example.com"},
		{name: "spaces and capitals, account as old as the chat", account: "bob@example.com", accountAt: chatAt,
			owner: "  BOB@EXAMPLE.COM ", child: "  BOB@EXAMPLE.COM ",
			wantOwner: "bob@example.com", wantChild: "bob@example.com", wantSpend: "bob@example.com"},
		{name: "a keyed chat, a row in capitals", account: "carol@example.com", accountAt: 100,
			owner: "carol@example.com", child: "Carol@Example.com",
			wantOwner: "carol@example.com", wantChild: "carol@example.com", wantSpend: "carol@example.com"},
		{name: "account newer than the chat", account: "dave@example.com", accountAt: 300,
			owner: "Dave@Example.com", child: "Dave@Example.com",
			wantOwner: "Dave@Example.com", wantChild: "Dave@Example.com", wantSpend: "dave@example.com"},
		{name: "no account",
			owner: "Erin@Example.com", child: "Erin@Example.com",
			wantOwner: "Erin@Example.com", wantChild: "Erin@Example.com", wantSpend: "erin@example.com"},
		{name: "a row naming someone else", account: "frank@example.com", accountAt: 100,
			owner: "Frank@Example.com", child: "Zed@Example.com",
			wantOwner: "frank@example.com", wantChild: "Zed@Example.com", wantSpend: "zed@example.com"},
		{name: "a non-ASCII letter", account: "émile@example.com", accountAt: 100,
			owner: "ÉMILE@Example.com", child: "ÉMILE@Example.com",
			wantOwner: "ÉMILE@Example.com", wantChild: "ÉMILE@Example.com", wantSpend: "ÉMILE@Example.com"},
		{name: "a look-alike of an ASCII letter (Kelvin sign)", account: "kelvin@example.com", accountAt: 100,
			owner: "\u212Aelvin@Example.com", child: "\u212Aelvin@Example.com",
			wantOwner: "\u212Aelvin@Example.com", wantChild: "\u212Aelvin@Example.com", wantSpend: "\u212Aelvin@Example.com"},
		// An account key holding a look-alike (U+017F, from before accounts
		// refused one): A-Z mapped onto a-z would name it, but pgtext.EmailKey
		// keeps the chat's form exactly, so Go would not take the chat for
		// the account's.
		{name: "an account key with a look-alike (long s)", account: "\u017Fam@example.com", accountAt: 100,
			owner: "\u017FAM@Example.com", child: "\u017FAM@Example.com",
			wantOwner: "\u017FAM@Example.com", wantChild: "\u017FAM@Example.com", wantSpend: "\u017FAM@Example.com"},
		{name: "a control character",
			owner: "Tab\t@Example.com", child: "Tab\t@Example.com",
			wantOwner: "Tab\t@Example.com", wantChild: "Tab\t@Example.com", wantSpend: "Tab\t@Example.com"},
	}
	for i, c := range cases {
		for _, w := range []struct{ stored, want string }{{c.owner, c.wantOwner}, {c.child, c.wantChild}, {c.child, c.wantSpend}} {
			if w.want != w.stored && w.want != pgtext.EmailKey(w.stored) {
				t.Fatalf("%s: want %q is not pgtext.EmailKey's %q", c.name, w.want, pgtext.EmailKey(w.stored))
			}
		}
		if c.account != "" {
			if _, err := db.Exec(`INSERT INTO core.users (email, password_hash, created_at, updated_at) VALUES ($1, 'x', $2, $2)`, c.account, c.accountAt); err != nil {
				t.Fatalf("%s: seed the account: %v", c.name, err)
			}
		}
		chat := fmt.Sprintf("c-%d", i)
		if _, err := db.Exec(`INSERT INTO chat.conversations (id, user_email, title, created_at, updated_at) VALUES ($1, $2, 't', $3, $3)`, chat, c.owner, chatAt); err != nil {
			t.Fatalf("%s: seed the chat: %v", c.name, err)
		}
		for _, tb := range canonicalUserEmailChildren {
			if _, err := db.Exec(tb.insert, c.child, chat, chat+"-"+strings.ReplaceAll(tb.table, ".", "-")); err != nil {
				t.Fatalf("%s: seed %s: %v", c.name, tb.table, err)
			}
		}
		if _, err := db.Exec(`INSERT INTO chat.turn_metrics (conversation_id, user_email, completed_at) VALUES ($1, $2, 1)`, chat, c.child); err != nil {
			t.Fatalf("%s: seed its spend: %v", c.name, err)
		}
	}
	// alice@example.com's rows of no live chat: a memory of no chat and a
	// schedule whose chat is gone (neither table has a foreign key to it).
	if _, err := db.Exec(`INSERT INTO chat.memories (id, user_email, content, created_at, updated_at) VALUES ('m-loose', 'Alice@Example.com', 'm', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sched.chat_schedules (id, conversation_id, user_email, prompt, next_run_at, created_at, updated_at) VALUES ('s-loose', 'c-gone', 'Alice@Example.com', 'p', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}

	if err := migrations.Up(ctx, db); err != nil {
		t.Fatalf("migrate through %d: %v", version, err)
	}
	one := func(q string, args ...any) string {
		t.Helper()
		var v string
		if err := db.QueryRow(q, args...).Scan(&v); err != nil {
			t.Fatalf("%s %v: %v", q, args, err)
		}
		return v
	}
	check := func(stage string) {
		t.Helper()
		for i, c := range cases {
			chat := fmt.Sprintf("c-%d", i)
			if got := one(`SELECT user_email FROM chat.conversations WHERE id = $1`, chat); got != c.wantOwner {
				t.Errorf("%s: %s: chat owner %q, want %q", stage, c.name, got, c.wantOwner)
			}
			for _, tb := range canonicalUserEmailChildren {
				if got := one(`SELECT user_email FROM `+tb.table+` WHERE conversation_id = $1`, chat); got != c.wantChild {
					t.Errorf("%s: %s: %s row %q, want %q", stage, c.name, tb.table, got, c.wantChild)
				}
			}
			if got := one(`SELECT user_email FROM chat.turn_metrics WHERE conversation_id = $1`, chat); got != c.wantSpend {
				t.Errorf("%s: %s: spend row %q, want %q", stage, c.name, got, c.wantSpend)
			}
		}
		if got := one(`SELECT user_email FROM chat.memories WHERE id = 'm-loose'`); got != "Alice@Example.com" {
			t.Errorf("%s: a memory of no chat was rewritten to %q", stage, got)
		}
		if got := one(`SELECT user_email FROM sched.chat_schedules WHERE id = 's-loose'`); got != "Alice@Example.com" {
			t.Errorf("%s: a schedule whose chat is gone was rewritten to %q", stage, got)
		}
	}
	check("after 0218")

	if _, err := migrations.Down(ctx, db, before, false); err != nil {
		t.Fatalf("down to %d: %v", before, err)
	}
	check("after its down migration")
	if err := migrations.Up(ctx, db); err != nil {
		t.Fatalf("migrate up again: %v", err)
	}
	check("after migrating up again")
}

// migrationVersion returns the version of the migration whose name ends in
// suffix, and the version before it.
func migrationVersion(t *testing.T, suffix string) (version, before int) {
	t.Helper()
	set, err := migrations.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	prev := 0
	for _, m := range set.All() {
		if strings.HasSuffix(m.Name, suffix) {
			if prev == 0 {
				t.Fatalf("migration %s has no predecessor", m.Name)
			}
			return m.Version, prev
		}
		prev = m.Version
	}
	t.Fatalf("no migration named *%s", suffix)
	return 0, 0
}
