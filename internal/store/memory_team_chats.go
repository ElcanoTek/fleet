package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Which of a person's memories a shared chat may use (ADR-0129): the memories
// they allowed in their team's chats, and what a turn has to know about a chat
// to choose between those and all of them.

// memoryTeamChatsColumn reports whether a memory is allowed in the chats of
// the team its owner is in NOW. Derived on every read, so leaving or changing
// team ends it without a write. teams.id is never reused, so a later team under
// an old name does not inherit it.
const memoryTeamChatsColumn = `(project_id IS NULL AND team_chats_team_id <> '' AND EXISTS (
		SELECT 1 FROM core.users u JOIN chat.teams t ON t.name = u.team_id
		WHERE u.email = memories.user_email AND t.id::text = memories.team_chats_team_id))`

// MemoryOption sets something optional about a memory being saved.
type MemoryOption func(*memoryOptions)

type memoryOptions struct{ teamChats bool }

// WithTeamChats allows the memory in the chats shared with its owner's team.
func WithTeamChats(allowed bool) MemoryOption {
	return func(o *memoryOptions) { o.teamChats = allowed }
}

// memoryTeamID is the team_chats_team_id the options ask for: ” unless they
// allow the memory in team chats.
func (s *Store) memoryTeamID(ctx context.Context, userEmail string, opts []MemoryOption) (string, error) {
	var o memoryOptions
	for _, opt := range opts {
		opt(&o)
	}
	if !o.teamChats {
		return "", nil
	}
	return s.ensureTeamID(ctx, userEmail)
}

// ensureTeamID returns the id of the user's team, registering the team when
// nothing was ever shared with it (chat.teams holds a row per team shared
// with). It is a transaction of its own: it takes the team-name lock, which
// comes before an account row in the lock order (lockUserTeamChangeTx). A team
// change right after it is harmless, because the id is compared with the
// owner's team whenever it is read.
func (s *Store) ensureTeamID(ctx context.Context, userEmail string) (string, error) {
	email := normalizeEmail(userEmail)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := ensureTeamIDTx(ctx, tx, email)
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// ensureTeamIDTx is ensureTeamID in the caller's transaction, which must not
// have locked an account row yet.
func ensureTeamIDTx(ctx context.Context, tx *sql.Tx, email string) (string, error) {
	if err := lockUserTeamChangeTx(ctx, tx, email, ""); err != nil {
		return "", err
	}
	var id string
	err := tx.QueryRowContext(ctx,
		`INSERT INTO chat.teams (name, created_at)
		 SELECT u.team_id, EXTRACT(EPOCH FROM now())::bigint FROM core.users u
		  WHERE u.email = $1 AND u.team_id <> ''
		 ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
		 RETURNING id::text`, email).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errInput("you are not in a team, so there are no team chats to use this memory in")
	}
	return id, err
}

// SetMemoriesTeamChats allows the user's saved personal memories among ids in
// their team's chats, or stops allowing them, and returns how many changed.
// Ids of anything else are ignored. updated_at stays: how recent a memory is
// decides what a turn is given, and its text did not change.
func (s *Store) SetMemoriesTeamChats(ctx context.Context, userEmail string, ids []string, allowed bool) (int, error) {
	teamID, err := s.memoryTeamID(ctx, userEmail, []MemoryOption{WithTeamChats(allowed)})
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat.memories SET team_chats_team_id = $1
		 WHERE id IN (
			SELECT id FROM chat.memories
			WHERE id = ANY($2::text[]) AND user_email = $3 AND project_id IS NULL
			  AND source <> 'proposed' AND team_chats_team_id <> $1
			ORDER BY id FOR UPDATE)`,
		teamID, ids, normalizeEmail(userEmail))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ChatAudience is what decides which of a sender's memories a turn may use.
type ChatAudience struct {
	// Shared: people other than the owner can open the chat, in Fleet or
	// through a public link that has not expired.
	Shared bool
	// OutsideInput: text that is not its owner's has entered the chat.
	OutsideInput bool
	// TeamID is the team that is the WHOLE audience and that the sender is in,
	// "" when there is no such team: a chat that anyone on the instance, a
	// person outside the team, or anyone with a public link can read.
	TeamID string
}

// ChatAudienceFor reads the chat's audience as it is now, for a turn (or a
// memory) of sender's. It checks no access; the caller has.
func (s *Store) ChatAudienceFor(ctx context.Context, convID, sender string) (ChatAudience, error) {
	var (
		a            ChatAudience
		participants string
	)
	// A public link is an audience while GetConversationByShareToken would
	// serve it: set and not yet expired. The team counts only while no such
	// link is live; the share's stamp names it by id and name, as every read
	// gate requires; both the owner and the sender are in it; and the chat is
	// not filed with another team.
	err := s.db.QueryRowContext(ctx,
		`SELECT c.multiplayer OR c.team_visible OR l.live, c.outside_input,
		        COALESCE(c.multiplayer_participants, '[]'),
		        COALESCE((
			SELECT t.id::text FROM chat.teams t
			 WHERE t.id = c.team_shared_with_id AND t.name = c.team_shared_with
			   AND c.team_visible AND NOT l.live
			   AND EXISTS (SELECT 1 FROM core.users u WHERE u.email = $2 AND u.team_id = t.name)
			   AND EXISTS (SELECT 1 FROM core.users u WHERE u.email = c.user_email AND u.team_id = t.name)
			   AND NOT EXISTS (SELECT 1 FROM chat.projects p
			                    WHERE p.id = c.project_id AND COALESCE(p.team_id, '') NOT IN ('', t.name))
		        ), '')
		   FROM chat.conversations c
		  CROSS JOIN LATERAL (SELECT COALESCE(c.share_token, '') <> ''
		          AND (c.share_expires_at IS NULL OR c.share_expires_at > $3) AS live) l
		  WHERE c.id = $1 AND c.deleted_at IS NULL`,
		convID, normalizeEmail(sender), time.Now().Unix(),
	).Scan(&a.Shared, &a.OutsideInput, &participants, &a.TeamID)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatAudience{}, ErrConversationNotFound
	}
	if err != nil || a.TeamID == "" {
		return a, err
	}
	invited := scanEmailJSONArray(participants)
	if len(invited) == 0 {
		// A list that does not parse says nothing about who is on it.
		if p := strings.TrimSpace(participants); p != "" && p != "[]" && p != "null" {
			a.TeamID = ""
		}
		return a, nil
	}
	var inTeam int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM core.users u JOIN chat.teams t ON t.name = u.team_id
		  WHERE u.email = ANY($1::text[]) AND t.id::text = $2`, invited, a.TeamID,
	).Scan(&inTeam); err != nil {
		return ChatAudience{Shared: a.Shared, OutsideInput: a.OutsideInput}, err
	}
	if inTeam != len(invited) {
		a.TeamID = ""
	}
	return a, nil
}

// MarkOutsideInput records that text which is not its owner's is about to enter
// the chat. It is never undone: deleting the message does not take back what
// the assistant already answered to it.
func (s *Store) MarkOutsideInput(ctx context.Context, convID string) error {
	_, err := s.db.ExecContext(ctx, markOutsideInputSQL, convID)
	return err
}

const markOutsideInputSQL = `UPDATE chat.conversations SET outside_input = TRUE WHERE id = $1 AND NOT outside_input`

// commonTeamID is the team every one of the memories is allowed in, "" when
// they differ or any is not allowed in one.
func commonTeamID(memories []*Memory) string {
	for _, m := range memories {
		if m.TeamChatsTeamID != memories[0].TeamChatsTeamID {
			return ""
		}
	}
	return memories[0].TeamChatsTeamID
}
