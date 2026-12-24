package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/pgtext"
)

// User is a provisioned operator-added account. Passwords live here as
// bcrypt hashes; plaintext is only surfaced at creation time by the
// admin CLI and never logged.
type User struct {
	Email string
	// Role is one of "member" (default), "viewer" (read-only), or "admin" (#237).
	// A user in the ADMIN_EMAILS env allowlist is treated as admin regardless of
	// this column (an out-of-band bootstrap gate); see Server.isAdmin.
	Role string
	// TeamID groups users into a read-sharing trust group. Empty = no team. A
	// teammate sees a conversation only once its owner opts in (team_visible),
	// so a shared team_id never auto-exposes private history.
	TeamID string
	// SessionEpoch is the revocation generation a session cookie must carry to
	// be honoured for this account — see sessionEpochFor. Every constructor of
	// this struct populates it, so an empty value never means "unknown": the
	// comparison in httpapi.membershipMiddleware is a plain mismatch, which
	// fails closed.
	SessionEpoch string
	CreatedAt    int64
	UpdatedAt    int64
	// ID is the account's stable UUID in core.users (#2049 M4): what the
	// Operations Center records as a task's creator.
	ID string
	// OpsScope is the account's Operations Center scope for a non-admin:
	// "none" | "view" | "run" (identity.OpsScope). An admin has full
	// Operations Center access whatever it says.
	OpsScope string
	// Enabled is false for an account central Auth revoked. GetUser never
	// returns one; ListUsers does.
	Enabled bool
}

// LegacyOpsRole is the account's Operations Center role in the Operations
// Center's legacy names: "admin" | "client" | "readonly", or "" for none.
// It reads the stored role and scope, not whether the account is enabled.
func (u User) LegacyOpsRole() string {
	return identity.LegacyOpsRole(identity.Role(u.Role), identity.OpsScope(u.OpsScope))
}

// sessionEpochBytes is how much of the digest below makes up the epoch. The
// value is only ever compared against the same account's current epoch, so
// 64 bits is ample — a collision would have to land between two hashes of one
// account — and a short claim keeps the session cookie small.
const sessionEpochBytes = identity.SessionEpochBytes

// sessionEpochFor derives an account's session epoch from its stored bcrypt
// hash. bcrypt salts every hash, so any password write moves this value
// without a write path having to remember to bump anything.
//
// It is a truncated digest rather than the hash itself because the epoch
// travels in the session cookie, readable by whoever holds that cookie: a
// digest over a string that already contains a 128-bit random salt gives an
// offline attacker nothing to grind, and the bcrypt hash is not a credential
// /auth/verify would accept in the first place.
//
// The empty hash is a legitimate input — it is what Store.SessionEpoch reports
// for an email with no row.
//
// The input is the stored bcrypt digest (already salted, cost-factored and
// one-way), never the password: this is a fingerprint of the credential
// record for change detection, not a password hash.
func sessionEpochFor(bcryptDigest, sessionSalt string) string {
	sum := sha256.Sum256([]byte(bcryptDigest + sessionSalt))
	return hex.EncodeToString(sum[:sessionEpochBytes])
}

// sessionEpochExpr is sessionEpochFor written as SQL over the users row. Reads
// that only need the epoch SELECT this instead of password_hash, so the hash
// stays inside Postgres: GetUser runs on every authenticated request and
// ListUsers covers every account at once, and neither has any business carrying
// a credential through the request path. The two derivations are the same digest
// over the same bytes and MUST stay byte-identical — TestSessionEpochSQLMatchesGo
// pins that over the inputs a users row can hold.
//
// users.session_salt (migration 060) is folded in so the epoch can be rotated
// without a password change: a central sign-out delivered over the back-channel
// must end the account's Fleet password sessions too. It defaults to ”, which
// leaves the historical sha256(password_hash) value untouched.
var sessionEpochExpr = identity.SessionEpochSQL

// userColumns is the read projection behind every *User: the row's own columns
// plus the derived epoch, never password_hash.
var userColumns = "email, role, team_id, " + sessionEpochExpr + ", created_at, updated_at, id::text, ops_scope, enabled"

// Role constants (#237). Kept in sync with the CHECK constraint in
// migrations/024_rbac.sql.
const (
	RoleMember = "member"
	RoleViewer = "viewer"
	RoleAdmin  = "admin"
)

// ValidRole reports whether r is a recognized role.
func ValidRole(r string) bool {
	switch r {
	case RoleMember, RoleViewer, RoleAdmin:
		return true
	default:
		return false
	}
}

// ErrUserNotFound is returned by VerifyUser / GetUser when the email is
// absent. Login handlers should treat this indistinguishably from a
// wrong password so enumeration attacks can't probe the allowlist.
var ErrUserNotFound = errors.New("user not found")

// ErrUserExists is wrapped by CreateUser when the email is taken. Its text is
// the tail of the message ("user <email> already exists"), so callers match it
// with errors.Is and the message reads as it always did.
var ErrUserExists = errors.New("already exists")

// ErrBadPassword is returned by VerifyUser when the hash check fails.
var ErrBadPassword = errors.New("bad password")

// errEmailControl refuses an email pgtext.CheckedEmail refuses: it would name
// no account anyone can sign in as.
const errEmailControl = identity.RefusedEmailMessage

// normalizeEmail lowercases + trims whitespace. Case-insensitive
// uniqueness is enforced at the app layer: every email goes through
// this function before hitting the DB, so the plain TEXT PRIMARY KEY
// is sufficient without depending on the CITEXT extension. A value holding
// a look-alike of an ASCII letter is only trimmed (pgtext.EmailKey), so a
// lookup or write with it can never name another, ASCII account.
func normalizeEmail(e string) string {
	return pgtext.EmailKey(e)
}

// pgUniqueViolation reports whether err wraps a Postgres unique-
// constraint violation (SQLSTATE 23505).
func pgUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// CreateUser inserts a new user. Errors if the email already exists.
func (s *Store) CreateUser(ctx context.Context, email, plainPassword string) (*User, error) {
	email, ok := pgtext.CheckedEmail(email)
	if !ok {
		return nil, errInput(errEmailControl)
	}
	if email == "" {
		return nil, errInput("email required")
	}
	if len(plainPassword) < 8 {
		return nil, errInput("password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plainPassword), passwordHashCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}
	now := time.Now().Unix()
	var id string
	err = s.db.QueryRowContext(ctx,
		`INSERT INTO core.users (email, password_hash, created_at, updated_at) VALUES ($1, $2, $3, $4) RETURNING id::text`,
		email, string(hash), now, now,
	).Scan(&id)
	if err != nil {
		if pgUniqueViolation(err) {
			return nil, fmt.Errorf("user %s %w", email, ErrUserExists)
		}
		return nil, err
	}
	// role defaults to 'member' via the column default (#237); reflect that here.
	return &User{
		Email:        email,
		Role:         RoleMember,
		SessionEpoch: sessionEpochFor(string(hash), ""),
		CreatedAt:    now,
		UpdatedAt:    now,
		ID:           id,
		OpsScope:     string(identity.OpsNone),
		Enabled:      true,
	}, nil
}

// GetUser returns the full user record (role + team included). Returns
// ErrUserNotFound when the email isn't provisioned — the membership middleware
// uses this to admit known users AND enrich the request with their role/team.
func (s *Store) GetUser(ctx context.Context, email string) (*User, error) {
	email = normalizeEmail(email)
	if email == "" {
		return nil, ErrUserNotFound
	}
	var u User
	var teamID sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM core.users WHERE email = $1 AND enabled = TRUE`, email).
		Scan(&u.Email, &u.Role, &teamID, &u.SessionEpoch, &u.CreatedAt, &u.UpdatedAt, &u.ID, &u.OpsScope, &u.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	u.TeamID = teamID.String
	return &u, nil
}

// SessionEpoch returns the epoch a freshly minted session cookie for email must
// carry. The mint paths live in the web tier (password login, OIDC
// callback), which has no database of its own, so they read it from here.
//
// An email with no row reports the epoch of an empty hash — a real value no
// provisioned account can hold, since every row stores a bcrypt string. A
// session minted for an address that is not a chat user therefore stops working
// the moment the account is created, rather than silently predating it.
func (s *Store) SessionEpoch(ctx context.Context, email string) (string, error) {
	email = normalizeEmail(email)
	var epoch string
	err := s.db.QueryRowContext(ctx,
		`SELECT `+sessionEpochExpr+` FROM core.users WHERE email = $1`, email).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionEpochFor("", ""), nil
	}
	if err != nil {
		return "", err
	}
	return epoch, nil
}

func newExternalSessionEpoch() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate external session epoch: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// ExternalSessionEpoch returns the independent generation carried by a Fleet
// session minted from a central OIDC identity. It is separate from the
// password epoch so that a Fleet password change does not alter the external
// identity; the other direction is deliberate too: a central logout rotates
// this AND the account's password session salt (RevokeExternalSessions), so
// "sign out anywhere" ends every Fleet session, break-glass included.
func (s *Store) ExternalSessionEpoch(ctx context.Context, issuer, subject, email string) (string, error) {
	issuer, subject, email = strings.TrimSpace(issuer), strings.TrimSpace(subject), normalizeEmail(email)
	if issuer == "" || subject == "" || email == "" || len(issuer) > 2048 || len(subject) > 255 {
		return "", errors.New("issuer, subject, and email are required")
	}
	epoch, err := newExternalSessionEpoch()
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO core.external_auth_epochs(issuer, subject, email, epoch, created_at, updated_at)
		VALUES($1, $2, $3, $4, $5, $5)
		ON CONFLICT(issuer, subject) DO UPDATE SET
			email = EXCLUDED.email, updated_at = EXCLUDED.updated_at
		RETURNING epoch`, issuer, subject, email, epoch, now).Scan(&epoch)
	return epoch, err
}

// LookupExternalSessionEpoch is the request-path read: the generation for an
// identity that has already logged in, or "" when no row exists. It never
// writes. A missing row cannot match any cookie claim, so an unknown identity
// fails closed without the request path creating rows or bumping updated_at
// on every call (ExternalSessionEpoch does that, and belongs at login only).
func (s *Store) LookupExternalSessionEpoch(ctx context.Context, issuer, subject string) (string, error) {
	issuer, subject = strings.TrimSpace(issuer), strings.TrimSpace(subject)
	if issuer == "" || subject == "" {
		return "", errors.New("issuer and subject are required")
	}
	var epoch string
	err := s.db.QueryRowContext(ctx,
		`SELECT epoch FROM core.external_auth_epochs WHERE issuer = $1 AND subject = $2`, issuer, subject).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return epoch, err
}

// externalLogoutEventRetention bounds the jti replay table. Auth's logout
// tokens expire minutes after signing, so a week is generous.
const externalLogoutEventRetention = 7 * 24 * time.Hour

// RevokeExternalSessions handles one central (Auth) logout for an identity:
// it rotates the external generation AND the password session salt of the
// account with that email, in one transaction, so both the sessions that came
// from Auth and any break-glass password session end together — Auth's
// signed-out page promises that every app is being signed out. Upserting a
// tombstone also makes a logout delivered before this Fleet has seen its first
// login safe: that later login receives the already-rotated generation. A
// duplicate event (same jti) changes nothing, so a retried delivery cannot
// evict a session established after the first one was honoured. An email with
// no Fleet user row simply has no password sessions to end.
func (s *Store) RevokeExternalSessions(ctx context.Context, eventID, issuer, subject, email string) (string, bool, error) {
	eventID = strings.TrimSpace(eventID)
	issuer, subject, email = strings.TrimSpace(issuer), strings.TrimSpace(subject), normalizeEmail(email)
	if eventID == "" || issuer == "" || subject == "" || email == "" || len(eventID) > 255 || len(issuer) > 2048 || len(subject) > 255 {
		return "", false, errors.New("event id, issuer, subject, and email are required")
	}
	epoch, err := newExternalSessionEpoch()
	if err != nil {
		return "", false, err
	}
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM core.external_logout_events WHERE received_at < $1`,
		now-int64(externalLogoutEventRetention.Seconds())); err != nil {
		return "", false, err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO core.external_logout_events(event_id, issuer, subject, received_at)
		VALUES($1, $2, $3, $4) ON CONFLICT(event_id) DO NOTHING`, eventID, issuer, subject, now)
	if err != nil {
		return "", false, err
	}
	applied, _ := result.RowsAffected()
	if applied == 0 {
		var storedIssuer, storedSubject string
		if err := tx.QueryRowContext(ctx, `SELECT issuer, subject FROM core.external_logout_events WHERE event_id = $1`, eventID).
			Scan(&storedIssuer, &storedSubject); err != nil {
			return "", false, err
		}
		if storedIssuer != issuer || storedSubject != subject {
			return "", false, errors.New("logout event identity mismatch")
		}
		// The generation the first delivery rotated may be gone since: the
		// account was deleted, or the maintenance pass removed it. Then no
		// session carries it and a replay has nothing to rotate.
		err := tx.QueryRowContext(ctx, `SELECT epoch FROM core.external_auth_epochs WHERE issuer = $1 AND subject = $2`, issuer, subject).
			Scan(&epoch)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, tx.Commit()
		}
		if err != nil {
			return "", false, err
		}
		return epoch, false, tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO core.external_auth_epochs(issuer, subject, email, epoch, created_at, updated_at)
		VALUES($1, $2, $3, $4, $5, $5)
		ON CONFLICT(issuer, subject) DO UPDATE SET
			email = EXCLUDED.email, epoch = EXCLUDED.epoch, updated_at = EXCLUDED.updated_at`,
		issuer, subject, email, epoch, now)
	if err != nil {
		return "", false, err
	}
	salt, err := newExternalSessionEpoch()
	if err != nil {
		return "", false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE core.users SET session_salt = $2, updated_at = $3 WHERE email = $1`, email, salt, now); err != nil {
		return "", false, err
	}
	return epoch, true, tx.Commit()
}

// ErrTeamExists reports a self-serve team write that would have JOINED an
// existing trust group. SetOwnTeam returns it instead of writing, because a
// shared team_id is exactly what exposes team-visible conversations and
// team-shared projects (ADR-0013): letting anyone type an existing team name
// would turn the opt-in trust group into an open door. Creating a fresh team
// and leaving one stay self-serve; joining is an admin action.
var ErrTeamExists = errors.New("team already exists")

// maxTeamNameLen bounds the free-text label so a stray paste cannot become a
// team name that no UI can render or match. The column is unconstrained TEXT;
// this is the one place a user (rather than an admin) writes it.
const maxTeamNameLen = 64

// ValidateTeamName applies the one team-label rule every Fleet write enforces,
// self-serve, admin, CLI, rename and identity-provider alike: at most
// maxTeamNameLen bytes once trimmed, with no control characters. "" (no team)
// is valid. An identity provider mirrors these labels and refuses anything
// outside the rule, so a write that skipped it would leave the two sides
// holding different teams for good.
func ValidateTeamName(team string) error {
	team = strings.TrimSpace(team)
	if len(team) > maxTeamNameLen {
		return errInput(fmt.Sprintf("team name is too long (max %d bytes)", maxTeamNameLen))
	}
	if strings.IndexFunc(team, unicode.IsControl) >= 0 {
		return errInput("team name must not contain control characters")
	}
	return nil
}

// SetOwnTeam is the self-serve half of team assignment: a caller sets its OWN
// users.team_id, so a fresh box can form a team without an admin round-trip
// (#1157). The privacy gate lives here:
//
//   - clearing (empty teamID) always succeeds — leaving a trust group takes
//     access away, never grants it;
//   - re-stating the team you are already in is an idempotent no-op;
//   - a new name succeeds only when NO other user and NO team-shared project
//     already carries it (case-insensitively) — that is a create, not a join;
//   - otherwise the write is refused with ErrTeamExists.
//
// allowExisting lifts the gate for admins, who already have the unrestricted
// SetUserRoleTeam path and are the intended way to add someone to an existing
// team.
func (s *Store) SetOwnTeam(ctx context.Context, email, teamID string, allowExisting bool) (*User, error) {
	email = normalizeEmail(email)
	team := strings.TrimSpace(teamID)
	if team == "" {
		// Leaving unshares the chats this user shared with the team they are
		// leaving (ADR-0057) — SetUserRoleTeam does it at the choke point, so
		// the admin path behaves identically.
		empty := ""
		return s.SetUserRoleTeam(ctx, email, nil, &empty)
	}
	if err := ValidateTeamName(team); err != nil {
		return nil, err
	}
	cur, err := s.GetUser(ctx, email)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(cur.TeamID, team) {
		return cur, nil // already there — nothing to gate, nothing to write
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // no-op after a successful Commit

	if !allowExisting {
		// hashtext(lower(team)) serializes concurrent creates of the SAME name.
		// A plain SELECT cannot lock rows that do not exist yet, so without this
		// two simultaneous callers would each see an empty team and the second
		// would silently land inside the first one's trust group.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, strings.ToLower(team)); err != nil {
			return nil, err
		}
		// Projects are checked alongside users because a team-shared project
		// outlives its team's last member (they left, or the account was
		// deleted) — its shared memory must not become claimable by name.
		var taken bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM core.users    WHERE lower(team_id) = lower($1) AND email <> $2
				UNION ALL
				SELECT 1 FROM projects WHERE lower(team_id) = lower($1)
			)`, team, email).Scan(&taken); err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrTeamExists
		}
	}

	// Moving to a different team is still leaving the old one — in this tx, so
	// the revoke and the move commit together or not at all.
	if err := unshareOnTeamChangeTx(ctx, tx, email, team); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE core.users SET team_id = $2, updated_at = $3 WHERE email = $1`,
		email, team, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrUserNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetUser(ctx, email)
}

// unshareOnTeamChange revokes what email loses when their team is about to
// change (to another team, or to none): the chats they shared with the team
// they are LEAVING, and the filing of any chat of theirs that sits in a project
// only that team could see. It is a no-op when the team is unchanged.
//
// This lives at the choke point on purpose. The rule users are told — leaving a
// team unshares the chats you shared with it — was implemented only on the
// self-serve path, so an ADMIN moving someone between teams left the shares
// behind. With the audience now stamped on the row (migration 054) that is no
// longer a privacy leak, but it is still a lie: the chats stayed shared with a
// team their owner is no longer in, and nothing on the owner's side listed them
// to revoke. Both paths now behave the same way.
//
// It takes the caller's tx rather than reaching for s.db, so the revoke and the
// team write commit together. Split across two connections, a revoke could
// commit while the move that motivated it rolled back: the user is told the
// move failed and is still in their old team, with their shares silently gone
// and no record of it.
func unshareOnTeamChangeTx(ctx context.Context, tx *sql.Tx, email, newTeam string) error {
	// Team-name locks BEFORE the user row lock (lockUserTeamChangeTx): the
	// order RenameTeam uses too, so a move and a rename touching the same
	// names queue instead of deadlocking.
	if err := lockUserTeamChangeTx(ctx, tx, email, newTeam); err != nil {
		return err
	}
	var cur sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT team_id FROM core.users WHERE email = $1 FOR UPDATE`, email).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // nothing to unshare; the caller's write will report it
		}
		return err
	}
	old := strings.TrimSpace(cur.String)
	newTeam = strings.TrimSpace(newTeam)
	// Joining a name nobody holds forms a NEW team: a leftover teams row under
	// that name (and every share stamped with it) must not be inherited.
	if err := retireUnheldTeamNameTx(ctx, tx, newTeam, time.Now().Unix()); err != nil {
		return err
	}
	if strings.EqualFold(old, newTeam) {
		return nil // nothing is changing, so nothing is revoked
	}
	if old != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE conversations SET `+unshareConversationSet+`, updated_at = $1
			WHERE user_email = $2 AND (team_visible = TRUE OR multiplayer = TRUE) AND team_shared_with = $3`,
			time.Now().Unix(), email, old); err != nil {
			return err
		}
	}
	// Losing the team also loses every team-shared project in it that this user
	// does not OWN — including the ones their own chats are filed in. Those
	// chats stay theirs; they go back to being unfiled (the filing invariant in
	// projects.go), because a chat filed in a project its owner cannot see is
	// listed by no surface in the rail at all. Leaving used to unshare and stop
	// there, so a leaver's own project chats disappeared on them.
	return unfileChatsInInaccessibleProjectsTx(ctx, tx, email, newTeam)
}

// teamShareBeforeCommitHook, when set (tests only), runs inside a share's
// transaction after the stamp and before the commit, so a test can hold a
// first share open and race a rename against it deterministically.
var teamShareBeforeCommitHook func()

// lockTeamNamesTx takes the transaction-scoped advisory lock of each team
// name, in sorted order so two transactions locking overlapping names can
// never deadlock. Every write that creates, relabels or retires a teams row
// takes it for the names involved: the share stamp (its team), RenameTeam
// (from and to) and retireUnheldTeamNameTx (the joined name). Row locks
// cannot order these, because a first share's teams row is an uncommitted
// INSERT that the others cannot see. The two-key form keeps this lock space
// apart from SetOwnTeam's single-key create lock.
func lockTeamNamesTx(ctx context.Context, tx *sql.Tx, names ...string) error {
	uniq := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		uniq = append(uniq, n)
	}
	sort.Strings(uniq)
	for _, n := range uniq {
		if _, err := tx.ExecContext(ctx,
			`SELECT pg_advisory_xact_lock(hashtext('fleet_teams'), hashtext($1))`, n); err != nil {
			return err
		}
	}
	return nil
}

// lockUserTeamChangeTx takes the team-name locks a change of email's team
// involves — the team they are in now and newTeam — before anything locks
// their users row. Lock order is "team names, then user rows" everywhere:
// RenameTeam takes both names' locks and then updates every member's row, so
// a move that locked the member's row first and then waited for a name lock
// the rename held would deadlock against it. The current team is read
// without a row lock (it is only used to choose which names to lock); if it
// changes between this read and the caller's row lock, the caller still
// proceeds correctly on the row it locks, the worst case being Postgres's
// deadlock detector aborting one of the two transactions.
func lockUserTeamChangeTx(ctx context.Context, tx *sql.Tx, email, newTeam string) error {
	var cur sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT team_id FROM core.users WHERE email = $1`, email).Scan(&cur); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return lockTeamNamesTx(ctx, tx, cur.String, newTeam)
}

// renameTeamSharesTx carries a team's chat shares across RenameTeam, in the
// rename's transaction (migration 084, ADR-0093). A share names its audience
// by team ID AND label, so the rename must move both or the share is left
// pointing at a name the team no longer has — which is how renaming a team
// used to hand its shares to whoever next formed a team under the old name.
//
//   - Plain rename (no teams row for `to` yet): relabel the teams row; the id,
//     and so every share stamped with it, stays with the team.
//   - Merge (`to` already has a teams row): re-point the shares to the
//     surviving team's id and delete the old row. RenameTeam documents
//     renaming onto an existing team as a merge — the two memberships become
//     one — so the merged team's members are the audience, as they are for
//     its projects.
//
// Either way the label on each share follows, so the owner-side bookkeeping
// that matches by label (unshare on leave, the leave-impact count) and the
// read gates' label check keep agreeing with the id.
func renameTeamSharesTx(ctx context.Context, tx *sql.Tx, from, to string, now int64) error {
	var fromID sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM teams WHERE name = $1 FOR UPDATE`, from).Scan(&fromID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var toID sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM teams WHERE name = $1 FOR UPDATE`, to).Scan(&toID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	switch {
	case fromID.Valid && toID.Valid:
		if _, err := tx.ExecContext(ctx,
			`UPDATE conversations SET team_shared_with_id = $2, team_shared_with = $3, updated_at = $4
			 WHERE team_shared_with_id = $1`, fromID.Int64, toID.Int64, to, now); err != nil {
			return err
		}
		// Memories allowed in the merged team's chats follow its shares.
		if _, err := tx.ExecContext(ctx,
			`UPDATE chat.memories SET team_chats_team_id = $2 WHERE team_chats_team_id = $1`,
			strconv.FormatInt(fromID.Int64, 10), strconv.FormatInt(toID.Int64, 10)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM teams WHERE id = $1`, fromID.Int64); err != nil {
			return err
		}
	case fromID.Valid:
		if _, err := tx.ExecContext(ctx, `UPDATE teams SET name = $2 WHERE id = $1`, fromID.Int64, to); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE conversations SET team_shared_with = $2, updated_at = $3
			 WHERE team_shared_with_id = $1`, fromID.Int64, to, now); err != nil {
			return err
		}
	}
	// A stamp still carrying the old label with no matching id cannot be a
	// live share (every share since migration 084 carries the id); clear it
	// rather than leave a label that a future team named `from` could match.
	_, err := tx.ExecContext(ctx,
		`UPDATE conversations SET `+unshareConversationSet+`, updated_at = $2
		 WHERE team_shared_with = $1`, from, now)
	return err
}

// retireUnheldTeamNameTx runs before a person joins team `name` (self-serve
// create, admin move, identity-provider sync). When nobody holds the name —
// no user and no project carries it — any teams row still registered under it
// belongs to a team that no longer exists (its members left or their accounts
// went away). That row is retired: chats still stamped with its id are
// unshared and the row is deleted, so the team now being formed gets a NEW id
// and inherits none of the old team's shares (ADR-0093). A name somebody
// holds is a join of a live team and is left alone.
func retireUnheldTeamNameTx(ctx context.Context, tx *sql.Tx, name string, now int64) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if err := lockTeamNamesTx(ctx, tx, name); err != nil {
		return err
	}
	var id int64
	err := tx.QueryRowContext(ctx, `
		SELECT t.id FROM teams t
		 WHERE t.name = $1
		   AND NOT EXISTS (SELECT 1 FROM core.users u WHERE u.team_id = $1)
		   AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.team_id = $1)
		 FOR UPDATE`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE conversations SET `+unshareConversationSet+`, updated_at = $2
		 WHERE team_shared_with_id = $1`, id, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM teams WHERE id = $1`, id)
	return err
}

// SetUserRoleTeam applies a partial role/team update (PATCH /admin/users/{email},
// #237): a nil pointer leaves that column untouched, a non-nil one writes it (an
// empty team_id string clears the team → NULL). Validates role against the CHECK
// set. Returns the updated user, or ErrUserNotFound when the email is absent.
//
// A team change also takes the leaver's shares with it, in the SAME transaction
// as the write (see unshareOnTeamChangeTx).
func (s *Store) SetUserRoleTeam(ctx context.Context, email string, role, teamID *string) (*User, error) {
	return s.SetUserAccess(ctx, email, role, teamID, nil)
}

// SetUserAccess is SetUserRoleTeam plus the account's Operations Center grant,
// all in ONE transaction on the one identity row (#2049 M4, ADR-0105): the two
// planes can no longer disagree half-way through an edit.
//
// opsGrant (nil = unchanged) takes either vocabulary (identity.ParseOpsRole):
// none | view | run, or the legacy none | readonly | client | admin. The role
// decides first:
//
//   - role "admin" (requested, or already held when role is nil) is full
//     Operations Center access; a narrower opsGrant in the same write is
//     ignored (the precedence {role:admin, ops_role:readonly} always had);
//   - opsGrant "admin" is the Fleet admin role: it is refused next to an
//     explicit non-admin role, and refused for a non-admin when role is nil
//     (set role admin instead) — Operations Center admin without Fleet admin
//     is the split state ADR-0074 fails closed on;
//   - demoting an admin (role set to member/viewer) with no opsGrant clears
//     the scope to none, as removing the Operations Center admin row did.
func (s *Store) SetUserAccess(ctx context.Context, email string, role, teamID, opsGrant *string) (*User, error) {
	email = normalizeEmail(email)
	if role != nil && !ValidRole(*role) {
		return nil, errInputf("invalid role %q (want member|viewer|admin)", *role)
	}
	var scope identity.OpsScope
	var grantAdmin bool
	if opsGrant != nil {
		var ok bool
		scope, grantAdmin, ok = identity.ParseOpsRole(*opsGrant)
		if !ok {
			return nil, errInputf("invalid ops_role %q (want none|view|run, or none|readonly|client|admin)", *opsGrant)
		}
		if grantAdmin && role != nil && *role != RoleAdmin {
			return nil, errInputf("ops_role admin is the Fleet admin role; it cannot go with role %q", *role)
		}
	}
	if teamID != nil {
		if err := ValidateTeamName(*teamID); err != nil {
			return nil, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // no-op after a successful Commit
	if teamID != nil {
		if err := unshareOnTeamChangeTx(ctx, tx, email, *teamID); err != nil {
			return nil, err
		}
	}
	// COALESCE($n, current) leaves a column untouched when its arg is NULL; an
	// empty team_id is written as SQL NULL so "clear the team" round-trips.
	var teamArg any
	if teamID != nil {
		if strings.TrimSpace(*teamID) == "" {
			teamArg = nil // explicit clear
		} else {
			teamArg = strings.TrimSpace(*teamID)
		}
	}
	var curRole string
	switch err := tx.QueryRowContext(ctx, `SELECT role FROM core.users WHERE email = $1 FOR UPDATE`, email).Scan(&curRole); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, err
	}
	newRole := curRole
	if role != nil {
		newRole = *role
	}
	if grantAdmin && role == nil && curRole != RoleAdmin {
		return nil, errInputf("ops_role admin is the Fleet admin role; set role admin instead")
	}
	// The scope to write: nil leaves the column alone.
	var scopeArg any
	switch {
	case newRole == RoleAdmin:
		// An admin's Operations Center access is not a scope.
		scopeArg = string(identity.OpsNone)
	case opsGrant != nil:
		scopeArg = string(scope)
	case curRole == RoleAdmin:
		// Demotion with no explicit grant ends Operations Center admin.
		scopeArg = string(identity.OpsNone)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE core.users
		SET role     = $2,
		    team_id  = CASE WHEN $4::bool THEN $3 ELSE team_id END,
		    ops_scope = COALESCE($6, ops_scope),
		    updated_at = $5
		WHERE email = $1`,
		email, newRole, teamArg, teamID != nil, time.Now().Unix(), scopeArg,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetUser(ctx, email)
}

// dummyPasswordHash is bcrypt-compared against on the unknown-email
// path so a failed login costs one full bcrypt verification whether or
// not the email exists. Without it, the not-found path returns in
// microseconds while a wrong password costs ~50-100ms — a timing oracle
// that enumerates the provisioned allowlist from the public login form.
// Generated (not a literal) so it stays cost-matched with CreateUser.
var dummyPasswordHash = mustHashDummyPassword()

func mustHashDummyPassword() []byte {
	h, err := bcrypt.GenerateFromPassword([]byte("timing-equalizer-dummy"), passwordHashCost)
	if err != nil {
		panic(err)
	}
	return h
}

// passwordHashCost is the bcrypt work factor for every password hash this
// package writes and for the timing-equalizer dummy above. It is
// bcrypt.DefaultCost in every binary; only SetPasswordHashCostForTests lowers
// it, and that refuses to run outside `go test`.
var passwordHashCost = bcrypt.DefaultCost

// SetPasswordHashCostForTests lowers the bcrypt work factor for a test binary.
// A cost-10 hash is ~70ms of pure CPU (several-fold more under -race), and the
// store and httpapi suites provision hundreds of users, so at the default cost
// hashing — not the database — dominates their wall-clock. The dummy hash is
// regenerated so failed-login timing stays cost-matched with CreateUser.
// It panics outside `go test`: the cost is a security parameter, not a knob.
func SetPasswordHashCostForTests(cost int) {
	if !testing.Testing() {
		panic("store: SetPasswordHashCostForTests called outside go test")
	}
	passwordHashCost = cost
	dummyPasswordHash = mustHashDummyPassword()
}

// VerifyUser returns nil iff the provided plaintext matches the stored
// hash. Returns ErrUserNotFound / ErrBadPassword for the two failure
// modes — callers should reveal neither to the client, through message
// content or timing.
func (s *Store) VerifyUser(ctx context.Context, email, plainPassword string) error {
	email = normalizeEmail(email)
	row := s.db.QueryRowContext(ctx,
		`SELECT password_hash FROM core.users WHERE email = $1 AND enabled = TRUE`, email)
	var hash string
	if err := row.Scan(&hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Burn the same bcrypt work a real comparison costs.
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(plainPassword))
			return ErrUserNotFound
		}
		return err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(plainPassword)); err != nil {
		return ErrBadPassword
	}
	return nil
}

// IsUser reports whether email belongs to a provisioned user. The
// membership middleware (scoped-tier gate) uses it to admit only known
// users who signed in via the shared elcano_auth cookie — chat keeps
// owning WHO may use chat while auth proves WHO they are. The lookup is a
// single indexed PK hit; email is normalized so it matches the same way
// VerifyUser does.
func (s *Store) IsUser(ctx context.Context, email string) (bool, error) {
	email = normalizeEmail(email)
	if email == "" {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM core.users WHERE email = $1 AND enabled = TRUE`, email).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// UpdatePassword rotates a user's password. Used by `chat user passwd` and by
// the admin reset endpoint. The re-hash moves the account's session epoch (see
// sessionEpochFor), which is what evicts sessions minted under the old password
// — so a caller must not "rotate" by writing back an unchanged hash.
func (s *Store) UpdatePassword(ctx context.Context, email, plainPassword string) error {
	email = normalizeEmail(email)
	if len(plainPassword) < 8 {
		return errInput("password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plainPassword), passwordHashCost)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE core.users SET password_hash = $1, updated_at = $2 WHERE email = $3`,
		string(hash), time.Now().Unix(), email,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrUserNotFound
	}
	return nil
}

// deleteUserAfterGuard is a test seam: it runs right after DeleteUser's
// shared-project guard, where a concurrent transfer could otherwise land.
var deleteUserAfterGuard func()

// DeleteUser removes a user by email AND everything in the database that is
// the account's, so a later account created under the same address starts
// with nothing of it (#563). It is the database half of deleting an account;
// every deletion path calls it through internal/accountdelete, which also
// deletes the account's user API keys and its on-disk upload and private
// workspace trees. TestEveryAccountColumnHasADeletionRule lists, for every
// column that names an account, whether this deletes it, scrubs it or keeps
// it, and why.
//
// What goes: the account's conversations (their workspace directories are
// reaped on the next SweepOrphanWorkspaces run), its personal memories,
// remote MCP servers — cascading their encrypted OAuth tokens and in-flight
// authorization flows —, connector preferences, skills, personas, chat
// orders, sidebar layout, pins and per-project state, its queued inputs,
// approvals, schedules and auto-submit countdowns in other people's chats,
// its Autonomous-mode acceptance, push subscriptions, connector share grants
// to it, central sign-in session generations and private prompts
// (deleteAccountKeyedRowsTx). Its workspace-shared prompts stay, owned by no
// account, and so do the team learnings it wrote in projects other people
// own, written by no account from here on (releasedMemoryAuthor). Projects
// OWNED by the user are removed with DeleteProject semantics: member
// conversations are detached (their history belongs to their users) and the
// project's shared memories go with the project.
//
// The cascade is done in a single transaction so a partial failure
// can't leave orphan rows; the workspace sweep is best-effort and
// happens separately, off the hot path. Provider-side OAuth token
// revocation is a remotemcp-service concern (it needs an HTTP client and
// the decrypted refresh token) and is NOT attempted here — the rows, and
// with them the only ciphertext copies, are gone after this commit.
func (s *Store) DeleteUser(ctx context.Context, email string) error {
	return s.deleteUser(ctx, email, "", nil)
}

// ErrAccountChanged refuses DeleteAccount when the account under the email is
// no longer the one the caller read (expectedID): it was deleted and another
// created under the email in between. Nothing is deleted; the caller may try
// again.
var ErrAccountChanged = errors.New("the account changed while it was being deleted; nothing was deleted")

// AccountForDeletion reads the id of the account under email, whatever its
// state. accountdelete reads it before the deletion, to bind the address's
// unbound user API keys to this account first, then names it to
// DeleteAccount. ErrUserNotFound when there is none.
func (s *Store) AccountForDeletion(ctx context.Context, email string) (id string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT id::text FROM core.users WHERE email = $1`, normalizeEmail(email)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUserNotFound
	}
	return id, err
}

// AccountEmailByID reads the address of the account id (core.users.id), for
// the maintenance pass to resolve the files a deletion held
// (accountdelete.ResolveHeldIn). ErrUserNotFound when no account has that id.
func (s *Store) AccountEmailByID(ctx context.Context, id string) (string, error) {
	var email string
	err := s.db.QueryRowContext(ctx, `SELECT email FROM core.users WHERE id::text = $1`, id).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUserNotFound
	}
	return email, err
}

// WithAccountRowByID runs fn with the address of the account id while holding
// a key-share lock on its row (the lockAccountTx lock, by id): a deletion of
// the account (DeleteAccount locks the row first) waits until fn returns.
// The maintenance pass puts the files a deletion held back this way
// (accountdelete.ResolveHeldIn), so a deletion that starts meanwhile finds
// them where it removes the account's files. found is false, and fn not run,
// when no account has that id; err is fn's or the database's.
func (s *Store) WithAccountRowByID(ctx context.Context, id string, fn func(email string) error) (found bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var email string
	switch err := tx.QueryRowContext(ctx, `SELECT email FROM core.users WHERE id::text = $1 FOR KEY SHARE`, id).Scan(&email); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	if err := fn(email); err != nil {
		return true, err
	}
	return true, tx.Commit()
}

// DeleteAccount is DeleteUser for the account expectedID (core.users.id):
// read in the deletion's own transaction, under the account row's lock, the
// account under email must still be that one, or nothing is deleted
// (ErrAccountChanged). It reports the id it deleted. What accountdelete does
// after the commit is limited to that account: a later account created under
// the same address in the meantime has another id, and keeps its user API
// keys (apikeys.Manager.DeleteUserKeys). An empty expectedID checks nothing.
func (s *Store) DeleteAccount(ctx context.Context, email, expectedID string) (accountID string, err error) {
	if err := s.deleteUser(ctx, email, expectedID, &accountID); err != nil {
		return "", err
	}
	return accountID, nil
}

// deleteUser is DeleteUser's body: expectedID, when set, is the account the
// caller means; accountID, when not nil, receives the deleted account's id.
func (s *Store) deleteUser(ctx context.Context, email, expectedID string, accountID *string) error {
	email = normalizeEmail(email)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// A TEAM-SHARED project is not the account's to take with it. Deleting a
	// departing owner used to destroy the project and every team learning in
	// it, for people who are still here and never agreed to that — the routine
	// admin action for "X left the company" quietly deleted the team's work.
	// It now fails closed and names what to transfer first (ADR-0057).
	// Personal projects still go with the account: nobody else can see them.
	//
	// FIRST statement, in this tx, with the matching rows locked. Read on s.db
	// it was a second connection against a snapshot the tx could not see: an
	// owner who shared a project between the check and the COMMIT would have
	// had it deleted anyway — exactly the outcome the guard exists to prevent.
	// FOR UPDATE also serializes against a concurrent PATCH.
	//
	// The account row is locked FIRST (FOR UPDATE), before the guard: a
	// project transfer locks its target account FOR SHARE, so the two
	// serialize. A transfer that got there first commits before the guard
	// runs (and the guard then refuses — the account owns a shared project);
	// one that comes second waits, finds the account gone, and is refused.
	// Without it a transfer could commit between this guard and the deletes
	// below, which would then take the just-transferred project with them.
	var id string
	switch err := tx.QueryRowContext(ctx,
		`SELECT id::text FROM core.users WHERE email = $1 FOR UPDATE`, email).Scan(&id); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrUserNotFound
	case err != nil:
		return fmt.Errorf("lock account: %w", err)
	}
	if expectedID != "" && id != expectedID {
		return ErrAccountChanged
	}
	if accountID != nil {
		*accountID = id
	}
	shared, err := teamSharedProjectsOwnedByTx(ctx, tx, email)
	if err != nil {
		return fmt.Errorf("check owned team-shared projects: %w", err)
	}
	if len(shared) > 0 {
		return &OwnsSharedProjectsError{Projects: shared}
	}
	if deleteUserAfterGuard != nil {
		deleteUserAfterGuard()
	}
	if err := cancelPendingAdminWorkTx(ctx, tx, email); err != nil {
		return err
	}
	if err := lockParticipantChatsTx(ctx, tx, email); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM conversations WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete conversations: %w", err)
	}
	// Scrub the deleted account from foreign conversations' explicit
	// multiplayer invite/exclusion lists and per-participant MCP account seats,
	// and remove any queued inputs, pending approvals, or schedules it created
	// in other users' multiplayer conversations so a later account
	// re-provisioned with the same email never inherits them.
	mcpPrefix := MultiplayerMCPAccountPrefix(email)
	// A list stored with the \u0000 sequence (an entry from before
	// participants were checked) cannot be cast to jsonb, so the statement
	// leaves such a list alone and scrubMultiplayerListsInGo removes the
	// account from it below.
	if _, err := tx.ExecContext(ctx, `
		UPDATE conversations
		   SET multiplayer_participants = CASE WHEN strpos(multiplayer_participants, '\u0000') = 0 THEN COALESCE((
		         SELECT jsonb_agg(elem)
		           FROM jsonb_array_elements_text(multiplayer_participants::jsonb) AS elem
		          WHERE lower(elem) <> $1
		       ), '[]'::jsonb)::text ELSE multiplayer_participants END,
		       multiplayer_excluded = CASE WHEN strpos(multiplayer_excluded, '\u0000') = 0 THEN COALESCE((
		         SELECT jsonb_agg(elem)
		           FROM jsonb_array_elements_text(multiplayer_excluded::jsonb) AS elem
		          WHERE lower(elem) <> $1
		       ), '[]'::jsonb)::text ELSE multiplayer_excluded END,
		       mcp_accounts = COALESCE((
		         SELECT jsonb_object_agg(key, value)
		           FROM jsonb_each(mcp_accounts)
		          WHERE left(key, length($2)) <> $2
		       ), '{}'::jsonb)
		 WHERE COALESCE(CASE WHEN strpos(multiplayer_participants, '\u0000') = 0 THEN multiplayer_participants::jsonb ? $1 END, FALSE)
		    OR COALESCE(CASE WHEN strpos(multiplayer_excluded, '\u0000') = 0 THEN multiplayer_excluded::jsonb ? $1 END, FALSE)
		    OR EXISTS (
		         SELECT 1
		           FROM jsonb_object_keys(mcp_accounts) AS k
		          WHERE left(k, length($2)) = $2
		       )`,
		email, mcpPrefix,
	); err != nil {
		return fmt.Errorf("scrub multiplayer references: %w", err)
	}
	if err := scrubMultiplayerListsInGo(ctx, tx, email); err != nil {
		return fmt.Errorf("scrub multiplayer references: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM chat_input_queue WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete queued inputs: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM approvals WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete approvals: %w", err)
	}
	if err := deleteUserChatSchedulesTx(ctx, tx, email); err != nil {
		return fmt.Errorf("delete chat schedules: %w", err)
	}
	// Memories: the account's personal ones go. A team learning it wrote in
	// a project someone else owns belongs to that project, as the project
	// outlives its owner (ADR-0057): it stays for the members, released from
	// the address (releasedMemoryAuthor, which no account can hold), so its
	// writer reads as a deleted account and only the project's owner may
	// change it; a later account under the same email does not become its
	// writer. Team learnings in the account's own projects go with those
	// projects below.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM memories m WHERE m.user_email = $1 AND NOT `+memoryInOthersProject, email); err != nil {
		return fmt.Errorf("delete memories: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE memories m SET user_email = $2 WHERE m.user_email = $1 AND `+memoryInOthersProject,
		email, releasedMemoryAuthor); err != nil {
		return fmt.Errorf("release team learnings: %w", err)
	}
	// Remote MCP servers: the ON DELETE CASCADE on remote_mcp_oauth and
	// remote_mcp_oauth_flow (migration 022) removes the encrypted OAuth
	// tokens and any in-flight authorization state with the server rows.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM remote_mcp_servers WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete remote mcp servers: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_connector_prefs WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete connector prefs: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_skills WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete user skills: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_personas WHERE user_email = $1`, normalizeEmail(email)); err != nil {
		return fmt.Errorf("delete user personas: %w", err)
	}
	// The rail's chat orders (migration 095) name the account's
	// conversation IDs; it goes with them.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM conversation_order WHERE lower(user_email) = lower($1)`, email); err != nil {
		return fmt.Errorf("delete chat orders: %w", err)
	}
	// The account's pins on other people's chats (migration 0204). The
	// table's foreign keys would cascade this too, and they are what covers
	// a pin racing this deletion; saying it here keeps the list of what an
	// account owns in one place. Pins other people put on this account's
	// chats go with those chats.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM chat.shared_conversation_pins WHERE user_email = $1`, normalizeEmail(email)); err != nil {
		return fmt.Errorf("delete shared chat pins: %w", err)
	}
	// The saved rail layout (migration 0202) names the account's chats,
	// projects and tasks; it goes with them.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM chat.sidebar_layouts WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete sidebar layout: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM chat.user_approval_alert_prefs WHERE user_email = $1`, email); err != nil {
		return fmt.Errorf("delete approval alert prefs: %w", err)
	}
	// Per-project UI state (migration 070) goes with the users row below via
	// its ON DELETE CASCADE — in other people's projects too.
	//
	// Owned projects: mirror DeleteProject — detach every member's
	// conversations (the history belongs to its user), delete the shared
	// project memories (they are project state), then the projects.
	//
	// updated_at is bumped for the same reason DeleteProject bumps it: losing
	// the project re-arms the TTL sweep, and a detached chat carrying its
	// original timestamp is sweep-eligible immediately. Members whose chats
	// were filed in a departing owner's project get a full retention window,
	// not none.
	//
	// This is the filing invariant on the delete-account path, and it is
	// unconditional here — every project in the IN-list is about to stop
	// existing, so no member can see it, exactly as in DeleteProject. The
	// deleted account's OWN chats went with it in the statement above, so no
	// row is left pointing at a project whose owner is gone.
	if _, err := tx.ExecContext(ctx,
		`UPDATE conversations SET project_id = NULL, `+unshareConversationSet+`, updated_at = $2
		 WHERE project_id IN (SELECT id FROM projects WHERE owner_email = $1)`, email, time.Now().Unix()); err != nil {
		return fmt.Errorf("detach project conversations: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM memories
		 WHERE project_id IN (SELECT id FROM projects WHERE owner_email = $1)`, email); err != nil {
		return fmt.Errorf("delete project memories: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM conversation_order
		 WHERE scope IN (SELECT 'project:' || id FROM projects WHERE owner_email = $1)`, email); err != nil {
		return fmt.Errorf("delete project chat orders: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM projects WHERE owner_email = $1`, email); err != nil {
		return fmt.Errorf("delete projects: %w", err)
	}
	if err := deleteAccountKeyedRowsTx(ctx, tx, email); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM core.users WHERE email = $1`, email)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrUserNotFound
	}
	return tx.Commit()
}

// ListUsers returns every provisioned user, sorted by email.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	// G202 is a false positive: userColumns is a package-level projection built
	// from constants, with no caller-supplied value on any path into it.
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM core.users ORDER BY email ASC`) //nolint:gosec // G202: see above
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var teamID sql.NullString
		if err := rows.Scan(&u.Email, &u.Role, &teamID, &u.SessionEpoch, &u.CreatedAt, &u.UpdatedAt, &u.ID, &u.OpsScope, &u.Enabled); err != nil {
			return nil, err
		}
		u.TeamID = teamID.String
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers returns the number of provisioned users. The HTTP layer
// uses this to decide whether the instance is "unprovisioned" (0 users)
// and should therefore reject every login attempt with a dedicated
// error telling the operator to run `chat user add`.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	row := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM core.users WHERE enabled = TRUE`)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// RenameTeam relabels a team across the deployment in one transaction: every
// users.team_id AND every projects.team_id equal to from becomes to — the two
// tables share the team string (a team-shared project matches users.team_id at
// read time), so a partial rename would silently detach shared projects.
// Renaming onto an existing team merges the two. Returns the row counts.
func (s *Store) RenameTeam(ctx context.Context, from, to string) (usersUpdated, projectsUpdated int64, err error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	// Caller-input failures are InputErrors so the handler can answer them
	// 400 and keep everything else — a Postgres outage included — a 500;
	// they all used to surface as "Bad Request" with the raw driver text.
	if from == "" || to == "" {
		return 0, 0, errInput("both team names are required")
	}
	if from == to {
		return 0, 0, errInput("new team name equals the current name")
	}
	// Only the new name is checked: renaming is how an admin moves a team off
	// a label written before the rule existed.
	if err := ValidateTeamName(to); err != nil {
		return 0, 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	usersUpdated, projectsUpdated, err = renameTeamTx(ctx, tx, from, to, time.Now().Unix())
	if err != nil {
		return 0, 0, err
	}
	if usersUpdated == 0 && projectsUpdated == 0 {
		err = errInput(fmt.Sprintf("no team named %q", from))
		return 0, 0, err
	}
	err = tx.Commit()
	return usersUpdated, projectsUpdated, err
}

// renameTeamTx relabels team `from` as `to` on users and projects and carries
// its shares over (ADR-0093), inside the caller's transaction. It validates
// nothing: RenameTeam checks an admin's input, and a central-Auth rename
// (ApplyExternalTeamRename) arrives already checked. Zero counts mean nothing
// here was named `from`; the caller decides whether that is an error.
func renameTeamTx(ctx context.Context, tx *sql.Tx, from, to string, now int64) (usersUpdated, projectsUpdated int64, err error) {
	// Both names' locks first (sorted inside, so a concurrent rename the
	// other way round cannot deadlock): a first share for `from` must either
	// commit before this rename reads the teams rows, or wait for it.
	if err = lockTeamNamesTx(ctx, tx, from, to); err != nil {
		return 0, 0, err
	}
	// Renaming onto a name nobody holds must not merge into a dead team's
	// leftover teams row (and its shares) — retire it first, while `to` is
	// still unheld.
	if err = retireUnheldTeamNameTx(ctx, tx, to, now); err != nil {
		return 0, 0, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE core.users SET team_id = $2, updated_at = $3 WHERE team_id = $1`, from, to, now)
	if err != nil {
		return 0, 0, err
	}
	usersUpdated, _ = res.RowsAffected()
	res, err = tx.ExecContext(ctx,
		`UPDATE projects SET team_id = $2, updated_at = $3 WHERE team_id = $1`, from, to, now)
	if err != nil {
		return 0, 0, err
	}
	projectsUpdated, _ = res.RowsAffected()
	if usersUpdated == 0 && projectsUpdated == 0 {
		return 0, 0, nil
	}
	if err = renameTeamSharesTx(ctx, tx, from, to, now); err != nil {
		return 0, 0, err
	}
	return usersUpdated, projectsUpdated, nil
}

// RecordLogin stamps the account's last sign-in (core.users.last_login) when
// a human session is minted: a password verified for the web login, or an
// OIDC login's session epoch handed out. A missing account is not an error.
func (s *Store) RecordLogin(ctx context.Context, email string, at time.Time) error {
	return identity.New(s.db).RecordLogin(ctx, email, at)
}

// LastLogin is the account's last recorded sign-in (nil: never, or before
// this was recorded). ErrUserNotFound when there is no such account.
func (s *Store) LastLogin(ctx context.Context, email string) (*time.Time, error) {
	u, err := identity.New(s.db).GetByEmail(ctx, email)
	if errors.Is(err, identity.ErrNotFound) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return u.LastLogin, nil
}

// Identity is the identity-table store over the same connection: the account
// lookup the request principal resolves against (principal.Resolve), shared
// with the Operations Center so both planes read one row the same way.
func (s *Store) Identity() *identity.Store { return identity.New(s.db) }
