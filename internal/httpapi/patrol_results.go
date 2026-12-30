package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
)

// How a patrol run's turn ended (docs/PATROL-ALERTS.md). The scheduler knows a
// run was delivered; what became of it is read here, from the turn itself, and
// written with the turn's terminal state (store.FinishPatrolTurn).

// patrolTurn is what a patrol run's turn collects for its end.
type patrolTurn struct {
	s      *Server
	buf    *turnBuffer
	ref    store.PatrolRunRef
	turnID string

	mu sync.Mutex
	// signInNeeded: the turn went without a connector that needs signing in
	// again; signIn names those that have a name to show.
	signInNeeded bool
	signIn       []string
	// ended is set once the engine returned: its error, and whether the
	// turn's own time limit had passed by then.
	err      error
	timedOut bool
}

// patrolRun is the run a drained row carries; ok is false for any other input.
func patrolRun(queued *queuedLaunch, inputKind string) (ref store.PatrolRunRef, ok bool) {
	if queued == nil || inputKind != agent.InputKindChatPatrol || !strings.HasPrefix(queued.inputKey, store.ChatPatrolInputKeyPrefix) {
		return ref, false
	}
	return store.PatrolRunRef{InputID: queued.rowID, InputKey: queued.inputKey}, true
}

// patrolLaunchFailed counts a run whose turn did not even launch. Its caller
// puts the row back in the queue, unless this has ended the run by then: one
// that cannot start for the whole retry window has failed.
func (s *Server) patrolLaunchFailed(ctx context.Context, queued *queuedLaunch, inputKind string) {
	ref, ok := patrolRun(queued, inputKind)
	if !ok || s.notTakingTurns() != nil {
		return // a shutdown is not the patrol's fault
	}
	p := &patrolTurn{s: s, turnID: uuid.NewString(), ref: ref}
	now := time.Now()
	if err := s.store.StartPatrolRun(ctx, ref, p.turnID, now); err != nil {
		logging.From(ctx).Error("patrol run: recording its start failed", "err", safe.LogSafe(err.Error()))
		return
	}
	p.record(ctx, store.TurnStatusError, now.Unix(), false, couldNotStart())
}

func couldNotStart() store.PatrolTurnEnd {
	return store.PatrolTurnEnd{Result: models.PatrolFailed, Cause: models.PatrolCauseCouldNotStart, Temporary: true, RetryStart: true}
}

// startPatrolTurn marks a drained patrol row's turn as running. From here its
// end is recorded whatever happens to it: startTurn calls it once the turn is
// certain to launch.
func (s *Server) startPatrolTurn(ctx context.Context, buf *turnBuffer, queued *queuedLaunch, inputKind, turnID string) {
	ref, ok := patrolRun(queued, inputKind)
	if !ok {
		return
	}
	p := &patrolTurn{s: s, buf: buf, turnID: turnID, ref: ref}
	buf.patrol = p
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.StartPatrolRun(sctx, p.ref, turnID, time.Now()); err != nil {
		// The end writes the whole row, so only "running" is lost.
		logging.From(ctx).Error("patrol run: recording its start failed", "err", safe.LogSafe(err.Error()))
	}
}

// needsSignIn notes connectors the turn went without because their sign-in has
// expired (agent.TurnInput.OnConnectorNeedsSignIn). Safe on a nil patrolTurn.
func (p *patrolTurn) needsSignIn(names ...string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.signInNeeded = p.signInNeeded || len(names) > 0
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(p.signIn, n) {
			p.signIn = append(p.signIn, n)
		}
	}
}

// engineReturned notes how the engine ended.
func (p *patrolTurn) engineReturned(ctxErr, err error) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
	p.timedOut = errors.Is(ctxErr, context.DeadlineExceeded)
}

// end reads the run's result from the turn's last terminal frame and what the
// engine returned.
func (p *patrolTurn) end() store.PatrolTurnEnd {
	frame, data := p.buf.terminalFrame()
	stored := p.buf.promptRow.Load() > 0
	p.mu.Lock()
	defer p.mu.Unlock()

	if frame == "turn.completed" {
		if p.signInNeeded {
			return store.PatrolTurnEnd{Result: models.PatrolProblem, Cause: models.PatrolCauseConnectorSignIn, Detail: strings.Join(p.signIn, ", ")}
		}
		return store.PatrolTurnEnd{Result: models.PatrolSucceeded}
	}
	failed := func(cause string, temporary bool) store.PatrolTurnEnd {
		return store.PatrolTurnEnd{Result: models.PatrolFailed, Cause: cause, Temporary: temporary}
	}
	if p.timedOut {
		return failed(models.PatrolCauseTimeLimit, false)
	}
	var f struct {
		BudgetReached bool   `json:"budget_reached"`
		Reason        string `json:"reason"`
	}
	_ = json.Unmarshal(data, &f)
	if frame == "turn.cancelled" && f.BudgetReached {
		return failed(models.PatrolCauseCostLimit, false)
	}
	if p.s.shuttingDown.Load() {
		// The shutdown cancels turns the way a Stop does, and a turn can also
		// fail because what it runs on is going away. Neither is the
		// patrol's fault.
		return store.PatrolTurnEnd{Result: models.PatrolInterrupted}
	}
	if frame == "turn.cancelled" {
		return store.PatrolTurnEnd{Result: models.PatrolStopped}
	}
	if frame == "turn.model_required" {
		switch agentcore.StreamErrorReason(f.Reason) {
		case agentcore.ReasonRetryExhausted:
			return failed(models.PatrolCauseModelUnavailable, true)
		case agentcore.ReasonCreditsExhausted:
			return failed(models.PatrolCauseCredits, false)
		case agentcore.ReasonContextTooLarge:
			return failed(models.PatrolCauseContextTooLarge, false)
		default:
			return failed(models.PatrolCauseModelError, false)
		}
	}
	var refusal *agent.TurnRefusalError
	switch {
	case errors.As(p.err, &refusal):
		return failed(models.PatrolCauseModelNotAvailable, false)
	case errors.Is(p.err, agentcore.ErrGuardrailBlocked):
		return failed(models.PatrolCauseBlocked, false)
	case !stored && p.err != nil:
		// The box was at capacity, or the sandbox or the database was not
		// there: nothing about the patrol itself, and it may work in a
		// moment.
		return couldNotStart()
	default:
		// The reply could not be saved: the database again.
		return failed(models.PatrolCauseInternal, errors.Is(p.err, agent.ErrHistoryCommitFailed))
	}
}

const (
	patrolFinishTries   = 3
	patrolFinishTimeout = 5 * time.Second
)

// finish records the turn's terminal state and the run's result together, and
// sends the alert the run raises, if any.
func (p *patrolTurn) finish(ctx context.Context, status store.TurnStatus, finishedAt int64, lossy bool) {
	p.record(ctx, status, finishedAt, lossy, p.end())
}

func (p *patrolTurn) record(ctx context.Context, status store.TurnStatus, finishedAt int64, lossy bool, end store.PatrolTurnEnd) {
	var (
		alert *store.PatrolAlert
		err   error
	)
	for try := range patrolFinishTries {
		if try > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		fctx, cancel := context.WithTimeout(ctx, patrolFinishTimeout)
		alert, err = p.s.store.FinishPatrolTurn(fctx, p.ref, p.turnID, status, finishedAt, lossy, end)
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		logging.From(ctx).Error("patrol run: recording its result failed", "result", string(end.Result), "err", safe.LogSafe(err.Error()))
		// The turn itself must not stay running because of that.
		fctx, cancel := context.WithTimeout(ctx, patrolFinishTimeout)
		defer cancel()
		if err := p.s.store.FinishTurn(fctx, p.turnID, status, finishedAt, lossy); err != nil {
			logging.From(ctx).Error("persist FinishTurn failed", "err", err)
		}
		return
	}
	if alert != nil {
		p.s.dispatchPatrolAlert(*alert)
	}
}
