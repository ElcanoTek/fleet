import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import { useRef } from "react";
import { navigate, usePathname } from "@/app/lib/navigation";
import { usePageStartsAtTop } from "@/app/shared/ui/usePageStartsAtTop";
import { SectionFromHash, sectionFor, useSectionFromHash } from "./useSectionFromHash";

// The scroller and headings a guide page has, without the shell around them.
function Guide({ page, ids = ["one", "two"] }: { page: string; ids?: string[] }) {
  const ref = useRef<HTMLElement>(null);
  useSectionFromHash(ref, page);
  return (
    <main ref={ref} data-testid="scroller">
      {ids.map((id) => (
        <h2 key={id} id={id} tabIndex={-1}>
          {id}
        </h2>
      ))}
      <p id="not-a-heading">text</p>
      <input aria-label="field" />
    </main>
  );
}

let scrolled: { id: string; options: ScrollIntoViewOptions | boolean | undefined }[];

beforeEach(() => {
  window.history.replaceState(null, "", "/help/chat");
  scrolled = [];
  vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element,
    options?: ScrollIntoViewOptions | boolean,
  ) {
    scrolled.push({ id: this.id, options });
  });
});

afterEach(() => {
  cleanup();
  (document.activeElement as HTMLElement | null)?.blur();
});

function reducedMotion(reduce: boolean) {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: reduce && query.includes("reduce"),
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }));
}

describe("useSectionFromHash", () => {
  it("opens a page at the section its URL names, and focuses the heading", () => {
    window.history.replaceState(null, "", "/help/chat#two");
    render(<Guide page="/help/chat" />);
    expect(scrolled).toEqual([{ id: "two", options: { block: "start", behavior: "instant" } }]);
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "two" }));
  });

  it("leaves the page alone on a re-render, so the person's own scrolling stands", () => {
    window.history.replaceState(null, "", "/help/chat#two");
    const { rerender } = render(<Guide page="/help/chat" />);
    scrolled.length = 0;
    screen.getByRole("textbox", { name: "field" }).focus();
    rerender(<Guide page="/help/chat" />);
    expect(scrolled).toEqual([]);
    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "field" }));
  });

  it("glides to a section named by a navigation within the page", () => {
    reducedMotion(false);
    render(<Guide page="/help/chat" />);
    expect(scrolled).toEqual([]);
    act(() => navigate("#one"));
    expect(window.location.hash).toBe("#one");
    expect(scrolled).toEqual([{ id: "one", options: { block: "start", behavior: "smooth" } }]);
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "one" }));
  });

  it("jumps instead of gliding for a person who asks for reduced motion", () => {
    reducedMotion(true);
    render(<Guide page="/help/chat" />);
    act(() => navigate("#one"));
    expect(scrolled).toEqual([{ id: "one", options: { block: "start", behavior: "instant" } }]);
  });

  it("acts on back/forward and a fragment link (popstate), and on the same link followed twice", () => {
    render(<Guide page="/help/chat" />);
    act(() => {
      window.history.pushState(null, "", "/help/chat#two");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    act(() => navigate("#two"));
    expect(scrolled.map((s) => s.id)).toEqual(["two", "two"]);
  });

  it("opens another page at the section its link names, without gliding there", () => {
    const { rerender } = render(<Guide page="/help/chat" />);
    window.history.pushState(null, "", "/help/operations-center#three");
    rerender(<Guide page="/help/operations-center" ids={["three"]} />);
    expect(scrolled).toEqual([{ id: "three", options: { block: "start", behavior: "instant" } }]);
  });

  it("does nothing harmful for a fragment no heading has", () => {
    for (const hash of ["#missing", "#not-a-heading", "#%E0%A4%A", "#", "#field\"]"]) {
      window.history.replaceState(null, "", `/help/chat${hash}`);
      const { unmount } = render(<Guide page="/help/chat" />);
      expect(scrolled).toEqual([]);
      expect(document.activeElement).toBe(document.body);
      unmount();
    }
    // Within a page it leaves the scroll where it is.
    window.history.replaceState(null, "", "/help/chat");
    render(<Guide page="/help/chat" />);
    const scroller = screen.getByTestId("scroller");
    scroller.scrollTop = 500;
    act(() => navigate("#missing"));
    expect(scroller.scrollTop).toBe(500);
  });

  it("does not take the focus out of a field or a dialog the person is in", () => {
    render(
      <>
        <Guide page="/help/chat" />
        <div role="dialog" aria-label="Patrol Launchpad">
          <button type="button">Next</button>
        </div>
      </>,
    );
    screen.getByRole("textbox", { name: "field" }).focus();
    act(() => navigate("#one"));
    expect(scrolled.map((s) => s.id)).toEqual(["one"]);
    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "field" }));

    screen.getByRole("button", { name: "Next" }).focus();
    act(() => navigate("#two"));
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Next" }));
  });

  describe("fonts that arrive after the jump", () => {
    afterEach(() => {
      delete (document as { fonts?: unknown }).fonts;
    });

    function stubFonts() {
      let finish = () => {};
      const ready = new Promise<void>((resolve) => {
        finish = resolve;
      });
      // jsdom has no FontFaceSet: the page's is put in place for the case.
      Object.defineProperty(document, "fonts", { configurable: true, value: { status: "loading", ready } });
      return async () => {
        finish();
        await act(async () => {
          await ready;
        });
      };
    }

    it("align the section once more when they are done", async () => {
      const fontsDone = stubFonts();
      window.history.replaceState(null, "", "/help/chat#two");
      render(<Guide page="/help/chat" />);
      await fontsDone();
      expect(scrolled).toEqual([
        { id: "two", options: { block: "start", behavior: "instant" } },
        { id: "two", options: { block: "start", behavior: "instant" } },
      ]);
    });

    it("leave the page alone once the person has started to scroll", async () => {
      const fontsDone = stubFonts();
      window.history.replaceState(null, "", "/help/chat#two");
      render(<Guide page="/help/chat" />);
      window.dispatchEvent(new WheelEvent("wheel", { deltaY: 40 }));
      await fontsDone();
      expect(scrolled.map((s) => s.id)).toEqual(["two"]);
    });
  });
});

// The help shell as it is put together: the page reset (a layout effect in
// the shell) runs before the section's jump (a passive effect in a leaf), so
// a link to another guide's section is not undone by the reset.
describe("in a shell that starts each page at its top", () => {
  function Shell() {
    const ref = useRef<HTMLElement>(null);
    usePageStartsAtTop(ref);
    const ids = usePathname() === "/help/chat" ? ["one", "two"] : ["three"];
    return (
      <>
        <SectionFromHash scrollerRef={ref} />
        <main ref={ref} data-testid="scroller">
          {ids.map((id) => (
            <h2 key={id} id={id} tabIndex={-1}>
              {id}
            </h2>
          ))}
        </main>
      </>
    );
  }

  it("opens another guide at its top, or at the section its link names", () => {
    const at: number[] = [];
    vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
      scrolled.push({ id: this.id, options: undefined });
      at.push(this.closest("main")?.scrollTop ?? -1);
    });
    render(<Shell />);
    const scroller = screen.getByTestId("scroller");
    scroller.scrollTop = 900;
    act(() => navigate("/help/operations-center"));
    expect(scroller.scrollTop).toBe(0);
    expect(scrolled).toEqual([]);

    scroller.scrollTop = 700;
    act(() => navigate("/help/chat#two"));
    expect(scrolled.map((s) => s.id)).toEqual(["two"]);
    expect(at).toEqual([0]);
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "two" }));
  });
});

describe("sectionFor", () => {
  it("finds an h2 or h3 by the fragment, decoded, and nothing else", () => {
    const root = document.createElement("div");
    root.innerHTML = '<h2 id="a">A</h2><h3 id="b c">B</h3><div id="d"></div>';
    expect(sectionFor(root, "#a")?.textContent).toBe("A");
    expect(sectionFor(root, "#b%20c")?.textContent).toBe("B");
    expect(sectionFor(root, "#d")).toBeNull();
    expect(sectionFor(root, "")).toBeNull();
    expect(sectionFor(root, "#%E0%A4%A")).toBeNull();
  });
});
