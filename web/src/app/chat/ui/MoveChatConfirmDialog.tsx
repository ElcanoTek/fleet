import { formatNumber, quoted, t as tr } from "@/app/lib/i18n";
import { rich, richCount } from "@/app/lib/i18n/rich";
import { useEffect, useState, type ReactNode } from "react";
import { ConfirmDialog, NameChip, ReplyLine } from "./ConfirmDialog";
import { TeamGlyph } from "./ShareGlyphs";
import { fetchConversationOutputs } from "./teamSharing";
import { participantReplyStopsText, participantReplying, useRunningReplies } from "./runningReplies";

// The confirmations the chat rail needs before a chat changes where it lives
// or whether it exists (finding #13, then the sharing decisions #25–#30).
// They used to be `window.confirm`, so none could render the project or the
// team as anything but characters in a string, and the unfile one could not
// offer the action its own sentence promises.
//
// The rule the shared-chat variants enforce: every way a shared chat loses its
// audience says so first, names the audience, and quotes how many SHARED files
// go with it (outputs the owner hasn't unchecked — never uploads). The count
// is read from GET /conversations/{id}/outputs → shared_count, only for a chat
// that is actually shared; a private chat keeps today's copy (or no confirm).
export type MoveConfirmKind =
  // A team-shared chat is being moved into a project NOT shared with its team
  // (B35), or a Multiplayer chat not shared with a team into any project.
  | "unshare-move"
  // A team-shared or Multiplayer chat is being taken out of its project
  // altogether (B32).
  | "unshare-unfile"
  // A private chat is being taken out of its project, back into Temporary.
  | "unfile";

export type MoveConfirm = {
  kind: MoveConfirmKind;
  // The project being moved INTO, for "unshare-move" only.
  targetProjectName?: string;
  // The audience the chat is currently shared with, named rather than
  // inferred (ADR-0057). Undefined = fall back to "your team".
  team?: string;
  // The chat, for the shared variants' copy and their shared-file count.
  conversationId?: string;
  chatTitle?: string;
  // The chat is in Multiplayer mode but not shared with a team (its owner has
  // none): the move turns Multiplayer off, so the copy names its
  // participants instead of a team, and there are no shared files to count.
  multiplayerOnly?: boolean;
};

// decideMoveConfirm answers "does this re-filing need a confirmation, and
// which one". Pure, so the decision is testable without a dialog.
//
// The server's rule (ADR-0057, unchanged): a move between two projects shared
// with the SAME team keeps the chat shared; any other move of a shared chat
// unshares it. So the destination's team is compared with the chat's current
// project's team when both are known. `target` undefined/null with a
// non-empty projectID means "a project the local list hasn't loaded", which
// can't be assumed to be shared.
//
// A Multiplayer chat keeps Multiplayer through a move only into a project
// shared with the team it is shared with (store.setConversationProject). A
// Multiplayer chat that is not shared with a team has no such team, so every
// move turns Multiplayer off: its participants lose access, and a reply one
// of them started stops (enforceMultiplayerRevocation). That asks first too.
export function decideMoveConfirm({
  conversation,
  projectID,
  target,
  sourceTeam,
  team,
}: {
  conversation?: {
    id?: string;
    title?: string;
    team_visible?: boolean;
    multiplayer?: boolean;
    project_id?: string;
  } | null;
  // "" = unfile.
  projectID: string;
  target?: {
    id: string;
    name: string;
    teamShared: boolean;
    // The team the destination is shared with, when known.
    team?: string;
  } | null;
  // The team the chat's CURRENT project is shared with, when known.
  sourceTeam?: string;
  team?: string;
}): MoveConfirm | null {
  if (conversation?.project_id && conversation.project_id === projectID) {
    return null;
  }
  const sameTeam =
    Boolean(target?.teamShared) &&
    (!sourceTeam || !target?.team || target.team === sourceTeam);
  const leavingTeamShare = Boolean(conversation?.team_visible) && !sameTeam;
  const leavingMultiplayer = Boolean(conversation?.multiplayer) && !conversation?.team_visible;
  const chat = {
    ...(conversation?.id || conversation?.title
      ? { conversationId: conversation?.id, chatTitle: conversation?.title }
      : {}),
    ...(leavingMultiplayer ? { multiplayerOnly: true } : {}),
  };
  if (leavingTeamShare || leavingMultiplayer) {
    return projectID
      ? {
          kind: "unshare-move",
          targetProjectName: target?.name ?? tr("another project"),
          team,
          ...chat,
        }
      : { kind: "unshare-unfile", team, ...chat };
  }
  // Unfiling drops a chat back into Temporary, where retention can reach it —
  // the corollary of "chats in a project don't expire".
  if (!projectID && conversation?.project_id) return { kind: "unfile" };
  return null;
}

// useSharedFileCount reads how many of a shared chat's outputs are shared.
// undefined = still counting; null = the read failed (the copy then names the
// files without a number — a count we don't have is never rendered as 0).
function useSharedFileCount(
  conversationId: string | undefined,
  enabled = true,
): number | null | undefined {
  const [state, setState] = useState<{
    id: string;
    count: number | null;
  } | null>(null);
  useEffect(() => {
    if (!enabled || !conversationId) return;
    let cancelled = false;
    fetchConversationOutputs(conversationId)
      .then((r) => {
        if (!cancelled)
          setState({
            id: conversationId,
            count: typeof r.shared_count === "number" ? r.shared_count : null,
          });
      })
      .catch(() => {
        if (!cancelled) setState({ id: conversationId, count: null });
      });
    return () => {
      cancelled = true;
    };
  }, [conversationId, enabled]);
  if (!enabled || !conversationId) return null;
  return state && state.id === conversationId ? state.count : undefined;
}

// Each sentence that names the shared files going with a chat is written
// whole, once per count, so Spanish and Portuguese order its words and make
// "its" and the noun agree with the count ("su archivo compartido", "sus 3
// archivos compartidos"): 0 has no files clause, an unknown count (the read
// failed) names the files without a number. A clause glued on after the
// team ("…with" + chip + ", along with …") left them neither.
function unfileSharedText(title: string, team: ReactNode, count: number | null | undefined): ReactNode {
  if (count === 0) return rich("{0} will become temporary and expire unless pinned. It also stops being shared with {1}.", title, team);
  if (typeof count === "number") {
    return richCount(
      count,
      "{0} will become temporary and expire unless pinned. It also stops being shared with {1}, along with 1 shared file.",
      "{0} will become temporary and expire unless pinned. It also stops being shared with {1}, along with {2} shared files.",
      title, team, formatNumber(count),
    );
  }
  return rich("{0} will become temporary and expire unless pinned. It also stops being shared with {1}, along with shared files.", title, team);
}

function moveSharedText(project: ReactNode, team: ReactNode, title: string, count: number | null | undefined): ReactNode {
  if (count === 0) return rich("{0} isn’t shared with {1}, so {2} will stop being shared. Teammates lose access, but their branches keep their copies.", project, team, title);
  if (typeof count === "number") {
    return richCount(
      count,
      "{0} isn’t shared with {1}, so {2} will stop being shared, along with 1 shared file. Teammates lose access, but their branches keep their copies.",
      "{0} isn’t shared with {1}, so {2} will stop being shared, along with {3} shared files. Teammates lose access, but their branches keep their copies.",
      project, team, title, formatNumber(count),
    );
  }
  return rich("{0} isn’t shared with {1}, so {2} will stop being shared, along with shared files. Teammates lose access, but their branches keep their copies.", project, team, title);
}

function deleteSharedText(team: ReactNode, count: number | null | undefined): ReactNode {
  if (count === 0) return rich("The chat and its files are deleted. {0} will lose access to this chat. Teammates who branched it keep their copies.", team);
  if (typeof count === "number") {
    return richCount(
      count,
      "The chat and its files are deleted. {0} will lose access to this chat and its 1 shared file. Teammates who branched it keep their copies.",
      "The chat and its files are deleted. {0} will lose access to this chat and its {1} shared files. Teammates who branched it keep their copies.",
      team, formatNumber(count),
    );
  }
  return rich("The chat and its files are deleted. {0} will lose access to this chat and its shared files. Teammates who branched it keep their copies.", team);
}

function archiveSharedText(team: ReactNode, count: number | null | undefined): ReactNode {
  if (count === 0) return rich("Archiving stops sharing this chat with {0}. Teammates who branched it keep their copies. If you unarchive it, it comes back as Only you.", team);
  if (typeof count === "number") {
    return richCount(
      count,
      "Archiving stops sharing this chat with {0}, along with its 1 shared file. Teammates who branched it keep their copies. If you unarchive it, it comes back as Only you.",
      "Archiving stops sharing this chat with {0}, along with its {1} shared files. Teammates who branched it keep their copies. If you unarchive it, it comes back as Only you.",
      team, formatNumber(count),
    );
  }
  return rich("Archiving stops sharing this chat with {0}, along with its shared files. Teammates who branched it keep their copies. If you unarchive it, it comes back as Only you.", team);
}

// One quoted name fills twelve of this dialog's messages, and its "Delete
// {0}?" is also the project dialogs' heading, which names a project
// unquoted; so the name is quoted once, in the interface language's marks
// (quoted, lib/i18n), rather than in each message.
function quotedTitle(title?: string): string {
  return quoted(title?.trim() || tr("This chat"));
}

export function TeamChip({ team }: { team?: string }) {
  return (
    <NameChip icon={<TeamGlyph className="size-3 shrink-0" />}>
      {team || tr("your team")}
    </NameChip>
  );
}
TeamChip.keepsPunctuation = true;

export function MoveChatConfirmDialog({
  confirm,
  ownerEmail = "",
  onCancel,
  onConfirm,
  onPinAndConfirm,
}: {
  confirm: MoveConfirm;
  // The chat's owner (the person moving it): a running reply someone else
  // started stops when the move ends their access.
  ownerEmail?: string;
  onCancel: () => void;
  onConfirm: () => void;
  // Pin the chat, then do the removal — the "expire unless pinned" escape
  // hatch. Only offered on the confirms whose copy makes that promise.
  onPinAndConfirm: () => void;
}) {
  const shared = confirm.kind !== "unfile";
  const count = useSharedFileCount(confirm.conversationId, shared && !confirm.multiplayerOnly);
  // A shared chat that stops being shared turns Multiplayer off too, which
  // stops a reply a participant started (runningReplies.ts).
  const replies = useRunningReplies(shared && Boolean(confirm.conversationId));
  const replyNote = participantReplyStopsText(
    participantReplying(replies.running, confirm.conversationId ?? "", ownerEmail),
  );
  const checking = !replies.settled;
  const waiting = count === undefined || checking;
  const replyLine = <ReplyLine testId="move-chat-replying" note={replyNote} />;

  if (confirm.kind === "unfile") {
    // A private chat: today's confirmation, unchanged.
    return (
      <ConfirmDialog
        bodyId="move-chat-confirm-body"
        cancelAriaLabel={tr("Cancel removing this chat from the project")}
        confirmLabel={tr("Remove from project")}
        onCancel={onCancel}
        onConfirm={onConfirm}
        secondary={{ label: tr("Pin it and remove"), onClick: onPinAndConfirm }}
        testId="move-chat-confirm"
      >
        {tr("This chat will become temporary and expire unless pinned. Remove it from the project?")}
      </ConfirmDialog>
    );
  }

  if (confirm.kind === "unshare-unfile") {
    // B32: today's sentence, plus what it costs the team.
    return (
      <ConfirmDialog
        title={tr("Remove from project?")}
        cancelAriaLabel={tr("Cancel removing this chat from the project")}
        confirmLabel={checking ? tr("Checking…") : tr("Pin it and remove")}
        confirmTone="accent"
        busy={waiting}
        onCancel={onCancel}
        onConfirm={onPinAndConfirm}
        // Both ways forward stop sharing, so both wait for the count the
        // sentence quotes (a failed count settles to the unnumbered copy).
        secondary={{
          label: tr("Remove"),
          onClick: onConfirm,
          disabled: waiting,
        }}
        testId="move-chat-confirm"
      >
        <p className="m-0" data-testid="move-chat-confirm-body">
          {confirm.multiplayerOnly ? (
            tr("{0} will become temporary and expire unless pinned. Removing it from the project turns Multiplayer off, so the people taking part in it lose access to it.", [quotedTitle(confirm.chatTitle)])
          ) : (
            unfileSharedText(quotedTitle(confirm.chatTitle), <TeamChip team={confirm.team} />, count)
          )}
          {replyLine}
        </p>
      </ConfirmDialog>
    );
  }

  // B35: a shared chat moving to a project its team can't see.
  const target = confirm.targetProjectName || tr("another project");
  return (
    <ConfirmDialog
      title={tr("Move to {0}?", [target])}
      cancelAriaLabel={tr("Cancel moving this chat")}
      confirmLabel={checking ? tr("Checking…") : tr("Move and stop sharing")}
      confirmTone="accent"
      busy={waiting}
      onCancel={onCancel}
      onConfirm={onConfirm}
      testId="move-chat-confirm"
    >
      <p className="m-0" data-testid="move-chat-confirm-body">
        {confirm.multiplayerOnly ? (
          tr("Moving {0} turns Multiplayer off, so the people taking part in it lose access to it.", [quotedTitle(confirm.chatTitle)])
        ) : (
          moveSharedText(<NameChip>{target}</NameChip>, <TeamChip team={confirm.team} />, quotedTitle(confirm.chatTitle), count)
        )}
        {replyLine}
      </p>
    </ConfirmDialog>
  );
}

// The two other ways a SHARED chat loses its audience: deleting it (B33) and
// archiving it (B34). A private chat never reaches this dialog — delete keeps
// today's confirm and archive has none. A Multiplayer chat that is not shared
// with a team (its owner has none) reaches it to be archived: archiving turns
// Multiplayer off, so its participants lose access too.
export function SharedChatLossConfirmDialog({
  kind,
  conversationId,
  chatTitle,
  team,
  multiplayerOnly = false,
  replyNote,
  scheduleNote,
  busy,
  checking = false,
  onCancel,
  onConfirm,
}: {
  kind: "delete" | "archive";
  conversationId: string;
  chatTitle: string;
  team?: string;
  // The chat is open in Multiplayer but not shared with a team: the archive
  // copy names its participants instead of a team, and has no shared files
  // to count.
  multiplayerOnly?: boolean;
  // The line saying which reply still being written in the chat stops: for a
  // delete, any (deleteStopsReplyText); for an archive, a Multiplayer
  // participant's (participantReplyStopsText). Empty when none stops.
  replyNote?: string;
  // A delete's line saying the chat's patrols and timers stop
  // (deleteStopsSchedulesText); empty when it has none.
  scheduleNote?: string;
  busy?: boolean;
  // The server has not yet said whether the chat is still replying
  // (runningReplies.ts): the confirm waits, as it does for the file count,
  // and says so.
  checking?: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const count = useSharedFileCount(conversationId, !multiplayerOnly);
  const title = kind === "delete" ? tr("Delete {0}?", [quotedTitle(chatTitle)]) : tr("Archive {0}?", [quotedTitle(chatTitle)]);
  const teamName = team || tr("your team");
  const replyLine = <ReplyLine testId={`${kind === "delete" ? "delete" : "archive"}-chat-replying`} note={replyNote} />;
  return (
    <ConfirmDialog
      title={title}
      confirmLabel={
        busy && kind === "delete"
          ? tr("Deleting…")
          : checking
            ? tr("Checking…")
            : kind === "delete"
              ? tr("Delete chat")
              : tr("Archive chat")
      }
      confirmTone={kind === "delete" ? "danger" : "accent"}
      busy={busy || checking || count === undefined}
      onCancel={onCancel}
      onConfirm={onConfirm}
      testId={`shared-chat-${kind}-confirm`}
    >
      {kind === "delete" ? (
        <p className="m-0">
          {deleteSharedText(<TeamChip team={teamName} />, count)}
          {replyLine}
          {scheduleNote ? (
            <>
              {" "}
              <span data-testid="delete-chat-schedules">{scheduleNote}</span>
            </>
          ) : null}
        </p>
      ) : multiplayerOnly ? (
        <p className="m-0">
          {tr("Archiving turns Multiplayer off, so the people taking part in this chat lose access to it. If you unarchive it, it comes back as Only you.")}
          {replyLine}
        </p>
      ) : (
        <p className="m-0">
          {archiveSharedText(<TeamChip team={teamName} />, count)}
          {replyLine}
        </p>
      )}
    </ConfirmDialog>
  );
}
