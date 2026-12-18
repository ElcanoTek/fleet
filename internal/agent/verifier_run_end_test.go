package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// stoppingVerifier is an end-of-run verifier the run's end lands in: the
// Stop ends its model call.
type stoppingVerifier struct {
	itMockModel
	stop  context.CancelFunc
	calls int
}

func (m *stoppingVerifier) Generate(ctx context.Context, _ fantasy.Call) (*fantasy.Response, error) {
	m.calls++
	m.stop()
	<-ctx.Done()
	return nil, fmt.Errorf("verifier request: %w", ctx.Err())
}

// TestAStopWhileTheVerifierJudgesEndsTheRunCancelled: a scheduled run is
// stopped while the end-of-run verifier judges it. The verifier's failed
// call is the run's end, not a verifier failure: it is not retried, spends no
// check and sends no "could not produce a valid verdict" repair nudge into the
// transcript, and the run ends as cancelled.
func TestAStopWhileTheVerifierJudgesEndsTheRunCancelled(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	scriptedRunContext = ctx
	t.Cleanup(func() { scriptedRunContext = nil })
	verifier := &stoppingVerifier{stop: stop}
	_, rec, _, err := scriptedRun(t, []struct{ tool, input string }{{"confirm_audit", cleanAudit}}, verifier, &pagesBroker{calls: map[string]int{}}, nil)
	if !errors.Is(err, agentcore.ErrRunCancelled) {
		t.Fatalf("err = %v, want ErrRunCancelled", err)
	}
	if errors.Is(err, agentcore.ErrCompletionUnverified) {
		t.Fatalf("err = %v: a stopped run failed as unverified", err)
	}
	if verifier.calls != 1 {
		t.Errorf("verifier calls = %d, want 1: the run's end is not an outage to retry", verifier.calls)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for i, ev := range rec.events {
		if ev != "enforcement" {
			continue
		}
		if msg, _ := rec.loads[i]["message"].(string); strings.Contains(msg, "verification") {
			t.Errorf("a stopped run was sent a verification repair nudge: %q", msg)
		}
	}
}

// TestExecute_AnErrorAfterTheRunEndedWritesNoFatalLine: an error Execute
// returns once the run's context has ended (a Stop, the time limit, a lost
// lease, a shutdown) is still returned, but the run's end is what the runner
// reports, as chat's failedTurnResult does a turn: no "[fatal]" line goes into
// the transcript. The same error on a live run writes one.
func TestExecute_AnErrorAfterTheRunEndedWritesNoFatalLine(t *testing.T) {
	fatalLines := func(a *Agent) int {
		n := 0
		for _, m := range a.logSession.SnapshotMessages() {
			if strings.HasPrefix(m.Content, "[fatal] ") {
				n++
			}
		}
		return n
	}
	ended, stop := context.WithCancel(context.Background())
	stop()
	a := newTestScheduledAgent(t, nil)
	a.model = nil
	if err := a.Execute(ended, "do the thing"); err == nil {
		t.Fatal("the error was not returned")
	}
	if n := fatalLines(a); n != 0 {
		t.Errorf("%d [fatal] lines after the run ended, want none", n)
	}

	live := newTestScheduledAgent(t, nil)
	live.model = nil
	if err := live.Execute(context.Background(), "do the thing"); err == nil {
		t.Fatal("the error was not returned")
	}
	if n := fatalLines(live); n != 1 {
		t.Errorf("%d [fatal] lines on a live run, want 1", n)
	}
}
