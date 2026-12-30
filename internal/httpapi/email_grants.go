// "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md).
//
// A grant is made in one place, handleApproval, by the chat's owner pressing
// Send on a card in the web UI, and used in one place, tryEmailGrant, after
// every check a staged email passes. It replaces the click. Whatever is not
// plainly covered stages the card.

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/emailgrant"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// maxEmailGrantEntries bounds one card's choice.
const maxEmailGrantEntries = 100

// mayUseEmailGrants reports a turn that acts as the person who sent it, on
// their own word: a message they sent from the web UI, a patrol of theirs, or
// a resume of such a turn. Everything else is not named here and so asks: an
// API key or another client, a card a countdown submitted, an administrator's
// message, a webhook. That the person owns the chat and gave the grant is
// checked per email (tryEmailGrant).
func (r *chatRequest) mayUseEmailGrants() bool {
	if r.adminSender != "" {
		return false
	}
	switch r.inputKind {
	case "":
		return r.webUI && r.attended()
	case agent.InputKindChatPatrol:
		return true
	case agent.InputKindApprovalResume:
		return r.resumeGrantsApply
	}
	return false
}

// steerFromPerson reports a queued message a running turn may take without
// losing the chat's email grants: sent by hand from the web UI.
func steerFromPerson(row store.InputQueueRow) bool {
	return decodeQueuedViewContext(row.ViewContext).Web &&
		!strings.HasPrefix(row.ClientInputID, store.UIAutoSubmitClientInputPrefix)
}

// emailGrantTool reports a tool a grant can cover: an outbound email sender of
// one of the bundle's MCP servers. Not a template sender: its card shows
// arguments, not the email. Not one the bundle keeps to a decision per call or
// out of unattended use; both lists outrank a person's choice.
func emailGrantTool(toolName, server string) bool {
	return strings.HasPrefix(toolName, "mcp_") && agentcore.IsOutboundEmailTool(toolName) && tools.IsEmailToolName(toolName) &&
		server != "" && server != mcp.HTTPToolServerName && server != mcp.A2AToolServerName &&
		agentcore.SessionApprovalAllowed(toolName) && !agentcore.AutonomousBlocked(toolName)
}

// tryEmailGrant lets an email go without a card when the chat's grants cover
// it, leaving a receipt. The caller has already applied everything else a card
// would have met: argument checks, the person's session denies, the email's
// files and body, and the bundle's validator. held says why a covered email
// needs its card after all.
//
// callInput is what the model wrote and what the connector is sent from;
// rawInput is what a card would show. Both are read, and must agree on who
// the email goes to.
//
// describe is the tool's card describer (describeApproval), asked only once a
// grant covers the email; its answer is kept for the card that may follow.
func (a *approvalStager) tryEmailGrant(toolName, toolCallID, callInput, rawInput string, describe func() (string, *ApprovalCardRefusal)) (went bool, held string) {
	if a.store == nil || a.mayUseEmailGrants == nil || !a.mayUseEmailGrants() || a.adminTurn() ||
		!pgtext.SameEmail(a.userEmail, a.convOwnerEmail()) || a.isDynamicRemoteServerTool(toolName) {
		return false, ""
	}
	seat := a.seatFor(toolName)
	if !emailGrantTool(toolName, seat.Server) {
		return false, ""
	}
	asked, ok := emailgrant.Parse(callInput)
	if !ok {
		return false, ""
	}
	email, ok := emailgrant.Parse(rawInput)
	if !ok || !slices.Equal(asked.Recipients, email.Recipients) || !slices.Equal(asked.ReplyTo, email.ReplyTo) || asked.Private != email.Private {
		return false, ""
	}
	result := store.NotifyRecordRunningPrefix + ": you chose not to be asked again for these recipients in this chat."
	send := store.EmailGrantSend{
		ConversationID: a.conversationID, UserEmail: a.userEmail,
		ToolName: toolName, ToolCallID: toolCallID, ArgsJSON: rawInput,
		Seat: seat, Email: email, ResultText: result, ExpiresAt: a.expiryUnixFor(toolName),
	}
	covered, err := a.store.EmailGrantsCover(a.ctx, send)
	if err != nil {
		a.logAutonomousRecordFailure("email grant check failed; asking with a card", toolName, err)
	}
	if err != nil || !covered {
		return false, ""
	}
	cardJSON, refusal := describe()
	if refusal != nil {
		// Staging answers it: nothing is sent and the model hears why.
		return false, ""
	}
	send.CardJSON = cardJSON
	// Asked again: a message from another client may have reached the turn
	// (steerMailbox.offer) while the store and the describer answered.
	if !a.mayUseEmailGrants() {
		return false, ""
	}
	approval, held, err := a.store.ClaimEmailGrantSend(a.ctx, send)
	if err != nil {
		if approval != nil {
			// The write may have gone through although it reported an error.
			a.abandonRecord(toolName, approval.ID, err)
		}
		a.logAutonomousRecordFailure("email grant check failed; asking with a card", toolName, err)
		return false, ""
	}
	if approval == nil {
		return false, held
	}
	call := recordKey{toolCallID: toolCallID, tool: toolName, rawInput: callInput}
	handedOver := false
	defer a.settleRecordNotHandedOver(call, approval.ID, result, &handedOver)
	a.trackRecord(call, approval.ID, result)
	a.emitUserScoped("tool.action_recorded", withApprovalCard(withEmailGrantReceipt(map[string]any{
		"approval_id":    approval.ID,
		"tool":           toolName,
		"summary":        summarizeApprovalInput(toolName, rawInput, a.conversationID, true, a.emailLogoPath),
		"result_text":    result,
		"record_running": true,
		"mcp_server":     approval.MCPServer,
		"mcp_account":    approval.MCPAccount,
	}, approval), approval))
	a.emitUserScoped("tool.auto_resolved", map[string]any{"tool": toolName, "mode": "approve", "via": "email_grant"})
	logging.From(a.ctx).Info("audit: email sent on a grant", "user", safe.LogSafe(a.userEmail), "approval_id", safe.LogSafe(approval.ID),
		"tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(a.conversationID), "recipients", len(email.Recipients))
	handedOver = true
	return true, ""
}

// noteEmailGrantHeld keeps on the card why it was shown although the chat's
// grants cover the email.
func (a *approvalStager) noteEmailGrantHeld(approval *store.Approval, held string) {
	if held == "" {
		return
	}
	if ok, err := a.store.SetApprovalEmailGrantHeld(a.ctx, a.userEmail, approval.ID, held); err != nil || !ok {
		logging.From(a.ctx).Error("email grant: note on the card failed", "approval_id", safe.LogSafe(approval.ID), "ok", ok, "err", err)
		return
	}
	approval.EmailGrantHeld = held
}

// withEmailGrantOffer adds to a pending email card the chat's owner may answer
// what "Don't ask again" starts from: the other people this email goes to, as
// a grant would name them. Absent when no grant made here could let a later
// email go, so the choice is never offered in vain. userConnected reports a
// tool on a server the user added themselves.
func withEmailGrantOffer(payload map[string]any, a *store.Approval, owner string, userConnected func() bool) map[string]any {
	if a == nil || a.Status != "pending" {
		return payload
	}
	if a.EmailGrantHeld != "" {
		payload["email_grant_held"] = a.EmailGrantHeld
	}
	if !emailGrantTool(a.ToolName, a.MCPServer) || !pgtext.SameEmail(a.UserEmail, owner) || userConnected() {
		return payload
	}
	email, ok := emailgrant.Parse(a.ArgsJSON)
	if !ok {
		return payload
	}
	self, _ := emailgrant.Canonical(owner)
	payload["email_grant_offer"] = map[string]any{
		"owner":     self,
		"addresses": email.Others(owner),
		"domains":   emailgrant.OwnDomains(email.Others(owner)),
		"reply_to":  emailgrant.Email{Recipients: email.ReplyTo}.Others(owner),
	}
	return payload
}

// withEmailGrantReceipt adds the grants that let an email go to its record.
func withEmailGrantReceipt(payload map[string]any, a *store.Approval) map[string]any {
	if used := store.ParseUsedEmailGrants(a.EmailGrantJSON); len(used) > 0 {
		payload["email_grants"] = used
	}
	return payload
}

// emailGrantField is the approve request's `email_grant`: the addresses and
// domains the card showed when the person ticked "Don't ask again".
type emailGrantField struct {
	present bool
	entries []emailgrant.Entry
}

// UnmarshalJSON takes {"addresses": [...], "domains": [...]} and nothing else.
func (f *emailGrantField) UnmarshalJSON(b []byte) error {
	f.present, f.entries = true, nil
	var raw struct {
		Addresses []string `json:"addresses"`
		Domains   []string `json:"domains"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if len(raw.Addresses)+len(raw.Domains) > maxEmailGrantEntries {
		return errors.New("email_grant names too many recipients")
	}
	for _, v := range raw.Addresses {
		f.entries = append(f.entries, emailgrant.Entry{Kind: emailgrant.KindAddress, Value: v})
	}
	for _, v := range raw.Domains {
		f.entries = append(f.entries, emailgrant.Entry{Kind: emailgrant.KindDomain, Value: v})
	}
	return nil
}

// checkEmailGrantRequest refuses a choice the request may not carry, before
// anything else reads it. Only a person pressing Send in the web UI can allow
// emails: any other way to decide a card (a group, Slack, an API key, the CLI)
// leaves clickedInWeb false.
func checkEmailGrantRequest(req approvalRequest) error {
	if !req.EmailGrant.present {
		return nil
	}
	if !req.clickedInWeb {
		return errors.New("email_grant is only taken from the web app; send this approval without it")
	}
	if !req.Approved {
		return errors.New("email_grant goes with an approval; to decline, send approved false without it")
	}
	if scope := strings.TrimSpace(req.Scope); scope != "" && scope != "once" {
		return errors.New("email_grant covers later emails; use scope once")
	}
	return nil
}

// requestedEmailGrant is the choice to store with this approval, or nil. It is
// checked against the recipients the email will have, the person's edits
// included, so nobody the card did not show can be allowed. The rest is read
// as staged: the assistant's next email starts from that, not from the edits,
// and a choice that could never let it go is refused rather than stored. So is
// one made with the Private box changed.
func (s *Server) requestedEmailGrant(ctx context.Context, a *store.Approval, req approvalRequest, edit *store.ApprovalEmailEdit, owner string) (*store.EmailGrantChoice, error) {
	if !req.EmailGrant.present {
		return nil, nil
	}
	refused := errors.New("this choice is not possible for these recipients: untick \"Don't ask again\" and send the email")
	if !pgtext.SameEmail(a.UserEmail, owner) || !emailGrantTool(a.ToolName, a.MCPServer) || s.isRemoteConnectionName(ctx, a.UserEmail, a.MCPServer) {
		return nil, refused
	}
	argsJSON := a.ArgsJSON
	if edit != nil {
		edited := *a
		record, err := json.Marshal(edit)
		if err != nil {
			return nil, err
		}
		edited.EmailEditJSON = string(record)
		args, err := applyEmailEdit(&edited)
		if err != nil {
			return nil, err
		}
		var staged map[string]any
		if err := decodeJSONNumbers([]byte(a.ArgsJSON), &staged); err != nil {
			return nil, err
		}
		for _, name := range []string{store.EmailArgSubject, store.EmailArgBody} {
			if v, ok := staged[name]; ok {
				args[name] = v
			}
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		argsJSON = string(raw)
	}
	email, ok := emailgrant.Parse(argsJSON)
	if !ok || !email.CheckChoice(req.EmailGrant.entries, owner) || (req.Private != nil && *req.Private != email.Private) {
		return nil, refused
	}
	for _, e := range req.EmailGrant.entries {
		if _, ok := emailgrant.ParseEntry(e.Kind, e.Value); !ok {
			return nil, refused
		}
	}
	return &store.EmailGrantChoice{Entries: req.EmailGrant.entries, Private: email.Private}, nil
}

// claimApprovedWithGrant claims an email card with the person's "Don't ask
// again" choice, and their edits and Private choice when made, in one write.
func (s *Server) claimApprovedWithGrant(ctx context.Context, user, convID string, a *store.Approval, edit *store.ApprovalEmailEdit, private *bool, choice store.EmailGrantChoice) (bool, error) {
	record := ""
	if edit != nil {
		raw, err := json.Marshal(edit)
		if err != nil {
			return false, err
		}
		record = string(raw)
	}
	claimed, err := s.store.ClaimApprovalWithEmailGrant(ctx, user, a.ID, approvalExecutingSentinel, record, private, choice)
	if err == nil && claimed {
		a.EmailEditJSON, a.PrivateChoice = record, private
		domains := 0
		for _, e := range choice.Entries {
			if e.Kind == emailgrant.KindDomain {
				domains++
			}
		}
		logging.From(ctx).Info("audit: email grant given", "user", safe.LogSafe(user), "addresses", len(choice.Entries)-domains, "domains", domains,
			"approval_id", safe.LogSafe(a.ID), "tool", safe.LogSafe(a.ToolName), "conv_id", safe.LogSafe(convID))
	}
	return claimed, err
}

// approvalClaimError answers a claim that failed; the card is still pending.
func approvalClaimError(ctx context.Context, err error) approvalDecision {
	if errors.Is(err, store.ErrEmailGrantNotAllowed) {
		return approvalError(http.StatusConflict, "this chat or your account changed, so nothing was sent: reload the chat and try again")
	}
	return approvalInternalError(ctx, err)
}

// emailGrants serves GET /email-grants: everything the caller allowed, in
// every chat.
func (s *Server) emailGrants(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	list, err := s.store.ListEmailGrants(r.Context(), userFromCtx(r.Context()))
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, g := range list {
		out = append(out, map[string]any{
			"id": g.ID, "conversation_id": g.ConversationID, "conversation_title": g.ConversationTitle,
			"kind": g.Kind, "value": g.Value, "tool": g.ToolName, "mcp_server": g.Seat.Server, "mcp_account": g.Seat.Account, "created_at": g.CreatedAt,
		})
	}
	writeJSON(w, r, map[string]any{"grants": out})
}

// emailGrantByID serves DELETE /email-grants/{id}. Any of the person's clients
// may remove a grant; an id that is not theirs, or gone, answers 204 too, since
// either way it allows nothing.
func (s *Server) emailGrantByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", "DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user := userFromCtx(r.Context())
	removed, err := s.store.RemoveEmailGrant(r.Context(), user, strings.TrimPrefix(r.URL.Path, "/email-grants/"))
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	if removed != nil {
		logging.From(r.Context()).Info("audit: email grant removed", "user", safe.LogSafe(user), "conv_id", safe.LogSafe(removed.ConversationID))
	}
	w.WriteHeader(http.StatusNoContent)
}
