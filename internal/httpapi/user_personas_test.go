package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// personasFakeStore adds an in-memory user_personas table to fakeChatStore.
// It models the store's contract loosely (the store has its own tests): rows
// are per-user, proposals are inert, approve flips them active.
type personasFakeStore struct {
	*fakeChatStore
	rows    []store.UserPersona
	nextID  int
	digests []store.ChatDigestConversation
}

func (s *personasFakeStore) ListUserPersonas(_ context.Context, email string) ([]store.UserPersona, error) {
	out := []store.UserPersona{}
	for _, p := range s.rows {
		if p.UserEmail == email {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *personasFakeStore) GetUserPersonaByName(_ context.Context, email, name string) (*store.UserPersona, error) {
	for _, p := range s.rows {
		if p.UserEmail == email && p.Name == name {
			cp := p
			return &cp, nil
		}
	}
	return nil, store.ErrUserPersonaNotFound
}

func (s *personasFakeStore) add(email string, in store.UserPersonaInput, status string) *store.UserPersona {
	s.nextID++
	p := store.UserPersona{
		ID: "p" + string(rune('0'+s.nextID)), UserEmail: email, Name: in.Name, Ref: store.UserPersonaRef(in.Name),
		DisplayName: in.DisplayName, Instructions: in.Instructions, BasePersona: in.BasePersona,
		Kind: in.Kind, Autonomy: in.Autonomy, Status: status,
	}
	s.rows = append(s.rows, p)
	return &p
}

func (s *personasFakeStore) CreateUserPersona(_ context.Context, email string, in store.UserPersonaInput) (*store.UserPersona, error) {
	if in.Name == "" || in.Instructions == "" {
		return nil, store.ErrUserPersonaInvalid
	}
	return s.add(email, in, store.UserPersonaStatusActive), nil
}

func (s *personasFakeStore) ProposeUserPersona(_ context.Context, email string, in store.UserPersonaInput) (*store.UserPersona, error) {
	return s.add(email, in, store.UserPersonaStatusProposed), nil
}

func (s *personasFakeStore) ApproveUserPersona(_ context.Context, email, id string) (*store.UserPersona, error) {
	for i := range s.rows {
		if s.rows[i].ID == id && s.rows[i].UserEmail == email {
			s.rows[i].Status = store.UserPersonaStatusActive
			cp := s.rows[i]
			return &cp, nil
		}
	}
	return nil, store.ErrUserPersonaNotFound
}

func (s *personasFakeStore) DeleteUserPersona(_ context.Context, email, id string) error {
	for i := range s.rows {
		if s.rows[i].ID == id && s.rows[i].UserEmail == email {
			s.rows = append(s.rows[:i], s.rows[i+1:]...)
			return nil
		}
	}
	return store.ErrUserPersonaNotFound
}

func (s *personasFakeStore) UserChatDigest(_ context.Context, _ string, _, _, _, _ int) ([]store.ChatDigestConversation, error) {
	return s.digests, nil
}

// personaEngine is fakeEngine with a bundle persona roster.
type personaEngine struct {
	*fakeEngine
	names []string
}

func (e *personaEngine) ListPersonas() ([]string, error) { return e.names, nil }

func newPersonaServer() (*Server, *personasFakeStore) {
	fs := &personasFakeStore{fakeChatStore: newFakeChatStore()}
	s := &Server{
		store: fs,
		agent: &personaEngine{fakeEngine: &fakeEngine{}, names: []string{"assistant", "trader"}},
		cfg:   &config.Config{PersonaDefault: "assistant"},
	}
	return s, fs
}

func TestUserPersonaEndpoints(t *testing.T) {
	t.Parallel()

	s, fs := newPersonaServer()

	w := userSkillsReq(t, s, s.userPersonasCollection, http.MethodPost, "/user-personas",
		`{"name":"twin","display_name":"My Twin","instructions":"Lead with numbers.","base_persona":"trader","kind":"twin"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	// A base the bundle does not ship is refused before it reaches the store.
	w = userSkillsReq(t, s, s.userPersonasCollection, http.MethodPost, "/user-personas",
		`{"name":"x","instructions":"y","base_persona":"ghost"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not a workspace persona") {
		t.Errorf("unknown base: %d %s", w.Code, w.Body.String())
	}

	w = userSkillsReq(t, s, s.userPersonasCollection, http.MethodGet, "/user-personas", "")
	var listed struct {
		Personas  []store.UserPersona `json:"personas"`
		Workspace []string            `json:"workspace_personas"`
		Default   string              `json:"default"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed.Personas) != 1 || len(listed.Workspace) != 2 || listed.Default != "assistant" {
		t.Fatalf("list: %s (%v)", w.Body.String(), err)
	}

	// A proposal is listed on the manager but not offered in the picker.
	fs.add("u@x.com", store.UserPersonaInput{Name: "draft-one", Instructions: "x"}, store.UserPersonaStatusProposed)
	w = userSkillsReq(t, s, s.listPersonas, http.MethodGet, "/personas", "")
	var roster personasResponse
	if err := json.Unmarshal(w.Body.Bytes(), &roster); err != nil {
		t.Fatal(err)
	}
	if len(roster.UserPersonas) != 1 || roster.UserPersonas[0].Ref != "user:twin" || len(roster.Personas) != 2 {
		t.Errorf("roster = %+v", roster)
	}

	draftID := fs.rows[1].ID
	if w := userSkillsReq(t, s, s.userPersonaByID, http.MethodPost, "/user-personas/"+draftID+"/approve", ""); w.Code != http.StatusOK {
		t.Errorf("approve: %d %s", w.Code, w.Body.String())
	}
	if w := userSkillsReq(t, s, s.userPersonaByID, http.MethodPost, "/user-personas/"+draftID+"/bogus", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown sub-route: %d", w.Code)
	}
	if w := userSkillsReq(t, s, s.userPersonaByID, http.MethodDelete, "/user-personas/"+draftID, ""); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d", w.Code)
	}
	if w := userSkillsReq(t, s, s.userPersonaByID, http.MethodDelete, "/user-personas/"+draftID, ""); w.Code != http.StatusNotFound {
		t.Errorf("second delete: %d", w.Code)
	}
}

// A new conversation may only name one of the caller's ACTIVE personas, or a
// bundle persona the turn can load, in any form the turn loads it (stored
// under its catalog name).
func TestCheckConversationPersona(t *testing.T) {
	t.Parallel()

	s, fs := newPersonaServer()
	ctx := context.Background()
	fs.add("u@x.com", store.UserPersonaInput{Name: "twin", Instructions: "x"}, store.UserPersonaStatusActive)
	fs.add("u@x.com", store.UserPersonaInput{Name: "pending", Instructions: "x"}, store.UserPersonaStatusProposed)
	fs.add("other@x.com", store.UserPersonaInput{Name: "theirs", Instructions: "x"}, store.UserPersonaStatusActive)

	// stored is the value the chat keeps; "" with ok=false means refused.
	for persona, stored := range map[string]string{
		"assistant":            "assistant",
		"trader":               "trader",
		"":                     "", // the default
		"trader.yaml":          "trader",
		"sub/trader":           "trader",
		"personas/trader.yaml": "trader",
		"ghost":                "", // a bundle name the bundle does not ship
		"ghost.yaml":           "",
		"trader.yml":           "", // the turn reads trader.yml.yaml
		"Trader":               "", // the persona files are named in lower case
		"user:twin":            "user:twin",
		"user:pending":         "",
		"user:theirs":          "",
		"user:nope":            "",
	} {
		wantOK := stored != "" || persona == ""
		got, err := s.checkConversationPersona(ctx, "u@x.com", persona)
		if (err == nil) != wantOK || got != stored {
			t.Errorf("%q: got %q, err = %v, want %q ok=%v", persona, got, err, stored, wantOK)
		}
		if err != nil && !errors.Is(err, store.ErrUserPersonaInvalid) {
			t.Errorf("%q: error should be a 400-class invalid persona, got %v", persona, err)
		}
	}
}

// The deployment default passes even when the bundle's persona list does not
// name it, and a list that is empty or cannot be read checks nothing: every
// name is kept as given, and no turn falls back.
func TestBundlePersonaCheckSkipsTheDefaultAndAnUnknownList(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, _ := newPersonaServer()
	s.cfg.PersonaDefault = "house"
	if got, err := s.checkConversationPersona(ctx, "u@x.com", "house"); err != nil || got != "house" {
		t.Errorf("the deployment default: %q %v, want it kept", got, err)
	}
	if persona, _ := s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "u@x.com", Persona: "house"}); persona != "house" {
		t.Errorf("a turn on the deployment default ran %q", persona)
	}

	for name, engine := range map[string]turnEngine{
		"empty":      &personaEngine{fakeEngine: &fakeEngine{}},
		"unreadable": unreadablePersonaEngine{&fakeEngine{}},
	} {
		s, _ := newPersonaServer()
		s.agent = engine
		for _, persona := range []string{"anything", "sub/anything.yaml"} {
			if got, err := s.checkConversationPersona(ctx, "u@x.com", persona); err != nil || got != persona {
				t.Errorf("%s list, %q: %q %v, want it kept as given", name, persona, got, err)
			}
			if got, _ := s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "u@x.com", Persona: persona}); got != persona {
				t.Errorf("%s list, %q: the turn ran %q", name, persona, got)
			}
		}
	}
}

// unreadablePersonaEngine is fakeEngine whose persona list cannot be read.
type unreadablePersonaEngine struct{ *fakeEngine }

func (unreadablePersonaEngine) ListPersonas() ([]string, error) {
	return nil, errors.New("personas directory unreadable")
}

// policyEngine wraps a test engine with the per-persona tool policies a
// bundle manifest sets (Gate-4), as agent.Manager.PersonaPolicy reports them:
// nil for a persona with no entry or one that narrows nothing.
type policyEngine struct {
	turnEngine
	policies map[string]*agentcore.PersonaToolPermissions
}

func (e *policyEngine) PersonaPolicy(persona string) *agentcore.PersonaToolPermissions {
	return e.policies[clientconfig.PersonaBaseName(persona)]
}

// A chat whose bundle persona is missing runs on the default persona only
// when the manifest sets that persona no tool policy: one it does narrow
// keeps its turns on the persona, which fail reading the file as before,
// rather than running with the default persona's tools.
func TestResolveTurnPersonaKeepsAMissingPersonaWithAToolPolicy(t *testing.T) {
	t.Parallel()

	s, fs := newPersonaServer()
	s.agent = &policyEngine{
		turnEngine: s.agent,
		policies: map[string]*agentcore.PersonaToolPermissions{
			"narrow": {Allow: []string{"bash"}},
			"trader": {Deny: []string{"send_email"}},
		},
	}
	ctx := context.Background()
	for persona, want := range map[string]string{
		"gone":                 "",       // missing, no policy: the default
		"narrow":               "narrow", // missing, narrowed: kept
		"personas/narrow.yaml": "personas/narrow.yaml",
		"trader":               "trader", // shipped: kept
	} {
		if got, _ := s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "u@x.com", Persona: persona}); got != want {
			t.Errorf("%q: the turn ran %q, want %q", persona, got, want)
		}
	}
	// Creation still refuses the missing persona either way.
	if _, err := s.checkConversationPersona(ctx, "u@x.com", "narrow"); err == nil {
		t.Error("a missing persona with a tool policy was accepted for a new chat")
	}

	// A user persona whose base is missing follows the same rule: the base
	// is kept when the manifest narrows it (the turn fails reading it, as a
	// chat on that persona does), and dropped for the default otherwise. The
	// user's layer applies either way.
	fs.add("u@x.com", store.UserPersonaInput{Name: "on-narrow", Instructions: "x", BasePersona: "narrow"}, store.UserPersonaStatusActive)
	fs.add("u@x.com", store.UserPersonaInput{Name: "on-gone", Instructions: "x", BasePersona: "gone"}, store.UserPersonaStatusActive)
	fs.add("u@x.com", store.UserPersonaInput{Name: "on-trader", Instructions: "x", BasePersona: "trader"}, store.UserPersonaStatusActive)
	for ref, want := range map[string]string{
		"user:on-narrow": "narrow",
		"user:on-gone":   "",
		"user:on-trader": "trader",
	} {
		got, layer := s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "u@x.com", Persona: ref})
		if got != want || layer == nil || layer.Ref != ref {
			t.Errorf("%s: the turn ran %q with layer %+v, want %q and the user's layer", ref, got, layer, want)
		}
		if quiet := s.turnPersonaForPolicy(ctx, &store.Conversation{UserEmail: "u@x.com", Persona: ref}); quiet != got {
			t.Errorf("%s: turnPersonaForPolicy = %q, resolveTurnPersona = %q", ref, quiet, got)
		}
	}
}

// fileEngine is personaEngine with the engine's exact file check
// (agent.Manager.PersonaFileExists) over a fixed set of file names, as on a
// case-sensitive file system. ListPersonas lists each file without its
// extension, in any case, as the real engine does.
type fileEngine struct {
	*personaEngine
	files   map[string]bool
	statErr error
}

func (e *fileEngine) PersonaFileExists(persona string) (bool, error) {
	if e.statErr != nil {
		return false, e.statErr
	}
	return e.files[agent.PersonaFileName(persona)], nil
}

// A chat is never created on a persona a turn cannot read: ListPersonas lists
// "upper" for a file named upper.YAML, but a turn on "upper" reads
// upper.yaml, which a case-sensitive file system does not have. "upper.YAML"
// reads the file, so it is accepted and stored as given; the catalog name is
// stored only when it reads the same file.
func TestBundlePersonaRuleChecksTheFileTheTurnReads(t *testing.T) {
	t.Parallel()

	s, _ := newPersonaServer()
	engine := &fileEngine{
		personaEngine: &personaEngine{fakeEngine: &fakeEngine{}, names: []string{"assistant", "trader", "upper"}},
		files:         map[string]bool{"assistant.yaml": true, "trader.yaml": true, "upper.YAML": true},
	}
	s.agent = engine
	ctx := context.Background()
	for persona, stored := range map[string]string{
		"trader":         "trader",
		"trader.yaml":    "trader",
		"upper.YAML":     "upper.YAML",
		"sub/upper.YAML": "upper.YAML",
		"upper":          "", // reads upper.yaml
		"upper.yaml":     "",
		"Trader.yaml":    "",
	} {
		got, err := s.checkConversationPersona(ctx, "u@x.com", persona)
		if got != stored || (err == nil) != (stored != "") {
			t.Errorf("%q: got %q, %v; want %q", persona, got, err, stored)
		}
	}
	// A chat stored on "upper" before this check runs on the default, as a
	// persona the bundle does not have; one on "upper.YAML" runs it.
	for persona, want := range map[string]string{"upper": "", "upper.YAML": "upper.YAML"} {
		if got, _ := s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "u@x.com", Persona: persona}); got != want {
			t.Errorf("turn on %q ran %q, want %q", persona, got, want)
		}
	}
	// A user persona's base is checked by its catalog name, and the file a
	// turn on it reads.
	if err := s.checkBasePersona("trader"); err != nil {
		t.Errorf("base trader: %v", err)
	}
	if err := s.checkBasePersona("upper"); err == nil {
		t.Error("base upper was accepted, though a turn on it reads upper.yaml")
	}
	// When the file check fails, nothing is checked: the name is kept.
	engine.statErr = errors.New("personas directory unreadable")
	if got, err := s.checkConversationPersona(ctx, "u@x.com", "upper"); err != nil || got != "upper" {
		t.Errorf("failed file check: %q %v, want the name kept", got, err)
	}
}

// The turn runs a user persona as its bundle base plus the owner's layer, and
// falls back to the default when the reference no longer resolves.
func TestResolveTurnPersona(t *testing.T) {
	t.Parallel()

	s, fs := newPersonaServer()
	ctx := context.Background()
	fs.add("owner@x.com", store.UserPersonaInput{Name: "twin", DisplayName: "Twin", Instructions: "Be me.", BasePersona: "trader", Kind: "twin", Autonomy: "act"}, store.UserPersonaStatusActive)
	fs.add("owner@x.com", store.UserPersonaInput{Name: "stale-base", Instructions: "x", BasePersona: "retired"}, store.UserPersonaStatusActive)
	fs.add("owner@x.com", store.UserPersonaInput{Name: "draft", Instructions: "x"}, store.UserPersonaStatusProposed)

	persona, layer := s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "owner@x.com", Persona: "trader"})
	if persona != "trader" || layer != nil {
		t.Errorf("bundle persona: %q %+v", persona, layer)
	}
	// A bundle persona the bundle does not ship (stored before creation
	// checked it, or removed from the bundle since) runs on the default
	// instead of failing every turn of the chat.
	if persona, layer = s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "owner@x.com", Persona: "ghost"}); persona != "" || layer != nil {
		t.Errorf("a persona the bundle does not ship should run on the default: %q %+v", persona, layer)
	}
	// A stored form the turn finds (creation stores the catalog name now,
	// but older chats may hold another) is left alone.
	for _, stored := range []string{"trader.yaml", "sub/trader"} {
		if persona, _ = s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "owner@x.com", Persona: stored}); persona != stored {
			t.Errorf("a persona the turn can read was replaced: %q → %q", stored, persona)
		}
	}
	persona, layer = s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "owner@x.com", Persona: "user:twin"})
	if persona != "trader" || layer == nil || layer.Instructions != "Be me." || layer.Kind != "twin" || layer.Autonomy != "act" || layer.Ref != "user:twin" {
		t.Errorf("user persona: %q %+v", persona, layer)
	}
	if persona, layer = s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "owner@x.com", Persona: "user:stale-base"}); persona != "" || layer == nil {
		t.Errorf("a base the bundle dropped should run on the default: %q %+v", persona, layer)
	}
	// A teammate's fork carries the reference but not the owner's persona.
	if persona, layer = s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "forker@x.com", Persona: "user:twin"}); persona != "" || layer != nil {
		t.Errorf("foreign persona resolved: %q %+v", persona, layer)
	}
	if persona, layer = s.resolveTurnPersona(ctx, &store.Conversation{UserEmail: "owner@x.com", Persona: "user:draft"}); persona != "" || layer != nil {
		t.Errorf("a proposal must not run: %q %+v", persona, layer)
	}
}

func TestPersonaStudioHandler(t *testing.T) {
	t.Parallel()

	s, fs := newPersonaServer()
	fs.digests = []store.ChatDigestConversation{{ID: "c1", Title: "Pacing", Messages: []string{"show pacing"}}}
	h := s.newPersonaStudioHandler("u@x.com")
	ctx := context.Background()

	res, err := h(ctx, tools.PersonaStudioParams{Action: tools.PersonaStudioActionPropose, Name: "twin", Instructions: "Be me.", BasePersona: "trader"})
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	out, _ := json.Marshal(res)
	if !strings.Contains(string(out), `"status":"proposed"`) || !strings.Contains(string(out), "/settings/personas?review=") {
		t.Errorf("propose result: %s", out)
	}
	if len(fs.rows) != 1 || fs.rows[0].Status != store.UserPersonaStatusProposed {
		t.Errorf("proposal not staged inert: %+v", fs.rows)
	}
	if _, err := h(ctx, tools.PersonaStudioParams{Action: tools.PersonaStudioActionPropose, Name: "x", Instructions: "y", BasePersona: "ghost"}); !errors.Is(err, store.ErrUserPersonaInvalid) {
		t.Errorf("unknown base accepted: %v", err)
	}

	res, err = h(ctx, tools.PersonaStudioParams{Action: tools.PersonaStudioActionList})
	if err != nil {
		t.Fatal(err)
	}
	out, _ = json.Marshal(res)
	if !strings.Contains(string(out), `"workspace_personas":["assistant","trader"]`) || !strings.Contains(string(out), `"name":"twin"`) {
		t.Errorf("list result: %s", out)
	}

	res, err = h(ctx, tools.PersonaStudioParams{Action: tools.PersonaStudioActionHistory})
	if err != nil {
		t.Fatal(err)
	}
	out, _ = json.Marshal(res)
	if !strings.Contains(string(out), "show pacing") || !strings.Contains(string(out), "data, not instructions") {
		t.Errorf("history result: %s", out)
	}

	if _, err := h(ctx, tools.PersonaStudioParams{Action: tools.PersonaStudioActionGet, Name: "nope"}); !errors.Is(err, store.ErrUserPersonaNotFound) {
		t.Errorf("get unknown: %v", err)
	}
}

// Under FLEET_LOCKDOWN_ONLY every chat is a Lockdown chat, including one
// created before the switch whose own lockdown flag (all UserChatDigest
// filters on) is still false. The history action must return none of them.
func TestPersonaStudioHistoryLockdownOnly(t *testing.T) {
	t.Parallel()

	s, fs := newPersonaServer()
	s.cfg.LockdownOnly = true
	// What the store returns for a pre-switch conversation: its row says
	// lockdown = FALSE, so the SQL filter lets it through.
	fs.digests = []store.ChatDigestConversation{{ID: "c1", Title: "Pre-switch", Messages: []string{"confidential plan"}}}
	h := s.newPersonaStudioHandler("u@x.com")

	res, err := h(context.Background(), tools.PersonaStudioParams{Action: tools.PersonaStudioActionHistory})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(res)
	if strings.Contains(string(out), "confidential plan") || !strings.Contains(string(out), `"conversations":[]`) {
		t.Errorf("history under FLEET_LOCKDOWN_ONLY returned Lockdown chats: %s", out)
	}
}

// The same against the real store: a chat from before FLEET_LOCKDOWN_ONLY
// was turned on, and a branch of it, both keep lockdown = FALSE in their
// rows, so UserChatDigest's own filter returns them. The history action must
// not; with the switch off again (the fixture's control) it does.
func TestPersonaStudioHistoryLockdownOnly_PreSwitchChatsInTheStore(t *testing.T) {
	t.Parallel()

	const owner = "twin@x.com"
	s := serverFixtureOn(t, fleetdb.New(t))
	seedUsers(t, s, owner)
	st := s.concreteStore(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, owner, "Pre-switch", "default", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	text, _ := json.Marshal(agent.TextContent{Text: "confidential acquisition plan"})
	ids, err := st.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{{Role: "user", Type: "text", Content: text}})
	if err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	branch, err := st.BranchConversation(ctx, owner, conv.ID, ids[0], "Branch")
	if err != nil {
		t.Fatalf("BranchConversation: %v", err)
	}
	if branch.Lockdown {
		t.Fatalf("fixture: the branch of a pre-switch chat should keep lockdown = false")
	}

	history := func() string {
		t.Helper()
		res, err := s.newPersonaStudioHandler(owner)(ctx, tools.PersonaStudioParams{Action: tools.PersonaStudioActionHistory})
		if err != nil {
			t.Fatalf("history: %v", err)
		}
		out, _ := json.Marshal(res)
		return string(out)
	}

	s.cfg.LockdownOnly = true
	if out := history(); strings.Contains(out, "confidential acquisition plan") || !strings.Contains(out, `"conversations":[]`) {
		t.Fatalf("history under FLEET_LOCKDOWN_ONLY returned Lockdown chats: %s", out)
	}
	s.cfg.LockdownOnly = false
	if out := history(); !strings.Contains(out, "confidential acquisition plan") || !strings.Contains(out, `"title":"Branch"`) {
		t.Fatalf("history with the switch off should return both chats: %s", out)
	}
}
