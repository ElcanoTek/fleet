// The app itself. main.tsx imports this module once the page's translation
// catalog is loaded, never statically: App and much of what it imports
// translate their labels as they load.
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { captureEntryAddress } from "./app/shared/sidebar/home";

export function start(root: HTMLElement): void {
  // The address fleet was opened at, for the sidebar's Home (docs/SIDEBAR.md),
  // read before any page strips its link parameters.
  captureEntryAddress();
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}
