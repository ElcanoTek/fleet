import { act, useEffect, useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { PageMemoryProvider } from "@/app/shared/hooks/usePageMemory";
import { PromptLibraryForm, keptAnswerFits, type FormPromptItem } from "./PromptLibraryForm";
import type { PillField, PillFieldValue } from "@/app/chat/ui/protocolPills";

// #2105 QA: a form prompt's answers are kept by its id while the page or the
// picker is open (keepAs). A prompt can gain a field meanwhile (its owner
// saves a new version); the kept answers must not hide that field's default.

afterEach(cleanup);

const v1 = {
  id: "p-1",
  name: "Weekly check",
  content: "",
  visibility: "private",
  read_only: false,
  owned_by_caller: true,
  fields: [
    { key: "a", label: "Alpha", type: "text", required: true },
    { key: "c", label: "Gamma", type: "select", options: ["old", "new"], default: "old" },
  ],
  prompt_template: "A={a} C={c}",
} as unknown as FormPromptItem;
const v2 = {
  ...v1,
  fields: [
    { key: "a", label: "Alpha", type: "text", required: true },
    { key: "b", label: "Beta", type: "select", required: true, options: ["p", "q"], default: "p" },
    { key: "c", label: "Gamma", type: "select", options: ["old", "new"], default: "new" },
  ],
  prompt_template: "A={a} B={b} C={c}",
} as unknown as FormPromptItem;

// The picker as the test drives it: a prompt shown, then none, then the
// prompt's next version.
const host: { show: (p: FormPromptItem | null) => void } = { show: () => {} };
function Host() {
  const [shown, setShown] = useState<FormPromptItem | null>(v1);
  useEffect(() => {
    host.show = setShown;
  }, []);
  return shown ? <PromptLibraryForm key={shown.id} keepAs={shown.id} prompt={shown} note="" onUse={() => {}} /> : null;
}

describe("PromptLibraryForm keepAs", () => {
  it("keeps the answers, and a field the prompt gained or changed since, left alone, starts from its default", () => {
    render(
      <PageMemoryProvider>
        <Host />
      </PageMemoryProvider>,
    );
    fireEvent.change(screen.getByLabelText(/^Alpha/), { target: { value: "x" } });
    act(() => host.show(null));
    act(() => host.show(v2));

    expect((screen.getByLabelText(/^Alpha/) as HTMLInputElement).value).toBe("x");
    expect((screen.getByLabelText(/^Beta/) as HTMLSelectElement).value).toBe("p");
    // Gamma was left alone, and its default has changed since.
    expect((screen.getByLabelText(/^Gamma/) as HTMLSelectElement).value).toBe("new");
    expect(screen.getByTestId("prompt-form-preview").textContent).toContain("A=x B=p C=new");
    expect(screen.getByRole("button", { name: /Use prompt/ })).toBeEnabled();
  });

  it("drops a kept answer the prompt's new version no longer offers", () => {
    const toneV1 = {
      ...v1,
      id: "p-2",
      fields: [{ key: "tone", label: "Tone", type: "select", options: ["Formal", "Casual"], default: "Casual" }],
      prompt_template: "Tone: {tone}",
    } as unknown as FormPromptItem;
    const toneV2 = {
      ...toneV1,
      fields: [{ key: "tone", label: "Tone", type: "select", options: ["Casual", "Warm"], default: "Casual" }],
    } as unknown as FormPromptItem;
    function ToneHost() {
      const [shown, setShown] = useState<FormPromptItem | null>(toneV1);
      useEffect(() => {
        host.show = setShown;
      }, []);
      return shown ? <PromptLibraryForm key={shown.id} keepAs={shown.id} prompt={shown} note="" onUse={() => {}} /> : null;
    }
    render(
      <PageMemoryProvider>
        <ToneHost />
      </PageMemoryProvider>,
    );
    fireEvent.change(screen.getByLabelText(/^Tone/), { target: { value: "Formal" } });
    act(() => host.show(null));
    act(() => host.show(toneV2));

    expect((screen.getByLabelText(/^Tone/) as HTMLSelectElement).value).toBe("Casual");
    expect(screen.getByTestId("prompt-form-preview").textContent).toContain("Tone: Casual");
  });

  it("drops a kept answer when the field under its key became a number, and does not offer Use prompt on it", () => {
    const tone = {
      ...v1,
      id: "p-3",
      fields: [{ key: "tone", label: "Tone", type: "select", options: ["Formal", "Casual"], default: "Casual" }],
      prompt_template: "Tone: {tone}",
    } as unknown as FormPromptItem;
    const budget = {
      ...tone,
      fields: [{ key: "tone", label: "Budget", type: "number", required: true }],
      prompt_template: "Budget: {tone}",
    } as unknown as FormPromptItem;
    function BudgetHost() {
      const [shown, setShown] = useState<FormPromptItem | null>(tone);
      useEffect(() => {
        host.show = setShown;
      }, []);
      return shown ? <PromptLibraryForm key={shown.id} keepAs={shown.id} prompt={shown} note="" onUse={() => {}} /> : null;
    }
    render(
      <PageMemoryProvider>
        <BudgetHost />
      </PageMemoryProvider>,
    );
    fireEvent.change(screen.getByLabelText(/^Tone/), { target: { value: "Formal" } });
    act(() => host.show(null));
    act(() => host.show(budget));

    expect((screen.getByLabelText(/^Budget/) as HTMLInputElement).value).toBe("");
    expect(screen.getByTestId("prompt-form-preview").textContent).not.toContain("Formal");
    expect(screen.getByRole("button", { name: /Use prompt/ })).toBeDisabled();
  });
});

describe("keptAnswerFits", () => {
  const field = (type: string, extra: Partial<PillField> = {}) => ({ key: "k", label: "K", type, ...extra }) as PillField;
  const colors = { options: ["Ocean"], swatches: { Ocean: ["#003366"] }, custom: ["Primary"] };
  // [the field as it is now, a kept answer, whether it is used]
  const cases: [string, PillField, PillFieldValue, boolean][] = [
    ["number: a number", field("number"), 12, true],
    ["number: blank", field("number"), "", true],
    ["number: text", field("number"), "Formal", false],
    ["number: a numeral as text", field("number"), "12", false],
    ["number: a toggle's answer", field("number"), true, false],
    ["number: a date range", field("number"), { from: "2026-01-01", to: "" }, false],
    ["select: an option", field("select", { options: ["a", "b"] }), "b", true],
    ["select: an option no longer offered", field("select", { options: ["a", "b"] }), "c", false],
    ["select: blank, with options", field("select", { options: ["a", "b"] }), "", false],
    ["select: blank, with none", field("select", { options: [] }), "", true],
    ["select: a number", field("select", { options: ["12"] }), 12, false],
    ["palette: an option", field("palette", colors), "Ocean", true],
    ["palette: custom colors", field("palette", colors), "custom (Primary #112233)", true],
    ["palette: text", field("palette", colors), "Formal", false],
    ["palette: blank, with options", field("palette", colors), "", false],
    ["recipients: addresses", field("recipients"), "a@example.com, b@example.com", true],
    ["recipients: blank", field("recipients"), "", true],
    ["recipients: text", field("recipients"), "Formal", false],
    ["recipients: an option's word", field("recipients"), "a@example.com, weekly", false],
    ["toggle: on", field("toggle"), true, true],
    ["toggle: text", field("toggle"), "yes", false],
    ["daterange: a range", field("daterange"), { from: "2026-01-01", to: "2026-01-31" }, true],
    ["daterange: text", field("daterange"), "2026-01-01", false],
    ["text: text", field("text"), "Formal", true],
    ["text: a number", field("text"), 12, false],
    ["textarea: text", field("textarea"), "two\nlines", true],
    ["textarea: a toggle's answer", field("textarea"), false, false],
  ];
  it.each(cases)("%s", (_name, f, value, fits) => {
    expect(keptAnswerFits(f, value)).toBe(fits);
  });
  it("drops an answer whose field is gone", () => {
    expect(keptAnswerFits(undefined, "Formal")).toBe(false);
  });
});
