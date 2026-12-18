import { t as tr } from "@/app/lib/i18n";
import { getLanguage } from "@/app/lib/i18n";
// The ONE read-only transcript renderer, shared by the two doors onto a
// conversation the reader does not own: the public share link
// (`/shared/[token]`, #226) and a teammate's team-shared chat
// (TeamChatViewer, ADR-0057).
//
// Both docs pages say the two use "the same renderer", and for a while that
// was only true of the markdown pipeline underneath: `toBubbles` and the
// bubble markup were copied between them, which is a guarantee that lasts
// exactly until someone edits one. They are the same code now.
//
// What both show is the TRANSCRIPT — user and assistant text only. Tool calls,
// tool results and reasoning are filtered out server-side before either
// snapshot is built (their content can carry command output and API responses
// that were never part of what was shared); this filter is the client-side
// backstop for the same rule.
//
// The transcript-only rule has a second half the server cannot enforce, and
// this is where it lands: attachments and generated files stay behind the
// owner-scoped workspace route, so every link and image the transcript points
// at one is a 404 for BOTH readers — a teammate has no access to another
// member's workspace, and a share-link reader has no session at all. Rendering
// those as live links promised a download that could never arrive, so they
// render as plain text naming the file instead (redactUnsharedFiles). Not a
// disabled link: a disabled link is still a dead promise.
//
// The team door is the one exception, and only for OUTPUTS the owner shared
// (docs/TEAM-SHARING.md): given `sharedFiles`, those references point at the
// team-files route and work, and every other workspace reference renders as a
// locked name. The public link never passes `sharedFiles`, so it stays
// transcript-only — public links never expose files.
//
// Both decisions are made at RENDER time: this component provides a
// ReadOnlyFilesContext, and the assistant renderer's `a`/`img` overrides
// decide each link or image the CommonMark parser actually produced
// (decideReadOnlyFile). Rewriting the markdown SOURCE with regexes could not
// follow CommonMark's grammar (nested brackets, escaped `]`, balanced parens),
// so it disagreed with the server's parser about what was a link. The public
// door additionally keeps the redactUnsharedFiles source pre-pass as a
// belt-and-braces layer; the render-time policy is what guarantees no
// workspace link or image reaches its DOM.

import { useId, useMemo, useState, type ReactNode } from "react";
import {
  SUMMARY_BOUNDARY,
  truncateUserPreview,
  USER_BUBBLE_COLLAPSE_CHARS,
} from "./history";
import { parseReplyMessage, parseSubmissionMessage, UI_REPLY_PREFIX, UI_SUBMISSION_PREFIX } from "./genui/model";
import { ReplyBubble, SubmissionBubble } from "./genui/SubmissionBubble";
import { ReadOnlyFilesContext } from "./LockedFiles";
import { handleCleanCopy } from "@/app/shared/lib/cleanCopy";
import {
  redactUnsharedFiles,
  type ReadOnlyFilePolicy,
  type SharedFileLinks,
} from "./workspaceHref";

export type RawEntry = {
  // Present on the team-shared snapshot, which keeps persisted ids so a reader
  // can name a branch point. The public snapshot zeroes them.
  id?: number;
  role: string;
  type: string;
  content: unknown;
};

export type Bubble = {
  role: "user" | "assistant";
  text: string;
  // The last merged entry's persisted id — the branch point a reader forks
  // from. Undefined when the snapshot carries no ids.
  lastId?: number;
};

// toBubbles flattens stored history entries into a clean user/assistant text
// thread, merging consecutive same-role text (an assistant reply can land as
// several text entries within one turn).
//
// A summary boundary (SUMMARY_BOUNDARY — the content-free marker the server
// sends where the owner's chat has a compaction summary) ends the bubble in
// flight, as the summary banner does in the owner's chat (history.ts), and
// never becomes a bubble of its own: it carries no text, and the summary it
// stands for is not part of what was shared.
export function toBubbles(entries: RawEntry[]): Bubble[] {
  const out: Bubble[] = [];
  let split = false;
  for (const e of entries ?? []) {
    if (e.type === SUMMARY_BOUNDARY) {
      split = true;
      continue;
    }
    if (e.type !== "text" || (e.role !== "user" && e.role !== "assistant")) continue;
    const text = String((e.content as { text?: string } | null)?.text ?? "");
    if (!text) continue;
    const last = out[out.length - 1];
    // A card answer ([UI submission] / [UI reply]) is always its own bubble:
    // snapshots drop the tool calls between turns, so a card answer can sit
    // right after the request that produced the card, and merging the two
    // would hide the marker the bubble is parsed from.
    const cardMessage = (t: string) => t.startsWith(UI_SUBMISSION_PREFIX) || t.startsWith(UI_REPLY_PREFIX);
    const merge = !split && last && last.role === e.role && !cardMessage(text) && !cardMessage(last.text);
    split = false;
    if (merge) {
      last.text += text;
      if (e.id) last.lastId = e.id;
    } else {
      out.push({ role: e.role, text, lastId: e.id });
    }
  }
  return out;
}

// Who is reading. The withholding is identical for both doors — neither can
// fetch the owner's files — but the copy names the reader it actually has,
// because "team views" is not what someone holding a share link is looking at.
// Required, not defaulted: a new door has to say who it lets in.
export type ReadOnlyAudience = "team" | "link";

const IMAGE_NOT_SHARED: Record<ReadOnlyAudience, string> = {
  team: tr("Image not shared with team views."),
  link: tr("Image not shared with view-only links."),
};

// ReadOnlyTranscript renders the bubbles.
//
// `renderAssistant` is a parameter rather than a fixed import because the two
// callers load the markdown pipeline differently ON PURPOSE: the team viewer
// lazy-loads it (it lives inside the chat bundle, where ~43 KiB of
// react-markdown + micromark is worth deferring), while the standalone public
// share page renders it directly. That is the one real difference between
// them; everything else — the flattening, the bubble markup — is shared here
// so it cannot drift.
//
// `actions` lets a caller hang per-message controls under an assistant reply
// (the team viewer's Copy button); the public view passes nothing, because a
// page anyone with a URL can open should offer no affordances of its own.
export function ReadOnlyTranscript({
  bubbles,
  audience,
  renderAssistant,
  actions,
  sharedFiles,
}: {
  bubbles: Bubble[];
  audience: ReadOnlyAudience;
  renderAssistant: (text: string) => ReactNode;
  actions?: (bubble: Bubble) => ReactNode;
  // Team door only: the owner's shared outputs and how to fetch one. Ignored
  // for a public link, which never exposes files whatever a caller passes.
  sharedFiles?: SharedFileLinks;
}) {
  const imagePlaceholder = IMAGE_NOT_SHARED[audience];
  const teamLinks = audience === "team" ? sharedFiles : undefined;
  const policy = useMemo<ReadOnlyFilePolicy>(
    () =>
      teamLinks
        ? { mode: "shared", links: teamLinks }
        : { mode: "withhold", imagePlaceholder },
    [teamLinks, imagePlaceholder],
  );
  // The team view with a file list renders the owner's markdown as written;
  // every other door also runs the source pre-pass (belt and braces — the
  // render-time policy above is the guarantee).
  const rewrite = (text: string) =>
    teamLinks ? text : redactUnsharedFiles(text, imagePlaceholder);
  return (
    <ReadOnlyFilesContext.Provider value={policy}>
      <div onCopy={handleCleanCopy} className="flex flex-col gap-5">
        {bubbles.map((b, i) =>
          b.role === "user" ? (
            <div key={i} className="flex justify-end">
              {(() => {
                // A generative-UI card submission reads as the answers, not
                // the JSON the model got. Read-only views do not draw the
                // card itself (they carry text only), so the bubble names
                // the action and lists the submitted values by id.
                const sub = parseSubmissionMessage(b.text);
                const reply = sub ? null : parseReplyMessage(b.text);
                return sub ? (
                  <div className="max-w-[85%]">
                    <SubmissionBubble submission={sub} raw={b.text} />
                  </div>
                ) : reply ? (
                  <div className="max-w-[85%]">
                    <ReplyBubble reply={reply} />
                  </div>
                ) : (
                  <ReadOnlyUserTextBubble text={b.text} />
                );
              })()}
            </div>
          ) : (
            <div
              key={i}
              className="assistant-markdown max-w-full text-[0.9375rem] leading-[1.6]"
            >
              {/* Only what is RENDERED is redacted: `actions` still gets the
                  bubble the snapshot carried, so the team viewer's Copy hands
                  over the owner's text as written rather than a paraphrase of
                  it. The file is unreachable either way. */}
              <div dir="auto" className="contents" data-assistant-reply-body="">
                {renderAssistant(rewrite(b.text))}
              </div>
              {actions ? (
                <div className="mt-2 flex items-center gap-3 text-[0.7rem]">
                  {actions(b)}
                </div>
              ) : null}
            </div>
          ),
        )}
      </div>
    </ReadOnlyFilesContext.Provider>
  );
}

function ReadOnlyUserTextBubble({ text }: { text: string }) {
  const [expanded, setExpanded] = useState(false);
  const bubbleId = useId();
  const isCollapsible = text.length > USER_BUBBLE_COLLAPSE_CHARS;
  const displayed =
    isCollapsible && !expanded ? truncateUserPreview(text) : text;
  return (
    <div className="max-w-[85%]">
      <div
        id={bubbleId}
        dir="auto"
        data-testid="readonly-user-bubble"
        className="user-bubble whitespace-pre-wrap [overflow-wrap:anywhere] rounded-[1rem] bg-[var(--chat-bubble-user)] px-4 py-2.5 text-[0.9375rem] leading-[1.55] text-[var(--color-text-primary)]"
      >
        {displayed}
      </div>
      {isCollapsible ? (
        <div className="mt-1.5 flex items-center justify-end text-[0.7rem]">
          <button
            type="button"
            data-testid="user-message-expand"
            aria-expanded={expanded}
            aria-controls={bubbleId}
            className="touch-target font-medium text-[var(--color-accent)] hover:underline"
            onClick={() => setExpanded((prev) => !prev)}
          >
            {expanded
              ? tr("Show less")
              // never-one: collapsible past USER_BUBBLE_COLLAPSE_CHARS (4000).
              : tr("Show full message ({0} chars)", [text.length.toLocaleString(getLanguage())])}
          </button>
        </div>
      ) : null}
    </div>
  );
}
