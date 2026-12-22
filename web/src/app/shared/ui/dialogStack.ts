// dialogStack — shared open-dialog stack across DialogShell and useDialogA11y.
//
// In-chat popovers/dialogs (such as PatrolsDialog via useDialogA11y) and
// DialogShell modals (such as AutonomousRiskModal, ApprovalModesInfoModal, and
// PatrolLaunchpad) both install document-level Escape and Tab listeners. Sharing
// one stack ensures that when a confirmation or info modal opens on top of
// either primitive, only the topmost layer handles Escape and Tab.
//
// Every modal in the app is on this stack, so it is also where a toast learns
// that a dialog has opened over it (toastQueue.ts). Layers are numbered in the
// order they open. A toast keeps the number of the last layer opened when it
// was raised; an open layer with a higher number is a dialog opened after it.
//
// The sidebar, where it floats over the page (the phone drawer, the 640–900px
// overlay, the chat dashboard's floating sidebar), holds the keyboard by its
// own means and is not a dialog: it goes on the stack with pushCoverLayer, so
// toasts wait behind it too, but the dialogs' "am I on top?" test looks past
// it.
//
// A dialog drawn again while it stays open keeps its number. A layer that
// closes and opens again with the same identity in one commit (React runs the
// old effect's cleanup and the new one's setup back to back) takes back the
// number it had, and its place under any layer opened after it, so its own
// toast stays on screen instead of waiting behind it. The identity is the
// layer's token, or the key its owner names for a dialog that more than one
// component draws (the task log viewer's live and finished views).
// Development StrictMode closes and reopens each layer once on mount in the
// same way, so the layers keep the numbers a production build gives them.

type Layer = { token: unknown; key: unknown; opened: number; dialog: boolean };

const stack: Layer[] = [];
let openedCount = 0;
const listeners = new Set<() => void>();
// The layers closed in the current task, until a microtask clears them: one
// that opens again in the same commit takes its number back.
let justClosed: Layer[] = [];

function changed() {
  for (const listener of listeners) listener();
}

export type LayerOptions = {
  // The identity a dialog keeps when another component draws it again in the
  // same commit. The token when not given.
  key?: unknown;
};

export function pushDialogLayer(token: unknown, options?: LayerOptions): () => void {
  return push(token, options?.key ?? token, true);
}

// A surface that toasts wait behind but that is not a dialog (see above).
export function pushCoverLayer(token: unknown, options?: LayerOptions): () => void {
  return push(token, options?.key ?? token, false);
}

function push(token: unknown, key: unknown, dialog: boolean): () => void {
  const back = justClosed.findIndex((l) => l.key === key && l.dialog === dialog);
  let opened: number;
  if (back === -1) {
    opened = ++openedCount;
  } else {
    opened = justClosed[back].opened;
    justClosed.splice(back, 1);
  }
  const layer: Layer = { token, key, opened, dialog };
  // Kept in the order the layers opened: a layer that took its number back
  // goes under any layer opened after it.
  let at = stack.length;
  while (at > 0 && stack[at - 1].opened > opened) at--;
  stack.splice(at, 0, layer);
  changed();
  return () => {
    const idx = stack.indexOf(layer);
    if (idx === -1) return;
    stack.splice(idx, 1);
    if (justClosed.length === 0) {
      queueMicrotask(() => {
        justClosed = [];
      });
    }
    justClosed.push(layer);
    changed();
  };
}

export function isTopDialogLayer(token: unknown): boolean {
  for (let i = stack.length - 1; i >= 0; i--) {
    if (stack[i].dialog) return stack[i].token === token;
  }
  return false;
}

// How many numbers have been given out so far, closed layers included: the
// number a toast keeps when it is raised.
export function dialogLayersOpened(): number {
  return openedCount;
}

// The number of the top open layer, dialog or not, or 0 with none open. The
// stack is kept in the order the layers opened, so no open layer has a
// higher number.
export function topDialogLayer(): number {
  return stack.length > 0 ? stack[stack.length - 1].opened : 0;
}

// Calls `listener` whenever a layer opens or closes (useSyncExternalStore).
export function subscribeDialogLayers(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
