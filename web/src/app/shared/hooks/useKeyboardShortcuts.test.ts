import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { renderHook, cleanup, act } from "@testing-library/react";
import { useLayoutEffect } from "react";
import {
  matchesShortcut,
  useKeyboardShortcuts,
  isMacPlatform,
  type KeyboardShortcut,
} from "./useKeyboardShortcuts";

// Force a deterministic platform for the modifier tests. navigator.platform is
// what isMacPlatform / platformModActive read; overriding it lets us assert both
// the Mac (⌘) and non-Mac (Ctrl) branches.
function setPlatform(value: string) {
  Object.defineProperty(window.navigator, "platform", {
    value,
    configurable: true,
  });
}

// Build a KeyboardEvent the way matchesShortcut expects, with a chosen target so
// the typing-suppression logic can be exercised.
function keyEvent(
  init: KeyboardEventInit & { key: string },
  target?: EventTarget,
): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { ...init, bubbles: true, cancelable: true });
  if (target) Object.defineProperty(event, "target", { value: target, configurable: true });
  return event;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("isMacPlatform", () => {
  it("detects macOS from navigator.platform", () => {
    setPlatform("MacIntel");
    expect(isMacPlatform()).toBe(true);
  });

  it("returns false on non-Apple platforms", () => {
    setPlatform("Win32");
    expect(isMacPlatform()).toBe(false);
  });
});

describe("matchesShortcut", () => {
  it("matches a bare key case-insensitively when no modifier is required", () => {
    setPlatform("Win32");
    const sc: KeyboardShortcut = { key: "?", handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "?" }), sc)).toBe(true);
    expect(matchesShortcut(keyEvent({ key: "k" }), sc)).toBe(false);
  });

  it("requires the platform modifier when mod:true — Ctrl off a Mac", () => {
    setPlatform("Win32");
    const sc: KeyboardShortcut = { key: "k", mod: true, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "k", ctrlKey: true }), sc)).toBe(true);
    // metaKey is NOT the platform mod off a Mac, so it must not match.
    expect(matchesShortcut(keyEvent({ key: "k", metaKey: true }), sc)).toBe(false);
    // No modifier at all → no match.
    expect(matchesShortcut(keyEvent({ key: "k" }), sc)).toBe(false);
  });

  it("requires the platform modifier when mod:true — Cmd on a Mac", () => {
    setPlatform("MacIntel");
    const sc: KeyboardShortcut = { key: "k", mod: true, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "k", metaKey: true }), sc)).toBe(true);
    // Ctrl is NOT the platform mod on a Mac.
    expect(matchesShortcut(keyEvent({ key: "k", ctrlKey: true }), sc)).toBe(false);
  });

  it("rejects a bare shortcut that arrives with the platform modifier held", () => {
    setPlatform("Win32");
    const sc: KeyboardShortcut = { key: "?", handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "?", ctrlKey: true }), sc)).toBe(false);
  });

  it("honors an explicit shift requirement", () => {
    setPlatform("Win32");
    const needsShift: KeyboardShortcut = { key: "n", mod: true, shift: true, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "n", ctrlKey: true, shiftKey: true }), needsShift)).toBe(true);
    expect(matchesShortcut(keyEvent({ key: "n", ctrlKey: true }), needsShift)).toBe(false);

    const forbidsShift: KeyboardShortcut = { key: "n", mod: true, shift: false, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "n", ctrlKey: true }), forbidsShift)).toBe(true);
    expect(matchesShortcut(keyEvent({ key: "n", ctrlKey: true, shiftKey: true }), forbidsShift)).toBe(false);
  });

  it("suppresses bare shortcuts while typing in a text field", () => {
    setPlatform("Win32");
    const input = document.createElement("input");
    const textarea = document.createElement("textarea");
    const sc: KeyboardShortcut = { key: "?", handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "?" }, input), sc)).toBe(false);
    expect(matchesShortcut(keyEvent({ key: "?" }, textarea), sc)).toBe(false);
  });

  it("still fires a modifier shortcut from inside an input only when allowInInput is set", () => {
    setPlatform("Win32");
    const input = document.createElement("input");
    const blocked: KeyboardShortcut = { key: "f", mod: true, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "f", ctrlKey: true }, input), blocked)).toBe(false);

    const allowed: KeyboardShortcut = { key: "k", mod: true, allowInInput: true, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "k", ctrlKey: true }, input), allowed)).toBe(true);
  });

  it("never matches a disabled shortcut", () => {
    setPlatform("Win32");
    const sc: KeyboardShortcut = { key: "?", enabled: false, handler: () => {} };
    expect(matchesShortcut(keyEvent({ key: "?" }), sc)).toBe(false);
  });

  it("declines to match (no preventDefault) when the `when` guard returns false", () => {
    setPlatform("Win32");
    // Models the Enter-to-open binding: only claim Enter when a non-interactive
    // element is focused, so a focused button keeps owning the key.
    const onlyOnBody: KeyboardShortcut = {
      key: "Enter",
      when: (e) => (e.target as HTMLElement)?.tagName !== "BUTTON",
      handler: () => {},
    };
    const button = document.createElement("button");
    expect(matchesShortcut(keyEvent({ key: "Enter" }, button), onlyOnBody)).toBe(false);
    expect(matchesShortcut(keyEvent({ key: "Enter" }, document.body), onlyOnBody)).toBe(true);
  });
});

describe("useKeyboardShortcuts", () => {
  beforeEach(() => setPlatform("Win32"));

  it("invokes the first matching handler and preventDefaults the event", () => {
    const handler = vi.fn();
    renderHook(() => useKeyboardShortcuts([{ key: "?", handler }]));

    const event = keyEvent({ key: "?" }, document.body);
    act(() => {
      window.dispatchEvent(event);
    });
    expect(handler).toHaveBeenCalledTimes(1);
    expect(event.defaultPrevented).toBe(true);
  });

  it("does not fire a bare shortcut dispatched from a focused input", () => {
    const handler = vi.fn();
    renderHook(() => useKeyboardShortcuts([{ key: "?", handler }]));

    const input = document.createElement("input");
    document.body.appendChild(input);
    act(() => {
      window.dispatchEvent(keyEvent({ key: "?" }, input));
    });
    expect(handler).not.toHaveBeenCalled();
    input.remove();
  });

  it("runs no shortcut for a key something nearer the focus has already used", () => {
    // What Radix does when Escape closes a menu, popover or panel, and what an
    // inline editor does when Escape cancels it: preventDefault, then the key
    // goes on to window. Chat's Escape shortcuts (close the sidebar, leave
    // dashboard view) must not close a second layer with it.
    const escape = vi.fn();
    const when = vi.fn(() => true);
    renderHook(() =>
      useKeyboardShortcuts([{ key: "Escape", allowInInput: true, when, handler: escape }]),
    );
    const layer = document.createElement("div");
    layer.setAttribute("role", "dialog");
    document.body.appendChild(layer);
    // A layer that used the key: it says so, and goes away.
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || !layer.isConnected) return;
      event.preventDefault();
      layer.remove();
    };
    document.addEventListener("keydown", closeOnEscape, true);
    try {
      act(() => {
        layer.dispatchEvent(keyEvent({ key: "Escape" }));
      });
      expect(escape).not.toHaveBeenCalled();
      expect(when).not.toHaveBeenCalled();
      // The next Escape, with no layer left to use it, is the shortcut's.
      act(() => {
        document.body.dispatchEvent(keyEvent({ key: "Escape" }));
      });
      expect(escape).toHaveBeenCalledTimes(1);
    } finally {
      document.removeEventListener("keydown", closeOnEscape, true);
      layer.remove();
    }
  });

  it("only fires the first matching shortcut when several would match", () => {
    const first = vi.fn();
    const second = vi.fn();
    renderHook(() =>
      useKeyboardShortcuts([
        { key: "k", mod: true, handler: first },
        { key: "k", mod: true, handler: second },
      ]),
    );
    act(() => {
      window.dispatchEvent(keyEvent({ key: "k", ctrlKey: true }, document.body));
    });
    expect(first).toHaveBeenCalledTimes(1);
    expect(second).not.toHaveBeenCalled();
  });

  it("reads the latest shortcut list without re-subscribing", () => {
    const a = vi.fn();
    const b = vi.fn();
    const { rerender } = renderHook(({ shortcuts }) => useKeyboardShortcuts(shortcuts), {
      initialProps: { shortcuts: [{ key: "?", handler: a }] as KeyboardShortcut[] },
    });
    rerender({ shortcuts: [{ key: "?", handler: b }] as KeyboardShortcut[] });
    act(() => {
      window.dispatchEvent(keyEvent({ key: "?" }, document.body));
    });
    expect(a).not.toHaveBeenCalled();
    expect(b).toHaveBeenCalledTimes(1);
  });

  it("a key pressed once a render has committed reads that render's list", () => {
    // A layout effect declared after the hook runs in the same commit, before
    // any passive effect: it stands for a key pressed between a non-urgent
    // render reaching the screen and its passive effects running. With the
    // list written in a passive effect, the key ran the PREVIOUS list — the
    // rail's j then walked a conversation list that was still empty (#2043
    // load-race flake).
    const seen: string[] = [];
    const { rerender } = renderHook(
      ({ value }) => {
        useKeyboardShortcuts([{ key: "?", handler: () => seen.push(value) }]);
        useLayoutEffect(() => {
          window.dispatchEvent(keyEvent({ key: "?" }, document.body));
        }, [value]);
      },
      { initialProps: { value: "first" } },
    );
    // (The mount commit's key is not asserted: the window listener itself is
    // attached after mount. The flake was an update, not a mount.)
    seen.length = 0;
    rerender({ value: "second" });
    expect(seen).toEqual(["second"]);
  });

  it("removes its listener on unmount", () => {
    const handler = vi.fn();
    const { unmount } = renderHook(() => useKeyboardShortcuts([{ key: "?", handler }]));
    unmount();
    act(() => {
      window.dispatchEvent(keyEvent({ key: "?" }, document.body));
    });
    expect(handler).not.toHaveBeenCalled();
  });
});

// A key used before it reaches the window runs no shortcut, so a control that
// uses a shortcut's key for itself takes it from the shortcut. cmdk's menus
// use Ctrl+N/P/J/K to move their highlight (its "vim bindings"), and
// Ctrl+K is search, from anywhere: each cmdk menu in the app turns them off.
describe("cmdk menus leave the shortcuts' keys alone", () => {
  const APP_DIR = join(import.meta.dirname ?? __dirname, "..", "..");
  function sources(dir: string): string[] {
    return readdirSync(dir).flatMap((name) => {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) return sources(path);
      return /\.tsx$/.test(name) && !/\.test\.tsx$/.test(name) ? [path] : [];
    });
  }

  // The opening tag from `start`: up to the first ">" outside braces (a
  // prop's arrow function has one inside).
  function openingTag(text: string, start: number): string {
    let depth = 0;
    for (let i = start; i < text.length; i++) {
      if (text[i] === "{") depth++;
      else if (text[i] === "}") depth--;
      else if (text[i] === ">" && depth === 0) return text.slice(start, i + 1);
    }
    return text.slice(start);
  }

  it("has every <Command> turn off cmdk's Ctrl+N/P/J/K", () => {
    const menus: string[] = [];
    const missing: string[] = [];
    for (const path of sources(APP_DIR)) {
      const text = readFileSync(path, "utf8");
      if (!/from "@\/components\/ui\/command"|from "cmdk"/.test(text)) continue;
      for (const match of text.matchAll(/<Command(?=[\s>])/g)) {
        const at = `${relative(APP_DIR, path)}:${text.slice(0, match.index).split("\n").length}`;
        menus.push(at);
        if (!/vimBindings=\{false\}/.test(openingTag(text, match.index))) missing.push(at);
      }
    }
    // The scan finds the Customize panel's two pickers, so it is reading the code.
    expect(menus.length).toBeGreaterThanOrEqual(2);
    expect(missing).toEqual([]);
  });
});
