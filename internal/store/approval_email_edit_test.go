package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const (
	emailEditStaged = `{"to_email":"a@client.example","subject":"s","content":"c"}`
	emailEditRecord = `{"staged_sha256":"ab","args":{"cc_emails":null,"to_email":["b@client.example"]}}`
)

func emailEditCard(t *testing.T) (*Store, string, *Approval) {
	t.Helper()
	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	conv, err := s.CreateConversation(context.Background(), "alice@example.com", "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	a, err := s.CreateApproval(context.Background(), conv.ID, "alice@example.com", "mcp_ses_outbound_send_email", "call_1", emailEditStaged, 0, ApprovalSeat{Server: "ses_outbound"})
	if err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	return s, conv.ID, a
}

// The edit and the Private choice land in the claim itself, only for the
// card's own person and only once; the staged call stays as it was.
func TestClaimApprovalEmailEdited(t *testing.T) {
	t.Parallel()

	s, convID, a := emailEditCard(t)
	ctx := context.Background()
	private := true
	if _, err := s.ClaimApprovalEmailEdited(ctx, "alice@example.com", a.ID, ApprovalExecutingSentinel, "", nil); err == nil {
		t.Fatal("a claim without a record was accepted")
	}
	if ok, err := s.ClaimApprovalEmailEdited(ctx, "bob@example.com", a.ID, ApprovalExecutingSentinel, emailEditRecord, nil); err != nil || ok {
		t.Fatalf("another person's claim: ok=%v err=%v, want refused", ok, err)
	}
	if got, err := s.GetApproval(ctx, "alice@example.com", a.ID); err != nil || got.Status != "pending" || got.EmailEditJSON != "" {
		t.Fatalf("after the refusals: %+v err=%v, want pending and unedited", got, err)
	}
	if ok, err := s.ClaimApprovalEmailEdited(ctx, "alice@example.com", a.ID, ApprovalExecutingSentinel, emailEditRecord, &private); err != nil || !ok {
		t.Fatalf("ClaimApprovalEmailEdited: ok=%v err=%v", ok, err)
	}
	if ok, err := s.ClaimApprovalEmailEdited(ctx, "alice@example.com", a.ID, ApprovalExecutingSentinel, `{"staged_sha256":"cd","args":{"subject":"x"}}`, nil); err != nil || ok {
		t.Fatalf("a second claim: ok=%v err=%v, want lost", ok, err)
	}
	got, err := s.GetApproval(ctx, "alice@example.com", a.ID)
	if err != nil || got.Status != "approved" || got.EmailEditJSON != emailEditRecord || got.ArgsJSON != emailEditStaged || got.PrivateChoice == nil || !*got.PrivateChoice {
		t.Fatalf("GetApproval = %+v err=%v", got, err)
	}
	list, err := s.ListResolvedApprovals(ctx, "alice@example.com", convID)
	if err != nil || len(list) != 1 || list[0].EmailEditJSON != emailEditRecord {
		t.Fatalf("ListResolvedApprovals = %+v err=%v", list, err)
	}
}

// A restart in the middle of the send leaves the assistant a line that says
// the email was edited and which fields, without their values.
func TestRecoverStrandedApprovals_SaysTheEmailWasEdited(t *testing.T) {
	t.Parallel()

	s, convID, a := emailEditCard(t)
	ctx := context.Background()
	if ok, err := s.ClaimApprovalEmailEdited(ctx, "alice@example.com", a.ID, ApprovalExecutingSentinel, emailEditRecord, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if n, err := s.RecoverStrandedApprovals(ctx); err != nil || n != 1 {
		t.Fatalf("RecoverStrandedApprovals = %d, %v", n, err)
	}
	history, err := s.LoadHistory(ctx, convID)
	if err != nil || len(history) == 0 {
		t.Fatalf("LoadHistory = %d entries, %v", len(history), err)
	}
	last := string(history[len(history)-1].Content)
	if !strings.Contains(last, "Execution outcome unknown") || !strings.Contains(last, "changed: To, Cc)") || strings.Contains(last, "b@client") {
		t.Fatalf("breadcrumb = %s", last)
	}
}

func TestParseApprovalEmailEdit(t *testing.T) {
	t.Parallel()

	e, err := ParseApprovalEmailEdit(emailEditRecord)
	if err != nil || !reflect.DeepEqual(e.Args, map[string]any{"cc_emails": nil, "to_email": []string{"b@client.example"}}) {
		t.Fatalf("parsed %+v, %v", e, err)
	}
	for _, raw := range []string{
		``, `{}`, `{"staged_sha256":"ab","args":{}}`, `{"args":{"subject":"x"}}`,
		`{"staged_sha256":"ab","args":{"from_email":"x"}}`, `{"staged_sha256":"ab","args":{"subject":1}}`,
		`{"staged_sha256":"ab","args":{"to_email":["a",1]}}`, `{"staged_sha256":"ab","args":{"subject":"x"},"more":1}`,
		emailEditRecord + `{}`,
	} {
		if got, err := ParseApprovalEmailEdit(raw); err == nil {
			t.Errorf("%s parsed as %+v, want an error", raw, got)
		}
	}
}
