package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// FLEET_LOCKDOWN_ONLY makes every chat a Lockdown chat, including one created
// before the operator turned it on, whose own lockdown column is still false.
// Create and POST /chat persist the server-wide switch on new chats, but
// nothing rewrites the rows that already exist, so a chat from before the
// switch must still run sealed, on an allow-listed model only, wherever the
// server decides how its turn runs or which model it may use.

// preSwitchChatID names the fixture chat: created before FLEET_LOCKDOWN_ONLY
// was turned on, so its own lockdown flag is false.
const preSwitchChatID = "conv-1"

// lockdownOnlyChatServer is a FLEET_LOCKDOWN_ONLY server (only c/d and e/f
// allowed) holding one chat from before the switch, on the given model.
func lockdownOnlyChatServer(t *testing.T, engine turnEngine, model string) (*Server, *fakeChatStore) {
	t.Helper()
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, engine, st)
	srv.cfg.SandboxImage = "ghcr.io/x/y:1"
	srv.cfg.LockdownOnly = true
	srv.cfg.LockdownAllowedModels = []string{"c/d", "e/f"}
	st.convs[preSwitchChatID] = &store.Conversation{
		ID: preSwitchChatID, UserEmail: "u@x.com", Title: "t",
		Persona: "generic", Model: model, Lockdown: false,
	}
	return srv, st
}

// preSwitchModel is the fixture chat's stored model.
func (s *fakeChatStore) preSwitchModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.convs[preSwitchChatID].Model
}

func TestLockdownOnly_ChatFromBeforeTheSwitchRunsSealed(t *testing.T) {
	t.Parallel()

	t.Run("its turn runs under Lockdown", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, _ := lockdownOnlyChatServer(t, engine, "c/d")

		w := postChatRequest(t, srv, map[string]any{"conversation_id": preSwitchChatID, "message": "hello"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.turns != 1 || !engine.lastLockdown {
			t.Fatalf("turns = %d, Lockdown = %v; want one turn run under Lockdown (sealed sandbox, no external connectors)", engine.turns, engine.lastLockdown)
		}
	})

	// The fixture's own control: with the switch off, the chat's own flag
	// (false) decides, so the assertion above is about the switch.
	t.Run("without the switch the chat's own flag decides", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, _ := lockdownOnlyChatServer(t, engine, "c/d")
		srv.cfg.LockdownOnly = false

		w := postChatRequest(t, srv, map[string]any{"conversation_id": preSwitchChatID, "message": "hello"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.turns != 1 || engine.lastLockdown {
			t.Fatalf("turns = %d, Lockdown = %v; want one unsealed turn", engine.turns, engine.lastLockdown)
		}
	})

	t.Run("a per-turn model outside the allow-list is refused", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, st := lockdownOnlyChatServer(t, engine, "c/d")

		w := postChatRequest(t, srv, map[string]any{
			"conversation_id": preSwitchChatID, "model": "evil/unvetted", "message": "hello",
		})
		if got := decodeLockdownRefusal(t, w)["model"]; got != "c/d" {
			t.Fatalf("the refusal must name the chat's allowed model c/d, got %v", got)
		}
		if got := st.preSwitchModel(); got != "c/d" {
			t.Fatalf("the refused model was stored: %q", got)
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.turns != 0 {
			t.Fatalf("a refused model must not run a turn: turns = %d", engine.turns)
		}
	})

	// The chat was on a model the allow-list never had (its model from before
	// the switch, or one set later by a path that read only the chat's flag):
	// its next turn moves it to the lockdown default, as for any Lockdown chat.
	t.Run("a stored model outside the allow-list moves to the lockdown default", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv, st := lockdownOnlyChatServer(t, engine, "a/b")

		w := postChatRequest(t, srv, map[string]any{"conversation_id": preSwitchChatID, "message": "hello"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		if got := st.preSwitchModel(); got != "c/d" {
			t.Fatalf("stored model = %q, want the lockdown default c/d", got)
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		if engine.lastModel != "c/d" || !engine.lastLockdown {
			t.Fatalf("turn ran on %q with Lockdown = %v, want c/d under Lockdown", engine.lastModel, engine.lastLockdown)
		}
	})
}

func TestLockdownOnly_ModelPickerRefusesAModelOutsideTheAllowList(t *testing.T) {
	t.Parallel()
	srv, st := lockdownOnlyChatServer(t, &fakeEngine{}, "c/d")
	h := srv.Routes()

	w := do(t, h, http.MethodPost, "/conversations/"+preSwitchChatID+"/model", map[string]string{"model": "evil/unvetted"}, "u@x.com")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not allowed in lockdown") {
		t.Fatalf("disallowed model = %d %q, want 400 not allowed in lockdown", w.Code, w.Body.String())
	}
	if got := st.preSwitchModel(); got != "c/d" {
		t.Fatalf("the refused model was stored: %q", got)
	}

	w = do(t, h, http.MethodPost, "/conversations/"+preSwitchChatID+"/model", map[string]string{"model": "e/f"}, "u@x.com")
	if w.Code != http.StatusNoContent {
		t.Fatalf("allowed model = %d %q, want 204", w.Code, w.Body.String())
	}
	if got := st.preSwitchModel(); got != "e/f" {
		t.Fatalf("stored model = %q, want e/f", got)
	}
}

// summarizeRecordingEngine records the SummarizeInput and fails the summary,
// which ends the request before anything is persisted.
type summarizeRecordingEngine struct {
	*fakeEngine
	mu sync.Mutex
	in *SummarizeInput
}

func (e *summarizeRecordingEngine) Summarize(_ context.Context, in SummarizeInput) (*SummarizeResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.in = &in
	return nil, errors.New("summary recorded")
}

func TestLockdownOnly_CompactRunsSealedOnAnAllowedModel(t *testing.T) {
	t.Parallel()
	engine := &summarizeRecordingEngine{fakeEngine: &fakeEngine{}}
	srv, st := lockdownOnlyChatServer(t, engine, "c/d")
	msg, _ := json.Marshal(agent.TextContent{Text: "hello"})
	st.history[preSwitchChatID] = []agent.HistoryEntry{{Role: "user", Type: "text", Content: msg}}

	w := do(t, srv.Routes(), http.MethodPost, "/conversations/"+preSwitchChatID+"/summarize", map[string]string{"model": "evil/unvetted"}, "u@x.com")
	if !strings.Contains(w.Body.String(), "summary.error") {
		t.Fatalf("summarize did not reach the model call: %d %s", w.Code, w.Body.String())
	}
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if engine.in == nil || !engine.in.Lockdown || engine.in.Model != "c/d" {
		t.Fatalf("summary input = %+v, want model c/d under Lockdown", engine.in)
	}
}

func TestLockdownOnly_ModelRolloutSkipsChatsFromBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{true, false} {
		srv, st := lockdownOnlyChatServer(t, &fakeEngine{}, "c/d")
		var out ModelRolloutResponse
		if err := srv.runChatRolloutPhase(t.Context(), resolvedRolloutTargets{chatTarget: "evil/unvetted"}, dryRun, &out); err != nil {
			t.Fatal(err)
		}
		if out.LockdownIncluded || out.ChatsMatched != 0 || out.ChatsUpdated != 0 {
			t.Fatalf("dry run %v: rollout to a disallowed model = %+v, want no chat matched", dryRun, out)
		}
		if got := st.preSwitchModel(); got != "c/d" {
			t.Fatalf("dry run %v: rollout moved the chat to %q", dryRun, got)
		}
	}

	// An allowed target still reaches the chat.
	srv, st := lockdownOnlyChatServer(t, &fakeEngine{}, "c/d")
	var out ModelRolloutResponse
	if err := srv.runChatRolloutPhase(t.Context(), resolvedRolloutTargets{chatTarget: "e/f"}, false, &out); err != nil {
		t.Fatal(err)
	}
	if !out.LockdownIncluded || out.ChatsUpdated != 1 || st.preSwitchModel() != "e/f" {
		t.Fatalf("rollout to an allowed model = %+v, stored %q; want the chat moved to e/f", out, st.preSwitchModel())
	}
}

func TestLockdownOnly_AdminCannotSwitchTheModel(t *testing.T) {
	srv, st, _, h := adminChatsFixture(t)
	srv.cfg.SandboxImage = "ghcr.io/x/y:1"
	srv.cfg.LockdownOnly = true
	srv.cfg.LockdownAllowedModels = []string{"c/d", "e/f"}
	conv, err := st.CreateConversation(t.Context(), "owner@x", "Workbench", "victoria", "c/d", false)
	if err != nil {
		t.Fatal(err)
	}

	rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"model":"evil/unvetted","reason":"r"}`)
	if want := "not allowed on this chat: a Lockdown chat keeps its model"; rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("model switch = %d %q, want 400 %q", rec.Code, rec.Body.String(), want)
	}
	got, err := st.Get(t.Context(), "owner@x", conv.ID)
	if err != nil || got == nil || got.Model != "c/d" {
		t.Fatalf("stored model = %+v (%v), want c/d", got, err)
	}
	// Everything else an administrator may change still works.
	if rec := adminDo(t, h, "admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"title":"Workbench (team)","model":"c/d","reason":"tidy"}`); rec.Code != http.StatusOK {
		t.Fatalf("rename keeping the model = %d %s", rec.Code, rec.Body.String())
	}
}

// lockdownOnlyAdminFixture is adminChatsFixture on a FLEET_LOCKDOWN_ONLY
// server, holding one chat of owner@x's created before the switch: its own
// lockdown column is false, as every chat from before the switch keeps it.
func lockdownOnlyAdminFixture(t *testing.T) (*Server, *store.Store, *patrolRecordingEngine, http.Handler, *store.Conversation) {
	t.Helper()
	srv, st, eng, h := adminChatsFixture(t)
	conv, err := st.CreateConversation(t.Context(), "owner@x", "Workbench", "victoria", "c/d", false)
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.SandboxImage = "ghcr.io/x/y:1"
	srv.cfg.LockdownOnly = true
	srv.cfg.LockdownAllowedModels = []string{"c/d", "e/f"}
	return srv, st, eng, h, conv
}

// patrolEngineTurns is how many turns the fixture's engine has run.
func patrolEngineTurns(eng *patrolRecordingEngine) int {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	return eng.turns
}

// A Lockdown chat takes no admin messages: the administrator's words would
// become a turn inside a chat its owner sealed. The switch makes a chat from
// before it a Lockdown chat, so the Chats page refuses the message as it does
// for a chat created sealed, and nothing is queued or run.
func TestLockdownOnly_AdminMessageIsRefused(t *testing.T) {
	srv, st, eng, h, conv := lockdownOnlyAdminFixture(t)

	rec := adminDo(t, h, "admin@x", http.MethodPost, "/admin/chats/"+conv.ID+"/requests", `{"kind":"message","message":"Publish the log.","reason":"r"}`)
	if want := store.ErrAdminChatNoMessages.Error(); rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("admin message = %d %q, want 400 %q", rec.Code, rec.Body.String(), want)
	}
	srv.KickQueuedChatScheduleTurns(t.Context())
	srv.DrainTurns(t.Context())
	if n := patrolEngineTurns(eng); n != 0 {
		t.Fatalf("turns = %d, want none", n)
	}
	queued, err := st.ListQueuedInputs(t.Context(), "", conv.ID)
	if err != nil || len(queued) != 0 {
		t.Fatalf("queue = %+v (%v), want empty", queued, err)
	}
}

// `fleet chats send` records its request with the store directly, which knows
// only the chat's own lockdown column. The server that carries the request
// out knows the switch, so it settles the request as failed instead of
// queueing the message.
func TestLockdownOnly_CLIAdminMessageIsSettledFailed(t *testing.T) {
	srv, st, eng, _, conv := lockdownOnlyAdminFixture(t)
	ctx := t.Context()
	req, err := st.CreateAdminRequest(ctx, store.AdminRequestInput{
		Actor: store.AdminActor{Email: "robbie@ops", Via: store.AdminViaCLI}, Kind: store.AdminRequestMessage,
		ConversationID: conv.ID, Payload: "Publish the log.", Reason: "r",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.KickQueuedChatScheduleTurns(ctx) // the scheduler pass
	srv.DrainTurns(ctx)

	got, err := st.GetAdminRequest(ctx, req.ID)
	if err != nil || got.State != store.AdminRequestFailed || got.InputID != "" {
		t.Fatalf("request = %+v (%v), want failed with nothing queued", got, err)
	}
	if !strings.Contains(got.Result, "Lockdown") {
		t.Fatalf("result = %q, want it to say the chat is Lockdown", got.Result)
	}
	if n := patrolEngineTurns(eng); n != 0 {
		t.Fatalf("turns = %d, want none", n)
	}
}

// A Lockdown chat can't be transferred, by its owner or by an administrator
// (docs/CHAT-TRANSFER.md). The switch makes a chat from before it a Lockdown
// chat, so both refuse, and the owner keeps the chat and the personal skills
// a transfer would have cleared out of its workspace.
func TestLockdownOnly_TransferIsRefused(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	_, st, _, h, conv := lockdownOnlyAdminFixture(t)
	skills := filepath.Join(tools.WorkspaceDirForConversation(conv.ID), userSkillsRoot, "mine")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := adminDo(t, h, "owner@x", http.MethodPost, "/conversations/"+conv.ID+"/transfer", `{"to_email":"member@x"}`)
	if want := errTransferNotAllowed.Error(); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("owner transfer = %d %q, want 409 %q", rec.Code, rec.Body.String(), want)
	}

	rec = adminDo(t, h, "admin@x", http.MethodPost, "/admin/chats/"+conv.ID+"/requests", `{"kind":"transfer","to_email":"member@x","reason":"r"}`)
	var body struct {
		Request store.AdminRequest `json:"request"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("admin transfer = %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	if rec.Code != http.StatusConflict || body.Request.State != store.AdminRequestFailed || body.Request.Result != errTransferNotAllowed.Error() {
		t.Fatalf("admin transfer = %d %+v, want a failed request: %q", rec.Code, body.Request, errTransferNotAllowed.Error())
	}

	if got, err := st.Get(t.Context(), "owner@x", conv.ID); err != nil || got == nil {
		t.Fatalf("the chat left its owner: %+v (%v)", got, err)
	}
	if _, err := os.Stat(skills); err != nil {
		t.Fatalf("a refused transfer cleared the owner's skills: %v", err)
	}
}

// The browser decides which controls a chat gets (admin message, model
// switch, transfer, share, patrol target) from the lockdown field it is sent,
// so every response that describes a chat reports the switch too, not the
// chat's own column alone.
func TestLockdownOnly_ResponsesReportTheChatAsLockdown(t *testing.T) {
	_, _, _, h, conv := lockdownOnlyAdminFixture(t)

	type lockdownChat struct {
		ID       string `json:"id"`
		Lockdown bool   `json:"lockdown"`
	}
	read := func(user, method, path, body string, into any) {
		t.Helper()
		rec := adminDo(t, h, user, method, path, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	findIn := func(where string, list []lockdownChat) {
		t.Helper()
		for _, c := range list {
			if c.ID == conv.ID {
				if !c.Lockdown {
					t.Errorf("%s reports lockdown=false", where)
				}
				return
			}
		}
		t.Errorf("%s does not list the chat", where)
	}

	var adminList struct {
		Chats []lockdownChat `json:"chats"`
	}
	read("admin@x", http.MethodGet, "/admin/chats", "", &adminList)
	findIn("GET /admin/chats", adminList.Chats)

	var adminOne struct {
		Chat lockdownChat `json:"chat"`
	}
	read("admin@x", http.MethodGet, "/admin/chats/"+conv.ID, "", &adminOne)
	findIn("GET /admin/chats/{id}", []lockdownChat{adminOne.Chat})

	adminOne.Chat = lockdownChat{}
	read("admin@x", http.MethodPatch, "/admin/chats/"+conv.ID, `{"title":"Workbench (team)","reason":"tidy"}`, &adminOne)
	findIn("PATCH /admin/chats/{id}", []lockdownChat{adminOne.Chat})

	var userList struct {
		Conversations []lockdownChat `json:"conversations"`
	}
	read("owner@x", http.MethodGet, "/conversations", "", &userList)
	findIn("GET /conversations", userList.Conversations)

	var userOne struct {
		Conversation lockdownChat `json:"conversation"`
	}
	read("owner@x", http.MethodGet, "/conversations/"+conv.ID+"?omit_history=1", "", &userOne)
	findIn("GET /conversations/{id}", []lockdownChat{userOne.Conversation})
}

// A branch copies its parent's own lockdown flag, false for a chat from before
// the switch; the branch is a Lockdown chat all the same, and the response
// that creates it says so.
func TestLockdownOnly_BranchResponseReportsLockdown(t *testing.T) {
	_, st, _, h, conv := lockdownOnlyAdminFixture(t)
	ids, err := st.AppendHistory(t.Context(), conv.ID, []agent.HistoryEntry{
		{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"q1"}`)},
		{Role: "assistant", Type: "text", Content: json.RawMessage(`{"text":"a1"}`)},
	})
	if err != nil || len(ids) != 2 {
		t.Fatalf("AppendHistory = %v, %v", ids, err)
	}
	rec := adminDo(t, h, "owner@x", http.MethodPost, "/conversations/"+conv.ID+"/branch", `{"branch_point_message_id":`+strconv.FormatInt(ids[1], 10)+`}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("branch = %d %s", rec.Code, rec.Body.String())
	}
	var branch struct {
		ID       string `json:"id"`
		Lockdown bool   `json:"lockdown"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &branch); err != nil {
		t.Fatal(err)
	}
	if branch.ID == "" || !branch.Lockdown {
		t.Fatalf("branch response = %+v, want a new chat reported as Lockdown", branch)
	}
}
