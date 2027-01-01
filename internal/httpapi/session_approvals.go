package httpapi

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ElcanoTek/fleet/internal/approvalglob"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// SessionApprovalPolicy is a per-conversation pre-decision a user set during the
// current session — "approve/deny all <tool>" — so subsequent matching calls
// skip the approval card (#300).
type SessionApprovalPolicy struct {
	Mode      string // "approve" | "deny"
	Pattern   string // "" = all calls; "argName=glob" = scoped to a matching argument
	CreatedAt time.Time
}

// SessionApprovalRegistry is a process-level, in-memory index of per-conversation
// pre-approvals. Intentionally NOT persisted: pre-approvals are a UX convenience
// for the current session, not a durable authorization grant — they are lost on
// restart by design (a durable bypass belongs in the client-config allow-list).
//
// A decision is often recorded long after the click that made it: an approved
// call records its "for this chat" choice only when the call ends. Every
// Forget* (which revokeChatWideDecisions, the one place access changes
// revoke decisions, calls) drops the decisions recorded so far AND marks the decisions still
// in flight (pending, see Claim) that it would have dropped, so a decision
// the click made before a revocation is never recorded after it, whatever
// access the person has regained by the time the call ends.
type SessionApprovalRegistry struct {
	mu      sync.Mutex
	entries map[string][]SessionApprovalPolicy // convID + "\x00" + toolName → policies
	pending map[*SessionDecisionClaim]struct{}
}

// SessionDecisionClaim is a "for this chat" decision on its way to being
// recorded: taken (Claim) before the click's access check, recorded with
// RegisterClaimed or dropped with Release. A Forget* that covers its chat and
// person while it is pending revokes it, and a revoked claim records
// nothing. Guarded by the registry's mu.
type SessionDecisionClaim struct {
	convID    string
	userEmail string
	userKey   string // pgtext.EmailKey(userEmail), what the Forget*s compare
	revoked   bool
}

// NewSessionApprovalRegistry builds an empty registry.
func NewSessionApprovalRegistry() *SessionApprovalRegistry {
	return &SessionApprovalRegistry{entries: map[string][]SessionApprovalPolicy{}, pending: map[*SessionDecisionClaim]struct{}{}}
}

// Claim starts a decision of userEmail in convID: take it before reading the
// person's access for the click, so every revocation that click's read did
// not see revokes it. Release it unless RegisterClaimed consumed it. Nil-safe
// (a nil registry gives a nil claim, which records nothing).
func (r *SessionApprovalRegistry) Claim(convID, userEmail string) *SessionDecisionClaim {
	if r == nil {
		return nil
	}
	c := &SessionDecisionClaim{convID: convID, userEmail: userEmail, userKey: pgtext.EmailKey(userEmail)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == nil {
		r.pending = map[*SessionDecisionClaim]struct{}{}
	}
	r.pending[c] = struct{}{}
	return c
}

// RegisterClaimed records p for the claim's chat and person, unless a
// Forget* revoked the claim or it was already released, and reports whether
// it did. Either way the claim is spent. Nil-safe.
func (r *SessionApprovalRegistry) RegisterClaimed(c *SessionDecisionClaim, toolName string, p SessionApprovalPolicy) bool {
	if r == nil || c == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pending[c]; !ok || c.revoked {
		delete(r.pending, c)
		return false
	}
	delete(r.pending, c)
	k := sessionKey(c.convID, c.userEmail, toolName)
	r.entries[k] = append(r.entries[k], p)
	return true
}

// Release drops a claim that will record nothing. Releasing a spent claim
// does nothing. Nil-safe.
func (r *SessionApprovalRegistry) Release(c *SessionDecisionClaim) {
	if r == nil || c == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, c)
}

// revokePendingLocked revokes every pending claim drop says a Forget* covers.
// r.mu must be held.
func (r *SessionApprovalRegistry) revokePendingLocked(drop func(c *SessionDecisionClaim) bool) {
	for c := range r.pending {
		if drop(c) {
			c.revoked = true
		}
	}
}

func sessionKey(convID, userEmail, toolName string) string {
	return convID + "\x00" + pgtext.EmailKey(userEmail) + "\x00" + toolName
}

// Register records a pre-decision for (convID, toolName). Nil-safe.
func (r *SessionApprovalRegistry) Register(convID, toolName string, p SessionApprovalPolicy) {
	r.RegisterForUser(convID, "", toolName, p)
}

// RegisterForUser records a pre-decision scoped to (convID, userEmail, toolName)
// so one multiplayer participant's session decision never governs another
// participant's tool calls. Nil-safe.
func (r *SessionApprovalRegistry) RegisterForUser(convID, userEmail, toolName string, p SessionApprovalPolicy) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := sessionKey(convID, userEmail, toolName)
	r.entries[k] = append(r.entries[k], p)
}

// Forget drops every pre-decision recorded for convID. Called when the
// conversation is deleted: the registry lives for the whole process and, with
// nothing ever removing entries, every "approve/deny all" click accumulated
// until restart. Nil-safe.
func (r *SessionApprovalRegistry) Forget(convID string) {
	if r == nil {
		return
	}
	prefix := convID + "\x00"
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.entries {
		if strings.HasPrefix(k, prefix) {
			delete(r.entries, k)
		}
	}
	r.revokePendingLocked(func(c *SessionDecisionClaim) bool { return c.convID == convID })
}

// ForgetUser drops every pre-decision recorded for userEmail across all
// conversations. Nil-safe.
func (r *SessionApprovalRegistry) ForgetUser(userEmail string) {
	if r == nil {
		return
	}
	userKey := pgtext.EmailKey(userEmail)
	if userKey == "" {
		return
	}
	needle := "\x00" + userKey + "\x00"
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revokePendingLocked(func(c *SessionDecisionClaim) bool { return c.userKey == userKey })
	for k := range r.entries {
		if strings.Contains(k, needle) {
			delete(r.entries, k)
		}
	}
}

// ForgetUserIn drops userEmail's pre-decisions in convID, recorded or in
// flight. Nil-safe.
func (r *SessionApprovalRegistry) ForgetUserIn(convID, userEmail string) {
	if r == nil || convID == "" {
		return
	}
	userKey := pgtext.EmailKey(userEmail)
	if userKey == "" {
		return
	}
	prefix := convID + "\x00" + userKey + "\x00"
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revokePendingLocked(func(c *SessionDecisionClaim) bool { return c.convID == convID && c.userKey == userKey })
	for k := range r.entries {
		if strings.HasPrefix(k, prefix) {
			delete(r.entries, k)
		}
	}
}

// Holders lists the people (pgtext.EmailKey) holding a pre-decision in
// convID, recorded or in flight (a pending claim not yet revoked), sorted.
// User-agnostic entries (no person) are not listed. Nil-safe.
func (r *SessionApprovalRegistry) Holders(convID string) []string {
	if r == nil || convID == "" {
		return nil
	}
	prefix := convID + "\x00"
	seen := map[string]bool{}
	r.mu.Lock()
	for k := range r.entries {
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			if user, _, ok := strings.Cut(rest, "\x00"); ok && user != "" {
				seen[user] = true
			}
		}
	}
	for c := range r.pending {
		if c.convID == convID && c.userKey != "" && !c.revoked {
			seen[c.userKey] = true
		}
	}
	r.mu.Unlock()
	return sortedKeys(seen)
}

// ConvIDs lists the chats holding a pre-decision of anyone, recorded or in
// flight, sorted; with users given, only the chats where one of them holds
// one. Nil-safe.
func (r *SessionApprovalRegistry) ConvIDs(users ...string) []string {
	if r == nil {
		return nil
	}
	only := map[string]bool{}
	for _, u := range users {
		if k := pgtext.EmailKey(u); k != "" {
			only[k] = true
		}
	}
	if len(users) > 0 && len(only) == 0 {
		return nil
	}
	want := func(userKey string) bool { return len(only) == 0 || only[userKey] }
	seen := map[string]bool{}
	r.mu.Lock()
	for k := range r.entries {
		parts := strings.SplitN(k, "\x00", 3)
		if len(parts) == 3 && parts[0] != "" && want(parts[1]) {
			seen[parts[0]] = true
		}
	}
	for c := range r.pending {
		if c.convID != "" && !c.revoked && want(c.userKey) {
			seen[c.convID] = true
		}
	}
	r.mu.Unlock()
	return sortedKeys(seen)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Match returns the first policy covering (convID, toolName, rawInput), or
// ok=false when none applies. A "" pattern matches every call; "argName=glob"
// matches when the call's argName argument matches glob, the name read
// ignoring case and the glob as approvalglob reads it for the policy's mode
// (policyMatches). DENY policies are evaluated before APPROVE so an explicit
// pre-denial always wins.
func (r *SessionApprovalRegistry) Match(convID, toolName, rawInput string) (SessionApprovalPolicy, bool) {
	return r.MatchForUser(convID, "", toolName, rawInput)
}

// MatchForUser returns the first policy covering (convID, userEmail, toolName, rawInput),
// falling back to user-agnostic policies registered with userEmail="" in unit tests.
func (r *SessionApprovalRegistry) MatchForUser(convID, userEmail, toolName, rawInput string) (SessionApprovalPolicy, bool) {
	if r == nil {
		return SessionApprovalPolicy{}, false
	}
	r.mu.Lock()
	policies := append([]SessionApprovalPolicy(nil), r.entries[sessionKey(convID, userEmail, toolName)]...)
	if strings.TrimSpace(userEmail) != "" {
		policies = append(policies, r.entries[sessionKey(convID, "", toolName)]...)
	}
	r.mu.Unlock()
	if len(policies) == 0 {
		return SessionApprovalPolicy{}, false
	}
	in := parseCallInput(rawInput)
	// Deny wins: scan denies first, then approves.
	for _, want := range [...]string{"deny", "approve"} {
		for _, p := range policies {
			if p.Mode == want && policyMatches(p, in, toolName) {
				return p, true
			}
		}
	}
	return SessionApprovalPolicy{}, false
}

// callArg is one top-level argument of a tool call, as written.
type callArg struct {
	name  string
	value any
}

// callInput is a tool call's top-level arguments in the order written, every
// duplicate kept (a map decode keeps only the last of an exact name). object
// is false when the input is not a valid JSON object. Such a call has no
// argument a pattern could name (a tool's decode refuses it or, for null,
// reads none), so only an all-calls policy covers it.
type callInput struct {
	object bool
	args   []callArg
}

// parseCallInput reads rawInput's top-level arguments. Numbers stay
// json.Number, so a number no float64 holds (1e400), which a tool's struct
// decode skips in a field it does not have, does not hide the other
// arguments.
func parseCallInput(rawInput string) callInput {
	if !json.Valid([]byte(rawInput)) {
		return callInput{}
	}
	dec := json.NewDecoder(strings.NewReader(rawInput))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return callInput{}
	}
	in := callInput{object: true}
	for dec.More() {
		tok, err := dec.Token()
		name, isName := tok.(string)
		if err != nil || !isName {
			return callInput{}
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return callInput{}
		}
		in.args = append(in.args, callArg{name: name, value: v})
	}
	return in
}

// policyMatches reports whether a policy applies to a call.
//
// A pattern names an argument the way the tools read it. A Go tool decodes
// its arguments with encoding/json, which matches a name ignoring case (with
// Unicode case folding, as strings.EqualFold does) and keeps the last
// spelling; a tool that reads names exactly, such as an MCP server, reads
// its own one of them. So the pattern is checked against every spelling of
// the name in the call: a deny matches when any of them matches, an approve
// only when all of them do. Whichever spelling the tool reads, a deny that
// names it applies, and an approve covers only a value it was given for.
//
// The glob is read the same way round (approvalglob): in a deny, '*' and '?'
// may match '/' ("rm *" covers "rm -rf /tmp/x"); in an approve they stop at
// '/', as path.Match reads them.
//
// For the browser tools, whose actions have aliases ("live" runs
// "start_session"), an action pattern also matches the call's canonical
// action, and an alias in the pattern stands for its canonical action, so a
// session deny of start_session catches every spelling of it.
func policyMatches(p SessionApprovalPolicy, in callInput, toolName string) bool {
	if p.Pattern == "" {
		return true
	}
	eq := strings.IndexByte(p.Pattern, '=')
	if eq <= 0 {
		return false
	}
	argName, glob := p.Pattern[:eq], p.Pattern[eq+1:]
	values := patternValues(in, argName, toolName)
	if len(values) == 0 {
		return false
	}
	deny := p.Mode == "deny"
	covers := approvalglob.ApproveCovers
	if deny {
		covers = approvalglob.DenyCovers
	}
	for _, v := range values {
		matched := valueMatches(v, argName, glob, toolName, covers)
		if deny && matched {
			return true
		}
		if !deny && !matched {
			return false
		}
	}
	return !deny
}

// patternValues are the values of every top-level argument whose name equals
// argName ignoring case, in the order written. A browser tool reads its
// action into a string field, which a null leaves as it is and which stays
// "" when nothing sets it (playwright_browser's default, run): for the
// action, a null is skipped, and a call with no other spelling counts as "".
func patternValues(in callInput, argName, toolName string) []any {
	if !in.object {
		return nil
	}
	browserAction := strings.EqualFold(argName, "action") && browserActionNormalizer(toolName) != nil
	var values []any
	for _, a := range in.args {
		if !strings.EqualFold(a.name, argName) || (browserAction && a.value == nil) {
			continue
		}
		values = append(values, a.value)
	}
	if browserAction && len(values) == 0 {
		return []any{""}
	}
	return values
}

// foldName is name with each rune replaced by the smallest rune of its case
// folding orbit, so two names are equal ignoring case (strings.EqualFold)
// exactly when their foldNames are equal. encoding/json folds names the same
// way.
func foldName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		for {
			f := unicode.SimpleFold(r)
			if f <= r {
				r = f
				break
			}
			r = f
		}
		b.WriteRune(r)
	}
	return b.String()
}

// valueMatches reports whether one spelling's value matches glob, as covers
// reads it. Only a string can: any other value fails an approve and never
// matches a deny.
func valueMatches(v any, argName, glob, toolName string, covers func(glob, value string) bool) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	if covers(glob, s) {
		return true
	}
	if !strings.EqualFold(argName, "action") {
		return false
	}
	normalize := browserActionNormalizer(toolName)
	if normalize == nil {
		return false
	}
	canonical := normalize(s)
	if canonical == "" {
		return false
	}
	if c := normalize(glob); c != "" {
		glob = c
	}
	return covers(glob, canonical)
}

// browserActionNormalizer returns the action normalizer of a browser tool,
// or nil for any other tool.
func browserActionNormalizer(toolName string) func(string) string {
	switch toolName {
	case tools.PlaywrightBrowserToolName:
		return tools.NormalizePlaywrightBrowserAction
	case tools.ConnectorStudioToolName:
		return tools.NormalizeConnectorStudioAction
	}
	return nil
}
