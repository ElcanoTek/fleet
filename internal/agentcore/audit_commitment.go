package agentcore

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Typed critical-action commitment binding (#715) + payload-level failure
// detection (#716), ported from the v1 engine (cutlass orchestration.go,
// hardened there after real incidents; fleet #715).
//
// The audit token is NOT a bearer token. A confirm_audit that supplies the
// typed `critical_actions` field binds each approval to the FULL
// server-qualified tool name (mcp_<server>[_<variant>]_<tool>) and, when the
// entry provides them, to specific record ids (`deal_id` / `deal_ids`) and a
// value-set digest (`values_digest`). While such a commitment ledger is
// active, a critical call that matches no outstanding commitment is blocked,
// and a successful call can only discharge the commitment it actually
// matches — one approval can never ride to (or be silently consumed by) a
// same-suffix tool on a DIFFERENT server, a different client variant, or a
// different record. The JSON field names (deal_id/deal_ids/values_digest and
// the call-side values_sha256) are the wire contract the client bundles'
// protocols and MCP servers already emit; fleet keeps them verbatim even
// though the engine treats them as opaque record identifiers.
//
// Legacy free-text declarations (`critical_actions_being_unblocked`) carry no
// server identity and no record ids, so they keep the pre-existing
// suffix-scoped semantics as a FALLBACK for untyped audits only — see
// registerCommittedActions in audit.go.

// typedCommitment is one commitment registered from a typed critical_actions
// entry. It binds the audit's approval to the FULL tool name — server and
// client-variant prefix included — and, optionally, to specific record id(s).
type typedCommitment struct {
	// tool is the FULL declared tool name (e.g. "mcp_myserver_create_record").
	// Always server-qualified: registerCommittedActionsTyped drops bare or
	// unrecognized declarations fail-closed, so a typed commitment never
	// wildcards across servers sharing a suffix.
	tool string
	// suffix is the resolved critical-tool suffix; always non-empty.
	suffix string
	// dealID is the optional single-record binding from the entry's deal_id
	// field, normalized. When set, only a call whose deal_id (or a sibling
	// record-id key, see callDealID) equals it may ride and discharge this
	// commitment.
	dealID string
	// dealIDs is the batch binding from the entry's deal_ids field (one
	// commitment unit per id). nil for single-action commitments.
	dealIDs map[string]bool
	// digest is the batch values_digest binding, lowercased ("" = none).
	digest string
	// discharged tracks which bound record ids have already discharged, so
	// piecewise or re-run execution cannot double-discharge one record while a
	// sibling approved record silently stays undone.
	discharged map[string]bool
	// remaining is the outstanding count: 1 for single actions,
	// len(dealIDs) for batch entries.
	remaining int
	// initial is remaining at registration; remaining == initial means no
	// call has ever discharged any unit of this commitment (#1535).
	initial int
	// refusedRecords holds the record id of every same-tool call this
	// commitment's binding REFUSED while the call ended up BLOCKED ("" for a
	// record-less call). A later re-audit of the same tool that declares one
	// of those records — the binding the model actually tried — supersedes
	// this commitment when nothing has executed under it (#1535).
	refusedRecords map[string]bool
	// settledFailed marks an UNBOUND settleable-create commitment whose latest
	// attempt came back as a DEFINITIVE failure (audit_email_last.go): it
	// stays outstanding — a corrected retry may still discharge it — but no
	// longer holds the summary email back and, once that email has gone out,
	// no longer blocks finish. An ambiguous later attempt clears it again.
	settledFailed bool
	// failedIdentity is the record identity (name, else record id;
	// normalized) whose failed attempt settled this commitment, so a later
	// attempt for the SAME record updates this commitment rather than a
	// sibling's. "" when the call named none.
	failedIdentity string
	// dealName is the normalized record name an unbound create entry declared
	// (critical_actions[].deal_name). A named unit is bound to that record:
	// only an attempt carrying that name authorizes, discharges, settles or
	// unsettles it, and a re-audit restates it by name. "" = count-based.
	dealName string
}

// dischargePreference ranks this commitment, among equal-rank candidates, for
// a successful create attempt carrying identity: the unit declared with the
// record's name (3), the record's own settled-failed unit — its corrected retry
// (2), an unsettled unit (1), a sibling's settled failure (0). A fresh record's
// success therefore never erases a sibling's recorded failure, which would
// leave a never-attempted record's unit looking settled.
func (c *typedCommitment) dischargePreference(identity string) int {
	switch {
	case c.dealName != "":
		return 3
	case !c.settledFailed:
		return 1
	case identity != "" && c.failedIdentity == identity:
		return 2
	default:
		return 0
	}
}

// neverExecuted reports whether nothing has ever discharged any unit of this
// commitment.
func (c *typedCommitment) neverExecuted() bool {
	return c.remaining == c.initial && len(c.discharged) == 0
}

// noteRefused records that a same-tool call carrying dealID ("" = none) was
// refused by this commitment's binding and the call was BLOCKED overall.
func (c *typedCommitment) noteRefused(dealIDs ...string) {
	if c.refusedRecords == nil {
		c.refusedRecords = make(map[string]bool, len(dealIDs))
	}
	for _, id := range dealIDs {
		c.refusedRecords[id] = true
	}
}

// correctsRefusal reports whether fresh (a re-audit of the same tool)
// declares exactly the binding a call refused by this commitment carried:
// the correction loop the BLOCKED guidance prescribes. Only such a
// re-declaration may supersede a differently-bound commitment, and only one
// nothing has executed under — a legitimately pending obligation that no
// call ever collided with is never retired by a re-audit (#1535).
func (c *typedCommitment) correctsRefusal(fresh *typedCommitment) bool {
	if !c.neverExecuted() || len(c.refusedRecords) == 0 {
		return false
	}
	switch {
	case len(fresh.dealIDs) > 0:
		for id := range fresh.dealIDs {
			if c.refusedRecords[id] {
				return true
			}
		}
		return false
	case fresh.dealID != "":
		return c.refusedRecords[fresh.dealID]
	default:
		return c.refusedRecords[""]
	}
}

// coversOutstanding reports whether this (fresh) commitment's record binding
// re-declares every record a stale BATCH commitment still owes, so retiring
// the stale one drops no obligation. A non-batch stale commitment names at
// most one record, which the #1535 correction replaces by design, so it is
// always covered.
func (c *typedCommitment) coversOutstanding(old *typedCommitment) bool {
	for id := range old.dealIDs {
		if old.discharged[id] {
			continue
		}
		if !c.dealIDs[id] && c.dealID != id {
			return false
		}
	}
	return true
}

// nameMatches reports whether an executed toolName satisfies this
// commitment's tool binding: the exact declared full name, or — on the SAME
// server/variant — a policy-approved substitute (criticalToolSubstitutes) or
// a declared alias (critical_tool_aliases, #1604, either direction).
// Cross-server matching is refused: an approval for one server never matches
// another server's call even though both names end in the same critical
// suffix (or in aliased ones), and a base-server approval never matches a
// client-variant call.
func (c *typedCommitment) nameMatches(toolName string) bool {
	if toolName == c.tool && c.suffix != "" {
		return true
	}
	execSuffix := criticalSuffixFor(toolName)
	if execSuffix == "" {
		return false
	}
	if toolName == c.tool {
		return true
	}
	return criticalSuffixCovers(c.suffix, execSuffix) && sameToolServer(c.tool, toolName)
}

// allowsDeal reports whether this commitment's record binding covers a
// SINGLE-record call targeting dealID ("" = the call names no record). Fails
// closed: a record-bound commitment never covers a call whose record id is
// absent or different, and a batch-bound commitment covers only its approved,
// not-yet-discharged ids.
func (c *typedCommitment) allowsDeal(dealID string) bool {
	switch {
	case len(c.dealIDs) > 0:
		return dealID != "" && c.dealIDs[dealID] && !c.discharged[dealID]
	case c.dealID != "":
		return dealID != "" && dealID == c.dealID
	default:
		return true
	}
}

// hasDealBinding reports whether this commitment is bound to specific
// record(s) — a single deal_id or a deal_ids batch. Unbound commitments
// (creation tools with no record id) return false and are never superseded on
// re-audit: they carry no identity to match, and multi-record creation
// legitimately registers several unbound same-tool commitments in one audit.
func (c *typedCommitment) hasDealBinding() bool {
	return len(c.dealIDs) > 0 || c.dealID != ""
}

// sameDealSet reports whether two commitments target the identical record
// binding — the same batch id set, or the same single deal_id. Used to scope
// re-audit superseding strictly to same-family commitments so a re-audit can
// never silently retire an UNRELATED outstanding obligation.
func (c *typedCommitment) sameDealSet(other *typedCommitment) bool {
	if len(c.dealIDs) > 0 || len(other.dealIDs) > 0 {
		if len(c.dealIDs) != len(other.dealIDs) {
			return false
		}
		for id := range c.dealIDs {
			if !other.dealIDs[id] {
				return false
			}
		}
		return true
	}
	return c.dealID == other.dealID
}

// supersedesSameShape reports whether this fresh commitment retires old (a
// prior-envelope commitment for the same or an aliased tool) under the
// same-shape re-audit rule: both unbound, or both bound to the identical
// record set. An unbound settleable create never does: its re-declaration was
// already restated (restateUnboundEntry), so a fresh one is NEW work beyond
// what the batch holds, and retiring the batch's open (or settled-failed)
// units for it would drop real obligations.
func (c *typedCommitment) supersedesSameShape(old *typedCommitment) bool {
	if !c.hasDealBinding() && isSettleableCreateSuffix(c.suffix) {
		return false
	}
	return old.hasDealBinding() == c.hasDealBinding() && (!c.hasDealBinding() || old.sameDealSet(c))
}

// describe renders the commitment for enforcement messages and logs.
func (c *typedCommitment) describe() string {
	settled := ""
	if c.settledFailed {
		settled = " [failed definitively; settled]"
	}
	switch {
	case len(c.dealIDs) > 0:
		ids := make([]string, 0, len(c.dealIDs))
		for id := range c.dealIDs {
			if !c.discharged[id] {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		return fmt.Sprintf("%s (records %s)", c.tool, strings.Join(ids, ","))
	case c.dealID != "":
		return fmt.Sprintf("%s (record %s)", c.tool, c.dealID)
	case c.dealName != "":
		return fmt.Sprintf("%s (deal name %q)%s", c.tool, c.dealName, settled)
	default:
		return fmt.Sprintf("%s x%d%s", c.tool, c.remaining, settled)
	}
}

// criticalSuffixFor returns the critical-tool suffix a real tool name matches
// (exact name, or "_"+suffix tail), or "" if none. Unlike matchCriticalSuffix
// (a substring scan of a free-text declaration), this is the precise suffix
// for an actual tool name and is what typed registration and batch binding key
// on. The LONGEST matching suffix wins — the bundle-supplied suffix list has
// no guaranteed order, and a specific name (e.g. create_prepared_deal) must
// pin over a shorter one it happens to end with (create_deal).
func criticalSuffixFor(toolName string) string {
	best := ""
	policyMu.RLock()
	defer policyMu.RUnlock()
	for _, suffix := range activeCriticalSuffixes {
		if toolName != suffix && !strings.HasSuffix(toolName, "_"+suffix) {
			continue
		}
		if len(suffix) > len(best) {
			best = suffix
		}
	}
	return best
}

func (o *orchestrationState) criticalSuffixFor(toolName string) string {
	best := criticalSuffixFor(toolName)
	if o == nil || o.runCriticalTools == nil {
		return best
	}
	if s, ok := o.runCriticalTools[toolName]; ok && len(s) > len(best) {
		best = s
	}
	return best
}

// toolServerPrefix returns everything before toolName's critical suffix — the
// mcp_<server>[_<variant>]… portion that identifies WHICH MCP server (and
// client variant) the tool belongs to. "" when toolName has no critical suffix
// or IS the bare suffix (no server identity to compare).
func toolServerPrefix(toolName string) string {
	suffix := criticalSuffixFor(toolName)
	if suffix == "" || toolName == suffix {
		return ""
	}
	return strings.TrimSuffix(toolName, "_"+suffix)
}

// sameToolServer reports whether two full tool names live on the SAME MCP
// server/client-variant (identical prefixes before their critical suffixes).
// False when either carries no prefix — with no server identity we cannot
// prove they match, and callers fail closed.
func sameToolServer(a, b string) bool {
	pa, pb := toolServerPrefix(a), toolServerPrefix(b)
	return pa != "" && pa == pb
}

// CriticalAction identifies one critical ACTION: the server/variant prefix of
// the tool name (toolServerPrefix, "" for a bare suffix) and the alias class of
// its critical suffix (criticalAliasClassOf, critical_tool_aliases #1604). The
// two stay separate fields rather than one joined string: a join is ambiguous
// when one critical suffix ends in "_"+another alias class
// (mcp_x_bulk_create_deal vs mcp_x_bulk + create_deal_upload→create_deal), and
// such a collision would let a success on one action supersede a failure on
// another. Comparing the pair is exactly sameAliasedTool's rule.
type CriticalAction struct {
	Prefix string
	Class  string
}

// CriticalActionKey returns the critical action a tool name performs, and
// false for a tool that is not critical. Twins on the same server share a key —
// mcp_pages_update_page_data and mcp_pages_update_page_data_upload when the
// bundle aliases the two suffixes — while the same pair on another server, or
// on a client-variant seat, keys apart. A bare suffix (no server prefix) keys
// by its own name. With no aliases the class is the suffix itself, so each
// tool name is its own action. Exported for the
// scheduled driver, which judges "the last attempt at this action failed" per
// action, not per spelling of it.
func CriticalActionKey(toolName string) (CriticalAction, bool) {
	suffix := criticalSuffixFor(toolName)
	if suffix == "" {
		return CriticalAction{}, false
	}
	prefix := toolServerPrefix(toolName)
	if prefix == "" {
		// A bare suffix carries no server identity, so it cannot be proved to
		// share a server with its twin (sameToolServer fails closed on it):
		// each bare name is its own action.
		return CriticalAction{Class: toolName}, true
	}
	return CriticalAction{Prefix: prefix, Class: criticalAliasClassOf(suffix)}, true
}

// sameAliasedTool reports whether two full tool names are the same critical
// action: identical, or declared aliases (critical_tool_aliases, #1604) on the
// same server/variant — mcp_pages_update_page_data and
// mcp_pages_update_page_data_upload when the bundle aliases the two suffixes,
// never the same pair across two servers.
func sameAliasedTool(a, b string) bool {
	if a == b {
		return true
	}
	return criticalAliasesEquivalent(criticalSuffixFor(a), criticalSuffixFor(b)) && sameToolServer(a, b)
}

// sameOrStandInTool reports whether executed may complete a call blocked
// under pending: the same name, a declared alias twin, or a bundle-approved
// substitute — the latter two on the same server/variant only, exactly the
// names typedCommitment.nameMatches lets discharge pending's commitment.
func sameOrStandInTool(pending, executed string) bool {
	if sameAliasedTool(pending, executed) {
		return true
	}
	return substituteSatisfies(criticalSuffixFor(pending), criticalSuffixFor(executed)) && sameToolServer(pending, executed)
}

// unmarshalArgs decodes a tool call's JSON arguments with UseNumber so numeric
// record ids keep their exact digits. Plain json.Unmarshal decodes every
// number to float64, which silently rounds integers above 2^53 — a large
// numeric id would then fail to match its string binding and block a
// legitimate call. json.Number preserves the literal text.
func unmarshalArgs(rawInput string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(rawInput))
	dec.UseNumber()
	var args map[string]any
	if err := dec.Decode(&args); err != nil {
		return nil, err
	}
	return args, nil
}

// callRecordIDKeys are the argument keys a critical call's single-record
// identifier may arrive under. This is the wire contract of the cutlass-family
// bundle servers (each server names its primary identifier differently);
// deal_id is tried first, so a tool carrying several binds on it.
var callRecordIDKeys = []string{"deal_id", "internal_deal_id", "curated_id", "curated_deal_id", "rtd_id"}

// callDealID extracts the single record id a tool call targets, normalized;
// "" when the call names no record — or the args don't parse, which
// record-bound matching treats as ambiguous and fails closed on.
func callDealID(rawInput string) string {
	args, err := unmarshalArgs(rawInput)
	if err != nil {
		return ""
	}
	for _, key := range callRecordIDKeys {
		if v, ok := args[key]; ok && v != nil {
			if id := normalizeDealID(v); id != "" {
				return id
			}
		}
	}
	return ""
}

// batchDealIDs extracts the record ids a server-side batch call targets.
// Returns (normalized ids, true) when the raw tool input carries a non-empty
// "deal_ids" array; otherwise (nil, false) — a single-record call is not a
// batch and skips batch binding entirely.
func batchDealIDs(rawInput string) ([]string, bool) {
	args, err := unmarshalArgs(rawInput)
	if err != nil {
		return nil, false
	}
	list, ok := args["deal_ids"].([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(list))
	for _, v := range list {
		ids = append(ids, normalizeDealID(v))
	}
	return ids, true
}

// unbindableRecordKey is pendingRecordKey's answer for a batch that names a
// placeholder or empty member (deal_ids: ["n/a"]): such a set identifies no
// records, so it must never compare equal to another call's — two placeholder
// batches would otherwise both key "ids:" and a twin writing different records
// would clear the blocked call. Matching refuses it on either side.
const unbindableRecordKey = "\x00unbindable"

// pendingRecordKey renders a call's record binding for matching a pending
// (blocked pre-audit) entry against a later success: "ids:" plus the sorted
// deal_ids of a batch, "id:" plus the single-record id, "" when the call names
// no record, unbindableRecordKey for a batch with a member that names no
// record. Only an equal key other than unbindableRecordKey is the same record
// set.
func pendingRecordKey(rawInput string) string {
	if ids, ok := batchDealIDs(rawInput); ok {
		if slices.Contains(ids, "") {
			return unbindableRecordKey
		}
		sorted := append([]string(nil), ids...)
		sort.Strings(sorted)
		return "ids:" + strings.Join(sorted, "\x00")
	}
	if id := callDealID(rawInput); id != "" {
		return "id:" + id
	}
	return ""
}

// CallRecordBinding is a call's record binding for the scheduled driver: "id:"
// plus its deal_id (under the callRecordIDKeys wire contract), or "ids:" plus
// its sorted deal_ids set, "" when it names no record. Only an equal,
// non-empty binding proves two calls wrote the same record — the rule a
// verifier outage uses before a landed alias twin may supersede a failed
// attempt (#1604 applies the same rule to a blocked pre-audit call). Stricter
// than pendingRecordKey: a batch with any member that names no record ("n/a",
// an empty string) proves nothing and binds to "", so two placeholder batches
// never compare equal.
func CallRecordBinding(rawInput string) string {
	if ids, ok := batchDealIDs(rawInput); ok {
		for _, id := range ids {
			if id == "" {
				return ""
			}
		}
		sorted := append([]string(nil), ids...)
		sort.Strings(sorted)
		return "ids:" + strings.Join(sorted, "\x00")
	}
	if id := callDealID(rawInput); id != "" {
		return "id:" + id
	}
	return ""
}

// recordIDPlaceholders are the strings a model writes when an action names no
// record at all ("deal_id": "n/a" on a send_email audit). None of them can ever
// identify a real record, so binding a commitment to one produces an
// obligation no call can discharge: the real send is BLOCKED for lacking record
// "n/a", the BLOCKED text tells the model to re-declare, the re-declaration
// registers a second (unbound) commitment that the send then discharges, and
// the "n/a" one wedges finish enforcement — the 2026-09-17 Reklaim health-scan
// run ended as a failed audit over an email that had already gone out.
// Compared lowercased after trimming.
var recordIDPlaceholders = map[string]bool{
	"n/a": true, "na": true, "n.a.": true, "n.a": true,
	"none": true, "null": true, "nil": true,
	"-": true, "—": true, "–": true,
	"not applicable": true, "not_applicable": true, "not-applicable": true, "notapplicable": true,
}

// isRecordIDPlaceholder reports whether a normalized record id is one of the
// no-record placeholders above.
func isRecordIDPlaceholder(id string) bool {
	return recordIDPlaceholders[strings.ToLower(strings.TrimSpace(id))]
}

// declaredDealID normalizes a typed entry's single deal_id: trimmed, and ""
// for a placeholder, so the commitment registers UNBOUND (any single call of
// that tool may ride and discharge it) instead of bound to a record that does
// not exist.
func declaredDealID(raw string) string {
	id := strings.TrimSpace(raw)
	if isRecordIDPlaceholder(id) {
		return ""
	}
	return id
}

// declaredDealIDs normalizes a typed entry's deal_ids batch: trimmed, empty
// and placeholder entries dropped. An all-placeholder list yields nil, which
// registers the entry as a single unbound action rather than a batch bound to
// records that cannot be named.
func declaredDealIDs(raw []string) []string {
	var ids []string
	for _, r := range raw {
		if id := declaredDealID(r); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// normalizeDealID renders a record id to the canonical string used for
// approval matching. With UseNumber decoding (unmarshalArgs), JSON numbers
// arrive as json.Number and render via their exact literal text so large
// integer ids keep full precision; float64 is still handled for any legacy
// caller. An integral value renders without a decimal point so the call's
// 529786 and the audit's "529786" compare equal.
func normalizeDealID(v any) string {
	switch x := v.(type) {
	case string:
		// A call carrying "deal_id": "n/a" names no record: it may ride an
		// unbound commitment but never a record-bound one (allowsDeal fails
		// closed on ""), exactly as if the key were absent.
		if isRecordIDPlaceholder(x) {
			return ""
		}
		return strings.TrimSpace(x)
	case json.Number:
		// Fold an integral value to its canonical integer form so the three
		// wire representations of one id all match a single string binding:
		// exact large int "9007199254740993" (Int64 preserves full precision),
		// a float-formatted integral literal "529786.0", and the plain
		// "529786" all normalize identically. A genuinely fractional id (never
		// expected) falls through to its literal text.
		s := strings.TrimSpace(x.String())
		if i, err := x.Int64(); err == nil {
			return strconv.FormatInt(i, 10)
		}
		if f, err := x.Float64(); err == nil && f == float64(int64(f)) {
			return strconv.FormatInt(int64(f), 10)
		}
		return s
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil, bool, map[string]any, []any:
		// null, a boolean, an object or an array names no record. Rendering
		// it ("<nil>", "map[]") would give two such values the same non-empty
		// id and let them compare equal as if they named one record.
		return ""
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", x))
	}
}

// valuesDigestArg returns the lowercased values_sha256 a tool call carries, or "".
func valuesDigestArg(rawInput string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		return ""
	}
	if s, ok := args["values_sha256"].(string); ok {
		return strings.ToLower(strings.TrimSpace(s))
	}
	return ""
}

// mcpReportedFailure reports whether an MCP tool result PAYLOAD signals
// failure (#716) — a JSON object with a top-level "success": false (the
// cutlass-family MCP convention) or, absent a "success" field, a non-empty
// top-level "error". A tool can "run" with no transport error yet report a
// failure this way (e.g. an HTTP 400 surfaced as {"success": false, ...});
// the enforcement layer must not treat that as a discharged commitment.
// Tools that don't follow the convention (non-JSON, no "success" field and no
// "error", or success:true) are NOT failures, so accounting is unchanged for
// them. The whole payload is parsed (no size cap): a size cap here would fail
// OPEN — a large failure payload would read as "not a failure" and wrongly
// discharge a commitment.
func mcpReportedFailure(resultText string) bool {
	s := strings.TrimSpace(resultText)
	if s == "" || s[0] != '{' {
		return false
	}
	var probe struct {
		Success *bool `json:"success"`
		// RawMessage (not string): the "error" field may be a string OR an
		// object (e.g. {"message": "HTTP 400"}); a string typing would fail
		// the whole unmarshal and mask a success:false payload.
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(s), &probe); err != nil {
		return false
	}
	if probe.Success != nil {
		return !*probe.Success
	}
	// No explicit "success" field: a top-level non-empty "error" is the
	// convention for a failed call (e.g. an email server returning
	// {"error": "..."} with no success key). Treat it as a failure so it does
	// not wrongly discharge a critical-action commitment or bypass the retry
	// budget.
	e := strings.TrimSpace(string(probe.Error))
	return e != "" && e != "null" && e != `""`
}

// dealOutcome is one record's result parsed from a batch tool's RESULT.
type dealOutcome struct {
	dealID  string
	success bool
}

// parseDealOutcomes extracts per-record outcomes from a batch-shaped tool
// RESULT — a JSON object carrying `results: [{deal_id, success}, ...]` (the
// shape the bundle servers' batch tools return). Returns (outcomes, true)
// only when the shape is present and every entry has both fields; otherwise
// (nil, false) so the caller falls back to the single-call discharge path
// used by tools that don't follow this convention.
func parseDealOutcomes(resultText string) ([]dealOutcome, bool) {
	s := strings.TrimSpace(resultText)
	if s == "" || s[0] != '{' || len(s) > 8*1024*1024 {
		return nil, false
	}
	var probe struct {
		Results []struct {
			DealID  any   `json:"deal_id"`
			Success *bool `json:"success"`
		} `json:"results"`
	}
	// UseNumber so a large numeric deal_id in results[] keeps full precision
	// and matches the string binding it was approved under; normalizeDealID
	// handles the resulting json.Number.
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&probe); err != nil || len(probe.Results) == 0 {
		return nil, false
	}
	out := make([]dealOutcome, 0, len(probe.Results))
	for _, r := range probe.Results {
		if r.Success == nil || r.DealID == nil {
			return nil, false
		}
		out = append(out, dealOutcome{dealID: normalizeDealID(r.DealID), success: *r.Success})
	}
	return out, true
}

// resetBatchApprovals clears the batch record-id and values-digest approval
// state. Called on the first registering entry of every ACCEPTED audit
// envelope: batch approvals are envelope-scoped, never cumulative — but a
// rejected/zero-registering audit must leave them intact (see the lazy-reset
// comments in registerCommittedActionsTyped). Callers must hold o.mu.
func (o *orchestrationState) resetBatchApprovals() {
	o.approvedDealIDs = make(map[string]map[string]bool)
	o.approvedDigest = make(map[string]map[string]map[string]bool)
}

// unregisteredTypedActions returns the typed critical_actions entries that
// name a full server-qualified critical tool a NARROWED run did not register
// (narrowedMCPRoster, #1603); nil when the roster is not narrowed. The narrowing
// removed such a tool from every path to the model — direct, deferred and
// tool_call alike — so a call to it is refused, with a result naming the
// narrowing (#1744). An entry is accepted when a registered tool could
// discharge it anyway: the same name, or a same-server alias twin or approved
// substitute (the typedCommitment nameMatches rule), so a declaration naming
// the inline write is not refused when the run registered only its upload
// twin. Entries the full-name check in registerCommittedActionsTyped drops
// anyway (a bare suffix, a non-critical name) are left to it. Callers must
// hold o.mu.
func (o *orchestrationState) unregisteredTypedActions(actions []criticalActionStruct) []string {
	if o.narrowedMCPRoster == nil {
		return nil
	}
	var out []string
	for _, a := range actions {
		tool := strings.TrimSpace(a.Tool)
		suffix := o.criticalSuffixFor(tool)
		if suffix == "" || tool == suffix {
			continue
		}
		// A deal_ids list of placeholders only ("n/a") registers an unbound
		// commitment (declaredDealIDs), so it is a batch only when a real id
		// survives normalization.
		if o.narrowedStandIn(tool, suffix, len(declaredDealIDs(a.DealIDs)) > 0) != "" || slices.Contains(out, tool) {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// narrowedStandIn returns the registered tool that could discharge a typed
// commitment to tool (critical suffix suffix) in a narrowed run: tool itself,
// or a registered same-server tool whose suffix the commitment's covers
// (criticalSuffixCovers: a declared alias or an approved substitute); "" when
// none can. A batch declaration (deal_ids) takes an alias only: its approved
// record set is ledgered under the declared suffix's alias class, which
// checkBatchBinding reads back under the executing tool's class, so a
// substitute (another class) could never consume it. The lowest name wins, for
// a stable answer. Callers must hold o.mu.
func (o *orchestrationState) narrowedStandIn(tool, suffix string, batch bool) string {
	if o.narrowedMCPRoster[tool] {
		return tool
	}
	best := ""
	for registered := range o.narrowedMCPRoster {
		regSuffix := criticalSuffixFor(registered)
		if !sameToolServer(tool, registered) {
			continue
		}
		covers := criticalAliasesEquivalent(suffix, regSuffix) || (!batch && criticalSuffixCovers(suffix, regSuffix))
		if covers && (best == "" || registered < best) {
			best = registered
		}
	}
	return best
}

// standInClause is the sentence every "execute the outstanding commitment"
// instruction carries in a narrowed run whose declared tools are not all
// registered — the confirm_audit confirmation, the finish-enforcement nudge
// and the no-matching-commitment BLOCKED — naming the registered stand-in to
// call. Without it a later nudge sends the model back to a declared tool that
// the run refuses, and the run loops. "" when there is nothing to
// name. Callers must hold o.mu.
func (o *orchestrationState) standInClause() string {
	notes := o.narrowedStandInNotes()
	if len(notes) == 0 {
		return ""
	}
	if len(notes) == 1 {
		return " This run's tools are narrowed, and this declared tool is not in your tool list; call the " +
			"registered stand-in instead, with the records it declared: " + notes[0] + "."
	}
	return " This run's tools are narrowed, and these declared tools are not in your tool list; call the " +
		"registered stand-ins instead, with the records each declared: " + strings.Join(notes, ", ") + "."
}

// legacyStandInNote is narrowedStandInNotes' entry for an outstanding legacy
// commitment to suffix: "" when a registered tool carries suffix itself (the
// declared name is callable), else "suffix → <registered tool>" for the lowest
// registered tool of its alias class or an approved substitute, the tools
// markCommittedExecuted discharges it with. Callers must hold o.mu.
func (o *orchestrationState) legacyStandInNote(suffix string) string {
	best := ""
	for registered := range o.narrowedMCPRoster {
		regSuffix := criticalSuffixFor(registered)
		if regSuffix == suffix {
			return ""
		}
		covers := regSuffix != "" && (criticalAliasClassOf(regSuffix) == criticalAliasClassOf(suffix) || substituteSatisfies(suffix, regSuffix))
		if covers && (best == "" || registered < best) {
			best = registered
		}
	}
	if best == "" {
		return ""
	}
	return suffix + " → " + best
}

// narrowedStandInNotes names, for each outstanding typed commitment whose
// declared tool a narrowed run did not register (and each legacy commitment
// whose suffix no registered tool carries), the registered stand-in to call
// instead ("declared → stand-in"). confirm_audit appends them to its
// "execute exactly those calls" instruction, which would otherwise send the
// model to a tool the run refuses. nil when not narrowed.
// Callers must hold o.mu.
func (o *orchestrationState) narrowedStandInNotes() []string {
	if o.narrowedMCPRoster == nil {
		return nil
	}
	var notes []string
	// Legacy commitments are suffix-scoped: name a registered tool whose
	// suffix discharges one when none carries the declared suffix itself.
	for suffix := range o.committedCriticalActions {
		if o.legacyHeadroomFor(suffix) <= 0 {
			continue
		}
		if note := o.legacyStandInNote(suffix); note != "" && !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	for _, c := range o.typedCommitments {
		if c.remaining <= 0 || o.narrowedMCPRoster[c.tool] {
			continue
		}
		standIn := o.narrowedStandIn(c.tool, c.suffix, len(c.dealIDs) > 0)
		if note := c.tool + " → " + standIn; standIn != "" && !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	sort.Strings(notes)
	return notes
}

// unregisteredLegacyActions is unregisteredTypedActions for the legacy
// free-text critical_actions_being_unblocked field: the critical suffixes its
// declarations name (matchCriticalSuffix) that no tool the narrowed run
// registered carries, compared by alias class (criticalAliasClassOf) or by an
// approved substitute (substituteSatisfies) — the legacy commitment is
// suffix-scoped, and markCommittedExecuted discharges it by any registered
// tool of the class or any registered substitute, so only a suffix no
// registered tool covers is refused. nil when the roster is not narrowed. A
// declaration naming no critical suffix registers nothing and is left to
// registerCommittedActions. Callers must hold o.mu.
func (o *orchestrationState) unregisteredLegacyActions(declared []string) []string {
	if o.narrowedMCPRoster == nil {
		return nil
	}
	registered := make(map[string]bool, len(o.narrowedMCPRoster))
	for tool := range o.narrowedMCPRoster {
		if suffix := criticalSuffixFor(tool); suffix != "" {
			registered[suffix] = true
		}
	}
	covered := func(suffix string) bool {
		for r := range registered {
			if criticalAliasClassOf(r) == criticalAliasClassOf(suffix) || substituteSatisfies(suffix, r) {
				return true
			}
		}
		return false
	}
	var out []string
	for _, decl := range declared {
		suffix := matchCriticalSuffix(decl)
		if suffix == "" || slices.Contains(out, suffix) || covered(suffix) {
			continue
		}
		out = append(out, suffix)
	}
	return out
}

// unregisteredActionsRefusal is confirm_audit's answer to a declaration in
// field naming tools a narrowed run did not register (unregisteredTypedActions,
// unregisteredLegacyActions).
func unregisteredActionsRefusal(field string, tools []string) string {
	return fmt.Sprintf("Audit Rejected: %s names %s, which this run cannot call, and no tool it can call "+
		"stands in for them (an alias twin or an approved substitute on the same server). The run's MCP tools "+
		"are narrowed to the task's required tools, and a call to any other tool is refused, "+
		"so this approval could never be discharged. Declare only tools from your tool list and re-run "+
		"confirm_audit; a tool the task needs belongs in its EXECUTION REQUIREMENTS required_tools.",
		field, strings.Join(tools, ", "))
}

// registerCommittedActionsTyped records commitments from the typed
// critical_actions field, honoring per-entry deal_ids (batch) and
// values_digest (binding). A batch entry commits its suffix once PER record id
// and records the approved id set + digest, so the matching batch call is
// bound to exactly those records (see checkBatchBinding). A non-batch entry
// registers a single commitment.
//
// Each entry is recorded in the typedCommitments ledger keyed by the FULL
// declared tool name (and the optional deal_id single-record binding), so
// execution and discharge are bound to the exact server/variant/record the
// audit approved — not just the bare suffix (#715).
//
// FAIL CLOSED: a typed entry MUST name a full server-qualified critical tool.
// A bare suffix (e.g. "create_deal") or fuzzy text is DROPPED — it carries no
// server identity, so honoring it would silently wildcard the binding across
// every server sharing that suffix. The bundle protocols always emit full
// tool names, so a bare/fuzzy typed entry is a malformed or injected
// declaration.
//
// Returns the number of commitment units the declaration accounted for —
// newly registered plus restated (an unbound create entry a re-audit
// re-declared, see restateUnboundEntry). 0 means the declaration unlocks
// nothing: the caller refuses the audit when an entry was a malformed name for
// a critical tool, and accepts it when every entry was an ungated tool
// (isUngatedServerTool) or an explicit no-op. Callers must hold o.mu.
func (o *orchestrationState) registerCommittedActionsTyped(actions []criticalActionStruct) int {
	if o.committedCriticalActions == nil {
		o.committedCriticalActions = make(map[string]int)
	}
	// A fresh audit envelope REPLACES the batch-approval state: only records
	// declared in THIS envelope are batch-approved, so a superseded prior
	// envelope's ids cannot ride a new envelope's digest. The reset is LAZY —
	// it fires on the first entry that actually registers, NOT at entry: a
	// typed audit that resolves to ZERO commitments is REJECTED by the caller
	// and must be a true no-op, or it would wipe the ACTIVE envelope's
	// approvals (auditConfirmed stays true, the prior commitment stays
	// outstanding) and then false-block the legitimately-approved in-flight
	// batch.
	//
	// Snapshot the commitments that existed BEFORE this audit so re-audit
	// superseding (below) only retires PRIOR-envelope commitments — never one
	// registered in this same call. This is what lets multi-record creation
	// register several unbound same-tool commitments at once without them
	// cannibalising each other.
	preExisting := len(o.typedCommitments)
	// Unbound create re-declarations RESTATE rather than append or replace
	// (restateUnboundEntry): the returned count is registered + restated, so
	// an audit made only of restated entries is still accepted.
	unnamedLimit := o.batchRestateLimits(actions)
	declaredUnbound := make(map[string]int)
	registered, restated := 0, 0
	for _, a := range actions {
		tool := strings.TrimSpace(a.Tool)
		if tool == "" {
			continue
		}
		// Only a full server-qualified tool name is accepted in the typed
		// field. criticalSuffixFor returns non-empty AND tool != suffix
		// exactly when tool carries an mcp_<server>[_<variant>]_ prefix ahead
		// of the suffix. A bare suffix (tool == suffix) or an unrecognized
		// name is dropped fail-closed.
		suffix := o.criticalSuffixFor(tool)
		if o.isUngatedServerTool(tool) {
			o.log().Info("Enforcement: typed critical_action names a tool that needs no audit approval; nothing to register", "tool", tool)
			continue
		}
		if suffix == "" || tool == suffix {
			o.log().Warn("WARNING: dropping typed critical_action — not a full server-qualified MCP tool name (a bare suffix would wildcard across every server sharing it). Copy the literal tool name verbatim, e.g. \"mcp_myserver_create_record\".", "tool", tool, "audit_protocol_clause", o.auditProtocolClause())
			continue
		}
		// First entry that will register → this audit is ACCEPTED, so wipe the
		// prior envelope's batch approvals exactly once (lazy reset; a
		// rejected/zero-registering audit never reaches here).
		if registered+restated == 0 {
			o.resetBatchApprovals()
		}
		// Fresh audit envelope for this suffix → clear any per-record
		// discharge ledger left over from a prior batch on the same suffix.
		// The batch ledgers are keyed by alias class (criticalAliasClassOf,
		// the suffix itself when the bundle aliases it to nothing), so a
		// record set approved here binds a batch sent through an alias.
		batchKey := criticalAliasClassOf(suffix)
		delete(o.dischargedDeals, batchKey)
		dealName, restate := o.restateUnboundEntry(a, tool, suffix, unnamedLimit, declaredUnbound)
		if restate {
			restated++
			continue
		}
		// Placeholder record ids ("n/a", "none", …) name no record: the entry
		// registers unbound rather than bound to an id no call can carry.
		dealIDs := declaredDealIDs(a.DealIDs)
		dealID := declaredDealID(a.DealID)
		if len(dealIDs) == 0 && len(a.DealIDs) > 0 || dealID == "" && strings.TrimSpace(a.DealID) != "" {
			o.log().Info("Enforcement: typed critical_action declared a placeholder record id; registering it as an unbound action — omit deal_id for actions that name no record", "tool", tool, "deal_id", a.DealID, "deal_ids", a.DealIDs)
		}
		n := len(dealIDs)
		if n == 0 {
			n = 1
		}
		o.committedCriticalActions[suffix] += n
		registered += n
		if len(dealIDs) > 0 {
			if o.approvedDealIDs[batchKey] == nil {
				o.approvedDealIDs[batchKey] = make(map[string]bool)
			}
			// The digest requirement is recorded PER RECORD, from this
			// declaration: "" when it declared no values_digest. A class-wide
			// digest set would make an undigested batch fail against a twin's
			// digest for a different record set (#1604).
			if o.approvedDigest[batchKey] == nil {
				o.approvedDigest[batchKey] = make(map[string]map[string]bool)
			}
			digest := strings.ToLower(strings.TrimSpace(a.ValuesDigest))
			for _, id := range dealIDs {
				o.approvedDealIDs[batchKey][id] = true
				if o.approvedDigest[batchKey][id] == nil {
					o.approvedDigest[batchKey][id] = make(map[string]bool)
				}
				o.approvedDigest[batchKey][id][digest] = true
			}
		}
		tc := &typedCommitment{
			tool:      tool, // always full server-qualified (fail-closed above)
			suffix:    suffix,
			remaining: n,
			initial:   n,
			dealName:  dealName,
		}
		if len(dealIDs) > 0 {
			tc.dealIDs = make(map[string]bool, len(dealIDs))
			tc.discharged = make(map[string]bool, len(dealIDs))
			for _, id := range dealIDs {
				tc.dealIDs[id] = true
			}
			tc.digest = strings.ToLower(strings.TrimSpace(a.ValuesDigest))
		} else if dealID != "" {
			tc.dealID = dealID
		}
		// Supersede any OUTSTANDING prior-envelope commitment with the SAME
		// full tool name AND SAME record-set. A re-audit that corrects the
		// values_digest (same tool + same records, different digest) registers
		// a FRESH commitment; without retiring the stale one they double-count
		// and the legit batch call discharges the stale commitment, leaving
		// the fresh one outstanding forever → the finished task wedges on a
		// phantom obligation with no path but abort. Retiring the stale
		// commitment transfers the obligation to the fresh one (resetting
		// discharge progress — correct, the audit re-approved) and removes its
		// outstanding units from the suffix count. Scoped strictly to same
		// tool + same record-set (record-bound only) so a re-audit can NEVER
		// silently retire an unrelated obligation and escape finish
		// enforcement.
		//
		// The same applies to an UNBOUND re-audit of the same full tool (no
		// deal_id / deal_ids — creation tools, managed-data writes, sends):
		// an outstanding unbound prior-envelope commitment for that exact tool
		// is retired and its obligation transferred. Field case: a managed-data
		// write failed on stale_version, the model re-audited the same tool
		// before its one retry, the second commitment STACKED on the first,
		// the single successful retry discharged one, and the phantom kept
		// finish enforcement demanding a write that must not happen twice —
		// the run's only exit was an abort that recorded a live, correct page
		// as status: error. Same-envelope entries are still protected by the
		// preExisting snapshot, so multi-record creation can declare several
		// unbound same-tool commitments at once; and a record-bound prior
		// commitment is never retired by an unbound re-audit (or vice versa),
		// so the two shapes cannot cannibalise each other.
		//
		// Third shape (#1535): a prior-envelope commitment for the SAME full
		// tool whose binding REFUSED a call that was then BLOCKED, when the
		// re-audit declares the binding that refused call carried and
		// nothing has ever executed under the stale entry. Field case: the
		// audit bound a send to a record it could never carry ("n/a"), the
		// record-less send was BLOCKED and told to re-audit, the re-audit
		// named no record, the same-shape rule above did not retire the stale
		// entry, and the ledger showed both — the send discharged the fresh
		// one and the stale one wedged finish enforcement until the model
		// aborted a run whose email had gone out. That re-declaration is the
		// correction the BLOCKED guidance prescribes, not a second obligation.
		// Anything else keeps the strict same-shape rule: a differently-bound
		// commitment no call ever collided with is a legitimately pending
		// obligation, and retiring it would let the run finish without it.
		//
		// The refusal correction retires a stale BATCH commitment only when the
		// re-declaration covers every record it still owes (coversOutstanding).
		// A refused batch can straddle two declarations — inline A/B plus
		// upload C, a blocked upload for A/C — and a re-audit for A/C corrects
		// the A and C halves; retiring the whole A/B entry on the overlap would
		// drop B, whose mutation nothing has run or re-declared, and let finish
		// pass without it. Keeping the entry fails closed: B stays owed.
		//
		// "Same tool" includes a declared alias on the same server (#1604): a
		// re-audit that switches a write from inline to its upload twin is
		// correcting the transport of ONE action, and stacking the two would
		// leave the one the run did not use owed forever — the exact shape the
		// aliases exist to end.
		//
		// An unbound settleable create is the exception to the same-shape
		// rule (supersedesSameShape).
		for i := 0; i < preExisting; i++ {
			old := o.typedCommitments[i]
			if old.remaining <= 0 || !sameAliasedTool(old.tool, tc.tool) {
				continue
			}
			sameShape := tc.supersedesSameShape(old)
			corrects := old.correctsRefusal(tc) && tc.coversOutstanding(old)
			if !sameShape && !corrects {
				continue
			}
			if o.committedCriticalActions[old.suffix] >= old.remaining {
				o.committedCriticalActions[old.suffix] -= old.remaining
			} else {
				o.committedCriticalActions[old.suffix] = 0
			}
			shape := "same tool+record-set"
			switch {
			case old.tool != tc.tool:
				shape = "aliased tool on the same server (critical_tool_aliases)"
			case !sameShape:
				shape = "same tool, re-declared with the binding the earlier declaration refused; nothing executed under it"
			case !tc.hasDealBinding():
				shape = "same unbound tool"
			}
			o.log().Info("Enforcement: superseded stale commitment on re-audit; obligation transferred to the fresh approval", "commitment", old.describe(), "shape", shape)
			old.remaining = 0
		}
		o.typedCommitments = append(o.typedCommitments, tc)
		o.log().Info("Enforcement: registered committed critical action", "suffix", suffix, "tool", tool, "outstanding", o.committedCriticalActions[suffix])
	}
	return registered + restated
}

// serverQualifiedToolName matches a literal mcp_<server>_<tool> name: one token
// with a server segment, so neither a bare suffix nor prose.
var serverQualifiedToolName = regexp.MustCompile(`^mcp_[A-Za-z0-9-]+_[A-Za-z0-9_-]+$`)

// isUngatedServerTool reports whether tool is a well-formed server-qualified
// name the audit gate does not cover. Declaring one is harmless, not malformed:
// the model audited a write the bundle never marked critical, and it may simply
// call it. It is no authorization either; the typed gate still refuses every
// critical tool that was not registered. Callers must hold o.mu.
func (o *orchestrationState) isUngatedServerTool(tool string) bool {
	return o.criticalSuffixFor(tool) == "" && serverQualifiedToolName.MatchString(tool)
}

// ungatedTypedActions returns the distinct declared tools that need no audit
// approval (isUngatedServerTool) and that the run can call: a narrowed run's
// roster (#1603) leaves out the rest. Callers must hold o.mu.
func (o *orchestrationState) ungatedTypedActions(actions []criticalActionStruct) []string {
	var out []string
	for _, a := range actions {
		tool := strings.TrimSpace(a.Tool)
		if !o.isUngatedServerTool(tool) || slices.Contains(out, tool) ||
			o.narrowedMCPRoster != nil && !o.narrowedMCPRoster[tool] {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// markTypedExecuted discharges the best-matching outstanding typed commitment
// for an executed critical call, refusing cross-server / cross-variant /
// cross-record discharge. Returns true when a typed commitment was discharged.
// Callers must hold o.mu.
//
// Selection prefers the MOST specific match so a flexible commitment stays
// available for the work that actually needs it: exact-name + record-bound
// first, then exact-name unbound, then record-bound substitute matches, then
// the rest (same-server substitutes). Tie-break: on equal rank, prefer a
// commitment whose values_digest matches the executing call's callDigest,
// then the freshest (latest-registered) commitment — re-audit superseding
// already retires a stale same-family commitment at registration, so a live
// tie should not arise; this keeps discharge correct even if one ever did.
//
// identity is a create attempt's record identity (attemptIdentity; "" for
// every other call). A NAMED create unit is discharged only by an attempt
// carrying its name, and an attempt under a declared name never consumes
// another unit; between equal-rank unnamed units, dischargePreference picks
// the record's own settled-failed unit (its corrected retry) or an unsettled
// one before a sibling's settled failure.
func (o *orchestrationState) markTypedExecuted(toolName, dealID, callDigest, identity string) bool {
	declared := o.declaredDealName(toolName, identity)
	var chosen *typedCommitment
	chosenIdx, best, chosenPref := -1, 0, 0
	chosenDigestMatch := false
	for i, c := range o.typedCommitments {
		if c.remaining <= 0 || !c.nameMatches(toolName) || !c.allowsDeal(dealID) {
			continue
		}
		if c.dealName != identity && (c.dealName != "" || declared) {
			continue
		}
		// A values_digest-bound batch commitment is discharged only by a call
		// carrying ITS digest — the only call commitmentAuthorizes let ride it.
		// Without this, a record approved under two declarations (one per
		// alias twin, #1604, or two batches of one tool) could be credited to
		// the exact-name declaration by rank while the call actually rode the
		// other one's digest, leaving the action that ran still owed and
		// retiring the one that did not.
		if len(c.dealIDs) > 0 && c.digest != "" && c.digest != callDigest {
			continue
		}
		exact := c.tool == toolName
		bound := c.hasDealBinding()
		rank := 1
		switch {
		case exact && bound:
			rank = 4
		case exact:
			rank = 3
		case bound:
			rank = 2
		}
		digestMatch := c.digest != "" && c.digest == callDigest
		pref := c.dischargePreference(identity)
		better := false
		switch {
		case rank != best:
			better = rank > best
		case pref != chosenPref:
			better = pref > chosenPref
		case digestMatch != chosenDigestMatch:
			better = digestMatch // digest-matching commitment wins the tie
		default:
			better = i > chosenIdx // else the freshest (latest) wins
		}
		if chosen == nil || better {
			best, chosen, chosenIdx, chosenDigestMatch, chosenPref = rank, c, i, digestMatch, pref
		}
	}
	if chosen == nil {
		return false
	}
	if len(chosen.dealIDs) > 0 && dealID != "" {
		if chosen.discharged == nil {
			chosen.discharged = make(map[string]bool)
		}
		chosen.discharged[dealID] = true
	}
	chosen.remaining--
	if chosen.remaining <= 0 {
		chosen.settledFailed, chosen.failedIdentity = false, ""
	}
	if o.committedCriticalActions[chosen.suffix] > 0 {
		o.committedCriticalActions[chosen.suffix]--
	}
	o.log().Info("Enforcement: typed commitment discharged", "commitment", chosen.describe(), "tool", toolName, "record", dealID, "remaining", chosen.remaining, "outstanding_on_suffix", o.committedCriticalActions[chosen.suffix], "suffix", chosen.suffix)
	return true
}

// legacyHeadroomFor returns how many outstanding commitments for suffix are
// NOT owned by typed commitments — i.e. the portion registered through the
// legacy free-text path that suffix-level matching may still authorize or
// discharge. Callers must hold o.mu.
func (o *orchestrationState) legacyHeadroomFor(suffix string) int {
	n := o.committedCriticalActions[suffix]
	for _, c := range o.typedCommitments {
		if c.suffix == suffix && c.remaining > 0 {
			n -= c.remaining
		}
	}
	return n
}

// legacySuffixAuthorized reports whether suffix-level (free-text) commitments
// have headroom for a call with this suffix — directly, or as an approved
// substitute of an outstanding legacy commitment. Headroom excludes the
// portion owned by typed commitments, so a wrong-server call that failed
// typed matching can never ride (or later discharge) a typed commitment's
// count. Callers must hold o.mu.
func (o *orchestrationState) legacySuffixAuthorized(execSuffix string) bool {
	if execSuffix == "" {
		return false
	}
	if o.legacyHeadroomFor(execSuffix) > 0 {
		return true
	}
	for suffix := range o.committedCriticalActions {
		if criticalSuffixCovers(suffix, execSuffix) && o.legacyHeadroomFor(suffix) > 0 {
			return true
		}
	}
	return false
}

// hasSingleDealCommitment reports whether an outstanding record-bound
// commitment on toolName explicitly authorizes discharging dealID from a
// single-record (non-deal_ids) call whose response uses a per-record results[]
// envelope. A single-record canary declared alongside a batch on the same
// suffix (e.g. {tool: T, deal_id: "1"} + {tool: T, deal_ids: ["2","3"]}) is not
// in the batch-approved set o.approvedDealIDs[suffix], which only records
// deal_ids declarations for checkBatchBinding. Unbound commitments are
// deliberately excluded so a record-less call cannot ride an unbound unit and
// discharge a sibling record-bound commitment via a results[] echo. Callers
// must hold o.mu.
func (o *orchestrationState) hasSingleDealCommitment(toolName, dealID string) bool {
	if dealID == "" {
		return false
	}
	for _, c := range o.typedCommitments {
		if c.remaining <= 0 || !c.nameMatches(toolName) {
			continue
		}
		if c.dealID == dealID {
			return true
		}
		if len(c.dealIDs) > 0 && c.digest == "" && c.dealIDs[dealID] && !c.discharged[dealID] {
			return true
		}
	}
	return false
}

// outstandingCommitmentSummary renders every outstanding commitment for
// enforcement messages, sorted for determinism. Callers must hold o.mu.
func (o *orchestrationState) outstandingCommitmentSummary() []string {
	var out []string
	for _, c := range o.typedCommitments {
		if c.remaining > 0 {
			out = append(out, c.describe())
		}
	}
	for suffix := range o.committedCriticalActions {
		if headroom := o.legacyHeadroomFor(suffix); headroom > 0 {
			out = append(out, fmt.Sprintf("%s x%d", suffix, headroom))
		}
	}
	sort.Strings(out)
	return out
}

// checkBatchBinding gates a critical call carrying deal_ids (a server-side
// batch): it is allowed only over the records the audit approved — and, when
// the audit declared a value-set digest, only with that exact values_sha256.
// This is what stops one audit approval from silently authorizing a batch
// over records (or a value list) the audit never saw. Single-record calls
// carry no deal_ids and skip this entirely. Callers must hold o.mu and have
// verified auditConfirmed (the audit gate already blocked unaudited critical
// calls).
func (o *orchestrationState) checkBatchBinding(toolName, rawInput string) (bool, string) {
	dealIDs, isBatch := batchDealIDs(rawInput)
	if !isBatch {
		return false, ""
	}
	suffix := criticalAliasClassOf(criticalSuffixFor(toolName))
	approved := o.approvedDealIDs[suffix]
	for _, id := range dealIDs {
		if !approved[id] {
			o.log().Info("Enforcement: Blocking batch — record not in the approved set", "tool", toolName, "record", id)
			return true, fmt.Sprintf("BLOCKED: batch '%s' targets record %q, which is not in the "+
				"confirm_audit-approved set for this tool. Re-run confirm_audit declaring every "+
				"deal_id in a typed critical_actions entry, or narrow the batch to the approved records.",
				toolName, id)
		}
	}
	// Each record carries the digest(s) its own declaration(s) required, ""
	// meaning one declared it with no values_digest. A record is satisfied by
	// an undigested declaration or by the call's exact digest; the
	// per-commitment check in commitmentAuthorizes then binds the whole call
	// to ONE declaration's records and digest.
	got := valuesDigestArg(rawInput)
	for _, id := range dealIDs {
		if wants := o.approvedDigest[suffix][id]; len(wants) > 0 && !wants[""] && !wants[got] {
			o.log().Info("Enforcement: Blocking batch — values_sha256 is not an approved digest for the record", "tool", toolName, "values_sha256", got, "record", id)
			return true, fmt.Sprintf("BLOCKED: batch '%s' values_sha256 does not match the "+
				"audit-approved digest. The approved value list differs from the one being applied — "+
				"re-audit with the correct values_digest.", toolName)
		}
	}
	if blocked, msg := o.checkBatchCanary(toolName, rawInput, dealIDs); blocked {
		o.log().Info("Enforcement: Blocking batch — no successful single-record canary for this action+shape yet", "tool", toolName)
		return true, msg
	}
	return false, ""
}

// commitmentAuthorizes reports whether an outstanding commitment covers a
// critical call, failing closed when none does. Typed commitments require the
// executed tool's FULL name to match (or a same-server substitute) plus
// record-binding compatibility; legacy free-text commitments carry only a
// bare suffix — no server identity, no record ids — so they authorize by
// suffix (and approved substitutes) exactly as before, but never a
// server-side batch: batch approval requires typed deal_ids. Callers must
// hold o.mu.
func (o *orchestrationState) commitmentAuthorizes(toolName, rawInput string) (bool, string) {
	batchIDs, isBatch := batchDealIDs(rawInput)
	singleID := callDealID(rawInput)
	digest := valuesDigestArg(rawInput)
	// Name-bound creates: a NAMED unit is ridden only by a single-record call
	// whose readable record name is exactly its deal_name — whatever the
	// executed member of the family (a same-server substitute or alias twin
	// included), and never by a call that names no record (no name key, or a
	// prepared_deal_id no prepare step returned): that call cannot prove it
	// targets the audited record, and markTypedExecuted would then refuse to
	// discharge the unit after the write. Unnamed units keep the count-based
	// behavior, except that a settleable create under a DECLARED name never
	// rides one (it must ride its own unit).
	attemptedName := ""
	if !isBatch {
		attemptedName = o.attemptDealName(rawInput)
	}
	dealName := ""
	if isSettleableCreateSuffix(criticalSuffixFor(toolName)) {
		dealName = attemptedName
	}
	declared := o.declaredDealName(toolName, dealName)
	var namedRefused []string

	// Same-tool commitments whose binding refused this call. Noted only if
	// the call ends BLOCKED (no commitment authorized it): a re-audit of the
	// same tool declaring the refused binding may then supersede them (#1535).
	// A name-bound refusal is deliberately NOT noted: #1535's unbound
	// correction would let a re-audit naming one record retire every named
	// unit the call collided with.
	var refusedBy []*typedCommitment
	for _, c := range o.typedCommitments {
		if c.remaining <= 0 || !c.nameMatches(toolName) {
			continue
		}
		if c.dealName != "" && !isBatch && c.dealName != attemptedName {
			namedRefused = append(namedRefused, c.dealName)
			continue
		}
		if c.dealName == "" && declared {
			continue
		}
		if isBatch {
			if len(c.dealIDs) == 0 {
				refusedBy = append(refusedBy, c)
				continue // a batch call needs a batch-bound commitment
			}
			covered := true
			for _, id := range batchIDs {
				if !c.dealIDs[id] {
					covered = false
					break
				}
			}
			if !covered || (c.digest != "" && digest != c.digest) {
				refusedBy = append(refusedBy, c)
				continue
			}
			return true, ""
		}
		// A digest-bound BATCH commitment may ONLY be discharged by a
		// whole-batch call whose values_sha256 matches the approved digest.
		// A single-record call carries no batch digest, so authorizing it here
		// (via id membership alone) would let an approved record be mutated
		// with UN-verified values. Fail closed and steer the agent to the
		// batch call. This is deliberately conservative — no partial-digest
		// verification is attempted.
		if len(c.dealIDs) > 0 && c.digest != "" {
			if singleID != "" && c.dealIDs[singleID] && !c.discharged[singleID] {
				o.log().Info("Enforcement: Blocking single-record call — record is bound to a values_digest batch commitment; only the whole-batch call (deal_ids + matching values_sha256) may discharge it", "tool", toolName, "record", singleID)
				return false, fmt.Sprintf("BLOCKED: '%s' targeting record %q is part of a values_digest-bound "+
					"batch commitment, so a bare single-record call cannot prove the approved values. To CANARY "+
					"this record, call it as a ONE-record batch instead — deal_ids=[%q] with the matching "+
					"values_sha256 — which IS accepted as the canary (no re-audit needed). Inspect its read-back, "+
					"then issue the full batch (all deal_ids + the same values_sha256).",
					toolName, singleID, singleID)
			}
			continue
		}
		if c.allowsDeal(singleID) {
			return true, ""
		}
		refusedBy = append(refusedBy, c)
	}

	if !isBatch && o.legacySuffixAuthorized(o.criticalSuffixFor(toolName)) {
		return true, ""
	}
	if len(namedRefused) > 0 {
		return false, namedCreateRefusal(o.log(), toolName, attemptedName, namedRefused)
	}

	refused := []string{singleID}
	if isBatch {
		refused = batchIDs
	}
	for _, c := range refusedBy {
		c.noteRefused(refused...)
	}

	target := ""
	switch {
	case isBatch:
		target = fmt.Sprintf(" (deal_ids %v)", batchIDs)
	case singleID != "":
		target = fmt.Sprintf(" (record %s)", singleID)
	}
	o.log().Info("Enforcement: Blocking tool — no outstanding audited commitment matches (#715)", "tool", toolName, "target", target)
	return false, fmt.Sprintf("BLOCKED: '%s'%s matches no outstanding audited commitment. The confirm_audit "+
		"approval is bound to the exact tool name (server and client-variant prefix included) and its declared "+
		"record ids — a call on a different MCP server, a different client variant, or a different record "+
		"cannot ride this audit. Outstanding: %s. Execute what was committed exactly as declared; if this "+
		"call is genuinely required, re-run confirm_audit declaring it in typed critical_actions (tool + deal_id) — "+
		"a re-audit of the same tool with the binding this call carried supersedes the declaration that refused it, "+
		"provided nothing has executed under that declaration, so the stale entry will not stack — "+
		"or abort via confirm_audit(success=false, user_visible_summary=...).%s",
		toolName, target, strings.Join(o.outstandingCommitmentSummary(), "; "), o.standInClause())
}
