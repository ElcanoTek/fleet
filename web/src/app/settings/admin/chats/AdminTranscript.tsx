import { t as tr } from "@/app/lib/i18n";
// The read-only conversation on Settings → Admin → Chats: the chat laid out
// the way its owner sees it — their messages as bubbles, the assistant's
// replies as formatted text, patrol runs, administrator messages and notices
// each in the form the chat gives them — so an administrator helping someone
// reads what that person is looking at, not a log.
//
// It is a view, not a seat. There is no composer and nothing here acts as the
// owner; an administrator steps in through the panel below it, and every one
// of those actions is labelled as theirs. Files stay in the owner's workspace
// (the workspace route is the owner's), so a file or image the conversation
// points at is named, never fetched.

import { lazy, Suspense, useMemo, type ReactNode } from "react";
import { AdminMessageNotice, AutoContinueNotice, FleetNotices, PatrolTurnNotice } from "@/app/chat/ui/FleetNotices";
import { ReplyBubble, SubmissionBubble } from "@/app/chat/ui/genui/SubmissionBubble";
import { parseReplyMessage, parseSubmissionMessage } from "@/app/chat/ui/genui/model";
import { ADMIN_MESSAGE_KIND, APPROVAL_RESUME_KIND, CHAT_PATROL_KIND, SUMMARY_BOUNDARY } from "@/app/chat/ui/history";
import { ReadOnlyFilesContext } from "@/app/chat/ui/LockedFiles";
import { handleCleanCopy } from "@/app/shared/lib/cleanCopy";
import { isNotRunResult } from "@/app/shared/lib/notRun";
import { isStagedResult } from "@/app/shared/lib/stagedResult";
import { redactUnsharedFiles, type ReadOnlyFilePolicy } from "@/app/chat/ui/workspaceHref";
import { usePageMemoryObject } from "@/app/shared/hooks/usePageMemory";
import { Icon } from "@/app/shared/ui/Icon";

import { formatAgo } from "../lib";
import type { TranscriptEntry } from "./api";

// The markdown pipeline is lazy-loaded for the same reason the chat does it:
// react-markdown + micromark are worth keeping off this page's first paint.
const AssistantMarkdown = lazy(() => import("@/app/chat/ui/AssistantContent"));

type Row =
  | { kind: "user"; id: number; at: number; text: string; sender?: string; images: string[] }
  | { kind: "assistant"; id: number; at: number; text: string; truncated: boolean }
  | { kind: "admin"; id: number; at: number; text: string; sender?: string }
  | { kind: "patrol" | "resume" | "notice" | "fleet" | "summary"; id: number; at: number; text: string }
  | { kind: "tool"; id: number; at: number; tool: string; text: string; result: boolean; error: boolean; notRun: boolean };

// toRows shapes stored entries into what the chat draws. Consecutive
// assistant text entries are one reply (a reply can be stored in several
// pieces within a turn).
export function toRows(entries: TranscriptEntry[]): Row[] {
  const rows: Row[] = [];
  for (const e of entries) {
    if (e.type === "tool_call" || e.type === "tool_result") {
      rows.push({
        kind: "tool",
        id: e.id,
        at: e.created_at,
        tool: e.tool ?? "",
        text: e.text,
        result: e.type === "tool_result",
        // A suggestion card the call put up is no tool error either.
        error: Boolean(e.is_error) && !isStagedResult(e.tool ?? "", e.text),
        // A call the turn ended before starting did nothing: not a tool error.
        notRun: e.type === "tool_result" && isNotRunResult(Boolean(e.is_error), e.not_run, e.text),
      });
      continue;
    }
    if (e.type === SUMMARY_BOUNDARY) {
      // Where the chat was compacted: its own row, so the replies either side
      // are never joined into one Markdown document.
      rows.push({ kind: "summary", id: e.id, at: e.created_at, text: "" });
      continue;
    }
    if (e.type === "notice") {
      rows.push({ kind: "notice", id: e.id, at: e.created_at, text: e.text });
      continue;
    }
    const images = e.role === "user" ? (e.images ?? []) : [];
    // A message can be nothing but images; it is still something they sent.
    if (e.type !== "text" || (!e.text && images.length === 0)) continue;
    if (e.role === "user") {
      if (e.kind === ADMIN_MESSAGE_KIND) rows.push({ kind: "admin", id: e.id, at: e.created_at, text: e.text, sender: e.sender });
      else if (e.kind === CHAT_PATROL_KIND) rows.push({ kind: "patrol", id: e.id, at: e.created_at, text: e.text });
      else if (e.kind === APPROVAL_RESUME_KIND) rows.push({ kind: "resume", id: e.id, at: e.created_at, text: e.text });
      else if (e.kind && e.kind !== "text") rows.push({ kind: "fleet", id: e.id, at: e.created_at, text: e.text });
      else rows.push({ kind: "user", id: e.id, at: e.created_at, text: e.text, sender: e.sender, images });
      continue;
    }
    const last = rows[rows.length - 1];
    if (last && last.kind === "assistant") {
      last.text += e.text;
      last.truncated = last.truncated || Boolean(e.truncated);
    } else {
      rows.push({ kind: "assistant", id: e.id, at: e.created_at, text: e.text, truncated: Boolean(e.truncated) });
    }
  }
  return rows;
}

function Stamp({ at, children }: { at: number; children?: ReactNode }) {
  return (
    <div className="mt-1 flex items-center gap-1.5 text-[0.68rem] text-[var(--color-text-muted)]">
      {children}
      <span>{formatAgo(at)}</span>
    </div>
  );
}

function UserRow({ row, owner }: { row: Extract<Row, { kind: "user" }>; owner: string }) {
  const submission = parseSubmissionMessage(row.text);
  const reply = submission ? null : parseReplyMessage(row.text);
  // A Multiplayer participant's message names its sender; the owner's own
  // needs no label in their chat, and none here beyond the header.
  const from = row.sender && row.sender.toLowerCase() !== owner.toLowerCase() ? row.sender : "";
  return (
    <div className="flex flex-col items-end" data-testid="admin-transcript-user">
      <div className="max-w-[85%]">
        {submission ? (
          <SubmissionBubble submission={submission} raw={row.text} />
        ) : reply ? (
          <ReplyBubble reply={reply} />
        ) : !row.text ? null : (
          <div className="whitespace-pre-wrap rounded-[1rem] bg-[var(--color-overlay-soft)] px-4 py-2.5 text-[0.9rem] leading-[1.55] text-[var(--color-text-primary)] [overflow-wrap:anywhere]">
            {row.text}
          </div>
        )}
      </div>
      {row.images.length > 0 ? (
        // Named, not shown: the file is in the owner's workspace.
        <ul className="m-0 mt-1.5 flex max-w-[85%] list-none flex-wrap justify-end gap-1.5 p-0" data-testid="admin-transcript-images">
          {row.images.map((name, i) => (
            <li
              key={`${name}-${i}`}
              title={tr("Image kept in the owner’s workspace.")}
              className="flex min-w-0 items-center gap-1.5 rounded-[var(--radius-md)] border border-[var(--color-border)] px-2 py-1 text-[0.75rem] text-[var(--color-text-secondary)]"
            >
              <Icon name="image" className="size-3.5 shrink-0 text-[var(--color-text-muted)]" />
              {/* The whole name, wrapped: the tooltip is not the name, and
                  never shows on a touch screen (#2102 QA, FU-38). */}
              <span className="min-w-0 [overflow-wrap:anywhere]">{name}</span>
            </li>
          ))}
        </ul>
      ) : null}
      <Stamp at={row.at}>{from ? <span className="min-w-0 truncate">{from} ·</span> : null}</Stamp>
    </div>
  );
}

function ToolRow({
  row,
  open,
  onOpen,
}: {
  row: Extract<Row, { kind: "tool" }>;
  open: boolean;
  onOpen: (open: boolean) => void;
}) {
  return (
    <details
      open={open}
      onToggle={(e) => onOpen(e.currentTarget.open)}
      className="group rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] text-[0.75rem]"
      data-testid="admin-transcript-tool"
    >
      <summary className="flex cursor-pointer list-none items-center gap-2 px-2.5 py-1.5 text-[var(--color-text-secondary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] [&::-webkit-details-marker]:hidden">
        <Icon name="tools" className="size-3.5 shrink-0 text-[var(--color-text-muted)]" />
        <span className="min-w-0 flex-1 truncate">
          {row.result
            ? row.notRun
              ? tr("Tool call not run · {0}", [row.tool])
              : row.error
              ? tr("Tool error · {0}", [row.tool])
              : tr("Tool result · {0}", [row.tool])
            : tr("Tool call · {0}", [row.tool])}
        </span>
        <Icon name="chevron-right" className="size-3 shrink-0 text-[var(--color-text-muted)] transition-transform group-open:rotate-90" />
      </summary>
      <pre className="m-0 max-h-64 overflow-auto whitespace-pre-wrap border-t border-[var(--color-border-subtle)] px-2.5 py-2 font-mono text-[0.7rem] leading-[1.5] text-[var(--color-text-secondary)] [overflow-wrap:anywhere]">
        {row.text.trim() || tr("(empty)")}
      </pre>
    </details>
  );
}

export function AdminTranscript({ entries, owner }: { entries: TranscriptEntry[]; owner: string }) {
  const rows = useMemo(() => toRows(entries), [entries]);
  const imagePlaceholder = tr("Image kept in the owner’s workspace.");
  const policy = useMemo<ReadOnlyFilePolicy>(() => ({ mode: "withhold", imagePlaceholder }), [imagePlaceholder]);
  // The tool rows the reader opened, kept with the open chat: a look at
  // another tab unmounts the transcript, and the place it opens again at
  // (ConversationFrame) is only where the reader was if the same rows are
  // open.
  const [openTools, setOpenTools] = usePageMemoryObject<number[]>("conversation.openTools");
  // A row that opens already open (as it mounts) changes nothing.
  const setToolOpen = (id: number, open: boolean) =>
    setOpenTools((cur) => {
      const ids = cur ?? [];
      if (ids.includes(id) === open) return cur;
      return open ? [...ids, id] : ids.filter((x) => x !== id);
    });
  return (
    <ReadOnlyFilesContext.Provider value={policy}>
      <ol
        onCopy={handleCleanCopy}
        className="m-0 flex list-none flex-col gap-4 p-0"
        data-testid="admin-chat-transcript"
      >
        {rows.map((row) => (
          <li key={`${row.kind}-${row.id}`} className="min-w-0">
            {row.kind === "user" ? (
              <UserRow row={row} owner={owner} />
            ) : row.kind === "assistant" ? (
              <div data-testid="admin-transcript-assistant">
                <div className="assistant-markdown max-w-full text-[0.9rem] leading-[1.6] text-[var(--color-text-primary)]">
                  <Suspense fallback={<div className="whitespace-pre-wrap">{row.text}</div>}>
                    <AssistantMarkdown content={redactUnsharedFiles(row.text, imagePlaceholder)} />
                  </Suspense>
                </div>
                <Stamp at={row.at}>
                  {row.truncated ? <span>{tr("Long reply, cut here ·")}</span> : null}
                </Stamp>
              </div>
            ) : row.kind === "admin" ? (
              <AdminMessageNotice sender={row.sender} text={row.text} />
            ) : row.kind === "patrol" ? (
              <PatrolTurnNotice text={row.text} />
            ) : row.kind === "resume" ? (
              <AutoContinueNotice text={row.text} />
            ) : row.kind === "tool" ? (
              <ToolRow row={row} open={(openTools ?? []).includes(row.id)} onOpen={(open) => setToolOpen(row.id, open)} />
            ) : row.kind === "summary" ? (
              <p className="m-0 flex items-center gap-3 text-[0.72rem] text-[var(--color-text-muted)]" data-testid="admin-transcript-summary">
                <span className="h-px flex-1 bg-[var(--color-border)]" />
                {tr("Earlier messages were summarized here")}
                <span className="h-px flex-1 bg-[var(--color-border)]" />
              </p>
            ) : (
              <FleetNotices notices={[row.text]} />
            )}
          </li>
        ))}
      </ol>
    </ReadOnlyFilesContext.Provider>
  );
}
