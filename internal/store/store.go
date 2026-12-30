// Package store is the Postgres-backed conversation store for chat-server.
//
// It owns the database connection pool and exposes the narrow CRUD surface
// that the HTTP handlers need. All conversation IDs are v4 UUIDs; all
// timestamps are unix seconds (int64).
//
// Retention: conversations with pinned=false and updated_at older than TTL
// are deleted by SweepExpired. A per-user cap further evicts the oldest
// unpinned conversations beyond UnpinnedCap. Pinned, archived, shared, and
// project-bound conversations are exempt from both.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	// Register pgx as the "pgx" database/sql driver.
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/dbtrace"
	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/secretbox"
)

// maxBatchRows caps how many rows one multi-row INSERT carries in this
// package's batched writers. With the widest batched row (well under a dozen
// parameters) a chunk stays far below Postgres' 65535-parameter statement
// limit, so a caller-sized list can never overflow the statement.
const maxBatchRows = 500

// Store wraps the Postgres handle. Schema is managed by the embedded
// migrations (see migrations.go + migrations/*.sql).
type Store struct {
	db *sql.DB
	// downloadMissingAfter is where the last download-record check for
	// missing files stopped (forgetMissingDownloads): scope, rel_path.
	downloadMissingMu    sync.Mutex
	downloadMissingAfter [2]string
	// acceptedInputSeq is the process-wide input-queue acceptance counter
	// (#1477): EnqueueInput allocates the next value for every row it
	// accepts, and a Stop scope=all records the current value as the boundary
	// of its swept set. Seeded from MAX(accepted_seq) at Open so it never
	// repeats across restarts; fleet runs as one process against its chat
	// database (ADR-0004), which is what makes a process counter a total
	// order. See AcceptedInputSeq.
	acceptedInputSeq atomic.Int64
	// searchEnabled gates full-text search index maintenance (#308): when false,
	// AppendHistory skips writing message_search_content and the backfill is a
	// no-op, so a high-write deployment can opt out of GIN index upkeep
	// (FLEET_SEARCH_ENABLED=false). Defaults to true. Set via SetSearchEnabled.
	searchEnabled bool
	// softDelete gates soft-delete behavior (#279): when true, Delete / DeleteByIDs
	// / DeleteAllUnpinned set deleted_at = NOW() instead of issuing a hard DELETE,
	// and List / Get / search hide rows whose deleted_at is set. Defaults to false
	// (hard delete — no behavior change for existing deployments). Set via
	// SetSoftDelete from FLEET_CONVERSATION_SOFT_DELETE.
	softDelete bool
	// lockdownOnly is FLEET_LOCKDOWN_ONLY: every chat runs under Lockdown,
	// including one created before the switch was turned on, whose own
	// lockdown column is still false (nothing rewrites existing rows). Every
	// sharing rule that reads that column asks sealed instead, so Multiplayer
	// access, the shared list and turning Multiplayer on treat such a chat as
	// the Lockdown chat it now is. Set via SetLockdownOnly.
	lockdownOnly bool
	// uploadRefsScanned is set once this process has run
	// BackfillMessageUploads to the end. Until then the attachment cleanup
	// keeps every chat upload, even when an earlier start completed the
	// record: each start first records messages added since the last one.
	uploadRefsScanned atomic.Bool
	// presenceLost is set while this server's presence lock connection has
	// dropped and the lock is not held again yet (ServerPresenceLost).
	presenceLost atomic.Bool
	// serverInstance names this server in core.server_presence: the row its
	// presence heartbeat writes and the one its owner lock writes while it
	// takes that lock back (serverInstanceID).
	serverInstanceMu sync.Mutex
	serverInstance   string
	// dsn opens lockDB, the connections that hold a lock across other
	// queries (lockConn), kept apart from db so the configured pool is all for
	// queries.
	dsn        string
	lockDBOnce sync.Once
	lockDB     *sql.DB
	lockDBErr  error
	// tokenCipher encrypts the per-user remote-MCP OAuth secrets at rest (#443).
	// nil = the remote-MCP-OAuth feature is disabled (no FLEET_MCP_OAUTH_ENCRYPTION_KEY);
	// the token CRUD then fails closed via secretbox.ErrNoCipher rather than
	// storing plaintext. Set via SetTokenCipher right after Open.
	tokenCipher *secretbox.Cipher
	// uiAutoSubmitBootGateMs holds the startup cutoff timestamp (unix ms) when
	// cmd/fleet requires pre-restart show_ui countdown recovery before the
	// sweeper may enqueue due rows. Cleared to 0 once RecoverUIAutoSubmits
	// commits.
	uiAutoSubmitBootGateMs atomic.Int64
}

// SetTokenCipher installs the AES-256-GCM cipher used to encrypt per-user
// remote-MCP OAuth secrets at rest (#443). cmd/fleet calls this from config
// (FLEET_MCP_OAUTH_ENCRYPTION_KEY) right after Open. A nil cipher leaves the
// feature disabled — the token CRUD fails closed rather than persisting
// plaintext secrets.
func (s *Store) SetTokenCipher(c *secretbox.Cipher) { s.tokenCipher = c }

// RemoteMCPEncryptionEnabled reports whether a token cipher is configured, i.e.
// whether the remote-MCP-OAuth feature can store secrets. Handlers gate on this
// to return an actionable "set FLEET_MCP_OAUTH_ENCRYPTION_KEY" error.
func (s *Store) RemoteMCPEncryptionEnabled() bool { return s.tokenCipher != nil }

// SetSearchEnabled toggles full-text search index maintenance. cmd/fleet calls
// this from config (FLEET_SEARCH_ENABLED) right after Open. Off → AppendHistory
// stops populating message_search_content and BackfillSearchContent no-ops.
func (s *Store) SetSearchEnabled(enabled bool) { s.searchEnabled = enabled }

// SetSoftDelete toggles soft-delete mode. cmd/fleet calls this from config
// (FLEET_CONVERSATION_SOFT_DELETE) right after Open. On → delete operations
// tombstone rows via deleted_at and reads hide them; a 30-day sweeper (run
// inside SweepExpired) permanently removes expired tombstones. Off (default)
// → delete is a hard DELETE, unchanged from the historical behavior.
func (s *Store) SetSoftDelete(enabled bool) { s.softDelete = enabled }

// SetLockdownOnly records FLEET_LOCKDOWN_ONLY. cmd/fleet calls this from config
// right after Open, before anything is served. On → sealed reports every
// conversation as a Lockdown one, whatever its own column says.
func (s *Store) SetLockdownOnly(enabled bool) { s.lockdownOnly = enabled }

// sealed reports whether a conversation whose persisted lockdown column is
// convLockdown runs under Lockdown: that column OR FLEET_LOCKDOWN_ONLY. It is
// the store's copy of httpapi's Server.lockdownApplies, for the rules the
// store enforces itself (Multiplayer access and sharing), which the HTTP
// layer cannot re-check at every one of their callers.
func (s *Store) sealed(convLockdown bool) bool { return convLockdown || s.lockdownOnly }

// Conversation is the list-item shape exposed to handlers.
type Conversation struct {
	ID        string `json:"id"`
	UserEmail string `json:"user_email"`
	Title     string `json:"title"`
	Persona   string `json:"persona"`
	// Model is the per-chat OpenRouter slug override. Empty = use the
	// server-configured primary. Set via PUT /conversations/{id}/model.
	Model     string `json:"model"`
	Pinned    bool   `json:"pinned"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// OptionalMCPServersEnabled is the set of Optional MCP server names
	// the user has opted in for this conversation. Default-on servers
	// (sendgrid, email, fast_io) are NOT listed here — their tools are
	// always registered. Only tools from servers marked spec.Optional=true
	// are gated by this list. Stored as JSONB in Postgres; marshalled
	// as a JSON array over the wire. nil / empty = no opt-ins.
	OptionalMCPServersEnabled []string `json:"optional_mcp_servers_enabled"`
	// MCPAccounts is this conversation's per-connector credential-seat
	// override (#988): server name → account label. A missing key means the
	// user's default seat (connections-page default_account for bundled
	// connectors; the is_default hosted seat for remote ones). Stored as
	// JSONB; nil/empty = no overrides.
	MCPAccounts map[string]string `json:"mcp_accounts,omitempty"`
	// RawMCPAccounts holds the unredacted conversations.mcp_accounts map
	// including any "mp-user:<email>:<server>" participant seat overrides.
	RawMCPAccounts map[string]string `json:"-"`
	// ProjectID scopes this conversation to a project/space (#509). Set at
	// creation or re-filed later via SetConversationProject; empty = no
	// project. The turn path uses it to inject the project's standing
	// instructions + shared memory. Connector/persona/model inheritance
	// happens only at creation — re-filing does not retro-apply them.
	ProjectID string `json:"project_id,omitempty"`
	// Lockdown is set at conversation creation and never changes. When
	// true: the per-turn sandbox is cold-started fresh with
	// --network=none and the model slug must be in
	// FLEET_LOCKDOWN_ALLOWED_MODELS. Non-lockdown chats also run in
	// containers (default mode), but reuse the warm pool and inherit
	// rootless slirp4netns. Drives the "Lockdown chat" badge on the
	// frontend.
	Lockdown bool `json:"lockdown"`
	// ArchivedAt is nil for active conversations and a unix timestamp
	// (seconds) for archived ones (#282). Archived conversations are hidden
	// from the default GET /conversations list but remain fully readable via
	// ?archived=true, and are excluded from the unpinned-cap eviction.
	ArchivedAt *int64 `json:"archived_at"`
	// TitleLocked is set when the user manually renames a conversation (#302),
	// or when it was created with a name of its own (WithLockedTitle). While
	// true, the background auto-titler skips it so a chosen name is never
	// silently overwritten.
	TitleLocked bool `json:"title_locked"`
	// Labels is a tag set for grouping/filtering (#279). Empty = unlabeled.
	// Set via PATCH /conversations/bulk with changes.labels.
	Labels []string `json:"labels,omitempty"`
	// DeletedAt is the soft-delete tombstone (#279). nil = live; non-nil unix
	// seconds = soft-deleted (hidden from GET /conversations and search). Only
	// ever set when FLEET_CONVERSATION_SOFT_DELETE=true; the default hard-delete
	// path removes the row outright so this stays nil.
	DeletedAt *int64 `json:"deleted_at,omitempty"`
	// ApprovalTimeoutSeconds overrides the global FLEET_APPROVAL_TIMEOUT_SECONDS
	// default-deny window for critical-tool approval cards in this conversation
	// (#225). nil = use the global default; a positive value sets a per-chat
	// override. Set via POST /conversations/{id}/approval-timeout.
	ApprovalTimeoutSeconds *int `json:"approval_timeout_seconds,omitempty"`
	// AutoApprove opts this conversation into pre-approving executable critical
	// tools without parking on an inline approval card. Handler-only tools
	// (schedule_task, manage_tasks, preview_email, suggest_advanced_model),
	// outbound email (send_email), and bundle-declared critical_tool_no_session_approval
	// tools still stage cards. Set via POST /conversations/{id}/auto-approve.
	AutoApprove bool `json:"auto_approve,omitempty"`
	// ApprovalMode is the three-level per-conversation approval posture
	// ("manual", "auto", or "autonomous"; migration 0200). Kept in lockstep
	// with AutoApprove (true for "auto" and "autonomous", false for "manual"),
	// and cleared to "" when redacting owner-private fields for non-owners.
	ApprovalMode string `json:"approval_mode,omitempty"`
	// ShareToken is the opt-in public read-only share token (#226). Empty = not
	// shared; non-empty = anyone with /shared/{ShareToken} can view a read-only
	// snapshot. Surfaced to the owner's own GET /conversations so the sidebar can
	// show a "shared" badge and a copy-link action. Set/cleared via
	// POST/DELETE /conversations/{id}/share.
	ShareToken string `json:"share_token,omitempty"`
	// ParentConversationID is set when this conversation is a BRANCH forked from
	// another (#454): it copied the parent's messages up to BranchPointMessageID,
	// then diverged. Empty = not a branch. Lineage metadata only — the branch is
	// independent, so the parent may be deleted without affecting it.
	ParentConversationID string `json:"parent_conversation_id,omitempty"`
	// BranchPointMessageID is the parent message id this conversation was forked
	// at (#454). 0 = not a branch.
	BranchPointMessageID int64 `json:"branch_point_message_id,omitempty"`
	// ThinkingConfig is the per-conversation Claude extended-thinking override
	// (#220). nil = inherit the global FLEET_DEFAULT_THINKING_BUDGET_TOKENS
	// default; non-nil sets an explicit per-chat choice (Enabled=false force-
	// disables even when a global default is set). Set via
	// PUT /conversations/{id}/thinking_config. Stored as nullable JSONB.
	ThinkingConfig *ThinkingConfig `json:"thinking_config,omitempty"`
	// TeamVisible is the owner's per-chat opt-in to read-only visibility for
	// their team (ADR-0013, surfaced by ADR-0057). false = private, the
	// default and the only state a chat outside a team-shared project can be
	// in. Reported on the owner's own listings so the rail can badge a
	// team-shared chat distinctly from a link-shared one — the two audiences
	// are different and a single unlabeled icon conflated them. Set via
	// POST /conversations/{id}/share-with-team.
	TeamVisible bool `json:"team_visible,omitempty"`
	// Multiplayer is true when teammates / workspace members can jump into this
	// conversation directly and send messages with their own account and MCP
	// connectors (migration 093).
	Multiplayer bool `json:"multiplayer,omitempty"`
	// HasSchedule is true when the conversation has an armed or paused
	// patrol or timer, which exempts it from the retention sweep. Set only on
	// the owner's own listing (ListFiltered), so the rail can tell a
	// temporary chat from one a schedule keeps; never stored.
	HasSchedule bool `json:"has_schedule,omitempty"`
	// PendingApprovalCount is the number of non-expired pending approval cards
	// awaiting the signed-in user's decision in this conversation, populated on
	// list responses so the sidebar can badge and filter chats needing approval.
	PendingApprovalCount    int      `json:"pending_approval_count,omitempty"`
	MultiplayerParticipants []string `json:"multiplayer_participants,omitempty"`
	MultiplayerExcluded     []string `json:"multiplayer_excluded,omitempty"`
	// ParticipantOptionalMCPServers preserves the conversation's optional
	// connector opt-in list for non-owner multiplayer turns while
	// OptionalMCPServersEnabled is redacted from HTTP JSON responses.
	ParticipantOptionalMCPServers []string `json:"-"`
	// BranchOrigin is set, by the handlers that serve it, on a TEAMMATE'S
	// branch only (ADR-0079): whose chat it came from and which shared files
	// were copied in. Never scanned from the conversations row — it lives in
	// conversation_branch_origins — so every listing leaves it nil and omits it.
	BranchOrigin *BranchOrigin `json:"branch_origin,omitempty"`
}

// ThinkingConfig is the persisted shape of a conversation's extended-thinking
// setting (#220). It mirrors agentcore.ThinkingConfig field-for-field; the chat
// turn-setup boundary maps between the two so the store stays free of the heavy
// agentcore dependency. BudgetTokens is validated at the HTTP layer (0 or
// [1024, 100000]) and clamped again by the producer.
type ThinkingConfig struct {
	Enabled      bool `json:"enabled"`
	BudgetTokens int  `json:"budget_tokens,omitempty"`
}

// ErrConversationNotFound is returned by the per-conversation mutators
// (Delete, SetPinned, SetArchived, RenameTitle, SetModel, …) when no
// conversation with that id belongs to the caller — either it never existed,
// it was deleted, or it is someone else's. The three cases are deliberately
// indistinguishable (the store answers "not yours" the same way for all of
// them), and the HTTP layer maps the sentinel to 404 so a client can tell
// "gone" from "the server broke" — which a raw 500 never let it do.
var ErrConversationNotFound = errors.New("conversation not found")

// ErrSummaryStale is returned by ReplaceSummary when a message was committed
// to the conversation after the history the summary covers was read: saving
// the summary would hide that message from the model (#2044). The caller
// discards the summary and asks the user to summarize again.
var ErrSummaryStale = errors.New("the conversation changed while it was being summarized; summarize again")

// ErrForeignConversation is returned by DeleteByIDs / BulkPatch when one or
// more of the supplied IDs do not belong to the caller (or do not exist). The
// HTTP layer surfaces it as 403 and the whole operation is a no-op.
var ErrForeignConversation = errors.New("one or more conversation IDs not owned by caller")

// ErrTitleLocked is returned by UpdateTitle when the conversation's title is
// locked (a manual rename, #302, or a title kept at create, WithLockedTitle) —
// the auto-titler treats it as "skip", not a failure.
var ErrTitleLocked = errors.New("title is locked against automatic titling")

// ErrBranchPointNotFound is returned by BranchConversation when the requested
// branch-point message id names no message in the parent conversation (#454) —
// a client error (bad message id), not a server fault.
var ErrBranchPointNotFound = errors.New("branch point message not found in conversation")

// PoolConfig tunes the chat DB connection pool (#276). Kept local to the store
// package (the cmd layer maps the env-derived config into it) so this low-level
// package stays decoupled from internal/config. DefaultPoolConfig reproduces the
// historical hard-coded settings.
type PoolConfig struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxIdleTime time.Duration
	ConnMaxLifetime time.Duration
	ConnectTimeout  time.Duration
}

// DefaultPoolConfig is the behavior-preserving baseline (used by tests and as a
// fallback): 25 open / 5 idle, 5m lifetime, 5s connect ping.
func DefaultPoolConfig() PoolConfig {
	return PoolConfig{
		MaxOpenConns:    25,
		MaxIdleConns:    5,
		ConnMaxLifetime: 5 * time.Minute,
		ConnectTimeout:  5 * time.Second,
	}
}

// Open connects to Postgres using the given DSN (DATABASE_URL format or
// keyword/value — anything pgx accepts), applies the pool settings, and runs any
// pending migrations of the one database (internal/migrations). Fails loudly if
// the DB is newer than the binary knows about (prevents accidental downgrade).
func Open(dsn string, pool PoolConfig) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("empty database DSN (set DATABASE_URL)")
	}
	db, err := dbtrace.Open(dsn) // transactions traced (#2052)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	// Pool settings are operator-tunable (#276); defaults stay well under
	// Postgres' default max_connections=100 for a single-box deployment.
	db.SetMaxOpenConns(pool.MaxOpenConns)
	db.SetMaxIdleConns(pool.MaxIdleConns)
	db.SetConnMaxIdleTime(pool.ConnMaxIdleTime)
	db.SetConnMaxLifetime(pool.ConnMaxLifetime)

	connectTimeout := pool.ConnectTimeout
	if connectTimeout <= 0 {
		connectTimeout = 5 * time.Second
	}
	pingCtx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	// The one migration runner (ADR-0107): every store open migrates the
	// whole database (one read when it is current).
	if err := migrations.Up(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	st := &Store{db: db, dsn: dsn, searchEnabled: true}
	if err := st.seedAcceptedInputSeq(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("seed input queue sequence: %w", err)
	}
	return st, nil
}

// Close the underlying database, and the lock sessions' (lockConn).
func (s *Store) Close() error {
	s.lockDBOnce.Do(func() {}) // no lock connections opened after Close
	if s.lockDB != nil {
		_ = s.lockDB.Close()
	}
	return s.db.Close()
}

// lockDBMaxConns bounds the lock sessions one process holds at a time: a
// server's owner and presence connections, each briefly with a second one
// while it is taken again after a drop, the model rollout lock and the shared
// files namespace lock; a CLI account deletion holds one. The last two count
// once each only because internal/httpapi asks for them one at a time, under
// modelRolloutQueueMu and sharedFilesMu. A caller without that mutex could
// fill the handle with waiting sessions and delay the owner lock being taken
// again.
const lockDBMaxConns = 6

// lockConn opens a dedicated connection for holding a lock while other
// queries run: a server lock (the owner lock, the presence lock, a CLI account
// deletion's exclusive presence lock), the model rollout lock or the shared
// files namespace lock. These come from a small database handle of their own,
// opened on first use with the store's DSN, never from the configured pool: a
// server lock session is held for the life of the process, and taking it out
// of the pool would leave a small pool (FLEET_CHAT_DB_MAX_CONNS=2, or 1) with
// no connection for the server's own queries, the presence heartbeat first.
// The other two are held across queries the pool answers, so taken from the
// pool they would hold one connection while waiting for a second.
// The caller discards the connection when it lets go (its session
// settings must not be reused).
func (s *Store) lockConn(ctx context.Context) (*sql.Conn, error) {
	s.lockDBOnce.Do(func() {
		db, err := dbtrace.Open(s.dsn)
		if err != nil {
			s.lockDBErr = fmt.Errorf("open the server lock connections: %w", err)
			return
		}
		db.SetMaxOpenConns(lockDBMaxConns)
		db.SetMaxIdleConns(0)
		s.lockDB = db
	})
	if s.lockDBErr != nil {
		return nil, s.lockDBErr
	}
	if s.lockDB == nil {
		return nil, errors.New("store closed")
	}
	return s.lockDB.Conn(ctx)
}

// PanicEventRecord is the secret-safe persistence shape for one contained
// panic. Raw recovered values, stacks, tool arguments, and results are
// intentionally absent; only opaque attribution and a bounded class cross it.
type PanicEventRecord struct {
	IncidentID     string
	Location       string
	Boundary       string
	ToolName       string
	ToolCallID     string
	RunMode        string
	TaskID         string
	ConversationID string
	Class          string
}

// RecordPanicEvent appends a fully attributed recovered panic (#795). It is
// called best-effort from safe.StructuredPanicEventWriter.
func (s *Store) RecordPanicEvent(ctx context.Context, event PanicEventRecord) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO panic_events (
			ts, incident_id, location, boundary, tool_name, tool_call_id,
			run_mode, task_id, conversation_id, message, stack
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		time.Now().Unix(), event.IncidentID, event.Location, event.Boundary,
		event.ToolName, event.ToolCallID, event.RunMode, event.TaskID,
		event.ConversationID, event.Class, "",
	)
	return err
}

// CreateConversation inserts a new conversation and returns its generated ID.
// model may be empty on creation — the frontend sends a slug with the first
// turn, which is then persisted via SetModel.
//
// lockdown is set once at creation. The frontend exposes this as a
// separate "New lockdown chat" affordance and the bit can never be
// mutated afterward — matches how persona is locked after the first
// turn.
//
// userEmail must be an account (lockAccountTx: ErrUserNotFound otherwise); a
// chat a webhook starts for an address with no account is created by
// CreateWebhookConversation instead.
func (s *Store) CreateConversation(ctx context.Context, userEmail, title, persona, model string, lockdown bool) (*Conversation, error) {
	var conv *Conversation
	err := s.withAccountRow(ctx, userEmail, func(tx *sql.Tx) error {
		var err error
		conv, err = insertConversation(ctx, tx, newConversationID(ctx), userEmail, title, persona, model, lockdown)
		return err
	})
	if err != nil {
		return nil, err
	}
	return conv, nil
}

// insertConversation is CreateConversation's body against any executor, so a
// caller can make the insert part of its own transaction
// (CreateConversation, under the account-row lock; CreateWebhookConversation,
// whose owner may have no account).
//
// The owner is stored as accounts are keyed (normalizeEmail), whatever form
// the caller passes: a chat's owner is what its person's chat list, spend,
// budgets and analytics row are matched on.
func insertConversation(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, id, userEmail, title, persona, model string, lockdown bool) (*Conversation, error) {
	userEmail = normalizeEmail(userEmail)
	title = pgtext.Content(title) // a title is free-form content
	now := time.Now().Unix()
	titleLocked := LockedTitleFromContext(ctx)
	// optional_mcp_servers_enabled gets the column default ('[]'::jsonb);
	// we don't need to write it explicitly on insert.
	_, err := db.ExecContext(ctx,
		`INSERT INTO conversations (id, user_email, title, persona, model, pinned, lockdown, title_locked, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, FALSE, $6, $7, $8, $9)`,
		id, userEmail, title, persona, model, lockdown, titleLocked, now, now,
	)
	if pgUniqueViolation(err) {
		return nil, ErrConversationIDTaken
	}
	if err != nil {
		return nil, err
	}
	return &Conversation{
		ID:                        id,
		UserEmail:                 userEmail,
		Title:                     title,
		Persona:                   persona,
		Model:                     model,
		Pinned:                    false,
		Lockdown:                  lockdown,
		TitleLocked:               titleLocked,
		CreatedAt:                 now,
		UpdatedAt:                 now,
		OptionalMCPServersEnabled: nil,
		ApprovalMode:              ConversationApprovalManual,
	}, nil
}

// BranchConversation forks parentConvID at branchPointMessageID into a new
// conversation owned by the same user (#454): it copies the parent's messages
// with id <= branchPointMessageID into a fresh conversation (inheriting the
// parent's persona/model/lockdown), records the lineage, and returns it so the
// caller can continue the new thread independently. The branch is fully
// independent — its messages are COPIED, not shared — so deleting the parent
// never affects it. Errors if the parent is not readable by the user, or the
// branch point names no message in the parent.
//
// "Readable" is ownership OR a teammate's read of a chat its owner shared with
// the team (ADR-0057): building on a colleague's thread is the whole point of
// team-shared chats, and Branch needs no write access to the original — the
// fork belongs to the brancher from the first byte, and survives the original
// being unshared or deleted. The branch inherits the parent's project when the
// brancher is a member of it, so a fork of a project chat lands back in the
// project rather than in Temporary.
func (s *Store) BranchConversation(ctx context.Context, userEmail, parentConvID string, branchPointMessageID int64, title string) (*Conversation, error) {
	userEmail = normalizeEmail(userEmail) // the branch's owner, keyed as accounts are
	title = pgtext.Content(title)
	// redact narrows the message copy to what a NON-OWNER was allowed to read.
	// False for the owner's own branch, which copies the history verbatim.
	redact := false
	parent, err := s.Get(ctx, userEmail, parentConvID)
	if err != nil {
		return nil, err
	}
	if parent == nil {
		// Not the caller's own — the readable cases are a chat a teammate
		// shared with the team or a multiplayer conversation the caller is
		// allowed to participate in (including an explicit external invitee).
		// The gate only: the copy below reads the messages itself (narrowed to
		// what the gate lets a non-owner read), so loading the whole transcript
		// here would be a second full read of the owner's history for nothing.
		shared, terr := s.GetTeamVisibleConversationMeta(ctx, userEmail, parentConvID)
		if terr != nil {
			return nil, terr
		}
		if shared != nil {
			parent = &Conversation{
				ID:        shared.ID,
				UserEmail: shared.OwnerEmail,
				Title:     shared.Title,
				Persona:   shared.Persona,
				Model:     shared.Model,
				ProjectID: shared.ProjectID,
				// Lockdown rides along (see the redaction note below): the parent
				// was created --network=none under a restricted model allowlist,
				// and a fork that quietly drops that would turn "branch to build
				// on it" into a way to lift the owner's isolation.
				Lockdown: shared.Lockdown,
			}
		} else {
			mp, merr := s.GetMultiplayerConversation(ctx, userEmail, parentConvID)
			if merr != nil {
				return nil, merr
			}
			if mp == nil {
				return nil, sql.ErrNoRows
			}
			parent = &Conversation{
				ID:        mp.ID,
				UserEmail: mp.UserEmail,
				Title:     mp.Title,
				Persona:   mp.Persona,
				Model:     mp.Model,
				ProjectID: mp.ProjectID,
				Lockdown:  mp.Lockdown,
			}
		}
		// The fork copies the PARENT'S messages, so it must copy no more than
		// the brancher was allowed to READ. GetTeamVisibleConversation hands a
		// teammate user/assistant text only — tool_call, tool_result and
		// reasoning entries can carry command output and API responses the
		// owner never shared (ADR-0057 §4). Without this the redaction is one
		// API call away from decorative: branch the chat you can only see the
		// prose of, then read your own copy in full.
		redact = true
	}

	// The fork is filed into the parent's project when the brancher belongs to
	// it — the membership re-check matters for the teammate path (the project
	// is what made the chat visible) and is a cheap no-op for the owner.
	projectID := ""
	if parent.ProjectID != "" {
		member, merr := s.userIsProjectMember(ctx, userEmail, parent.ProjectID)
		if merr != nil {
			return nil, merr
		}
		if member {
			projectID = parent.ProjectID
		}
	}

	// The branch point must name an actual message OF THE PARENT (#578).
	// Without this check an id above the parent's max — e.g. a stale or
	// foreign messages.id, which the global BIGSERIAL makes easy — would slip
	// through the id <= $2 copy below and silently duplicate the whole
	// conversation instead of honoring the documented "no such message → 400"
	// contract. Ids below the parent's range already fail via the empty copy.
	var exists bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM messages WHERE conversation_id = $1 AND id = $2)`,
		parentConvID, branchPointMessageID,
	).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrBranchPointNotFound
	}

	// Load the parent's messages up to (and including) the branch point. The
	// conversation_id predicate guarantees only the PARENT's messages are
	// copied (the existence check above already rejected any id that isn't
	// the parent's). When the parent is a teammate's chat the copy is narrowed
	// to exactly what team-view showed — see the redaction note above.
	//
	// injected_context is deliberately NOT selected, so every copied entry
	// carries an empty one (ADR-0058). A turn's injected context is derived
	// per-turn state — the attachment manifest with its absolute paths, the
	// workspace inventory of the PARENT's workspace, the library listing as
	// it stood then — not something the brancher wrote or attached, and the
	// paths in it name another conversation's files. The branch recomputes
	// its own on its first turn. That is true for the owner's own fork too:
	// one rule means no copy of a message can ever carry a path into a
	// conversation that does not own it.
	// injected_context IS NULL is selected, not its value: NULL is the legacy
	// discriminator (migration 056). Every write since the split supplies a
	// value — the suffix, or '' for a turn that injected nothing — so NULL
	// means and only means "written before the split, blocks may still be
	// inside content.text". The marker strip below runs on those rows alone.
	//
	// created_at IS copied: a branch shows its copied messages at the times
	// they were sent and answered in the parent, not all at the moment of the
	// branch (appendHistoryKeepingTimesTx).
	copyQuery := `SELECT role, type, content, injected_context IS NULL, created_at FROM messages
		 WHERE conversation_id = $1 AND id <= $2`
	if redact {
		// teamTranscriptEntry below is the authoritative filter; this narrows
		// the scan to the rows it can keep. Summaries are selected only to
		// become content-free boundaries — their text is never copied.
		// 'summary_boundary' is agent.EntryTypeSummaryBoundary (a constant
		// literal here, so the query is never built by concatenation).
		copyQuery += ` AND ((type = 'text' AND role IN ('user', 'assistant')) OR type IN ('summary', 'summary_boundary'))`
	}
	copyQuery += ` ORDER BY id ASC`
	rows, err := s.db.QueryContext(ctx, copyQuery, parentConvID, branchPointMessageID)
	if err != nil {
		return nil, err
	}
	var entries []agent.HistoryEntry
	for rows.Next() {
		var e agent.HistoryEntry
		var content string
		var preSplit bool
		var createdAt int64
		if err := rows.Scan(&e.Role, &e.Type, &content, &preSplit, &createdAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		e.Content = json.RawMessage(content)
		e.CreatedAt = createdAt
		if redact {
			// Exactly what the team view showed: text, and a content-free
			// boundary where the owner's chat has a summary, so the branch's
			// transcript splits replies where the owner's (and the team
			// view's) does. A boundary has nothing to strip.
			kept, ok := teamTranscriptEntry(e)
			if !ok {
				continue
			}
			e = kept
			e.CreatedAt = createdAt
			if e.Type == agent.EntryTypeSummaryBoundary {
				entries = append(entries, e)
				continue
			}
		}
		// Rows written BEFORE migration 056 embedded the injected blocks in
		// the message text itself, so not selecting injected_context is not
		// enough for them: strip by marker as well.
		//
		// ONLY for those rows. The strip is marker-based by necessity — the
		// split was never recorded for them — and a marker is a sequence a
		// user can legitimately type: a "---" rule followed by
		// "**Shared file library**" is exactly what someone documenting fleet
		// writes. Running it on a post-split row would cut that text, and
		// everything after it, out of the copy. Gated on preSplit, a message
		// written today is copied verbatim no matter what its author typed.
		emptied := false
		if preSplit {
			var serr error
			emptied, serr = stripLegacyInjectedText(&e)
			if serr != nil {
				_ = rows.Close()
				return nil, serr
			}
		}
		if redact {
			// A user text entry carries ImageRefMeta paths pointing INTO THE
			// OWNER'S workspace, and the agent re-reads those paths verbatim
			// on the next turn (agent.loadHistoryImageParts) with no ownership
			// check. Copying them would replay the owner's uploaded images
			// into the brancher's model context — the same leak as the tool
			// rows, through a different door.
			stripped, imagesRemoved, serr := stripHistoryImages(e.Content)
			if serr != nil {
				_ = rows.Close()
				return nil, serr
			}
			e.Content = stripped
			// An image-only user message (no typed text) leaves nothing behind
			// once its images are gone. Writing the row anyway is what put
			// empty bubbles in a branched transcript — a placeholder for
			// content the copy is not allowed to carry. Emit nothing instead.
			if imagesRemoved && entryTextIsEmpty(e) {
				continue
			}
		}
		// Same rule for a legacy attachment-only message ("here" + a block,
		// or nothing but the block): once the injected suffix is off, an
		// otherwise-empty entry is residue, not content.
		if emptied {
			continue
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(entries) == 0 {
		return nil, ErrBranchPointNotFound
	}

	// Create the conversation row and copy the messages in ONE transaction
	// (#597): all-or-nothing, matching the store's atomicity convention, so a
	// crash or copy failure can never leave an empty branch shell visible in
	// the sidebar. appendHistoryTx also writes the FTS index rows + bumps
	// updated_at, so the branch is searchable like any other conversation.
	id := uuid.NewString()
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockAccountTx(ctx, tx, userEmail); err != nil {
		return nil, err
	}
	var projectArg any // NULL keeps the column's created-without-project state
	if projectID != "" {
		projectArg = projectID
	}
	if _, err := tx.ExecContext(ctx,
		// outside_input (ADR-0129): the copied text is not all the brancher's
		// when the chat is someone else's, or when the original's was not.
		// Read here, after the messages: it is set before such text is stored.
		`INSERT INTO conversations (id, user_email, title, persona, model, pinned, lockdown, parent_conversation_id, branch_point_message_id, project_id, created_at, updated_at, outside_input)
		 VALUES ($1, $2, $3, $4, $5, FALSE, $6, $7, $8, $9, $10, $11,
		         $12 OR COALESCE((SELECT p.outside_input FROM conversations p WHERE p.id = $7), TRUE))`,
		id, userEmail, title, parent.Persona, parent.Model, parent.Lockdown, parentConvID, branchPointMessageID, projectArg, now, now, redact,
	); err != nil {
		return nil, err
	}
	if _, err := s.appendHistoryKeepingTimesTx(ctx, tx, id, entries); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &Conversation{
		ID:                   id,
		UserEmail:            userEmail,
		Title:                title,
		Persona:              parent.Persona,
		Model:                parent.Model,
		Lockdown:             parent.Lockdown,
		ParentConversationID: parentConvID,
		BranchPointMessageID: branchPointMessageID,
		ProjectID:            projectID,
		CreatedAt:            now,
		UpdatedAt:            now,
	}, nil
}

// stripHistoryImages drops the image references from a text history entry,
// leaving the text itself untouched, and reports whether it removed any. Used
// on the cross-user branch path, where the paths name files in another user's
// workspace. A payload that does not decode as TextContent is passed through
// unchanged — the caller's other filters already restrict this to text
// entries, and mangling an unexpected shape would be worse than copying it.
func stripHistoryImages(raw json.RawMessage) (json.RawMessage, bool, error) {
	var tc agent.TextContent
	if err := json.Unmarshal(raw, &tc); err != nil {
		return raw, false, nil //nolint:nilerr // unknown shape: pass through, see above
	}
	if len(tc.Images) == 0 {
		return raw, false, nil
	}
	tc.Images = nil
	out, err := json.Marshal(tc)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// stripLegacyInjectedText removes an injected-context suffix that a
// pre-migration-056 row embedded in its own message text, in place on e. It
// reports whether the strip left the entry with no text at all (an
// attachment-only message), which the branch copy drops rather than writing an
// empty bubble.
//
// Only user text entries can carry one; everything else passes through. A
// payload that does not decode as TextContent is left alone for the same
// reason stripHistoryImages leaves it alone.
func stripLegacyInjectedText(e *agent.HistoryEntry) (emptied bool, err error) {
	if e.Role != "user" || e.Type != "text" {
		return false, nil
	}
	var tc agent.TextContent
	if uerr := json.Unmarshal(e.Content, &tc); uerr != nil {
		return false, nil //nolint:nilerr // unknown shape: pass through, see above
	}
	userText, _, stripped := agent.StripLegacyInjectedContext(tc.Text)
	if !stripped {
		return false, nil
	}
	tc.Text = userText
	out, merr := json.Marshal(tc)
	if merr != nil {
		return false, merr
	}
	e.Content = out
	return strings.TrimSpace(userText) == "" && len(tc.Images) == 0, nil
}

// entryTextIsEmpty reports whether a text entry has no visible text left. Used
// after a strip to tell "the user wrote something" from "the row only ever
// held content this copy may not carry".
func entryTextIsEmpty(e agent.HistoryEntry) bool {
	var tc agent.TextContent
	if err := json.Unmarshal(e.Content, &tc); err != nil {
		return false // unknown shape: never drop something we cannot read
	}
	return strings.TrimSpace(tc.Text) == ""
}

// userIsProjectMember reports whether email can see/use the project — the
// owner always, otherwise a shared users.team_id (Project.MemberOf's rule, as
// one query so the branch path needs no second round trip for the user row).
func (s *Store) userIsProjectMember(ctx context.Context, email, projectID string) (bool, error) {
	var member bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM projects p
			WHERE p.id = $1
			  AND (p.owner_email = $2
			       OR (p.team_id <> '' AND p.team_id = (SELECT team_id FROM core.users WHERE email = $2)))
		)`, projectID, normalizeEmail(email)).Scan(&member)
	if err != nil {
		return false, err
	}
	return member, nil
}

// SetOptionalMCPServers persists the user's opt-in list for this
// conversation. Callers MUST pass a normalised list (trimmed, deduped,
// lowercased, each name known to the running server). Stored as JSONB
// so we can round-trip via database/sql without pgtype plumbing.
//
// Empty list is a legal state — clears any prior opt-ins. Soft-deleted
// conversations are not mutable (deleted_at IS NULL, #596).
func (s *Store) SetOptionalMCPServers(ctx context.Context, userEmail, convID string, servers []string) error {
	if servers == nil {
		servers = []string{}
	}
	payload, err := json.Marshal(servers)
	if err != nil {
		return fmt.Errorf("marshal optional mcp servers: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ownerEmail, err := s.lockAndVerifyOwnedOrMultiplayerTx(ctx, tx, userEmail, convID)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE conversations SET optional_mcp_servers_enabled = $1, updated_at = $2
		 WHERE id = $3 AND user_email = $4 AND deleted_at IS NULL`,
		payload, time.Now().Unix(), convID, ownerEmail,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConversationNotFound
	}
	return tx.Commit()
}

// SetThinkingConfig sets (or clears) a conversation's extended-thinking override
// (#220). A nil cfg writes SQL NULL, restoring "inherit the global default";
// a non-nil cfg persists the explicit choice. Owner-scoped (the user_email gate),
// so one user can't toggle another's conversation. Returns "conversation not
// found" when the caller doesn't own a live conversation with that id.
func (s *Store) SetThinkingConfig(ctx context.Context, userEmail, convID string, cfg *ThinkingConfig) error {
	var arg any // nil → SQL NULL → inherit global default
	if cfg != nil {
		payload, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("marshal thinking config: %w", err)
		}
		arg = payload
	}
	return s.updateOwnedConversation(ctx, userEmail, convID, "thinking_config = $1", arg)
}

// updateOwnedConversation runs `UPDATE conversations SET <set>, updated_at =
// now` on the caller's own live conversation: the row must match id AND
// user_email (so one user can never write another's conversation) and must not
// be soft-deleted (deleted_at IS NULL, #596 — a soft-deleted conversation is
// not mutable). No matching row maps to ErrConversationNotFound. set is a
// constant SQL fragment from the calling setter whose placeholders are $1..$n
// for args; the helper binds updated_at, id and user_email after them.
func (s *Store) updateOwnedConversation(ctx context.Context, userEmail, convID, set string, args ...any) error {
	next := len(args) + 1
	//nolint:gosec // G202: set is a constant fragment from a setter in this package and every value is a bound placeholder; only placeholder numbers are formatted in.
	query := "UPDATE conversations SET " + set + ", updated_at = $" + strconv.Itoa(next) +
		" WHERE id = $" + strconv.Itoa(next+1) + " AND user_email = $" + strconv.Itoa(next+2) + " AND deleted_at IS NULL"
	args = append(args, time.Now().Unix(), convID, userEmail)
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConversationNotFound
	}
	return nil
}

// scanThinkingConfig decodes the nullable thinking_config JSONB. NULL, empty, or
// a `null` literal yield nil (inherit the global default); a malformed payload
// also yields nil rather than erroring, so a bad row never blocks the rest of the
// conversation record (mirrors scanOptionalMCPServers' tolerance).
func scanThinkingConfig(raw []byte) *ThinkingConfig {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var tc ThinkingConfig
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	return &tc
}

// scanOptionalMCPServers decodes the JSONB payload. Tolerant of NULL and
// malformed rows — both yield nil without erroring, because a read-path
// decode failure should never block the caller from seeing the rest of
// the conversation record. The error path is logged in the ops console
// only.
func scanOptionalMCPServers(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// scanMCPAccounts decodes the conversations.mcp_accounts JSONB object; a
// missing/empty/undecodable value is "no overrides" (nil).
func scanMCPAccounts(raw []byte) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil || len(out) == 0 {
		return nil
	}
	return out
}

// SetConversationMCPAccounts replaces a conversation's per-connector seat
// overrides (#988): server name → account label, already validated by the
// HTTP layer against the live seat catalog. nil/empty clears every override
// (back to the user's defaults). Owner-scoped; soft-deleted conversations
// are not mutable (#596).
func (s *Store) SetConversationMCPAccounts(ctx context.Context, userEmail, convID string, accounts map[string]string) error {
	if accounts == nil {
		accounts = map[string]string{}
	}
	payload, err := json.Marshal(accounts)
	if err != nil {
		return fmt.Errorf("marshal mcp accounts: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ownerEmail, err := s.lockAndVerifyOwnedOrMultiplayerTx(ctx, tx, userEmail, convID)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE conversations SET mcp_accounts = $1, updated_at = $2
		 WHERE id = $3 AND user_email = $4 AND deleted_at IS NULL`,
		payload, time.Now().Unix(), convID, ownerEmail,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConversationNotFound
	}
	return tx.Commit()
}

// SetModel updates the per-chat OpenRouter slug. Empty model clears the
// stored value; the frontend will supply its DEFAULT_MODEL on the next turn.
// deleted_at IS NULL matches SetShareToken: a soft-deleted conversation is
// not mutable (#596) — the guard is applied uniformly across the setters.
//
// A chat that moves to another model starts the count of its patrols' failed
// runs afresh (docs/PATROL-ALERTS.md), as editing the patrol does.
func (s *Store) SetModel(ctx context.Context, userEmail, convID, model string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var before string
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(model, '') FROM conversations
		  WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL FOR UPDATE`, convID, userEmail,
	).Scan(&before); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConversationNotFound
		}
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE conversations SET model = $1, updated_at = $2 WHERE id = $3`, model, time.Now().Unix(), convID); err != nil {
		return err
	}
	if model != before {
		if err := clearPatrolCountsForModelTx(ctx, tx, convID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ConversationModelEntry is a lightweight summary returned by
// ListConversationsForModelUpdate for `fleet chat set-model --dry-run` and
// operator model rollouts.
type ConversationModelEntry struct {
	ID          string `json:"id"`
	UserEmail   string `json:"user_email"`
	Model       string `json:"model"`
	Title       string `json:"title"`
	Lockdown    bool   `json:"lockdown"`
	HasMessages bool   `json:"has_messages"`
}

// ConversationModelRolloutResult summarizes a conversation model rollout.
type ConversationModelRolloutResult struct {
	MatchedCount  int `json:"matched_count"`
	UpdatedCount  int `json:"updated_count"`
	NotifiedCount int `json:"notified_count"`
}

// ListConversationsForModelUpdate lists non-deleted conversations that would be
// inspected by BulkUpdateConversationModel / RolloutConversationModel.
// When includeLockdown is false, lockdown conversations are excluded.
func (s *Store) ListConversationsForModelUpdate(ctx context.Context, fromModel string, includeLockdown bool) ([]ConversationModelEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.id, c.user_email, COALESCE(c.model, ''), COALESCE(c.title, ''), COALESCE(c.lockdown, FALSE),
		        EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id)
		 FROM conversations c
		 WHERE c.deleted_at IS NULL
		   AND ($1 = '' OR c.model = $1)
		   AND ($2 OR NOT COALESCE(c.lockdown, FALSE))
		 ORDER BY c.updated_at DESC, c.id ASC`,
		strings.TrimSpace(fromModel), includeLockdown,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationModelEntry
	for rows.Next() {
		var e ConversationModelEntry
		if err := rows.Scan(&e.ID, &e.UserEmail, &e.Model, &e.Title, &e.Lockdown, &e.HasMessages); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// BulkUpdateConversationModel updates the pinned model on all non-deleted
// conversations (or only those currently matching fromModel when non-empty).
// When includeLockdown is false, lockdown conversations are left untouched so
// bulk updates respect the deployment's lockdown allow-list. Leaves updated_at
// untouched so bulk model migrations do not reorder users' sidebar conversation
// lists or reset retention TTL timestamps.
func (s *Store) BulkUpdateConversationModel(ctx context.Context, model, fromModel string, includeLockdown bool) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`WITH moved AS (
		   UPDATE conversations
		      SET model = $1
		    WHERE deleted_at IS NULL
		      AND ($2 = '' OR model = $2)
		      AND ($3 OR NOT COALESCE(lockdown, FALSE))
		   RETURNING id
		 ), cleared AS ( -- as SetModel does
		   UPDATE `+chatSchedulesTable+` SET `+clearPatrolCountSQL+`
		    WHERE conversation_id IN (SELECT id FROM moved) AND status IN ('active', 'paused')
		      AND (failure_streak <> 0 OR alert_level <> 0)
		 )
		 SELECT count(*) FROM moved`,
		strings.TrimSpace(model), strings.TrimSpace(fromModel), includeLockdown,
	).Scan(&n)
	return n, err
}

const modelRolloutAdvisoryLockKey int64 = 0x464c545f4d524f4c // "FLT_MROL"

func discardSQLConn(conn *sql.Conn) {
	if conn == nil {
		return
	}
	_ = conn.Raw(func(_ any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

// AcquireModelRolloutLock acquires a session-scoped PostgreSQL advisory lock on
// a dedicated connection so concurrent HTTP and CLI model rollouts serialize
// across both the chat and scheduler phases. The connection is not the
// pool's (lockConn): the rollout runs its own queries while it holds the lock.
func (s *Store) AcquireModelRolloutLock(ctx context.Context) (func(), error) {
	if s == nil || s.db == nil {
		return func() {}, nil
	}
	conn, err := s.lockConn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire model rollout lock connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, modelRolloutAdvisoryLockKey); err != nil {
		// Context cancellation can race with Postgres granting the session lock;
		// discard the underlying session so a half-locked connection never returns
		// to database/sql's idle pool.
		discardSQLConn(conn)
		return nil, fmt.Errorf("acquire model rollout advisory lock: %w", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			var unlocked bool
			if err := conn.QueryRowContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, modelRolloutAdvisoryLockKey).Scan(&unlocked); err != nil || !unlocked {
				discardSQLConn(conn)
				return
			}
			_ = conn.Close()
		})
	}, nil
}

const pendingFallbackRolloutSettingKey = "model_rollout_pending_fallback_from"

// PendingFallbackRolloutFrom returns any durably persisted previous fallback
// tier whose chat/task migration did not yet complete. Backed reports false
// only when s or s.db is nil (embedded test Store).
func (s *Store) PendingFallbackRolloutFrom(ctx context.Context) (string, bool, error) {
	if s == nil || s.db == nil {
		return "", false, nil
	}
	ws, err := s.WorkspaceSettings(ctx)
	if err != nil {
		return "", true, err
	}
	return strings.TrimSpace(ws[pendingFallbackRolloutSettingKey].Value), true, nil
}

// SetPendingFallbackRolloutFrom durably records (or clears when from == "") the
// previous fallback tier until its rollout succeeds.
func (s *Store) SetPendingFallbackRolloutFrom(ctx context.Context, from string) error {
	if s == nil || s.db == nil {
		return nil
	}
	from = strings.TrimSpace(from)
	if from == "" {
		return s.DeleteWorkspaceSetting(ctx, pendingFallbackRolloutSettingKey)
	}
	_, err := s.SetWorkspaceSetting(ctx, pendingFallbackRolloutSettingKey, from, "system")
	return err
}

// RolloutConversationModel upgrades the pinned model on matching non-deleted
// conversations whose model actually differs from `model`, optionally inserting
// a UI-only model_upgraded notice entry into conversations that already have at
// least one message. Conversations already on `model` are left untouched (so
// repeating a rollout is idempotent and never posts duplicate notices), empty
// unused conversations update silently without cluttering an empty screen, and
// conversations.updated_at is preserved so sidebar order and retention TTLs
// stay intact.
func (s *Store) RolloutConversationModel(ctx context.Context, model, fromModel string, includeLockdown, notify bool) (ConversationModelRolloutResult, error) {
	target := strings.TrimSpace(model)
	from := strings.TrimSpace(fromModel)
	if target == "" {
		return ConversationModelRolloutResult{}, fmt.Errorf("target model is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ConversationModelRolloutResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx,
		`SELECT c.id, COALESCE(c.model, ''),
		        EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id)
		 FROM conversations c
		 WHERE c.deleted_at IS NULL
		   AND ($1 = '' OR c.model = $1)
		   AND ($2 OR NOT COALESCE(c.lockdown, FALSE))
		 ORDER BY c.id ASC
		 FOR UPDATE`,
		from, includeLockdown,
	)
	if err != nil {
		return ConversationModelRolloutResult{}, err
	}
	type candidate struct {
		id          string
		prevModel   string
		hasMessages bool
	}
	var changed []candidate
	matched := 0
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.prevModel, &c.hasMessages); err != nil {
			_ = rows.Close()
			return ConversationModelRolloutResult{}, err
		}
		matched++
		if strings.TrimSpace(c.prevModel) != target {
			changed = append(changed, c)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return ConversationModelRolloutResult{}, err
	}
	_ = rows.Close()

	if len(changed) == 0 {
		if err := tx.Commit(); err != nil {
			return ConversationModelRolloutResult{}, err
		}
		return ConversationModelRolloutResult{MatchedCount: matched}, nil
	}

	ids := make([]string, len(changed))
	for i, c := range changed {
		ids[i] = c.id
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE conversations SET model = $1 WHERE id = ANY($2::text[])`,
		target, ids,
	); err != nil {
		return ConversationModelRolloutResult{}, err
	}
	if err := clearPatrolCountsForModelTx(ctx, tx, ids...); err != nil {
		return ConversationModelRolloutResult{}, err
	}

	notified := 0
	if notify {
		now := time.Now().Unix()
		for _, c := range changed {
			if !c.hasMessages {
				continue
			}
			payload, err := json.Marshal(agent.FormatModelUpgradeNotice(c.prevModel, target))
			if err != nil {
				return ConversationModelRolloutResult{}, err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO messages (conversation_id, role, type, content, created_at, injected_context)
				 VALUES ($1, 'system', $2, $3, $4, '')`,
				c.id, agent.EntryTypeNotice, string(payload), now,
			); err != nil {
				return ConversationModelRolloutResult{}, err
			}
			notified++
		}
	}

	if err := tx.Commit(); err != nil {
		return ConversationModelRolloutResult{}, err
	}
	return ConversationModelRolloutResult{
		MatchedCount:  matched,
		UpdatedCount:  len(changed),
		NotifiedCount: notified,
	}, nil
}

// SetPersona updates the conversation's persona before any messages have been
// recorded. Once a conversation has history entries, its persona is locked so
// the system prompt and tool allowlist stay stable across turns.
func (s *Store) SetPersona(ctx context.Context, userEmail, convID, persona string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE conversations SET persona = $1, updated_at = $2
		 WHERE id = $3 AND user_email = $4 AND deleted_at IS NULL
		   AND NOT EXISTS (SELECT 1 FROM messages WHERE conversation_id = $3)`,
		persona, time.Now().Unix(), convID, userEmail,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConversationNotFound
	}
	return nil
}

// UpdateTitle sets the title from the AUTO-titler (#302). It is guarded by
// title_locked = FALSE so a manual rename or a title kept at create
// (WithLockedTitle) is never overwritten; when the
// title is locked it makes no change and returns ErrTitleLocked, which the
// caller treats as a benign skip. A soft-deleted conversation is likewise
// skipped (deleted_at IS NULL, #596).
func (s *Store) UpdateTitle(ctx context.Context, userEmail, convID, title string) error {
	title = pgtext.Content(title)
	res, err := s.db.ExecContext(ctx,
		`UPDATE conversations SET title = $1, updated_at = $2 WHERE id = $3 AND user_email = $4 AND title_locked = FALSE AND deleted_at IS NULL`,
		title, time.Now().Unix(), convID, userEmail,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Either the row is locked or it's gone; the auto-titler skips both.
		return ErrTitleLocked
	}
	return nil
}

// RenameTitle applies a MANUAL rename (#302): it sets the title and locks it
// (title_locked = TRUE) in one statement, unconditionally — a manual rename
// always wins and pins the name against the auto-titler thereafter. A
// soft-deleted conversation is not mutable (deleted_at IS NULL, #596).
func (s *Store) RenameTitle(ctx context.Context, userEmail, convID, title string) error {
	return s.updateOwnedConversation(ctx, userEmail, convID, "title = $1, title_locked = TRUE", pgtext.Content(title))
}

// SetPinned toggles the pin state for a conversation. A soft-deleted
// conversation is not mutable (deleted_at IS NULL, #596).
func (s *Store) SetPinned(ctx context.Context, userEmail, convID string, pinned bool) error {
	return s.updateOwnedConversation(ctx, userEmail, convID, "pinned = $1", pinned)
}

// SetArchived archives or unarchives a conversation (#282). archived=true sets
// archived_at = now; archived=false clears it (NULL). Archiving also clears the
// pin: "pinned" means keep-prominent, which is the opposite of filing away, so
// the two states are mutually exclusive (the issue's pinned-interaction rule).
// A soft-deleted conversation is not mutable (deleted_at IS NULL, #596).
//
// Archiving also UNSHARES the chat with the team (ADR-0079): team_visible and
// the stamped audience are cleared in the same statement. Every read gate
// already refused an archived chat, so this changes no access at the moment
// of archiving — what it changes is unarchive, which brings the chat back as
// Only you rather than silently re-exposing it (and every output presented in
// it since) to the team. Unarchive clears them too, unconditionally: whatever
// state the archived row is in (a pre-ADR-0079 share that was archived before
// this rule, or any write that slipped past SetConversationTeamVisible's
// archived refusal), unarchive never reopens team access. The owner's
// per-file exclusions are untouched, so sharing again restores their earlier
// file choices.
//
// Archiving also PAUSES every active patrol and timer in the chat, in the same
// transaction: nobody reads an archived chat, so its schedules would only
// spend. Unarchiving leaves them paused.
//
// For the same reason archiving CANCELS the chat's Autonomous show_ui
// auto-submits in that transaction (cancelActiveUIAutoSubmitsTx): a pending or
// paused countdown, and one that already fired whose queued input has not
// started, as a Stop cancels them. Otherwise the countdown would run out a
// few seconds later and start an Autonomous turn in the archived chat. It
// returns the auto-submits it cancelled (none on unarchive), so the caller can
// tell a tab following a turn in the chat that the countdown is gone. One the
// chat's running turn arms after the archive is refused by the sweep, which
// re-checks the archive when the countdown runs out (sweepOneUIAutoSubmit).
func (s *Store) SetArchived(ctx context.Context, userEmail, convID string, archived bool) ([]UIAutoSubmit, error) {
	nowMs := time.Now().UnixMilli()
	now := nowMs / 1000
	var archivedAt any // NULL when unarchiving
	pinned := false    // archiving always unpins; unarchiving leaves it unpinned
	if archived {
		archivedAt = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE conversations SET archived_at = $1, pinned = $2, updated_at = $3,
			`+unshareConversationSet+`
		 WHERE id = $4 AND user_email = $5 AND deleted_at IS NULL`,
		archivedAt, pinned, now, convID, userEmail,
	)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrConversationNotFound
	}
	var cancelled []UIAutoSubmit
	if archived {
		// A filed-away chat must not keep spending: its patrols and timers
		// are paused with it (pauseConversationSchedulesTx). They stay paused
		// on unarchive; whoever brings the chat back resumes what they want.
		paused, err := pauseConversationSchedulesTx(ctx, tx, convID, now)
		if err != nil {
			return nil, err
		}
		if paused > 0 {
			if err := s.appendNoticeTx(ctx, tx, convID, NoticeArchivePausedSchedules, archivePausedNotice(paused)); err != nil {
				return nil, err
			}
		}
		// The UPDATE above holds the conversation's row lock, the lock the
		// sweep takes before it fires a countdown, so a sweep either fired
		// before this (its queued input is cancelled here) or finds the
		// chat archived.
		if cancelled, _, err = cancelActiveUIAutoSubmitsTx(ctx, tx, convID, "", nowMs); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for i := range cancelled {
		cancelled[i] = cancelled[i].WithRemainingMs(nowMs)
	}
	return cancelled, nil
}

// nullableSeconds converts a scanned nullable INTEGER column into the *int the
// Conversation struct uses: NULL → nil ("use the global default"), present →
// a heap-allocated copy. Kept narrow so List/Get scan the per-conversation
// approval-timeout override identically (#225).
func nullableSeconds(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

// SetApprovalTimeout sets (or clears) the per-conversation approval-timeout
// override (#225). seconds == nil clears it back to the global default; a
// non-nil pointer stores that many seconds. Callers validate the range at the
// HTTP layer; the store only persists. Scoped by user_email so a caller can
// only touch their own conversations. A soft-deleted conversation is not
// mutable (deleted_at IS NULL, #596).
func (s *Store) SetApprovalTimeout(ctx context.Context, userEmail, convID string, seconds *int) error {
	var arg any // NULL when clearing
	if seconds != nil {
		arg = *seconds
	}
	return s.updateOwnedConversation(ctx, userEmail, convID, "approval_timeout_seconds = $1", arg)
}

// Per-conversation approval modes (migration 0200).
const (
	ConversationApprovalManual     = "manual"
	ConversationApprovalAuto       = "auto"
	ConversationApprovalAutonomous = "autonomous"
)

// ParseConversationApprovalMode normalizes and validates a per-conversation
// approval mode ("manual", "auto", or "autonomous").
func ParseConversationApprovalMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ConversationApprovalManual:
		return ConversationApprovalManual, true
	case ConversationApprovalAuto:
		return ConversationApprovalAuto, true
	case ConversationApprovalAutonomous:
		return ConversationApprovalAutonomous, true
	default:
		return "", false
	}
}

// EffectiveApprovalMode returns the canonical approval mode for c, reconciling
// legacy/in-memory callers that only populated AutoApprove.
func (c *Conversation) EffectiveApprovalMode() string {
	if c == nil {
		return ConversationApprovalManual
	}
	switch strings.ToLower(strings.TrimSpace(c.ApprovalMode)) {
	case ConversationApprovalAutonomous:
		return ConversationApprovalAutonomous
	case ConversationApprovalAuto:
		return ConversationApprovalAuto
	default:
		if c.AutoApprove {
			return ConversationApprovalAuto
		}
		return ConversationApprovalManual
	}
}

// SetAutoApprove sets the per-conversation auto-approve toggle while keeping
// approval_mode in lockstep (true preserves an existing "autonomous" mode or
// sets "auto"; false resets to "manual"). Scoped by user_email so a caller can
// only touch their own conversations. A soft-deleted conversation is not
// mutable (deleted_at IS NULL, #596).
func (s *Store) SetAutoApprove(ctx context.Context, userEmail, convID string, enabled bool) error {
	if enabled {
		return s.updateOwnedConversation(
			ctx,
			userEmail,
			convID,
			"auto_approve = TRUE, approval_mode = CASE WHEN approval_mode = 'autonomous' THEN 'autonomous' ELSE 'auto' END",
		)
	}
	return s.setOwnedApprovalModeAndCancelAutoSubmits(ctx, userEmail, convID, ConversationApprovalManual, false)
}

// SetApprovalMode sets the per-conversation approval mode ("manual", "auto",
// or "autonomous") and keeps auto_approve in lockstep. Scoped by user_email.
func (s *Store) SetApprovalMode(ctx context.Context, userEmail, convID, mode string) error {
	normalized, ok := ParseConversationApprovalMode(mode)
	if !ok {
		return fmt.Errorf("invalid approval_mode %q: must be manual, auto, or autonomous", mode)
	}
	autoApprove := normalized != ConversationApprovalManual
	if normalized != ConversationApprovalAutonomous {
		return s.setOwnedApprovalModeAndCancelAutoSubmits(ctx, userEmail, convID, normalized, autoApprove)
	}
	return s.updateOwnedConversation(ctx, userEmail, convID, "approval_mode = $1, auto_approve = $2", normalized, autoApprove)
}

// SharedConversation is the read-only public snapshot returned for a valid
// share token (#226). It deliberately omits id and user_email: an observer with
// the link learns the content but neither the internal ID nor who authored it.
type SharedConversation struct {
	Title     string               `json:"title"`
	Persona   string               `json:"persona"`
	Model     string               `json:"model"`
	CreatedAt int64                `json:"created_at"`
	SharedAt  int64                `json:"shared_at"`
	Messages  []agent.HistoryEntry `json:"messages"`
}

// SetShareToken (re)issues the public read-only share token for a conversation
// the caller owns (#226). Revoke-then-reissue: a second call rotates the token
// and resets shared_at. expiresAt is the optional unix-seconds expiry (nil =
// never expires). Scoped by user_email so a caller can only share their own
// conversation.
func (s *Store) SetShareToken(ctx context.Context, ownerEmail, convID, token string, expiresAt *int64) error {
	var expiresArg any // NULL when no expiry
	if expiresAt != nil {
		expiresArg = *expiresAt
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE conversations SET share_token = $1, shared_at = $2, share_expires_at = $3
		 WHERE id = $4 AND user_email = $5 AND deleted_at IS NULL`,
		token, time.Now().Unix(), expiresArg, convID, ownerEmail,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConversationNotFound
	}
	return nil
}

// RevokeShareToken clears the share token (and its metadata) for a conversation
// the caller owns (#226). Genuinely idempotent: revoking an already-unshared
// conversation matches the row but changes no columns (RowsAffected = 0), which
// is still success — so a double DELETE answers 204 both times rather than a
// spurious 500. Ownership is enforced by the WHERE clause AND by the handler's
// pre-check (which distinguishes a non-owned id as 404). deleted_at IS NULL
// matches SetShareToken: a soft-deleted conversation is not mutable.
func (s *Store) RevokeShareToken(ctx context.Context, ownerEmail, convID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE conversations SET share_token = NULL, shared_at = NULL, share_expires_at = NULL
		 WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL`,
		convID, ownerEmail,
	)
	return err
}

// GetConversationByShareToken returns the read-only snapshot for a share token,
// or (nil, nil) when the token is unknown, revoked, or expired (#226). The
// lookup is NOT scoped by user — anyone with the token may read it — but expiry
// is enforced server-side here (now is unix seconds). It excludes soft-deleted
// conversations so a tombstoned chat can't be read through a stale link.
func (s *Store) GetConversationByShareToken(ctx context.Context, token string, now int64) (*SharedConversation, error) {
	if token == "" {
		return nil, nil
	}
	var (
		id  string
		out SharedConversation
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, title, persona, model, created_at, COALESCE(shared_at, 0)
		 FROM conversations
		 WHERE share_token = $1 AND deleted_at IS NULL
		   AND (share_expires_at IS NULL OR share_expires_at > $2)`,
		token, now,
	).Scan(&id, &out.Title, &out.Persona, &out.Model, &out.CreatedAt, &out.SharedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	msgs, err := s.LoadHistory(ctx, id)
	if err != nil {
		return nil, err
	}
	// Expose ONLY user/assistant text to the public snapshot. The full history
	// also carries tool_call / tool_result / reasoning entries whose content can
	// include command output, API responses, or other internals that were never
	// meant to be shared. Filtering here (not just in the UI) is the security
	// boundary: any consumer of this snapshot — including a raw JSON fetch —
	// sees the transcript, not the agent's working trace (#226).
	out.Messages = make([]agent.HistoryEntry, 0, len(msgs))
	//
	// A compaction summary passes only as a content-free boundary (the same
	// filter the team view uses, teamTranscriptEntry): it splits the rendered
	// replies where the owner's chat does, and carries none of the summary.
	for _, m := range msgs {
		if m, ok := teamTranscriptEntry(m); ok {
			// Drop the persisted messages.id from the PUBLIC snapshot. LoadHistory
			// populates it for the owner's branching flow (#454), but the #226 share
			// contract deliberately omits internal identifiers — a global BIGSERIAL id
			// would leak cross-conversation row ordering/volume to an anonymous viewer.
			m.ID = 0
			m.Content = stripPublicShareContentFields(m.Content)
			out.Messages = append(out.Messages, m)
		}
	}
	return &out, nil
}

func stripPublicShareContentFields(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	if _, has := obj["sender_email"]; !has {
		return raw
	}
	delete(obj, "sender_email")
	delete(obj, "images")
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

// AutoArchiveOlderThan archives unpinned, not-already-archived conversations
// whose updated_at is older than d (#282). Returns the count archived. A zero or
// negative duration is a no-op (the feature is disabled). This is a softer
// alternative to the TTL hard-delete in SweepExpired — conversations are filed
// away rather than destroyed. Project conversations (#509) are exempt like
// they are from the sweep: auto-archiving one would silently pull it out of
// its project's rail tree. So is a chat with a patrol or timer (QA #2102): a
// monthly patrol's chat is quiet between runs because nothing is due, not
// because it is finished with, and this UPDATE, unlike SetArchived, pauses
// nothing, so it left an active patrol inside an archived chat.
func (s *Store) AutoArchiveOlderThan(ctx context.Context, d time.Duration) (int, error) {
	if d <= 0 {
		return 0, nil
	}
	now := time.Now().Unix()
	cutoff := time.Now().Add(-d).Unix()
	res, err := s.db.ExecContext(ctx,
		`UPDATE conversations SET archived_at = $1, updated_at = $2
		 WHERE pinned = FALSE AND archived_at IS NULL AND project_id IS NULL AND COALESCE(multiplayer, FALSE) = FALSE AND COALESCE(team_visible, FALSE) = FALSE AND updated_at < $3
		   AND `+noLiveScheduleClause,
		now, now, cutoff,
	)
	if err != nil {
		return 0, fmt.Errorf("auto-archive: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Delete removes a conversation and (via FK cascade) its content rows. Usage
// metrics deliberately survive hard deletion: they are accounting records and
// retain no transcript content (migration 038). When
// FLEET_CONVERSATION_SOFT_DELETE=true it instead tombstones the row
// (deleted_at = NOW()) so a future restore can undelete it; the hard DELETE
// is deferred to the 30-day sweeper in SweepExpired.
func (s *Store) Delete(ctx context.Context, userEmail, convID string) error {
	if s.softDelete {
		res, err := s.db.ExecContext(ctx,
			`UPDATE conversations SET deleted_at = NOW(), updated_at = $1 WHERE id = $2 AND user_email = $3 AND deleted_at IS NULL`,
			time.Now().Unix(), convID, userEmail,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrConversationNotFound
		}
		return nil
	}
	// deleted_at IS NULL: a chat an administrator moved to the recycle bin
	// (ADR-0116) is not the owner's to hard-delete out from under a restore.
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM conversations WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL`,
		convID, userEmail,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrConversationNotFound
	}
	return nil
}

// temporaryConversationClause is the ONE definition of a temporary
// conversation: what the retention sweep deletes for inactivity, what the cap
// evicts, what "Delete temporary chats" (DeleteAllUnpinned) removes, and what
// the all_matching bulk delete (DeleteAllMatching) may remove. A
// chat is temporary unless something keeps it: a pin, the archive, a project,
// a public link, team visibility, Multiplayer, or an armed or paused patrol
// or timer. One constant, so these paths cannot disagree — and so a chat
// the rail does not mark as temporary is never one of them. The web client
// mirrors it (web/src/app/chat/ui/deleteAllUnpinnedScope.ts).
const temporaryConversationClause = `pinned = FALSE AND archived_at IS NULL AND deleted_at IS NULL AND share_token IS NULL AND project_id IS NULL` +
	` AND COALESCE(multiplayer, FALSE) = FALSE AND COALESCE(team_visible, FALSE) = FALSE` +
	` AND ` + noLiveScheduleClause

// noLiveScheduleClause holds for a conversation with no armed or paused patrol
// or timer.
const noLiveScheduleClause = `NOT EXISTS (SELECT 1 FROM ` + chatSchedulesTable + ` cs WHERE cs.conversation_id = conversations.id AND cs.status IN ('active', 'paused'))`

// The bulk deletes below come in two steps, so that the caller can stop what
// is running in the chats before they go (internal/httpapi
// conversation_removal.go): it reads the set (TemporaryConversationIDs,
// MatchingConversationIDs, OwnsConversations), stops the chats' work, then
// deletes. DeleteAllUnpinned and DeleteAllMatching delete only ids, the set
// the caller read and stopped, and of those only the ones that still match:
// a chat created since is not deleted with work nobody stopped, and a chat
// pinned since is kept.

// queryConversationIDs runs query, which returns one column of conversation
// ids (a SELECT, or a DELETE / UPDATE ... RETURNING id).
func (s *Store) queryConversationIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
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
		out = append(out, id)
	}
	return out, rows.Err()
}

// TemporaryConversationIDs lists the user's temporary conversations
// (temporaryConversationClause): what DeleteAllUnpinned deletes.
func (s *Store) TemporaryConversationIDs(ctx context.Context, userEmail string) ([]string, error) {
	return s.queryConversationIDs(ctx,
		`SELECT id FROM conversations WHERE user_email = $1 AND `+temporaryConversationClause,
		userEmail)
}

// DeleteAllUnpinned removes the user's TEMPORARY conversations
// (temporaryConversationClause) among ids, the set TemporaryConversationIDs
// read — the sidebar's "Delete temporary chats" — and returns the ids it
// removed. Pinned conversations — and archived ones (#282), which the user
// can't see when triggering this from the sidebar and which represent an
// intentional "keep" state — are untouched, and so is every chat something
// else keeps: a chat shared by link or with the team, a Multiplayer chat
// other people are in, and a chat with an armed or paused patrol or timer.
// It used to delete those too, which made "delete temporary chats" remove
// chats the retention sweep itself would never touch. In soft-delete mode it
// tombstones instead of hard-deleting.
//
// Project conversations are exempt too (#509), keying the same way the rail's
// Temporary section and the retention sweep already do: filing a chat into a
// project takes it OUT of the list this action clears, so sweeping it anyway
// deleted a chat the user could not see in the section they were emptying —
// and made "chats in a project don't expire" false at the one moment it
// mattered most.
func (s *Store) DeleteAllUnpinned(ctx context.Context, userEmail string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if s.softDelete {
		return s.queryConversationIDs(ctx,
			`UPDATE conversations SET deleted_at = NOW(), updated_at = $1
			 WHERE user_email = $2 AND id = ANY($3) AND `+temporaryConversationClause+` RETURNING id`,
			time.Now().Unix(), userEmail, ids)
	}
	return s.queryConversationIDs(ctx,
		`DELETE FROM conversations WHERE user_email = $1 AND id = ANY($2) AND `+temporaryConversationClause+` RETURNING id`,
		userEmail, ids)
}

// OwnsConversations reports whether every one of ids is a live conversation
// of the user's: DeleteByIDs's ownership check.
func (s *Store) OwnsConversations(ctx context.Context, userEmail string, ids []string) (bool, error) {
	var owned int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM conversations WHERE id = ANY($1) AND user_email = $2 AND deleted_at IS NULL`,
		ids, userEmail,
	).Scan(&owned); err != nil {
		return false, err
	}
	return owned == len(ids), nil
}

// OwnedConversationIDs returns those of ids that are live conversations of
// the user's, in no particular order. The owner's delete re-reads its set
// with it once no transfer of those chats can begin (internal/httpapi
// conversation_removal.go), so a chat that changed owner since it was first
// read is left alone.
func (s *Store) OwnedConversationIDs(ctx context.Context, userEmail string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return s.queryConversationIDs(ctx,
		`SELECT id FROM conversations WHERE id = ANY($1) AND user_email = $2 AND deleted_at IS NULL`,
		ids, userEmail)
}

// DeleteByIDs removes the conversations identified by ids, scoped by ownership.
// Returns ErrForeignConversation (mapped to 403 by the HTTP layer) if any
// supplied ID is not owned by the caller or does not exist — in that case the
// whole operation is a no-op. In soft-delete mode it tombstones instead of
// hard-deleting. The caller is responsible for capping len(ids) (HTTP layer
// enforces 100).
func (s *Store) DeleteByIDs(ctx context.Context, userEmail string, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	// Ownership pre-check: every supplied ID must exist and belong to the
	// caller. A foreign or unknown ID aborts the whole request — never a
	// partial delete — matching the issue's "one foreign ID aborts the whole
	// request" policy.
	owned, err := s.OwnsConversations(ctx, userEmail, ids)
	if err != nil {
		return 0, err
	}
	if !owned {
		return 0, ErrForeignConversation
	}
	if s.softDelete {
		res, err := s.db.ExecContext(ctx,
			`UPDATE conversations SET deleted_at = NOW(), updated_at = $1
			 WHERE id = ANY($2) AND user_email = $3 AND deleted_at IS NULL`,
			time.Now().Unix(), ids, userEmail,
		)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return int(n), nil
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM conversations WHERE id = ANY($1) AND user_email = $2`,
		ids, userEmail,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// MatchingConversationIDs lists the user's TEMPORARY conversations
// (temporaryConversationClause) that carry every one of labels (none: any):
// what DeleteAllMatching deletes. labels has the list's semantics
// (ListFilter).
func (s *Store) MatchingConversationIDs(ctx context.Context, userEmail string, labels []string) ([]string, error) {
	return s.queryConversationIDs(ctx,
		`SELECT id FROM conversations
		 WHERE user_email = $1 AND `+temporaryConversationClause+`
		   AND ($2::text[] IS NULL OR labels @> $2::text[])`,
		userEmail, labelsFilterArg(labels))
}

// DeleteAllMatching removes (or, in soft-delete mode, tombstones) the user's
// temporary conversations carrying every one of labels among ids, the set
// MatchingConversationIDs read, and returns the ids it removed. No labels is
// "no label filter", which makes it exactly DeleteAllUnpinned.
//
// The filter is bound as a parameter with an `$n IS NULL` short-circuit so no
// SQL is concatenated from the input (defense against injection-by-clause).
//
// It keeps what DeleteAllUnpinned and the retention sweep keep, through the
// same temporaryConversationClause rather than a copy of it: a pinned or
// archived chat, a project chat, a chat shared by link or with the team, a
// Multiplayer chat and a chat with an armed or paused patrol or timer. It used
// to check only the pin and the project, so a confirmed "delete everything
// labelled q4" removed archived chats the q4 list does not show, and every
// kind of shared or scheduled chat (F-214). Deleting a specific kept chat
// stays possible through the targeted DeleteByIDs, which the user reaches by
// selecting it.
func (s *Store) DeleteAllMatching(ctx context.Context, userEmail string, labels, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if s.softDelete {
		return s.queryConversationIDs(ctx,
			`UPDATE conversations SET deleted_at = NOW(), updated_at = $1
			 WHERE user_email = $2 AND id = ANY($4) AND `+temporaryConversationClause+`
			   AND ($3::text[] IS NULL OR labels @> $3::text[])
			 RETURNING id`,
			time.Now().Unix(), userEmail, labelsFilterArg(labels), ids)
	}
	return s.queryConversationIDs(ctx,
		`DELETE FROM conversations
		 WHERE user_email = $1 AND id = ANY($3) AND `+temporaryConversationClause+`
		   AND ($2::text[] IS NULL OR labels @> $2::text[])
		 RETURNING id`,
		userEmail, labelsFilterArg(labels), ids)
}

// labelsFilterArg binds a label filter: NULL for none (every row passes),
// else the labels a row must all carry (array containment).
func labelsFilterArg(labels []string) any {
	if len(labels) == 0 {
		return nil
	}
	return labels
}

// BulkPatch applies the supplied mutations to the conversations identified by
// ids in a single transaction. A nil pointer (pinned / labels) means "leave that
// field untouched"; a non-nil pointer — including an empty labels slice —
// overwrites the stored value. Returns ErrForeignConversation (mapped to 403) if
// any supplied ID is foreign or unknown; the transaction rolls back so nothing
// is mutated. The caller caps len(ids) (HTTP layer enforces 100).
func (s *Store) BulkPatch(ctx context.Context, userEmail string, ids []string, pinned *bool, labels []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// Ownership pre-check: count rows the caller owns (and that are live).
	var owned int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM conversations WHERE id = ANY($1) AND user_email = $2 AND deleted_at IS NULL`,
		ids, userEmail,
	).Scan(&owned); err != nil {
		return 0, err
	}
	if owned != len(ids) {
		return 0, ErrForeignConversation
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE conversations
         SET pinned     = COALESCE($3, pinned),
             labels     = COALESCE($4, labels),
             updated_at = $5
         WHERE id = ANY($1) AND user_email = $2 AND deleted_at IS NULL`,
		ids, userEmail,
		pinned, labels,
		time.Now().Unix(),
	)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ListFilter constrains ListFiltered (#258). The zero value lists all active
// conversations (the default sidebar view). ArchivedOnly selects the archived
// section instead (#282). Labels has AND semantics — every listed label must be
// present (Postgres array containment).
type ListFilter struct {
	ArchivedOnly bool
	Labels       []string
}

// ListFiltered returns the user's conversations matching f, pinned first, newest
// first. See ListFilter for the filter semantics (#258). When ArchivedOnly is
// false it returns only active (archived_at IS NULL) conversations — the default
// sidebar view; when true it returns only the archived ones (#282), so the
// frontend can render them in a separate, collapsed section.
func (s *Store) ListFiltered(ctx context.Context, userEmail string, f ListFilter) ([]Conversation, error) {
	// A single CONSTANT query with a sentinel-guarded optional filter (mirroring
	// DeleteAllMatching) — no string concatenation, so every value is bound and
	// the query plan is stable. $2 picks the active/archived partition; $3 (NULL =
	// no label filter) does AND-containment.
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+conversationColumns+`
		 FROM conversations
		 WHERE user_email = $1 AND deleted_at IS NULL
		   AND (CASE WHEN $2 THEN archived_at IS NOT NULL ELSE archived_at IS NULL END)
		   AND ($3::text[] IS NULL OR labels @> $3::text[])
		 ORDER BY pinned DESC, updated_at DESC, id DESC`,
		userEmail, f.ArchivedOnly, labelsFilterArg(f.Labels),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := scanConversationRows(rows)
	if err != nil {
		return nil, err
	}
	// Which of them an armed or paused patrol or timer keeps. One extra
	// read for the listing, so the rail never marks a scheduled chat as
	// temporary (and never counts it for "Delete temporary chats").
	scheduled, err := s.conversationsWithLiveSchedule(ctx, userEmail)
	if err != nil {
		return nil, err
	}
	pending, err := s.conversationsWithPendingApprovals(ctx, userEmail)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].HasSchedule = scheduled[list[i].ID]
		list[i].PendingApprovalCount = pending[list[i].ID]
	}
	return list, nil
}

// notDisplayOnlyCardSQL leaves out of a count of waiting cards the ones that
// ask for no decision. A preview_email card shows a draft: Dismiss is its only
// action and it never expires, so counted as waiting it would keep a chat
// "waiting for your approval" for good. Its row is kept (the audit trail, and
// the card on reload), and send_email, which does wait for a person, counts.
// Reads the approvals row as "a".
const notDisplayOnlyCardSQL = `a.tool_name <> 'preview_email'`

// conversationsWithPendingApprovals returns the count of non-expired pending
// approval cards awaiting userEmail's decision per conversation id
// (display-only cards left out: notDisplayOnlyCardSQL).
func (s *Store) conversationsWithPendingApprovals(ctx context.Context, userEmail string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.conversation_id, COUNT(*)
		   FROM approvals a
		   JOIN conversations c ON c.id = a.conversation_id
		  WHERE a.user_email = $1
		    AND a.status = 'pending' AND `+notDisplayOnlyCardSQL+`
		    AND (a.expires_at IS NULL OR a.expires_at = 0 OR a.expires_at > $2)
		    AND c.deleted_at IS NULL
		  GROUP BY a.conversation_id`,
		userEmail, time.Now().Unix(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// conversationsWithLiveSchedule returns the ids of userEmail's conversations
// that have an armed or paused patrol or timer — the schedule clause of
// temporaryConversationClause, read for a whole listing at once.
func (s *Store) conversationsWithLiveSchedule(ctx context.Context, userEmail string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT cs.conversation_id
		   FROM `+chatSchedulesTable+` cs
		   JOIN conversations c ON c.id = cs.conversation_id
		  WHERE c.user_email = $1 AND c.deleted_at IS NULL AND cs.status IN ('active', 'paused')`,
		userEmail,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// conversationColumns is the SELECT list (in scan order) every conversation query
// shares, so Get, ListFiltered and ListTeamConversations stay in lockstep with
// scanConversation. (Bare column names, so a `c.`-aliased query can use it too.)
const conversationColumns = `id, user_email, title, persona, model, pinned, lockdown, created_at, updated_at, archived_at, title_locked, optional_mcp_servers_enabled, labels, approval_timeout_seconds, COALESCE(share_token, ''), COALESCE(parent_conversation_id, ''), COALESCE(branch_point_message_id, 0), thinking_config, COALESCE(project_id, ''), mcp_accounts, team_visible, auto_approve, approval_mode, multiplayer, COALESCE(multiplayer_participants, '[]'), COALESCE(multiplayer_excluded, '[]')`

// teamConversationColumns is conversationColumns with everything a teammate
// has no business reading blanked out. Column count and scan order stay
// identical so scanConversation serves both.
//
// What a team listing is FOR is "which chats did my colleagues share, and what
// are they called" — the row's identity and its title. Everything else on a
// conversation is the owner's working state, and several fields are actively
// disclosive:
//
//   - share_token — the public capability URL (#1112). Harvesting it from a
//     team listing would turn "shared with my team" into "shared with anyone".
//   - labels — user-chosen, and people name them after what the work is
//     ("acme-dd-confidential", "layoffs-2026"). A label is not part of what
//     opting a chat into team visibility offers.
//   - mcp_accounts — which connector SEAT the owner used, keyed by a label
//     that is very often an address.
//   - optional_mcp_servers_enabled — the owner's per-chat connector loadout.
//   - parent_conversation_id — reveals that a shared chat was branched from a
//     private one, and hands over that private chat's id.
const teamConversationColumns = `id, user_email, title, persona, model, pinned, lockdown, created_at, updated_at, archived_at, title_locked, FALSE AS optional_mcp_servers_enabled, NULL::text[] AS labels, approval_timeout_seconds, '' AS share_token, '' AS parent_conversation_id, COALESCE(branch_point_message_id, 0), thinking_config, COALESCE(project_id, ''), NULL::jsonb AS mcp_accounts, team_visible, FALSE AS auto_approve, '' AS approval_mode, multiplayer, '[]' AS multiplayer_participants, COALESCE(multiplayer_excluded, '[]')`

// pgTypeMap is the pgx type map used to decode Postgres array literals reaching
// this package over database/sql. It is read-only after init and safe for
// concurrent use.
var pgTypeMap = pgtype.NewMap()

// textArray is a sql.Scanner for a Postgres text[] column.
//
// Binding an array needs no wrapper — the pgx stdlib driver implements
// driver.NamedValueChecker, so a plain Go slice ([]string) is handed to pgx and
// encoded as an array. Scanning is the asymmetric half: database/sql receives
// the column as pgx's text-format array LITERAL (e.g. `{a,"b,c"}`) and cannot
// convert that string into a *[]string on its own. Rather than hand-roll a
// literal parser — labels are user-supplied and may contain commas, quotes,
// backslashes, braces, or the bare word NULL — this delegates to pgx's own
// array codec.
//
// A SQL NULL decodes to a nil slice, matching the column's absent-value sense.
type textArray struct{ vals *[]string }

func (a textArray) Scan(src any) error {
	if src == nil {
		*a.vals = nil
		return nil
	}
	var raw []byte
	switch v := src.(type) {
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	default:
		return fmt.Errorf("textArray: cannot scan %T into []string", src)
	}
	if err := pgTypeMap.Scan(pgtype.TextArrayOID, pgtype.TextFormatCode, raw, a.vals); err != nil {
		return fmt.Errorf("textArray: decode text[]: %w", err)
	}
	return nil
}

// scanConversation scans one row produced with conversationColumns. It takes the
// package's rowScanner (the one method *sql.Row and *sql.Rows share) so the
// single-row Get and the row-by-row list scans share one scan order.
func scanConversation(sc rowScanner) (Conversation, error) {
	var c Conversation
	var optionalRaw []byte
	var approvalTimeout sql.NullInt64
	var thinkingRaw []byte
	var accountsRaw []byte
	var mpParticipantsRaw, mpExcludedRaw string
	if err := sc.Scan(&c.ID, &c.UserEmail, &c.Title, &c.Persona, &c.Model, &c.Pinned, &c.Lockdown, &c.CreatedAt, &c.UpdatedAt, &c.ArchivedAt, &c.TitleLocked, &optionalRaw, textArray{&c.Labels}, &approvalTimeout, &c.ShareToken, &c.ParentConversationID, &c.BranchPointMessageID, &thinkingRaw, &c.ProjectID, &accountsRaw, &c.TeamVisible, &c.AutoApprove, &c.ApprovalMode, &c.Multiplayer, &mpParticipantsRaw, &mpExcludedRaw); err != nil {
		return Conversation{}, err
	}
	c.OptionalMCPServersEnabled = scanOptionalMCPServers(optionalRaw)
	c.RawMCPAccounts = scanMCPAccounts(accountsRaw)
	c.MCPAccounts = filterOwnerMCPAccounts(c.RawMCPAccounts)
	c.ApprovalTimeoutSeconds = nullableSeconds(approvalTimeout)
	c.ThinkingConfig = scanThinkingConfig(thinkingRaw)
	c.MultiplayerParticipants = scanEmailJSONArray(mpParticipantsRaw)
	c.MultiplayerExcluded = scanEmailJSONArray(mpExcludedRaw)
	return c, nil
}

// scanConversationRows scans a rows set produced with conversationColumns.
func scanConversationRows(rows *sql.Rows) ([]Conversation, error) {
	var out []Conversation
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrNoTeam is returned by ListTeamConversations when the caller has no team_id —
// there is no team to scope to. The HTTP layer maps it to 400.
var ErrNoTeam = errors.New("caller has no team")

// ListTeamConversations returns the active conversations SHARED WITH the
// caller's team (team_visible = TRUE), read-only (#237). Team membership alone
// never exposes a conversation — only the owner's explicit share-with-team
// does — so this preserves the per-user privacy default while enabling
// "manager sees the team's shared threads". Returns ErrNoTeam when the caller
// has no team_id. Gated by the per-conversation opt-in AND the audience the
// owner named when they opted in (see ADR-0013, amended by ADR-0057).
//
// The audience comes from team_shared_with, NOT from the owner's current
// users.team_id. Matching on the owner's team meant an admin moving that owner
// to another team silently handed every chat they had shared to the new team —
// a group the owner never chose. A stamped audience cannot drift.
func (s *Store) ListTeamConversations(ctx context.Context, callerEmail string) ([]Conversation, error) {
	callerEmail = normalizeEmail(callerEmail)
	caller, err := s.GetUser(ctx, callerEmail)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(caller.TeamID) == "" {
		return nil, ErrNoTeam
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+teamConversationColumns+`
		FROM conversations c
		WHERE c.deleted_at IS NULL
		  AND c.archived_at IS NULL
		  AND c.team_visible = TRUE
		  AND c.team_shared_with = $1 AND c.team_shared_with_id = (SELECT t.id FROM teams t WHERE t.name = $1)
		ORDER BY c.updated_at DESC, c.id DESC`,
		caller.TeamID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := scanConversationRows(rows)
	if err != nil {
		return nil, err
	}
	// Belt-and-suspenders: never serialize a teammate's share token or
	// exclusion list, and mask Multiplayer = false if the caller cannot
	// participate in multiplayer (excluded, viewer, or lockdown).
	callerCanParticipate := caller.Role != RoleViewer
	for i := range list {
		list[i].ShareToken = ""
		if list[i].Multiplayer && (normalizeEmail(list[i].UserEmail) != callerEmail && (!callerCanParticipate || s.sealed(list[i].Lockdown) || containsEmail(list[i].MultiplayerExcluded, callerEmail))) {
			list[i].Multiplayer = false
		}
		list[i].MultiplayerExcluded = nil
	}
	// Pinned on a teammate's chat is the caller's own pin, as in the shared
	// listing (migration 0204).
	if err := s.overlayViewerPins(ctx, callerEmail, list); err != nil {
		return nil, err
	}
	return list, nil
}

// ErrNoTeamToShareWith and ErrNoTeamShareHome are the two ways a request to
// team-share a chat is refused for want of an audience or a place to appear.
// They are distinct so the UI can say which situation the user is in.
var (
	// ErrNoTeamToShareWith: the owner belongs to no team, so there is nobody
	// to name as the audience.
	ErrNoTeamToShareWith = errors.New("you are not in a team yet, so there is nobody to share this chat with")
	// ErrNoTeamShareHome: the chat is not in a project shared with the owner's
	// team, so a teammate would have no surface listing it.
	ErrNoTeamShareHome = errors.New("a chat can only be shared with your team from inside a project that is shared with that team")
	// ErrArchivedNotShareable: the chat is archived. Every team read gate
	// refuses an archived chat, and unarchive brings a chat back unshared,
	// so a share stored now would be invisible until unarchive and then
	// dropped by it — refused instead, so the owner is told to unarchive.
	ErrArchivedNotShareable = errors.New("an archived chat can't be shared with your team; unarchive it first")
)

// SetConversationTeamVisible flips a conversation's team_visible flag (#237)
// and reports the state that was actually stored. Only the OWNER may change it
// (the WHERE user_email gate), so one teammate can't expose another's
// conversation. Returns ErrConversationNotFound when the caller doesn't own a
// conversation with that id.
//
// Opting in STAMPS THE AUDIENCE (team_shared_with = the owner's team at that
// moment) rather than leaving readers to infer it from the owner's current team
// (ADR-0057, migration 054). The inference was wrong the moment the owner moved
// teams: an admin reassigning the owner silently re-pointed every chat they had
// shared at the new team. Opting out clears the stamp, so "not shared" has one
// representation.
//
// Opting in ALSO REQUIRES A HOME — the chat must sit in a project shared with
// that same team — and refuses with ErrNoTeamToShareWith / ErrNoTeamShareHome
// otherwise. ADR-0057 first left this narrowing to the UI. That was wrong: the
// pairing's every revocation path (leaving the team, unsharing or deleting the
// project) is keyed on the PROJECT, so a share with no project matched none of
// them and no surface could revoke it — a share that outlives its owner's
// membership with no way to take it back. Enforcing it here is what makes "a
// team-shared chat always has a home" true rather than hoped for.
//
// Opting in is also refused for an ARCHIVED chat (ErrArchivedNotShareable):
// unarchive brings a chat back unshared (SetArchived), so a share stored while
// archived would either be silently dropped or — before that rule — silently
// re-expose the chat on unarchive. The owner unarchives first.
//
// Opting OUT is never refused. Revocation must work from whatever state a row
// is in, including one a pre-054 client created.
func (s *Store) SetConversationTeamVisible(ctx context.Context, ownerEmail, convID string, visible bool) (bool, error) {
	return s.SetConversationTeamVisibleWithOptions(ctx, ownerEmail, convID, visible, false)
}

// SetConversationTeamVisibleWithOptions is SetConversationTeamVisible with an
// explicit allowUnfiled flag: when allowUnfiled is true (used when the instance
// enables FLEET_TEAM_CHATS_SHARED_BY_DEFAULT), an unfiled conversation
// (project_id IS NULL / ”) may be shared directly with the owner's team
// without requiring a team-shared project. Conversations filed inside a
// personal project still require the project to be team-shared.
func (s *Store) SetConversationTeamVisibleWithOptions(ctx context.Context, ownerEmail, convID string, visible, allowUnfiled bool) (bool, error) {
	ownerEmail = normalizeEmail(ownerEmail)
	now := time.Now().Unix()
	if !visible {
		res, err := s.db.ExecContext(ctx,
			`UPDATE conversations SET `+unshareConversationSet+`, updated_at = $1
			 WHERE id = $2 AND user_email = $3 AND deleted_at IS NULL`,
			now, convID, ownerEmail)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return false, ErrConversationNotFound
		}
		return false, nil
	}

	// Ownership first, so the three refusals keep their precedence: a caller
	// who owns no such chat learns nothing about teams or projects (404), and
	// only an owner sees which of the two share preconditions they are missing.
	var projectID, homeTeam sql.NullString
	var archived bool
	if err := s.db.QueryRowContext(ctx, `
		SELECT c.project_id, p.team_id, c.archived_at IS NOT NULL
		FROM conversations c
		LEFT JOIN projects p ON p.id = c.project_id
		WHERE c.id = $1 AND c.user_email = $2 AND c.deleted_at IS NULL`,
		convID, ownerEmail).Scan(&projectID, &homeTeam, &archived); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrConversationNotFound
		}
		return false, err
	}
	if archived {
		return false, ErrArchivedNotShareable
	}
	var ownerTeam sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT team_id FROM core.users WHERE email = $1`, ownerEmail).Scan(&ownerTeam); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	team := strings.TrimSpace(ownerTeam.String)
	if team == "" {
		return false, ErrNoTeamToShareWith
	}
	unfiled := strings.TrimSpace(projectID.String) == ""
	canShareUnfiled := allowUnfiled && unfiled
	if strings.TrimSpace(homeTeam.String) != team && !canShareUnfiled {
		return false, ErrNoTeamShareHome
	}
	// The share names its audience by the team's ID as well as its label
	// (migration 084, ADR-0093): the read gates require both, so a rename
	// (which relabels the teams row and the stamp together) keeps the share
	// with its team, and a later team that merely reuses an old name gets a
	// different id and reads nothing. The teams row is created on first
	// share.
	//
	// The stamp runs under the team name's transaction advisory lock
	// (lockTeamNamesTx), the same lock RenameTeam takes for both of its
	// names. A row lock is not enough: the FIRST share for a team INSERTs
	// its teams row, and until that commits a concurrent rename's SELECT
	// ... FOR UPDATE cannot see it, so the rename would finish without
	// relabelling and the share would commit under the old name. With the
	// lock, a rename either commits before this statement starts (and the
	// project check below then refuses the old name) or waits for this
	// share to commit and then carries it.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }() // no-op after a successful Commit
	if err := lockTeamNamesTx(ctx, tx, team); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx,
		`WITH t AS (
			INSERT INTO teams (name, created_at) VALUES ($1, $2)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
			RETURNING id)
		 UPDATE conversations c SET
			team_visible = TRUE, team_shared_with = $1,
			team_shared_with_id = (SELECT id FROM t), updated_at = $2
		 WHERE c.id = $3 AND c.user_email = $4 AND c.deleted_at IS NULL
		   AND c.archived_at IS NULL
		   AND (EXISTS (SELECT 1 FROM projects p WHERE p.id = c.project_id AND p.team_id = $1)
		        OR ($5 AND COALESCE(c.project_id, '') = ''))`,
		team, now, convID, ownerEmail, allowUnfiled)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 && teamShareBeforeCommitHook != nil {
		teamShareBeforeCommitHook()
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if n == 0 {
		// Lost a race with a write that moved, archived or deleted the chat,
		// or unshared the project. Re-read which, so the sentence is right.
		var archivedNow bool
		if err := s.db.QueryRowContext(ctx,
			`SELECT archived_at IS NOT NULL FROM conversations WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL`,
			convID, ownerEmail).Scan(&archivedNow); err == nil && archivedNow {
			return false, ErrArchivedNotShareable
		}
		return false, ErrNoTeamShareHome
	}
	return true, nil
}

// List returns the user's active (or, when archivedOnly, archived) conversations,
// pinned first, newest first. Thin wrapper over ListFiltered preserved for the
// many callers that don't filter by label.
func (s *Store) List(ctx context.Context, userEmail string, archivedOnly bool) ([]Conversation, error) {
	return s.ListFiltered(ctx, userEmail, ListFilter{ArchivedOnly: archivedOnly})
}

// Get fetches a single conversation (without messages).
func (s *Store) Get(ctx context.Context, userEmail, convID string) (*Conversation, error) {
	c, err := scanConversation(s.db.QueryRowContext(ctx,
		`SELECT `+conversationColumns+`
		 FROM conversations WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL`,
		convID, userEmail,
	))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// LoadHistory returns every stored message event for a conversation in
// insertion order.
//
// injected_context (migration 056) rides along on HistoryEntry so replay hands
// the model the same bytes it saw originally. That field is `json:"-"`, so it
// reaches a client only through a response shape that names it explicitly —
// the public share snapshot and the team-shared read view, both of which
// project straight from this call, must not publish another user's attachment
// paths. See agent/injected.go and ADR-0058.
func (s *Store) LoadHistory(ctx context.Context, convID string) ([]agent.HistoryEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, role, type, content, injected_context, created_at
		   FROM messages WHERE conversation_id = $1 ORDER BY id ASC`,
		convID,
	)
	if err != nil {
		return nil, err
	}
	return scanHistoryRows(rows)
}

// AppendHistory writes every entry in turn order and bumps the conversation
// updated_at. Done inside a single transaction so partial writes don't leave
// torn state if the process dies mid-turn. Returns the inserted message ids in
// entry order, so the turn stream can tell the client which persisted rows its
// in-flight messages became (the Branch button needs a dbId, #454).
func (s *Store) AppendHistory(ctx context.Context, convID string, entries []agent.HistoryEntry) ([]int64, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	ids, err := s.appendHistoryTx(ctx, tx, convID, entries)
	if err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}

// appendHistoryTx is AppendHistory's body against a caller-owned transaction,
// so a multi-statement op (BranchConversation's row + copy, #597) can make the
// message write part of its own atomic unit. The caller commits or rolls back.
func (s *Store) appendHistoryTx(ctx context.Context, tx *sql.Tx, convID string, entries []agent.HistoryEntry) ([]int64, error) {
	return s.appendHistoryAtTx(ctx, tx, convID, entries, false)
}

// appendHistoryKeepingTimesTx is appendHistoryTx for a COPY of messages that
// already happened (the branch copy): each row keeps its entry's CreatedAt, so
// the transcript shows when a copied message was really sent, and an entry
// without one is written as now. Every other write is a new message and goes
// through appendHistoryTx, which stamps now whatever the entry carries — an
// entry that was loaded and is appended again must not bring its old time.
func (s *Store) appendHistoryKeepingTimesTx(ctx context.Context, tx *sql.Tx, convID string, entries []agent.HistoryEntry) ([]int64, error) {
	return s.appendHistoryAtTx(ctx, tx, convID, entries, true)
}

func (s *Store) appendHistoryAtTx(ctx context.Context, tx *sql.Tx, convID string, entries []agent.HistoryEntry, keepTimes bool) ([]int64, error) {
	now := time.Now().Unix()

	// Bump updated_at FIRST: it takes the conversation row lock before any
	// message id is allocated, which is what lets ReplaceSummary's
	// newer-message check be atomic (#2044) — see lockConversationForAppend.
	if err := lockConversationForAppend(ctx, tx, convID, now); err != nil {
		return nil, err
	}

	// The ids are drawn first and written explicitly (reserveMessageIDs), so
	// ids[i] is entries[i]'s message by construction: the FTS rows, the
	// upload references and the dbIds the turn stream hands the client are
	// paired with the right message.
	ids, err := reserveMessageIDs(ctx, tx, len(entries))
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(`INSERT INTO messages (id, conversation_id, role, type, content, created_at, injected_context) VALUES `)
	const cols = 7
	args := make([]any, 0, len(entries)*cols)
	for i, e := range entries {
		if i > 0 {
			b.WriteString(", ")
		}
		base := i*cols + 1
		fmt.Fprintf(&b, "($%d, $%d, $%d, $%d, $%d, $%d, $%d)", base, base+1, base+2, base+3, base+4, base+5, base+6)
		// InjectedContext is empty for every entry this path writes today
		// except a deliberate carry-over; the branch copy CLEARS it on
		// purpose (ADR-0058), so writing the field rather than defaulting the
		// column keeps that intent visible instead of implicit.
		at := now
		if keepTimes && e.CreatedAt > 0 {
			at = e.CreatedAt
		}
		args = append(args, ids[i], convID, e.Role, e.Type, string(e.Content), at, e.InjectedContext)
	}
	if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
		return nil, err
	}

	// Full-text search index maintenance (#308): extract searchable plaintext from
	// the just-inserted messages into message_search_content, in the same tx.
	if s.searchEnabled {
		if err := insertSearchContent(ctx, tx, convID, now, entries, ids); err != nil {
			return nil, err
		}
	}
	// The uploads these messages refer to, so the attachment cleanup keeps them
	// while the messages exist (migration 0211).
	if err := insertMessageUploads(ctx, tx, historyUploadRefs(entries, ids)); err != nil {
		return nil, err
	}
	return ids, nil
}

// historyUploadRefs is messageUploadRefs for entries inserted as ids.
func historyUploadRefs(entries []agent.HistoryEntry, ids []int64) []messageUploadRef {
	return messageUploadRefs(ids, func(i int) (string, []byte) { return entries[i].Type, entries[i].Content })
}

// reserveMessageIDs draws n ids from the messages id sequence for the caller
// to insert explicitly: ids[i] is the id of the i-th message it writes. A
// multi-row INSERT ... RETURNING does not promise its rows in VALUES order, so
// pairing returned ids with the inputs by position could attach one message's
// derived rows (search text, upload references) to another. Drawing the ids
// first makes the pairing part of the statement. They are sorted, so a
// batch's ids rise in input order, which is the order history is read back
// in. Callers draw them after lockConversationForAppend, so the #2044
// ordering still holds.
func reserveMessageIDs(ctx context.Context, tx *sql.Tx, n int) ([]int64, error) {
	if n == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT nextval(pg_get_serial_sequence('messages', 'id')) FROM generate_series(1, $1)`, n)
	if err != nil {
		return nil, fmt.Errorf("reserve message ids: %w", err)
	}
	ids := make([]int64, 0, n)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("reserve message ids: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("reserve message ids: %w", err)
	}
	_ = rows.Close()
	if len(ids) != n {
		return nil, fmt.Errorf("reserve message ids: drew %d of %d", len(ids), n)
	}
	slices.Sort(ids)
	return ids, nil
}

// lockConversationForAppend bumps the conversation's updated_at at the START
// of a history-append transaction. The UPDATE's row lock is held to commit,
// so every writer of a conversation's messages serializes on that row before
// it allocates message ids. ReplaceSummary relies on it (#2044): it locks the
// same row, so a concurrent turn's rows are either committed (and seen by its
// newer-message check) or allocated after the summary's id. Without it, a
// writer could draw ids below the summary's and commit after it, landing
// before the summary marker where replayHistory discards them.
func lockConversationForAppend(ctx context.Context, tx *sql.Tx, convID string, now int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE conversations SET updated_at = $1 WHERE id = $2`, now, convID)
	return err
}

// SummarySnapshot fingerprints the history a summary was generated from:
// ThroughID is the highest messages.id in it, Messages the number of its
// non-summary entries. ReplaceSummary compares it with the live history.
type SummarySnapshot struct {
	ThroughID int64
	Messages  int
}

// SummarySnapshotOf fingerprints a history as LoadHistory returned it.
func SummarySnapshotOf(history []agent.HistoryEntry) SummarySnapshot {
	var snap SummarySnapshot
	for _, e := range history {
		snap.ThroughID = max(snap.ThroughID, e.ID)
		if e.Type != "summary" {
			snap.Messages++
		}
	}
	return snap
}

// ReplaceSummary deletes any prior `summary` messages on the conversation
// and inserts the new one in a single transaction. Replace semantics keep
// the user-initiated "summarize and continue" flow from chaining
// summary-of-summary as the user re-summarizes the same chat — every
// summarize call is one round-trip deep against the live history.
//
// Scoped by user_email: a foreign-owned conversation returns an error
// instead of mutating someone else's chat.
//
// snap describes the history the summary was generated from (see
// SummarySnapshot). The summary row gets a fresh (larger) id, and
// replayHistory discards everything before the latest summary — so a message
// committed while the 30-60 s summary call was running would sit *before* the
// summary and silently drop out of the model's context (#2044), and a message
// removed meanwhile (TruncateAfter, the retry/regenerate clip) would live on
// inside the summary text. ReplaceSummary therefore refuses with
// ErrSummaryStale unless the conversation's non-summary history is still
// exactly the snapshot: nothing newer than snap.ThroughID, and still
// snap.Messages rows at or below it. Ids are never reused, so an append
// shows up as a newer id and a deletion as a lower count.
//
// The check and the insert are atomic with respect to every history writer:
// the conversation row is locked FOR UPDATE first, and the append paths
// (appendHistoryTx, appendHistoryProvenanceTx) and TruncateAfter take that
// row's lock before they touch messages, so a writer is either fully
// committed and visible to the check, or it waits until the summary commits.
func (s *Store) ReplaceSummary(ctx context.Context, userEmail, convID string, entry agent.HistoryEntry, snap SummarySnapshot) error {
	if entry.Type != "summary" {
		return fmt.Errorf("ReplaceSummary: entry type must be \"summary\", got %q", entry.Type)
	}
	owned, err := s.Get(ctx, userEmail, convID)
	if err != nil {
		return err
	}
	if owned == nil {
		return ErrConversationNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// FOR UPDATE (not NO KEY UPDATE) also conflicts with the KEY SHARE lock a
	// concurrent message INSERT's foreign-key check holds, so even a writer
	// that has not reached its own conversation-row lock is waited out.
	var locked string
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM conversations WHERE id = $1 FOR UPDATE`, convID,
	).Scan(&locked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConversationNotFound
		}
		return fmt.Errorf("lock conversation: %w", err)
	}
	var newer bool
	var covered int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(bool_or(id > $2), FALSE), count(*) FILTER (WHERE id <= $2)
		   FROM messages
		  WHERE conversation_id = $1 AND type <> 'summary'`,
		convID, snap.ThroughID,
	).Scan(&newer, &covered); err != nil {
		return fmt.Errorf("check the summarized history: %w", err)
	}
	if newer || covered != snap.Messages {
		return ErrSummaryStale
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM messages WHERE conversation_id = $1 AND type = 'summary'`,
		convID,
	); err != nil {
		return fmt.Errorf("delete prior summary: %w", err)
	}

	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO messages (conversation_id, role, type, content, created_at)
		 VALUES ($1, $2, $3, $4, $5)`,
		convID, entry.Role, entry.Type, string(entry.Content), now,
	); err != nil {
		return fmt.Errorf("insert summary: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE conversations SET updated_at = $1 WHERE id = $2`, now, convID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// TruncateAfter deletes every message in a conversation whose id is strictly
// greater than afterMessageID. Used by the retry + regenerate flows to clip
// off a cancelled/failed assistant tail before re-running the turn. It takes
// the conversation row lock first, like every history writer, so it is
// serialized against ReplaceSummary's check of the summarized history.
//
// Scoped by user_email: if the conversation belongs to someone else we
// return a 0-row error so the handler surfaces a 404.
func (s *Store) TruncateAfter(ctx context.Context, userEmail, convID string, afterMessageID int64) error {
	// Confirm ownership first; cheap row-level scope check.
	owned, err := s.Get(ctx, userEmail, convID)
	if err != nil {
		return err
	}
	if owned == nil {
		return ErrConversationNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Bump updated_at (so the sidebar reflects the change) first: it is the
	// conversation row lock (lockConversationForAppend).
	if err := lockConversationForAppend(ctx, tx, convID, time.Now().Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM messages WHERE conversation_id = $1 AND id > $2`,
		convID, afterMessageID,
	); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	return tx.Commit()
}

// MaxMessageIDForRole returns the DB row id of the latest message for this
// conversation that matches role. Used by the frontend's retry flow, which
// references messages by their UI-side id (a monotonically increasing
// timestamp) but ultimately needs the DB id to truncate against.
func (s *Store) MaxMessageIDForRole(ctx context.Context, convID, role string) (int64, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM messages WHERE conversation_id = $1 AND role = $2`,
		convID, role,
	)
	var id int64
	if err := row.Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

// TruncateUserTurn deletes one stored user turn, named by one of its user
// rows: that row (unless keepRow) and the turn's rows after it, up to (not
// including) the user row that starts the next turn. It is what Edit and
// Retry replace with the prompt they re-send: the prompt's own row, or, for
// a message steered into a running turn, the turn's opening prompt with
// keepRow (the steered message is re-sent as a turn of its own after it, and
// the rest of the turn it was steered into goes, pre-steer tool calls
// included, as the client drops it on screen). A row id that is not a user
// row of this conversation (the prompt was never stored, or is already gone)
// deletes nothing.
//
// The turn is named, never found by position. "The latest user turn" is the
// wrong one whenever the prompt being re-sent was not stored (the server
// refused it, or its turn failed before committing its input: then it is the
// turn BEFORE it, F-110), and position-based deletes also reach turns the
// client has not loaded (a patrol run, an administrator's message, a
// teammate's or another tab's turn, possibly still running). Stopping at the
// next turn's user row leaves those alone; a turn still running keeps the
// user row its reply will be written under. Rows of one committed turn share
// its turn_id, and a steered message says so in its content, so a message
// steered into the turn mid-run is part of it, not the next turn, with or
// without a turn_id (branched and imported chats have none).
//
// The lookup and the delete run under the conversation row lock
// (lockConversationForAppend), so no turn commits in between.
func (s *Store) TruncateUserTurn(ctx context.Context, userEmail, convID string, userRowID int64, keepRow bool) error {
	owned, err := s.Get(ctx, userEmail, convID)
	if err != nil {
		return err
	}
	if owned == nil {
		return ErrConversationNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockConversationForAppend(ctx, tx, convID, time.Now().Unix()); err != nil {
		return err
	}
	var turnID sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT turn_id FROM messages WHERE conversation_id = $1 AND id = $2 AND role = 'user'`,
		convID, userRowID,
	).Scan(&turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return fmt.Errorf("truncate: user turn: %w", err)
	}
	// The next turn starts at the next user row that is neither part of this
	// turn (same turn_id) nor a message steered into a running turn (its
	// content says steered: true). The second test is what keeps a steered
	// message with its turn where rows carry no turn_id: a branched or
	// imported chat copies its rows without one. strpos guards the cast as
	// the approvals queries do (a NUL is valid in JSON text, not in jsonb).
	var next int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(id), 0) FROM messages
		 WHERE conversation_id = $1 AND id > $2 AND role = 'user'
		   AND ($3::text IS NULL OR turn_id IS DISTINCT FROM $3::text)
		   AND COALESCE(CASE WHEN strpos(content, '\u0000') = 0 THEN content::jsonb->>'steered' END, '') <> 'true'`,
		convID, userRowID, turnID,
	).Scan(&next); err != nil {
		return fmt.Errorf("truncate: next turn: %w", err)
	}
	from := userRowID
	if keepRow {
		from = userRowID + 1
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM messages WHERE conversation_id = $1 AND id >= $2 AND ($3 = 0 OR id < $3)`,
		convID, from, next,
	); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	return tx.Commit()
}

// TurnMetric is a single completed-turn row for the admin dashboard.
type TurnMetric struct {
	ConversationID      string
	UserEmail           string
	CompletedAt         int64
	CostUSD             float64
	PromptTokens        int
	CompletionTokens    int
	CachedTokens        int
	CacheCreationTokens int
	// ReasoningTokens is the hidden-thinking subset of CompletionTokens
	// (migration 0226; NULL on rows from before it).
	ReasoningTokens int
	Cancelled       bool
	// Model is the conversation's model when the turn ran ('' for the
	// deployment default, as conversations.model has it). The usage report
	// names the turn's model by it, so switching the chat's model later does
	// not move this turn's spend to the new model (migration 0221).
	Model string
}

// RecordTurn writes a turn_metrics row. Called once per turn by httpapi's
// recordTurnSpend: for every completed or cancelled turn (a turn stopped
// before its first completion writes a zero-usage row), and for a turn that
// ended in an error after billed steps; a turn that failed before any billed
// completion writes none. Failures are logged but not propagated — a missing
// metric row shouldn't kill a conversation.
//
// The spend is recorded under the account's key (normalizeEmail), whatever
// form the caller passes, so the usage report, the adoption report and the
// budgets find one person under one key.
func (s *Store) RecordTurn(ctx context.Context, m TurnMetric) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO turn_metrics
		   (conversation_id, user_email, completed_at, cost_usd,
		    prompt_tokens, completion_tokens, cached_tokens, cache_creation_tokens, reasoning_tokens, cancelled, model)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		m.ConversationID, normalizeEmail(m.UserEmail), m.CompletedAt,
		m.CostUSD, m.PromptTokens, m.CompletionTokens, m.CachedTokens, m.CacheCreationTokens, m.ReasoningTokens, m.Cancelled, m.Model,
	)
	return err
}

// AdminRow is one user's aggregated stats for the admin dashboard.
type AdminRow struct {
	Email                    string
	ConversationCount        int
	TaskCount                int
	PinnedCount              int
	LastActivity             int64
	TotalCostUSD             float64
	TotalTurns               int
	TotalPromptTokens        int64
	TotalCachedTokens        int64
	TotalCacheCreationTokens int64
	TotalReasoningTokens     int64
	// Struggle counts (docs/CHAT-ESCALATION.md), from escalation_events and
	// approvals. FrustratedMessages counts messages the decision-model
	// classifier scored as pushback on the assistant; StruggleSignals counts
	// turns a free signal fired on; AdvancedSwitches counts accepted
	// "switch to the advanced model" cards.
	FrustratedMessages int
	StruggleSignals    int
	AdvancedSwitches   int
}

// EscalationEvent is one escalation_events row (docs/CHAT-ESCALATION.md).
type EscalationEvent struct {
	ConversationID string
	TurnID         string
	UserEmail      string
	CreatedAt      int64
	// Source is "classifier" or "signal".
	Source string
	// Signal is "frustration" for the classifier, else the signal's name.
	Signal string
	// Probability is the classifier's P(pushback); nil for a signal row.
	Probability *float64
	Model       string
	Suggested   bool
}

// RecordEscalationEvent appends one escalation_events row.
func (s *Store) RecordEscalationEvent(ctx context.Context, e EscalationEvent) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO escalation_events
		   (conversation_id, turn_id, user_email, created_at, source, signal, probability, model, suggested)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		e.ConversationID, e.TurnID, e.UserEmail, e.CreatedAt, e.Source, e.Signal, e.Probability, e.Model, e.Suggested,
	)
	return err
}

// EscalationEvents returns a conversation's escalation_events rows, oldest
// first (audit reads and tests).
func (s *Store) EscalationEvents(ctx context.Context, convID string) ([]EscalationEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT conversation_id, turn_id, user_email, created_at, source, signal, probability, model, suggested
		 FROM escalation_events WHERE conversation_id = $1 ORDER BY id`, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EscalationEvent
	for rows.Next() {
		var e EscalationEvent
		if err := rows.Scan(&e.ConversationID, &e.TurnID, &e.UserEmail, &e.CreatedAt, &e.Source, &e.Signal, &e.Probability, &e.Model, &e.Suggested); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AdminStats aggregates per-user metrics for the /admin page. One query
// per section keeps the code simple; 10-20 users at chat scale means the
// whole thing returns in milliseconds. deleted_at IS NULL matches every
// other conversation read (#579): under soft-delete a tombstoned row must
// not inflate the counts or masquerade as recent activity (Delete bumps
// updated_at, so an unfiltered MAX would surface the deletion itself).
func (s *Store) AdminStats(ctx context.Context) ([]AdminRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT
		    c.user_email                                 AS email,
		    COUNT(c.id)                                  AS conv_count,
		    SUM(CASE WHEN c.pinned THEN 1 ELSE 0 END)    AS pinned_count,
		    MAX(c.updated_at)                            AS last_activity
		 FROM conversations c
		 WHERE c.deleted_at IS NULL
		 GROUP BY c.user_email`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byEmail := map[string]*AdminRow{}
	for rows.Next() {
		var r AdminRow
		if err := rows.Scan(&r.Email, &r.ConversationCount, &r.PinnedCount, &r.LastActivity); err != nil {
			return nil, err
		}
		row := r
		byEmail[r.Email] = &row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Cost + turn counts from turn_metrics. Left-joining inside a single
	// query would work too, but this is tidier and still 2 queries.
	metricRows, err := s.db.QueryContext(ctx,
		`SELECT user_email,
		        COALESCE(SUM(cost_usd), 0),
		        COUNT(*),
		        COALESCE(SUM(prompt_tokens), 0),
		        COALESCE(SUM(cached_tokens), 0),
		        COALESCE(SUM(cache_creation_tokens), 0),
		        COALESCE(SUM(reasoning_tokens), 0)
		 FROM turn_metrics
		 GROUP BY user_email`,
	)
	if err != nil {
		return nil, err
	}
	defer metricRows.Close()
	for metricRows.Next() {
		var email string
		var cost float64
		var turns int
		var promptTokens, cachedTokens, cacheCreationTokens, reasoningTokens int64
		if err := metricRows.Scan(&email, &cost, &turns, &promptTokens, &cachedTokens, &cacheCreationTokens, &reasoningTokens); err != nil {
			return nil, err
		}
		if row, ok := byEmail[email]; ok {
			row.TotalCostUSD = cost
			row.TotalTurns = turns
			row.TotalPromptTokens = promptTokens
			row.TotalCachedTokens = cachedTokens
			row.TotalCacheCreationTokens = cacheCreationTokens
			row.TotalReasoningTokens = reasoningTokens
		} else {
			byEmail[email] = &AdminRow{
				Email: email, TotalCostUSD: cost, TotalTurns: turns,
				TotalPromptTokens: promptTokens, TotalCachedTokens: cachedTokens,
				TotalCacheCreationTokens: cacheCreationTokens,
				TotalReasoningTokens:     reasoningTokens,
			}
		}
	}
	if err := metricRows.Err(); err != nil {
		return nil, err
	}

	// Struggle counts, from live conversations only: a soft-deleted chat's
	// events stop counting when it is deleted, as a hard delete's cascade
	// would. A user with events but no other row still gets one, like the
	// turn_metrics pass above.
	rowFor := func(email string) *AdminRow {
		if row, ok := byEmail[email]; ok {
			return row
		}
		row := &AdminRow{Email: email}
		byEmail[email] = row
		return row
	}
	escRows, err := s.db.QueryContext(ctx,
		`SELECT e.user_email,
		        COUNT(*) FILTER (WHERE e.source = 'classifier'),
		        COUNT(*) FILTER (WHERE e.source = 'signal')
		 FROM escalation_events e
		 JOIN conversations c ON c.id = e.conversation_id
		 WHERE c.deleted_at IS NULL
		 GROUP BY e.user_email`,
	)
	if err != nil {
		return nil, err
	}
	defer escRows.Close()
	for escRows.Next() {
		var email string
		var frustrated, signals int
		if err := escRows.Scan(&email, &frustrated, &signals); err != nil {
			return nil, err
		}
		row := rowFor(email)
		row.FrustratedMessages = frustrated
		row.StruggleSignals = signals
	}
	if err := escRows.Err(); err != nil {
		return nil, err
	}
	switchRows, err := s.db.QueryContext(ctx,
		`SELECT a.user_email, COUNT(*)
		 FROM approvals a
		 JOIN conversations c ON c.id = a.conversation_id
		 WHERE a.tool_name = 'suggest_advanced_model' AND a.status = 'approved'
		   AND c.deleted_at IS NULL
		 GROUP BY a.user_email`,
	)
	if err != nil {
		return nil, err
	}
	defer switchRows.Close()
	for switchRows.Next() {
		var email string
		var n int
		if err := switchRows.Scan(&email, &n); err != nil {
			return nil, err
		}
		rowFor(email).AdvancedSwitches = n
	}
	if err := switchRows.Err(); err != nil {
		return nil, err
	}

	var hasSchedTasks, hasCoreUsers, hasChatSchedules bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT to_regclass('sched.tasks') IS NOT NULL,
		        to_regclass('core.users') IS NOT NULL,
		        to_regclass('sched.chat_schedules') IS NOT NULL`,
	).Scan(&hasSchedTasks, &hasCoreUsers, &hasChatSchedules)
	if hasSchedTasks && hasCoreUsers {
		if taskRows, err := s.db.QueryContext(ctx,
			`SELECT LOWER(BTRIM(u.email)), COUNT(*)
			 FROM sched.tasks t
			 JOIN core.users u ON u.id = t.created_by
			 WHERE BTRIM(u.email) <> ''
			 GROUP BY LOWER(BTRIM(u.email))`,
		); err == nil {
			for taskRows.Next() {
				var email string
				var n int
				if err := taskRows.Scan(&email, &n); err == nil {
					rowFor(email).TaskCount += n
				}
			}
			_ = taskRows.Close()
		}
	}
	if hasChatSchedules {
		if schedRows, err := s.db.QueryContext(ctx,
			`SELECT LOWER(BTRIM(user_email)), COUNT(*)
			 FROM sched.chat_schedules
			 WHERE BTRIM(user_email) <> ''
			 GROUP BY LOWER(BTRIM(user_email))`,
		); err == nil {
			for schedRows.Next() {
				var email string
				var n int
				if err := schedRows.Scan(&email, &n); err == nil {
					rowFor(email).TaskCount += n
				}
			}
			_ = schedRows.Close()
		}
	}

	out := make([]AdminRow, 0, len(byEmail))
	for _, r := range byEmail {
		out = append(out, *r)
	}
	// Most-recently-active first.
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastActivity > out[j].LastActivity
	})
	return out, nil
}

// SweepExpired deletes unpinned conversations older than ttl and enforces
// unpinnedCap per user. Returns counts (for logging) and any error.
//
// Called at server startup and after every successful turn.
//
// Soft-delete (#279): when enabled, the TTL sweep tombstones rows
// (deleted_at = NOW()) instead of hard-deleting, and an additional 30-day
// purge step permanently removes rows whose deleted_at fell out of window —
// the deferred half of the soft-delete contract. The per-user cap path still
// hard-evicts (cap overflow is an operator-set retention limit, not a user
// action), and skips already-tombstoned rows so the count stays honest.
func (s *Store) SweepExpired(ctx context.Context, ttl time.Duration, unpinnedCap int) (expired int, evicted int, err error) {
	cutoff := time.Now().Add(-ttl).Unix()

	// Archived conversations (#282) are exempt from both cleanup paths, just
	// like pinned ones: archiving is a user-intentional "keep, but decluttered"
	// state, so it must not be hard-deleted by the TTL or evicted by the cap.
	// Project conversations (#509) are exempt the same way: filing a chat
	// into a project is a deliberate "keep" act, and the rail presents
	// projects as durable workspaces — silently reaping their chats would
	// betray that.

	// 0. Soft-delete tombstone purge (#279): permanently remove rows soft-deleted
	//    more than 30 days ago. Runs regardless of the soft-delete flag so a
	//    deployment that toggles it off still reaps any prior tombstones; a no-op
	//    when no rows match. Counted in `expired` so the log line reflects total
	//    reaped rows.
	purgeRes, err := s.db.ExecContext(ctx,
		`DELETE FROM conversations WHERE deleted_at IS NOT NULL AND deleted_at < NOW() - INTERVAL '30 days'`,
	)
	if err != nil {
		return 0, 0, fmt.Errorf("soft-delete purge: %w", err)
	}
	pn, _ := purgeRes.RowsAffected()
	expired += int(pn)

	// 1. TTL sweep. Conversations with an active or paused patrol/timer schedule
	//    are exempt just like pinned/project conversations so a scheduled patrol
	//    is never reaped between runs (temporaryConversationClause).
	if s.softDelete {
		// Tombstone instead of hard-delete: the row survives for the 30-day
		// restore window. Only touches live rows (deleted_at IS NULL) so a
		// re-sweep never re-tombstones.
		res, err := s.db.ExecContext(ctx,
			`UPDATE conversations SET deleted_at = NOW(), updated_at = $1
			 WHERE `+temporaryConversationClause+` AND updated_at < $2`,
			time.Now().Unix(), cutoff,
		)
		if err != nil {
			return expired, 0, fmt.Errorf("ttl sweep: %w", err)
		}
		n, _ := res.RowsAffected()
		expired += int(n)
	} else {
		res, err := s.db.ExecContext(ctx,
			`DELETE FROM conversations WHERE `+temporaryConversationClause+` AND updated_at < $1`,
			cutoff,
		)
		if err != nil {
			return expired, 0, fmt.Errorf("ttl sweep: %w", err)
		}
		n, _ := res.RowsAffected()
		expired += int(n)
	}

	// 2. Per-user cap, in ONE statement. The previous shape scanned for
	//    overflowing users and then issued a DELETE per user — a round trip
	//    per user on a path that runs after every successful turn. ROW_NUMBER()
	//    partitioned by user_email ranks each user's rows independently, so
	//    `rn > cap` selects exactly what the per-user `ORDER BY updated_at DESC,
	//    id DESC OFFSET cap` selected, for every user at once. Users at or under
	//    the cap contribute no rows, so the HAVING pre-scan is redundant.
	if unpinnedCap <= 0 {
		return expired, 0, nil
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM conversations WHERE id IN (
		    SELECT id FROM (
		        SELECT id, ROW_NUMBER() OVER (
		            PARTITION BY user_email ORDER BY updated_at DESC, id DESC
		        ) AS rn
		        FROM conversations
		        WHERE `+temporaryConversationClause+`
		    ) ranked
		    WHERE rn > $1
		 )`,
		unpinnedCap,
	)
	if err != nil {
		return expired, evicted, fmt.Errorf("cap evict: %w", err)
	}
	n, _ := res.RowsAffected()
	evicted += int(n)
	return expired, evicted, nil
}
