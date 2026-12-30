package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

const multiplayerMCPAccountPrefix = "mp-user:"

// MultiplayerMCPAccountPrefix returns the key prefix used to store a non-owner
// multiplayer participant's per-connector seat overrides inside
// conversations.mcp_accounts without colliding with the owner's or another
// participant's choices.
func MultiplayerMCPAccountPrefix(email string) string {
	return multiplayerMCPAccountPrefix + normalizeEmail(email) + ":"
}

func filterOwnerMCPAccounts(raw map[string]string) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var out map[string]string
	for k, v := range raw {
		if strings.HasPrefix(k, multiplayerMCPAccountPrefix) {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(raw))
		}
		out[k] = v
	}
	return out
}

func filterParticipantMCPAccounts(raw map[string]string, callerEmail string) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	prefix := MultiplayerMCPAccountPrefix(callerEmail)
	var out map[string]string
	for k, v := range raw {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		server := strings.TrimPrefix(k, prefix)
		if server == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[server] = v
	}
	return out
}

func scanEmailJSONArray(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var parsed []string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	return normalizeEmailSlice(parsed, "")
}

// ValidateAccessEmails refuses, as an input error, an entry that would be
// written into a multiplayer participant or excluded list (a participants,
// excluded or add list) and that breaks the list rule, pgtext.ValidListEmail
// (checked as sent, before lowercasing, which can map a character onto an
// ASCII letter). Such an entry names no account, and the lists are stored as
// JSON text that other people's listings cast to jsonb, which the \u0000
// sequence breaks. Exported so a handler can check every list it will write
// before the first write. A remove list is not checked: its entries are
// normalised (trimmed, lowercased) and then matched exactly against the
// stored entries, which is how an entry stored with a control character
// before entries were checked is removed; one that breaks the list rule is
// never written back as an exclusion.
func ValidateAccessEmails(lists ...[]string) error {
	for _, list := range lists {
		for _, e := range list {
			if !pgtext.ValidListEmail(strings.TrimSpace(e)) {
				return errInputf("participant %q: %s", e, errListEntry)
			}
		}
	}
	return nil
}

// errListEntry refuses an entry pgtext.ValidListEmail refuses.
const errListEntry = "a participant may not hold a control or format character, a backslash, or a look-alike of an ASCII letter"

func normalizeEmailSlice(in []string, skipEmail string) []string {
	skip := normalizeEmail(skipEmail)
	seen := make(map[string]bool, len(in))
	var out []string
	for _, e := range in {
		n := normalizeEmail(e)
		if n == "" || n == skip || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func marshalEmailSlice(in []string) string {
	if len(in) == 0 {
		return "[]"
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func containsEmail(list []string, target string) bool {
	target = normalizeEmail(target)
	if target == "" {
		return false
	}
	for _, e := range list {
		if normalizeEmail(e) == target {
			return true
		}
	}
	return false
}

// SetConversationMultiplayer toggles Multiplayer mode on a conversation owned
// by ownerEmail and optionally updates its explicit participant/exclusion lists
// (when non-nil).
//
// In Multiplayer mode:
//   - By default, everyone on the owner's team (or everyone allowed on the
//     Fleet instance when the owner has no team) can open the conversation and
//     send messages directly using their own account & MCP connectors.
//   - Specific people can be added (multiplayer_participants) or removed
//     (multiplayer_excluded) at will.
//   - Turning Multiplayer mode on also sets team_visible = TRUE when the owner
//     belongs to a team so the conversation appears in team listings, without
//     requiring the conversation to live inside a project first.
func (s *Store) SetConversationMultiplayer(ctx context.Context, ownerEmail, convID string, multiplayer bool, participants, excluded []string) (*Conversation, error) {
	if err := ValidateAccessEmails(participants, excluded); err != nil {
		return nil, err
	}
	return s.mutateConversationMultiplayer(ctx, ownerEmail, convID, func(_ bool, curParticipants, curExcluded []string) (bool, []string, []string) {
		nextParticipants := curParticipants
		if participants != nil {
			nextParticipants = normalizeEmailSlice(participants, ownerEmail)
		}
		nextExcluded := curExcluded
		if excluded != nil {
			nextExcluded = normalizeEmailSlice(excluded, ownerEmail)
		}
		return multiplayer, nextParticipants, nextExcluded
	})
}

// UpdateConversationMultiplayerAccess adds and/or removes specific user emails
// on a conversation's multiplayer access list atomically under a row lock.
func (s *Store) UpdateConversationMultiplayerAccess(ctx context.Context, ownerEmail, convID string, addEmails, removeEmails []string) (*Conversation, error) {
	if err := ValidateAccessEmails(addEmails); err != nil {
		return nil, err
	}
	ownerEmail = normalizeEmail(ownerEmail)
	return s.mutateConversationMultiplayer(ctx, ownerEmail, convID, func(curMultiplayer bool, curParticipants, curExcluded []string) (bool, []string, []string) {
		partMap := make(map[string]bool)
		for _, p := range curParticipants {
			partMap[normalizeEmail(p)] = true
		}
		exclMap := make(map[string]bool)
		for _, e := range curExcluded {
			exclMap[normalizeEmail(e)] = true
		}
		for _, raw := range addEmails {
			e := normalizeEmail(raw)
			if e == "" || e == ownerEmail {
				continue
			}
			delete(exclMap, e)
			partMap[e] = true
		}
		for _, raw := range removeEmails {
			e := normalizeEmail(raw)
			if e == "" || e == ownerEmail {
				continue
			}
			delete(partMap, e)
			if !pgtext.ValidListEmail(e) {
				// Only an entry the list rule admits is written as an
				// exclusion: one stored before entries were checked is removed
				// exactly as given, and any other refused value is only
				// deleted — written back, it could read as a damaged list.
				delete(exclMap, e)
				continue
			}
			exclMap[e] = true
		}
		parts := make([]string, 0, len(partMap))
		for e := range partMap {
			parts = append(parts, e)
		}
		excls := make([]string, 0, len(exclMap))
		for e := range exclMap {
			excls = append(excls, e)
		}
		return curMultiplayer, normalizeEmailSlice(parts, ownerEmail), normalizeEmailSlice(excls, ownerEmail)
	})
}

func (s *Store) mutateConversationMultiplayer(
	ctx context.Context,
	ownerEmail, convID string,
	mutate func(curMultiplayer bool, curParticipants, curExcluded []string) (bool, []string, []string),
) (*Conversation, error) {
	ownerEmail = normalizeEmail(ownerEmail)
	now := time.Now().Unix()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := lockUserTeamChangeTx(ctx, tx, ownerEmail, ""); err != nil {
		return nil, err
	}
	var ownerTeam sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT team_id FROM core.users WHERE email = $1 FOR UPDATE`, ownerEmail,
	).Scan(&ownerTeam); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	team := strings.TrimSpace(ownerTeam.String)
	if team != "" {
		if err := lockTeamNamesTx(ctx, tx, team); err != nil {
			return nil, err
		}
	}

	var (
		archivedAt     sql.NullInt64
		lockdown       bool
		curMultiplayer bool
		partRaw        string
		exclRaw        string
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT archived_at, lockdown, multiplayer, COALESCE(multiplayer_participants, '[]'), COALESCE(multiplayer_excluded, '[]')
		   FROM conversations
		  WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL
		    FOR UPDATE`,
		convID, ownerEmail,
	).Scan(&archivedAt, &lockdown, &curMultiplayer, &partRaw, &exclRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConversationNotFound
		}
		return nil, err
	}

	curParticipants, curExcluded := scanEmailJSONArray(partRaw), scanEmailJSONArray(exclRaw)
	multiplayer, nextParticipants, nextExcluded := mutate(curMultiplayer, curParticipants, curExcluded)
	if multiplayer && archivedAt.Valid {
		return nil, ErrArchivedNotShareable
	}
	// Anyone explicitly excluded is removed from explicit participants so the
	// two lists never contradict each other.
	if len(nextExcluded) > 0 && len(nextParticipants) > 0 {
		filtered := make([]string, 0, len(nextParticipants))
		for _, p := range nextParticipants {
			if !containsEmail(nextExcluded, p) {
				filtered = append(filtered, p)
			}
		}
		nextParticipants = filtered
	}
	// A Lockdown chat is never opened to anyone: under FLEET_LOCKDOWN_ONLY
	// that is every chat, including one made before the switch whose own
	// column is false and whose Multiplayer settings predate it. Its owner may
	// still narrow those (turn Multiplayer off, remove people), which is all
	// the share dialog offers on such a chat; anything that would admit
	// someone the stored settings did not, now or once Multiplayer or the
	// switch is turned on again, is refused, whether or not this write
	// leaves Multiplayer on.
	sealed := lockdown || s.lockdownOnly
	if sealed && ((multiplayer && !curMultiplayer) ||
		multiplayerListsWiden(curParticipants, curExcluded, nextParticipants, nextExcluded)) {
		return nil, ErrArchivedNotShareable
	}

	partJSON := marshalEmailSlice(nextParticipants)
	exclJSON := marshalEmailSlice(nextExcluded)

	var res sql.Result
	switch {
	case multiplayer && sealed:
		// Narrowing a sealed chat that was in Multiplayer before the switch
		// (the check above refused anything else): only the lists change.
		// The team stamp is left as it is, never set to the owner's team now,
		// which would open the chat's read-only team view to that team.
		res, err = tx.ExecContext(ctx, `
			UPDATE conversations SET
				multiplayer_participants = $1,
				multiplayer_excluded = $2,
				updated_at = $3
			WHERE id = $4 AND user_email = $5 AND deleted_at IS NULL AND archived_at IS NULL`,
			partJSON, exclJSON, now, convID, ownerEmail,
		)
	case !multiplayer:
		// Turning off multiplayer clears multiplayer = FALSE. Preserve
		// team_visible and the team audience stamp ONLY when the conversation
		// currently lives in a project that is actually shared with that same
		// team; unfiled chats and personal-project chats become private again.
		res, err = tx.ExecContext(ctx, `
			UPDATE conversations SET
				multiplayer = FALSE,
				multiplayer_participants = $1,
				multiplayer_excluded = $2,
				team_visible = CASE
					WHEN EXISTS (
						SELECT 1 FROM projects p
						JOIN teams t ON t.name = p.team_id
						WHERE p.id = conversations.project_id
						  AND p.team_id = conversations.team_shared_with
						  AND t.id = conversations.team_shared_with_id
					) THEN team_visible
					ELSE FALSE
				END,
				team_shared_with = CASE
					WHEN EXISTS (
						SELECT 1 FROM projects p
						JOIN teams t ON t.name = p.team_id
						WHERE p.id = conversations.project_id
						  AND p.team_id = conversations.team_shared_with
						  AND t.id = conversations.team_shared_with_id
					) THEN team_shared_with
					ELSE NULL
				END,
				team_shared_with_id = CASE
					WHEN EXISTS (
						SELECT 1 FROM projects p
						JOIN teams t ON t.name = p.team_id
						WHERE p.id = conversations.project_id
						  AND p.team_id = conversations.team_shared_with
						  AND t.id = conversations.team_shared_with_id
					) THEN team_shared_with_id
					ELSE NULL
				END,
				updated_at = $3
			WHERE id = $4 AND user_email = $5 AND deleted_at IS NULL`,
			partJSON, exclJSON, now, convID, ownerEmail,
		)
	case team != "":
		res, err = tx.ExecContext(ctx, `
			WITH t AS (
				INSERT INTO teams (name, created_at) VALUES ($1, $2)
				ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
				RETURNING id
			)
			UPDATE conversations SET
				multiplayer = TRUE,
				multiplayer_participants = $3,
				multiplayer_excluded = $4,
				team_visible = TRUE,
				team_shared_with = $1,
				team_shared_with_id = (SELECT id FROM t),
				updated_at = $2
			WHERE id = $5 AND user_email = $6 AND deleted_at IS NULL AND archived_at IS NULL AND lockdown = FALSE`,
			team, now, partJSON, exclJSON, convID, ownerEmail,
		)
	default:
		res, err = tx.ExecContext(ctx, `
			UPDATE conversations SET
				multiplayer = TRUE,
				multiplayer_participants = $1,
				multiplayer_excluded = $2,
				updated_at = $3
			WHERE id = $4 AND user_email = $5 AND deleted_at IS NULL AND archived_at IS NULL AND lockdown = FALSE`,
			partJSON, exclJSON, now, convID, ownerEmail,
		)
	}
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, ErrConversationNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	updated, err := s.Get(ctx, ownerEmail, convID)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, ErrConversationNotFound
	}
	return updated, nil
}

// multiplayerListsWiden reports whether moving a chat's Multiplayer lists
// from (curParticipants, curExcluded) to (nextParticipants, nextExcluded)
// could admit someone who was not admitted before: naming a participant who
// was not one (or was excluded), or dropping an exclusion.
func multiplayerListsWiden(curParticipants, curExcluded, nextParticipants, nextExcluded []string) bool {
	for _, p := range nextParticipants {
		if !containsEmail(curParticipants, p) || containsEmail(curExcluded, p) {
			return true
		}
	}
	for _, e := range curExcluded {
		if !containsEmail(nextExcluded, e) {
			return true
		}
	}
	return false
}

// lockAndVerifyOwnedOrMultiplayerTx locks the conversation row for convID and
// verifies that callerEmail is its owner or an authorized multiplayer
// participant, returning the conversation owner's email. A participant's write
// marks the chat as holding outside input.
type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) lockAndVerifyOwnedOrMultiplayerTx(ctx context.Context, tx *sql.Tx, callerEmail, convID string) (string, error) {
	callerEmail = normalizeEmail(callerEmail)
	// The caller's account row first (key-share, when there is one: a chat a
	// webhook started may belong to an address with none), then the
	// conversation row — the order DeleteUser takes them in. A write for an
	// account being deleted therefore either commits before the deletion
	// starts, and the deletion removes it, or waits for it and finds no
	// account (canParticipateInMultiplayer) or no conversation.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM core.users WHERE email = $1 FOR KEY SHARE`, callerEmail); err != nil {
		return "", err
	}
	var (
		ownerEmail   string
		multiplayer  bool
		partRaw      string
		exclRaw      string
		sharedTeam   sql.NullString
		sharedTeamID sql.NullInt64
		archivedAt   sql.NullInt64
		lockdown     bool
	)
	err := tx.QueryRowContext(ctx, `
		SELECT user_email, COALESCE(multiplayer, FALSE),
		       COALESCE(multiplayer_participants, '[]'), COALESCE(multiplayer_excluded, '[]'),
		       team_shared_with, team_shared_with_id, archived_at, COALESCE(lockdown, FALSE)
		  FROM conversations
		 WHERE id = $1 AND deleted_at IS NULL
		 FOR UPDATE`, convID,
	).Scan(&ownerEmail, &multiplayer, &partRaw, &exclRaw, &sharedTeam, &sharedTeamID, &archivedAt, &lockdown)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrConversationNotFound
	}
	if err != nil {
		return "", err
	}
	if normalizeEmail(ownerEmail) == callerEmail {
		return ownerEmail, nil
	}
	var archPtr *int64
	if archivedAt.Valid {
		archPtr = &archivedAt.Int64
	}
	c := &Conversation{
		ID:                      convID,
		UserEmail:               ownerEmail,
		Multiplayer:             multiplayer,
		MultiplayerParticipants: scanEmailJSONArray(partRaw),
		MultiplayerExcluded:     scanEmailJSONArray(exclRaw),
		ArchivedAt:              archPtr,
		Lockdown:                lockdown,
	}
	if !s.canParticipateInMultiplayer(ctx, tx, callerEmail, c, strings.TrimSpace(sharedTeam.String), sharedTeamID) {
		return "", ErrConversationNotFound
	}
	// A participant can put text into the chat without a turn of their own: a
	// patrol they write, a card they answer (outside_input, ADR-0129).
	if _, err := tx.ExecContext(ctx, markOutsideInputSQL, convID); err != nil {
		return "", err
	}
	return ownerEmail, nil
}

// GetMultiplayerConversation returns the conversation when convID has
// multiplayer = TRUE (and is not deleted, archived, or lockdown) AND
// callerEmail is allowed to participate in it. Returns (nil, nil) otherwise.
func (s *Store) GetMultiplayerConversation(ctx context.Context, callerEmail, convID string) (*Conversation, error) {
	callerEmail = normalizeEmail(callerEmail)
	if callerEmail == "" || convID == "" {
		return nil, nil
	}
	c, err := scanConversation(s.db.QueryRowContext(ctx,
		`SELECT `+conversationColumns+`
		 FROM conversations
		 WHERE id = $1 AND deleted_at IS NULL AND archived_at IS NULL AND multiplayer = TRUE AND lockdown = FALSE`,
		convID,
	))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var (
		partRaw      string
		exclRaw      string
		sharedTeam   sql.NullString
		sharedTeamID sql.NullInt64
	)
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(multiplayer_participants, '[]'), COALESCE(multiplayer_excluded, '[]'), team_shared_with, team_shared_with_id
		   FROM conversations
		  WHERE id = $1 AND deleted_at IS NULL AND archived_at IS NULL AND multiplayer = TRUE AND lockdown = FALSE`,
		convID,
	).Scan(&partRaw, &exclRaw, &sharedTeam, &sharedTeamID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	c.MultiplayerParticipants = scanEmailJSONArray(partRaw)
	c.MultiplayerExcluded = scanEmailJSONArray(exclRaw)
	if !s.canParticipateInMultiplayer(ctx, s.db, callerEmail, &c, strings.TrimSpace(sharedTeam.String), sharedTeamID) {
		return nil, nil
	}
	if normalizeEmail(c.UserEmail) != callerEmail {
		// Never leak owner-private fields to a non-owner participant in HTTP
		// JSON responses, while retaining an unexported (`json:"-"`) copy of
		// the enabled optional connector names so participant turns can mount
		// connectors they also have access to, and scoping MCPAccounts to this
		// participant's own persisted seat overrides.
		c.ParticipantOptionalMCPServers = c.OptionalMCPServersEnabled
		c.OptionalMCPServersEnabled = nil
		c.Labels = nil
		c.ShareToken = ""
		c.ParentConversationID = ""
		c.MCPAccounts = filterParticipantMCPAccounts(c.RawMCPAccounts, callerEmail)
		c.AutoApprove = false
		c.ApprovalMode = ""
	}
	return &c, nil
}

// multiplayerCaller is what the Multiplayer access rule needs to know about
// the person asking. It depends on nobody's chat, so a listing reads it once
// (loadMultiplayerCaller) and decides every row from it.
type multiplayerCaller struct {
	email string
	// enabled is false for a disabled account and for an address with none.
	enabled bool
	role    string
	team    string
	// teamID is the id the caller's team name stands for now; not valid when
	// the caller has no team or no team holds the name.
	teamID sql.NullInt64
}

// loadMultiplayerCaller reads callerEmail's account row and, for a team
// member, the team's current id. An address with no account is not an error:
// the zero account it returns is admitted nowhere but to its own chats.
func loadMultiplayerCaller(ctx context.Context, q rowQueryer, callerEmail string) (multiplayerCaller, error) {
	caller := multiplayerCaller{email: normalizeEmail(callerEmail)}
	if caller.email == "" {
		return caller, nil
	}
	var team sql.NullString
	err := q.QueryRowContext(ctx,
		`SELECT enabled, role, team_id FROM core.users WHERE email = $1`, caller.email,
	).Scan(&caller.enabled, &caller.role, &team)
	if errors.Is(err, sql.ErrNoRows) {
		return multiplayerCaller{email: caller.email}, nil
	}
	if err != nil {
		return multiplayerCaller{email: caller.email}, err
	}
	caller.team = strings.TrimSpace(team.String)
	if caller.team == "" {
		return caller, nil
	}
	err = q.QueryRowContext(ctx, `SELECT id FROM teams WHERE name = $1`, caller.team).Scan(&caller.teamID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return multiplayerCaller{email: caller.email}, err
	}
	return caller, nil
}

// canParticipateInMultiplayer applies the access rule (multiplayerAdmits) to
// one chat. q is the transaction when the caller holds one. An account that
// cannot be read takes part in nobody else's chat.
func (s *Store) canParticipateInMultiplayer(ctx context.Context, q rowQueryer, callerEmail string, c *Conversation, sharedTeam string, sharedTeamID sql.NullInt64) bool {
	caller, err := loadMultiplayerCaller(ctx, q, callerEmail)
	if err != nil {
		caller = multiplayerCaller{email: normalizeEmail(callerEmail)}
	}
	return multiplayerAdmits(caller, c, sharedTeam, sharedTeamID, s.lockdownOnly)
}

// multiplayerAdmits is the Multiplayer access rule: whether caller may take
// part in c, which is stamped to sharedTeam (and sharedTeamID). It reads
// nothing, so a listing can ask it for every row while its rows are open.
// lockdownOnly is the store's FLEET_LOCKDOWN_ONLY (Store.lockdownOnly): under
// it every chat is a Lockdown chat, whatever its own column says, and a
// Lockdown chat admits nobody.
func multiplayerAdmits(caller multiplayerCaller, c *Conversation, sharedTeam string, sharedTeamID sql.NullInt64, lockdownOnly bool) bool {
	if caller.email == "" || c == nil || !c.Multiplayer || c.ArchivedAt != nil || c.Lockdown || lockdownOnly {
		return false
	}
	if caller.email == normalizeEmail(c.UserEmail) {
		return true
	}
	// Explicitly removed by the owner.
	if containsEmail(c.MultiplayerExcluded, caller.email) {
		return false
	}
	// Require a live, enabled non-viewer user row so a deleted, disabled, or
	// read-only viewer user cannot gain interactive multiplayer access through
	// a pre-revocation session cookie, explicit participant list, or teamless
	// conversation.
	if !caller.enabled || caller.role == RoleViewer {
		return false
	}
	// Explicitly added by the owner.
	if containsEmail(c.MultiplayerParticipants, caller.email) {
		return true
	}
	// Default whole-team / whole-fleet inclusion:
	// - When the conversation is stamped to a specific team (sharedTeam != ""),
	//   only members of that same team are included by default (plus anyone
	//   explicitly added in MultiplayerParticipants above). The stamped id must
	//   be the team's id now: a team deleted and formed again under the same
	//   name is another team.
	// - When the conversation has no team stamp (sharedTeam == ""), anyone on
	//   this Fleet instance can participate unless excluded.
	if sharedTeam != "" {
		if caller.team != sharedTeam {
			return false
		}
		if sharedTeamID.Valid && caller.teamID != sharedTeamID {
			return false
		}
	}
	return true
}

// ListMultiplayerRoster returns the sorted list of enabled user emails on the
// conversation's team (or on the Fleet instance) so the Share / Multiplayer
// dialog can show who has access and let the owner remove or add people at will.
func (s *Store) ListMultiplayerRoster(ctx context.Context, callerEmail, convID string) ([]string, error) {
	callerEmail = normalizeEmail(callerEmail)
	conv, err := s.Get(ctx, callerEmail, convID)
	if err != nil {
		return nil, err
	}
	if conv == nil {
		conv, err = s.GetMultiplayerConversation(ctx, callerEmail, convID)
		if err != nil || conv == nil {
			return nil, ErrConversationNotFound
		}
	}
	var sharedTeam sql.NullString
	_ = s.db.QueryRowContext(ctx, `SELECT team_shared_with FROM conversations WHERE id = $1 AND deleted_at IS NULL`, convID).Scan(&sharedTeam)
	team := strings.TrimSpace(sharedTeam.String)
	if !conv.Multiplayer && team == "" {
		var ownerTeam sql.NullString
		_ = s.db.QueryRowContext(ctx, `SELECT team_id FROM core.users WHERE email = $1`, normalizeEmail(conv.UserEmail)).Scan(&ownerTeam)
		team = strings.TrimSpace(ownerTeam.String)
	}

	// Everyone on the team (or the instance), and the people the chat names —
	// the caller, participants and exclusions — whatever their team, in one
	// read. A stored entry holding a NUL (written before entries were checked)
	// names no account and cannot be sent to Postgres.
	named := make([]string, 0, 1+len(conv.MultiplayerParticipants)+len(conv.MultiplayerExcluded))
	for _, list := range [][]string{{callerEmail}, conv.MultiplayerParticipants, conv.MultiplayerExcluded} {
		for _, e := range list {
			if e = normalizeEmail(e); e != "" && !strings.ContainsRune(e, 0) {
				named = append(named, e)
			}
		}
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT email FROM core.users
		WHERE enabled = TRUE
		  AND role <> 'viewer'
		  AND ($1 = '' OR team_id = $1 OR email = ANY($2::text[]))`, team, named)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var out []string
	add := func(e string) {
		e = normalizeEmail(e)
		if e != "" && !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	add(conv.UserEmail)
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		add(e)
	}
	sort.Strings(out)
	return out, rows.Err()
}

// ListSharedAndMultiplayerConversations returns all active conversations owned
// by other users that the caller can access via either Multiplayer mode or
// read-only team visibility. Unlike ListTeamConversations, a caller without a
// team_id gets their accessible multiplayer conversations (or an empty slice)
// instead of ErrNoTeam.
func (s *Store) ListSharedAndMultiplayerConversations(ctx context.Context, callerEmail string) ([]Conversation, error) {
	return s.sharedAndMultiplayerConversations(ctx, callerEmail, "")
}

// SharedOrMultiplayerConversation returns convID as
// ListSharedAndMultiplayerConversations lists it for the caller, or nil when
// it is not in that set. It runs the same query, narrowed to the one
// conversation, so the rule has one copy and the answer does not depend on
// how long the caller's list is. The row is the caller's view of the chat:
// Multiplayer is false for a reader excluded from (or not admitted to) a
// Multiplayer chat they can still read as a team chat.
func (s *Store) SharedOrMultiplayerConversation(ctx context.Context, callerEmail, convID string) (*Conversation, error) {
	if strings.TrimSpace(convID) == "" {
		return nil, nil
	}
	got, err := s.sharedAndMultiplayerConversations(ctx, callerEmail, convID)
	if err != nil || len(got) == 0 {
		return nil, err
	}
	return &got[0], nil
}

// sharedAndMultiplayerConversations is the listing, optionally narrowed to
// one conversation (onlyID != "").
func (s *Store) sharedAndMultiplayerConversations(ctx context.Context, callerEmail, onlyID string) ([]Conversation, error) {
	callerEmail = normalizeEmail(callerEmail)
	if callerEmail == "" {
		return []Conversation{}, nil
	}
	// Read once, before the listing's rows are open: a read per row would
	// need a second pool connection while the rows hold one, and enough
	// listings at once then wait for each other with the pool empty. A failed
	// read fails the listing: answering it as "takes part in nothing" would
	// drop the caller's Multiplayer chats from the list as if access had been
	// taken away.
	caller, err := loadMultiplayerCaller(ctx, s.db, callerEmail)
	if err != nil {
		return nil, err
	}
	if !caller.enabled {
		return []Conversation{}, nil
	}
	callerTeam := caller.team
	// The participant and excluded lists are JSON text. A list stored with
	// the \u0000 sequence (an entry written before participants were checked)
	// cannot be cast to jsonb, and one such row would fail the whole query,
	// so it is not cast: the CASE reads it the way that never grants access
	// — an exclusion list excludes the caller, a participant list does not
	// name them. The rows' exact lists are still decoded in Go
	// (scanEmailJSONArray), which reads the sequence.
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+conversationColumns+`, COALESCE(c.team_shared_with, ''), c.team_shared_with_id
		FROM conversations c
		WHERE c.deleted_at IS NULL
		  AND c.archived_at IS NULL
		  AND c.lockdown = FALSE
		  AND c.user_email <> $1
		  AND (
		    (c.multiplayer = TRUE
		      AND NOT COALESCE(CASE WHEN strpos(c.multiplayer_excluded, '\u0000') = 0 THEN c.multiplayer_excluded::jsonb ? $1 END, TRUE)
		      AND (
		        COALESCE(CASE WHEN strpos(c.multiplayer_participants, '\u0000') = 0 THEN c.multiplayer_participants::jsonb ? $1 END, FALSE)
		        OR COALESCE(c.team_shared_with, '') = ''
		        OR ($2 <> '' AND c.team_shared_with = $2 AND (c.team_shared_with_id IS NULL OR c.team_shared_with_id = (SELECT t.id FROM teams t WHERE t.name = $2)))
		      )
		    )
		    OR (c.team_visible = TRUE AND $2 <> '' AND c.team_shared_with = $2 AND c.team_shared_with_id = (SELECT t.id FROM teams t WHERE t.name = $2))
		  )
		  AND ($3 = '' OR c.id = $3)
		ORDER BY c.updated_at DESC, c.id DESC`,
		callerEmail, callerTeam, onlyID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		var optionalRaw []byte
		var approvalTimeout sql.NullInt64
		var thinkingRaw []byte
		var accountsRaw []byte
		var mpParticipantsRaw, mpExcludedRaw string
		var sharedTeam string
		var sharedTeamID sql.NullInt64
		if err := rows.Scan(
			&c.ID, &c.UserEmail, &c.Title, &c.Persona, &c.Model, &c.Pinned, &c.Lockdown,
			&c.CreatedAt, &c.UpdatedAt, &c.ArchivedAt, &c.TitleLocked, &optionalRaw,
			textArray{&c.Labels}, &approvalTimeout, &c.ShareToken, &c.ParentConversationID,
			&c.BranchPointMessageID, &thinkingRaw, &c.ProjectID, &accountsRaw,
			&c.TeamVisible, &c.AutoApprove, &c.ApprovalMode, &c.Multiplayer, &mpParticipantsRaw, &mpExcludedRaw,
			&sharedTeam, &sharedTeamID,
		); err != nil {
			return nil, err
		}
		c.MultiplayerParticipants = scanEmailJSONArray(mpParticipantsRaw)
		c.MultiplayerExcluded = scanEmailJSONArray(mpExcludedRaw)
		if c.Multiplayer {
			if containsEmail(c.MultiplayerExcluded, callerEmail) || !multiplayerAdmits(caller, &c, strings.TrimSpace(sharedTeam), sharedTeamID, s.lockdownOnly) {
				if c.TeamVisible && callerTeam != "" && strings.TrimSpace(sharedTeam) == callerTeam {
					c.Multiplayer = false
				} else {
					continue
				}
			}
		}
		// Blank out owner-private fields before returning to a teammate.
		c.OptionalMCPServersEnabled = nil
		c.Labels = nil
		c.ShareToken = ""
		c.ParentConversationID = ""
		c.MCPAccounts = nil
		c.AutoApprove = false
		c.ApprovalMode = ""
		c.MultiplayerParticipants = nil
		c.MultiplayerExcluded = nil
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Pinned, in this listing, is the CALLER's pin (migration 0204), never
	// the owner's: the owner's pin is their own arrangement and no business
	// of a teammate's list. The caller's pinned chats come first, each group
	// most recent first as the query left it.
	if err := s.overlayViewerPins(ctx, callerEmail, out); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		pending, err := s.conversationsWithPendingApprovals(ctx, callerEmail)
		if err != nil {
			return nil, err
		}
		for i := range out {
			if out[i].Multiplayer {
				out[i].PendingApprovalCount = pending[out[i].ID]
			}
		}
	}
	return out, nil
}

// GetConversationOwnerAndMultiplayer returns the owner, multiplayer state, and
// participant/exclusion lists for convID regardless of caller so the HTTP
// server can reconcile live turns, SSE streams, queued inputs, and pending
// approvals after indirect audience changes (project/team/user updates).
func (s *Store) GetConversationOwnerAndMultiplayer(ctx context.Context, convID string) (*Conversation, error) {
	if s == nil || s.db == nil || convID == "" {
		return nil, nil
	}
	c, err := scanConversation(s.db.QueryRowContext(ctx,
		`SELECT `+conversationColumns+` FROM conversations WHERE id = $1 AND deleted_at IS NULL`,
		convID,
	))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// ListActiveMultiplayerAndPendingConversationIDs returns conversation IDs that
// are currently multiplayer-enabled or have queued inputs / pending approvals /
// active schedules, used to reconcile access after indirect team/project/user
// changes.
func (s *Store) ListActiveMultiplayerAndPendingConversationIDs(ctx context.Context) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM conversations WHERE deleted_at IS NULL AND archived_at IS NULL AND multiplayer = TRUE
		UNION
		SELECT DISTINCT conversation_id FROM chat_input_queue WHERE state = 'queued'
		UNION
		SELECT DISTINCT conversation_id FROM approvals WHERE status = 'pending' OR (status = 'approved' AND is_err IS NULL)
		UNION
		SELECT DISTINCT conversation_id FROM `+chatSchedulesTable+` WHERE status IN ('active', 'paused')
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// scrubMultiplayerListsInGo removes email from the multiplayer lists Postgres
// cannot cast to jsonb (stored with the \u0000 sequence; see
// ListSharedAndMultiplayerConversations),
// which DeleteUser's statement leaves alone: it decodes them in Go, drops the
// account's entries and writes the rest back, so an account later created with
// the same email inherits no invitation or exclusion from them either.
func scrubMultiplayerListsInGo(ctx context.Context, tx *sql.Tx, email string) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, multiplayer_participants, multiplayer_excluded FROM conversations
		 WHERE strpos(multiplayer_participants, '\u0000') > 0 OR strpos(multiplayer_excluded, '\u0000') > 0
		 FOR UPDATE`)
	if err != nil {
		return err
	}
	type scrubbed struct {
		id                     string
		participants, excluded sql.NullString // NULL stays NULL
	}
	var changed []scrubbed
	for rows.Next() {
		var id string
		var participants, excluded sql.NullString
		if err := rows.Scan(&id, &participants, &excluded); err != nil {
			_ = rows.Close()
			return err
		}
		var pChanged, eChanged bool
		participants.String, pChanged = dropEmailFromJSONList(participants.String, email)
		excluded.String, eChanged = dropEmailFromJSONList(excluded.String, email)
		if pChanged || eChanged {
			changed = append(changed, scrubbed{id, participants, excluded})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, c := range changed {
		if _, err := tx.ExecContext(ctx,
			`UPDATE conversations SET multiplayer_participants = $2, multiplayer_excluded = $3 WHERE id = $1`,
			c.id, c.participants, c.excluded); err != nil {
			return err
		}
	}
	return nil
}

// dropEmailFromJSONList returns the JSON email list raw without email's
// entries, and whether any were removed; raw that does not decode is returned
// unchanged.
func dropEmailFromJSONList(raw, email string) (string, bool) {
	var list []string
	if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &list) != nil {
		return raw, false
	}
	kept := list[:0]
	for _, e := range list {
		if normalizeEmail(e) != email {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(list) {
		return raw, false
	}
	return marshalEmailSlice(kept), true
}
