import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { afterEach, describe, expect, it } from "vitest";
import { escapeUsed, passEscapeToFocusedLayer } from "./escapeLayers";

function escape(): KeyboardEvent {
  return new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
}

function mount(html: string): void {
  document.body.innerHTML = html;
}

afterEach(() => {
  document.body.innerHTML = "";
});

describe("passEscapeToFocusedLayer", () => {
  it("passes the key on to a menu or dialog outside the panel that holds the focus, and keeps the panel open", () => {
    for (const role of ["menu", "dialog", "alertdialog", "listbox"]) {
      mount(`<div id="panel" role="dialog"><button>Done</button></div><div role="${role}"><button id="in">x</button></div>`);
      document.getElementById("in")!.focus();
      const e = escape();
      expect(passEscapeToFocusedLayer(e, document.getElementById("panel"))).toBe(true);
      // Radix keeps the panel open for a default-prevented Escape.
      expect(e.defaultPrevented).toBe(true);
      // The layer with the focus still takes it.
      expect(escapeUsed(e)).toBe(false);
    }
  });

  it("passes it on to a control outside the panel whose popup is open", () => {
    mount(`<div id="panel" role="dialog"></div><button id="pill" aria-haspopup="dialog" aria-expanded="true">Shared</button>`);
    document.getElementById("pill")!.focus();
    const e = escape();
    expect(passEscapeToFocusedLayer(e, document.getElementById("panel"))).toBe(true);
    expect(escapeUsed(e)).toBe(false);
  });

  it("leaves the key to the panel when the focus is in it, on the page beside it, or on an open disclosure", () => {
    const cases = [
      // In the panel.
      `<div id="panel" role="dialog"><button id="in">Done</button></div>`,
      // In the sidebar beside it: no layer of its own.
      `<div id="panel" role="dialog"></div><aside><button id="in">Revenue board</button></aside>`,
      // A section that is open, with no popup.
      `<div id="panel" role="dialog"></div><button id="in" aria-expanded="true" aria-controls="x">Pinned</button><ul id="x"></ul>`,
    ];
    for (const html of cases) {
      mount(html);
      document.getElementById("in")!.focus();
      const e = escape();
      expect(passEscapeToFocusedLayer(e, document.getElementById("panel"))).toBe(false);
      expect(e.defaultPrevented).toBe(false);
    }
  });
});

describe("escapeUsed", () => {
  it("is true for a key used by anything else, and false for one not used", () => {
    const used = escape();
    used.preventDefault();
    expect(escapeUsed(used)).toBe(true);
    expect(escapeUsed(escape())).toBe(false);
  });
});

// A Radix layer that stays open while the focus goes elsewhere hears Escape
// before a menu or dialog opened on top of it (Radix listens on the document,
// capture phase), so it must pass that Escape on. This finds each one by the
// props that keep it open (a non-modal one, or one that refuses to close on
// an outside interaction) and fails until it uses passEscapeToFocusedLayer.
// A pointer-only refusal (onPointerDownOutside: the chart tooltip) still
// closes when the focus leaves, so a layer cannot open over it with the
// focus.
describe("every Radix layer that stays open beside the page passes Escape on", () => {
  const APP_DIR = join(import.meta.dirname ?? __dirname, "..", "..");
  const STAYS_OPEN = /modal=\{false\}|onInteractOutside=|onFocusOutside=/;

  function sources(dir: string): string[] {
    return readdirSync(dir).flatMap((name) => {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) return sources(path);
      return /\.tsx$/.test(name) && !/\.test\.tsx$/.test(name) ? [path] : [];
    });
  }

  it("finds the Customize panel, so the scan is reading the code", () => {
    const found = sources(APP_DIR).filter((p) => STAYS_OPEN.test(readFileSync(p, "utf8")));
    expect(found.map((p) => relative(APP_DIR, p))).toContain("shared/sidebar/SidebarCustomizer.tsx");
  });

  it("has each one use passEscapeToFocusedLayer", () => {
    const missing = sources(APP_DIR)
      .filter((p) => {
        const text = readFileSync(p, "utf8");
        return STAYS_OPEN.test(text) && !text.includes("onEscapeKeyDown={(e) => passEscapeToFocusedLayer(");
      })
      .map((p) => relative(APP_DIR, p));
    expect(missing).toEqual([]);
  });
});
