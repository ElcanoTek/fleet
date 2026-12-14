package agentcore

// Post-compaction restatement of the run's request (turn_request_restate.go).
// A chat's history is every earlier turn plus this turn's question, and both
// compaction paths keep only the first message verbatim — the conversation's
// FIRST question. These tests pin that a compaction which summarizes the
// current request away restates it verbatim right after the summary, that it
// does not when the request survives, that repeated compactions keep one
// copy, and that the copy is run-local (never persisted, never counted in a
// CompactionRecord).

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
)

const (
	firstQuestion  = "can you tell me what spend (net) for the proactive deals for november"
	latestQuestion = "do we get novo dsp reporting"
)

func assistantText(text string) fantasy.Message {
	return fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: text}}}
}

// assistantFiller is n assistant messages of chars bytes: work the run did
// after reading its request, which pushes the request into the oldest half.
func assistantFiller(n, chars int) []fantasy.Message {
	msgs := make([]fantasy.Message, 0, n)
	for range n {
		msgs = append(msgs, assistantText(strings.Repeat("y", chars)))
	}
	return msgs
}

// chatHistory is a two-turn chat whose second turn has done enough work that
// a compaction's oldest half takes the second question: first question and
// answer, then the latest question and its runtime-date note, then n steps of
// work.
func chatHistory(n, chars int) []fantasy.Message {
	msgs := make([]fantasy.Message, 0, 4+n)
	msgs = append(msgs,
		fantasy.NewUserMessage(firstQuestion),
		assistantText("ProActiv spent $33.90 net in November."),
		fantasy.NewUserMessage(latestQuestion),
		fantasy.NewUserMessage(RuntimeDateTurnSuffix(time.Date(2026, 11, 30, 19, 42, 0, 0, time.UTC))),
	)
	return append(msgs, assistantFiller(n, chars)...)
}

func restateCount(msgs []fantasy.Message) int {
	n := 0
	for _, m := range msgs {
		if isTurnRequestRestateMessage(m) {
			n++
		}
	}
	return n
}

func TestTurnRequestFrom(t *testing.T) {
	seed := chatHistory(0, 0)
	seed = append(seed, fantasy.NewUserMessage(WorkingDirTurnSuffix("/work")))
	if got := turnRequestFrom(seed); got != latestQuestion {
		t.Fatalf("turnRequestFrom = %q, want the latest user question (engine notes skipped)", got)
	}

	withSummary := append([]fantasy.Message{fantasy.NewUserMessage(firstQuestion)},
		fantasy.NewUserMessage(compactionSummaryPrefix+"] earlier work"),
		fantasy.NewUserMessage(planReannouncePrefix+"] plan"),
		fantasy.NewUserMessage(turnRequestRestatePrefix+"] old copy"),
	)
	if got := turnRequestFrom(withSummary); got != firstQuestion {
		t.Fatalf("summaries and re-announcements are not the request, got %q", got)
	}

	if got := turnRequestFrom([]fantasy.Message{assistantText("only the model spoke")}); got != "" {
		t.Fatalf("no user message: want empty, got %q", got)
	}
}

func TestProactiveCompact_RestatesSummarizedRequest(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	msgs := chatHistory(20, 200)
	e.noteTurnRequest(msgs)

	res := e.proactiveCompact(context.Background(), msgs)
	if !res.compacted {
		t.Fatal("expected compaction")
	}
	if !containsUserText(res.dropped, latestQuestion) {
		t.Fatal("test setup: the oldest half must take the latest question")
	}
	if msgText(res.messages[0]) != firstQuestion {
		t.Fatalf("the pinned head is the first question: %q", msgText(res.messages[0]))
	}
	if !strings.Contains(msgText(res.messages[1]), compactionSummaryPrefix) {
		t.Fatalf("summary must follow the head: %q", msgText(res.messages[1]))
	}
	restated := msgText(res.messages[2])
	if !strings.HasPrefix(restated, turnRequestRestatePrefix) || !strings.HasSuffix(restated, "\n\n"+latestQuestion) {
		t.Fatalf("the latest question must be restated verbatim after the summary, got %q", restated)
	}
	if got := restateCount(res.messages); got != 1 {
		t.Fatalf("want exactly one restatement, got %d", got)
	}

	// Run-local: persistence never sees it and the record does not count it.
	if got := restateCount(e.dropRunLocalMessages(res.messages)); got != 0 {
		t.Fatalf("restatement must be run-local, %d survived dropRunLocalMessages", got)
	}
	rec := e.compactions[len(e.compactions)-1]
	if rec.Head != 1 || rec.Removed != len(res.dropped) {
		t.Fatalf("record = head %d removed %d, want head 1 removed %d", rec.Head, rec.Removed, len(res.dropped))
	}
}

func TestProactiveCompact_RepeatedCompactionKeepsOneRestatement(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	msgs := chatHistory(20, 200)
	e.noteTurnRequest(msgs)

	first := e.proactiveCompact(context.Background(), msgs)
	grown := append(append([]fantasy.Message(nil), first.messages...), assistantFiller(30, 200)...)
	second := e.proactiveCompact(context.Background(), grown)
	if !second.compacted {
		t.Fatal("expected a second compaction")
	}
	if got := restateCount(second.messages); got != 1 {
		t.Fatalf("repeated compaction must keep exactly one restatement, got %d", got)
	}
	if !strings.HasSuffix(msgText(second.messages[2]), "\n\n"+latestQuestion) {
		t.Fatalf("the fresh restatement must follow the new summary: %q", msgText(second.messages[2]))
	}
}

func TestForceCompact_RestatesSummarizedRequest(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	msgs := chatHistory(40, 200)
	e.noteTurnRequest(msgs)

	out := e.forceCompactMessageHistory(context.Background(), msgs)
	if got := restateCount(out); got != 1 {
		t.Fatalf("overflow compaction must restate the request once, got %d", got)
	}
	if !strings.HasSuffix(msgText(out[2]), "\n\n"+latestQuestion) {
		t.Fatalf("restatement must follow the summary: %q", msgText(out[2]))
	}
}

func TestCompaction_NoRestatementWhileRequestSurvives(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	// The latest question is the last message: the kept half carries it.
	msgs := append([]fantasy.Message{fantasy.NewUserMessage(firstQuestion)}, assistantFiller(20, 200)...)
	msgs = append(msgs, fantasy.NewUserMessage(latestQuestion))
	e.noteTurnRequest(msgs)

	res := e.proactiveCompact(context.Background(), msgs)
	if !res.compacted {
		t.Fatal("expected compaction")
	}
	if got := restateCount(res.messages); got != 0 {
		t.Fatalf("request still verbatim in the kept half: want no restatement, got %d", got)
	}

	// A first-turn run: the request IS the pinned head.
	e2 := newMockEngine(t, &mockModel{})
	only := append([]fantasy.Message{fantasy.NewUserMessage(latestQuestion)}, assistantFiller(20, 200)...)
	e2.noteTurnRequest(only)
	if res := e2.proactiveCompact(context.Background(), only); restateCount(res.messages) != 0 {
		t.Fatal("request in the pinned head: want no restatement")
	}

	// An engine with no noted request (direct callers) never restates.
	e3 := newMockEngine(t, &mockModel{})
	if res := e3.proactiveCompact(context.Background(), chatHistory(20, 200)); restateCount(res.messages) != 0 {
		t.Fatal("no noted request: want no restatement")
	}
}

func TestTurnRequestRestateText_Bounded(t *testing.T) {
	e := &engine{turnRequest: strings.Repeat("é", maxTurnRequestRestateBytes)}
	got := e.turnRequestRestateText(nil, nil)
	if len(got) > maxTurnRequestRestateBytes+512 {
		t.Fatalf("restatement not bounded: %d bytes", len(got))
	}
	if !strings.HasSuffix(got, "[request truncated]") {
		t.Fatalf("a truncated request must say so: %q", got[len(got)-40:])
	}
	if !strings.Contains(got, "é") || strings.Contains(got, "�") {
		t.Fatal("truncation must cut on a rune boundary")
	}
}

// TestRun_RestatesRequestSummarizedAtRoundStart drives the real run loop: a
// resumed chat turn whose history already holds enough of its own work that
// the round-0 compaction summarizes the latest question. The provider must
// receive that question verbatim after the summary, and the persisted
// compaction record must replay without the run-local copy.
func TestRun_RestatesRequestSummarizedAtRoundStart(t *testing.T) {
	slug := "ctx-restate-turn-request"
	recordContextMaxForModel(context.Background(), &namedMockModel{name: slug}, testContextWindow)
	initialMsgs := append([]fantasy.Message{
		fantasy.NewUserMessage(firstQuestion),
		fantasy.NewUserMessage(latestQuestion),
	}, assistantFiller(10, 38_000)...) // ~95K tokens -> round-0 compaction
	// A resumed turn ends on its last tool result (a provider call cannot end
	// on an assistant message), which is not a request either.
	initialMsgs = append(initialMsgs, elisionExchange("call_resume", `{"q":1}`, elisionText(10))...)
	model := &capturingModel{slug: slug, inputByCall: []int{40_000}}
	obs := &captureObserver{}
	res, err := Run(context.Background(), ModeInteractive, RunConfig{
		RuntimeDateInInput: true,
	}, Deps{
		Input:    historyInput{system: "s", msgs: initialMsgs, label: "seed"},
		Observer: obs,
		Policy:   NewInteractivePolicy(0, 0, nil, nil),
		Executor: &stubExecutor{},
		Model:    model,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasEvent(obs.events, evtContextCompacted) || len(res.Compactions) != 1 {
		t.Fatalf("expected one round-0 compaction, events=%v records=%d", obs.events, len(res.Compactions))
	}

	// call.Prompt[0] is the system message.
	sent := model.call(0)[1:]
	if got := restateCount(sent); got != 1 {
		t.Fatalf("the provider must see one restatement of the request, got %d", got)
	}
	if msgText(sent[0]) != firstQuestion || !strings.HasSuffix(msgText(sent[2]), "\n\n"+latestQuestion) {
		t.Fatalf("want head, summary, restated request; got %q / %q", msgText(sent[0]), msgText(sent[2]))
	}

	persisted := dropTurnRequestRestateMessages(sent)
	replayed := ApplyCompactionRecords(initialMsgs, res.Compactions)
	if len(replayed) != len(persisted) {
		t.Fatalf("replay len = %d, want %d (the run-local restatement excluded)", len(replayed), len(persisted))
	}
	for i := range replayed {
		if msgText(replayed[i]) != msgText(persisted[i]) {
			t.Errorf("replayed message[%d] mismatch:\n got: %q\nwant: %q", i, msgText(replayed[i]), msgText(persisted[i]))
		}
	}
}

// The summarizer is told the run's request even when the request survives in
// the kept half. In a chat the dropped half is then an EARLIER turn's work —
// in a chat that runs a patrol, a whole patrol run — and a summarizer shown
// only that half named the earlier task as the goal in progress.
func TestCompaction_HandsTheSummarizerTheCurrentRequest(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	var got []string
	e.compactionSummarizer = func(_ context.Context, in CompactionSummarizeInput) fantasy.Message {
		got = append(got, in.CurrentRequest)
		return fantasy.NewUserMessage(compactionSummaryPrefix + "] earlier turn's work")
	}
	msgs := append([]fantasy.Message{fantasy.NewUserMessage(firstQuestion)}, assistantFiller(20, 200)...)
	msgs = append(msgs, fantasy.NewUserMessage(latestQuestion))
	e.noteTurnRequest(msgs)
	msgs = append(msgs, assistantText("working on it"))

	res := e.proactiveCompact(context.Background(), msgs)
	if !res.compacted {
		t.Fatal("expected compaction")
	}
	if containsUserText(res.dropped, latestQuestion) {
		t.Fatal("test setup: the latest question must survive in the kept half")
	}
	if len(got) != 1 || got[0] != latestQuestion {
		t.Fatalf("summarizer CurrentRequest = %q, want [%q]", got, latestQuestion)
	}
}
