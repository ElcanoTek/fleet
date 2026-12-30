package store

import (
	"errors"
	"testing"
)

// FLEET_LOCKDOWN_ONLY makes every chat a Lockdown chat, including one created
// before the operator turned it on, whose own lockdown column is still false.
// A Lockdown chat is never Multiplayer: nobody but its owner takes part in it,
// and it cannot be opened to more people. The owner can still narrow what was
// set before the switch (turn Multiplayer off, remove people), which is what
// the share dialog offers on such a chat.
func TestLockdownOnlyClosesMultiplayerOnChatsFromBeforeTheSwitch(t *testing.T) {
	t.Parallel()

	f := newTeamFixture(t)
	// Made before the switch: a team chat in Multiplayer with dana (another
	// team) added by name, and a teamless owner's chat not yet in Multiplayer.
	c := f.sharedChat(t, "alice@x.com", f.project.ID, "Opti workbench")
	if _, err := f.s.SetConversationMultiplayer(f.ctx, "alice@x.com", c.ID, true, []string{"dana@x.com"}, nil); err != nil {
		t.Fatal(err)
	}
	solo, err := f.s.CreateConversation(f.ctx, "carol@x.com", "Solo", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"bob@x.com", "dana@x.com"} {
		if mc, err := f.s.GetMultiplayerConversation(f.ctx, who, c.ID); err != nil || mc == nil {
			t.Fatalf("before the switch: %s takes part = (%v, %v), want the chat", who, mc, err)
		}
	}

	f.s.SetLockdownOnly(true)
	lc := lockdownOnlyChats{f: f, c: c, solo: solo}

	t.Run("nobody but the owner takes part", lc.lockdownOnlyNobodyButTheOwnerTakesPart)

	t.Run("team listings do not offer it as Multiplayer", lc.lockdownOnlyTeamListingsSayNotMultiplayer)

	t.Run("its lists cannot be widened with Multiplayer off", lc.lockdownOnlyListsDoNotWidenWhileOff)

	t.Run("it cannot be opened to more people", lc.lockdownOnlyCannotBeOpenedToMorePeople)

	t.Run("narrowing never shares it with the owner's team", lc.lockdownOnlyNarrowingNeverStampsTheTeam)

	t.Run("the owner can still narrow it", lc.lockdownOnlyOwnerCanStillNarrow)
}

// lockdownOnlyChats is the fixture of TestLockdownOnlyClosesMultiplayerOnChatsFromBeforeTheSwitch:
// c, alice's team chat in Multiplayer with dana, and solo, carol's chat not in
// Multiplayer, both made before f's store was switched to FLEET_LOCKDOWN_ONLY.
type lockdownOnlyChats struct {
	f       teamFixture
	c, solo *Conversation
}

func (lc lockdownOnlyChats) lockdownOnlyNobodyButTheOwnerTakesPart(t *testing.T) {
	t.Helper()
	for _, who := range []string{"bob@x.com", "dana@x.com"} {
		if mc, err := lc.f.s.GetMultiplayerConversation(lc.f.ctx, who, lc.c.ID); err != nil || mc != nil {
			t.Errorf("%s takes part = (%v, %v), want (nil, nil)", who, mc, err)
		}
	}
	if own, err := lc.f.s.Get(lc.f.ctx, "alice@x.com", lc.c.ID); err != nil || own == nil {
		t.Errorf("owner's own read = (%v, %v), want the chat", own, err)
	}
	// dana was in only through Multiplayer: the chat leaves that list. bob
	// keeps the team share's read-only view, never the live chat.
	list, err := lc.f.s.ListSharedAndMultiplayerConversations(lc.f.ctx, "dana@x.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range list {
		if got.ID == lc.c.ID {
			t.Errorf("dana's list still has the chat: %+v", got)
		}
	}
	list, err = lc.f.s.ListSharedAndMultiplayerConversations(lc.f.ctx, "bob@x.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range list {
		if got.ID == lc.c.ID && got.Multiplayer {
			t.Errorf("bob's list offers the chat as Multiplayer: %+v", got)
		}
	}
	if tl, err := lc.f.s.ResolveTeamLink(lc.f.ctx, "bob@x.com", lc.c.ID); err != nil || tl.Status != TeamLinkOpen {
		t.Errorf("bob's team link = (%+v, %v), want the read-only view", tl, err)
	}
}

func (lc lockdownOnlyChats) lockdownOnlyTeamListingsSayNotMultiplayer(t *testing.T) {
	t.Helper()
	project, err := lc.f.s.ListProjectTeamConversations(lc.f.ctx, "bob@x.com", lc.f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	team, err := lc.f.s.ListTeamConversations(lc.f.ctx, "bob@x.com")
	if err != nil {
		t.Fatal(err)
	}
	for name, list := range map[string][]Conversation{"project": project, "team": team} {
		found := false
		for _, got := range list {
			if got.ID == lc.c.ID {
				found = true
				if got.Multiplayer {
					t.Errorf("%s listing offers the chat to bob as Multiplayer", name)
				}
			}
		}
		if !found {
			t.Errorf("%s listing lost the team-shared chat", name)
		}
	}
}

func (lc lockdownOnlyChats) lockdownOnlyListsDoNotWidenWhileOff(t *testing.T) {
	t.Helper()
	if _, err := lc.f.s.UpdateConversationMultiplayerAccess(lc.f.ctx, "carol@x.com", lc.solo.ID, []string{"dana@x.com"}, nil); !errors.Is(err, ErrArchivedNotShareable) {
		t.Errorf("adding a person to a chat not in Multiplayer = %v, want ErrArchivedNotShareable", err)
	}
	if _, err := lc.f.s.SetConversationMultiplayer(lc.f.ctx, "carol@x.com", lc.solo.ID, false, []string{"dana@x.com"}, nil); !errors.Is(err, ErrArchivedNotShareable) {
		t.Errorf("a participant list with Multiplayer off = %v, want ErrArchivedNotShareable", err)
	}
	if got, err := lc.f.s.Get(lc.f.ctx, "carol@x.com", lc.solo.ID); err != nil || got == nil || len(got.MultiplayerParticipants) != 0 {
		t.Errorf("solo chat after the refusals = (%+v, %v), want no participants", got, err)
	}
}

func (lc lockdownOnlyChats) lockdownOnlyCannotBeOpenedToMorePeople(t *testing.T) {
	t.Helper()
	if _, err := lc.f.s.SetConversationMultiplayer(lc.f.ctx, "carol@x.com", lc.solo.ID, true, nil, nil); !errors.Is(err, ErrArchivedNotShareable) {
		t.Errorf("turning Multiplayer on = %v, want ErrArchivedNotShareable", err)
	}
	if _, err := lc.f.s.UpdateConversationMultiplayerAccess(lc.f.ctx, "alice@x.com", lc.c.ID, []string{"carol@x.com"}, nil); !errors.Is(err, ErrArchivedNotShareable) {
		t.Errorf("adding a person = %v, want ErrArchivedNotShareable", err)
	}
	if _, err := lc.f.s.SetConversationMultiplayer(lc.f.ctx, "alice@x.com", lc.c.ID, true, []string{"dana@x.com", "carol@x.com"}, nil); !errors.Is(err, ErrArchivedNotShareable) {
		t.Errorf("a participant list naming someone new = %v, want ErrArchivedNotShareable", err)
	}
	got, err := lc.f.s.Get(lc.f.ctx, "alice@x.com", lc.c.ID)
	if err != nil || got == nil {
		t.Fatalf("Get = (%v, %v)", got, err)
	}
	if len(got.MultiplayerParticipants) != 1 || got.MultiplayerParticipants[0] != "dana@x.com" {
		t.Errorf("participants after the refusals = %v, want only dana", got.MultiplayerParticipants)
	}
}

func (lc lockdownOnlyChats) lockdownOnlyNarrowingNeverStampsTheTeam(t *testing.T) {
	t.Helper()
	// carol (teamless) put a chat in Multiplayer with dana before the
	// switch; lc.f.s is already switched, so do it on a store without it.
	mp, err := lc.f.s.CreateConversation(lc.f.ctx, "carol@x.com", "Invited", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	lc.f.s.SetLockdownOnly(false)
	_, err = lc.f.s.SetConversationMultiplayer(lc.f.ctx, "carol@x.com", mp.ID, true, []string{"dana@x.com"}, nil)
	lc.f.s.SetLockdownOnly(true)
	if err != nil {
		t.Fatal(err)
	}
	team := "quant"
	if _, err := lc.f.s.SetUserRoleTeam(lc.f.ctx, "carol@x.com", nil, &team); err != nil {
		t.Fatal(err)
	}
	if _, err := lc.f.s.UpdateConversationMultiplayerAccess(lc.f.ctx, "carol@x.com", mp.ID, nil, []string{"dana@x.com"}); err != nil {
		t.Fatalf("removing a person = %v, want nil", err)
	}
	if tv, err := lc.f.s.GetTeamVisibleConversation(lc.f.ctx, "bob@x.com", mp.ID); err != nil || tv != nil {
		t.Errorf("bob's team view after the remove = (%+v, %v), want none", tv, err)
	}
}

func (lc lockdownOnlyChats) lockdownOnlyOwnerCanStillNarrow(t *testing.T) {
	t.Helper()
	got, err := lc.f.s.UpdateConversationMultiplayerAccess(lc.f.ctx, "alice@x.com", lc.c.ID, nil, []string{"dana@x.com"})
	if err != nil {
		t.Fatalf("removing a person = %v, want nil", err)
	}
	if len(got.MultiplayerParticipants) != 0 {
		t.Errorf("participants after the remove = %v, want none", got.MultiplayerParticipants)
	}
	got, err = lc.f.s.SetConversationMultiplayer(lc.f.ctx, "alice@x.com", lc.c.ID, false, nil, nil)
	if err != nil || got.Multiplayer {
		t.Fatalf("turning Multiplayer off = (%+v, %v), want off", got, err)
	}
}
