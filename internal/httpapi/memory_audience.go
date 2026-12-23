// Which memories a turn is given in a chat other people can read (ADR-0129,
// docs/MEMORY.md "In a shared chat").

package httpapi

import (
	"context"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// memoryUse is which of the sender's personal memories a chat may use.
type memoryUse string

const (
	memoryUseAll       memoryUse = "all"
	memoryUseTeamChats memoryUse = "team_chats" // those allowed in team chats
	memoryUseNone      memoryUse = "none"
)

// turnStandingContext loads what a turn is given besides the conversation: the
// project's instructions, the memories, and the approval cards an in-chat
// patrol's sender has waiting. When the message is not the chat owner's own
// words it first records that, and a turn that cannot record it does not run:
// a later turn of the owner's would otherwise trust the chat.
func (s *Server) turnStandingContext(ctx context.Context, user string, conv *store.Conversation, req chatRequest) (instructions string, bullets []string, waiting []store.Approval, err error) {
	proj, learnings := s.projectForTurn(ctx, user, conv)
	if proj != nil {
		instructions = proj.Instructions
	}
	// Mark outside_input before running whenever someone else authored the
	// message or shaped the project context, so unfiling and re-sharing later
	// cannot restore the owner-only exception (ADR-0129).
	if !ownsChat(conv, user) || req.adminSender != "" || !projectIsSendersAlone(user, conv, proj, learnings) {
		if err := s.store.MarkOutsideInput(ctx, conv.ID); err != nil {
			return "", nil, nil, err
		}
	}
	memories, waiting, err := s.memoriesAndWaitingApprovals(ctx, user, conv.ID, req.inputKind)
	if err != nil {
		return "", nil, nil, err
	}
	return instructions, s.memoriesForTurn(ctx, user, conv, proj, learnings, memories, req.Message), waiting, nil
}

// memoriesForTurn renders the memories one turn is given: the sender's
// personal ones that the chat's audience allows, then the project's Team
// learnings. Personal memories are ranked on message alone, never on anything
// another person wrote.
//
// Its caller loads the history first. A turn that brings in outside text marks
// the chat before it stores that text, so if the loaded history holds any, the
// mark is already there to be read here.
func (s *Server) memoriesForTurn(ctx context.Context, user string, conv *store.Conversation, proj *store.Project, learnings, memories []store.Memory, message string) []string {
	audience, err := s.store.ChatAudienceFor(ctx, conv.ID, user)
	use := memoryUseNone
	if err != nil {
		// Without the audience there is no team to compare with either.
		logging.From(ctx).Warn("chat audience unknown; the turn gets no personal memories", "conv_id", safe.LogSafe(conv.ID), "err", err)
	} else {
		use = memoryUseIn(audience, user, conv, proj, learnings)
	}
	switch use {
	case memoryUseAll:
	case memoryUseTeamChats:
		memories = allowedInTeam(memories, audience.TeamID)
	case memoryUseNone:
		memories = nil
	}
	return append(memoryContents(memories, message), projectMemoryContents(learnings, time.Now())...)
}

// memoryUseIn is the audience rule. In a chat others can read, the sender's
// memories are safe only from people who cannot also tell the assistant what
// to say, so all of them are used only while the sender alone has shaped the
// chat. After that a turn gets what the sender allowed for the team that is
// the chat's whole audience: nothing else is there to be drawn out.
func memoryUseIn(audience store.ChatAudience, user string, conv *store.Conversation, proj *store.Project, learnings []store.Memory) memoryUse {
	switch {
	case ownsChat(conv, user) && (!audience.Shared ||
		!audience.OutsideInput && projectIsSendersAlone(user, conv, proj, learnings)):
		return memoryUseAll
	case audience.TeamID != "":
		return memoryUseTeamChats
	default:
		return memoryUseNone
	}
}

func ownsChat(conv *store.Conversation, user string) bool {
	return conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user)
}

// projectIsSendersAlone reports whether no one else can have written what the
// chat's project adds to the prompt: there is no project, or it is the
// sender's own, not shared with a team, and holds no one else's learning (one
// can remain from when it was shared). A project that did not load is not.
func projectIsSendersAlone(user string, conv *store.Conversation, proj *store.Project, learnings []store.Memory) bool {
	if conv.ProjectID == "" {
		return true
	}
	if proj == nil || proj.TeamID != "" || !pgtext.SameEmail(proj.OwnerEmail, user) {
		return false
	}
	for i := range learnings {
		if !pgtext.SameEmail(learnings[i].UserEmail, user) {
			return false
		}
	}
	return true
}

// allowedInTeam keeps the memories their owner allows in the team's chats.
func allowedInTeam(memories []store.Memory, teamID string) []store.Memory {
	var out []store.Memory
	for i := range memories {
		if teamID != "" && memories[i].TeamChatsTeamID == teamID {
			out = append(out, memories[i])
		}
	}
	return out
}

// memoryTeamName is the team whose chats the user can allow memories in, ""
// for none (or when it cannot be read: the choice is then not offered).
func (s *Server) memoryTeamName(ctx context.Context, user string) string {
	u, err := s.store.GetUser(ctx, user)
	if err != nil || u == nil {
		return ""
	}
	return strings.TrimSpace(u.TeamID)
}

// teamChatsByDefault reports whether the user's new memories are allowed in
// their team's chats unless they say otherwise: where new chats start shared
// with the team, so do the memories those chats would use (ADR-0129). It
// changes no memory already saved.
func (s *Server) teamChatsByDefault(ctx context.Context, user string) bool {
	return s.cfg != nil && s.cfg.LiveTeamChatsSharedByDefault() && s.memoryTeamName(ctx, user) != ""
}

// allowInTeamChats is what a request to save a memory asked for, or the
// default when it did not say.
func (s *Server) allowInTeamChats(ctx context.Context, user string, asked *bool) store.MemoryOption {
	if asked != nil {
		return store.WithTeamChats(*asked)
	}
	return store.WithTeamChats(s.teamChatsByDefault(ctx, user))
}

// chatMemoryView is how one chat uses the caller's memories, for the manager.
type chatMemoryView struct {
	Shared   bool      `json:"shared"`
	Memories memoryUse `json:"memories"`
	// TeamOnly: the caller's team is the chat's whole audience.
	TeamOnly bool `json:"team_only"`
}

// chatMemoryUse answers for the caller's next message in a chat, by the rule
// the turn itself uses. nil when the chat is not one they can write in, or its
// audience cannot be read.
func (s *Server) chatMemoryUse(ctx context.Context, user, convID string) *chatMemoryView {
	conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, convID)
	if err != nil || conv == nil {
		return nil
	}
	audience, err := s.store.ChatAudienceFor(ctx, conv.ID, user)
	if err != nil {
		return nil
	}
	proj, learnings := s.projectForTurn(ctx, user, conv)
	return &chatMemoryView{Shared: audience.Shared, Memories: memoryUseIn(audience, user, conv, proj, learnings), TeamOnly: audience.TeamID != ""}
}
