// The tab-switch check for pages whose tabs unmount their panels (#2105 QA).
//
// Flag's <TabsContent> mounts only the open tab's panel, so a choice made on
// a tab (a filter, a window, a sort, half a form) goes with the panel unless
// the page keeps it in its memory (usePageMemory). Analytics, Background tasks
// and an open chat under Settings → Admin → Chats all lost such choices on a
// tab switch before they did. expectKeptAcrossTabSwitch is the one check every
// such page runs: set the tab's controls, visit other tabs, come back, and the
// controls hold what was set. src/app/tabPanels.test.ts lists the pages.

import { expect } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";

/** A control on the tab, found by its label or its test id, and the value to give it. */
export type TabControl = { label: string; value: string } | { testId: string; value: string };

type FormControl = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;

function query(control: TabControl): FormControl | null {
  return ("label" in control
    ? screen.queryByLabelText(control.label)
    : screen.queryByTestId(control.testId)) as FormControl | null;
}

function name(control: TabControl): string {
  return "label" in control ? control.label : control.testId;
}

/** A tab's accessible name; a pattern for a tab whose name ends in a count. */
export type TabName = string | RegExp;

/** Opens a tab by its name, as a person would. */
export function openTab(tab: TabName): void {
  fireEvent.click(screen.getByRole("tab", { name: tab }));
}

/**
 * Gives each control on `tab` its value, then, for each tab in `away`, opens
 * that tab (and checks the controls really left the page with their panel),
 * comes back to `tab`, and checks every control holds its value again.
 * `opened` waits for whatever `tab` loads when it opens.
 */
export async function expectKeptAcrossTabSwitch({
  tab,
  away,
  controls,
  opened,
}: {
  tab: TabName;
  away: TabName[];
  controls: TabControl[];
  opened?: () => Promise<unknown>;
}): Promise<void> {
  for (const control of controls) {
    const el = query(control);
    expect(el, `${name(control)} is on the ${String(tab)} tab`).not.toBeNull();
    if (!el) return;
    fireEvent.change(el, { target: { value: control.value } });
    // A select without that option would quietly keep its old value.
    expect(el.value, `${name(control)} took the value`).toBe(control.value);
  }
  for (const other of away) {
    openTab(other);
    await waitFor(() => {
      for (const control of controls) {
        expect(query(control), `${name(control)} left the page with the ${String(tab)} panel`).toBeNull();
      }
    });
    openTab(tab);
    await opened?.();
    await waitFor(() => {
      for (const control of controls) {
        expect(query(control)?.value, `${name(control)} after a visit to ${String(other)}`).toBe(control.value);
      }
    });
  }
}
