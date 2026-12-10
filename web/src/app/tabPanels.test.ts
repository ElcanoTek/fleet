import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, posix, relative } from "node:path";

import { describe, expect, it } from "vitest";
import { BUSY } from "@/test/busyWords";

/**
 * Tabs that unmount their panels keep what was chosen on them.
 *
 * Flag's <TabsContent> (and a hand-made role="tab" list) mounts only the open
 * tab's panel, so a choice made on a tab — a filter, a window, a sort, the
 * week a board was paged to, half a form — went with the panel on a switch
 * to another tab (#2105 QA: Analytics, then Background tasks and an open chat
 * under Settings → Admin → Chats). A page with such tabs keeps those choices
 * in its memory: a PageMemoryProvider owned by the page, read through
 * usePageMemory, kept until a reload or leaving the page.
 *
 * Every file that renders tab panels is listed here, so a new set of tabs is
 * a decision rather than a regression found by hand. Either:
 *  - `provider`: the file that owns the page's PageMemoryProvider, and
 *    `check`: the test that runs expectKeptAcrossTabSwitch (src/test/
 *    tabSwitch.ts) over the tabs; or
 *  - `why`: why nothing on those tabs needs keeping.
 *
 * The register finds tabs by <TabsContent> and role="tab". A Segmented, a
 * row of chips, or a list whose rows take turns being open, that swaps which
 * part of a page renders is a tab for this rule too, but it looks the same as
 * one that only picks a value, so those are not found here and are checked
 * by hand: the Memories dialog's My memory / Team learnings
 * (chat/ui/MemoryManagerDialog.test.tsx), the ways to step in and the Group
 * by and chips of Settings → Admin → Chats (chats.test.tsx), Upcoming's List
 * / Week (orchestratorTabs.test.tsx), the rows of /patrols
 * (patrols/PatrolsView.test.tsx) and of a chat's Patrols & timers
 * (chat/ui/PatrolBanner.test.tsx), the project rows of the Projects dialog
 * (chat/ui/ProjectsModal.test.tsx), the steps of the Patrol Launchpad
 * (launchpad/PatrolLaunchpad.test.tsx: Ground rules is the one with a form
 * of its own), and the form prompts of Settings → Prompts and the prompt
 * and email-template pickers (settings/prompts/page.test.tsx,
 * shared/ui/PromptLibrary.test.tsx, shared/ui/EmailTemplateLibrary.test.tsx,
 * shared/ui/PromptLibraryForm.test.tsx).
 *
 * A form kept in page memory keeps the flag that its request is on its way
 * there too (saving, sending, deleting): otherwise a panel that opens again
 * while the request is out offers to send the same input a second time. The
 * second check below holds every file that keeps something in page memory to
 * that, apart from the flags listed in IN_FLIGHT_ELSEWHERE. It goes by the
 * flag's name, so a kept form with no flag at all (as the admin chat's patrol
 * panel had) is caught by that panel's own test, not here.
 */

const APP_DIR = join(import.meta.dirname ?? __dirname);

type Entry = { provider: string; check: string } | { why: string };

const TABBED: Record<string, Entry> = {
  "analytics/page.tsx": {
    provider: "analytics/page.tsx",
    check: "analytics/analyticsTabs.test.tsx",
  },
  "orchestrator/orchestrator-client.tsx": {
    provider: "orchestrator/orchestrator-client.tsx",
    check: "orchestrator/orchestratorTabs.test.tsx",
  },
  "settings/admin/chats/ChatDetail.tsx": {
    provider: "settings/admin/chats/page.tsx",
    check: "settings/admin/chats/chats.test.tsx",
  },
  "orchestrator/TaskCreateModal.tsx": {
    why: "the Simple / Cron tabs of the repeat editor edit the form's own state, held by the modal above them",
  },
  "chat/ui/genui/GenerativeCard.tsx": {
    why:
      "a card's answers live on the card and in its saved draft, so they come back with the tab; what a tab switch " +
      "resets is what the card itself resets when the transcript scrolls it out of view and unmounts it: " +
      "presentation (an options filter, which item or section is open) and a custom entry typed into an " +
      "Adder but not added yet",
  },
};

// In-flight flags that stay in component state in a file that keeps
// something in page memory, and why that is right for each.
const IN_FLIGHT_ELSEWHERE: Record<string, string> = {
  "analytics/page.tsx:savingLimit": "the monthly limit editor sits above the Analytics tabs and never unmounts with them",
  "chat/ui/ProjectHome.tsx:savingInstructions": "the project page's instructions editor, which no tab or view switch unmounts",
  "chat/ui/ProjectHome.tsx:busy": "the project page's share buttons, which no tab or view switch unmounts",
  "settings/admin/chats/ChatDetail.tsx:loadingOlder": "Load earlier messages, read by the open chat above its tabs, which no tab switch unmounts",
  "settings/connections/page.tsx:busy":
    "the page's own flag for an add or a removal, held by the page that no chip or search unmounts; a directory card reads it as a prop, and a kept form closes when its add lands",
  "settings/connections/page.tsx:loading": "the page's first read of its connections, not a form's request",
  "settings/admin/chats/ChatDetail.tsx:stopping": "whether the Stop form is open (not a request), in the chat's header above the tabs",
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

// Code only: a comment that mentions a tab panel is not one. (A line comment
// starts a line or follows a space, so the // of a URL in a string stays.)
const code = (file: string) =>
  readFileSync(join(APP_DIR, file), "utf8").replace(/(^|\s)\/\/.*$/gm, "$1").replace(/\/\*[\s\S]*?\*\//g, "");

describe("tabs that unmount their panels", () => {
  it("every file that renders tab panels is listed", () => {
    const found = sources(APP_DIR)
      .map((file) => relative(APP_DIR, file).split("\\").join("/"))
      .filter((file) => /<TabsContent[\s>]|role="tab"/.test(code(file)))
      .sort();
    expect(found).toEqual(Object.keys(TABBED).sort());
  });

  it("a form kept in page memory keeps its in-flight flag there too", () => {
    const flags: string[] = [];
    for (const path of sources(APP_DIR)) {
      const file = relative(APP_DIR, path).split("\\").join("/");
      const src = code(file);
      if (file.startsWith("shared/hooks/") || !/usePageMemory(Object)?[<(]/.test(src)) continue;
      for (const m of src.matchAll(/const \[(\w+), set\w+\] = useState\b/g)) {
        if (BUSY.test(m[1]) || /^(adding|posting)/.test(m[1])) flags.push(`${file}:${m[1]}`);
      }
    }
    expect(flags.sort()).toEqual(Object.keys(IN_FLIGHT_ELSEWHERE).sort());
  });

  it("a page that keeps its tabs' choices owns a memory, and its test switches tabs and back", () => {
    for (const [file, entry] of Object.entries(TABBED)) {
      if ("why" in entry) continue;
      expect(code(entry.provider), `${file}: ${entry.provider} renders a PageMemoryProvider`).toMatch(/<PageMemoryProvider[\s>]/);
      expect(code(entry.check), `${file}: ${entry.check} runs the tab-switch check`).toMatch(/expectKeptAcrossTabSwitch\(/);
      // ...on the page that owns the memory, not on a panel rendered alone:
      // one of the test's imports is that very file.
      const dir = posix.dirname(entry.check);
      const imported = [...code(entry.check).matchAll(/from "([^"]+)"/g)].map(([, spec]) =>
        spec.startsWith("@/app/") ? spec.slice("@/app/".length) : spec.startsWith(".") ? posix.join(dir, spec) : spec,
      );
      expect(imported, `${file}: ${entry.check} renders ${entry.provider}`).toContain(entry.provider.replace(/\.tsx$/, ""));
    }
  });
});
