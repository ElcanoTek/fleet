// The transcript's view of the side panel (docs/SIDE-PANEL.md), in its own
// module so AssistantContent and ApprovalCards do not pull the panel in.
import { createContext, type MouseEvent } from "react";
import type { SidePanelTarget } from "./model";

export type SidePanelControls = {
  target: SidePanelTarget | null;
  /** The email the panel is showing, which may be newer than the one opened. */
  shownEmailId: string | null;
  /** The place of the chart the panel is showing. */
  shownChartSlot: string | null;
  /** Cards that can open in the panel → their place on the board model. */
  chartSlots: ReadonlyMap<string, string>;
  openEmail: (id: string) => void;
  openChart: (slot: string) => void;
  /** Whether a click on this file opens it here. */
  canOpenFile: (url: string) => boolean;
  /** False when the file cannot be shown, so its link downloads it. */
  openFile: (url: string) => boolean;
  /** Null when nothing was made in this chat yet. */
  openList: (() => void) | null;
  close: () => void;
};

/** null where there is no panel: a phone, dashboard view, read-only views. */
export const SidePanelContext = createContext<SidePanelControls | null>(null);

/** Inside a link, an image is that link's label and opens nothing itself. */
export const InsideLinkContext = createContext(false);

/** A plain click: anything held down keeps the browser's own meaning. */
export function isPlainClick(e: MouseEvent): boolean {
  return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
}
