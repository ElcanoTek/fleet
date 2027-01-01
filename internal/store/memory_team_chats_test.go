package store

import (
	"errors"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
)

const (
	tcAlice, tcBob  = "alice@x.com", "bob@x.com" // team quant
	tcDana, tcCarol = "dana@x.com", "carol@x.com"
)

func (f teamFixture) audience(t *testing.T, convID, sender string) ChatAudience {
	t.Helper()
	a, err := f.s.ChatAudienceFor(f.ctx, convID, sender)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// unfiledChat is a chat in no project that tcBob's team can open, as the
// share-by-default setting makes one.
func (f teamFixture) unfiledChat(t *testing.T, title string) *Conversation {
	t.Helper()
	c, err := f.s.CreateConversation(f.ctx, tcBob, title, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.s.SetConversationTeamVisibleWithOptions(f.ctx, tcBob, c.ID, true, true); err != nil || !ok {
		t.Fatalf("share: %t, %v", ok, err)
	}
	return c
}

func (f teamFixture) setTeam(t *testing.T, email, team string) {
	t.Helper()
	if _, err := f.s.SetUserRoleTeam(f.ctx, email, nil, &team); err != nil {
		t.Fatal(err)
	}
}

func (f teamFixture) allowed(t *testing.T, email, content string) *Memory {
	t.Helper()
	m, err := f.s.CreateMemory(f.ctx, email, content, "manual", "fact", WithTeamChats(true))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f teamFixture) teamChats(t *testing.T, email, id string) bool {
	t.Helper()
	m, err := f.s.GetMemory(f.ctx, email, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.TeamChats
}

func TestMemoryTeamChatsSetting(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	yes, no := true, false

	m := f.allowed(t, tcBob, "allowed")
	if !m.TeamChats || m.TeamChatsTeamID == "" {
		t.Fatalf("created memory = %+v, want it allowed in team chats", m)
	}
	plain, err := f.s.CreateMemory(f.ctx, tcBob, "plain", "manual", "fact")
	if err != nil || plain.TeamChats {
		t.Fatalf("plain memory = %+v, %v", plain, err)
	}
	if _, err := f.s.db.Exec(`UPDATE chat.memories SET updated_at = 7`); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.UpdateMemory(f.ctx, tcBob, plain.ID, MemoryPatch{TeamChats: &yes})
	if err != nil || !got.TeamChats || got.UpdatedAt != 7 {
		t.Errorf("allowed by a patch = %+v, %v; want it allowed and no more recent", got, err)
	}
	text := "edited"
	if got, err = f.s.UpdateMemory(f.ctx, tcBob, plain.ID, MemoryPatch{Content: &text}); err != nil || !got.TeamChats || got.UpdatedAt == 7 {
		t.Errorf("edited = %+v, %v; want it still allowed", got, err)
	}
	if got, err = f.s.UpdateMemory(f.ctx, tcBob, plain.ID, MemoryPatch{TeamChats: &no}); err != nil || got.TeamChats {
		t.Errorf("no longer allowed = %+v, %v", got, err)
	}

	// Many at once: the caller's own saved memories only.
	theirs, err := f.s.CreateMemory(f.ctx, tcAlice, "alice's", "manual", "fact")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{m.ID, plain.ID, theirs.ID, "missing"}
	if n, err := f.s.SetMemoriesTeamChats(f.ctx, tcBob, ids, true); err != nil || n != 1 {
		t.Errorf("bulk allow = %d, %v; want the one that was not allowed", n, err)
	}
	if f.teamChats(t, tcAlice, theirs.ID) {
		t.Error("the bulk action reached someone else's memory")
	}
	if n, err := f.s.SetMemoriesTeamChats(f.ctx, tcBob, ids, false); err != nil || n != 2 {
		t.Errorf("bulk stop = %d, %v; want 2", n, err)
	}

	// Without a team there is nothing to allow it in.
	var input *InputError
	if _, err := f.s.CreateMemory(f.ctx, tcCarol, "x", "manual", "", WithTeamChats(true)); !errors.As(err, &input) {
		t.Errorf("no team: %v, want an input error", err)
	}

	// A team learning is not a personal memory any more.
	if _, err := f.s.SetMemoriesTeamChats(f.ctx, tcBob, []string{m.ID}, true); err != nil {
		t.Fatal(err)
	}
	if moved, err := f.s.MoveMemoryToProject(f.ctx, tcBob, m.ID, f.project.ID); err != nil || moved.TeamChatsTeamID != "" {
		t.Errorf("moved memory = %+v, %v", moved, err)
	}
}

// What a card suggested is not an answer: accepting decides.
func TestAcceptMemoryProposalTeamChats(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	conv := f.unfiledChat(t, "t")
	team := f.audience(t, conv.ID, tcBob).TeamID
	propose := func(content string) *Memory {
		t.Helper()
		m, err := f.s.CreateMemoryProposal(f.ctx, tcBob, conv.ID, MemoryProposalParams{Content: content, TeamChatsTeamID: team})
		if err != nil || !m.TeamChats {
			t.Fatalf("proposal = %+v, %v; want it to suggest team chats", m, err)
		}
		return m
	}
	if m, _, err := f.s.AcceptMemoryProposal(f.ctx, tcBob, propose("a").ID); err != nil || m.TeamChats {
		t.Errorf("accepted without the tick = %+v, %v", m, err)
	}
	if m, _, err := f.s.AcceptMemoryProposal(f.ctx, tcBob, propose("b").ID, WithTeamChats(true)); err != nil || !m.TeamChats {
		t.Errorf("accepted with the tick = %+v, %v", m, err)
	}
	if m, err := f.s.AcceptMemoryProposalIntoProject(f.ctx, tcBob, propose("c").ID, f.project.ID); err != nil || m.TeamChatsTeamID != "" {
		t.Errorf("accepted as a team learning = %+v, %v", m, err)
	}
}

// Changing team ends it without a write; so does the team's name passing to
// another team. A rename or a merge keeps it, as it keeps the team's shares.
func TestMemoryTeamChatsFollowsTheTeam(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	bobs, alices := f.allowed(t, tcBob, "b"), f.allowed(t, tcAlice, "a")

	f.setTeam(t, tcBob, "ops")
	if f.teamChats(t, tcBob, bobs.ID) {
		t.Error("still allowed after changing team")
	}
	f.setTeam(t, tcBob, "quant")
	if !f.teamChats(t, tcBob, bobs.ID) {
		t.Error("not allowed after returning to the same team")
	}
	if _, _, err := f.s.RenameTeam(f.ctx, "quant", "research"); err != nil {
		t.Fatal(err)
	}
	if !f.teamChats(t, tcAlice, alices.ID) {
		t.Error("lost by a rename of the team")
	}
	danas := f.allowed(t, tcDana, "d") // registers ops
	if _, _, err := f.s.RenameTeam(f.ctx, "research", "ops"); err != nil {
		t.Fatal(err)
	}
	for email, id := range map[string]string{tcAlice: alices.ID, tcDana: danas.ID} {
		if !f.teamChats(t, email, id) {
			t.Errorf("%s: lost by a merge of the teams", email)
		}
	}

	// ops empties, and a new team takes the name.
	if err := f.s.DeleteProject(f.ctx, tcAlice, f.project.ID); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{tcAlice, tcBob, tcDana} {
		f.setTeam(t, email, "")
	}
	f.setTeam(t, tcAlice, "ops")
	f.allowed(t, tcAlice, "registers the new team")
	if f.teamChats(t, tcAlice, alices.ID) {
		t.Error("a new team inherited the name's old memories")
	}
}

func TestConsolidationMergeTeamChats(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	merge := func(a, b *Memory) *Memory {
		t.Helper()
		res, err := f.s.ApplyMemoryConsolidation(f.ctx, tcBob, []MemoryConsolidationAction{{
			Type: ConsolidateMerge, IDs: []string{a.ID, b.ID}, Hashes: hashes(a, b), MergedContent: "merged " + a.ID, MergedKind: "fact",
		}})
		if err != nil || res.Merged != 1 {
			t.Fatalf("merge = %+v, %v", res, err)
		}
		src, err := f.s.GetMemory(f.ctx, tcBob, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		m, err := f.s.GetMemory(f.ctx, tcBob, src.RetiredBy)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	plain, err := f.s.CreateMemory(f.ctx, tcBob, "private", "manual", "fact")
	if err != nil {
		t.Fatal(err)
	}
	if m := merge(f.allowed(t, tcBob, "a1"), f.allowed(t, tcBob, "a2")); !m.TeamChats {
		t.Error("merging two allowed memories lost it")
	}
	if m := merge(plain, f.allowed(t, tcBob, "a3")); m.TeamChatsTeamID != "" {
		t.Error("a private memory's text was allowed in team chats")
	}
	other := f.allowed(t, tcBob, "old team")
	f.setTeam(t, tcBob, "ops")
	if m := merge(other, f.allowed(t, tcBob, "new team")); m.TeamChatsTeamID != "" {
		t.Error("memories of two teams merged into one that is allowed")
	}
}

func TestChatAudience(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.s.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	private, err := f.s.CreateConversation(f.ctx, tcBob, "p", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if a := f.audience(t, private.ID, tcBob); a != (ChatAudience{}) {
		t.Errorf("private chat = %+v", a)
	}
	chat := f.unfiledChat(t, "t")
	a := f.audience(t, chat.ID, tcAlice)
	if !a.Shared || a.OutsideInput || a.TeamID == "" {
		t.Fatalf("team chat = %+v, want its team", a)
	}
	for _, sender := range []string{tcDana, tcCarol} {
		if got := f.audience(t, chat.ID, sender); got.TeamID != "" {
			t.Errorf("%s, not in the team: %+v", sender, got)
		}
	}
	if _, err := f.s.SetConversationMultiplayer(f.ctx, tcBob, chat.ID, true, []string{tcAlice}, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.audience(t, chat.ID, tcBob); got.TeamID != a.TeamID {
		t.Errorf("a teammate invited by name: %+v", got)
	}

	// Each of these makes the audience wider than the team, or unknown.
	for name, set := range map[string]string{
		"outside participant": `multiplayer_participants = '["alice@x.com","dana@x.com"]'`,
		"unknown participant": `multiplayer_participants = '["ghost@y.com"]'`,
		"unreadable list":     `multiplayer_participants = '{'`,
		"public link":         `share_token = 'tok'`,
		"stale stamp":         `team_shared_with = 'renamed'`,
		"no team share":       `team_visible = FALSE, team_shared_with = NULL, team_shared_with_id = NULL`,
		"owner left the team": `user_email = 'dana@x.com'`,
	} {
		row := f.unfiledChat(t, name)
		mustExec(`UPDATE chat.conversations SET multiplayer = TRUE, `+set+` WHERE id = $1`, row.ID)
		if got := f.audience(t, row.ID, tcBob); got.TeamID != "" || !got.Shared {
			t.Errorf("%s: %+v, want shared with no team", name, got)
		}
	}

	filed := f.sharedChat(t, tcBob, f.project.ID, "filed")
	if got := f.audience(t, filed.ID, tcAlice); got.TeamID != a.TeamID {
		t.Errorf("filed with the team's project: %+v", got)
	}
	mustExec(`UPDATE chat.projects SET team_id = 'ops' WHERE id = $1`, f.project.ID)
	if got := f.audience(t, filed.ID, tcAlice); got.TeamID != "" {
		t.Errorf("filed with another team's project: %+v", got)
	}
	if _, err := f.s.ChatAudienceFor(f.ctx, "missing", tcBob); !errors.Is(err, ErrConversationNotFound) {
		t.Errorf("missing chat: %v", err)
	}
}

// A public link is an audience while it can be opened, and none once it has
// expired: the same test GetConversationByShareToken applies to the reader.
func TestChatAudiencePublicLink(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	now := time.Now().Unix()
	past, future := now-60, now+3600
	share := func(convID string, expiresAt *int64) {
		t.Helper()
		if err := f.s.SetShareToken(f.ctx, tcBob, convID, "tok-"+convID, expiresAt); err != nil {
			t.Fatal(err)
		}
	}

	for name, tc := range map[string]struct {
		expiresAt *int64
		shared    bool
	}{
		"never expires":   {nil, true},
		"not yet expired": {&future, true},
		"expired":         {&past, false},
	} {
		c, err := f.s.CreateConversation(f.ctx, tcBob, name, "", "", false)
		if err != nil {
			t.Fatal(err)
		}
		share(c.ID, tc.expiresAt)
		if got := f.audience(t, c.ID, tcBob); got.Shared != tc.shared || got.TeamID != "" {
			t.Errorf("private chat, link %s: %+v, want shared %t with no team", name, got, tc.shared)
		}
	}

	// On a team chat, a live link widens the audience past the team; an
	// expired one no longer does.
	team := f.audience(t, f.unfiledChat(t, "team").ID, tcBob).TeamID
	if team == "" {
		t.Fatal("team chat has no team")
	}
	for name, tc := range map[string]struct {
		expiresAt *int64
		team      string
	}{
		"never expires":   {nil, ""},
		"not yet expired": {&future, ""},
		"expired":         {&past, team},
	} {
		c := f.unfiledChat(t, "team "+name)
		share(c.ID, tc.expiresAt)
		if got := f.audience(t, c.ID, tcBob); !got.Shared || got.TeamID != tc.team {
			t.Errorf("team chat, link %s: %+v, want team %q", name, got, tc.team)
		}
	}
}

func TestOutsideInput(t *testing.T) {
	t.Parallel()
	f := newTeamFixture(t)
	outside := func(convID string) bool { return f.audience(t, convID, tcBob).OutsideInput }
	branch := func(user string, c *Conversation) *Conversation {
		t.Helper()
		ids, err := f.s.AppendHistory(f.ctx, c.ID, []agent.HistoryEntry{{Role: "user", Type: "text", Content: []byte(`{"text":"q"}`)}})
		if err != nil {
			t.Fatal(err)
		}
		b, err := f.s.BranchConversation(f.ctx, user, c.ID, ids[0], "")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	participate := func(c *Conversation) {
		t.Helper()
		if _, err := f.s.SetConversationMultiplayer(f.ctx, tcBob, c.ID, true, nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	chat := f.unfiledChat(t, "t")
	if outside(chat.ID) || outside(branch(tcBob, chat).ID) {
		t.Error("the owner's own chat, or their branch of it, counts as someone else's text")
	}
	if !outside(branch(tcAlice, chat).ID) {
		t.Error("a branch of a teammate's chat is not marked")
	}

	// The owner's own writes do not mark it; a participant's patrol does.
	participate(chat)
	patrol := func(user string) {
		t.Helper()
		if _, err := f.s.CreateChatSchedule(f.ctx, ChatScheduleInput{
			ConversationID: chat.ID, UserEmail: user, Title: user, Prompt: "p", CronExpr: "0 9 * * *", Timezone: "UTC",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if patrol(tcBob); outside(chat.ID) {
		t.Error("the owner's patrol marked the chat")
	}
	if patrol(tcAlice); !outside(chat.ID) {
		t.Error("a participant's patrol did not mark the chat")
	}
	if !outside(branch(tcBob, chat).ID) {
		t.Error("the owner's branch lost the mark")
	}

	marked := f.unfiledChat(t, "t2")
	if err := f.s.MarkOutsideInput(f.ctx, marked.ID); err != nil || !outside(marked.ID) {
		t.Errorf("mark: %v", err)
	}

	handed := f.unfiledChat(t, "t3")
	if _, err := f.s.TransferConversation(f.ctx, tcBob, handed.ID, tcAlice); err != nil {
		t.Fatal(err)
	}
	if !outside(handed.ID) {
		t.Error("a transferred chat is not marked")
	}

	if _, err := f.s.ImportConversation(f.ctx, ImportedConversation{ID: "imported", UserEmail: tcBob, Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if !outside("imported") {
		t.Error("an imported chat is not marked")
	}
}
