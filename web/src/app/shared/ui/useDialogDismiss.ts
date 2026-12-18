// Escape closes a dialog. One hook, because five new dialogs shipped without
// it and every one of them trapped a keyboard user's most reflexive way out.
//
// This is NOT a focus trap — Tab still walks out of these dialogs into the
// page behind them, matching the pre-existing house pattern (ProjectsModal,
// the memories modal). Fixing that properly means one shared dialog primitive
// for every overlay in the app, which is a wider change than this pass; what
// is here is the part that is cheap, correct, and independently useful.

import { useEffect } from "react";
import { escapeUsed } from "./escapeLayers";

export function useDialogDismiss(open: boolean, onDismiss: () => void) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // Let a nested control (a select's dropdown, an inline confirm) answer
      // Escape first — they stop propagation when they consume it, or mark it
      // used with preventDefault (a combobox closing its list, a Radix
      // popover or tooltip, a useDialogA11y dialog stacked on this one, all
      // of which hear the key before this bubble-phase listener). One Escape
      // closes one layer (docs/WEB-UI-RULES.md, "Keyboard and focus"). A key
      // the Customize panel under this dialog passed on is used only if
      // something took it after the panel did: the panel hears it first and
      // leaves it to what has the focus (escapeLayers.ts).
      if (escapeUsed(e)) return;
      e.stopPropagation();
      onDismiss();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, onDismiss]);
}
