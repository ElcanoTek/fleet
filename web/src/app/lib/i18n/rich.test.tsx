import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { rich } from "./rich";

const translations: Record<string, string> = {
  "Owner {0}, link {1}": "Link {1}; owner {0}",
  "Read in {0:every} chat, by {1}": "Leído por {1} en {0:todos} los chats",
  "Stop sharing {0} with {1}?": "¿Dejar de compartir {0}, con {1}?",
};
vi.mock("./index", () => ({
  t: (source: string) => translations[source] ?? source,
}));

afterEach(cleanup);

it("reorders rich slots without turning user text into markup or another slot", () => {
  const userText = "<img src=x onerror=alert(1)>{1}";
  const { container } = render(<p>{rich("Owner {0}, link {1}", userText, <a href="/settings">Settings</a>)}</p>);
  expect(container.textContent).toBe(`Link Settings; owner ${userText}`);
  expect(screen.getByRole("link", { name: "Settings" })).toHaveAttribute("href", "/settings");
  expect(container.querySelector("img")).toBeNull();
});

// A wrap slot holds words of the message that need an element of their own:
// the function gets the language's own words, wherever the language puts
// them, and a slot given no function shows its words plainly.
it("wraps the language's own words of a wrap slot, in the language's order", () => {
  const { container } = render(
    <p>{rich("Read in {0:every} chat, by {1}", (words) => <strong>{words}</strong>, <em>Ana</em>)}</p>,
  );
  expect(container.textContent).toBe("Leído por Ana en todos los chats");
  expect(container.querySelector("strong")?.textContent).toBe("todos");
  const plain = render(<p>{rich("Read in {0:every} chat, by {1}")}</p>);
  expect(plain.container.textContent).toBe("Leído por {1} en todos los chats");
});

// A chip keeps the punctuation a translation puts right after it on its
// line: both go in one no-wrap span. Other elements are left alone, so a
// long name in bold still wraps.
it("holds closing punctuation with an element that keeps it, and only with one", () => {
  function Chip({ name }: { name: string }) {
    return <span data-chip>{name}</span>;
  }
  Chip.keepsPunctuation = true;
  const { container } = render(<p>{rich("Stop sharing {0} with {1}?", <b>Q3</b>, <Chip name="Platform" />)}</p>);
  expect(container.textContent).toBe("¿Dejar de compartir Q3, con Platform?");
  const held = container.querySelector("[data-chip]")?.parentElement;
  expect(held?.className).toBe("whitespace-nowrap");
  expect(held?.textContent).toBe("Platform?");
  // <b> is followed by a comma here too, and is not held with it.
  expect(container.querySelector("b")?.parentElement?.tagName).toBe("P");
});
