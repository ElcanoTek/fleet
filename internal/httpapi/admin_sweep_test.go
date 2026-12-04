package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

func TestHandleAdminSweepAndPause(t *testing.T) {
	_, st, _, h := adminChatsFixture(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, "owner@x", "Test Patrol Chat", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	sched, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: conv.ID,
		UserEmail:      "owner@x",
		Title:          "ELC00064 [SIMULATION]",
		Prompt:         "Run in simulation mode",
		CronExpr:       "0 9 * * 1-5",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Non-admin member is forbidden.
	if rec := adminDo(t, h, "member@x", http.MethodGet, "/admin/sweep", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("member GET /admin/sweep status = %d, want 403", rec.Code)
	}

	// Admin GET /admin/sweep?include_healthy=1 returns the active patrol.
	rec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/sweep?days=14&include_healthy=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/sweep status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var rep store.SweepReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode sweep report: %v", err)
	}
	if rep.TotalActivePatrols != 1 || len(rep.Candidates) != 1 || rep.Candidates[0].ID != sched.ID {
		t.Fatalf("unexpected report: %+v", rep)
	}

	// Bad kind returns 400.
	if badRec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/sweep?kind=bogus", ""); badRec.Code != http.StatusBadRequest {
		t.Fatalf("bad kind status = %d, want 400", badRec.Code)
	}

	// POST /admin/sweep/pause pauses the patrol and pins the note.
	payload, _ := json.Marshal(map[string]any{
		"items":    []map[string]string{{"kind": "patrol", "id": sched.ID}},
		"reason":   "Unused simulation patrol",
		"pin_note": true,
	})
	pRec := adminDo(t, h, "admin@x", http.MethodPost, "/admin/sweep/pause", string(payload))
	if pRec.Code != http.StatusOK {
		t.Fatalf("POST /admin/sweep/pause status = %d, body = %s", pRec.Code, pRec.Body.String())
	}
	var pRes store.AdminSweepPauseResult
	if err := json.Unmarshal(pRec.Body.Bytes(), &pRes); err != nil {
		t.Fatalf("decode pause result: %v", err)
	}
	if pRes.PausedCount != 1 || pRes.FailedCount != 0 || !pRes.Results[0].NotePinned {
		t.Fatalf("unexpected pause result: %+v", pRes)
	}
}
