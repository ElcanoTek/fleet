package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// TestPatrolDraft_ReturnsDraft drives the Launchpad's "Draft it with AI"
// endpoint: the wizard's answers reach the synthesizer as given, and the
// draft comes back as JSON for the review step. Nothing is persisted.
func TestPatrolDraft_ReturnsDraft(t *testing.T) {
	t.Parallel()

	fake := &fakeTurnEngine{patrolDraft: &agent.PatrolDraft{
		Title:   "Morning deal sweep",
		Prompt:  "**Mission** …",
		Summary: "Every weekday morning I check your deals.",
	}}
	s := &Server{agent: fake}
	body := `{"goals":["Flag misconfigured deals","  ","Scan my inbox"],"notes":"focus on CTV",
		"connectors":[{"name":"gmail","description":"Read mail"}],"memories":["Never email clients"],
		"cadence":"Weekdays at 08:00","mode":"act","persona":"analyst"}`
	rec := httptest.NewRecorder()
	s.handlePatrolDraft(rec, httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct{ Title, Prompt, Summary string }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Title != "Morning deal sweep" || got.Prompt == "" || got.Summary == "" {
		t.Errorf("draft = %+v", got)
	}
	in := fake.patrolInput
	if len(in.Goals) != 2 || in.Goals[1] != "Scan my inbox" {
		t.Errorf("blank goals should be dropped, got %q", in.Goals)
	}
	if len(in.Connectors) != 1 || in.Connectors[0].Name != "gmail" || in.Connectors[0].Description != "Read mail" {
		t.Errorf("connectors = %+v", in.Connectors)
	}
	if in.Mode != "act" || in.Cadence != "Weekdays at 08:00" || in.Persona != "analyst" || in.Notes != "focus on CTV" {
		t.Errorf("input = %+v", in)
	}
	if len(in.Memories) != 1 {
		t.Errorf("memories = %q", in.Memories)
	}
}

// memoriesStore serves a fixed memory list to the drafter.
// nextYear is a time a year from now, and its date as an annotation shows it:
// an expired memory would not reach the drafter.
func nextYear() (int64, string) {
	at := time.Now().AddDate(1, 0, 0)
	return at.Unix(), at.UTC().Format("2006-01-02")
}

type memoriesStore struct {
	chatStore
	memories []store.Memory
	err      error
}

func (m *memoriesStore) ListMemories(context.Context, string) ([]store.Memory, error) {
	return m.memories, m.err
}

// TestPatrolDraft_UsesTheTurnsMemories pins that the drafter sees memories
// exactly as a patrol turn does (memoryContents): annotated with kind and
// validity window, without retired or proposed rows — not the raw text the
// wizard sent.
func TestPatrolDraft_UsesTheTurnsMemories(t *testing.T) {
	t.Parallel()

	until, untilDay := nextYear()
	fake := &fakeTurnEngine{patrolDraft: &agent.PatrolDraft{Title: "t", Prompt: "p", Summary: "s"}}
	s := &Server{agent: fake, store: &memoriesStore{memories: []store.Memory{
		{ID: "a", Content: "Q4 budget is $40k", Kind: "fact", ValidTo: &until},
		{ID: "b", Content: "Never email clients", Kind: "constraint", Pinned: true},
		{ID: "c", Content: "unaccepted", Source: "proposed"},
	}}}
	body := `{"goals":["Watch spend"],"memories":["Q4 budget is $40k"]}`
	rec := httptest.NewRecorder()
	s.handlePatrolDraft(rec, httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := strings.Join(fake.patrolInput.Memories, "|")
	want := "Never email clients (constraint)|Q4 budget is $40k (until " + untilDay + ")"
	if got != want {
		t.Errorf("memories = %q, want %q", got, want)
	}
}

// TestPatrolDraft_LongMemoryKeepsItsAnnotation pins that a long memory is
// shortened before its kind/validity annotation is added, so the annotation
// always reaches the drafter.
func TestPatrolDraft_LongMemoryKeepsItsAnnotation(t *testing.T) {
	t.Parallel()

	until, untilDay := nextYear()
	fake := &fakeTurnEngine{patrolDraft: &agent.PatrolDraft{Title: "t", Prompt: "p", Summary: "s"}}
	long := strings.Repeat("é", 3000)
	s := &Server{agent: fake, store: &memoriesStore{memories: []store.Memory{
		{ID: "a", Content: long, Kind: "fact", ValidTo: &until},
	}}}
	rec := httptest.NewRecorder()
	s.handlePatrolDraft(rec, httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(`{"goals":["Watch spend"]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := fake.patrolInput.Memories
	if len(got) != 1 || !strings.HasSuffix(got[0], "… (until "+untilDay+")") || len([]rune(got[0])) > patrolDraftMemoryRunes+40 {
		t.Errorf("memory = %q… (%d runes)", string([]rune(got[0])[:20]), len([]rune(got[0])))
	}
}

// TestPatrolDraft_UnreadableMemoriesRefuse pins that no draft is written when
// the memories cannot be read: a draft without them could contradict what
// every patrol turn is told.
func TestPatrolDraft_UnreadableMemoriesRefuse(t *testing.T) {
	t.Parallel()

	fake := &fakeTurnEngine{patrolDraft: &agent.PatrolDraft{Title: "t", Prompt: "p", Summary: "s"}}
	s := &Server{agent: fake, store: &memoriesStore{err: errors.New("db down")}}
	rec := httptest.NewRecorder()
	s.handlePatrolDraft(rec, httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(`{"goals":["Watch spend"],"memories":["raw"]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if fake.patrolInput.Goals != nil {
		t.Error("the drafter ran without the memories")
	}
}

// TestPatrolDraft_Rejections pins the refusals: nothing to watch is a 400
// before any model call, a failed synthesis is a 502 the wizard reports, and
// the endpoint is POST-only.
func TestPatrolDraft_Rejections(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		method string
		body   string
		fake   *fakeTurnEngine
		want   int
	}{
		{"nothing to watch", http.MethodPost, `{"goals":["  "],"notes":""}`, &fakeTurnEngine{}, http.StatusBadRequest},
		{"bad json", http.MethodPost, `{"goals":`, &fakeTurnEngine{}, http.StatusBadRequest},
		{"synthesis failed", http.MethodPost, `{"goals":["Scan my inbox"]}`, &fakeTurnEngine{patrolDraftErr: errors.New("boom")}, http.StatusBadGateway},
		{"no draft", http.MethodPost, `{"notes":"watch spend"}`, &fakeTurnEngine{}, http.StatusBadGateway},
		{"GET", http.MethodGet, ``, &fakeTurnEngine{}, http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{agent: tc.fake}
			rec := httptest.NewRecorder()
			s.handlePatrolDraft(rec, httptest.NewRequest(tc.method, "/patrol-draft", strings.NewReader(tc.body)))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	// A refused request never reached the model.
	fake := &fakeTurnEngine{}
	s := &Server{agent: fake}
	s.handlePatrolDraft(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(`{}`)))
	if fake.patrolInput.Goals != nil || fake.patrolInput.Notes != "" {
		t.Error("an empty request should not reach the synthesizer")
	}
}

// TestPatrolDraft_BodyCap refuses an oversized request rather than reading it.
func TestPatrolDraft_BodyCap(t *testing.T) {
	t.Parallel()

	s := &Server{agent: &fakeTurnEngine{patrolDraft: &agent.PatrolDraft{Title: "t", Prompt: "p"}}}
	big := `{"goals":["` + strings.Repeat("x", patrolDraftMaxBody) + `"]}`
	rec := httptest.NewRecorder()
	s.handlePatrolDraft(rec, httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(big)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// TestPatrols_ListsTheCallersPatrols backs the Patrols hub in the rail: the
// caller's live patrols, each with its chat's title, and nobody else's.
func TestPatrols_ListsTheCallersPatrols(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "hub@x.com", "someone@x.com", "teammate@x.com")
	ctx := context.Background()
	const me = "hub@x.com"
	conv := seedConv(t, s, me)
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: conv.ID, UserEmail: me, Title: "Deal sweep", Prompt: "check", CronExpr: "0 8 * * 1-5", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}
	theirs := seedConv(t, s, "someone@x.com")
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: theirs.ID, UserEmail: "someone@x.com", Title: "Not mine", Prompt: "check", CronExpr: "0 8 * * *", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/patrols", nil)
	req = req.WithContext(asUser(req.Context(), me))
	rec := httptest.NewRecorder()
	s.handlePatrols(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Patrols []struct {
			ConversationID    string `json:"conversation_id"`
			Title             string `json:"title"`
			ConversationTitle string `json:"conversation_title"`
			Status            string `json:"status"`
		} `json:"patrols"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Patrols) != 1 || body.Patrols[0].Title != "Deal sweep" || body.Patrols[0].ConversationID != conv.ID ||
		body.Patrols[0].ConversationTitle != conv.Title || body.Patrols[0].Status != "active" {
		t.Fatalf("patrols = %+v", body.Patrols)
	}

	// Patrols the caller made in teammates' chats: listed while the caller can
	// still open that chat (multiplayer participant), dropped once they cannot.
	seedUser(t, s.concreteStore(t), me)
	shared := seedConv(t, s, "teammate@x.com")
	if _, err := s.store.SetConversationMultiplayer(ctx, "teammate@x.com", shared.ID, true, []string{me}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: shared.ID, UserEmail: me, Title: "Shared sweep", Prompt: "check", CronExpr: "0 9 * * *", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule (shared): %v", err)
	}
	// Made while multiplayer, then the owner turned multiplayer off.
	private := seedConv(t, s, "teammate@x.com")
	if _, err := s.store.SetConversationMultiplayer(ctx, "teammate@x.com", private.ID, true, []string{me}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: private.ID, UserEmail: me, Title: "No longer mine to see", Prompt: "check", CronExpr: "0 9 * * *", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule (private): %v", err)
	}
	if _, err := s.store.SetConversationMultiplayer(ctx, "teammate@x.com", private.ID, false, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer off: %v", err)
	}
	rec = httptest.NewRecorder()
	s.handlePatrols(rec, req)
	body.Patrols = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	titles := map[string]bool{}
	for _, p := range body.Patrols {
		titles[p.Title] = true
	}
	if !titles["Deal sweep"] || !titles["Shared sweep"] || titles["No longer mine to see"] || len(body.Patrols) != 2 {
		t.Fatalf("patrols = %+v, want Deal sweep + Shared sweep only", body.Patrols)
	}
	if strings.Contains(rec.Body.String(), `"prompt"`) {
		t.Error("the index must not carry patrol prompts")
	}

	post := httptest.NewRecorder()
	s.handlePatrols(post, httptest.NewRequest(http.MethodPost, "/patrols", nil))
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", post.Code)
	}
}

// TestPatrolDraft_OneAtATime refuses a second draft while the caller's first
// is still being written: each is a model call of up to 45 seconds.
func TestPatrolDraft_OneAtATime(t *testing.T) {
	t.Parallel()

	const user = "busy@x.com"
	fake := &fakeTurnEngine{patrolDraft: &agent.PatrolDraft{Title: "t", Prompt: "p"}}
	s := &Server{agent: fake}
	s.patrolDraftInFlight.Store(user, struct{}{})
	req := httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(`{"goals":["Scan my inbox"]}`))
	req = req.WithContext(asUser(req.Context(), user))
	rec := httptest.NewRecorder()
	s.handlePatrolDraft(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if fake.patrolInput.Goals != nil {
		t.Error("a refused draft must not reach the model")
	}
	// Once the first finishes, the next is accepted.
	s.patrolDraftInFlight.Delete(user)
	rec = httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/patrol-draft", strings.NewReader(`{"goals":["Scan my inbox"]}`))
	s.handlePatrolDraft(rec, req2.WithContext(asUser(req2.Context(), user)))
	if rec.Code != http.StatusOK {
		t.Fatalf("after the first finished, status = %d, want 200", rec.Code)
	}
	if _, still := s.patrolDraftInFlight.Load(user); still {
		t.Error("the in-flight mark must be released when the draft returns")
	}
}

// TestPatrols_RevokedRowsDoNotCrowdOut: patrols in chats the caller can no
// longer open are dropped after the query, so the index must page past them —
// a full page of revoked rows sorted first must not hide a patrol the caller
// can still open (or make the rail think there are none and open the wizard).
func TestPatrols_RevokedRowsDoNotCrowdOut(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "owner@x.com")
	ctx := context.Background()
	const me, owner = "crowd@x.com", "owner@x.com"
	seedUser(t, s.concreteStore(t), me)
	for i := 0; i < patrolsIndexMax; i++ {
		c := seedConv(t, s, owner)
		if _, err := s.store.SetConversationMultiplayer(ctx, owner, c.ID, true, []string{me}, nil); err != nil {
			t.Fatalf("SetConversationMultiplayer: %v", err)
		}
		// Hourly: sorts ahead of the weekly patrol below.
		if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
			ConversationID: c.ID, UserEmail: me, Title: "revoked", Prompt: "check", CronExpr: "0 * * * *", Timezone: "UTC",
		}); err != nil {
			t.Fatalf("CreateChatSchedule: %v", err)
		}
		if _, err := s.store.SetConversationMultiplayer(ctx, owner, c.ID, false, nil, nil); err != nil {
			t.Fatalf("SetConversationMultiplayer off: %v", err)
		}
	}
	mine := seedConv(t, s, me)
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: mine.ID, UserEmail: me, Title: "Still mine", Prompt: "check", CronExpr: "0 9 * * 1", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/patrols", nil)
	req = req.WithContext(asUser(req.Context(), me))
	rec := httptest.NewRecorder()
	s.handlePatrols(rec, req)
	var body struct {
		Patrols []struct {
			Title string `json:"title"`
		} `json:"patrols"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if len(body.Patrols) != 1 || body.Patrols[0].Title != "Still mine" {
		t.Fatalf("patrols = %+v, want only Still mine", body.Patrols)
	}
}

// failingMultiplayerStore makes the per-chat access check error out, to show
// an error is not mistaken for "access revoked".
type failingMultiplayerStore struct{ chatStore }

func (failingMultiplayerStore) GetMultiplayerConversation(context.Context, string, string) (*store.Conversation, error) {
	return nil, errors.New("db down")
}

// TestPatrols_AccessCheckErrorIs5xx: if re-checking access to a teammate's
// chat fails, the index answers 5xx (the rail shows its load-failure state)
// rather than a successful list that silently drops patrols — or a false
// empty one that opens the first-time wizard.
func TestPatrols_AccessCheckErrorIs5xx(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "errowner@x.com")
	ctx := context.Background()
	const me, owner = "err@x.com", "errowner@x.com"
	seedUser(t, s.concreteStore(t), me)
	c := seedConv(t, s, owner)
	if _, err := s.store.SetConversationMultiplayer(ctx, owner, c.ID, true, []string{me}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: c.ID, UserEmail: me, Title: "Shared", Prompt: "check", CronExpr: "0 9 * * *", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}
	s.store = failingMultiplayerStore{s.store}
	req := httptest.NewRequest(http.MethodGet, "/patrols", nil)
	req = req.WithContext(asUser(req.Context(), me))
	rec := httptest.NewRecorder()
	s.handlePatrols(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", rec.Code, rec.Body.String())
	}
}

// countingMultiplayerStore counts multiplayer access checks.
type countingMultiplayerStore struct {
	chatStore
	calls *int
}

func (c countingMultiplayerStore) GetMultiplayerConversation(ctx context.Context, user, convID string) (*store.Conversation, error) {
	*c.calls++
	return c.chatStore.GetMultiplayerConversation(ctx, user, convID)
}

// TestPatrols_AccessChecksOncePerTeammateChat pins the index's cost: patrols
// in the caller's own chats need no access check, and patrols sharing a
// teammate's chat share one.
func TestPatrols_AccessChecksOncePerTeammateChat(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "costowner@x.com")
	ctx := context.Background()
	const me, owner = "cost@x.com", "costowner@x.com"
	seedUser(t, s.concreteStore(t), me)
	mine := seedConv(t, s, me)
	shared := seedConv(t, s, owner)
	if _, err := s.store.SetConversationMultiplayer(ctx, owner, shared.ID, true, []string{me}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	for i, convID := range []string{mine.ID, mine.ID, shared.ID, shared.ID, shared.ID} {
		if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
			ConversationID: convID, UserEmail: me, Title: fmt.Sprintf("P%d", i), Prompt: "check", CronExpr: "0 9 * * *", Timezone: "UTC",
			AllowMultiple: true,
		}); err != nil {
			t.Fatalf("CreateChatSchedule: %v", err)
		}
	}
	calls := 0
	s.store = countingMultiplayerStore{chatStore: s.store, calls: &calls}
	req := httptest.NewRequest(http.MethodGet, "/patrols", nil)
	req = req.WithContext(asUser(req.Context(), me))
	rec := httptest.NewRecorder()
	s.handlePatrols(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Patrols []struct{} `json:"patrols"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Patrols) != 5 {
		t.Errorf("patrols = %d, want 5", len(body.Patrols))
	}
	if calls != 1 {
		t.Errorf("multiplayer access checks = %d, want 1 (one teammate chat; own chats need none)", calls)
	}
}

// TestPatrols_ListsPatrolsSharedWithTheCaller is the Patrols page's second
// half (docs/SIDEBAR.md): a teammate's patrol in a chat the caller can open is
// listed, marked as not the caller's and naming whose it is, after the
// caller's own — and a patrol in a chat the caller cannot open is not.
func TestPatrols_ListsPatrolsSharedWithTheCaller(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "mate@x.com")
	ctx := context.Background()
	const me, mate = "viewer@x.com", "mate@x.com"
	seedUser(t, s.concreteStore(t), me)
	own := seedConv(t, s, me)
	if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: own.ID, UserEmail: me, Title: "My sweep", Prompt: "check", CronExpr: "0 8 * * 1-5", Timezone: "UTC",
	}); err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}
	room := seedConv(t, s, mate)
	if _, err := s.store.SetConversationMultiplayer(ctx, mate, room.ID, true, []string{me}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	theirs, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: room.ID, UserEmail: mate, Title: "Their watch", Prompt: "their instructions", CronExpr: "0 */4 * * *", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule (theirs): %v", err)
	}
	closed := seedConv(t, s, mate)
	hidden, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: closed.ID, UserEmail: mate, Title: "Not shared", Prompt: "private", CronExpr: "0 9 * * *", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule (hidden): %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/patrols", nil)
	req = req.WithContext(asUser(req.Context(), me))
	rec := httptest.NewRecorder()
	s.handlePatrols(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Patrols []struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			Mine       bool   `json:"mine"`
			OwnerEmail string `json:"owner_email"`
			RunCount   *int   `json:"run_count"`
			Mode       string `json:"approval_mode"`
		} `json:"patrols"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Patrols) != 2 {
		t.Fatalf("patrols = %+v, want mine then the shared one", body.Patrols)
	}
	if p := body.Patrols[0]; p.Title != "My sweep" || !p.Mine || p.OwnerEmail != "" || p.RunCount == nil || p.Mode != "manual" {
		t.Errorf("first row = %+v, want my own patrol with its run count and mode", p)
	}
	if p := body.Patrols[1]; p.ID != theirs.ID || p.Mine || p.OwnerEmail != mate {
		t.Errorf("second row = %+v, want the teammate's patrol, named as theirs", p)
	}
	if strings.Contains(rec.Body.String(), `"prompt"`) {
		t.Error("the index must not carry patrol prompts")
	}

	// One patrol: mine comes with its prompt; a teammate's does not; one in a
	// chat the caller cannot open is the 404 an unknown ID gets.
	detail := func(id, user string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/patrols/"+id, nil)
		r = r.WithContext(asUser(r.Context(), user))
		w := httptest.NewRecorder()
		s.handlePatrolByID(w, r)
		return w
	}
	var one struct {
		Patrol struct {
			ID     string `json:"id"`
			Mine   bool   `json:"mine"`
			Prompt string `json:"prompt"`
		} `json:"patrol"`
		Runs []json.RawMessage `json:"runs"`
	}
	rec = detail(body.Patrols[0].ID, me)
	if rec.Code != http.StatusOK {
		t.Fatalf("my patrol: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !one.Patrol.Mine || one.Patrol.Prompt != "check" || one.Runs == nil {
		t.Errorf("my patrol = %+v (runs %v), want mine, with its prompt and a runs list", one.Patrol, one.Runs)
	}
	rec = detail(theirs.ID, me)
	if rec.Code != http.StatusOK {
		t.Fatalf("shared patrol: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "their instructions") || strings.Contains(rec.Body.String(), `"prompt"`) {
		t.Errorf("a teammate's patrol must come without its prompt: %s", rec.Body.String())
	}
	for name, id := range map[string]string{"not shared": hidden.ID, "unknown": "nope", "nested": theirs.ID + "/runs"} {
		if rec := detail(id, me); rec.Code != http.StatusNotFound {
			t.Errorf("%s patrol: status = %d, want 404", name, rec.Code)
		}
	}
	// The teammate reads their own with its prompt.
	if rec := detail(theirs.ID, mate); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "their instructions") {
		t.Errorf("the owner's read: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	post := httptest.NewRecorder()
	s.handlePatrolByID(post, httptest.NewRequest(http.MethodPost, "/patrols/"+theirs.ID, nil))
	if post.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", post.Code)
	}
}

// TestPatrols_OneSharedPatrolOpensPastTheListingCap: opening a teammate's
// patrol checks its one chat, not the capped index, so a patrol that sorts
// after the first patrolsIndexMax shared ones still opens; and the one-chat
// check agrees with the shared list for every chat.
func TestPatrols_OneSharedPatrolOpensPastTheListingCap(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "busy-mate@x.com")
	ctx := context.Background()
	const me, mate = "reader@x.com", "busy-mate@x.com"
	seedUser(t, s.concreteStore(t), me)
	share := func() *store.Conversation {
		t.Helper()
		c := seedConv(t, s, mate)
		if _, err := s.store.SetConversationMultiplayer(ctx, mate, c.ID, true, []string{me}, nil); err != nil {
			t.Fatalf("SetConversationMultiplayer: %v", err)
		}
		return c
	}
	for i := 0; i < patrolsIndexMax; i++ {
		// Hourly: every one of these sorts ahead of the weekly patrol below.
		if _, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
			ConversationID: share().ID, UserEmail: mate, Title: "hourly", Prompt: "check", CronExpr: "0 * * * *", Timezone: "UTC",
		}); err != nil {
			t.Fatalf("CreateChatSchedule: %v", err)
		}
	}
	last, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: share().ID, UserEmail: mate, Title: "Weekly", Prompt: "check", CronExpr: "0 9 * * 1", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule (weekly): %v", err)
	}
	listed, err := s.store.ListSharedPatrols(ctx, me, patrolsIndexMax)
	if err != nil {
		t.Fatalf("ListSharedPatrols: %v", err)
	}
	for _, p := range listed {
		if p.ID == last.ID {
			t.Fatal("fixture: the weekly patrol must sort past the listing's cap")
		}
	}

	r := httptest.NewRequest(http.MethodGet, "/patrols/"+last.ID, nil)
	r = r.WithContext(asUser(r.Context(), me))
	w := httptest.NewRecorder()
	s.handlePatrolByID(w, r)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"prompt"`) {
		t.Fatalf("patrol past the cap: status = %d, body = %s; want 200 without its prompt", w.Code, w.Body.String())
	}

	// The one-chat check is the list's own rule.
	shared, err := s.store.ListSharedAndMultiplayerConversations(ctx, me)
	if err != nil {
		t.Fatalf("ListSharedAndMultiplayerConversations: %v", err)
	}
	inList := map[string]bool{}
	for _, c := range shared {
		inList[c.ID] = true
	}
	private := seedConv(t, s, mate)
	for _, id := range []string{last.ConversationID, private.ID, "nope", ""} {
		got, err := s.store.SharedOrMultiplayerConversation(ctx, me, id)
		if err != nil {
			t.Fatalf("SharedOrMultiplayerConversation(%q): %v", id, err)
		}
		if (got != nil) != inList[id] {
			t.Errorf("SharedOrMultiplayerConversation(%q) = %v, the list says %v", id, got != nil, inList[id])
		}
	}
	// Taking the caller out of the chat closes the patrol to them.
	if _, err := s.store.SetConversationMultiplayer(ctx, mate, last.ConversationID, false, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer off: %v", err)
	}
	w = httptest.NewRecorder()
	s.handlePatrolByID(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("after unsharing: status = %d, want 404", w.Code)
	}
}

// TestPatrols_SharedPatrolLinksTheWayTheCallerCanOpenIt: a teammate's chat
// that is shared with the team and in Multiplayer, with the caller excluded
// from Multiplayer, is one the caller reads as a team chat. Its patrol must
// say so (multiplayer false), in the index and in the one-patrol read, so
// Open chat goes to the team view instead of a chat link that refuses them.
func TestPatrols_SharedPatrolLinksTheWayTheCallerCanOpenIt(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	st := s.concreteStore(t)
	ctx := context.Background()
	const owner, reader = "owner@x.com", "excluded@x.com"
	for _, email := range []string{owner, reader} {
		if _, err := st.CreateUser(ctx, email, "pw-123456"); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		team := "quant"
		if _, err := st.SetUserRoleTeam(ctx, email, nil, &team); err != nil {
			t.Fatalf("SetUserRoleTeam: %v", err)
		}
	}
	c := seedConv(t, s, owner)
	// A chat is shared with the team from inside a project shared with it.
	proj, err := st.CreateProject(ctx, &store.Project{OwnerEmail: owner, Name: "Quant", TeamID: "quant"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if err := st.SetConversationProject(ctx, owner, c.ID, proj.ID); err != nil {
		t.Fatalf("SetConversationProject: %v", err)
	}
	if stored, err := st.SetConversationTeamVisible(ctx, owner, c.ID, true); err != nil || !stored {
		t.Fatalf("SetConversationTeamVisible = (%v, %v)", stored, err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, owner, c.ID, true, nil, []string{reader}); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	sched, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID: c.ID, UserEmail: owner, Title: "Team watch", Prompt: "check", CronExpr: "0 9 * * 1", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}

	type row struct {
		ID          string `json:"id"`
		Multiplayer bool   `json:"multiplayer"`
		TeamVisible bool   `json:"team_visible"`
	}
	req := httptest.NewRequest(http.MethodGet, "/patrols", nil)
	req = req.WithContext(asUser(req.Context(), reader))
	rec := httptest.NewRecorder()
	s.handlePatrols(rec, req)
	var index struct {
		Patrols []row `json:"patrols"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &index); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if len(index.Patrols) != 1 || index.Patrols[0].ID != sched.ID || index.Patrols[0].Multiplayer || !index.Patrols[0].TeamVisible {
		t.Fatalf("index = %+v, want the patrol with multiplayer false and team_visible true", index.Patrols)
	}

	req = httptest.NewRequest(http.MethodGet, "/patrols/"+sched.ID, nil)
	req = req.WithContext(asUser(req.Context(), reader))
	rec = httptest.NewRecorder()
	s.handlePatrolByID(rec, req)
	var one struct {
		Patrol row `json:"patrol"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("one patrol: status %d, err %v, body %s", rec.Code, err, rec.Body.String())
	}
	if one.Patrol.Multiplayer || !one.Patrol.TeamVisible {
		t.Fatalf("one patrol = %+v, want multiplayer false and team_visible true", one.Patrol)
	}
}
