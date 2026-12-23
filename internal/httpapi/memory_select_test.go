package httpapi

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
)

// selectClock is "now" in these tests; ageDays places a memory before it.
var selectClock = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func aged(id, kind, content string, ageDays int) store.Memory {
	return store.Memory{ID: id, Kind: kind, Content: content, Source: "manual",
		UpdatedAt: selectClock.AddDate(0, 0, -ageDays).Unix()}
}

func selectedIDs(memories []store.Memory, query string) []string {
	selected := selectMemories(memories, query, selectClock)
	ids := make([]string, len(selected))
	for i, m := range selected {
		ids[i] = m.ID
	}
	return ids
}

// Pinned memories come first, then standing rules, then the rest, each newest
// first; what is proposed, retired, expired or blank is not given at all.
func TestSelectMemoriesTiersAndExclusions(t *testing.T) {
	t.Parallel()
	past, future := selectClock.Unix()-1, selectClock.Unix()+1
	pinnedOld := aged("pinned-old", "fact", "a", 90)
	pinnedNew := aged("pinned-new", "context", "b", 10)
	pinnedOld.Pinned, pinnedNew.Pinned = true, true
	proposed := aged("proposed", "constraint", "c", 0)
	proposed.Source = "proposed"
	retired := aged("retired", "constraint", "d", 0)
	retired.RetiredAt = &past
	expired := aged("expired", "constraint", "e", 0)
	expired.ValidTo, expired.Pinned = &past, true
	current := aged("current", "fact", "f", 5)
	current.ValidTo = &future
	zero := int64(0)
	open := aged("open", "fact", "g", 6)
	open.ValidTo = &zero

	got := selectedIDs([]store.Memory{
		aged("fact", "fact", "h", 1), aged("rule-old", "identity", "i", 40), proposed, retired, expired,
		pinnedOld, open, aged("rule-new", "preference", "j", 3), aged("blank", "fact", "  ", 0), pinnedNew, current,
	}, "")
	want := []string{"pinned-new", "pinned-old", "rule-new", "rule-old", "fact", "current", "open"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// With more memories than slots, an old one the message is about is given, and
// one it is not about makes way.
func TestSelectMemoriesByRelevance(t *testing.T) {
	t.Parallel()
	memories := make([]store.Memory, 0, 82)
	for i := range 80 {
		memories = append(memories, aged(fmt.Sprintf("m%d", i), "fact", fmt.Sprintf("the team keeps notes on subject%d", i), i))
	}
	memories = append(memories,
		aged("acme", "fact", "Acme invoices are sent through the Lisbon office", 400),
		aged("chinese", "fact", "客户报告使用蓝色模板", 400))

	if got := selectedIDs(memories, ""); len(got) != 50 || got[0] != "m0" || got[49] != "m49" {
		t.Errorf("no message: got %v, want the 50 newest", got)
	}
	// Only punctuation and filler words: nothing to match either.
	if got := selectedIDs(memories, "and to the ...?"); !slices.Equal(got, selectedIDs(memories, "")) {
		t.Errorf("filler message: got %v, want the 50 newest", got)
	}
	got := selectedIDs(memories, "Please draft the ACME invoices for March")
	if len(got) != 50 || got[49] != "acme" || got[0] != "m0" || slices.Contains(got, "m49") {
		t.Errorf("about Acme: got %v", got)
	}
	if got := selectedIDs(memories, "请准备客户报告"); !slices.Contains(got, "chinese") {
		t.Errorf("in Chinese: got %v", got)
	}
	// A word every memory holds decides nothing.
	if got := selectedIDs(memories, "team notes on subject"); slices.Contains(got, "acme") || !slices.Contains(got, "m0") {
		t.Errorf("common words: got %v", got)
	}
}

// Rules take at most 30 slots by right; past that they compete like the rest.
func TestSelectMemoriesRulesDoNotCrowdOutFacts(t *testing.T) {
	t.Parallel()
	memories := make([]store.Memory, 0, 61)
	for i := range 60 {
		memories = append(memories, aged(fmt.Sprintf("rule%d", i), "constraint", fmt.Sprintf("never touch thing%d", i), i))
	}
	memories = append(memories, aged("acme", "fact", "Acme uses the blue template", 300))
	got := selectedIDs(memories, "write to Acme about thing55")
	if len(got) != 50 || !slices.Contains(got, "acme") || !slices.Contains(got, "rule55") {
		t.Fatalf("got %v", got)
	}
	for i := range 30 {
		if got[i] != fmt.Sprintf("rule%d", i) {
			t.Fatalf("slot %d is %s, want the newest 30 rules first", i, got[i])
		}
	}
}

// The order of the list does not depend on the message while the same memories
// are chosen, so the prompt cache survives from one turn to the next.
func TestSelectMemoriesOrderIsStable(t *testing.T) {
	t.Parallel()
	memories := []store.Memory{
		aged("a", "fact", "Acme uses the blue template", 9),
		aged("b", "fact", "Lisbon handles invoices", 1),
		aged("c", "preference", "likes tea", 5),
	}
	want := selectedIDs(memories, "")
	for _, q := range []string{"Acme", "invoices from Lisbon", strings.Repeat("é", 9000)} {
		if got := selectedIDs(memories, q); !slices.Equal(got, want) {
			t.Errorf("%.10q: got %v, want %v", q, got, want)
		}
	}
}

func BenchmarkSelectMemories(b *testing.B) {
	memories := make([]store.Memory, 0, 500)
	for i := range 500 {
		memories = append(memories, aged(fmt.Sprint(i), "fact",
			fmt.Sprintf("client %d wants its weekly pacing report as a CSV file sent to the Lisbon office before noon", i), i))
	}
	query := strings.Repeat("please prepare the pacing report for client 42 ", 100)
	for b.Loop() {
		selectMemories(memories, query, selectClock)
	}
}
