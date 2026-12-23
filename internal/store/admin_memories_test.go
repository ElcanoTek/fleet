package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var memoryAdmin = AdminActor{Email: "root@box", Via: AdminViaCLI}

func refused(err error) bool {
	var r *AdminMemoryRefusalError
	return errors.As(err, &r) && !errors.Is(err, ErrMemoryNotFound)
}

func (f teamFixture) memory(t *testing.T, email, content string, opts ...MemoryOption) *Memory {
	t.Helper()
	m, err := f.s.CreateMemory(f.ctx, email, content, "manual", "preference", opts...)
	if err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}
	return m
}

func (f teamFixture) chat(t *testing.T, email string) *Conversation {
	t.Helper()
	c, err := f.s.CreateConversation(f.ctx, email, "c", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	return c
}

func (f teamFixture) proposal(t *testing.T, email, convID, content, origin string, age time.Duration) *Memory {
	t.Helper()
	m, err := f.s.CreateMemoryProposal(f.ctx, email, convID, MemoryProposalParams{Content: content, Kind: "fact", Origin: origin})
	if err != nil {
		t.Fatalf("CreateMemoryProposal: %v", err)
	}
	f.exec(t, `UPDATE chat.memories SET created_at = $2 WHERE id = $1`, m.ID, time.Now().Add(-age).Unix())
	return m
}

func (f teamFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.s.db.ExecContext(f.ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f teamFixture) expire(t *testing.T, id string) {
	t.Helper()
	f.exec(t, `UPDATE chat.memories SET valid_to = $2 WHERE id = $1`, id, time.Now().Add(-time.Hour).Unix())
}

// one returns the memory as an operator sees it now, or nil when it is gone.
func (f teamFixture) one(t *testing.T, id string) *AdminMemory {
	t.Helper()
	all, _, err := f.s.AdminListMemories(f.ctx, AdminMemoryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(all, func(m AdminMemory) bool { return m.ID == id }); i >= 0 {
		return &all[i]
	}
	return nil
}

func (f teamFixture) actions(t *testing.T) []AdminAction {
	t.Helper()
	got, err := f.s.ListAdminActions(f.ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f teamFixture) teamRows(t *testing.T) (n int) {
	t.Helper()
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT count(*) FROM chat.teams`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The status in SQL and the one in Go agree, each filter narrows, and a
// project's learnings are nobody's personal memories.
func TestAdminListAndSummary(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	chat := f.chat(t, "alice@x.com")
	f.memory(t, "alice@x.com", "Prefers 100% CSV", WithTeamChats(true))
	pinned := f.memory(t, "alice@x.com", "Likes tables")
	f.exec(t, `UPDATE chat.memories SET pinned = TRUE WHERE id = $1`, pinned.ID)
	expired := f.memory(t, "alice@x.com", "On leave")
	f.expire(t, expired.ID)
	retired := f.memory(t, "bob@x.com", "Old habit")
	f.exec(t, `UPDATE chat.memories SET retired_at = 1 WHERE id = $1`, retired.ID)
	f.proposal(t, "alice@x.com", chat.ID, "auto one", "auto", 0)
	f.proposal(t, "alice@x.com", chat.ID, "tool one", "tool", 0)
	if _, err := f.s.CreateProjectMemory(f.ctx, f.project.ID, "alice@x.com", "team learning", "fact"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		filter AdminMemoryFilter
		want   int
	}{
		{AdminMemoryFilter{}, 6},
		{AdminMemoryFilter{User: " Alice@X.com "}, 5},
		{AdminMemoryFilter{Status: MemoryStatusActive}, 2},
		{AdminMemoryFilter{Status: MemoryStatusProposed}, 2},
		{AdminMemoryFilter{Status: MemoryStatusExpired}, 1},
		{AdminMemoryFilter{Status: MemoryStatusRetired}, 1},
		{AdminMemoryFilter{Origin: "tool"}, 1},
		{AdminMemoryFilter{Kind: "fact"}, 2},
		{AdminMemoryFilter{Search: "100% csv"}, 1},
		{AdminMemoryFilter{Search: "%"}, 1}, // text, not a pattern
	} {
		got, total, err := f.s.AdminListMemories(f.ctx, tc.filter)
		if err != nil || len(got) != tc.want || total != tc.want {
			t.Errorf("%+v: %d rows, total %d, %v; want %d", tc.filter, len(got), total, err, tc.want)
		}
		for _, m := range got {
			if tc.filter.Status != "" && m.Status != tc.filter.Status {
				t.Errorf("%+v returned one that is %s", tc.filter, m.Status)
			}
		}
	}
	if got, total, err := f.s.AdminListMemories(f.ctx, AdminMemoryFilter{Limit: 2}); err != nil || len(got) != 2 || total != 6 {
		t.Errorf("limit 2: %d of %d, %v", len(got), total, err)
	}

	sum, err := f.s.AdminMemorySummary(f.ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	alice := AdminMemoryCounts{Active: 2, Pinned: 1, TeamChats: 1, PendingAuto: 1, PendingTool: 1, Expired: 1}
	if len(sum.Users) != 2 || sum.Users[0].User != "alice@x.com" || sum.Users[0].AdminMemoryCounts != alice || sum.Users[0].OverCap {
		t.Fatalf("summary users = %+v", sum.Users)
	}
	alice.Retired = 1
	if sum.Totals.AdminMemoryCounts != alice || sum.Totals.Users != 2 {
		t.Errorf("totals = %+v", sum.Totals)
	}
	// Allowed for a team its owner has left is not allowed anywhere.
	none := ""
	if _, err := f.s.SetUserRoleTeam(f.ctx, "alice@x.com", nil, &none); err != nil {
		t.Fatal(err)
	}
	if sum, err = f.s.AdminMemorySummary(f.ctx, "alice@x.com"); err != nil || sum.Totals.TeamChats != 0 || sum.Totals.Users != 1 {
		t.Errorf("after leaving the team: %+v, %v", sum.Totals, err)
	}
	for i := range MemoryInjectionCap {
		f.memory(t, "dana@x.com", fmt.Sprintf("rule %d", i))
	}
	if sum, err = f.s.AdminMemorySummary(f.ctx, "dana@x.com"); err != nil || sum.Totals.OverCap != 0 {
		t.Errorf("at the cap: %+v, %v", sum.Totals, err)
	}
	f.memory(t, "dana@x.com", "one more")
	if sum, err = f.s.AdminMemorySummary(f.ctx, "dana@x.com"); err != nil || sum.Totals.OverCap != 1 || !sum.Users[0].OverCap {
		t.Errorf("over the cap: %+v, %v", sum, err)
	}
}

func TestAdminCommonMemories(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	f.memory(t, "alice@x.com", "Prefers short, direct answers")
	f.memory(t, "bob@x.com", "prefers  short, direct answers.")
	f.memory(t, "dana@x.com", "Wants short direct answers")
	f.memory(t, "alice@x.com", "Format currency as USD")
	f.memory(t, "bob@x.com", "format currency as USD")
	f.memory(t, "alice@x.com", "Never send alerts on weekends")
	f.memory(t, "bob@x.com", "Send alerts on weekends")
	f.memory(t, "carol@x.com", "Works from Lisbon")
	f.memory(t, "carol@x.com", "works from lisbon") // one person twice is not two people
	gone := f.memory(t, "carol@x.com", "Format currency as USD")
	f.expire(t, gone.ID)

	got, err := f.s.AdminCommonMemories(f.ctx, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("clusters = %+v, want 2", got)
	}
	short, usd := got[0], got[1]
	if short.Users != 3 || short.Exact || !slices.Equal(short.Emails, []string{"alice@x.com", "bob@x.com", "dana@x.com"}) ||
		len(short.Members) != 3 || !strings.HasPrefix(strings.ToLower(short.Content), "prefers") {
		t.Errorf("reworded cluster = %+v", short)
	}
	if usd.Users != 2 || !usd.Exact || len(usd.Members) != 2 || !slices.Equal(usd.Kinds, []string{"preference"}) {
		t.Errorf("exact cluster = %+v", usd)
	}
	if got, err = f.s.AdminCommonMemories(f.ctx, 3, ""); err != nil || len(got) != 1 {
		t.Errorf("min 3: %d clusters, %v", len(got), err)
	}
	if got, err = f.s.AdminCommonMemories(f.ctx, 2, "fact"); err != nil || got == nil || len(got) != 0 {
		t.Errorf("other kind: %v, %v", got, err)
	}
}

func TestAdminPurgeMemoryProposals(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	const day = 24 * time.Hour
	chat := f.chat(t, "alice@x.com")
	bobs := f.chat(t, "bob@x.com")
	f.proposal(t, "alice@x.com", chat.ID, "old auto", "auto", 40*day)
	f.proposal(t, "alice@x.com", chat.ID, "new auto", "auto", 0)
	tool := f.proposal(t, "alice@x.com", chat.ID, "old tool", "tool", 40*day)
	f.proposal(t, "bob@x.com", bobs.ID, "bob auto", "auto", 40*day)
	declined := f.proposal(t, "alice@x.com", chat.ID, "declined", "auto", 40*day)
	f.exec(t, `UPDATE chat.memories SET retired_at = 1 WHERE id = $1`, declined.ID)
	saved := f.memory(t, "alice@x.com", "saved")

	purge := func(p AdminMemoryPurge, apply bool) []string {
		t.Helper()
		got, err := f.s.AdminPurgeMemoryProposals(f.ctx, memoryAdmin, p, apply)
		if err != nil {
			t.Fatal(err)
		}
		texts := make([]string, 0, len(got))
		for _, m := range got {
			texts = append(texts, m.Content)
		}
		return texts
	}
	dismissed := func(email string) []string {
		t.Helper()
		got, err := f.s.ListMemoryDismissals(f.ctx, email, 100)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	auto := AdminMemoryPurge{Origin: "auto"}
	if got := purge(auto, false); !slices.Equal(got, []string{"old auto", "new auto", "bob auto"}) {
		t.Errorf("preview = %q", got)
	}
	if got := purge(AdminMemoryPurge{RecordDismissals: true}, false); len(got) != 4 {
		t.Errorf("preview of every origin = %q", got)
	}
	if _, total, _ := f.s.AdminListMemories(f.ctx, AdminMemoryFilter{}); total != 6 || len(f.actions(t)) != 0 || len(dismissed("alice@x.com")) != 0 {
		t.Fatalf("a preview changed something: %d memories, %d actions", total, len(f.actions(t)))
	}

	if got := purge(AdminMemoryPurge{User: "Alice@x.com", Origin: "auto", OlderThan: 30 * day}, true); !slices.Equal(got, []string{"old auto"}) {
		t.Errorf("alice's old ones = %q", got)
	}
	if got := dismissed("alice@x.com"); len(got) != 0 {
		t.Errorf("dismissals recorded without being asked: %q", got)
	}
	auto.RecordDismissals = true
	auto.Reason = "cleanup"
	if got := purge(auto, true); !slices.Equal(got, []string{"new auto", "bob auto"}) {
		t.Errorf("the rest = %q", got)
	}
	if a, b := dismissed("alice@x.com"), dismissed("bob@x.com"); !slices.Equal(a, []string{"new auto"}) || !slices.Equal(b, []string{"bob auto"}) {
		t.Errorf("dismissals = %q, %q", a, b)
	}
	for _, id := range []string{tool.ID, declined.ID, saved.ID} {
		if f.one(t, id) == nil {
			t.Errorf("%s was purged too", id)
		}
	}
	acts := f.actions(t)
	if len(acts) != 3 || acts[0].Action != "memory_purge_proposals" || acts[0].Actor != "root@box" || acts[0].Reason != "cleanup" {
		t.Fatalf("actions = %+v", acts)
	}
	for _, a := range acts {
		if strings.Contains(a.Detail, "auto") {
			t.Errorf("the record has the memory's text: %q", a.Detail)
		}
	}
}

func TestAdminRetireRestoreDelete(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	chat := f.chat(t, "alice@x.com")
	a := f.memory(t, "alice@x.com", "one")
	b := f.memory(t, "bob@x.com", "two")
	p := f.proposal(t, "alice@x.com", chat.ID, "waiting", "auto", 0)
	change := func(action string, apply bool, ids ...string) []AdminMemoryChange {
		t.Helper()
		got, err := f.s.AdminChangeMemories(f.ctx, memoryAdmin, action, ids, "", apply)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	change(AdminMemoryRetire, false, a.ID)
	if got := f.one(t, a.ID); got.Status != MemoryStatusActive {
		t.Fatalf("a preview retired it: %+v", got)
	}
	got := change(AdminMemoryRetire, true, b.ID[:8], a.ID, a.ID, p.ID)
	if len(got) != 3 || got[0].ID != b.ID || got[0].Skipped != "" || got[1].Skipped != "" || got[2].Skipped == "" {
		t.Errorf("retire = %+v", got)
	}
	if f.one(t, a.ID).Status != MemoryStatusRetired || f.one(t, b.ID).Status != MemoryStatusRetired || f.one(t, p.ID).Status != MemoryStatusProposed {
		t.Error("want both saved ones retired and the suggestion still waiting")
	}
	if got := change(AdminMemoryRetire, true, a.ID); got[0].Skipped != "already retired" {
		t.Errorf("retired twice: %+v", got)
	}
	change(AdminMemoryRestore, false, a.ID)
	if f.one(t, a.ID).Status != MemoryStatusRetired {
		t.Error("a preview restored it")
	}
	if got := change(AdminMemoryRestore, true, a.ID, p.ID); got[1].Skipped != "not retired" || f.one(t, a.ID).Status != MemoryStatusActive {
		t.Errorf("restore = %+v", got)
	}

	// One unknown id, and nothing happens to the others.
	if _, err := f.s.AdminChangeMemories(f.ctx, memoryAdmin, AdminMemoryDelete, []string{a.ID, "00000000-none"}, "", true); !errors.Is(err, ErrMemoryNotFound) {
		t.Errorf("unknown id: %v", err)
	}
	if _, err := f.s.AdminChangeMemories(f.ctx, memoryAdmin, AdminMemoryDelete, []string{a.ID[:7]}, "", true); !refused(err) {
		t.Errorf("short id: %v", err)
	}
	learning, err := f.s.CreateProjectMemory(f.ctx, f.project.ID, "alice@x.com", "learning", "fact")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdminChangeMemories(f.ctx, memoryAdmin, AdminMemoryDelete, []string{learning.ID}, "", true); !errors.Is(err, ErrMemoryNotFound) {
		t.Errorf("a Team learning: %v", err)
	}
	change(AdminMemoryDelete, false, a.ID)
	if f.one(t, a.ID) == nil {
		t.Fatal("a preview deleted it")
	}
	change(AdminMemoryDelete, true, a.ID, p.ID)
	if f.one(t, a.ID) != nil || f.one(t, p.ID) != nil || f.one(t, b.ID) == nil {
		t.Error("want exactly the two named ones deleted")
	}
	if d, err := f.s.ListMemoryDismissals(f.ctx, "alice@x.com", 10); err != nil || len(d) != 0 {
		t.Errorf("deleting a suggestion answered it for its user: %q, %v", d, err)
	}
}

// Two ids that share their first characters are told apart, never guessed.
func TestAdminMemoryAmbiguousPrefix(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	for _, id := range []string{"aaaaaaaa-1", "aaaaaaaa-2"} {
		m := f.memory(t, "alice@x.com", id)
		f.exec(t, `UPDATE chat.memories SET id = $2 WHERE id = $1`, m.ID, id)
	}
	if _, err := f.s.AdminChangeMemories(f.ctx, memoryAdmin, AdminMemoryRetire, []string{"aaaaaaaa"}, "", true); !refused(err) {
		t.Errorf("ambiguous prefix: %v", err)
	}
	if got, err := f.s.AdminChangeMemories(f.ctx, memoryAdmin, AdminMemoryRetire, []string{"aaaaaaaa-1"}, "", true); err != nil || len(got) != 1 {
		t.Errorf("full id: %+v, %v", got, err)
	}
}

func TestAdminRetireExpired(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	a, b, c := f.memory(t, "alice@x.com", "one"), f.memory(t, "bob@x.com", "two"), f.memory(t, "bob@x.com", "three")
	f.expire(t, a.ID)
	f.expire(t, b.ID)
	run := func(user string, apply bool) int {
		t.Helper()
		got, err := f.s.AdminRetireExpired(f.ctx, memoryAdmin, user, "", apply)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if n := run("", false); n != 2 || f.one(t, a.ID).Status != MemoryStatusExpired {
		t.Errorf("preview: %d", n)
	}
	if n := run("alice@x.com", true); n != 1 || f.one(t, b.ID).Status != MemoryStatusExpired {
		t.Errorf("alice's: %d", n)
	}
	if n := run("", true); n != 1 || f.one(t, b.ID).Status != MemoryStatusRetired || f.one(t, c.ID).Status != MemoryStatusActive {
		t.Errorf("the rest: %d", n)
	}
	if n := run("", true); n != 0 || len(f.actions(t)) != 2 {
		t.Errorf("nothing left: %d, %d actions", n, len(f.actions(t)))
	}
}

func TestAdminEditMemory(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	m := f.memory(t, "alice@x.com", "old")
	f.expire(t, m.ID)
	text, kind, yes, no, zero := "new", "constraint", true, false, int64(0)
	patch := MemoryPatch{Content: &text, Kind: &kind, Pinned: &yes, TeamChats: &yes, ValidTo: &zero}

	teams := f.teamRows(t)
	before, after, err := f.s.AdminEditMemory(f.ctx, memoryAdmin, m.ID, patch, "", false)
	if err != nil || before.Content != "old" || after.Content != "new" || !after.TeamChats || after.Status != MemoryStatusActive {
		t.Fatalf("preview: %+v -> %+v, %v", before, after, err)
	}
	if got := f.one(t, m.ID); got.Content != "old" || got.TeamChats || f.teamRows(t) != teams || len(f.actions(t)) != 0 {
		t.Fatalf("a preview changed something: %+v", got)
	}
	if _, _, err := f.s.AdminEditMemory(f.ctx, memoryAdmin, m.ID, patch, "", true); err != nil {
		t.Fatal(err)
	}
	got := f.one(t, m.ID)
	if got.Content != "new" || got.Kind != "constraint" || !got.Pinned || !got.TeamChats || got.ValidTo != nil && *got.ValidTo != 0 {
		t.Errorf("edited = %+v", got)
	}
	// Allowed in the team its owner is in now, not whichever they join next.
	ops := "ops"
	if _, err := f.s.SetUserRoleTeam(f.ctx, "alice@x.com", nil, &ops); err != nil {
		t.Fatal(err)
	}
	if f.one(t, m.ID).TeamChats {
		t.Error("still allowed after its owner changed team")
	}
	if _, after, err = f.s.AdminEditMemory(f.ctx, memoryAdmin, m.ID, MemoryPatch{TeamChats: &yes}, "", true); err != nil || !after.TeamChats {
		t.Errorf("allowed in the new team: %+v, %v", after, err)
	}
	if _, after, err = f.s.AdminEditMemory(f.ctx, memoryAdmin, m.ID, MemoryPatch{TeamChats: &no}, "", true); err != nil || after.TeamChats {
		t.Errorf("disallowed: %+v, %v", after, err)
	}

	long, blank, odd := strings.Repeat("x", maxMemoryContentRunes+1), "  ", "rule"
	carols := f.memory(t, "carol@x.com", "teamless")
	chat := f.chat(t, "alice@x.com")
	waiting := f.proposal(t, "alice@x.com", chat.ID, "waiting", "auto", 0)
	for name, tc := range map[string]struct {
		id    string
		patch MemoryPatch
	}{
		"too long":              {m.ID, MemoryPatch{Content: &long}},
		"blank":                 {m.ID, MemoryPatch{Content: &blank}},
		"unknown kind":          {m.ID, MemoryPatch{Kind: &odd}},
		"owner in no team":      {carols.ID, MemoryPatch{TeamChats: &yes}},
		"allowing a suggestion": {waiting.ID, MemoryPatch{TeamChats: &yes}},
	} {
		if _, _, err := f.s.AdminEditMemory(f.ctx, memoryAdmin, tc.id, tc.patch, "", true); !refused(err) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	if _, _, err := f.s.AdminEditMemory(f.ctx, memoryAdmin, carols.ID, MemoryPatch{TeamChats: &no}, "", true); err != nil {
		t.Errorf("disallowing needs no team: %v", err)
	}
}

func TestAdminPromoteMemory(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	a, b := f.memory(t, "alice@x.com", "Report in EST"), f.memory(t, "bob@x.com", "report in est.")
	learnings := func() []Memory {
		t.Helper()
		got, err := f.s.ListProjectMemories(f.ctx, f.project.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	p, err := f.s.AdminPromoteMemory(f.ctx, memoryAdmin, a.ID, f.project.ID, true, "", false)
	if err != nil || p.ProjectName != "Quant" || p.ProjectTeam != "quant" || p.Existing || p.LearningID != "" || !p.SourceRetired {
		t.Fatalf("preview = %+v, %v", p, err)
	}
	if len(learnings()) != 0 || f.one(t, a.ID).Status != MemoryStatusActive || len(f.actions(t)) != 0 {
		t.Fatal("a preview changed something")
	}
	if p, err = f.s.AdminPromoteMemory(f.ctx, memoryAdmin, a.ID, f.project.ID, false, "", true); err != nil {
		t.Fatal(err)
	}
	got := learnings()
	if len(got) != 1 || got[0].ID != p.LearningID || got[0].Content != "Report in EST" || got[0].Kind != "preference" || got[0].UserEmail != "alice@x.com" {
		t.Fatalf("learnings = %+v", got)
	}
	if f.one(t, a.ID).Status != MemoryStatusActive {
		t.Error("the source was retired without being asked")
	}
	// The next person's copy adds nothing, and can still be retired.
	q, err := f.s.AdminPromoteMemory(f.ctx, memoryAdmin, b.ID, f.project.ID, true, "", true)
	if err != nil || !q.Existing || q.LearningID != p.LearningID || len(learnings()) != 1 || f.one(t, b.ID).Status != MemoryStatusRetired {
		t.Errorf("second promotion = %+v, %v", q, err)
	}
	// A matching text with a different validity window does not reuse an expiring learning.
	tomorrow := time.Now().Add(24 * time.Hour).Unix()
	f.exec(t, `UPDATE chat.memories SET valid_to = $1 WHERE id = $2`, tomorrow, p.LearningID)
	c := f.memory(t, "alice@x.com", "Report in EST")
	r, err := f.s.AdminPromoteMemory(f.ctx, memoryAdmin, c.ID, f.project.ID, true, "", true)
	if err != nil || r.Existing || r.LearningID == p.LearningID || len(learnings()) != 2 || f.one(t, c.ID).Status != MemoryStatusRetired {
		t.Errorf("different-validity promotion = %+v, %v", r, err)
	}
	if _, err := f.s.AdminPromoteMemory(f.ctx, memoryAdmin, b.ID, f.project.ID, false, "", true); !refused(err) {
		t.Errorf("a retired memory: %v", err)
	}
	if _, err := f.s.AdminPromoteMemory(f.ctx, memoryAdmin, a.ID, "nope", true, "", true); !errors.Is(err, ErrProjectNotFound) || f.one(t, a.ID).Status != MemoryStatusActive {
		t.Errorf("an unknown project: %v", err)
	}
}

func TestAdminAllowTeamChats(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	a := f.memory(t, "alice@x.com", "one")
	f.memory(t, "alice@x.com", "two", WithTeamChats(true))
	d := f.memory(t, "dana@x.com", "three")
	c := f.memory(t, "carol@x.com", "four")
	old := f.memory(t, "alice@x.com", "old")
	f.exec(t, `UPDATE chat.memories SET retired_at = 1 WHERE id = $1`, old.ID)
	f.exec(t, `UPDATE chat.memories SET updated_at = 5 WHERE id = $1`, a.ID)
	want := []AdminTeamChatsUser{
		{User: "alice@x.com", Team: "quant", Allowed: 1, Already: 1},
		{User: "carol@x.com", Skipped: "in no team"},
		{User: "dana@x.com", Team: "ops", Allowed: 1},
	}
	teams := f.teamRows(t)
	got, err := f.s.AdminAllowTeamChats(f.ctx, memoryAdmin, "", "", false)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("preview = %+v, %v", got, err)
	}
	if f.one(t, a.ID).TeamChats || f.teamRows(t) != teams || len(f.actions(t)) != 0 {
		t.Fatal("a preview changed something")
	}
	if got, err = f.s.AdminAllowTeamChats(f.ctx, memoryAdmin, "alice@x.com", "", true); err != nil || !slices.Equal(got, want[:1]) {
		t.Errorf("alice = %+v, %v", got, err)
	}
	if m := f.one(t, a.ID); !m.TeamChats || m.UpdatedAt != 5 || f.one(t, d.ID).TeamChats || f.one(t, old.ID).TeamChats {
		t.Errorf("after alice: %+v", m)
	}
	if _, err = f.s.AdminAllowTeamChats(f.ctx, memoryAdmin, "", "", true); err != nil || !f.one(t, d.ID).TeamChats || f.one(t, c.ID).TeamChats {
		t.Errorf("everyone: %v", err)
	}
	var teamID string
	if err := f.s.db.QueryRowContext(f.ctx,
		`SELECT t.name FROM chat.memories m JOIN chat.teams t ON t.id::text = m.team_chats_team_id WHERE m.id = $1`, d.ID).Scan(&teamID); err != nil || teamID != "ops" {
		t.Errorf("dana's is allowed in %q, %v", teamID, err)
	}
}
