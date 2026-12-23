import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { AutoSavedMemoryChip } from "./AutoSavedMemoryChip";
import type { Message } from "./history";
import { keepAutoSaved, patchAutoSavedMemory, placeAutoSavedMemory } from "./transcriptCards";

const assign = vi.fn();
const memory = { id: "m1", content: "never email clients", kind: "constraint" };

function show(reply: () => Response) {
  const fetchMock = vi.fn(async () => reply());
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("location", { ...window.location, assign });
  function Harness() {
    const [undone, setUndone] = useState(false);
    return <AutoSavedMemoryChip memory={{ ...memory, undone }} onUndone={() => setUndone(true)} />;
  }
  render(<Harness />);
  return fetchMock;
}

afterEach(() => {
  cleanup();
  assign.mockReset();
  vi.unstubAllGlobals();
});

describe("AutoSavedMemoryChip", () => {
  it("undoes the save", async () => {
    const fetchMock = show(() => new Response(null, { status: 204 }));
    expect(screen.getByText("Saved to memory: never email clients")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(await screen.findByText("Undone")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith("/api/memories/m1/undo", { method: "POST" });
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("says when team chats use it as well", () => {
    render(<AutoSavedMemoryChip memory={{ ...memory, teamChats: true }} onUndone={() => {}} />);
    expect(screen.getByText("Saved to memory, for team chats too: never email clients")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Undo" })).toBeInTheDocument();
  });

  it("says there is nothing left to undo on a 404, never that it was undone", async () => {
    show(() => new Response("not found", { status: 404 }));
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(await screen.findByText(/already removed/)).toBeInTheDocument();
    expect(screen.queryByText("Undone")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("goes to sign-in on a 401, and keeps Undo for any other failure", async () => {
    show(() => new Response("", { status: 401 }));
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    await waitFor(() => expect(assign).toHaveBeenCalledWith("/login"));
    cleanup();
    show(() => new Response("", { status: 500 }));
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(await screen.findByText("Unable to undo (500)")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Undo" })).toBeEnabled();
  });
});

describe("where the note sits in the transcript", () => {
  const user = (id: number): Message => ({ id, role: "user", content: "q", state: "done" });
  const reply = (id: number, over: Partial<Message> = {}): Message => ({ id, role: "assistant", content: "a", state: "done", ...over });

  it("is placed once, and a replayed event does not take an undo back", () => {
    let out = placeAutoSavedMemory([user(1), reply(2)], 2, memory);
    out = patchAutoSavedMemory(out, "m1", (m) => ({ ...m, undone: true }));
    out = placeAutoSavedMemory(out, 2, memory);
    expect(out[1].autoSavedMemories).toEqual([{ ...memory, undone: true }]);
  });

  it("survives a reload of the transcript by dbId even if another tab adds or removes turns", () => {
    const before = [user(1), reply(2, { dbId: 102, autoSavedMemories: [memory] }), user(3), reply(4, { dbId: 104 })];
    // Another tab added a third turn (dbId 106): the note must stay on dbId 102.
    const loaded = [user(91), reply(92, { dbId: 102 }), user(93), reply(94, { dbId: 104 }), user(95), reply(96, { dbId: 106 })];
    const out = keepAutoSaved(before, loaded);
    expect(out[1].autoSavedMemories).toEqual([memory]);
    expect(out[3]).toBe(loaded[3]);
    expect(out[5]).toBe(loaded[5]);
    // If the originating reply is gone, the note is not attached elsewhere.
    const removed = [user(93), reply(94, { dbId: 104 })];
    expect(keepAutoSaved(before, removed)).toBe(removed);
    expect(keepAutoSaved([user(1), reply(2, { dbId: 102 })], loaded)).toBe(loaded);
    expect(keepAutoSaved(before, [])).toEqual([]);
  });
});
