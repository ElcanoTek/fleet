package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

func adminChatsFixture(t *testing.T) (*Server, *store.Store, *patrolRecordingEngine, http.Handler) {
	t.Helper()
	return adminChatsFixtureOn(t, fleetdb.New(t))
}

// adminChatsFixtureOn is adminChatsFixture on a database the test holds, for
// a test that also writes to it directly (rawChatDB) to stand in for time
// passing.
func adminChatsFixtureOn(t *testing.T, db fleetdb.DB) (*Server, *store.Store, *patrolRecordingEngine, http.Handler) {
	t.Helper()
	srv := serverFixtureOn(t, db)
	eng := &patrolRecordingEngine{}
	srv.agent = eng
	srv.isMember = nil
	st := srv.concreteStore(t)
	for _, u := range []string{"admin@x", "owner@x", "member@x"} {
		seedUser(t, st, u)
	}
	setRole(t, srv, "admin@x", store.RoleAdmin, "")
	return srv, st, eng, srv.Routes()
}

func adminDo(t *testing.T, h http.Handler, user, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req = req.WithContext(asUser(req.Context(), user))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A message `fleet chats send` recorded on the host becomes, on the server's
// next scheduler pass, a turn that runs as the chat's owner and records the
// administrator as the sender.
func TestAdminRequest_MessageRunsAsOwnerFromAdmin(t *testing.T) {
	srv, st, eng, _ := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	req, err := st.CreateAdminRequest(ctx, store.AdminRequestInput{
		Actor: store.AdminActor{Email: "robbie@ops", Via: store.AdminViaCLI}, Kind: store.AdminRequestMessage,
		ConversationID: conv.ID, Payload: "Publish the team log now.", Reason: "seed the shared log",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.KickQueuedChatScheduleTurns(ctx) // the scheduler pass
	srv.DrainTurns(ctx)

	eng.mu.Lock()
	kind, msg, user, sender, admin := eng.lastInputKind, eng.lastUserMessage, eng.lastUserEmail, eng.lastSenderEmail, eng.lastAdminEmail
	eng.mu.Unlock()
	// The turn is the owner's (no participant sender, so the owner sees its
	// work); the administrator is recorded separately.
	if kind != agent.InputKindAdminMessage || user != "owner@x" || sender != "" || admin != "robbie@ops" {
		t.Fatalf("turn kind=%q user=%q sender=%q admin=%q; want admin_message as owner@x, admin robbie@ops", kind, user, sender, admin)
	}
	if !strings.Contains(msg, "[Message from an administrator: robbie@ops]") || !strings.Contains(msg, "Publish the team log now.") {
		t.Fatalf("turn message = %q", msg)
	}
	got, err := st.GetAdminRequest(ctx, req.ID)
	if err != nil || got.State != store.AdminRequestDone || got.InputState != store.InputStateCompleted {
		t.Fatalf("request = %+v, %v", got, err)
	}
	// A second pass finds nothing to do.
	srv.KickQueuedChatScheduleTurns(ctx)
	srv.DrainTurns(ctx)
	eng.mu.Lock()
	turns := eng.turns
	eng.mu.Unlock()
	if turns != 1 {
		t.Fatalf("turns = %d, want 1", turns)
	}
}

// Two administrators' messages to one chat, recorded in the same second, run
// one after the other. Each request's turn id names the history its own turn
// wrote, which is how `fleet chats send --wait` prints that message's reply
// and not the other's.
func TestAdminRequest_TurnIDNamesItsOwnHistory(t *testing.T) {
	srv, st, _, _ := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	payloads := map[string]string{"robbie@ops": "Publish the team log now.", "dana@ops": "Delete the draft."}
	reqs := make([]store.AdminRequest, 0, len(payloads))
	for _, admin := range []string{"robbie@ops", "dana@ops"} {
		r, err := st.CreateAdminRequest(ctx, store.AdminRequestInput{
			Actor: store.AdminActor{Email: admin, Via: store.AdminViaCLI}, Kind: store.AdminRequestMessage,
			ConversationID: conv.ID, Payload: payloads[admin], Reason: "r",
		})
		if err != nil {
			t.Fatal(err)
		}
		reqs = append(reqs, r)
	}
	for range reqs {
		srv.KickQueuedChatScheduleTurns(ctx)
		srv.DrainTurns(ctx)
	}

	turns := map[string]bool{}
	for _, r := range reqs {
		got, err := st.GetAdminRequest(ctx, r.ID)
		if err != nil || got.InputState != store.InputStateCompleted || got.TurnID == "" {
			t.Fatalf("request = %+v, %v", got, err)
		}
		turns[got.TurnID] = true
		entries, err := st.AdminChatTranscript(ctx, conv.ID, store.AdminTranscriptOptions{TurnID: got.TurnID})
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 || entries[0].Role != "user" || !strings.Contains(entries[0].Text, payloads[got.Actor]) ||
			entries[1].Role != "assistant" || entries[1].Text != "fake reply" {
			t.Fatalf("%s's turn %s history = %+v", got.Actor, got.TurnID, entries)
		}
	}
	if len(turns) != 2 {
		t.Fatalf("the two messages share a turn: %v", turns)
	}
}

func TestAdminChatRoutes(t *testing.T) {
	srv, st, _, h := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: "owner@x", Title: "Sweep", Prompt: "Offer a memory card.", CronExpr: "30 6 * * 1-5"})
	if err != nil {
		t.Fatal(err)
	}

	// Members are refused every admin chat route.
	for _, path := range []string{"/admin/chats", "/admin/chats/" + conv.ID, "/admin/patrols/" + sc.ID, "/admin/chat-actions"} {
		if rec := adminDo(t, h, "member@x", http.MethodGet, path, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("member GET %s = %d", path, rec.Code)
		}
	}

	rec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/chats?owner=owner@x", "")
	var list struct {
		Chats []store.AdminChat `json:"chats"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Chats) != 1 || list.Chats[0].ActivePatrols != 1 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	rec = adminDo(t, h, "admin@x", http.MethodGet, "/admin/chats/"+conv.ID[:8], "")
	var detail struct {
		Chat    store.AdminChat           `json:"chat"`
		Patrols []store.AdminChatSchedule `json:"patrols"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &detail) != nil || detail.Chat.ID != conv.ID || len(detail.Patrols) != 1 {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	}

	// Settings: a reason is required; Autonomous is refused.
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"title":"X"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("patch without reason = %d", rec.Code)
	}
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"approval_mode":"auto","reason":"r"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("autonomous = %d", rec.Code)
	}
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"title":"Workbench (team)","reason":"tidy"}`); rec.Code != http.StatusOK {
		t.Fatalf("rename = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(t, h, "admin@x", http.MethodPost, "/admin/chats/"+conv.ID+"/notice", `{"text":"Heads up."}`); rec.Code != http.StatusNoContent {
		t.Fatalf("notice = %d %s", rec.Code, rec.Body.String())
	}

	// A stop request is carried out at once.
	rec = adminDo(t, h, "admin@x", http.MethodPost, "/admin/chats/"+conv.ID+"/requests", `{"kind":"stop","reason":"runaway"}`)
	var reqResp struct {
		Request store.AdminRequest `json:"request"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &reqResp) != nil || reqResp.Request.State != store.AdminRequestDone {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/chat-requests/"+reqResp.Request.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("request status = %d", rec.Code)
	}
	if rec := adminDo(t, h, "admin@x", http.MethodPost, "/admin/chats/"+conv.ID+"/requests", `{"kind":"explode","reason":"r"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown kind = %d", rec.Code)
	}
	// The store's own validation refusals answer 400 with their text; only
	// a store failure is an internal error.
	for _, tc := range []struct{ method, path, body, want string }{
		{http.MethodPatch, "/admin/chats/" + conv.ID, `{"title":"  ","reason":"r"}`, "title cannot be empty"},
		{http.MethodPatch, "/admin/chats/" + conv.ID, `{"model":"not a slug","reason":"r"}`, `"not a slug" is not a model slug`},
		{http.MethodPost, "/admin/chats/" + conv.ID + "/requests", `{"kind":"message","reason":"r"}`, "the message is empty"},
		{http.MethodPost, "/admin/chats/" + conv.ID + "/requests", `{"kind":"transfer","reason":"r"}`, "the new owner's email is required"},
	} {
		rec := adminDo(t, h, "admin@x", tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != tc.want {
			t.Errorf("%s %s %s = %d %q, want 400 %q", tc.method, tc.path, tc.body, rec.Code, rec.Body.String(), tc.want)
		}
	}

	rec = adminDo(t, h, "admin@x", http.MethodGet, "/admin/chat-actions", "")
	var acts struct {
		Actions []store.AdminAction `json:"actions"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &acts) != nil {
		t.Fatalf("actions = %d %s", rec.Code, rec.Body.String())
	}
	seen := map[string]bool{}
	for _, a := range acts.Actions {
		if a.Actor != "admin@x" || a.Via != store.AdminViaWeb {
			t.Fatalf("action recorded as %s/%s", a.Actor, a.Via)
		}
		seen[a.Action] = true
	}
	for _, want := range []string{"update", "notice", "request_stop"} {
		if !seen[want] {
			t.Fatalf("actions %v missing %q", seen, want)
		}
	}

	rec = adminDo(t, h, "admin@x", http.MethodGet, "/admin/chats/"+conv.ID+"/history?tail=10", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Heads up.") {
		t.Fatalf("history = %d %s", rec.Code, rec.Body.String())
	}
	_ = srv
}

func TestAdminPatrolRoutes(t *testing.T) {
	_, st, _, h := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: "owner@x", Title: "Sweep", Prompt: "Offer a memory card.", CronExpr: "30 6 * * 1-5"})
	if err != nil {
		t.Fatal(err)
	}
	var rec *httptest.ResponseRecorder
	if rec = adminDo(t, h, "member@x", http.MethodPatch, "/admin/patrols/"+sc.ID, `{"status":"paused","reason":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member patch = %d", rec.Code)
	}
	// Patrol prompt: compare-and-swap on the sha; status pause.
	rec = adminDo(t, h, "admin@x", http.MethodPatch, "/admin/patrols/"+sc.ID, `{"prompt":"Append to the team log.","expect_sha256":"`+store.PromptSHA256("other")+`","reason":"log moved"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale prompt edit = %d %s", rec.Code, rec.Body.String())
	}
	rec = adminDo(t, h, "admin@x", http.MethodPatch, "/admin/patrols/"+sc.ID, `{"prompt":"Append to the team log.","expect_sha256":"`+store.PromptSHA256(sc.Prompt)+`","reason":"log moved"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Append to the team log.") {
		t.Fatalf("prompt edit = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/patrols/"+sc.ID, `{"status":"paused","reason":"holiday"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"paused"`) {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body.String())
	}

	actions, err := st.ListAdminActions(ctx, conv.ID, 10)
	if err != nil || len(actions) != 2 || actions[0].Action != "patrol_pause" || actions[1].Action != "patrol_prompt" || actions[1].Actor != "admin@x" {
		t.Fatalf("actions = %+v, %v", actions, err)
	}
}

// An administrator changes a patrol's schedule: a dry run previews the next
// runs and changes nothing; the change is compare-and-swap on def_version,
// takes a reason, is recorded and noted; members are refused.
func TestAdminPatrolScheduleRoute(t *testing.T) {
	_, st, _, h := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: "owner@x", Title: "Sweep", Prompt: "Scan.", CronExpr: "30 6 * * 1-5", Timezone: "America/New_York"})
	if err != nil {
		t.Fatal(err)
	}
	cur, err := st.AdminGetChatSchedule(ctx, sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := "/admin/patrols/" + sc.ID
	v := strconv.FormatInt(cur.DefVersion, 10)
	everyDay := `{"cron":"30 6 * * *","expect_def_version":` + v + `,"reason":"weekends too"}`

	if rec := adminDo(t, h, "member@x", http.MethodPatch, path, everyDay); rec.Code != http.StatusForbidden {
		t.Fatalf("member schedule edit = %d", rec.Code)
	}
	for _, c := range []struct {
		name, body string
		code       int
	}{
		{"stale def_version", `{"cron":"30 6 * * *","expect_def_version":` + strconv.FormatInt(cur.DefVersion+1, 10) + `,"reason":"r"}`, http.StatusConflict},
		{"no def_version", `{"cron":"30 6 * * *","reason":"r"}`, http.StatusBadRequest},
		{"no reason", `{"cron":"30 6 * * *","expect_def_version":` + v + `}`, http.StatusBadRequest},
		{"invalid cron", `{"cron":"30 6 * *","expect_def_version":` + v + `,"reason":"r"}`, http.StatusBadRequest},
		{"invalid timezone", `{"timezone":"Nowhere/Land","expect_def_version":` + v + `,"reason":"r"}`, http.StatusBadRequest},
		{"too frequent", `{"cron":"* * * * *","expect_def_version":` + v + `,"reason":"r"}`, http.StatusBadRequest},
		{"schedule and prompt at once", `{"cron":"30 6 * * *","prompt":"x","expect_sha256":"` + cur.PromptSHA256 + `","expect_def_version":` + v + `,"reason":"r"}`, http.StatusBadRequest},
		{"schedule and status at once", `{"cron":"30 6 * * *","status":"paused","expect_def_version":` + v + `,"reason":"r"}`, http.StatusBadRequest},
		{"dry run without a schedule", `{"status":"paused","dry_run":true,"reason":"r"}`, http.StatusBadRequest},
	} {
		if rec := adminDo(t, h, "admin@x", http.MethodPatch, path, c.body); rec.Code != c.code {
			t.Fatalf("%s = %d %s, want %d", c.name, rec.Code, rec.Body.String(), c.code)
		}
	}

	// A dry run: no reason needed, the next runs in the patrol's zone, nothing changed.
	rec := adminDo(t, h, "admin@x", http.MethodPatch, path, `{"cron":"30 6 * * *","expect_def_version":`+v+`,"dry_run":true}`)
	var dry struct {
		Patrol   store.AdminChatSchedule `json:"patrol"`
		Preview  store.AdminChatSchedule `json:"preview"`
		Changed  bool                    `json:"changed"`
		NextRuns []int64                 `json:"next_runs"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &dry) != nil || !dry.Changed || dry.Patrol.CronExpr != "30 6 * * 1-5" ||
		dry.Preview.CronExpr != "30 6 * * *" || len(dry.NextRuns) != store.AdminCronPreviewRuns {
		t.Fatalf("dry run = %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := st.AdminGetChatSchedule(ctx, sc.ID); got.CronExpr != sc.CronExpr || got.DefVersion != cur.DefVersion {
		t.Fatalf("a dry run changed the patrol: %+v", got)
	}

	rec = adminDo(t, h, "admin@x", http.MethodPatch, path, everyDay)
	var done struct {
		Patrol   store.AdminChatSchedule `json:"patrol"`
		NextRuns []int64                 `json:"next_runs"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &done) != nil || done.Patrol.CronExpr != "30 6 * * *" ||
		done.Patrol.DefVersion != cur.DefVersion+1 || done.Patrol.Prompt != sc.Prompt || done.Patrol.Status != store.ChatScheduleStatusActive ||
		len(done.NextRuns) == 0 || done.NextRuns[0] != done.Patrol.NextRunAt {
		t.Fatalf("schedule edit = %d %s", rec.Code, rec.Body.String())
	}
	// Sent again, the old def_version is stale.
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, path, everyDay); rec.Code != http.StatusConflict {
		t.Fatalf("replayed schedule edit = %d %s", rec.Code, rec.Body.String())
	}
	actions, err := st.ListAdminActions(ctx, conv.ID, 10)
	if err != nil || len(actions) != 1 || actions[0].Action != "patrol_schedule" || actions[0].Actor != "admin@x" || actions[0].Via != store.AdminViaWeb || actions[0].Reason != "weekends too" {
		t.Fatalf("actions = %+v, %v", actions, err)
	}
}

// Archiving from the admin page goes through the owner's archive path as a
// claimed request, and is recorded and noted.
func TestAdminChatArchive(t *testing.T) {
	_, st, _, h := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Old work", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"archived":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("archive without reason = %d", rec.Code)
	}
	rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"archived":true,"title":"Old work (done)","reason":"client finished"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"archived":true`) || !strings.Contains(rec.Body.String(), "Old work (done)") {
		t.Fatalf("archive = %d %s", rec.Code, rec.Body.String())
	}
	acts, _ := st.ListAdminActions(ctx, conv.ID, 10)
	kinds := map[string]bool{}
	for _, a := range acts {
		kinds[a.Action] = true
	}
	if !kinds["update"] || !kinds["request_archive"] {
		t.Fatalf("actions = %+v", acts)
	}
}

// An archive from the admin page that has to wait behind an earlier request
// for the chat (here a stop `fleet chats stop` recorded) is not reported as
// done: the answer carries the waiting request to follow, and the next
// scheduler pass carries out both, in the order they were made.
func TestAdminChatArchive_WaitsBehindAnEarlierRequest(t *testing.T) {
	srv, st, _, h := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Old work", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := st.CreateAdminRequest(ctx, store.AdminRequestInput{
		Actor: store.AdminActor{Email: "robbie@ops", Via: store.AdminViaCLI}, Kind: store.AdminRequestStop,
		ConversationID: conv.ID, Reason: "runaway turn",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"archived":true,"reason":"client finished"}`)
	var body struct {
		Chat    store.AdminChat    `json:"chat"`
		Request store.AdminRequest `json:"request"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("archive = %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	if rec.Code != http.StatusAccepted || body.Chat.Archived || body.Request.Kind != store.AdminRequestArchive || body.Request.State != store.AdminRequestPending {
		t.Fatalf("archive behind a pending stop = %d %s; want 202 with the archive request still pending", rec.Code, rec.Body.String())
	}

	srv.KickQueuedChatScheduleTurns(ctx) // the scheduler pass
	for _, id := range []string{stop.ID, body.Request.ID} {
		if r, err := st.GetAdminRequest(ctx, id); err != nil || r.State != store.AdminRequestDone {
			t.Fatalf("request %s after the pass = %+v, %v", id, r, err)
		}
	}
	if chat, err := st.AdminGetChat(ctx, conv.ID); err != nil || !chat.Archived {
		t.Fatalf("chat after the pass = %+v, %v; want it archived", chat, err)
	}
}

// A chat whose requests wait behind one still running (here a claim another
// server process holds) does not hold up another chat's request: the same
// scheduler pass carries that one out.
func TestExecuteAdminRequests_OneChatsBacklogDoesNotHoldUpAnother(t *testing.T) {
	srv, st, _, _ := adminChatsFixture(t)
	ctx := context.Background()
	busy, err := st.CreateConversation(ctx, "owner@x", "Busy", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := st.CreateConversation(ctx, "owner@x", "Quiet", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	stop := func(conv string) store.AdminRequest {
		t.Helper()
		r, err := st.CreateAdminRequest(ctx, store.AdminRequestInput{
			Actor: store.AdminActor{Email: "robbie@ops", Via: store.AdminViaCLI}, Kind: store.AdminRequestStop,
			ConversationID: conv, Reason: "runaway turn",
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	held := stop(busy.ID)
	if ok, err := st.ClaimAdminRequest(ctx, held.ID); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	for range adminRequestBatch + 5 {
		stop(busy.ID)
	}
	ready := stop(quiet.ID)

	srv.KickQueuedChatScheduleTurns(ctx) // the scheduler pass
	if r, err := st.GetAdminRequest(ctx, ready.ID); err != nil || r.State != store.AdminRequestDone {
		t.Fatalf("the quiet chat's request after the pass = %+v, %v; want it done", r, err)
	}
}

// rawChatDB is a plain handle on the test's chat database, for writes no
// store method makes (ageing a row the way time passing would).
func rawChatDB(t *testing.T, db fleetdb.DB) *sql.DB {
	t.Helper()
	raw, err := sql.Open("pgx", db.ChatDSN())
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return raw
}

// slowBinStore holds an administrator's delete in its move to the recycle
// bin until the test lets it go: a request the server is still carrying out,
// however long that takes (a transfer moving attachments across volumes, in
// life).
type slowBinStore struct {
	*store.Store
	entered chan struct{}
	release chan struct{}
}

func (s *slowBinStore) AdminMoveChatToBin(ctx context.Context, convID, notice string) (int, error) {
	close(s.entered)
	<-s.release
	return s.Store.AdminMoveChatToBin(ctx, convID, notice)
}

// adminRequestFor records a request `fleet chats` would write for the chat.
func adminRequestFor(t *testing.T, st *store.Store, convID, kind string) store.AdminRequest {
	t.Helper()
	r, err := st.CreateAdminRequest(context.Background(), store.AdminRequestInput{
		Actor: store.AdminActor{Email: "robbie@ops", Via: store.AdminViaCLI}, Kind: kind,
		ConversationID: convID, Reason: "client asked",
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A request the server is still carrying out keeps its lease however long it
// runs: it renews the lease while it works, so no sweep settles it as
// interrupted, neither another server's nor its own next pass; the chat's
// next request waits behind it, and it is settled as done when it finishes.
// Judged by age alone, a pass an hour in settled it as failed while it still
// ran, and started the chat's next request alongside it.
func TestExecuteAdminRequests_LongRunningRequestKeepsItsLease(t *testing.T) {
	db := fleetdb.New(t)
	srv, st, _, _ := adminChatsFixtureOn(t, db)
	raw := rawChatDB(t, db)
	prev := adminRequestLeaseRenew
	adminRequestLeaseRenew = 10 * time.Millisecond
	t.Cleanup(func() { adminRequestLeaseRenew = prev })
	ctx := context.Background()
	b := startBlockedDelete(t, srv, st)

	// Two hours pass by the clock while the server carries the delete out,
	// renewing its lease as it goes.
	if _, err := raw.ExecContext(ctx, `UPDATE chat.admin_requests SET updated_at = updated_at - 7200, created_at = created_at - 7200 WHERE id = $1`, b.del.ID); err != nil {
		t.Fatal(err)
	}
	aged := time.Now().Add(-time.Hour).Unix()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		r, err := st.GetAdminRequest(ctx, b.del.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.UpdatedAt > aged {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server carrying the delete out never renewed its lease: %+v", r)
		}
	}

	// Another server's sweep (one that took the database over) holds nothing.
	if n, err := st.FailStaleAdminRequests(ctx, time.Now(), adminRequestLeaseTTL, nil); err != nil || n != 0 {
		t.Fatalf("another server's sweep while the delete still runs = %d, %v; want nothing settled", n, err)
	}
	srv.ExecuteAdminRequests(ctx) // the server's own next scheduler pass
	if r, err := st.GetAdminRequest(ctx, b.del.ID); err != nil || r.State != store.AdminRequestRunning {
		t.Fatalf("the delete the server is still carrying out after a later pass = %+v, %v; want it still running", r, err)
	}
	if r, err := st.GetAdminRequest(ctx, b.next.ID); err != nil || r.State != store.AdminRequestPending {
		t.Fatalf("the chat's next request while the delete still runs = %+v, %v; want it waiting", r, err)
	}

	b.finish()
	if r, err := st.GetAdminRequest(ctx, b.del.ID); err != nil || r.State != store.AdminRequestDone || !strings.Contains(r.Result, "recycle bin") {
		t.Fatalf("the delete once finished = %+v, %v; want it done", r, err)
	}
	// The pass that carried the delete out goes on to the chat's next request.
	if r, err := st.GetAdminRequest(ctx, b.next.ID); err != nil || r.State != store.AdminRequestDone {
		t.Fatalf("the chat's next request after the delete = %+v, %v; want it done", r, err)
	}
	if held := srv.adminRequestsHeld.list(); len(held) != 0 {
		t.Fatalf("requests still held once the pass ended: %v", held)
	}
}

// blockedDelete is a scheduler pass held part-way through an
// administrator's delete (slowBinStore), with a stop for the same chat
// recorded behind it.
type blockedDelete struct {
	del, next store.AdminRequest
	// finish lets the delete go and waits for the pass to end.
	finish func()
}

func startBlockedDelete(t *testing.T, srv *Server, st *store.Store) blockedDelete {
	t.Helper()
	slow := &slowBinStore{Store: st, entered: make(chan struct{}), release: make(chan struct{})}
	srv.store = slow
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Old work", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	b := blockedDelete{
		del:  adminRequestFor(t, st, conv.ID, store.AdminRequestDelete),
		next: adminRequestFor(t, st, conv.ID, store.AdminRequestStop),
	}
	passDone := make(chan struct{})
	release := sync.OnceFunc(func() { close(slow.release) })
	t.Cleanup(func() { release(); <-passDone })
	go func() { defer close(passDone); srv.ExecuteAdminRequests(ctx) }()
	select {
	case <-slow.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never started carrying out the delete")
	}
	b.finish = func() {
		t.Helper()
		release()
		select {
		case <-passDone:
		case <-time.After(10 * time.Second):
			t.Fatal("the pass never finished the delete")
		}
	}
	return b
}

// The server never settles a request it is carrying out itself, whatever its
// lease says: here its renewals stopped for two hours (a database outage that
// outlasted the lease, or the wall clock jumping forward, would do the same),
// and its own next pass still leaves the delete running and the chat's next
// request waiting.
func TestExecuteAdminRequests_OwnPassNeverSettlesARequestItIsCarryingOut(t *testing.T) {
	db := fleetdb.New(t)
	srv, st, _, _ := adminChatsFixtureOn(t, db)
	raw := rawChatDB(t, db)
	prev := adminRequestLeaseRenew
	adminRequestLeaseRenew = time.Hour // no renewal lands during the test
	t.Cleanup(func() { adminRequestLeaseRenew = prev })
	ctx := context.Background()
	b := startBlockedDelete(t, srv, st)
	if _, err := raw.ExecContext(ctx, `UPDATE chat.admin_requests SET updated_at = updated_at - 7200 WHERE id = $1`, b.del.ID); err != nil {
		t.Fatal(err)
	}

	srv.ExecuteAdminRequests(ctx) // the server's own next pass
	if r, err := st.GetAdminRequest(ctx, b.del.ID); err != nil || r.State != store.AdminRequestRunning {
		t.Fatalf("the delete this server is carrying out, after its own pass = %+v, %v; want it still running", r, err)
	}
	if r, err := st.GetAdminRequest(ctx, b.next.ID); err != nil || r.State != store.AdminRequestPending {
		t.Fatalf("the chat's next request while the delete still runs = %+v, %v; want it waiting", r, err)
	}
	b.finish()
	if r, err := st.GetAdminRequest(ctx, b.del.ID); err != nil || r.State != store.AdminRequestDone {
		t.Fatalf("the delete once finished = %+v, %v; want it done", r, err)
	}
}

// Holds are counted: when the browser path and the scheduler pass both try to
// claim one request, the one that loses the claim lets go of its own hold
// only, never the winner's.
func TestHeldAdminRequestsCountsHolds(t *testing.T) {
	var h heldAdminRequests
	h.add("r1") // the claim's winner
	h.add("r1") // the loser
	h.add("r2")
	h.remove("r1") // the loser lets go
	got := h.list()
	slices.Sort(got)
	if !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("held after the loser let go = %v; want r1 still held", got)
	}
	h.remove("r1")
	h.remove("r2")
	if got := h.list(); len(got) != 0 {
		t.Fatalf("held after every hold ended = %v", got)
	}
}

// claimSeesHoldStore records, for each request the server claims, whether the
// server already held it at the moment of the claim.
type claimSeesHoldStore struct {
	*store.Store
	srv         *Server
	heldAtClaim map[string]bool
}

func (c *claimSeesHoldStore) ClaimAdminRequest(ctx context.Context, id string) (bool, error) {
	c.heldAtClaim[id] = slices.Contains(c.srv.adminRequestsHeld.list(), id)
	return c.Store.ClaimAdminRequest(ctx, id)
}

// A request is held before it is claimed, so no sweep of this server's can
// see the claim without the hold; the hold ends with the work.
func TestExecuteAdminRequests_HoldsARequestBeforeClaimingIt(t *testing.T) {
	srv, st, _, _ := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Old work", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	stop := adminRequestFor(t, st, conv.ID, store.AdminRequestStop)
	spy := &claimSeesHoldStore{Store: st, srv: srv, heldAtClaim: map[string]bool{}}
	srv.store = spy

	srv.ExecuteAdminRequests(ctx)
	if held, claimed := spy.heldAtClaim[stop.ID]; !claimed || !held {
		t.Fatalf("held at the claim = %v (claimed %v); want the request held before it was claimed", held, claimed)
	}
	if r, err := st.GetAdminRequest(ctx, stop.ID); err != nil || r.State != store.AdminRequestDone {
		t.Fatalf("the stop = %+v, %v; want it done", r, err)
	}
	if held := srv.adminRequestsHeld.list(); len(held) != 0 {
		t.Fatalf("requests still held once the pass ended: %v", held)
	}
}

// A request whose server stopped part-way (it claimed the request, then
// renewed nothing) is settled as interrupted once its lease lapses, minutes
// later rather than an hour, and the chat's next request then runs.
func TestExecuteAdminRequests_SettlesARequestWhoseServerStopped(t *testing.T) {
	db := fleetdb.New(t)
	srv, st, _, _ := adminChatsFixtureOn(t, db)
	raw := rawChatDB(t, db)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Old work", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	orphan := adminRequestFor(t, st, conv.ID, store.AdminRequestStop)
	next := adminRequestFor(t, st, conv.ID, store.AdminRequestStop)
	if ok, err := st.ClaimAdminRequest(ctx, orphan.ID); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	// Ten minutes later: well past the lease, well short of an hour.
	if _, err := raw.ExecContext(ctx, `UPDATE chat.admin_requests SET updated_at = updated_at - 600 WHERE id = $1`, orphan.ID); err != nil {
		t.Fatal(err)
	}

	srv.ExecuteAdminRequests(ctx) // the scheduler pass
	if r, err := st.GetAdminRequest(ctx, orphan.ID); err != nil || r.State != store.AdminRequestFailed || !strings.Contains(r.Result, "interrupted") {
		t.Fatalf("the request its server left = %+v, %v; want it settled as interrupted", r, err)
	}
	if r, err := st.GetAdminRequest(ctx, next.ID); err != nil || r.State != store.AdminRequestDone {
		t.Fatalf("the chat's next request = %+v, %v; want it carried out once the one before it was settled", r, err)
	}
}

func TestUnattendedTurnKinds(t *testing.T) {
	owner, admin := context.Background(), withAdminSender(context.Background(), "admin@x")
	for _, tc := range []struct {
		ctx                 context.Context
		kind                string
		unattended, byAdmin bool
	}{
		{owner, agent.InputKindChatPatrol, true, false},
		{owner, agent.InputKindAdminMessage, true, true},
		{admin, agent.InputKindAdminMessage, true, true},
		{owner, agent.InputKindApprovalResume, false, false},
		// A resume carrying on an administrator's message is theirs too.
		{admin, agent.InputKindApprovalResume, true, true},
		{owner, "", false, false},
	} {
		byAdmin := tc.ctx != owner
		if got := unattendedTurn(tc.ctx, tc.kind); got != tc.unattended {
			t.Errorf("unattendedTurn(admin=%t, %q) = %t, want %t", byAdmin, tc.kind, got, tc.unattended)
		}
		if got := adminTurn(tc.ctx, tc.kind); got != tc.byAdmin {
			t.Errorf("adminTurn(admin=%t, %q) = %t, want %t", byAdmin, tc.kind, got, tc.byAdmin)
		}
	}
}

// The owner sees everything an administrator's message did in their chat: the
// admin is recorded as admin_email, not as a participant sender, so the
// per-participant filter treats the turn as the owner's.
func TestOwnerSeesAdminMessageTurnWork(t *testing.T) {
	mk := func(role, typ string, c any) agent.HistoryEntry {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return agent.HistoryEntry{Role: role, Type: typ, Content: b}
	}
	hist := []agent.HistoryEntry{
		mk("user", "text", agent.TextContent{Text: "[Message from an administrator: admin@x]\npublish", Kind: agent.InputKindAdminMessage, AdminEmail: "admin@x"}),
		mk("assistant", "tool_call", agent.ToolCallContent{ID: "1", Name: "run_python", Input: "{}"}),
		mk("tool", "tool_result", agent.ToolResultContent{ID: "1", Name: "run_python", Text: "ok"}),
		mk("assistant", "text", agent.TextContent{Text: "Done."}),
		mk("system", agent.EntryTypeNotice, agent.NoticeContent{Kind: store.NoticeAdminUpdated, Text: "An administrator renamed the chat."}),
	}
	got := historyForParticipant(hist, "owner@x", "owner@x")
	if len(got) != len(hist) {
		t.Fatalf("the owner sees %d of %d entries of an admin-message turn", len(got), len(hist))
	}
}

// An administrator's message always runs in Manual approvals, whatever the
// chat's mode, and does not ride the owner's session approvals.
func TestAdminMessageTurnIsManual(t *testing.T) {
	a := &approvalStager{convApprovalMode: store.ConversationApprovalAutonomous, convAutoApprove: true}
	if a.effectiveApprovalMode() != store.ConversationApprovalAutonomous {
		t.Fatal("fixture: an owner turn should be autonomous")
	}
	a.inputKind = agent.InputKindAdminMessage
	if a.effectiveApprovalMode() != store.ConversationApprovalManual || a.isAutoApprove() || a.isAutonomous() {
		t.Fatalf("an admin-message turn ran in %s", a.effectiveApprovalMode())
	}
	a.liveApprovalMode = func(context.Context) string { return store.ConversationApprovalAutonomous }
	if a.effectiveApprovalMode() != store.ConversationApprovalManual {
		t.Fatal("the live approval mode overrode Manual on an admin-message turn")
	}
	// The resume turn that carries the message's work on, after a card it
	// staged is settled, is clamped the same way; the owner's own resume is not.
	a.inputKind = agent.InputKindApprovalResume
	a.ctx = context.Background()
	if a.effectiveApprovalMode() != store.ConversationApprovalAutonomous {
		t.Fatal("fixture: the owner's own resume should be autonomous")
	}
	a.ctx = withAdminSender(context.Background(), "admin@x")
	if a.effectiveApprovalMode() != store.ConversationApprovalManual || a.isAutoApprove() || a.isAutonomous() {
		t.Fatalf("the resume of an admin message ran in %s", a.effectiveApprovalMode())
	}
	// Manual from its first step, so the model is not told the mode dropped
	// during the turn; an owner's turn whose live mode did drop still is.
	for _, kind := range []string{agent.InputKindAdminMessage, agent.InputKindApprovalResume} {
		a.inputKind = kind
		if n := a.LiveApprovalModeNotice(context.Background()); n != "" {
			t.Fatalf("%s turn of an administrator's message reads %q", kind, n)
		}
	}
	a.ctx = context.Background()
	a.liveApprovalMode = func(context.Context) string { return store.ConversationApprovalManual }
	if a.LiveApprovalModeNotice(context.Background()) == "" {
		t.Fatal("fixture: an owner's turn downgraded mid-turn should read the notice")
	}
}

func TestAdminChatDeleteRestorePurge(t *testing.T) {
	_, st, _, h := adminChatsFixture(t)
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "owner@x", "Kartik fork", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) *httptest.ResponseRecorder {
		return adminDo(t, h, "admin@x", http.MethodPost, "/admin/chats/"+conv.ID+"/requests", body)
	}
	if rec := post(`{"kind":"delete","reason":"forked by mistake"}`); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"state":"done"`) {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/chats", ""); strings.Contains(rec.Body.String(), conv.ID) {
		t.Fatal("a deleted chat is still listed")
	}
	if rec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/chats?deleted=1", ""); !strings.Contains(rec.Body.String(), conv.ID) || !strings.Contains(rec.Body.String(), "purges_at") {
		t.Fatalf("recycle bin = %s", rec.Body.String())
	}
	if rec := post(`{"kind":"restore","reason":"wrong chat"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := st.AdminGetChat(ctx, conv.ID); err != nil {
		t.Fatalf("restored chat: %v", err)
	}
	if rec := post(`{"kind":"purge","reason":"disk full"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("purge without confirmation = %d", rec.Code)
	}
	if rec := post(`{"kind":"purge","reason":"disk full","confirm":"wrong title"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("purge with the wrong title = %d", rec.Code)
	}
	if rec := post(`{"kind":"purge","reason":"disk full","confirm":"Kartik fork"}`); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "deleted permanently") {
		t.Fatalf("purge = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(t, h, "admin@x", http.MethodGet, "/admin/chats/"+conv.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("purged chat GET = %d", rec.Code)
	}
	if rec := adminDo(t, h, "member@x", http.MethodPost, "/admin/chats/"+conv.ID+"/requests", `{"kind":"delete","reason":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member delete = %d", rec.Code)
	}
}

// adminOrderStore is the administrator's store surface writing to a
// deleteOrderStore's log: the move to the recycle bin is recorded as "bin"
// and the permanent delete as "purge", in order with the turn's terminal
// history commit.
type adminOrderStore struct {
	*store.Store
	order *deleteOrderStore
}

func (a *adminOrderStore) AdminMoveChatToBin(ctx context.Context, convID, notice string) (int, error) {
	a.order.record("bin")
	return a.Store.AdminMoveChatToBin(ctx, convID, notice)
}

func (a *adminOrderStore) AdminPurgeChat(ctx context.Context, convID string) error {
	a.order.record("purge")
	return a.Store.AdminPurgeChat(ctx, convID)
}

// claimHookStore runs before just ahead of each direct input claim.
type claimHookStore struct {
	chatStore
	before func()
}

func (c *claimHookStore) ClaimDirectInput(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error) {
	c.before()
	return c.chatStore.ClaimDirectInput(ctx, r)
}

// An owner's message that read the chat while it was live, then had its turn
// registered after an administrator moved the chat to the recycle bin or
// deleted it for good, must not start. The administrator's delete did not
// take part in the owner's delete lifecycle (conversation_removal.go), so
// nothing refused the turn: it ran in full, tools and sandbox included, and
// wrote its reply into the deleted chat. With an input_id the delete is
// carried out between the chat's read and the input's claim: the claim then
// comes after the delete's Stop, which cannot see it.
func TestAdminDeleteRefusesATurnPreparedBeforeIt(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	for _, tc := range []struct {
		name        string
		kind        string
		withInputID bool
	}{
		{"delete", store.AdminRequestDelete, false},
		{"delete with input_id", store.AdminRequestDelete, true},
		{"purge", store.AdminRequestPurge, false},
		{"purge with input_id", store.AdminRequestPurge, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			eng := &fakeEngine{}
			srv.agent = eng
			conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			adminDelete := func() {
				once.Do(func() {
					req := adminRequestFor(t, st, conv.ID, tc.kind)
					srv.executeAdminRequest(context.Background(), st, req)
					if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != store.AdminRequestDone {
						t.Errorf("the administrator's %s = %+v, %v; want it done", tc.kind, r, err)
					}
				})
			}
			body := map[string]any{"message": "hello", "conversation_id": conv.ID}
			if tc.withInputID {
				// The message has read the chat and is about to claim its
				// input: the administrator's delete is carried out now.
				body["input_id"] = "in-1"
				srv.store = &claimHookStore{chatStore: srv.store, before: adminDelete}
			} else {
				// The message's turn has been prepared (the chat read, the
				// owner's access checked) and is about to register: the
				// administrator's delete is carried out now.
				srv.beforeTurnRegister = adminDelete
			}
			w := postChatJSON(t, srv, owner, body)
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
				t.Fatalf("message to a chat an administrator deleted while it was being sent: status %d %q, want 404 conversation not found", w.Code, w.Body.String())
			}
			time.Sleep(100 * time.Millisecond)
			eng.mu.Lock()
			turns := eng.turns
			eng.mu.Unlock()
			if turns != 0 {
				t.Fatalf("%d turn(s) ran in the chat the administrator deleted", turns)
			}
			if tc.kind == store.AdminRequestDelete {
				history, err := st.LoadHistory(t.Context(), conv.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range history {
					if e.Role == "user" || e.Role == "assistant" {
						t.Fatalf("the chat in the recycle bin gained a message: %+v", e)
					}
				}
			}
			if tc.kind == store.AdminRequestDelete && tc.withInputID {
				// Nothing was written under the key: once the chat is
				// restored, the client's resend of the same input runs.
				if err := st.AdminRestoreChat(t.Context(), conv.ID); err != nil {
					t.Fatal(err)
				}
				w := postChatJSON(t, srv, owner, body)
				eng.mu.Lock()
				turns := eng.turns
				eng.mu.Unlock()
				if w.Code != http.StatusOK || turns != 1 {
					t.Fatalf("the resend after the restore: status %d %q, %d turn(s); want it to run", w.Code, w.Body.String(), turns)
				}
			}
		})
	}
}

// An administrator's delete stops the chat's running turn and waits for it
// to finish before it reports the delete done. A permanent delete waits
// BEFORE the rows go, so the stopped turn's last writes (its partial
// history, and restoring its workspace) are not left to fail against the
// deleted chat or to race the workspace sweep the purge starts. A move to the
// recycle bin moves the chat first (a failed move leaves the chat exactly as
// it was) and keeps the stopped turn's writes, so a restore gives the chat
// back whole. Before, both cancelled the turn and went on without waiting.
func TestAdminDeleteWaitsForTheStoppedTurn(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	for _, tc := range []struct {
		kind string
		want []string
	}{
		{store.AdminRequestDelete, []string{"bin", "commit"}},
		{store.AdminRequestPurge, []string{"commit", "purge"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
			srv.agent = eng
			// Never leave the turn blocked past the test (the release
			// channel is buffered).
			t.Cleanup(func() { eng.release <- struct{}{} })
			order := &deleteOrderStore{chatStore: srv.store}
			srv.store = order

			go postChatJSON(t, srv, owner, map[string]any{"message": "long task", "conversation_id": conv.ID})
			<-eng.started

			req := adminRequestFor(t, st, conv.ID, tc.kind)
			srv.executeAdminRequest(context.Background(), &adminOrderStore{Store: st, order: order}, req)
			if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Fatalf("the administrator's %s = %+v, %v; want it done", tc.kind, r, err)
			}
			if n := eng.cancelled.Load(); n != 1 {
				t.Fatalf("the delete left the chat's turn running (cancelled %d)", n)
			}
			if got := order.recorded(); !slices.Equal(got, tc.want) {
				t.Fatalf("store calls when the delete was reported done: %v, want %v", got, tc.want)
			}
			if e, ok := srv.getInflight(conv.ID); ok && e.finishedAt.IsZero() {
				t.Fatal("the delete was reported done while the stopped turn had not finished")
			}
			time.Sleep(100 * time.Millisecond)
			if n := eng.turns.Load(); n != 1 {
				t.Fatalf("%d turns ran, want only the stopped one", n)
			}
		})
	}
}

// failingBinStore fails an administrator's move to the recycle bin.
type failingBinStore struct{ *store.Store }

func (failingBinStore) AdminMoveChatToBin(context.Context, string, string) (int, error) {
	return 0, errors.New("database unavailable")
}

// A move to the recycle bin that fails leaves the chat as it was: its running
// turn goes on, and once the delete has ended the chat takes messages again
// (the delete's marks are released however it ends).
func TestAFailedAdminDeleteLeavesTheChatAsItWas(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	srv, st, _, _ := adminChatsFixture(t)
	conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	srv.agent = eng
	t.Cleanup(func() { eng.release <- struct{}{} })
	go postChatJSON(t, srv, owner, map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started

	req := adminRequestFor(t, st, conv.ID, store.AdminRequestDelete)
	srv.executeAdminRequest(context.Background(), failingBinStore{st}, req)
	if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != store.AdminRequestFailed {
		t.Fatalf("the failed delete = %+v, %v; want it failed", r, err)
	}
	if srv.stopSweepPending(conv.ID) || srv.removedForTurn(conv.ID, nil) || srv.removedHere(conv.ID) {
		t.Fatal("the failed delete left the chat held")
	}
	time.Sleep(50 * time.Millisecond)
	if n := eng.cancelled.Load(); n != 0 {
		t.Fatal("the failed delete stopped the chat's turn")
	}
	eng.release <- struct{}{}
	waitFor(t, "the turn to finish", func() bool {
		e, ok := srv.getInflight(conv.ID)
		return ok && !e.finishedAt.IsZero()
	})
	go postChatJSON(t, srv, owner, map[string]any{"message": "again", "conversation_id": conv.ID})
	select {
	case <-eng.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no turn started in the chat after the failed delete")
	}
}

// enqueueHookStore runs before just ahead of each queued input's insert.
type enqueueHookStore struct {
	chatStore
	before func()
}

func (e *enqueueHookStore) EnqueueInput(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error) {
	e.before()
	return e.chatStore.EnqueueInput(ctx, r)
}

// A message the owner sends while a reply is running is queued behind it. If
// an administrator moves the chat to the recycle bin between the message's
// read of the chat and its insert, nothing is queued: it is answered 404, as
// a message to a chat in the bin is. Before, it was queued in the binned chat
// and answered 202: cancelled by the next drain, or run in full if the chat
// was restored first.
func TestAdminDeleteRefusesAMessageQueuedBehindTheRunningReply(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	srv, st, _, _ := adminChatsFixture(t)
	conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
	srv.agent = eng
	t.Cleanup(func() { eng.release <- struct{}{}; eng.release <- struct{}{} })
	go postChatJSON(t, srv, owner, map[string]any{"message": "long task", "conversation_id": conv.ID})
	<-eng.started

	var once sync.Once
	srv.store = &enqueueHookStore{chatStore: srv.store, before: func() {
		once.Do(func() {
			req := adminRequestFor(t, st, conv.ID, store.AdminRequestDelete)
			srv.executeAdminRequest(context.Background(), st, req)
			if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Errorf("the administrator's delete = %+v, %v; want it done", r, err)
			}
		})
	}}
	w := postChatJSON(t, srv, owner, map[string]any{"message": "and then this", "conversation_id": conv.ID, "input_id": "follow-up"})
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
		t.Fatalf("message queued as the chat went to the recycle bin: status %d %q, want 404 conversation not found", w.Code, w.Body.String())
	}
	if err := st.AdminRestoreChat(t.Context(), conv.ID); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListQueuedInputs(t.Context(), owner, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("the restored chat has a queued input the delete answered 404 for: %+v", items)
	}
	srv.maybeDrainQueue(conv.ID)
	time.Sleep(100 * time.Millisecond)
	if n := eng.turns.Load(); n != 1 {
		t.Fatalf("%d turns ran, want only the stopped one", n)
	}
}

// heldBinStore holds an administrator's move to the recycle bin until release
// is closed, signalling entered when it starts, and then fails it unless
// succeed is set.
type heldBinStore struct {
	*store.Store
	entered chan struct{}
	release chan struct{}
	succeed bool
}

func (h *heldBinStore) AdminMoveChatToBin(ctx context.Context, convID, notice string) (int, error) {
	close(h.entered)
	<-h.release
	if h.succeed {
		return h.Store.AdminMoveChatToBin(ctx, convID, notice)
	}
	return 0, errors.New("database unavailable")
}

// A turn that is about to start while an administrator's move to the recycle
// bin is still deciding is held until its outcome. If the move fails, the
// turn starts: a failed delete refuses nothing, neither a message nor a
// queued input (a follow-up, a patrol run, an approval's continue) whose turn
// was being launched. If the move succeeds, the turn is refused as the chat
// being gone. Before, the delete's mark refused it at once, so a failed move
// had already cancelled the queued input or answered the message 404.
//
// A message waits for the outcome in its own request. A queued input does
// not: its drain runs in its caller's goroutine (a scheduler pass, a finished
// turn's tail), which must not stall behind the delete, so the drain puts the
// row back and returns, and the delete's end runs it again. So does a drain
// kicked while the delete decides (a patrol fire delivered then), which holds
// off without claiming the row.
func TestATurnLaunchedDuringAnAdminDeleteWaitsForItsOutcome(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	const (
		message = "message"
		claimed = "queued input claimed before the delete"
		kicked  = "queued input kicked during the delete"
	)
	for _, tc := range []struct {
		launch  string
		succeed bool
	}{
		{message, false},
		{claimed, false},
		{kicked, false},
		{message, true},
		{claimed, true},
		{kicked, true},
	} {
		name := tc.launch + ", the move fails"
		if tc.succeed {
			name = tc.launch + ", the move succeeds"
		}
		queued := tc.launch != message
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			eng := &fakeEngine{}
			srv.agent = eng
			conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			held := &heldBinStore{Store: st, entered: make(chan struct{}), release: make(chan struct{}), succeed: tc.succeed}
			req := adminRequestFor(t, st, conv.ID, store.AdminRequestDelete)
			deleted := make(chan struct{})
			// The delete begins (the chat claimed and marked) and is held in
			// its move to the recycle bin.
			startDelete := sync.OnceFunc(func() {
				go func() {
					defer close(deleted)
					srv.executeAdminRequest(context.Background(), held, req)
				}()
				<-held.entered
			})
			release := sync.OnceFunc(func() { close(held.release) })
			t.Cleanup(func() { release(); startDelete(); <-deleted })

			sent := make(chan *httptest.ResponseRecorder, 1)
			if queued {
				if _, _, err := st.EnqueueInput(t.Context(), store.InputQueueRow{
					ID: "q-1", ConversationID: conv.ID, UserEmail: owner, ClientInputID: "cli-q-1",
					Message: "queued work", Attachments: "[]", Mode: store.InputModeQueued,
				}); err != nil {
					t.Fatal(err)
				}
				if tc.launch == claimed {
					// The drain has claimed the row and prepared its turn:
					// the delete begins as the turn is about to register.
					srv.beforeTurnRegister = startDelete
				} else {
					startDelete()
				}
				drained := make(chan struct{})
				go func() { defer close(drained); srv.maybeDrainQueue(conv.ID) }()
				t.Cleanup(func() { release(); <-drained })
				select {
				case <-drained:
				case <-time.After(5 * time.Second):
					t.Fatal("the queue drain waited for the delete's outcome: a scheduler pass or a finished turn's tail would stall behind it")
				}
				if row, err := st.LookupInput(t.Context(), conv.ID, "cli-q-1"); err != nil || row == nil || row.State != store.InputStateQueued {
					t.Fatalf("the drained row while the delete decides = %+v, %v; want it back in the queue", row, err)
				}
			} else {
				startDelete()
				go func() {
					sent <- postChatJSON(t, srv, owner, map[string]any{"message": "hello", "conversation_id": conv.ID})
				}()
				time.Sleep(150 * time.Millisecond) // the launch reaches its turn's registration
			}
			eng.mu.Lock()
			early := eng.turns
			eng.mu.Unlock()
			if early != 0 {
				t.Fatal("a turn started while the delete was still deciding")
			}

			release()
			<-deleted
			wantState := store.AdminRequestFailed
			if tc.succeed {
				wantState = store.AdminRequestDone
			}
			if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != wantState {
				t.Fatalf("the delete = %+v, %v; want %s", r, err, wantState)
			}
			if !queued {
				w := <-sent
				wantCode := http.StatusOK
				if tc.succeed {
					wantCode = http.StatusNotFound
				}
				if w.Code != wantCode {
					t.Fatalf("the message: status %d %q, want %d", w.Code, w.Body.String(), wantCode)
				}
			}
			wantTurns, wantRow := 1, store.InputStateCompleted
			if tc.succeed {
				wantTurns, wantRow = 0, store.InputStateCancelled
			}
			waitFor(t, "the launch to settle", func() bool {
				eng.mu.Lock()
				turns := eng.turns
				eng.mu.Unlock()
				if turns != wantTurns {
					return false
				}
				if !queued {
					return true
				}
				row, err := st.LookupInput(context.Background(), conv.ID, "cli-q-1")
				return err == nil && row != nil && row.State == wantRow
			})
			time.Sleep(100 * time.Millisecond)
			eng.mu.Lock()
			turns := eng.turns
			eng.mu.Unlock()
			if turns != wantTurns {
				t.Fatalf("%d turn(s) ran, want %d", turns, wantTurns)
			}
		})
	}
}

// A message that waited for a delete's outcome asks again whether the server
// is taking turns before its turn registers: the wait lasts as long as the
// delete, and meanwhile the server may have lost its presence lock (a CLI
// account deletion may hold it) or begun shutting down. Before, the only
// check ran before the wait, so the message of a failed delete started a full
// turn while the presence lock was lost. (A server shutting down was already
// refused after registration, admitActiveTurnOrAbort; that case guards it.)
func TestAMessageThatWaitedOutADeleteStartsNoTurnOnceTheServerStopsTakingThem(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	for _, tc := range []struct {
		name string
		stop func(srv *Server, lost *atomic.Bool)
	}{
		{"the presence lock is lost", func(_ *Server, lost *atomic.Bool) { lost.Store(true) }},
		{"the server is shutting down", func(srv *Server, _ *atomic.Bool) { srv.shuttingDown.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			eng := &fakeEngine{}
			srv.agent = eng
			lost := new(atomic.Bool)
			srv.store = presenceStore{Store: st, lost: lost}
			conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			// The move to the recycle bin is held, and then fails.
			held := &heldBinStore{Store: st, entered: make(chan struct{}), release: make(chan struct{})}
			req := adminRequestFor(t, st, conv.ID, store.AdminRequestDelete)
			deleted := make(chan struct{})
			go func() {
				defer close(deleted)
				srv.executeAdminRequest(context.Background(), held, req)
			}()
			release := sync.OnceFunc(func() { close(held.release) })
			t.Cleanup(func() { release(); <-deleted })
			<-held.entered

			registering := make(chan struct{})
			srv.beforeTurnRegister = sync.OnceFunc(func() { close(registering) })
			sent := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				sent <- postChatJSON(t, srv, owner, map[string]any{"message": "hello", "conversation_id": conv.ID})
			}()
			<-registering // past the first check: the delete refuses it, and it waits
			tc.stop(srv, lost)
			release()
			<-deleted
			if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != store.AdminRequestFailed {
				t.Fatalf("the delete = %+v, %v; want it failed", r, err)
			}
			if w := <-sent; w.Code != http.StatusServiceUnavailable {
				t.Fatalf("the message once the server stopped taking turns: status %d %q, want 503", w.Code, w.Body.String())
			}
			time.Sleep(100 * time.Millisecond)
			eng.mu.Lock()
			turns := eng.turns
			eng.mu.Unlock()
			if turns != 0 {
				t.Fatalf("%d turn(s) started once the server stopped taking turns, want none", turns)
			}
		})
	}
}

// heldPurgeStore holds a permanent delete's store write (after the chat is
// marked and its work stopped) until release is closed, signalling entered,
// then carries it out or fails it.
type heldPurgeStore struct {
	*store.Store
	entered chan struct{}
	release chan struct{}
	succeed bool
}

func (h *heldPurgeStore) AdminPurgeChat(ctx context.Context, convID string) error {
	close(h.entered)
	<-h.release
	if h.succeed {
		return h.Store.AdminPurgeChat(ctx, convID)
	}
	return errors.New("database unavailable")
}

// A queued input a drain had claimed when a delete marked its chat is
// cancelled by the delete's stop, like everything queued in the chat, though
// the delete refuses its turn only after the stop has run and the drain then
// puts the row back. Before, the stop cancelled only rows still queued (and
// claimed auto-submits): the row came back to the queue after it, and when
// the permanent delete then failed, the delete's end ran it in the chat it had
// stopped, which keeps the stop.
func TestADeleteCancelsAQueuedInputItsDrainHadClaimed(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	for _, succeed := range []bool{false, true} {
		name := "the purge fails"
		if succeed {
			name = "the purge succeeds"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			eng := &fakeEngine{}
			srv.agent = eng
			conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.EnqueueInput(t.Context(), store.InputQueueRow{
				ID: "q-1", ConversationID: conv.ID, UserEmail: owner, ClientInputID: "cli-q-1",
				Message: "queued work", Attachments: "[]", Mode: store.InputModeQueued,
			}); err != nil {
				t.Fatal(err)
			}
			held := &heldPurgeStore{Store: st, entered: make(chan struct{}), release: make(chan struct{}), succeed: succeed}
			req := adminRequestFor(t, st, conv.ID, store.AdminRequestPurge)
			deleted := make(chan struct{})
			startPurge := sync.OnceFunc(func() {
				go func() {
					defer close(deleted)
					srv.executeAdminRequest(context.Background(), held, req)
				}()
				<-held.entered // marked, its work stopped; the store write is held
			})
			release := sync.OnceFunc(func() { close(held.release) })
			t.Cleanup(func() { release(); startPurge(); <-deleted })

			// The drain has claimed the row and prepared its turn: the purge
			// marks the chat and stops its work as the turn is about to
			// register.
			srv.beforeTurnRegister = startPurge
			srv.maybeDrainQueue(conv.ID)
			release()
			<-deleted
			wantState := store.AdminRequestFailed
			if succeed {
				wantState = store.AdminRequestDone
			}
			if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != wantState {
				t.Fatalf("the purge = %+v, %v; want %s", r, err, wantState)
			}
			// The delete's end kicks the drain at once; the drain's own retry
			// of a row it put back comes 2s later.
			time.Sleep(2500 * time.Millisecond)
			eng.mu.Lock()
			turns := eng.turns
			eng.mu.Unlock()
			if turns != 0 {
				t.Fatalf("%d turn(s) ran the queued input the delete stopped, want none", turns)
			}
			row, err := st.LookupInput(context.Background(), conv.ID, "cli-q-1")
			if err != nil {
				t.Fatal(err)
			}
			if succeed {
				if row != nil {
					t.Fatalf("the queued input outlived the purge: %+v", row)
				}
				return
			}
			if row == nil || row.State != store.InputStateCancelled {
				t.Fatalf("the queued input after a failed purge = %+v, want it cancelled", row)
			}
		})
	}
}

// finishTurnHoldStore holds a turn's FinishTurn write (the last of its writes,
// after its buffer is sealed) until release is closed, signalling entered,
// and records it in order's log once written.
type finishTurnHoldStore struct {
	chatStore
	order   *deleteOrderStore
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (f *finishTurnHoldStore) FinishTurn(ctx context.Context, turnID string, status store.TurnStatus, finishedAt int64, lossy bool) error {
	f.once.Do(func() { close(f.entered) })
	<-f.release
	err := f.chatStore.FinishTurn(ctx, turnID, status, finishedAt, lossy)
	f.order.record("finish turn")
	return err
}

// A turn whose buffer is sealed is not running, but it has not finished: it
// is still writing its last rows (its journal backfill, its FinishTurn
// update). An administrator's delete waits for those too: a permanent delete
// before the rows go, a move to the recycle bin before it is reported done.
// Before, only a running turn was waited for, so the purge deleted the rows
// under the turn's last writes.
func TestAdminDeleteWaitsForATurnStillWritingItsLastRows(t *testing.T) {
	t.Parallel()

	const owner = "owner@x"
	for _, tc := range []struct {
		kind string
		want []string
	}{
		{store.AdminRequestDelete, []string{"bin", "finish turn"}},
		{store.AdminRequestPurge, []string{"finish turn", "purge"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			srv, st, _, _ := adminChatsFixture(t)
			srv.agent = &fakeEngine{}
			conv, err := st.CreateConversation(t.Context(), owner, "q", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			order := &deleteOrderStore{chatStore: srv.store}
			hold := &finishTurnHoldStore{chatStore: srv.store, order: order, entered: make(chan struct{}), release: make(chan struct{})}
			srv.store = hold
			release := sync.OnceFunc(func() { close(hold.release) })
			t.Cleanup(release)

			go postChatJSON(t, srv, owner, map[string]any{"message": "hello", "conversation_id": conv.ID})
			select {
			case <-hold.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the turn never reached its FinishTurn write")
			}
			if e, ok := srv.getInflight(conv.ID); !ok || e.IsRunning() || !e.finishedAt.IsZero() {
				t.Fatalf("fixture: want a sealed turn that has not finished, got ok=%v running=%v finished=%v", ok, ok && e.IsRunning(), ok && !e.finishedAt.IsZero())
			}
			time.AfterFunc(150*time.Millisecond, release)
			req := adminRequestFor(t, st, conv.ID, tc.kind)
			srv.executeAdminRequest(context.Background(), &adminOrderStore{Store: st, order: order}, req)
			if r, err := st.GetAdminRequest(context.Background(), req.ID); err != nil || r.State != store.AdminRequestDone {
				t.Fatalf("the administrator's %s = %+v, %v; want it done", tc.kind, r, err)
			}
			if got := order.recorded(); !slices.Equal(got, tc.want) {
				t.Fatalf("store calls when the delete was reported done: %v, want %v", got, tc.want)
			}
		})
	}
}
