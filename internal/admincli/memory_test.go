package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
)

// runMemory runs the verb as an operator would and returns what it printed.
func runMemory(t *testing.T, args ...string) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	var out bytes.Buffer
	done := make(chan struct{})
	go func() { _, _ = io.Copy(&out, r); close(done) }()
	code := cmdMemory(args)
	os.Stdout = old
	_ = w.Close()
	<-done
	return out.String(), code
}

func memoryCLIFixture(t *testing.T) *store.Store {
	t.Helper()
	st := fleetEnv(t).Chat(t)
	for email, team := range map[string]string{"alice@x.com": "quant", "bob@x.com": "quant", "carol@x.com": ""} {
		if _, err := st.CreateUser(t.Context(), email, "pw-123456"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetUserRoleTeam(t.Context(), email, nil, &team); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func saveMemory(t *testing.T, st *store.Store, email, content string) string {
	t.Helper()
	m, err := st.CreateMemory(t.Context(), email, content, "manual", "preference")
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func findMemory(t *testing.T, st *store.Store, id string) *store.AdminMemory {
	t.Helper()
	all, _, err := st.AdminListMemories(t.Context(), store.AdminMemoryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i]
		}
	}
	return nil
}

// Every changing subcommand, against a real database: a dry run says so and
// changes nothing, --apply makes the change.
func TestMemoryChangesNeedApply(t *testing.T) {
	st := memoryCLIFixture(t)
	conv, err := st.CreateConversation(t.Context(), "alice@x.com", "c", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateMemoryProposal(t.Context(), "alice@x.com", conv.ID, store.MemoryProposalParams{Content: "waiting", Origin: "auto"}); err != nil {
		t.Fatal(err)
	}
	project, err := st.CreateProject(t.Context(), &store.Project{OwnerEmail: "alice@x.com", Name: "Quant", TeamID: "quant"})
	if err != nil {
		t.Fatal(err)
	}
	a, b := saveMemory(t, st, "alice@x.com", "first"), saveMemory(t, st, "bob@x.com", "second")
	past := time.Now().Add(-time.Hour).Unix()
	expired := saveMemory(t, st, "bob@x.com", "ended")
	if _, err := st.UpdateMemory(t.Context(), "bob@x.com", expired, store.MemoryPatch{ValidTo: &past}); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		all, _, err := st.AdminListMemories(t.Context(), store.AdminMemoryFilter{})
		if err != nil {
			t.Fatal(err)
		}
		learnings, err := st.ListProjectMemories(t.Context(), project.ID)
		if err != nil {
			t.Fatal(err)
		}
		actions, err := st.ListAdminActions(t.Context(), "", 100)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal([]any{all, learnings, actions})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, args := range [][]string{
		{"purge-proposals", "--older-than", "0h"},
		{"allow-team-chats", "--all-users"},
		{"edit", "--id", a[:8], "--content", "better", "--pin=true"},
		{"promote-to-project", "--id", a, "--project-id", project.ID, "--retire-source"},
		{"restore", "--id", a},
		{"retire", "--expired"},
		{"retire", "--id", a, b, "--reason", "tidy", "--as", "ops@x.com"},
		{"delete", a + "," + b},
	} {
		name := strings.Join(args[:2], " ")
		before := state()
		out, code := runMemory(t, args...)
		if code != 0 || !strings.Contains(out, "Dry run") || !strings.Contains(out, "Would ") {
			t.Errorf("%s: exit %d, %q", name, code, out)
		}
		out, code = runMemory(t, append(args, "--json")...)
		if code != 0 || !json.Valid([]byte(out)) || !strings.Contains(out, `"applied": false`) {
			t.Errorf("%s --json: exit %d, %q", name, code, out)
		}
		if state() != before {
			t.Fatalf("%s changed something without --apply", name)
		}
		out, code = runMemory(t, append(args, "--apply")...)
		if code != 0 || strings.Contains(out, "Dry run") || strings.Contains(out, "Would ") {
			t.Errorf("%s --apply: exit %d, %q", name, code, out)
		}
		if state() == before {
			t.Errorf("%s --apply changed nothing", name)
		}
	}
	if findMemory(t, st, a) != nil || findMemory(t, st, b) != nil || findMemory(t, st, expired) == nil {
		t.Error("want exactly the two named memories deleted")
	}
	actions, err := st.ListAdminActions(t.Context(), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var tidy int
	for _, x := range actions {
		if x.Action == "memory_retire" && x.Actor == "ops@x.com" && x.Reason == "tidy" {
			tidy++
		}
	}
	if tidy != 2 {
		t.Errorf("%d retire records by --as with --reason, want one per person", tidy)
	}
}

func TestMemoryReads(t *testing.T) {
	st := memoryCLIFixture(t)
	a := saveMemory(t, st, "alice@x.com", "Prefers short, direct answers")
	saveMemory(t, st, "bob@x.com", "Wants short direct answers")
	saveMemory(t, st, "carol@x.com", "Works\nfrom \x1b[31mLisbon")

	out, code := runMemory(t, "summary")
	if code != 0 || !strings.Contains(out, "alice@x.com") || !strings.Contains(out, "TOTAL (3 people)") || !strings.Contains(out, "OVER 50") {
		t.Errorf("summary: %d, %q", code, out)
	}
	out, code = runMemory(t, "list", "--user", "carol@x.com")
	if code != 0 || !strings.Contains(out, "Works from [31mLisbon") || strings.Contains(out, "\x1b") {
		t.Errorf("list: %d, %q", code, out)
	}
	out, code = runMemory(t, "list", "--search", "SHORT", "--limit", "1")
	if code != 0 || !strings.Contains(out, "1 of 2 shown") {
		t.Errorf("list --limit: %d, %q", code, out)
	}
	out, code = runMemory(t, "list", "--status", "all", "--search", "prefers", "--json")
	var listed struct {
		Total    int                 `json:"total"`
		Memories []store.AdminMemory `json:"memories"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil || code != 0 || listed.Total != 1 || listed.Memories[0].ID != a {
		t.Errorf("list --json: %d, %v, %q", code, err, out)
	}
	out, code = runMemory(t, "common")
	if code != 0 || !strings.Contains(out, "2 people") || !strings.Contains(out, a[:8]) || !strings.Contains(out, "worded differently") {
		t.Errorf("common: %d, %q", code, out)
	}
	out, code = runMemory(t, "common", "--markdown")
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "- ") {
		t.Errorf("common --markdown: %d, %q", code, out)
	}
	if out, code = runMemory(t, "common", "--min-users", "3", "--json"); code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("no clusters: %d, %q", code, out)
	}
}

func TestMemoryNotFound(t *testing.T) {
	st := memoryCLIFixture(t)
	a := saveMemory(t, st, "alice@x.com", "one")
	for _, args := range [][]string{
		{"list", "--user", "typo@x.com"},
		{"purge-proposals", "--user", "typo@x.com", "--apply"},
		{"retire", "--id", a, "00000000", "--apply"},
		{"promote-to-project", "--id", a, "--project-id", "nope", "--apply"},
	} {
		if out, code := runMemory(t, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2 (%q)", args, code, out)
		}
	}
	if findMemory(t, st, a).Status != store.MemoryStatusActive {
		t.Error("one unknown id must leave the others alone")
	}
	// allow-team-chats for someone in no team changes nothing, and says why.
	saveMemory(t, st, "carol@x.com", "two")
	if out, code := runMemory(t, "allow-team-chats", "--user", "carol@x.com", "--apply"); code != 0 || !strings.Contains(out, "skipped: in no team") {
		t.Errorf("no team: %d, %q", code, out)
	}
}

// What is refused is refused before the database is opened.
func TestMemoryUsageErrors(t *testing.T) {
	old := openMemoryStore
	t.Cleanup(func() { openMemoryStore = old })
	openMemoryStore = func(string) (memoryStore, func(), int) {
		t.Error("opened the database")
		return nil, func() {}, 1
	}
	for _, args := range [][]string{
		{}, {"nope"},
		{"summary", "extra"},
		{"list", "--status", "pending"}, {"list", "--origin", "robot"}, {"list", "--kind", "rule"}, {"list", "--limit", "-1"},
		{"list", "alice@x.com", "--status", "all"},
		{"common", "--min-users", "1"}, {"common", "--markdown", "--json"},
		{"purge-proposals", "--origin", "manual"}, {"purge-proposals", "--older-than", "30"}, {"purge-proposals", "--older-than", "-3d"},
		{"purge-proposals", "--user", "", "--apply"}, {"purge-proposals", "stray", "--apply"},
		{"retire"}, {"retire", "--expired", "--id", "x"}, {"retire", "--user", "a@x.com", "--id", "x"}, {"retire", "--expired", "--user", " "},
		{"restore"}, {"delete", "--expired"},
		{"edit", "--id", "aaaaaaaa"}, {"edit", "--content", "x"}, {"edit", "--id", "aaaaaaaa,bbbbbbbb", "--pin=true"},
		{"edit", "--id", "aaaaaaaa", "--pin", "false"}, {"edit", "--id", "aaaaaaaa", "--kind", "rule"},
		{"promote-to-project", "--id", "aaaaaaaa"}, {"promote-to-project", "--project-id", "p"},
		{"allow-team-chats"}, {"allow-team-chats", "--user", "a@x.com", "--all-users"},
	} {
		if _, code := runMemory(t, args...); code != 1 {
			t.Errorf("%v: exit %d, want 1", args, code)
		}
	}
	if _, code := runMemory(t, "--help"); code != 0 {
		t.Errorf("help: exit %d", code)
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "12h": 12 * time.Hour, "30d": 720 * time.Hour, "2w": 336 * time.Hour, "1h30m": 90 * time.Minute} {
		if got, err := parseAge(in); err != nil || got != want {
			t.Errorf("parseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"30", "d", "-1d", "-5h", "1.5d", "99999999w", "soon"} {
		if got, err := parseAge(in); err == nil {
			t.Errorf("parseAge(%q) = %v, want an error", in, got)
		}
	}
}

// A person whose account is off can still be tidied up after.
func TestMemoryUserWithoutAnEnabledAccount(t *testing.T) {
	fake := &fakeMemoryStore{total: 1}
	old := openMemoryStore
	t.Cleanup(func() { openMemoryStore = old })
	openMemoryStore = func(string) (memoryStore, func(), int) { return fake, func() {}, 0 }
	if out, code := runMemory(t, "list", "--user", "left@x.com"); code != 0 {
		t.Errorf("exit %d, %q", code, out)
	}
	fake.total = 0
	if _, code := runMemory(t, "list", "--user", "left@x.com"); code != 2 {
		t.Errorf("exit %d, want 2 when they have nothing either", code)
	}
}

type fakeMemoryStore struct {
	memoryStore
	total int
}

func (*fakeMemoryStore) GetUser(context.Context, string) (*store.User, error) {
	return nil, store.ErrUserNotFound
}

func (f *fakeMemoryStore) AdminListMemories(context.Context, store.AdminMemoryFilter) ([]store.AdminMemory, int, error) {
	return nil, f.total, nil
}
