import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";

// The Customize panel's close button is ours, not Flag's: Flag's sheet says
// "Close" to a screen reader in English, which a Spanish or Portuguese page
// read out as it was (QA #2102). Ours is named in the interface language.

vi.mock("@/app/shared/lib/account", () => ({
  fetchMe: () => Promise.resolve({ email: "me@example.com", role: "member", team_id: "", admin: false }),
}));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

describe("the Customize panel's close button", () => {
  for (const [lang, close] of [["en", "Close"], ["es", "Cerrar"], ["pt", "Fechar"]] as const) {
    it(`is named "${close}" in ${lang}, and closes the panel`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      vi.stubGlobal("fetch", vi.fn(async () => Response.json({ layout: null, workspace_default: null })));
      const { setBootstrapForTest } = await import("@/app/lib/bootstrap");
      setBootstrapForTest({ session: { email: "me@example.com" } } as never);
      const store = await import("./store");
      const { SidebarCustomizer } = await import("./SidebarCustomizer");
      store.setSidebarCustomizerOpen(true);
      render(<SidebarCustomizer />);

      const panel = await screen.findByTestId("sidebar-customizer");
      const button = within(panel).getByRole("button", { name: close });
      expect(button).toBe(within(panel).getByTestId("sidebar-customizer-close"));
      // Flag's own close button, with its English screen-reader text, is off.
      expect(within(panel).queryByText("Close")).toBeNull();

      fireEvent.click(button);
      await waitFor(() => expect(screen.queryByTestId("sidebar-customizer")).toBeNull());
    });
  }
});

// Closing the panel puts the focus back on what opened it (FU-57). The panel
// is a sheet with no trigger, so Radix had nowhere to return it: it fell to
// the page. Radix hands it back on a timer after the panel has gone, so each
// test waits for it.
describe("closing the Customize panel", () => {
  async function setup() {
    vi.resetModules();
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ layout: null, workspace_default: null })));
    const { setBootstrapForTest } = await import("@/app/lib/bootstrap");
    setBootstrapForTest({ session: { email: "me@example.com" } } as never);
    const store = await import("./store");
    const { SidebarCustomizer } = await import("./SidebarCustomizer");
    return { store, SidebarCustomizer };
  }

  it("hands the focus back to the control that opened it", async () => {
    const { store, SidebarCustomizer } = await setup();
    render(
      <>
        <aside>
          <button type="button">Account</button>
        </aside>
        <SidebarCustomizer />
      </>,
    );
    const opener = screen.getByRole("button", { name: "Account" });
    store.openSidebarCustomizer(opener);
    const panel = await screen.findByTestId("sidebar-customizer");
    within(panel).getByTestId("sidebar-done").focus();
    fireEvent.click(within(panel).getByTestId("sidebar-done"));
    await waitFor(() => expect(screen.queryByTestId("sidebar-customizer")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(opener));
  });

  it("with the opener gone, hands it to the first control of the sidebar it was in", async () => {
    const { store, SidebarCustomizer } = await setup();
    const { rerender } = render(
      <>
        <aside>
          <button type="button">Expand</button>
          <div data-rail-body="">
            <button type="button">Account</button>
          </div>
        </aside>
        <SidebarCustomizer />
      </>,
    );
    store.openSidebarCustomizer(screen.getByRole("button", { name: "Account" }));
    await screen.findByTestId("sidebar-customizer");
    // The sidebar redrew without the button that opened the panel.
    rerender(
      <>
        <aside>
          <button type="button">Expand</button>
          <div data-rail-body="" />
        </aside>
        <SidebarCustomizer />
      </>,
    );
    fireEvent.click(screen.getByTestId("sidebar-customizer-close"));
    await waitFor(() => expect(screen.queryByTestId("sidebar-customizer")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Expand" })));
  });

  it("leaves a focus the person moved while the panel was open where it is", async () => {
    const { store, SidebarCustomizer } = await setup();
    render(
      <>
        <aside>
          <button type="button">Account</button>
          <a href="/chat?c=1">A chat</a>
        </aside>
        <SidebarCustomizer />
      </>,
    );
    store.openSidebarCustomizer(screen.getByRole("button", { name: "Account" }));
    await screen.findByTestId("sidebar-customizer");
    // The panel is not modal: the sidebar beside it takes the focus.
    const link = screen.getByRole("link", { name: "A chat" });
    link.focus();
    fireEvent.keyDown(link, { key: "Escape" });
    await waitFor(() => expect(screen.queryByTestId("sidebar-customizer")).toBeNull());
    // Past Radix's timer: the focus is still on the link.
    await new Promise((done) => setTimeout(done, 20));
    expect(document.activeElement).toBe(link);
  });
});

// Escape with the focus outside the panel (it stays open while the sidebar
// beside it is used) is first for what has the focus. The panel passes it on
// and closes only if nothing took it (escapeLayers.ts).
describe("Escape with the focus outside the Customize panel", () => {
  async function setup(outside: ReactNode) {
    vi.resetModules();
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ layout: null, workspace_default: null })));
    const { setBootstrapForTest } = await import("@/app/lib/bootstrap");
    setBootstrapForTest({ session: { email: "me@example.com" } } as never);
    const store = await import("./store");
    const { SidebarCustomizer } = await import("./SidebarCustomizer");
    render(
      <>
        <aside>{outside}</aside>
        <SidebarCustomizer />
      </>,
    );
    store.openSidebarCustomizer(null);
    await screen.findByTestId("sidebar-customizer");
  }
  const panelGone = () => waitFor(() => expect(screen.queryByTestId("sidebar-customizer")).toBeNull());

  it("closes the panel when nothing there takes it (a sidebar row)", async () => {
    await setup(<button type="button">Revenue board</button>);
    const row = screen.getByRole("button", { name: "Revenue board" });
    row.focus();
    fireEvent.keyDown(row, { key: "Escape" });
    await panelGone();
  });

  it("closes the panel from a list that is part of the page (a chart's bars), which has no Escape of its own", async () => {
    await setup(
      <div role="listbox" aria-label="Spend by day">
        <div role="option" aria-selected="false" tabIndex={0}>
          Monday
        </div>
      </div>,
    );
    const bar = screen.getByRole("option", { name: "Monday" });
    bar.focus();
    fireEvent.keyDown(bar, { key: "Escape" });
    await panelGone();
  });

  it("leaves it to a rename field that takes it, and stays open", async () => {
    const onRenameEscape = vi.fn((e: { preventDefault: () => void }) => e.preventDefault());
    await setup(<input aria-label="Rename Revenue board" onKeyDown={onRenameEscape} />);
    const field = screen.getByRole("textbox", { name: "Rename Revenue board" });
    field.focus();
    fireEvent.keyDown(field, { key: "Escape" });
    expect(onRenameEscape).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("sidebar-customizer")).toBeTruthy();
    // The next Escape, with nothing there to take it, is the panel's.
    onRenameEscape.mockImplementation(() => {});
    fireEvent.keyDown(field, { key: "Escape" });
    await panelGone();
  });

  it("leaves it to one that stops it, and stays open", async () => {
    await setup(<input aria-label="Model" onKeyDown={(e) => e.stopPropagation()} />);
    const field = screen.getByRole("textbox", { name: "Model" });
    field.focus();
    fireEvent.keyDown(field, { key: "Escape" });
    expect(screen.getByTestId("sidebar-customizer")).toBeTruthy();
  });
});
