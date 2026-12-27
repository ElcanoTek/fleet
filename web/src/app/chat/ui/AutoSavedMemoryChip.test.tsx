import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { AutoSavedMemoryChip } from "./AutoSavedMemoryChip";
import type { Message } from "./history";
import { keepLiveNotes, patchAutoSavedMemory, placeAutoSavedMemory } from "./transcriptCards";

const assign = vi.fn();
const memory = { id: "m1", content: "never email clients", kind: "constraint" };

function show(reply: () => Response) {
  const fetchMock = vi.fn(async () => reply());
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("location", { ...window.location, assign });
  function Harness() {
    const [undone, setUndone] = useState(false);
    const [content, setContent] = useState(memory.content);
    return <AutoSavedMemoryChip memory={{ ...memory, content, undone }} onUndone={() => setUndone(true)} onEdited={setContent} />;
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
    screen.getByRole("button", { name: "Undo" }).focus();
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(await screen.findByText("Undone")).toBeInTheDocument();
    // The pressed button is gone: the focus is on what it became, not lost.
    await waitFor(() => expect(screen.getByText("Undone")).toHaveFocus());
    expect(fetchMock).toHaveBeenCalledWith("/api/memories/m1/undo", { method: "POST" });
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("restores focus to Undone even after busy disables the Undo button mid-request", async () => {
    let resolveFetch!: (res: Response) => void;
    const fetchMock = vi.fn(() => new Promise<Response>((r) => { resolveFetch = r; }));
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("location", { ...window.location, assign });
    function Harness() {
      const [undone, setUndone] = useState(false);
      return <AutoSavedMemoryChip memory={{ ...memory, undone }} onUndone={() => setUndone(true)} onEdited={() => {}} />;
    }
    render(<Harness />);
    const undoBtn = screen.getByRole("button", { name: "Undo" });
    undoBtn.focus();
    fireEvent.click(undoBtn);
    await waitFor(() => expect(undoBtn).toHaveAttribute("aria-disabled", "true"));
    resolveFetch(new Response(null, { status: 204 }));
    expect(await screen.findByText("Undone")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText("Undone")).toHaveFocus());
  });

  it("says when team chats use it as well", () => {
    render(<AutoSavedMemoryChip memory={{ ...memory, teamChats: true }} onUndone={() => {}} onEdited={() => {}} />);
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

describe("editing an auto-saved memory", () => {
  const edit = (text: string) => {
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const field = screen.getByRole("textbox", { name: "Memory text" });
    expect(field).toHaveValue(memory.content);
    expect(field).toHaveFocus();
    fireEvent.change(field, { target: { value: text } });
    return field;
  };

  it("saves the new wording on Enter and keeps Undo", async () => {
    const fetchMock = show(() => Response.json({}));
    fireEvent.keyDown(edit("  never email clients on Fridays "), { key: "Enter" });
    expect(await screen.findByText("Saved to memory: never email clients on Fridays")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith("/api/memories/m1", {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ content: "never email clients on Fridays" }),
    });
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.getByRole("button", { name: "Edit" })).toHaveFocus();
    expect(screen.getByRole("button", { name: "Undo" })).toBeEnabled();
  });

  it("asks the server nothing on Escape, an unchanged text or an empty one", () => {
    const fetchMock = show(() => Response.json({}));
    fireEvent.keyDown(edit("something else"), { key: "Escape" });
    expect(screen.getByText("Saved to memory: never email clients")).toBeInTheDocument();
    fireEvent.keyDown(edit(memory.content), { key: "Enter" });
    expect(screen.queryByRole("textbox")).toBeNull();
    edit("   ");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    // Enter that ends a word in an input method does not save.
    const field = screen.getByRole("textbox");
    fireEvent.change(field, { target: { value: "にほん" } });
    fireEvent.keyDown(field, { key: "Enter", isComposing: true });
    expect(field).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("keeps the draft when saving fails, and says so when the memory is gone", async () => {
    show(() => new Response("", { status: 500 }));
    fireEvent.keyDown(edit("draft"), { key: "Enter" });
    expect(await screen.findByText("Unable to update memory (500)")).toBeInTheDocument();
    expect(screen.getByRole("textbox")).toHaveValue("draft");
    cleanup();
    show(() => new Response("not found", { status: 404 }));
    fireEvent.keyDown(edit("draft"), { key: "Enter" });
    expect(await screen.findByText("This memory was already removed.")).toBeInTheDocument();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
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
    const out = keepLiveNotes(before, loaded);
    expect(out[1].autoSavedMemories).toEqual([memory]);
    expect(out[3]).toBe(loaded[3]);
    expect(out[5]).toBe(loaded[5]);
    // If the originating reply is gone, the note is not attached elsewhere.
    const removed = [user(93), reply(94, { dbId: 104 })];
    expect(keepLiveNotes(before, removed)).toBe(removed);
    expect(keepLiveNotes([user(1), reply(2, { dbId: 102 })], loaded)).toBe(loaded);
    expect(keepLiveNotes(before, [])).toEqual([]);
  });
});
