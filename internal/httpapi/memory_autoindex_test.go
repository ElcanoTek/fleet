package httpapi

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/memtext"
	"github.com/ElcanoTek/fleet/internal/store"
)

// captureSink records the SSE events autoIndexMemories emits.
type captureSink struct {
	events   []string
	payloads []any
}

func (c *captureSink) Emit(event string, payload any) {
	c.events = append(c.events, event)
	c.payloads = append(c.payloads, payload)
}

// TestAutoIndexMemories_DedupAndPropose exercises the #234 auto-indexer against
// the real store: extracted facts that duplicate a known memory (or each other,
// case/space-insensitively) are dropped, and only genuinely-new facts become
// memory PROPOSALS (nothing is written live). Skips without a test DB.
func TestAutoIndexMemories_DedupAndPropose(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	ctx := context.Background()
	const user = "alice@x.com"
	seedUser(t, s.concreteStore(t), user) // a proposal is written only for an existing account

	conv, err := s.store.CreateConversation(ctx, user, "hi", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	// A fact the user already has as a live memory — must NOT be re-proposed.
	if _, err := s.store.CreateMemory(ctx, user, "uses ruff for linting", "chat", ""); err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}

	// The extractor deliberately returns the known fact + a new fact + a
	// case/space variant of that new fact + another new fact, to prove the
	// httpapi-side dedup safety net (independent of the model's own dedup).
	s.agent = &fakeTurnEngine{extractFacts: []agent.ExtractedFact{
		{Content: "uses ruff for linting"},              // dup of a known live memory → skipped
		{Content: "works in the Pacific time zone"},     // new → proposed
		{Content: "  Works in the Pacific Time Zone  "}, // same fact (case/space) → skipped
		{Content: "deploys on fridays"},                 // new → proposed
	}}

	sink := &captureSink{}
	s.autoIndexMemories(ctx, sink, conv, user, "we use ruff", true)

	pending, err := s.store.ListPendingMemoryProposalsForConversation(ctx, user, conv.ID)
	if err != nil {
		t.Fatalf("ListPendingMemoryProposalsForConversation: %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("want 2 proposals after dedup, got %d: %+v", len(pending), pending)
	}
	got := map[string]bool{}
	for _, p := range pending {
		got[p.Content] = true
	}
	if got["uses ruff for linting"] {
		t.Error("a known live memory must not be re-proposed")
	}
	if !got["works in the Pacific time zone"] || !got["deploys on fridays"] {
		t.Errorf("expected the two new facts proposed, got %+v", got)
	}
	if len(sink.events) != 2 {
		t.Errorf("want 2 memory.proposed SSE frames, got %d (%v)", len(sink.events), sink.events)
	}

	// A second identical pass proposes nothing new — the pending proposals are
	// themselves deduped against.
	sink2 := &captureSink{}
	s.autoIndexMemories(ctx, sink2, conv, user, "we use ruff", true)
	if len(sink2.events) != 0 {
		t.Errorf("a repeat pass should propose nothing (already pending), emitted %d", len(sink2.events))
	}
	if again, _ := s.store.ListPendingMemoryProposalsForConversation(ctx, user, conv.ID); len(again) != 2 {
		t.Errorf("pending count should stay 2 after a repeat pass, got %d", len(again))
	}
}

// #515: memoryContents must exclude retired, proposed and expired rows, give
// standing rules before facts, and annotate
// non-fact kinds / validity windows for explainability.
func TestMemoryContentsTypedFiltering(t *testing.T) {
	t.Parallel()

	from := int64(1719878400) // 2024-07-02 UTC
	retiredAt := int64(1719878400)
	memories := []store.Memory{
		{Content: "plain fact", Kind: "fact"},
		{Content: "likes short answers", Kind: "preference"},
		{Content: "on-call until Friday", Kind: "context", ValidFrom: &from},
		{Content: "old address", Kind: "fact", RetiredAt: &retiredAt},
		{Content: "undecided", Kind: "fact", Source: "proposed"},
		{Content: "Q1 budget is $40k", Kind: "fact", ValidTo: &from},
		{Content: "long gone, though pinned", Kind: "fact", ValidTo: &from, Pinned: true},
	}
	got := memoryContents(memories, "")
	want := []string{
		"likes short answers (preference)",
		"plain fact",
		"on-call until Friday (context, true since 2024-07-02)",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("bullet %d: got %q want %q", i, got[i], want[i])
		}
	}
}

// #515 stage 2: a `replaces` claim from the extractor resolves to a STABLE
// memory id + content-hash at proposal time; pinned targets drop the claim;
// accepting the proposal retires the target with retired_by provenance.
func TestAutoIndexMemories_SupersedeCandidate(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	ctx := context.Background()
	const user = "bob@x.com"
	seedUser(t, s.concreteStore(t), user) // a proposal is written only for an existing account

	conv, err := s.store.CreateConversation(ctx, user, "hi", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	stale, err := s.store.CreateMemory(ctx, user, "office is in Boston", "chat", "fact")
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := s.store.CreateMemory(ctx, user, "timezone is EST", "chat", "fact")
	if err != nil {
		t.Fatal(err)
	}
	pin := true
	if _, err := s.store.UpdateMemory(ctx, user, pinned.ID, store.MemoryPatch{Pinned: &pin}); err != nil {
		t.Fatal(err)
	}

	// knownActive ordering is pinned-first then newest: [pinned, stale].
	// Fact 1 contradicts entry 2 (stale); fact 2 claims the PINNED entry 1 —
	// that claim must be dropped at proposal time.
	s.agent = &fakeTurnEngine{extractFacts: []agent.ExtractedFact{
		{Content: "office is in Austin", Kind: "fact", Replaces: 2},
		{Content: "timezone is PST", Kind: "fact", Replaces: 1},
	}}
	sink := &captureSink{}
	s.autoIndexMemories(ctx, sink, conv, user, "we moved", true)

	pending, err := s.store.ListPendingMemoryProposalsForConversation(ctx, user, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("want 2 proposals, got %d", len(pending))
	}
	var austin, pst *store.Memory
	for i := range pending {
		switch pending[i].Content {
		case "office is in Austin":
			austin = &pending[i]
		case "timezone is PST":
			pst = &pending[i]
		}
	}
	if austin == nil || austin.Supersedes != stale.ID {
		t.Fatalf("claim must resolve to the stable id: %+v", austin)
	}
	if pst == nil || pst.Supersedes != "" {
		t.Fatalf("claim against a pinned memory must be dropped: %+v", pst)
	}

	// Accepting the claiming proposal retires the stale target.
	accepted, outcome, err := s.store.AcceptMemoryProposal(ctx, user, austin.ID)
	if err != nil || outcome != store.SupersedeRetired {
		t.Fatalf("accept: outcome=%q err=%v", outcome, err)
	}
	all, _ := s.store.ListMemories(ctx, user)
	for _, m := range all {
		if m.ID == stale.ID {
			if !m.Retired() || m.RetiredBy != accepted.ID {
				t.Fatalf("stale memory not retired with provenance: %+v", m)
			}
		}
	}
}

// indexFixture is a server with one account, one conversation of its, and an
// engine that records what the extractor is given.
type indexFixture struct {
	s    *Server
	eng  *fakeEngine
	conv *store.Conversation
	user string
}

func newIndexFixture(t *testing.T) *indexFixture {
	t.Helper()
	f := &indexFixture{s: serverFixture(t), eng: &fakeEngine{}, user: "carol@x.com"}
	f.s.agent = f.eng
	seedUser(t, f.s.concreteStore(t), f.user)
	f.conv = f.newConversation(t)
	return f
}

func (f *indexFixture) newConversation(t *testing.T) *store.Conversation {
	t.Helper()
	conv, err := f.s.store.CreateConversation(context.Background(), f.user, "hi", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	return conv
}

func (f *indexFixture) propose(t *testing.T, conv *store.Conversation, origin, content string) *store.Memory {
	t.Helper()
	m, err := f.s.store.CreateMemoryProposal(context.Background(), f.user, conv.ID, store.MemoryProposalParams{Content: content, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *indexFixture) dismiss(t *testing.T, conv *store.Conversation, content string) {
	t.Helper()
	if err := f.s.store.DeleteMemory(context.Background(), f.user, f.propose(t, conv, "auto", content).ID); err != nil {
		t.Fatal(err)
	}
}

// index runs one pass over which the extractor answers facts, and returns how
// many proposals it announced.
func (f *indexFixture) index(facts ...string) int {
	f.eng.extractFacts = nil
	for _, c := range facts {
		f.eng.extractFacts = append(f.eng.extractFacts, agent.ExtractedFact{Content: c})
	}
	sink := &captureSink{}
	f.s.autoIndexMemories(context.Background(), sink, f.conv, f.user, "whatever the user said", true)
	return len(sink.events)
}

// The extractor sees what was already saved, asked and refused, and a reworded
// copy of an undecided or refused proposal is dropped even if it answers one.
func TestAutoIndexMemories_DecidedFactsStayDecided(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	ctx := context.Background()
	other := f.newConversation(t)
	if _, err := f.s.store.CreateMemory(ctx, f.user, "likes tea", "manual", ""); err != nil {
		t.Fatal(err)
	}
	f.propose(t, other, "auto", "prefers pacing reports as CSV files")
	f.dismiss(t, other, "never wants emails sent on weekends")

	if n := f.index(
		"User prefers pacing reports as a CSV file, files",
		"Never wants weekends emails sent",
	); n != 0 {
		t.Errorf("%d reworded facts proposed again, want 0", n)
	}
	in := f.eng.extractions[0]
	if in.UserMessage != "whatever the user said" ||
		!slices.Equal(in.Known, []string{"likes tea"}) ||
		!slices.Equal(in.Undecided, []string{"prefers pacing reports as CSV files"}) ||
		!slices.Equal(in.Declined, []string{"never wants emails sent on weekends"}) {
		t.Errorf("extractor input = %+v", in)
	}
	// The exact dismissed text is no more welcome than a rewording.
	if n := f.index("Never wants emails sent on weekends"); n != 0 {
		t.Error("a dismissed fact was proposed again")
	}
	if n := f.index("works in the Berlin office"); n != 1 {
		t.Errorf("a new fact made %d proposals, want 1", n)
	}
}

// Three undecided automatic proposals in a conversation end the extraction
// before its model call; a pass never goes over; the agent's own proposals and
// other conversations do not count.
func TestAutoIndexMemories_UndecidedLimit(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	f.propose(t, f.conv, "auto", "likes tea")
	f.propose(t, f.conv, "auto", "speaks French")
	f.propose(t, f.conv, "tool", "works from Lisbon")
	f.propose(t, f.newConversation(t), "auto", "owns the roadmap")

	if n := f.index("plays chess", "reads novels"); n != 1 {
		t.Fatalf("proposed %d with room for 1", n)
	}
	calls := len(f.eng.extractions)
	if n := f.index("reads novels"); n != 0 || len(f.eng.extractions) != calls {
		t.Errorf("at the limit: %d proposals, %d model calls; want none", n, len(f.eng.extractions)-calls)
	}
	// Answering one makes room again.
	pending, err := f.s.store.ListPendingMemoryProposalsForConversation(context.Background(), f.user, f.conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.Content == "likes tea" {
			if _, _, err := f.s.store.AcceptMemoryProposal(context.Background(), f.user, p.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := f.index("reads novels"); n != 1 {
		t.Errorf("after an answer: %d proposals, want 1", n)
	}
}

func TestAutoIndexMemories_DismissalsEndSuggestionsInThatChat(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	for _, c := range []string{"likes tea", "speaks French", "plays chess"} {
		f.dismiss(t, f.conv, c)
	}
	if n := f.index("reads novels"); n != 0 || len(f.eng.extractions) != 0 {
		t.Errorf("after 3 dismissals: %d proposals, %d model calls; want none", n, len(f.eng.extractions))
	}
	f.conv = f.newConversation(t)
	if n := f.index("reads novels"); n != 1 {
		t.Errorf("another conversation: %d proposals, want 1", n)
	}
}

// A fact the project already shares is shown to the extractor and not proposed
// to a member; someone outside the project is shown none of it.
func TestAutoIndexMemories_TeamLearnings(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	ctx := context.Background()
	st := f.s.concreteStore(t)
	proj, err := st.CreateProject(ctx, &store.Project{OwnerEmail: f.user, Name: "Growth"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateProjectMemory(ctx, proj.ID, f.user, "reports use the fiscal calendar", "constraint"); err != nil {
		t.Fatal(err)
	}
	f.conv.ProjectID = proj.ID
	if n := f.index("Reports use the fiscal calendar"); n != 0 {
		t.Error("a team learning was proposed again")
	}
	if got := f.eng.extractions[0].TeamLearnings; !slices.Equal(got, []string{"reports use the fiscal calendar"}) {
		t.Errorf("team learnings = %q", got)
	}

	const outsider = "outsider@x.com"
	seedUser(t, st, outsider)
	f.s.autoIndexMemories(ctx, &captureSink{}, f.conv, outsider, "hello", true)
	if got := f.eng.extractions[1].TeamLearnings; len(got) != 0 {
		t.Errorf("an outsider's extraction was given %q", got)
	}
}

func TestSameFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"prefers reports as CSV", "The user prefers CSV reports", true},
		{"wants short, direct answers", "Wants direct short answers.", true},
		{"我喜欢简短回答", "我喜欢简短的回答", true},
		{"office is in Austin", "office is in Boston", false},
		{"wants CSV reports weekly", "never wants CSV reports weekly", false},
		{"wants at most 3 bullets per section", "wants at most 5 bullets per section", false},
		{"likes tea", "works in Berlin", false},
		{"the", "the", false}, // nothing but filler: nothing to compare
	} {
		if got := memtext.Same(memtext.Split(tc.a), memtext.Split(tc.b)); got != tc.want {
			t.Errorf("Same(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// The agent's propose_memory calls: no second card for a fact that is saved or
// already asked here, two cards a turn, and a dismissal does not stop a user
// who asks again.
func TestMemoryProposerTool(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	ctx := context.Background()
	if _, err := f.s.store.CreateMemory(ctx, f.user, "likes tea", "manual", ""); err != nil {
		t.Fatal(err)
	}
	f.propose(t, f.conv, "auto", "speaks French")
	f.propose(t, f.newConversation(t), "auto", "plays chess")
	f.dismiss(t, f.conv, "reads novels")

	sink := &captureSink{}
	p := &memoryProposer{ctx: ctx, store: f.s.store, conversationID: f.conv.ID, userEmail: f.user, sink: sink, origin: "tool"}
	for _, tc := range []struct {
		content, skip string // skip: a part of the reason, "" when staged
	}{
		{"Likes tea ", "saved memories"},
		{"speaks french", "already waiting"},
		{"plays chess", ""}, // its other card is in another chat
		{"reads novels", ""},
		{"rides a bike", "per turn"},
		{"likes tea", "saved memories"},
	} {
		id, err := p.Propose(tc.content, "")
		var skipped agentcore.MemoryProposalSkippedError
		switch {
		case tc.skip == "":
			if err != nil || id == "" {
				t.Errorf("%q: (%q, %v), want a proposal", tc.content, id, err)
			}
		case !errors.As(err, &skipped) || !strings.Contains(string(skipped), tc.skip):
			t.Errorf("%q: err = %v, want a skip about %q", tc.content, err, tc.skip)
		}
	}
	if len(sink.events) != 2 {
		t.Errorf("%d cards announced, want 2", len(sink.events))
	}
}

// Only a turn a person typed is mined. A webhook turn passes no input kind
// either, so it says so itself.
func TestMemoryIndexingRunsForTypedTurnsOnly(t *testing.T) { // not parallel: newWebhookServer sets env
	// The in-memory store has no maintenance queries; a pass claimed just now
	// keeps the post-turn sweep, which runs before the mining, from needing them.
	enable := func(srv *Server) {
		srv.cfg.SetMemoryAutoIndexEnabled(true)
		srv.lastMaintenance.Store(time.Now().UnixNano())
	}
	mined := func(e *fakeEngine) int {
		e.mu.Lock()
		defer e.mu.Unlock()
		return len(e.extractions)
	}
	for _, tc := range []struct {
		message string
		want    int
	}{
		{"I prefer short answers", 1},
		{"[UI submission] card=c1 action=save auto=1\n{}", 0},
	} {
		eng := &fakeEngine{}
		srv := newDefaultChatServer(t, eng, newFakeChatStore())
		enable(srv)
		w := postChatRequest(t, srv, map[string]any{"message": tc.message, "persona": "generic", "model": "anthropic/claude-opus-4.8"})
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		srv.activeTurns.Wait()
		if got := mined(eng); got != tc.want {
			t.Errorf("%q mined %d times, want %d", tc.message, got, tc.want)
		}
		if tc.want == 1 && eng.extractions[0].UserMessage != tc.message {
			t.Errorf("mined %q, want the user's message", eng.extractions[0].UserMessage)
		}
	}

	eng := &fakeEngine{}
	srv := newWebhookServer(t, eng, newFakeChatStore())
	enable(srv)
	body := []byte(`{"title":"I prefer short answers"}`)
	if w := postWebhook(t, srv, "gh", body, map[string]string{"X-Hub-Signature-256": hmacSig("hmac-signing-secret", body)}); w.Code != http.StatusAccepted {
		t.Fatalf("webhook status %d: %s", w.Code, w.Body.String())
	}
	srv.activeTurns.Wait()
	if eng.turns != 1 || mined(eng) != 0 {
		t.Errorf("webhook: %d turns, mined %d times; want 1 and 0", eng.turns, mined(eng))
	}

	for name, r := range map[string]chatRequest{
		"approval resume":       {inputKind: agent.InputKindApprovalResume},
		"patrol":                {inputKind: agent.InputKindChatPatrol},
		"administrator":         {inputKind: agent.InputKindAdminMessage},
		"administrator's words": {adminSender: "admin@x.com"},
	} {
		if r.typedByUser() {
			t.Errorf("%s turn counts as typed by the user", name)
		}
	}
}

// autoSaveOn turns automatic saving on, with suggestions on or off.
func (f *indexFixture) autoSaveOn(t *testing.T, suggest bool) {
	t.Helper()
	save := true
	if _, err := f.s.store.SetUserMemoryPrefs(context.Background(), f.user,
		store.UserMemoryPrefsPatch{AutoSuggest: &suggest, AutoSavePreferences: &save}); err != nil {
		t.Fatal(err)
	}
}

// memory returns the user's memory with this content, nil when there is none.
func (f *indexFixture) memory(t *testing.T, content string) *store.Memory {
	t.Helper()
	all, err := f.s.store.ListMemories(context.Background(), f.user)
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		if all[i].Content == content {
			return &all[i]
		}
	}
	return nil
}

// extract runs one pass over which the extractor answers facts.
func (f *indexFixture) extract(facts ...agent.ExtractedFact) *captureSink {
	f.eng.extractFacts = facts
	sink := &captureSink{}
	f.s.autoIndexMemories(context.Background(), sink, f.conv, f.user, "whatever the user said", true)
	return sink
}

// A user who turned suggestions off costs no model call; asking the assistant
// to remember something still works.
func TestAutoIndexMemories_SuggestionsOff(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	f.autoSaveOn(t, false)
	if n := f.index("likes tea"); n != 0 || len(f.eng.extractions) != 0 {
		t.Errorf("suggestions off: %d events, %d model calls; want none", n, len(f.eng.extractions))
	}
	tool := &memoryProposer{ctx: context.Background(), store: f.s.store, conversationID: f.conv.ID, userEmail: f.user, sink: &captureSink{}, origin: "tool"}
	if _, err := tool.Propose("likes tea", "preference"); err != nil {
		t.Errorf("propose_memory: %v", err)
	}
}

// With automatic saving on, only a personal rule that replaces nothing and
// reads like nothing already saved skips the card.
func TestAutoIndexMemories_AutoSave(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	ctx := context.Background()
	rule := agent.ExtractedFact{Content: "prefers reports as CSV", Kind: "preference"}

	if sink := f.extract(rule); !slices.Equal(sink.events, []string{"memory.auto_saved"}) {
		t.Fatalf("on by default: events %v", sink.events)
	}
	if err := f.s.store.DeleteMemory(ctx, f.user, f.memory(t, rule.Content).ID); err != nil {
		t.Fatal(err)
	}

	off := false
	if _, err := f.s.store.SetUserMemoryPrefs(ctx, f.user, store.UserMemoryPrefsPatch{AutoSavePreferences: &off}); err != nil {
		t.Fatal(err)
	}
	if sink := f.extract(rule); !slices.Equal(sink.events, []string{"memory.proposed"}) {
		t.Fatalf("turned off: events %v", sink.events)
	}
	if err := f.s.store.DeleteMemory(ctx, f.user, f.memory(t, rule.Content).ID); err != nil {
		t.Fatal(err)
	}

	f.autoSaveOn(t, true)
	saved, err := f.s.store.CreateMemory(ctx, f.user, "office is in Boston near the river", "manual", "fact")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fact agent.ExtractedFact
		want string
	}{
		{agent.ExtractedFact{Content: "never email clients", Kind: "constraint"}, "memory.auto_saved"},
		{agent.ExtractedFact{Content: "works as a trader", Kind: "Identity"}, "memory.auto_saved"},
		{agent.ExtractedFact{Content: "the fiscal year starts in May", Kind: "fact"}, "memory.proposed"},
		{agent.ExtractedFact{Content: "is preparing a launch", Kind: "context"}, "memory.proposed"},
		{agent.ExtractedFact{Content: "has no kind"}, "memory.proposed"},
		// It names the one memory it replaces, or reads almost like one.
		{agent.ExtractedFact{Content: "wants mail at home", Kind: "preference", Replaces: 1}, "memory.proposed"},
		{agent.ExtractedFact{Content: "office is in Boston near the river bank", Kind: "identity"}, "memory.proposed"},
	} {
		f.conv = f.newConversation(t) // past the per-conversation limits
		sink := f.extract(tc.fact)
		if !slices.Equal(sink.events, []string{tc.want}) {
			t.Errorf("%q: events %v, want %s", tc.fact.Content, sink.events, tc.want)
			continue
		}
		m := f.memory(t, tc.fact.Content)
		if auto := tc.want == "memory.auto_saved"; m.Origin != "auto" || (m.Source == "chat") != auto || m.ConversationID != f.conv.ID {
			t.Errorf("%q: stored as %+v", tc.fact.Content, m)
		} else if auto {
			want := map[string]any{"id": m.ID, "content": m.Content, "kind": m.Kind, "conversation_id": f.conv.ID, "team_chats": false, "user_email": f.user}
			if got := sink.payloads[0].(map[string]any); !maps.Equal(got, want) {
				t.Errorf("payload %v, want %v", got, want)
			}
		}
	}
	if m := f.memory(t, saved.Content); m == nil || m.Retired() {
		t.Error("a saved memory was replaced without a click")
	}
}

// In a team's project the card preselects Team learnings, so where a fact
// goes is asked; a project of the user's own does not change anything. A
// project that cannot be read counts as a team's.
func TestAutoIndexMemories_AutoSaveNotInTeamProjects(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	f.autoSaveOn(t, true)
	st := f.s.concreteStore(t)
	facts := []string{"prefers tables", "never email clients", "writes in French"}
	for i, tc := range []struct{ team, want string }{{"growth", "memory.proposed"}, {"", "memory.auto_saved"}, {"missing", "memory.proposed"}} {
		f.conv = f.newConversation(t)
		f.conv.ProjectID = "no-such-project"
		if tc.team != "missing" {
			proj, err := st.CreateProject(context.Background(), &store.Project{OwnerEmail: f.user, Name: "P" + tc.team, TeamID: tc.team})
			if err != nil {
				t.Fatal(err)
			}
			f.conv.ProjectID = proj.ID
		}
		if sink := f.extract(agent.ExtractedFact{Content: facts[i], Kind: "preference"}); !slices.Equal(sink.events, []string{tc.want}) {
			t.Errorf("team %q: events %v, want %s", tc.team, sink.events, tc.want)
		}
	}
}

// Undo is an answer: the same fact is neither saved nor suggested again.
func TestAutoIndexMemories_UndoSticks(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	f.autoSaveOn(t, true)
	rule := agent.ExtractedFact{Content: "prefers reports as CSV files", Kind: "preference"}
	if sink := f.extract(rule); !slices.Equal(sink.events, []string{"memory.auto_saved"}) {
		t.Fatalf("events %v", sink.events)
	}
	id := f.memory(t, rule.Content).ID
	if w := do(t, f.s.Routes(), http.MethodPost, "/memories/"+id+"/undo", nil, f.user); w.Code != http.StatusNoContent {
		t.Fatalf("undo: %d %s", w.Code, w.Body.String())
	}
	f.conv = f.newConversation(t)
	reworded := agent.ExtractedFact{Content: "User prefers the reports as CSV files", Kind: "preference"}
	if sink := f.extract(rule, reworded); len(sink.events) != 0 {
		t.Errorf("after Undo: events %v, want none", sink.events)
	}
}

// A fact on the topic of a card still waiting (the agent may have put it up
// this very turn), or of one the user undid, is asked about, never saved.
func TestAutoIndexMemories_AutoSaveAsksOnAnOpenTopic(t *testing.T) {
	t.Parallel()
	for name, settle := range map[string]func(*testing.T, *indexFixture){
		"waiting": func(t *testing.T, f *indexFixture) { f.propose(t, f.conv, "tool", "prefers short bullet summaries") },
		"undone":  func(t *testing.T, f *indexFixture) { f.dismiss(t, f.conv, "prefers short bullet summaries") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIndexFixture(t)
			f.autoSaveOn(t, true)
			settle(t, f)
			sink := f.extract(
				agent.ExtractedFact{Content: "always prefers short bullet summaries over tables", Kind: "preference"},
				agent.ExtractedFact{Content: "lives in Seattle", Kind: "identity"},
			)
			if want := []string{"memory.proposed", "memory.auto_saved"}; !slices.Equal(sink.events, want) {
				t.Errorf("events %v, want %v", sink.events, want)
			}
		})
	}
}

// An expired memory is not shown to the extractor as known, and what it said
// may be saved again.
func TestAutoIndexMemories_ExpiredIsNotKnown(t *testing.T) {
	t.Parallel()
	f := newIndexFixture(t)
	ctx := context.Background()
	for _, c := range []string{"is on call this week", "likes tea"} {
		if _, err := f.s.store.CreateMemory(ctx, f.user, c, "manual", ""); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Unix() - 10
	expired := f.memory(t, "is on call this week")
	if _, err := f.s.store.UpdateMemory(ctx, f.user, expired.ID, store.MemoryPatch{ValidTo: &past}); err != nil {
		t.Fatal(err)
	}
	if n := f.index("is on call this week", "likes tea"); n != 1 {
		t.Errorf("%d proposals, want only the expired fact's", n)
	}
	if got := f.eng.extractions[0].Known; !slices.Equal(got, []string{"likes tea"}) {
		t.Errorf("known = %q", got)
	}
}

// The viewer of a shared chat who did not say it never sees what was saved.
func TestAutoSavedEventIsPrivate(t *testing.T) {
	t.Parallel()
	data := []byte(`{"id":"m","content":"likes tea","user_email":"a@x.com"}`)
	if got, ok := sanitizeTurnEventForViewer("memory.auto_saved", data, "b@x.com", "a@x.com"); ok {
		t.Errorf("another viewer got %s", got)
	}
	got, ok := sanitizeTurnEventForViewer("memory.auto_saved", data, "a@x.com", "b@x.com")
	if !ok || strings.Contains(string(got), "user_email") || !strings.Contains(string(got), "likes tea") {
		t.Errorf("its user got %s, %t", got, ok)
	}
}

func TestFactIndexOverlaps_ConflictAwareForAutoSave(t *testing.T) {
	t.Parallel()
	ix := newFactIndex([]string{
		"prefers reports before 9am",
		"never send Slack alerts",
		"prefers metric units",
	})
	for _, tc := range []struct {
		name        string
		candidate   string
		wantHas     bool
		wantOverlap bool
	}{
		{"numeric correction stays on proposal path", "prefers reports before 10am", false, true},
		{"negation flip stays on proposal path", "send Slack alerts", false, true},
		{"unrelated preference may auto-save", "prefers concise bullet lists", false, false},
		{"exact match blocked by both", "prefers metric units", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ix.has(tc.candidate); got != tc.wantHas {
				t.Errorf("has(%q) = %v, want %v", tc.candidate, got, tc.wantHas)
			}
			if got := ix.overlaps(tc.candidate); got != tc.wantOverlap {
				t.Errorf("overlaps(%q) = %v, want %v", tc.candidate, got, tc.wantOverlap)
			}
		})
	}
}
