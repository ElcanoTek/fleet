package agent

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/fakellm"
)

// OnReplyStored is the moment "a reply finished" (docs/READY-REPLIES.md): after
// the reply is stored and before a client hears of it, for a turn that ran to
// completion and no other.
func TestManagerRunTurn_OnReplyStored(t *testing.T) {
	for _, tt := range []struct {
		name string
		step fakellm.Step
		stop bool
		want []string
	}{
		{"completed", fakellm.TextStep("done"), false, []string{"committed", "stored", "turn.completed"}},
		{"stopped", fakellm.TextStep("never reached"), true, []string{"committed", "turn.cancelled"}},
		{"failed", fakellm.StatusStep(400), false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := fakellm.New()
			fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{tt.step}})
			mgr := newFakeLLMManager(t, fake)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()

			var order []string
			sink := &recordingSink{onEmit: func(event string, _ any) {
				if event == "turn.completed" || event == "turn.cancelled" {
					order = append(order, event)
				}
			}}
			_, err := mgr.RunTurn(ctx, TurnInput{
				UserMessage: "hi",
				Model:       "anthropic/claude-opus-4.8",
				CommitUser: func(context.Context, HistoryEntry) error {
					if tt.stop {
						cancel()
					}
					return nil
				},
				CommitTerminal: func([]HistoryEntry, bool) error { order = append(order, "committed"); return nil },
				OnReplyStored:  func() { order = append(order, "stored") },
			}, sink)
			if (err != nil) != (tt.name == "failed") {
				t.Fatalf("RunTurn err = %v", err)
			}
			if !slices.Equal(order, tt.want) {
				t.Errorf("order = %v, want %v", order, tt.want)
			}
		})
	}
}
