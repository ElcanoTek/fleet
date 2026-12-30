package store

// Resume after approval (docs/RESUME-AFTER-APPROVAL.md, ADR-0083): the durable
// half. A card staged for a tool the bundle opted in
// (agent_policy.critical_tool_resume) is armed at staging. When the cards of a
// conversation are settled, the chat server calls ClaimApprovalResume, which
// in ONE transaction claims every armed, settled card and enqueues the single
// turn that continues the task as an input-queue row of mode 'resume' — or
// records, in the conversation, why it did not. Because the claim and the
// enqueue commit together, a resume is started at most once per card whatever
// the process does in between, and the queue row then carries it with the
// queue's own durability and Stop semantics. DropApprovalResumesAtBoot is the
// restart rule: a resume that was due but had not started is dropped with a
// note, never run unattended after a restart.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// approvals.resume_state values (migration 072).
const (
	ApprovalResumeArmed      = "armed"
	ApprovalResumeClaimed    = "claimed"
	ApprovalResumeSkipped    = "skipped"
	ApprovalResumeSuperseded = "superseded"
	ApprovalResumeDropped    = "dropped"
)

// Outcomes named in a resume turn's input.
const (
	ApprovalResumeOutcomeApproved = "approved"
	ApprovalResumeOutcomeDeclined = "declined"
	ApprovalResumeOutcomeTimedOut = "timed_out"
	// ApprovalResumeOutcomeUnknown: approved, and the call may have taken
	// effect (SetApprovalOutcomeUnknown). Such a card starts no turn of its
	// own; one armed for another reason (its tool resumes) says so here.
	ApprovalResumeOutcomeUnknown = "unknown"
)

// Why ClaimApprovalResume claimed cards but enqueued no turn.
const (
	ApprovalResumeSkipRateLimited      = "rate_limited"
	ApprovalResumeSkipQueueFull        = "queue_full"
	ApprovalResumeSkipConversationGone = "conversation_gone"
	ApprovalResumeSkipTimedOut         = "timed_out"
)

// Notice kinds written into the conversation (agent.EntryTypeNotice).
const (
	NoticeApprovalResumeSkipped = "approval_resume_skipped"
	NoticeApprovalResumeDropped = "approval_resume_dropped"
)

// approvalTimedOutPrefix is the stable prefix of every timeout result text the
// chat server writes ("Approval timed out — auto-denied. …"); the web keys its
// Ask again affordance on the same prefix.
const approvalTimedOutPrefix = "Approval timed out"

// ArmApprovalResume marks a still-pending approval as one whose settlement
// starts a resume turn. stagedByResume records that a resume turn staged the
// card, so its timeout starts no further turn (timedOutResumeSkippedTx).
// grantsApply records that the staging turn could use the chat's email grants.
// false = no pending row matched (already resolved).
func (s *Store) ArmApprovalResume(ctx context.Context, userEmail, approvalID string, stagedByResume, grantsApply bool) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE approvals SET resume_state = 'armed', staged_by_resume = $3, grants_apply = $4
		  WHERE id = $1 AND user_email = $2 AND status = 'pending' AND resume_state = ''`,
		approvalID, userEmail, stagedByResume, grantsApply)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// EndGrantsOfWaitingCards takes back, for every card of the person's in the
// chat, that the turn after it may use the chat's email grants: a message from
// another client reached a turn that staged some of them. Cards already claimed
// into a resume that waits in the queue count too. The cards go first, as in
// ClaimApprovalResume, so a claim on its way is waited for and then found.
func (s *Store) EndGrantsOfWaitingCards(ctx context.Context, userEmail, convID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		`UPDATE chat.approvals SET grants_apply = FALSE
		  WHERE conversation_id = $1 AND user_email = $2 AND grants_apply`,
		`UPDATE chat.chat_input_queue SET grants_apply = FALSE
		  WHERE conversation_id = $1 AND user_email = $2 AND grants_apply AND state = 'queued'`,
	} {
		if _, err := tx.ExecContext(ctx, q, convID, normalizeEmail(userEmail)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ArmFailedApprovalResume marks an already-claimed (approved) approval row as
// armed when its underlying execution failed and was not stopped by the user,
// so ClaimApprovalResume starts one recovery turn with the failure in context.
func (s *Store) ArmFailedApprovalResume(ctx context.Context, userEmail, approvalID string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE approvals SET resume_state = 'armed'
		  WHERE id = $1 AND user_email = $2 AND status = 'approved' AND resume_state = '' AND COALESCE(stop_requested_at, 0) = 0`,
		approvalID, userEmail)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// HasArmedApprovals reports whether the conversation still has an armed card
// (pending or settled): a settlement there may release a resume.
func (s *Store) HasArmedApprovals(ctx context.Context, convID string) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM approvals WHERE conversation_id = $1 AND resume_state = 'armed')`,
		convID).Scan(&ok)
	return ok, err
}

// ApprovalResumeItem is one settled card a resume turn reports.
type ApprovalResumeItem struct {
	ID       string
	ToolName string
	// Outcome is ApprovalResumeOutcomeApproved, …Declined, …TimedOut or
	// …Unknown.
	Outcome string
	// IsErr: approved, and the call reported an error.
	IsErr bool
	// AdminEmail is the card's Approval.AdminEmail: the administrator whose
	// message the turn that staged it was carrying out, "" for the owner's
	// or a participant's own turn.
	AdminEmail string
	// GrantsApply: the turn that staged the card could use the chat's email
	// grants (docs/EMAIL-GRANTS.md).
	GrantsApply bool
}

// resumeGrantsApply reports whether a resume of items may use the chat's email
// grants: only when every card it carries on came from a turn that could.
func resumeGrantsApply(items []ApprovalResumeItem) bool {
	return len(items) > 0 && resumeAdminEmail(items) == "" &&
		!slices.ContainsFunc(items, func(it ApprovalResumeItem) bool { return !it.GrantsApply })
}

// resumeAdminEmail is the administrator whose work a resume of items carries
// on (ADR-0115): the first card one of their messages, or a resume of one,
// staged. The resume row records them (InputQueueRow.SenderEmail) and the turn
// runs in Manual approvals, like the message's own turn. A batch that mixes
// such a card with the owner's own is clamped whole: the one turn carries on
// both, and cannot ask for one and not the other.
func resumeAdminEmail(items []ApprovalResumeItem) string {
	for _, it := range items {
		if it.AdminEmail != "" {
			return it.AdminEmail
		}
	}
	return ""
}

// ApprovalResumeRequest is one ClaimApprovalResume call.
type ApprovalResumeRequest struct {
	ConversationID string
	// MaxPerHour caps the resume rows the conversation may accumulate in a
	// rolling hour; MaxPending is the queue's per-conversation depth cap.
	MaxPerHour int
	MaxPending int
	// IgnoreOutstanding, when set, excludes an approval from the "still
	// pending or executing" check: the chat server passes the cards whose
	// executing sentinel stands only because its own outcome write failed, so
	// one failed write cannot hold every later resume of the conversation.
	IgnoreOutstanding func(approvalID string) bool
}

// ApprovalResumeResult says what ClaimApprovalResume did.
type ApprovalResumeResult struct {
	// Outstanding names the approvals still pending or executing. When it is
	// non-empty nothing was claimed: the caller waits for them to settle.
	Outstanding []string
	// Claimed are the cards this call settled into the resume (oldest first).
	Claimed []ApprovalResumeItem
	// Input is the enqueued resume row, nil when none was enqueued.
	Input *InputQueueRow
	// Skipped is why Claimed produced no turn ("" when Input is set or
	// nothing was claimed).
	Skipped string
	// RecentResumes is how many resume rows the conversation already had in
	// the rolling hour (the cap's count).
	RecentResumes int
	// Owner is the conversation owner's email ("" when the conversation is
	// gone), so a skipped resume can tell them (docs/APPROVAL-PROGRESS.md).
	Owner string
}

// ClaimApprovalResume claims every armed, settled approval of the
// conversation and enqueues one resume input for them, in one transaction:
//
//   - the conversation row is locked first (the same lock the queue's
//     position allocation takes), so concurrent callers serialize; a deleted
//     conversation gets no turn, and its settled armed cards are dropped;
//   - the settled armed cards of anyone who can no longer take part in the
//     conversation are dropped (dropUnreachableApprovalResumesTx): a resume
//     runs as the person who staged its cards;
//   - if any other approval of the conversation is still pending (preview
//     cards excepted: they are display-only and never expire) or still
//     executing, nothing changes and Outstanding names them;
//   - otherwise the armed settled cards are claimed. Over the hourly cap, or
//     with the queue full, they are marked skipped and a notice is appended to
//     the conversation instead; else one 'resume' queue row is inserted, keyed
//     by the first claimed card's id, so even a replay of this call could not
//     insert a second one.
func (s *Store) ClaimApprovalResume(ctx context.Context, req ApprovalResumeRequest) (ApprovalResumeResult, error) {
	var out ApprovalResumeResult
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()

	var owner string
	err = tx.QueryRowContext(ctx,
		`SELECT user_email FROM conversations WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`,
		req.ConversationID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		// Deleted (or never existed): never resume it. The settled armed cards
		// are dropped so nothing revisits them; a still-pending one stays armed
		// and is dropped the same way once it settles.
		if _, err := tx.ExecContext(ctx,
			`UPDATE approvals SET resume_state = 'dropped'
			  WHERE conversation_id = $1 AND resume_state = 'armed' AND status <> 'pending'`,
			req.ConversationID); err != nil {
			return out, err
		}
		out.Skipped = ApprovalResumeSkipConversationGone
		return out, tx.Commit()
	}
	if err != nil {
		return out, err
	}
	out.Owner = owner

	if err := s.dropUnreachableApprovalResumesTx(ctx, tx, req.ConversationID, owner); err != nil {
		return out, err
	}
	resumeUser, outstanding, err := selectApprovalResumeUserTx(ctx, tx, req, owner)
	if err != nil {
		return out, err
	}
	if resumeUser == "" {
		out.Outstanding = outstanding
		return out, tx.Commit() // nothing claimed; only the drops above, if any
	}
	out.Owner = resumeUser

	rows, err := tx.QueryContext(ctx,
		`UPDATE approvals SET resume_state = 'claimed'
		  WHERE conversation_id = $1 AND resume_state = 'armed' AND status <> 'pending'
		    AND NOT (status = 'approved' AND is_err IS NULL AND result_text = $2)
		    AND LOWER(COALESCE(NULLIF(TRIM(user_email), ''), $3)) = LOWER($4)
		  RETURNING id, tool_name, status, COALESCE(result_text, ''), is_err, COALESCE(resolved_at, 0), created_at, admin_email, grants_apply`,
		req.ConversationID, ApprovalExecutingSentinel, owner, resumeUser)
	if err != nil {
		return out, err
	}
	type claimedRow struct {
		item       ApprovalResumeItem
		resolvedAt int64
		createdAt  int64
	}
	var claimed []claimedRow
	for rows.Next() {
		var (
			c          claimedRow
			status, rt string
			isErr      sql.NullBool
		)
		if err := rows.Scan(&c.item.ID, &c.item.ToolName, &status, &rt, &isErr, &c.resolvedAt, &c.createdAt, &c.item.AdminEmail, &c.item.GrantsApply); err != nil {
			_ = rows.Close()
			return out, err
		}
		c.item.Outcome = approvalResumeOutcome(status, rt, isErr)
		c.item.IsErr = status == "approved" && isErr.Valid && isErr.Bool
		claimed = append(claimed, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return out, err
	}
	_ = rows.Close()
	if len(claimed) == 0 {
		return out, tx.Commit() // nothing armed was settled; only the drops above, if any
	}
	sort.Slice(claimed, func(i, j int) bool {
		if claimed[i].resolvedAt != claimed[j].resolvedAt {
			return claimed[i].resolvedAt < claimed[j].resolvedAt
		}
		if claimed[i].createdAt != claimed[j].createdAt {
			return claimed[i].createdAt < claimed[j].createdAt
		}
		return claimed[i].item.ID < claimed[j].item.ID
	})
	ids := make([]string, len(claimed))
	allTimedOut := true
	for i, c := range claimed {
		out.Claimed = append(out.Claimed, c.item)
		ids[i] = c.item.ID
		if c.item.Outcome != ApprovalResumeOutcomeTimedOut {
			allTimedOut = false
		}
	}

	if allTimedOut {
		skip, err := timedOutResumeSkippedTx(ctx, tx, req.ConversationID, ids)
		if err != nil {
			return out, err
		}
		if skip {
			out.Skipped = ApprovalResumeSkipTimedOut
			if err := markApprovalResumeTx(ctx, tx, ids, ApprovalResumeSkipped); err != nil {
				return out, err
			}
			return out, tx.Commit()
		}
	}

	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM chat_input_queue
		  WHERE conversation_id = $1 AND mode = 'resume' AND created_at > $2`,
		req.ConversationID, now-3600).Scan(&out.RecentResumes); err != nil {
		return out, err
	}
	var pending int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM chat_input_queue WHERE conversation_id = $1 AND state = 'queued'`,
		req.ConversationID).Scan(&pending); err != nil {
		return out, err
	}
	switch {
	case req.MaxPerHour > 0 && out.RecentResumes >= req.MaxPerHour:
		out.Skipped = ApprovalResumeSkipRateLimited
	case req.MaxPending > 0 && pending >= req.MaxPending:
		out.Skipped = ApprovalResumeSkipQueueFull
	}
	if out.Skipped != "" {
		if err := markApprovalResumeTx(ctx, tx, ids, ApprovalResumeSkipped); err != nil {
			return out, err
		}
		note := ApprovalResumeSkippedNotice(out.Skipped, req.MaxPerHour)
		if err := s.appendNoticeTx(ctx, tx, req.ConversationID, NoticeApprovalResumeSkipped, note); err != nil {
			return out, err
		}
		return out, tx.Commit()
	}

	if err := supersedePendingModelSuggestionsTx(ctx, tx, req.ConversationID, now); err != nil {
		return out, err
	}

	row, _, err := s.insertInputTx(ctx, tx, InputQueueRow{
		ID: uuid.NewString(), ConversationID: req.ConversationID, UserEmail: resumeUser,
		ClientInputID: "approval-resume:" + ids[0],
		Message:       ApprovalResumeInputText(out.Claimed),
		Attachments:   "[]", Mode: InputModeResume, State: InputStateQueued,
		SenderEmail: resumeAdminEmail(out.Claimed), GrantsApply: resumeGrantsApply(out.Claimed),
	})
	if err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	out.Input = &row
	return out, nil
}

// selectApprovalResumeUserTx selects the earliest participant with settled
// armed approvals who has no outstanding pending/executing approvals of their
// own, or returns the blocking outstanding approval IDs when none can resume.
func selectApprovalResumeUserTx(ctx context.Context, tx *sql.Tx, req ApprovalResumeRequest, owner string) (string, []string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, COALESCE(NULLIF(TRIM(user_email), ''), $3) FROM approvals
		  WHERE conversation_id = $1
		    AND ((status = 'pending' AND tool_name NOT IN ('preview_email', 'suggest_advanced_model'))
		      OR (status = 'approved' AND is_err IS NULL AND result_text = $2))
		  ORDER BY created_at, id`,
		req.ConversationID, ApprovalExecutingSentinel, owner)
	if err != nil {
		return "", nil, err
	}
	outstandingByUser := make(map[string][]string)
	var allOutstanding []string
	for rows.Next() {
		var id, uEmail string
		if err := rows.Scan(&id, &uEmail); err != nil {
			_ = rows.Close()
			return "", nil, err
		}
		if req.IgnoreOutstanding != nil && req.IgnoreOutstanding(id) {
			continue
		}
		uKey := normalizeEmail(uEmail)
		outstandingByUser[uKey] = append(outstandingByUser[uKey], id)
		allOutstanding = append(allOutstanding, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", nil, err
	}
	_ = rows.Close()

	armedRows, err := tx.QueryContext(ctx,
		`SELECT COALESCE(NULLIF(TRIM(user_email), ''), $3)
		   FROM approvals
		  WHERE conversation_id = $1 AND resume_state = 'armed' AND status <> 'pending'
		    AND NOT (status = 'approved' AND is_err IS NULL AND result_text = $2)
		  ORDER BY COALESCE(resolved_at, 0), created_at, id`,
		req.ConversationID, ApprovalExecutingSentinel, owner)
	if err != nil {
		return "", nil, err
	}
	var (
		resumeUser     string
		blockedOut     []string
		seenBlockedUsr = make(map[string]bool)
		anyArmed       bool
	)
	for armedRows.Next() {
		var uEmail string
		if err := armedRows.Scan(&uEmail); err != nil {
			_ = armedRows.Close()
			return "", nil, err
		}
		anyArmed = true
		uKey := normalizeEmail(uEmail)
		if len(outstandingByUser[uKey]) == 0 {
			resumeUser = uEmail
			break
		}
		if !seenBlockedUsr[uKey] {
			seenBlockedUsr[uKey] = true
			blockedOut = append(blockedOut, outstandingByUser[uKey]...)
		}
	}
	if err := armedRows.Err(); err != nil {
		_ = armedRows.Close()
		return "", nil, err
	}
	_ = armedRows.Close()
	if resumeUser != "" {
		return resumeUser, nil, nil
	}
	if anyArmed {
		return "", blockedOut, nil
	}
	return "", allOutstanding, nil
}

// dropUnreachableApprovalResumesTx drops the settled armed cards of everyone
// who can no longer take part in the conversation, under the conversation row
// lock ClaimApprovalResume holds. A resume runs as the person who staged its
// cards, and someone removed from the chat, cut off by Multiplayer being
// turned off, or disabled is refused that turn at launch anyway; claiming
// their cards first would still count against the chat's hourly cap,
// supersede its model suggestions and notify them of a skip. Checking here,
// where the turn is decided, covers every way access is lost, not only the
// ones the chat server reconciles. The owner always may; a card with no user
// is the owner's, as the claim reads it. A card still pending keeps its
// arming: it is decided once it settles.
func (s *Store) dropUnreachableApprovalResumesTx(ctx context.Context, tx *sql.Tx, convID, owner string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT user_email FROM approvals
		  WHERE conversation_id = $1 AND resume_state = 'armed' AND status <> 'pending'
		    AND TRIM(user_email) <> ''`, convID)
	if err != nil {
		return err
	}
	var others []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			_ = rows.Close()
			return err
		}
		if normalizeEmail(email) != normalizeEmail(owner) {
			others = append(others, email)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(others) == 0 {
		return nil
	}

	var (
		c                = Conversation{ID: convID, UserEmail: owner}
		partRaw, exclRaw string
		sharedTeam       sql.NullString
		sharedTeamID     sql.NullInt64
		archivedAt       sql.NullInt64
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(multiplayer, FALSE), COALESCE(multiplayer_participants, '[]'), COALESCE(multiplayer_excluded, '[]'),
		        team_shared_with, team_shared_with_id, archived_at, COALESCE(lockdown, FALSE)
		   FROM conversations WHERE id = $1`, convID,
	).Scan(&c.Multiplayer, &partRaw, &exclRaw, &sharedTeam, &sharedTeamID, &archivedAt, &c.Lockdown); err != nil {
		return err
	}
	c.MultiplayerParticipants = scanEmailJSONArray(partRaw)
	c.MultiplayerExcluded = scanEmailJSONArray(exclRaw)
	if archivedAt.Valid {
		c.ArchivedAt = &archivedAt.Int64
	}
	for _, email := range others {
		// A lookup that fails in there reads as "cannot take part", but it
		// also aborts the transaction, so the drop below fails and nothing
		// commits.
		if s.canParticipateInMultiplayer(ctx, tx, email, &c, strings.TrimSpace(sharedTeam.String), sharedTeamID) {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE approvals SET resume_state = 'dropped'
			  WHERE conversation_id = $1 AND resume_state = 'armed' AND status <> 'pending' AND user_email = $2`,
			convID, email); err != nil {
			return err
		}
	}
	return nil
}

// timedOutResumeSkippedTx decides whether cards that all timed out start no
// resume turn: in a conversation with a schedule (its next run picks the work
// up), or when a resume turn staged them (stagedByResumeTurnsTx).
func timedOutResumeSkippedTx(ctx context.Context, tx *sql.Tx, convID string, ids []string) (bool, error) {
	var hasSchedule bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+chatSchedulesTable+` WHERE conversation_id = $1 AND status IN ('active', 'paused'))`,
		convID).Scan(&hasSchedule); err != nil {
		return false, err
	}
	if hasSchedule {
		return true, nil
	}
	return stagedByResumeTurnsTx(ctx, tx, ids)
}

// stagedByResumeTurnsTx reports whether a resume turn staged every given
// card (approvals.staged_by_resume, set when the card was armed). Such a card
// that then times out must not start another resume: nobody answered the
// first unattended turn's card, so a second turn would only stage it again and
// time out again, one paid turn per expiry until someone opens the chat.
func stagedByResumeTurnsTx(ctx context.Context, tx *sql.Tx, ids []string) (bool, error) {
	for _, id := range ids {
		var staged bool
		if err := tx.QueryRowContext(ctx,
			`SELECT staged_by_resume FROM approvals WHERE id = $1`, id).Scan(&staged); err != nil {
			return false, err
		}
		if !staged {
			return false, nil
		}
	}
	return true, nil
}

// approvalResumeOutcome names a settled card's outcome from its row.
func approvalResumeOutcome(status, resultText string, isErr sql.NullBool) string {
	switch {
	case status == "approved" && !isErr.Valid:
		return ApprovalResumeOutcomeUnknown
	case status == "approved":
		return ApprovalResumeOutcomeApproved
	case strings.HasPrefix(resultText, approvalTimedOutPrefix):
		return ApprovalResumeOutcomeTimedOut
	default:
		return ApprovalResumeOutcomeDeclined
	}
}

func markApprovalResumeTx(ctx context.Context, tx *sql.Tx, ids []string, state string) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE approvals SET resume_state = $1 WHERE id = $2`, state, id); err != nil {
			return err
		}
	}
	return nil
}

// appendNoticeTx writes one UI-only notice entry into the conversation.
func (s *Store) appendNoticeTx(ctx context.Context, tx *sql.Tx, convID, kind, text string) error {
	payload, err := json.Marshal(agent.NoticeContent{Kind: kind, Text: text})
	if err != nil {
		return err
	}
	_, err = s.appendHistoryTx(ctx, tx, convID, []agent.HistoryEntry{{Role: "system", Type: agent.EntryTypeNotice, Content: payload}})
	return err
}

// ApprovalResumeInputText is the synthetic, clearly labelled input of a
// resume turn. It names each settled card and its outcome, points the model at
// the results already in the conversation, and tells it not to retry what a
// person declined or let time out, nor what may have taken effect: only an
// action that failed (result=error) is one to fix and retry. The last sentence
// stands in every text, because an unknown outcome starts no turn itself, so
// one settled beside these cards is in the conversation but not in the list.
func ApprovalResumeInputText(items []ApprovalResumeItem) string {
	parts := make([]string, 0, len(items))
	hasErr, hasUnknown := false, false
	for _, it := range items {
		p := fmt.Sprintf("%s approval_id=%s outcome=%s", it.ToolName, it.ID, it.Outcome)
		if it.IsErr {
			p += " result=error"
			hasErr = true
		}
		hasUnknown = hasUnknown || it.Outcome == ApprovalResumeOutcomeUnknown
		parts = append(parts, p)
	}
	head, noun, pron := "[Approval resolved]", "result is", "it"
	if len(items) > 1 {
		head, noun, pron = "[Approvals resolved]", "results are", "them"
	}
	next := fmt.Sprintf("; continue the task: verify %s and carry on, or stop if nothing remains.", pron)
	if hasErr {
		next = "; one or more approved actions failed with an error (result=error). Diagnose the failure from the tool_result in the conversation history, fix the parameters or state, and retry only what failed or recover gracefully so the user's request completes."
	} else if hasUnknown {
		next = "; continue the task, or stop if nothing remains."
	}
	if hasUnknown {
		next += " An action with outcome=unknown may have taken effect: first look up whether it did, and tell the user what you found."
	}
	return fmt.Sprintf("%s %s. The %s in the conversation%s Do not retry a declined or timed-out action unless the user asks. Do not run an action whose outcome is unknown again unless a check shows it did not happen, or the user asks. (Written by fleet, not the user.)",
		head, strings.Join(parts, "; "), noun, next)
}

// ApprovalResumeSkippedNotice is the conversation note for a resume that was
// due but not started.
func ApprovalResumeSkippedNotice(reason string, maxPerHour int) string {
	switch reason {
	case ApprovalResumeSkipRateLimited:
		return fmt.Sprintf("Automatic continue skipped: this chat already continued on its own %d times in the last hour after approvals. Send a message to continue.", maxPerHour)
	case ApprovalResumeSkipQueueFull:
		return "Automatic continue skipped: this chat's message queue is full. Send a message once it drains to continue."
	default:
		return "Automatic continue skipped. Send a message to continue."
	}
}

// AppendApprovalResumeDroppedNotice writes the restart note into one
// conversation: the chat server's launch guard calls it for a 'resume' row the
// boot sweep missed.
func (s *Store) AppendApprovalResumeDroppedNotice(ctx context.Context, convID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.appendNoticeTx(ctx, tx, convID, NoticeApprovalResumeDropped, approvalResumeDroppedNotice); err != nil {
		return err
	}
	return tx.Commit()
}

// approvalResumeDroppedNotice is the conversation note boot recovery writes.
const approvalResumeDroppedNotice = "Automatic continue was not started because fleet restarted before it could run. Nothing was re-run. Send a message to continue."

// DropApprovalResumesAtBoot is the restart rule for resume after approval:
// a resume that was due but had not started when the process stopped is
// dropped, never started unattended by a restart (the same rule the input
// queue follows: boot recovery never auto-drains). In one transaction it marks
// every armed, settled card dropped, cancels every 'resume' queue row still
// queued (including one RecoverInputQueue just returned to the queue because
// its turn died before committing its input), and appends one notice to each
// affected conversation. Run it after RecoverStrandedApprovals and
// RecoverInputQueue. A card still pending stays armed: it settles in the new
// process and resumes normally. Returns the conversations noted.
func (s *Store) DropApprovalResumesAtBoot(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	convs := map[string]bool{}
	collect := func(q string, args ...any) error {
		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			convs[id] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		return rows.Close()
	}
	if err := collect(
		`UPDATE approvals SET resume_state = 'dropped'
		  WHERE resume_state = 'armed' AND status <> 'pending'
		    AND NOT (status = 'approved' AND is_err IS NULL AND result_text = $1)
		  RETURNING conversation_id`, ApprovalExecutingSentinel); err != nil {
		return 0, err
	}
	if err := collect(
		`UPDATE chat_input_queue SET state = 'cancelled', updated_at = $1
		  WHERE mode = 'resume' AND state = 'queued'
		  RETURNING conversation_id`, time.Now().Unix()); err != nil {
		return 0, err
	}
	ids := make([]string, 0, len(convs))
	for id := range convs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := s.appendNoticeTx(ctx, tx, id, NoticeApprovalResumeDropped, approvalResumeDroppedNotice); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit()
}
