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

	t.Run("nobody but the owner takes part", func(t *testing.T) {
		for _, who := range []string{"bob@x.com", "dana@x.com"} {
			if mc, err := f.s.GetMultiplayerConversation(f.ctx, who, c.ID); err != nil || mc != nil {
				t.Errorf("%s takes part = (%v, %v), want (nil, nil)", who, mc, err)
			}
		}
		if own, err := f.s.Get(f.ctx, "alice@x.com", c.ID); err != nil || own == nil {
			t.Errorf("owner's own read = (%v, %v), want the chat", own, err)
		}
		// dana was in only through Multiplayer: the chat leaves that list. bob
		// keeps the team share's read-only view, never the live chat.
		list, err := f.s.ListSharedAndMultiplayerConversations(f.ctx, "dana@x.com")
		if err != nil {
			t.Fatal(err)
		}
		for _, got := range list {
			if got.ID == c.ID {
				t.Errorf("dana's list still has the chat: %+v", got)
			}
		}
		list, err = f.s.ListSharedAndMultiplayerConversations(f.ctx, "bob@x.com")
		if err != nil {
			t.Fatal(err)
		}
		for _, got := range list {
			if got.ID == c.ID && got.Multiplayer {
				t.Errorf("bob's list offers the chat as Multiplayer: %+v", got)
			}
		}
		if tl, err := f.s.ResolveTeamLink(f.ctx, "bob@x.com", c.ID); err != nil || tl.Status != TeamLinkOpen {
			t.Errorf("bob's team link = (%+v, %v), want the read-only view", tl, err)
		}
	})

	t.Run("it cannot be opened to more people", func(t *testing.T) {
		if _, err := f.s.SetConversationMultiplayer(f.ctx, "carol@x.com", solo.ID, true, nil, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("turning Multiplayer on = %v, want ErrArchivedNotShareable", err)
		}
		if _, err := f.s.UpdateConversationMultiplayerAccess(f.ctx, "alice@x.com", c.ID, []string{"carol@x.com"}, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("adding a person = %v, want ErrArchivedNotShareable", err)
		}
		if _, err := f.s.SetConversationMultiplayer(f.ctx, "alice@x.com", c.ID, true, []string{"dana@x.com", "carol@x.com"}, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("a participant list naming someone new = %v, want ErrArchivedNotShareable", err)
		}
		got, err := f.s.Get(f.ctx, "alice@x.com", c.ID)
		if err != nil || got == nil {
			t.Fatalf("Get = (%v, %v)", got, err)
		}
		if len(got.MultiplayerParticipants) != 1 || got.MultiplayerParticipants[0] != "dana@x.com" {
			t.Errorf("participants after the refusals = %v, want only dana", got.MultiplayerParticipants)
		}
	})

	t.Run("the owner can still narrow it", func(t *testing.T) {
		got, err := f.s.UpdateConversationMultiplayerAccess(f.ctx, "alice@x.com", c.ID, nil, []string{"dana@x.com"})
		if err != nil {
			t.Fatalf("removing a person = %v, want nil", err)
		}
		if len(got.MultiplayerParticipants) != 0 {
			t.Errorf("participants after the remove = %v, want none", got.MultiplayerParticipants)
		}
		got, err = f.s.SetConversationMultiplayer(f.ctx, "alice@x.com", c.ID, false, nil, nil)
		if err != nil || got.Multiplayer {
			t.Fatalf("turning Multiplayer off = (%+v, %v), want off", got, err)
		}
	})
}
