import { t as tr } from "@/app/lib/i18n";
import { useMemo, useRef, useState } from "react";
import { isMacPlatform } from "@/app/shared/hooks/useKeyboardShortcuts";
import { Input } from "@/components/ui/input";
import { Kbd, KbdGroup } from "@/components/ui/kbd";
import { CloseButton } from "./CloseButton";
import { DialogShell } from "./DialogShell";
import { ScrollRegion } from "./ScrollRegion";

// KeyboardShortcutsOverlay — the discoverable "?" help modal (#306). It lists
// every keyboard shortcut the shell binds, grouped by area, with platform-aware
// key chips (⌘ on macOS, Ctrl elsewhere). Type-to-filter narrows the list
// inline. The overlay chrome — opaque panel, click-outside scrim, Escape,
// focus-on-open — is the shared DialogShell's; the parent mounts this only
// while open, so each open is a fresh mount.
//
// Honesty note: this overlay documents only the shortcuts the shell actually
// wires. The catalog below is the single source of truth — adding a row here
// without wiring its handler would advertise a key that does nothing, so keep
// the two in step.

export type ShortcutChip =
  // A literal label rendered verbatim (e.g. "Esc", "Enter", "?").
  | { label: string }
  // The platform modifier — renders ⌘ on macOS, "Ctrl" elsewhere.
  | { mod: true }
  // The Shift modifier.
  | { shift: true };

export interface ShortcutHelpEntry {
  /** Ordered chips forming the key combo, e.g. [{mod:true},{label:"K"}]. */
  chips: ShortcutChip[];
  /** Human-readable description of what the shortcut does. */
  description: string;
}

export interface ShortcutHelpGroup {
  title: string;
  entries: ShortcutHelpEntry[];
}

function chipLabel(chip: ShortcutChip, mac: boolean): string {
  if ("mod" in chip) return mac ? "⌘" : "Ctrl";
  if ("shift" in chip) return mac ? "⇧" : "Shift";
  return chip.label;
}

// The name a screen reader says for one chip, in the interface language. The
// glyphs are for the eye: "⌘" and "⇧" have no name every screen reader knows,
// and at its default punctuation level a screen reader may say nothing at all
// for "?".
function chipSpoken(chip: ShortcutChip, mac: boolean): string {
  if ("mod" in chip) return mac ? tr("Command") : tr("Control");
  if ("shift" in chip) return tr("Shift");
  if (chip.label === "?") return tr("Question mark");
  if (chip.label === "#") return tr("Number sign");
  return chip.label;
}

// spokenShortcut is the whole combo as a screen reader should say it:
// "Control plus Shift plus O", "Comando más K". The overlay and the New menu's
// chord both read it.
export function spokenShortcut(chips: ShortcutChip[], mac: boolean): string {
  return chips.map((chip) => chipSpoken(chip, mac)).join(` ${tr("plus")} `);
}

export function KeyboardShortcutsOverlay({
  groups,
  onClose,
}: {
  groups: ShortcutHelpGroup[];
  onClose: () => void;
}) {
  const mac = isMacPlatform();
  const [filter, setFilter] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);

  // Focus-on-open (the filter input, so type-to-filter works immediately) and
  // close-on-Escape both come from DialogShell now — see that file. The panel
  // is also opaque there: over a dense transcript this overlay's rows used to
  // compete with the chat showing through it.

  const filtered = useMemo(() => {
    const q = filter.trim().toLowerCase();
    if (!q) return groups;
    return groups
      .map((group) => ({
        ...group,
        entries: group.entries.filter((entry) => {
          // The keys as shown and as said, so "ctrl", "control" and (in es)
          // "mayús" all find a row.
          const haystack = `${group.title} ${entry.description} ${entry.chips
            .map((c) => chipLabel(c, mac))
            .join(" ")} ${spokenShortcut(entry.chips, mac)}`.toLowerCase();
          return haystack.includes(q);
        }),
      }))
      .filter((group) => group.entries.length > 0);
  }, [filter, groups, mac]);

  return (
    <DialogShell
      label={tr("Keyboard shortcuts")}
      scrimLabel={tr("Close keyboard shortcuts")}
      onDismiss={onClose}
      align="top"
      className="flex max-h-[80vh] max-w-[34rem] flex-col overflow-hidden"
      initialFocusRef={inputRef}
      testId="shortcuts-overlay"
    >
      <div className="flex items-center justify-between gap-3 border-b border-[var(--color-border-strong)] px-4 py-3">
        <h2 className="text-[0.95rem] font-semibold text-[var(--color-text-primary)]">
          {tr("Keyboard shortcuts")}
        </h2>
        <CloseButton
          label={tr("Close keyboard shortcuts")}
          testId="shortcuts-close"
          onClick={onClose}
        />
      </div>
      <Input
        ref={inputRef}
        data-testid="shortcuts-filter"
        type="text"
        value={filter}
        onChange={(e) => setFilter(e.target.value)}
        placeholder={tr("Filter shortcuts…")}
        className="h-auto rounded-none border-x-0 border-t-0 border-b border-[var(--color-border-strong)] bg-transparent px-4 py-3 text-[0.9rem] focus-visible:shadow-none"
        aria-label={tr("Filter shortcuts")}
      />
      {/* The list is taller than its box on most screens, and nothing in it
          takes the focus: while it scrolls, the box itself is a Tab stop
          (ScrollRegion), so the arrow keys can scroll it. The ring is an
          inset outline: the panel clips anything drawn outside it, and an
          outline, unlike a box-shadow, still shows in forced colours.
          `relative` keeps the rows' screen-reader text (absolutely placed,
          sr-only) inside the box that scrolls; placed against the panel
          instead, it made the panel itself taller than its clipped height. */}
      <ScrollRegion
        axis="y"
        label={tr("Shortcut list")}
        testId="shortcuts-list"
        className="relative max-h-[55vh] overflow-y-auto px-4 py-2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-solid focus-visible:outline-[var(--color-accent)]"
      >
        {filtered.length === 0 ? (
          <div
            data-testid="shortcuts-empty"
            className="px-1 py-3 text-[0.85rem] text-[var(--color-text-muted)]"
          >
            {tr("No matching shortcuts.")}
          </div>
        ) : (
          filtered.map((group) => (
            <section key={group.title} className="py-2">
              <h3 className="mb-1.5 text-[0.7rem] font-semibold uppercase tracking-wide text-[var(--color-text-muted)]">
                {group.title}
              </h3>
              <ul className="flex flex-col gap-1">
                {group.entries.map((entry) => (
                  // Key by description + combo: two entries can share a
                  // description (e.g. Enter and ⌘Enter both "Send the
                  // message"), so the chips disambiguate and prevent a React
                  // key collision that would otherwise reuse a stale row when
                  // the inline filter re-renders the list.
                  <li
                    key={`${entry.description}|${entry.chips
                      .map((c) => chipLabel(c, mac))
                      .join("+")}`}
                    data-testid="shortcut-row"
                    className="flex items-center justify-between gap-4 py-1"
                  >
                    <span className="text-[0.85rem] text-[var(--color-text-secondary)]">
                      {entry.description}
                    </span>
                    <KbdGroup className="shrink-0">
                      {/* The combo is spoken as text. An aria-label would not
                          do: a <kbd> has no role, ARIA prohibits naming it
                          (axe aria-prohibited-attr) and most screen readers
                          ignore such a name, so with the chips hidden the
                          row named no keys at all. */}
                      <span className="sr-only">{spokenShortcut(entry.chips, mac)}</span>
                      {entry.chips.map((chip, idx) => (
                        <Kbd
                          key={idx}
                          aria-hidden="true"
                          className="min-w-[1.5rem] border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] text-[0.72rem] text-[var(--color-text-primary)]"
                        >
                          {chipLabel(chip, mac)}
                        </Kbd>
                      ))}
                    </KbdGroup>
                  </li>
                ))}
              </ul>
            </section>
          ))
        )}
      </ScrollRegion>
    </DialogShell>
  );
}
