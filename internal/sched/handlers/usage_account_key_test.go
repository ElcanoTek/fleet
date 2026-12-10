package handlers

import (
	"testing"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// TestMergeUsageKeysUsersByAccount: grouped by user, a person whose email a
// meter holds in other capitals is one row under the account's key, with
// both meters' spend; grouped by anything else, keys that differ only in
// case stay apart.
func TestMergeUsageKeysUsersByAccount(t *testing.T) {
	t.Parallel()
	task := []models.UsageBucket{{Key: "alice@example.com", TaskCostUSD: 3, TaskIterations: 1, PromptTokens: 30}}
	chat := []models.UsageBucket{
		{Key: "alice@example.com", ChatCostUSD: 2, ChatTurns: 1, PromptTokens: 10},
		{Key: "Alice@Example.com", ChatCostUSD: 6, ChatTurns: 1, PromptTokens: 10},
	}
	got := mergeUsage("user", task, chat)
	if len(got) != 1 {
		t.Fatalf("buckets = %+v, want one row for alice", got)
	}
	if b := got[0]; b.Key != "alice@example.com" || b.CostUSD != 11 || b.TaskCostUSD != 3 || b.ChatCostUSD != 8 || b.ChatTurns != 2 || b.PromptTokens != 50 {
		t.Errorf("row = %+v, want alice@example.com with $3 of tasks and $8 over two chat turns", b)
	}

	byModel := mergeUsage("model", nil, []models.UsageBucket{
		{Key: "vendor/model", ChatCostUSD: 1, ChatTurns: 1},
		{Key: "Vendor/Model", ChatCostUSD: 1, ChatTurns: 1},
	})
	if len(byModel) != 2 {
		t.Errorf("model buckets = %+v, want the two model keys kept apart", byModel)
	}
}
