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

// manageFixture is a server with one account and an engine that answers the
// clean-up call.
func manageFixture(t *testing.T) (*Server, *fakeTurnEngine) {
	t.Helper()
	s, eng := serverFixture(t), &fakeTurnEngine{}
	s.agent = eng
	seedUsers(t, s, "u@x.com", "other@x.com")
	return s, eng
}

func saveMemory(t *testing.T, s *Server, user, content, kind string) *store.Memory {
	t.Helper()
	m, err := s.store.CreateMemory(context.Background(), user, content, "manual", kind)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// answer checks the status and decodes the body.
func answer[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var out T
	if w.Code != status {
		t.Fatalf("status %d (%s), want %d", w.Code, w.Body.String(), status)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v in %s", err, w.Body.String())
	}
	return out
}

func TestMemoryPrefsEndpoint(t *testing.T) {
	t.Parallel()
	s, _ := manageFixture(t)
	h := s.Routes()
	check := func(w *httptest.ResponseRecorder, suggest, save bool) {
		t.Helper()
		if got := answer[store.UserMemoryPrefs](t, w, http.StatusOK); got.AutoSuggest != suggest || got.AutoSavePreferences != save {
			t.Errorf("prefs %+v, want suggest=%t save=%t", got, suggest, save)
		}
	}
	check(do(t, h, http.MethodGet, "/memories/prefs", nil, "u@x.com"), true, true)
	check(do(t, h, http.MethodPut, "/memories/prefs", map[string]any{"auto_save_preferences": false}, "u@x.com"), true, false)
	check(do(t, h, http.MethodPut, "/memories/prefs", map[string]any{"auto_suggest": false}, "u@x.com"), false, false)
	check(do(t, h, http.MethodGet, "/memories/prefs", nil, "u@x.com"), false, false)
	check(do(t, h, http.MethodGet, "/memories/prefs", nil, "other@x.com"), true, true)
	if w := do(t, h, http.MethodPut, "/memories/prefs", map[string]any{"auto_suggest": "no"}, "u@x.com"); w.Code != http.StatusBadRequest {
		t.Errorf("bad value: %d", w.Code)
	}
	if w := do(t, h, http.MethodDelete, "/memories/prefs", nil, "u@x.com"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", w.Code)
	}
}

// GET /memories keeps every field it had and says what fleet does with each
// memory now.
func TestListMemoriesMetadata(t *testing.T) {
	t.Parallel()
	s, _ := manageFixture(t)
	saveMemory(t, s, "u@x.com", "a fact", "fact")
	saveMemory(t, s, "u@x.com", "a rule", "constraint")
	expired := saveMemory(t, s, "u@x.com", "over", "constraint")
	past := time.Now().Unix() - 10
	if _, err := s.store.UpdateMemory(context.Background(), "u@x.com", expired.ID, store.MemoryPatch{ValidTo: &past}); err != nil {
		t.Fatal(err)
	}
	got := answer[struct {
		Memories     []map[string]any `json:"memories"`
		InjectionCap int              `json:"injection_cap"`
	}](t, do(t, s.Routes(), http.MethodGet, "/memories", nil, "u@x.com"), http.StatusOK)
	if got.InjectionCap != 50 || len(got.Memories) != 3 {
		t.Fatalf("answer = %+v", got)
	}
	want := map[any][2]any{"a fact": {nil, "relevance"}, "a rule": {nil, "always"}, "over": {true, nil}}
	for _, m := range got.Memories {
		if w := want[m["content"]]; m["expired"] != w[0] || m["injection"] != w[1] {
			t.Errorf("%v: expired=%v injection=%v, want %v", m["content"], m["expired"], m["injection"], w)
		}
		if m["id"] == nil || m["source"] != "manual" || m["pinned"] != false || m["updated_at"] == nil {
			t.Errorf("a field is missing from %v", m)
		}
	}
}

func TestDismissMemoryProposalsEndpoint(t *testing.T) {
	t.Parallel()
	s, _ := manageFixture(t)
	h := s.Routes()
	conv, err := s.store.CreateConversation(context.Background(), "u@x.com", "t", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.store.CreateMemoryProposal(context.Background(), "u@x.com", conv.ID, store.MemoryProposalParams{Content: "likes tea"})
	if err != nil {
		t.Fatal(err)
	}
	post := func(user string, ids []string) *httptest.ResponseRecorder {
		return do(t, h, http.MethodPost, "/memories/proposals/dismiss", map[string]any{"ids": ids}, user)
	}
	many := make([]string, 201)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	if w := post("u@x.com", many); w.Code != http.StatusBadRequest {
		t.Errorf("201 ids: %d", w.Code)
	}
	for _, tc := range []struct {
		user string
		want int
	}{{"other@x.com", 0}, {"u@x.com", 1}, {"u@x.com", 0}} {
		got := answer[map[string]int](t, post(tc.user, []string{p.ID, "x"}), http.StatusOK)
		if n, ok := got["dismissed"]; !ok || n != tc.want {
			t.Errorf("%s: %v, want %d dismissed", tc.user, got, tc.want)
		}
	}
	if w := do(t, h, http.MethodGet, "/memories/proposals/dismiss", nil, "u@x.com"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
}

// A preview's actions can be sent back as they are: they apply, once, and an
// action on a memory edited since the review does not.
func TestMemoryConsolidatePreviewAndApply(t *testing.T) {
	t.Parallel()
	s, eng := manageFixture(t)
	h, ctx := s.Routes(), context.Background()
	const user = "u@x.com"
	type preview struct {
		Actions  []consolidationAction `json:"actions"`
		Reviewed int                   `json:"reviewed"`
		Total    int                   `json:"total"`
	}
	ask := func() *httptest.ResponseRecorder {
		return do(t, h, http.MethodPost, "/memories/consolidate/preview", nil, user)
	}

	// Nothing saved: an empty list, and no model call.
	eng.consolidateErr = errors.New("must not be asked")
	if got := answer[preview](t, ask(), http.StatusOK); got.Actions == nil || len(got.Actions) != 0 {
		t.Errorf("no memories: %+v", got)
	}

	a, b := saveMemory(t, s, user, "wants CSV", "preference"), saveMemory(t, s, user, "wants reports as CSV", "preference")
	deal, rule := saveMemory(t, s, user, "deal 7 is paused", "fact"), saveMemory(t, s, user, "ask before sending", "constraint")
	gone := saveMemory(t, s, user, "retired", "fact")
	retired := true
	if _, err := s.store.UpdateMemory(ctx, user, gone.ID, store.MemoryPatch{Retired: &retired}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.CreateMemoryProposal(ctx, user, "c", store.MemoryProposalParams{Content: "proposed"}); err != nil {
		t.Fatal(err)
	}
	saveMemory(t, s, "other@x.com", "not yours", "fact")

	if w := ask(); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "must not") {
		t.Errorf("failed model call: %d %s", w.Code, w.Body.String())
	}
	// The model is asked by position in the list it is shown: learn the order,
	// then answer about it.
	at := map[string]int{}
	for i, m := range eng.consolidateInput {
		at[m.Content] = i
	}
	if len(at) != 4 {
		t.Fatalf("the model was shown %+v, want the 4 saved memories", eng.consolidateInput)
	}
	eng.consolidateErr = nil
	eng.consolidation = []agent.ConsolidationAction{
		{Type: "merge", Memories: []int{at[a.Content], at[b.Content]}, MergedContent: "wants every report as CSV", MergedKind: "preference", Reason: "same"},
		{Type: "retire", Memories: []int{at[deal.Content]}, Reason: "a deal"},
		{Type: "pin", Memories: []int{at[rule.Content]}, Reason: "a rule"},
	}
	got := answer[preview](t, ask(), http.StatusOK)
	if got.Reviewed != 4 || got.Total != 4 || len(got.Actions) != 3 {
		t.Fatalf("preview = %+v", got)
	}
	if m := got.Actions[0]; len(m.SourceIDs) != 2 || m.TargetID != "" || m.Previews[a.ID] != a.Content || m.ContentHashes[b.ID] != store.MemoryConsolidationSnapshotHash(b) {
		t.Errorf("merge = %+v", m)
	}
	if r := got.Actions[1]; r.TargetID != deal.ID || r.Reason != "a deal" || r.Previews[deal.ID] != deal.Content {
		t.Errorf("retire = %+v", r)
	}
	if all, err := s.store.ListMemories(ctx, user); err != nil || len(all) != 6 {
		t.Errorf("a preview changed the list: %d memories (%v)", len(all), err)
	}

	edited := "deal 7 is live"
	if _, err := s.store.UpdateMemory(ctx, user, deal.ID, store.MemoryPatch{Content: &edited}); err != nil {
		t.Fatal(err)
	}
	apply := func(who string) store.MemoryConsolidationResult {
		t.Helper()
		return answer[store.MemoryConsolidationResult](t, do(t, h, http.MethodPost, "/memories/consolidate/apply", map[string]any{"actions": got.Actions}, who), http.StatusOK)
	}
	if res := apply("other@x.com"); res != (store.MemoryConsolidationResult{Skipped: 3}) {
		t.Errorf("someone else applied %+v", res)
	}
	if res := apply(user); res != (store.MemoryConsolidationResult{Merged: 1, Pinned: 1, Skipped: 1}) {
		t.Errorf("applied %+v, want a merge and a pin, the edited memory skipped", res)
	}
	if res := apply(user); res != (store.MemoryConsolidationResult{Skipped: 3}) {
		t.Errorf("applied again %+v, want all skipped", res)
	}
}

func TestMemoryConsolidateRefusals(t *testing.T) {
	t.Parallel()
	s, _ := manageFixture(t)
	h := s.Routes()
	saveMemory(t, s, "u@x.com", "likes tea", "fact")
	s.memoryConsolidateInFlight.Store("u@x.com", struct{}{})
	if w := do(t, h, http.MethodPost, "/memories/consolidate/preview", nil, "u@x.com"); w.Code != http.StatusTooManyRequests {
		t.Errorf("second preview at once: %d", w.Code)
	}
	retire := map[string]any{"type": "retire", "target_id": "x"}
	many := make([]map[string]any, 31)
	for i := range many {
		many[i] = retire
	}
	for name, actions := range map[string]any{
		"31 actions":     many,
		"unknown action": []map[string]any{{"type": "delete", "target_id": "x"}},
		"201 memories":   []map[string]any{{"type": "merge", "source_ids": make([]string, 201)}},
	} {
		if w := do(t, h, http.MethodPost, "/memories/consolidate/apply", map[string]any{"actions": actions}, "u@x.com"); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	for _, path := range []string{"/memories/consolidate/preview", "/memories/consolidate/apply"} {
		if w := do(t, h, http.MethodGet, path, nil, "u@x.com"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d", path, w.Code)
		}
	}
}
