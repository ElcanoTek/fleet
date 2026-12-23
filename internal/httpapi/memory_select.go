// Which personal memories a turn is given (docs/MEMORY.md, "Which memories a
// turn gets").

package httpapi

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/memtext"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	// maxInjectedMemories is how many personal memories one turn is given.
	maxInjectedMemories = store.MemoryInjectionCap
	// maxAlwaysInjected is how many of those go to pinned memories and
	// standing rules whatever the turn is about; the rest are chosen by
	// relevance, so rules alone can never crowd out what the turn needs.
	maxAlwaysInjected = 30
	// memoryQueryBytes bounds the text memories are matched against: a pasted
	// document would match everything, slowly.
	memoryQueryBytes = 8000
	// memoryRecencyHalfLife is how fast a memory's age stops counting for it.
	memoryRecencyHalfLife = 60 * 24 * time.Hour
	// memoryRecencyWeight is the score of a memory updated just now that
	// shares no word with the turn. One uncommon shared word beats it.
	memoryRecencyWeight = 0.5
)

// standingRule reports whether a memory's kind says how to work for the user,
// rather than something that matters only to some subjects.
func standingRule(kind string) bool {
	return kind == "preference" || kind == "identity" || kind == "constraint"
}

// memoryTiers sorts the user's memories into those every turn is given and
// those a turn competes for, each newest first. Proposed, retired, expired and
// blank ones are in neither.
func memoryTiers(memories []store.Memory, now time.Time) (always, rest []store.Memory) {
	var pinned, rules, others []store.Memory
	for i := range memories {
		m := &memories[i]
		switch {
		case m.Source == "proposed" || m.Retired() || m.Expired(now) || strings.TrimSpace(m.Content) == "":
		case m.Pinned:
			pinned = append(pinned, *m)
		case standingRule(m.Kind):
			rules = append(rules, *m)
		default:
			others = append(others, *m)
		}
	}
	newestFirst(pinned)
	newestFirst(rules)
	always = slices.Concat(pinned, rules)
	if len(always) > maxAlwaysInjected {
		others = append(others, always[maxAlwaysInjected:]...)
		always = always[:maxAlwaysInjected:maxAlwaysInjected]
	}
	newestFirst(others)
	return always, others
}

// newestFirst is stable, so memories updated in the same second keep the
// store's order.
func newestFirst(memories []store.Memory) {
	slices.SortStableFunc(memories, func(a, b store.Memory) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
}

// selectMemories picks the memories one turn is given: the always-given ones,
// then the most relevant of the rest to query (the user's message and the
// project's name), or the newest when query is empty.
//
// The chosen rest are returned newest first, not by score: the list is part of
// the system prompt, so an order that changed with every message would cost
// the prompt cache even when the same memories were chosen.
func selectMemories(memories []store.Memory, query string, now time.Time) []store.Memory {
	always, rest := memoryTiers(memories, now)
	if slots := maxInjectedMemories - len(always); len(rest) > slots {
		rest = mostRelevant(rest, query, slots, now)
	}
	return append(always, rest...)
}

// mostRelevant returns the n memories (given newest first, more than n of
// them) that best match query, in the order given. A shared word counts for
// more the fewer memories hold it, which also takes the weight out of filler
// words in any language; a long memory needs more shared words than a short one.
func mostRelevant(memories []store.Memory, query string, n int, now time.Time) []store.Memory {
	if len(query) > memoryQueryBytes {
		query = strings.ToValidUTF8(query[:memoryQueryBytes], "")
	}
	asked := memtext.Split(query).Words
	if len(asked) == 0 {
		return memories[:n]
	}
	words := make([]map[string]bool, len(memories))
	holders := map[string]int{}
	for i := range memories {
		words[i] = memtext.Split(memories[i].Content).Words
		for w := range words[i] {
			if asked[w] {
				holders[w]++
			}
		}
	}
	scores := make([]float64, len(memories))
	order := make([]int, len(memories))
	for i := range memories {
		order[i] = i
		for w := range words[i] {
			if h := holders[w]; h > 0 {
				scores[i] += math.Log(1 + float64(len(memories))/float64(h))
			}
		}
		scores[i] /= math.Sqrt(float64(max(len(words[i]), 1)))
		age := max(now.Sub(time.Unix(memories[i].UpdatedAt, 0)), 0)
		scores[i] += memoryRecencyWeight * math.Exp2(-age.Hours()/memoryRecencyHalfLife.Hours())
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	order = order[:n]
	slices.Sort(order)
	out := make([]store.Memory, n)
	for i, j := range order {
		out[i] = memories[j]
	}
	return out
}
