package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
)

var webAdmin = AdminActor{Email: "alex@ops.example", Via: AdminViaWeb}

// noteChat is a chat to pin notes to.
func noteChat(t *testing.T, s *Store) *Conversation {
	t.Helper()
	c, err := s.CreateConversation(context.Background(), "dana@client.example", "Weekly report", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A note needs text, a bound on its length and an actor; setting the text a
// chat already carries changes nothing.
func TestAdminNote_Set(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	if n, err := s.GetAdminNote(ctx, c.ID); err != nil || n != nil {
		t.Fatalf("a new chat has no note: %+v, %v", n, err)
	}
	if _, err := s.AdminSetNote(ctx, webAdmin, c.ID, "   "); !errors.Is(err, ErrAdminNoteEmpty) {
		t.Fatalf("empty note err = %v", err)
	}
	if _, err := s.AdminSetNote(ctx, webAdmin, c.ID, strings.Repeat("x", MaxAdminNoteRunes+1)); !errors.Is(err, ErrAdminNoteTooLong) {
		t.Fatalf("long note err = %v", err)
	}
	if _, err := s.AdminSetNote(ctx, AdminActor{}, c.ID, "hello"); err == nil {
		t.Fatal("a note needs an actor")
	}

	first, err := s.AdminSetNote(ctx, webAdmin, c.ID, "  I fixed the 06:30 patrol.\nReply here if it fails again.  ")
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != "I fixed the 06:30 patrol.\nReply here if it fails again." || first.Author != webAdmin.Email || first.Via != AdminViaWeb || first.SeenAt != nil {
		t.Fatalf("first note = %+v", first)
	}

	// The same text again changes nothing and records nothing.
	same, err := s.AdminSetNote(ctx, cliAdmin, c.ID, first.Text)
	if err != nil || same.Version != first.Version || same.Author != webAdmin.Email {
		t.Fatalf("re-set = %+v, %v", same, err)
	}
	if actions, _ := s.ListAdminActions(ctx, c.ID, 10); len(actions) != 1 || actions[0].Action != "note_set" {
		t.Fatalf("recorded = %+v", actions)
	}
}

// The first acknowledgement is kept; new text is unread, and an
// acknowledgement of the text it replaced does not mark it.
func TestAdminNote_AckAndReplace(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	first, err := s.AdminSetNote(ctx, webAdmin, c.ID, "I fixed the 06:30 patrol.")
	if err != nil {
		t.Fatal(err)
	}

	// The owner reads it.
	seen, err := s.AckAdminNote(ctx, c.ID, "Dana@client.example", first.Version)
	if err != nil || seen == nil || seen.SeenAt == nil || seen.SeenBy != "dana@client.example" {
		t.Fatalf("ack = %+v, %v", seen, err)
	}
	// A second acknowledgement does not replace the first.
	again, _ := s.AckAdminNote(ctx, c.ID, "other@client.example", first.Version)
	if again.SeenBy != "dana@client.example" {
		t.Fatalf("second ack overwrote the first: %+v", again)
	}

	// New text is unread, and an acknowledgement of the old text does not
	// mark it.
	second, err := s.AdminSetNote(ctx, cliAdmin, c.ID, "Try the Monday run again.")
	if err != nil {
		t.Fatal(err)
	}
	if second.SeenAt != nil || second.SeenBy != "" || second.Version <= first.Version || second.CreatedAt != first.CreatedAt || second.Author != cliAdmin.Email || second.Via != AdminViaCLI {
		t.Fatalf("replaced note = %+v (first %+v)", second, first)
	}
	stale, _ := s.AckAdminNote(ctx, c.ID, "dana@client.example", first.Version)
	if stale == nil || stale.SeenAt != nil {
		t.Fatalf("an acknowledgement of replaced text marked the new text: %+v", stale)
	}
}

// A pinned note never becomes part of the chat's history, which is all the
// model reads; clearing it removes it; every change is recorded.
func TestAdminNote_OutsideHistoryAndClear(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	if _, err := s.AdminSetNote(ctx, webAdmin, c.ID, "I fixed the 06:30 patrol."); err != nil {
		t.Fatal(err)
	}
	second, err := s.AdminSetNote(ctx, cliAdmin, c.ID, "Try the Monday run again.")
	if err != nil {
		t.Fatal(err)
	}

	// The note is not history: the model's context never carries it.
	hist, err := s.LoadHistory(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range hist {
		if strings.Contains(string(e.Content), "Monday run") || strings.Contains(string(e.Content), "06:30 patrol") {
			t.Fatalf("the pinned note reached the chat's history: %s", e.Content)
		}
	}

	listed, err := s.AdminGetChat(ctx, c.ID)
	if err != nil || !listed.HasNote || listed.NoteSeen {
		t.Fatalf("chat = %+v, %v; want has_note, unseen", listed, err)
	}

	if ok, err := s.AdminClearNote(ctx, webAdmin, c.ID); err != nil || !ok {
		t.Fatalf("clear = %t, %v", ok, err)
	}
	if ok, err := s.AdminClearNote(ctx, webAdmin, c.ID); err != nil || ok {
		t.Fatalf("second clear = %t, %v; want nothing to clear", ok, err)
	}
	if n, _ := s.GetAdminNote(ctx, c.ID); n != nil {
		t.Fatalf("note after clear = %+v", n)
	}
	if got, _ := s.AckAdminNote(ctx, c.ID, "dana@client.example", second.Version); got != nil {
		t.Fatalf("ack of a cleared note = %+v", got)
	}

	actions, err := s.ListAdminActions(ctx, c.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for i := len(actions) - 1; i >= 0; i-- {
		kinds = append(kinds, actions[i].Action)
	}
	if got := strings.Join(kinds, ","); got != "note_set,note_replace,note_clear" {
		t.Fatalf("recorded actions = %s", got)
	}
}

// A note cannot be pinned to a chat in the recycle bin, and goes with a chat
// deleted for good.
func TestAdminNote_DeletedChats(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "dana@client.example", "Gone", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminSetNote(ctx, webAdmin, c.ID, "Keep me."); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminMoveChatToBin(ctx, c.ID, "binned"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminSetNote(ctx, webAdmin, c.ID, "Too late."); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("note on a binned chat err = %v", err)
	}
	// The bin keeps the note, so a restore gives the chat back whole.
	if n, _ := s.GetAdminNote(ctx, c.ID); n == nil || n.Text != "Keep me." {
		t.Fatalf("note in the bin = %+v", n)
	}
	if err := s.AdminPurgeChat(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.GetAdminNote(ctx, c.ID); n != nil {
		t.Fatalf("note after a permanent delete = %+v", n)
	}
}

// attentionFixture is six chats in known states: one stuck behind an approval
// card, one whose last turn failed, one fine and carrying a note (all Dana's),
// one running with a patrol and one archived (Li's), and one in the recycle
// bin (Sam's).
type attentionFixture struct {
	stuck, failed, fine *Conversation
	card                *Approval
	now                 int64
}

func seedAttentionChats(t *testing.T, s *Store) attentionFixture {
	t.Helper()
	ctx := context.Background()
	mk := func(owner, title string) *Conversation {
		t.Helper()
		c, err := s.CreateConversation(ctx, owner, title, "victoria", "m1", false)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := attentionFixture{now: time.Now().Unix()}
	f.stuck = mk("dana@client.example", "Send the weekly report")
	f.failed = mk("dana@client.example", "Budget import")
	f.fine = mk("dana@client.example", "Scratch")
	running := mk("li@client.example", "Pacing sweep")
	archived := mk("li@client.example", "Old plan")
	binned := mk("sam@client.example", "Mistake")

	card, err := s.CreateApproval(ctx, f.stuck.ID, "dana@client.example", "send_email", "call_1", `{}`, f.now+3600, ApprovalSeat{})
	must(err)
	f.card = card
	must(s.CreateTurn(ctx, "t-failed", f.failed.ID, f.now))
	must(s.FinishTurn(ctx, "t-failed", TurnStatusError, f.now+1, false))
	must(s.CreateTurn(ctx, "t-fine", f.fine.ID, f.now))
	must(s.FinishTurn(ctx, "t-fine", TurnStatusCompleted, f.now+1, false))
	must(s.CreateTurn(ctx, "t-running", running.ID, f.now))
	_, err = s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: running.ID, UserEmail: "li@client.example", Prompt: "sweep", CronExpr: "30 6 * * 1-5"})
	must(err)
	_, err = s.AdminSetNote(ctx, webAdmin, f.fine.ID, "Welcome.")
	must(err)
	_, err = s.SetArchived(ctx, "li@client.example", archived.ID, true)
	must(err)
	_, err = s.AdminMoveChatToBin(ctx, binned.ID, "binned")
	must(err)
	return f
}

// The listing's state filter keeps exactly the chats in each state.
func TestAdminChats_StateFilter(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example", "li@client.example", "sam@client.example")
	ctx := context.Background()
	seedAttentionChats(t, s)
	titles := func(f AdminChatFilter) string {
		t.Helper()
		chats, err := s.AdminListChats(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(chats))
		for _, c := range chats {
			out = append(out, c.Title)
		}
		// Order-independent: the fixture's chats share one updated_at second.
		sort.Strings(out)
		return strings.Join(out, "|")
	}
	for state, want := range map[string]string{
		"":                      "Budget import|Pacing sweep|Scratch|Send the weekly report",
		AdminChatStateAttention: "Budget import|Send the weekly report",
		AdminChatStateRunning:   "Pacing sweep",
		AdminChatStatePatrols:   "Pacing sweep",
		AdminChatStateNoted:     "Scratch",
		AdminChatStateArchived:  "Old plan",
	} {
		if got := titles(AdminChatFilter{State: state}); got != want {
			t.Errorf("state %q lists %q, want %q", state, got, want)
		}
	}
	if _, err := s.AdminListChats(ctx, AdminChatFilter{State: "nonsense"}); !errors.Is(err, ErrAdminChatState) {
		t.Fatalf("unknown state err = %v", err)
	}
	// A search matches the owner's email too.
	if got := titles(AdminChatFilter{Search: "LI@client"}); got != "Pacing sweep" {
		t.Errorf("search by owner lists %q", got)
	}
}

// A chat says why it needs attention, and lists the cards it is waiting on.
func TestAdminChats_AttentionSignals(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example", "li@client.example", "sam@client.example")
	ctx := context.Background()
	f := seedAttentionChats(t, s)
	// A display-only preview waits for nobody: it makes no chat need
	// attention and is not listed or counted among the cards.
	for conv, owner := range map[string]string{f.stuck.ID: f.stuck.UserEmail, f.fine.ID: f.fine.UserEmail} {
		if _, err := s.CreateApproval(ctx, conv, owner, "preview_email", "call-preview", `{}`, 0, ApprovalSeat{}); err != nil {
			t.Fatal(err)
		}
	}
	if attention, err := s.AdminListChats(ctx, AdminChatFilter{State: AdminChatStateAttention}); err != nil || len(attention) != 2 {
		t.Fatalf("chats needing attention = %d, %v, want 2", len(attention), err)
	}
	if o, err := s.AdminChatOverview(ctx, AdminChatFilter{}); err != nil || o.CardsWaiting != 1 {
		t.Fatalf("cards waiting = %+v, %v, want 1", o, err)
	}
	got, err := s.AdminGetChat(ctx, f.stuck.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Attention, ",") != AdminAttentionCardsWaiting || got.WaitingSince != f.card.CreatedAt {
		t.Fatalf("stuck chat = attention %v, waiting since %d (card %d)", got.Attention, got.WaitingSince, f.card.CreatedAt)
	}
	if c, _ := s.AdminGetChat(ctx, f.failed.ID); strings.Join(c.Attention, ",") != AdminAttentionTurnFailed || c.LastTurnStatus != "error" {
		t.Fatalf("failed chat = %+v", c)
	}
	if c, _ := s.AdminGetChat(ctx, f.fine.ID); len(c.Attention) != 0 || !c.HasNote {
		t.Fatalf("fine chat = %+v", c)
	}
	cards, err := s.AdminListPendingCards(ctx, f.stuck.ID)
	if err != nil || len(cards) != 1 || cards[0].Tool != "send_email" || cards[0].ForEmail != "dana@client.example" || cards[0].ExpiresAt != f.now+3600 {
		t.Fatalf("pending cards = %+v, %v", cards, err)
	}
}

// The overview's counts agree with the listing, per owner and as a whole.
func TestAdminChatOverview(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example", "li@client.example", "sam@client.example")
	ctx := context.Background()
	seedAttentionChats(t, s)
	o, err := s.AdminChatOverview(ctx, AdminChatFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := AdminChatCounts{Chats: 4, Attention: 2, Running: 1, Patrols: 1, Noted: 1, CardsWaiting: 1}
	if o.AdminChatCounts != want || o.Archived != 1 || o.Deleted != 1 {
		t.Fatalf("overview = %+v archived=%d deleted=%d, want %+v 1 1", o.AdminChatCounts, o.Archived, o.Deleted, want)
	}
	// People needing attention first.
	if len(o.People) != 2 {
		t.Fatalf("people = %+v", o.People)
	}
	if dana := o.People[0]; dana.Email != "dana@client.example" || dana.Chats != 3 || dana.Attention != 2 {
		t.Fatalf("first person = %+v", dana)
	}
	if li := o.People[1]; li.Email != "li@client.example" || li.Chats != 1 || li.Running != 1 {
		t.Fatalf("second person = %+v", li)
	}
	// Including archived chats widens the scope; one owner narrows it.
	if all, _ := s.AdminChatOverview(ctx, AdminChatFilter{IncludeArchived: true}); all.Chats != 5 {
		t.Fatalf("with archived = %d chats", all.Chats)
	}
	if li, _ := s.AdminChatOverview(ctx, AdminChatFilter{OwnerEmail: "LI@client.example"}); li.Chats != 1 || len(li.People) != 1 {
		t.Fatalf("one owner = %+v", li)
	}
}

// A transcript pages back from the latest entries with BeforeID.
func TestAdminChatTranscript_PagesBack(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "dana@client.example", "Long chat", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	words := []string{"one", "two", "three", "four", "five"}
	entries := make([]agent.HistoryEntry, 0, len(words))
	for _, text := range words {
		entries = append(entries, entry(t, "user", "text", agent.TextContent{Text: text}))
	}
	if _, err := s.AppendHistory(ctx, c.ID, entries); err != nil {
		t.Fatal(err)
	}
	texts := func(es []AdminTranscriptEntry) string {
		out := make([]string, 0, len(es))
		for _, e := range es {
			out = append(out, e.Text)
		}
		return strings.Join(out, ",")
	}
	latest, err := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{Tail: 2})
	if err != nil || texts(latest) != "four,five" {
		t.Fatalf("latest = %q, %v", texts(latest), err)
	}
	older, err := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{Tail: 2, BeforeID: latest[0].ID})
	if err != nil || texts(older) != "two,three" {
		t.Fatalf("older = %q, %v", texts(older), err)
	}
	oldest, _ := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{Tail: 2, BeforeID: older[0].ID})
	if texts(oldest) != "one" {
		t.Fatalf("oldest = %q", texts(oldest))
	}
}

// A chat's latest turn is the last one created, even when two turns start in
// the same second: a retry that succeeded clears "needs attention", and a
// failure after a success raises it.
func TestAdminChats_LatestTurnIsTheLastCreated(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	now := time.Now().Unix()
	// Turn ids chosen so that sorting by id would pick the wrong turn in
	// both chats.
	for _, tc := range []struct {
		title         string
		first, second TurnStatus
		firstID       string
		secondID      string
		wantStatus    string
		wantAttention bool
	}{
		{"Retried and fine", TurnStatusError, TurnStatusCompleted, "zz-first", "aa-second", "completed", false},
		{"Fine, then failed", TurnStatusCompleted, TurnStatusError, "zz-first-2", "aa-second-2", "error", true},
	} {
		c, err := s.CreateConversation(ctx, "dana@client.example", tc.title, "victoria", "m1", false)
		if err != nil {
			t.Fatal(err)
		}
		for _, turn := range []struct {
			id     string
			status TurnStatus
		}{{tc.firstID, tc.first}, {tc.secondID, tc.second}} {
			if err := s.CreateTurn(ctx, turn.id, c.ID, now); err != nil {
				t.Fatal(err)
			}
			if err := s.FinishTurn(ctx, turn.id, turn.status, now, false); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.AdminGetChat(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastTurnStatus != tc.wantStatus || (len(got.Attention) > 0) != tc.wantAttention {
			t.Errorf("%s: last turn %q, attention %v; want %q, attention=%t", tc.title, got.LastTurnStatus, got.Attention, tc.wantStatus, tc.wantAttention)
		}
	}
	listed, err := s.AdminListChats(ctx, AdminChatFilter{State: AdminChatStateAttention})
	if err != nil || len(listed) != 1 || listed[0].Title != "Fine, then failed" {
		t.Fatalf("attention list = %+v, %v", listed, err)
	}
	if o, _ := s.AdminChatOverview(ctx, AdminChatFilter{}); o.Attention != 1 {
		t.Fatalf("overview counts %d chats needing attention, want 1", o.Attention)
	}
}

// An attached image is named in the transcript by its file name, never by its
// path, and a message that is only an image is still an entry.
func TestAdminChatTranscript_NamesImagesWithoutPaths(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	if _, err := s.AppendHistory(ctx, c.ID, []agent.HistoryEntry{
		entry(t, "user", "text", agent.TextContent{Text: "", Images: []agent.ImageRefMeta{
			{Path: "/opt/chat/uploads/tok-123/chart.png", MediaType: "image/png", Name: "Q4 chart.png"},
			{Path: "/opt/chat/uploads/tok-456/photo.jpg", MediaType: "image/jpeg"},
		}}),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{})
	if err != nil || len(got) != 1 {
		t.Fatalf("transcript = %+v, %v", got, err)
	}
	if strings.Join(got[0].Images, "|") != "Q4 chart.png|photo.jpg" {
		t.Fatalf("images = %q", got[0].Images)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "/opt/chat") || strings.Contains(string(raw), "tok-") {
		t.Fatalf("the transcript carries an upload path: %s", raw)
	}
}

// Replacing a note with the version it was read at succeeds; with a stale
// version, or expecting none where one is pinned, it is refused and the note
// stands.
func TestAdminNote_CompareAndSwap(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	none := int64(0)
	first, err := s.AdminSetNoteIfUnchanged(ctx, webAdmin, c.ID, "One.", &none)
	if err != nil {
		t.Fatal(err)
	}
	// A second administrator who also saw "no note" is refused.
	if _, err := s.AdminSetNoteIfUnchanged(ctx, cliAdmin, c.ID, "Other.", &none); !errors.Is(err, ErrAdminNoteChanged) {
		t.Fatalf("pin over an unseen note err = %v", err)
	}
	second, err := s.AdminSetNoteIfUnchanged(ctx, webAdmin, c.ID, "Two.", &first.Version)
	if err != nil || second.Text != "Two." {
		t.Fatalf("replace at the read version = %+v, %v", second, err)
	}
	// A draft made from the first text is stale now.
	if _, err := s.AdminSetNoteIfUnchanged(ctx, cliAdmin, c.ID, "Stale.", &first.Version); !errors.Is(err, ErrAdminNoteChanged) {
		t.Fatalf("stale replace err = %v", err)
	}
	if n, _ := s.GetAdminNote(ctx, c.ID); n == nil || n.Text != "Two." || n.Author != webAdmin.Email {
		t.Fatalf("note after refused writes = %+v", n)
	}
	if actions, _ := s.ListAdminActions(ctx, c.ID, 10); len(actions) != 2 {
		t.Fatalf("recorded %d changes, want 2 (refused writes record nothing)", len(actions))
	}
}

// Removing a note is a compare-and-swap too: an unpin confirmed against a
// note that has since been replaced removes nothing.
func TestAdminNote_ClearCompareAndSwap(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	first, err := s.AdminSetNote(ctx, webAdmin, c.ID, "First.")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AdminSetNote(ctx, cliAdmin, c.ID, "Replacement.")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AdminClearNoteIfUnchanged(ctx, webAdmin, c.ID, &first.Version); !errors.Is(err, ErrAdminNoteChanged) || ok {
		t.Fatalf("stale unpin = %t, %v", ok, err)
	}
	if n, _ := s.GetAdminNote(ctx, c.ID); n == nil || n.Text != "Replacement." {
		t.Fatalf("the replacement was removed: %+v", n)
	}
	if ok, err := s.AdminClearNoteIfUnchanged(ctx, webAdmin, c.ID, &second.Version); err != nil || !ok {
		t.Fatalf("unpin at the read version = %t, %v", ok, err)
	}
}

// A compaction summary is returned as a content-free boundary, so a reader
// does not join the replies either side of it into one.
func TestAdminChatTranscript_KeepsSummaryBoundaries(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	if _, err := s.AppendHistory(ctx, c.ID, []agent.HistoryEntry{
		entry(t, "assistant", "text", agent.TextContent{Text: "Before."}),
		entry(t, "assistant", "summary", agent.TextContent{Text: "SECRET SUMMARY TEXT"}),
		entry(t, "assistant", "text", agent.TextContent{Text: "After."}),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{})
	if err != nil || len(got) != 3 {
		t.Fatalf("transcript = %+v, %v", got, err)
	}
	if got[1].Type != agent.EntryTypeSummaryBoundary || got[1].Text != "" {
		t.Fatalf("summary entry = %+v, want a content-free boundary", got[1])
	}
}

// A note's version is never reused: not by the text that replaces it, and not
// by a note pinned after it was removed, however quickly. An acknowledgement
// or an edit made against a removed note therefore cannot land on a new one,
// and the record of the changes stays in the order they happened.
func TestAdminNote_VersionsAreNeverReused(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	first, err := s.AdminSetNote(ctx, webAdmin, c.ID, "First.")
	if err != nil {
		t.Fatal(err)
	}
	replaced, err := s.AdminSetNote(ctx, webAdmin, c.ID, "Replaced.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminClearNote(ctx, webAdmin, c.ID); err != nil {
		t.Fatal(err)
	}
	again, err := s.AdminSetNote(ctx, webAdmin, c.ID, "Again.")
	if err != nil {
		t.Fatal(err)
	}
	if first.Version <= 0 || replaced.Version <= first.Version || again.Version <= replaced.Version {
		t.Fatalf("versions = %d, %d, %d; want strictly increasing", first.Version, replaced.Version, again.Version)
	}
	for _, old := range []int64{first.Version, replaced.Version} {
		if n, _ := s.AckAdminNote(ctx, c.ID, "dana@client.example", old); n == nil || n.SeenAt != nil {
			t.Fatalf("an acknowledgement of removed version %d marked the new note: %+v", old, n)
		}
		if _, err := s.AdminSetNoteIfUnchanged(ctx, cliAdmin, c.ID, "Stale.", &old); !errors.Is(err, ErrAdminNoteChanged) {
			t.Fatalf("stale replace against version %d err = %v", old, err)
		}
	}
	// Timestamps are the clock's, so the newest-first record is in order.
	actions, err := s.ListAdminActions(ctx, c.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	order := make([]string, 0, len(actions))
	for _, act := range actions {
		order = append(order, act.Action)
	}
	if got := strings.Join(order, ","); got != "note_set,note_clear,note_replace,note_set" {
		t.Fatalf("recorded order (newest first) = %s", got)
	}
	// A note in another chat takes its own version.
	other := noteChat(t, s)
	elsewhere, err := s.AdminSetNote(ctx, webAdmin, other.ID, "Elsewhere.")
	if err != nil || elsewhere.Version <= again.Version {
		t.Fatalf("another chat's note = %+v, %v", elsewhere, err)
	}
}

// A chat's turns keep increasing indexes after old ones are swept, so its
// latest turn is still the one a listing reports.
func TestAdminChats_LatestTurnAfterASweep(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	now := time.Now().Unix()
	old := now - 30*24*3600
	// Two old turns that a sweep removes, then one recent turn that stays.
	for _, id := range []string{"swept-1", "swept-2"} {
		if err := s.CreateTurn(ctx, id, c.ID, old); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishTurn(ctx, id, TurnStatusCompleted, old, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateTurn(ctx, "kept-failed", c.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTurn(ctx, "kept-failed", TurnStatusError, now, false); err != nil {
		t.Fatal(err)
	}
	if n, err := s.SweepTurnEvents(ctx, 14*24*time.Hour); err != nil || n != 2 {
		t.Fatalf("sweep removed %d turns, %v; want 2", n, err)
	}
	// The retry starts in the same second as the failure it follows. Counting
	// the turns left (1) would number it below the kept turn (2).
	if err := s.CreateTurn(ctx, "retry-ok", c.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTurn(ctx, "retry-ok", TurnStatusCompleted, now, false); err != nil {
		t.Fatal(err)
	}
	got, err := s.AdminGetChat(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastTurnStatus != "completed" || len(got.Attention) != 0 {
		t.Fatalf("after a successful retry: last turn %q, attention %v", got.LastTurnStatus, got.Attention)
	}
}

// The latest turn is the last one created even when the host's clock has
// stepped backwards and dated it before an earlier turn.
func TestAdminChats_LatestTurnWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "dana@client.example")
	ctx := context.Background()
	c := noteChat(t, s)
	now := time.Now().Unix()
	if err := s.CreateTurn(ctx, "failed-first", c.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTurn(ctx, "failed-first", TurnStatusError, now, false); err != nil {
		t.Fatal(err)
	}
	// The retry is created afterwards, with a timestamp five minutes earlier.
	if err := s.CreateTurn(ctx, "retry-after-clock-step", c.ID, now-300); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTurn(ctx, "retry-after-clock-step", TurnStatusCompleted, now-299, false); err != nil {
		t.Fatal(err)
	}
	got, err := s.AdminGetChat(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastTurnStatus != "completed" || len(got.Attention) != 0 {
		t.Fatalf("last turn %q, attention %v; want the retry (completed)", got.LastTurnStatus, got.Attention)
	}
}

// An overview that lists fewer owners than are in scope says so, and its
// counts still cover every chat. (Not parallel: it lowers the package's limit.)
func TestAdminChatOverview_SaysWhenPeopleAreTruncated(t *testing.T) {
	s := newTestStore(t)
	seedAccount(t, s, "a@client.example", "b@client.example", "c@client.example")
	ctx := context.Background()
	for _, owner := range []string{"a@client.example", "b@client.example", "c@client.example"} {
		if _, err := s.CreateConversation(ctx, owner, "Chat", "victoria", "m1", false); err != nil {
			t.Fatal(err)
		}
	}
	prev := AdminOverviewPeopleLimit
	t.Cleanup(func() { AdminOverviewPeopleLimit = prev })

	AdminOverviewPeopleLimit = 2
	o, err := s.AdminChatOverview(ctx, AdminChatFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if !o.PeopleTruncated || len(o.People) != 2 || o.Chats != 3 {
		t.Fatalf("truncated overview = %d people, truncated=%t, %d chats; want 2, true, 3", len(o.People), o.PeopleTruncated, o.Chats)
	}
	// Exactly as many owners as the limit is a whole listing, not a cut one.
	AdminOverviewPeopleLimit = 3
	if o, _ := s.AdminChatOverview(ctx, AdminChatFilter{}); o.PeopleTruncated || len(o.People) != 3 {
		t.Fatalf("overview at the limit = %d people, truncated=%t", len(o.People), o.PeopleTruncated)
	}
}
