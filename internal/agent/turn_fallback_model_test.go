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

// TestScheduledRunReportsTheRouteThatServedIt (F-209): a scheduled run on a
// zero-rated model whose provider rejects the request is served by the
// task's paid fallback model, and the agent names that route so the runner
// files the run's spend under it, whether the run completes or fails. A run
// its own model serves names its own route.
func TestScheduledRunReportsTheRouteThatServedIt(t *testing.T) {
	const freeModel, paidFallback = "meta-llama/llama-4-maverick:free", "anthropic/claude-opus-4.8"
	audit := fakellm.ToolStep(fakellm.ToolCall{ID: "audit-1", Name: "confirm_audit", Arguments: `{"success":true,` +
		`"reasoning":"no-op task: nothing produced, nothing to verify",` +
		`"artifacts_checked":["n/a"],"workflow_sections_checked":["task"],` +
		`"critical_actions":[{"tool":"none"}],"send_contract_checked":false,` +
		`"attachments_checked":[],"remaining_risks":[]}`})
	fake := fakellm.New()
	// The end-of-run completion verifier asks non-streaming for its verdict.
	verdict := fakellm.TextStep(`{"missing_actions":[],"reasoning":"scripted verdict"}`)
	fake.SetDefault(fakellm.Scenario{NonStreaming: &verdict, Steps: []fakellm.Step{audit, fakellm.TextStep("pacing checked")}})
	// The scripted model never confirms its audit: the run ends at the round
	// cap, a failure whose spend still counts.
	fake.Scenario("never-audits", fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("pacing checked")}})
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

	completed := newTestScheduledAgent(t, resolve(freeModel))
	completed.fallbackModel = resolve(paidFallback)
	if err := completed.Execute(ctx, "check the pacing"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := completed.ServedModel(); !agentcore.SameModelRoute(got, resolve(paidFallback)) {
		t.Fatalf("completed run ServedModel = %v, want the paid fallback %q", got, paidFallback)
	}

	failed := newTestScheduledAgent(t, resolve(freeModel))
	failed.fallbackModel = resolve(paidFallback)
	if err := failed.Execute(ctx, "check the pacing [[scenario:never-audits]]"); err == nil {
		t.Fatal("the never-audits run passed its finish check; the test no longer covers a failed run")
	}
	if got := failed.ServedModel(); !agentcore.SameModelRoute(got, resolve(paidFallback)) {
		t.Fatalf("failed run ServedModel = %v, want the paid fallback %q", got, paidFallback)
	}

	own := newTestScheduledAgent(t, resolve(paidFallback))
	if err := own.Execute(ctx, "check the pacing"); err != nil {
		t.Fatalf("Execute on the paid model: %v", err)
	}
	if got := own.ServedModel(); !agentcore.SameModelRoute(got, resolve(paidFallback)) {
		t.Fatalf("own-model run ServedModel = %v, want its own route", got)
	}
}
