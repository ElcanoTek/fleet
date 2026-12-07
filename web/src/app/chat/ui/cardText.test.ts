import { describe, expect, it, vi } from "vitest";
import { cardText } from "./cardText";

// Read in Spanish: the marker is the server's, in English.
vi.mock("@/app/lib/i18n", async (original) => {
  const i18n = await original<typeof import("@/app/lib/i18n")>();
  return { ...i18n, t: (source: string, values?: readonly unknown[]) => i18n.translate("es", source, values) };
});

// A card's text the server shortened ends with its English marker; the card
// says it in the reader's language (QA #2102 review).
describe("cardText", () => {
  it("translates the server's shortening marker and leaves other text alone", () => {
    expect(cardText("Check pacing.")).toBe("Check pacing.");
    expect(cardText("Check pac… [shortened on this card]")).toBe("Check pac… [acortado en esta tarjeta]");
    expect(cardText("[shortened on this card] in the middle")).toBe("[shortened on this card] in the middle");
  });
});
