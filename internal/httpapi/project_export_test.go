package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

// The export endpoint owns its download filename, the same way conversation
// export, dataset CSV, prompts, and adoption do (#896).
//
// It previously set no Content-Disposition at all: the web tier synthesized
// `project-<uuid>.json` from the URL path, so the saved file was named after an
// opaque id, and the proxy funnel that was supposed to forward the header
// dropped it anyway. Moving the header here means one owner of the filename and
// a name a human recognizes.
func TestProjectExport_SetsContentDispositionFilename(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	seedUsers(t, srv, "owner@x.com")
	st := srv.store.(*store.Store)
	ctx := context.Background()
	const owner = "owner@x.com"

	proj, err := st.CreateProject(ctx, &store.Project{OwnerEmail: owner, Name: "Q3 Planning"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	w := getProjectSub(t, srv, owner, proj.ID, "export")
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}

	cd := w.Header().Get("Content-Disposition")
	if cd == "" {
		t.Fatal("Content-Disposition is empty; the browser would name the download after the URL path segment (\"export\")")
	}
	if !strings.HasPrefix(cd, "attachment; ") {
		t.Errorf("Content-Disposition = %q, want an attachment disposition", cd)
	}
	// The project's own name, slugified, rather than its uuid.
	if !strings.Contains(cd, "Q3-Planning") {
		t.Errorf("Content-Disposition = %q, want the project name slug %q in the filename", cd, "Q3-Planning")
	}
	if !strings.HasSuffix(cd, `.json"`) {
		t.Errorf("Content-Disposition = %q, want a .json extension", cd)
	}

	// The body is unchanged by the header work.
	var body struct {
		Version         string   `json:"version"`
		ConversationIDs []string `json:"conversation_ids"`
		Project         struct {
			Name string `json:"name"`
		} `json:"project"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal export body: %v", err)
	}
	if body.Version != "1" {
		t.Errorf("version = %q, want \"1\"", body.Version)
	}
	if body.Project.Name != "Q3 Planning" {
		t.Errorf("project.name = %q, want %q", body.Project.Name, "Q3 Planning")
	}
}

// A project name made entirely of characters exportFilename strips must still
// produce a usable filename rather than a bare extension — the header is
// attacker-adjacent only in that a user names their own project, but a
// degenerate name should not yield `attachment; filename=".json"`.
func TestProjectExport_FilenameSurvivesAnUnslugifiableName(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	seedUsers(t, srv, "owner@x.com")
	st := srv.store.(*store.Store)
	ctx := context.Background()
	const owner = "owner@x.com"

	proj, err := st.CreateProject(ctx, &store.Project{OwnerEmail: owner, Name: `///"""`})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	w := getProjectSub(t, srv, owner, proj.ID, "export")
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	cd := w.Header().Get("Content-Disposition")
	// A quote surviving into the header would terminate the quoted-string early.
	if strings.Count(cd, `"`) != 2 {
		t.Errorf("Content-Disposition = %q: want exactly two quotes (name must not inject any)", cd)
	}
	if !strings.HasSuffix(cd, `.json"`) {
		t.Errorf("Content-Disposition = %q, want a .json extension", cd)
	}
	// Falls back to the noun being exported, not exportFilename's old hardcoded
	// "chat" — a project download named chat-a1b2c3d4.json reads as a bug.
	if !strings.Contains(cd, "project-") {
		t.Errorf("Content-Disposition = %q, want the \"project\" fallback slug", cd)
	}
}

// The export carries `conversation_ids` for EVERY member's chats in the
// project, so it is the owner's (or an admin's) — the person who can actually
// destroy the project and might want a copy first. A plain member reading it
// would learn how many chats each colleague keeps here and collect a valid id
// set, neither of which any other project surface gives them.
func TestProjectExport_IsOwnerOnly(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	st := srv.store.(*store.Store)
	ctx := context.Background()
	const owner, member = "owner@x.com", "member@x.com"

	for _, e := range []string{owner, member} {
		if _, err := st.CreateUser(ctx, e, "pw-123456"); err != nil {
			t.Fatal(err)
		}
		team := "quant"
		if _, err := st.SetUserRoleTeam(ctx, e, nil, &team); err != nil {
			t.Fatal(err)
		}
	}
	proj, err := st.CreateProject(ctx, &store.Project{
		OwnerEmail: owner, Name: "Shared", TeamID: "quant",
	})
	if err != nil {
		t.Fatal(err)
	}

	if w := getProjectSub(t, srv, owner, proj.ID, "export"); w.Code != 200 {
		t.Fatalf("owner: status %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	// 404, not 403 — the same answer a non-member gets, so the refusal says
	// nothing about which projects exist.
	if w := getProjectSub(t, srv, member, proj.ID, "export"); w.Code != 404 {
		t.Errorf("plain member: status %d, want 404", w.Code)
	}
}

// An ADMIN who is not a member of the project can export it, as
// docs/PROJECTS.md says ("owner or admin"). The route used to sit behind the
// membership gate while carrying its own owner-or-admin check, so an admin in
// no team (or another team) got the gate's 404 and the admin arm never ran —
// the same mistake the member list had (TestProjectMembersEndpoint). Both ways
// fleet makes an admin are covered: the account's role, and the ADMIN_EMAILS
// allowlist.
func TestProjectExport_AdminWhoIsNotAMember(t *testing.T) {
	t.Parallel()

	f := newTeamHTTPFixture(t)
	f.srv.cfg.AdminEmails = []string{"boot@x.com"}

	// A teammate's chat and learning, so the export has more than the
	// owner's own rows in it.
	bobChat, err := f.st.CreateConversation(f.ctx, "bob@x.com", "Basis check", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetConversationProject(f.ctx, "bob@x.com", bobChat.ID, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateProjectMemory(f.ctx, f.project.ID, "bob@x.com", "basis is quoted in bps", "fact"); err != nil {
		t.Fatal(err)
	}

	type export struct {
		Version         string   `json:"version"`
		ConversationIDs []string `json:"conversation_ids"`
		Memories        []struct {
			Content string `json:"content"`
		} `json:"memories"`
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	}
	asAdmin := func(ctx context.Context) context.Context {
		return asUserRole(ctx, "root@x.com", store.RoleAdmin)
	}
	asEnvAdmin := func(ctx context.Context) context.Context { return asUser(ctx, "boot@x.com") }

	for name, as := range map[string]func(context.Context) context.Context{
		"admin role":   asAdmin,
		"ADMIN_EMAILS": asEnvAdmin,
	} {
		req := httptest.NewRequest("GET", "/projects/"+f.project.ID+"/export", nil)
		req = req.WithContext(as(req.Context()))
		w := httptest.NewRecorder()
		f.srv.projectByID(w, req)
		if w.Code != 200 {
			t.Fatalf("%s export: status %d body %s", name, w.Code, w.Body.String())
		}
		var got export
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s export: %v", name, err)
		}
		if got.Version != "1" || got.Project.ID != f.project.ID {
			t.Errorf("%s export: version %q project %q", name, got.Version, got.Project.ID)
		}
		// The same document the owner gets: every member's chats and the
		// team learnings.
		ids := map[string]bool{}
		for _, id := range got.ConversationIDs {
			ids[id] = true
		}
		if len(got.ConversationIDs) != 2 || !ids[f.chat.ID] || !ids[bobChat.ID] {
			t.Errorf("%s export: conversation_ids = %v, want the owner's and the teammate's chat", name, got.ConversationIDs)
		}
		if len(got.Memories) != 1 || got.Memories[0].Content != "basis is quoted in bps" {
			t.Errorf("%s export: memories = %+v", name, got.Memories)
		}
		if cd := w.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment; ") {
			t.Errorf("%s export: Content-Disposition = %q", name, cd)
		}
	}

	// A wrong method from an admin is still a 405, not an export.
	req := httptest.NewRequest("POST", "/projects/"+f.project.ID+"/export", nil)
	req = req.WithContext(asAdmin(req.Context()))
	w := httptest.NewRecorder()
	f.srv.projectByID(w, req)
	if w.Code != 405 {
		t.Errorf("admin POST export: status %d, want 405", w.Code)
	}

	// An admin asking for a project that does not exist gets the plain 404.
	req = httptest.NewRequest("GET", "/projects/00000000-0000-0000-0000-000000000000/export", nil)
	req = req.WithContext(asAdmin(req.Context()))
	w = httptest.NewRecorder()
	f.srv.projectByID(w, req)
	if w.Code != 404 {
		t.Errorf("admin export of a missing project: status %d, want 404", w.Code)
	}
}

// Moving the export ahead of the membership gate changes nothing for anyone
// who is neither the owner nor an admin: a plain member, someone in another
// team, someone in no team, and a missing id all get the same 404 with the
// same body the membership gate gives, so the answer says nothing about which
// projects exist or who is in them.
func TestProjectExport_RefusalIsTheMembershipGates404(t *testing.T) {
	t.Parallel()

	f := newTeamHTTPFixture(t)
	if _, err := f.st.CreateUser(f.ctx, "nobody@x.com", "pw-123456"); err != nil {
		t.Fatal(err)
	}

	// The gate's own answer, for reference: a non-member reading the
	// project itself.
	gate := projectSub(t, f.srv, "GET", "zoe@x.com", f.project.ID, "")
	if gate.Code != 404 {
		t.Fatalf("gate: status %d, want 404", gate.Code)
	}

	for _, tc := range []struct{ name, user, id string }{
		{"plain member", "bob@x.com", f.project.ID},
		{"other team", "zoe@x.com", f.project.ID},
		{"no team", "nobody@x.com", f.project.ID},
		{"missing id", "bob@x.com", "00000000-0000-0000-0000-000000000000"},
	} {
		w := getProjectSub(t, f.srv, tc.user, tc.id, "export")
		if w.Code != 404 || w.Body.String() != gate.Body.String() {
			t.Errorf("%s: status %d body %q, want 404 %q", tc.name, w.Code, w.Body.String(), gate.Body.String())
		}
		if cd := w.Header().Get("Content-Disposition"); cd != "" {
			t.Errorf("%s: a refusal carries Content-Disposition %q", tc.name, cd)
		}
	}
}

// The admin arm is for TEAM-SHARED projects: it exists for a team's work whose
// owner has left. A personal project is its owner's alone (it goes with the
// account; docs/TEAM-SHARING.md), so an admin asking for someone else's
// personal project gets the same 404 as anyone else, while the owner of a
// personal project, an admin included, always exports their own.
func TestProjectExport_AdminArmIsForTeamSharedProjectsOnly(t *testing.T) {
	t.Parallel()

	f := newTeamHTTPFixture(t)
	f.srv.cfg.AdminEmails = []string{"boot@x.com"}

	personal, err := f.st.CreateProject(f.ctx, &store.Project{
		OwnerEmail: "alice@x.com", Name: "Alice scratch", Instructions: "alice's own notes",
	})
	if err != nil {
		t.Fatal(err)
	}
	if personal.TeamID != "" {
		t.Fatalf("fixture: project %q is shared with %q, want personal", personal.Name, personal.TeamID)
	}
	if _, err := f.st.CreateProjectMemory(f.ctx, personal.ID, "alice@x.com", "alice's own learning", "fact"); err != nil {
		t.Fatal(err)
	}
	get := func(projectID string, as func(context.Context) context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/projects/"+projectID+"/export", nil)
		req = req.WithContext(as(req.Context()))
		w := httptest.NewRecorder()
		f.srv.projectByID(w, req)
		return w
	}

	// The gate's own answer, for reference: an outsider reading the project.
	gate := projectSub(t, f.srv, "GET", "zoe@x.com", personal.ID, "")
	if gate.Code != 404 {
		t.Fatalf("gate: status %d, want 404", gate.Code)
	}

	for name, as := range map[string]func(context.Context) context.Context{
		"admin role": func(ctx context.Context) context.Context {
			return asUserRole(ctx, "root@x.com", store.RoleAdmin)
		},
		"ADMIN_EMAILS": func(ctx context.Context) context.Context { return asUser(ctx, "boot@x.com") },
	} {
		w := get(personal.ID, as)
		if w.Code != 404 || w.Body.String() != gate.Body.String() {
			t.Errorf("%s on another user's personal project: status %d body %q, want 404 %q",
				name, w.Code, w.Body.String(), gate.Body.String())
		}
		if strings.Contains(w.Body.String(), "alice's own") {
			t.Errorf("%s on another user's personal project: body carries its content: %s", name, w.Body.String())
		}
		// The same admin still exports the team-shared project.
		if w := get(f.project.ID, as); w.Code != 200 {
			t.Errorf("%s on the team-shared project: status %d, want 200", name, w.Code)
		}
	}

	// The owner of a personal project exports it.
	w := get(personal.ID, func(ctx context.Context) context.Context { return asUser(ctx, "alice@x.com") })
	if w.Code != 200 || !strings.Contains(w.Body.String(), "alice's own learning") {
		t.Errorf("owner of a personal project: status %d body %s", w.Code, w.Body.String())
	}

	// So does an admin who owns one: the owner arm, not the admin arm.
	if _, err := f.st.CreateUser(f.ctx, "root@x.com", "pw-123456"); err != nil {
		t.Fatal(err)
	}
	own, err := f.st.CreateProject(f.ctx, &store.Project{OwnerEmail: "root@x.com", Name: "Root scratch"})
	if err != nil {
		t.Fatal(err)
	}
	w = get(own.ID, func(ctx context.Context) context.Context {
		return asUserRole(ctx, "root@x.com", store.RoleAdmin)
	})
	if w.Code != 200 {
		t.Errorf("admin who owns a personal project: status %d body %s", w.Code, w.Body.String())
	}
}
