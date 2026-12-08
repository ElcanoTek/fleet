import { afterEach, describe, expect, it } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useEffect, useState, type ReactNode } from "react";
import { PageMemoryProvider, usePageMemory } from "./usePageMemory";

// usePageMemory keeps a choice for as long as its PageMemoryProvider is
// mounted (#2105 QA: an Analytics tab's filters reset on every tab switch,
// because switching tabs unmounts the panel holding them).

afterEach(() => cleanup());

type Setter = (next: number | ((current: number) => number)) => void;

function Counter({
  memoryKey = "count",
  label = "count",
  onSetter,
}: {
  memoryKey?: string;
  label?: string;
  onSetter?: (set: Setter) => void;
}) {
  const [count, setCount] = usePageMemory<number>(memoryKey, 0);
  useEffect(() => onSetter?.(setCount), [onSetter, setCount]);
  return (
    <button type="button" aria-label={label} onClick={() => setCount(count + 1)}>
      {count}
    </button>
  );
}

// Shows the counter or not, the way the Analytics tabs mount only the open
// tab's panel.
function Toggle({ children }: { children: ReactNode }) {
  const [shown, setShown] = useState(true);
  return (
    <>
      <button type="button" onClick={() => setShown((s) => !s)}>
        toggle
      </button>
      {shown ? children : null}
    </>
  );
}

const count = (label = "count") => screen.getByRole("button", { name: label }).textContent;
const toggle = () => fireEvent.click(screen.getByRole("button", { name: "toggle" }));

describe("usePageMemory", () => {
  it("keeps the value when the component unmounts and mounts again under the same provider", () => {
    render(
      <PageMemoryProvider>
        <Toggle>
          <Counter />
        </Toggle>
      </PageMemoryProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    expect(count()).toBe("2");

    toggle();
    expect(screen.queryByRole("button", { name: "count" })).toBeNull();
    toggle();
    expect(count()).toBe("2");
  });

  it("starts from the default under a new provider", () => {
    const first = render(
      <PageMemoryProvider>
        <Counter />
      </PageMemoryProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    expect(count()).toBe("1");
    first.unmount();

    render(
      <PageMemoryProvider>
        <Counter />
      </PageMemoryProvider>,
    );
    expect(count()).toBe("0");
  });

  it("behaves like useState outside a provider", () => {
    render(
      <Toggle>
        <Counter />
      </Toggle>,
    );
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    expect(count()).toBe("1");
    toggle();
    toggle();
    expect(count()).toBe("0");
  });

  it("keeps each key apart", () => {
    render(
      <PageMemoryProvider>
        <Counter memoryKey="a" label="a" />
        <Counter memoryKey="b" label="b" />
      </PageMemoryProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "a" }));
    expect(count("a")).toBe("1");
    expect(count("b")).toBe("0");
  });

  // A budget save that returns after its panel was closed clears the form
  // through a setter of the unmounted panel: the panel shown now follows.
  it("shows a value set after the component that set it unmounted", () => {
    const setters: Setter[] = [];
    const keep = (set: Setter) => {
      setters.push(set);
    };
    render(
      <PageMemoryProvider>
        <Toggle>
          <Counter onSetter={keep} />
        </Toggle>
      </PageMemoryProvider>,
    );
    const firstMountSetter = setters[0];
    toggle();
    toggle();
    expect(count()).toBe("0");
    act(() => firstMountSetter(5));
    expect(count()).toBe("5");
  });
  // An updater from a closed panel's setter sees what the open panel has
  // set since, not the value the closed panel last rendered.
  it("gives an updater the current value, even through an unmounted component's setter", () => {
    const setters: Setter[] = [];
    const keep = (set: Setter) => {
      setters.push(set);
    };
    render(
      <PageMemoryProvider>
        <Toggle>
          <Counter onSetter={keep} />
        </Toggle>
      </PageMemoryProvider>,
    );
    const firstMountSetter = setters[0];
    toggle();
    toggle();
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    expect(count()).toBe("2");
    act(() => firstMountSetter((current) => (current === 0 ? 10 : current + 100)));
    expect(count()).toBe("102");
  });

  it("gives an updater the current value outside a provider", () => {
    const setters: Setter[] = [];
    const keep = (set: Setter) => {
      setters.push(set);
    };
    render(<Counter onSetter={keep} />);
    fireEvent.click(screen.getByRole("button", { name: "count" }));
    act(() => setters[0]((current) => current + 10));
    expect(count()).toBe("11");
  });
});
