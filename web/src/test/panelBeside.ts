// panelBeside: stands in, in a unit test, for the Customize panel open beside
// the page. Like the panel (a Radix layer, escapeLayers.ts), it hears Escape
// first, on the document in the capture phase, and with the focus outside it
// passes the key on; like the panel's window listener, it closes on a key
// nothing then took. Its listeners go when the test finishes.
import { onTestFinished } from "vitest";
import { escapeLeftOver, passEscapeOn } from "@/app/shared/ui/escapeLayers";

export function panelBeside(): { closed: () => boolean } {
  const panel = document.createElement("div");
  document.body.append(panel);
  let closed = false;
  const pass = (e: KeyboardEvent) => {
    if (e.key === "Escape") passEscapeOn(e, panel);
  };
  const last = (e: KeyboardEvent) => {
    if (e.key === "Escape" && escapeLeftOver(e)) closed = true;
  };
  document.addEventListener("keydown", pass, true);
  window.addEventListener("keydown", last);
  onTestFinished(() => {
    document.removeEventListener("keydown", pass, true);
    window.removeEventListener("keydown", last);
    panel.remove();
  });
  return { closed: () => closed };
}
