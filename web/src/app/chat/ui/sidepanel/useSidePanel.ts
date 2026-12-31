import { useCallback, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { deriveBoard, EMPTY_BOARD_PREFS } from "../dashboard/board";
import { deriveGenUiState } from "../genui/transcript";
import type { Approval, Message } from "../history";
import { workspacePathFromHref } from "../OutputShareMarkers";
import { isPendingKey, realConvId } from "../workspaceHref";
import { readFilesOpenBeside } from "@/app/shared/lib/storage";
import type { SidePanelControls } from "./context";
import {
  emailCards,
  resolveChart,
  resolveEmail,
  sidePanelFileType,
  type OpenItem,
  type SidePanelTarget,
} from "./model";

// Room for the sidebar, a readable chat and the panel: Tailwind's `lg`.
const ROOM_QUERY = "(min-width: 64rem)";

function subscribeRoom(onChange: () => void): () => void {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return () => {};
  const mq = window.matchMedia(ROOM_QUERY);
  mq.addEventListener("change", onChange);
  return () => mq.removeEventListener("change", onChange);
}
const hasRoom = () =>
  typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(ROOM_QUERY).matches;

const NO_SLOTS: ReadonlyMap<string, string> = new Map();

/**
 * The side panel's state: what is open, and what that is now
 * (docs/SIDE-PANEL.md). `enabled` is false where there is no panel, such as
 * dashboard view, whose board has the room.
 */
export function useSidePanel({
  enabled,
  currentConvKey,
  messages,
  cardMessages,
  earlierApprovals,
  isStreaming,
  focusComposer,
}: {
  enabled: boolean;
  currentConvKey: string | null;
  messages: Message[];
  cardMessages: Message[];
  /** Settled cards older than the loaded messages. */
  earlierApprovals: Approval[] | undefined;
  isStreaming: boolean;
  /** Where the focus goes when what opened the panel is gone. */
  focusComposer: () => void;
}) {
  const room = useSyncExternalStore(subscribeRoom, hasRoom, () => false);
  const available = enabled && room;
  const [target, setTarget] = useState<SidePanelTarget | null>(null);
  const openerRef = useRef<HTMLElement | null>(null);

  // Another chat starts with the panel closed. A new chat that just got its
  // id is still the same chat.
  const [seenKey, setSeenKey] = useState(currentConvKey);
  if (seenKey !== currentConvKey) {
    setSeenKey(currentConvKey);
    if (!(isPendingKey(seenKey) && !isPendingKey(currentConvKey) && isStreaming)) {
      setTarget(null);
    }
  }

  const board = useMemo(
    () => (available ? deriveBoard(cardMessages, deriveGenUiState(cardMessages), EMPTY_BOARD_PREFS) : null),
    [available, cardMessages],
  );
  // A card with fields or buttons is answered where it was asked, in the chat.
  const viewPanels = useMemo(() => board?.panels.filter((p) => !p.interactive) ?? [], [board]);
  const chartSlots = useMemo(() => {
    if (!board) return NO_SLOTS;
    const keys = new Set(viewPanels.map((p) => p.key));
    return new Map([...board.cardSlots].filter(([, slot]) => keys.has(slot)));
  }, [board, viewPanels]);
  const emails = useMemo(() => (available ? emailCards(cardMessages, earlierApprovals) : []), [available, cardMessages, earlierApprovals]);

  const open = useCallback((next: SidePanelTarget) => {
    const from = document.activeElement;
    if (!(from instanceof HTMLElement) || !from.closest("[data-side-panel]")) {
      openerRef.current = from instanceof HTMLElement ? from : null;
    }
    setTarget(next);
  }, []);
  const newestEmailId = emails[emails.length - 1]?.id;
  const openEmail = useCallback(
    (id: string) => open({ kind: "email", id, follow: id === newestEmailId }),
    [open, newestEmailId],
  );
  const openChart = useCallback((slot: string) => open({ kind: "chart", slot }), [open]);
  const convId = realConvId(currentConvKey);
  const openablePath = useCallback(
    (url: string) => {
      const path = convId ? workspacePathFromHref(url, convId) : null;
      return path && sidePanelFileType(path) && readFilesOpenBeside() ? path : null;
    },
    [convId],
  );
  const canOpenFile = useCallback((url: string) => openablePath(url) !== null, [openablePath]);
  const openFile = useCallback(
    (url: string) => {
      const path = openablePath(url);
      if (path) open({ kind: "file", path, url });
      return path !== null;
    },
    [openablePath, open],
  );
  const showList = useCallback(() => open({ kind: "list" }), [open]);
  // Not "once something was made": files linked before the loaded messages are
  // known only to the server, and the list says when it is empty.
  const openList = available && convId && messages.some((m) => m.role === "assistant") ? showList : null;
  const close = useCallback(() => {
    setTarget(null);
    const opener = openerRef.current;
    openerRef.current = null;
    // After the panel is gone: back to what opened it, or to the message box
    // when that is no longer drawn.
    window.setTimeout(() => {
      if (opener?.isConnected && opener !== document.body) opener.focus({ preventScroll: true });
      else focusComposer();
    }, 0);
  }, [focusComposer]);
  const email = target?.kind === "email" ? resolveEmail(target, emails) : null;
  const chart = target?.kind === "chart" ? resolveChart(target.slot, viewPanels) : null;
  const shown = available && (target?.kind === "file" || target?.kind === "list" || email !== null || chart !== null);
  const shownTarget = shown ? target : null;
  const shownEmailId = shown ? (email?.email.id ?? null) : null;
  const shownChartSlot = shown ? (chart?.key ?? null) : null;

  const controls = useMemo<SidePanelControls | null>(
    () =>
      available
        ? { target: shownTarget, shownEmailId, shownChartSlot, chartSlots, openEmail, openChart, canOpenFile, openFile, openList, close }
        : null,
    [available, shownTarget, shownEmailId, shownChartSlot, chartSlots, openEmail, openChart, canOpenFile, openFile, openList, close],
  );

  // A finished tool call may have rewritten the open file; so may the turn's end.
  const last = messages[messages.length - 1];
  const fileRevision =
    target?.kind === "file" || target?.kind === "list"
      ? `${last?.id ?? ""}:${(last?.toolCalls ?? []).filter((tc) => tc.state !== "pending").length}:${isStreaming}`
      : "";

  const openItem: OpenItem | undefined = !shownTarget
    ? undefined
    : shownTarget.kind === "file"
      ? { kind: "file", title: shownTarget.path.split("/").pop() ?? "", ref: shownTarget.path }
      : email
        ? { kind: "email", title: email.email.emailEdit?.subject ?? email.email.summary?.subject ?? "", ref: email.email.id }
        : chart
          ? { kind: "chart", title: chart.spec.title, ref: chart.cardId }
          : undefined;

  return {
    controls,
    target: shownTarget,
    email,
    chart,
    emails,
    charts: viewPanels,
    convId,
    fileRevision,
    openItem,
  };
}
