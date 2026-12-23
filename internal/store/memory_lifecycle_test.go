package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryFixture struct {
	*Store
	conv *Conversation
}

const memOwner, memOther = "mem-owner@x.com", "mem-other@x.com"

func newMemoryFixture(t *testing.T) *memoryFixture {
	t.Helper()
	s := newTestStore(t)
	seedAccount(t, s, memOwner, memOther)
	conv, err := s.CreateConversation(context.Background(), memOwner, "t", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	return &memoryFixture{Store: s, conv: conv}
}

func (f *memoryFixture) save(t *testing.T, content, kind string) *Memory {
	t.Helper()
	m, err := f.CreateMemory(context.Background(), memOwner, content, "manual", kind)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *memoryFixture) propose(t *testing.T, content string) *Memory {
	t.Helper()
	m, err := f.CreateMemoryProposal(context.Background(), memOwner, f.conv.ID, MemoryProposalParams{Content: content, Origin: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *memoryFixture) patch(t *testing.T, id string, p MemoryPatch) *Memory {
	t.Helper()
	m, err := f.UpdateMemory(context.Background(), memOwner, id, p)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *memoryFixture) get(t *testing.T, id string) *Memory {
	t.Helper()
	m, err := f.GetMemory(context.Background(), memOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *memoryFixture) dismissals(t *testing.T) []string {
	t.Helper()
	got, err := f.ListMemoryDismissals(context.Background(), memOwner, 500)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	return got
}

func TestMemoryExpired(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	for validTo, want := range map[int64]bool{0: false, 999: true, 1000: false, 1001: false} {
		if got := (&Memory{ValidTo: &validTo}).Expired(now); got != want {
			t.Errorf("valid_to %d: expired = %t, want %t", validTo, got, want)
		}
	}
	if (&Memory{}).Expired(now) {
		t.Error("a memory without an end expired")
	}
}

func TestUserMemoryPrefs(t *testing.T) {
	t.Parallel()
	f := newMemoryFixture(t)
	ctx := context.Background()
	yes, no := true, false
	check := func(when string, got UserMemoryPrefs, err error, suggest, save bool) {
		t.Helper()
		if err != nil || got.AutoSuggest != suggest || got.AutoSavePreferences != save {
			t.Errorf("%s: %+v, %v; want suggest=%t save=%t", when, got, err, suggest, save)
		}
	}
	got, err := f.GetUserMemoryPrefs(ctx, memOwner)
	check("defaults", got, err, true, false)
	got, err = f.SetUserMemoryPrefs(ctx, " MEM-owner@x.com ", UserMemoryPrefsPatch{AutoSavePreferences: &yes})
	check("saving on", got, err, true, true)
	got, err = f.SetUserMemoryPrefs(ctx, memOwner, UserMemoryPrefsPatch{AutoSuggest: &no})
	check("suggestions off keeps the other", got, err, false, true)
	got, err = f.GetUserMemoryPrefs(ctx, memOwner)
	check("read back", got, err, false, true)
	got, err = f.GetUserMemoryPrefs(ctx, memOther)
	check("someone else", got, err, true, false)
	if _, err := f.SetUserMemoryPrefs(ctx, "gone@x.com", UserMemoryPrefsPatch{}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("no account: %v, want ErrUserNotFound", err)
	}
}

// Undo deletes what the extractor saved and remembers it as refused; it is not
// a way to delete anything else.
func TestUndoAutoMemory(t *testing.T) {
	t.Parallel()
	f := newMemoryFixture(t)
	ctx := context.Background()
	auto, err := f.CreateAutoMemory(ctx, memOwner, f.conv.ID, " prefers CSV ", "preference")
	if err != nil {
		t.Fatal(err)
	}
	if auto.Content != "prefers CSV" || auto.Source != "chat" || auto.Origin != "auto" || auto.Kind != "preference" || auto.ConversationID != f.conv.ID {
		t.Fatalf("auto-saved memory = %+v", auto)
	}
	for name, id := range map[string]string{
		"typed by the user": f.save(t, "likes tea", "").ID,
		"still a proposal":  f.propose(t, "speaks French").ID,
		"unknown":           "no-such-id",
	} {
		if err := f.UndoAutoMemory(ctx, memOwner, id); !errors.Is(err, ErrMemoryNotFound) {
			t.Errorf("undo of one %s: %v, want ErrMemoryNotFound", name, err)
		}
	}
	if err := f.UndoAutoMemory(ctx, memOther, auto.ID); !errors.Is(err, ErrMemoryNotFound) {
		t.Errorf("undo by someone else: %v, want ErrMemoryNotFound", err)
	}
	if got := f.dismissals(t); len(got) != 0 {
		t.Fatalf("refused undos recorded %q", got)
	}
	if err := f.UndoAutoMemory(ctx, memOwner, auto.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.GetMemory(ctx, memOwner, auto.ID); !errors.Is(err, ErrMemoryNotFound) {
		t.Errorf("after undo the memory reads %v", err)
	}
	if got := f.dismissals(t); !slices.Equal(got, []string{"prefers CSV"}) {
		t.Errorf("dismissals = %q", got)
	}
	// A plain delete of a saved memory still records nothing.
	auto, err = f.CreateAutoMemory(ctx, memOwner, f.conv.ID, "prefers PDF", "preference")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteMemory(ctx, memOwner, auto.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.dismissals(t); len(got) != 1 {
		t.Errorf("a plain delete recorded a dismissal: %q", got)
	}
}

func TestDismissMemoryProposals(t *testing.T) {
	t.Parallel()
	f := newMemoryFixture(t)
	ctx := context.Background()
	saved := f.save(t, "likes tea", "")
	a, b := f.propose(t, "speaks French"), f.propose(t, "plays chess")
	orphan, err := f.CreateMemoryProposal(ctx, memOwner, "no-such-chat", MemoryProposalParams{Content: "an orphan"})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{a.ID, a.ID, b.ID, orphan.ID, saved.ID, "no-such-id"}

	if n, err := f.DismissMemoryProposals(ctx, memOther, ids); err != nil || n != 0 {
		t.Fatalf("someone else dismissed %d (%v)", n, err)
	}
	if n, err := f.DismissMemoryProposals(ctx, memOwner, nil); err != nil || n != 0 {
		t.Fatalf("no ids: dismissed %d (%v)", n, err)
	}
	if n, err := f.DismissMemoryProposals(ctx, memOwner, ids); err != nil || n != 3 {
		t.Fatalf("dismissed %d (%v), want the 3 proposals", n, err)
	}
	if got := f.dismissals(t); !slices.Equal(got, []string{"plays chess", "speaks French"}) {
		t.Errorf("dismissals = %q", got)
	}
	if got, err := f.ListMemories(ctx, memOwner); err != nil || len(got) != 1 || got[0].ID != saved.ID {
		t.Errorf("left %+v (%v), want the saved memory only", got, err)
	}
}

// Overlapping bulk dismissals wait for each other rather than deadlock, and
// each proposal is counted once.
func TestDismissMemoryProposalsConcurrently(t *testing.T) {
	t.Parallel()
	f := newMemoryFixture(t)
	ids := make([]string, 0, 60)
	for i := range 60 {
		ids = append(ids, f.propose(t, fmt.Sprintf("fact %d", i)).ID)
	}
	backwards := slices.Clone(ids)
	slices.Reverse(backwards)
	var wg sync.WaitGroup
	counts, errs := make([]int, 4), make([]error, 4)
	for i := range counts {
		wg.Go(func() {
			counts[i], errs[i] = f.DismissMemoryProposals(context.Background(), memOwner, [][]string{ids, backwards}[i%2])
		})
	}
	wg.Wait()
	total := 0
	for i := range counts {
		if errs[i] != nil {
			t.Error(errs[i])
		}
		total += counts[i]
	}
	if total != 60 || len(f.dismissals(t)) != 60 {
		t.Errorf("dismissed %d, recorded %d, want 60 of each", total, len(f.dismissals(t)))
	}
}

// hashes is the review snapshot of the given memories.
func hashes(memories ...*Memory) map[string]string {
	out := map[string]string{}
	for _, m := range memories {
		out[m.ID] = MemoryConsolidationSnapshotHash(m)
	}
	return out
}

func TestApplyMemoryConsolidation(t *testing.T) {
	t.Parallel()
	f := newMemoryFixture(t)
	ctx := context.Background()
	until, pin := int64(4102444800), true
	stale, rule := f.save(t, "deal 7 is paused", "fact"), f.save(t, "ask before sending", "constraint")
	a := f.patch(t, f.save(t, "wants CSV", "preference").ID, MemoryPatch{ValidTo: &until})
	b := f.patch(t, f.save(t, "wants reports as CSV", "preference").ID, MemoryPatch{ValidTo: &until})

	res, err := f.ApplyMemoryConsolidation(ctx, memOwner, []MemoryConsolidationAction{
		{Type: ConsolidateRetire, IDs: []string{stale.ID}, Hashes: hashes(stale)},
		{Type: ConsolidateMerge, IDs: []string{a.ID, b.ID}, Hashes: hashes(a, b), MergedContent: " wants every report as CSV ", MergedKind: "preference"},
		{Type: ConsolidatePin, IDs: []string{rule.ID}, Hashes: hashes(rule)},
	})
	if err != nil || res != (MemoryConsolidationResult{Retired: 1, Merged: 1, Pinned: 1}) {
		t.Fatalf("result %+v, %v", res, err)
	}
	if got := f.get(t, stale.ID); !got.Retired() || got.RetiredBy != "" {
		t.Errorf("retired memory = %+v", got)
	}
	if got := f.get(t, rule.ID); !got.Pinned || got.Retired() {
		t.Errorf("pinned memory = %+v", got)
	}
	merged := f.get(t, f.get(t, a.ID).RetiredBy)
	if merged.Content != "wants every report as CSV" || merged.Kind != "preference" || merged.Retired() || merged.Pinned ||
		merged.Source != "manual" || merged.Origin != "manual" || merged.ValidTo == nil || *merged.ValidTo != until {
		t.Errorf("merged memory = %+v", merged)
	}
	if got := f.get(t, b.ID); !got.Retired() || got.RetiredBy != merged.ID {
		t.Errorf("second source = %+v", got)
	}

	// Every guard skips its own action, whole, and the last one still applies.
	pinned := f.patch(t, f.save(t, "pinned", "fact").ID, MemoryPatch{Pinned: &pin})
	c, d, dated := f.save(t, "c", "fact"), f.save(t, "d", "fact"), f.patch(t, f.save(t, "dated", "fact").ID, MemoryPatch{ValidTo: &until})
	edited, proposed := f.save(t, "edited", "fact"), f.propose(t, "proposed")
	reviewed := hashes(edited)
	later := "edited later"
	f.patch(t, edited.ID, MemoryPatch{Content: &later})
	expired := f.patch(t, f.save(t, "expired", "fact").ID, MemoryPatch{ValidTo: &until})
	expiredReviewed := hashes(expired)
	clearValidTo := int64(0)
	f.patch(t, expired.ID, MemoryPatch{ValidTo: &clearValidTo})
	theirs, err := f.CreateMemory(ctx, memOther, "theirs", "manual", "")
	if err != nil {
		t.Fatal(err)
	}
	retire := func(m *Memory, h map[string]string) MemoryConsolidationAction {
		return MemoryConsolidationAction{Type: ConsolidateRetire, IDs: []string{m.ID}, Hashes: h}
	}
	merge := func(text string, ms ...*Memory) MemoryConsolidationAction {
		act := MemoryConsolidationAction{Type: ConsolidateMerge, Hashes: hashes(ms...), MergedContent: text}
		for _, m := range ms {
			act.IDs = append(act.IDs, m.ID)
		}
		return act
	}
	skipped := []MemoryConsolidationAction{
		retire(pinned, hashes(pinned)),
		{Type: ConsolidatePin, IDs: []string{pinned.ID}, Hashes: hashes(pinned)},
		retire(edited, reviewed),
		retire(expired, expiredReviewed),
		retire(c, nil),
		retire(proposed, hashes(proposed)),
		retire(theirs, hashes(theirs)),
		retire(stale, hashes(stale)),
		merge("m", c),
		merge("m", c, c),
		merge(" ", c, d),
		merge(strings.Repeat("a", maxMemoryContentRunes+1), c, d),
		merge("m", c, pinned),
		merge("m", c, dated),
		{Type: "delete", IDs: []string{c.ID}, Hashes: hashes(c)},
		{Type: ConsolidateRetire, Hashes: hashes(c)},
	}
	before, err := f.ListMemories(ctx, memOwner)
	if err != nil {
		t.Fatal(err)
	}
	res, err = f.ApplyMemoryConsolidation(ctx, memOwner, append(slices.Clone(skipped),
		merge("c and d", c, d), retire(c, hashes(c))))
	if err != nil || res != (MemoryConsolidationResult{Merged: 1, Skipped: len(skipped) + 1}) {
		t.Fatalf("result %+v, %v; want 1 merge and %d skipped", res, err, len(skipped)+1)
	}
	after, err := f.ListMemories(ctx, memOwner)
	if err != nil || len(after) != len(before)+1 {
		t.Errorf("%d memories after, %d before (%v), want one more", len(after), len(before), err)
	}
	for _, m := range []*Memory{pinned, edited, dated, proposed} {
		if f.get(t, m.ID).Retired() {
			t.Errorf("%q was retired", m.Content)
		}
	}
	if got, err := f.GetMemory(ctx, memOther, theirs.ID); err != nil || got.Retired() {
		t.Errorf("someone else's memory = %+v, %v", got, err)
	}
}

// One failing write undoes the whole apply.
func TestApplyMemoryConsolidationIsAtomic(t *testing.T) {
	t.Parallel()
	f := newMemoryFixture(t)
	a, b, c := f.save(t, "a", "fact"), f.save(t, "b", "fact"), f.save(t, "c", "fact")
	if _, err := f.db.Exec(`CREATE FUNCTION chat.refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$;
		CREATE TRIGGER refuse BEFORE INSERT ON chat.memories FOR EACH ROW EXECUTE FUNCTION chat.refuse()`); err != nil {
		t.Fatal(err)
	}
	_, err := f.ApplyMemoryConsolidation(context.Background(), memOwner, []MemoryConsolidationAction{
		{Type: ConsolidateRetire, IDs: []string{c.ID}, Hashes: hashes(c)},
		{Type: ConsolidateMerge, IDs: []string{a.ID, b.ID}, Hashes: hashes(a, b), MergedContent: "ab"},
	})
	if err == nil {
		t.Fatal("the merge was not refused; the test proves nothing")
	}
	for _, m := range []*Memory{a, b, c} {
		if f.get(t, m.ID).Retired() {
			t.Errorf("%q stayed retired after the failure", m.Content)
		}
	}
}
