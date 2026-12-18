package store

import (
	"context"
	"testing"
)

func TestUserApprovalAlertPrefsCRUD(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@x.com")
	ctx := context.Background()

	got, err := s.GetUserApprovalAlertPrefs(ctx, "alice@x.com")
	if err != nil {
		t.Fatalf("initial get: %v", err)
	}
	if got.Muted || len(got.MutedRules) != 0 {
		t.Fatalf("expected unmuted default, got %+v", got)
	}

	saved, err := s.SetUserApprovalAlertPrefs(ctx, "alice@x.com", false, []string{" slack-channel ", "slack-channel", ""})
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if saved.Muted || len(saved.MutedRules) != 1 || saved.MutedRules[0] != "slack-channel" {
		t.Fatalf("unexpected saved prefs: %+v", saved)
	}
	if !saved.IsRuleMuted("slack-channel") || saved.IsRuleMuted("email-owner") {
		t.Fatalf("unexpected IsRuleMuted results for %+v", saved)
	}

	mutedAll, err := s.SetUserApprovalAlertPrefs(ctx, "alice@x.com", true, nil)
	if err != nil {
		t.Fatalf("set muted all: %v", err)
	}
	if !mutedAll.Muted || !mutedAll.IsRuleMuted("anything") {
		t.Fatalf("expected muted all to mute any rule, got %+v", mutedAll)
	}

	loaded, err := s.GetUserApprovalAlertPrefs(ctx, "ALICE@X.COM")
	if err != nil {
		t.Fatalf("get after set: %v", err)
	}
	if !loaded.Muted {
		t.Fatalf("expected muted=true, got %+v", loaded)
	}
}
