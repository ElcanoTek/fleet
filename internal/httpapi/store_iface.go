package httpapi

import (
	"context"
	"database/sql"
	"time"

	"github.com/ElcanoTek/fleet/internal/accountdelete"
	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// chatStore is the persistence surface the HTTP layer depends on. The concrete
// *store.Store (Postgres) satisfies it; abstracting it as an interface lets the
// always-on tests drive the real /chat→RunTurn→persistence glue against an
// in-memory fake — provider-free AND DB-free, so `go test ./...` exercises the
// path by default rather than only under FLEET_TEST_DATABASE_URL (see issue #49).
//
// This mirrors the existing turnEngine (engine.go) and eventSinkPersister
// (turn_buffer.go) seams: the transport layer depends on interfaces, and
// cmd/fleet supplies the concrete Postgres-backed implementations. chatStore is a
// superset of eventSinkPersister so the same store value the server holds can be
// handed to turnBuffer.attachPersister.
type chatStore interface {
	// Conversations.
	CreateConversation(ctx context.Context, userEmail, title, persona, model string, lockdown bool) (*store.Conversation, error)
	// BranchConversation forks a conversation at a chosen message into a new
	// independent conversation that copies the parent's messages up to that point
	// (#454). Backs POST /conversations/{id}/branch.
	BranchConversation(ctx context.Context, userEmail, parentConvID string, branchPointMessageID int64, title string) (*store.Conversation, error)
	Get(ctx context.Context, userEmail, convID string) (*store.Conversation, error)
	// Labels (#258): ListFiltered backs the ?label= filter on GET /conversations.
	ListFiltered(ctx context.Context, userEmail string, f store.ListFilter) ([]store.Conversation, error)
	Delete(ctx context.Context, userEmail, convID string) error
	// The filter-based bulk deletes read their set first (the chats' work is
	// stopped before they go, conversation_removal.go), then delete those of
	// it that still match, returning the ids deleted.
	TemporaryConversationIDs(ctx context.Context, userEmail string) ([]string, error)
	DeleteAllUnpinned(ctx context.Context, userEmail string, ids []string) ([]string, error)
	// Bulk conversation operations (#279). DeleteByIDs hard-deletes (or, when
	// soft-delete is enabled, tombstones) the supplied IDs scoped by ownership;
	// a foreign or unknown ID returns store.ErrForeignConversation (→ 403) and
	// the whole operation is a no-op. OwnsConversations is that ownership
	// check on its own. BulkPatch applies additive mutations
	// (nil pointer = leave the field untouched) to the supplied IDs in a single
	// transaction with the same ownership pre-check.
	OwnsConversations(ctx context.Context, userEmail string, ids []string) (bool, error)
	OwnedConversationIDs(ctx context.Context, userEmail string, ids []string) ([]string, error)
	DeleteByIDs(ctx context.Context, userEmail string, ids []string) (int, error)
	MatchingConversationIDs(ctx context.Context, userEmail string, labels []string) ([]string, error)
	DeleteAllMatching(ctx context.Context, userEmail string, labels, ids []string) ([]string, error)
	BulkPatch(ctx context.Context, userEmail string, ids []string, pinned *bool, labels []string) (int, error)
	SetPinned(ctx context.Context, userEmail, convID string, pinned bool) error
	SetSharedPin(ctx context.Context, userEmail, convID string, pinned bool) error
	SharedPinned(ctx context.Context, userEmail, convID string) (bool, error)
	// SetArchived archives or unarchives a chat; an archive returns the
	// Autonomous auto-submits it cancelled (store.SetArchived).
	SetArchived(ctx context.Context, userEmail, convID string, archived bool) ([]store.UIAutoSubmit, error)
	// SetConversationProject re-files a conversation into a project ("" =
	// unfile); the handler validates membership first (#509 follow-up).
	SetConversationProject(ctx context.Context, userEmail, convID, projectID string) error
	SetConversationProjectIf(ctx context.Context, userEmail, convID, projectID, expected string) error
	SetModel(ctx context.Context, userEmail, convID, model string) error
	ListConversationsForModelUpdate(ctx context.Context, fromModel string, includeLockdown bool) ([]store.ConversationModelEntry, error)
	RolloutConversationModel(ctx context.Context, model, fromModel string, includeLockdown, notify bool) (store.ConversationModelRolloutResult, error)
	SetApprovalTimeout(ctx context.Context, userEmail, convID string, seconds *int) error
	SetAutoApprove(ctx context.Context, userEmail, convID string, enabled bool) error
	SetApprovalMode(ctx context.Context, userEmail, convID, mode string) error
	SetThinkingConfig(ctx context.Context, userEmail, convID string, cfg *store.ThinkingConfig) error
	SetOptionalMCPServers(ctx context.Context, userEmail, convID string, servers []string) error
	AutoApproveEnableMCPConnectors(ctx context.Context, req store.AutoApproveConnectorsRequest) (store.AutoApproveConnectorsResult, error)
	StageEnableMCPConnectorsApproval(ctx context.Context, userEmail, convID, toolName, toolCallID, argsJSON string, expiresAt int64, stagedByResume bool, buildArgs func(supersededArgsJSON []string) string) (*store.Approval, []string, error)
	SetConversationMCPAccounts(ctx context.Context, userEmail, convID string, accounts map[string]string) error
	// Per-user connector availability preferences (unified connector UX).
	SetConnectorPref(ctx context.Context, userEmail string, p store.ConnectorPref) error
	DeleteConnectorPref(ctx context.Context, userEmail, kind, connectorID string) error
	ListConnectorPrefs(ctx context.Context, userEmail string) (map[string]store.ConnectorPref, error)
	// User-authored Agent Skills (docs/SKILLS.md phase 2/3).
	CreateUserSkill(ctx context.Context, userEmail, name, description, body string) (*store.UserSkill, error)
	CreateUserSkillWithVisibility(ctx context.Context, userEmail, name, description, body, visibility string) (*store.UserSkill, error)
	CreateUserSkillProposal(ctx context.Context, userEmail, name, description, body string) (*store.UserSkill, error)
	UpdateUserSkill(ctx context.Context, userEmail, id, name, description, body, status string) (*store.UserSkill, error)
	UpdateUserSkillWithVisibility(ctx context.Context, userEmail, id, name, description, body, status, visibility string) (*store.UserSkill, error)
	ListUserSkills(ctx context.Context, userEmail string) ([]store.UserSkill, error)
	ListWorkspaceSharedUserSkills(ctx context.Context) ([]store.UserSkill, error)
	GetUserSkill(ctx context.Context, userEmail, id string) (*store.UserSkill, error)
	SetUserSkillEnabledForAll(ctx context.Context, userEmail, id string, on bool) (*store.UserSkill, error)
	ListEnabledForAllUserSkills(ctx context.Context) ([]store.UserSkill, error)
	DeleteUserSkill(ctx context.Context, userEmail, id string) error
	// User-authored personas (docs/USER-PERSONAS.md).
	ListUserPersonas(ctx context.Context, userEmail string) ([]store.UserPersona, error)
	GetUserPersonaByName(ctx context.Context, userEmail, name string) (*store.UserPersona, error)
	CreateUserPersona(ctx context.Context, userEmail string, in store.UserPersonaInput) (*store.UserPersona, error)
	UpdateUserPersona(ctx context.Context, userEmail, id string, in store.UserPersonaInput) (*store.UserPersona, error)
	ProposeUserPersona(ctx context.Context, userEmail string, in store.UserPersonaInput) (*store.UserPersona, error)
	ApproveUserPersona(ctx context.Context, userEmail, id string) (*store.UserPersona, error)
	DeleteUserPersona(ctx context.Context, userEmail, id string) error
	UserChatDigest(ctx context.Context, userEmail string, maxConversations, maxMessagesPerConversation, maxChars, maxTotalChars int) ([]store.ChatDigestConversation, error)
	// Read-only public sharing (#226): the owner issues/revokes a share token;
	// GetConversationByShareToken serves the unauthenticated /shared/{token} read.
	SetShareToken(ctx context.Context, ownerEmail, convID, token string, expiresAt *int64) error
	RevokeShareToken(ctx context.Context, ownerEmail, convID string) error
	GetConversationByShareToken(ctx context.Context, token string, now int64) (*store.SharedConversation, error)
	UpdateTitle(ctx context.Context, userEmail, convID, title string) error
	RenameTitle(ctx context.Context, userEmail, convID, title string) error
	SetPersona(ctx context.Context, userEmail, convID, persona string) error

	// Full-text search (#308): ranked title + message-content matches, scoped to
	// the user and paginated; returns (results, total, error).
	SearchConversations(ctx context.Context, userEmail, query string, limit, offset int) ([]store.SearchResult, int, error)

	// History + summaries.
	LoadHistory(ctx context.Context, convID string) ([]agent.HistoryEntry, error)
	// A windowed read of the history (docs/CHAT-HISTORY-WINDOW.md): a suffix
	// that begins where a turn opens, and the outline of what precedes it.
	LoadHistoryTail(ctx context.Context, convID string, limit int, beforeID int64) (store.HistoryWindow, error)
	LoadHistoryFrom(ctx context.Context, convID string, fromID int64) (store.HistoryWindow, error)
	LoadHistoryOutline(ctx context.Context, convID string, beforeID int64) ([]agent.HistoryEntry, error)
	// What a client that holds a transcript compares it with, to learn whether
	// the chat moved on elsewhere (GET /conversations/{id}/inflight).
	HistoryMark(ctx context.Context, convID string) (store.HistoryMark, error)
	ListOpenCards(ctx context.Context, userEmail, convID string) (store.OpenCards, error)
	AppendHistory(ctx context.Context, convID string, entries []agent.HistoryEntry) ([]int64, error)
	// Durable turn journal + gated canonical projection (#798).
	CommitUserMessage(ctx context.Context, convID, turnID string, entry agent.HistoryEntry) (int64, error)
	CommitTurnHistory(ctx context.Context, convID, turnID string, entries []agent.HistoryEntry) ([]int64, error)
	InsertTurnJournal(ctx context.Context, r store.TurnJournalRow) error
	// Conversation input queue + mid-turn steering (#785).
	EnqueueInput(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error)
	ClaimDirectInput(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error)
	ReleaseDirectInput(ctx context.Context, id string) error
	CancelInputKey(ctx context.Context, r store.InputQueueRow) (store.InputQueueRow, bool, error)
	CancelStoppedSteer(ctx context.Context, id string) (bool, error)
	CancelStoppedDrain(ctx context.Context, id, turnID string) (bool, error)
	MarkInputStopRequested(ctx context.Context, convID, clientID string) error
	CancelUnlaunchedInput(ctx context.Context, id string) (bool, error)
	SettleDirectInput(ctx context.Context, id, turnID string) error
	CountPendingInputs(ctx context.Context, convID string) (int, error)
	InputsAhead(ctx context.Context, id string) (ahead int, inLine bool, err error)
	ListQueuedInputs(ctx context.Context, userEmail, convID string) ([]store.InputQueueRow, error)
	ClaimNextQueuedInput(ctx context.Context, convID, turnID string) (*store.InputQueueRow, error)
	RefreshClaimedPatrolInput(ctx context.Context, row *store.InputQueueRow) error
	MarkInputInjected(ctx context.Context, id, turnID string) (bool, error)
	MarkInputTerminal(ctx context.Context, id, state string) error
	MarkClaimedInputTerminal(ctx context.Context, id, claimTurnID, state string) error
	CompleteInjectedInputs(ctx context.Context, turnID string) error
	StopInputsOf(ctx context.Context, userEmail, convID string, upTo int64) (int, error)
	AcceptedInputSeq() int64
	RemoveQueuedInput(ctx context.Context, userEmail, convID, id string) (bool, error)
	PromoteQueuedInput(ctx context.Context, userEmail, convID, id string) (bool, error)
	HoldInputsForBudget(ctx context.Context, row store.InputQueueRow, until int64) error
	BudgetHeldInputs(ctx context.Context) ([]store.BudgetHold, error)
	ExtendBudgetHold(ctx context.Context, userEmail string, until int64) error
	ReleaseBudgetHold(ctx context.Context, userEmail, convID string) (int, error)
	HasBudgetHeldInput(ctx context.Context, userEmail, convID string) (bool, error)
	BindInputTurn(ctx context.Context, id, turnID string) (bool, error)
	LookupInput(ctx context.Context, convID, clientID string) (*store.InputQueueRow, error)
	SentInputs(ctx context.Context, userEmail, convID string, clientIDs []string) (map[string]store.SentInput, error)
	LookupInputForUser(ctx context.Context, userEmail, clientID string) (*store.InputQueueRow, error)
	SettleTurnInputs(ctx context.Context, turnID, drainedID string) (requeued, cancelled int, err error)
	ReplaceSummary(ctx context.Context, userEmail, convID string, entry agent.HistoryEntry, snap store.SummarySnapshot) error
	TruncateAfter(ctx context.Context, userEmail, convID string, afterMessageID int64) error
	MaxMessageIDForRole(ctx context.Context, convID, role string) (int64, error)
	TruncateUserTurn(ctx context.Context, userEmail, convID string, userRowID int64, keepRow bool) error

	// Turn metrics + the incremental turn-event persistence the buffer uses
	// (the eventSinkPersister subset: CreateTurn / InsertTurnEvents / FinishTurn).
	RecordTurn(ctx context.Context, m store.TurnMetric) error
	CreateTurn(ctx context.Context, turnID, convID string, startedAt int64) error
	InsertTurnEvents(ctx context.Context, events []store.TurnEvent) error
	FinishTurn(ctx context.Context, turnID string, status store.TurnStatus, finishedAt int64, lossy bool) error
	LoadTurnEvents(ctx context.Context, turnID string, afterEventID uint64) ([]store.TurnEvent, error)
	// GetTurnEventPage is the cursor-paginated read path over a whole
	// conversation's turn events (#189). See store.GetTurnEventPage for the
	// cursor/direction contract.
	GetTurnEventPage(ctx context.Context, conversationID string, cursor int64, limit int, asc bool) ([]store.TurnEvent, int64, error)
	// LookupTurnInConversation folds conversation scope into the query
	// (#1112) so the stream DB-fallback cannot leak another conversation's
	// turn events if the handler's equality check is ever dropped.
	LookupTurnInConversation(ctx context.Context, turnID, conversationID string) (*store.TurnRecord, error)
	// LookupTurnOutcome is LookupTurnInConversation plus the two facts a
	// client cannot derive from a transcript: the frame that sealed the turn,
	// and whether its user entry has been committed (#1593).
	LookupTurnOutcome(ctx context.Context, turnID, conversationID string) (*store.TurnOutcomeRecord, error)

	// Tool-call audit ledger (#224): one row per tool invocation, written from
	// the post-turn persistence path and read by GET /conversations/{id}/audit.
	RecordToolCalls(ctx context.Context, entries []store.ToolCallEntry) error
	RecordEscalationEvent(ctx context.Context, e store.EscalationEvent) error
	ListToolCalls(ctx context.Context, conversationID, toolFilter string, fromUnix int64, limit int) ([]store.ToolCallEntry, error)

	// Projects / Spaces (#509).
	CreateProject(ctx context.Context, p *store.Project) (*store.Project, error)
	GetProject(ctx context.Context, id string) (*store.Project, error)
	ListProjectsForUser(ctx context.Context, email, teamID string) ([]store.Project, error)
	UpdateProject(ctx context.Context, ownerEmail, id string, patch store.ProjectPatch) (*store.Project, error)
	DeleteProject(ctx context.Context, ownerEmail, id string) error
	CreateProjectConversation(ctx context.Context, userEmail, title, persona, model string, lockdown bool, projectID string, mcpServers []string) (*store.Conversation, error)
	CreateProjectMemory(ctx context.Context, projectID, creatorEmail, content, kind string) (*store.Memory, error)
	ListProjectMemories(ctx context.Context, projectID string) ([]store.Memory, error)
	DeleteProjectMemory(ctx context.Context, projectID, memoryID, actor string) error
	ListProjectConversationIDs(ctx context.Context, projectID string) ([]string, error)
	// ListProjectConversationsForUser is the project home's chat list —
	// the CALLER'S OWN conversations only (chats stay private to their
	// creators even inside a shared project).
	ListProjectConversationsForUser(ctx context.Context, userEmail, projectID string) ([]store.Conversation, error)
	// ListProjectConversationPreviews is the home's 1–2 line chat history:
	// last text-message snippet per conversation, same caller scoping.
	ListProjectConversationPreviews(ctx context.Context, userEmail, projectID string) (map[string]string, error)
	// Team learnings (the project's shared memory, as users see it):
	// GetProjectMemory backs the "writer or project owner" permission check,
	// UpdateProjectMemory the pin/edit/retire actions, and
	// MoveMemoryToProject the promotion of a personal memory (ADR-0057).
	GetProjectMemory(ctx context.Context, projectID, memoryID string) (*store.Memory, error)
	UpdateProjectMemory(ctx context.Context, projectID, memoryID, actor string, patch store.MemoryPatch) (*store.Memory, error)
	MoveMemoryToProject(ctx context.Context, userEmail, memoryID, projectID string) (*store.Memory, error)
	// AcceptMemoryProposalIntoProject resolves a pending memory proposal into
	// the project's shared memory instead of the caller's personal memory.
	AcceptMemoryProposalIntoProject(ctx context.Context, userEmail, memoryID, projectID string) (*store.Memory, error)
	// ListProjectTeamConversations is the project home's Team section: the
	// team-shared chats OTHER members contributed to this project.
	ListProjectTeamConversations(ctx context.Context, callerEmail, projectID string) ([]store.Conversation, error)
	// ProjectImpact is what the project's destructive edits cost: what a
	// delete destroys, and how many teammates' chats unticking "Share with my
	// team" unfiles. Both confirms state the numbers before an owner answers.
	ProjectImpact(ctx context.Context, projectID string) (store.ProjectImpact, error)
	// TransferProjectOwnership hands a project to another member — the fix for
	// "the owner left", which used to freeze the definition and destroy the
	// project with the account (ADR-0057). ProjectMemberEmails is the picker.
	TransferProjectOwnership(ctx context.Context, projectID, newOwnerEmail, actingOwner string) (*store.Project, error)
	ProjectMemberEmails(ctx context.Context, projectID string) ([]string, error)
	// TransferConversation hands a chat to another person: it arrives
	// private, on Manual approval, with the previous owner's patrols moved
	// and paused (docs/CHAT-TRANSFER.md).
	TransferConversation(ctx context.Context, ownerEmail, convID, toEmail string) (*store.ConversationTransfer, error)
	// GetConversationOwnerAndMultiplayer reads a conversation by id with no
	// access check; the caller gates it.
	GetConversationOwnerAndMultiplayer(ctx context.Context, convID string) (*store.Conversation, error)

	// Memories + memory proposals.
	ListMemories(ctx context.Context, userEmail string) ([]store.Memory, error)
	GetMemory(ctx context.Context, userEmail, id string) (*store.Memory, error)
	CreateMemory(ctx context.Context, userEmail, content, source, kind string, opts ...store.MemoryOption) (*store.Memory, error)
	UpdateMemory(ctx context.Context, userEmail, id string, patch store.MemoryPatch) (*store.Memory, error)
	DeleteMemory(ctx context.Context, userEmail, id string) error
	CreateMemoryProposal(ctx context.Context, userEmail, conversationID string, p store.MemoryProposalParams) (*store.Memory, error)
	AcceptMemoryProposal(ctx context.Context, userEmail, id string, opts ...store.MemoryOption) (*store.Memory, string, error)
	ListPendingMemoryProposalsForConversation(ctx context.Context, userEmail, conversationID string) ([]store.Memory, error)
	// The proposals the user answered "Don't save" to (docs/MEMORY.md).
	ListMemoryDismissals(ctx context.Context, userEmail string, limit int) ([]string, error)
	CountMemoryDismissals(ctx context.Context, userEmail, conversationID string) (int, error)
	CreateAutoMemory(ctx context.Context, userEmail, conversationID, content, kind string, opts ...store.MemoryOption) (*store.Memory, error)
	UndoAutoMemory(ctx context.Context, userEmail, id string) error
	// Personal memories in shared chats (ADR-0129).
	SetMemoriesTeamChats(ctx context.Context, userEmail string, ids []string, allowed bool) (int, error)
	ChatAudienceFor(ctx context.Context, convID, sender string) (store.ChatAudience, error)
	MarkOutsideInput(ctx context.Context, convID string) error
	DismissMemoryProposals(ctx context.Context, userEmail string, ids []string) (int, error)
	ApplyMemoryConsolidation(ctx context.Context, userEmail string, actions []store.MemoryConsolidationAction) (store.MemoryConsolidationResult, error)
	GetUserMemoryPrefs(ctx context.Context, userEmail string) (store.UserMemoryPrefs, error)
	SetUserMemoryPrefs(ctx context.Context, userEmail string, patch store.UserMemoryPrefsPatch) (store.UserMemoryPrefs, error)

	// Approvals.
	CreateApproval(ctx context.Context, convID, userEmail, toolName, toolCallID, argsJSON string, expiresAt int64, seat store.ApprovalSeat) (*store.Approval, error)
	// CreateApprovalForAdmin is CreateApproval for a turn carrying out an
	// administrator's message (ADR-0115): the card records the administrator,
	// so the resume its settlement starts stays in Manual approvals.
	CreateApprovalForAdmin(ctx context.Context, convID, userEmail, adminEmail, toolName, toolCallID, argsJSON string, expiresAt int64, seat store.ApprovalSeat) (*store.Approval, error)
	// SetApprovalCard attaches a describer's readable card to a still-pending
	// approval (docs/APPROVAL-CARD-DESCRIBERS.md); false = no pending row.
	SetApprovalCard(ctx context.Context, userEmail, approvalID, cardJSON string) (bool, error)
	// SetApprovalNarrowableArg freezes, at staging, the argument a person may
	// narrow on a still-pending card (docs/APPROVAL-NARROWING.md).
	SetApprovalNarrowableArg(ctx context.Context, userEmail, approvalID, arg string) (bool, error)
	// SetApprovalEmailEditable freezes, at staging, what a person may edit on
	// an email card (docs/APPROVAL-EMAIL-EDIT.md).
	SetApprovalEmailEditable(ctx context.Context, userEmail, approvalID, editableJSON string) (bool, error)
	// SetApprovalGroup records the approval group a still-pending card joined
	// at staging (docs/GROUPED-APPROVALS.md); false when the row is no longer
	// pending.
	SetApprovalGroup(ctx context.Context, userEmail, approvalID, groupID string) (bool, error)
	// SetApprovalProgress records the latest progress of an approved call that
	// is still executing (docs/APPROVAL-PROGRESS.md); false once it is not.
	SetApprovalProgress(ctx context.Context, userEmail, approvalID, progressJSON string) (bool, error)
	// SetApprovalResultCard stores, once, the outcome card the call's own
	// result carried (docs/APPROVAL-RESULT-CARDS.md): on an approved call
	// still executing, or on a notify-mode record. False when nothing changed.
	SetApprovalResultCard(ctx context.Context, userEmail, approvalID, cardJSON string) (bool, error)
	// ResolveApprovalAsRunningRecord resolves a pending row as a notify-mode
	// record or Autonomous receipt whose call is about to run: approved, its
	// text saying it is running without asking, its outcome not recorded
	// until the call's result or refusal settles it (the four writes below).
	ResolveApprovalAsRunningRecord(ctx context.Context, userEmail, approvalID, resultText string) error
	// SetApprovalRecordRefused rewrites such a running record whose call was
	// refused before it ran: the refusal becomes its failed outcome, and the
	// row stays a record. False when the row is no longer a running record.
	SetApprovalRecordRefused(ctx context.Context, userEmail, approvalID, refusal string) (bool, error)
	// SetApprovalRecordRan settles such a running record whose call ran and
	// succeeded: its text says it ran, and its outcome is a success. It
	// returns the new text; false when the row is no longer a running record.
	SetApprovalRecordRan(ctx context.Context, userEmail, approvalID string) (string, bool, error)
	// SetApprovalRecordFailed settles such a running record whose call ran and
	// failed: its text says it ran, and its outcome is a failure. It returns
	// the new text; false when the row is no longer a running record.
	SetApprovalRecordFailed(ctx context.Context, userEmail, approvalID string) (string, bool, error)
	// SetApprovalRecordOutcomeUnknown settles such a running record whose call
	// ran and returned an outcome that leaves open whether it took effect: its
	// outcome is not recorded, and its text says the outcome is unknown. It
	// returns the new text; false when the row is no longer a running record.
	SetApprovalRecordOutcomeUnknown(ctx context.Context, userEmail, approvalID string) (string, bool, error)
	GetApproval(ctx context.Context, userEmail, approvalID string) (*store.Approval, error)
	ClaimApproval(ctx context.Context, userEmail, approvalID, newStatus, resultText string) (bool, error)
	// ClaimApprovalNarrowed approves a pending card the person narrowed,
	// writing what they approved in the same claim
	// (docs/APPROVAL-NARROWING.md).
	ClaimApprovalNarrowed(ctx context.Context, userEmail, approvalID, resultText, narrowedJSON string) (bool, error)
	// ClaimApprovalPrivate approves a pending outbound email card, writing
	// the person's Private choice in the same claim.
	ClaimApprovalPrivate(ctx context.Context, userEmail, approvalID, resultText string, private bool) (bool, error)
	// ClaimApprovalEmailEdited approves a pending outbound email card the
	// person edited, writing the edits and their Private choice (nil = none
	// made) in the same claim (docs/APPROVAL-EMAIL-EDIT.md).
	ClaimApprovalEmailEdited(ctx context.Context, userEmail, approvalID, resultText, emailEditJSON string, private *bool) (bool, error)
	// Email grants (docs/EMAIL-GRANTS.md): approve an email card and allow its
	// recipients in one write, let a covered email go with its receipt, note
	// on a card why one did not, and the person's own list.
	ClaimApprovalWithEmailGrant(ctx context.Context, userEmail, approvalID, resultText, emailEditJSON string, private *bool, choice store.EmailGrantChoice) (bool, error)
	EmailGrantsCover(ctx context.Context, in store.EmailGrantSend) (bool, error)
	ClaimEmailGrantSend(ctx context.Context, in store.EmailGrantSend) (*store.Approval, string, error)
	SetApprovalEmailGrantHeld(ctx context.Context, userEmail, approvalID, held string) (bool, error)
	ListEmailGrants(ctx context.Context, userEmail string) ([]store.EmailGrant, error)
	RemoveEmailGrant(ctx context.Context, userEmail, id string) (*store.EmailGrant, error)
	// MarkApprovalStopRequested records, once, that the person pressed Stop
	// on a still-executing call (docs/APPROVAL-STOP.md).
	MarkApprovalStopRequested(ctx context.Context, userEmail, approvalID string) (bool, error)
	// ClaimApprovalAndSetModel is the suggest_advanced_model resolution: the
	// approved claim and the conversation's model pin in one transaction, so a
	// failed pin leaves the approval pending (retryable) rather than resolved
	// with a result_text that lies.
	ClaimApprovalAndSetModel(ctx context.Context, userEmail, approvalID, resultText, convID, model string) (bool, error)
	// ClaimExpiredApproval is the sweep-only counterpart: it claims a
	// pending row whose expires_at has already passed. User-facing
	// ClaimApproval refuses those rows so default-deny is authoritative
	// at click time (#1109), not whenever the next sweep tick runs.
	ClaimExpiredApproval(ctx context.Context, userEmail, approvalID, newStatus, resultText string) (bool, error)
	ResolveApproval(ctx context.Context, userEmail, approvalID, newStatus, resultText string) error
	SetApprovalResult(ctx context.Context, userEmail, approvalID, resultText string, isErr bool) error
	// SetApprovalOutcomeUnknown records an approved call that may have taken
	// effect: neither a success nor a failure (approval_outcome.go).
	SetApprovalOutcomeUnknown(ctx context.Context, userEmail, approvalID, resultText string) error
	ListPendingApprovals(ctx context.Context, userEmail, convID string) ([]store.Approval, error)
	// ListResolvedApprovals re-hydrates resolved cards on reload so the
	// transcript keeps the same shape it had live — including notify-mode
	// "ran without asking" records, whose undo hint would otherwise exist
	// only on the SSE stream nobody was watching (#1153's record contract).
	ListResolvedApprovals(ctx context.Context, userEmail, convID string) ([]store.Approval, error)
	// ListConversationResolvedApprovals is every participant's settled cards,
	// for a patrol run's carry-forward record (patrol_sleep.go).
	ListConversationResolvedApprovals(ctx context.Context, convID string) ([]store.Approval, error)
	// LoadConversationJournal reads what a chat's turns dispatched and got back
	// since a time, for a patrol run's carry-forward record (patrol_sleep.go).
	LoadConversationJournal(ctx context.Context, convID string, since time.Time) ([]store.TurnJournalRow, error)
	ListExecutingApprovals(ctx context.Context, userEmail, convID, sentinel string) ([]store.Approval, error)
	// ListExpiredApprovals + ClaimExpiredApproval back the server-side
	// expiry sweep (#225): pending approvals past their expires_at
	// deadline are auto-denied for notification/audit. The claim-time
	// check on ClaimApproval is what makes the deny authoritative.
	ListExpiredApprovals(ctx context.Context, now int64) ([]store.Approval, error)
	LatestApprovalByTool(ctx context.Context, convID, toolName string) (*store.Approval, error)
	// SuggestionDismissals is what the user already said no to, for the gate on
	// model-switch cards fleet stages itself (docs/CHAT-ESCALATION.md).
	SuggestionDismissals(ctx context.Context, userEmail, convID string, now time.Time, window time.Duration) (store.SuggestionDismissals, error)
	SupersedePendingApprovals(ctx context.Context, userEmail, convID, toolName string, keepIDs ...string) ([]string, error)
	// Resume after approval (docs/RESUME-AFTER-APPROVAL.md): arm a staged
	// card of an opted-in tool, and claim the settled armed cards of a
	// conversation into one resume queue row (or a recorded skip), atomically.
	ArmApprovalResume(ctx context.Context, userEmail, approvalID string, stagedByResume, grantsApply bool) (bool, error)
	EndGrantsOfWaitingCards(ctx context.Context, userEmail, convID string) error
	ClaimApprovalResume(ctx context.Context, req store.ApprovalResumeRequest) (store.ApprovalResumeResult, error)
	AppendApprovalResumeDroppedNotice(ctx context.Context, convID string) error
	HasArmedApprovals(ctx context.Context, convID string) (bool, error)
	CountUserMessagesAfterTimestamp(ctx context.Context, convID string, ts int64) (int64, error)
	CountUserMessagesAfterResolution(ctx context.Context, convID, callID string, resolvedAt int64) (int64, error)

	// Browser Web Push subscriptions (#292): the POST /push/subscribe upsert,
	// the owner-scoped DELETE /push/unsubscribe, and the owner-scoped
	// POST /push/status read. (The send path reads subscriptions through
	// internal/webpush's own store seam, not this one.)
	UpsertPushSubscription(ctx context.Context, userEmail, endpoint, keysAuth, keysP256dh string) error
	DeleteUserPushSubscription(ctx context.Context, userEmail, endpoint string) error
	HasUserPushSubscription(ctx context.Context, userEmail, endpoint string) (bool, error)
	// RenewPushSubscription is POST /push/renew: the owner-scoped move of a
	// row to the browser's new subscription after a VAPID key rotation.
	RenewPushSubscription(ctx context.Context, userEmail, oldEndpoint, endpoint, keysAuth, keysP256dh string) (bool, error)

	// Health summary (#301): DB liveness + pool snapshot + chat-side LLM spend.
	Ping(ctx context.Context) error
	PoolStats() sql.DBStats
	LLMUsageSince(ctx context.Context, since int64) (calls int64, costUSD float64, err error)

	// Users (auth gate) + admin stats + sweeps.
	// GetUser returns the full record (role + team) used by membershipMiddleware
	// to admit AND enrich a request with the caller's role/team (#237).
	GetUser(ctx context.Context, email string) (*store.User, error)
	// SessionEpoch backs GET /auth/session-epoch: the value the web tier
	// stamps into a session cookie it is about to mint.
	SessionEpoch(ctx context.Context, email string) (string, error)
	// ListUsers + SetUserRoleTeam back the admin Users tab (#237): list every
	// provisioned account, and PATCH a single account's role/team.
	ListUsers(ctx context.Context) ([]store.User, error)
	SetUserRoleTeam(ctx context.Context, email string, role, teamID *string) (*store.User, error)
	SetUserAccess(ctx context.Context, email string, role, teamID, opsGrant *string) (*store.User, error)
	// SetOwnTeam is the member-facing team write (#1157): the caller sets its
	// OWN team_id. Creating a team and leaving one are self-serve; joining a
	// team that already has members is refused with store.ErrTeamExists unless
	// allowExisting (admins). See internal/httpapi/me.go.
	SetOwnTeam(ctx context.Context, email, teamID string, allowExisting bool) (*store.User, error)
	RenameTeam(ctx context.Context, from, to string) (usersUpdated, projectsUpdated int64, err error)
	// CreateUser/UpdatePassword and the deletion below complete the admin
	// Users tab CRUD so user management no longer requires CLI access to the
	// box (`fleet admin add` / `fleet chat user ...` stay the scriptable
	// equivalents).
	CreateUser(ctx context.Context, email, plainPassword string) (*store.User, error)
	// accountdelete.Store (DeleteUser) is here only to be handed to
	// accountdelete.Delete, which every account deletion goes through; no
	// handler calls it directly (TestEveryAccountDeletionGoesThroughDelete).
	accountdelete.Store
	UpdatePassword(ctx context.Context, email, plainPassword string) error
	CountUsers(ctx context.Context) (int, error)
	VerifyUser(ctx context.Context, email, plainPassword string) error
	// Team-scoped, opt-in conversation sharing (#237). ListTeamConversations
	// returns the conversations members have shared WITH THE CALLER'S TEAM —
	// the audience each owner named, not whoever's team they are in now
	// (migration 054) — read-only; SetConversationTeamVisibleWithOptions flips the
	// owner's opt-in and reports the state it stored.
	ListTeamConversations(ctx context.Context, callerEmail string) ([]store.Conversation, error)
	// GetTeamVisibleConversation is the per-conversation half of that read:
	// the read-only transcript a teammate opens from the project home. nil =
	// not readable, indistinguishable from "no such chat".
	GetTeamVisibleConversation(ctx context.Context, callerEmail, convID string) (*store.TeamSharedConversation, error)
	// GetTeamVisibleConversationMeta is the same gate and row without the
	// transcript (the branch and the team-files gate, which never need it).
	GetTeamVisibleConversationMeta(ctx context.Context, callerEmail, convID string) (*store.TeamSharedConversation, error)
	// CanTeamRead is the same gate as a yes/no, no row and no history: the
	// branch copy re-checks it before each file.
	CanTeamRead(ctx context.Context, callerEmail, convID string) (bool, error)
	// LoadDiscoveryHistory is output discovery's narrow, budget-bounded,
	// newest-first history read (see the store doc). Callers have already
	// passed an ownership or team-read gate.
	LoadDiscoveryHistory(ctx context.Context, convID string, throughID, maxBytes int64, more func(agent.HistoryEntry) bool) ([]agent.HistoryEntry, error)
	// TeamViewVersion is team-view's cheap ETag read: same gate, no history
	// load. "" = not readable (the handler answers 404, never 304).
	TeamViewVersion(ctx context.Context, callerEmail, convID string) (string, error)
	// LeaveTeamImpact is what leaving the team costs — quoted in the confirm.
	LeaveTeamImpact(ctx context.Context, email, teamID string) (store.LeaveTeamImpact, error)
	SetConversationTeamVisibleWithOptions(ctx context.Context, ownerEmail, convID string, visible, allowUnfiled bool) (bool, error)
	// Multiplayer conversation sharing (migration 092): live multi-user team
	// chats where participants can send messages directly using their own
	// identity, credentials, and MCP seats.
	SetConversationMultiplayer(ctx context.Context, ownerEmail, convID string, multiplayer bool, participants, excluded []string) (*store.Conversation, error)
	UpdateConversationMultiplayerAccess(ctx context.Context, ownerEmail, convID string, addEmails, removeEmails []string) (*store.Conversation, error)
	GetMultiplayerConversation(ctx context.Context, callerEmail, convID string) (*store.Conversation, error)
	ListMultiplayerRoster(ctx context.Context, callerEmail, convID string) ([]string, error)
	ListSharedAndMultiplayerConversations(ctx context.Context, callerEmail string) ([]store.Conversation, error)
	// SharedOrMultiplayerConversation: convID as that list gives it to the
	// caller (the same query narrowed to the one chat), or nil.
	SharedOrMultiplayerConversation(ctx context.Context, callerEmail, convID string) (*store.Conversation, error)
	// Files in a team share (ADR-0079). Per-file share state is stored as
	// exclusions (default shared); a teammate branch records its origin and
	// the shared files copied into it; the team link resolves to a status
	// that reveals nothing beyond routing; per-person project UI state.
	ListOutputExclusions(ctx context.Context, convID string) (map[string]bool, error)
	SetOutputShared(ctx context.Context, ownerEmail, convID, path string, shared bool) error
	ApplyOutputChecklist(ctx context.Context, ownerEmail, convID string, listed, unshared []string) error
	RecordBranchOrigin(ctx context.Context, branchConvID string, o store.BranchOrigin) error
	GetBranchOrigin(ctx context.Context, ownerEmail, convID string) (*store.BranchOrigin, error)
	BranchOriginsFor(ctx context.Context, convIDs []string) (map[string]*store.BranchOrigin, error)
	PendingBranchFilesAnnouncement(ctx context.Context, convID string) (*store.BranchOrigin, error)
	ViewerBranches(ctx context.Context, viewerEmail string, sourceIDs []string) (map[string]store.ViewerBranch, error)
	ResolveTeamLink(ctx context.Context, callerEmail, convID string) (store.TeamLink, error)
	GetProjectUserState(ctx context.Context, projectID, email string) (store.ProjectUserState, error)
	UpdateProjectUserState(ctx context.Context, projectID, email string, keptPersonal *bool, sourcesOpen map[string]bool) (store.ProjectUserState, error)
	MarkProjectSharedChat(ctx context.Context, convID, email string) error
	AdminStats(ctx context.Context) ([]store.AdminRow, error)
	// MigrationStatus reports applied vs pending migrations of the one
	// sequence (ADR-0107) for GET /admin/migrations (#256). Read-only.
	MigrationStatus(ctx context.Context) (migrations.Report, error)
	// Admin-managed LLM providers (migration 034): CRUD for /admin/llm-providers
	// plus the member-level names+models read for the model picker. Key VALUES
	// are write-only — no method here ever returns one.
	ListLLMProviders(ctx context.Context) ([]store.LLMProvider, error)
	// GetLLMProviderConfig decrypts ONE row's key for the host-side
	// test-connection probe — the result never serializes to HTTP.
	GetLLMProviderConfig(ctx context.Context, id string) (*store.LLMProviderConfig, error)
	CreateLLMProvider(ctx context.Context, in store.LLMProviderInput) (*store.LLMProvider, error)
	UpdateLLMProvider(ctx context.Context, id string, in store.LLMProviderInput) (*store.LLMProvider, error)
	DeleteLLMProvider(ctx context.Context, id string) error
	SweepExpired(ctx context.Context, ttl time.Duration, unpinnedCap int) (expired int, evicted int, err error)
	PurgeTerminalInputs(ctx context.Context, retention time.Duration) (int, error)
	// Webhook delivery idempotency (migration 098, docs/WEBHOOKS.md).
	ClaimWebhookDelivery(ctx context.Context, slug, deliveryKey string) (store.WebhookClaim, error)
	CreateWebhookConversation(ctx context.Context, slug, deliveryKey, token, userEmail, title, persona, model string, lockdown bool) (*store.Conversation, error)
	CommitWebhookUserMessage(ctx context.Context, slug, deliveryKey, token, convID, turnID string, entry agent.HistoryEntry) (int64, error)
	ReleaseWebhookDelivery(ctx context.Context, slug, deliveryKey, token string) error
	AbandonWebhookConversation(ctx context.Context, slug, deliveryKey, token, ownTurnID string) (completed bool, err error)
	DetachWebhookDelivery(ctx context.Context, slug, deliveryKey, token string) error
	SweepWebhookDeliveries(ctx context.Context, ttl time.Duration) (int, error)
	// SweepTurnEvents prunes the durable SSE ledger (turns + turn_events +
	// turn_journal via cascade) for turns terminal longer than ttl; a
	// non-positive ttl disables it. See store.SweepTurnEvents.
	SweepTurnEvents(ctx context.Context, ttl time.Duration) (int, error)
	AutoArchiveOlderThan(ctx context.Context, d time.Duration) (int, error)
	SweepOrphanWorkspaces(ctx context.Context, root string) (int, error)
	// The download record (ADR-0125): what download_url saved into a chat's
	// or a job's workspace folder, and the retention pass over it.
	DownloadLedger(scope string) tools.DownloadLedger
	SweepWorkspaceDownloads(ctx context.Context, workspaceRoot string, policy store.DownloadRetention) (store.DownloadSweepResult, error)
	// ReferencedUploads and UploadReferenced report which uploads a message of
	// a conversation that still exists refers to; the attachment cleanup keeps
	// those (store.AttachmentKeeper, migration 0211).
	ReferencedUploads(ctx context.Context) (map[string]struct{}, bool, error)
	UploadReferenced(ctx context.Context, path string) (bool, error)
	// MessageUploadsBackfillState is how far the record of earlier messages'
	// uploads has got; until it is complete no upload is removed.
	MessageUploadsBackfillState(ctx context.Context) (store.MessageUploadsBackfill, error)
	// Admin storage panel (disk visibility + reclaim).
	StorageConversationStats(ctx context.Context, cutoff time.Time) (store.StorageConversationStats, error)
	DeleteUnpinnedOlderThan(ctx context.Context, cutoff time.Time) (int, error)
	ConversationStorageMetaByIDs(ctx context.Context, ids []string) (map[string]store.ConversationStorageMeta, error)
	// Cross-chat shared file library (migration 053, docs/SHARED-FILES.md):
	// manifest CRUD for /shared-files plus the per-turn prompt block and the
	// staged-tree reconciler. Bytes never pass through the store.
	ListSharedFiles(ctx context.Context) ([]store.SharedFile, error)
	GetSharedFile(ctx context.Context, id string) (store.SharedFile, error)
	CreateSharedFile(ctx context.Context, f store.SharedFile) (store.SharedFile, error)
	SharedFilePathAvailable(ctx context.Context, folder, name string) error
	UpdateSharedFileMeta(ctx context.Context, id, name, folder, description string) (store.SharedFile, error)
	DeleteSharedFile(ctx context.Context, id string) (store.SharedFile, error)
	TotalSharedFileBytes(ctx context.Context) (int64, error)
	// Files chats write (migration 0205, ADR-0114): the shared_file_write
	// tool's row-locked write, and the text a chat-written row stages from.
	WriteChatSharedFile(ctx context.Context, w store.ChatSharedFileWrite) (store.ChatSharedFileWriteResult, error)
	SharedFileContent(ctx context.Context, id string) (content, sha string, ok bool, err error)
	StageChatSharedFileLocked(ctx context.Context, id string, stage func(f store.SharedFile, content string) error) error
	SharedFilePathOwnerLocked(ctx context.Context, folder, name string, fn func(owner *store.SharedFile) error) error
	WithSharedFilesNamespaceLock(ctx context.Context, fn func() error) error

	// In-chat patrols and timers: recurring cron patrols and one-shot timers
	// bound directly to a conversation. The rows are the scheduler's
	// (sched.chat_schedules, ADR-0104); the chat store edits their
	// definitions and delivers each fire the scheduler claims.
	CreateChatSchedule(ctx context.Context, in store.ChatScheduleInput) (*store.ChatSchedule, error)
	ListChatSchedules(ctx context.Context, userEmail, convID string, includeTerminal bool) ([]store.ChatSchedule, error)
	ListUserPatrols(ctx context.Context, userEmail string, limit, offset int) ([]store.UserPatrol, error)
	ListSharedPatrols(ctx context.Context, userEmail string, limit int) ([]store.UserPatrol, error)
	GetUserPatrol(ctx context.Context, userEmail, scheduleID string) (*store.UserPatrol, error)
	ListPatrolRuns(ctx context.Context, scheduleID string, limit int) ([]store.PatrolRun, error)
	// How a patrol run's turn ended, and its person's alerts
	// (docs/PATROL-ALERTS.md).
	StartPatrolRun(ctx context.Context, ref store.PatrolRunRef, turnID string, now time.Time) error
	FinishPatrolTurn(ctx context.Context, ref store.PatrolRunRef, turnID string, status store.TurnStatus, finishedAt int64, lossy bool, end store.PatrolTurnEnd) (*store.PatrolAlert, error)
	MarkPatrolAlertsSeen(ctx context.Context, userEmail string, scheduleIDs []string) (int, error)
	PatrolAlertsMuted(ctx context.Context, userEmail string) (bool, error)
	// The sidebar's "Ready" marks (docs/READY-REPLIES.md); times are unix ms.
	MarkReplyReady(ctx context.Context, userEmail, convID string, r store.ReadyReply) error
	ClearReplyReady(ctx context.Context, userEmail, convID string, throughMs int64) error
	ListReadyReplies(ctx context.Context, userEmail string) (map[string]store.ReadyReply, error)
	SetPatrolAlertsMuted(ctx context.Context, userEmail string, muted bool) error
	// The notification that a long reply finished (docs/PUSH-NOTIFICATIONS.md).
	ReplyAlertDue(ctx context.Context, userEmail, convID string, finishedAtMs int64) (bool, error)
	ReplyAlertsMuted(ctx context.Context, userEmail string) (bool, error)
	SetReplyAlertsMuted(ctx context.Context, userEmail string, muted bool) error
	ChatOrders(ctx context.Context, userEmail string) (map[string][]string, error)
	SetChatOrder(ctx context.Context, userEmail, scope string, ids []string) ([]string, error)
	// Saved left-rail layouts (migration 0202): the user's own and the
	// workspace default. The JSON is validated by internal/sidebar.
	SidebarLayout(ctx context.Context, userEmail string) ([]byte, error)
	SidebarLayoutRev(ctx context.Context, userEmail string) (int64, error)
	SidebarLayoutWithRev(ctx context.Context, userEmail string) ([]byte, int64, error)
	SetSidebarLayout(ctx context.Context, userEmail string, layout []byte, rev int64) (bool, error)
	DeleteSidebarLayout(ctx context.Context, userEmail string, rev int64) (bool, error)
	WorkspaceSidebarLayout(ctx context.Context) (store.WorkspaceSidebarLayout, error)
	SetWorkspaceSidebarLayout(ctx context.Context, layout []byte, updatedBy string) (store.WorkspaceSidebarLayout, error)
	DeleteWorkspaceSidebarLayout(ctx context.Context) error
	UpdateChatSchedule(ctx context.Context, userEmail, convID, scheduleID string, patch store.ChatSchedulePatch) (*store.ChatSchedule, error)
	CancelChatSchedule(ctx context.Context, userEmail, convID, scheduleID string) (*store.ChatSchedule, error)
	DeliverChatScheduleFire(ctx context.Context, fire models.ChatScheduleFire, maxPending int) (models.ChatScheduleDelivery, error)

	// Autonomous mode risk acceptance + 10-second show_ui auto-submit queue (migration 0201).
	GetAutonomousAcceptance(ctx context.Context, userEmail string) (int, bool, error)
	AcceptAutonomousPolicy(ctx context.Context, userEmail string, version int) error
	CreateUIAutoSubmit(ctx context.Context, row store.UIAutoSubmit) (store.UIAutoSubmit, error)
	ListActiveUIAutoSubmits(ctx context.Context, convID string) ([]store.UIAutoSubmit, error)
	PauseUIAutoSubmits(ctx context.Context, convID, callID string) ([]store.UIAutoSubmit, error)
	CancelPendingUIAutoSubmits(ctx context.Context, convID, callID string) ([]store.UIAutoSubmit, error)
	CancelActiveUIAutoSubmits(ctx context.Context, convID, callID string) ([]store.UIAutoSubmit, int, error)
	CancelConversationsQueuedWork(ctx context.Context, convIDs []string) ([]string, []store.UIAutoSubmit, error)
	SweepAndEnqueueDueUIAutoSubmits(ctx context.Context, nowMs int64, limit, maxPending int) ([]store.SweptUIAutoSubmit, error)
}

// Compile-time proof that the concrete Postgres store satisfies the interface —
// if a server call site needs a method not listed above, this fails to build.
var _ chatStore = (*store.Store)(nil)
