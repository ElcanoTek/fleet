package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ElcanoTek/fleet/internal/admission"
)

// TestAgentCapacity_ReportsTheLimiter pins what the sidebar indicator reads:
// the shared limiter's slots, split into background tasks and chats, with the
// free count a chat message will meet.
func TestAgentCapacity_ReportsTheLimiter(t *testing.T) {
	t.Parallel()

	lim := admission.New(8, 2)
	releases := make([]func(), 0, 6)
	for range 5 {
		rel, ok := lim.TryAcquireScheduled()
		if !ok {
			t.Fatal("scheduled acquire should succeed")
		}
		releases = append(releases, rel)
	}
	rel, ok := lim.AcquireInteractive(nil)
	if !ok {
		t.Fatal("interactive acquire should succeed")
	}
	releases = append(releases, rel)
	t.Cleanup(func() {
		for _, rel := range releases {
			rel()
		}
	})

	s := serverFixture(t)
	s.agentCapacity = lim.Usage
	w := do(t, s.Routes(), http.MethodGet, "/agent-capacity", nil, "alice@x.com")
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var got agentCapacityResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := agentCapacityResponse{Total: 8, InUse: 6, Available: 2, Scheduled: 5, Interactive: 1, ScheduledMax: 6}
	if got != want {
		t.Errorf("response = %+v, want %+v", got, want)
	}
}

// A full pool reports zero available: the moment a chat message is turned
// away with ErrAtCapacity.
func TestAgentCapacity_FullPool(t *testing.T) {
	t.Parallel()

	s := &Server{agentCapacity: func() admission.Usage {
		return admission.Usage{Total: 8, InUse: 8, Scheduled: 6, ScheduledMax: 6}
	}}
	w := httptest.NewRecorder()
	s.handleAgentCapacity(w, httptest.NewRequest(http.MethodGet, "/agent-capacity", nil))
	var got agentCapacityResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Available != 0 || got.Interactive != 2 {
		t.Errorf("full pool = %+v, want available 0 and interactive 2", got)
	}
}

// Unwired (a standalone handler, or a server built without the limiter), the
// endpoint says so with 501 rather than reporting an empty pool, and the web
// hides the indicator.
func TestAgentCapacity_UnwiredIs501(t *testing.T) {
	t.Parallel()

	s := &Server{}
	w := httptest.NewRecorder()
	s.handleAgentCapacity(w, httptest.NewRequest(http.MethodGet, "/agent-capacity", nil))
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", w.Code)
	}
}

func TestAgentCapacity_RejectsOtherMethods(t *testing.T) {
	t.Parallel()

	s := &Server{agentCapacity: admission.New(1, 0).Usage}
	w := httptest.NewRecorder()
	s.handleAgentCapacity(w, httptest.NewRequest(http.MethodPost, "/agent-capacity", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", w.Code)
	}
}

// The route sits behind auth like every member read: an anonymous request
// never reaches the handler.
func TestAgentCapacity_RequiresAuth(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	s.agentCapacity = admission.New(8, 2).Usage
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent-capacity", nil))
	if w.Code == http.StatusOK {
		t.Fatalf("anonymous request answered 200: %s", w.Body.String())
	}
}
