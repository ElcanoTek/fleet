// An operator's view of everyone's personal memories (`fleet memory`,
// ADR-0130): count and list them, find what several people have saved, and
// clean up. Project memories (Team learnings) are their project's and are not
// touched here, except that one can be added (AdminPromoteMemory).
//
// Every change takes apply. Without it the change runs in a transaction that
// is rolled back, so a preview is what the change would do, by the same code.
// An applied change is recorded in chat.admin_actions in its own transaction,
// naming the person and the memories' ids, never their text.

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/memtext"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/plural"
)

// Where a personal memory stands. Exactly one applies.
const (
	MemoryStatusActive   = "active"   // saved, and may be used in a turn
	MemoryStatusProposed = "proposed" // suggested, waiting for its user's answer
	MemoryStatusExpired  = "expired"  // saved, past its end date
	MemoryStatusRetired  = "retired"
)

// memoryStatusSQL is AdminMemory.Status for a chat.memories row aliased m,
// at $1 (unix seconds). It must agree with Memory.Retired and Memory.Expired.
const memoryStatusSQL = `CASE WHEN m.retired_at IS NOT NULL THEN 'retired'
	WHEN m.source = 'proposed' THEN 'proposed'
	WHEN m.valid_to > 0 AND m.valid_to < $1 THEN 'expired'
	ELSE 'active' END`

// memoryStatusMemoriesSQL is memoryStatusSQL for an unaliased chat.memories
// query, keeping the table name "memories" visible to memoryTeamChatsColumn.
const memoryStatusMemoriesSQL = `CASE WHEN memories.retired_at IS NOT NULL THEN 'retired'
	WHEN memories.source = 'proposed' THEN 'proposed'
	WHEN memories.valid_to > 0 AND memories.valid_to < $1 THEN 'expired'
	ELSE 'active' END`

// AdminMemory is one personal memory as an operator sees it.
type AdminMemory struct {
	ID             string `json:"id"`
	User           string `json:"user"`
	Status         string `json:"status"`
	Kind           string `json:"kind"`
	Origin         string `json:"origin"`
	Pinned         bool   `json:"pinned"`
	TeamChats      bool   `json:"team_chats"`
	ValidTo        *int64 `json:"valid_to,omitempty"`
	RetiredAt      *int64 `json:"retired_at,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
	Content        string `json:"content"`
}

func adminMemory(m *Memory, now time.Time) AdminMemory {
	status := MemoryStatusActive
	switch {
	case m.Retired():
		status = MemoryStatusRetired
	case m.Source == memorySourceProposed:
		status = MemoryStatusProposed
	case m.Expired(now):
		status = MemoryStatusExpired
	}
	return AdminMemory{
		ID: m.ID, User: m.UserEmail, Status: status, Kind: m.Kind, Origin: m.Origin, Pinned: m.Pinned,
		TeamChats: m.TeamChats, ValidTo: m.ValidTo, RetiredAt: m.RetiredAt, ConversationID: m.ConversationID,
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, Content: m.Content,
	}
}

// AdminMemoryFilter selects personal memories; a zero field selects all.
type AdminMemoryFilter struct {
	User   string
	Status string
	Origin string
	Kind   string
	// Search is text the content contains, in any case.
	Search string
	// Limit is the most rows returned, 0 for all.
	Limit int
}

// AdminListMemories returns the memories f selects, by person and newest
// first, and how many there are without the limit.
func (s *Store) AdminListMemories(ctx context.Context, f AdminMemoryFilter) ([]AdminMemory, int, error) {
	now := time.Now()
	where := ` FROM chat.memories m WHERE m.project_id IS NULL
		AND ($2 = '' OR m.user_email = $2)
		AND ($3 = '' OR ` + memoryStatusSQL + ` = $3)
		AND ($4 = '' OR m.origin = $4) AND ($5 = '' OR m.kind = $5)
		AND ($6 = '' OR strpos(lower(m.content), lower($6)) > 0)`
	args := []any{now.Unix(), pgtext.EmailKey(f.User), f.Status, f.Origin, f.Kind, pgtext.Content(f.Search)}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	var limit *int
	if f.Limit > 0 {
		limit = &f.Limit
	}
	found, err := queryMemories(ctx, s.db,
		`SELECT `+memoryColumns+` FROM chat.memories WHERE id IN (SELECT m.id`+where+`)
		 ORDER BY user_email, created_at DESC, id LIMIT $7`, append(args, limit)...)
	if err != nil {
		return nil, 0, err
	}
	out := make([]AdminMemory, len(found))
	for i, m := range found {
		out[i] = adminMemory(m, now)
	}
	return out, total, nil
}

func queryMemories(ctx context.Context, db interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, query string, args ...any) ([]*Memory, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AdminMemoryCounts counts one person's personal memories, or everyone's.
type AdminMemoryCounts struct {
	Active      int `json:"active"`
	Pinned      int `json:"pinned"`       // of the active ones
	TeamChats   int `json:"team_chats"`   // of the active ones: allowed in their team's chats
	PendingAuto int `json:"pending_auto"` // suggested by the post-turn extractor
	PendingTool int `json:"pending_tool"` // suggested by the assistant in a turn
	Expired     int `json:"expired"`
	Retired     int `json:"retired"`
}

// AdminMemoryUser is one person's counts. OverCap: they have more active
// memories than one turn is given (MemoryInjectionCap).
type AdminMemoryUser struct {
	User string `json:"user"`
	AdminMemoryCounts
	OverCap bool `json:"over_cap"`
}

// AdminMemoryTotals counts everyone together.
type AdminMemoryTotals struct {
	Users int `json:"users"`
	AdminMemoryCounts
	OverCap int `json:"over_cap"` // people, not memories
}

// AdminMemorySummary is the counts of everyone who has a personal memory.
type AdminMemorySummary struct {
	InjectionCap int               `json:"injection_cap"`
	Users        []AdminMemoryUser `json:"users"`
	Totals       AdminMemoryTotals `json:"totals"`
}

// AdminMemorySummary counts personal memories per person, those with the most
// waiting suggestions first; user "" is everyone.
func (s *Store) AdminMemorySummary(ctx context.Context, user string) (AdminMemorySummary, error) {
	out := AdminMemorySummary{InjectionCap: MemoryInjectionCap, Users: []AdminMemoryUser{}}
	rows, err := s.db.QueryContext(ctx,
		`SELECT user_email,
			count(*) FILTER (WHERE status = 'active'),
			count(*) FILTER (WHERE status = 'active' AND pinned),
			count(*) FILTER (WHERE status = 'active' AND team_chats),
			count(*) FILTER (WHERE status = 'proposed' AND origin = 'auto'),
			count(*) FILTER (WHERE status = 'proposed' AND origin <> 'auto'),
			count(*) FILTER (WHERE status = 'expired'),
			count(*) FILTER (WHERE status = 'retired')
		 FROM (SELECT m.user_email, m.pinned, m.origin, `+memoryStatusSQL+` AS status,
		              m.team_chats_team_id <> '' AND t.id IS NOT NULL AS team_chats
		         FROM chat.memories m
		         LEFT JOIN core.users u ON u.email = m.user_email
		         LEFT JOIN chat.teams t ON t.name = u.team_id AND t.id::text = m.team_chats_team_id
		        WHERE m.project_id IS NULL AND ($2 = '' OR m.user_email = $2)) x
		 GROUP BY user_email`, time.Now().Unix(), pgtext.EmailKey(user))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var u AdminMemoryUser
		if err := rows.Scan(&u.User, &u.Active, &u.Pinned, &u.TeamChats, &u.PendingAuto, &u.PendingTool, &u.Expired, &u.Retired); err != nil {
			return out, err
		}
		u.OverCap = u.Active > MemoryInjectionCap
		out.Users = append(out.Users, u)
		t := &out.Totals
		t.Users++
		t.Active += u.Active
		t.Pinned += u.Pinned
		t.TeamChats += u.TeamChats
		t.PendingAuto += u.PendingAuto
		t.PendingTool += u.PendingTool
		t.Expired += u.Expired
		t.Retired += u.Retired
		if u.OverCap {
			t.OverCap++
		}
	}
	slices.SortFunc(out.Users, func(a, b AdminMemoryUser) int {
		return cmp.Or(cmp.Compare(b.PendingAuto+b.PendingTool, a.PendingAuto+a.PendingTool),
			cmp.Compare(b.Active, a.Active), cmp.Compare(a.User, b.User))
	})
	return out, rows.Err()
}

// AdminMemoryCluster is one rule that several people have each saved.
type AdminMemoryCluster struct {
	// Content is the wording most of them use (the newest of equals).
	Content string   `json:"content"`
	Users   int      `json:"users"`
	Emails  []string `json:"emails"`
	Kinds   []string `json:"kinds"`
	// Exact: all of them use the same words. Otherwise the members were
	// grouped by the words they share, and are worth reading.
	Exact   bool          `json:"exact"`
	Members []AdminMemory `json:"members"`
}

// AdminCommonMemories groups the active memories that at least minUsers
// people have, most people first; kind "" is every kind.
func (s *Store) AdminCommonMemories(ctx context.Context, minUsers int, kind string) ([]AdminMemoryCluster, error) {
	memories, _, err := s.AdminListMemories(ctx, AdminMemoryFilter{Status: MemoryStatusActive, Kind: kind})
	if err != nil {
		return nil, err
	}
	return clusterMemories(memories, minUsers), nil
}

// clusterMemories first groups memories with the same words, then adds each
// group to the first more widely used one it rewords (memtext.SameRule). It
// is compared with that group's wording only, not with every member: chains of
// near matches would otherwise end up joining rules that share nothing.
func clusterMemories(memories []AdminMemory, minUsers int) []AdminMemoryCluster {
	type group struct {
		fact    memtext.Fact
		members []AdminMemory
		users   map[string]bool
		exact   bool
	}
	byText := map[string]*group{}
	var groups []*group
	for i := range memories {
		m := memories[i]
		key := exactMemoryKey(m.Content)
		if key == "" {
			continue
		}
		g := byText[key]
		if g == nil {
			g = &group{fact: memtext.Split(m.Content), users: map[string]bool{}, exact: true}
			byText[key] = g
			groups = append(groups, g)
		}
		g.members = append(g.members, m)
		g.users[m.User] = true
	}
	for _, g := range groups {
		slices.SortFunc(g.members, func(a, b AdminMemory) int {
			return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.ID, b.ID))
		})
	}
	slices.SortFunc(groups, func(a, b *group) int {
		return cmp.Or(cmp.Compare(len(b.users), len(a.users)),
			cmp.Compare(b.members[0].UpdatedAt, a.members[0].UpdatedAt), cmp.Compare(a.members[0].ID, b.members[0].ID))
	})
	var seeds []*group
	for _, g := range groups {
		i := slices.IndexFunc(seeds, func(seed *group) bool { return memtext.SameRule(seed.fact, g.fact) })
		if i < 0 {
			seeds = append(seeds, g)
			continue
		}
		seeds[i].members = append(seeds[i].members, g.members...)
		seeds[i].exact = false
		for u := range g.users {
			seeds[i].users[u] = true
		}
	}
	out := []AdminMemoryCluster{}
	for _, g := range seeds {
		if len(g.users) < minUsers {
			continue
		}
		c := AdminMemoryCluster{Content: g.members[0].Content, Users: len(g.users), Exact: g.exact, Members: g.members}
		for _, m := range g.members {
			c.Emails = append(c.Emails, m.User)
			c.Kinds = append(c.Kinds, m.Kind)
		}
		c.Emails = slices.Compact(slices.Sorted(slices.Values(c.Emails)))
		c.Kinds = slices.Compact(slices.Sorted(slices.Values(c.Kinds)))
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b AdminMemoryCluster) int { return cmp.Compare(b.Users, a.Users) })
	return out
}

// exactMemoryKey is a memory's text without what does not change it: case,
// spacing and the full stop at its end.
func exactMemoryKey(content string) string {
	return strings.TrimRight(strings.Join(strings.Fields(memtext.Normalize(content)), " "), ".!。 ")
}

// AdminMemoryRefusalError is an operator's request that cannot be carried out as
// asked, in words for them. It is not an InputError: those reach the browser,
// and are translated for it; these are only ever printed by the CLI.
type AdminMemoryRefusalError struct {
	text  string
	cause error // ErrMemoryNotFound, or nil
}

func (r *AdminMemoryRefusalError) Error() string { return r.text }
func (r *AdminMemoryRefusalError) Unwrap() error { return r.cause }

func refuseMemory(format string, args ...any) error {
	return &AdminMemoryRefusalError{text: fmt.Sprintf(format, args...)}
}

func memoryMissing(format string, args ...any) error {
	return &AdminMemoryRefusalError{text: fmt.Sprintf(format, args...), cause: ErrMemoryNotFound}
}

// adminMemoryTx runs one operator change, and undoes it unless apply is set.
func (s *Store) adminMemoryTx(ctx context.Context, a AdminActor, apply bool, fn func(tx *sql.Tx) error) error {
	if err := a.validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil || !apply {
		return err
	}
	return tx.Commit()
}

// recordMemoryActionsTx records one action per person whose memories changed.
func recordMemoryActionsTx(ctx context.Context, tx *sql.Tx, a AdminActor, action, reason, note string, changed []AdminMemory) error {
	const maxListed = 20
	byUser := map[string][]string{}
	for _, m := range changed {
		byUser[m.User] = append(byUser[m.User], m.ID)
	}
	for _, user := range slices.Sorted(maps.Keys(byUser)) {
		ids := byUser[user]
		detail := fmt.Sprintf("%s: %s", user, plural.Count(len(ids), "memory", "memories"))
		if note != "" {
			detail += ", " + note
		}
		detail += ": " + strings.Join(ids[:min(len(ids), maxListed)], " ")
		if len(ids) > maxListed {
			detail += fmt.Sprintf(" and %d more", len(ids)-maxListed)
		}
		if err := recordAdminAction(ctx, tx, a, action, "", "", oneLineReason(reason), detail); err != nil {
			return err
		}
	}
	return nil
}

// oneLineReason is cleanAdminReason for a change whose reason is optional.
func oneLineReason(reason string) string {
	r, err := cleanAdminReason(reason)
	if err != nil {
		return ""
	}
	return r
}

// lockAdminMemoriesTx returns the personal memories ids name, in that order,
// locked with their owners' accounts. An id may be shortened to a unique
// prefix of MinChatScheduleIDPrefix characters. One that names nothing, or
// more than one memory, fails them all.
func lockAdminMemoriesTx(ctx context.Context, tx *sql.Tx, ids []string) ([]*Memory, error) {
	full := make([]string, 0, len(ids))
	for _, raw := range ids {
		id, err := resolveMemoryIDTx(ctx, tx, raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(full, id) {
			full = append(full, id)
		}
	}
	if len(full) == 0 {
		return nil, refuseMemory("name at least one memory id")
	}
	// Account rows before memories, as in deleteMemories.
	if _, err := tx.ExecContext(ctx,
		`SELECT 1 FROM core.users WHERE email IN (SELECT user_email FROM chat.memories WHERE id = ANY($1::text[]))
		 ORDER BY email FOR KEY SHARE`, full); err != nil {
		return nil, err
	}
	found, err := queryMemories(ctx, tx,
		`SELECT `+memoryColumns+` FROM chat.memories WHERE id = ANY($1::text[]) AND project_id IS NULL ORDER BY id FOR UPDATE`, full)
	if err != nil {
		return nil, err
	}
	if len(found) != len(full) {
		return nil, memoryMissing("one of these memories was deleted just now; try again")
	}
	slices.SortFunc(found, func(a, b *Memory) int {
		return cmp.Compare(slices.Index(full, a.ID), slices.Index(full, b.ID))
	})
	return found, nil
}

func resolveMemoryIDTx(ctx context.Context, tx *sql.Tx, raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if utf8.RuneCountInString(id) < MinChatScheduleIDPrefix {
		return "", refuseMemory("memory %q: give the id or at least its first %d characters", id, MinChatScheduleIDPrefix)
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM chat.memories WHERE project_id IS NULL AND (id = $1 OR id LIKE $2)
		 ORDER BY (id = $1) DESC, id LIMIT 2`, id, likeEscape(id)+"%")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var full string
		if err := rows.Scan(&full); err != nil {
			return "", err
		}
		found = append(found, full)
	}
	switch {
	case rows.Err() != nil:
		return "", rows.Err()
	case len(found) == 0:
		return "", memoryMissing("%s names no personal memory", id)
	case len(found) > 1 && found[0] != id:
		return "", refuseMemory("memory %q: more than one id starts with that; give more of it", id)
	}
	return found[0], nil
}

// AdminMemoryChange is one memory an operator command names: what it was
// before and, unless Skipped says why it was left alone, that it changed.
type AdminMemoryChange struct {
	AdminMemory
	Skipped string `json:"skipped,omitempty"`
}

// The changes AdminChangeMemories makes.
const (
	AdminMemoryRetire  = "retire"
	AdminMemoryRestore = "restore"
	AdminMemoryDelete  = "delete"
)

// AdminChangeMemories retires, restores or deletes the personal memories ids
// name. A deleted suggestion is not recorded as the user's "Don't save": it
// was not their answer.
func (s *Store) AdminChangeMemories(ctx context.Context, a AdminActor, action string, ids []string, reason string, apply bool) ([]AdminMemoryChange, error) {
	var out []AdminMemoryChange
	err := s.adminMemoryTx(ctx, a, apply, func(tx *sql.Tx) error {
		found, err := lockAdminMemoriesTx(ctx, tx, ids)
		if err != nil {
			return err
		}
		out, err = changeMemoriesTx(ctx, tx, a, action, found, reason)
		return err
	})
	return out, err
}

// AdminRetireExpired retires the saved memories that are past their end date;
// user "" is everyone's.
func (s *Store) AdminRetireExpired(ctx context.Context, a AdminActor, user, reason string, apply bool) ([]AdminMemoryChange, error) {
	out := []AdminMemoryChange{}
	err := s.adminMemoryTx(ctx, a, apply, func(tx *sql.Tx) error {
		found, err := queryMemories(ctx, tx,
			`SELECT `+memoryColumns+` FROM chat.memories
			 WHERE project_id IS NULL AND ($2 = '' OR user_email = $2) AND `+memoryStatusMemoriesSQL+` = 'expired'
			 ORDER BY id FOR UPDATE`, time.Now().Unix(), pgtext.EmailKey(user))
		if err != nil || len(found) == 0 {
			return err
		}
		out, err = changeMemoriesTx(ctx, tx, a, AdminMemoryRetire, found, reason)
		slices.SortStableFunc(out, func(a, b AdminMemoryChange) int { return cmp.Compare(a.User, b.User) })
		return err
	})
	return out, err
}

func changeMemoriesTx(ctx context.Context, tx *sql.Tx, a AdminActor, action string, found []*Memory, reason string) ([]AdminMemoryChange, error) {
	now := time.Now()
	out := make([]AdminMemoryChange, len(found))
	var ids []string
	var changed []AdminMemory
	for i, m := range found {
		out[i].AdminMemory = adminMemory(m, now)
		switch {
		case action == AdminMemoryRetire && m.Retired():
			out[i].Skipped = "already retired"
		case action == AdminMemoryRetire && m.Source == memorySourceProposed:
			out[i].Skipped = "a suggestion still waiting for its user; use delete or purge-proposals"
		case action == AdminMemoryRestore && !m.Retired():
			out[i].Skipped = "not retired"
		default:
			ids = append(ids, m.ID)
			changed = append(changed, out[i].AdminMemory)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var query string
	args := []any{ids}
	switch action {
	case AdminMemoryRetire:
		query = `UPDATE chat.memories SET retired_at = $2, updated_at = $2 WHERE id = ANY($1::text[])`
		args = append(args, now.Unix())
	case AdminMemoryRestore:
		query = `UPDATE chat.memories SET retired_at = NULL, retired_by = NULL, updated_at = $2 WHERE id = ANY($1::text[])`
		args = append(args, now.Unix())
	case AdminMemoryDelete:
		query = `DELETE FROM chat.memories WHERE id = ANY($1::text[])`
	default:
		return nil, refuseMemory("unknown memory change %q", action)
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return nil, err
	}
	return out, recordMemoryActionsTx(ctx, tx, a, "memory_"+action, reason, "", changed)
}

// AdminMemoryPurge selects the suggestions still waiting for an answer.
type AdminMemoryPurge struct {
	User string
	// Origin is "auto", "tool" or "" for both.
	Origin    string
	OlderThan time.Duration
	// RecordDismissals remembers each as if its user had pressed "Don't
	// save", so the extractor does not suggest it again.
	RecordDismissals bool
	Reason           string
}

// AdminPurgeMemoryProposals deletes them, and returns them. A suggestion its
// user has retired is an answer, and stays.
func (s *Store) AdminPurgeMemoryProposals(ctx context.Context, a AdminActor, p AdminMemoryPurge, apply bool) ([]AdminMemory, error) {
	out := []AdminMemory{}
	err := s.adminMemoryTx(ctx, a, apply, func(tx *sql.Tx) error {
		now := time.Now()
		user := pgtext.EmailKey(p.User)
		if _, err := tx.ExecContext(ctx,
			`SELECT 1 FROM core.users WHERE ($1 = '' OR email = $1) AND email IN
				(SELECT user_email FROM chat.memories WHERE source = 'proposed')
			 ORDER BY email FOR KEY SHARE`, user); err != nil {
			return err
		}
		found, err := queryMemories(ctx, tx,
			`SELECT `+memoryColumns+` FROM chat.memories
			 WHERE project_id IS NULL AND source = 'proposed' AND retired_at IS NULL
			   AND ($1 = '' OR user_email = $1) AND ($2 = '' OR origin = $2) AND created_at <= $3
			 ORDER BY id FOR UPDATE`, user, p.Origin, now.Add(-p.OlderThan).Unix())
		if err != nil || len(found) == 0 {
			return err
		}
		ids := make([]string, len(found))
		chats, contents := map[string][]string{}, map[string][]string{}
		for i, m := range found {
			ids[i] = m.ID
			out = append(out, adminMemory(m, now))
			if m.ConversationID != "" {
				chats[m.UserEmail] = append(chats[m.UserEmail], m.ConversationID)
				contents[m.UserEmail] = append(contents[m.UserEmail], m.Content)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat.memories WHERE id = ANY($1::text[])`, ids); err != nil {
			return err
		}
		note := "dismissals not recorded"
		if p.RecordDismissals {
			note = "dismissals recorded"
			for _, email := range slices.Sorted(maps.Keys(chats)) {
				if err := recordDismissalsTx(ctx, tx, email, chats[email], contents[email]); err != nil {
					return err
				}
			}
		}
		return recordMemoryActionsTx(ctx, tx, a, "memory_purge_proposals", p.Reason, note, out)
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b AdminMemory) int {
		return cmp.Or(cmp.Compare(a.User, b.User), cmp.Compare(a.CreatedAt, b.CreatedAt))
	})
	return out, nil
}

// AdminEditMemory changes one personal memory and returns it before and
// after. patch.TeamChats true allows it in the chats of the team its owner is
// in now, and is refused when they are in none.
func (s *Store) AdminEditMemory(ctx context.Context, a AdminActor, id string, patch MemoryPatch, reason string, apply bool) (before, after AdminMemory, err error) {
	if patch.Content != nil {
		c := strings.TrimSpace(pgtext.Content(*patch.Content))
		if c == "" || utf8.RuneCountInString(c) > maxMemoryContentRunes {
			return before, after, refuseMemory("the content must be 1 to %d characters", maxMemoryContentRunes)
		}
	}
	if patch.Kind != nil && !ValidMemoryKind(*patch.Kind) {
		return before, after, refuseMemory("unknown memory kind %q", *patch.Kind)
	}
	err = s.adminMemoryTx(ctx, a, apply, func(tx *sql.Tx) error {
		var teamID *string
		if patch.TeamChats != nil {
			teamID = new(string)
			if *patch.TeamChats {
				// Team names lock before the account and the memory.
				t, err := memoryOwnerTeamTx(ctx, tx, id)
				if err != nil {
					return err
				}
				teamID = &t
			}
		}
		found, err := lockAdminMemoriesTx(ctx, tx, []string{id})
		if err != nil {
			return err
		}
		m := found[0]
		now := time.Now()
		before = adminMemory(m, now)
		if patch.TeamChats != nil && before.Status == MemoryStatusProposed {
			return refuseMemory("memory %s is a suggestion: its user decides where it may be used when they save it", m.ID)
		}
		if m, err = updateMemoryRow(ctx, tx, m.UserEmail, m.ID, patch, teamID); err != nil {
			return err
		}
		after = adminMemory(m, now)
		return recordMemoryActionsTx(ctx, tx, a, "memory_edit", reason, "changed "+patchedFields(patch), []AdminMemory{before})
	})
	return before, after, err
}

func memoryOwnerTeamTx(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	full, err := resolveMemoryIDTx(ctx, tx, id)
	if err != nil {
		return "", err
	}
	var owner, team string
	if err := tx.QueryRowContext(ctx,
		`SELECT u.email, COALESCE(u.team_id, '') FROM core.users u JOIN chat.memories m ON m.user_email = u.email WHERE m.id = $1`, full,
	).Scan(&owner, &team); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrMemoryNotFound
		}
		return "", err
	}
	if team == "" {
		return "", refuseMemory("%s is not in a team, so there are no team chats to allow the memory in", owner)
	}
	return ensureTeamIDTx(ctx, tx, owner)
}

func patchedFields(p MemoryPatch) string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"content", p.Content != nil}, {"kind", p.Kind != nil}, {"pinned", p.Pinned != nil},
		{"team chats", p.TeamChats != nil}, {"end date", p.ValidTo != nil},
	} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return strings.Join(out, ", ")
}

// ErrProjectNotFound is returned by AdminPromoteMemory for an id that names no
// project.
var ErrProjectNotFound = errors.New("project not found")

// AdminMemoryPromotion is what AdminPromoteMemory did.
type AdminMemoryPromotion struct {
	Source      AdminMemory `json:"source"`
	ProjectID   string      `json:"project_id"`
	ProjectName string      `json:"project_name"`
	// ProjectTeam is "" for a project only its owner sees.
	ProjectTeam string `json:"project_team"`
	// LearningID is the Team learning that now holds the text. Existing: the
	// project already had it, so none was added.
	LearningID    string `json:"learning_id,omitempty"`
	Existing      bool   `json:"existing"`
	SourceRetired bool   `json:"source_retired"`
}

// AdminPromoteMemory copies a saved personal memory into a project's Team
// learnings, under the name of the person who wrote it and with the same
// kind and dates, and retires the original when asked, as replaced by it.
func (s *Store) AdminPromoteMemory(ctx context.Context, a AdminActor, id, projectID string, retireSource bool, reason string, apply bool) (AdminMemoryPromotion, error) {
	var out AdminMemoryPromotion
	err := s.adminMemoryTx(ctx, a, apply, func(tx *sql.Tx) error {
		found, err := lockAdminMemoriesTx(ctx, tx, []string{id})
		if err != nil {
			return err
		}
		m, now := found[0], time.Now()
		out.Source = adminMemory(m, now)
		if out.Source.Status != MemoryStatusActive {
			return refuseMemory("memory %s is %s: only an active memory can be promoted", m.ID, out.Source.Status)
		}
		// Exclusive, so the project cannot be deleted and concurrent
		// promotions into the same project serialize their duplicate check.
		out.ProjectID = strings.TrimSpace(projectID)
		if err := tx.QueryRowContext(ctx,
			`SELECT name, COALESCE(team_id, '') FROM chat.projects WHERE id = $1 FOR UPDATE`, out.ProjectID,
		).Scan(&out.ProjectName, &out.ProjectTeam); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: %s", ErrProjectNotFound, out.ProjectID)
			}
			return err
		}
		if out.LearningID, out.Existing, err = addLearningTx(ctx, tx, out.ProjectID, m, now); err != nil {
			return err
		}
		if retireSource {
			if _, err := tx.ExecContext(ctx,
				`UPDATE chat.memories SET retired_at = $1, retired_by = $2, updated_at = $1 WHERE id = $3`,
				now.Unix(), out.LearningID, m.ID); err != nil {
				return err
			}
			out.SourceRetired = true
		}
		return recordMemoryActionsTx(ctx, tx, a, "memory_promote", reason, "to project "+out.ProjectID, []AdminMemory{out.Source})
	})
	if err != nil {
		return AdminMemoryPromotion{}, err
	}
	if !apply && !out.Existing {
		out.LearningID = "" // rolled back with the preview
	}
	return out, nil
}

// addLearningTx adds m's text to the project's Team learnings, or finds the
// one in use there that already says exactly that.
func addLearningTx(ctx context.Context, tx *sql.Tx, projectID string, m *Memory, now time.Time) (id string, existing bool, err error) {
	// Already held for the source memory; taken here so that the insert below
	// never depends on its caller for it.
	if err := lockAccountTx(ctx, tx, m.UserEmail); err != nil {
		return "", false, err
	}
	learnings, err := queryMemories(ctx, tx,
		`SELECT `+memoryColumns+` FROM chat.memories WHERE project_id = $1 AND source <> 'proposed' AND retired_at IS NULL ORDER BY id`, projectID)
	if err != nil {
		return "", false, err
	}
	for _, l := range learnings {
		if !l.Expired(now) && exactMemoryKey(l.Content) == exactMemoryKey(m.Content) && l.SameValidity(m) {
			return l.ID, true, nil
		}
	}
	id = uuid.NewString()
	_, err = tx.ExecContext(ctx,
		`INSERT INTO chat.memories (id, user_email, project_id, content, source, kind, origin, valid_from, valid_to, learned_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, 'manual', $5, 'manual', $6, $7, $8, $8, $8)`,
		id, m.UserEmail, projectID, m.Content, m.Kind, m.ValidFrom, m.ValidTo, now.Unix())
	return id, false, err
}

// AdminTeamChatsUser is what allowing one person's memories in their team's
// chats did, or why it did nothing.
type AdminTeamChatsUser struct {
	User    string `json:"user"`
	Team    string `json:"team"`
	Allowed int    `json:"allowed"`
	// Already is how many were allowed before.
	Already int    `json:"already"`
	Skipped string `json:"skipped,omitempty"`
}

// AdminAllowTeamChats allows every active memory of user (or, when it is "",
// of everyone who has one) in the chats of the team its owner is in now. As
// when its owner does it, a memory's updated_at stays.
func (s *Store) AdminAllowTeamChats(ctx context.Context, a AdminActor, user, reason string, apply bool) ([]AdminTeamChatsUser, error) {
	out := []AdminTeamChatsUser{}
	err := s.adminMemoryTx(ctx, a, apply, func(tx *sql.Tx) error {
		now, email := time.Now(), pgtext.EmailKey(user)
		teams, err := registerMemberTeamsTx(ctx, tx, email)
		if err != nil {
			return err
		}
		found, err := queryMemories(ctx, tx,
			`SELECT `+memoryColumns+` FROM chat.memories
			 WHERE project_id IS NULL AND ($2 = '' OR user_email = $2) AND `+memoryStatusMemoriesSQL+` = 'active'
			 ORDER BY id FOR UPDATE`, now.Unix(), email)
		if err != nil {
			return err
		}
		users := map[string]*AdminTeamChatsUser{}
		ids := map[string][]string{}
		var changed []AdminMemory
		for _, m := range found {
			team := teams[m.UserEmail]
			u := users[m.UserEmail]
			if u == nil {
				u = &AdminTeamChatsUser{User: m.UserEmail, Team: team.name}
				if team.id == "" {
					u.Skipped = "in no team"
				}
				users[m.UserEmail] = u
			}
			switch {
			case team.id == "":
			case m.TeamChatsTeamID == team.id:
				u.Already++
			default:
				u.Allowed++
				ids[team.id] = append(ids[team.id], m.ID)
				changed = append(changed, adminMemory(m, now))
			}
		}
		for teamID, list := range ids {
			if _, err := tx.ExecContext(ctx,
				`UPDATE chat.memories SET team_chats_team_id = $1 WHERE id = ANY($2::text[])`, teamID, list); err != nil {
				return err
			}
		}
		for _, email := range slices.Sorted(maps.Keys(users)) {
			out = append(out, *users[email])
		}
		return recordMemoryActionsTx(ctx, tx, a, "memory_allow_team_chats", reason, "", changed)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type memberTeam struct{ id, name string }

// registerMemberTeamsTx returns the team of each account that has a personal
// memory and is in one (only email's, when given), registering a team nothing
// was ever shared with (ensureTeamID). It locks the team names, which come
// before the account rows, so nobody changes team until the transaction ends.
func registerMemberTeamsTx(ctx context.Context, tx *sql.Tx, email string) (map[string]memberTeam, error) {
	const members = ` FROM core.users u WHERE COALESCE(u.team_id, '') <> '' AND ($1 = '' OR u.email = $1)
		AND EXISTS (SELECT 1 FROM chat.memories m WHERE m.user_email = u.email AND m.project_id IS NULL)`
	var names []string
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT u.team_id`+members, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := lockTeamNamesTx(ctx, tx, names...); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO chat.teams (name, created_at)
		 SELECT DISTINCT u.team_id, EXTRACT(EPOCH FROM now())::bigint`+members+` AND u.team_id = ANY($2::text[])
		 ORDER BY 1 ON CONFLICT (name) DO NOTHING`, email, names); err != nil {
		return nil, err
	}
	// Someone who moved since the names were read is in no team here.
	teamRows, err := tx.QueryContext(ctx,
		`SELECT u.email, t.id::text, t.name FROM core.users u JOIN chat.teams t ON t.name = u.team_id
		  WHERE ($1 = '' OR u.email = $1) AND t.name = ANY($2::text[])`, email, names)
	if err != nil {
		return nil, err
	}
	defer teamRows.Close()
	out := map[string]memberTeam{}
	for teamRows.Next() {
		var member string
		var t memberTeam
		if err := teamRows.Scan(&member, &t.id, &t.name); err != nil {
			return nil, err
		}
		out[member] = t
	}
	return out, teamRows.Err()
}
