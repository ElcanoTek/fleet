package httpapi

import (
	"context"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

// A Multiplayer participant's approval card staged before FLEET_LOCKDOWN_ONLY
// was turned on is rejected at the next boot, as removing the person would
// reject it, so someone who can no longer open the sealed chat cannot decide it
// (and write the outcome into its history), and the owner is not left behind
// it. The owner's own card is left pending.
func TestSettleLockdownOnlyMultiplayerRevokesParticipantsCards(t *testing.T) {
	t.Parallel()
	const owner, mate = "owner@x.com", "mate@x.com"

	setup := func(t *testing.T) (*Server, *store.Store, *store.Approval, *store.Approval) {
		t.Helper()
		s := serverFixtureOn(t, fleetdb.New(t))
		seedUsers(t, s, owner, mate)
		st := s.concreteStore(t)
		ctx := context.Background()
		conv, err := st.CreateConversation(ctx, owner, "Shared", "default", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{mate}, nil); err != nil {
			t.Fatal(err)
		}
		mateCard, err := st.CreateApproval(ctx, conv.ID, mate, "bash", "call-mate", `{"command":"git push"}`, 0, store.ApprovalSeat{})
		if err != nil {
			t.Fatal(err)
		}
		ownerCard, err := st.CreateApproval(ctx, conv.ID, owner, "bash", "call-owner", `{"command":"git push"}`, 0, store.ApprovalSeat{})
		if err != nil {
			t.Fatal(err)
		}
		return s, st, mateCard, ownerCard
	}
	status := func(t *testing.T, st *store.Store, user, id string) string {
		t.Helper()
		a, err := st.GetApproval(context.Background(), user, id)
		if err != nil || a == nil {
			t.Fatalf("GetApproval(%s) = (%v, %v)", user, a, err)
		}
		return a.Status
	}

	t.Run("with the switch on", func(t *testing.T) {
		t.Parallel()
		s, st, mateCard, ownerCard := setup(t)
		s.cfg.LockdownOnly = true
		st.SetLockdownOnly(true)

		s.SettleLockdownOnlyMultiplayer(context.Background())

		if got := status(t, st, mate, mateCard.ID); got != "rejected" {
			t.Errorf("participant's card = %q, want rejected", got)
		}
		if got := status(t, st, owner, ownerCard.ID); got != "pending" {
			t.Errorf("owner's card = %q, want pending", got)
		}
	})

	t.Run("without the switch nothing changes", func(t *testing.T) {
		t.Parallel()
		s, st, mateCard, ownerCard := setup(t)

		s.SettleLockdownOnlyMultiplayer(context.Background())

		if got := status(t, st, mate, mateCard.ID); got != "pending" {
			t.Errorf("participant's card = %q, want pending", got)
		}
		if got := status(t, st, owner, ownerCard.ID); got != "pending" {
			t.Errorf("owner's card = %q, want pending", got)
		}
	})
}
