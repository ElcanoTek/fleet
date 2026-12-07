import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";

import { RADIO_MANUAL, onRadioGroupKeyDown, radioTabIndex } from "./radioGroupKeys";

afterEach(cleanup);

// A group of role="radio" buttons wired the way the app's groups are.
function Group({
  options,
  start = "",
  disabled = [],
  native = false,
  manual = false,
  onPick,
}: {
  options: string[];
  start?: string;
  disabled?: string[];
  // The disabled radios are natively disabled, not aria-disabled.
  native?: boolean;
  // A choice that takes effect at once: the arrows only move the focus.
  manual?: boolean;
  onPick?: (v: string) => void;
}) {
  const [value, setValue] = useState(start);
  const checked = options.indexOf(value);
  return (
    <div role="radiogroup" aria-label="Pick" {...(manual ? RADIO_MANUAL : {})}>
      {options.map((o, i) => (
        <button
          key={o}
          type="button"
          role="radio"
          aria-checked={value === o}
          aria-disabled={(!native && disabled.includes(o)) || undefined}
          disabled={native && disabled.includes(o)}
          tabIndex={radioTabIndex(i, checked)}
          onKeyDown={onRadioGroupKeyDown}
          onClick={() => {
            if (disabled.includes(o)) return;
            onPick?.(o);
            // An optional choice: a click on the checked one clears it.
            setValue((cur) => (cur === o ? "" : o));
          }}
        >
          {o}
        </button>
      ))}
    </div>
  );
}

const radio = (name: string) => screen.getByRole("radio", { name });
const checkedName = () =>
  screen
    .getAllByRole("radio")
    .find((r) => r.getAttribute("aria-checked") === "true")
    ?.textContent ?? "";

describe("radioTabIndex", () => {
  it("is 0 on the checked radio only, or on the first when none is checked", () => {
    expect([0, 1, 2].map((i) => radioTabIndex(i, 1))).toEqual([-1, 0, -1]);
    expect([0, 1, 2].map((i) => radioTabIndex(i, -1))).toEqual([0, -1, -1]);
    expect([0, 1, 2].map((i) => radioTabIndex(i, -1, 1))).toEqual([-1, 0, -1]);
  });
});

describe("onRadioGroupKeyDown", () => {
  it("moves and checks with the arrows, wrapping, and jumps with Home and End", () => {
    render(<Group options={["a", "b", "c"]} start="a" />);
    radio("a").focus();
    fireEvent.keyDown(radio("a"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(radio("b"));
    expect(checkedName()).toBe("b");
    fireEvent.keyDown(radio("b"), { key: "ArrowDown" });
    expect(checkedName()).toBe("c");
    fireEvent.keyDown(radio("c"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(radio("a"));
    expect(checkedName()).toBe("a");
    fireEvent.keyDown(radio("a"), { key: "ArrowLeft" });
    expect(checkedName()).toBe("c");
    fireEvent.keyDown(radio("c"), { key: "ArrowUp" });
    expect(checkedName()).toBe("b");
    fireEvent.keyDown(radio("b"), { key: "Home" });
    expect(document.activeElement).toBe(radio("a"));
    expect(checkedName()).toBe("a");
    fireEvent.keyDown(radio("a"), { key: "End" });
    expect(document.activeElement).toBe(radio("c"));
    expect(checkedName()).toBe("c");
    // One Tab stop, on the checked radio.
    expect(screen.getAllByRole("radio").map((r) => r.tabIndex)).toEqual([-1, -1, 0]);
  });

  it("checks through the radio's own click, and never clicks the one already checked", () => {
    const onPick = vi.fn();
    render(<Group options={["a", "b"]} start="b" onPick={onPick} />);
    radio("b").focus();
    // End from the last radio: nowhere to go, and no click that would clear it.
    fireEvent.keyDown(radio("b"), { key: "End" });
    expect(onPick).not.toHaveBeenCalled();
    expect(checkedName()).toBe("b");
    fireEvent.keyDown(radio("b"), { key: "ArrowLeft" });
    expect(onPick).toHaveBeenCalledWith("a");
  });

  it.each([false, true])("skips a disabled radio (native: %s)", (native) => {
    render(<Group options={["a", "b", "c"]} start="a" disabled={["b"]} native={native} />);
    radio("a").focus();
    fireEvent.keyDown(radio("a"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(radio("c"));
    expect(checkedName()).toBe("c");
    fireEvent.keyDown(radio("c"), { key: "ArrowLeft" });
    expect(checkedName()).toBe("a");
  });

  it("leaves other keys, and arrows with a modifier, alone", () => {
    render(<Group options={["a", "b"]} start="a" />);
    radio("a").focus();
    const tab = fireEvent.keyDown(radio("a"), { key: "Tab" });
    const ctrl = fireEvent.keyDown(radio("a"), { key: "ArrowRight", ctrlKey: true });
    expect(tab && ctrl).toBe(true); // not prevented
    expect(checkedName()).toBe("a");
    expect(fireEvent.keyDown(radio("a"), { key: "ArrowRight" })).toBe(false); // prevented: no page scroll
  });

  it("only moves the focus in a group that applies a choice at once; Space or Enter picks", () => {
    const onPick = vi.fn();
    render(<Group options={["a", "b", "c"]} start="a" manual onPick={onPick} />);
    radio("a").focus();
    fireEvent.keyDown(radio("a"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(radio("b"));
    fireEvent.keyDown(radio("b"), { key: "End" });
    expect(document.activeElement).toBe(radio("c"));
    fireEvent.keyDown(radio("c"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(radio("a"));
    expect(onPick).not.toHaveBeenCalled();
    expect(checkedName()).toBe("a");
    // The Tab stop stays on the checked radio until a pick.
    expect(screen.getAllByRole("radio").map((r) => r.tabIndex)).toEqual([0, -1, -1]);
    // Space and Enter on a button are its click.
    fireEvent.keyDown(radio("a"), { key: "End" });
    fireEvent.click(radio("c"));
    expect(onPick).toHaveBeenCalledWith("c");
    expect(checkedName()).toBe("c");
  });

  it("starts from the first radio when none is checked", () => {
    render(<Group options={["a", "b", "c"]} />);
    expect(screen.getAllByRole("radio").map((r) => r.tabIndex)).toEqual([0, -1, -1]);
    radio("a").focus();
    fireEvent.keyDown(radio("a"), { key: "ArrowRight" });
    expect(checkedName()).toBe("b");
  });
});
