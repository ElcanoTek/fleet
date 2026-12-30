package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func linkMessenger(t *testing.T, s *Store, email, member string) *MessengerLink {
	t.Helper()
	ctx := context.Background()
	hash := "hash-" + email
	if err := s.CreateMessengerLinkCode(ctx, "slack", "T1", email, hash, "en", time.Now().Add(time.Minute).Unix()); err != nil {
		t.Fatalf("code: %v", err)
	}
	l, err := s.RedeemMessengerLinkCode(ctx, MessengerRedemption{Channel: "slack", CodeHash: hash, WorkspaceID: "T1", MemberID: member})
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	return l
}

// Two people race for one code: exactly one identity is linked.
func TestMessengerCode_OnlyOneWinner(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "a@x.com")
	ctx := context.Background()
	if err := s.CreateMessengerLinkCode(ctx, "slack", "T1", "a@x.com", "h", "en", time.Now().Add(time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = s.RedeemMessengerLinkCode(ctx, MessengerRedemption{Channel: "slack", CodeHash: "h", WorkspaceID: "T1", MemberID: string(rune('A' + i))})
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrMessengerCodeInvalid):
			t.Errorf("loser: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d winners", won)
	}
}

// A disabled or deleted account's link is over, and neither a later grant nor
// a later account at the same address gets it back.
func TestMessengerLink_EndsWithTheAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, end := range map[string]func(t *testing.T, s *Store){
		"disabled and granted again": func(t *testing.T, s *Store) {
			state := ExternalAccessState{Issuer: "auth", Subject: "sub-1", Email: "a@x.com", ChatRole: RoleMember, OpsRole: "none", IssuedAt: time.Now().Unix()}
			for v, allowed := range []bool{true, false, true} {
				if v == 1 {
					linkMessenger(t, s, "a@x.com", "U1")
				}
				state.Version, state.Allowed, state.EventID = int64(v+1), allowed, "e"+string(rune('1'+v))
				if _, changed, err := s.ApplyExternalAccess(ctx, state); err != nil || !changed {
					t.Fatalf("state %d: %v %v", v, changed, err)
				}
			}
		},
		"deleted and made again": func(t *testing.T, s *Store) {
			linkMessenger(t, s, "a@x.com", "U1")
			// The row alone, as a deletion that knew nothing of links would.
			if _, err := s.db.Exec(`DELETE FROM core.users WHERE email = 'a@x.com'`); err != nil {
				t.Fatal(err)
			}
			seedAccount(t, s, "a@x.com")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			seedAccount(t, s, "a@x.com")
			end(t, s)
			if l, err := s.MessengerLinkForMember(ctx, "slack", "T1", "U1"); err != nil || l != nil {
				t.Errorf("the identity still answers for %+v (%v)", l, err)
			}
			if l, err := s.MessengerLinkForAccount(ctx, "slack", "a@x.com"); err != nil || l != nil {
				t.Errorf("the account is still linked: %+v (%v)", l, err)
			}
		})
	}
}

// One message a card, only for a live, unmuted link, only for cards staged
// after it, and none for the two cards that wait for nobody.
func TestEnqueueApprovalMessages_Which(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "a@x.com")
	ctx := context.Background()
	conv, err := s.CreateConversation(ctx, "a@x.com", "t", "victoria", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	card := func(tool string) string {
		a, err := s.CreateApproval(ctx, conv.ID, "a@x.com", tool, tool, `{}`, 0, ApprovalSeat{})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	old := card("bash")
	if _, err := s.db.Exec(`UPDATE chat.approvals SET created_at = created_at - 60`); err != nil {
		t.Fatal(err)
	}
	linkMessenger(t, s, "a@x.com", "U1")
	queued := func(id string, want int64) {
		t.Helper()
		n, err := s.EnqueueApprovalMessages(ctx, "slack", "T1", id, 0)
		if err != nil || n != want {
			t.Errorf("queued %d (%v), want %d", n, err, want)
		}
	}
	queued(old, 0)
	queued(card("preview_email"), 0)
	queued(card("suggest_advanced_model"), 0)
	id := card("run_python")
	queued(id, 1)
	queued(id, 0)
	muted := true
	if ok, err := s.UpdateMessengerLink(ctx, "slack", "a@x.com", &muted, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	queued(card("write_file"), 0)
	if n, err := s.EnqueueApprovalMessages(ctx, "slack", "T2", "", 0); err != nil || n != 0 {
		t.Errorf("another workspace: %d %v", n, err)
	}
}
