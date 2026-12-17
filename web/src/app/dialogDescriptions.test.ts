import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";

/**
 * A confirmation reads out what it warns about.
 *
 * When a dialog opens, a screen reader announces its name and its
 * description. A confirmation named only by its title ("Delete chat?") left
 * out the part that matters: that a reply still being written stops, that a
 * team loses access, that a patrol stops. The delete dialogs passed no
 * description at all, so none of that was announced (QA #2102).
 *
 * Every confirmation is therefore described by its warning text:
 *
 * - The chat surface's ConfirmDialog (chat/ui/ConfirmDialog.tsx) and the
 *   orchestrator's (shared/ui/ConfirmDialog.tsx) wire their body up as the
 *   description themselves; their tests pin that.
 * - Every other DialogShell passes `describedBy` (the id of its warning
 *   text) or `labelledBy` (a confirm whose body IS its name, read in full),
 *   unless it is listed below: a form, a picker or an information panel,
 *   whose controls and headings speak for themselves. A new entry says why,
 *   and a confirmation never gets one.
 * - An inline confirm (`role="alertdialog"` inside another surface) has an
 *   `aria-describedby` too.
 * - So does a hand-written dialog panel (`role="dialog"` outside DialogShell),
 *   unless it is listed below with the reason it is not a confirmation.
 *
 * What it cannot see: a confirmation built some other way (a two-click
 * button, say) is not a dialog, and is not scanned.
 */

const SRC_DIR = join(import.meta.dirname ?? __dirname, "..");

// path (relative to src) → how many DialogShells it may open without a
// description, and why none of them is a confirmation.
const UNDESCRIBED: Record<string, { count: number; why: string }> = {
  "app/chat/ui/ProjectSettingsDialog.tsx": { count: 1, why: "the project's settings form; its delete confirm is an inline alertdialog with its own description" },
  "app/chat/ui/NewProjectDialog.tsx": { count: 1, why: "the new-project form" },
  "app/chat/ui/ProjectsModal.tsx": { count: 1, why: "the projects list and picker" },
  "app/chat/ui/ShareDialog.tsx": { count: 1, why: "the sharing panel; its Stop sharing confirm is an inline alertdialog with its own description" },
  "app/launchpad/PatrolLaunchpad.tsx": { count: 1, why: "the multi-step patrol builder" },
  "app/settings/connections/page.tsx": { count: 4, why: "the two connector setup forms, the included-connectors list, and the sign-in prompt, which stops or loses nothing" },
  "app/shared/ui/KeyboardShortcutsOverlay.tsx": { count: 1, why: "the keyboard shortcuts reference" },
  "app/shared/ui/PageTopBar.tsx": { count: 1, why: "the support contact panel" },
};

// path → how many hand-written role="dialog" panels it may open without an
// aria-describedby, and why none of them is a confirmation.
const UNDESCRIBED_PANELS: Record<string, { count: number; why: string }> = {
  "app/chat/ui/DownloadChatDialog.tsx": { count: 1, why: "the download form" },
  "app/chat/ui/MemoryManagerDialog.tsx": { count: 1, why: "the memory manager; its Move to team learnings panel has its own description" },
  "app/chat/ui/SavePromptDialog.tsx": { count: 1, why: "the save-as-workflow form" },
  "app/chat/ui/PatrolsDialog.tsx": { count: 1, why: "the patrols and timers manager" },
  "app/chat/ui/ToolsLibrary.tsx": { count: 1, why: "the tools picker" },
  "app/chat/ui/ProjectVisibilityPill.tsx": { count: 1, why: "the who-sees-this-project information popover" },
  "app/chat/ui/dashboard/DashboardView.tsx": { count: 1, why: "the dashboard viewer" },
  "app/orchestrator/LogViewer.tsx": { count: 2, why: "the run log viewer and its image viewer" },
  "app/orchestrator/TaskCreateModal.tsx": { count: 1, why: "the task form" },
  "app/settings/admin/users/page.tsx": { count: 1, why: "the edit-user form" },
  "app/shared/ui/EmailTemplateLibrary.tsx": { count: 1, why: "the email template library" },
  "app/shared/ui/PromptLibrary.tsx": { count: 1, why: "the prompt library" },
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

// openingTag returns the JSX opening tag that starts at `start` (its "<"),
// up to the ">" that closes it: a ">" inside a {…} expression (an arrow
// function) or a quoted attribute value (a Tailwind `[&>p]`) does not.
function openingTag(code: string, start: number): string {
  let depth = 0;
  let quote = "";
  for (let i = start + 1; i < code.length; i++) {
    const ch = code[i];
    if (quote) {
      if (ch === quote) quote = "";
    } else if (depth === 0 && (ch === '"' || ch === "'")) {
      quote = ch;
    } else if (ch === "{") {
      depth++;
    } else if (ch === "}") {
      depth--;
    } else if (ch === ">" && depth === 0) {
      return code.slice(start, i + 1);
    }
  }
  return code.slice(start);
}

const code = (file: string) =>
  readFileSync(file, "utf8").replace(/^\s*\/\/.*$/gm, "").replace(/\{\/\*[\s\S]*?\*\/\}/g, "");

const files = [...sources(join(SRC_DIR, "app")), ...sources(join(SRC_DIR, "components"))];
const rel = (file: string) => relative(SRC_DIR, file).split("\\").join("/");

describe("a confirmation reads out what it warns about", () => {
  it("every DialogShell is described (or named) by its text, unless it is a listed form or panel", () => {
    const undescribed: Record<string, number> = {};
    for (const file of files) {
      const text = code(file);
      for (const match of text.matchAll(/<DialogShell\b/g)) {
        const tag = openingTag(text, match.index);
        if (/\b(describedBy|labelledBy)=/.test(tag)) continue;
        undescribed[rel(file)] = (undescribed[rel(file)] ?? 0) + 1;
      }
    }
    const allowed = Object.fromEntries(Object.entries(UNDESCRIBED).map(([path, { count }]) => [path, count]));
    expect(undescribed).toEqual(allowed);
  });

  it("every inline confirm (role=alertdialog) has a description", () => {
    const missing: string[] = [];
    for (const file of files) {
      const text = code(file);
      // A JSX attribute, not a selector string ('[role="alertdialog"]').
      for (const match of text.matchAll(/\srole="alertdialog"/g)) {
        const start = text.lastIndexOf("<", match.index);
        const tag = openingTag(text, start);
        if (!/\baria-describedby=/.test(tag)) missing.push(`${rel(file)}: ${tag.slice(0, 80)}`);
      }
    }
    expect(missing).toEqual([]);
  });

  it("every hand-written dialog panel (role=dialog) has a description, unless it is a listed form or panel", () => {
    const undescribed: Record<string, number> = {};
    for (const file of files) {
      const text = code(file);
      for (const match of text.matchAll(/\srole="dialog"/g)) {
        const tag = openingTag(text, text.lastIndexOf("<", match.index));
        if (/\baria-describedby=/.test(tag)) continue;
        undescribed[rel(file)] = (undescribed[rel(file)] ?? 0) + 1;
      }
    }
    const allowed = Object.fromEntries(Object.entries(UNDESCRIBED_PANELS).map(([path, { count }]) => [path, count]));
    expect(undescribed).toEqual(allowed);
  });

  it("the scan finds the dialogs it guards", () => {
    // A scan that matched nothing would pass vacuously.
    const shells = files.reduce((n, file) => n + (code(file).match(/<DialogShell\b/g) ?? []).length, 0);
    expect(shells).toBeGreaterThan(20);
    const inline = files.reduce((n, file) => n + (code(file).match(/\srole="alertdialog"/g) ?? []).length, 0);
    expect(inline).toBeGreaterThanOrEqual(3);
    const panels = files.reduce((n, file) => n + (code(file).match(/\srole="dialog"/g) ?? []).length, 0);
    expect(panels).toBeGreaterThan(10);
    expect(openingTag('<DialogShell a={() => x > 1} className="[&>p]:m-0" describedBy="d">body', 0)).toBe(
      '<DialogShell a={() => x > 1} className="[&>p]:m-0" describedBy="d">',
    );
  });
});
