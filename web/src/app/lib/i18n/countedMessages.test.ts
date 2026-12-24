import { afterEach, describe, expect, it, vi } from "vitest";

// QA #2102 (FU-47): a count decides the words around it in Spanish and
// Portuguese — the noun, its article, the participle and the verb. Messages
// written once for every count read "2 chats compartidos pasará a Solo tú" and
// "1 conversa … serão movidos". Each message family below is pinned at 1 and
// at 2 (and, where a sentence has two counts, at each combination), in every
// interface language. The source check (tools/check-localizations.cjs) keeps
// new messages from being written once for every count.
afterEach(() => {
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

async function modules(lang: string) {
  window.history.replaceState(null, "", `/?lang=${lang}`);
  vi.resetModules();
  return {
    psd: await import("@/app/chat/ui/ProjectSettingsDialog"),
    cap: await import("@/app/shared/ui/AgentCapacityIndicator"),
    an: await import("@/app/chat/ui/approvalNarrowing"),
    ts: await import("@/app/chat/ui/teamSharing"),
    tp: await import("@/app/chat/ui/toolsPicker"),
    mm: await import("@/app/shared/memories/memoryStatus"),
    cron: await import("@/app/shared/lib/cron"),
    er: await import("@/app/shared/lib/emailTemplateRules"),
    al: await import("@/app/settings/admin/lib"),
    cr: await import("@/app/shared/lib/credits"),
    pb: await import("@/app/chat/ui/PatrolBanner"),
    pd: await import("@/app/chat/ui/PatrolsDialog"),
    i18n: await import("@/app/lib/i18n"),
  };
}
type Modules = Awaited<ReturnType<typeof modules>>;

const base = { memories: 0, chats: 3, members: 2, team_shared_chats: 0 };
const capacity = (inUse: number) => ({ total: 4, in_use: inUse, available: 4 - inUse, scheduled: 0, interactive: inUse, scheduled_max: 2 });
const now = () => Math.floor(Date.now() / 1000);
type Cadence = Parameters<Modules["pb"]["formatScheduleCadence"]>[0];
const cadence = (cron: string) => ({ kind: "patrol", cron }) as Cadence;

const families: [string, (m: Modules) => unknown[], Record<"en" | "es" | "pt", unknown[]>][] = [
  [
    "making a shared project private: both counts (shared chats; teammates' chats and teammates)",
    (m) => [
      m.psd.makePrivateImpactText({ ...base, team_shared_chats: 1, chats_from_teammates: 1, teammates_with_chats: 1 }),
      m.psd.makePrivateImpactText({ ...base, team_shared_chats: 2, chats_from_teammates: 3, teammates_with_chats: 2 }),
      m.psd.makePrivateImpactText({ ...base, team_shared_chats: 0, chats_from_teammates: 2, teammates_with_chats: 1 }),
      m.psd.makePrivateImpactText({ ...base, team_shared_chats: 2, chats_from_teammates: 2, teammates_with_chats: null }),
    ],
    {
      en: [
        "1 shared chat will become Only you, and 1 chat from 1 teammate will move to their unfiled chats, where it can expire.",
        "2 shared chats will become Only you, and 3 chats from 2 teammates will move to their unfiled chats, where they can expire.",
        "2 chats from 1 teammate will move to their unfiled chats, where they can expire.",
        "2 shared chats will become Only you, and 2 chats from teammates will move to their unfiled chats, where they can expire.",
      ],
      es: [
        "1 chat compartido pasará a Solo tú, y 1 chat de 1 compañero de equipo se moverá a sus chats sin proyecto, donde puede caducar.",
        "2 chats compartidos pasarán a Solo tú, y 3 chats de 2 compañeros de equipo se moverán a sus chats sin proyecto, donde pueden caducar.",
        "2 chats de 1 compañero de equipo se moverán a sus chats sin proyecto, donde pueden caducar.",
        "2 chats compartidos pasarán a Solo tú, y 2 chats de compañeros de equipo se moverán a sus chats sin proyecto, donde pueden caducar.",
      ],
      pt: [
        "1 chat compartilhado passará a Apenas você, e 1 chat de 1 colega de equipe será movido para os seus chats sem projeto, onde poderá expirar.",
        "2 chats compartilhados passarão a Apenas você, e 3 chats de 2 colegas de equipe serão movidos para os seus chats sem projeto, onde poderão expirar.",
        "2 chats de 1 colega de equipe serão movidos para os seus chats sem projeto, onde poderão expirar.",
        "2 chats compartilhados passarão a Apenas você, e 2 chats de colegas de equipe serão movidos para os seus chats sem projeto, onde poderão expirar.",
      ],
    },
  ],
  [
    "deleting a project: the chats' count and the people's count",
    (m) => [
      m.psd.deleteChatsText({ ...base, chats: 1, members: 1 }),
      m.psd.deleteChatsText({ ...base, chats: 2, members: 3 }),
      m.psd.deleteChatsText({ ...base, chats: 2, members: 1 }),
      m.psd.deleteChatsText({ ...base, chats: 1, members: 3 }),
    ],
    {
      en: [
        "1 chat from 1 person leaves the project and becomes temporary. It expires unless someone pins it.",
        "2 chats from 3 people leave the project and become temporary. They expire unless someone pins them.",
        "2 chats from 1 person leave the project and become temporary. They expire unless someone pins them.",
        "1 chat from 3 people leaves the project and becomes temporary. It expires unless someone pins it.",
      ],
      es: [
        "1 chat de 1 persona sale del proyecto y pasa a ser temporal. Caducará si nadie lo fija.",
        "2 chats de 3 personas salen del proyecto y pasan a ser temporales. Caducarán si nadie los fija.",
        "2 chats de 1 persona salen del proyecto y pasan a ser temporales. Caducarán si nadie los fija.",
        "1 chat de 3 personas sale del proyecto y pasa a ser temporal. Caducará si nadie lo fija.",
      ],
      pt: [
        "1 chat de 1 pessoa sai do projeto e torna-se temporário. Expira se ninguém o fixar.",
        "2 chats de 3 pessoas saem do projeto e tornam-se temporários. Expiram se ninguém os fixar.",
        "2 chats de 1 pessoa saem do projeto e tornam-se temporários. Expiram se ninguém os fixar.",
        "1 chat de 3 pessoas sai do projeto e torna-se temporário. Expira se ninguém o fixar.",
      ],
    },
  ],
  [
    "agents busy, and a pool of one",
    (m) => [
      m.cap.capacitySummary(capacity(1)),
      m.cap.capacitySummary(capacity(2)),
      m.cap.capacitySummary({ ...capacity(1), total: 1, available: 0 }),
    ],
    {
      en: [
        "1 of 4 agents busy",
        "2 of 4 agents busy",
        "The agent is busy",
      ],
      es: [
        "1 agente ocupado de 4",
        "2 de 4 agentes ocupados",
        "El agente está ocupado",
      ],
      pt: [
        "1 agente ocupado de 4",
        "2 de 4 agentes ocupados",
        "O agente está ocupado",
      ],
    },
  ],
  [
    "a narrowed approval's scope: the selected count and the left-out count",
    (m) => [m.an.coversOnlyText(1, 1), m.an.coversOnlyText(2, 2), m.an.coversOnlyText(1, 2), m.an.coversOnlyText(2, 1)],
    {
      en: [
        "Covers only the 1 selected; 1 left out of the call.",
        "Covers only the 2 selected; 2 left out of the call.",
        "Covers only the 1 selected; 2 left out of the call.",
        "Covers only the 2 selected; 1 left out of the call.",
      ],
      es: [
        "Solo incluye el seleccionado; 1 queda fuera de la llamada.",
        "Solo incluye los 2 seleccionados; 2 quedan fuera de la llamada.",
        "Solo incluye el seleccionado; 2 quedan fuera de la llamada.",
        "Solo incluye los 2 seleccionados; 1 queda fuera de la llamada.",
      ],
      pt: [
        "Inclui apenas o selecionado; 1 fica de fora da chamada.",
        "Inclui apenas os 2 selecionados; 2 ficam de fora da chamada.",
        "Inclui apenas o selecionado; 2 ficam de fora da chamada.",
        "Inclui apenas os 2 selecionados; 1 fica de fora da chamada.",
      ],
    },
  ],
  [
    "selected of a total",
    (m) => [m.an.selectedCountText(1, 3), m.an.selectedCountText(2, 3)],
    {
      en: [
        "1 of 3 selected",
        "2 of 3 selected",
      ],
      es: [
        "1 de 3 seleccionado",
        "2 de 3 seleccionados",
      ],
      pt: [
        "1 de 3 selecionado",
        "2 de 3 selecionados",
      ],
    },
  ],
  [
    "shared files that stop being shared",
    (m) => [m.ts.sharedFilesStopText(1), m.ts.sharedFilesStopText(2)],
    {
      en: [
        "1 shared file will stop being shared too.",
        "2 shared files will stop being shared too.",
      ],
      es: [
        "1 archivo compartido también dejará de compartirse.",
        "2 archivos compartidos también dejarán de compartirse.",
      ],
      pt: [
        "1 arquivo compartilhado também deixará de ser compartilhado.",
        "2 arquivos compartilhados também deixarão de ser compartilhados.",
      ],
    },
  ],
  [
    "files shared of a total",
    (m) => [m.ts.sharedOfTotalText(1, 3), m.ts.sharedOfTotalText(2, 3)],
    {
      en: [
        "1 of 3 files shared",
        "2 of 3 files shared",
      ],
      es: [
        "1 archivo compartido de 3",
        "2 de 3 archivos compartidos",
      ],
      pt: [
        "1 arquivo compartilhado de 3",
        "2 de 3 arquivos compartilhados",
      ],
    },
  ],
  [
    "connections switched on",
    (m) => [m.tp.onCountText(1), m.tp.onCountText(2)],
    {
      en: [
        "1 on",
        "2 on",
      ],
      es: [
        "1 activada",
        "2 activadas",
      ],
      pt: [
        "1 ativada",
        "2 ativadas",
      ],
    },
  ],
  [
    "connections switched on, of a total (the Tools library)",
    (m) => [m.i18n.t("1 of {1} on", [1, 3]), m.i18n.t("{0} of {1} on", [2, 3])],
    {
      en: [
        "1 of 3 on",
        "2 of 3 on",
      ],
      es: [
        "1 de 3 activada",
        "2 de 3 activadas",
      ],
      pt: [
        "1 de 3 ativada",
        "2 de 3 ativadas",
      ],
    },
  ],
  [
    "what a chat is given of the memories",
    (m) => [
      m.mm.memorySummaryText({ active: 2, always: 1, relevance: 1, expired: 1, retired: 0, team: 0, auto: 0 }, 50),
      m.mm.memorySummaryText({ active: 1, always: 2, relevance: 3, expired: 2, retired: 0, team: 0, auto: 0 }, 50),
    ],
    {
      en: [
        "2 active memories · up to 50 injected per chat: 1 always included, 1 matched by relevance · 1 expired memory",
        "1 active memory · up to 50 injected per chat: 2 always included, 3 matched by relevance · 2 expired memories",
      ],
      es: [
        "2 recuerdos activos · hasta 50 por chat: 1 siempre incluido, 1 elegido por relevancia · 1 recuerdo caducado",
        "1 recuerdo activo · hasta 50 por chat: 2 siempre incluidos, 3 elegidos por relevancia · 2 recuerdos caducados",
      ],
      pt: [
        "2 memórias ativas · até 50 por conversa: 1 sempre incluída, 1 escolhida por relevância · 1 memória expirada",
        "1 memória ativa · até 50 por conversa: 2 sempre incluídas, 3 escolhidas por relevância · 2 memórias expiradas",
      ],
    },
  ],
  [
    "a schedule: lists, one o'clock and steps of 1",
    (m) => [
      "0,30 * * * *", "0 9 1,15 * *", "0 9 15 * *", "30 1 * * *", "5 1,13 * * *", "5 13,1 * * *",
      "*/1 * * * *", "0 9 */1 * *", "* 1 * * *", "*/5 1 * * *", "15 1-5 * * *",
    ].map((c) => m.cron.describeCronExpression(c)),
    {
      en: [
        "At minutes 0 and 30 of every hour",
        "At 09:00, on the 1st and 15th of each month",
        "At 09:00, on the 15th of the month",
        "At 01:30",
        "At 01:05 and at 13:05",
        "At 13:05 and at 01:05",
        "Every minute",
        "At 09:00, every day",
        "Every minute between 01:00 and 01:59",
        "Every 5 minutes between 01:00 and 01:59",
        "At minute 15 past every hour from 01:00 through 05:59",
      ],
      es: [
        "En los minutos 0 y 30 de cada hora",
        "A las 09:00, los días 1 y 15 de cada mes",
        "A las 09:00, el 15 de cada mes",
        "A la 01:30",
        "A la 01:05 y a las 13:05",
        "A las 13:05 y a la 01:05",
        "Cada minuto",
        "A las 09:00, cada día",
        "Cada minuto entre la 01:00 y la 01:59",
        "Cada 5 minutos entre la 01:00 y la 01:59",
        "En el minuto 15 de cada hora desde la 01:00 hasta las 05:59",
      ],
      pt: [
        "Nos minutos 0 e 30 de cada hora",
        "Às 09:00, nos dias 1 e 15 de cada mês",
        "Às 09:00, no dia 15 de cada mês",
        "À 01:30",
        "À 01:05 e às 13:05",
        "Às 13:05 e à 01:05",
        "A cada minuto",
        "Às 09:00, todos os dias",
        "A cada minuto entre a 01:00 e a 01:59",
        "A cada 5 minutos entre a 01:00 e a 01:59",
        "No minuto 15 de cada hora, da 01:00 às 05:59",
      ],
    },
  ],
  [
    "a patrol's cadence at one o'clock and at another hour",
    (m) => ["30 1 * * *", "30 1 * * 1-5", "30 13 * * *", "30 13 * * 1-5"].map((c) => m.pb.formatScheduleCadence(cadence(c))),
    {
      en: [
        "Daily at 01:30",
        "Weekdays at 01:30",
        "Daily at 13:30",
        "Weekdays at 13:30",
      ],
      es: [
        "Cada día a la 01:30",
        "De lunes a viernes a la 01:30",
        "Cada día a las 13:30",
        "De lunes a viernes a las 13:30",
      ],
      pt: [
        "Todos os dias à 01:30",
        "De segunda a sexta à 01:30",
        "Todos os dias às 13:30",
        "De segunda a sexta às 13:30",
      ],
    },
  ],
  [
    "an email template's limits",
    (m) => [m.er.limitPhrases({ max_words: 1, max_rows: 1 }), m.er.limitPhrases({ max_words: 2, max_rows: 2 })],
    {
      en: [
        ["Up to 1 word", "Up to 1 row"],
        ["Up to 2 words", "Up to 2 rows"],
      ],
      es: [
        ["Hasta 1 palabra", "Hasta 1 fila"],
        ["Hasta 2 palabras", "Hasta 2 filas"],
      ],
      pt: [
        ["Até 1 palavra", "Até 1 linha"],
        ["Até 2 palavras", "Até 2 linhas"],
      ],
    },
  ],
  [
    "days ago",
    (m) => [m.al.formatAgo(now() - 86400 - 5), m.al.formatAgo(now() - 2 * 86400 - 5)],
    {
      en: [
        "1d ago",
        "2d ago",
      ],
      es: [
        "hace 1 día",
        "hace 2 días",
      ],
      pt: [
        "há 1 dia",
        "há 2 dias",
      ],
    },
  ],
  [
    "credits",
    (m) => [m.cr.formatCredits(1, 0), m.cr.formatCredits(2, 0), m.cr.formatCredits(1)],
    {
      en: [
        "1 credit",
        "2 credits",
        "1.00 credits",
      ],
      es: [
        "1 crédito",
        "2 créditos",
        "1,00 créditos",
      ],
      pt: [
        "1 crédito",
        "2 créditos",
        "1,00 créditos",
      ],
    },
  ],
];

describe("a counted message agrees with its count, in each language", () => {
  describe.each(families)("%s", (_title, render, expected) => {
    it.each(["en", "es", "pt"] as const)("%s", async (lang) => {
      expect(render(await modules(lang))).toEqual(expected[lang]);
    });
  });
});

describe("a one-shot timer due today takes the hour's article", () => {
  afterEach(() => vi.useRealTimers());
  // 00:30 local: one o'clock and 13:00 are both still today.
  const at = (hour: number) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(2026, 5, 10, 0, 30));
    return (hour * 60 + 5 - 30) * 60;
  };
  const time = (hour: number, lang: string) => new Date(2026, 5, 10, hour, 5).toLocaleTimeString(lang, { hour: "numeric", minute: "2-digit" });
  it.each([
    ["en", "Runs once · today at {t1}", "Runs once · today at {t13}"],
    ["es", "Se ejecuta una vez · hoy a la {t1}", "Se ejecuta una vez · hoy a las {t13}"],
    ["pt", "Executa uma vez · hoje à {t1}", "Executa uma vez · hoje às {t13}"],
  ] as const)("%s", async (lang, one, other) => {
    const m = await modules(lang);
    const fill = (text: string) => text.replace("{t1}", time(1, lang)).replace("{t13}", time(13, lang));
    expect(m.pd.formatRunOnce(at(1))).toBe(fill(one));
    expect(m.pd.formatRunOnce(at(13))).toBe(fill(other));
  });
});
