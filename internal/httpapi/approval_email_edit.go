// Editing an email on its approval card (docs/APPROVAL-EMAIL-EDIT.md,
// ADR-0135): the person who may approve an outbound email may change its To,
// Cc, Bcc, Subject and body on the card and send that version once.
//
// The rules, all enforced here and not trusted to the client:
//   - only an outbound email card, only those five arguments, and only where
//     the call uses them under the names fleet's card reads. Attachments,
//     sender, account, template and every other argument stay as staged;
//   - an edit goes with an approval decided once, never with a decline, a
//     session policy or a narrowing;
//   - the edited email passes the checks a staged one passes before anything
//     is claimed. A refusal leaves the card pending and says what to change;
//   - args_json keeps the staged call. The edit is written in the claim
//     itself (ClaimApprovalEmailEdited) with the digest of that call, and
//     execution re-checks it (approvalExecutionArgs) and refuses to run on a
//     mismatch rather than send the staged email.

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	// maxEditedEmailBody bounds an edited body: the card does not show more
	// (content_overflow), so nobody could have reviewed it there.
	maxEditedEmailBody = frozenArgsMaxBytes
	// maxEditedSubjectRunes is the longest header line RFC 5322 allows.
	maxEditedSubjectRunes = 998
	// maxEditedRecipientBytes bounds one recipient, name included. An
	// address alone is at most 254 bytes.
	maxEditedRecipientBytes = 512
	// maxEditedRecipients bounds the recipients of one edited field. An
	// email staged with more may keep as many as it had.
	maxEditedRecipients = 100
)

// emailEditsField is the approve request's `email_edits`: the fields the
// person changed, by the card's own names, each as the text of its input.
// Presence is kept apart from the value, as approvedValuesField does, so an
// explicit null is refused and never read as "send it as staged".
type emailEditsField struct {
	present bool
	fields  map[string]string // nil for an explicit null
}

// emailEditField is one editable field: the name the client uses, the argument
// it edits, the word the model's note uses, and whether it holds recipients.
type emailEditField struct {
	key, arg, label string
	recipients      bool
}

// emailEditFields are the editable fields, in card order.
var emailEditFields = []emailEditField{
	{"to", store.EmailArgTo, "to", true},
	{"cc", store.EmailArgCc, "Cc", true},
	{"bcc", store.EmailArgBcc, "Bcc", true},
	{"subject", store.EmailArgSubject, "subject", false},
	{"body", store.EmailArgBody, "body", false},
}

// UnmarshalJSON takes only the five fields, each a string: anything else (an
// attachment, a sender, a null) is an error, so a client that tries to change
// more of the email learns it was not changed.
func (f *emailEditsField) UnmarshalJSON(b []byte) error {
	f.present, f.fields = true, nil
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	fields := make(map[string]string, len(raw))
	for key, v := range raw {
		if !slices.ContainsFunc(emailEditFields, func(e emailEditField) bool { return e.key == key }) {
			return fmt.Errorf("email_edits cannot change %q: only to, cc, bcc, subject and body can be edited", clipClientValue(key))
		}
		var s *string
		if err := json.Unmarshal(v, &s); err != nil || s == nil {
			return fmt.Errorf("email_edits.%s must be text", key)
		}
		fields[key] = *s
	}
	f.fields = fields
	return nil
}

// Why a card's body cannot be edited, as the client is told it.
const (
	emailBodyLockedFormatted = "formatted" // HTML with a layout, styles or images
	emailBodyLockedLarge     = "large"     // longer than the card shows
	emailBodyLockedAbsent    = "absent"    // not in the call (a template's)
	emailBodyLockedCopied    = "copied"    // the call carries a second copy of it
)

// The format an editable body is written in, which an edit keeps.
const (
	emailBodyPlain = "plain"
	emailBodyHTML  = "html"
)

// emailEditSurface is what a person may edit on one staged email.
type emailEditSurface struct {
	args map[string]any // the staged call, decoded
	// list says, per editable argument, whether the call takes it as a list
	// of strings (true) or one string (false). An argument not in it is not
	// editable.
	list       map[string]bool
	bodyFormat string
	bodyLocked string
	// copied are the recipient fields (by client name) that cannot be edited
	// because the call names those recipients a second time.
	copied []string
}

// emailEditSurfaceFor works out what may be edited on a's card, or ok=false
// when nothing may. schema is the tool's input schema when the catalog has
// it (nil otherwise): it is what lets a Cc or Bcc be added to a call that has
// none, in the shape the tool declares.
//
// A tool with a pre_tool_use hook or a card describer is never editable: both
// judged the staged arguments, and neither can be asked about the edited ones
// from here (a hook runs only inside a turn's sandbox).
func emailEditSurfaceFor(toolName, argsJSON string, schema map[string]any) (*emailEditSurface, bool) {
	if !strings.HasPrefix(toolName, "mcp_") || !agentcore.IsOutboundEmailTool(toolName) ||
		agentcore.PreToolUseHookMatches(toolName) || agentcore.CardDescriberFor(toolName) != "" ||
		len(argsJSON) > approvalArgsMaxDecodeBytes {
		return nil, false
	}
	in := parseCallInput(argsJSON)
	var args map[string]any
	if !in.object || decodeJSONNumbers([]byte(argsJSON), &args) != nil {
		return nil, false
	}
	copies := map[emailArgRole]bool{}
	for _, c := range emailCopies(in) {
		copies[c.role] = true
	}
	// The five names must be unambiguous: with a second spelling of one
	// ("Subject" beside "subject", or the key twice) the connector may read
	// the one the person did not edit.
	for _, f := range emailEditFields {
		n := 0
		for _, a := range in.args {
			if foldName(a.name) == foldName(f.arg) {
				n++
			}
		}
		if _, exact := args[f.arg]; n > 1 || (n == 1 && !exact) {
			return nil, false
		}
	}
	s := &emailEditSurface{args: args, list: map[string]bool{}}
	for _, f := range emailEditFields {
		switch v := args[f.arg].(type) {
		case string:
			if f.arg != store.EmailArgBody {
				s.list[f.arg] = false
			}
		case []any:
			if f.recipients && isStringList(v) {
				s.list[f.arg] = true
			}
		case nil:
			// Absent or null. A Cc or Bcc may be added where the tool
			// declares one; a missing recipient, subject or body is the
			// template's or the connector's business.
			if f.arg == store.EmailArgCc || f.arg == store.EmailArgBcc {
				if list, ok := declaredRecipientShape(schema, f.arg); ok {
					s.list[f.arg] = list
				}
			}
		}
		// Editing one of two copies would leave the other as staged, and the
		// connector decides which it reads.
		if f.recipients && copies[allowedSelfOwnerEmailKeys[f.arg]] {
			delete(s.list, f.arg)
			s.copied = append(s.copied, f.key)
		}
	}
	body, _ := args[store.EmailArgBody].(string)
	switch {
	case copies[emailArgBody]:
		s.bodyLocked = emailBodyLockedCopied
	case strings.TrimSpace(body) == "":
		s.bodyLocked = emailBodyLockedAbsent
	case frozenApprovalArgs(argsJSON)["complete"] != true:
		s.bodyLocked = emailBodyLockedLarge
	default:
		format, editable := emailBodyFormat(firstString(args, "content_type"), body)
		if editable {
			s.bodyFormat = format
			s.list[store.EmailArgBody] = false
		} else {
			s.bodyLocked = emailBodyLockedFormatted
		}
	}
	return s, len(s.list) > 0
}

// emailCopy is a second place an email call names recipients or carries its
// text, beside the argument fleet's card shows and edits.
type emailCopy struct {
	name  string
	role  emailArgRole
	value any
}

// emailArgRoles is allowedSelfOwnerEmailKeys by folded name, as a connector
// that ignores case reads it.
var emailArgRoles = func() map[string]emailArgRole {
	out := make(map[string]emailArgRole, len(allowedSelfOwnerEmailKeys))
	for name, role := range allowedSelfOwnerEmailKeys {
		out[foldName(name)] = role
	}
	return out
}()

// emailCopies finds, in a call's arguments, every non-empty second copy of its
// recipients or body: text_content beside content, cc beside cc_emails.
func emailCopies(in callInput) []emailCopy {
	var out []emailCopy
	for _, a := range in.args {
		role := emailArgRoles[foldName(a.name)]
		switch role {
		case emailArgTo, emailArgCc, emailArgBcc, emailArgBody:
		default:
			continue
		}
		if isEmptyEmailHeaderValue(a.value, true) || slices.ContainsFunc(emailEditFields, func(f emailEditField) bool { return foldName(f.arg) == foldName(a.name) }) {
			continue
		}
		out = append(out, emailCopy{a.name, role, a.value})
	}
	return out
}

func isStringList(v []any) bool {
	return !slices.ContainsFunc(v, func(e any) bool { _, ok := e.(string); return !ok })
}

// declaredRecipientShape reads whether the tool's schema declares arg, as a
// list (true) or a string (false). A list wins where it allows either.
func declaredRecipientShape(schema map[string]any, arg string) (list, ok bool) {
	decl, found := propertySchema(schema, arg)
	if !found {
		return false, false
	}
	var types []string
	collect := func(d map[string]any) {
		switch t := d["type"].(type) {
		case string:
			types = append(types, t)
		case []any:
			for _, e := range t {
				if s, isString := e.(string); isString {
					types = append(types, s)
				}
			}
		}
	}
	collect(decl)
	for _, key := range []string{"anyOf", "oneOf"} {
		alternatives, _ := decl[key].([]any)
		for _, a := range alternatives {
			if d, isObject := a.(map[string]any); isObject {
				collect(d)
			}
		}
	}
	if slices.Contains(types, "array") {
		return true, true
	}
	return false, slices.Contains(types, "string")
}

// emailHTMLTag matches the HTML tags that make a sender treat a body as HTML
// whatever its content_type says, so a plain body must not gain one.
//
// The name must end there: "<a@b.example>" and "<main@example.com>" are
// addresses, not tags.
var emailHTMLTag = regexp.MustCompile(`(?i)<\s*/?(?:!doctype|html|head|body|div|span|p|br|hr|table|tr|td|th|ul|ol|li|h[1-6]|a|img|strong|em|b|i|u|style|script|link|meta|header|footer|nav|section|article|aside|main|form|input|button|label|select|textarea|iframe|video|audio|canvas|svg)(?:[\s/][^>]*)?>`)

// emailBodyFormat reads a body's format, and whether a person can edit it as
// text without breaking it. Plain text (Markdown source included) always can.
// HTML can only while it is text with simple marks (simpleEmailHTML): one with
// a layout, styles or images is not something to edit by hand in a text box,
// and turning it into plain text would silently drop its design.
func emailBodyFormat(contentType, body string) (format string, editable bool) {
	if strings.Contains(strings.ToLower(contentType), "html") || emailHTMLTag.MatchString(body) || sniffContentType(body) == "text/html" {
		return emailBodyHTML, simpleEmailHTML(body)
	}
	return emailBodyPlain, true
}

// simpleEmailTags are the tags an editable HTML body may use, without
// attributes (a link's href aside).
var simpleEmailTags = map[string]bool{
	"p": true, "br": true, "hr": true, "div": true, "strong": true, "b": true, "em": true, "i": true, "u": true, "s": true,
	"ul": true, "ol": true, "li": true, "h1": true, "h2": true, "h3": true, "h4": true, "blockquote": true, "code": true, "a": true,
}

// simpleEmailHTML reports whether body is text with simple marks only.
func simpleEmailHTML(body string) bool {
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return true
		case html.CommentToken, html.DoctypeToken:
			return false
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			t := z.Token()
			if !simpleEmailTags[t.Data] {
				return false
			}
			for _, a := range t.Attr {
				if t.Data != "a" || a.Key != "href" || !safeEmailHref(a.Val) {
					return false
				}
			}
		case html.TextToken:
		}
	}
}

func safeEmailHref(href string) bool {
	h := strings.ToLower(strings.TrimSpace(href))
	return strings.HasPrefix(h, "https://") || strings.HasPrefix(h, "http://") || strings.HasPrefix(h, "mailto:")
}

// emailToolSchema finds the input schema of a's tool in catalog: under the
// name the call used, or, for a card staged on a named account (registered as
// server_account), under its own server.
func emailToolSchema(catalog []mcp.ServerTool, a *store.Approval) map[string]any {
	if server, tool, err := resolveMCPTool(catalog, a.ToolName); err == nil {
		return catalogInputSchema(catalog, server, tool)
	}
	if a.MCPServer == "" {
		return nil
	}
	if tool, ok := strings.CutPrefix(a.ToolName, "mcp_"+agentcore.RegisteredMCPName(a.MCPServer, a.MCPAccount)+"_"); ok {
		return catalogInputSchema(catalog, a.MCPServer, tool)
	}
	return nil
}

// emailEditCatalog is the catalog an edited call's values are checked against
// at the decision, when no turn is live: the manager's.
func (s *Server) emailEditCatalog() []mcp.ServerTool {
	if s.agent == nil {
		return nil
	}
	return s.agent.MCPCatalog()
}

// freezeEmailEditable works out what may be edited on an email being staged,
// against the staging turn's own catalog (a server only that user connected is
// not in the manager's), and stores it on the row. A card whose offer could not
// be stored offers no edit.
func (a *approvalStager) freezeEmailEditable(approval *store.Approval) {
	if !agentcore.IsOutboundEmailTool(approval.ToolName) {
		return
	}
	_, catalog, _ := a.mcpScope()
	freezeEmailEditable(a.ctx, a.store, approval, catalog)
}

func freezeEmailEditable(ctx context.Context, st chatStore, a *store.Approval, catalog []mcp.ServerTool) {
	surface, ok := emailEditSurfaceFor(a.ToolName, a.ArgsJSON, emailToolSchema(catalog, a))
	if !ok {
		return
	}
	offer, err := json.Marshal(surface.list)
	if err != nil {
		return
	}
	if ok, err := st.SetApprovalEmailEditable(ctx, a.UserEmail, a.ID, string(offer)); err != nil || !ok {
		logging.From(ctx).Error("email card: storing what may be edited failed", "approval_id", safe.LogSafe(a.ID), "ok", ok, "err", err)
		return
	}
	a.EmailEditableJSON = string(offer)
}

// offeredEmailEdit is what may be edited on a, as frozen when it was staged: the
// card, its reloads, the decision and the run all read this, so none can
// disagree with what the person was offered. A field the current policy or
// checks no longer allow is left out.
func offeredEmailEdit(a *store.Approval) (*emailEditSurface, bool) {
	var offer map[string]bool
	if a.EmailEditableJSON == "" || json.Unmarshal([]byte(a.EmailEditableJSON), &offer) != nil {
		return nil, false
	}
	// A Cc or Bcc the call does not have was offered in the shape the tool's
	// schema gave it, which the offer records.
	props := map[string]any{}
	for arg, list := range offer {
		shape := "string"
		if list {
			shape = "array"
		}
		props[arg] = map[string]any{"type": shape}
	}
	s, ok := emailEditSurfaceFor(a.ToolName, a.ArgsJSON, map[string]any{"properties": props})
	if !ok {
		return nil, false
	}
	for arg, list := range s.list {
		if was, offered := offer[arg]; !offered || was != list {
			delete(s.list, arg)
		}
	}
	return s, len(s.list) > 0
}

// withApprovalEmailEditable adds a pending email card's `email_editable`: the
// fields a person may edit, with the recipients and subject to start from. The
// body to start from is frozen_args.args.content, which the payload already
// carries whole whenever `body` is among the fields. Absent for every other
// card, so its payload is unchanged.
func withApprovalEmailEditable(payload map[string]any, a *store.Approval) map[string]any {
	if a == nil || a.Status != "pending" || !agentcore.IsOutboundEmailTool(a.ToolName) {
		return payload
	}
	surface, ok := offeredEmailEdit(a)
	if !ok {
		return payload
	}
	out := map[string]any{}
	var fields []string
	for _, f := range emailEditFields {
		if _, editable := surface.list[f.arg]; !editable {
			continue
		}
		fields = append(fields, f.key)
		switch {
		case f.recipients:
			out[f.key] = emailRecipients(surface.args[f.arg])
		case f.arg == store.EmailArgSubject:
			out[f.key] = firstString(surface.args, f.arg)
		}
	}
	out["fields"] = fields
	if surface.bodyFormat != "" {
		out["body_format"] = surface.bodyFormat
	}
	if surface.bodyLocked != "" {
		out["body_locked"] = surface.bodyLocked
	}
	if len(surface.copied) > 0 {
		out["copied"] = surface.copied
	}
	payload["email_editable"] = out
	return payload
}

// emailRecipients is an argument's recipients, one per entry.
func emailRecipients(v any) []string {
	out := []string{}
	switch t := v.(type) {
	case string:
		out = append(out, splitRecipients(t)...)
	case []string:
		for _, s := range t {
			out = append(out, splitRecipients(s)...)
		}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, splitRecipients(s)...)
			}
		}
	}
	return out
}

// splitRecipients splits a recipients field at commas, semicolons and line
// breaks, except inside a quoted name ("Doe, Jane" <jane@example.com>).
func splitRecipients(s string) []string {
	var out []string
	var item strings.Builder
	quoted := false
	flush := func() {
		if t := strings.TrimSpace(item.String()); t != "" {
			out = append(out, t)
		}
		item.Reset()
	}
	for _, r := range s {
		if r == '"' {
			quoted = !quoted
		}
		if r == '\n' || r == '\r' || (!quoted && (r == ',' || r == ';')) {
			flush()
			quoted = false
			continue
		}
		item.WriteRune(r)
	}
	flush()
	return out
}

// checkEmailEditRequest refuses an edit the request may not carry: with a
// decline, with a scope that outlives this email, or with a narrowing. It
// reads the request only; the edit itself is checked by editedEmail. nil when
// the request carries none.
func checkEmailEditRequest(req approvalRequest, n *approvalNarrowing) error {
	if !req.EmailEdits.present {
		return nil
	}
	if req.EmailEdits.fields == nil {
		return errors.New("email_edits is null: send the edited fields, or leave it out to send the email as staged")
	}
	if !req.Approved {
		return errors.New("email_edits goes with an approval; to decline, send approved false without it")
	}
	if scope := strings.TrimSpace(req.Scope); scope != "" && scope != "once" {
		return errors.New("an edited email is approved for this send only; use scope once")
	}
	if n != nil {
		return errors.New("email_edits cannot be combined with a narrowed approval")
	}
	return nil
}

// checkedEmailEdit is the edited email to approve, held to every check a staged
// one meets (editedEmail, validateEditedEmail), or nil when there is none.
func (s *Server) checkedEmailEdit(ctx context.Context, a *store.Approval, req approvalRequest) (*store.ApprovalEmailEdit, error) {
	edit, err := s.editedEmail(a, req)
	if err != nil {
		return nil, err
	}
	return edit, s.validateEditedEmail(ctx, a, edit)
}

// editedEmail turns a request's email_edits into the record to approve, or nil
// when they change nothing (the email is then sent as staged). An error is
// the person's to fix; nothing has been claimed.
func (s *Server) editedEmail(a *store.Approval, req approvalRequest) (*store.ApprovalEmailEdit, error) {
	if !req.EmailEdits.present || len(req.EmailEdits.fields) == 0 {
		return nil, nil
	}
	surface, ok := offeredEmailEdit(a)
	if !ok {
		return nil, errors.New("this action cannot be edited here: approve or decline it as it is")
	}
	changed := map[string]any{}
	for _, f := range emailEditFields {
		text, sent := req.EmailEdits.fields[f.key]
		if !sent {
			continue
		}
		if _, editable := surface.list[f.arg]; !editable {
			// Named, not dropped: the person changed it and must know it
			// would not have been sent.
			return nil, errors.New("this card does not offer editing one of the changed fields: reload it and try again")
		}
		value, isChanged, err := surface.editedValue(f.arg, text)
		if err != nil {
			return nil, err
		}
		if isChanged {
			changed[f.arg] = value
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	edit := &store.ApprovalEmailEdit{StagedSHA256: emailArgsDigest(a.ArgsJSON), Args: changed}
	raw, err := json.Marshal(surface.edited(edit))
	if err != nil {
		return nil, err
	}
	if err := s.checkEditedArguments(a, s.emailEditCatalog(), string(raw)); err != nil {
		return nil, err
	}
	return edit, nil
}

// checkEditedArguments holds the edited call to what staging holds a call to,
// without asking anyone: the values its schema allows, placeholders the
// runtime does not fill in, and the person's own standing refusals in this
// chat (a deny on to_email=*@example.com covers an address typed here too).
func (s *Server) checkEditedArguments(a *store.Approval, catalog []mcp.ServerTool, edited string) error {
	if agentcore.HasUnresolvedToolPlaceholder(edited) {
		return errors.New("the email still holds a \"${tool:\" placeholder that nothing will fill in: replace it with the actual text")
	}
	if len(catalog) > 0 {
		if err := prevalidateStagedMCPArguments(catalog, a.ToolName, edited); err != nil {
			return errors.New("the connector does not accept one of the edited values")
		}
	}
	if p, ok := s.sessionApprovals.MatchForUser(a.ConversationID, a.UserEmail, a.ToolName, edited); ok && p.Mode == "deny" {
		// A refusal that already covers the staged email is not about the
		// edit: pressing Send on this card overrides it, as it does today.
		if q, staged := s.sessionApprovals.MatchForUser(a.ConversationID, a.UserEmail, a.ToolName, a.ArgsJSON); !staged || q.Mode != "deny" {
			return errors.New("you chose to decline emails like this one in this chat, so the edited email cannot be sent")
		}
	}
	return nil
}

// editedValue checks one edited field and returns it in the shape the call
// uses, and whether it differs from the staged one.
func (s *emailEditSurface) editedValue(arg, text string) (value any, changed bool, err error) {
	switch arg {
	case store.EmailArgSubject:
		subject := strings.TrimSpace(text)
		if subject == strings.TrimSpace(firstString(s.args, arg)) {
			return nil, false, nil
		}
		return subject, true, checkEditedSubject(subject, firstString(s.args, arg))
	case store.EmailArgBody:
		staged := firstString(s.args, arg)
		body := strings.ReplaceAll(text, "\r\n", "\n")
		if body == strings.ReplaceAll(staged, "\r\n", "\n") {
			return nil, false, nil
		}
		// A text box writes line breaks as \n; a body staged with \r\n keeps
		// its own.
		if strings.Contains(staged, "\r\n") {
			body = strings.ReplaceAll(body, "\n", "\r\n")
		}
		return body, true, s.checkEditedBody(body)
	}
	list := splitRecipients(text)
	staged := emailRecipients(s.args[arg])
	if slices.Equal(list, staged) {
		return nil, false, nil
	}
	if len(list) == 0 {
		if arg == store.EmailArgTo {
			return nil, false, errors.New("the email has no recipient: add at least one address in To")
		}
		return nil, true, nil
	}
	if limit := max(maxEditedRecipients, len(staged)); len(list) > limit {
		return nil, false, fmt.Errorf("a field has %d recipients and at most %d can be sent from a card: remove some", len(list), limit)
	}
	if err := checkEditedRecipients(list, staged); err != nil {
		return nil, false, err
	}
	if s.list[arg] {
		return list, true, nil
	}
	return strings.Join(list, ", "), true, nil
}

func checkEditedSubject(subject, staged string) error {
	switch {
	case subject == "":
		return errors.New("the subject is empty: write one")
	case utf8.RuneCountInString(subject) > maxEditedSubjectRunes:
		return fmt.Errorf("the subject is longer than %d characters: shorten it", maxEditedSubjectRunes)
	case addsHiddenRune(subject, staged):
		return errors.New("the subject contains a line break or a hidden character: type it again without it")
	}
	return nil
}

// checkEditedBody holds an edited body to the staged one's format: plain text
// does not become HTML by gaining a tag, and simple HTML stays simple.
func (s *emailEditSurface) checkEditedBody(body string) error {
	staged := firstString(s.args, store.EmailArgBody)
	switch {
	case strings.TrimSpace(body) == "":
		return errors.New("the body is empty: write the email's text")
	case len(body) > maxEditedEmailBody:
		return errors.New("the body is longer than 1 MiB: shorten it")
	case addsRune(body, staged, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}):
		return errors.New("the body contains a control character: type that part again without it")
	case addsRune(body, staged, isBidiOverride):
		return errors.New("the body contains a character that changes the direction of the text: type that part again without it")
	}
	format, editable := emailBodyFormat(firstString(s.args, "content_type"), body)
	if format != s.bodyFormat {
		return errors.New("the body is plain text and cannot contain HTML tags: remove them")
	}
	if !editable {
		return errors.New("the body can only use simple HTML tags such as <p>, <br>, <strong>, <ul> and <a href>, without styles: remove the others")
	}
	return nil
}

// checkEditedRecipients requires each entry to be one address, bare or as
// Name <address>, that a mail server could route. staged is the field as it
// was: a hidden character one of its entries already had does not stop the
// person from changing another.
func checkEditedRecipients(list, staged []string) error {
	for _, item := range list {
		bad := fmt.Errorf("%q is not an email address: correct it or remove it", clipClientValue(item))
		if len(item) > maxEditedRecipientBytes || (!slices.Contains(staged, item) && addsHiddenRune(item, "")) {
			return bad
		}
		addr, err := mail.ParseAddress(item)
		if err != nil {
			return bad
		}
		// Bare, or a name before <address>: a comment form would reach the
		// connector as written, which may read another address from it.
		if item != addr.Address && !strings.HasSuffix(item, "<"+addr.Address+">") {
			return bad
		}
		// A joiner has its place in a name, never in an address.
		if !slices.Contains(staged, item) && strings.ContainsAny(addr.Address, joiners) {
			return bad
		}
		local, domain, _ := strings.Cut(addr.Address, "@")
		if local == "" || strings.Contains(domain, "@") || !strings.Contains(strings.Trim(domain, "."), ".") || strings.ContainsAny(domain, " []") {
			return bad
		}
		// The bundles' senders split a field at commas and semicolons without
		// reading quotes, so a name holding one would become two recipients.
		if strings.ContainsAny(item, ",;") {
			return fmt.Errorf("remove the comma or semicolon from the name in %q", clipClientValue(item))
		}
	}
	return nil
}

// joiners are the zero-width joiner and non-joiner: Persian, Hindi and Bengali
// spelling and many emoji are written with them.
const joiners = "\u200c\u200d"

// addsHiddenRune reports a control or invisible formatting character (a line
// break, a zero-width space, a direction override) in a single-line value,
// which would make what is sent differ from what the card shows.
func addsHiddenRune(s, staged string) bool {
	return addsRune(s, staged, func(r rune) bool {
		return unicode.IsControl(r) || (unicode.Is(unicode.Cf, r) && !strings.ContainsRune(joiners, r))
	})
}

// addsRune reports whether s holds a refused character more often than the
// staged text did. One the staged text already had is not the person's, and
// must not keep them from fixing something else.
func addsRune(s, staged string, refused func(rune) bool) bool {
	if !utf8.ValidString(s) {
		return true
	}
	had := map[rune]int{}
	for _, r := range staged {
		if refused(r) {
			had[r]++
		}
	}
	for _, r := range s {
		if refused(r) {
			if had[r]--; had[r] < 0 {
				return true
			}
		}
	}
	return false
}

// isBidiOverride reports a character that starts or ends an overridden,
// embedded or isolated run of text, which can show words in another order than
// the one they are sent in. The plain direction marks are not among them: they
// are ordinary in Arabic and Hebrew text.
func isBidiOverride(r rune) bool {
	return (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
}

func emailArgsDigest(argsJSON string) string {
	sum := sha256.Sum256([]byte(argsJSON))
	return hex.EncodeToString(sum[:])
}

// edited lays an edit over the staged arguments. The staged map is copied: the
// surface keeps the staged call.
func (s *emailEditSurface) edited(e *store.ApprovalEmailEdit) map[string]any {
	out := make(map[string]any, len(s.args))
	for k, v := range s.args {
		out[k] = v
	}
	for arg, v := range e.Args {
		switch t := v.(type) {
		case nil:
			delete(out, arg)
		case []string:
			list := make([]any, 0, len(t))
			for _, item := range t {
				list = append(list, item)
			}
			out[arg] = list
		default:
			out[arg] = t
		}
	}
	return out
}

// applyEmailEdit is the argument map an edited email runs with. The record is
// checked against the staged call itself: made to exactly this call (its
// digest), editing only what may be edited on it, each value in the call's own
// shape and still valid. Anything else refuses the run: sending the staged
// email instead would send what the person replaced.
func applyEmailEdit(a *store.Approval) (map[string]any, error) {
	refuse := func(why string) (map[string]any, error) {
		return nil, fmt.Errorf("the email was edited on its card, but the record of the edit %s; nothing was sent", why)
	}
	e, err := store.ParseApprovalEmailEdit(a.EmailEditJSON)
	if err != nil {
		return refuse("could not be read")
	}
	if a.NarrowedJSON != "" || e.StagedSHA256 != emailArgsDigest(a.ArgsJSON) {
		return refuse("does not match the staged email")
	}
	surface, ok := offeredEmailEdit(a)
	if !ok {
		return refuse("is for an email that cannot be edited")
	}
	for _, f := range emailEditFields {
		v, edits := e.Args[f.arg]
		if !edits {
			continue
		}
		wantList, editable := surface.list[f.arg]
		if !editable {
			return refuse("changes something that cannot be edited on it")
		}
		var problem error
		switch t := v.(type) {
		case nil:
			if f.arg != store.EmailArgCc && f.arg != store.EmailArgBcc {
				return refuse("removes a required field")
			}
		case []string:
			if !f.recipients || !wantList || len(t) == 0 {
				return refuse("has a value of the wrong shape")
			}
			problem = checkEditedRecipients(t, emailRecipients(surface.args[f.arg]))
		case string:
			switch {
			case f.arg == store.EmailArgSubject:
				problem = checkEditedSubject(t, firstString(surface.args, f.arg))
			case f.arg == store.EmailArgBody:
				problem = surface.checkEditedBody(t)
			case wantList:
				return refuse("has a value of the wrong shape")
			default:
				list := splitRecipients(t)
				if len(list) == 0 {
					return refuse("has no recipient")
				}
				problem = checkEditedRecipients(list, emailRecipients(surface.args[f.arg]))
			}
		}
		if problem != nil {
			return refuse("holds a value that is not valid")
		}
	}
	return surface.edited(e), nil
}

// validateEditedEmail asks the bundle's validate_email_content about the edited
// email, as staging does for the model's (prevalidateEmail), on the seat the
// email will be sent from. An error is the validator's refusal, for the
// person to act on; a validator that cannot be reached lets the send go on, as
// at staging, because the sender still checks it.
func (s *Server) validateEditedEmail(ctx context.Context, a *store.Approval, edit *store.ApprovalEmailEdit) error {
	if edit == nil || s.agent == nil || (s.cfg != nil && s.cfg.MockMode) {
		return nil
	}
	// Staging never sends a body to a server the user connected before the
	// send is approved; neither does this.
	if s.isRemoteConnectionName(ctx, a.UserEmail, a.MCPServer) {
		return nil
	}
	edited := *a
	record, err := json.Marshal(edit)
	if err != nil {
		return err
	}
	edited.EmailEditJSON = string(record)
	args, err := applyEmailEdit(&edited)
	if err != nil {
		return err
	}
	if !agentcore.HasEmailFileArguments(a.ToolName) || firstString(args, store.EmailArgBody) == "" {
		return nil
	}
	openCtx, cancel := context.WithTimeout(ctx, approvalScopeOpenTimeout)
	broker, catalog, release, err := s.approvalMCPScope(openCtx, a)
	cancel()
	if err != nil {
		logging.From(ctx).Error("edited email: no validator was asked", "approval_id", safe.LogSafe(a.ID), "err", err)
		return nil
	}
	defer release()
	tool := a.ToolName
	if _, rerr := resolveEmailValidationServer(catalog, tool); rerr != nil && s.agent.MCPBroker() != nil {
		// The seat's own scope has no validator: staging falls back to
		// another bundle server that does, so this does too.
		broker, catalog, tool = s.agent.MCPBroker(), s.agent.MCPCatalog(), "send_email"
	}
	return validateEmailContent(ctx, broker, catalog, tool, args)
}

// claimApprovedEmailEdit claims an email card approved with the person's
// edits, writing them (and the Private choice, when made) in the same UPDATE.
// On a won claim it sets a.EmailEditJSON (execution reads it) and logs the
// audit line, which names the changed fields and never a value.
func (s *Server) claimApprovedEmailEdit(ctx context.Context, user, convID string, a *store.Approval, edit *store.ApprovalEmailEdit, private *bool) (bool, error) {
	record, err := json.Marshal(edit)
	if err != nil {
		return false, err
	}
	claimed, err := s.store.ClaimApprovalEmailEdited(ctx, user, a.ID, approvalExecutingSentinel, string(record), private)
	if err == nil && claimed {
		a.EmailEditJSON, a.PrivateChoice = string(record), private
		logging.From(ctx).Info("audit: approval email edited", "user", safe.LogSafe(user), "changed", strings.Join(edit.ChangedFields(), ", "), "approval_id", safe.LogSafe(a.ID), "tool", safe.LogSafe(a.ToolName), "conv_id", safe.LogSafe(convID))
	}
	return claimed, err
}

// approvalEmailEditNote is fleet's line under an edited email's result, for
// the model: the changed fields, the final recipients and subject. The line
// is never shortened by the result's size bound, so it is built to the room
// fleet's lines have (agentcore.ApprovalTrailerRoom, less a stop line's): a
// long recipient list ends with how many more there are.
//
// The values are the person's and the model's text, which the output rules
// (PII, the guardrail) must have a say in: when they would alter or withhold
// the line, it names the changed fields only. "" for an email that was not
// edited.
func approvalEmailEditNote(ctx context.Context, a *store.Approval) string {
	if a.EmailEditJSON == "" {
		return ""
	}
	e, err := store.ParseApprovalEmailEdit(a.EmailEditJSON)
	if err != nil {
		return store.EmailEditNote([]string{"unknown"}, "")
	}
	changed := e.ChangedFields()
	plain := store.EmailEditNote(changed, "")
	args, err := applyEmailEdit(a)
	if err != nil {
		return plain
	}
	room := agentcore.ApprovalTrailerRoom() - approvalStopTrailerReserve(a.ToolName) - len(plain) - len(" .")
	detail := emailEditDetail(args, room)
	if detail == "" {
		return plain
	}
	note := store.EmailEditNote(changed, detail)
	if _, withheld, governed := governApprovalResult(ctx, a, note, false); withheld || governed != note {
		return plain
	}
	return note
}

// maxNotedBodyBytes bounds the body in approvalEmailBodyNote.
const maxNotedBodyBytes = 16 << 10

// approvalEmailBodyNote is fleet's line under an edited email that was not sent
// and whose body the person had changed: their text, so that a retry the
// assistant stages starts from it. It is held to the output rules like the
// edit's own line, and sized to the room the result and fleet's other lines
// leave (agentcore.ApprovalTrailerSpare), so it never costs the result a byte.
// "" for every other call.
func approvalEmailBodyNote(ctx context.Context, a *store.Approval, resultText, otherNotes string) string {
	if a.EmailEditJSON == "" {
		return ""
	}
	e, err := store.ParseApprovalEmailEdit(a.EmailEditJSON)
	if err != nil {
		return ""
	}
	body, changed := e.Args[store.EmailArgBody].(string)
	if !changed {
		return ""
	}
	spare := agentcore.ApprovalTrailerSpare(len(resultText), len(otherNotes))
	const extentRoom = len("the first 1048576 of 1048576 bytes")
	room := min(maxNotedBodyBytes, spare-len(store.EmailBodyNote(`""`, ""))-extentRoom)
	quoted, kept := quoteWithin(body, room)
	extent := "complete"
	if kept < len(body) {
		extent = fmt.Sprintf("the first %d of %d bytes", kept, len(body))
	}
	if kept > 0 {
		note := store.EmailBodyNote(quoted, extent)
		if _, withheld, governed := governApprovalResult(ctx, a, note, false); !withheld && governed == note {
			return note
		}
	}
	if fallback := store.EmailBodyNote("", ""); len(fallback) <= spare {
		return fallback
	}
	return ""
}

// quoteWithin writes the longest start of s that fits room bytes as one JSON
// string, and says how many bytes of s it holds.
func quoteWithin(s string, room int) (quoted string, kept int) {
	for kept = len(s); kept > 0; {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // the tags of an HTML body stay readable
		if enc.Encode(s[:kept]) != nil {
			return "", 0
		}
		quoted = strings.TrimSuffix(b.String(), "\n")
		if len(quoted) <= room {
			return quoted, kept
		}
		kept = min(kept-1, max(0, room)*kept/len(quoted))
		for kept > 0 && !utf8.RuneStart(s[kept]) {
			kept--
		}
	}
	return "", 0
}

// emailSendRejected reads a sender's answer that says the email did not go out:
// a payload with an error, or a status outside 2xx. The web card reads the same
// two fields (EmailSendResult).
func emailSendRejected(text string) bool {
	var p struct {
		Error      any      `json:"error"`
		StatusCode *float64 `json:"status_code"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &p) != nil {
		return false
	}
	message, _ := p.Error.(string)
	return strings.TrimSpace(message) != "" || (p.StatusCode != nil && (*p.StatusCode < 200 || *p.StatusCode >= 300))
}

// maxNotedSubjectRunes bounds the subject in the note.
const maxNotedSubjectRunes = 120

// emailEditDetail writes the final recipients and subject in at most room
// bytes, or "" when not even their start fits.
func emailEditDetail(args map[string]any, room int) string {
	subject := ""
	if v := firstString(args, store.EmailArgSubject); v != "" {
		r := []rune(v)
		if len(r) > maxNotedSubjectRunes {
			v = string(r[:maxNotedSubjectRunes]) + "…"
		}
		subject = fmt.Sprintf(", subject %q", v)
	}
	type recipient struct{ label, addr string }
	var all []recipient
	for _, f := range emailEditFields {
		if f.recipients {
			for _, r := range emailRecipients(args[f.arg]) {
				all = append(all, recipient{f.label, r})
			}
		}
	}
	const head = "It is addressed "
	const moreRoom = len(" and 9999 more")
	out, label, shown := head, "", 0
	for _, r := range all {
		next := ", "
		if r.label != label {
			if next = r.label + " "; shown > 0 {
				next = "; " + next
			}
		}
		next += fmt.Sprintf("%q", r.addr)
		if len(out)+len(next)+len(subject)+moreRoom > room {
			break
		}
		out, label, shown = out+next, r.label, shown+1
	}
	if shown == 0 {
		return ""
	}
	if left := len(all) - shown; left > 0 {
		out += fmt.Sprintf(" and %d more", left)
	}
	return out + subject
}

// withApprovalEmailEdit adds a settled card's `email_edit`: the changed fields
// as they were sent. The card's summary stays the staged email, so the client
// can show both. Absent for every other row, so its payload is unchanged.
func withApprovalEmailEdit(payload map[string]any, a *store.Approval) map[string]any {
	if a == nil || a.EmailEditJSON == "" {
		return payload
	}
	e, err := store.ParseApprovalEmailEdit(a.EmailEditJSON)
	if err != nil {
		return payload
	}
	out := map[string]any{}
	for _, f := range emailEditFields {
		v, changed := e.Args[f.arg]
		if !changed {
			continue
		}
		if f.recipients {
			out[f.key] = emailRecipients(v)
		} else {
			out[f.key] = v
		}
	}
	payload["email_edit"] = out
	return payload
}

// withEmailEditOutcome tells a client that sent email_edits whether the email
// this card settled with is the one it sent (`email_edit_applied`). It is
// false when the card expired, or was decided elsewhere, before this request:
// nothing the person wrote was sent then, and the card must say so. A repeat
// of a request that did win (its answer was lost) reads true, because it is
// decided from the recorded edit.
func (s *Server) withEmailEditOutcome(ctx context.Context, d approvalDecision, user, approvalID string, req approvalRequest) approvalDecision {
	if !req.EmailEdits.present || d.body == nil {
		return d
	}
	applied := false
	if a, err := s.store.GetApproval(ctx, user, approvalID); err == nil && a != nil && a.Status == "approved" {
		want, werr := s.editedEmail(a, req)
		record := ""
		if want != nil {
			b, _ := json.Marshal(want)
			record = string(b)
		}
		applied = werr == nil && record == a.EmailEditJSON
	}
	d.body["email_edit_applied"] = applied
	return d
}

// ledgerApproval is a as the assistant's record of settled actions must read
// it: an edited email's arguments are the ones it was approved with.
func ledgerApproval(a store.Approval) store.Approval {
	if a.EmailEditJSON == "" {
		return a
	}
	// No describer card describes an edited email (emailEditSurfaceFor), and
	// arguments that cannot be reconciled are left out, never the staged ones.
	a.CardJSON = ""
	args, err := applyEmailEdit(&a)
	if err != nil {
		a.ArgsJSON = ""
		return a
	}
	b, _ := json.Marshal(args)
	a.ArgsJSON = string(b)
	return a
}
