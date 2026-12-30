package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	trunc "github.com/ElcanoTek/fleet/internal/truncate"
)

// EventSink is the callback interface the HTTP layer implements to turn
// agent streaming events into SSE frames (and, independently, into SQLite
// rows on the `messages` table).
//
// Implementations MUST be safe for concurrent calls from fantasy's callback
// goroutines, and MUST NOT block on the network — buffer or drop inside.
type EventSink interface {
	Emit(event string, payload any)
}

// HistoryEntry is the compact shape we store for every message / event in
// a conversation. SQLite rows deserialize into this and then get replayed
// into fantasy.Message on the next turn.
type HistoryEntry struct {
	// ID is the persisted messages.id, populated on READ (LoadHistory) and
	// surfaced in the conversation GET so a client can name a specific message —
	// e.g. the branch point for conversation branching (#454). Omitted when zero:
	// the write path doesn't set it (messages.id is assigned by the DB).
	ID      int64           `json:"id,omitempty"`
	Role    string          `json:"role"`    // user|assistant|tool
	Type    string          `json:"type"`    // text|reasoning|tool_call|tool_result
	Content json.RawMessage `json:"content"` // shape depends on Type

	// InjectedContext is the server-derived suffix of a user text entry:
	// the attachment manifest, workspace inventory, shared file library
	// announcement, expanded context handles, skill note, connector hints.
	// Stored in its own column (migration 056) rather than inside Content
	// so the branch copy can leave it behind and the transcript can render
	// it outside the user's bubble. replayHistory recomposes it for the
	// model via ComposeUserMessage; see injected.go.
	//
	// `json:"-"` ON PURPOSE, and it is load-bearing. This struct is
	// marshaled straight into the PUBLIC share snapshot and the team-shared
	// read view, both of which deliberately expose "the transcript only".
	// A field that serialized by default would publish another user's
	// absolute attachment paths to every one of those readers the moment it
	// was populated. Handlers that legitimately need it (the owner's own
	// conversation GET, the live turn stream) opt in explicitly by naming
	// it in their own response shape.
	InjectedContext string `json:"-"`

	// CreatedAt is messages.created_at (Unix seconds), populated on READ. A
	// turn's user entry is written when the turn starts and the rest when it
	// ends, so this is when a message was sent and when a reply was finished.
	// `json:"-"` for the same reason as InjectedContext: the stored share
	// snapshot is this struct marshaled, and a response that wants the time
	// names it in its own shape (the conversation GET does, so the transcript
	// can show it).
	CreatedAt int64 `json:"-"`
}

// entryTypeToolCall is the HistoryEntry.Type for an assistant tool call. The
// other type strings appear at most twice and stay inline; this one is shared
// by the persist path and both replay switches.
const entryTypeToolCall = "tool_call"

// EntryTypeSummaryBoundary is a CONTENT-FREE stand-in for a compaction
// summary, for a reader who may not see the summary itself: a teammate's
// team view of a shared chat and the branch a teammate copies from it
// (ADR-0057). A summary starts a new rendered message in the owner's chat, so
// dropping it outright would merge the assistant replies on either side into
// one Markdown document — an unclosed fence before it would swallow a link
// after it, and the reader would see (and output discovery would parse) a
// different transcript than the owner. The boundary keeps the split and
// nothing else: its content is `{}`, it renders as nothing, and replay
// ignores it (unlike a summary it does NOT reset the model's context — the
// brancher's model never had the summary to continue from).
const EntryTypeSummaryBoundary = "summary_boundary"

// TextContent for Type=text (user + assistant). Images is set on the
// user-side text entry when the user attached image files alongside their
// message; replayHistory reads those files back into fantasy.FilePart on the
// next turn so vision-capable models keep seeing them as conversation
// context. Older entries without Images replay as plain text — the field is
// optional and backward-compatible.
type TextContent struct {
	Text   string         `json:"text"`
	Images []ImageRefMeta `json:"images,omitempty"`
	// Kind marks a user-role entry fleet wrote itself rather than the user
	// typed: InputKindApprovalResume for the input of a turn fleet started
	// after an approval card was settled. Empty (and omitted) for everything
	// else, so existing rows are unchanged. Replay ignores it: the model reads
	// the entry's labelled text like any user message.
	Kind string `json:"kind,omitempty"`
	// Steered is true when this user-role text entry was injected mid-turn via
	// SteerSource (#785) rather than committed as the turn-start prompt.
	Steered bool `json:"steered,omitempty"`
	// RuntimeToday is the UTC day ("YYYY-MM-DD") of the runtime_today note
	// (agentcore.RuntimeDateMessage) the model read directly after this
	// message. Replay regenerates the same note in the same place, so each
	// turn's request is a strict append of the last one and the provider
	// prompt cache keeps hitting across turns (docs/PROMPT-CACHE-CONTRACT.md,
	// #1026). Empty when no note was sent: on a turn whose history already
	// showed that day's (TurnStart is then set), and on rows written before
	// the field existed. Those replay with no note, as they were sent.
	RuntimeToday string `json:"runtime_today,omitempty"`
	// TurnStart marks a user message that opened its turn without a
	// runtime_today note. Replay otherwise reads a message with neither
	// Steered nor RuntimeToday as one of the steers written before Steered
	// existed. When the turn before it left no turn_summary, an approval
	// settled between the two would then count as settled during this turn,
	// and be put back after a compaction that had already summarized it.
	TurnStart bool `json:"turn_start,omitempty"`
	// SenderEmail is the email of the user who sent this user message in a
	// multiplayer conversation (migration 092). Empty (and omitted) for
	// standard single-owner conversations so existing rows and tests are
	// unchanged.
	SenderEmail string `json:"sender_email,omitempty"`
	// AdminEmail is the administrator who wrote an InputKindAdminMessage
	// entry (ADR-0115). It is deliberately NOT SenderEmail: the turn runs as
	// the chat's owner, and SenderEmail drives the per-participant privacy
	// filter, which would hide the turn's work from the owner.
	AdminEmail string `json:"admin_email,omitempty"`
	// Wake is set on a patrol's message when the wake rewrote the replayed
	// history ahead of it, and says how, so every later replay rewrites it the
	// same way (wake_replay.go). It holds no conversation content: this entry
	// is what every reader of a shared chat receives.
	Wake *WakeRecord `json:"wake,omitempty"`
}

// InputKindApprovalResume is TextContent.Kind / TurnInput.InputKind for the
// synthetic input of a turn fleet starts after an opted-in approval card is
// settled (agent_policy.critical_tool_resume, docs/RESUME-AFTER-APPROVAL.md).
const InputKindApprovalResume = "approval_resume"

// InputKindChatPatrol is TextContent.Kind / TurnInput.InputKind for the
// synthetic input of a turn fleet starts when an in-chat patrol or timer
// schedule fires (migration 086).
const InputKindChatPatrol = "chat_patrol"

// InputKindAdminMessage is TextContent.Kind / TurnInput.InputKind for a
// message an administrator sent into the chat with the admin tools
// (ADR-0115). The turn runs as the chat's owner; TextContent.AdminEmail
// names the administrator. Like the other fleet-started kinds it is an
// unattended turn: nobody is at the owner's keyboard.
const InputKindAdminMessage = "admin_message"

// EntryTypeNotice is a UI-only history entry fleet writes to tell the reader
// something happened that is not a turn, e.g. an automatic resume that was
// skipped or dropped, or a workspace model upgrade. Its content is
// NoticeContent; replay never sends it to the model.
const EntryTypeNotice = "notice"

// NoticeKindModelUpgraded marks a conversation-level model upgrade notice
// inserted when an operator rolls out a primary or fallback model upgrade.
const NoticeKindModelUpgraded = "model_upgraded"

// NoticeContent for Type=notice.
type NoticeContent struct {
	// Kind is a stable machine-readable class, e.g. "approval_resume_skipped"
	// or "model_upgraded".
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	FromModel string `json:"from_model,omitempty"`
	ToModel   string `json:"to_model,omitempty"`
}

// FormatModelUpgradeNotice builds a NoticeContent announcing that a
// conversation's pinned model was upgraded by an operator rollout.
func FormatModelUpgradeNotice(fromModel, toModel string) NoticeContent {
	from := strings.TrimSpace(fromModel)
	to := strings.TrimSpace(toModel)
	toLabel := agentcore.DisplayLabelForModel(to)
	text := fmt.Sprintf("Model upgraded to %s.", toLabel)
	if from != "" && !strings.EqualFold(from, to) {
		text = fmt.Sprintf("Model upgraded from %s to %s.", agentcore.DisplayLabelForModel(from), toLabel)
	}
	return NoticeContent{
		Kind:      NoticeKindModelUpgraded,
		Text:      text,
		FromModel: from,
		ToModel:   to,
	}
}

// ImageRefMeta is a pointer to an image file the user attached. Path is the
// absolute server-side path returned by /attachments and re-validated on the
// chat call; MediaType is the IANA type (e.g. image/png) we send to the
// model. We persist the path (not the bytes) because attachments are already
// on disk under the conversation's uploads token, and storing bytes inline
// would inflate the messages JSON for every reload.
type ImageRefMeta struct {
	Path      string `json:"path"`
	MediaType string `json:"media_type"`
	Name      string `json:"name,omitempty"`
}

// ImageAttachment is the per-turn input shape the HTTP layer hands to
// RunTurn. It carries enough metadata to both build the fantasy.FilePart we
// send to the model AND to persist a replayable history entry — the file
// itself stays on disk under the uploads token.
type ImageAttachment struct {
	Path      string
	MediaType string
	Name      string
}

// ReasoningContent for Type=reasoning.
type ReasoningContent struct {
	Text string `json:"text"`
}

// ToolCallContent for Type=tool_call.
type ToolCallContent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input string `json:"input"` // raw JSON string the model emitted
}

// ToolResultContent for Type=tool_result.
type ToolResultContent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Text  string `json:"text"`
	IsErr bool   `json:"is_err"`
	// Card is the validated spec (JSON text) of a show_ui card drawn by
	// reference to a tool result (from_result, docs/GENERATIVE-UI.md): the
	// web draws the card from it on reload. Display data only — replay never
	// sends it to the model. Omitted for every other result, so their rows
	// are unchanged.
	Card        string `json:"card,omitempty"`
	SenderEmail string `json:"sender_email,omitempty"`
	// NotRun marks the result of a call that was not run (agentcore
	// RunEntry.NotRun: its run had ended first; or, from crash recovery, a
	// call the journal shows never dispatched and the stream shows no answer
	// for). The web draws the call as not run rather than failed. Display
	// data only; omitted otherwise, so other rows are unchanged.
	NotRun bool `json:"not_run,omitempty"`
	// FleetNotes marks a result fleet appended its own lines to, for the
	// model (store.SplitFleetNotes): every surface a person reads shows Text
	// without them. Omitted otherwise, so other rows are unchanged.
	FleetNotes bool `json:"fleet_notes,omitempty"`
}

// SummaryContent for Type=summary. Inserted by the user-initiated
// "summarize and continue" action: the model is asked to condense the
// conversation up to that point into a single structured brief, and
// the resulting text is persisted as a summary entry. From then on,
// turn construction skips every message before the summary and
// replays the summary itself as a synthetic assistant message — the
// pre-summary turns remain in the DB and on screen (collapsed in the
// UI) but never re-enter the model's context. Replace semantics: a
// new summarize call deletes any prior summary on the conversation
// before inserting, so chained drift is avoided.
type SummaryContent struct {
	Text string `json:"text"`
	// Model is the OpenRouter slug that produced this summary —
	// stored so the UI can show "summarized by X" next to the banner
	// and so future audits can reason about quality differences.
	Model string `json:"model,omitempty"`
	// PromptTokens / CompletionTokens / CostUSD let the totals chip
	// fold the summarize cost into the conversation total without a
	// special case; the summarize call is otherwise invisible to the
	// turn metrics table.
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
}

// TurnSummaryContent for Type=turn_summary. Written once per assistant
// turn so the UI can show per-turn cost + tokens next to the message
// after a page reload.
//
// PromptTokens vs PromptTokensLastStep: PromptTokens is the SUM of
// per-step input tokens across every model call within this turn
// (load-bearing for cost — billing IS per-step input). For a tool-
// using turn with N steps, this can be many multiples of the actual
// conversation size. PromptTokensLastStep is the final step's input
// size — the right signal for "how full is the model's context
// window right now," which is what the UI's context indicator wants.
// Older conversations may omit the new field; the UI falls back to
// PromptTokens, with a defensive clamp so the indicator never shows
// the impossible "fraction > 1" that an accumulated sum can produce.
type TurnSummaryContent struct {
	CostUSD              float64 `json:"cost_usd"`
	PromptTokens         int     `json:"prompt_tokens"`
	PromptTokensLastStep int     `json:"prompt_tokens_last_step,omitempty"`
	CompletionTokens     int     `json:"completion_tokens"`
	CachedTokens         int     `json:"cached_tokens"`
	CacheCreationTokens  int     `json:"cache_creation_tokens"`
	// ReasoningTokens is the hidden-thinking subset of CompletionTokens;
	// omitted when none was reported.
	ReasoningTokens int  `json:"reasoning_tokens,omitempty"`
	DurationMs      int  `json:"duration_ms"`
	Cancelled       bool `json:"cancelled,omitempty"`
	// Failure is set when the turn ended on a provider failure after a tool
	// had already run (ADR-0035): the executed calls commit, and this is the
	// only durable record that the turn failed rather than finished. It
	// carries the turn.model_required card so a reload shows that card, not
	// "The assistant finished without a written reply."
	Failure *TurnFailure `json:"failure,omitempty"`
	// Model is the OpenRouter slug that drove this turn (e.g.
	// "anthropic/claude-sonnet-4.6"). Stored per-turn because the
	// per-chat model override can change mid-conversation, and a silent
	// switch is the single biggest cause of "why did my cache just die"
	// confusion.
	Model string `json:"model,omitempty"`
	// SwappedToFallback is true when the turn ended on a resilience fallback
	// model rather than the originally resolved primary model.
	SwappedToFallback bool `json:"swapped_to_fallback,omitempty"`
	// Compactions records any head/summary/tail context-window compactions
	// (proactive or reactive) that ran during this turn. replayHistory
	// applies them at this turn_summary boundary so subsequent turns send
	// the exact post-compaction prefix (preserving the prompt cache on the
	// compaction summary instead of reverting to the uncompacted history and
	// re-running the uncached summarizer on every turn).
	Compactions []agentcore.CompactionRecord `json:"compactions,omitempty"`
	// TokenRate is the measured size of this conversation's history on Model
	// over the plain estimate (agentcore.TokenCalibration), for the next
	// turn's first size check. 0 when it was not measured.
	TokenRate float64 `json:"token_rate,omitempty"`
	// CarryForward is what a finished patrol run left for the next one
	// (carry_forward.go). Replay reads it only at a later patrol message whose
	// Wake says the run started from it.
	CarryForward *CarryForward `json:"carry_forward,omitempty"`
}

// TurnFailure is the persisted form of a turn.model_required event: the
// payload minus `raw`, whose provider text is for the live log only.
type TurnFailure struct {
	Reason      string `json:"reason"`
	FailedModel string `json:"failed_model,omitempty"`
	StatusCode  int    `json:"status_code,omitempty"`
	Message     string `json:"message"`
}

type toolResultSelection struct {
	chosen                map[string]ToolResultContent
	chosenIdx             map[string]int
	chosenOOO             map[string]bool
	isOutOfBandResolution map[string]bool
	firstSummaryIdx       map[string]int
	// settledLate maps a staged call whose chosen result is its approval's
	// out-of-band outcome to the note replay puts in front of that outcome
	// (approvalOutcomeNote).
	settledLate map[string]string
}

// approvalPlaceholderPrefix starts the inline result a staged (approval-gated)
// call returns during its turn (agentcore interactive_gates.go,
// orchestration.go). It is the only result the model saw for that call.
const approvalPlaceholderPrefix = "APPROVAL_REQUIRED:"

// approvalOutcomeNote is the header replay puts in front of a staged call's
// approval outcome. The outcome is paired with the call (tool results must
// follow their call on every provider), so it sits BEFORE whatever the model
// wrote after staging — typically "I staged an approval card; nothing has
// changed yet." Without this header the model reads the executed result first,
// then its own claim, and on the next turn "corrects" an accurate statement by
// saying the write had already run when it said it had not (seen live on a
// critical_tool_resume turn). The header gives the real timeline and stays
// inside the tool result, so the outcome keeps its untrusted tool-output
// provenance rather than becoming a user message.
//
// afterTurn is true when the outcome row was written after the staging turn's
// turn_summary, i.e. after every reply the model wrote in that turn. Otherwise
// the card was settled while the turn was still running (the user clicked
// before the turn was persisted), and the model still never saw the outcome.
func approvalOutcomeNote(afterTurn bool) string {
	const head = "[Fleet: approval outcome. During your turn this call was only staged for approval: it returned the approval placeholder and did not run. "
	if afterTurn {
		return head + "The approval card was settled after that turn ended, so the outcome below arrived after every reply you wrote in that turn. " +
			"When you said the call was staged or that nothing had changed yet, that was accurate; do not correct it. Outcome recorded when the card was settled:]\n\n"
	}
	return head + "The approval card was settled out of band while that turn was still running, and you never saw the outcome during the turn, " +
		"so what you said then about the call reflected only that it was staged. Outcome recorded when the card was settled:]\n\n"
}

// selectToolResults runs Pass 1 of replayHistory: it picks the authoritative
// result for each tool-call id. A staged tool's outcome (send_email / risky
// bash) is appended out-of-band when the user clicks Send, reusing the
// original tool_call id — so a call can end up with TWO result rows: the
// inline "APPROVAL_REQUIRED" placeholder the agent saw during the turn, and
// the real outcome appended on approval. Worse, if the user clicks before the
// turn that issued the call has been persisted, the resolution row lands
// BEFORE its own tool_call in id order. A naive replay would then emit a
// tool_result with no preceding tool_use (or two results for one call), which
// every provider rejects. We mark a result "out of order" when its tool_call
// hasn't been seen yet at that point in the stream; out-of-order results win
// over inline ones, and among same-category results the later wins (covers the
// common case where the resolution is appended after the placeholder). Pass 2
// then emits exactly one result per call, paired with the call, regardless of
// where the rows physically sit.
//
// Pairing the outcome with the call puts it before the text the model wrote
// after staging, so when the call's inline result was the approval placeholder
// the outcome is marked in settledLate and replay prefixes it with
// approvalOutcomeNote, which says when it actually arrived.
func selectToolResults(effective []HistoryEntry) (toolResultSelection, error) {
	sel := toolResultSelection{
		chosen:                map[string]ToolResultContent{},
		chosenIdx:             map[string]int{},
		chosenOOO:             map[string]bool{},
		isOutOfBandResolution: map[string]bool{},
		firstSummaryIdx:       map[string]int{},
		settledLate:           map[string]string{},
	}
	seenCall := map[string]bool{}
	seenResult := map[string]bool{}
	// inline is each call's first result written after the call: the one the
	// model saw in its turn.
	inline := map[string]ToolResultContent{}
	inlineIdx := map[string]int{}
	var pendingSummaryCalls []string
	for i, e := range effective {
		switch e.Type {
		case "turn_summary":
			for _, id := range pendingSummaryCalls {
				sel.firstSummaryIdx[id] = i
			}
			pendingSummaryCalls = pendingSummaryCalls[:0]
		case entryTypeToolCall:
			var c ToolCallContent
			if err := json.Unmarshal(e.Content, &c); err != nil {
				return toolResultSelection{}, err
			}
			seenCall[c.ID] = true
			pendingSummaryCalls = append(pendingSummaryCalls, c.ID)
		case "tool_result":
			var c ToolResultContent
			if err := json.Unmarshal(e.Content, &c); err != nil {
				return toolResultSelection{}, err
			}
			outOfOrder := !seenCall[c.ID]
			alreadySawResult := seenResult[c.ID]
			seenResult[c.ID] = true
			if _, ok := inline[c.ID]; !ok && !outOfOrder {
				inline[c.ID] = c
				inlineIdx[c.ID] = i
			}
			// Keep the prior choice only when it's out-of-order and this one
			// isn't; otherwise this result wins.
			if prevOOO, exists := sel.chosenOOO[c.ID]; exists && prevOOO && !outOfOrder {
				continue
			}
			sel.chosen[c.ID] = c
			sel.chosenIdx[c.ID] = i
			sel.chosenOOO[c.ID] = outOfOrder
			sel.isOutOfBandResolution[c.ID] = outOfOrder || alreadySawResult
		}
	}
	for id, res := range sel.chosen {
		in, ok := inline[id]
		if !ok || !sel.isOutOfBandResolution[id] || sel.chosenIdx[id] == inlineIdx[id] ||
			!strings.HasPrefix(in.Text, approvalPlaceholderPrefix) || strings.HasPrefix(res.Text, approvalPlaceholderPrefix) {
			continue
		}
		summaryIdx, ended := sel.firstSummaryIdx[id]
		afterTurn := ended && !sel.chosenOOO[id] && sel.chosenIdx[id] > summaryIdx
		sel.settledLate[id] = approvalOutcomeNote(afterTurn)
	}
	return sel, nil
}

func hasToolCallIDInMessages(messages []fantasy.Message, callID string) bool {
	for _, m := range messages {
		if m.Role != fantasy.MessageRoleAssistant {
			continue
		}
		for _, part := range m.Content {
			if tc, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](part); ok && tc.ToolCallID == callID {
				return true
			}
		}
	}
	return false
}

func extractSingleToolExchange(messages []fantasy.Message, callID string) ([]fantasy.Message, bool) {
	var callPart fantasy.ToolCallPart
	var foundCall bool
	var resultPart fantasy.ToolResultPart
	var foundResult bool
	for _, m := range messages {
		for _, part := range m.Content {
			if !foundCall && m.Role == fantasy.MessageRoleAssistant {
				if tc, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](part); ok && tc.ToolCallID == callID {
					callPart = tc
					foundCall = true
				}
			}
			if !foundResult && m.Role == fantasy.MessageRoleTool {
				if tr, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok && tr.ToolCallID == callID {
					resultPart = tr
					foundResult = true
				}
			}
		}
	}
	if !foundCall || !foundResult {
		return nil, false
	}
	return []fantasy.Message{
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{callPart}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{resultPart}},
	}, true
}

func applyTurnSummaryCompactions(out []fantasy.Message, summaryIdx, turnStartUserIdx, lastSummaryIdx int, compactions []agentcore.CompactionRecord, sel toolResultSelection, deferred map[int][][]fantasy.Message) []fantasy.Message {
	compacted := agentcore.ApplyCompactionRecords(out, compactions)
	for _, callID := range sel.callsByResult() {
		resIdx := sel.chosenIdx[callID]
		res := sel.chosen[callID]
		if !sel.isOutOfBandResolution[callID] || strings.HasPrefix(res.Text, "APPROVAL_REQUIRED:") {
			continue
		}
		postCompactionResolution := resIdx > summaryIdx
		midTurnResolution := turnStartUserIdx > lastSummaryIdx && resIdx > turnStartUserIdx
		sameTurnOOOResolution := sel.chosenOOO[callID] && sel.firstSummaryIdx[callID] == summaryIdx
		if !postCompactionResolution && !midTurnResolution && !sameTurnOOOResolution {
			continue
		}
		if !hasToolCallIDInMessages(out, callID) || hasToolCallIDInMessages(compacted, callID) {
			continue
		}
		pair, ok := extractSingleToolExchange(out, callID)
		if !ok {
			continue
		}
		if postCompactionResolution {
			deferred[resIdx] = append(deferred[resIdx], pair)
		} else {
			compacted = append(compacted, pair...)
		}
	}
	return compacted
}

// replayHistory converts stored HistoryEntry rows back into fantasy.Message
// form the agent can consume on the next turn. Adjacent assistant-text and
// tool_call entries get coalesced into a single assistant message; tool
// results become tool-role messages.
//
// Summary handling: when the entry list contains one or more `summary`
// entries (inserted by the user-initiated "summarize and continue"
// flow), the LLM context is reset at the *latest* summary marker —
// every entry before it is discarded, and the summary text is emitted
// as a synthetic assistant message. Pre-summary entries remain in the
// DB and the UI; they just stop entering the model's context.
func replayHistory(ctx context.Context, entries []HistoryEntry, uploadsRoot string) ([]fantasy.Message, error) {
	out, _, err := replayHistoryState(ctx, entries, uploadsRoot, false)
	return out, err
}

// replayHistoryState is replayHistory with what a patrol waking on this
// history could start from. restore replays it as a patrol that rereads the
// whole chat is sent it (WakeRecord.FullHistory): no earlier wake's rewrite is
// applied.
func replayHistoryState(ctx context.Context, entries []HistoryEntry, uploadsRoot string, restore bool) ([]fantasy.Message, wakeState, error) {
	wake := wakeState{turnStart: -1}
	// Find the index of the most recent summary entry. Anything before
	// it is supplanted by the summary itself.
	startIdx := 0
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == "summary" {
			startIdx = i
			break
		}
	}
	effective := entries[startIdx:]

	sel, err := selectToolResults(effective)
	if err != nil {
		return nil, wakeState{}, err
	}
	chosenResult := sel.chosen
	deferredExchanges := map[int][][]fantasy.Message{}
	wake.restoredBefore = restoredBefore(effective, restore)

	var out []fantasy.Message
	var pendingAssistant []fantasy.MessagePart

	flushAssistant := func() {
		if len(pendingAssistant) == 0 {
			return
		}
		out = append(out, fantasy.Message{
			Role:    fantasy.MessageRoleAssistant,
			Content: pendingAssistant,
		})
		// Immediately follow the assistant block with one tool message per
		// tool call it contains, using the result chosen in pass 1. Pairing
		// here (rather than when we hit the stored tool_result row) is what
		// makes replay robust to the out-of-order / duplicate result rows
		// described above. A call with no captured result at all (e.g. a turn
		// cut off mid-call) emits no tool message — same as before.
		for _, part := range pendingAssistant {
			tc, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](part)
			if !ok {
				continue
			}
			res, ok := chosenResult[tc.ToolCallID]
			if !ok {
				continue
			}
			text := sel.settledLate[tc.ToolCallID] + res.Text
			var output fantasy.ToolResultOutputContent
			if res.IsErr {
				output = fantasy.ToolResultOutputContentError{Error: fmt.Errorf("%s", text)}
			} else {
				output = fantasy.ToolResultOutputContentText{Text: text}
			}
			out = append(out, fantasy.Message{
				Role: fantasy.MessageRoleTool,
				Content: []fantasy.MessagePart{
					fantasy.ToolResultPart{ToolCallID: tc.ToolCallID, Output: output},
				},
			})
		}
		pendingAssistant = nil
	}

	turnStartUserIdx := -1
	lastSummaryIdx := -1
	for i, e := range effective {
		switch e.Type {
		case "summary":
			// Emit the summary as a single synthetic assistant message
			// so what follows is a natural user→assistant alternation.
			// Any pendingAssistant must be flushed first; in practice
			// startIdx ensures the summary is the first effective entry,
			// so this is just defensive.
			flushAssistant()
			var c SummaryContent
			if err := json.Unmarshal(e.Content, &c); err != nil {
				return nil, wakeState{}, err
			}
			text := strings.TrimSpace(c.Text)
			if text == "" {
				// A blank summary is malformed; treat as no-op rather
				// than emit an empty assistant turn that will confuse
				// the next-turn provider call.
				continue
			}
			pendingAssistant = append(pendingAssistant, fantasy.TextPart{
				Text: "[Conversation summary so far — continuing from here]\n\n" + text,
			})
			flushAssistant()
		case "text":
			var c TextContent
			if err := json.Unmarshal(e.Content, &c); err != nil {
				return nil, wakeState{}, err
			}
			switch e.Role {
			case "user":
				flushAssistant()
				if c.Wake != nil {
					out = wake.replay(out, *c.Wake, i, sel, deferredExchanges)
				}
				isSteer := c.Steered || (!c.TurnStart && turnStartUserIdx > lastSummaryIdx && c.RuntimeToday == "")
				if !isSteer {
					turnStartUserIdx = i
				}
				wake.noteUser(c, i, isSteer)
				parts := loadHistoryImageParts(ctx, c.Images, uploadsRoot)
				// The model sees what it saw the first time: the user's text
				// plus that turn's injected context (rows written before
				// migration 056 carry it inside c.Text already, and their
				// InjectedContext is empty — ComposeUserMessage is then the
				// identity).
				out = append(out, fantasy.NewUserMessage(ComposeUserMessage(c.Text, e.InjectedContext), parts...))
				if note, ok := agentcore.RuntimeDateMessage(c.RuntimeToday); ok {
					out = append(out, note)
				}
			case "assistant":
				pendingAssistant = append(pendingAssistant, fantasy.TextPart{Text: c.Text})
				wake.noteAssistantText(c.Text)
			}
		case "turn_summary":
			var c TurnSummaryContent
			if err := json.Unmarshal(e.Content, &c); err == nil {
				// A compaction made on top of a rewrite that is not applied
				// counts messages this history does not have, and its summary
				// covers only what the rewrite had left.
				if len(c.Compactions) > 0 && !wake.skipping {
					flushAssistant()
					out = applyTurnSummaryCompactions(out, i, turnStartUserIdx, lastSummaryIdx, c.Compactions, sel, deferredExchanges)
					wake.noteCompaction()
				}
				if c.CarryForward != nil {
					flushAssistant()
					wake.noteCarryForward(*c.CarryForward, i, len(out))
				}
			}
			lastSummaryIdx = i
			continue
		case "reasoning", EntryTypeSummaryBoundary, EntryTypeNotice:
			// UI-facing only; never replayed to the model. Reasoning parts
			// are rejected by providers outside their originating step, a
			// summary boundary only splits rendered messages, and a notice is
			// written for the reader, not the model.
			continue
		case entryTypeToolCall:
			var c ToolCallContent
			if err := json.Unmarshal(e.Content, &c); err != nil {
				return nil, wakeState{}, err
			}
			// A stored input that is not a JSON object (the model streamed
			// one) would 400 every later turn of this conversation on
			// Anthropic/Bedrock; replay a normalized copy (agentcore
			// tool_input_sanitize.go explains the failure).
			input, _ := agentcore.NormalizeToolCallInput(c.Input)
			wake.noteToolCall()
			pendingAssistant = append(pendingAssistant, fantasy.ToolCallPart{
				ToolCallID: c.ID,
				ToolName:   c.Name,
				Input:      input,
			})
		case "tool_result":
			// Close the current assistant step; flushAssistant emits the
			// paired result (chosen in pass 1). The stored result row itself
			// is not emitted here — doing so would double-emit results and
			// break on out-of-order rows. When a tool call was removed by an
			// earlier turn's persisted compaction before this resolution row
			// arrived, applyTurnSummaryCompactions deferred the call+result
			// exchange to this index so it still appears at its chronological
			// position in Role=assistant + Role=tool.
			flushAssistant()
			for _, pair := range deferredExchanges[i] {
				out = append(out, pair...)
			}
		}
	}
	flushAssistant()
	wake.sel, wake.end = sel, len(effective)
	return out, wake, nil
}

// loadImageAttachments reads each attachment's bytes off disk and returns
// the matching fantasy.FilePart entries plus the small ImageRefMeta records
// to persist on the user-text history entry. Read failures are logged and
// dropped so a missing file (e.g. swept after TTL) never breaks the turn —
// the markdown attachment block on the user message still references the
// filename, so the conversation degrades, not crashes.
//
// Per-image cap (8 MB) and total cap (8 images) match generate_image's
// reference cap and the practical limits of Claude/Gemini vision today.
// defaultImageMediaType is the MIME fallback for attachment rows that
// carry no media type (uploads have historically been PNG-normalized).
const defaultImageMediaType = "image/png"

// UploadsDirName is the subdirectory of EMAIL_ATTACHMENT_DIR chat uploads land
// in: <dir>/uploads/<user>/<token>/<name>. The uploads writer and the
// attachment cleanup use it too (store.AttachmentUploadsDir), so the reader,
// the writer and the cleanup cannot disagree about where uploads are.
const UploadsDirName = "uploads"

// confineToUploadsRoot rebuilds path from a trusted root: Rel of the cleaned
// absolute path, rejected unless filepath.IsLocal, then Join so the Stat/ReadFile
// sink never sees the raw value. This is the barrier CodeQL's go/path-injection
// query models; validateAttachments already does it in httpapi, but that
// sanitizer is lost across the ImageAttachment struct-field / package boundary.
func confineToUploadsRoot(root, path string) (string, bool) {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(path) == "" {
		return "", false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	absRoot = filepath.Clean(absRoot)
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(absRoot, filepath.Clean(abs))
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.Join(absRoot, rel), true
}

func loadImageAttachments(ctx context.Context, atts []ImageAttachment, uploadsRoot string) ([]fantasy.FilePart, []ImageRefMeta) {
	const (
		maxImages       = 8
		maxBytesPerFile = 8 * 1024 * 1024
	)
	if len(atts) == 0 {
		return nil, nil
	}
	parts := make([]fantasy.FilePart, 0, len(atts))
	refs := make([]ImageRefMeta, 0, len(atts))
	for _, a := range atts {
		if len(parts) >= maxImages {
			// %q on a.Name: unlike a.Path (rebuilt server-side as
			// Join(root, rel) by validateAttachments), Name is the client's
			// echoed chatAttachment field and is never sanitized —
			// sanitizeFilename runs at upload time, but /chat re-accepts the
			// client's own JSON and re-validates only Path. %q escapes CR/LF.
			logging.From(ctx).Warn("loadImageAttachments: skipping attachment (over the image cap)", "name", safe.LogSafe(a.Name), "max_images", maxImages)
			continue
		}
		p, ok := confineToUploadsRoot(uploadsRoot, a.Path)
		if !ok {
			logging.From(ctx).Warn("loadImageAttachments: attachment is outside the uploads root (skipped)", "path", safe.LogSafe(a.Path))
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			logging.From(ctx).Error("loadImageAttachments: stat failed", "path", safe.LogSafe(a.Path), "err", safe.LogSafe(err.Error()))
			continue
		}
		if info.Size() > maxBytesPerFile {
			logging.From(ctx).Warn("loadImageAttachments: attachment exceeds the size cap", "path", safe.LogSafe(a.Path), "size_bytes", info.Size(), "max_bytes", maxBytesPerFile)
			continue
		}
		data, err := os.ReadFile(p) //nolint:gosec // G304: p rebuilt by confineToUploadsRoot (Rel + IsLocal + Join)
		if err != nil {
			logging.From(ctx).Error("loadImageAttachments: read failed", "path", safe.LogSafe(a.Path), "err", safe.LogSafe(err.Error()))
			continue
		}
		mt := strings.TrimSpace(a.MediaType)
		if mt == "" {
			mt = defaultImageMediaType
		}
		parts = append(parts, fantasy.FilePart{
			Filename:  a.Name,
			Data:      data,
			MediaType: mt,
		})
		refs = append(refs, ImageRefMeta{
			Path:      p,
			MediaType: mt,
			Name:      a.Name,
		})
	}
	return parts, refs
}

// loadHistoryImageParts re-reads the image files referenced in a persisted
// user message so they replay as multimodal context on subsequent turns.
// Any missing file is silently dropped — replay must never fail an entire
// turn just because an attachment got swept (TTL) since it was uploaded.
func loadHistoryImageParts(ctx context.Context, refs []ImageRefMeta, uploadsRoot string) []fantasy.FilePart {
	if len(refs) == 0 {
		return nil
	}
	const maxBytesPerFile = 8 * 1024 * 1024
	parts := make([]fantasy.FilePart, 0, len(refs))
	for _, r := range refs {
		if r.Path == "" {
			continue
		}
		p, ok := confineToUploadsRoot(uploadsRoot, r.Path)
		if !ok {
			logging.From(ctx).Warn("loadHistoryImageParts: image is outside the uploads root (dropped from replay)", "path", safe.LogSafe(r.Path))
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			logging.From(ctx).Error("loadHistoryImageParts: stat failed (image dropped from replay)", "path", safe.LogSafe(r.Path), "err", err)
			continue
		}
		if info.Size() > maxBytesPerFile {
			logging.From(ctx).Warn("loadHistoryImageParts: image exceeds the size cap", "path", safe.LogSafe(r.Path), "size_bytes", info.Size(), "max_bytes", maxBytesPerFile)
			continue
		}
		data, err := os.ReadFile(p) //nolint:gosec // G304: p rebuilt by confineToUploadsRoot (Rel + IsLocal + Join)
		if err != nil {
			logging.From(ctx).Error("loadHistoryImageParts: read failed", "path", safe.LogSafe(r.Path), "err", err)
			continue
		}
		mt := strings.TrimSpace(r.MediaType)
		if mt == "" {
			mt = defaultImageMediaType
		}
		parts = append(parts, fantasy.FilePart{
			Filename:  r.Name,
			Data:      data,
			MediaType: mt,
		})
	}
	return parts
}

func mustEntry(role, typ string, content any) HistoryEntry {
	b, err := json.Marshal(content)
	if err != nil {
		// content types are all static structs; a marshal failure would be a bug.
		panic(fmt.Sprintf("history entry marshal failed: %v", err))
	}
	return HistoryEntry{Role: role, Type: typ, Content: b}
}

func truncate(s string, n int) string {
	return trunc.Clamp(s, n, "…[truncated]")
}
