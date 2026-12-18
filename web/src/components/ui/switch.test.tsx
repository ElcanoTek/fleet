import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { Switch } from "./switch";

// A Switch disabled while it has the focus keeps it (fleet's addition to
// Flag's Switch, hooks/use-disabled-keeps-focus.ts): a setting toggled from
// the keyboard is disabled while it saves, and natively disabled it dropped
// the focus onto the page body.

afterEach(cleanup);

function Setting({ onSave }: { onSave: (on: boolean) => void }) {
  const [on, setOn] = useState(false);
  const [busy, setBusy] = useState(false);
  return (
    <>
      <Switch
        aria-label="Web search"
        checked={on}
        disabled={busy}
        onCheckedChange={(next) => {
          setOn(next);
          setBusy(true);
          onSave(next);
        }}
      />
      <button type="button" onClick={() => setBusy(false)}>
        Saved
      </button>
    </>
  );
}

describe("Switch keeps the focus when it is disabled while it has it", () => {
  it("is aria-disabled while it saves, keeps the focus, and ignores another press", () => {
    const onSave = vi.fn();
    render(<Setting onSave={onSave} />);
    const sw = screen.getByRole("switch", { name: "Web search" });
    act(() => sw.focus());
    fireEvent.click(sw);
    expect(onSave).toHaveBeenCalledWith(true);
    expect(sw).toHaveFocus();
    expect(sw).not.toHaveAttribute("disabled");
    expect(sw).toHaveAttribute("aria-disabled", "true");
    expect(sw).toHaveAttribute("aria-checked", "true");
    fireEvent.click(sw);
    expect(onSave).toHaveBeenCalledTimes(1);
    expect(sw).toHaveAttribute("aria-checked", "true");
  });

  it("is natively disabled once the focus leaves it", () => {
    render(<Setting onSave={() => {}} />);
    const sw = screen.getByRole("switch", { name: "Web search" });
    act(() => sw.focus());
    fireEvent.click(sw);
    act(() => screen.getByRole("button", { name: "Saved" }).focus());
    expect(sw).toBeDisabled();
    expect(sw).not.toHaveAttribute("aria-disabled");
  });
});

describe("Switch RTL layout classes", () => {
  it("uses inline-start inset and mirrors checked thumb translation in RTL for default and lg sizes", () => {
    render(
      <>
        <Switch aria-label="Default toggle" />
        <Switch aria-label="Large toggle" size="lg" />
      </>,
    );

    const defaultThumb = screen
      .getByRole("switch", { name: "Default toggle" })
      .querySelector('[data-slot="switch-thumb"]');
    const lgThumb = screen
      .getByRole("switch", { name: "Large toggle" })
      .querySelector('[data-slot="switch-thumb"]');

    expect(defaultThumb).toHaveClass(
      "group-data-[size=default]/switch:ms-[2px]",
      "group-data-[size=default]/switch:data-[state=checked]:translate-x-[12px]",
      "group-data-[size=default]/switch:data-[state=checked]:rtl:-translate-x-[12px]",
    );
    expect(lgThumb).toHaveClass(
      "group-data-[size=lg]/switch:ms-[3px]",
      "group-data-[size=lg]/switch:data-[state=checked]:translate-x-[16px]",
      "group-data-[size=lg]/switch:data-[state=checked]:rtl:-translate-x-[16px]",
    );
  });
});
