package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/creds"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// What a chat push says (docs/PUSH-NOTIFICATIONS.md): which chat, in the
// title, and what is waiting or finished there, in the body. Neither ever
// comes from a call's arguments or its result.

const chatPushTimeout = 30 * time.Second

// chatPushTitle is the chat's name for a push to user, or "" when the push
// should not or cannot name it, and then says only what happened:
//
//   - a Lockdown chat: its title is not put on a lock screen;
//   - a chat still under the placeholder, which tells no chat from another;
//   - a chat user can no longer open (a participant removed since);
//   - a chat that could not be read. The push matters more than the name.
func (s *Server) chatPushTitle(ctx context.Context, user, convID string) string {
	conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, convID)
	if err != nil {
		logging.From(ctx).Warn("push: reading the chat's title failed; sending without it", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		return ""
	}
	if conv == nil || s.lockdownApplies(conv.Lockdown) {
		return ""
	}
	title := strings.Join(strings.Fields(conv.Title), " ")
	if title == "" || title == defaultConversationTitle {
		return ""
	}
	return formatApprovalAlertTitle(title)
}

// approvalPushLabel names an approval in a push: the describer's plain-words
// card title when there is a valid card ("Create 12 deals on PubMatic"), else
// the tool in the words the web card uses ("Update deal · PubMatic"), so
// nobody reads "mcp_pubmatic_update_deal" on a phone. connector gives a
// server's display name; nil, or "" from it, falls back to the server's id.
func approvalPushLabel(a *store.Approval, connector func(server string) string) string {
	if raw := approvalCardPayload(a); raw != nil {
		var c struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &c) == nil && strings.TrimSpace(c.Title) != "" {
			return c.Title
		}
	}
	server := strings.TrimSpace(a.MCPServer)
	action, ok := strings.CutPrefix(a.ToolName, "mcp_"+server+"_")
	if server == "" || !ok || action == "" {
		return humanizeIdentifier(strings.TrimPrefix(a.ToolName, "mcp_"))
	}
	// A named seat registers its tools as mcp_<server>_<account>_<tool>; the
	// account is not part of the action.
	if account := creds.CanonicalAccount(a.MCPAccount); account != "" {
		if rest, ok := strings.CutPrefix(action, account+"_"); ok && rest != "" {
			action = rest
		}
	}
	name := ""
	if connector != nil {
		name = strings.TrimSpace(connector(server))
	}
	if name == "" {
		name = humanizeIdentifier(strings.TrimSuffix(server, "_mcp"))
	}
	return humanizeIdentifier(action) + " · " + name
}

// humanizeIdentifier is approvalToolLabel.ts's humanize: "update_deal" reads
// "Update deal". An id made only of separators is returned as it is.
func humanizeIdentifier(id string) string {
	words := strings.Join(strings.FieldsFunc(id, func(r rune) bool { return r == '_' || r == '-' || r == ' ' }), " ")
	if words == "" {
		return id
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

// connectorDisplayName is the bundle's display name for an MCP server, "" when
// it declares none under that id.
func (s *Server) connectorDisplayName(server string) string {
	if s == nil || s.clientConfig == nil {
		return ""
	}
	for _, m := range s.clientConfig.ConnectorMeta() {
		if m.Name == server {
			return m.DisplayName
		}
	}
	return ""
}

// firePushNotification sends the "approval needed" Web Push (#292) to the
// person the card waits for, fire-and-forget: a detached, time-bounded
// goroutine, so the turn is never blocked on a push relay or on reading the
// chat's title, with the error only logged. No-op when push is unconfigured or
// the approval trigger flag (FLEET_PUSH_ON_APPROVAL_REQUEST) is off, and for
// preview_email: a draft on display waits for nobody's approval
// (docs/APPROVAL-CARDS.md).
func (a *approvalStager) firePushNotification(approval *store.Approval) {
	if approval == nil || approval.ToolName == previewEmailToolName || !a.push.ApprovalPushEnabled() { // nil-safe
		return
	}
	// Read now: the caller may go on changing the row.
	push, email, convID, chatTitle := a.push, a.userEmail, a.conversationID, a.chatPushTitle
	label, toolName := approvalPushLabel(approval, a.connectorName), approval.ToolName
	send := func() {
		// Independent of the turn context on purpose: the staged card outlives
		// the turn, so the notification should too.
		ctx, cancel := context.WithTimeout(detachedCtx(email, convID, ""), chatPushTimeout)
		defer cancel()
		title := ""
		if chatTitle != nil {
			title = chatTitle(ctx, email, convID)
		}
		if err := push.NotifyApprovalRequired(ctx, email, convID, title, label); err != nil {
			logging.From(ctx).Error("push: approval notification failed", "tool", safe.LogSafe(toolName), "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		}
	}
	if a.bg != nil {
		a.bg.Go("httpapi.approval_push", send)
		return
	}
	go send()
}

// notifyApprovalFinished sends the person a "done", "not applied" or "may have
// been applied" push once an opted-in approved call has recorded its outcome.
// Fire-and-forget on the server's background tracker, like the approval-needed
// push.
func (s *Server) notifyApprovalFinished(user, convID string, approval *store.Approval, failed, unknown bool) {
	if !approvalReportsProgress(approval.ToolName) || !s.push.ApprovalPushEnabled() {
		return
	}
	push, label := s.push, approvalPushLabel(approval, s.connectorDisplayName)
	s.background.Go("httpapi.approval_finished_push", func() {
		ctx, cancel := context.WithTimeout(detachedCtx(user, convID, ""), chatPushTimeout)
		defer cancel()
		title := s.chatPushTitle(ctx, user, convID)
		if err := push.NotifyApprovalFinished(ctx, user, convID, title, label, failed, unknown); err != nil {
			logging.From(ctx).Error("push: approval-finished notification failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		}
	})
}

// notifyResumeSkipped tells the owner that the automatic continue did not
// start (the hourly cap, or a full queue), so the task waits for them.
func (s *Server) notifyResumeSkipped(owner, convID string) {
	if owner == "" || !s.push.ApprovalPushEnabled() {
		return
	}
	push := s.push
	s.background.Go("httpapi.resume_skipped_push", func() {
		ctx, cancel := context.WithTimeout(detachedCtx(owner, convID, ""), chatPushTimeout)
		defer cancel()
		title := s.chatPushTitle(ctx, owner, convID)
		if err := push.NotifyResumeSkipped(ctx, owner, convID, title); err != nil {
			logging.From(ctx).Error("push: resume-skipped notification failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		}
	})
}
