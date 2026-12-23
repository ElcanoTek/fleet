package httpapi

import (
	"context"
	"strings"
	"unicode"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	// memoryKnownCap bounds the numbered KNOWN list the extractor is shown.
	// It is wider than the 50 memories a turn injects: a memory that no longer
	// fits in the prompt is still one the user already has.
	memoryKnownCap = 200
	// memoryDecidedCap bounds each unnumbered list: undecided proposals,
	// dismissed ones, and team learnings.
	memoryDecidedCap = 50
	// maxUndecidedAutoProposals is how many of the extractor's proposals may
	// wait for an answer in one conversation before it stops adding to them.
	maxUndecidedAutoProposals = 3
	// maxConversationDismissals is how many "Don't save" answers in one
	// conversation end automatic suggestions there.
	maxConversationDismissals = 3
	// factOverlapThreshold is the share of their distinct words two facts must
	// have in common to count as the same one (sameFact).
	factOverlapThreshold = 0.75
)

// autoIndexMemories mines the user's message of a completed turn for durable
// facts (#234) and surfaces each NEW one as a memory PROPOSAL through the SAME
// seam the propose_memory tool uses (memoryProposer: CreateMemoryProposal + a
// memory.proposed SSE frame the chat UI renders as a Save/Don't-Save card). It
// writes nothing live — the user still confirms every fact — so it respects the
// human-on-the-loop memory model.
//
// Limits come BEFORE the model call: a conversation with
// maxUndecidedAutoProposals unanswered suggestions, or
// maxConversationDismissals dismissed ones, is left alone and costs nothing.
//
// Dedup has two halves. The extractor is shown what the user already has
// (numbered KNOWN) and what was already asked (undecided, dismissed, the
// project's team learnings; none of them numbered, so a `replaces` claim can
// never name one). Then, whatever it answers, a fact that matches ANY of the
// user's memories exactly is dropped, and so is one that merely rewords an
// undecided or dismissed proposal (sameFact). Active memories get the exact
// check only: "office is in Austin" overlaps "office is in Boston" and is
// exactly the correction #515's supersede claim exists for.
//
// Contradiction candidates (#515 stage 2): the positional `replaces` claim is
// resolved to the STABLE memory id (+ a content-hash snapshot) HERE, at
// proposal-creation time — an index must never outlive the snapshot it points
// into. Claims against PINNED memories are dropped at claim time (the user
// protected them). Nothing is retired until the human accepts the proposal.
//
// Best-effort: extraction returning nothing, or a single proposal failing, is
// logged and skipped, never fatal. It FAILS SAFE — if the memories or the
// dismissals can't be loaded it proposes nothing (a missed suggestion beats
// duplicate-spamming the same fact every turn). The caller gates it on
// cfg.MemoryAutoIndexEnabled and on the turn being one a person typed.
func (s *Server) autoIndexMemories(ctx context.Context, sink agent.EventSink, conv *store.Conversation, user, userInput string) {
	// One load serves four needs: the undecided count, the exact-match dedup
	// set, the extractor's lists, and the supersede-claim id/hash resolution.
	existing, err := s.store.ListMemories(ctx, user)
	if err != nil {
		logging.From(ctx).Warn("autoIndexMemories: memory load failed; skipping this turn", "user", safe.LogSafe(user), "err", err)
		return
	}

	// knownActive: the extractor's numbered snapshot — ACTIVE saved memories in
	// the store's stable order (pinned first, newest next). Only these are
	// supersede-claim targets.
	var knownActive []store.Memory
	var knownContents, undecided, declined []string
	seen := make(map[string]bool, len(existing))
	undecidedHere := 0
	for _, m := range existing {
		seen[normalizeFact(m.Content)] = true
		switch {
		case m.Source == "proposed" && m.Retired():
			// Retired in the memory manager without being saved: an answer too.
			declined = append(declined, m.Content)
		case m.Source == "proposed":
			undecided = append(undecided, m.Content)
			if m.Origin == "auto" && m.ConversationID == conv.ID {
				undecidedHere++
			}
		case !m.Retired() && len(knownActive) < memoryKnownCap:
			knownActive = append(knownActive, m)
			knownContents = append(knownContents, m.Content)
		}
	}
	room := maxUndecidedAutoProposals - undecidedHere
	if room <= 0 {
		return
	}
	dismissedHere, err := s.store.CountMemoryDismissals(ctx, user, conv.ID)
	if err != nil {
		logging.From(ctx).Warn("autoIndexMemories: dismissal count failed; skipping this turn", "user", safe.LogSafe(user), "err", err)
		return
	}
	if dismissedHere >= maxConversationDismissals {
		return
	}
	dismissed, err := s.store.ListMemoryDismissals(ctx, user, memoryDecidedCap)
	if err != nil {
		logging.From(ctx).Warn("autoIndexMemories: dismissal load failed; skipping this turn", "user", safe.LogSafe(user), "err", err)
		return
	}
	declined = append(dismissed, declined...)

	// Membership-checked: a participant with no access to the project gets none.
	var teamLearnings []string
	_, projectMemories := s.projectForTurn(ctx, user, conv)
	for _, m := range projectMemories {
		seen[normalizeFact(m.Content)] = true
		if !m.Retired() && len(teamLearnings) < memoryDecidedCap {
			teamLearnings = append(teamLearnings, m.Content)
		}
	}

	facts := s.agent.ExtractMemories(ctx, agent.MemoryExtractionInput{
		UserMessage:   userInput,
		Known:         knownContents,
		Undecided:     firstN(undecided, memoryDecidedCap),
		Declined:      firstN(declined, memoryDecidedCap),
		TeamLearnings: teamLearnings,
	})

	// What a new fact must not reword: every proposal asked before (not only
	// those the model was shown), and those this pass makes.
	decided := newFactIndex(undecided, declined)
	proposer := &memoryProposer{ctx: ctx, store: s.store, conversationID: conv.ID, userEmail: user, sink: sink, origin: "auto"}
	for _, f := range facts {
		if room <= 0 {
			return
		}
		key := normalizeFact(f.Content)
		if key == "" || seen[key] || decided.has(f.Content) {
			continue
		}
		seen[key] = true
		decided.add(f.Content)
		params := store.MemoryProposalParams{Content: f.Content, Kind: f.Kind}
		supersededContent := ""
		if f.Replaces >= 1 && f.Replaces <= len(knownActive) {
			target := knownActive[f.Replaces-1]
			// A pinned memory is user-protected: drop the claim (keep the fact).
			if !target.Pinned {
				params.Supersedes = target.ID
				params.SupersedesHash = store.MemoryContentHash(target.Content)
				supersededContent = target.Content
			}
		}
		if _, err := proposer.propose(params, supersededContent); err != nil {
			logging.From(ctx).Error("autoIndexMemories: propose failed", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(conv.ID), "err", err)
			continue
		}
		room--
	}
}

func firstN(items []string, n int) []string { return items[:min(n, len(items))] }

// normalizeFact is the case/whitespace-insensitive key used to dedup a fact
// against existing memories + pending proposals.
func normalizeFact(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// factWords is a fact reduced to what sameFact compares.
type factWords struct {
	words map[string]bool
	// exact holds the words that change what a fact says all by themselves:
	// those with a digit, and negations.
	exact map[string]bool
}

// factFillerWords say nothing about which fact a sentence states. English
// only: in another language they simply count as words, which makes the match
// stricter, never looser.
var factFillerWords = wordSet("a an the and or of to in on at for from by with as is are was were be been it its that this their his her they user users")

var factNegations = wordSet("no not never without don doesn isn aren won cannot dont doesnt nicht kein keine non pas nunca")

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// splitFact breaks a fact into its distinct words. A Han, kana or Thai
// character is a word of its own: those scripts put no spaces between words.
func splitFact(s string) factWords {
	f := factWords{words: map[string]bool{}, exact: map[string]bool{}}
	var word strings.Builder
	flush := func() {
		w := word.String()
		word.Reset()
		if w == "" || factFillerWords[w] {
			return
		}
		f.words[w] = true
		if factNegations[w] || strings.ContainsFunc(w, unicode.IsDigit) {
			f.exact[w] = true
		}
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai):
			flush()
			word.WriteRune(r)
			flush()
		case unicode.IsLetter(r), unicode.IsMark(r), unicode.IsDigit(r):
			word.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return f
}

// sameFact reports whether two facts are rewordings of one another: they share
// at least factOverlapThreshold of their distinct words, and agree on every
// number and negation. It is a backstop behind the extractor's own lists and
// catches reordered or lightly edited sentences, not paraphrases.
func sameFact(a, b factWords) bool {
	if len(a.words) == 0 || len(b.words) == 0 || len(a.exact) != len(b.exact) {
		return false
	}
	for w := range a.exact {
		if !b.exact[w] {
			return false
		}
	}
	shared := 0
	for w := range a.words {
		if b.words[w] {
			shared++
		}
	}
	return float64(shared) >= factOverlapThreshold*float64(len(a.words)+len(b.words)-shared)
}

// factIndex is the set of facts already asked about.
type factIndex struct {
	keys  map[string]bool
	facts []factWords
}

func newFactIndex(lists ...[]string) *factIndex {
	ix := &factIndex{keys: map[string]bool{}}
	for _, list := range lists {
		for _, content := range list {
			ix.add(content)
		}
	}
	return ix
}

func (ix *factIndex) add(content string) {
	ix.keys[normalizeFact(content)] = true
	ix.facts = append(ix.facts, splitFact(content))
}

func (ix *factIndex) has(content string) bool {
	if ix.keys[normalizeFact(content)] {
		return true
	}
	f := splitFact(content)
	for _, other := range ix.facts {
		if sameFact(f, other) {
			return true
		}
	}
	return false
}
