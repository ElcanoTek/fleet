package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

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
