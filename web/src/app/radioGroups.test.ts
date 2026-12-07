import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";

/**
 * Every role="radio" button has the keys of a radio group.
 *
 * role="radio" promises a screen reader user the radio-group keys: the group
 * is one Tab stop and the arrow keys move the choice. A button only gets them
 * from code, and most groups in the app had none (the Patrol Launchpad's
 * rhythm cards, a patrol's approval mode, a project's visibility and new
 * owner, a form's palette): a Tab stop per option and arrows that did
 * nothing. Upcoming runs had the one Tab stop but no keys, so only the
 * selected view could be reached at all. shared/ui/radioGroupKeys.ts is the
 * one implementation; this guard keeps every role="radio" on it. A native
 * <input type="radio"> group needs none of this and is not counted.
 */

const APP_DIR = join(import.meta.dirname ?? __dirname);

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

function count(code: string, needle: string): number {
  return code.split(needle).length - 1;
}

describe("radio groups", () => {
  it("every role=\"radio\" takes the shared radio-group keys and Tab stop", () => {
    const wrong: string[] = [];
    let radios = 0;
    for (const file of sources(APP_DIR)) {
      // Code only, not mentions in comments.
      const code = readFileSync(file, "utf8").replace(/\/\/.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
      const n = count(code, 'role="radio"');
      if (n === 0) continue;
      radios += n;
      const name = relative(APP_DIR, file).split("\\").join("/");
      const keys = count(code, "onKeyDown={onRadioGroupKeyDown}");
      if (keys !== n) wrong.push(`${name}: ${n} role="radio", ${keys} onKeyDown={onRadioGroupKeyDown}`);
      const tabStops = count(code, "radioTabIndex(");
      if (tabStops < n) wrong.push(`${name}: ${n} role="radio", ${tabStops} radioTabIndex( (a radio without one is its own Tab stop)`);
    }
    // The scan found the groups it is about.
    expect(radios).toBeGreaterThanOrEqual(10);
    expect(wrong, wrong.join("\n")).toEqual([]);
  });
});
