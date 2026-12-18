import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";
import { renderHook } from "@testing-library/react";
import { escapeLeftOver, escapeUsed, passEscapeOn, useCloseOnLeftOverEscape } from "./escapeLayers";
import { jsxOpeningTags, propValue } from "@/test/jsxTags";

function escape(): KeyboardEvent {
  return new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
}

function mount(html: string): void {
  document.body.innerHTML = html;
}

afterEach(() => {
  document.body.innerHTML = "";
});

describe("passEscapeOn", () => {
  it("with the focus outside the panel, keeps the panel open and passes the key on to whatever has the focus", () => {
    // A menu, a rename field, a row, a list that is part of the page: all
    // the same to the panel. What has the focus decides.
    for (const outside of [
      `<div role="menu"><button id="in">Rename</button></div>`,
      `<input id="in" aria-label="Rename Revenue board">`,
      `<aside><button id="in">Revenue board</button></aside>`,
      `<div role="listbox"><div id="in" role="option" tabindex="0">Monday</div></div>`,
    ]) {
      mount(`<div id="panel" role="dialog"><button>Done</button></div>${outside}`);
      document.getElementById("in")!.focus();
      const e = escape();
      expect(passEscapeOn(e, document.getElementById("panel"))).toBe(true);
      // Radix keeps the panel open for a default-prevented Escape.
      expect(e.defaultPrevented).toBe(true);
      expect(escapeUsed(e)).toBe(false);
      expect(escapeLeftOver(e)).toBe(true);
    }
  });

  it("with the focus on nothing, passes it on too: nothing takes it, and the panel closes", () => {
    mount(`<div id="panel" role="dialog"></div>`);
    const e = escape();
    expect(passEscapeOn(e, document.getElementById("panel"))).toBe(true);
    expect(escapeLeftOver(e)).toBe(true);
  });

  it("leaves the key to the panel when the focus is in it", () => {
    mount(`<div id="panel" role="dialog"><button id="in">Done</button></div>`);
    document.getElementById("in")!.focus();
    const e = escape();
    expect(passEscapeOn(e, document.getElementById("panel"))).toBe(false);
    expect(e.defaultPrevented).toBe(false);
    expect(escapeLeftOver(e)).toBe(false);
  });

  it("counts the key taken by whatever then marks it used or stops it", () => {
    for (const take of ["preventDefault", "stopPropagation", "stopImmediatePropagation"] as const) {
      mount(`<div id="panel" role="dialog"></div><input id="in">`);
      document.getElementById("in")!.focus();
      const e = escape();
      passEscapeOn(e, document.getElementById("panel"));
      e[take]();
      expect(escapeUsed(e)).toBe(true);
      expect(escapeLeftOver(e)).toBe(false);
    }
  });

  it("sees a key taken by a listener as it is dispatched", () => {
    mount(`<div id="panel" role="dialog"></div><input id="in">`);
    const field = document.getElementById("in")!;
    field.focus();
    const panel = document.getElementById("panel");
    const pass = (e: KeyboardEvent) => passEscapeOn(e, panel);
    const take = (e: KeyboardEvent) => e.preventDefault();
    let leftOver: boolean | null = null;
    const last = (e: KeyboardEvent) => {
      leftOver = escapeLeftOver(e);
    };
    document.addEventListener("keydown", pass, true);
    field.addEventListener("keydown", take);
    window.addEventListener("keydown", last);
    try {
      field.dispatchEvent(escape());
      expect(leftOver).toBe(false);
      field.removeEventListener("keydown", take);
      field.dispatchEvent(escape());
      expect(leftOver).toBe(true);
    } finally {
      document.removeEventListener("keydown", pass, true);
      window.removeEventListener("keydown", last);
    }
  });
});

describe("two layers that pass the same key on", () => {
  it("share one pass: what takes it takes it from both", () => {
    mount(`<div id="panel" role="dialog"></div><div id="mode"></div><input id="in">`);
    document.getElementById("in")!.focus();
    const e = escape();
    expect(passEscapeOn(e, document.getElementById("panel"))).toBe(true);
    expect(passEscapeOn(e, document.getElementById("mode"))).toBe(true);
    expect(escapeLeftOver(e)).toBe(true);
    e.preventDefault();
    expect(escapeLeftOver(e)).toBe(false);
    // Taken: one passing it after that has nothing to pass.
    expect(passEscapeOn(e, document.getElementById("mode"))).toBe(false);
  });

  it("close one at a time: the first to close on a key nothing took takes it", () => {
    mount(`<div id="panel" role="dialog"></div><div id="mode"></div><input id="in">`);
    const field = document.getElementById("in")!;
    field.focus();
    const closePanel = vi.fn();
    const closeMode = vi.fn();
    const panel = renderHook(() => useCloseOnLeftOverEscape(true, closePanel));
    const mode = renderHook(() => useCloseOnLeftOverEscape(true, closeMode));
    const pass = (e: KeyboardEvent) => {
      passEscapeOn(e, document.getElementById("panel"));
      passEscapeOn(e, document.getElementById("mode"));
    };
    document.addEventListener("keydown", pass, true);
    try {
      field.dispatchEvent(escape());
      expect(closePanel).toHaveBeenCalledTimes(1);
      expect(closeMode).not.toHaveBeenCalled();
    } finally {
      document.removeEventListener("keydown", pass, true);
      panel.unmount();
      mode.unmount();
    }
  });
});

describe("escapeUsed", () => {
  it("is defaultPrevented for a key nobody passed on", () => {
    const used = escape();
    used.preventDefault();
    expect(escapeUsed(used)).toBe(true);
    expect(escapeUsed(escape())).toBe(false);
  });
});

// A Radix layer that stays open while the focus goes elsewhere hears Escape
// before whatever has the focus (Radix listens on the document, capture
// phase), so it must pass that Escape on. This finds each one, per element,
// by the prop that keeps it open (an onInteractOutside or onFocusOutside that
// calls preventDefault, or one handed in from elsewhere, which this cannot
// read) and fails until that element passes Escape on. A pointer-only
// refusal (onPointerDownOutside: the chart tooltip) still closes when the
// focus leaves, and a non-modal layer (modal={false}) alone does too, so
// nothing can hold the focus outside either of them while it is open.
describe("every Radix layer that stays open beside the page passes Escape on", () => {
  const SRC = join(import.meta.dirname ?? __dirname, "..", "..", "..");
  const ROOTS = [join(SRC, "app"), join(SRC, "components")];

  function sources(dir: string): string[] {
    return readdirSync(dir).flatMap((name) => {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) return sources(path);
      return /\.tsx$/.test(name) && !/\.test\.tsx$/.test(name) ? [path] : [];
    });
  }

  function staysOpen(tag: string): boolean {
    return ["onInteractOutside", "onFocusOutside"].some((prop) => {
      const value = propValue(tag, prop);
      if (value === null) return false;
      // An inline handler shows whether it refuses; a handler named here
      // and written elsewhere is counted as one that does.
      const inline = /=>|\bfunction\b/.test(value);
      return !inline || /\.preventDefault\(/.test(value);
    });
  }

  function passesOn(tag: string): boolean {
    const value = propValue(tag, "onEscapeKeyDown");
    return value !== null && /\bpassEscapeOn\(/.test(value);
  }

  function layers() {
    return ROOTS.flatMap(sources).flatMap((path) =>
      jsxOpeningTags(readFileSync(path, "utf8"))
        .filter((t) => staysOpen(t.text))
        .map((t) => ({ at: `${relative(SRC, path)}:${t.line}`, passes: passesOn(t.text) })),
    );
  }

  it("finds the Customize panel, so the scan is reading the code", () => {
    expect(layers().map((l) => l.at.replace(/:\d+$/, ""))).toContain("app/shared/sidebar/SidebarCustomizer.tsx");
  });

  it("has each one pass Escape on (passEscapeOn in its onEscapeKeyDown)", () => {
    expect(layers().filter((l) => !l.passes).map((l) => l.at)).toEqual([]);
  });

  it("reads each layer's own props, whatever its handlers' parameters are called", () => {
    const tags = jsxOpeningTags(
      [
        `<SheetContent className="[&>svg]:size-4" onInteractOutside={(event) => { event.preventDefault(); }} />`,
        `<PopoverContent onFocusOutside={keepOpen} />`,
        `<PopoverContent onFocusOutside={(ev) => ev.preventDefault()} onEscapeKeyDown={(ev) => passEscapeOn(ev, ref.current)} />`,
        `<TooltipContent onPointerDownOutside={(e) => e.preventDefault()} />`,
        `<Sheet modal={false} />`,
        `<DialogContent onInteractOutside={(e) => { if (busy) return; }} />`,
      ].join("\n"),
    );
    expect(tags.map((t) => [t.line, staysOpen(t.text), passesOn(t.text)])).toEqual([
      [1, true, false],
      [2, true, false],
      [3, true, true],
      [4, false, false],
      [5, false, false],
      [6, false, false],
    ]);
  });
});
