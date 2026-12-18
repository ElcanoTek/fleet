import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { RenameInput } from "./RenameInput";

afterEach(cleanup);

// A row as the sidebar draws one: its link and ⋯ button, or the rename field
// in their place, in one element that stays.
function Row({ withMenu = true }: { withMenu?: boolean }) {
  const [editing, setEditing] = useState(true);
  const [name, setName] = useState("Revenue board");
  return (
    <div>
      <div data-testid="row">
        {editing ? (
          <RenameInput
            label="Rename Revenue board"
            value={name}
            onCommit={(v) => {
              setName(v);
              setEditing(false);
            }}
            onCancel={() => setEditing(false)}
          />
        ) : (
          <>
            <a href="/chat?c=c2">{name}</a>
            {withMenu ? (
              <button type="button" aria-haspopup="menu" aria-label="Conversation options">
                ⋯
              </button>
            ) : null}
          </>
        )}
      </div>
      <button type="button">Elsewhere</button>
    </div>
  );
}

describe("RenameInput", () => {
  it("takes the focus, and hands it back to the row's ⋯ button when Escape ends the rename", async () => {
    render(<Row />);
    const field = screen.getByRole("textbox", { name: "Rename Revenue board" });
    expect(document.activeElement).toBe(field);
    fireEvent.keyDown(field, { key: "Escape" });
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Conversation options" })));
  });

  it("does the same when Enter saves the name", async () => {
    render(<Row />);
    const field = screen.getByRole("textbox", { name: "Rename Revenue board" });
    fireEvent.change(field, { target: { value: "Board" } });
    fireEvent.keyDown(field, { key: "Enter" });
    expect(screen.getByRole("link", { name: "Board" })).toBeTruthy();
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Conversation options" })));
  });

  it("hands it to the row itself where it has no ⋯ button", async () => {
    render(<Row withMenu={false} />);
    fireEvent.keyDown(screen.getByRole("textbox"), { key: "Escape" });
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("link", { name: "Revenue board" })));
  });

  it("leaves a focus that went elsewhere where it went", async () => {
    render(<Row />);
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    // A click away: the focus moves first, and the blur saves the name.
    elsewhere.focus();
    await Promise.resolve();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(document.activeElement).toBe(elsewhere);
  });
});

// A rename the server accepts moves the row a moment later: a chat's last
// activity is bumped, and the activity sort draws it under Today, a new node
// in a new group. The focus handed to its ⋯ button follows it there.
function DatedList({ onSaved }: { onSaved: (move: () => void) => void }) {
  const [editing, setEditing] = useState(true);
  const [name, setName] = useState("Revenue board");
  const [group, setGroup] = useState<"older" | "today">("older");
  const row = (
    <div data-conversation-id="c2">
      {editing ? (
        <RenameInput
          label="Rename Revenue board"
          value={name}
          onCommit={(v) => {
            setName(v);
            setEditing(false);
            onSaved(() => setGroup("today"));
          }}
          onCancel={() => setEditing(false)}
        />
      ) : (
        <>
          <a href="/chat?c=c2">{name}</a>
          <button type="button" aria-haspopup="menu" aria-label={`Conversation options for ${name}`}>
            ⋯
          </button>
        </>
      )}
    </div>
  );
  return (
    <section aria-label="Chats">
      <div role="group" aria-label="Today" key="today">
        {group === "today" ? row : null}
      </div>
      <div role="group" aria-label="Older" key="older">
        {group === "older" ? row : null}
        <div data-conversation-id="c3">
          <a href="/chat?c=c3">Scratch notes</a>
        </div>
      </div>
    </section>
  );
}

describe("RenameInput on a row the saved name moves", () => {
  async function renamed() {
    let move = () => {};
    render(<DatedList onSaved={(m) => (move = m)} />);
    const field = screen.getByRole("textbox", { name: "Rename Revenue board" });
    fireEvent.change(field, { target: { value: "Board 2027" } });
    fireEvent.keyDown(field, { key: "Enter" });
    const kebab = () => screen.getByRole("button", { name: "Conversation options for Board 2027" });
    await waitFor(() => expect(document.activeElement).toBe(kebab()));
    return { move, kebab };
  }

  it("keeps the focus on the row's ⋯ button where the row lands", async () => {
    const { move, kebab } = await renamed();
    act(move);
    expect(within(screen.getByRole("group", { name: "Today" })).getByRole("button")).toBe(kebab());
    await waitFor(() => expect(document.activeElement).toBe(kebab()));
  });

  it("stops following once the person presses the pointer elsewhere", async () => {
    const { move } = await renamed();
    fireEvent.pointerDown(document.body);
    (document.activeElement as HTMLElement).blur();
    act(move);
    await Promise.resolve();
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).toBe(document.body);
  });

  it("stops following once the focus goes elsewhere", async () => {
    const { move } = await renamed();
    screen.getByRole("link", { name: "Scratch notes" }).focus();
    act(move);
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).toBe(screen.getByRole("link", { name: "Scratch notes" }));
  });

  it("stops following once the person presses a key", async () => {
    const { move, kebab } = await renamed();
    fireEvent.keyDown(kebab(), { key: "ArrowDown" });
    act(move);
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).toBe(document.body);
  });

  it("stops following after a few seconds: a row moved later is not the rename's", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const { move } = await renamed();
      act(() => vi.advanceTimersByTime(6000));
      act(move);
      await new Promise((r) => setTimeout(r, 0));
      expect(document.activeElement).toBe(document.body);
    } finally {
      vi.useRealTimers();
    }
  });
});
