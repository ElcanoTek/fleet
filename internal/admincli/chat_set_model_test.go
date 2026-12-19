package admincli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
)

type fakeChatModelStore struct {
	entries             []store.ConversationModelEntry
	updated             int
	lastModel           string
	lastFrom            string
	lastIncludeLockdown bool
}

func (f *fakeChatModelStore) ListConversationsForModelUpdate(_ context.Context, fromModel string, includeLockdown bool) ([]store.ConversationModelEntry, error) {
	f.lastIncludeLockdown = includeLockdown
	var out []store.ConversationModelEntry
	for _, e := range f.entries {
		if !includeLockdown && e.Lockdown {
			continue
		}
		if fromModel == "" || e.Model == fromModel {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeChatModelStore) BulkUpdateConversationModel(_ context.Context, model, fromModel string, includeLockdown bool) (int, error) {
	f.lastModel = model
	f.lastFrom = fromModel
	f.lastIncludeLockdown = includeLockdown
	return f.updated, nil
}

func TestChatSetModel_DryRunAndApply(t *testing.T) {
	st := &fakeChatModelStore{
		entries: []store.ConversationModelEntry{
			{ID: "conv-1", UserEmail: "alice@example.com", Model: "anthropic/claude-opus-5.5", Title: "Q3 report"},
			{ID: "conv-2", UserEmail: "bob@example.com", Model: "", Title: "New chat"},
		},
		updated: 2,
	}

	targetModel := agentcore.DefaultCoreModel
	var outBuf, errBuf bytes.Buffer
	code := runChatSetModel(context.Background(), st, &outBuf, &errBuf, targetModel, "", true, false)
	if code != 0 {
		t.Fatalf("dry-run code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "conv-1\talice@example.com\tmodel anthropic/claude-opus-5.5 → "+targetModel) {
		t.Errorf("dry-run stdout missing conv-1 line: %s", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "conv-2\tbob@example.com\tmodel <none> → "+targetModel) {
		t.Errorf("dry-run stdout missing conv-2 line: %s", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "dry-run: 2 conversations would be re-assigned") {
		t.Errorf("dry-run stderr = %s", errBuf.String())
	}
	if st.lastModel != "" {
		t.Errorf("dry-run mutated store: lastModel=%q", st.lastModel)
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runChatSetModel(context.Background(), st, &outBuf, &errBuf, targetModel, "anthropic/claude-opus-5.5", false, true)
	if code != 0 {
		t.Fatalf("apply code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if st.lastModel != targetModel || st.lastFrom != "anthropic/claude-opus-5.5" {
		t.Errorf("store call = (%q, %q), want (%s, anthropic/claude-opus-5.5)", st.lastModel, st.lastFrom, targetModel)
	}
	if !strings.Contains(errBuf.String(), "re-assigned model on 2 conversations") {
		t.Errorf("apply stderr = %s", errBuf.String())
	}
	if !st.lastIncludeLockdown {
		t.Errorf("lastIncludeLockdown = false, want true when model is in lockdown allow-list")
	}
}

func TestChatSetModel_SkipsLockdownWhenDisallowed(t *testing.T) {
	t.Setenv("FLEET_LOCKDOWN_ALLOWED_MODELS", "anthropic/claude-opus-5.5")
	resetEnvFileCache()
	t.Cleanup(resetEnvFileCache)

	st := &fakeChatModelStore{
		entries: []store.ConversationModelEntry{
			{ID: "conv-normal", UserEmail: "alice@example.com", Model: "anthropic/claude-opus-5.5", Lockdown: false},
			{ID: "conv-lockdown", UserEmail: "bob@example.com", Model: "anthropic/claude-opus-5.5", Lockdown: true},
		},
		updated: 1,
	}

	var outBuf, errBuf bytes.Buffer
	code := runChatSetModel(context.Background(), st, &outBuf, &errBuf, "deepseek/deepseek-v4.1-flash-1017", "", true, false)
	if code != 0 {
		t.Fatalf("dry-run code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if st.lastIncludeLockdown {
		t.Errorf("lastIncludeLockdown = true, want false when target model is disallowed in lockdown")
	}
	if strings.Contains(outBuf.String(), "conv-lockdown") {
		t.Errorf("dry-run included lockdown conversation: %s", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "excluding lockdown conversations") {
		t.Errorf("stderr missing lockdown exclusion note: %s", errBuf.String())
	}
}

type fakeNotifiedChatModelStore struct {
	*fakeChatModelStore
}

func (f *fakeNotifiedChatModelStore) RolloutConversationModel(_ context.Context, model, fromModel string, includeLockdown, notify bool) (store.ConversationModelRolloutResult, error) {
	f.lastModel = model
	f.lastFrom = fromModel
	f.lastIncludeLockdown = includeLockdown
	var res store.ConversationModelRolloutResult
	for _, e := range f.entries {
		if !includeLockdown && e.Lockdown {
			continue
		}
		if fromModel != "" && e.Model != fromModel {
			continue
		}
		res.MatchedCount++
		if strings.TrimSpace(e.Model) == model {
			continue
		}
		res.UpdatedCount++
		if notify && e.HasMessages {
			res.NotifiedCount++
		}
	}
	return res, nil
}

func TestChatSetModelWithNotify_DryRunMatchesExecution(t *testing.T) {
	st := &fakeNotifiedChatModelStore{
		fakeChatModelStore: &fakeChatModelStore{
			entries: []store.ConversationModelEntry{
				{ID: "conv-same", UserEmail: "alice@example.com", Model: "google/gemini-4-hydrogen", HasMessages: true},
				{ID: "conv-active", UserEmail: "bob@example.com", Model: "google/gemini-4-argon", HasMessages: true},
				{ID: "conv-empty", UserEmail: "carol@example.com", Model: "google/gemini-4-argon", HasMessages: false},
			},
		},
	}

	var outBuf, errBuf bytes.Buffer
	code := runChatSetModelWithNotify(context.Background(), st, &outBuf, &errBuf, "google/gemini-4-hydrogen", "", true, true, false)
	if code != 0 {
		t.Fatalf("dry-run code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if strings.Contains(outBuf.String(), "conv-same") {
		t.Errorf("notified dry-run should skip unchanged conversation: %s", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "conv-active") || !strings.Contains(outBuf.String(), "conv-empty") {
		t.Errorf("notified dry-run missing changed conversations: %s", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "dry-run: 2 conversations would be re-assigned (1 notified)") {
		t.Errorf("notified dry-run stderr = %s", errBuf.String())
	}
}
