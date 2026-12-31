package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// lockdownOnlyFixture is a Multiplayer chat shared with mate before the
// operator turned FLEET_LOCKDOWN_ONLY on: its own lockdown column stays
// false, because nothing rewrites existing rows.
func lockdownOnlyFixture(t *testing.T) (s *Store, owner, mate, other, convID string) {
	t.Helper()
	s = newTestStore(t)
	ctx := context.Background()
	owner, mate, other = "owner@elcanotek.com", "mate@elcanotek.com", "other@elcanotek.com"
	for _, email := range []string{owner, mate, other} {
		if _, err := s.CreateUser(ctx, email, "correct horse battery staple"); err != nil {
			t.Fatalf("CreateUser(%s): %v", email, err)
		}
	}
	conv, err := s.CreateConversation(ctx, owner, "Pre-switch chat", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := s.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{mate}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	if got, err := s.GetMultiplayerConversation(ctx, mate, conv.ID); err != nil || got == nil {
		t.Fatalf("before the switch, GetMultiplayerConversation(mate) = %v, %v; want the chat", got, err)
	}
	s.SetLockdownOnly(true)
	return s, owner, mate, other, conv.ID
}

// Under FLEET_LOCKDOWN_ONLY a chat made before the switch is a Lockdown chat,
// and a Lockdown chat admits no Multiplayer participant: not to read it, list
// it, follow a team link into it, or write into it.
func TestLockdownOnlyShutsParticipantsOutOfPreSwitchChat(t *testing.T) {
	t.Parallel()
	s, owner, mate, _, convID := lockdownOnlyFixture(t)
	ctx := context.Background()

	if got, err := s.GetMultiplayerConversation(ctx, mate, convID); err != nil || got != nil {
		t.Errorf("GetMultiplayerConversation(mate) = %v, %v; want nil, nil", got, err)
	}
	if got, err := s.GetMultiplayerConversation(ctx, owner, convID); err != nil || got != nil {
		t.Errorf("GetMultiplayerConversation(owner) = %v, %v; want nil, nil (the owner reads it through Get)", got, err)
	}
	if own, err := s.Get(ctx, owner, convID); err != nil || own == nil {
		t.Errorf("Get(owner) = %v, %v; want the owner's own chat", own, err)
	}
	shared, err := s.ListSharedAndMultiplayerConversations(ctx, mate)
	if err != nil {
		t.Fatalf("ListSharedAndMultiplayerConversations: %v", err)
	}
	for _, c := range shared {
		if c.ID == convID {
			t.Errorf("the shared list still offers the pre-switch chat to mate")
		}
	}
	if got, err := s.SharedOrMultiplayerConversation(ctx, mate, convID); err != nil || got != nil {
		t.Errorf("SharedOrMultiplayerConversation(mate) = %v, %v; want nil, nil", got, err)
	}
	link, err := s.ResolveTeamLink(ctx, mate, convID)
	if err != nil {
		t.Fatalf("ResolveTeamLink: %v", err)
	}
	if link.Status == TeamLinkMultiplayer {
		t.Errorf("ResolveTeamLink(mate) = %v; a team link must not open the Lockdown chat as Multiplayer", link.Status)
	}
	_, err = s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: convID, UserEmail: mate, Title: "Mate's patrol",
		Prompt: "Check pacing.", CronExpr: "0 9 * * *", Timezone: "UTC",
	})
	if !errors.Is(err, ErrConversationNotFound) {
		t.Errorf("CreateChatSchedule(mate) err = %v; want ErrConversationNotFound", err)
	}

	// Turning the switch off again restores the chat as it was shared: the
	// switch decides, nothing about the row was rewritten.
	s.SetLockdownOnly(false)
	if got, err := s.GetMultiplayerConversation(ctx, mate, convID); err != nil || got == nil {
		t.Errorf("after the switch is off, GetMultiplayerConversation(mate) = %v, %v; want the chat", got, err)
	}
}

// Under FLEET_LOCKDOWN_ONLY nobody can share a chat made before the switch:
// Multiplayer cannot be turned on and no one can be added. Taking people off
// and turning Multiplayer off stay allowed, since both only narrow access.
func TestLockdownOnlyRefusesWideningMultiplayer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("turning it on", func(t *testing.T) {
		t.Parallel()
		s, owner, _, other, _ := lockdownOnlyFixture(t)
		private, err := s.CreateConversation(ctx, owner, "Private pre-switch chat", "victoria", "", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		if _, err := s.SetConversationMultiplayer(ctx, owner, private.ID, true, []string{other}, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("SetConversationMultiplayer(on) err = %v; want ErrArchivedNotShareable", err)
		}
		if c, _ := s.Get(ctx, owner, private.ID); c == nil || c.Multiplayer {
			t.Errorf("the refused chat = %+v; want it private still", c)
		}
	})

	t.Run("adding someone", func(t *testing.T) {
		t.Parallel()
		s, owner, mate, other, convID := lockdownOnlyFixture(t)
		if _, err := s.UpdateConversationMultiplayerAccess(ctx, owner, convID, []string{other}, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("UpdateConversationMultiplayerAccess(add) err = %v; want ErrArchivedNotShareable", err)
		}
		if _, err := s.SetConversationMultiplayer(ctx, owner, convID, true, []string{mate, other}, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("SetConversationMultiplayer(participants +other) err = %v; want ErrArchivedNotShareable", err)
		}
		private, err := s.CreateConversation(ctx, owner, "Private pre-switch chat", "victoria", "", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		if _, err := s.UpdateConversationMultiplayerAccess(ctx, owner, private.ID, []string{other}, nil); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("UpdateConversationMultiplayerAccess(add, Multiplayer off) err = %v; want ErrArchivedNotShareable", err)
		}
		if c, _ := s.Get(ctx, owner, convID); c == nil || containsEmail(c.MultiplayerParticipants, other) {
			t.Errorf("participants after the refusals = %v; want %s not added", c.MultiplayerParticipants, other)
		}
	})

	t.Run("dropping an exclusion", func(t *testing.T) {
		t.Parallel()
		s, owner, mate, other, convID := lockdownOnlyFixture(t)
		s.SetLockdownOnly(false)
		if _, err := s.SetConversationMultiplayer(ctx, owner, convID, true, []string{mate}, []string{other}); err != nil {
			t.Fatalf("exclude other before the switch: %v", err)
		}
		s.SetLockdownOnly(true)
		if _, err := s.SetConversationMultiplayer(ctx, owner, convID, true, []string{mate}, []string{}); !errors.Is(err, ErrArchivedNotShareable) {
			t.Errorf("SetConversationMultiplayer(excluded cleared) err = %v; want ErrArchivedNotShareable", err)
		}
	})

	t.Run("removing someone and turning it off", func(t *testing.T) {
		t.Parallel()
		s, owner, mate, _, convID := lockdownOnlyFixture(t)
		c, err := s.UpdateConversationMultiplayerAccess(ctx, owner, convID, nil, []string{mate})
		if err != nil {
			t.Fatalf("UpdateConversationMultiplayerAccess(remove): %v", err)
		}
		if containsEmail(c.MultiplayerParticipants, mate) || !containsEmail(c.MultiplayerExcluded, mate) {
			t.Errorf("after remove: participants %v excluded %v; want %s moved to excluded", c.MultiplayerParticipants, c.MultiplayerExcluded, mate)
		}
		c, err = s.SetConversationMultiplayer(ctx, owner, convID, false, nil, nil)
		if err != nil {
			t.Fatalf("SetConversationMultiplayer(off): %v", err)
		}
		if c.Multiplayer {
			t.Errorf("Multiplayer = true after turning it off")
		}
	})
}

// Removing someone from a Multiplayer chat shared before FLEET_LOCKDOWN_ONLY
// only narrows it: it must not stamp the owner's team onto the sealed chat.
// The owner shared it while teamless and joined a team later; stamping the
// team now would newly show the chat to the whole team (team view, files,
// branching).
func TestLockdownOnlyRemoveDoesNotShareWithTheTeam(t *testing.T) {
	t.Parallel()
	s, owner, mate, other, convID := lockdownOnlyFixture(t)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `UPDATE core.users SET team_id = 'alpha' WHERE email = ANY($1)`, []string{owner, mate, other}); err != nil {
		t.Fatalf("join team: %v", err)
	}
	if _, err := s.UpdateConversationMultiplayerAccess(ctx, owner, convID, nil, []string{mate}); err != nil {
		t.Fatalf("remove mate: %v", err)
	}
	var visible bool
	var team sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT team_visible, team_shared_with FROM conversations WHERE id = $1`, convID).Scan(&visible, &team); err != nil {
		t.Fatalf("read chat: %v", err)
	}
	if visible || team.Valid {
		t.Errorf("after remove: team_visible = %v, team_shared_with = %q; want the chat still not shared with a team", visible, team.String)
	}
	if got, err := s.GetTeamVisibleConversation(ctx, other, convID); err != nil || got != nil {
		t.Errorf("GetTeamVisibleConversation(teammate) = %v, %v; want nil, nil", got != nil, err)
	}
}

// The team listing describes a Multiplayer chat shared before the switch as
// not Multiplayer to teammates: they can no longer take part in it.
func TestLockdownOnlyTeamListingMasksMultiplayer(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const owner, mate = "owner@elcanotek.com", "mate@elcanotek.com"
	for _, email := range []string{owner, mate} {
		if _, err := s.CreateUser(ctx, email, "correct horse battery staple"); err != nil {
			t.Fatalf("CreateUser(%s): %v", email, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE core.users SET team_id = 'alpha' WHERE email = ANY($1)`, []string{owner, mate}); err != nil {
		t.Fatalf("join team: %v", err)
	}
	conv, err := s.CreateConversation(ctx, owner, "Team plan", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := s.SetConversationMultiplayer(ctx, owner, conv.ID, true, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	find := func() *Conversation {
		list, err := s.ListTeamConversations(ctx, mate)
		if err != nil {
			t.Fatalf("ListTeamConversations: %v", err)
		}
		for i := range list {
			if list[i].ID == conv.ID {
				return &list[i]
			}
		}
		return nil
	}
	if c := find(); c == nil || !c.Multiplayer {
		t.Fatalf("before the switch, the team listing = %+v; want the chat as Multiplayer", c)
	}
	s.SetLockdownOnly(true)
	if c := find(); c != nil && c.Multiplayer {
		t.Errorf("under FLEET_LOCKDOWN_ONLY the team listing still reports the chat as Multiplayer")
	}
}
