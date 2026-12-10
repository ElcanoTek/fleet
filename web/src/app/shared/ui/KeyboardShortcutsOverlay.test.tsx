import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { KeyboardShortcutsOverlay, type ShortcutHelpGroup } from "./KeyboardShortcutsOverlay";

// The overlay's key chips are glyphs for the eye ("Ctrl", "⌘", "⇧", "?"), so
// each row says its combo to a screen reader as text. It used to put that name
// in an aria-label on the chips' <kbd>, an element with no role, where ARIA
// prohibits the attribute and most screen readers ignore it (axe
// aria-prohibited-attr); with the chips hidden, a row then named no keys. Its
// list also scrolled with nothing in it a keyboard could reach (axe
// scrollable-region-focusable). e2e/mocked/a11y.spec.ts runs axe on the real
// overlay; this pins what is said, per platform and language.

const groups: ShortcutHelpGroup[] = [
  {
    title: "Global",
    entries: [
      { chips: [{ mod: true }, { label: "K" }], description: "Focus search" },
      { chips: [{ mod: true }, { shift: true }, { label: "O" }], description: "New conversation" },
      { chips: [{ label: "?" }], description: "Show this keyboard-shortcut help" },
      { chips: [{ label: "#" }], description: "Delete the focused conversation" },
    ],
  },
];

// What a screen reader is given for each row, in catalog order.
const spoken = () =>
  screen.getAllByTestId("shortcut-row").map((row) => {
    const keys = row.querySelector('[data-slot="kbd-group"]');
    expect(keys).not.toBeNull();
    // The chips stay hidden; the combo is the group's one readable text.
    const chips = keys!.querySelectorAll('[data-slot="kbd"]');
    expect(chips.length).toBeGreaterThan(0);
    for (const chip of chips) expect(chip).toHaveAttribute("aria-hidden", "true");
    return keys!.querySelector(".sr-only")?.textContent;
  });

function setPlatform(platform: string) {
  vi.spyOn(navigator, "platform", "get").mockReturnValue(platform);
}

afterEach(() => {
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/");
});

describe("KeyboardShortcutsOverlay", () => {
  it("names no <kbd> with an aria-label", () => {
    setPlatform("Linux x86_64");
    const { container } = render(<KeyboardShortcutsOverlay groups={groups} onClose={() => {}} />);
    const kbds = container.querySelectorAll("kbd");
    expect(kbds.length).toBeGreaterThan(0);
    for (const kbd of kbds) {
      expect(kbd).not.toHaveAttribute("aria-label");
      expect(kbd).not.toHaveAttribute("aria-labelledby");
    }
  });

  it("says each combo as text, with Control off a Mac", () => {
    setPlatform("Linux x86_64");
    render(<KeyboardShortcutsOverlay groups={groups} onClose={() => {}} />);
    expect(spoken()).toEqual([
      "Control plus K",
      "Control plus Shift plus O",
      "Question mark",
      "Number sign",
    ]);
  });

  it("says Command on a Mac, where the chip is ⌘", () => {
    setPlatform("MacIntel");
    render(<KeyboardShortcutsOverlay groups={groups} onClose={() => {}} />);
    expect(screen.getAllByTestId("shortcut-row")[1]).toHaveTextContent("⌘⇧O");
    expect(spoken().slice(0, 2)).toEqual(["Command plus K", "Command plus Shift plus O"]);
  });

  for (const [lang, expected] of [
    ["es", ["Control más K", "Control más Mayús más O", "Signo de interrogación", "Almohadilla"]],
    ["pt", ["Control mais K", "Control mais Shift mais O", "Ponto de interrogação", "Cardinal"]],
  ] as const) {
    it(`${lang}: says the key names in the interface language`, async () => {
      setPlatform("Linux x86_64");
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      const { KeyboardShortcutsOverlay: Localized } = await import("./KeyboardShortcutsOverlay");
      render(<Localized groups={groups} onClose={() => {}} />);
      expect(spoken()).toEqual(expected);
    });
  }

  it("finds a row by its keys as said, not only as shown", () => {
    setPlatform("Linux x86_64");
    render(<KeyboardShortcutsOverlay groups={groups} onClose={() => {}} />);
    const filter = screen.getByTestId("shortcuts-filter");
    const descriptions = () =>
      screen.queryAllByTestId("shortcut-row").map((row) => row.firstElementChild?.textContent);
    fireEvent.change(filter, { target: { value: "control plus shift" } });
    expect(descriptions()).toEqual(["New conversation"]);
    fireEvent.change(filter, { target: { value: "question" } });
    expect(descriptions()).toEqual(["Show this keyboard-shortcut help"]);
    // The shown form still matches.
    fireEvent.change(filter, { target: { value: "ctrl" } });
    expect(descriptions()).toEqual(["Focus search", "New conversation"]);
  });

  it("es: finds a row by the key name a Spanish screen reader hears", async () => {
    setPlatform("Linux x86_64");
    window.history.replaceState(null, "", "/?lang=es");
    vi.resetModules();
    const { KeyboardShortcutsOverlay: Localized } = await import("./KeyboardShortcutsOverlay");
    render(<Localized groups={groups} onClose={() => {}} />);
    fireEvent.change(screen.getByTestId("shortcuts-filter"), { target: { value: "mayús" } });
    expect(screen.getAllByTestId("shortcut-row").map((row) => row.firstElementChild?.textContent)).toEqual([
      "New conversation",
    ]);
  });

  it("makes the list a named Tab stop while it scrolls", () => {
    setPlatform("Linux x86_64");
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(900);
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(400);
    render(<KeyboardShortcutsOverlay groups={groups} onClose={() => {}} />);
    const list = screen.getByTestId("shortcuts-list");
    expect(list).toHaveAttribute("tabindex", "0");
    expect(screen.getByRole("group", { name: "Shortcut list" })).toBe(list);
  });

  it("leaves a list that fits out of the Tab order", () => {
    setPlatform("Linux x86_64");
    render(<KeyboardShortcutsOverlay groups={groups} onClose={() => {}} />);
    const list = screen.getByTestId("shortcuts-list");
    expect(list).not.toHaveAttribute("tabindex");
    expect(list).not.toHaveAttribute("role");
  });
});
