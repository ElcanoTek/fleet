package agentcore

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/guardrail"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
)

var ErrGuardrailBlocked = errors.New("content blocked by workspace guardrail")

type guardrailPolicy struct {
	mode     string
	block    bool
	profile  string
	detector guardrail.Detector
}

var (
	guardrailMu      sync.RWMutex
	processGuardrail *guardrailPolicy
)

func SetGuardrail(enabled, block bool, mode, profile string, detector guardrail.Detector) {
	guardrailMu.Lock()
	defer guardrailMu.Unlock()
	if !enabled || detector == nil {
		processGuardrail = nil
		return
	}
	processGuardrail = &guardrailPolicy{mode: mode, block: block, profile: profile, detector: detector}
}

func currentGuardrail() *guardrailPolicy {
	guardrailMu.RLock()
	defer guardrailMu.RUnlock()
	return processGuardrail
}

func screenText(ctx context.Context, source, text string) (bool, error) {
	p := currentGuardrail()
	if p == nil || text == "" {
		return false, nil
	}
	v, err := p.detector.Check(ctx, p.profile, source, text)
	return p.judge(ctx, source, v, err)
}

// judge maps the detector's answer for one text to screenText's outcome, and
// counts and logs it: a detector error is detector_error (the text is blocked
// in block mode and let through in observe mode), a clean verdict is clean, a
// flagged one is flagged (blocked in block mode). Its caller has already ruled
// out the one error that is not the detector's: the run's own end
// (screenSeedMessages).
func (p *guardrailPolicy) judge(ctx context.Context, source string, v guardrail.Verdict, err error) (bool, error) {
	if err != nil {
		metrics.RecordGuardrailVerdict(source, p.mode, "detector_error")
		logging.From(ctx).Error("guardrail: detector unavailable", "content_source", source, "mode", p.mode, "err", err)
		if p.block {
			return true, fmt.Errorf("%w: detector unavailable", ErrGuardrailBlocked)
		}
		return false, nil
	}
	if !v.Flagged {
		metrics.RecordGuardrailVerdict(source, p.mode, "clean")
		return false, nil
	}
	logging.From(ctx).Warn("guardrail: content flagged", "content_source", source, "profile", p.profile, "mode", p.mode, "score", fmt.Sprintf("%.3f", v.Score))
	metrics.RecordGuardrailVerdict(source, p.mode, "flagged")
	if p.block {
		return true, fmt.Errorf("%w: profile %s", ErrGuardrailBlocked, p.profile)
	}
	return false, nil
}

// screenSeedMessages screens the run's user and task messages before the
// first model call (the ingress guardrail, #702), on the run's own context: a
// run that has ended has nothing left to protect.
//
// The run's end is not a detector failure. A Stop, a time limit, a lost lease
// or a shutdown that lands while the detector checks ends its request (the
// HTTP detector's request carries the context), and that error used to be
// judged like any other: in block mode the run failed as a guardrail block
// (ErrGuardrailBlocked, "detector unavailable", which the scheduled driver
// wrote into a stopped run's transcript as its fatal error and the runner
// reported as an application failure), and in either mode a detector_error was
// counted and logged as an error. So an error the detector returns once the
// run's context has ended is the run's end: it is neither counted nor logged
// as a detector error, and screenSeedMessages returns errRunEnded, which Run
// turns into the cancelled result every other end of the run gets
// (cancelledBeforeStart). A detector that fails while the run is live still
// blocks in block mode and still lets the text through in observe mode, and a
// verdict the detector did return still counts, flagged or clean, whenever
// the run ends.
func screenSeedMessages(ctx context.Context, messages []fantasy.Message) error {
	p := currentGuardrail()
	if p == nil {
		return nil
	}
	for _, message := range messages {
		if message.Role != fantasy.MessageRoleUser {
			continue
		}
		for _, part := range message.Content {
			text, ok := fantasy.AsMessagePart[fantasy.TextPart](part)
			if !ok || text.Text == "" {
				continue
			}
			v, err := p.detector.Check(ctx, p.profile, "user_message", text.Text)
			if err != nil && ctx.Err() != nil {
				logging.From(ctx).Info("guardrail: the run ended before its messages were screened", "content_source", "user_message", "mode", p.mode, "err", err)
				return errRunEnded
			}
			blocked, err := p.judge(ctx, "user_message", v, err)
			if err := seedScreenError(blocked, err); err != nil {
				return err
			}
		}
	}
	return nil
}

// maxGuardrailScreenBytes bounds the text handed to the out-of-process
// detector. Tool output is governed BEFORE the model-output cap
// (governToolOutput → boundModelToolOutput), so without this bound a multi-MB
// bash log is marshalled whole into a 5 s HTTP call; the resulting timeout is a
// detector_error, which in block mode replaces perfectly benign output with the
// [BLOCKED] marker. The screened sample keeps the head and tail (where an
// injection payload is most likely to be placed to survive the model cap) and
// marks the elision; the tool result itself is not altered here.
const maxGuardrailScreenBytes = 256 << 10

// guardrailScreenSample returns the bounded head+tail sample of text that is
// sent to the detector.
func guardrailScreenSample(text string) string {
	return headTailPreview(text, maxGuardrailScreenBytes)
}

// seedScreenError maps a screenText outcome to the error screenSeedMessages
// returns. screenText pairs blocked with a wrapped ErrGuardrailBlocked today,
// but the block must be structural: a (blocked=true, err=nil) shape from any
// future detector path must never degrade into "seed accepted", so it fails
// closed here rather than relying on the pairing.
func seedScreenError(blocked bool, err error) error {
	if err != nil {
		return err
	}
	if blocked {
		return fmt.Errorf("%w: user_message", ErrGuardrailBlocked)
	}
	return nil
}

// guardrailCheckTimeout bounds one tool-output screen on its settle context.
// It is the detector's own time limit (guardrail.CheckTimeout, the HTTP
// detector's client timeout), so a screen takes no longer on that context
// than it could on the run's, and a detector with no limit of its own is held
// to the same one. A var so tests can shorten it.
var guardrailCheckTimeout = guardrail.CheckTimeout

// screenToolOutput screens text a tool call produced (or a gate's refusal,
// or a hook's fragment) before it can become model context. The text is kept
// whether or not its run still runs, so the detector checks it on
// settleContext rather than on the run's context: the run's end is not a
// detector failure. A detector that does fail, with an error or by running
// past guardrailCheckTimeout (or past what is left of afterRunSettleBudget once
// the run has ended), still blocks the text in block mode and lets it through
// in observe mode (screenText).
func screenToolOutput(ctx context.Context, toolName, text string) (string, bool) {
	if currentGuardrail() == nil {
		return text, false // off: nothing to check, so no context to build
	}
	sctx, release := settleContext(ctx)
	defer release()
	cctx, cancel := context.WithTimeout(sctx, guardrailCheckTimeout)
	defer cancel()
	blocked, err := screenText(cctx, "tool_output", guardrailScreenSample(text))
	if err != nil || blocked {
		logging.From(ctx).Warn("guardrail: withheld tool output", "tool", toolName)
		return "[BLOCKED: workspace content guardrail]", true
	}
	return text, false
}
