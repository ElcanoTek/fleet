// Approval result cards: the settled card reads the call's own result.
//
// A bundle can list a critical tool in agent_policy.critical_tool_result_cards
// (docs/APPROVAL-RESULT-CARDS.md, ADR-0084). Its result JSON then may carry a
// top-level `result_card` object: a one-line outcome, a row per record with
// its ids, status and link, and the record keys a retry may name. When the
// approved call (or the call a notify-mode record records) returns, fleet
// checks that object against the fixed schema below, refuses it if the secret
// redaction would alter it, and stores it on the approval row. The web renders
// it as the completed card. Fleet makes no second call: the card is read from
// the result the approved call already returned, and only from it.
//
// Any failure (no `result_card`, a result that is not a JSON object, output
// that is not exactly the schema, an outcome that contradicts its rows, a
// secret-like value, a failed store write) leaves the card off, and the
// settled card renders as before: "Applied · <title>" over the raw result.

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/redact"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// resultCardKey is the top-level key of a tool result that carries the card.
const resultCardKey = "result_card"

// approvalResultMaxScanBytes bounds the result text fleet decodes to find the
// card. A larger result keeps today's card (the stored card itself is bounded
// by approvalCardMaxBytes, like a describer's).
const approvalResultMaxScanBytes = 4 << 20

// Result-card limits beyond the shared card limits (approval_card.go).
const (
	approvalResultMaxRetryKeys = approvalCardMaxItems
	approvalResultMaxKey       = approvalCardMaxTitle
)

// The overall outcome a card states. It sets the card's tone (success,
// warning, danger), so fleet holds it to the rows (validateResultCard).
const (
	resultOutcomeDone     = "done"     // every record applied (or already done)
	resultOutcomePartial  = "partial"  // some applied, some not
	resultOutcomeFailed   = "failed"   // nothing applied
	resultOutcomeMismatch = "mismatch" // applied, but the read-back did not match
	resultOutcomeUnclear  = "unclear"  // fleet's caller cannot tell yet
)

// The per-record status.
const (
	resultItemDone     = "done"     // applied, and verified when the tool verifies
	resultItemFailed   = "failed"   // confirmed not applied
	resultItemMismatch = "mismatch" // applied, but the read-back differs
	// applied, but something after it needs a person's check: a follow-up
	// step of the same record failed (a targeting or exclusion step after the
	// create). The note says what; it is never offered for retry, since the
	// record itself exists.
	resultItemNeedsCheck = "needs_check"
	resultItemUnclear    = "unclear" // may or may not have happened
	resultItemSkipped    = "skipped" // nothing to do (already done earlier)
	resultItemNotRun     = "not_run" // never attempted (left out, or stopped before it)
)

var resultOutcomes = map[string]bool{
	resultOutcomeDone: true, resultOutcomePartial: true, resultOutcomeFailed: true,
	resultOutcomeMismatch: true, resultOutcomeUnclear: true,
}

var resultItemStatuses = map[string]bool{
	resultItemDone: true, resultItemFailed: true, resultItemMismatch: true,
	resultItemUnclear: true, resultItemSkipped: true, resultItemNotRun: true,
	resultItemNeedsCheck: true,
}

// ApprovalResultCard is the schema a result's `result_card` must match,
// exactly. Unknown keys, wrong types, nulls and trailing data are refused.
type ApprovalResultCard struct {
	Outcome  string                   `json:"outcome"`
	Title    string                   `json:"title"`
	Subtitle string                   `json:"subtitle,omitempty"`
	Items    []ApprovalResultCardItem `json:"items"`
	Footer   string                   `json:"footer,omitempty"`
	Retry    *ApprovalResultCardRetry `json:"retry,omitempty"`
}

// ApprovalResultCardItem is one record the call acted on.
type ApprovalResultCardItem struct {
	// Key is the record's key in the call (the id a retry names). Optional,
	// unique within the card when given.
	Key   string `json:"key,omitempty"`
	Label string `json:"label"`
	// ID is the buyer-facing id; InternalID the system's own (for later
	// updates). Both optional.
	ID         string `json:"id,omitempty"`
	InternalID string `json:"internal_id,omitempty"`
	Link       string `json:"link,omitempty"`
	// LinkLabel names the link, e.g. "Open in Index Exchange". Optional.
	LinkLabel string                `json:"link_label,omitempty"`
	Status    string                `json:"status"`
	Note      string                `json:"note,omitempty"`
	Changes   []ApprovalCardChange  `json:"changes,omitempty"`
	Settings  []ApprovalCardSetting `json:"settings,omitempty"`
	Flags     []ApprovalCardFlag    `json:"flags,omitempty"`
}

// ApprovalResultCardRetry names the records a retry may run again. The web
// offers "Retry failed (N)", which sends a user turn naming these keys; it
// never runs anything itself, so the retry is staged for approval again.
type ApprovalResultCardRetry struct {
	Keys []string `json:"keys"`
}

// parseApprovalResultCard strictly decodes and validates a `result_card` and
// returns it re-marshaled in canonical form.
func parseApprovalResultCard(raw []byte) (*ApprovalResultCard, []byte, error) {
	if len(raw) == 0 {
		return nil, nil, errors.New("empty card")
	}
	if len(raw) > approvalCardMaxBytes {
		return nil, nil, fmt.Errorf("card is %d bytes, over the %d-byte limit", len(raw), approvalCardMaxBytes)
	}
	if !utf8.Valid(raw) {
		return nil, nil, errors.New("card is not valid UTF-8")
	}
	if err := refuseJSONNulls(raw); err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var card ApprovalResultCard
	if err := dec.Decode(&card); err != nil {
		return nil, nil, fmt.Errorf("not the result card schema: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("trailing data after the card")
	}
	if err := validateResultCard(&card); err != nil {
		return nil, nil, err
	}
	canonical, err := json.Marshal(&card)
	if err != nil {
		return nil, nil, err
	}
	if len(canonical) > approvalCardMaxBytes {
		return nil, nil, fmt.Errorf("card is %d bytes, over the %d-byte limit", len(canonical), approvalCardMaxBytes)
	}
	return &card, canonical, nil
}

func validateResultCard(c *ApprovalResultCard) error {
	if !resultOutcomes[c.Outcome] {
		return fmt.Errorf("outcome %q is not one of done, partial, failed, mismatch, unclear", c.Outcome)
	}
	if err := cardText("title", c.Title, approvalCardMaxTitle, true); err != nil {
		return err
	}
	if err := cardText("subtitle", c.Subtitle, approvalCardMaxText, false); err != nil {
		return err
	}
	if err := cardText("footer", c.Footer, approvalCardMaxText, false); err != nil {
		return err
	}
	if c.Items == nil {
		return errors.New("items is required")
	}
	if len(c.Items) > approvalCardMaxItems {
		return fmt.Errorf("%d items, over the %d-item limit", len(c.Items), approvalCardMaxItems)
	}
	keys := map[string]string{} // key -> status
	counts := map[string]int{}
	rows := 0
	for i := range c.Items {
		it := &c.Items[i]
		at := fmt.Sprintf("items[%d]", i)
		if !resultItemStatuses[it.Status] {
			return fmt.Errorf("%s.status %q is not one of done, failed, mismatch, needs_check, unclear, skipped, not_run", at, it.Status)
		}
		counts[it.Status]++
		for _, f := range []struct {
			name     string
			v        string
			max      int
			required bool
		}{
			{"label", it.Label, approvalCardMaxTitle, true},
			{"key", it.Key, approvalResultMaxKey, false},
			{"id", it.ID, approvalCardMaxTitle, false},
			{"internal_id", it.InternalID, approvalCardMaxTitle, false},
			{"link_label", it.LinkLabel, approvalCardMaxTitle, false},
			// A needs_check row was applied but needs a person's look:
			// its note is what to look at, so it is required.
			{"note", it.Note, approvalCardMaxText, it.Status == resultItemNeedsCheck},
		} {
			if err := cardText(at+"."+f.name, f.v, f.max, f.required); err != nil {
				return err
			}
		}
		if it.Key != "" {
			if _, dup := keys[it.Key]; dup {
				return fmt.Errorf("%s.key repeats an earlier item's key", at)
			}
			keys[it.Key] = it.Status
		}
		if it.Link != "" {
			if err := cardLink(at+".link", it.Link); err != nil {
				return err
			}
		} else if it.LinkLabel != "" {
			return fmt.Errorf("%s.link_label names no link", at)
		}
		n, err := validateCardRows(at, it.Changes, it.Settings, it.Flags)
		if err != nil {
			return err
		}
		rows += n
	}
	if rows > approvalCardMaxRows {
		return fmt.Errorf("%d rows across the card, over the %d-row limit", rows, approvalCardMaxRows)
	}
	// The outcome sets the card's tone, so it may not contradict the rows: a
	// green "done" card never carries a failed, mismatched, needs-check or
	// unclear record, and a red "failed" card never claims a record was
	// applied. A needs-check record is known to be applied, so an "unclear"
	// card (the caller can't tell) carries one only beside a record that is
	// itself unclear; otherwise the card is "mismatch" or "partial".
	notDone := counts[resultItemFailed] + counts[resultItemMismatch] + counts[resultItemNeedsCheck] + counts[resultItemUnclear]
	applied := counts[resultItemDone] + counts[resultItemMismatch] + counts[resultItemNeedsCheck]
	switch {
	case c.Outcome == resultOutcomeDone && notDone > 0:
		return errors.New(`outcome "done" with a failed, mismatched, needs_check or unclear item`)
	case c.Outcome == resultOutcomeFailed && applied > 0:
		return errors.New(`outcome "failed" with an applied item`)
	case c.Outcome == resultOutcomeUnclear && counts[resultItemNeedsCheck] > 0 && counts[resultItemUnclear] == 0:
		return errors.New(`outcome "unclear" with a needs_check item and no unclear one: use "mismatch" or "partial"`)
	}
	if c.Retry != nil {
		if err := validateResultRetry(c.Retry, keys); err != nil {
			return err
		}
	}
	return nil
}

// validateResultRetry holds the retry list to the rows: every key names an
// item of the card, once, and that item is confirmed not applied (failed) or
// never attempted (not_run). An unclear or mismatched record is never offered
// for retry: for a create it may exist, and running it again could make a
// second one.
func validateResultRetry(r *ApprovalResultCardRetry, items map[string]string) error {
	if len(r.Keys) == 0 {
		return errors.New("retry.keys is empty; leave retry out instead")
	}
	if len(r.Keys) > approvalResultMaxRetryKeys {
		return fmt.Errorf("retry has %d keys, over the %d limit", len(r.Keys), approvalResultMaxRetryKeys)
	}
	seen := make(map[string]bool, len(r.Keys))
	for i, k := range r.Keys {
		at := fmt.Sprintf("retry.keys[%d]", i)
		if err := cardText(at, k, approvalResultMaxKey, true); err != nil {
			return err
		}
		if seen[k] {
			return fmt.Errorf("%s repeats a key", at)
		}
		seen[k] = true
		status, ok := items[k]
		if !ok {
			return fmt.Errorf("%s names no item of the card", at)
		}
		if status != resultItemFailed && status != resultItemNotRun {
			return fmt.Errorf("%s names a %s item; only failed or not_run items may be retried", at, status)
		}
	}
	return nil
}

// validateCardRows checks an item's changes, settings and flags under the
// describer card's rules, and returns how many rows they add.
func validateCardRows(at string, changes []ApprovalCardChange, settings []ApprovalCardSetting, flags []ApprovalCardFlag) (int, error) {
	if len(changes) > approvalCardMaxRowsPerSet || len(settings) > approvalCardMaxRowsPerSet {
		return 0, fmt.Errorf("%s has more than %d changes or settings", at, approvalCardMaxRowsPerSet)
	}
	if len(flags) > approvalCardMaxFlags {
		return 0, fmt.Errorf("%s has more than %d flags", at, approvalCardMaxFlags)
	}
	for j, ch := range changes {
		cat := fmt.Sprintf("%s.changes[%d]", at, j)
		if err := cardText(cat+".label", ch.Label, approvalCardMaxTitle, true); err != nil {
			return 0, err
		}
		if ch.After == nil {
			return 0, fmt.Errorf("%s.after is required", cat)
		}
		if err := cardText(cat+".after", *ch.After, approvalCardMaxText, false); err != nil {
			return 0, err
		}
		if ch.Before != nil {
			if err := cardText(cat+".before", *ch.Before, approvalCardMaxText, false); err != nil {
				return 0, err
			}
		}
	}
	for j, st := range settings {
		sat := fmt.Sprintf("%s.settings[%d]", at, j)
		if err := cardText(sat+".label", st.Label, approvalCardMaxTitle, true); err != nil {
			return 0, err
		}
		if err := cardText(sat+".value", st.Value, approvalCardMaxText, false); err != nil {
			return 0, err
		}
	}
	for j, f := range flags {
		fat := fmt.Sprintf("%s.flags[%d]", at, j)
		if !approvalCardFlagCode.MatchString(f.Code) {
			return 0, fmt.Errorf("%s.code is not a short lowercase code", fat)
		}
		if err := cardText(fat+".label", f.Label, approvalCardMaxTitle, true); err != nil {
			return 0, err
		}
	}
	return len(changes) + len(settings) + len(flags), nil
}

// extractResultCard finds the `result_card` of a tool result and returns its
// canonical JSON. ok is false with an empty reason when the result simply
// carries none (not a JSON object, or no such key): the normal case for a
// result that is not a card, which is not worth a log line. A card that is
// present but refused returns its reason.
func extractResultCard(text string) (canonical []byte, ok bool, reason string) {
	text = strings.TrimSpace(text)
	if text == "" || text[0] != '{' || len(text) > approvalResultMaxScanBytes {
		return nil, false, ""
	}
	// The first JSON value only: text may follow the tool's own JSON (the
	// notify path records the tool's result without post_tool_use fragments,
	// but nothing guarantees a server wrote nothing after its JSON). The card
	// itself is still decoded strictly.
	var top map[string]json.RawMessage
	if err := json.NewDecoder(strings.NewReader(text)).Decode(&top); err != nil {
		return nil, false, ""
	}
	raw, present := top[resultCardKey]
	if !present {
		return nil, false, ""
	}
	_, canonical, err := parseApprovalResultCard(bytes.TrimSpace(raw))
	if err != nil {
		return nil, false, redactedForLog(err)
	}
	// The card is read from GOVERNED text, so a secret in it has already been
	// replaced by the redactor's marker; a card that carries one is refused,
	// like a card the redaction would still alter.
	if bytes.Contains(canonical, []byte(redact.MarkerPrefix)) || tools.RedactionWouldAlter(canonical) {
		return nil, false, "the card carries a secret-like value"
	}
	return canonical, true, ""
}

// recordApprovalResultCard stores the result card of an approved call of an
// opted-in tool, from the GOVERNED text (redaction, PII and guardrail
// screening applied, size bounding not: a long batch result is still read
// whole). It returns the canonical card, or nil when there is none or it
// could not be stored. Never fails the approval.
func (s *Server) recordApprovalResultCard(ctx context.Context, user string, approval *store.Approval, governed string) json.RawMessage {
	if approval == nil {
		return nil
	}
	return storeApprovalResultCard(ctx, s.store, user, approval.ID, approval.ToolName, governed)
}

// storeApprovalResultCard is the shared half of recording a result card: an
// approved call (recordApprovalResultCard) and a notify-mode record
// (approvalStager.RecordActionResult) both read the card from the call's
// governed result and write it once with SetApprovalResultCard.
func storeApprovalResultCard(ctx context.Context, st chatStore, user, approvalID, toolName, governed string) json.RawMessage {
	if !agentcore.ApprovalResultCard(toolName) {
		return nil
	}
	card, ok, reason := extractResultCard(governed)
	if !ok {
		if reason != "" {
			logging.From(ctx).Warn("approval result card: refused", "tool", safe.LogSafe(toolName), "reason", safe.LogSafe(reason))
		}
		return nil
	}
	stored, err := st.SetApprovalResultCard(ctx, user, approvalID, string(card))
	if err != nil || !stored {
		logging.From(ctx).Error("approval result card: not stored", "tool", safe.LogSafe(toolName), "stored", stored, "err", redactedForLog(err))
		return nil
	}
	return card
}

// recordKey names a recorded call as agentcore does (ActionResultRecorder,
// ActionRefusalRecorder): its tool_call_id, tool and raw input. A provider may
// reuse a call id from one step to the next, so the id alone could pair a
// result or a refusal with the record of an earlier call.
type recordKey struct {
	toolCallID, tool, rawInput string
}

// The stager settles the records it writes: the loop finds these optional
// interfaces on it by assertion, so a signature that drifts from agentcore's
// would leave every record saying it ran. The compiler checks them here.
var (
	_ agentcore.ActionResultRecorder  = (*approvalStager)(nil)
	_ agentcore.ActionRefusalRecorder = (*approvalStager)(nil)
)

// trackRecord remembers the record row a notify-mode record or an Autonomous
// receipt wrote for a call, before the call runs, and the text it was written
// with, so its result or its refusal can settle it (recordIDs, recordTexts).
func (a *approvalStager) trackRecord(call recordKey, approvalID, text string) {
	a.recordMu.Lock()
	defer a.recordMu.Unlock()
	if a.recordIDs == nil {
		a.recordIDs = map[recordKey][]string{}
	}
	if a.recordTexts == nil {
		a.recordTexts = map[string]string{}
	}
	a.recordIDs[call] = append(a.recordIDs[call], approvalID)
	a.recordTexts[approvalID] = text
}

// untrackRecord forgets the record row approvalID tracked for call, if it is,
// and reports whether it was: that row is settled by its caller, never by a
// result or refusal of call.
func (a *approvalStager) untrackRecord(call recordKey, approvalID string) bool {
	a.recordMu.Lock()
	defer a.recordMu.Unlock()
	delete(a.recordTexts, approvalID)
	ids := a.recordIDs[call]
	i := slices.Index(ids, approvalID)
	if i < 0 {
		return false
	}
	ids = slices.Delete(slices.Clone(ids), i, i+1)
	if len(ids) == 0 {
		delete(a.recordIDs, call)
	} else {
		a.recordIDs[call] = ids
	}
	return true
}

// recordText returns, once, the text record row approvalID was written with
// (trackRecord), or "".
func (a *approvalStager) recordText(approvalID string) string {
	a.recordMu.Lock()
	defer a.recordMu.Unlock()
	text := a.recordTexts[approvalID]
	delete(a.recordTexts, approvalID)
	return text
}

// takeRecord returns, once, the oldest record row tracked for call that is
// not settled yet, or "". Two rows under one key are the same call repeated
// whole, and say the same.
func (a *approvalStager) takeRecord(call recordKey) string {
	a.recordMu.Lock()
	defer a.recordMu.Unlock()
	ids := a.recordIDs[call]
	if len(ids) == 0 {
		return ""
	}
	if len(ids) == 1 {
		delete(a.recordIDs, call)
	} else {
		a.recordIDs[call] = ids[1:]
	}
	return ids[0]
}

// recordWriteTimeout bounds a write that settles a record after its call
// (recordWriteContext). The write can run after the turn has ended, so a slow
// database can hold a stopped turn's end for up to this long per record: the
// bound is what keeps a record that is owed from holding it any longer.
const recordWriteTimeout = 10 * time.Second

// recordWriteContext is the context a write that settles a record runs on:
// the stager's values without its cancellation, within recordWriteTimeout.
// The stager's context is the turn's, and the record is owed whether or not
// the turn is still running: a call that was running when its turn was
// stopped has run, and its result belongs on its record; a call the turn's
// end refused is the record to correct; and a record row the turn's end left
// pending is not left for anyone to approve (abandonRecord). On the turn's own
// context those writes failed once the turn had ended, which logged a false
// store error and left the record saying the action ran.
func (a *approvalStager) recordWriteContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(a.ctx), recordWriteTimeout)
}

// abandonedRecordText is the result of a record row whose record could not be
// written: the row was created, but resolving it as the record failed, and it
// was declined (abandonRecord). The web recognizes it to say the action was
// not run, rather than that a person declined it.
const abandonedRecordText = "Not run without asking: its record could not be written."

// unwrittenRecordRefusal is the refusal a record row is rewritten with when
// its record reported a failed write that had in fact committed, while the
// turn still ran (abandonRecord). The call does not run from that record.
const unwrittenRecordRefusal = "Not run: its record could not be written."

// abandonRecord settles a record row that RecordAction or
// recordAutonomousAction created but could not resolve as the record (err):
// the turn's end, or a store error, failed the write. Left as it was, the row
// would be a pending card the person could approve, which would run the
// action, until the expiry sweep. The call itself does not run from it: the
// caller answers it as not run, or stages the card it must ask with. So the
// row is declined (abandonedRecordText), on a context the turn's end does not
// cancel. Its card was never shown live, so no event is sent; a reload shows
// it as not run.
//
// A write can fail after it committed: the turn's end can cancel it while its
// commit is answered. The row is then approved, with the record text, and the
// decline finds nothing pending. It is rewritten as a record whose call was
// not run (store.SetApprovalRecordRefused), with agentcore.NotRunRefusal when
// the turn has ended and unwrittenRecordRefusal otherwise, so it does not
// say the action ran.
//
// The gate that recorded the call holds the turn's orchestration lock while
// this runs (agentcore.ActionRecorder), so these two writes, which share one
// recordWriteTimeout, hold the turn's other gates for as long as they take.
func (a *approvalStager) abandonRecord(toolName, approvalID string, err error) {
	ctx, cancel := a.recordWriteContext()
	defer cancel()
	rerr := a.store.ResolveApproval(ctx, a.userEmail, approvalID, "rejected", abandonedRecordText)
	if rerr == nil {
		return
	}
	refusal := unwrittenRecordRefusal
	if a.ctx.Err() != nil {
		refusal = agentcore.NotRunRefusal
	}
	stored, serr := a.store.SetApprovalRecordRefused(ctx, a.userEmail, approvalID, refusal)
	if serr == nil && stored {
		return
	}
	logging.From(ctx).Warn("approval record: the row of an unwritten record could not be settled",
		"tool", safe.LogSafe(toolName), "err", redactedForLog(err), "decline_err", redactedForLog(rerr),
		"rewrite_err", redactedForLog(serr), "rewritten", stored)
	if serr != nil {
		// Neither write went through: if the record's own write had
		// committed, the row says its call is running, and nothing settles
		// it before the next boot. A reload reads it as outcome unknown
		// meanwhile (unsettledRecord). Its card was never shown live.
		a.notePersistenceFailure(approvalID)
	}
}

// notePersistenceFailure notes that this process failed to write the outcome
// of record row approvalID (Server.approvalPersistenceFailures).
func (a *approvalStager) notePersistenceFailure(approvalID string) {
	if a.persistenceFailures != nil {
		a.persistenceFailures.Store(approvalID, true)
	}
}

// unsettledRecord settles, for this process, a record whose settling write
// failed (a store error, or the write timing out): its row still says its
// call is running, and nothing settles it before the next boot, when
// store.RecoverStrandedApprovals makes it outcome unknown. Until then it is
// noted (notePersistenceFailure), so a reload reads it as outcome unknown
// (Server.outcomeWriteFailed), and the live card is told the same, with the
// text the row will have (store.UnknownRecordText of the text it was written
// with, runningText). Outcome unknown, even for a call that failed or was not
// run: it is what the row will say, and it never claims a success.
func (a *approvalStager) unsettledRecord(toolName, approvalID, runningText string) {
	a.notePersistenceFailure(approvalID)
	payload := map[string]any{
		"approval_id":       approvalID,
		"tool":              toolName,
		"execution_unknown": true,
	}
	if runningText != "" {
		payload["result_text"] = store.UnknownRecordText(runningText)
	}
	a.emitUserScoped("tool.action_record_settled", payload)
}

// settleRecordNotHandedOver is deferred by RecordAction and
// recordAutonomousAction once the record row says its call is running, and
// they set *handedOver just before they return it to the gate. Unset, they
// are leaving another way: a panic unwinding through them, which keeps the
// record from the gate that would hand its call over, and the call does not
// run (agentcore answers it as fleet's own check failing,
// agentcore.NotRunCheckFailedRefusal). Nothing would settle the row, so it
// is settled here as not run for that reason. No recover: the panic goes on
// to agentcore's boundary unchanged once this returns.
func (a *approvalStager) settleRecordNotHandedOver(call recordKey, approvalID, runningText string, handedOver *bool) {
	if *handedOver {
		return
	}
	a.untrackRecord(call, approvalID)
	a.settleRefused(call.tool, approvalID, runningText, agentcore.NotRunCheckFailedRefusal)
}

// RecordActionResult implements agentcore.ActionResultRecorder: the call a
// notify-mode record (or an Autonomous receipt) announced has returned, and
// outcome is how the policy reads its result. The record said the call was
// running (store.NotifyRecordRunningPrefix); it now says what became of it,
// and the live card is told:
//
//   - A call that succeeded (agentcore.ActionSucceeded): the record says it
//     ran without asking, as a success (store.SetApprovalRecordRan,
//     tool.action_record_ran). For a tool in critical_tool_result_cards, the
//     outcome card its result carries is then stored on the record and
//     pushed to the live card as tool.action_record_card.
//   - A call that failed (agentcore.ActionFailed, a failure in its payload
//     included): the record says it ran without asking (the action did run)
//     as a failed outcome (is_err), so it no longer reads as a success to
//     any client (store.SetApprovalRecordFailed, tool.action_record_settled).
//   - A call whose outcome is unknown (agentcore.ActionOutcomeUnknown): the
//     record says so (store.SetApprovalRecordOutcomeUnknown,
//     tool.action_record_settled), its outcome not recorded, so a client
//     shows neither a success nor a failure, which would invite running it
//     again.
//
// A result for a call this stager recorded nothing for changes nothing.
func (a *approvalStager) RecordActionResult(toolName, toolCallID, rawInput, resultText string, outcome agentcore.ActionOutcome) {
	approvalID := a.takeRecord(recordKey{toolCallID: toolCallID, tool: toolName, rawInput: rawInput})
	if approvalID == "" {
		return
	}
	running := a.recordText(approvalID)
	ctx, cancel := a.recordWriteContext()
	defer cancel()
	if outcome == agentcore.ActionSucceeded && emailSendRefused(toolName, resultText) {
		// An answer the policy does not account as a failure (a status written
		// as text, say) but that says the email did not go out: the record says
		// what the result in the transcript does.
		outcome = agentcore.ActionFailed
		if emailRefusalOpen(toolName, resultText) {
			outcome = agentcore.ActionOutcomeUnknown
		}
	}
	switch outcome {
	case agentcore.ActionFailed:
		text, stored, err := a.store.SetApprovalRecordFailed(ctx, a.userEmail, approvalID)
		if !a.recordSettled(ctx, "failure", toolName, approvalID, running, stored, err) {
			return
		}
		a.emitUserScoped("tool.action_record_settled", map[string]any{
			"approval_id": approvalID,
			"tool":        toolName,
			"is_err":      true,
			"result_text": text,
		})
		return
	case agentcore.ActionOutcomeUnknown:
		text, stored, err := a.store.SetApprovalRecordOutcomeUnknown(ctx, a.userEmail, approvalID)
		if !a.recordSettled(ctx, "unknown outcome", toolName, approvalID, running, stored, err) {
			return
		}
		a.emitUserScoped("tool.action_record_settled", map[string]any{
			"approval_id":       approvalID,
			"tool":              toolName,
			"execution_unknown": true,
			"result_text":       text,
		})
		return
	case agentcore.ActionSucceeded:
	}
	text, stored, err := a.store.SetApprovalRecordRan(ctx, a.userEmail, approvalID)
	if !a.recordSettled(ctx, "success", toolName, approvalID, running, stored, err) {
		return
	}
	// A success of its own event, not tool.action_record_settled with is_err
	// false: a client from before running records reads every settled event
	// as a failure or an unknown outcome, and ignores an event it does not know.
	a.emitUserScoped("tool.action_record_ran", map[string]any{
		"approval_id": approvalID,
		"tool":        toolName,
		"result_text": text,
	})
	card := storeApprovalResultCard(ctx, a.store, a.userEmail, approvalID, toolName, withoutRetry(resultText))
	if card == nil {
		return
	}
	a.emitUserScoped("tool.action_record_card", map[string]any{
		"approval_id": approvalID,
		"tool":        toolName,
		"result_card": card,
	})
}

// RecordActionRefused implements agentcore.ActionRefusalRecorder: a call this
// stager recorded before it ran, as a notify-mode record (RecordAction) or an
// Autonomous receipt (recordAutonomousAction), was refused before it ran. Both
// records said the action was running without asking (the approval row
// approved with the running-record text, the live card "running without
// asking"). The record now holds the refusal the model read, as a failed
// outcome (is_err), under the refused-record prefix that keeps it a record
// (store.RefusedRecordText), and the live card is told
// (tool.action_record_settled). When the run's end refused the call
// (runEnded) the refusal is agentcore.NotRunRefusal, and when fleet's own
// checks of it panicked before it ran it is agentcore.NotRunCheckFailedRefusal:
// both mark the row not run for every reader (notRunResultTexts,
// approvalOutcomeFlags) and set not_run on the event, so the card says the
// action was not run rather than that it failed. Any other refusal (the tool's
// argument check, the turn journal, a later gate) reads as the failure it is.
// A call this stager recorded nothing for changes nothing.
//
// The row keeps status approved: that is the consent the mode gave, and the
// outcome flags, not the status, say what happened (approvalOutcomeFlags).
// Nothing is appended to the conversation's history: the refusal is the
// call's result in its own turn already.
func (a *approvalStager) RecordActionRefused(toolName, toolCallID, rawInput, refusal string, runEnded bool) {
	approvalID := a.takeRecord(recordKey{toolCallID: toolCallID, tool: toolName, rawInput: rawInput})
	if approvalID == "" {
		return
	}
	text := strings.TrimSpace(refusal)
	if runEnded || text == "" {
		text = agentcore.NotRunRefusal
	}
	a.settleRefused(toolName, approvalID, a.recordText(approvalID), text)
}

// settleRefused rewrites record row approvalID, whose call was refused before
// it ran, with refusal (RecordActionRefused says how), and tells the live
// card. runningText is the text the record was written with.
func (a *approvalStager) settleRefused(toolName, approvalID, runningText, text string) {
	ctx, cancel := a.recordWriteContext()
	defer cancel()
	stored, err := a.store.SetApprovalRecordRefused(ctx, a.userEmail, approvalID, text)
	if !a.recordSettled(ctx, "refusal", toolName, approvalID, runningText, stored, err) {
		return
	}
	payload := map[string]any{
		"approval_id": approvalID,
		"tool":        toolName,
		"result_text": store.RefusedRecordText(text),
		"is_err":      true,
	}
	if notRunResultTexts[store.RefusedRecordText(text)] {
		payload["not_run"] = true
	}
	a.emitUserScoped("tool.action_record_settled", payload)
}

// recordSettled logs a write that did not settle record row approvalID (what
// names it) and reports whether it did. A write that failed leaves the row
// running, so the record is settled for this process instead
// (unsettledRecord, with runningText, the text it was written with).
func (a *approvalStager) recordSettled(ctx context.Context, what, toolName, approvalID, runningText string, stored bool, err error) bool {
	if err != nil {
		logging.From(ctx).Error("approval record: "+what+" not stored", "tool", safe.LogSafe(toolName), "err", redactedForLog(err))
		a.unsettledRecord(toolName, approvalID, runningText)
		return false
	}
	if !stored {
		// The row is no longer the record this stager wrote (a result card
		// already settled it, or it was removed).
		logging.From(ctx).Warn("approval record: "+what+" not stored; the row is no longer a record", "tool", safe.LogSafe(toolName))
		return false
	}
	return true
}

// withoutRetry returns a notify call's result with its card's `retry` left
// out. A notify-mode tool runs without an approval, so "Retry failed" on its
// record would ask for a call that runs straight away, not for a new
// approval: a record never offers one. Anything that is not a card with a
// retry is returned unchanged (and then judged by extractResultCard).
func withoutRetry(text string) string {
	if len(text) > approvalResultMaxScanBytes {
		return text // extractResultCard ignores it; never decode it here either
	}
	var top map[string]json.RawMessage
	if err := json.NewDecoder(strings.NewReader(strings.TrimSpace(text))).Decode(&top); err != nil {
		return text
	}
	raw, ok := top[resultCardKey]
	if !ok {
		return text
	}
	var card map[string]json.RawMessage
	if err := json.Unmarshal(raw, &card); err != nil {
		return text
	}
	if _, has := card["retry"]; !has {
		return text
	}
	delete(card, "retry")
	stripped, err := json.Marshal(card)
	if err != nil {
		return text
	}
	out, err := json.Marshal(map[string]json.RawMessage{resultCardKey: stripped})
	if err != nil {
		return text
	}
	return string(out)
}

// approvalResultCardPayload is the result card a client receives for a
// settled approval row, or nil. It is served only on a row whose outcome is a
// success fleet recorded (approved, is_err false: a finished call or a notify
// record), and re-validated on every read, so a row written by another
// version or edited by hand never puts an off-schema card on the wire, and a
// failed or unknown outcome never shows a card.
func (s *Server) approvalResultCardPayload(a *store.Approval) json.RawMessage {
	if a == nil || a.ResultCardJSON == "" || a.Status != "approved" {
		return nil
	}
	if flags := s.approvalOutcomeFlags(a); flags["is_err"] != false {
		return nil
	}
	card, canonical, err := parseApprovalResultCard([]byte(a.ResultCardJSON))
	if err != nil || bytes.Contains(canonical, []byte(redact.MarkerPrefix)) || tools.RedactionWouldAlter(canonical) {
		return nil
	}
	// A notify record never offers a retry (withoutRetry); a stored one is
	// not served either.
	if card.Retry != nil && isNotifyRecordResult(a.ResultText) {
		return nil
	}
	return canonical
}

// withApprovalResultCard adds the row's result card to a client payload when
// it has one. Without one the payload is unchanged.
func (s *Server) withApprovalResultCard(payload map[string]any, a *store.Approval) map[string]any {
	if card := s.approvalResultCardPayload(a); card != nil {
		payload["result_card"] = card
	}
	return payload
}
