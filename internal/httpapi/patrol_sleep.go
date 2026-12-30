package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// What a finishing patrol run is told by fleet for its carry-forward record
// (docs/PATROL-COST-CONTROLS.md): when the chat's next patrol fires, and what
// the turn journal and the approvals table say was done, decided and left
// waiting. The model writes the rest of the record; it never writes these.

const (
	// maxLedgerDecisions bounds the settled cards listed, newest kept.
	maxLedgerDecisions = 20
	// maxLedgerOtherTools bounds the tools named in the count of other calls.
	maxLedgerOtherTools = 12
	// maxLedgerResultRunes bounds a result excerpt, which is where an id an
	// action returned is found.
	maxLedgerResultRunes = 200
)

// ledgerNativeActions are fleet's own tools that act outside the sandbox but
// are not in the bundle's critical list.
var ledgerNativeActions = map[string]bool{
	tools.ChatPatrolToolName: true,
	"schedule_task":          true,
	"manage_tasks":           true,
}

// patrolSleep is agent.TurnInput.PatrolSleep for a turn, nil unless it is a
// patrol run.
func (s *Server) patrolSleep(user, convID, inputKind string, journal *turnJournalWriter) *agent.PatrolSleep {
	if inputKind != agent.InputKindChatPatrol || strings.TrimSpace(user) == "" {
		return nil
	}
	return &agent.PatrolSleep{
		NextWake: func(ctx context.Context) (time.Time, bool, error) {
			// Everyone's schedules in the chat: the next run is sent this
			// history whoever set it up.
			list, err := s.store.ListChatSchedules(ctx, "", convID, false)
			if err != nil {
				return time.Time{}, false, err
			}
			at, ok := nextPatrolWake(list)
			return at, ok, nil
		},
		Ledger: func(ctx context.Context, span agent.LedgerSpan, isCritical func(string) bool) (agent.PatrolLedger, error) {
			if journal.Degraded() {
				return agent.PatrolLedger{}, errJournalIncomplete
			}
			rows, err := s.store.LoadConversationJournal(ctx, convID, span.Since)
			if err != nil {
				return agent.PatrolLedger{}, err
			}
			rows = withHistoryCalls(rows, span.History)
			// Everyone's cards: the record replaces every participant's calls,
			// and the replay it stands in for showed the assistant all of them
			// (redactHistoryForSender).
			settled, err := s.store.ListConversationResolvedApprovals(ctx, convID)
			if err != nil {
				return agent.PatrolLedger{}, err
			}
			pending, err := s.store.ListPendingApprovals(ctx, "", convID)
			if err != nil {
				return agent.PatrolLedger{}, err
			}
			return agent.PatrolLedger{
				Actions:   journalActionLines(rows, isCritical),
				Decisions: settledApprovalLines(settled),
				Pending:   waitingApprovalLines(waitingDecisionCards(pending, time.Now()), user),
			}, nil
		},
	}
}

// nextPatrolWake is when the first active schedule fires. ok is false when
// none will, or when that one is sent the full history anyway.
func nextPatrolWake(list []store.ChatSchedule) (time.Time, bool) {
	var next *store.ChatSchedule
	for i, sc := range list {
		if sc.Status == store.ChatScheduleStatusActive && sc.NextRunAt > 0 && (next == nil || sc.NextRunAt < next.NextRunAt) {
			next = &list[i]
		}
	}
	if next == nil || next.FullHistory {
		return time.Time{}, false
	}
	return time.Unix(next.NextRunAt, 0), true
}

// withHistoryCalls adds the calls of history that the journal no longer holds:
// a turn's journal is purged after FLEET_TURN_EVENT_RETENTION_DAYS, and a
// branched chat never had one, while the stored history keeps every call. The
// journal wins where it has the call, since it knows when the call was made.
func withHistoryCalls(journal []store.TurnJournalRow, history []agent.HistoryEntry) []store.TurnJournalRow {
	journalled := map[string]bool{}
	for _, r := range journal {
		if r.Kind == store.TurnJournalIntent {
			journalled[r.CallID] = true
		}
	}
	var rows []store.TurnJournalRow
	answered := map[string]bool{}
	for _, e := range history {
		switch e.Type {
		case "tool_call":
			var c agent.ToolCallContent
			if json.Unmarshal(e.Content, &c) == nil && !journalled[c.ID] {
				rows = append(rows, store.TurnJournalRow{Kind: store.TurnJournalIntent, CallID: c.ID, ToolName: c.Name, Content: c.Input, CreatedAt: e.CreatedAt})
			}
		case "tool_result":
			// The first answer is the one the turn got. A later one settles an
			// approval card, which the approval lists report.
			var c agent.ToolResultContent
			if json.Unmarshal(e.Content, &c) == nil && !journalled[c.ID] && !answered[c.ID] {
				answered[c.ID] = true
				rows = append(rows, store.TurnJournalRow{Kind: store.TurnJournalResult, CallID: c.ID, ToolName: c.Name, Content: c.Text, IsErr: c.IsErr, CreatedAt: e.CreatedAt})
			}
		}
	}
	rows = append(rows, journal...)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].CreatedAt < rows[j].CreatedAt })
	return rows
}

// journalActionLines lists the acting calls (its critical tools and
// fleet's own) one per line with their call ids and outcomes, and counts
// its other calls by tool. A call staged for approval is left to the approval
// lists, which know what became of it.
func journalActionLines(rows []store.TurnJournalRow, isCritical func(string) bool) []string {
	// Some providers number a turn's calls from the start again, so a call id
	// names a call only within its turn.
	type callKey struct{ turnID, callID string }
	results := map[callKey]store.TurnJournalRow{}
	for _, r := range rows {
		if r.Kind == store.TurnJournalResult {
			results[callKey{r.TurnID, r.CallID}] = r
		}
	}
	var lines []string
	other, failed := map[string]int{}, map[string]int{}
	var ended int64
	for _, r := range rows {
		ended = max(ended, r.CreatedAt)
		if r.Kind != store.TurnJournalIntent {
			continue
		}
		res, answered := results[callKey{r.TurnID, r.CallID}]
		if answered && strings.HasPrefix(res.Content, "APPROVAL_REQUIRED") {
			continue
		}
		tool := agentcore.BridgedToolName(r.ToolName, r.Content)
		name := dashboardText(tool, maxWaitingApprovalToolRunes)
		if !isCritical(tool) && !ledgerNativeActions[tool] {
			other[name]++
			if answered && res.IsErr {
				failed[name]++
			}
			continue
		}
		outcome := "outcome unknown: it was started and no result was recorded"
		if answered {
			outcome = "succeeded"
			switch refused := emailSendRefused(tool, res.Content); {
			case refused && !res.IsErr && emailRefusalOpen(tool, res.Content):
				outcome = "outcome unknown"
			case res.IsErr || refused:
				outcome = "failed"
			}
			if excerpt := ledgerExcerpt(res.Content); excerpt != "" {
				outcome += fmt.Sprintf("; result %q", excerpt)
			}
		}
		line := fmt.Sprintf("%s: %s", waitingApprovalTime(r.CreatedAt), name)
		if args := ledgerExcerpt(r.Content); args != "" {
			line += fmt.Sprintf(" with %q", args)
		}
		lines = append(lines, fmt.Sprintf("%s (call_id %s): %s", line, dashboardText(r.CallID, maxDashboardCardIDLen), outcome))
	}
	if len(other) > 0 {
		lines = append(lines, fmt.Sprintf("%s: other tool calls up to then: %s", waitingApprovalTime(ended), toolCounts(other, failed)))
	}
	return lines
}

// toolCounts is "a ×3, b ×1 (1 failed)", most calls first, then by name.
func toolCounts(calls, failed map[string]int) string {
	names := make([]string, 0, len(calls))
	for name := range calls {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if calls[names[i]] != calls[names[j]] {
			return calls[names[i]] > calls[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, maxLedgerOtherTools+1)
	for i, name := range names {
		if i == maxLedgerOtherTools {
			parts = append(parts, fmt.Sprintf("%d more tools", len(names)-i))
			break
		}
		part := fmt.Sprintf("%s ×%d", name, calls[name])
		if failed[name] > 0 {
			part += fmt.Sprintf(" (%d failed)", failed[name])
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

// settledApprovalLines lists the newest settled cards, oldest first: what was
// decided, and what the action then did.
func settledApprovalLines(settled []store.Approval) []string {
	cards := make([]store.Approval, 0, len(settled))
	for _, a := range settled {
		if a.ToolName == previewEmailToolName || a.ToolName == tools.SuggestAdvancedModelToolName {
			continue // neither is an action
		}
		cards = append(cards, a)
	}
	cards = cards[max(0, len(cards)-maxLedgerDecisions):]
	lines := make([]string, 0, len(cards))
	for _, a := range cards {
		line := dashboardText(a.ToolName, maxWaitingApprovalToolRunes)
		if summary := waitingApprovalSummary(ledgerApproval(a)); summary != "" {
			line += fmt.Sprintf(": %q", summary)
		}
		if a.EmailEditJSON != "" {
			line += " as the person edited it before approving"
		}
		lines = append(lines, fmt.Sprintf("%s (approval_id %s; %s)", line, dashboardText(a.ID, maxDashboardCardIDLen), settledApprovalOutcome(a)))
	}
	return lines
}

// settledApprovalOutcome keeps the decision and the action's result apart: a
// card can be approved and its action still fail, or still be running.
func settledApprovalOutcome(a store.Approval) string {
	when := ""
	if a.ResolvedAt > 0 {
		when = " " + waitingApprovalTime(a.ResolvedAt)
	}
	if a.Status != "approved" {
		return dashboardText(a.Status, maxWaitingApprovalToolRunes) + when + ", not run"
	}
	switch {
	case a.ResultText == approvalExecutingSentinel:
		return "approved" + when + ", still running when this was written"
	case !a.IsErr.Valid:
		result := ledgerResult(a.ResultText)
		if !strings.HasPrefix(a.ResultText, store.ApprovalOutcomeUnknownPrefix) {
			return "approved" + when + ", outcome not recorded" + result
		}
		if result == "" {
			// Withheld for what the call said: the request to check first is
			// fleet's own and stays.
			result = ledgerResult(store.ApprovalOutcomeUnknownPrefix)
		}
		return "approved" + when + ", outcome unknown" + result
	case oldOpenEmailAnswer(&a):
		return "approved" + when + ", outcome unknown" + ledgerResult(personResultText(&a))
	case approvedActionFailed(&a):
		return "approved" + when + ", failed" + ledgerResult(a.ResultText)
	}
	return "approved" + when + ", ran" + ledgerResult(a.ResultText)
}

func ledgerResult(text string) string {
	if excerpt := ledgerExcerpt(text); excerpt != "" {
		return fmt.Sprintf("; result %q", excerpt)
	}
	return ""
}

// ledgerExcerpt is the start of a call's arguments or result as one safe line,
// "" when the secret redaction would alter it.
func ledgerExcerpt(text string) string {
	if strings.TrimSpace(text) == "" || tools.RedactionWouldAlter([]byte(text)) {
		return ""
	}
	return dashboardText(text, maxLedgerResultRunes)
}
