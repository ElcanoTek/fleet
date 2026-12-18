import { useRef, useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useFocusBackAfterEdit } from "./focusAfterEdit";

afterEach(cleanup);

// A title that turns into its rename field, as the chat's header does.
function Title() {
  const [editing, setEditing] = useState(false);
  const titleRef = useRef<HTMLButtonElement | null>(null);
  const focusBack = useFocusBackAfterEdit(editing, () => titleRef.current);
  return (
    <div>
      {editing ? (
        <span>
          <input
            aria-label="Rename chat"
            onKeyDown={(e) => {
              if (e.key === "Escape" || e.key === "Enter") {
                focusBack();
                setEditing(false);
              }
            }}
            onBlur={() => setEditing(false)}
          />
          <button
            type="button"
            onClick={() => {
              focusBack();
              setEditing(false);
            }}
          >
            Cancel
          </button>
        </span>
      ) : (
        <button type="button" ref={titleRef} onClick={() => setEditing(true)}>
          Revenue board
        </button>
      )}
      <button type="button">Elsewhere</button>
    </div>
  );
}

describe("useFocusBackAfterEdit", () => {
  it("hands the focus back to the title when Enter or Escape ends the edit", async () => {
    render(<Title />);
    for (const key of ["Escape", "Enter"]) {
      fireEvent.click(screen.getByRole("button", { name: "Revenue board" }));
      const field = screen.getByRole("textbox", { name: "Rename chat" });
      field.focus();
      fireEvent.keyDown(field, { key });
      await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Revenue board" })));
    }
  });

  it("and when the editor's own button ends it", async () => {
    render(<Title />);
    fireEvent.click(screen.getByRole("button", { name: "Revenue board" }));
    const cancel = screen.getByRole("button", { name: "Cancel" });
    cancel.focus();
    fireEvent.click(cancel);
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Revenue board" })));
  });

  it("leaves a focus moved elsewhere (a click away ended the edit) where it is", async () => {
    render(<Title />);
    fireEvent.click(screen.getByRole("button", { name: "Revenue board" }));
    screen.getByRole("textbox", { name: "Rename chat" }).focus();
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    elsewhere.focus();
    await waitFor(() => expect(screen.queryByRole("textbox")).toBeNull());
    expect(document.activeElement).toBe(elsewhere);
  });
});
