import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";
import { BUSY } from "@/test/busyWords";

/**
 * A control disabled while busy keeps the keyboard focus, or gives it back.
 *
 * A pressed button is often disabled until its work is done (Save, Delete,
 * Send), and a field until its form is saved. Natively `disabled`, the
 * control drops the focus it holds: Chromium moves it to the page's <body>,
 * the next Tab starts from the top of the page and a screen reader loses its
 * place. Three shared mechanisms stop that:
 *
 * - Flag's Button and Switch (components/ui) keep the focus: a Button
 *   disabled while it has the focus is aria-disabled until the focus leaves
 *   (hooks/use-disabled-keeps-focus.ts). A raw <button> gets the same from
 *   the hook (the composer's Send).
 * - DialogShell and useDialogA11y put a lost focus back on the dialog
 *   (shared/ui/focusRescue.ts), whatever took it: a raw button, a field, a
 *   removed control. Every hand-built modal is on one of them (the second
 *   test). Flag's Radix dialogs (Dialog, AlertDialog, Sheet: the sidebar
 *   customizer, the command menu) are not: they rely on Radix's own focus
 *   handling, which in a modal one puts a removed control's focus back on
 *   the dialog but not a disabled one's (the sidebar customizer's Sheet is
 *   not modal), and they are not in the dialog stack.
 *
 * Outside a dialog, a raw control disabled while busy still drops the focus.
 * KNOWN lists those that are left, per file, and this guard fails on a new
 * one: use Flag's Button, spread useDisabledKeepsFocus on the <button>, or
 * keep a field `readOnly` (not `disabled`) while its form saves. A dialog's
 * controls are listed too: there the focus goes back to the dialog, which is
 * not lost but not kept either.
 *
 * "Busy" is read from the name in the `disabled={…}` expression (busy,
 * saving, deleting, submitting, …), so `disabled={!draft.trim()}` is not
 * counted. Flag's Button and Switch, and the settings atoms built on them,
 * are not counted: they keep the focus.
 */

const APP_DIR = join(import.meta.dirname ?? __dirname);

// Elements that keep the focus themselves (Flag's Button and Switch, and the
// settings atoms and memory rows that render them; the email card's Edit
// button is on the hook).
const KEEPS_FOCUS = new Set(["Button", "Switch", "SetSwitch", "InlineConfirmButton", "RevealButton", "MemoryProposalRow", "PrefRow", "EditEmailButton"]);


// path (relative to src/app) → how many raw controls it disables while busy,
// and where the focus goes then.
const KNOWN: Record<string, { count: number; why: string }> = {
  "chat/ui/AdminNoteBanner.tsx": { count: 1, why: "page: not reached, the focus is lost (the admin note's buttons)" },
  "chat/ui/ApprovalCards.tsx": { count: 25, why: "page: not reached, the focus is lost (approval cards in the chat; a decided card removes its buttons too)" },
  "chat/ui/ApprovalGroupCard.tsx": { count: 4, why: "page: not reached, the focus is lost (the grouped approval card)" },
  "chat/ui/ChatTranscript.tsx": { count: 2, why: "page: not reached, the focus is lost (saving a suggested memory)" },
  "chat/ui/Composer.tsx": { count: 11, why: "page: not reached, the focus is lost (toolbar controls disabled while a turn streams or a share saves; Send keeps the focus)" },
  "chat/ui/MemoryManagerDialog.tsx": { count: 1, why: "dialog: the focus goes back to the dialog (useDialogA11y)" },
  "chat/ui/MemoryProposalGroup.tsx": { count: 1, why: "the suggestions' destination picker: not focused then, Save has the focus and keeps it" },
  "chat/ui/PatrolBanner.tsx": { count: 1, why: "page: not reached, the focus is lost (the Patrol bar's action)" },
  "chat/ui/PatrolsDialog.tsx": { count: 4, why: "dialog: the focus goes back to the dialog (useDialogA11y)" },
  "chat/ui/ProjectGettingStarted.tsx": { count: 1, why: "page: not reached, the focus is lost (a getting-started step)" },
  "chat/ui/ProjectHome.tsx": { count: 3, why: "page: not reached, the focus is lost (the project's instructions and memory editors)" },
  "chat/ui/ProjectSources.tsx": { count: 1, why: "page: not reached, the focus is lost (removing a project source)" },
  "chat/ui/ProjectsModal.tsx": { count: 1, why: "dialog: the focus goes back to the dialog (DialogShell)" },
  "chat/ui/ShareDialog.tsx": { count: 20, why: "dialog: the focus goes back to the dialog (DialogShell)" },
  "chat/ui/TransferChatDialog.tsx": { count: 1, why: "dialog: the focus goes back to the dialog (DialogShell; the email field)" },
  "chat/ui/chat-experience.tsx": { count: 2, why: "the Delete chat dialog (dialog: the focus goes back to the dialog) and the inline chat rename field (page: not reached, the focus is lost)" },
  "orchestrator/LogViewer.tsx": { count: 2, why: "dialog: the focus goes back to the dialog (useDialogA11y)" },
  "orchestrator/TaskCreateModal.tsx": { count: 1, why: "dialog: the focus goes back to the dialog (useDialogA11y)" },
  "patrols/PatrolsView.tsx": { count: 4, why: "page: not reached, the focus is lost (the Patrols page's actions)" },
  "settings/AdminGateFallback.tsx": { count: 1, why: "page: not reached, the focus is lost (Try again)" },
  "settings/admin/chats/ManagePanels.tsx": { count: 2, why: "page: not reached, the focus is lost (Team chats manage panels)" },
  "settings/admin/doctor/page.tsx": { count: 2, why: "page: not reached, the focus is lost (running a check)" },
  "settings/admin/features/page.tsx": { count: 12, why: "page: not reached, the focus is lost (feature settings)" },
  "settings/admin/providers/page.tsx": { count: 5, why: "page: not reached, the focus is lost (provider settings)" },
  "settings/admin/sidebar/page.tsx": { count: 1, why: "page: not reached, the focus is lost (the sidebar editor's fieldset)" },
  "settings/admin/users/DeleteRefusal.tsx": { count: 2, why: "page: not reached, the focus is lost (in the users row popover, which is not modal)" },
  "settings/branding/page.tsx": { count: 1, why: "the draft's fieldset: not focused then, Save or Reset has the focus and keeps it" },
  "settings/connections/page.tsx": { count: 29, why: "connection cards and rows (page: not reached, the focus is lost) and its dialogs (dialog: the focus goes back to the dialog)" },
  "settings/memories/page.tsx": { count: 1, why: "page: not reached, the focus is lost (adding a memory)" },
  "settings/personas/page.tsx": { count: 10, why: "page: not reached, the focus is lost (the persona editor; saving also closes it)" },
  "settings/prompts/page.tsx": { count: 1, why: "page: not reached, the focus is lost (the prompt editor)" },
  "settings/shared-files/page.tsx": { count: 10, why: "page: not reached, the focus is lost (the shared file editors)" },
  "settings/skills/page.tsx": { count: 11, why: "page: not reached, the focus is lost (the skill editor)" },
  "settings/team/page.tsx": { count: 2, why: "page: not reached, the focus is lost (renaming the team)" },
  "shared/memories/MemoryCleanup.tsx": { count: 1, why: "the proposed changes' checkboxes: not focused then, Apply has the focus and keeps it" },
  "shared/ui/PromptLibrary.tsx": { count: 1, why: "dialog: the focus goes back to the dialog (useDialogA11y)" },
};

function sources(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      if (name === "highlight" || name === "fonts") continue;
      sources(path, out);
    } else if (/\.tsx$/.test(name) && !/\.test\.tsx$/.test(name)) {
      out.push(path);
    }
  }
  return out;
}

// The `disabled={…}` expressions of the JSX opening tags in `code`, with
// their tag names. A small scanner, not a parser: it follows braces and
// skips quoted strings, enough for the app's own JSX.
export function disabledAttributes(code: string): Array<{ tag: string; expr: string }> {
  const found: Array<{ tag: string; expr: string }> = [];
  const open = /<([A-Za-z][\w.]*)(?=[\s/>])/g;
  for (let m = open.exec(code); m; m = open.exec(code)) {
    let depth = 0;
    let i = m.index + m[0].length;
    for (; i < code.length; i++) {
      const c = code[i];
      if (c === '"' || c === "'" || c === "`") {
        const end = code.indexOf(c, i + 1);
        if (end < 0) break;
        i = end;
      } else if (c === "{") {
        depth++;
      } else if (c === "}") {
        depth--;
      } else if (depth === 0 && c === ">") {
        break;
      } else if (depth === 0 && /\s/.test(c) && code.startsWith("disabled={", i + 1)) {
        let d = 0;
        const start = i + "disabled=".length + 1;
        let j = start;
        for (; j < code.length; j++) {
          if (code[j] === "{") d++;
          else if (code[j] === "}" && --d === 0) break;
        }
        found.push({ tag: m[1], expr: code.slice(start + 1, j).replace(/\s+/g, " ").trim() });
        i = j;
      }
    }
  }
  return found;
}

describe("a control disabled while busy keeps the focus", () => {
  it("the scanner finds a busy disabled across lines and arrow functions", () => {
    const code = `
      <button type="button" className="a [&>svg]:size-4" onClick={() => go(x > 1)}
        disabled={
          busy || !draft.trim()
        }>Save</button>
      <Button disabled={saving}>Save</Button>
      <input disabled={!ready} />`;
    expect(disabledAttributes(code)).toEqual([
      { tag: "button", expr: "busy || !draft.trim()" },
      { tag: "Button", expr: "saving" },
      { tag: "input", expr: "!ready" },
    ]);
  });

  it("no new raw control is disabled while busy (KNOWN only shrinks)", () => {
    const found: Record<string, number> = {};
    for (const file of sources(APP_DIR)) {
      // Code only, not mentions in comments.
      const code = readFileSync(file, "utf8").replace(/\/\/.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
      const n = disabledAttributes(code).filter((a) => !KEEPS_FOCUS.has(a.tag) && BUSY.test(a.expr)).length;
      if (n > 0) found[relative(APP_DIR, file).split("\\").join("/")] = n;
    }
    const known = Object.fromEntries(Object.entries(KNOWN).map(([path, { count }]) => [path, count]));
    expect(found, JSON.stringify(found, null, 1)).toEqual(known);
  });

  it("every hand-built modal (aria-modal in fleet's own markup) is DialogShell's or on useDialogA11y", () => {
    const wrong: string[] = [];
    let modals = 0;
    for (const file of sources(APP_DIR)) {
      const code = readFileSync(file, "utf8").replace(/\/\/.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
      if (!/\saria-modal=(?:"true"|\{true\})/.test(code)) continue;
      modals++;
      const name = relative(APP_DIR, file).split("\\").join("/");
      if (name !== "shared/ui/DialogShell.tsx" && !code.includes("useDialogA11y(")) wrong.push(name);
    }
    expect(modals).toBeGreaterThanOrEqual(10);
    expect(wrong, "a modal of its own has no focus rescue: build it on DialogShell or useDialogA11y").toEqual([]);
    for (const base of ["shared/ui/DialogShell.tsx", "shared/ui/useDialogA11y.ts"]) {
      expect(readFileSync(join(APP_DIR, base), "utf8")).toContain("installFocusRescue(");
    }
  });
});
