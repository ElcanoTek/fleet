// What the side panel can show (docs/SIDE-PANEL.md). Pure: no React, so it
// unit-tests without jsdom.
//
// The panel holds a TARGET, not a copy: what it draws is worked out from the
// transcript on every render, so an email or chart the assistant redoes is
// redrawn in the panel without anything telling it to.

import { approvalCardKind } from "../ApprovalCards";
import type { BoardPanel } from "../dashboard/board";
import type { Approval, Message } from "../history";

export type SidePanelTarget =
  // follow: it was the newest email when it was opened, so a newer one takes
  // over. An older email opened on purpose stays, and the panel says there is
  // a newer one.
  | { kind: "email"; id: string; follow: boolean }
  // A card's place on the dashboard's board model: the newest version of it.
  | { kind: "chart"; slot: string }
  // The workspace path, and the URL that serves it.
  | { kind: "file"; path: string; url: string }
  // Everything made in the chat, to open one of them from.
  | { kind: "list" };

export type SidePanelFileType = "image" | "table" | "workbook" | "page" | "pdf";

const FILE_TYPES: Record<string, SidePanelFileType> = {
  png: "image",
  jpg: "image",
  jpeg: "image",
  gif: "image",
  webp: "image",
  avif: "image",
  svg: "image",
  csv: "table",
  tsv: "table",
  xlsx: "workbook",
  xlsm: "workbook",
  html: "page",
  htm: "page",
  pdf: "pdf",
};

/** How the panel shows this file, or null when it can only be downloaded. */
export function sidePanelFileType(path: string): SidePanelFileType | null {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot > 0 ? (FILE_TYPES[name.slice(dot + 1).toLowerCase()] ?? null) : null;
}

/** Where the app serves a workspace document it may show (internal/webui/preview.go). */
export function previewUrl(workspaceUrl: string): string {
  return workspaceUrl.replace("/workspace/", "/preview/");
}

// A src of its own, or a stylesheet: anything but what is inside the file.
const OUTSIDE_PART =
  /<(?:script|img|iframe|video|audio|source|embed)\b[^>]*?\ssrc\s*=\s*["']?(?!data:|blob:|["'#\s>])|<link\b[^>]*?\brel\s*=\s*["']?stylesheet/i;

/** Whether an HTML file asks for parts that are not in it. They stay out. */
export function loadsOutsideParts(html: string): boolean {
  return OUTSIDE_PART.test(html);
}

/**
 * Every email card in the chat, oldest first. `earlier` are the settled cards
 * older than the loaded messages (HistoryWindow.deferredApprovals); one may be
 * on screen as well, and counts once.
 */
export function emailCards(messages: Message[], earlier: Approval[] = []): Approval[] {
  const loaded = messages.flatMap((m) => m.approvals ?? []);
  const ids = new Set(loaded.map((a) => a.id));
  return [...earlier.filter((a) => !ids.has(a.id)), ...loaded].filter((a) => approvalCardKind(a.tool) === "email");
}

/** The email a target shows, and the newer one it is not showing. */
export function resolveEmail(
  target: Extract<SidePanelTarget, { kind: "email" }>,
  emails: Approval[],
): { email: Approval; newer: Approval | null } | null {
  const opened = emails.find((a) => a.id === target.id);
  if (!opened) return null;
  const newest = emails[emails.length - 1];
  if (target.follow) return { email: newest, newer: null };
  return { email: opened, newer: newest.id === opened.id ? null : newest };
}

/** The board panel a chart target is on now, under any key it has had. */
export function resolveChart(slot: string, panels: BoardPanel[]): BoardPanel | null {
  return panels.find((p) => p.key === slot || p.aliases.includes(slot)) ?? null;
}

/** What a message says is open beside the chat (chat_view_context.go). */
export type OpenItem = { kind: "email" | "chart" | "file"; title: string; ref: string };
