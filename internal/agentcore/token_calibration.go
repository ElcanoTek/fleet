package agentcore

import (
	"context"
	"math"

	"charm.land/fantasy"
)

// Calibrated token estimates (docs/PATROL-COST-CONTROLS.md).
//
// Before a turn's first provider call nothing has measured the prompt, so the
// pre-round pressure check sizes it at about four characters a token. Dense
// output (tables of numbers, ids, base64) costs up to several times that, by
// tokenizer as much as by data, so a chat patrol waking on 150K+ real tokens
// could read as less than its 80K resend budget and send the whole history
// uncached. The provider reports the real size after every call; the ratio of
// the two is carried from turn to turn and corrects the next first estimate.
//
// Only the history is scaled. The system prompt and the tool schemas are
// counted at the plain rate and subtracted from the measured size, so the rate
// is a property of this conversation's data. It moves an estimate only: a size
// the provider reported is always used as it is.

const (
	// minTokenCalibration keeps a calibrated estimate from ever being smaller
	// than the plain one: under-counting is the failure this fixes.
	minTokenCalibration = 1.0
	// maxTokenCalibration bounds what one odd measurement can do. Measured
	// rates for dense numeric output run from 2.4 to about 7.
	maxTokenCalibration = 6.0
	// minCalibrationHistoryTokens is the least history a measurement is taken
	// from. Under it the plain count's error on the prefix would be read as a
	// property of the history.
	minCalibrationHistoryTokens = 2_000
)

// TokenCalibration carries a conversation's measured token rate from one run
// to the next. A non-nil RunConfig.TokenCalibration turns calibration on for
// the run, the zero value included.
type TokenCalibration struct {
	// Model is the slug the rate was measured on. Tokenizers differ too much
	// for the rate to say anything about another model, so it is ignored when
	// the run is on one.
	Model string
	// Rate is provider tokens per estimated history token, 0 when unknown.
	Rate float64
	// PromptTokens and HistoryTokens derive a rate when Rate is unknown (a turn
	// stored before rates were): the input size the provider reported for the
	// previous turn's last call, and EstimateHistoryTokens of the history that
	// call carried.
	PromptTokens  int
	HistoryTokens int
	// Rewrite is set when the driver rewrote the history after the size above
	// (or the rate) was measured.
	Rewrite *HistoryRewrite
}

// HistoryRewrite sizes a history, and the tool results in it, before and after
// a wake shortened old results or replaced them with a carry-forward record.
type HistoryRewrite struct {
	HistoryBefore, HistoryAfter int
	ResultsBefore, ResultsAfter int
}

// MeasureRewrite sizes a rewrite of before into after.
func MeasureRewrite(before, after []fantasy.Message, modelSlug string) *HistoryRewrite {
	return &HistoryRewrite{
		HistoryBefore: EstimateHistoryTokens(before, modelSlug), HistoryAfter: EstimateHistoryTokens(after, modelSlug),
		ResultsBefore: toolResultTokens(before), ResultsAfter: toolResultTokens(after),
	}
}

// adjust is rate for the rewritten history. What a history costs above the
// plain estimate sits in its dense tool results, so the excess shrinks with
// them. Keeping the old rate would size the prose that is left as if it were
// tables, and buy a summary of a history that is already small.
func (w *HistoryRewrite) adjust(rate float64) float64 {
	rate = clampTokenCalibration(rate)
	if w == nil || w.HistoryAfter <= 0 || w.ResultsBefore <= 0 {
		return rate
	}
	excess := (rate - 1) * float64(w.HistoryBefore) * min(1, float64(w.ResultsAfter)/float64(w.ResultsBefore))
	return clampTokenCalibration(1 + excess/float64(w.HistoryAfter))
}

// clampTokenCalibration bounds rate; anything that is not a usable number is 1.
func clampTokenCalibration(rate float64) float64 {
	if math.IsNaN(rate) || rate < minTokenCalibration {
		return minTokenCalibration
	}
	return min(rate, maxTokenCalibration)
}

// EstimateHistoryTokens is the uncalibrated size of messages as the in-round
// guard sends them (oversized payloads as their stubs), in the estimator's
// tokens for modelSlug.
func EstimateHistoryTokens(messages []fantasy.Message, modelSlug string) int {
	sent := cloneFantasyMessages(messages)
	reduceHistoricalPayloadsToHardCap(sent, toolNamesByCallID(sent))
	return estimateModelMessagesTokensForModel(sent, modelSlug)
}

func toolResultTokens(messages []fantasy.Message) int {
	total := 0
	for _, m := range messages {
		for _, part := range m.Content {
			if tr, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok {
				total += estimateToolResultTokens(tr.Output)
			}
		}
	}
	return total
}

// enoughToCalibrate reports whether a history of historyTokens is large
// enough, beside the prefix, for its rate to be read off a whole prompt.
func enoughToCalibrate(historyTokens, prefixTokens int) bool {
	return historyTokens >= minCalibrationHistoryTokens && historyTokens >= prefixTokens/2
}

// seedTokenCalibration starts the run from the rate the driver carried over,
// deriving it from the previous turn's measured size when none was stored.
// Called once the prefix is known.
func (e *engine) seedTokenCalibration(seed *TokenCalibration) {
	if e == nil || seed == nil {
		return
	}
	cal := &TokenCalibration{Model: seed.Model, Rate: minTokenCalibration}
	prefix := e.modelContextPrefix.systemTokens + e.modelContextPrefix.toolTokens
	switch {
	case seed.Rate > 0:
		cal.Rate = clampTokenCalibration(seed.Rate)
	case seed.PromptTokens > 0 && enoughToCalibrate(seed.HistoryTokens, prefix):
		cal.Rate = clampTokenCalibration(float64(seed.PromptTokens-prefix) / float64(seed.HistoryTokens))
	}
	cal.Rate = seed.Rewrite.adjust(cal.Rate)
	e.calibration = cal
}

// calibratedRate is the rate to scale a history estimate for modelSlug by.
func (e *engine) calibratedRate(modelSlug string) float64 {
	if e.calibration == nil || e.calibration.Model != modelSlug {
		return minTokenCalibration
	}
	return clampTokenCalibration(e.calibration.Rate)
}

// calibrationProbeStep is the last PrepareStep: it notes the size, in the
// estimator's tokens, of exactly the history this step sends, for
// noteTokenCalibration to compare with what the provider reports for it.
func (e *engine) calibrationProbeStep(modelSlug string) fantasy.PrepareStepFunction {
	if e.calibration == nil {
		return nil
	}
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		e.sentHistoryTokens = estimateBudgetMessagesTokensForModel(opts.Messages, e.modelContextPrefix, modelSlug)
		return ctx, fantasy.PrepareStepResult{}, nil
	}
}

// noteTokenCalibration refreshes the rate from a finished step: a real
// measurement replaces it, and a history too small to measure moves it halfway
// back to the plain estimate, so an old rate does not outlive its data.
func (e *engine) noteTokenCalibration(modelSlug string, usage fantasy.Usage) {
	if e.calibration == nil || modelSlug == "" {
		return
	}
	sent := e.sentHistoryTokens
	e.sentHistoryTokens = 0
	measured := int(usage.InputTokens + usage.CacheReadTokens)
	if measured <= 0 || sent <= 0 {
		return
	}
	prefix := e.modelContextPrefix.systemTokens + e.modelContextPrefix.toolTokens
	rate := e.calibratedRate(modelSlug)
	if enoughToCalibrate(sent, prefix) {
		rate = clampTokenCalibration(float64(measured-prefix) / float64(sent))
	} else {
		rate = 1 + (rate-1)/2
	}
	e.calibration.Model, e.calibration.Rate = modelSlug, rate
}

// tokenCalibrationFor is the rate to store for the next turn, 0 when the run
// did not calibrate or measured another model than modelSlug.
func (e *engine) tokenCalibrationFor(modelSlug string) float64 {
	if e == nil || e.calibration == nil || modelSlug == "" || e.calibration.Model != modelSlug {
		return 0
	}
	return math.Round(e.calibration.Rate*1000) / 1000
}
