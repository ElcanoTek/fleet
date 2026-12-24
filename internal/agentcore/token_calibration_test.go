package agentcore

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"charm.land/fantasy"
)

// denseTable is tool output that costs far more than a token per four bytes.
func denseTable(rows int) string {
	var b strings.Builder
	for i := range rows {
		fmt.Fprintf(&b, "%d,%d.%04d,0.%06d,%d\n", 100000+i, i*37%997, i*7919%10000, i*104729%1000000, i*31)
	}
	return b.String()
}

func toolRound(id, tool, input, result string) []fantasy.Message {
	return []fantasy.Message{
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: id, ToolName: tool, Input: input}}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: id, Output: fantasy.ToolResultOutputContentText{Text: result}}}},
	}
}

func calibratedEngine(t *testing.T, seed *TokenCalibration) *engine {
	t.Helper()
	e := newMockEngine(t, &mockModel{})
	e.setModelContextPrefix("system prompt", nil)
	e.seedTokenCalibration(seed)
	return e
}

func TestSeedTokenCalibration(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed TokenCalibration
		want float64
	}{
		{"nothing known", TokenCalibration{}, 1},
		{"stored rate", TokenCalibration{Rate: 3.2}, 3.2},
		{"stored rate over the top bound", TokenCalibration{Rate: 40}, 6},
		{"stored rate under the plain estimate", TokenCalibration{Rate: 0.4}, 1},
		{"not a number", TokenCalibration{Rate: math.NaN()}, 1},
		{"derived from a turn stored before rates were", TokenCalibration{PromptTokens: 120_000, HistoryTokens: 40_000}, 3},
		{"derived, bounded", TokenCalibration{PromptTokens: 900_000, HistoryTokens: 40_000}, 6},
		{"too little history to derive from", TokenCalibration{PromptTokens: 9_000, HistoryTokens: 900}, 1},
		// 40K tokens, 30K of them in results at 3x; the wake keeps 5K of the
		// results and 15K in all, so 1 + 2*40/15 * 5/30.
		{"after a rewrite", TokenCalibration{Rate: 3, Rewrite: &HistoryRewrite{HistoryBefore: 40_000, HistoryAfter: 15_000, ResultsBefore: 30_000, ResultsAfter: 5_000}}, 1 + 2*40.0/15*5/30},
		{"after a rewrite that left only prose", TokenCalibration{Rate: 3, Rewrite: &HistoryRewrite{HistoryBefore: 40_000, HistoryAfter: 4_000, ResultsBefore: 30_000}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.seed.Model = "mock-model"
			e := calibratedEngine(t, &tc.seed)
			if got := e.calibratedRate("mock-model"); math.Abs(got-tc.want) > 0.01 {
				t.Errorf("rate = %v, want %v", got, tc.want)
			}
			if got := e.calibratedRate("another/model"); got != 1 {
				t.Errorf("rate for another model = %v, want 1: tokenizers differ", got)
			}
		})
	}
	if e := calibratedEngine(t, nil); e.calibratedRate("mock-model") != 1 || e.calibrationProbeStep("mock-model") != nil || e.tokenCalibrationFor("mock-model") != 0 {
		t.Error("a run that did not ask for calibration calibrates")
	}
}

// A fresh measurement replaces the rate; a history too small to measure moves
// it back toward the plain estimate; a step that reports nothing leaves it.
func TestNoteTokenCalibrationRefreshesAndDecays(t *testing.T) {
	e := calibratedEngine(t, &TokenCalibration{Model: "mock-model", Rate: 4})
	probe := e.calibrationProbeStep("mock-model")
	send := func(messages []fantasy.Message) int {
		if _, _, err := probe(context.Background(), fantasy.PrepareStepFunctionOptions{Messages: messages}); err != nil {
			t.Fatal(err)
		}
		return e.sentHistoryTokens
	}
	prefix := e.modelContextPrefix.systemTokens + e.modelContextPrefix.toolTokens

	big := []fantasy.Message{fantasy.NewUserMessage(strings.Repeat("words and more words. ", 2000))}
	sent := send(big)
	e.noteTokenCalibration("mock-model", fantasy.Usage{})
	if got := e.tokenCalibrationFor("mock-model"); got != 4 {
		t.Fatalf("rate after a step without usage = %v, want 4 unchanged", got)
	}
	send(big)
	e.noteTokenCalibration("mock-model", fantasy.Usage{InputTokens: int64(prefix), CacheReadTokens: int64(sent * 2)})
	if got := e.tokenCalibrationFor("mock-model"); got != 2 {
		t.Fatalf("rate after a measured step = %v, want the measured 2", got)
	}
	send([]fantasy.Message{fantasy.NewUserMessage("hi")})
	e.noteTokenCalibration("mock-model", fantasy.Usage{InputTokens: 5_000})
	if got := e.tokenCalibrationFor("mock-model"); got != 1.5 {
		t.Fatalf("rate after a small history = %v, want 1.5 (halfway back)", got)
	}
	if got := e.tokenCalibrationFor("another/model"); got != 0 {
		t.Errorf("rate stored for a model that was not measured = %v, want 0", got)
	}
}

// The production case: a dense transcript that the plain estimate puts under
// the resend budget and that is really over it.
func TestCalibratedEstimateSeesADenseHistoryOverTheResendBudget(t *testing.T) {
	history := append(make([]fantasy.Message, 0, 25), fantasy.NewUserMessage("patrol"))
	for i := range 12 {
		history = append(history, toolRound(fmt.Sprintf("c%d", i), "report", `{}`, denseTable(500))...)
	}
	plain := calibratedEngine(t, nil).estimateRequestTokens(history)
	budget := contextResendBudgetTokens()
	if plain >= budget {
		t.Fatalf("fixture: plain estimate %d is already over the %d budget", plain, budget)
	}
	e := calibratedEngine(t, &TokenCalibration{Model: "mock-model", Rate: 3})
	got := e.estimateRequestTokens(history)
	if got <= budget {
		t.Fatalf("calibrated estimate = %d, want it over the %d budget (plain %d)", got, budget, plain)
	}
	if got > 3*plain+1 {
		t.Errorf("calibrated estimate = %d, want at most the rate times the plain %d", got, plain)
	}
	if other := e.estimateRequestTokensForSlug(history, "another/model"); other > plain*2 {
		t.Errorf("estimate for another model = %d, want it unscaled", other)
	}
}
