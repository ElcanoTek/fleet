package store

import (
	"context"
	"testing"
)

// Workspace feature settings (migration 035). Load-bearing assertions: upsert
// semantics (a second Set replaces value + attribution), delete-is-reset (and
// idempotent), and the map read returns exactly the override rows.
func TestWorkspaceSettingsCRUD(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()

	got, err := s.WorkspaceSettings(ctx)
	if err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("fresh table should have no overrides, got %v", got)
	}

	row, err := s.SetWorkspaceSetting(ctx, "pii_redaction_mode", "redact", "admin@x.com")
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if row.Value != "redact" || row.UpdatedBy != "admin@x.com" || row.UpdatedAt == 0 {
		t.Errorf("upsert should return the persisted row, got %+v", row)
	}
	if _, err := s.SetWorkspaceSetting(ctx, "auto_title_enabled", "true", "admin@x.com"); err != nil {
		t.Fatalf("set second: %v", err)
	}
	// Upsert: same key again replaces value and attribution.
	if _, err := s.SetWorkspaceSetting(ctx, "pii_redaction_mode", "block", "other@x.com"); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err = s.WorkspaceSettings(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 overrides, got %d: %v", len(got), got)
	}
	pii := got["pii_redaction_mode"]
	if pii.Value != "block" || pii.UpdatedBy != "other@x.com" || pii.UpdatedAt == 0 {
		t.Errorf("upserted row = %+v", pii)
	}

	if err := s.DeleteWorkspaceSetting(ctx, "pii_redaction_mode"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Deleting an absent key is a no-op, not an error.
	if err := s.DeleteWorkspaceSetting(ctx, "pii_redaction_mode"); err != nil {
		t.Fatalf("delete absent: %v", err)
	}
	got, err = s.WorkspaceSettings(ctx)
	if err != nil {
		t.Fatalf("list after delete: %v", err)
	}
	if len(got) != 1 || got["auto_title_enabled"].Value != "true" {
		t.Errorf("after delete = %v, want only auto_title_enabled", got)
	}
}

func TestApprovalAlertsConfigCRUD(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()

	if _, ok, err := s.ApprovalAlertsConfig(ctx); err != nil || ok {
		t.Fatalf("initial ApprovalAlertsConfig = (ok=%v, err=%v), want (false, nil)", ok, err)
	}

	raw := []byte(`[{"name":"email","server":"ses_outbound","tool":"send_email","args":{"to_email":"{{.RecipientEmail}}"}}]`)
	rec, err := s.SetApprovalAlertsConfig(ctx, raw, "boss@x.com")
	if err != nil {
		t.Fatalf("SetApprovalAlertsConfig: %v", err)
	}
	if string(rec.RulesJSON) != string(raw) || rec.UpdatedBy != "boss@x.com" || rec.UpdatedAt == 0 {
		t.Fatalf("unexpected persisted record: %+v", rec)
	}

	loaded, ok, err := s.ApprovalAlertsConfig(ctx)
	if err != nil || !ok {
		t.Fatalf("ApprovalAlertsConfig after set = (ok=%v, err=%v)", ok, err)
	}
	if string(loaded.RulesJSON) != string(raw) || loaded.UpdatedBy != "boss@x.com" {
		t.Fatalf("loaded record mismatch: %+v", loaded)
	}

	// Empty array is a valid persisted override (explicitly disables all alerts).
	if _, err := s.SetApprovalAlertsConfig(ctx, []byte(`[]`), "other@x.com"); err != nil {
		t.Fatalf("SetApprovalAlertsConfig empty: %v", err)
	}
	loaded, ok, err = s.ApprovalAlertsConfig(ctx)
	if err != nil || !ok || string(loaded.RulesJSON) != "[]" || loaded.UpdatedBy != "other@x.com" {
		t.Fatalf("loaded empty override = (%+v, ok=%v, err=%v)", loaded, ok, err)
	}

	if err := s.DeleteApprovalAlertsConfig(ctx); err != nil {
		t.Fatalf("DeleteApprovalAlertsConfig: %v", err)
	}
	if _, ok, err := s.ApprovalAlertsConfig(ctx); err != nil || ok {
		t.Fatalf("after delete ApprovalAlertsConfig = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
}
