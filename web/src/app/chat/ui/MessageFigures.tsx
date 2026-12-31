import { t as tr } from "@/app/lib/i18n";
// The figures a turn's run_python cells produced (plt.show(), display(fig)):
// the run_python tool description promises the model they appear inline by
// themselves, so they render in the reply whether or not "Show details" is on
// (docs/LIVE-QA-HARDENING.md). PythonOutput, inside the details, shows only
// the cell's text, so a figure is never drawn twice.

import { memo, useMemo } from "react";
import type { PythonStream } from "./history";
import { WithheldFileGate } from "./LockedFiles";
import { OpenBesideImage } from "./sidepanel/OpenBesideImage";
import { WorkspaceImage } from "./WorkspaceImage";
import { resolveWorkspaceHref } from "./workspaceHref";

export type MessageFigure = { href: string; name: string };

// Code is dropped first: a path shown as an example inside it draws no image.
const FENCED_CODE = /^ {0,3}(`{3,}|~{3,})[\s\S]*?(?:^ {0,3}\1|$(?![\s\S]))/gm;
// CommonMark indented code block: 4+ spaces or a tab at start of doc or after a blank line.
const INDENTED_CODE = /(?:^|\n[ \t]*\n)(?:(?: {4}|\t)[^\n]*(?:\n|$))+/g;
// Inline code spans of any backtick length (`` `...` ``, `` ``...`` ``, etc.).
const INLINE_CODE = /(`+)[\s\S]*?\1/g;
// ![alt](dest), with dest bare or in <angle brackets>; captures leading backslashes
// so escaped `\![alt](dest)` is skipped while `\\![alt](dest)` still matches.
const MARKDOWN_IMAGE = /(\\*)!\[[^\]]{0,2000}\]\(\s*(?:<([^>\n]+)>|([^\s()]+))/g;

/**
 * messageFigures lists the figures to draw beside a reply: each workspace file
 * once, minus those the reply's own markdown already embeds. Paths compare by
 * resolved href, so an encoded and a raw spelling are the same file. A path
 * that is not a file of this conversation's workspace is never drawn.
 */
export function messageFigures(
  streams: readonly PythonStream[],
  markdown: string,
  conversationId: string | null,
): MessageFigure[] {
  if (!streams.some((s) => s.imageFiles?.length)) return [];
  const seen = new Set<string>();
  const prose = markdown
    .replace(FENCED_CODE, "\n\n")
    .replace(INDENTED_CODE, "\n\n")
    .replace(INLINE_CODE, "");
  for (const m of prose.matchAll(MARKDOWN_IMAGE)) {
    // Odd number of backslashes escapes `!` so markdown renders literal text, not an image.
    if ((m[1]?.length ?? 0) % 2 === 1) continue;
    seen.add(resolveWorkspaceHref(m[2] ?? m[3], conversationId).href);
  }
  const out: MessageFigure[] = [];
  for (const path of streams.flatMap((s) => s.imageFiles ?? [])) {
    const { href, isWorkspaceFile, downloadFilename } = resolveWorkspaceHref(path, conversationId);
    if (!isWorkspaceFile || seen.has(href)) continue;
    seen.add(href);
    out.push({ href, name: downloadFilename });
  }
  return out;
}

export const MessageFigures = memo(function MessageFigures({
  streams,
  content,
  conversationId,
}: {
  streams: readonly PythonStream[] | undefined;
  /** The reply text as rendered: what it embeds is not drawn again. */
  content: string;
  conversationId: string | null;
}) {
  const figures = useMemo(
    () => messageFigures(streams ?? [], content, conversationId),
    [streams, content, conversationId],
  );
  if (figures.length === 0) return null;
  return (
    <div data-testid="message-figures" className="grid min-w-0 gap-1.5">
      {figures.map((f) => (
        <WithheldFileGate key={f.href} href={f.href} name={f.name}>
          <OpenBesideImage url={f.href} name={f.name}>
            <WorkspaceImage src={f.href} alt={tr("figure")} />
          </OpenBesideImage>
        </WithheldFileGate>
      ))}
    </div>
  );
});
