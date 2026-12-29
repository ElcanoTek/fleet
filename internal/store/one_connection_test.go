package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// These tests pin that a store call never takes a second pool connection
// while it holds one. With rows or a transaction open on one connection, a
// query on the pool waits for another: alone it is only slow, but once as many
// such calls run as the pool has connections, each holds one and waits for the
// others, and every other query of the server waits behind them.
//
// A pool of one connection makes that certain instead of a matter of load: a
// nested query can never be answered, so the call ends at its deadline.

// nestedUseDeadline bounds a call on a pool of one. A call that nests waits
// all of it; one that does not never comes near it, however busy the machine.
const nestedUseDeadline = 15 * time.Second

// openPoolOfOne opens another store on dsn with a single pool connection.
func openPoolOfOne(t *testing.T, dsn string) *Store {
	t.Helper()
	pool := testPool()
	pool.MaxOpenConns, pool.MaxIdleConns = 1, 1
	s, err := Open(dsn, pool)
	if err != nil {
		t.Fatalf("open with a pool of one: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// The people and chats of the shared-list tests. alice owns every chat; bob
// and vera (a viewer) and dan (disabled) are on her team, olga is on another
// and tim on none.
const (
	sharedOwner    = "alice@x.com"
	sharedMember   = "bob@x.com"
	sharedViewer   = "vera@x.com"
	sharedDisabled = "dan@x.com"
	sharedOutsider = "olga@x.com"
	sharedTeamless = "tim@x.com"
	sharedUnknown  = "nobody@x.com"
)

// sharedWorld is a database holding one chat of every kind the Multiplayer
// access rule tells apart, by name.
type sharedWorld struct {
	s     *Store
	dsn   string
	chats map[string]string // kind -> conversation id
}

func newSharedWorld(t *testing.T) sharedWorld {
	t.Helper()
	ctx := context.Background()
	s, dsn := newTestStoreDSN(t)
	red, blue, viewer := "red", "blue", RoleViewer
	for _, u := range []struct {
		email      string
		role, team *string
	}{
		{sharedOwner, nil, &red}, {sharedMember, nil, &red}, {sharedViewer, &viewer, &red},
		{sharedDisabled, nil, &red}, {sharedOutsider, nil, &blue}, {sharedTeamless, nil, nil},
	} {
		if _, err := s.CreateUser(ctx, u.email, "password-123"); err != nil {
			t.Fatalf("CreateUser %s: %v", u.email, err)
		}
		if _, err := s.SetUserRoleTeam(ctx, u.email, u.role, u.team); err != nil {
			t.Fatalf("SetUserRoleTeam %s: %v", u.email, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE core.users SET enabled = FALSE WHERE email = $1`, sharedDisabled); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO teams (name, created_at) VALUES ('red', 1), ('blue', 1)`); err != nil {
		t.Fatal(err)
	}
	// team stamps a chat to red (its id now), as sharing writes it.
	const team = `team_shared_with = 'red', team_shared_with_id = (SELECT id FROM teams WHERE name = 'red')`
	w := sharedWorld{s: s, dsn: dsn, chats: map[string]string{}}
	for kind, set := range map[string]string{
		"read only":        `team_visible = TRUE, ` + team,
		"team":             `multiplayer = TRUE, team_visible = TRUE, ` + team,
		"team, not listed": `multiplayer = TRUE, ` + team,
		"invited":          `multiplayer = TRUE, team_visible = TRUE, multiplayer_participants = '["olga@x.com","vera@x.com","dan@x.com"]', ` + team,
		"removed":          `multiplayer = TRUE, team_visible = TRUE, multiplayer_excluded = '["bob@x.com"]', ` + team,
		"invited, removed": `multiplayer = TRUE, multiplayer_participants = '["olga@x.com"]', multiplayer_excluded = '["olga@x.com"]', ` + team,
		// The name is red's, the id another team's: red was deleted and a
		// team formed again under its name.
		"recreated team":     `multiplayer = TRUE, team_visible = TRUE, multiplayer_participants = '["tim@x.com"]', team_shared_with = 'red', team_shared_with_id = (SELECT id FROM teams WHERE name = 'blue')`,
		"team without an id": `multiplayer = TRUE, team_visible = TRUE, team_shared_with = 'red', team_shared_with_id = NULL`,
		"everyone":           `multiplayer = TRUE`,
		"everyone but tim":   `multiplayer = TRUE, multiplayer_excluded = '["tim@x.com"]'`,
		// Lists written before entries were checked: the \u0000 sequence is
		// valid JSON text that jsonb refuses.
		"nul participant": `multiplayer = TRUE, multiplayer_participants = '["a\u0000b","tim@x.com"]', ` + team,
		"nul exclusion":   `multiplayer = TRUE, team_visible = TRUE, multiplayer_excluded = '["a\u0000b"]', ` + team,
		"archived":        `multiplayer = TRUE, archived_at = 1`,
		"sealed":          `multiplayer = TRUE, lockdown = TRUE`,
		"private":         `title = 'private'`,
	} {
		c, err := s.CreateConversation(ctx, sharedOwner, kind, "victoria", "", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		if _, err := s.AppendHistory(ctx, c.ID, []agent.HistoryEntry{textEntry("user", "the quokka report")}); err != nil {
			t.Fatalf("AppendHistory: %v", err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE conversations SET `+set+` WHERE id = $1`, c.ID); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		w.chats[kind] = c.ID
	}
	return w
}

// What a listing shows a caller of one chat.
const (
	hidden   = ""
	readOnly = "read"
	takePart = "take part"
)

// The shared list and the single-chat access check give one answer for every
// kind of caller and chat: a chat is listed as Multiplayer exactly when
// GetMultiplayerConversation opens it, and otherwise at most as a team chat to
// read.
func TestSharedListAgreesWithTheAccessCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newSharedWorld(t)
	want := map[string]map[string]string{
		sharedOwner: {}, // their own chats are not in their shared list
		sharedMember: {
			"read only": readOnly, "team": takePart, "team, not listed": takePart, "invited": takePart,
			"removed": readOnly, "invited, removed": takePart, "team without an id": takePart,
			"everyone": takePart, "everyone but tim": takePart, "nul participant": takePart, "nul exclusion": takePart,
		},
		// A viewer reads what the team reads, invited or not. The chat without
		// a team id is found as a Multiplayer chat of their team, and then
		// shown to read.
		sharedViewer: {
			"read only": readOnly, "team": readOnly, "invited": readOnly, "removed": readOnly,
			"team without an id": readOnly, "nul exclusion": readOnly,
		},
		sharedDisabled: {},
		sharedOutsider: {"invited": takePart, "everyone": takePart, "everyone but tim": takePart},
		sharedTeamless: {"recreated team": takePart, "everyone": takePart},
		sharedUnknown:  {},
		"":             {},
	}
	for caller, chats := range want {
		list, err := w.s.ListSharedAndMultiplayerConversations(ctx, caller)
		if err != nil {
			t.Fatalf("%s: %v", caller, err)
		}
		listed := map[string]Conversation{}
		for _, c := range list {
			listed[c.ID] = c
		}
		for kind, id := range w.chats {
			got := hidden
			if c, ok := listed[id]; ok {
				got = readOnly
				if c.Multiplayer {
					got = takePart
				}
				if c.UserEmail != sharedOwner || c.Title != kind || c.MultiplayerParticipants != nil || c.MultiplayerExcluded != nil {
					t.Errorf("%s: %q listed as %+v", caller, kind, c)
				}
			}
			if got != chats[kind] {
				t.Errorf("%s sees %q as %q, want %q", caller, kind, got, chats[kind])
			}

			one, err := w.s.SharedOrMultiplayerConversation(ctx, caller, id)
			if err != nil {
				t.Fatalf("%s: SharedOrMultiplayerConversation(%s): %v", caller, kind, err)
			}
			if c, ok := listed[id]; ok != (one != nil) || (one != nil && !reflect.DeepEqual(*one, c)) {
				t.Errorf("%s: %q alone = %+v, in the list = %+v", caller, kind, one, c)
			}

			if caller == sharedOwner {
				continue // the check admits an owner; the list is of other people's chats
			}
			open, err := w.s.GetMultiplayerConversation(ctx, caller, id)
			if err != nil {
				t.Fatalf("%s: GetMultiplayerConversation(%s): %v", caller, kind, err)
			}
			admitted := got == takePart
			if caller == sharedTeamless && kind == "nul participant" {
				// The one known difference: the listing's query does not read
				// names out of a list jsonb refuses, the check does.
				admitted = true
			}
			if (open != nil) != admitted {
				t.Errorf("%s: the access check admits to %q = %v, the list says %q", caller, kind, open != nil, got)
			}
		}
	}
}

// A database error while reading the caller's account fails the listing: an
// empty or shortened list would tell the caller their access had ended.
func TestSharedListReportsAFailedCallerLookup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newSharedWorld(t)
	// The listing's own query does not read the column; only the lookup fails.
	if _, err := w.s.db.ExecContext(ctx, `ALTER TABLE core.users RENAME COLUMN role TO hidden_role`); err != nil {
		t.Fatal(err)
	}
	if list, err := w.s.ListSharedAndMultiplayerConversations(ctx, sharedMember); err == nil {
		t.Fatalf("listed %d chats with the caller's account unreadable, want an error", len(list))
	}
	// The single-chat check keeps refusing on such an error.
	if c, err := w.s.GetMultiplayerConversation(ctx, sharedMember, w.chats["team"]); err != nil || c != nil {
		t.Fatalf("GetMultiplayerConversation = %v, %v, want no access", c, err)
	}
}

// Every store method that reads (by name: readMethodPrefixes) runs on a pool
// of one connection, for several callers and over chats of every kind, so a
// new one that queries the pool while its rows are open fails here.
func TestReadsNeedOneConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newSharedWorld(t)
	project, err := w.s.CreateProject(ctx, &Project{OwnerEmail: sharedOwner, Name: "Red", TeamID: "red"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.SetConversationProject(ctx, sharedOwner, w.chats["private"], project.ID); err != nil {
		t.Fatal(err)
	}
	file := chatWrite(SharedFileWriteCreate, "notes", "log.csv", "a\n")
	file.NewID, file.Description = "file-1", strp("Log")
	if _, err := w.s.WriteChatSharedFile(ctx, file); err != nil {
		t.Fatal(err)
	}
	s := openPoolOfOne(t, w.dsn)

	// The string arguments a method is called with, in order: callers name the
	// person first, then the chat or the project; a few take the chat first.
	argSets := [][]string{
		{sharedOwner, w.chats["team"]}, {sharedMember, w.chats["invited"]}, {sharedOutsider, w.chats["invited"]},
		{sharedOwner, project.ID}, {w.chats["team"], sharedOwner}, {project.ID, sharedOwner}, {"", "red"},
	}
	typ := reflect.TypeFor[*Store]()
	called := 0
	for i := range typ.NumMethod() {
		m := typ.Method(i)
		if !slices.ContainsFunc(readMethodPrefixes, func(p string) bool { return strings.HasPrefix(m.Name, p) }) || m.Type.NumIn() < 2 || m.Type.In(1) != reflect.TypeFor[context.Context]() || m.Type.IsVariadic() {
			continue
		}
		called++
		for _, set := range argSets {
			callCtx, cancel := context.WithTimeout(ctx, nestedUseDeadline)
			args := []reflect.Value{reflect.ValueOf(s), reflect.ValueOf(callCtx)}
			strs := 0
			for j := 2; j < m.Type.NumIn(); j++ {
				args = append(args, readArg(m.Type.In(j), set, &strs))
			}
			m.Func.Call(args)
			// The context, not the result: a method may drop the error of the
			// query that never got its connection.
			hung := callCtx.Err() != nil
			cancel()
			if hung {
				t.Errorf("%s%q waited for a second connection while it held the only one", m.Name, set)
				break
			}
		}
	}
	if called < 80 {
		t.Errorf("called %d read methods; the store has more, so the selection is wrong", called)
	}
}

var readMethodPrefixes = []string{"List", "Get", "Load", "Search", "Shared", "Count", "Has", "Is", "Usage", "Pending", "AdminList", "AdminGet", "AdminChat", "AdminMemorySummary", "AdminCommon", "AdminStats"}

// readArg is one argument of a read method: the next string of set, a usable
// limit, a callback that does nothing, or a zero value.
func readArg(t reflect.Type, set []string, strs *int) reflect.Value {
	switch t.Kind() {
	case reflect.String:
		v := set[min(*strs, len(set)-1)]
		*strs++
		return reflect.ValueOf(v).Convert(t)
	case reflect.Int, reflect.Int64:
		return reflect.ValueOf(50).Convert(t)
	case reflect.Func:
		return reflect.MakeFunc(t, func([]reflect.Value) []reflect.Value {
			out := make([]reflect.Value, t.NumOut())
			for i := range out {
				out[i] = reflect.Zero(t.Out(i))
			}
			return out
		})
	case reflect.Pointer:
		return reflect.New(t.Elem())
	default:
		return reflect.Zero(t)
	}
}

// The locks held across other queries — a model rollout's and the shared file
// library's — leave the pool alone: with a pool of one, the queries under them
// are answered.
func TestHeldLocksLeaveThePoolFree(t *testing.T) {
	t.Parallel()
	_, dsn := newTestStoreDSN(t)
	s := openPoolOfOne(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), nestedUseDeadline)
	defer cancel()

	write := chatWrite(SharedFileWriteCreate, "notes", "log.csv", "a\n")
	write.NewID, write.Description = "file-1", strp("Log")
	f, err := s.WriteChatSharedFile(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	stage := func() error {
		return s.StageChatSharedFileLocked(ctx, f.File.ID, func(SharedFile, string) error { return nil })
	}

	release, err := s.AcquireModelRolloutLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListConversationsForModelUpdate(ctx, "", true); err != nil {
		t.Errorf("a query under the model rollout lock: %v", err)
	}
	release()

	if err := s.WithSharedFilesNamespaceLock(ctx, func() error {
		if _, err := s.ListSharedFiles(ctx); err != nil {
			return err
		}
		return stage()
	}); err != nil {
		t.Errorf("reconciling under the shared files lock: %v", err)
	}
	if err := s.SharedFilePathOwnerLocked(ctx, "notes", "log.csv", func(owner *SharedFile) error {
		if owner == nil || owner.ID != f.File.ID {
			return fmt.Errorf("owner = %+v", owner)
		}
		return stage()
	}); err != nil {
		t.Errorf("restaging under the shared files lock: %v", err)
	}
}

// countingConnector counts the queries a pool sends.
type countingConnector struct {
	driver.Connector
	n *atomic.Int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return countingConn{conn.(*stdlib.Conn), c.n}, nil
}

type countingConn struct {
	*stdlib.Conn
	n *atomic.Int64
}

func (c countingConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.n.Add(1)
	return c.Conn.QueryContext(ctx, q, args)
}

// The shared list and the Multiplayer roster send the same number of queries
// however many chats, or people named on a chat, there are.
func TestSharedListQueriesDoNotGrow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newSharedWorld(t)
	connector, err := stdlib.GetDefaultDriver().(driver.DriverContext).OpenConnector(w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	db := sql.OpenDB(countingConnector{connector, &n})
	db.SetMaxOpenConns(2)
	t.Cleanup(func() { _ = db.Close() })
	s := &Store{db: db}

	measure := func() (listed int, list, roster int64) {
		n.Store(0)
		got, err := s.ListSharedAndMultiplayerConversations(ctx, sharedMember)
		if err != nil {
			t.Fatal(err)
		}
		list = n.Swap(0)
		if _, err := s.ListMultiplayerRoster(ctx, sharedOwner, w.chats["invited"]); err != nil {
			t.Fatal(err)
		}
		return len(got), list, n.Load()
	}
	fewer, list1, roster1 := measure()
	if _, err := w.s.db.ExecContext(ctx, `
		INSERT INTO conversations (id, user_email, title, persona, created_at, updated_at, multiplayer)
		SELECT gen_random_uuid()::text, $1, 'chat ' || i, 'victoria', i, i, TRUE FROM generate_series(1, 200) i`, sharedOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.db.ExecContext(ctx, `
		UPDATE conversations SET multiplayer_participants = (SELECT jsonb_agg('p' || i || '@x.com')::text FROM generate_series(1, 50) i)
		WHERE id = $1`, w.chats["invited"]); err != nil {
		t.Fatal(err)
	}
	more, list2, roster2 := measure()
	if more != fewer+200 || list1 != list2 || list1 == 0 {
		t.Errorf("the shared list sent %d queries for %d chats and %d for %d, want the same", list1, fewer, list2, more)
	}
	if roster1 != roster2 || roster1 == 0 {
		t.Errorf("the roster sent %d queries for 3 named people and %d for 50, want the same", roster1, roster2)
	}
}

// The roster: everyone eligible on the chat's team, the owner, and the people
// the chat names wherever they are — never a viewer or a disabled account. A
// stored name holding a NUL does not fail it.
func TestMultiplayerRosterMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newSharedWorld(t)
	for _, c := range []struct {
		caller, kind string
		want         []string
	}{
		{sharedOwner, "team", []string{sharedOwner, sharedMember}},
		{sharedOwner, "invited", []string{sharedOwner, sharedMember, sharedOutsider}},
		{sharedOutsider, "invited", []string{sharedOwner, sharedMember, sharedOutsider}},
		{sharedOwner, "nul participant", []string{sharedOwner, sharedMember, sharedTeamless}},
		{sharedOwner, "everyone but tim", []string{sharedOwner, sharedMember, sharedOutsider, sharedTeamless}},
	} {
		got, err := w.s.ListMultiplayerRoster(ctx, c.caller, w.chats[c.kind])
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		slices.Sort(c.want)
		if !slices.Equal(got, c.want) {
			t.Errorf("roster of %q for %s = %v, want %v", c.kind, c.caller, got, c.want)
		}
	}
}
