// Approval-card describers: a readable card for a staged critical call.
//
// A bundle can map a critical tool to a read-only "describer" tool on the same
// server (agent_policy.critical_tool_card_describers). When such a call is
// staged, the stager calls the describer with the SAME arguments through the
// turn's own MCP scope, bounded and without retries, and stores the structured
// result with the approval. The web renders it as a plain-words card (what
// changes, on which record, with which flags) and keeps the raw arguments
// under "Details". Fleet knows nothing about what the card describes: it only
// enforces the schema below and treats every string as text.
//
// Any failure — no describer resolvable, a timeout, a tool error, output that
// is not exactly this schema, or a card the secret redaction would alter —
// leaves the card off and the generic arguments card renders, as before.
// Describing never blocks or fails staging, with one exception: a valid card
// that says the server will refuse the call (ApprovalCard.Refuse, ADR-0121)
// stops the card, and the model is told why. See docs/APPROVAL-CARD-DESCRIBERS.md.

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// approvalCardDescriberTimeout bounds one describer call, the whole of it:
// the call crosses the out-of-process broker with the same budget. Var, not
// const: tests shorten it.
var approvalCardDescriberTimeout = 5 * time.Second

// Card limits. A card is display data riding the approval event, every
// pending_approvals row and every resolved_approvals row, so it is bounded
// well below the frozen-args bound.
const (
	approvalCardMaxBytes      = 128 << 10 // the describer's raw output and the stored card
	approvalCardMaxItems      = 500
	approvalCardMaxRowsPerSet = 100 // changes, settings per item
	approvalCardMaxFlags      = 20  // per item
	approvalCardMaxRows       = 5000
	approvalCardMaxTitle      = 200 // runes: title, labels, flag labels
	approvalCardMaxText       = 2000
	approvalCardMaxLink       = 2048
)

// ApprovalCard is the schema a describer must return, exactly. Unknown keys,
// wrong types and trailing data are refused (strict decode), so a describer
// cannot smuggle fields the client might start reading later.
type ApprovalCard struct {
	Title    string             `json:"title"`
	Subtitle string             `json:"subtitle,omitempty"`
	Items    []ApprovalCardItem `json:"items"`
	Footer   string             `json:"footer,omitempty"`
	// Refuse, when set, says the server will refuse this call whatever the
	// person decides (its arguments name no valid record, for example), so no
	// card is staged at all: the model gets Message as the call's result and
	// can call again (ADR-0121). It can only stop a card, never approve or
	// change one. A refused card is never stored, so a stored card never
	// carries it.
	Refuse *ApprovalCardRefusal `json:"refuse,omitempty"`
}

// ApprovalCardRefusal is a describer's statement that its server will refuse
// the staged call: a machine code (the flag-code shape) and a plain message
// telling the model what to fix.
type ApprovalCardRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ApprovalCardItem is one record the call touches.
type ApprovalCardItem struct {
	// Key names the staged value of the tool's narrowable list argument this
	// row stands for (agent_policy.critical_tool_narrowable_args,
	// docs/APPROVAL-NARROWING.md): a row whose key is one of the staged
	// values gets a checkbox, and unticking it leaves that value out of the
	// approved call. Optional, unique within the card, at most 200
	// characters; a key that names no staged value is shown, not selectable.
	Key   string `json:"key,omitempty"`
	Label string `json:"label"`
	ID    string `json:"id,omitempty"`
	Link  string `json:"link,omitempty"`
	// LinkLabel names the link, e.g. "Open in Index Exchange"; the web shows
	// "Open ↗" without it. Optional, and only with a link.
	LinkLabel string                `json:"link_label,omitempty"`
	Changes   []ApprovalCardChange  `json:"changes,omitempty"`
	Settings  []ApprovalCardSetting `json:"settings,omitempty"`
	Flags     []ApprovalCardFlag    `json:"flags,omitempty"`
}

// ApprovalCardChange is one field the call changes: before → after. Before is
// a pointer so "no previous value" (absent) differs from an empty string.
type ApprovalCardChange struct {
	Label  string  `json:"label"`
	Before *string `json:"before,omitempty"`
	After  *string `json:"after"`
}

// ApprovalCardSetting is one value the call sets that is not a change (a new
// record's settings, for example).
type ApprovalCardSetting struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// ApprovalCardFlag is a short warning shown as a badge, e.g. code
// "deal_active", label "Deal is Active".
type ApprovalCardFlag struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

var approvalCardFlagCode = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// parseApprovalCard strictly decodes and validates a describer's output and
// returns the card re-marshaled in canonical form. Every refusal is an error
// naming the first problem (for the log; the user sees the generic card).
func parseApprovalCard(raw []byte) (*ApprovalCard, []byte, error) {
	if len(raw) == 0 {
		return nil, nil, errors.New("empty output")
	}
	if len(raw) > approvalCardMaxBytes {
		return nil, nil, fmt.Errorf("output is %d bytes, over the %d-byte card limit", len(raw), approvalCardMaxBytes)
	}
	if !utf8.Valid(raw) {
		return nil, nil, errors.New("output is not valid UTF-8")
	}
	// encoding/json decodes null into a string's or a slice's zero value, so
	// a null would pass as a blank field. Nothing in the schema is nullable:
	// refuse any null before the typed decode.
	if err := refuseJSONNulls(raw); err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var card ApprovalCard
	if err := dec.Decode(&card); err != nil {
		return nil, nil, fmt.Errorf("not the card schema: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("trailing data after the card")
	}
	if err := validateApprovalCard(&card); err != nil {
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

// refuseJSONNulls reports a null anywhere in raw. Malformed JSON passes
// through here and is refused, with its own error, by the typed decode.
func refuseJSONNulls(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	decodeErr := dec.Decode(&v)
	var walk func(any) bool
	walk = func(x any) bool {
		switch t := x.(type) {
		case nil:
			return true
		case []any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	if decodeErr == nil && walk(v) {
		return errors.New("a field is null; no card field is nullable")
	}
	return nil
}

// redactedForLog passes text that may echo describer output (a validation
// error naming a field's value, a transport error) through the same secret
// redaction the loop applies, so a credential in a malformed card never
// reaches the server log.
func redactedForLog(err error) string {
	if err == nil {
		return ""
	}
	if tools.ShowUIRedactor == nil {
		return err.Error()
	}
	return tools.ShowUIRedactor(err.Error())
}

func validateApprovalCard(c *ApprovalCard) error {
	if err := cardText("title", c.Title, approvalCardMaxTitle, true); err != nil {
		return err
	}
	if err := cardText("subtitle", c.Subtitle, approvalCardMaxText, false); err != nil {
		return err
	}
	if err := cardText("footer", c.Footer, approvalCardMaxText, false); err != nil {
		return err
	}
	if c.Refuse != nil {
		if !approvalCardFlagCode.MatchString(c.Refuse.Code) {
			return fmt.Errorf("refuse.code %q is not a valid code", c.Refuse.Code)
		}
		if err := cardText("refuse.message", c.Refuse.Message, approvalCardMaxText, true); err != nil {
			return err
		}
	}
	if c.Items == nil {
		return errors.New("items is required")
	}
	if len(c.Items) > approvalCardMaxItems {
		return fmt.Errorf("%d items, over the %d-item limit", len(c.Items), approvalCardMaxItems)
	}
	rows := 0
	keys := make(map[string]bool, len(c.Items))
	for i := range c.Items {
		it := &c.Items[i]
		at := fmt.Sprintf("items[%d]", i)
		if err := cardText(at+".label", it.Label, approvalCardMaxTitle, true); err != nil {
			return err
		}
		if err := cardText(at+".key", it.Key, approvalCardMaxTitle, false); err != nil {
			return err
		}
		if it.Key != "" {
			if keys[it.Key] {
				return fmt.Errorf("%s.key repeats an earlier item's key", at)
			}
			keys[it.Key] = true
		}
		if err := cardText(at+".id", it.ID, approvalCardMaxTitle, false); err != nil {
			return err
		}
		if err := cardText(at+".link_label", it.LinkLabel, approvalCardMaxTitle, false); err != nil {
			return err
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
	return nil
}

// cardText checks one display string: required when asked, bounded in runes,
// and free of control and bidirectional-formatting characters (a card is
// plain text; such characters could reorder what the reviewer reads).
func cardText(at, s string, maxRunes int, required bool) error {
	if required && strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s is required", at)
	}
	if n := utf8.RuneCountInString(s); n > maxRunes {
		return fmt.Errorf("%s is %d characters, over the %d limit", at, n, maxRunes)
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == ' ' || r == ' ' {
			return fmt.Errorf("%s contains a control or bidirectional-formatting character", at)
		}
	}
	return nil
}

// cardLink accepts an absolute https URL with a host and no credentials.
func cardLink(at, s string) error {
	if len(s) > approvalCardMaxLink {
		return fmt.Errorf("%s is longer than %d bytes", at, approvalCardMaxLink)
	}
	if err := cardText(at, s, approvalCardMaxLink, true); err != nil {
		return err
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf("%s must be an absolute https URL without credentials", at)
	}
	return nil
}

// approvalCardFallback reasons, carried on the tool.approval_card_fallback
// event so an observing stream (and a test) can tell why a declared describer
// did not produce a card. The detail stays in the server log.
const (
	cardFallbackUnresolved = "describer_unavailable"
	cardFallbackGated      = "describer_gated"
	cardFallbackTimeout    = "timeout"
	cardFallbackError      = "describer_error"
	cardFallbackInvalid    = "invalid_card"
	cardFallbackRedacted   = "redacted"
	cardFallbackStore      = "store_error"
)

// describedCard is one answer of describeApproval.
type describedCard struct {
	json, fallback string
	refusal        *ApprovalCardRefusal
}

func (a *approvalStager) describeCard(toolName, rawInput string) *describedCard {
	var d describedCard
	d.json, d.fallback, d.refusal = a.describeApproval(toolName, rawInput)
	return &d
}

// describeApproval runs the bundle-declared describer for a staged call and
// returns the canonical card JSON, or "" with a fallback reason. "" with no
// reason means no describer is declared for the tool (nothing to report).
//
// A card that carries a refusal (ApprovalCard.Refuse, ADR-0121) comes back
// as refusal instead, with no card and no fallback reason: the server says it
// will refuse the call, so the caller stages nothing. Only a card that passed
// every check below counts; any failure still falls back to the generic card.
func (a *approvalStager) describeApproval(toolName, rawInput string) (cardJSON, reason string, refusal *ApprovalCardRefusal) {
	suffix := agentcore.CardDescriberFor(toolName)
	if suffix == "" || !strings.HasPrefix(toolName, "mcp_") {
		return "", "", nil
	}
	broker, catalog, seats := a.mcpScope()
	if broker == nil {
		return "", cardFallbackUnresolved, nil
	}
	server, _, err := resolveMCPTool(catalog, toolName)
	if err != nil {
		logging.From(a.ctx).Error("approval card: resolve failed", "tool", safe.LogSafe(toolName), "err", redactedForLog(err))
		return "", cardFallbackUnresolved, nil
	}
	describer, ok := resolveDescriber(catalog, server, suffix)
	if !ok {
		logging.From(a.ctx).Info("approval card: no single describer found on the server", "suffix", safe.LogSafe(suffix), "server", safe.LogSafe(server), "tool", safe.LogSafe(toolName))
		return "", cardFallbackUnresolved, nil
	}
	// Re-check the describer's identity at call time, under the one policy
	// the loop uses: it runs with no approval, so it must never be a
	// critical tool, and it must be a declared read (parallel-safe) on the
	// registered server or, for a named-account seat, on its base server.
	full := "mcp_" + server + "_" + describer
	readOnly := agentcore.IsParallelSafeTool(full)
	if seat, ok := seats[server]; ok && seat.Server != "" && !readOnly {
		readOnly = agentcore.IsParallelSafeTool("mcp_" + seat.Server + "_" + describer)
	}
	if agentcore.IsCriticalTool(full) || !readOnly {
		logging.From(a.ctx).Info("approval card: describer is critical or not parallel-safe; not called", "describer", safe.LogSafe(full))
		return "", cardFallbackUnresolved, nil
	}
	// The loop's other per-call gates apply too. A persona that does not
	// offer the describer (Gate-4) means the model could not call it either,
	// and a pre_tool_use hook that matches it would run before the loop
	// dispatched it — this host-side call cannot run that hook, so it skips
	// the call rather than bypass it. A describer the bundle hides from
	// interactive chat (agent_policy.interactive_hidden_tools) is skipped
	// for the same reason: cards are staged by chat turns, which never see it.
	a.mcpMu.RLock()
	persona := a.personaPolicy
	a.mcpMu.RUnlock()
	if !agentcore.PersonaPermitsTool(persona, full) || agentcore.PreToolUseHookMatches(full) || agentcore.InteractiveHiddenTool(full) {
		logging.From(a.ctx).Info("approval card: describer is gated by the persona, a pre_tool_use hook or interactive_hidden_tools; not called", "describer", safe.LogSafe(full))
		return "", cardFallbackGated, nil
	}
	var args map[string]any
	if err := decodeJSONNumbers([]byte(rawInput), &args); err != nil || args == nil {
		return "", cardFallbackInvalid, nil
	}
	ctx, cancel := context.WithTimeout(mcp.WithCallTimeout(a.ctx, approvalCardDescriberTimeout), approvalCardDescriberTimeout)
	defer cancel()
	text, isErr, err := broker.CallMCP(ctx, server, describer, args)
	switch {
	case err != nil && (errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil):
		logging.From(ctx).Warn("approval card: describer timed out", "describer", safe.LogSafe(full), "timeout", approvalCardDescriberTimeout)
		return "", cardFallbackTimeout, nil
	case err != nil:
		logging.From(ctx).Error("approval card: describer failed", "describer", safe.LogSafe(full), "err", redactedForLog(err))
		return "", cardFallbackError, nil
	case isErr:
		logging.From(ctx).Error("approval card: describer reported an error", "describer", safe.LogSafe(full))
		return "", cardFallbackError, nil
	}
	card, canonical, err := parseApprovalCard([]byte(strings.TrimSpace(text)))
	if err != nil {
		logging.From(ctx).Error("approval card: describer output refused", "describer", safe.LogSafe(full), "err", redactedForLog(err))
		return "", cardFallbackInvalid, nil
	}
	if tools.RedactionWouldAlter(canonical) {
		logging.From(ctx).Warn("approval card: describer output carries a secret-like value; card withheld", "describer", safe.LogSafe(full))
		return "", cardFallbackRedacted, nil
	}
	if card.Refuse != nil {
		logging.From(ctx).Info("approval card: describer refused the call; nothing staged", "describer", safe.LogSafe(full), "code", safe.LogSafe(card.Refuse.Code))
		return "", "", card.Refuse
	}
	return string(canonical), "", nil
}

// resolveDescriber finds the describer tool on the given registered server:
// the tool named exactly the suffix, else the single tool whose name ends in
// "_<suffix>". Zero or several candidates resolve to nothing — fleet does not
// guess which read to run.
func resolveDescriber(catalog []mcp.ServerTool, server, suffix string) (string, bool) {
	var candidates []string
	for _, st := range catalog {
		if st.ServerName != server {
			continue
		}
		if st.Tool.Name == suffix {
			return suffix, true
		}
		if strings.HasSuffix(st.Tool.Name, "_"+suffix) {
			candidates = append(candidates, st.Tool.Name)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], true
	}
	return "", false
}

// approvalCardPayload is the card a client receives for an approval row, or
// nil. The stored card is re-validated on read, so a row written by another
// version (or edited by hand) can never put an off-schema card on the wire.
func approvalCardPayload(a *store.Approval) json.RawMessage {
	if a == nil || a.CardJSON == "" {
		return nil
	}
	_, canonical, err := parseApprovalCard([]byte(a.CardJSON))
	if err != nil || tools.RedactionWouldAlter(canonical) {
		return nil
	}
	return canonical
}

// approvalCardRequestMetaKey is the `_meta` entry fleet adds to an approved
// call when the person approved a describer's card (docs/APPROVAL-CARD-DESCRIBERS.md):
// {"title": <the card's title>, "sha256": <hex sha256 of the canonical card>}.
// Absent when the person approved anything else: the generic arguments card
// (no describer, the describer failed or timed out, or the stored card no
// longer renders), or a surface that does not render the card (the terminal,
// an email tool's preview card).
const approvalCardRequestMetaKey = mcp.RequestMetaPrefix + "approval_card"

// approvalCardDigest is the hex sha256 of the canonical card a client renders
// for the row (approvalCardPayload), or "" when it renders none. The web card
// echoes it back on Approve (approvalRequest.CardSHA256) to attest that it
// showed that card.
func approvalCardDigest(a *store.Approval) string {
	canonical := approvalCardPayload(a)
	if canonical == nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

type approvedCardAttestedKey struct{}

// withApprovedCard records, for the staged call's run, that the approving
// client attested the row's card: it echoed (approvalRequest.CardSHA256) the
// digest of the card the row holds now. Only that verdict travels on the
// context, never the echoed string: the context goes on to carry the call's
// `_meta` and arguments to the MCP transports, and a request-supplied value
// has no business riding beside them (it also reads to CodeQL as request data
// reaching the inline HTTP tool's URL, go/request-forgery).
func withApprovedCard(ctx context.Context, a *store.Approval, echoed string) context.Context {
	digest := approvalCardDigest(a)
	if echoed == "" || digest == "" || echoed != digest {
		return ctx
	}
	return context.WithValue(ctx, approvedCardAttestedKey{}, true)
}

// approvalCardRequestMeta is the `_meta` entry telling the server which card
// the person approved, or nil. It is attached only when the approving client
// attested that it rendered the row's card, by echoing the digest fleet sent
// with it, and the echo equals the digest of the card the row holds now
// (withApprovedCard). Every other surface echoes nothing, so its approval
// reports no card. The server can then bind the call to what the person saw,
// not to an argument the agent wrote.
func approvalCardRequestMeta(ctx context.Context, a *store.Approval) map[string]any {
	if attested, _ := ctx.Value(approvedCardAttestedKey{}).(bool); !attested {
		return nil
	}
	digest := approvalCardDigest(a)
	if digest == "" {
		return nil
	}
	var card ApprovalCard
	if err := json.Unmarshal(approvalCardPayload(a), &card); err != nil {
		return nil
	}
	return map[string]any{approvalCardRequestMetaKey: map[string]any{
		"title":  card.Title,
		"sha256": digest,
	}}
}

// withApprovalCard adds the row's card to a client payload when it has one.
func withApprovalCard(payload map[string]any, a *store.Approval) map[string]any {
	if card := approvalCardPayload(a); card != nil {
		payload["card"] = card
		// The web card echoes it on Approve (approvalCardRequestMeta).
		sum := sha256.Sum256(card)
		payload["card_sha256"] = hex.EncodeToString(sum[:])
	}
	return payload
}
