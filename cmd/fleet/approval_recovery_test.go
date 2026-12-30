package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

func TestBootRecoveryOrdersApprovalOutcomeAfterOriginatingTurn(t *testing.T) {
	t.Parallel()

	dsn := fleetdb.New(t).ChatDSN()
	st, err := store.Open(dsn, store.PoolConfig{MaxOpenConns: 2, MaxIdleConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	const user = "recovery-test@example.com"
	// A chat is an account's: CreateConversation needs one.
	if _, err := st.CreateUser(ctx, user, "seed-password-1"); err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation(ctx, user, "recovery order", "", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	turnID := "recover-" + conv.ID
	if err := st.CreateTurn(ctx, turnID, conv.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitUserMessage(ctx, conv.ID, turnID, agent.HistoryEntry{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"run the action"}`)}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.TurnJournalRow{
		{TurnID: turnID, Seq: 1, Kind: store.TurnJournalIntent, CallID: "call", ToolName: "bash", Content: `{}`},
		{TurnID: turnID, Seq: 2, Kind: store.TurnJournalResult, CallID: "call", ToolName: "bash", Content: "APPROVAL_REQUIRED"},
	} {
		if err := st.InsertTurnJournal(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	a, err := st.CreateApproval(ctx, conv.ID, user, "bash", "call", `{}`, 0, store.ApprovalSeat{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimApproval(ctx, user, a.ID, "approved", store.ApprovalExecutingSentinel); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	recoverStrandedTurns(st, 30)
	history, err := st.LoadHistory(ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	callIndex, pendingIndex, outcomeIndex := -1, -1, -1
	for i, entry := range history {
		if entry.Type == "tool_call" {
			callIndex = i
		}
		if entry.Type != "tool_result" {
			continue
		}
		var result agent.ToolResultContent
		if err := json.Unmarshal(entry.Content, &result); err != nil {
			t.Fatal(err)
		}
		if result.Text == "APPROVAL_REQUIRED" {
			pendingIndex = i
		}
		if strings.Contains(result.Text, "Do not repeat") {
			outcomeIndex = i
		}
	}
	if callIndex < 0 || pendingIndex <= callIndex || outcomeIndex <= pendingIndex {
		t.Fatalf("recovery order: call=%d pending=%d outcome=%d", callIndex, pendingIndex, outcomeIndex)
	}
}

// A patrol run the last process left running does not say so for ever: boot
// closes it as cut off by a restart, which is not a failure
// (docs/PATROL-ALERTS.md).
func TestBootRecoveryClosesRunningPatrolRuns(t *testing.T) {
	t.Parallel()

	db := fleetdb.New(t)
	st := db.Chat(t)
	ctx := context.Background()
	const user = "recovery-test@example.com"
	if _, err := st.CreateUser(ctx, user, "seed-password-1"); err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation(ctx, user, "patrolled", "", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Title: "Morning report", Prompt: "check", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	key := store.ChatScheduleInputKey(models.ChatScheduleFire{ScheduleID: sc.ID, RunNumber: 1, Trigger: models.ChatScheduleTriggerSchedule, FireID: "f"})
	if err := st.StartPatrolRun(ctx, store.PatrolRunRef{InputID: "in", InputKey: key}, "turn", time.Now()); err != nil {
		t.Fatal(err)
	}
	recoverStrandedTurns(st, 30)
	conn, err := sql.Open("pgx", db.SchedDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var result string
	var failed int
	if err := conn.QueryRowContext(ctx, `SELECT r.result, s.failure_streak FROM chat_schedule_run_results r JOIN chat_schedules s ON s.id = r.schedule_id`).Scan(&result, &failed); err != nil || result != "interrupted" || failed != 0 {
		t.Fatalf("after boot: result %q, %d failures, %v", result, failed, err)
	}
}
