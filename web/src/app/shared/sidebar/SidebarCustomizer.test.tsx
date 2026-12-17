import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";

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
