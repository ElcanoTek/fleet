import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import type { QueuedInput } from "./useTurnStream";

// Tooltips, spoken names and the words a component is handed as a prop read
// in the interface language: "Dashboard view (D)", a queued message's "Send
// now" and an approval card's "Runs as" stayed English on Spanish and
// Portuguese pages (QA #2102). check-localizations.cjs now fails on such a
// literal; these pin a few of the fixed components as a person meets them.

afterEach(() => {
  cleanup();
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

async function inLanguage(lang: "es" | "pt") {
  window.history.replaceState(null, "", `/?lang=${lang}`);
  vi.resetModules();
}

const row = (over: Partial<QueuedInput>): QueuedInput => ({
  id: "q1", client_input_id: "c1", mode: "queued", state: "queued",
  position: 1, message_preview: "also include Q3", has_attachments: false, ...over,
});

const cases = {
  es: {
    sendNow: "Enviar ahora", sendNowTip: "Detiene la respuesta y envía esto ahora", remove: "Quitar",
    queued: "Se ejecuta después de esta respuesta", resume: "continuación automática",
    bulk: ["Fijar", "Añadir etiqueta", "Eliminar", "Cancelar"],
    tested: "probado",
    runsAs: "Se ejecuta como elcano en ix",
    sendsAsDefault: "Enviando como Elcano (cuenta predeterminada) en send_grid",
  },
  pt: {
    sendNow: "Enviar agora", sendNowTip: "Para a resposta e envia isto agora", remove: "Remover",
    queued: "É executado depois desta resposta", resume: "continuação automática",
    bulk: ["Fixar", "Adicionar etiqueta", "Eliminar", "Cancelar"],
    tested: "testado",
    runsAs: "É executada como elcano em ix",
    sendsAsDefault: "A enviar como Elcano (conta predefinida) em send_grid",
  },
} as const;

for (const lang of ["es", "pt"] as const) {
  const want = cases[lang];
  describe(`in ${lang}`, () => {
    it("a queued message's tooltips and badge", async () => {
      await inLanguage(lang);
      const { QueuedInputs } = await import("./QueuedInputs");
      render(<QueuedInputs items={[row({}), row({ id: "r1", mode: "resume" })]} onRemove={() => {}} onSendNow={() => {}} />);
      // Send now names itself and says what it does: it stops the reply.
      for (const button of screen.getAllByRole("button", { name: want.sendNow })) expect(button).toHaveAttribute("data-tip-top", want.sendNowTip);
      expect(screen.getAllByRole("button").map((b) => b.getAttribute("data-tip-top"))).toContain(want.remove);
      expect(screen.getByText(want.queued)).toBeInTheDocument();
      expect(screen.getByText(want.resume)).toBeInTheDocument();
    });

    it("the select-mode bar's tooltips", async () => {
      await inLanguage(lang);
      const { BulkBar } = await import("./sidebar/BulkBar");
      render(
        <BulkBar
          selectedIds={new Set(["c1"])}
          railCollapsed={false}
          allLabelNames={[]}
          onBulkPin={() => {}}
          onBulkDelete={() => {}}
          onExitSelectMode={() => {}}
          onBulkAddLabel={() => {}}
        />,
      );
      const tips = screen.getAllByRole("button").map((b) => b.getAttribute("data-tip-top")).filter(Boolean);
      expect(tips).toEqual(want.bulk);
    });

    it("the model picker's status pill", async () => {
      await inLanguage(lang);
      const { ModelValidationBadge } = await import("./ChatChips");
      render(<ModelValidationBadge tier="tested" />);
      expect(screen.getByText(want.tested)).toBeInTheDocument();
    });

    it("an approval card's account line, as one sentence", async () => {
      await inLanguage(lang);
      const { ApprovalSeatBadge } = await import("./ApprovalCards");
      const { DefaultAccountLabelsContext } = await import("./approvalToolLabel");
      const { unmount } = render(<ApprovalSeatBadge server="ix" account="elcano" action="run" />);
      expect(screen.getByTestId("approval-seat").textContent).toBe(want.runsAs);
      unmount();
      render(
        <DefaultAccountLabelsContext.Provider value={new Map([["send_grid", "Elcano"]])}>
          <ApprovalSeatBadge server="send_grid" />
        </DefaultAccountLabelsContext.Provider>,
      );
      expect(screen.getByTestId("approval-seat").textContent).toBe(want.sendsAsDefault);
    });
  });
}
