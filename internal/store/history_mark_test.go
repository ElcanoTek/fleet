package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// The mark moves with everything that changes what a transcript shows, and
// with nothing else: a tab compares it with what it holds to decide whether
// to read the chat again (docs/CHAT-STREAM-RECOVERY.md).
func TestHistoryMark(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const owner = "owner@x.com"
	convID := newWindowConversation(t, s)
	other, err := s.CreateConversation(ctx, owner, "other", "generic", "", false)
	if err != nil {
		t.Fatalf("create the other conversation: %v", err)
	}
	seedWindowTurns(t, s, other.ID, 1)

	mark := func() HistoryMark {
		t.Helper()
		m, err := s.HistoryMark(ctx, convID)
		if err != nil {
			t.Fatalf("HistoryMark: %v", err)
		}
		return m
	}
	turn := func(id string) []int64 {
		t.Helper()
		if err := s.CreateTurn(ctx, id, convID, 1); err != nil {
			t.Fatalf("insert turn: %v", err)
		}
		user, err := s.CommitUserMessage(ctx, convID, id, windowEntry(t, "user", "text", agent.TextContent{Text: id}))
		if err != nil {
			t.Fatalf("commit prompt: %v", err)
		}
		rest, err := s.CommitTurnHistory(ctx, convID, id, []agent.HistoryEntry{
			windowEntry(t, "assistant", "tool_call", agent.ToolCallContent{ID: "c-" + id, Name: "bash", Input: "{}"}),
			windowEntry(t, "tool", "tool_result", agent.ToolResultContent{ID: "c-" + id, Name: "bash", Text: "APPROVAL_REQUIRED"}),
			windowEntry(t, "assistant", "text", agent.TextContent{Text: "reply"}),
		})
		if err != nil {
			t.Fatalf("commit turn: %v", err)
		}
		return append([]int64{user}, rest...)
	}

	sum := func(ids ...int64) (n int64) {
		for _, id := range ids {
			n += id
		}
		return n
	}
	if got := mark(); got != (HistoryMark{}) {
		t.Fatalf("empty chat's mark = %+v, want zero", got)
	}
	first := turn("t1")
	second := turn("t2")
	after2 := mark()
	if want := (HistoryMark{LastID: second[3], Rows: 8, IDSum: sum(first...) + sum(second...)}); after2 != want {
		t.Fatalf("mark = %+v, want %+v: every row of a turn counts, its tool result too", after2, want)
	}

	// Not news: a rename, a pin, a settled approval's outcome row.
	if err := s.RenameTitle(ctx, owner, convID, "renamed"); err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateApproval(ctx, convID, owner, "bash", "c-t2", "{}", 0, ApprovalSeat{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimApproval(ctx, owner, a.ID, "approved", ApprovalExecutingSentinel); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := s.SetApprovalResult(ctx, owner, a.ID, "done", false); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != after2 {
		t.Errorf("mark moved to %+v on a rename or a settled approval, want %+v", got, after2)
	}

	// An Edit elsewhere of a turn that is not the newest leaves the newest id
	// where it was: the count gives it away.
	if err := s.TruncateUserTurn(ctx, owner, convID, first[0], false); err != nil {
		t.Fatal(err)
	}
	if got, want := mark(), (HistoryMark{LastID: second[3], Rows: 4, IDSum: sum(second...)}); got != want {
		t.Errorf("mark after an older turn was deleted = %+v, want %+v", got, want)
	}
	// A deleted tail and a notice move it too.
	if err := s.TruncateAfter(ctx, owner, convID, second[0]); err != nil {
		t.Fatal(err)
	}
	if got, want := mark(), (HistoryMark{LastID: second[0], Rows: 1, IDSum: second[0]}); got != want {
		t.Errorf("mark after the tail was deleted = %+v, want %+v", got, want)
	}
	if err := s.AppendApprovalResumeDroppedNotice(ctx, convID); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got.LastID <= second[3] || got.Rows != 2 {
		t.Errorf("mark after a notice = %+v, want a newer id and 2 rows", got)
	}
}

func TestListOpenCards(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const owner, mate = "owner@x.com", "mate@x.com"
	convID := newWindowConversation(t, s)
	seedAccount(t, s, mate)

	open := func(user string) OpenCards {
		t.Helper()
		c, err := s.ListOpenCards(ctx, user, convID)
		if err != nil {
			t.Fatalf("ListOpenCards: %v", err)
		}
		return c
	}
	stage := func(user string) string {
		t.Helper()
		a, err := s.CreateApproval(ctx, convID, user, "bash", "call", "{}", 0, ApprovalSeat{})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	none := OpenCards{Approvals: []string{}, Running: []string{}, Memories: []string{}}
	if got := open(owner); !reflect.DeepEqual(got, none) {
		t.Fatalf("no cards: %+v", got)
	}

	card := stage(owner)
	theirs := stage(mate)
	mem, err := s.CreateMemoryProposal(ctx, owner, convID, MemoryProposalParams{Content: "Likes tables."})
	if err != nil {
		t.Fatal(err)
	}
	want := OpenCards{Approvals: []string{card}, Running: []string{}, Memories: []string{mem.ID}}
	if got := open("Owner@X.com"); !reflect.DeepEqual(got, want) {
		t.Errorf("owner's cards = %+v, want %+v (never the teammate's)", got, want)
	}
	if got := open(mate); !reflect.DeepEqual(got.Approvals, []string{theirs}) || len(got.Memories) != 0 {
		t.Errorf("teammate's cards = %+v, want only %s", got, theirs)
	}

	if ok, err := s.ClaimApproval(ctx, owner, card, "approved", ApprovalExecutingSentinel); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if got := open(owner); len(got.Approvals) != 0 || !reflect.DeepEqual(got.Running, []string{card}) {
		t.Errorf("claimed card = %+v, want it running", got)
	}
	if err := s.SetApprovalResult(ctx, owner, card, "done", false); err != nil {
		t.Fatal(err)
	}
	if got := open(owner); len(got.Approvals)+len(got.Running) != 0 {
		t.Errorf("settled card still open: %+v", got)
	}
}
