package chattui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/ElcanoTek/fleet/internal/approvalglob"
)

type approvalsLoadedMsg struct {
	conversation string
	pending      []pendingApproval
	err          error
}

type approvalTickMsg struct{}

func (m *model) toolResultIndex(ev Event) int {
	if id := ev.Str("id"); id != "" {
		for i := len(m.toolIDs) - 1; i >= 0; i-- {
			if m.toolIDs[i] == id {
				return i
			}
		}
		return -1
	}
	return len(m.toolLines) - 1
}

func approvalTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return approvalTickMsg{} })
}

func (m *model) expireApprovals(now time.Time) bool {
	kept := m.pending[:0]
	changed := false
	for _, a := range m.pending {
		if !a.executing && a.expiresAt > 0 && now.Unix() >= a.expiresAt {
			m.history = append(m.history, "Local deadline passed for "+a.tool+" · "+a.id+"; the server is authoritative. Refresh with /approvals reload only if the card may have changed.")
			changed = true
		} else {
			kept = append(kept, a)
		}
	}
	m.pending = kept
	if changed {
		m.refresh()
	}
	return changed
}

func (m *model) resetApprovalAutoBlocked() {
	for i := range m.pending {
		m.pending[i].autoBlocked = false
	}
}

// parsePatternArgs copies handler-only raw string fields. Non-strings are
// dropped. A missing payload is nil (old servers) so pattern scope is refused;
// a present map, even empty, means the server exposed pattern_args.
func parsePatternArgs(v any) map[string]string {
	out := map[string]string{}
	switch t := v.(type) {
	case map[string]string:
		if t == nil {
			return nil
		}
		for k, s := range t {
			out[k] = s
		}
	case map[string]any:
		if t == nil {
			return nil
		}
		for k, val := range t {
			s, ok := val.(string)
			if !ok {
				continue
			}
			out[k] = s
		}
	default:
		return nil
	}
	return out
}

func sortedPatternKeys(args map[string]string) []string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// effectivePatternArgs overlays local schedule_task edits onto the server's
// handler string fields, including optional fields absent on the original card.
func (a pendingApproval) effectivePatternArgs() map[string]string {
	if a.patternArgs == nil {
		return nil
	}
	out := make(map[string]string, len(a.patternArgs))
	for k, v := range a.patternArgs {
		out[k] = v
	}
	if a.edits == nil {
		return out
	}
	if a.edits.Name != nil {
		out["name"] = *a.edits.Name
	}
	if a.edits.Prompt != nil {
		out["prompt"] = *a.edits.Prompt
	}
	if a.edits.Cron != nil {
		out["cron"] = *a.edits.Cron
	}
	return out
}

func policyMatchesCard(d ApprovalDecision, a pendingApproval) bool {
	if d.Scope != "pattern" {
		return true
	}
	key, glob, ok := strings.Cut(d.Pattern, "=")
	if !ok || key == "" {
		return false
	}
	val, present := a.effectivePatternArgs()[key]
	if !present {
		return false
	}
	// Read as the server reads a session pattern: in a deny, '*' and '?'
	// may match '/'; in an approve they stop at it.
	if d.Approved {
		return approvalglob.ApproveCovers(glob, val)
	}
	return approvalglob.DenyCovers(glob, val)
}

// matchCardPolicy returns the terminal session decision that covers this card.
// Deny wins, matching the server registry: scan denials first, then approvals.
func (m *model) matchCardPolicy(a pendingApproval) (ApprovalDecision, bool) {
	policies := m.cardPolicies[m.convID][a.tool]
	for _, want := range []bool{false, true} {
		for _, d := range policies {
			if d.Approved != want || !policyMatchesCard(d, a) {
				continue
			}
			return d, true
		}
	}
	return ApprovalDecision{}, false
}

// LoadApprovals rehydrates server-owned cards, including expiry, pattern_args,
// and the full review summary. No decisions are inferred from a previous
// terminal session.
func (c *Client) loadApprovals(ctx context.Context, conversation string, approvalID ...string) ([]pendingApproval, error) {
	parentCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.ServerURL+"/conversations/"+url.PathEscape(conversation)+"?omit_history=1&settlement_only=1", nil)
	if err != nil {
		return nil, err
	}
	q := req.URL.Query()
	if len(approvalID) > 0 {
		q.Set("approval_id", approvalID[0])
	} else {
		q.Set("approval_index", "1")
	}
	req.URL.RawQuery = q.Encode()
	c.setAuthHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("load conversation: HTTP %d", resp.StatusCode)
	}
	type approvalWire struct {
		ID          string          `json:"approval_id"`
		Tool        string          `json:"tool"`
		Summary     map[string]any  `json:"summary"`
		PatternArgs map[string]any  `json:"pattern_args"`
		FrozenArgs  json.RawMessage `json:"frozen_args"`
		ExpiresAt   int64           `json:"expires_at"`
		Executing   bool            `json:"executing"`
		Status      string          `json:"status"`
		NoSession   bool            `json:"no_session_approval"`
	}
	var body struct {
		Approvals []approvalWire `json:"pending_approvals"`
		Resolved  []approvalWire `json:"resolved_approvals"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&body); err != nil {
		return nil, err
	}
	var pending []pendingApproval
	for _, a := range body.Resolved {
		if a.Executing || (len(approvalID) > 0 && a.ID == approvalID[0] && (a.Status == "approved" || a.Status == "rejected")) {
			body.Approvals = append(body.Approvals, a)
		}
	}
	for _, a := range body.Approvals {
		if len(approvalID) > 0 && a.ID != approvalID[0] {
			continue
		}
		if len(approvalID) == 0 && !a.Executing {
			cards, err := c.loadApprovals(parentCtx, conversation, a.ID)
			if err != nil {
				return nil, err
			}
			for _, card := range cards {
				if !card.settled || card.executing {
					pending = append(pending, card)
				}
			}
			continue
		}
		args, complete, present := parseFrozenArgs(a.FrozenArgs)
		pending = append(pending, pendingApproval{
			id:                a.ID,
			settled:           a.Status == "approved" || a.Status == "rejected",
			tool:              a.Tool,
			summary:           approvalSummaryLine(a.Tool, a.Summary),
			details:           a.Summary,
			patternArgs:       parsePatternArgs(a.PatternArgs),
			frozenArgs:        args,
			frozenComplete:    complete,
			frozenPresent:     present,
			expiresAt:         a.ExpiresAt,
			executing:         a.Executing,
			noSessionApproval: a.NoSession,
		})
	}
	return pending, nil
}

func (m *model) loadApprovals(conversation string) tea.Cmd {
	client := m.client
	m.reviewBusy = true
	return func() tea.Msg {
		pending, err := client.loadApprovals(context.Background(), conversation)
		return approvalsLoadedMsg{conversation: conversation, pending: pending, err: err}
	}
}

func (m *model) reviewNote(text string) tea.Cmd {
	m.history = append(m.history, text)
	m.refresh()
	m.vp.GotoBottom()
	return nil
}

func (m *model) showApprovals() tea.Cmd {
	if len(m.pending) == 0 {
		return m.reviewNote("No pending approvals. /approvals reload refreshes the current conversation.")
	}
	var b strings.Builder
	for _, a := range m.pending {
		fmt.Fprintf(&b, "Approval %s · %s\n%s\n", a.id, a.tool, a.displaySummary())
		if a.executing {
			b.WriteString("Already approved; execution is running. /approve " + a.id + " retrieves the outcome without re-executing.\n")
		}
		if a.expiresAt > 0 {
			fmt.Fprintf(&b, "Expires: %s\n", time.Unix(a.expiresAt, 0).UTC().Format(time.RFC3339))
		}
		if !handlerOnlyCard(a.tool) {
			b.WriteString("Patterns match original string tool arguments on the server, not summary labels.\n")
		} else if a.patternArgs == nil {
			b.WriteString("No pattern keys; pattern scope cannot match this card (server did not send pattern_args).\n")
		} else if keys := sortedPatternKeys(a.patternArgs); len(keys) > 0 {
			fmt.Fprintf(&b, "Pattern keys: %s\n", strings.Join(keys, ", "))
		} else {
			b.WriteString("No pattern keys on this card.\n")
		}
		b.WriteString(cardReview(a))
		b.WriteByte('\n')
		if a.noSessionApproval {
			b.WriteString("\nThis action needs its own decision each time: /approve " + a.id + " · /deny " + a.id + "\n")
		} else {
			b.WriteString("\n/approve [id] [session|pattern arg=glob] · /deny [id]\n")
		}
	}
	return m.reviewNote(b.String())
}

// showFullApproval prints one card's complete frozen arguments, whatever
// cardReview left out: the oldest card's, or the one with the given id.
func (m *model) showFullApproval(id string) tea.Cmd {
	for _, a := range m.pending {
		if id == "" || a.id == id {
			return m.reviewNote("Approval " + a.id + " · " + a.tool + "\n" + frozenApprovalReview(a))
		}
	}
	if id == "" {
		return m.showApprovals()
	}
	return m.reviewNote("Unknown approval id; use /approvals to review pending cards.")
}

// scheduleCardKind reports whether the frozen schedule_task card is recurring
// (cron), one-time (run_at), or immediate. Cron edits are only valid on
// recurring cards: overlaying cron onto run_at fails validation after the
// approval is claimed, and clearing cron on a recurring card silently turns
// it into an immediate run.
func scheduleCardKind(a pendingApproval) string {
	if a.details != nil {
		if rec, ok := a.details["recurring"].(bool); ok && rec {
			return "recurring"
		}
		if strField(a.details, "cron") != "" {
			return "recurring"
		}
		if strField(a.details, "run_at") != "" {
			return "one-time"
		}
		if imm, ok := a.details["run_immediately"].(bool); ok && imm {
			return "immediate"
		}
	}
	if a.patternArgs != nil {
		if strings.TrimSpace(a.patternArgs["cron"]) != "" {
			return "recurring"
		}
		if strings.TrimSpace(a.patternArgs["run_at"]) != "" {
			return "one-time"
		}
	}
	return ""
}

func (m *model) editApproval(text string) tea.Cmd {
	_, payload, ok := strings.Cut(text, " ")
	if !ok || len(m.pending) == 0 {
		return m.reviewNote(`usage: /edit {"name":"...","prompt":"...","cron":"..."} (oldest schedule_task card)`)
	}
	if m.pending[0].tool != "schedule_task" {
		return m.reviewNote("The oldest card is not schedule_task; approve or deny it first.")
	}
	if m.pending[0].executing {
		return m.reviewNote("This action is already executing; its arguments cannot be edited.")
	}
	var edits ScheduleEdits
	d := json.NewDecoder(strings.NewReader(payload))
	d.DisallowUnknownFields()
	if err := d.Decode(&edits); err != nil {
		return m.reviewNote("Invalid edits: " + err.Error())
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return m.reviewNote("Edits must be one JSON object.")
	}
	if edits.Name == nil && edits.Prompt == nil && edits.Cron == nil {
		return m.reviewNote("Supply name, prompt, or cron.")
	}
	if edits.Prompt != nil && strings.TrimSpace(*edits.Prompt) == "" {
		return m.reviewNote("Prompt cannot be empty.")
	}
	if edits.Cron != nil {
		kind := scheduleCardKind(m.pending[0])
		if kind == "one-time" || kind == "immediate" {
			return m.reviewNote("Cron edits apply only to recurring schedule_task cards.")
		}
		if kind == "recurring" && strings.TrimSpace(*edits.Cron) == "" {
			return m.reviewNote("Clearing cron would convert this recurring task into an immediate run.")
		}
	}
	if m.pending[0].edits == nil {
		m.pending[0].edits = &ScheduleEdits{}
	}
	e := m.pending[0].edits
	if edits.Name != nil {
		e.Name = edits.Name
	}
	if edits.Prompt != nil {
		e.Prompt = edits.Prompt
	}
	if edits.Cron != nil {
		e.Cron = edits.Cron
	}
	return m.showApprovals()
}

func (m *model) decideApproval(fields []string, approve bool) tea.Cmd {
	return m.resolveApproval(fields, approve, false)
}

// resolveApproval settles one card. viaPolicy marks a decision the terminal
// takes on its own from an earlier session or pattern decision
// (autoResolveCard), as opposed to one the person just typed.
func (m *model) resolveApproval(fields []string, approve, viaPolicy bool) tea.Cmd {
	if len(m.pending) == 0 {
		return m.reviewNote("— no pending approvals —")
	}
	idx := 0
	args := fields[1:]
	if len(args) > 0 && args[0] != "session" && args[0] != "pattern" {
		id := args[0]
		args = args[1:]
		idx = -1
		for i, a := range m.pending {
			if a.id == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			return m.reviewNote("Unknown approval id; use /approvals to review pending cards.")
		}
	}
	d := ApprovalDecision{Approved: approve, Edits: m.pending[idx].edits}
	if len(args) > 0 {
		switch {
		case len(args) == 1 && args[0] == "session":
			d.Scope = "session"
		case len(args) >= 2 && args[0] == "pattern":
			d.Scope = "pattern"
			// The slash parser preserves the raw remainder after pattern, so
			// literal whitespace inside a glob has the same meaning server-side.
			d.Pattern = strings.Join(args[1:], " ")
			key, glob, ok := strings.Cut(d.Pattern, "=")
			if !ok || key == "" {
				return m.reviewNote("Invalid arg=glob pattern.")
			}
			if approvalglob.Check(glob) != nil {
				return m.reviewNote("Invalid arg=glob pattern.")
			}
			if handlerOnlyCard(m.pending[idx].tool) && m.pending[idx].patternArgs == nil {
				return m.reviewNote(patternKeyUnavailable(key))
			}
		default:
			return m.reviewNote("usage: /approve|/deny [id] [session|pattern arg=glob]")
		}
	}
	a := m.pending[idx]
	if approve && !a.executing {
		if reason := a.refuseApprove(); reason != "" {
			return m.reviewNote(reason)
		}
		m.reviewNote(cardReview(a))
	}
	if a.executing {
		if !approve {
			return m.reviewNote("This action is already executing; /approve " + a.id + " retrieves its outcome.")
		}
		d.Scope, d.Pattern, d.Edits = "", "", nil
	}
	if !a.executing && a.expiresAt > 0 && time.Now().Unix() >= a.expiresAt {
		return m.reviewNote("Local deadline passed; the server is authoritative. Refresh with /approvals reload only if this card may have changed. Nothing executed.")
	}
	m.pending = append(m.pending[:idx], m.pending[idx+1:]...)
	m.reviewBusy = true
	client, conv := m.client, m.convID
	m.reviewNote("Resolving " + a.tool + " (" + orDefault(d.Scope, "once") + ")…")
	return func() tea.Msg {
		wire := d
		// These tools execute only inside the approval handler. A server-side
		// preapproval sentinel cannot call their deliberately inert Run methods.
		if handlerOnlyCard(a.tool) {
			// The scope stays in the terminal, so the server cannot refuse
			// it: before a session or pattern decision is taken, or applied
			// to this card automatically, ask the server whether this call
			// still allows one. Its answer follows the conversation's current
			// mode (switching to Autonomous makes schedule_task per-call), so
			// the flag read when the card was staged is not enough.
			if d.Scope != "" || viaPolicy {
				refused, err := client.liveNoSessionApproval(context.Background(), conv, a.id)
				if err == nil && refused {
					err = errors.New(noSessionApprovalRefusal(a.id))
				}
				if err != nil {
					// Fail closed: nothing is posted and the card returns
					// for a person to decide.
					a.noSessionApproval = a.noSessionApproval || refused
					return approvalResolvedMsg{tool: a.tool, approved: approve, err: err, card: a, decision: d, conversation: conv}
				}
				a.noSessionApproval = false
			}
			wire.Scope = ""
			wire.Pattern = ""
		}
		status, result, model, err := client.ResolveApprovalWithOptions(context.Background(), conv, a.id, wire)
		return approvalResolvedMsg{tool: a.tool, approved: approve, status: status, resultText: result, model: model, err: err, card: a, decision: d, conversation: conv}
	}
}

func approvalCommandFields(text string) []string {
	var fields []string
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimLeftFunc(text, unicode.IsSpace) {
		end := strings.IndexFunc(text, unicode.IsSpace)
		if end < 0 {
			return append(fields, text)
		}
		word := text[:end]
		fields = append(fields, word)
		text = strings.TrimLeftFunc(text[end:], unicode.IsSpace)
		if word == "pattern" {
			if text != "" {
				fields = append(fields, text)
			}
			return fields
		}
	}
	return fields
}

// liveNoSessionApproval re-reads one card's no_session_approval from the
// server, which derives it from the conversation's current approval mode. A
// card the server no longer has is an error: the caller then decides nothing.
func (c *Client) liveNoSessionApproval(ctx context.Context, conversation, approvalID string) (bool, error) {
	cards, err := c.loadApprovals(ctx, conversation, approvalID)
	if err != nil {
		return false, fmt.Errorf("could not confirm with the server that this card allows a decision for the rest of the chat: %w", err)
	}
	for _, card := range cards {
		if card.id == approvalID {
			return card.noSessionApproval, nil
		}
	}
	return false, errors.New("approval " + approvalID + " is no longer pending on the server; /approvals reload refreshes the list")
}

// noSessionApprovalRefusal mirrors the server's refusal of session and
// pattern scope on a no_session_approval card.
func noSessionApprovalRefusal(id string) string {
	return "This action needs its own decision for each call, so it cannot be approved or denied for the rest of the chat. Use /approve " + id + " or /deny " + id + "."
}

func patternKeyUnavailable(key string) string {
	return "Pattern key " + key + " is unavailable; this card has no handler pattern_args. Older servers cannot match patterns. Available keys: none."
}

func handlerOnlyCard(tool string) bool {
	return tool == "schedule_task" || tool == "manage_tasks" || tool == "preview_email" || tool == "suggest_advanced_model"
}

// Handler-only actions continue to create real server approval rows. A terminal
// session decision resolves matching rows through that same idempotent endpoint.
func (m *model) autoResolveCard() tea.Cmd {
	if m.streaming || m.reviewBusy {
		return nil
	}
	now := time.Now().Unix()
	for _, a := range m.pending {
		// A per-call card waits for a human even when an earlier card's
		// session or pattern decision would match it.
		if a.autoBlocked || a.executing || a.noSessionApproval {
			continue
		}
		if a.expiresAt > 0 && now >= a.expiresAt {
			continue
		}
		d, ok := m.matchCardPolicy(a)
		if !ok {
			continue
		}
		if d.Approved && !a.reviewComplete() {
			continue
		}
		m.reviewNote("Applying terminal session decision to " + a.tool + " · " + a.id)
		return m.resolveApproval([]string{"/approve", a.id}, d.Approved, true)
	}
	return nil
}
