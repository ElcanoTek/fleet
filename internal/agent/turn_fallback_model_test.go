package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/fakellm"
)

// rejectModel answers 400 "Provider returned error" (the relayed rejection the
// engine fails over on) for every request naming model, and hands every other
// request to next.
func rejectModel(model string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		if req.Model == model {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Provider returned error"}}`))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

// TestRunTurnReportsTheModelAPatrolFellBackTo (F-81): a patrol turn in a chat
// on a zero-rated model whose provider rejects the request is answered by the
// paid fallback model. The result names the fallback and says the turn fell
// back, so its spend is recorded under the model that billed it rather than
// the chat's free model. A turn the chat's own model answers does not.
func TestRunTurnReportsTheModelAPatrolFellBackTo(t *testing.T) {
	const freeModel, paidFallback = "meta-llama/llama-4-maverick:free", "anthropic/claude-opus-4.8"
	prev := agentcore.CurrentFallbackModel()
	agentcore.SetFallbackModel(paidFallback)
	t.Cleanup(func() { agentcore.SetFallbackModel(prev) })

	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("pacing checked")}})
	mgr := newFakeLLMManagerWithHandler(t, rejectModel(freeModel, fake.Handler()), nil)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := mgr.RunTurn(ctx, TurnInput{
		UserMessage: "check the pacing",
		Model:       freeModel,
		InputKind:   InputKindChatPatrol,
	}, &recordingSink{})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Model != paidFallback || !res.FellBack {
		t.Fatalf("patrol result model = %q, fell back = %v; want %q and true", res.Model, res.FellBack, paidFallback)
	}

	res, err = mgr.RunTurn(ctx, TurnInput{UserMessage: "and now on the paid model", Model: paidFallback}, &recordingSink{})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Model != paidFallback || res.FellBack {
		t.Fatalf("own-model result model = %q, fell back = %v; want %q and false", res.Model, res.FellBack, paidFallback)
	}
}

// TestScheduledRunReportsTheModelItFellBackTo (F-209): a scheduled run on a
// zero-rated model whose provider rejects the request is served by the task's
// paid fallback model, and the agent names that model so the runner files the
// run's spend under it. A run its own model serves names none. The scripted
// model never confirms its audit, so both runs end at the round cap: a failed
// run's spend still counts, so the attribution must hold whatever the outcome.
func TestScheduledRunReportsTheModelItFellBackTo(t *testing.T) {
	const freeModel, paidFallback = "meta-llama/llama-4-maverick:free", "anthropic/claude-opus-4.8"
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("pacing checked")}})
	mgr := newFakeLLMManagerWithHandler(t, rejectModel(freeModel, fake.Handler()), nil)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resolve := func(slug string) fantasy.LanguageModel {
		m, err := mgr.Resolve(ctx, slug)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", slug, err)
		}
		return m
	}

	a := newTestScheduledAgent(t, resolve(freeModel))
	a.fallbackModel = resolve(paidFallback)
	if err := a.Execute(ctx, "check the pacing"); err == nil {
		t.Fatal("the scripted run unexpectedly passed its finish check; the test no longer covers a failed run")
	}
	if got := a.FellBackTo(); got != paidFallback {
		t.Fatalf("FellBackTo = %q after a run its free model's provider rejected; want %q", got, paidFallback)
	}

	own := newTestScheduledAgent(t, resolve(paidFallback))
	_ = own.Execute(ctx, "check the pacing")
	if got := own.FellBackTo(); got != "" {
		t.Fatalf("FellBackTo = %q for a run its own model served; want none", got)
	}
}
