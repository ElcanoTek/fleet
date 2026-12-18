import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { NativeSelect, NativeSelectOption } from "./native-select";

describe("NativeSelect", () => {
  it("defaults to full width with logical inline-end chevron padding", () => {
    render(
      <NativeSelect aria-label="Default select" defaultValue="a">
        <NativeSelectOption value="a">Alpha</NativeSelectOption>
      </NativeSelect>,
    );

    const select = screen.getByRole("combobox", { name: "Default select" });
    const wrapper = select.closest('[data-slot="native-select-wrapper"]');
    const icon = wrapper?.querySelector('[data-slot="native-select-icon"]');
    expect(select).toHaveClass("w-full", "ps-3", "pe-8", "data-[size=sm]:pe-7");
    expect(wrapper).toHaveClass("w-full", "has-[>select:not(.w-full)]:w-fit");
    expect(icon).toHaveClass("end-2.5");
  });

  it("drops w-full when w-auto is passed so inline toolbars shrink-wrap", () => {
    render(
      <NativeSelect
        aria-label="Toolbar select"
        size="sm"
        className="filter-select w-auto"
        defaultValue="7"
      >
        <NativeSelectOption value="7">Last 7 days</NativeSelectOption>
      </NativeSelect>,
    );

    const select = screen.getByRole("combobox", { name: "Toolbar select" });
    expect(select).toHaveClass("filter-select", "w-auto", "pe-8", "data-[size=sm]:pe-7");
    expect(select).not.toHaveClass("w-full");
    expect(select).toHaveAttribute("data-size", "sm");
  });

  it("retains inline-end chevron gutter when callers pass shorthand px-* or p-* classes", () => {
    render(
      <NativeSelect
        aria-label="Dense select"
        className="h-9 bg-[var(--color-bg)] px-2.5 py-2 text-[0.85rem]"
        defaultValue="minutes"
      >
        <NativeSelectOption value="minutes">Minutes</NativeSelectOption>
      </NativeSelect>,
    );

    const select = screen.getByRole("combobox", { name: "Dense select" });
    expect(select).toHaveClass("pe-8", "data-[size=sm]:pe-7");
  });

  it("allows callers to override inline-end padding explicitly with logical pe-* on default and sm sizes while preserving pe-8 for physical pr-*", () => {
    render(
      <>
        <NativeSelect aria-label="Custom end gutter" className="pe-10" defaultValue="a">
          <NativeSelectOption value="a">Alpha</NativeSelectOption>
        </NativeSelect>
        <NativeSelect
          aria-label="Small custom end gutter"
          size="sm"
          className="pe-10"
          defaultValue="a"
        >
          <NativeSelectOption value="a">Alpha</NativeSelectOption>
        </NativeSelect>
        <NativeSelect aria-label="Physical right padding" className="pr-9" defaultValue="a">
          <NativeSelectOption value="a">Alpha</NativeSelectOption>
        </NativeSelect>
      </>,
    );

    const select = screen.getByRole("combobox", { name: "Custom end gutter" });
    expect(select).toHaveClass("pe-10");
    expect(select).not.toHaveClass("pe-8");
    expect(select).not.toHaveClass("data-[size=sm]:pe-7");

    const smSelect = screen.getByRole("combobox", { name: "Small custom end gutter" });
    expect(smSelect).toHaveClass("pe-10");
    expect(smSelect).not.toHaveClass("pe-8");
    expect(smSelect).not.toHaveClass("data-[size=sm]:pe-7");

    const prSelect = screen.getByRole("combobox", { name: "Physical right padding" });
    expect(prSelect).toHaveClass("pr-9", "pe-8");
  });
});
