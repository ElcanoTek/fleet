package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// TestConversationBranch_EndToEnd drives the #454 flow through the mux: the
// owner GETs the conversation (which now exposes per-message ids), branches at a
// chosen message, and the new conversation is an independent fork carrying the
// copied prefix + lineage. Ownership and a bad branch point are enforced.
func TestConversationBranch_EndToEnd(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "alice@x.com")
	st := s.concreteStore(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, "alice@x.com", "Original", "victoria", "openai/gpt-5", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
		{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"q1"}`)},
		{Role: "assistant", Type: "text", Content: json.RawMessage(`{"text":"a1"}`)},
		{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"q2"}`)},
		{Role: "assistant", Type: "text", Content: json.RawMessage(`{"text":"a2"}`)},
	}); err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	h := s.Routes()

	// GET the conversation; the history must now expose per-message ids so a
	// client can pick a branch point.
	get := do(t, h, http.MethodGet, "/conversations/"+conv.ID, nil, "alice@x.com")
	if get.Code != http.StatusOK {
		t.Fatalf("GET conversation: %d (%s)", get.Code, get.Body.String())
	}
	var getResp struct {
		History []struct {
			ID   int64  `json:"id"`
			Role string `json:"role"`
		} `json:"history"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if len(getResp.History) != 4 {
		t.Fatalf("history len = %d, want 4", len(getResp.History))
	}
	for i, m := range getResp.History {
		if m.ID <= 0 {
			t.Fatalf("history[%d] has no id (branching needs message ids exposed): %+v", i, m)
		}
	}
	branchAt := getResp.History[1].ID // fork after the first two messages

	// Non-owner cannot branch alice's conversation (Get is user-scoped → 404).
	if w := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/branch",
		map[string]any{"branch_point_message_id": branchAt}, "mallory@x.com"); w.Code != http.StatusNotFound {
		t.Fatalf("non-owner branch: got %d, want 404", w.Code)
	}

	// Missing/zero branch point is a 400.
	if w := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/branch",
		map[string]any{"title": "x"}, "alice@x.com"); w.Code != http.StatusBadRequest {
		t.Fatalf("missing branch point: got %d, want 400", w.Code)
	}

	// Owner branches → 201 + the new conversation, with lineage + inherited model.
	w := do(t, h, http.MethodPost, "/conversations/"+conv.ID+"/branch",
		map[string]any{"branch_point_message_id": branchAt}, "alice@x.com")
	if w.Code != http.StatusCreated {
		t.Fatalf("owner branch: got %d, want 201 (body=%s)", w.Code, w.Body.String())
	}
	var branch struct {
		ID                   string `json:"id"`
		ParentConversationID string `json:"parent_conversation_id"`
		BranchPointMessageID int64  `json:"branch_point_message_id"`
		Model                string `json:"model"`
		Title                string `json:"title"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &branch); err != nil {
		t.Fatalf("decode branch response: %v", err)
	}
	if branch.ID == "" || branch.ID == conv.ID {
		t.Fatalf("branch must be a new conversation, got id=%q", branch.ID)
	}
	if branch.ParentConversationID != conv.ID || branch.BranchPointMessageID != branchAt {
		t.Errorf("branch lineage = (%q,%d), want (%q,%d)", branch.ParentConversationID, branch.BranchPointMessageID, conv.ID, branchAt)
	}
	if branch.Model != "openai/gpt-5" {
		t.Errorf("branch did not inherit model: %q", branch.Model)
	}
	if branch.Title == "" {
		t.Error("branch should have a default title")
	}

	// The branch carries exactly the copied prefix (2 messages); the parent is untouched.
	bget := do(t, h, http.MethodGet, "/conversations/"+branch.ID, nil, "alice@x.com")
	var bResp struct {
		History []json.RawMessage `json:"history"`
	}
	_ = json.Unmarshal(bget.Body.Bytes(), &bResp)
	if len(bResp.History) != 2 {
		t.Errorf("branch history len = %d, want 2", len(bResp.History))
	}
}

// With team_chats_shared_by_default on, a NEW chat starts in Multiplayer mode,
// but a branch starts "Only you": the default is for new chats, and a branch
// stays private until its owner shares it (ADR-0057 §5). That holds for the
// owner's branch of a private chat (in a team project or unfiled) and of their
// own Multiplayer chat, for a teammate's branch of a team-shared chat, which is
// filed into the team project, and for the branch of a participant invited
// into a Multiplayer chat from another team.
func TestBranchStartsPrivateWithTeamChatsSharedByDefault(t *testing.T) {
	t.Parallel()

	f := newTeamHTTPFixture(t)
	f.srv.cfg.SetTeamChatsSharedByDefault(true)
	h := f.srv.Routes()

	// The default is live on this server: a chat alice creates starts shared.
	w := do(t, h, http.MethodPost, "/conversations", map[string]any{"title": "Fresh"}, "alice@x.com")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if fresh := decode[store.Conversation](t, w); !fresh.Multiplayer {
		t.Fatalf("a new chat must start in Multiplayer mode with the default on, got %+v", fresh)
	}

	newChat := func(title, projectID string) string {
		t.Helper()
		c, err := f.st.CreateConversation(f.ctx, "alice@x.com", title, "victoria", "", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		if projectID != "" {
			if err := f.st.SetConversationProject(f.ctx, "alice@x.com", c.ID, projectID); err != nil {
				t.Fatalf("SetConversationProject: %v", err)
			}
		}
		if _, err := f.st.AppendHistory(f.ctx, c.ID, []agent.HistoryEntry{
			{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"only for me"}`)},
			{Role: "assistant", Type: "text", Content: json.RawMessage(`{"text":"noted"}`)},
		}); err != nil {
			t.Fatalf("AppendHistory: %v", err)
		}
		return c.ID
	}
	inProject := newChat("Private in project", f.project.ID)
	unfiled := newChat("Private unfiled", "")
	multiplayer := newChat("Alice live", "")
	if _, err := f.st.SetConversationMultiplayer(f.ctx, "alice@x.com", multiplayer, true, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	// zoe (team ops) is added to this Multiplayer chat by name; yan is her
	// teammate on ops.
	invited := newChat("Alice live, zoe invited", "")
	if _, err := f.st.SetConversationMultiplayer(f.ctx, "alice@x.com", invited, true, []string{"zoe@x.com"}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if _, err := f.st.CreateUser(f.ctx, "yan@x.com", "pw-123456"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ops := "ops"
	if _, err := f.st.SetUserRoleTeam(f.ctx, "yan@x.com", nil, &ops); err != nil {
		t.Fatalf("SetUserRoleTeam: %v", err)
	}

	for _, tc := range []struct {
		name, brancher, source, wantProject string
		others                              []string
	}{
		{"owner, private chat in a team project", "alice@x.com", inProject, f.project.ID, []string{"bob@x.com"}},
		{"owner, private unfiled chat", "alice@x.com", unfiled, "", []string{"bob@x.com"}},
		{"owner, own Multiplayer chat", "alice@x.com", multiplayer, "", []string{"bob@x.com"}},
		{"teammate, team-shared chat", "bob@x.com", f.chat.ID, f.project.ID, []string{"alice@x.com"}},
		{"invited participant from another team, Multiplayer chat", "zoe@x.com", invited, "", []string{"alice@x.com", "bob@x.com", "yan@x.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs, err := f.st.LoadHistory(f.ctx, tc.source)
			if err != nil || len(msgs) == 0 {
				t.Fatalf("LoadHistory: %v (%d)", err, len(msgs))
			}
			body, _ := json.Marshal(map[string]any{"branch_point_message_id": msgs[len(msgs)-1].ID})
			w := convSub(t, f.srv, "POST", tc.brancher, tc.source, "branch", string(body))
			if w.Code != http.StatusCreated {
				t.Fatalf("branch: %d %s", w.Code, w.Body.String())
			}
			br := decode[store.Conversation](t, w)
			if br.ProjectID != tc.wantProject {
				t.Fatalf("branch project = %q, want %q", br.ProjectID, tc.wantProject)
			}
			if br.Multiplayer || br.TeamVisible {
				t.Errorf("branch response: multiplayer=%v team_visible=%v, want both false", br.Multiplayer, br.TeamVisible)
			}
			stored, err := f.st.Get(f.ctx, tc.brancher, br.ID)
			if err != nil || stored == nil {
				t.Fatalf("Get branch: %v, %v", stored, err)
			}
			if stored.Multiplayer || stored.TeamVisible {
				t.Errorf("stored branch: multiplayer=%v team_visible=%v, want both false", stored.Multiplayer, stored.TeamVisible)
			}
			// Nobody else — the source's owner, a teammate of either side —
			// can open it, read it through the team view, or find it among
			// the chats shared with them.
			for _, other := range tc.others {
				if w := convSub(t, f.srv, "GET", other, br.ID, "", ""); w.Code != http.StatusNotFound {
					t.Errorf("%s GET branch: %d, want 404", other, w.Code)
				}
				if w := convSub(t, f.srv, "GET", other, br.ID, "team-view", ""); w.Code != http.StatusNotFound {
					t.Errorf("%s team-view of branch: %d, want 404", other, w.Code)
				}
				if w := do(t, h, http.MethodGet, "/conversations?scope=shared", nil, other); w.Code != http.StatusOK || strings.Contains(w.Body.String(), br.ID) {
					t.Errorf("%s shared list: %d, lists the branch: %v", other, w.Code, strings.Contains(w.Body.String(), br.ID))
				}
			}
		})
	}
}

// The branch response's source_still_shared is what every later read of the
// branch reports (GetBranchOrigin: can the brancher still team-view the
// source?), not a constant. A participant invited into a Multiplayer chat
// from another team reached the source through the Multiplayer door and
// cannot team-view it, so the link back may open it live but never offers the
// read-only view.
func TestBranchResponseReportsSourceStillSharedAsReadsDo(t *testing.T) {
	t.Parallel()

	f := newTeamHTTPFixture(t)
	if _, err := f.st.SetConversationMultiplayer(f.ctx, "alice@x.com", f.chat.ID, true, []string{"zoe@x.com"}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	msgs, err := f.st.LoadHistory(f.ctx, f.chat.ID)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("LoadHistory: %v", err)
	}
	body, _ := json.Marshal(map[string]any{"branch_point_message_id": msgs[len(msgs)-1].ID})

	for _, tc := range []struct {
		who       string
		wantStill bool
	}{
		{"zoe@x.com", false}, // invited from another team: the Multiplayer door only
		{"bob@x.com", true},  // a teammate: the team door too
	} {
		w := convSub(t, f.srv, "POST", tc.who, f.chat.ID, "branch", string(body))
		if w.Code != http.StatusCreated {
			t.Fatalf("%s branch: %d %s", tc.who, w.Code, w.Body.String())
		}
		br := decode[store.Conversation](t, w)
		if br.BranchOrigin == nil || !br.BranchOrigin.SourceMultiplayer || br.BranchOrigin.SourceStillShared != tc.wantStill {
			t.Errorf("%s branch response origin = %+v, want source_multiplayer and source_still_shared=%v", tc.who, br.BranchOrigin, tc.wantStill)
		}
		o, err := f.st.GetBranchOrigin(f.ctx, tc.who, br.ID)
		if err != nil || o == nil || o.SourceStillShared != tc.wantStill {
			t.Errorf("%s GetBranchOrigin = %+v, %v; want source_still_shared=%v", tc.who, o, err, tc.wantStill)
		}
	}
}
