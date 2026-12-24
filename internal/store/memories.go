package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

const maxMemoryContentRunes = 4000

// MemoryInjectionCap is how many personal memories one turn is given
// (docs/MEMORY.md, "Which memories a turn gets").
const MemoryInjectionCap = 50

// Memory is a user-scoped typed memory record injected into future turns
// (#515 MVP). Beyond the flat content string it carries:
//
//   - Kind — what SORT of fact this is (fact/preference/identity/constraint/
//     context), so retrieval and review are legible.
//   - Provenance — Source (manual|chat|proposed), Origin (manual|tool|auto:
//     who wrote it), ConversationID (where it came from; retained after
//     accept), and LearnedAt (TRANSACTION time: when fleet recorded it).
//   - Validity — ValidFrom/ValidTo (VALID time: when the fact is true in the
//     world, user-editable, nil = open-ended). Deliberately distinct from
//     retirement, which is a transaction-time audit event.
//   - Retirement — RetiredAt set = excluded from prompt injection but kept for
//     audit/restore; RetiredBy links the superseding memory when the stage-2
//     contradiction flow retired it (empty for manual retirement).
//   - Pinned — always injected first and protected from supersede-retirement.
type Memory struct {
	ID             string `json:"id"`
	UserEmail      string `json:"user_email"`
	Content        string `json:"content"`
	Source         string `json:"source"`
	Kind           string `json:"kind"`
	Origin         string `json:"origin,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Pinned         bool   `json:"pinned"`
	ValidFrom      *int64 `json:"valid_from,omitempty"`
	ValidTo        *int64 `json:"valid_to,omitempty"`
	LearnedAt      int64  `json:"learned_at"`
	RetiredAt      *int64 `json:"retired_at,omitempty"`
	RetiredBy      string `json:"retired_by,omitempty"`
	// Supersedes (proposals only) names the saved memory this proposal claims
	// to contradict/outdate; SupersedesHash snapshots that target's content at
	// claim time so an edited target is never retired on a stale justification.
	Supersedes     string `json:"supersedes,omitempty"`
	SupersedesHash string `json:"-"`
	// ProjectID scopes the memory to a project/space (#509): set = shared
	// project memory (visible to members, injected into project chats);
	// empty = personal. Personal queries exclude project rows.
	ProjectID string `json:"project_id,omitempty"`
	// TeamChats: the owner allows this personal memory in chats shared with
	// the team they are in now (ADR-0129). On a proposal it is only what the
	// card suggests; accepting decides. TeamChatsTeamID is the stored team.
	TeamChats       bool   `json:"team_chats"`
	TeamChatsTeamID string `json:"-"`
	// AuthorDeleted marks a team learning whose writer's account was
	// deleted (DeleteUser keeps it for the project's members): UserEmail is
	// then empty, and only the project's owner may change it.
	AuthorDeleted bool  `json:"author_deleted,omitempty"`
	CreatedAt     int64 `json:"created_at"`
	UpdatedAt     int64 `json:"updated_at"`
}

// releasedMemoryAuthor is the user_email of a team learning whose writer's
// account was deleted: DeleteUser keeps a learning written in a project
// someone else owns, for that project's members, and writes this in place
// of the address. No account holds it (every account's email is stored
// lower-cased, and this has an upper-case letter), so no account is its
// writer, a later account under the same email included; scanMemory reports
// it as AuthorDeleted with an empty UserEmail. The prompt library releases a
// deleted author's shared prompts the same way
// (models.ReleasedPromptOwnerPrefix). Compare a stored author with it RAW,
// never in its normalized form: an account can be created under the address
// "deleted account" (CreateUser does not require an "@"), and
// normalizeEmail / pgtext.SameEmail would match that account to this value.
// The SQL comparisons are exact (user_email = the normalized address), so
// they never match it either.
const releasedMemoryAuthor = "Deleted account"

// memoryInOthersProject matches, for a memories row aliased m, a team
// learning in a project that exists and that its writer does not own: what
// DeleteUser keeps (and releases) when it deletes the writer's account, and
// what AccountDeletionSummary counts as kept. Everything else of the account
// is deleted: its personal memories, and learnings in its own projects, which
// go with those projects.
const memoryInOthersProject = `EXISTS (SELECT 1 FROM chat.projects p
	 WHERE p.id = m.project_id AND p.owner_email <> m.user_email)`

// Retired reports whether the memory is soft-retired (excluded from injection).
func (m *Memory) Retired() bool { return m.RetiredAt != nil }

// Expired reports whether the memory's validity window has ended: it is no
// longer injected, and stays listed for the user to extend or retire.
func (m *Memory) Expired(now time.Time) bool {
	return m.ValidTo != nil && *m.ValidTo > 0 && *m.ValidTo < now.Unix()
}

// SameValidity reports whether two memories hold for the same time.
func (m *Memory) SameValidity(o *Memory) bool {
	same := func(a, b *int64) bool {
		return (a == nil) == (b == nil) && (a == nil || *a == *b)
	}
	return same(m.ValidFrom, o.ValidFrom) && same(m.ValidTo, o.ValidTo)
}

// memoryColumns is the shared SELECT list every memory scan uses — one source
// of truth so a new column can't be read in one query and missed in another.
const memoryColumns = `id, user_email, content, source, kind, origin,
	COALESCE(conversation_id, ''), pinned, valid_from, valid_to,
	COALESCE(learned_at, created_at), retired_at, COALESCE(retired_by, ''),
	COALESCE(supersedes, ''), COALESCE(supersedes_hash, ''),
	COALESCE(project_id, ''), team_chats_team_id, ` + memoryTeamChatsColumn + `,
	created_at, updated_at`

func scanMemory(scanner interface{ Scan(...any) error }) (*Memory, error) {
	var m Memory
	if err := scanner.Scan(&m.ID, &m.UserEmail, &m.Content, &m.Source, &m.Kind, &m.Origin,
		&m.ConversationID, &m.Pinned, &m.ValidFrom, &m.ValidTo,
		&m.LearnedAt, &m.RetiredAt, &m.RetiredBy,
		&m.Supersedes, &m.SupersedesHash,
		&m.ProjectID, &m.TeamChatsTeamID, &m.TeamChats,
		&m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, err
	}
	if m.UserEmail == releasedMemoryAuthor {
		m.UserEmail, m.AuthorDeleted = "", true
	}
	return &m, nil
}

// normalizeMemoryContent is the one shaping of memory content every memory
// writer applies (personal, proposed, project): trimmed, capped, and without
// U+0000 (pgtext.Content).
func normalizeMemoryContent(content string) string {
	content = strings.TrimSpace(pgtext.Content(content))
	if content == "" {
		return ""
	}
	runes := []rune(content)
	if len(runes) > maxMemoryContentRunes {
		content = string(runes[:maxMemoryContentRunes])
	}
	return strings.TrimSpace(content)
}

// memorySourceChat is the source value for saved (chat-created or
// user-accepted) memories, as opposed to "manual" and "proposed".
const memorySourceChat = "chat"

// memorySourceProposed is the source value of a proposal still waiting for
// the user's Save / Don't save.
const memorySourceProposed = "proposed"

func normalizeMemorySource(source string) string {
	source = strings.ToLower(strings.TrimSpace(source))
	if source != memorySourceChat {
		return "manual"
	}
	return source
}

// memoryKinds is the closed set of memory types. Unknown values normalize to
// "fact" so an over-creative model or an old client can never poison the
// column — typing stays legible without a hard failure path.
var memoryKinds = map[string]bool{
	"fact":       true,
	"preference": true,
	"identity":   true,
	"constraint": true,
	"context":    true,
}

// ValidMemoryKind reports whether kind is one of the memory types as written,
// for a caller that should refuse an unknown one rather than store "fact".
func ValidMemoryKind(kind string) bool { return memoryKinds[kind] }

// NormalizeMemoryKind maps any input onto the closed kind set ("" and unknown
// values become "fact"). Exported so the HTTP layer and the proposal gates
// share one normalization.
func NormalizeMemoryKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if !memoryKinds[kind] {
		return "fact"
	}
	return kind
}

func normalizeMemoryOrigin(origin string) string {
	switch strings.ToLower(strings.TrimSpace(origin)) {
	case "tool":
		return "tool"
	case "auto":
		return "auto"
	default:
		return "manual"
	}
}

func (s *Store) CreateMemory(ctx context.Context, userEmail, content, source, kind string, opts ...MemoryOption) (*Memory, error) {
	content = normalizeMemoryContent(content)
	if content == "" {
		return nil, errInput("memory content required")
	}
	source = normalizeMemorySource(source)
	kind = NormalizeMemoryKind(kind)
	teamID, err := s.memoryTeamID(ctx, userEmail, opts)
	if err != nil {
		return nil, err
	}
	id := uuid.NewString()
	now := time.Now().Unix()
	var m *Memory
	err = s.withAccountRow(ctx, userEmail, func(tx *sql.Tx) error {
		var err error
		m, err = scanMemory(tx.QueryRowContext(ctx,
			`INSERT INTO memories (id, user_email, content, source, kind, origin, learned_at, created_at, updated_at, team_chats_team_id)
			 VALUES ($1, $2, $3, $4, $5, 'manual', $6, $6, $6, $7)
			 RETURNING `+memoryColumns,
			id, normalizeEmail(userEmail), content, source, kind, now, teamID,
		))
		return err
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// ListMemories returns every memory for the user — active first (pinned, then
// freshest), retired rows trailing so the manager UI can render them in a
// separate section. The injection path (httpapi memoryContents) filters
// retired/proposed rows and caps the count.
func (s *Store) ListMemories(ctx context.Context, userEmail string) ([]Memory, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+memoryColumns+`
		 FROM memories WHERE user_email = $1 AND project_id IS NULL
		 ORDER BY (retired_at IS NOT NULL) ASC, pinned DESC, updated_at DESC, id DESC`,
		normalizeEmail(userEmail),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// GetMemory returns one memory by id, scoped to the user (personal AND
// project rows — the id is the authority; callers needing project gating do
// it at the HTTP layer).
func (s *Store) GetMemory(ctx context.Context, userEmail, id string) (*Memory, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+memoryColumns+`
		 FROM memories WHERE id = $1 AND user_email = $2`,
		id, normalizeEmail(userEmail),
	)
	m, err := scanMemory(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMemoryNotFound
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// ErrMemoryNotFound is returned by the memory mutators when no memory with
// that id is reachable in the caller's scope (personal rows for the personal
// API, the project's rows for the project API). The HTTP layer maps it to 404.
var ErrMemoryNotFound = errors.New("memory not found")

// ErrMemoryNotPermitted is returned by UpdateProjectMemory /
// DeleteProjectMemory when the acting user is neither the team learning's
// author nor the project's CURRENT owner, as re-read under the project row
// lock. The HTTP layer maps it to 403.
var ErrMemoryNotPermitted = errors.New("only the author or the project owner can change this team learning")

// ErrMemoryProposalNotFound is ErrMemoryNotFound for a pending proposal: the
// id names no proposal of the caller's (already accepted, dismissed, or never
// theirs). 404 at the HTTP layer.
var ErrMemoryProposalNotFound = errors.New("memory proposal not found")

// InputError marks a store error caused by the CALLER'S input (an empty patch,
// blank content, a too-long name) as opposed to a fault of the store itself.
// Handlers use errors.As to answer 400 for these and 500 for everything else,
// instead of the old blanket 400 that reported a Postgres outage as "Bad
// Request" — which the UI then showed the user as their own mistake.
type InputError struct {
	msg string
	err error // what a %w in errInputf wrapped, if anything
}

func (e *InputError) Error() string { return e.msg }

// Unwrap keeps errors.Is/As working through an InputError built by errInputf.
func (e *InputError) Unwrap() error { return e.err }

// errInput builds an InputError.
func errInput(msg string) error { return &InputError{msg: msg} }

// errInputf builds an InputError from a format, keeping any %w-wrapped error
// reachable through errors.Is/As.
func errInputf(format string, a ...any) error {
	err := fmt.Errorf(format, a...)
	return &InputError{msg: err.Error(), err: errors.Unwrap(err)}
}

// IsInputError reports whether err (or anything it wraps) is an InputError.
func IsInputError(err error) bool {
	var ie *InputError
	return errors.As(err, &ie)
}

// MemoryPatch is a partial update: nil fields are untouched. ValidFrom /
// ValidTo use 0 to CLEAR the bound (0 is not a meaningful epoch for a fact's
// validity). Retired true sets retired_at=now (manual retirement, no
// retired_by); false restores (clears retired_at AND retired_by).
type MemoryPatch struct {
	Content   *string
	Kind      *string
	Pinned    *bool
	Retired   *bool
	ValidFrom *int64
	ValidTo   *int64
	// TeamChats allows a PERSONAL memory in the owner's team's chats, or stops
	// allowing it. Project memories have no such setting.
	TeamChats *bool
}

// UpdateMemory applies a partial update to a user's PERSONAL memory. An empty
// patch is an error (the caller sent nothing to change). project_id IS NULL
// mirrors ListMemories: the personal API can only touch personal rows, so a
// project-scoped memory (which carries its creator's user_email) is "not
// found" here and mutable only via the project-scoped methods (#577).
func (s *Store) UpdateMemory(ctx context.Context, userEmail, id string, patch MemoryPatch) (*Memory, error) {
	if patch.Content == nil && patch.Kind == nil && patch.Pinned == nil &&
		patch.Retired == nil && patch.ValidFrom == nil && patch.ValidTo == nil && patch.TeamChats == nil {
		return nil, errInput("empty memory patch")
	}
	var teamID *string
	if patch.TeamChats != nil {
		id, err := s.memoryTeamID(ctx, userEmail, []MemoryOption{WithTeamChats(*patch.TeamChats)})
		if err != nil {
			return nil, err
		}
		teamID = &id
	}
	return updateMemoryRow(ctx, s.db, userEmail, id, patch, teamID)
}

// updateMemoryRow writes a patch to a personal memory of userEmail's, on db or
// in the caller's transaction. teamID, when not nil, is what patch.TeamChats
// was resolved to.
func updateMemoryRow(ctx context.Context, db interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, userEmail, id string, patch MemoryPatch, teamID *string) (*Memory, error) {
	// Allowing a memory in team chats does not make it a more recent one.
	touched := patch.Content != nil || patch.Kind != nil || patch.Pinned != nil ||
		patch.Retired != nil || patch.ValidFrom != nil || patch.ValidTo != nil
	var content *string
	if patch.Content != nil {
		c := normalizeMemoryContent(*patch.Content)
		if c == "" {
			return nil, errInput("memory content required")
		}
		content = &c
	}
	var kind *string
	if patch.Kind != nil {
		k := NormalizeMemoryKind(*patch.Kind)
		kind = &k
	}
	now := time.Now().Unix()

	// Sentinel-guarded single UPDATE (the ListFiltered pattern): each clause
	// applies only when its parameter is non-NULL, so a partial patch is one
	// statement with no SQL assembly. valid_from/valid_to use 0-as-clear.
	row := db.QueryRowContext(ctx,
		`UPDATE memories SET
			content    = COALESCE($1::text, content),
			kind       = COALESCE($2::text, kind),
			pinned     = COALESCE($3::boolean, pinned),
			retired_at = CASE
				WHEN $4::boolean IS NULL THEN retired_at
				WHEN $4::boolean THEN COALESCE(retired_at, $5)
				ELSE NULL END,
			retired_by = CASE
				WHEN $4::boolean IS NULL THEN retired_by
				WHEN $4::boolean THEN retired_by
				ELSE NULL END,
			valid_from = CASE
				WHEN $6::bigint IS NULL THEN valid_from
				WHEN $6::bigint = 0 THEN NULL
				ELSE $6::bigint END,
			valid_to = CASE
				WHEN $7::bigint IS NULL THEN valid_to
				WHEN $7::bigint = 0 THEN NULL
				ELSE $7::bigint END,
			team_chats_team_id = COALESCE($10::text, team_chats_team_id),
			updated_at = CASE WHEN $11::boolean THEN $5 ELSE updated_at END
		 WHERE id = $8 AND user_email = $9 AND project_id IS NULL
		 RETURNING `+memoryColumns,
		content, kind, patch.Pinned, patch.Retired, now, patch.ValidFrom, patch.ValidTo,
		id, normalizeEmail(userEmail), teamID, touched,
	)
	m, err := scanMemory(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrMemoryNotFound
		}
		return nil, err
	}
	return m, nil
}

// DeleteMemory removes a user's PERSONAL memory. project_id IS NULL mirrors
// ListMemories/UpdateMemory: a project-scoped row is deletable only via
// DeleteProjectMemory, never through the personal API (#577).
//
// Deleting a still-PROPOSED row is the user's "Don't save": the same
// transaction records it in chat.memory_dismissals, so the post-turn
// extractor does not propose the fact again (docs/MEMORY.md). There is nothing
// to record it against once the proposal's chat, or the account, is gone; the
// delete itself still happens.
func (s *Store) DeleteMemory(ctx context.Context, userEmail, id string) error {
	deleted, err := s.deleteMemories(ctx, userEmail, []string{id}, "", "")
	if err == nil && deleted == 0 {
		return ErrMemoryNotFound
	}
	return err
}

// UndoAutoMemory deletes a memory the post-turn extractor wrote that is now
// saved, and records its text as dismissed, so the extractor neither saves nor
// suggests it again.
func (s *Store) UndoAutoMemory(ctx context.Context, userEmail, id string) error {
	deleted, err := s.deleteMemories(ctx, userEmail, []string{id}, memorySourceChat, "auto")
	if err == nil && deleted == 0 {
		return ErrMemoryNotFound
	}
	return err
}

// DismissMemoryProposals answers "Don't save" to many proposals at once and
// returns how many there were: ids that are not pending proposals of the
// caller's are ignored.
func (s *Store) DismissMemoryProposals(ctx context.Context, userEmail string, ids []string) (int, error) {
	return s.deleteMemories(ctx, userEmail, ids, memorySourceProposed, "")
}

// deleteMemories deletes the user's personal memories among ids, only those
// with the given source and origin when these are not empty. In the same
// transaction it records the text of each deleted proposal, and of each memory
// deleted as an undo (origin given), as dismissed.
func (s *Store) deleteMemories(ctx context.Context, userEmail string, ids []string, source, origin string) (int, error) {
	email := normalizeEmail(userEmail)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	// The account row first, as every account-keyed write does (lockAccountTx).
	accountErr := lockAccountTx(ctx, tx, email)
	if accountErr != nil && !errors.Is(accountErr, ErrUserNotFound) {
		return 0, accountErr
	}
	// Locked in id order, so two overlapping bulk deletes cannot deadlock.
	rows, err := tx.QueryContext(ctx,
		`DELETE FROM chat.memories WHERE id IN (
			SELECT id FROM chat.memories
			WHERE id = ANY($1::text[]) AND user_email = $2 AND project_id IS NULL
			  AND ($3::text = '' OR source = $3) AND ($4::text = '' OR origin = $4)
			ORDER BY id FOR UPDATE)
		 RETURNING source, content, COALESCE(conversation_id, '')`,
		ids, email, source, origin)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	deleted := 0
	var conversationIDs, contents []string
	for rows.Next() {
		var rowSource, content, conversationID string
		if err := rows.Scan(&rowSource, &content, &conversationID); err != nil {
			return 0, err
		}
		deleted++
		if (rowSource == memorySourceProposed || origin != "") && conversationID != "" {
			conversationIDs = append(conversationIDs, conversationID)
			contents = append(contents, content)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if accountErr == nil {
		if err := recordDismissalsTx(ctx, tx, email, conversationIDs, contents); err != nil {
			return 0, err
		}
	}
	return deleted, tx.Commit()
}

// recordDismissalsTx remembers that the user does not want each of contents,
// suggested in the conversation at the same index. The account row must be
// locked.
func recordDismissalsTx(ctx context.Context, tx *sql.Tx, email string, conversationIDs, contents []string) error {
	if len(contents) == 0 {
		return nil
	}
	ids := make([]string, len(contents))
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	// Selecting the chats FOR KEY SHARE writes nothing for one that no
	// longer exists, and waits out a deletion in flight, so the foreign
	// key can never fail the dismissal.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO chat.memory_dismissals (id, user_email, conversation_id, content, created_at)
		 SELECT d.id, $1, c.id, d.content, $2
		 FROM unnest($3::text[], $4::text[], $5::text[]) AS d(id, conversation_id, content)
		 JOIN chat.conversations c ON c.id = d.conversation_id
		 ORDER BY c.id FOR KEY SHARE OF c`,
		email, time.Now().Unix(), ids, conversationIDs, contents,
	); err != nil {
		return fmt.Errorf("record memory dismissals: %w", err)
	}
	return nil
}

// ListMemoryDismissals returns the text of the proposals the user most
// recently dismissed, newest first, across all their conversations.
func (s *Store) ListMemoryDismissals(ctx context.Context, userEmail string, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT content FROM chat.memory_dismissals WHERE user_email = $1
		 ORDER BY created_at DESC, id DESC LIMIT $2`,
		normalizeEmail(userEmail), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var content string
		if err := rows.Scan(&content); err != nil {
			return nil, err
		}
		out = append(out, content)
	}
	return out, rows.Err()
}

// CountMemoryDismissals reports how many proposals the user has dismissed in
// one conversation.
func (s *Store) CountMemoryDismissals(ctx context.Context, userEmail, conversationID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM chat.memory_dismissals WHERE user_email = $1 AND conversation_id = $2`,
		normalizeEmail(userEmail), conversationID,
	).Scan(&n)
	return n, err
}

// MemoryProposalParams shape one memory proposal. Supersedes (optional, set
// by the auto-extractor's contradiction candidates, #515 stage 2) names the
// SAVED memory this proposal claims to replace; SupersedesHash must be
// MemoryContentHash of that target's content at claim time.
type MemoryProposalParams struct {
	Content        string
	Kind           string
	Origin         string
	Supersedes     string
	SupersedesHash string
	// TeamChatsTeamID is the team (ChatAudience.TeamID) whose chat the fact
	// was typed in, so that its card can suggest allowing it there.
	TeamChatsTeamID string
}

// MemoryContentHash is the snapshot hash stored alongside a supersede claim —
// at accept time a differing hash means the target was edited after the claim
// and must NOT be retired on the stale justification.
func MemoryContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// CreateMemoryProposal creates a memory with source="proposed" scoped to
// the conversation it was proposed in. The conversation_id lets the UI
// re-hydrate the Save/Don't-Save card on conversation load — without it,
// any focus/visibility event triggers a loadConversation that wipes the
// transient client-side proposal state. p.Origin records WHO proposed it:
// "tool" (the agent's propose_memory call) or "auto" (the post-turn
// extractor, #234) — provenance the explainability contract requires.
func (s *Store) CreateMemoryProposal(ctx context.Context, userEmail, conversationID string, p MemoryProposalParams) (*Memory, error) {
	content := normalizeMemoryContent(p.Content)
	if content == "" {
		return nil, errInput("memory content required")
	}
	kind := NormalizeMemoryKind(p.Kind)
	origin := normalizeMemoryOrigin(p.Origin)
	var supersedes, supersedesHash *string
	if strings.TrimSpace(p.Supersedes) != "" {
		sup, hash := p.Supersedes, p.SupersedesHash
		supersedes, supersedesHash = &sup, &hash
	}
	id := uuid.NewString()
	now := time.Now().Unix()
	email := normalizeEmail(userEmail)
	// A proposal is written after (or at the end of) a turn: with the account
	// gone by then, nothing is written (withAccountRow, ErrUserNotFound).
	var m *Memory
	err := s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		var err error
		m, err = scanMemory(tx.QueryRowContext(ctx,
			`INSERT INTO memories (id, user_email, conversation_id, content, source, kind, origin, supersedes, supersedes_hash, learned_at, created_at, updated_at, team_chats_team_id)
			 VALUES ($1, $2, $3, $4, 'proposed', $5, $6, $7, $8, $9, $9, $9, $10)
			 RETURNING `+memoryColumns,
			id, email, conversationID, content, kind, origin, supersedes, supersedesHash, now, p.TeamChatsTeamID,
		))
		return err
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// CreateAutoMemory saves a memory the post-turn extractor noticed without
// asking (origin "auto"), for a user who turned that on
// (UserMemoryPrefs.AutoSavePreferences; ADR-0128). It cannot carry a
// supersede claim: replacing a memory always takes a click.
func (s *Store) CreateAutoMemory(ctx context.Context, userEmail, conversationID, content, kind string, opts ...MemoryOption) (*Memory, error) {
	content = normalizeMemoryContent(content)
	if content == "" {
		return nil, errInput("memory content required")
	}
	teamID, err := s.memoryTeamID(ctx, userEmail, opts)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	var m *Memory
	err = s.withAccountRow(ctx, userEmail, func(tx *sql.Tx) error {
		var err error
		m, err = scanMemory(tx.QueryRowContext(ctx,
			`INSERT INTO chat.memories (id, user_email, conversation_id, content, source, kind, origin, learned_at, created_at, updated_at, team_chats_team_id)
			 VALUES ($1, $2, $3, $4, 'chat', $5, 'auto', $6, $6, $6, $7)
			 RETURNING `+memoryColumns,
			uuid.NewString(), normalizeEmail(userEmail), conversationID, content, NormalizeMemoryKind(kind), now, teamID,
		))
		return err
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// Supersede outcomes for AcceptMemoryProposal. Every guard failure is a
// RESULT, never an error — the acceptance itself still succeeds; the caller
// surfaces what happened to the older fact.
const (
	SupersedeNone           = ""                // proposal made no supersede claim
	SupersedeRetired        = "retired"         // target retired, retired_by = new memory
	SupersedeTargetPinned   = "target_pinned"   // target pinned → kept (user protected it)
	SupersedeTargetChanged  = "target_changed"  // target edited since the claim → kept
	SupersedeTargetMissing  = "target_missing"  // target deleted since the claim
	SupersedeTargetRetired  = "target_retired"  // target already retired by something else
	SupersedeTargetProposed = "target_proposed" // target is itself still a proposal → kept
)

// AcceptMemoryProposal changes a proposed memory's source to "chat" so it
// becomes a saved (global) memory. conversation_id is RETAINED as provenance
// (#515: "who/what wrote it" must survive acceptance) — the pending-proposal
// queries filter on source='proposed', so a retained id no longer marks the
// row as pending.
//
// When the proposal carries a supersede claim (#515 stage 2), the accept and
// the retirement happen in ONE transaction, with the retirement guarded: the
// target must still exist, still be active, not pinned, not itself a
// proposal, and its content must still hash to the claim-time snapshot. Any
// guard failure keeps the target and reports the outcome — a human approved
// "save the new fact", so that always proceeds; retiring the old one on a
// justification that no longer holds does not.
//
// The memory is allowed in team chats only when WithTeamChats says so here:
// what the proposal suggested is not an answer.
func (s *Store) AcceptMemoryProposal(ctx context.Context, userEmail, id string, opts ...MemoryOption) (*Memory, string, error) {
	teamID, err := s.memoryTeamID(ctx, userEmail, opts)
	if err != nil {
		return nil, SupersedeNone, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, SupersedeNone, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().Unix()
	row := tx.QueryRowContext(ctx,
		`UPDATE memories SET source = 'chat', updated_at = $1, team_chats_team_id = $4
		 WHERE id = $2 AND user_email = $3 AND source = 'proposed'
		 RETURNING `+memoryColumns,
		now, id, normalizeEmail(userEmail), teamID,
	)
	m, err := scanMemory(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, SupersedeNone, ErrMemoryProposalNotFound
		}
		return nil, SupersedeNone, err
	}

	outcome := SupersedeNone
	if m.Supersedes != "" {
		outcome, err = supersedeWithinTx(ctx, tx, normalizeEmail(userEmail), m, now)
		if err != nil {
			return nil, SupersedeNone, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, SupersedeNone, err
	}
	return m, outcome, nil
}

// supersedeWithinTx applies the guarded retirement of accepted.Supersedes
// inside the accept transaction and returns the outcome label.
func supersedeWithinTx(ctx context.Context, tx *sql.Tx, userEmail string, accepted *Memory, now int64) (string, error) {
	var (
		content   string
		source    string
		pinned    bool
		retiredAt *int64
	)
	err := tx.QueryRowContext(ctx,
		`SELECT content, source, pinned, retired_at FROM memories
		 WHERE id = $1 AND user_email = $2 FOR UPDATE`,
		accepted.Supersedes, userEmail,
	).Scan(&content, &source, &pinned, &retiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SupersedeTargetMissing, nil
	}
	if err != nil {
		return SupersedeNone, err
	}
	switch {
	case retiredAt != nil:
		return SupersedeTargetRetired, nil
	case pinned:
		return SupersedeTargetPinned, nil
	case source == "proposed":
		return SupersedeTargetProposed, nil
	case MemoryContentHash(content) != accepted.SupersedesHash:
		return SupersedeTargetChanged, nil
	}
	// Guarded write: the WHERE re-checks liveness so a concurrent accept of a
	// second proposal against the same target cannot double-retire it.
	res, err := tx.ExecContext(ctx,
		`UPDATE memories SET retired_at = $1, retired_by = $2, updated_at = $1
		 WHERE id = $3 AND user_email = $4 AND retired_at IS NULL AND pinned = FALSE AND source != 'proposed'`,
		now, accepted.ID, accepted.Supersedes, userEmail,
	)
	if err != nil {
		return SupersedeNone, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return SupersedeTargetRetired, nil
	}
	return SupersedeRetired, nil
}

// ListPendingMemoryProposalsForConversation returns proposals (source='proposed')
// for a specific conversation, oldest first. The HTTP layer feeds this into
// the conversation-load response so the UI can re-render the Save/Don't-Save
// card after a focus event or page refresh re-fetches messages.
func (s *Store) ListPendingMemoryProposalsForConversation(ctx context.Context, userEmail, conversationID string) ([]Memory, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+memoryColumns+`
		 FROM memories
		 WHERE user_email = $1 AND conversation_id = $2 AND source = 'proposed'
		 ORDER BY created_at ASC, id ASC`,
		normalizeEmail(userEmail), conversationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}
