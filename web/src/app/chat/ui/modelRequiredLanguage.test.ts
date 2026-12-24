import { expect, it, vi } from "vitest";
import { applyModelRequired, type Message, type ModelRequiredEventPayload } from "./history";

// The language is read once, when the i18n module loads.
vi.mock("@/app/lib/i18n", async (original) => {
  const real = await original<typeof import("@/app/lib/i18n")>();
  return { ...real, getLanguage: () => "es" as const };
});

it("shows a known model_required sentence translated, once, live and after a reload", () => {
  const message = "The selected model can't use tools, and every chat here needs them. Pick a different model to continue.";
  const payload = { reason: "fatal", failed_model: "openai/x", status_code: 404, message } as ModelRequiredEventPayload;
  const reply = (content: string): Message => ({ id: 1, role: "assistant", content, state: "streaming" });
  // After a reload the server's English sentence is already the reply's text.
  for (const content of ["", message]) {
    const out = applyModelRequired(reply(content), payload);
    expect(out.modelRequired?.message).toContain("no puede usar herramientas");
    expect(out.content).toBe(out.modelRequired?.message);
  }
  expect(applyModelRequired(reply("partial"), payload).content).toBe("partial");
});
