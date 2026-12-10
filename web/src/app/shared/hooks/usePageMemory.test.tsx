import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { Profiler, useEffect, useState, type ReactNode } from "react";
import { PageMemoryProvider, usePageMemory, usePageMemoryObject, useReadAfterWrite } from "./usePageMemory";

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

  it("does nothing for a write of the value already kept", () => {
    let set: Setter = () => {};
    let renders = 0;
    render(
      <PageMemoryProvider>
        <Profiler id="counter" onRender={() => (renders += 1)}>
          <Counter onSetter={(s) => (set = s)} />
        </Profiler>
      </PageMemoryProvider>,
    );
    act(() => set(1));
    const after = renders;
    act(() => set(1));
    act(() => set((n) => n));
    expect(renders).toBe(after);
    expect(count()).toBe("1");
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

// A draft of fields that change together (a text and the version it was made
// from), kept as one value.
type Draft = { text: string; at: number };
type DraftSetter = (next: Draft | null | ((current: Draft | null) => Draft | null)) => void;

function DraftBox({ onSetter }: { onSetter?: (set: DraftSetter) => void }) {
  const [draft, setDraft] = usePageMemoryObject<Draft>("draft");
  useEffect(() => onSetter?.(setDraft), [onSetter, setDraft]);
  return (
    <>
      <input aria-label="text" value={draft?.text ?? ""} onChange={(e) => setDraft({ text: e.target.value, at: draft?.at ?? 1 })} />
      <output aria-label="at">{draft === null ? "none" : String(draft.at)}</output>
      <button type="button" onClick={() => setDraft(null)}>
        clear
      </button>
    </>
  );
}

const text = () => (screen.getByRole("textbox", { name: "text" }) as HTMLInputElement).value;
const at = () => screen.getByLabelText("at").textContent;

describe("usePageMemoryObject", () => {
  it("keeps every field of the draft across an unmount, and starts from nothing", () => {
    render(
      <PageMemoryProvider>
        <Toggle>
          <DraftBox />
        </Toggle>
      </PageMemoryProvider>,
    );
    expect(at()).toBe("none");
    fireEvent.change(screen.getByRole("textbox", { name: "text" }), { target: { value: "hello" } });
    toggle();
    toggle();
    expect(text()).toBe("hello");
    expect(at()).toBe("1");

    fireEvent.click(screen.getByRole("button", { name: "clear" }));
    expect(at()).toBe("none");
    toggle();
    toggle();
    expect(at()).toBe("none");
  });

  it("starts from nothing under a new provider", () => {
    const first = render(
      <PageMemoryProvider>
        <DraftBox />
      </PageMemoryProvider>,
    );
    fireEvent.change(screen.getByRole("textbox", { name: "text" }), { target: { value: "hello" } });
    first.unmount();
    render(
      <PageMemoryProvider>
        <DraftBox />
      </PageMemoryProvider>,
    );
    expect(at()).toBe("none");
    expect(text()).toBe("");
  });

  it("gives an updater the kept draft, even through an unmounted component's setter", () => {
    const setters: DraftSetter[] = [];
    const keep = (set: DraftSetter) => {
      setters.push(set);
    };
    render(
      <PageMemoryProvider>
        <Toggle>
          <DraftBox onSetter={keep} />
        </Toggle>
      </PageMemoryProvider>,
    );
    const firstMountSetter = setters[0];
    toggle();
    toggle();
    fireEvent.change(screen.getByRole("textbox", { name: "text" }), { target: { value: "typed since" } });
    act(() => firstMountSetter((current) => (current === null ? null : { ...current, at: current.at + 1 })));
    expect(text()).toBe("typed since");
    expect(at()).toBe("2");
  });
});

describe("useReadAfterWrite", () => {
  type AfterWrite = () => Promise<void>;
  // A panel that reads a list: `read` stands for its read again.
  function Lister({
    listKey = "list",
    read,
    onAfterWrite,
  }: {
    listKey?: string;
    read: () => void;
    onAfterWrite: (afterWrite: AfterWrite) => void;
  }) {
    const afterWrite = useReadAfterWrite(listKey, read);
    useEffect(() => onAfterWrite(afterWrite), [onAfterWrite, afterWrite]);
    return <p>list</p>;
  }
  const flush = () => act(async () => {});

  function setup() {
    const read = vi.fn();
    const afterWrites: AfterWrite[] = [];
    const keep = (afterWrite: AfterWrite) => {
      afterWrites.push(afterWrite);
    };
    render(
      <PageMemoryProvider>
        <Toggle>
          <Lister read={read} onAfterWrite={keep} />
        </Toggle>
      </PageMemoryProvider>,
    );
    return { read, sentFrom: afterWrites[0] };
  }

  it("reads once, itself, after a write sent by the open panel", async () => {
    const { read, sentFrom } = setup();
    await act(() => sentFrom());
    await flush();
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("has the panel open when a write lands read again, for a write sent by a panel since closed", async () => {
    const { read, sentFrom } = setup();
    toggle();
    toggle();
    await act(() => sentFrom());
    await flush();
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("does not read again for a write that landed while no panel was open", async () => {
    const { read, sentFrom } = setup();
    toggle();
    await act(() => sentFrom());
    toggle();
    await flush();
    expect(read).not.toHaveBeenCalled();
  });

  it("does not read again when it turns to another list, which the panel reads itself", async () => {
    const read = vi.fn();
    const afterWrites: AfterWrite[] = [];
    const keep = (afterWrite: AfterWrite) => {
      afterWrites.push(afterWrite);
    };
    const view = (listKey: string) => (
      <PageMemoryProvider>
        <Toggle>
          <Lister listKey={listKey} read={read} onAfterWrite={keep} />
        </Toggle>
      </PageMemoryProvider>
    );
    const { rerender } = render(view("b"));
    const fromB = afterWrites[afterWrites.length - 1];
    toggle();
    await act(() => fromB());
    rerender(view("a"));
    toggle();
    await flush();
    rerender(view("b"));
    await flush();
    expect(read).not.toHaveBeenCalled();
    // A write landing on its new list after that is read.
    await act(() => fromB());
    await flush();
    expect(read).toHaveBeenCalledTimes(1);
  });
});
