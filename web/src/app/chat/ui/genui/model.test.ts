import { describe, expect, it } from "vitest";
import {
  buildSubmissionMessage,
  checkField,
  MAX_LIST_ITEMS,
  MAX_REPEATER_ITEMS,
  MAX_CHOICE_ITEMS,
  collect,
  initialValues,
  normalizeValues,
  parseListText,
  scanListText,
  MAX_LIST_TEXT,
  isCalendarDate,
  isWebUrl,
  parseCardSpec,
  parseSubmissionMessage,
  isStoredCopyOf,
  passwordFieldIds,
  storedFormKey,
  UI_SUBMISSION_PREFIX,
  type CardSpec,
  type Component,
} from "./model";
import { loadFixture } from "./fixtures";

const spec: CardSpec = {
  title: "T",
  components: [
    { type: "text_input", id: "name", required: true },
    { type: "toggle", id: "advanced" },
    { type: "number", id: "budget", visible_if: "advanced", required: true, min: 10 },
    {
      type: "tabs",
      tabs: [{ label: "A", children: [{ type: "multi_select", id: "tags", options: ["x", "y"], value: ["x"] }] }],
    },
    {
      type: "repeater",
      id: "lines",
      min_items: 1,
      value: [{ channel: "CTV", cpm: 3 }],
      fields: [
        { type: "choice", id: "channel", options: ["Display", "CTV"], required: true },
        { type: "number", id: "cpm" },
        { type: "list_input", id: "domains", visible_if: "channel != 'CTV'" },
      ],
    },
  ],
  actions: [{ id: "go", label: "Go" }],
};

describe("initialValues", () => {
  it("seeds every input, including through tabs, with its default", () => {
    const v = initialValues(spec);
    expect(v).toEqual({
      name: "",
      advanced: false,
      budget: null,
      tags: ["x"],
      lines: [{ channel: "CTV", cpm: 3, domains: [] }],
    });
  });

  it("starts a repeater at min_items (at least one) when it has no value", () => {
    const v = initialValues({
      title: "x",
      components: [{ type: "repeater", id: "r", min_items: 2, fields: [{ type: "toggle", id: "t" }] }],
    });
    expect(v.r).toEqual([{ t: false }, { t: false }]);
  });
});

describe("collect", () => {
  it("submits only visible inputs and reports errors by path", () => {
    const { values, errors } = collect(spec, initialValues(spec));
    // budget is hidden (advanced off) → neither submitted nor required.
    expect(values).toEqual({ name: "", advanced: false, tags: ["x"], lines: [{ channel: "CTV", cpm: 3 }] });
    expect(errors).toEqual({ name: "Required" });
  });

  it("validates a field once it becomes visible, and repeater fields by item path", () => {
    const v = initialValues(spec);
    v.advanced = true;
    v.budget = 5;
    v.lines = [{ channel: "", cpm: null, domains: [] }];
    const { values, errors } = collect(spec, v);
    expect(errors).toEqual({ name: "Required", budget: "Must be at least 10", "lines[0].channel": "Required" });
    expect(values.lines).toEqual([{ channel: "", cpm: null, domains: [] }]);
  });
});

describe("submission message", () => {
  it("round-trips through the transcript format", () => {
    const msg = buildSubmissionMessage("call_9", "create", { a: 1, b: ["x"], c: { include: [], exclude: ["z"] } });
    expect(msg.startsWith(`${UI_SUBMISSION_PREFIX} card=call_9 action=create\n`)).toBe(true);
    expect(parseSubmissionMessage(msg)).toEqual({
      cardId: "call_9",
      actionId: "create",
      values: { a: 1, b: ["x"], c: { include: [], exclude: ["z"] } },
    });
  });

  it("survives the composer's trim", () => {
    const msg = buildSubmissionMessage("c", "a", { s: "  spaced  " });
    expect(parseSubmissionMessage(msg.trim())?.values).toEqual({ s: "  spaced  " });
  });

  it("ignores ordinary messages and malformed ones", () => {
    expect(parseSubmissionMessage("hello")).toBeNull();
    expect(parseSubmissionMessage("[UI submission] card=x action=y\n```json\nnot json\n```")).toBeNull();
    expect(parseSubmissionMessage("[UI submission] card=x action=y\n```json\n[1]\n```")).toBeNull();
  });
});

describe("parseCardSpec", () => {
  it("rejects non-specs and drops junk components", () => {
    expect(parseCardSpec("nope")).toBeNull();
    expect(parseCardSpec("[]")).toBeNull();
    expect(parseCardSpec('{"title":1,"components":[]}')).toBeNull();
    const s = parseCardSpec('{"title":"t","components":[{"type":"text","text":"a"}, 3, null, {"no":"type"}]}');
    expect(s?.components).toEqual([{ type: "text", text: "a" }]);
  });
});

describe("list_input protocol cap", () => {
  it("applies even when the card sets no max_items, and max_items cannot raise it", () => {
    const big = Array.from({ length: MAX_LIST_ITEMS + 1 }, (_, i) => `d${i}.com`);
    expect(checkField({ type: "list_input", id: "l" }, big)).toContain("At most");
    expect(checkField({ type: "list_input", id: "l", max_items: MAX_LIST_ITEMS * 2 }, big)).toContain("At most");
    expect(checkField({ type: "list_input", id: "l" }, big.slice(0, MAX_LIST_ITEMS))).toBe("");
  });
});

describe("normalizeValues", () => {
  it("drops saved values the inputs could not have produced", () => {
    const s: CardSpec = {
      title: "N",
      components: [
        { type: "select", id: "region", options: ["US", "CA"] },
        { type: "multi_select", id: "tags", options: ["a", "b"] },
        { type: "date", id: "day" },
        { type: "include_exclude", id: "geo", options: ["US", "CA"] },
        { type: "table", id: "row", select: "single", row_key: "id", columns: [{ key: "id" }], rows: [{ id: "r1" }] },
      ],
    };
    const v = normalizeValues(s, {
      region: "MX",
      tags: ["a", "zzz", "a"],
      day: "next tuesday",
      geo: { include: ["US", "MX"], exclude: ["US", "CA"] },
      row: "r9",
      unknown: 1,
    });
    expect(v).toEqual({ region: "", tags: ["a"], day: "", geo: { include: ["US"], exclude: ["CA"] }, row: "" });
  });
});

describe("isCalendarDate", () => {
  it("accepts real dates only", () => {
    expect(isCalendarDate("2026-02-28")).toBe(true);
    expect(isCalendarDate("2028-02-29")).toBe(true);
    expect(isCalendarDate("2026-02-31")).toBe(false);
    expect(isCalendarDate("2026-99-99")).toBe(false);
    expect(isCalendarDate("26-1-1")).toBe(false);
  });
});

describe("list_input defaults", () => {
  it("are trimmed, blank-free and deduped like typed text", () => {
    const s: CardSpec = { title: "L", components: [{ type: "list_input", id: "d" }, { type: "list_input", id: "k", dedupe: false }] };
    expect(normalizeValues(s, { d: [" a.com", "a.com", "", "b.com "], k: ["x", "x"] })).toEqual({ d: ["a.com", "b.com"], k: ["x", "x"] });
  });
});

describe("url inputs", () => {
  it("need a real http(s) URL with a host", () => {
    expect(isWebUrl("https://example.com/x")).toBe(true);
    expect(isWebUrl("https://?")).toBe(false);
    expect(isWebUrl("https://#")).toBe(false);
    expect(isWebUrl("ftp://example.com")).toBe(false);
    expect(checkField({ type: "text_input", id: "u", format: "url" }, "https://?")).toContain("URL");
  });
});

describe("parseCardSpec cache", () => {
  it("parses a given input once and returns the same spec", () => {
    const input = JSON.stringify({ title: "c", components: [{ type: "text", text: "x" }] });
    expect(parseCardSpec(input)).toBe(parseCardSpec(input));
  });
});

describe("email format", () => {
  const email = { type: "text_input", id: "e", format: "email" } as const;
  it("rejects what the browser's email control rejects", () => {
    for (const bad of ["a@.com", "a@b..com", "a@-b.com", "a b@c.com", "a@b"]) {
      expect(checkField(email, bad)).toBe("Enter an email address");
    }
  });
  it("accepts ordinary addresses", () => {
    for (const ok of ["a@b.com", "first.last+tag@sub.example.co.uk", " a@b.io "]) {
      expect(checkField(email, ok)).toBe("");
    }
  });
});

describe("calendar dates", () => {
  it("accepts years below 100, which Date.UTC would remap", () => {
    expect(isCalendarDate("0001-01-01")).toBe(true);
    expect(isCalendarDate("0099-12-31")).toBe(true);
    expect(isCalendarDate("0099-02-30")).toBe(false);
    // An HTML date input has no year 0.
    expect(isCalendarDate("0000-01-01")).toBe(false);
    expect(isCalendarDate("2024-02-29")).toBe(true);
    expect(isCalendarDate("2023-02-29")).toBe(false);
  });
});


describe("restored repeater values", () => {
  it("are capped at the protocol limit", () => {
    const spec = parseCardSpec(JSON.stringify({
      title: "R",
      components: [{ type: "repeater", id: "lines", fields: [{ type: "number", id: "n" }] }],
      actions: [{ id: "go", label: "Go" }],
    }));
    const restored = normalizeValues(spec!, { lines: Array.from({ length: 5000 }, () => ({})) });
    expect((restored.lines as unknown[]).length).toBe(MAX_REPEATER_ITEMS);
  });

  it("are capped at the repeater's own max_items", () => {
    const spec = parseCardSpec(JSON.stringify({
      title: "R",
      components: [{ type: "repeater", id: "lines", max_items: 1, fields: [{ type: "number", id: "n" }] }],
      actions: [{ id: "go", label: "Go" }],
    }));
    const restored = normalizeValues(spec!, { lines: Array.from({ length: 200 }, () => ({})) });
    expect((restored.lines as unknown[]).length).toBe(1);
  });

  it("count each choice option against the row budget", () => {
    const spec = parseCardSpec(JSON.stringify({
      title: "R",
      components: [{
        type: "repeater",
        id: "lines",
        fields: [{ type: "choice", id: "c", options: Array.from({ length: 99 }, (_, i) => `o${i}`) }],
      }],
      actions: [{ id: "go", label: "Go" }],
    }));
    // 100 rows an item (the choice and its 99 options).
    const restored = normalizeValues(spec!, { lines: Array.from({ length: 200 }, () => ({})) });
    expect((restored.lines as unknown[]).length).toBe(20);
  });
});

describe("restored list values", () => {
  it("are scanned like a paste: one entry past the cap, never the whole answer", () => {
    const spec = parseCardSpec(JSON.stringify({
      title: "L",
      components: [{ type: "list_input", id: "l" }],
      actions: [{ id: "go", label: "Go" }],
    }));
    const restored = normalizeValues(spec!, { l: [Array.from({ length: 30000 }, (_, i) => `x${i}`).join("\n")] });
    expect((restored.l as string[]).length).toBe(MAX_LIST_ITEMS + 1);
  });
});

describe("pasted list text", () => {
  it("keeps one entry past the cap, not the whole paste", () => {
    const text = Array.from({ length: 30000 }, (_, i) => `l${i}`).join("\n");
    expect(parseListText(text, true)).toHaveLength(MAX_LIST_ITEMS + 1);
  });

  it("reports where it stopped so the field keeps only that prefix", () => {
    const text = Array.from({ length: 30000 }, (_, i) => `l${i}`).join("\n");
    const { items, end } = scanListText(text, true);
    expect(items).toHaveLength(MAX_LIST_ITEMS + 1);
    expect(parseListText(text.slice(0, end), true)).toEqual(items);
    expect(end).toBeLessThan(text.length);
    expect(scanListText("a\r\n\nb", true)).toEqual({ items: ["a", "b"], end: 5 });
    expect(scanListText("x".repeat(MAX_LIST_TEXT + 10), true).end).toBe(MAX_LIST_TEXT);
  });
});

describe("restored repeater items across the card", () => {
  it("share the card-wide row budget", () => {
    const components = Array.from({ length: 100 }, (_, i) => ({
      type: "repeater",
      id: `r${i}`,
      label: "R",
      max_items: 200,
      fields: [{ type: "divider" }],
    }));
    const spec = parseCardSpec(JSON.stringify({ title: "R", components, actions: [{ id: "go", label: "Go" }] }))!;
    const saved = Object.fromEntries(components.map((c) => [c.id, Array.from({ length: 200 }, () => ({}))]));
    const restored = normalizeValues(spec, saved);
    const total = components.reduce((n, c) => n + (restored[c.id] as unknown[]).length, 0);
    expect(total).toBe(2000);
  });

  it("leave room for the repeaters kept at their defaults", () => {
    const components = Array.from({ length: 100 }, (_, i) => ({
      type: "repeater",
      id: `r${i}`,
      label: "R",
      max_items: 200,
      min_items: 20,
      fields: [{ type: "divider" }],
    }));
    const spec = parseCardSpec(JSON.stringify({ title: "R", components, actions: [{ id: "go", label: "Go" }] }))!;
    const saved = Object.fromEntries(components.slice(0, 10).map((c) => [c.id, Array.from({ length: 200 }, () => ({}))]));
    const restored = normalizeValues(spec, saved);
    const total = components.reduce((n, c) => n + (restored[c.id] as unknown[]).length, 0);
    expect(total).toBe(2000);
    expect((restored.r99 as unknown[]).length).toBe(20);
  });

  it("copy at most the list cap of field defaults", () => {
    const lines = Array.from({ length: 20000 }, (_, i) => `l${i}`);
    const spec = parseCardSpec(
      JSON.stringify({
        title: "R",
        components: [{ type: "repeater", id: "r", label: "R", max_items: 200, fields: [{ type: "list_input", id: "l", label: "L", value: lines }] }],
        actions: [{ id: "go", label: "Go" }],
      }),
    )!;
    const restored = normalizeValues(spec, { r: Array.from({ length: 200 }, () => ({})) });
    expect((restored.r as unknown[]).length).toBe(1);
  });

  it("count a disabled repeater's own items", () => {
    const dividers = (n: number) => Array.from({ length: n }, () => ({ type: "divider" }));
    const card = (lockedFields: number) =>
      parseCardSpec(
        JSON.stringify({
          title: "R",
          components: [
            { type: "repeater", id: "d", label: "D", disabled: true, value: Array.from({ length: 200 }, () => ({})), fields: dividers(lockedFields) },
            { type: "repeater", id: "r", label: "R", max_items: 200, fields: dividers(1) },
          ],
          actions: [{ id: "go", label: "Go" }],
        }),
      )!;
    const saved = { d: [], r: Array.from({ length: 200 }, () => ({})) };
    // The disabled repeater keeps its 200 items: 200 × 9 = 1,800 rows leaves 200.
    const nine = normalizeValues(card(9), saved);
    expect((nine.d as unknown[]).length).toBe(200);
    expect((nine.r as unknown[]).length).toBe(200);
    // 200 × 10 = 2,000 rows leaves none.
    expect((normalizeValues(card(10), saved).r as unknown[]).length).toBe(0);
  });

  it("leave room for the card's table rows", () => {
    const rows = Array.from({ length: 1900 }, (_, i) => ({ k: String(i) }));
    const reps = Array.from({ length: 10 }, (_, i) => ({ type: "repeater", id: `r${i}`, label: "R", max_items: 200, fields: [{ type: "divider" }] }));
    const spec = parseCardSpec(
      JSON.stringify({ title: "R", components: [{ type: "table", columns: [{ key: "k" }], rows }, ...reps], actions: [{ id: "go", label: "Go" }] }),
    )!;
    const saved = Object.fromEntries(reps.map((c) => [c.id, Array.from({ length: 200 }, () => ({}))]));
    const restored = normalizeValues(spec, saved);
    expect(reps.reduce((n, c) => n + (restored[c.id] as unknown[]).length, 0)).toBe(100);
  });
});

describe("restored values the user could not fix", () => {
  const card = (components: unknown[]) =>
    parseCardSpec(JSON.stringify({ title: "R", components, actions: [{ id: "go", label: "Go" }] }))!;

  it("a disabled input keeps the card default", () => {
    const spec = card([{ type: "number", id: "n", label: "N", disabled: true, min: 0, max: 10, value: 5 }]);
    expect(normalizeValues(spec, { n: 100 }).n).toBe(5);
  });

  it("a slider keeps only a value its range control can hold", () => {
    const spec = card([{ type: "slider", id: "s", label: "S", min: 0, max: 10, value: 3 }]);
    expect(normalizeValues(spec, { s: 100 }).s).toBe(3);
    expect(normalizeValues(spec, { s: 7 }).s).toBe(7);
  });

  it("a disabled field in a restored repeater item falls back to the field default", () => {
    const spec = card([
      {
        type: "repeater",
        id: "r",
        label: "R",
        fields: [
          { type: "toggle", id: "ok", label: "OK", required: true, disabled: true, value: true },
          { type: "number", id: "q", label: "Q", disabled: true, min: 0, max: 10, value: 1 },
          { type: "text_input", id: "t", label: "T" },
        ],
      },
    ]);
    const items = normalizeValues(spec, { r: [{ ok: false, q: 50, t: "a" }, { ok: true, q: 7, t: "b" }] }).r as Record<string, unknown>[];
    expect(items).toEqual([
      { ok: true, q: 1, t: "a" },
      { ok: true, q: 1, t: "b" },
    ]);
  });

  it("a disabled field in a restored repeater item keeps only values the card put there", () => {
    const spec = card([
      {
        type: "repeater",
        id: "r",
        label: "R",
        value: [{ q: 3 }, { q: 4 }],
        fields: [
          { type: "number", id: "q", label: "Q", disabled: true, value: 5 },
          { type: "text_input", id: "t", label: "T" },
        ],
      },
    ]);
    const items = normalizeValues(spec, { r: [{ q: 4, t: "a" }, { q: 6, t: "b" }, { q: 5, t: "c" }] }).r as Record<string, unknown>[];
    expect(items.map((it) => it.q)).toEqual([4, 5, 5]);
  });
});

describe("disabled defaults (shared with internal/genui TestDisabledDefaultsFixture)", () => {
  type DCase = { name: string; component: Record<string, unknown>; valid: boolean };
  const { cases } = loadFixture<{ cases: DCase[] }>("disabled_defaults.json");
  for (const c of cases) {
    it(c.name, () => {
      const comp = { ...c.component, disabled: true } as unknown as Component;
      const spec = { title: "x", components: [comp], actions: [{ id: "go", label: "Go" }] } as unknown as CardSpec;
      const values = normalizeValues(spec, null);
      expect(checkField(comp, values[String(comp.id)]) === "").toBe(c.valid);
    });
  }
});

describe("restored chip collections", () => {
  it("are capped at the protocol limit, quickly", () => {
    const many = Array.from({ length: 30000 }, (_, i) => `v${i}`);
    const spec = {
      title: "x",
      components: [
        { type: "multi_select", id: "m", allow_custom: true },
        { type: "include_exclude", id: "ie", allow_custom: true },
      ],
    } as unknown as CardSpec;
    const t0 = performance.now();
    const v = normalizeValues(spec, { m: many, ie: { include: many, exclude: many.slice(0, 15000).map((x) => x + "x") } });
    expect(performance.now() - t0).toBeLessThan(1000);
    expect((v.m as string[]).length).toBe(MAX_CHOICE_ITEMS);
    const ie = v.ie as { include: string[]; exclude: string[] };
    expect(ie.include.length + ie.exclude.length).toBe(MAX_CHOICE_ITEMS);
  });
});

describe("Autonomous auto_submit spec field and auto=1 submission marker", () => {
  it("parses optional auto_submit boolean on CardSpec", () => {
    const enabled = parseCardSpec(
      JSON.stringify({
        title: "Prefilled",
        auto_submit: true,
        components: [{ type: "text_input", id: "name", label: "Name", value: "A" }],
        actions: [{ id: "go", label: "Submit" }],
      }),
    );
    expect(enabled?.auto_submit).toBe(true);

    const disabled = parseCardSpec(
      JSON.stringify({
        title: "OptOut",
        auto_submit: false,
        components: [{ type: "text_input", id: "name", label: "Name", value: "A" }],
        actions: [{ id: "go", label: "Submit" }],
      }),
    );
    expect(disabled?.auto_submit).toBe(false);
  });

  it("parses auto=1 on server auto-submitted messages and leaves manual submissions unmarked", () => {
    const autoMsg = '[UI submission] card=call_1 action=clone auto=1\n```json\n{"deal":"d1"}\n```';
    const parsedAuto = parseSubmissionMessage(autoMsg);
    expect(parsedAuto).toEqual({
      cardId: "call_1",
      actionId: "clone",
      values: { deal: "d1" },
      autoSubmitted: true,
    });

    const manualMsg = '[UI submission] card=call_2 action=clone\n```json\n{"deal":"d2"}\n```';
    const parsedManual = parseSubmissionMessage(manualMsg);
    expect(parsedManual).toEqual({
      cardId: "call_2",
      actionId: "clone",
      values: { deal: "d2" },
    });
    expect(parsedManual?.autoSubmitted).toBeUndefined();
  });
});

// The server stores a card answer with its password fields vaulted
// ("$secret:<field>") and its JSON re-encoded (vaultUISubmissionSecrets).
describe("isStoredCopyOf", () => {
  const sent = buildSubmissionMessage("c1", "go", {
    user: "ann",
    password: "hunter2",
    accounts: [{ name: "a", api_key: "k1" }],
  });

  it("matches the vaulted, re-encoded copy of the answer it sent", () => {
    const stored = buildSubmissionMessage("c1", "go", {
      accounts: [{ api_key: "$secret:accounts[0].api_key", name: "a" }],
      password: "$secret:password",
      user: "ann",
    });
    expect(isStoredCopyOf(stored, sent)).toBe(true);
    expect(isStoredCopyOf(sent, sent)).toBe(true);
  });

  it("does not match another answer: a different visible value, field, card or action", () => {
    const vaulted = { accounts: [{ api_key: "$secret:accounts[0].api_key", name: "a" }], password: "$secret:password" };
    expect(isStoredCopyOf(buildSubmissionMessage("c1", "go", { ...vaulted, user: "bob" }), sent)).toBe(false);
    expect(isStoredCopyOf(buildSubmissionMessage("c1", "go", { ...vaulted, user: "ann", extra: 1 }), sent)).toBe(false);
    expect(isStoredCopyOf(buildSubmissionMessage("c2", "go", { ...vaulted, user: "ann" }), sent)).toBe(false);
    expect(isStoredCopyOf(buildSubmissionMessage("c1", "stop", { ...vaulted, user: "ann" }), sent)).toBe(false);
  });

  it("does not let a placeholder stand for a blank or non-string value, which the server never vaults", () => {
    const stored = buildSubmissionMessage("c1", "go", { password: "$secret:password" });
    expect(isStoredCopyOf(stored, buildSubmissionMessage("c1", "go", { password: "  " }))).toBe(false);
    expect(isStoredCopyOf(stored, buildSubmissionMessage("c1", "go", { password: 4 }))).toBe(false);
  });

  it("matches plain text only exactly", () => {
    expect(isStoredCopyOf("keep it short", "keep it short")).toBe(true);
    expect(isStoredCopyOf("keep it short ", "keep it short")).toBe(false);
  });
});

// The stored form mirrors the server's vaulting (vaultSubmissionMap and
// collectPasswordComponentIDs in internal/httpapi/connector_studio.go).
describe("storedFormKey", () => {
  const card = {
    components: [
      { type: "text_input", id: "user", label: "User" },
      { type: "text_input", id: "Api_Key", label: "Key", format: "Password" },
      {
        type: "repeater",
        id: "seats",
        fields: [
          { type: "text_input", id: "login", label: "Login" },
          { type: "text_input", id: "secret", label: "Secret", format: "password" },
        ],
      },
      { type: "tabs", tabs: [{ label: "More", children: [{ type: "text_input", id: "pin", format: "password" }] }] },
    ],
  };
  const ids = passwordFieldIds(card);

  it("finds password fields at every level, as written and lowercased", () => {
    expect([...ids].sort()).toEqual(["Api_Key", "api_key", "pin", "secret"]);
  });

  it("gives an answer as sent and its vaulted, re-encoded copy the same key", () => {
    const sent = buildSubmissionMessage("c", "go", {
      user: "ann",
      Api_Key: "k-1",
      seats: [{ login: "a", secret: "s-1" }],
      pin: "1234",
    });
    // Go's json.Marshal: sorted keys; each vaulted value names its path.
    const stored = buildSubmissionMessage("c", "go", {
      Api_Key: "$secret:Api_Key",
      pin: "$secret:pin",
      seats: [{ login: "a", secret: "$secret:seats[0].secret" }],
      user: "ann",
    });
    expect(storedFormKey(sent, ids)).toBe(storedFormKey(stored, ids));
  });

  it("tells apart answers that differ anywhere but a password", () => {
    const a = buildSubmissionMessage("c", "go", { user: "ann", Api_Key: "k-1" });
    expect(storedFormKey(a, ids)).toBe(storedFormKey(buildSubmissionMessage("c", "go", { user: "ann", Api_Key: "k-2" }), ids));
    expect(storedFormKey(a, ids)).not.toBe(storedFormKey(buildSubmissionMessage("c", "go", { user: "bob", Api_Key: "k-1" }), ids));
    expect(storedFormKey(a, ids)).not.toBe(storedFormKey(buildSubmissionMessage("c", "stop", { user: "ann", Api_Key: "k-1" }), ids));
    expect(storedFormKey(a, ids)).not.toBe(storedFormKey(buildSubmissionMessage("d", "go", { user: "ann", Api_Key: "k-1" }), ids));
  });

  it("leaves a blank password as the server does: unvaulted, and not equal to a filled one", () => {
    const blank = buildSubmissionMessage("c", "go", { user: "ann", Api_Key: "" });
    const filled = buildSubmissionMessage("c", "go", { user: "ann", Api_Key: "k-1" });
    expect(storedFormKey(blank, ids)).not.toBe(storedFormKey(filled, ids));
  });

  it("keeps any other message as it is", () => {
    expect(storedFormKey("connect the portal", ids)).toBe("connect the portal");
  });
});
