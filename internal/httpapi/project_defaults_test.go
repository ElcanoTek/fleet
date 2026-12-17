package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
)

// rosterEngine is catalogEngine with a bundle persona roster, as the real
// engine lists it from the bundle's personas directory.
type rosterEngine struct {
	catalogEngine
	personas []string
}

func (e *rosterEngine) ListPersonas() ([]string, error) { return e.personas, nil }

func newRosterEngine() *rosterEngine {
	return &rosterEngine{
		catalogEngine: catalogEngine{catalog: []agent.OptionalServerInfo{
			{Name: "image_generation"},
			{Name: "Pages", EnabledByDefault: true},
		}},
		personas: []string{"generic", "trader"},
	}
}

func decodeProject(t *testing.T, body []byte) store.Project {
	t.Helper()
	var p store.Project
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("decode project: %v (%s)", err, body)
	}
	return p
}

// A project's default persona and connectors are held to the rules a chat's
// own follow when the owner saves them (POST and PATCH): an unknown persona or
// connector is a 400 and nothing is saved; a persona is stored under its
// catalog name, connector names as the Tools picker stores them. Any model is
// kept: a chat's model is not checked against a catalog either.
func TestProjectDefaultsAreCheckedWhenSaved(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	srv.agent = newRosterEngine()
	const owner = "owner@x.com"
	seedUsers(t, srv, owner)
	st := srv.concreteStore(t)
	ctx := context.Background()
	if _, err := st.CreateUserPersona(ctx, owner, store.UserPersonaInput{Name: "twin", Instructions: "Be me."}); err != nil {
		t.Fatalf("CreateUserPersona: %v", err)
	}
	h := srv.Routes()

	for _, tc := range []struct {
		persona, want string
	}{
		{"no-such-persona", `persona "no-such-persona" is not a workspace persona`},
		{"user:nope", `persona "nope" not found`},
	} {
		w := do(t, h, http.MethodPost, "/projects", map[string]any{"name": "Refused", "default_persona": tc.persona}, owner)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("POST default_persona %q: %d %s, want 400 %q", tc.persona, w.Code, w.Body.String(), tc.want)
		}
	}
	w := do(t, h, http.MethodPost, "/projects", map[string]any{"name": "Refused", "mcp_servers": []string{"pages", " NOPE ", "no_such_server"}}, owner)
	if want := `unknown connectors in mcp_servers: "no_such_server", "nope"`; w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
		t.Errorf("POST unknown connectors: %d %s, want 400 %q", w.Code, w.Body.String(), want)
	}
	if list, err := st.ListProjectsForUser(ctx, owner, ""); err != nil || len(list) != 0 {
		t.Fatalf("a refused project was saved: %+v (%v)", list, err)
	}

	w = do(t, h, http.MethodPost, "/projects", map[string]any{
		"name":            "Kept",
		"default_persona": " personas/trader.yaml ",
		"default_model":   " vendor/any-model ",
		"mcp_servers":     []string{"IMAGE_GENERATION", " pages ", "image_generation"},
	}, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("POST valid defaults: %d %s", w.Code, w.Body.String())
	}
	p := decodeProject(t, w.Body.Bytes())
	if p.DefaultPersona != "trader" || p.DefaultModel != "vendor/any-model" || strings.Join(p.MCPServers, ",") != "image_generation,pages" {
		t.Fatalf("saved defaults = %q %q %v, want trader, vendor/any-model, [image_generation pages]", p.DefaultPersona, p.DefaultModel, p.MCPServers)
	}
	if w := do(t, h, http.MethodPost, "/projects", map[string]any{"name": "Twin", "default_persona": "user:twin"}, owner); w.Code != http.StatusOK {
		t.Errorf("the owner's own active persona: %d %s", w.Code, w.Body.String())
	}

	path := "/projects/" + p.ID
	if w := do(t, h, http.MethodPatch, path, map[string]any{"default_persona": "ghost"}, owner); w.Code != http.StatusBadRequest {
		t.Errorf("PATCH unknown persona: %d %s, want 400", w.Code, w.Body.String())
	}
	if got, _ := st.GetProject(ctx, p.ID); got == nil || got.DefaultPersona != "trader" {
		t.Fatalf("a refused PATCH changed the project: %+v", got)
	}
	if w := do(t, h, http.MethodPatch, path, map[string]any{"mcp_servers": []string{"PAGES", "nope"}}, owner); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"nope"`) {
		t.Errorf("PATCH an unknown connector: %d %s, want 400 naming it", w.Code, w.Body.String())
	}
	w = do(t, h, http.MethodPatch, path, map[string]any{"mcp_servers": []string{"PAGES", "pages"}, "default_persona": ""}, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH connectors: %d %s", w.Code, w.Body.String())
	}
	if p := decodeProject(t, w.Body.Bytes()); strings.Join(p.MCPServers, ",") != "pages" || p.DefaultPersona != "" {
		t.Errorf("PATCH saved %v %q, want [pages] and a cleared persona", p.MCPServers, p.DefaultPersona)
	}

	// A project saved with a value the checks refuse (before they existed)
	// can still be edited otherwise: only the fields a request sends are
	// checked.
	stale := "ghost"
	if _, err := st.UpdateProject(ctx, owner, p.ID, store.ProjectPatch{DefaultPersona: &stale}); err != nil {
		t.Fatalf("seed a stale default: %v", err)
	}
	if w := do(t, h, http.MethodPatch, path, map[string]any{"name": "Renamed"}, owner); w.Code != http.StatusOK {
		t.Errorf("renaming a project holding a stale default: %d %s", w.Code, w.Body.String())
	}
	// A PATCH that does not send mcp_servers leaves the saved list alone.
	if got, err := st.GetProject(ctx, p.ID); err != nil || got == nil || got.Name != "Renamed" || strings.Join(got.MCPServers, ",") != "pages" {
		t.Errorf("after a PATCH without mcp_servers: %+v (%v), want the list [pages] kept", got, err)
	}
	// A list of blank names is refused, not saved as "no list".
	if w := do(t, h, http.MethodPatch, path, map[string]any{"mcp_servers": []string{"  "}}, owner); w.Code != http.StatusBadRequest {
		t.Errorf("PATCH blank connector names: %d %s, want 400", w.Code, w.Body.String())
	}
	if got, _ := st.GetProject(ctx, p.ID); got == nil || strings.Join(got.MCPServers, ",") != "pages" {
		t.Errorf("a refused PATCH changed the connectors: %+v", got)
	}
}

// Where every chat is a lockdown chat, a default model the lockdown allow-list
// refuses would refuse every chat in the project, so saving it is refused, as
// a chat's own model is.
func TestProjectDefaultModelUnderLockdownOnly(t *testing.T) {
	t.Parallel()

	srv := serverFixture(t)
	srv.agent = newRosterEngine()
	srv.cfg.LockdownOnly = true
	srv.cfg.LockdownAllowedModels = []string{"anthropic/*"}
	const owner = "owner@x.com"
	seedUsers(t, srv, owner)
	h := srv.Routes()

	w := do(t, h, http.MethodPost, "/projects", map[string]any{"name": "Sealed", "default_model": "openai/gpt-5"}, owner)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "model not allowed in lockdown mode") {
		t.Errorf("a model the allow-list refuses: %d %s, want 400", w.Code, w.Body.String())
	}
	w = do(t, h, http.MethodPost, "/projects", map[string]any{"name": "Sealed", "default_model": "anthropic/claude-opus-5"}, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("an allowed model: %d %s", w.Code, w.Body.String())
	}
	p := decodeProject(t, w.Body.Bytes())
	if w := do(t, h, http.MethodPatch, "/projects/"+p.ID, map[string]any{"default_model": "openai/gpt-5"}, owner); w.Code != http.StatusBadRequest {
		t.Errorf("PATCH a model the allow-list refuses: %d %s, want 400", w.Code, w.Body.String())
	}
}

// remoteListErrStore is memRemoteMCPStore whose list of the caller's own
// hosted connections cannot be read.
type remoteListErrStore struct{ *memRemoteMCPStore }

func (remoteListErrStore) ListRemoteMCPServers(context.Context, string) ([]store.RemoteMCPServer, error) {
	return nil, errors.New("remote servers unreadable")
}

// A project's connectors may name the owner's hosted connections. When the
// lookup of those succeeds, any other name is refused, naming it. When it
// fails, a name outside what did resolve cannot be told from one of them:
// nothing is saved and the answer is a 503 to try again, unless every name
// resolved without that lookup. A blank name is refused like an unknown one,
// rather than a list of blanks turning into "no list".
func TestProjectConnectorsWhenTheHostedLookupFails(t *testing.T) {
	t.Parallel()

	const owner = "owner@x.com"
	mem := newMemRemoteMCPStore()
	if _, err := mem.CreateRemoteMCPServer(context.Background(), store.RemoteMCPServerInput{UserEmail: owner, Name: "GitHub"}); err != nil {
		t.Fatal(err)
	}
	check := func(ts remotemcp.TokenStore, names []string) (*httptest.ResponseRecorder, []string, bool) {
		t.Helper()
		s := &Server{
			agent:     newRosterEngine(),
			cfg:       &config.Config{PersonaDefault: "generic"},
			remoteMCP: remotemcp.NewService(ts, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"}),
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/projects", nil)
		req := projectRequest{MCPServers: names}
		ok := s.checkProjectDefaults(w, r, owner, &req)
		return w, req.MCPServers, ok
	}
	failing := remoteListErrStore{mem}

	if w, got, ok := check(mem, []string{"GitHub", " PAGES ", "pages"}); !ok || strings.Join(got, ",") != "github,pages" {
		t.Errorf("a hosted and a bundled connector: ok=%v %v (%s), want [github pages]", ok, got, w.Body.String())
	}
	if w, _, ok := check(mem, []string{"github", "nope"}); ok || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"nope"`) {
		t.Errorf("an unknown connector: ok=%v %d %s, want 400 naming it", ok, w.Code, w.Body.String())
	}
	for _, names := range [][]string{{"GitHub", "Pages"}, {"nope"}} {
		if w, _, ok := check(failing, names); ok || w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "could not be checked") {
			t.Errorf("hosted lookup failed, %v: ok=%v %d %s, want 503", names, ok, w.Code, w.Body.String())
		}
	}
	if w, got, ok := check(failing, []string{"Pages", "image_generation", "pages"}); !ok || strings.Join(got, ",") != "image_generation,pages" {
		t.Errorf("hosted lookup failed, bundled names only: ok=%v %v (%s), want them saved", ok, got, w.Body.String())
	}
	for _, names := range [][]string{{"  "}, {""}, {"pages", " "}} {
		for _, ts := range []remotemcp.TokenStore{mem, failing} {
			if w, _, ok := check(ts, names); ok || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `unknown connectors in mcp_servers: ""`) {
				t.Errorf("blank name %q: ok=%v %d %s, want 400", names, ok, w.Code, w.Body.String())
			}
		}
	}
	if w, got, ok := check(mem, []string{}); !ok || got == nil || len(got) != 0 {
		t.Errorf("an empty list: ok=%v %v (%s), want it saved as no list", ok, got, w.Body.String())
	}

	unknown := make([]string, 0, maxNamedUnknownConnectors+3)
	for i := range maxNamedUnknownConnectors + 3 {
		unknown = append(unknown, fmt.Sprintf("x%02d", i))
	}
	w, _, _ := check(mem, unknown)
	if body := w.Body.String(); w.Code != http.StatusBadRequest || !strings.Contains(body, `"x04", …`) || strings.Contains(body, "x05") {
		t.Errorf("many unknown connectors: %d %s, want the first %d named", w.Code, body, maxNamedUnknownConnectors)
	}
}

// A new project chat keeps only the curated names its creator can switch on.
// When the lookup of the creator's hosted connections fails, it keeps the
// project's list as saved instead, so those connections are not lost from
// the chat for good: each turn uses only the names its caller can switch on
// (effectiveOptionalMCPServersForCaller).
func TestProjectChatConnectorsWhenTheHostedLookupFails(t *testing.T) {
	t.Parallel()

	const user = "u@x.com"
	mem := newMemRemoteMCPStore()
	if _, err := mem.CreateRemoteMCPServer(context.Background(), store.RemoteMCPServerInput{UserEmail: user, Name: "GitHub"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		ts   remotemcp.TokenStore
		want string
	}{
		{"lookup works", mem, "github,image_generation"},
		{"lookup fails", remoteListErrStore{mem}, "github,image_generation,nope"},
	} {
		fs := &prefsFakeStore{
			fakeChatStore: newFakeChatStore(),
			projects: map[string]*store.Project{"proj": {
				ID: "proj", OwnerEmail: user, Name: "Hosted",
				MCPServers: []string{"github", "image_generation", "nope"},
			}},
		}
		srv := newDefaultChatServer(t, newRosterEngine(), fs)
		srv.remoteMCP = remotemcp.NewService(tc.ts, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})
		w := do(t, srv.Routes(), http.MethodPost, "/conversations", map[string]any{"project_id": "proj"}, user)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: POST /conversations: %d %s", tc.name, w.Code, w.Body.String())
		}
		var conv store.Conversation
		if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(conv.OptionalMCPServersEnabled, ","); got != tc.want {
			t.Errorf("%s: chat connectors = %s, want %s", tc.name, got, tc.want)
		}
		// A turn with the lookup working uses only what the caller can
		// switch on.
		srv.remoteMCP = remotemcp.NewService(mem, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})
		if got := strings.Join(srv.effectiveOptionalMCPServersForCaller(context.Background(), user, &conv), ","); got != "github,image_generation" {
			t.Errorf("%s: a turn's connectors = %s, want github,image_generation", tc.name, got)
		}
	}
}

// A project already holding a default that does not apply to a new chat —
// a persona the bundle does not ship, a user: persona the creator cannot run,
// connector names no catalog spells that way, a model a lockdown chat may not
// use — gets the normal default for it instead of a chat that fails.
func TestProjectChatSkipsDefaultsThatDoNotApply(t *testing.T) {
	t.Parallel()

	fs := &prefsFakeStore{
		fakeChatStore: newFakeChatStore(),
		projects: map[string]*store.Project{
			"proj-stale": {
				ID: "proj-stale", OwnerEmail: "u@x.com", Name: "Stale",
				DefaultPersona: "no-such-persona",
				MCPServers:     []string{"IMAGE_GENERATION", "no_such_server"},
			},
			"proj-unknown-connectors": {
				ID: "proj-unknown-connectors", OwnerEmail: "u@x.com", Name: "Unknown connectors",
				DefaultPersona: "user:gone",
				MCPServers:     []string{"no_such_server"},
			},
			"proj-model": {
				ID: "proj-model", OwnerEmail: "u@x.com", Name: "Model",
				DefaultPersona: "trader",
				DefaultModel:   "openai/gpt-5",
			},
			"proj-narrow": {
				ID: "proj-narrow", OwnerEmail: "u@x.com", Name: "Narrow",
				DefaultPersona: "narrow",
			},
		},
	}
	srv := newDefaultChatServer(t, &policyEngine{
		turnEngine: newRosterEngine(),
		policies:   map[string]*agentcore.PersonaToolPermissions{"narrow": {Allow: []string{"bash"}}},
	}, fs)
	srv.cfg.SandboxImage = "fleet-sandbox:test"
	srv.cfg.LockdownAllowedModels = []string{"anthropic/*"}
	h := srv.Routes()

	create := func(body map[string]any) store.Conversation {
		t.Helper()
		w := do(t, h, http.MethodPost, "/conversations", body, "u@x.com")
		if w.Code != http.StatusOK {
			t.Fatalf("POST /conversations %v: %d %s", body, w.Code, w.Body.String())
		}
		var conv store.Conversation
		if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil {
			t.Fatalf("decode conversation: %v", err)
		}
		return conv
	}

	conv := create(map[string]any{"project_id": "proj-stale"})
	if conv.Persona != "generic" || strings.Join(conv.OptionalMCPServersEnabled, ",") != "image_generation" {
		t.Errorf("stale project chat = persona %q connectors %v, want generic and [image_generation]", conv.Persona, conv.OptionalMCPServersEnabled)
	}
	// Nothing in the curated list is a connector: the list still replaces
	// the caller's default-on connectors, so the chat starts with none.
	conv = create(map[string]any{"project_id": "proj-unknown-connectors"})
	if conv.Persona != "generic" || len(conv.OptionalMCPServersEnabled) != 0 {
		t.Errorf("unknown-connector project chat = persona %q connectors %v, want generic and none", conv.Persona, conv.OptionalMCPServersEnabled)
	}
	// A project with no list gives the chat the caller's default-on ones.
	conv = create(map[string]any{"project_id": "proj-model"})
	if strings.Join(conv.OptionalMCPServersEnabled, ",") != "pages" {
		t.Errorf("no-list project chat connectors = %v, want the default-on [pages]", conv.OptionalMCPServersEnabled)
	}
	// A missing default persona the manifest sets a tool policy for is kept,
	// as before, rather than giving the chat the default persona's tools.
	conv = create(map[string]any{"project_id": "proj-narrow"})
	if conv.Persona != "narrow" {
		t.Errorf("narrowed missing persona project chat = persona %q, want narrow kept", conv.Persona)
	}
	// A valid default still applies.
	conv = create(map[string]any{"project_id": "proj-model"})
	if conv.Persona != "trader" || conv.Model != "openai/gpt-5" {
		t.Errorf("project chat = persona %q model %q, want the project's trader and openai/gpt-5", conv.Persona, conv.Model)
	}
	// A lockdown chat skips a default model the allow-list refuses and starts
	// on the lockdown default (no model stored), where it used to be refused.
	conv = create(map[string]any{"project_id": "proj-model", "lockdown": true})
	if !conv.Lockdown || conv.Model != "" || conv.Persona != "trader" {
		t.Errorf("lockdown project chat = lockdown %v model %q persona %q, want a lockdown chat on the lockdown default as trader", conv.Lockdown, conv.Model, conv.Persona)
	}
}

// A new chat cannot name a bundle persona the bundle does not ship: POST
// /conversations, a first POST /chat, and the persona a first message sets on
// an empty chat all refuse it (400) instead of storing a persona every turn
// then fails on. A persona the bundle ships, and the default, still pass.
func TestNewChatRefusesAPersonaTheBundleDoesNotShip(t *testing.T) {
	t.Parallel()

	st := newFakeChatStore()
	srv := newDefaultChatServer(t, newRosterEngine(), st)
	h := srv.Routes()

	w := do(t, h, http.MethodPost, "/conversations", map[string]any{"persona": "no-such-persona"}, "u@x.com")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "is not a workspace persona") {
		t.Errorf("POST /conversations: %d %s, want 400", w.Code, w.Body.String())
	}
	w = postChatRequest(t, srv, map[string]any{"message": "hi", "persona": "no-such-persona"})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "is not a workspace persona") {
		t.Errorf("POST /chat: %d %s, want 400", w.Code, w.Body.String())
	}
	st.mu.Lock()
	created := st.created
	st.mu.Unlock()
	if created != 0 {
		t.Fatalf("a refused persona created %d chats", created)
	}

	if w := do(t, h, http.MethodPost, "/conversations", map[string]any{"persona": "trader"}, "u@x.com"); w.Code != http.StatusOK {
		t.Fatalf("a shipped persona: %d %s", w.Code, w.Body.String())
	}
	w = postChatRequest(t, srv, map[string]any{"message": "hi", "persona": "no-such-persona", "conversation_id": "conv-1"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("first message setting an unknown persona: %d %s, want 400", w.Code, w.Body.String())
	}
	if got, _ := st.Get(context.Background(), "u@x.com", "conv-1"); got == nil || got.Persona != "trader" {
		t.Errorf("persona after a refused first message = %+v, want trader", got)
	}
}

// A new chat may name a bundle persona in any form the turn loads (a .yaml
// suffix, a directory prefix — docs/AGENT-RUNTIME.md), as `fleet chat
// --persona`, API clients and the /chat?persona= link may send it; the chat
// stores the persona's catalog name.
func TestNewChatAcceptsEveryFormTheTurnLoads(t *testing.T) {
	t.Parallel()

	engine := newRosterEngine()
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, engine, st)
	h := srv.Routes()

	w := do(t, h, http.MethodPost, "/conversations", map[string]any{"persona": "personas/trader.yaml"}, "u@x.com")
	if w.Code != http.StatusOK {
		t.Fatalf("POST /conversations: %d %s", w.Code, w.Body.String())
	}
	var conv store.Conversation
	if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil || conv.Persona != "trader" {
		t.Errorf("POST /conversations stored persona %q (%v), want trader", conv.Persona, err)
	}

	if w := postChatRequest(t, srv, map[string]any{"message": "hi", "persona": "trader.yaml"}); w.Code != http.StatusOK {
		t.Fatalf("POST /chat: %d %s", w.Code, w.Body.String())
	}
	engine.mu.Lock()
	ran := engine.lastPersona
	engine.mu.Unlock()
	if ran != "trader" {
		t.Errorf("first POST /chat ran persona %q, want trader", ran)
	}

	// The persona a first message sets on an empty chat.
	w = do(t, h, http.MethodPost, "/conversations", map[string]any{}, "u@x.com")
	if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil || conv.Persona != "generic" {
		t.Fatalf("an empty chat: %s (%v)", w.Body.String(), err)
	}
	if w := postChatRequest(t, srv, map[string]any{"message": "hi", "persona": "sub/trader", "conversation_id": conv.ID}); w.Code != http.StatusOK {
		t.Fatalf("first message with a persona: %d %s", w.Code, w.Body.String())
	}
	if got, _ := st.Get(context.Background(), "u@x.com", conv.ID); got == nil || got.Persona != "trader" {
		t.Errorf("persona set by the first message = %+v, want trader", got)
	}
}

// sseFrames returns the data of every frame of one event in an SSE body.
func sseFrames(t *testing.T, body, event string) []map[string]any {
	t.Helper()
	var frames []map[string]any
	for _, block := range strings.Split(body, "\n\n") {
		var name, data string
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				data = v
			}
		}
		if name != event {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatalf("decode %s frame %q: %v", event, data, err)
		}
		frames = append(frames, m)
	}
	return frames
}

// A chat that already holds a bundle persona the bundle does not ship (made
// before creation checked it, or the persona was removed from the bundle)
// runs its turns on the default persona instead of failing each one, and its
// turn.started frame names the persona that runs; the conversation frame
// still names the chat's setting. A missing persona the manifest sets a tool
// policy for is not replaced: its turn runs on it, which fails reading the
// file, as before.
func TestTurnOnAPersonaTheBundleDoesNotShipRunsTheDefault(t *testing.T) {
	t.Parallel()

	roster := newRosterEngine()
	engine := &policyEngine{
		turnEngine: roster,
		policies:   map[string]*agentcore.PersonaToolPermissions{"narrow": {Allow: []string{"bash"}}},
	}
	st := newFakeChatStore()
	st.convs["conv-stale"] = &store.Conversation{ID: "conv-stale", UserEmail: "u@x.com", Title: "Stale", Persona: "no-such-persona", Model: "anthropic/claude-opus-4.8"}
	st.convs["conv-narrow"] = &store.Conversation{ID: "conv-narrow", UserEmail: "u@x.com", Title: "Narrow", Persona: "narrow", Model: "anthropic/claude-opus-4.8"}
	srv := newDefaultChatServer(t, engine, st)

	for _, tc := range []struct {
		conv, ran, started string
	}{
		{"conv-stale", "", "generic"},
		{"conv-narrow", "narrow", "narrow"},
	} {
		w := postChatRequest(t, srv, map[string]any{"message": "hello", "conversation_id": tc.conv})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "event: turn.completed") {
			t.Fatalf("%s turn: %d %s", tc.conv, w.Code, w.Body.String())
		}
		roster.mu.Lock()
		persona := roster.lastPersona
		roster.mu.Unlock()
		if persona != tc.ran {
			t.Errorf("%s: the turn ran persona %q, want %q", tc.conv, persona, tc.ran)
		}
		stored := st.convs[tc.conv].Persona
		if frames := sseFrames(t, w.Body.String(), "conversation"); len(frames) == 0 || frames[0]["persona"] != stored {
			t.Errorf("%s: conversation frames %v, want persona %q", tc.conv, frames, stored)
		}
		if frames := sseFrames(t, w.Body.String(), "turn.started"); len(frames) == 0 || frames[0]["persona"] != tc.started {
			t.Errorf("%s: turn.started frames %v, want persona %q", tc.conv, frames, tc.started)
		}
	}
}

// turnEventsStore is fakeChatStore that keeps the turn events it persists.
type turnEventsStore struct {
	*fakeChatStore
	evMu   sync.Mutex
	events []store.TurnEvent
}

func (s *turnEventsStore) InsertTurnEvents(ctx context.Context, events []store.TurnEvent) error {
	s.evMu.Lock()
	s.events = append(s.events, events...)
	s.evMu.Unlock()
	return s.fakeChatStore.InsertTurnEvents(ctx, events)
}

// A turn a webhook starts names the persona that runs in its turn.started
// frame too: the "gh" trigger's code-reviewer is not one this bundle ships,
// so the turn runs on the default persona, and the conversation frame names
// the stored one.
func TestWebhookTurnStartedNamesThePersonaThatRuns(t *testing.T) {
	engine := newRosterEngine()
	st := &turnEventsStore{fakeChatStore: newFakeChatStore()}
	srv := newWebhookServer(t, engine, st)

	body := []byte(`{"title":"Fix the widget"}`)
	w := postWebhook(t, srv, "gh", body, map[string]string{"X-Hub-Signature-256": hmacSig("hmac-signing-secret", body)})
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202: %s", w.Code, w.Body.String())
	}
	frames := map[string]map[string]any{}
	eventually(t, func() bool {
		st.evMu.Lock()
		defer st.evMu.Unlock()
		// The first of each: the engine emits a turn.started of its own.
		for _, ev := range st.events {
			if (ev.Name != "turn.started" && ev.Name != "conversation") || frames[ev.Name] != nil {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal(ev.Data, &m); err == nil {
				frames[ev.Name] = m
			}
		}
		return frames["turn.started"] != nil && frames["conversation"] != nil
	}, "the webhook turn persisted no turn.started and conversation frames")
	if got := frames["turn.started"]["persona"]; got != "generic" || frames["turn.started"]["turn_id"] == nil {
		t.Errorf("turn.started persona = %v, want the default generic", got)
	}
	if got := frames["conversation"]["persona"]; got != "code-reviewer" {
		t.Errorf("conversation persona = %v, want the stored code-reviewer", got)
	}
	eventually(t, func() bool {
		engine.mu.Lock()
		defer engine.mu.Unlock()
		return engine.turns == 1
	}, "webhook turn never ran")
	engine.mu.Lock()
	ran := engine.lastPersona
	engine.mu.Unlock()
	if ran != "" {
		t.Errorf("the webhook turn ran persona %q, want the default (\"\")", ran)
	}
}
