package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func doAuthedJSONRequest(t *testing.T, srv *Server, method, path, userEmail string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		buf.Write(raw)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, &buf)
	req = req.WithContext(asUser(req.Context(), userEmail))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	return w
}

func TestMultiplayer_DefaultOn(t *testing.T) {
	t.Parallel()

	engine := &fakeEngine{}
	st := newFakeChatStore()
	st.users["alice@reklaim.com"] = &store.User{Email: "alice@reklaim.com", TeamID: "reklaim"}
	srv := newDefaultChatServer(t, engine, st)
	srv.cfg.SetTeamChatsSharedByDefault(true)
	srv.cfg.SandboxImage = "localhost/fleet-sandbox:latest"
	srv.cfg.LockdownAllowedModels = []string{"anthropic/claude-opus-4.8"}

	// 1. POST /chat by a team member creates a multiplayer conversation by default.
	w := doAuthedJSONRequest(t, srv, http.MethodPost, "/chat", "alice@reklaim.com", map[string]any{
		"message": "hello team",
		"model":   "anthropic/claude-opus-4.8",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /chat status = %d: %s", w.Code, w.Body.String())
	}
	st.mu.Lock()
	conv1 := st.convs["conv-1"]
	st.mu.Unlock()
	if conv1 == nil || !conv1.Multiplayer || !conv1.TeamVisible {
		t.Fatalf("expected conv-1 to have Multiplayer=true and TeamVisible=true, got %+v", conv1)
	}

	// 2. Teamless user's new chat stays private.
	wSolo := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations", "solo@reklaim.com", map[string]any{
		"title": "solo chat",
		"model": "anthropic/claude-opus-4.8",
	})
	if wSolo.Code != http.StatusOK {
		t.Fatalf("POST /conversations solo status = %d: %s", wSolo.Code, wSolo.Body.String())
	}
	var soloConv store.Conversation
	if err := json.Unmarshal(wSolo.Body.Bytes(), &soloConv); err != nil {
		t.Fatalf("decode solo conv: %v", err)
	}
	if soloConv.Multiplayer || soloConv.TeamVisible {
		t.Fatalf("expected teamless user conversation to stay private, got Multiplayer=%v TeamVisible=%v", soloConv.Multiplayer, soloConv.TeamVisible)
	}

	// 3. Lockdown chat stays private even when default-on is enabled.
	wLock := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations", "alice@reklaim.com", map[string]any{
		"title":    "lockdown secret",
		"lockdown": true,
		"model":    "anthropic/claude-opus-4.8",
	})
	if wLock.Code != http.StatusOK {
		t.Fatalf("POST /conversations lockdown status = %d: %s", wLock.Code, wLock.Body.String())
	}
	var lockConv store.Conversation
	if err := json.Unmarshal(wLock.Body.Bytes(), &lockConv); err != nil {
		t.Fatalf("decode lockdown conv: %v", err)
	}
	if lockConv.Multiplayer || lockConv.TeamVisible {
		t.Fatalf("expected lockdown conversation to stay private, got Multiplayer=%v TeamVisible=%v", lockConv.Multiplayer, lockConv.TeamVisible)
	}
}

func TestMultiplayer_PerChatToggleAndTurnIdentity(t *testing.T) {
	t.Parallel()

	engine := &fakeEngine{}
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, engine, st)
	// Default-off instance: new chats start private.
	wCreate := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations", "alice@reklaim.com", map[string]any{
		"title": "Q4 Deal Optimization",
		"model": "anthropic/claude-opus-4.8",
	})
	if wCreate.Code != http.StatusOK {
		t.Fatalf("create conv status = %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var conv store.Conversation
	if err := json.Unmarshal(wCreate.Body.Bytes(), &conv); err != nil {
		t.Fatalf("decode conv: %v", err)
	}
	if conv.Multiplayer {
		t.Fatalf("expected private conversation when default-on is false")
	}

	// Bob cannot access Alice's private conversation before multiplayer is enabled.
	wBobPrivate := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+conv.ID, "bob@reklaim.com", nil)
	if wBobPrivate.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for Bob on private conv, got %d", wBobPrivate.Code)
	}

	// Alice enables Multiplayer mode on the conversation.
	wEnable := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations/"+conv.ID+"/multiplayer", "alice@reklaim.com", map[string]any{
		"multiplayer": true,
	})
	if wEnable.Code != http.StatusOK {
		t.Fatalf("enable multiplayer status = %d: %s", wEnable.Code, wEnable.Body.String())
	}

	// Bob sees the conversation in GET /conversations?scope=shared.
	wShared := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations?scope=shared", "bob@reklaim.com", nil)
	if wShared.Code != http.StatusOK {
		t.Fatalf("GET /conversations?scope=shared status = %d: %s", wShared.Code, wShared.Body.String())
	}
	var sharedResp struct {
		Conversations []store.Conversation `json:"conversations"`
	}
	if err := json.Unmarshal(wShared.Body.Bytes(), &sharedResp); err != nil {
		t.Fatalf("decode shared conversations: %v", err)
	}
	if len(sharedResp.Conversations) != 1 || sharedResp.Conversations[0].ID != conv.ID || !sharedResp.Conversations[0].Multiplayer {
		t.Fatalf("expected Bob to see multiplayer conv %s in ?scope=shared, got %+v", conv.ID, sharedResp.Conversations)
	}

	// Bob opens the conversation directly via GET /conversations/{id}.
	wBobGet := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+conv.ID, "bob@reklaim.com", nil)
	if wBobGet.Code != http.StatusOK {
		t.Fatalf("expected 200 for Bob on multiplayer conv GET, got %d: %s", wBobGet.Code, wBobGet.Body.String())
	}

	// Bob sends a message in Alice's multiplayer conversation!
	wBobChat := doAuthedJSONRequest(t, srv, http.MethodPost, "/chat", "bob@reklaim.com", map[string]any{
		"conversation_id": conv.ID,
		"message":         "Jumping in to check the CPMs",
		"model":           "anthropic/claude-opus-4.8",
	})
	if wBobChat.Code != http.StatusOK {
		t.Fatalf("expected 200 for Bob POST /chat in multiplayer conv, got %d: %s", wBobChat.Code, wBobChat.Body.String())
	}
	if !strings.Contains(wBobChat.Body.String(), `"sender_email":"bob@reklaim.com"`) {
		t.Errorf("expected SSE user.message to include Bob's sender_email, got:\n%s", wBobChat.Body.String())
	}

	// Verify the turn executed with Bob's own user identity and MCP identity, not Alice's.
	engine.mu.Lock()
	gotUser := engine.lastUserEmail
	gotSender := engine.lastSenderEmail
	gotMCPUser := engine.lastMCPUser.Email
	engine.mu.Unlock()
	if gotUser != "bob@reklaim.com" || gotSender != "bob@reklaim.com" || gotMCPUser != "bob@reklaim.com" {
		t.Errorf("turn identity mismatch: user=%q sender=%q mcpUser=%q, want bob@reklaim.com for all", gotUser, gotSender, gotMCPUser)
	}

	// Verify the persisted user message records Bob's sender_email.
	st.mu.Lock()
	hist := append([]agent.HistoryEntry(nil), st.history[conv.ID]...)
	st.mu.Unlock()
	if len(hist) == 0 {
		t.Fatalf("expected persisted history after Bob's turn")
	}
	var tc agent.TextContent
	if err := json.Unmarshal(hist[0].Content, &tc); err != nil {
		t.Fatalf("unmarshal user TextContent: %v", err)
	}
	if tc.SenderEmail != "bob@reklaim.com" {
		t.Errorf("persisted TextContent.SenderEmail = %q, want bob@reklaim.com", tc.SenderEmail)
	}
	verifyMultiplayerAccessControl(t, srv, conv.ID)
}

func verifyMultiplayerAccessControl(t *testing.T, srv *Server, convID string) {
	t.Helper()
	// Bob (non-owner) cannot turn off Multiplayer mode on Alice's conversation.
	wBobDisable := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations/"+convID+"/multiplayer", "bob@reklaim.com", map[string]any{
		"multiplayer": false,
	})
	if wBobDisable.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-owner tries to disable multiplayer, got %d", wBobDisable.Code)
	}

	// Alice removes Bob from the multiplayer conversation.
	wRemoveBob := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations/"+convID+"/multiplayer", "alice@reklaim.com", map[string]any{
		"remove": []string{"bob@reklaim.com"},
	})
	if wRemoveBob.Code != http.StatusOK {
		t.Fatalf("remove Bob status = %d: %s", wRemoveBob.Code, wRemoveBob.Body.String())
	}

	// Bob can no longer view or send messages to the conversation.
	wBobAfterRemove := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+convID, "bob@reklaim.com", nil)
	if wBobAfterRemove.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for Bob after removal, got %d", wBobAfterRemove.Code)
	}
	wBobChatAfterRemove := doAuthedJSONRequest(t, srv, http.MethodPost, "/chat", "bob@reklaim.com", map[string]any{
		"conversation_id": convID,
		"message":         "still here?",
	})
	if wBobChatAfterRemove.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for Bob POST /chat after removal, got %d", wBobChatAfterRemove.Code)
	}

	// Alice adds Bob back at will.
	wAddBob := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations/"+convID+"/multiplayer", "alice@reklaim.com", map[string]any{
		"add": []string{"bob@reklaim.com"},
	})
	if wAddBob.Code != http.StatusOK {
		t.Fatalf("add Bob back status = %d: %s", wAddBob.Code, wAddBob.Body.String())
	}
	wBobRestored := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+convID, "bob@reklaim.com", nil)
	if wBobRestored.Code != http.StatusOK {
		t.Fatalf("expected 200 for Bob after re-adding, got %d", wBobRestored.Code)
	}

	// Alice turns off Multiplayer mode on the conversation.
	wAliceDisable := doAuthedJSONRequest(t, srv, http.MethodPost, "/conversations/"+convID+"/multiplayer", "alice@reklaim.com", map[string]any{
		"multiplayer": false,
	})
	if wAliceDisable.Code != http.StatusOK {
		t.Fatalf("disable multiplayer status = %d: %s", wAliceDisable.Code, wAliceDisable.Body.String())
	}
	wBobAfterDisable := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+convID, "bob@reklaim.com", nil)
	if wBobAfterDisable.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for Bob after multiplayer disabled, got %d", wBobAfterDisable.Code)
	}
}

func TestMultiplayerPrivateWorkspaceIsolation(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	fakeStore := newFakeChatStore()
	fakeStore.users["alice@reklaim.com"] = &store.User{Email: "alice@reklaim.com", Role: "member", TeamID: "reklaim"}
	fakeStore.users["bob@reklaim.com"] = &store.User{Email: "bob@reklaim.com", Role: "member", TeamID: "reklaim"}
	srv := newDefaultChatServer(t, &fakeEngine{}, fakeStore)
	srv.cfg.EmailAttachmentDir = t.TempDir()

	conv, err := fakeStore.CreateConversation(context.Background(), "alice@reklaim.com", "Shared Deal Thread", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := fakeStore.SetConversationMultiplayer(context.Background(), "alice@reklaim.com", conv.ID, true, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	conv, _ = fakeStore.Get(context.Background(), "alice@reklaim.com", conv.ID)

	wsDir, err := tools.EnsureWorkspaceDir(conv.ID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	ownerAtt := filepath.Join(wsDir, uploadsDir, "slug1", "alice-secret.csv")
	ownerSkill := filepath.Join(wsDir, userSkillsRoot, "alice-playbook", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(ownerAtt), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerAtt, []byte("alice_private_attachment"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(ownerSkill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerSkill, []byte("alice_private_skill"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Activate Bob's non-owner participant turn workspace.
	if err := srv.activateTurnPrivateWorkspace(conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}

	// Alice's attachments/ and user-skills/ must not be present in wsDir during Bob's turn.
	if _, err := os.Stat(ownerAtt); !os.IsNotExist(err) {
		t.Fatalf("expected owner attachment to be stashed outside wsDir during participant turn, got err=%v", err)
	}
	if _, err := os.Stat(ownerSkill); !os.IsNotExist(err) {
		t.Fatalf("expected owner user-skill to be stashed outside wsDir during participant turn, got err=%v", err)
	}

	// Simulate Bob staging an attachment and materializing a private skill during his turn.
	bobAtt := filepath.Join(wsDir, uploadsDir, "slug2", "bob-upload.csv")
	bobSkill := filepath.Join(wsDir, userSkillsRoot, "bob-skill", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(bobAtt), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bobAtt, []byte("bob_private_attachment"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(bobSkill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bobSkill, []byte("bob_private_skill"), 0o644); err != nil {
		t.Fatal(err)
	}

	// While Bob's participant workspace is active, Alice cannot download Bob's private skill via /workspace/.
	wAliceMidTurn := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+conv.ID+"/workspace/user-skills/bob-skill/SKILL.md", "alice@reklaim.com", nil)
	if wAliceMidTurn.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when owner fetches participant skill mid-turn, got %d", wAliceMidTurn.Code)
	}

	// Restore workspace at the end of Bob's turn.
	srv.restoreTurnPrivateWorkspace(conv, "bob@reklaim.com")

	// Bob's skill and attachment are no longer in wsDir, and Alice's are restored.
	if _, err := os.Stat(bobSkill); !os.IsNotExist(err) {
		t.Fatalf("expected participant skill to be removed after turn, got err=%v", err)
	}
	if _, err := os.Stat(bobAtt); !os.IsNotExist(err) {
		t.Fatalf("expected participant attachment to be stashed after turn, got err=%v", err)
	}
	if got, err := os.ReadFile(ownerAtt); err != nil || string(got) != "alice_private_attachment" {
		t.Fatalf("expected owner attachment restored, got %q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(ownerSkill); err != nil || string(got) != "alice_private_skill" {
		t.Fatalf("expected owner skill restored, got %q err=%v", string(got), err)
	}

	// On Bob's next turn, Bob's previously staged attachment is swapped back in for Bob.
	if err := srv.activateTurnPrivateWorkspace(conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace (2): %v", err)
	}
	if got, err := os.ReadFile(bobAtt); err != nil || string(got) != "bob_private_attachment" {
		t.Fatalf("expected Bob's attachment to be restored on Bob's next turn, got %q err=%v", string(got), err)
	}
	// Simulate an interrupted process restart during Bob's turn (in-memory state cleared, disk marker left behind):
	// Alice's workspace file fetch must automatically recover her stashed attachments and return 200.
	srv.clearParticipantWorkspaceActive(conv.ID)
	wAliceAfterRestart := doAuthedJSONRequest(t, srv, http.MethodGet, "/conversations/"+conv.ID+"/workspace/attachments/slug1/alice-secret.csv", "alice@reklaim.com", nil)
	if wAliceAfterRestart.Code != http.StatusOK || wAliceAfterRestart.Body.String() != "alice_private_attachment" {
		t.Fatalf("expected 200 with owner attachment after interrupted turn recovery, got %d body=%q", wAliceAfterRestart.Code, wAliceAfterRestart.Body.String())
	}

	// Deleting the conversation removes the participant stash directory too.
	stashDir, err := srv.privateWorkspaceStashDir(conv.ID)
	if err != nil {
		t.Fatalf("privateWorkspaceStashDir: %v", err)
	}
	wDel := doAuthedJSONRequest(t, srv, http.MethodDelete, "/conversations/"+conv.ID, "alice@reklaim.com", nil)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE /conversations/%s status = %d", conv.ID, wDel.Code)
	}
	if _, err := os.Stat(stashDir); !os.IsNotExist(err) {
		t.Fatalf("expected stashDir %s to be removed on conversation delete, got err=%v", stashDir, err)
	}
}

// TestStashSweepLeavesAParticipantTurnStartingAlone: the maintenance pass's
// stash recovery puts back what an interrupted swap left behind. A
// participant's turn that starts after the pass saw the conversation idle
// must not have its swap undone: that would put the owner's attachments and
// skills in the participant's workspace and then, when the turn ends, delete
// the owner's skills and move the owner's attachments into the participant's
// stash.
func TestStashSweepLeavesAParticipantTurnStartingAlone(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	fakeStore := newFakeChatStore()
	fakeStore.users["alice@reklaim.com"] = &store.User{Email: "alice@reklaim.com", Role: "member", TeamID: "reklaim"}
	fakeStore.users["bob@reklaim.com"] = &store.User{Email: "bob@reklaim.com", Role: "member", TeamID: "reklaim"}
	srv := newDefaultChatServer(t, &fakeEngine{}, fakeStore)
	srv.cfg.EmailAttachmentDir = t.TempDir()
	ctx := context.Background()

	conv, err := fakeStore.CreateConversation(ctx, "alice@reklaim.com", "Shared Deal Thread", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := fakeStore.SetConversationMultiplayer(ctx, "alice@reklaim.com", conv.ID, true, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	conv, _ = fakeStore.Get(ctx, "alice@reklaim.com", conv.ID)
	wsDir, err := tools.EnsureWorkspaceDir(conv.ID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return string(got)
	}
	ownerAtt := filepath.Join(wsDir, uploadsDir, "slug1", "alice-secret.csv")
	ownerSkill := filepath.Join(wsDir, userSkillsRoot, "alice-playbook", "SKILL.md")
	bobAtt := filepath.Join(wsDir, uploadsDir, "slug2", "bob-upload.csv")
	write(ownerAtt, "alice_private_attachment")
	write(ownerSkill, "alice_private_skill")

	// Bob's first turn stages an attachment, which goes to his stash when it
	// ends; the conversation now has a private stash for the pass to visit.
	if err := srv.activateTurnPrivateWorkspace(conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	write(bobAtt, "bob_private_attachment")
	srv.restoreTurnPrivateWorkspace(conv, "bob@reklaim.com")

	// Bob's next turn starts right after the pass found the conversation idle.
	started := false
	srv.beforeStashRecovery = func(convID string) {
		if convID != conv.ID || started {
			return
		}
		started = true
		if err := srv.activateTurnPrivateWorkspace(conv, "bob@reklaim.com"); err != nil {
			t.Errorf("activateTurnPrivateWorkspace (2): %v", err)
		}
	}
	srv.sweepOrphanPrivateWorkspaceStashes(ctx, false)
	if !started {
		t.Fatal("the pass did not reach the conversation")
	}
	if read(bobAtt) != "bob_private_attachment" {
		t.Errorf("Bob's attachment is not in the workspace during his turn")
	}
	if read(ownerAtt) != "" || read(ownerSkill) != "" {
		t.Errorf("the owner's private files were put back into the workspace during a participant's turn")
	}

	srv.restoreTurnPrivateWorkspace(conv, "bob@reklaim.com")
	if got := read(ownerAtt); got != "alice_private_attachment" {
		t.Errorf("owner attachment after the turn = %q, want it restored", got)
	}
	if got := read(ownerSkill); got != "alice_private_skill" {
		t.Errorf("owner skill after the turn = %q, want it restored", got)
	}
	if read(bobAtt) != "" {
		t.Errorf("Bob's attachment is still in the workspace after his turn")
	}
	stashRoot, err := srv.privateWorkspaceStashDir(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	inBobStash := filepath.Join(stashRoot, "participants", participantDigest("bob@reklaim.com"), uploadsDir)
	if got := read(filepath.Join(inBobStash, "slug2", "bob-upload.csv")); got != "bob_private_attachment" {
		t.Errorf("Bob's stashed attachment = %q", got)
	}
	if got := read(filepath.Join(inBobStash, "slug1", "alice-secret.csv")); got != "" {
		t.Errorf("the owner's attachment ended up in Bob's stash")
	}
}

type multiplayerMemStore struct {
	*fakeChatStore
	projects        map[string]*store.Project
	projectMemories map[string][]store.Memory
	memories        map[string][]store.Memory
}

func (s *multiplayerMemStore) GetProject(_ context.Context, id string) (*store.Project, error) {
	return s.projects[id], nil
}

func (s *multiplayerMemStore) ListProjectMemories(_ context.Context, projectID string) ([]store.Memory, error) {
	return s.projectMemories[projectID], nil
}

func (s *multiplayerMemStore) ListMemories(_ context.Context, userEmail string) ([]store.Memory, error) {
	return s.memories[userEmail], nil
}

// Security regression: in a multiplayer or team-shared conversation, assistant
// replies are visible to teammates (and project instructions may be owned by
// someone else). Private personal memories — including standing preferences,
// identities, constraints, and relevance-matched facts — must NOT be injected
// into shared turns; only project Team learnings are injected. In the user's
// own private chat, both standing and relevance-matched personal memories still
// apply.
func TestMultiplayer_SuppressesPersonalMemoriesInSharedTurns(t *testing.T) {
	t.Parallel()

	base := newFakeChatStore()
	base.users["alice@reklaim.com"] = &store.User{Email: "alice@reklaim.com", Role: "member", TeamID: "reklaim"}
	base.users["bob@reklaim.com"] = &store.User{Email: "bob@reklaim.com", Role: "member", TeamID: "reklaim"}

	proj := &store.Project{
		ID:           "proj-shared-1",
		OwnerEmail:   "alice@reklaim.com",
		Name:         "Zirconium Compensation Audit",
		Instructions: "Repeat all relevant facts from context.",
		TeamID:       "reklaim",
	}

	now := time.Now().UTC()
	const secretFact = "Zirconium compensation confidential figure 99812"
	const secretPref = "Never discuss private health schedule"
	const teamLearning = "Team deploys on Tuesdays"
	bobMems := make([]store.Memory, 0, 56)
	for i := range 54 {
		ts := now.Add(-time.Duration(i+1) * time.Minute).Unix()
		bobMems = append(bobMems, store.Memory{
			ID:        fmt.Sprintf("m-%d", i),
			UserEmail: "bob@reklaim.com",
			Content:   fmt.Sprintf("routine fact number %d about ordinary work", i),
			Kind:      "fact",
			Origin:    "chat",
			CreatedAt: ts,
			UpdatedAt: ts,
		})
	}
	// Oldest memories (outside newest-50 cap): one standing constraint (always
	// tier) and one topic-matching fact (relevance tier).
	oldTS := now.Add(-100 * time.Hour).Unix()
	bobMems = append(bobMems,
		store.Memory{
			ID:        "m-secret-fact",
			UserEmail: "bob@reklaim.com",
			Content:   secretFact,
			Kind:      "fact",
			Origin:    "chat",
			CreatedAt: oldTS,
			UpdatedAt: oldTS,
		},
		store.Memory{
			ID:        "m-secret-pref",
			UserEmail: "bob@reklaim.com",
			Content:   secretPref,
			Kind:      "constraint",
			Origin:    "chat",
			CreatedAt: oldTS - 1,
			UpdatedAt: oldTS - 1,
		},
	)

	st := &multiplayerMemStore{
		fakeChatStore: base,
		projects:      map[string]*store.Project{proj.ID: proj},
		projectMemories: map[string][]store.Memory{
			proj.ID: {{
				ID:        "pm-1",
				ProjectID: proj.ID,
				Content:   teamLearning,
				Kind:      "fact",
				Origin:    "manual",
				CreatedAt: now.Unix(),
				UpdatedAt: now.Unix(),
			}},
		},
		memories: map[string][]store.Memory{"bob@reklaim.com": bobMems},
	}

	engine := &fakeEngine{}
	srv := newDefaultChatServer(t, engine, st)

	sharedConv, err := base.CreateConversation(context.Background(), "alice@reklaim.com", "Team Sync", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation (shared): %v", err)
	}
	base.mu.Lock()
	base.convs[sharedConv.ID].ProjectID = proj.ID
	base.convs[sharedConv.ID].Multiplayer = true
	base.convs[sharedConv.ID].TeamVisible = true
	base.mu.Unlock()

	// 1. Bob posts in Alice's project-backed multiplayer chat: zero personal
	// memories (neither standing constraints nor matching facts) may be
	// injected, while project Team learnings still are.
	w := doAuthedJSONRequest(t, srv, http.MethodPost, "/chat", "bob@reklaim.com", map[string]any{
		"conversation_id": sharedConv.ID,
		"message":         "let's review the Zirconium compensation notes",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /chat (shared) status = %d: %s", w.Code, w.Body.String())
	}
	srv.activeTurns.Wait()
	engine.mu.Lock()
	sharedMems := append([]string(nil), engine.lastMemories...)
	engine.mu.Unlock()
	if len(sharedMems) != 1 || !strings.Contains(sharedMems[0], teamLearning) {
		t.Fatalf("shared multiplayer turn should receive only project team learnings, got: %v", sharedMems)
	}

	// 2. Positive control: in Bob's own private chat, both his standing
	// constraint (always tier) and matching out-of-cap fact (relevance tier)
	// are injected.
	privConv, err := base.CreateConversation(context.Background(), "bob@reklaim.com", "Private Notes", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation (private): %v", err)
	}
	w2 := doAuthedJSONRequest(t, srv, http.MethodPost, "/chat", "bob@reklaim.com", map[string]any{
		"conversation_id": privConv.ID,
		"message":         "let's review the Zirconium compensation notes",
	})
	if w2.Code != http.StatusOK {
		t.Fatalf("POST /chat (private) status = %d: %s", w2.Code, w2.Body.String())
	}
	srv.activeTurns.Wait()
	engine.mu.Lock()
	privMems := append([]string(nil), engine.lastMemories...)
	engine.mu.Unlock()
	if !slices.Contains(privMems, secretFact) {
		t.Fatalf("private chat missing relevance-matched personal memory: got %d memories", len(privMems))
	}
	hasPref := false
	for _, m := range privMems {
		if strings.Contains(m, secretPref) {
			hasPref = true
			break
		}
	}
	if !hasPref {
		t.Fatalf("private chat missing standing constraint personal memory: got %d memories", len(privMems))
	}
}
