import { useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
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
