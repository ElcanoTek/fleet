import { act, useEffect, useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { PageMemoryProvider } from "@/app/shared/hooks/usePageMemory";
import { PromptLibraryForm, type FormPromptItem } from "./PromptLibraryForm";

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
});
