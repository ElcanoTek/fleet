package scheduledrun

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// recordingIterations keeps the final write of each iteration row, as the
// upsert in db.AddTaskIteration does.
type recordingIterations struct {
	mu   sync.Mutex
	rows map[uuid.UUID]models.TaskIteration
}

func (s *recordingIterations) AddTaskIteration(_ context.Context, it *models.TaskIteration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it.ID == uuid.Nil {
		it.ID = uuid.New()
	}
	s.rows[it.ID] = *it
	return nil
}

func (s *recordingIterations) only(t *testing.T) models.TaskIteration {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rows) != 1 {
		t.Fatalf("recorded %d iteration rows, want 1: %+v", len(s.rows), s.rows)
	}
	for _, it := range s.rows {
		return it
	}
	return models.TaskIteration{}
}

// rejectingModel answers 400 "Provider returned error" for every completion
// naming model, the relayed rejection the engine fails over on, and hands
// every other request to next.
func rejectingModel(model string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		if req.Model == model {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Provider returned error"}}`))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

// newFakeLLMRunner builds the scheduled runner the way `fleet task run` does
// (generic bundle, host-mode sandbox), pointed at h and recording iterations.
func newFakeLLMRunner(t *testing.T, h http.Handler, store IterationStore) *Runner {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	_, thisFile, _, _ := runtime.Caller(0)
	t.Setenv("FLEET_CLIENT_CONFIG_DIR", filepath.Join(filepath.Dir(thisFile), "..", "..", "config", "default"))
	t.Setenv("FLEET_MOCK_MODE", "1")
	t.Setenv("OPENROUTER_API_KEY", "test-key")
	t.Setenv("OPENROUTER_BASE_URL", ts.URL+"/api/v1")
	t.Setenv("FLEET_LOG_FILE", filepath.Join(t.TempDir(), "session.json"))

	bundle, err := clientconfig.Load(clientconfig.Dir())
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	config.RegisterAllowedEnvVars(bundle.EnvVarNames()...)
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.MCPServers = bundle.MCPServerConfigs()
	if err := agent.ApplyBundleSandbox(cfg, bundle); err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	cfg.WorkspaceRoot = t.TempDir()
	cfg.ScheduledSharedWorkspace = true
	mgr, err := agent.New(agent.ManagerOptions{
		Config:               cfg,
		ServerSpecs:          agent.BuildMCPSpecs(cfg),
		PersonasDir:          bundle.PersonasDir,
		ProtocolsDir:         bundle.ProtocolsDir,
		SystemPromptsDir:     bundle.SystemPromptsDir,
		ChatSystemPromptFile: "chat.md",
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return New(Options{
		Config:           cfg,
		Manager:          mgr,
		PersonasDir:      bundle.PersonasDir,
		SystemPromptsDir: bundle.SystemPromptsDir,
		ProtocolsDir:     bundle.ProtocolsDir,
		IterationStore:   store,
	})
}

// TestRunRecordsTheFallbackThatServedTheRun (F-209), end to end through
// Runner.Run: a task on a zero-rated model whose provider rejects every
// request is served by its paid fallback, and the iteration row the run
// records names that fallback, as the task saved it, so the usage report
// files the spend under the model that billed it. The same task whose own
// model answers records no fallback.
func TestRunRecordsTheFallbackThatServedTheRun(t *testing.T) {
	const freeModel, paidFallback = "meta-llama/llama-4-maverick:free", "anthropic/claude-opus-4.8"
	verdict := fakellm.TextStep(`{"missing_actions":[],"reasoning":"scripted verdict"}`)
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{NonStreaming: &verdict, Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "audit-1", Name: "confirm_audit", Arguments: `{"success":true,` +
			`"reasoning":"no-op task: nothing produced, nothing to verify",` +
			`"artifacts_checked":["n/a"],"workflow_sections_checked":["task"],` +
			`"critical_actions":[{"tool":"none"}],"send_contract_checked":false,` +
			`"attachments_checked":[],"remaining_risks":[]}`}),
		fakellm.TextStep("pacing checked"),
	}})

	for _, tc := range []struct {
		name, reject, want string
	}{
		{"the free model's provider rejects it", freeModel, paidFallback},
		{"the free model answers", "nobody/rejected", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingIterations{rows: map[uuid.UUID]models.TaskIteration{}}
			runner := newFakeLLMRunner(t, rejectingModel(tc.reject, fake.Handler()), store)
			free, paid := freeModel, paidFallback
			task := &models.Task{ID: uuid.New(), Prompt: "check the pacing", Status: models.TaskStatusRunning,
				CreatedAt: time.Now().UTC(), Model: &free, FallbackModel: &paid}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if _, err := runner.Run(ctx, task); err != nil {
				t.Fatalf("Run: %v", err)
			}
			it := store.only(t)
			if it.FallbackModel != tc.want {
				t.Fatalf("iteration FallbackModel = %q, want %q", it.FallbackModel, tc.want)
			}
			if it.Model == nil || *it.Model != freeModel || it.PromptTokens == 0 {
				t.Fatalf("iteration = %+v, want the task's model copy and the run's billed tokens", it)
			}
		})
	}
}
