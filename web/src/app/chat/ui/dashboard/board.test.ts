import { describe, expect, it } from "vitest";
import { historyToMessages, type HistoryEntry, type Message } from "../history";
import { deriveGenUiState } from "../genui/transcript";
import { panelDomId } from "./context";
import { boardManifest, boardStatus, cardRef, deriveBoard, MAX_MANIFEST_PANELS, MAX_MANIFEST_TITLE, dropKey, EMPTY_BOARD_PREFS, moveKey, prefersWide, type BoardPrefs } from "./board";

const display = (title: string, extra: Record<string, unknown> = {}) =>
  JSON.stringify({ title, components: [{ type: "stat", label: "x", value: "1" }], ...extra });
const form = (title: string, extra: Record<string, unknown> = {}) =>
  JSON.stringify({
    title,
    components: [{ type: "text_input", id: "n", label: "N" }],
    actions: [{ id: "go", label: "Go" }],
    ...extra,
  });

function assistant(id: number, calls: { id: string; input: string; state?: "done" | "pending" }[]): Message {
  return {
    id,
    role: "assistant",
    content: "",
    state: "done",
    toolCalls: calls.map((c) => ({ name: "show_ui", state: c.state ?? "done", resultText: `UI_DISPLAYED card_id=${c.id}`, ...c })),
  } as unknown as Message;
}

function boardOf(messages: Message[], prefs: BoardPrefs = EMPTY_BOARD_PREFS) {
  return deriveBoard(messages, deriveGenUiState(messages), prefs);
}

describe("deriveBoard", () => {
  const msgs = [
    assistant(1, [
      { id: "rev1", input: display("Revenue", { panel: "revenue" }) },
      { id: "sys", input: display("Systems") },
      { id: "ask", input: form("Follow up") },
    ]),
    assistant(2, [{ id: "rev2", input: display("Revenue v2", { panel: "revenue" }) }]),
  ];

  it("puts panel cards and display-only cards on the board, forms in the chat", () => {
    const b = boardOf(msgs);
    expect(b.panels.map((p) => p.key)).toEqual(["p:revenue", "c:sys"]);
    expect(b.cardSlots.has("ask")).toBe(false);
  });

  it("a panel key keeps one slot and draws its newest card", () => {
    const rev = boardOf(msgs).panels[0];
    expect(rev.cardId).toBe("rev2");
    expect(rev.spec.title).toBe("Revenue v2");
    expect(rev.version).toBe(2);
    expect(rev.messageIndex).toBe(1);
    // Both versions point at the slot, so the rail draws neither twice.
    expect(boardOf(msgs).cardSlots.get("rev1")).toBe("p:revenue");
    expect(boardOf(msgs).cardSlots.get("rev2")).toBe("p:revenue");
  });

  it("a card that replaces a panel card takes over its slot", () => {
    const b = boardOf([
      assistant(1, [{ id: "a", input: display("Spend") }]),
      assistant(2, [{ id: "b", input: display("Spend (fixed)", { replaces: "a" }) }]),
    ]);
    expect(b.panels).toHaveLength(1);
    expect(b.panels[0]).toMatchObject({ key: "c:a", cardId: "b", version: 2 });
  });

  it("a pinned form gets a slot; a removed panel goes back to the chat", () => {
    const b = boardOf(msgs, { ...EMPTY_BOARD_PREFS, pinned: ["ask"], removed: ["c:sys"] });
    expect(b.panels.map((p) => p.key)).toEqual(["p:revenue", "c:ask"]);
    expect(b.panels[1]).toMatchObject({ interactive: true, pinned: true });
    expect(b.cardSlots.has("sys")).toBe(false);
  });

  it("a pinned card refreshed with replaces + a panel key keeps its place, version and layout", () => {
    const pinnedFlow = [
      assistant(1, [
        { id: "a", input: display("A", { panel: "a" }) },
        { id: "f", input: form("Follow up") },
        { id: "z", input: display("Z") },
      ]),
      assistant(2, [{ id: "f2", input: display("Follow up (sent)", { replaces: "f", panel: "follow" }) }]),
    ];
    const prefs = { ...EMPTY_BOARD_PREFS, pinned: ["f"], order: ["c:f", "p:a", "c:z"], wide: { "c:f": true } };
    const b = boardOf(pinnedFlow, prefs);
    expect(b.panels.map((p) => p.key)).toEqual(["p:follow", "p:a", "c:z"]);
    expect(b.panels[0]).toMatchObject({ cardId: "f2", version: 2, pinned: true, wide: true, panelKey: "follow" });
    expect(b.cardSlots.get("f")).toBe("p:follow");
    // Taking it off the board under its old key still takes it off.
    expect(boardOf(pinnedFlow, { ...prefs, removed: ["c:f"] }).panels.map((p) => p.key)).toEqual(["p:a", "c:z"]);
    expect(boardManifest(b.panels)[0]).toEqual({ title: "Follow up (sent)", card_id: "f2", panel: "follow", pinned: true });
  });

  it("a refinement that names a taken panel key merges its old slot into that panel", () => {
    const b = boardOf([
      assistant(1, [
        { id: "a", input: display("A") },
        { id: "b", input: display("B", { panel: "x" }) },
      ]),
      assistant(2, [{ id: "c", input: display("C", { replaces: "a", panel: "x" }) }]),
    ]);
    expect(b.panels.map((p) => [p.key, p.cardId])).toEqual([["p:x", "c"]]);
    expect(b.cardSlots.get("a")).toBe("p:x");
  });

  it("refining a stale version of a panel takes nothing over", () => {
    const b = boardOf([
      assistant(1, [{ id: "a", input: display("A", { panel: "x" }) }]),
      assistant(2, [{ id: "b", input: display("B", { panel: "x" }) }]),
      assistant(3, [{ id: "c", input: display("C (from A)", { replaces: "a" }) }]),
    ]);
    const x = b.panels.find((p) => p.key === "p:x");
    expect(x?.cardId).toBe("b");
    // C is display-only, so it gets a panel of its own instead.
    expect(b.panels.map((p) => p.key)).toEqual(["p:x", "c:c"]);
  });

  it("keys that alternate between panels keep a bounded alias set", () => {
    const msgs = [assistant(0, [{ id: "c0", input: display("P", { panel: "a" }) }])];
    for (let i = 1; i <= 60; i++) {
      msgs.push(assistant(i, [{ id: `c${i}`, input: display("P", { panel: i % 2 ? "b" : "a", replaces: `c${i - 1}` }) }]));
    }
    const started = performance.now();
    const b = boardOf(msgs, { ...EMPTY_BOARD_PREFS, removed: ["p:zzz"] });
    expect(performance.now() - started).toBeLessThan(500);
    expect(b.panels).toHaveLength(1);
    expect(b.panels[0]).toMatchObject({ key: "p:a", cardId: "c60", version: 61 });
  });

  it("per-card choices belong to one occurrence of a reused card id", () => {
    const reused = [
      assistant(1, [{ id: "r", input: form("Old form") }]),
      assistant(2, [{ id: "r", input: form("New form") }]),
    ];
    // The pin was made on the first occurrence ("r"): the later card is a
    // different card and stays in the chat.
    expect(boardOf(reused, { ...EMPTY_BOARD_PREFS, pinned: ["r"] }).panels).toHaveLength(0);
    // Pinning the later one uses its own reference.
    expect(boardOf(reused, { ...EMPTY_BOARD_PREFS, pinned: ["r#1"] }).panels.map((p) => p.key)).toEqual(["c:r#1"]);
  });

  it("removing a pinned panel a display card refreshed keeps it off the board", () => {
    const msgs = [
      assistant(1, [{ id: "f", input: form("Follow up") }]),
      assistant(2, [{ id: "g", input: display("Follow up (sent)", { replaces: "f" }) }]),
    ];
    // Removal keeps the pin (DashboardBoard's onRemove) and adds the slot key.
    const b = boardOf(msgs, { ...EMPTY_BOARD_PREFS, pinned: ["f"], removed: ["c:f"] });
    expect(b.panels).toHaveLength(0);
    expect(b.cardSlots.has("g")).toBe(false);
  });

  it("reports every key of a removed slot, so re-pinning can clear them all", () => {
    const msgs = [
      assistant(1, [{ id: "a", input: display("A", { panel: "a" }) }]),
      assistant(2, [{ id: "b", input: display("B", { panel: "b", replaces: "a" }) }]),
    ];
    // Removed while it was p:a; the slot has since moved to p:b.
    const b = boardOf(msgs, { ...EMPTY_BOARD_PREFS, removed: ["p:a"] });
    expect(b.panels).toHaveLength(0);
    expect(b.removedKeysOf.get("b")).toEqual(["p:b", "p:a"]);
    expect(b.cardSlots.has("b")).toBe(false);
  });

  it("follows the user's order, then age, and their width choice over the heuristic", () => {
    const b = boardOf(msgs, { ...EMPTY_BOARD_PREFS, order: ["c:sys"], wide: { "c:sys": true } });
    expect(b.panels.map((p) => p.key)).toEqual(["c:sys", "p:revenue"]);
    expect(b.panels[0].wide).toBe(true);
    expect(b.panels[1].wide).toBe(false);
  });

  it("ignores a refused card and an older call whose id was reused", () => {
    const refused = { ...assistant(1, [{ id: "x", input: display("X") }]) };
    refused.toolCalls![0].resultText = "UI_INVALID: nope";
    expect(boardOf([refused]).panels).toHaveLength(0);
    const reused = [assistant(1, [{ id: "r", input: display("Old") }]), assistant(2, [{ id: "r", input: form("New") }])];
    expect(boardOf(reused).panels).toHaveLength(0);
  });
});

describe("prefersWide", () => {
  it("gives trends, tables and grids room, not a small bar chart", () => {
    const spec = (components: unknown[]) => ({ title: "t", components }) as never;
    expect(prefersWide(spec([{ type: "chart", kind: "line", labels: ["a"], series: [] }]))).toBe(true);
    expect(prefersWide(spec([{ type: "chart", kind: "bar", labels: ["a", "b"], series: [] }]))).toBe(false);
    expect(prefersWide(spec([{ type: "section", children: [{ type: "table", columns: [], rows: [] }] }]))).toBe(true);
    expect(prefersWide(spec([{ type: "stat", label: "x", value: "1" }]))).toBe(false);
  });
});

describe("reordering", () => {
  it("moveKey moves by a step and clamps at the ends", () => {
    expect(moveKey(["a", "b", "c"], "a", 1)).toEqual(["b", "a", "c"]);
    expect(moveKey(["a", "b", "c"], "a", -1)).toEqual(["a", "b", "c"]);
    expect(moveKey(["a", "b", "c"], "c", 5)).toEqual(["a", "b", "c"]);
  });
  it("dropKey lands after a later target and before an earlier one", () => {
    expect(dropKey(["a", "b", "c"], "a", "c")).toEqual(["b", "c", "a"]);
    expect(dropKey(["a", "b", "c"], "c", "a")).toEqual(["c", "a", "b"]);
    expect(dropKey(["a", "b"], "a", "a")).toEqual(["a", "b"]);
  });
});

describe("boardStatus", () => {
  it("reports waiting approvals first, then a live turn's tool, then standby", () => {
    const pending = { id: 1, role: "assistant", content: "", state: "done", approvals: [{ id: "ap", status: "pending" }] } as unknown as Message;
    expect(boardStatus([pending], true)).toEqual({ kind: "approval", count: 1 });
    const running = assistant(2, [{ id: "t", input: "{}", state: "pending" }]);
    running.toolCalls![0].name = "web_search";
    expect(boardStatus([running], true)).toEqual({ kind: "working", label: "web_search" });
    running.toolCalls![0] = { ...running.toolCalls![0], name: "tool_call", input: '{"name":"mcp_x_y"}' };
    expect(boardStatus([running], true)).toEqual({ kind: "working", label: "mcp_x_y" });
    expect(boardStatus([running], false)).toEqual({ kind: "standby" });
  });
});

describe("manifest and ids", () => {
  it("bounds the manifest to the server's limits", () => {
    const many = Array.from({ length: 40 }, (_, i) =>
      assistant(i + 1, [{ id: `c${i}`, input: display("T".repeat(500)) }]),
    );
    const m = boardManifest(boardOf(many).panels);
    expect(m).toHaveLength(MAX_MANIFEST_PANELS);
    expect(Array.from(m[0].title)).toHaveLength(MAX_MANIFEST_TITLE);
  });

  it("panelDomId never maps two slot keys to one id", () => {
    const keys = ["c:call:1", "c:call/1", "c:call_1", "c:call_3a_1", "p:a-b"];
    expect(new Set(keys.map(panelDomId)).size).toBe(keys.length);
    expect(panelDomId("p:rev")).toMatch(/^dash-panel-[A-Za-z0-9_-]+$/);
  });

  it("a reused card id in a panel is a new occurrence", () => {
    const b = boardOf([
      assistant(1, [{ id: "r", input: display("Rev", { panel: "rev" }) }]),
      assistant(2, [{ id: "r", input: display("Rev 2", { panel: "rev" }) }]),
    ]);
    expect(b.panels[0]).toMatchObject({ cardId: "r", occurrence: 1, spec: expect.objectContaining({ title: "Rev 2" }) });
  });
});

describe("cardRef", () => {
  it("never gives two different (id, occurrence) pairs one reference", () => {
    const pairs: [string, number][] = [["call#1", 0], ["call", 1], ["call%231", 0], ["call", 0], ["a#b", 2]];
    expect(new Set(pairs.map(([id, n]) => cardRef(id, n))).size).toBe(pairs.length);
  });
});

describe("reused ids and lineage", () => {
  it("a reused id that names itself in replaces does not inherit the old card's panel", () => {
    const b = boardOf([
      assistant(1, [{ id: "r", input: display("Old", { panel: "x" }) }]),
      assistant(2, [{ id: "r", input: form("Reused", { replaces: "r" }) }]),
      assistant(3, [{ id: "n", input: display("New X", { panel: "x" }) }]),
    ]);
    expect(b.panels.map((p) => [p.key, p.cardId])).toEqual([["p:x", "n"]]);
    // The reused form is not on the board, so the rail draws it in full.
    expect(b.cardSlots.has("r")).toBe(false);
  });

  it("a card that inherited a panel keeps it when the original's id is reused later", () => {
    const b = boardOf([
      assistant(1, [{ id: "a", input: display("Rev", { panel: "rev" }) }]),
      assistant(2, [{ id: "b", input: display("Rev (fixed)", { replaces: "a" }) }]),
      assistant(3, [{ id: "a", input: form("Unrelated form") }]),
    ]);
    expect(b.panels.map((p) => [p.key, p.cardId])).toEqual([["p:rev", "b"]]);
    expect(b.cardSlots.get("b")).toBe("p:rev");
    // The reused id's new card is a form: in the chat, not on the board.
    expect(b.cardSlots.has("a")).toBe(false);
  });

  it("a key that becomes live again after its slot moved is ordered as new", () => {
    const b = boardOf([
      assistant(1, [{ id: "a", input: display("A", { panel: "a" }) }]),
      assistant(2, [{ id: "z", input: display("Z") }]),
      assistant(3, [{ id: "b", input: display("B", { panel: "b", replaces: "a" }) }]),
      assistant(4, [{ id: "n", input: display("New A", { panel: "a" }) }]),
    ]);
    expect(b.panels.map((p) => p.key)).toEqual(["p:b", "c:z", "p:a"]);
  });
});

describe("slot aliases on panels", () => {
  it("a slot that moves onto a key another slot left stops sharing it", () => {
    const b = boardOf(
      [
        assistant(1, [{ id: "a", input: display("A", { panel: "a" }) }]),
        assistant(2, [{ id: "b", input: display("B", { panel: "b", replaces: "a" }) }]),
        assistant(3, [{ id: "c", input: display("C", { panel: "c" }) }]),
        assistant(4, [{ id: "d", input: display("D", { panel: "a", replaces: "c" }) }]),
      ],
      { ...EMPTY_BOARD_PREFS, removed: ["p:a"] },
    );
    // Removing p:a (now the C→D panel) must not hide p:b.
    expect(b.panels.map((p) => [p.key, p.aliases])).toEqual([["p:b", []]]);
  });

  it("a key that becomes live again stops being another slot's alias", () => {
    const b = boardOf([
      assistant(1, [{ id: "a", input: display("A", { panel: "a" }) }]),
      assistant(2, [{ id: "b", input: display("B", { panel: "b", replaces: "a" }) }]),
      assistant(3, [{ id: "n", input: display("New A", { panel: "a" }) }]),
    ], { ...EMPTY_BOARD_PREFS, removed: ["p:a"] });
    // Removing the NEW p:a hides only it; the moved panel (p:b) stays.
    expect(b.panels.map((p) => [p.key, p.aliases])).toEqual([["p:b", []]]);
  });

  it("a moved slot lists the key it had", () => {
    const b = boardOf(
      [
        assistant(1, [{ id: "f", input: form("Follow up") }]),
        assistant(2, [{ id: "g", input: display("Follow up (sent)", { replaces: "f", panel: "follow" }) }]),
      ],
      { ...EMPTY_BOARD_PREFS, pinned: ["f"] },
    );
    expect(b.panels[0]).toMatchObject({ key: "p:follow", aliases: ["c:f"] });
  });
});

// A multiplayer participant's history read carries another sender's turn as
// its text and its show_ui cards only (docs/MULTIPLAYER-CHAT.md): no
// reasoning, no other tool calls. That is enough to build the same board.
describe("a participant's projected history", () => {
  it("builds the panels another sender's turn showed", () => {
    const entries = [
      { id: 1, role: "user", type: "text", content: { text: "show the board", sender_email: "owner@x.com" } },
      { id: 5, role: "assistant", type: "tool_call", content: { id: "ui1", name: "show_ui", input: display("Inbox", { panel: "inbox" }) } },
      { id: 6, role: "tool", type: "tool_result", content: { id: "ui1", name: "show_ui", text: "UI_DISPLAYED card_id=ui1", is_err: false } },
      { id: 7, role: "assistant", type: "tool_call", content: { id: "ui2", name: "show_ui", input: JSON.stringify({ from_result: { call_id: "q1" } }) } },
      { id: 8, role: "tool", type: "tool_result", content: { id: "ui2", name: "show_ui", text: "UI_DISPLAYED card_id=ui2", is_err: false, card: display("Recs", { panel: "recs" }) } },
      { id: 9, role: "assistant", type: "text", content: { text: "Here is the board." } },
    ] as unknown as HistoryEntry[];
    const board = boardOf(historyToMessages(entries));
    expect(board.panels.map((p) => p.key)).toEqual(["p:inbox", "p:recs"]);
    expect(board.panels.map((p) => p.spec.title)).toEqual(["Inbox", "Recs"]);
  });
});
