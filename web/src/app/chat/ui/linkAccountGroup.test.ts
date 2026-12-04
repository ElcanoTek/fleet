import { describe, expect, it } from "vitest";
import { applyGroupRows, toggleAccountGroup, type AccountGroups, type GroupRow } from "./accountGroups";
import { linkGroupOutcome, parseLinkGroup } from "./linkAccountGroup";
import { selectedAccounts } from "./mcpAccounts";

// The ?group= of a new-chat link (docs/ACCOUNT-GROUPS.md, "Opening a chat
// with a group"): the value is untrusted URL input, and applying it is the
// chip's own rule, never a second one.

describe("parseLinkGroup", () => {
  it("is null without a value, so a link with no group changes nothing", () => {
    expect(parseLinkGroup(null)).toBeNull();
    expect(parseLinkGroup("")).toBeNull();
    expect(parseLinkGroup("   ")).toBeNull();
  });

  it("takes a group id, folding case and surrounding space", () => {
    expect(parseLinkGroup("raptive")).toEqual({ id: "raptive" });
    expect(parseLinkGroup(" the-weather-company ")).toEqual({ id: "the-weather-company" });
    expect(parseLinkGroup("Raptive")).toEqual({ id: "raptive" });
    expect(parseLinkGroup("omg_us")).toEqual({ id: "omg_us" });
    expect(parseLinkGroup("a".repeat(64))).toEqual({ id: "a".repeat(64) });
  });

  it("refuses anything that is not a group id", () => {
    for (const raw of [
      "a".repeat(65),
      "x".repeat(10_000),
      "-raptive",
      "_raptive",
      "rap tive",
      "raptive/../admin",
      "<img src=x onerror=alert(1)>",
      "raptive\u0000",
      "räptive",
      "raptive,twc",
    ]) {
      expect(parseLinkGroup(raw), raw).toEqual({ id: null });
    }
  });
});

const rows = (): GroupRow[] => [
  { name: "ix", enabled: true, accounts: ["raptive", "twc"] },
  { name: "mg", enabled: false, accounts: ["raptive"] },
  { name: "pm", enabled: true, accounts: ["raptive"] },
  { name: "tl", enabled: false, status: "needs_setup" },
];

const GROUPS: AccountGroups = {
  label: "Clients",
  groups: [
    {
      id: "raptive",
      name: "Raptive",
      accounts: [
        { server: "ix", account: "raptive", status: "ok" },
        { server: "mg", account: "raptive", status: "ok" },
        { server: "tl", account: "raptive", status: "connector_missing" },
      ],
    },
    { id: "twc", name: "The Weather Company", accounts: [{ server: "ix", account: "twc", status: "ok" }] },
    { id: "gone", name: "Gone", accounts: [{ server: "tl", account: "gone", status: "connector_missing" }] },
    { id: "house", name: "House", accounts: [{ server: "pm", account: "", status: "ok" }] },
  ],
};

describe("linkGroupOutcome", () => {
  it("switches the group on exactly as a chip press does", () => {
    const outcome = linkGroupOutcome(rows(), GROUPS, "raptive");
    expect(outcome.kind).toBe("apply");
    if (outcome.kind !== "apply") return;
    const press = toggleAccountGroup(rows(), GROUPS.groups, GROUPS.groups[0]);
    expect(press.ok).toBe(true);
    if (!press.ok) return;
    expect(outcome.rows).toEqual(press.rows);
    // The usable members are set; the one not set up here is skipped, and a
    // connector the group does not name is left alone.
    const byName = new Map(outcome.rows.map((r) => [r.name, r]));
    expect(byName.get("ix")).toMatchObject({ enabled: true });
    expect(selectedAccounts(byName.get("ix")!)).toEqual(["raptive"]);
    expect(byName.get("mg")).toMatchObject({ enabled: true });
    expect(selectedAccounts(byName.get("mg")!)).toEqual(["raptive"]);
    expect(byName.get("pm")).toEqual(rows()[2]);
    expect(byName.get("tl")).toMatchObject({ enabled: false });
  });

  it("leaves a group that is already on as it is (a press would turn it off)", () => {
    const outcome = linkGroupOutcome(rows(), GROUPS, "house");
    expect(outcome).toEqual({ kind: "on", group: GROUPS.groups[3] });
  });

  it("reports a group with nothing usable here and changes nothing", () => {
    expect(linkGroupOutcome(rows(), GROUPS, "gone")).toEqual({ kind: "unusable", group: GROUPS.groups[2] });
  });

  it("reports an id that is not listed, an invalid id, and a deployment with no groups", () => {
    expect(linkGroupOutcome(rows(), GROUPS, "nope")).toEqual({ kind: "missing" });
    expect(linkGroupOutcome(rows(), GROUPS, null)).toEqual({ kind: "missing" });
    expect(linkGroupOutcome(rows(), null, "raptive")).toEqual({ kind: "missing" });
    expect(linkGroupOutcome(rows(), { label: "", groups: [] }, "raptive")).toEqual({ kind: "missing" });
  });
});

describe("applyGroupRows", () => {
  it("lays a change over the rows it was built from, keeping untouched rows", () => {
    const prev = rows();
    const press = toggleAccountGroup(prev, GROUPS.groups, GROUPS.groups[1]);
    expect(press.ok).toBe(true);
    if (!press.ok) return;
    const next = applyGroupRows(prev, press.rows)!;
    expect(next[0]).not.toBe(prev[0]);
    expect(selectedAccounts(next[0])).toEqual(["twc"]);
    expect(next.slice(1)).toEqual(prev.slice(1));
    next.slice(1).forEach((row, i) => expect(row).toBe(prev[i + 1]));
  });

  it("returns the same rows for a change that changes nothing", () => {
    const prev = rows();
    const next = applyGroupRows(prev, prev.map((r) => ({ ...r })))!;
    next.forEach((row, i) => expect(row).toBe(prev[i]));
  });

  it("refuses a change built on a different catalog", () => {
    const prev = rows();
    expect(applyGroupRows(prev, prev.slice(1))).toBeNull();
    expect(applyGroupRows(prev, [...prev].reverse())).toBeNull();
  });
});
