package admincli

import (
	"errors"
	"testing"
)

// The rollout's partial-failure line says what it changed in words that
// agree with each count (QA #2102: "workspace model tier(s) and 1 task(s)").
func TestFormatChatRolloutPartialErrorAgreesWithItsCounts(t *testing.T) {
	t.Parallel()
	err := errors.New("chat db unavailable")
	for _, c := range []struct {
		tiers, tasks int
		want         string
	}{
		{1, 1, "rollout conversations: chat db unavailable (1 workspace model tier and 1 task updated before chat rollout failed)"},
		{2, 2, "rollout conversations: chat db unavailable (2 workspace model tiers and 2 tasks updated before chat rollout failed)"},
		{1, 0, "rollout conversations: chat db unavailable (1 workspace model tier updated before chat rollout failed)"},
		{0, 1, "rollout conversations: chat db unavailable (1 task updated before chat rollout failed)"},
		{0, 2, "rollout conversations: chat db unavailable (2 tasks updated before chat rollout failed)"},
	} {
		if got := formatChatRolloutPartialError(err, c.tiers, c.tasks); got != c.want {
			t.Errorf("tiers=%d tasks=%d:\n got  %q\n want %q", c.tiers, c.tasks, got, c.want)
		}
	}
}
