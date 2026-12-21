import { readFileSync } from "node:fs";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, within } from "@testing-library/react";
import { ApprovalCard, approvalCardKind, type ApprovalCardKind } from "./ApprovalCards";
import { hydrateResolvedApproval, parseApprovalResultCardData, type Approval } from "./history";
import type { RecordOutcome, RecordTitles } from "./approvalRecord";
import { labelForModel } from "@/app/lib/modelAliases";

// A record is an approval row for a call that ran without asking: a
// notify-mode record or an Autonomous receipt. No person decided it, so no
// card may read it as one: every card shows it as a record (📓, the muted
// frame, the danger border once its call ran and failed) and says what became
// of the call. Only the generic card used to. The email card had a record's
// words but a send's look ("Email sent ✓" in a person's green frame), the
// connectors card called a connector turned on without asking "Auto-enabled
// MCP connector ✓", and the other cards read a record's status as a person's
// decision ("Connector enablement declined" for a record fleet declined
// because it could not be written, "Approved — outcome not recorded" for one
// whose outcome is unknown, "Task scheduled ✓", "Command executed").
//
// Every card ApprovalCard renders (ApprovalCardKind) is read here with every
// row a record ends as, as the reload hydrates it from
// testdata/contracts/approval-record-outcomes.json, and with every row a
// person decided, which no card may read as a record. CARDS is keyed by the
// kind, so a new kind of card does not compile until it has a row here, and
// then fails until it reads a record through approvalRecord.ts, and only a
// record.

type Entry = {
  name: string;
  status: string;
  result_text: string;
  recorded: boolean;
  flags: { is_err?: boolean; not_run?: boolean; execution_unknown?: boolean; record_running?: boolean };
};

// __dirname, not import.meta.url: under the jsdom environment the latter is
// rewritten to an http URL.
const ENTRIES: Entry[] = JSON.parse(
  readFileSync(path.resolve(__dirname, "../../../../../testdata/contracts/approval-record-outcomes.json"), "utf8"),
);
const RECORDS = ENTRIES.filter((e) => e.recorded);

// Rows a person decided: the contract's decline, and every other way a card a
// person approved or let time out settles. The contract lists only the rows a
// record can be mistaken for, so these are written here: a card that read any
// approved row as a record would pass the records above and fail these.
const DECISIONS: Entry[] = [
  ...ENTRIES.filter((e) => !e.recorded),
  { name: "a person's approval whose call ran", status: "approved", result_text: "Done.", recorded: false, flags: { is_err: false } },
  { name: "a person's approval whose call failed", status: "approved", result_text: "Error: the service refused the request.", recorded: false, flags: { is_err: true } },
  { name: "a person's approval whose outcome is unknown", status: "approved", result_text: "", recorded: false, flags: { execution_unknown: true } },
  {
    name: "a person's approval the run's end kept from running",
    status: "approved",
    result_text: "Not run: the run ended before this call started, so it did nothing.",
    recorded: false,
    flags: { is_err: true, not_run: true },
  },
  {
    name: "a card that timed out",
    status: "rejected",
    result_text: "Approval timed out — auto-denied. The action was not taken.",
    recorded: false,
    flags: {},
  },
];

// What a record's row says became of its call, read from the contract alone
// (not from approvalRecord.ts, which this pins): not run when the server flags
// it or declined it, still running while the server says so (its call has not
// returned: fleet writes a record before its call runs), failed or ran by its
// is_err, and unknown with neither.
function outcomeOf(e: Entry): RecordOutcome {
  if (e.flags.not_run === true || e.status === "rejected") return "not_run";
  if (e.flags.record_running === true) return "running";
  if (e.flags.is_err === true) return "failed";
  if (e.flags.is_err === false) return "ran";
  return "unknown";
}

function titles(subject: string): RecordTitles {
  return {
    running: `${subject} · running without asking`,
    ran: `${subject} · ran without asking`,
    failed: `${subject} · failed`,
    unknown: `${subject} · ran without asking, outcome unknown`,
    not_run: `${subject} · not run`,
  };
}

type Sample = {
  name: string;
  tool: string;
  summary: Record<string, unknown>;
  card?: unknown;
  titles: RecordTitles;
};

const EMAIL_SEND: RecordTitles = {
  running: "Sending without asking…",
  ran: "Email sent without asking",
  failed: "Send failed",
  unknown: "Email may have been sent",
  not_run: "Not sent",
};

const CARDS: Record<ApprovalCardKind, readonly Sample[]> = {
  generic: [
    {
      name: "a bundle's critical tool",
      tool: "mcp_pages_deploy_page",
      summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q3-report" }] },
      titles: titles("Deploy page"),
    },
    {
      name: "a describer's readable card",
      tool: "mcp_deals_update_deal",
      summary: { tool: "mcp_deals_update_deal", args: [{ key: "deal_id", value: "D-1" }] },
      card: { title: "Update 2 deals", items: [{ label: "Deal 1" }, { label: "Deal 2" }] },
      titles: titles("Update 2 deals"),
    },
    {
      name: "chat_patrol's readable card",
      tool: "chat_patrol",
      summary: {
        tool: "chat_patrol",
        args: [{ key: "cron", value: "0 9 * * *" }],
        patrol: { action: "create", kind: "patrol", title: "Morning pacing", cron: "0 9 * * *", timezone: "UTC", prompt: "Check pacing." },
      },
      // Settled, its title names the patrol only (chatPatrolCard.ts).
      titles: titles("The patrol “Morning pacing”"),
    },
    {
      name: "connector_studio",
      tool: "connector_studio",
      summary: { tool: "connector_studio", args: [{ key: "What", value: "Save connector" }] },
      titles: titles("Connector studio"),
    },
  ],
  email: [
    { name: "send_email", tool: "send_email", summary: { to: ["me@example.com"], subject: "Q3 numbers" }, titles: EMAIL_SEND },
    { name: "a bundle's send", tool: "mcp_sendgrid_send_email", summary: { to: ["me@example.com"], subject: "Q3 numbers" }, titles: EMAIL_SEND },
    { name: "preview_email", tool: "preview_email", summary: { to: ["me@example.com"], subject: "Q3 numbers" }, titles: titles("Preview the email") },
  ],
  bash: [{ name: "bash", tool: "bash", summary: { command: "git push origin main" }, titles: titles("Command") }],
  schedule_task: [
    {
      name: "schedule_task",
      tool: "schedule_task",
      summary: { name: "Daily digest", prompt_preview: "Summarize", recurring: true, cron: "0 9 * * *" },
      titles: titles("Schedule task"),
    },
  ],
  manage_tasks: [
    { name: "manage_tasks, a change", tool: "manage_tasks", summary: { action: "update", task_ids: ["t-1"] }, titles: titles("Change scheduled tasks") },
    { name: "manage_tasks, a stop", tool: "manage_tasks", summary: { action: "stop", task_ids: ["t-1"] }, titles: titles("Stop scheduled tasks") },
  ],
  enable_mcp_connectors: [
    { name: "one connector", tool: "enable_mcp_connectors", summary: { labels: ["Gmail"] }, titles: titles("Enable MCP connector") },
    { name: "two connectors", tool: "enable_mcp_connectors", summary: { labels: ["Gmail", "Slack"] }, titles: titles("Enable MCP connectors") },
  ],
  suggest_advanced_model: [
    {
      name: "suggest_advanced_model",
      tool: "suggest_advanced_model",
      summary: { recommend_model: "vendor/big-model", reason: "A harder question." },
      titles: titles(`Switch to ${labelForModel("vendor/big-model")}`),
    },
  ],
};

const SAMPLES = (Object.entries(CARDS) as [ApprovalCardKind, readonly Sample[]][]).flatMap(([kind, samples]) =>
  samples.map((s) => ({ kind, ...s })),
);

// The row as the conversation GET sends it after a reload.
function hydrated(s: Sample, e: Entry): Approval {
  return hydrateResolvedApproval({
    approval_id: "ap-record",
    tool: s.tool,
    summary: s.summary as Approval["summary"],
    card: s.card,
    status: e.status as "approved" | "rejected",
    result_text: e.result_text,
    recorded: e.recorded,
    ...e.flags,
  });
}

function renderCard(approval: Approval) {
  const { container } = render(<ApprovalCard approval={approval} conversationId="conv-1" onResolved={() => {}} />);
  return container.firstElementChild as HTMLElement;
}

afterEach(cleanup);

describe("every card reads a record the same way", () => {
  it("has a card of each kind, each chosen for its tool", () => {
    for (const [kind, samples] of Object.entries(CARDS)) expect([kind, samples.length]).not.toEqual([kind, 0]);
    for (const s of SAMPLES) expect([s.name, approvalCardKind(s.tool)]).toEqual([s.name, s.kind]);
  });

  it("is read with every outcome a record can end as", () => {
    expect(new Set(RECORDS.map(outcomeOf))).toEqual(new Set<RecordOutcome>(["running", "ran", "failed", "unknown", "not_run"]));
  });

  for (const s of SAMPLES) {
    describe(`${s.kind}: ${s.name}`, () => {
      it.each(RECORDS.map((e) => [e.name, e] as const))("%s is a record that says what became of its call", (_, e) => {
        const want = outcomeOf(e);
        const card = renderCard(hydrated(s, e));
        expect(card.dataset.recordOutcome).toBe(want);
        expect(within(card).getByText(s.titles[want])).toBeTruthy();
        expect(within(card).getByText("📓")).toBeTruthy();
        // Muted, like every record; a call that ran and failed takes the
        // danger border so the failure is seen.
        expect(card.style.borderColor).toBe(want === "failed" ? "var(--color-danger-border)" : "var(--color-border-strong)");
        // Never a person's decision, and never a success it did not have.
        expect(card.textContent).not.toMatch(/✓|declined|cancelled|dismissed|not recorded|Approved —/i);
        // A call still running has no outcome yet: the card never says it
        // ran, sent, failed or is unknown.
        if (want === "running") {
          expect(card.textContent).not.toMatch(/ran without asking|sent without asking|failed|outcome unknown|may have been sent/i);
        }
      });

      it.each(DECISIONS.map((e) => [e.name, e] as const))("%s is no record", (_, e) => {
        const card = renderCard(hydrated(s, e));
        expect(card.dataset.recordOutcome).toBeUndefined();
        expect(within(card).queryByText("📓")).toBeNull();
        expect(card.textContent).not.toMatch(/without asking/i);
      });
    });
  }

  it("an email a person approved reads as sent, not as a record", () => {
    const card = renderCard(hydrated(CARDS.email[0], DECISIONS.find((e) => e.status === "approved" && e.flags.is_err === false) as Entry));
    expect(within(card).getByText("Email sent ✓")).toBeTruthy();
    expect(within(card).getByText("📤")).toBeTruthy();
  });

  it("a record whose call returned an outcome card says it ran without asking", () => {
    const resultCard = parseApprovalResultCardData({ outcome: "done", title: "Campaign ID ELC07375 allocated", items: [] });
    const card = renderCard({
      id: "ap-record",
      tool: "mcp_deals_next_campaign_id",
      summary: { tool: "mcp_deals_next_campaign_id", args: [] },
      status: "approved",
      recorded: true,
      resultText: "Ran without asking: this tool is declared notify-mode in the client bundle.",
      resultCard,
    } as Approval);
    expect(card.dataset.recordOutcome).toBe("ran");
    expect(within(card).getByText("Campaign ID ELC07375 allocated · ran without asking")).toBeTruthy();
  });
});

// The titles a person reads on the cards that show records today, in each
// interface language.
describe("a record's title, in each language", () => {
  const cases = {
    es: {
      email: ["Enviando sin preguntar…", "Correo enviado sin preguntar", "Error de envío", "Puede que el correo se haya enviado", "Sin enviar"],
      readable: [
        "Update 2 deals · en ejecución sin preguntar",
        "Update 2 deals · ejecutado sin preguntar",
        "Update 2 deals · fallido",
        "Update 2 deals · ejecutado sin preguntar, resultado desconocido",
        "Update 2 deals · no ejecutado",
      ],
    },
    pt: {
      email: ["Enviando sem perguntar…", "Email enviado sem perguntar", "Falha no envio", "O email pode ter sido enviado", "Não enviado"],
      readable: [
        "Update 2 deals · em execução sem perguntar",
        "Update 2 deals · executado sem perguntar",
        "Update 2 deals · falhou",
        "Update 2 deals · executado sem perguntar, resultado desconhecido",
        "Update 2 deals · não executado",
      ],
    },
  } as const;
  const outcomes: readonly RecordOutcome[] = ["running", "ran", "failed", "unknown", "not_run"];
  const entryFor = (o: RecordOutcome) => RECORDS.find((e) => outcomeOf(e) === o) as Entry;
  for (const lang of ["es", "pt"] as const) {
    it(lang, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { ApprovalCard: Localized } = await import("./ApprovalCards");
        const { hydrateResolvedApproval: hydrate } = await import("./history");
        for (const [key, sample] of [
          ["email", CARDS.email[0]],
          ["readable", CARDS.generic[1]],
        ] as const) {
          outcomes.forEach((o, i) => {
            const e = entryFor(o);
            const approval = hydrate({
              approval_id: "ap-record",
              tool: sample.tool,
              summary: sample.summary as Approval["summary"],
              card: sample.card,
              status: e.status as "approved" | "rejected",
              result_text: e.result_text,
              recorded: true,
              ...e.flags,
            });
            const { container, unmount } = render(<Localized approval={approval} conversationId="conv-1" onResolved={() => {}} />);
            expect(within(container).getByText(cases[lang][key][i])).toBeTruthy();
            unmount();
          });
        }
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});
