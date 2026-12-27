// Settings → Branding is offered, in the nav and in the search, only on a Fleet
// in demo mode (client-config demo_mode).

import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";

const demo = vi.hoisted(() => ({ on: false }));
vi.mock("@/app/lib/useClientConfig", () => ({ useClientConfig: () => ({ demoMode: demo.on }) }));
vi.mock("@/app/settings/useIsAdmin", () => ({ useIsAdmin: () => "no" }));

import { SetNav } from "./SetNav";
import { getSettingsSearchEntries } from "./settingsSearchIndex";

afterEach(() => {
  cleanup();
  demo.on = false;
});

describe("the Branding section", () => {
  it("is absent by default", () => {
    render(<SetNav />);
    expect(screen.getByRole("link", { name: /General/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Branding/ })).toBeNull();
    expect(getSettingsSearchEntries(true).some((e) => e.href === "/settings/branding")).toBe(false);
  });

  it("is there in demo mode", () => {
    demo.on = true;
    render(<SetNav />);
    expect(screen.getByRole("link", { name: /Branding/ })).toHaveAttribute("href", "/settings/branding");
    expect(getSettingsSearchEntries(false, true).some((e) => e.href === "/settings/branding")).toBe(true);
  });
});
