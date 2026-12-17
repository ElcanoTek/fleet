import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import { useRef } from "react";
import { navigate } from "@/app/lib/navigation";
import { usePageStartsAtTop } from "./usePageStartsAtTop";

// A shell (Settings, the Guides) that stays mounted across its pages, with
// <main> as its scroller.
function Shell() {
  const ref = useRef<HTMLElement>(null);
  usePageStartsAtTop(ref);
  return <main ref={ref} data-testid="scroller" />;
}

beforeEach(() => {
  window.history.replaceState(null, "", "/settings");
});

afterEach(() => cleanup());

describe("usePageStartsAtTop", () => {
  it("starts a page opened in the shell at its top", () => {
    render(<Shell />);
    const scroller = screen.getByTestId("scroller");
    scroller.scrollTop = 236;
    act(() => navigate("/settings/memories"));
    expect(scroller.scrollTop).toBe(0);
  });

  it("does the same for back and forward", () => {
    render(<Shell />);
    const scroller = screen.getByTestId("scroller");
    act(() => navigate("/settings/memories"));
    scroller.scrollTop = 400;
    // What the browser does on Back: the URL is already the earlier entry's
    // when popstate fires.
    act(() => {
      window.history.replaceState(null, "", "/settings");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    expect(scroller.scrollTop).toBe(0);
  });

  // #2376: what a person chose on a page (a tab, a picker, a search) is kept
  // until they leave it, and so is where they were on it.
  it("keeps the place on the same page: a query, a #fragment, a re-render", () => {
    const { rerender } = render(<Shell />);
    const scroller = screen.getByTestId("scroller");
    scroller.scrollTop = 236;
    act(() => navigate("/settings?tab=admin"));
    expect(scroller.scrollTop).toBe(236);
    act(() => navigate("/settings#language"));
    expect(scroller.scrollTop).toBe(236);
    rerender(<Shell />);
    expect(scroller.scrollTop).toBe(236);
  });
});
