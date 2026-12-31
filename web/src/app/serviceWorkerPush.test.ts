import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it, vi } from "vitest";

// public/sw.js is served as-is, not bundled, so these tests evaluate the real
// file against a fake ServiceWorkerGlobalScope and deliver push events to it.
// The server sends only { title, body?, url? } (internal/webpush); the worker
// must render exactly that, and still show something for a payload it cannot
// read.

const SOURCE = readFileSync(resolve(__dirname, "../../public/sw.js"), "utf8");
const ORIGIN = "https://fleet.example.com";

type Listener = (event: unknown) => void;

function loadWorker(language = "en", saved?: string, denyStorage = false, languages?: string[]) {
  const listeners: Record<string, Listener> = {};
  // Each call returns its own promise, so the test can check that exactly
  // that promise was handed to event.waitUntil.
  const showNotification = vi.fn(() => Promise.resolve());
  const scope = {
    location: new URL(`${ORIGIN}/sw.js`),
    navigator: { language, ...(languages ? { languages } : {}) },
    caches: {
      open: vi.fn(async () => {
        if (denyStorage) throw new Error("Storage denied");
        return {
          match: async () => saved ? { text: async () => saved } : undefined,
          put: async (_url: string, response: Response) => { saved = await response.text(); },
        };
      }),
    },
    clients: {},
    skipWaiting: vi.fn(),
    registration: { showNotification },
    addEventListener: (type: string, fn: Listener) => {
      listeners[type] = fn;
    },
  };
  // In a real worker scope `clients`, `location` and `registration` are also
  // bare globals.
  // The script's own notificationPrefixes comes back too, so a test can
  // compare it with the prefixes it pins.
  const { prefixes, bodies } = new Function("self", "clients", "location", "registration", `${SOURCE}\nreturn { prefixes: notificationPrefixes, bodies: notificationBodies };`)(
    scope,
    scope.clients,
    scope.location,
    scope.registration,
  ) as Record<"prefixes" | "bodies", Record<string, Record<string, string>>>;
  return { listeners, showNotification, prefixes, bodies };
}

// push delivers one push event and returns what the worker showed. The
// display must be handed to event.waitUntil: without it the browser may stop
// the worker first, and Chrome then shows its own "updated in the background"
// notice instead.
async function push(data: { json: () => unknown } | undefined, worker = loadWorker()) {
  const waitUntil = vi.fn();
  worker.listeners.push({ data, waitUntil });
  expect(waitUntil).toHaveBeenCalledTimes(1);
  await waitUntil.mock.calls[0][0];
  expect(worker.showNotification).toHaveBeenCalledTimes(1);
  return worker.showNotification.mock.calls[0] as unknown as [string, Record<string, unknown>];
}

// The body of the "Waiting for you: <chat>" push (internal/webpush).
const CHAT_STOPPED = "The chat did not continue on its own.";
// The introduction under the first "Reply finished" pushes.
const REPLY_INTRO = "New: long replies now tell you when they finish. You can turn this off in Settings.";

describe("sw.js push", () => {
  it("restores the saved language after worker restart and keeps user text literal", async () => {
    const [title] = await push({ json: () => ({ title: "✓ Task complete: Save <b>{0}</b> (1m30s)" }) }, loadWorker("en", "es"));
    expect(title).toBe("✓ Tarea completada: Save <b>{0}</b> (1m30s)");
  });

  it("accepts a supported page preference and preserves notification bodies", async () => {
    const worker = loadWorker("es");
    const waitUntil = vi.fn();
    worker.listeners.message({ origin: ORIGIN, data: { type: "fleet-language", language: "pt" }, waitUntil });
    await waitUntil.mock.calls[0][0];
    const [title, options] = await push({ json: () => ({ title: "⚠ Approval needed: send_email", body: "Save" }) }, worker);
    expect(title).toBe("⚠ É necessária aprovação: send_email");
    expect(options.body).toBe("Save");
  });

  it("falls back to the browser if storage is denied and ignores unsupported preferences", async () => {
    const worker = loadWorker("pt-BR", undefined, true);
    const waitUntil = vi.fn();
    worker.listeners.message({ origin: ORIGIN, data: { type: "fleet-language", language: "__proto__" }, waitUntil });
    expect(waitUntil).not.toHaveBeenCalled();
    const [title] = await push({ json: () => ({ title: "✓ Done: Save" }) }, worker);
    expect(title).toBe("✓ Concluído: Save");
  });

  it("walks navigator.languages and supports ru, ar, he, legacy iw, pl, nl, and tr", async () => {
    const [ruTitle] = await push({ json: () => ({ title: "✓ Done: report" }) }, loadWorker("cs-CZ", undefined, true, ["cs-CZ", "ru-RU"]));
    expect(ruTitle).toBe("✓ Готово: report");
    const [arTitle] = await push({ json: () => ({ title: "✓ Done: report" }) }, loadWorker("ar-SA", undefined, true));
    expect(arTitle).toBe("✓ تم: report");
    const [heTitle] = await push({ json: () => ({ title: "✓ Done: report" }) }, loadWorker("iw-IL", undefined, true));
    expect(heTitle).toBe("✓ בוצע: report");
    const [plTitle] = await push({ json: () => ({ title: "✓ Done: report" }) }, loadWorker("pl-PL", undefined, true));
    expect(plTitle).toBe("✓ Gotowe: report");
    const [nlTitle] = await push({ json: () => ({ title: "✓ Done: report" }) }, loadWorker("nl-NL", undefined, true));
    expect(nlTitle).toBe("✓ Klaar: report");
    const [trTitle] = await push({ json: () => ({ title: "✓ Done: report" }) }, loadWorker("tr-TR", undefined, true));
    expect(trTitle).toBe("✓ Tamamlandı: report");
  });

  // A patrol alert's body is one of fleet's own sentences
  // (docs/PATROL-ALERTS.md). The server, the app's catalogs and this file
  // each hold them, so they are compared: a sentence changed in one place
  // would reach the phone in English.
  it("says why a patrol failed in the reader's language, in the app's own words", async () => {
    const go = readFileSync(resolve(__dirname, "../../../internal/httpapi/patrol_alerts.go"), "utf8");
    const causes = [...go.matchAll(/models\.PatrolCause\w+:\s+"([^"]+)",/g)].map((m) => m[1]).sort();
    expect(causes).toHaveLength(11);
    const { bodies, prefixes } = loadWorker();
    expect(Object.keys(bodies).sort()).toEqual(Object.keys(prefixes).sort());
    for (const [language, known] of Object.entries(bodies)) {
      const catalog = JSON.parse(readFileSync(resolve(__dirname, `lib/i18n/${language}.json`), "utf8")) as Record<string, string>;
      expect(Object.keys(known).sort(), language).toEqual([...causes, CHAT_STOPPED, REPLY_INTRO].sort());
      for (const cause of causes) expect(known[cause], `${language}: ${cause}`).toBe(catalog[cause]);
    }
    const [title, options] = await push(
      { json: () => ({ title: "✗ Patrol failed: Deal sweep", body: "The run could not start." }) },
      loadWorker("es"),
    );
    expect([title, options.body]).toEqual(["✗ Patrulla fallida: Deal sweep", "La ejecución no pudo iniciarse."]);
    const [, plain] = await push({ json: () => ({ title: "x", body: "constructor" }) }, loadWorker("es"));
    expect(plain.body).toBe("constructor");
  });

  it("names the chat after a translated prefix, and translates only fleet's own body", async () => {
    const [title, options] = await push(
      { json: () => ({ title: "⏸ Waiting for you: TWC Pilot: Weekly Email", body: CHAT_STOPPED }) },
      loadWorker("es"),
    );
    expect([title, options.body]).toEqual([
      "⏸ Esperando tu respuesta: TWC Pilot: Weekly Email",
      "El chat no continuó automáticamente.",
    ]);
    const [approval, action] = await push(
      { json: () => ({ title: "⚠ Approval needed: Dell pacing", body: "Update deal · PubMatic" }) },
      loadWorker("ja"),
    );
    expect([approval, action.body]).toEqual(["⚠ 承認が必要です：Dell pacing", "Update deal · PubMatic"]);
  });

  // "Waiting for you: " begins the older whole-sentence title, still sent for
  // a chat with no name to show: the shorter prefix must not take it first.
  it("translates the unnamed Waiting for you title whole, in every language", async () => {
    const whole = "⏸ Waiting for you: the chat did not continue on its own";
    const { prefixes, bodies } = loadWorker();
    const go = readFileSync(resolve(__dirname, "../../../internal/webpush/webpush.go"), "utf8");
    for (const sent of [whole, "⏸ Waiting for you: ", CHAT_STOPPED]) expect(go).toContain(`"${sent}"`);
    for (const language of Object.keys(prefixes)) {
      const [title] = await push({ json: () => ({ title: whole }) }, loadWorker(language, undefined, true));
      expect(title, language).toBe(prefixes[language][whole]);
      expect(prefixes[language]["⏸ Waiting for you: "], language).toBeTruthy();
      expect(bodies[language][CHAT_STOPPED], language).toBeTruthy();
    }
  });

  it("translates a finished reply's title, named or not, and its introduction", async () => {
    const whole = "✓ A reply you asked for has finished";
    const go = readFileSync(resolve(__dirname, "../../../internal/webpush/webpush.go"), "utf8");
    for (const sent of ["✓ Reply finished: ", whole, REPLY_INTRO]) expect(go).toContain(`"${sent}"`);
    const [title, options] = await push({ json: () => ({ title: "✓ Reply finished: Dell pacing", body: REPLY_INTRO }) }, loadWorker("es"));
    expect(title).toBe("✓ Respuesta terminada: Dell pacing");
    expect(options.body).toBe("Novedad: las respuestas largas ahora te avisan cuando terminan. Puedes desactivarlo en Configuración.");
    const { prefixes } = loadWorker();
    for (const [language, known] of Object.entries(prefixes)) {
      expect(known["✓ Reply finished: "], language).toBeTruthy();
      expect(known[whole], language).toBeTruthy();
    }
  });

  // The Portuguese prefixes are Brazilian Portuguese, as pt.json is (#2463).
  // "⏸ A aguardar a sua resposta" and "✗ Tarefa falhada" outlived that move
  // (FU-86), and tools/check-localizations.cjs reads catalogs, not this
  // file, so every Portuguese prefix is pinned here, and a prefix sw.js
  // adds fails the first case until it is pinned too.
  const PT_PREFIXES: [string, string][] = [
    ["✓ Task complete: ", "✓ Tarefa concluída: "],
    ["✗ Task failed: ", "✗ Falha na tarefa: "],
    ["⚠ Blocked: ", "⚠ Bloqueada: "],
    ["⚠ Budget alert: ", "⚠ Alerta de orçamento: "],
    ["⏸ Budget limit reached: ", "⏸ Limite do orçamento atingido: "],
    ["✎ Progress note: ", "✎ Nota de progresso: "],
    ["⏸ Waiting for your answer: ", "⏸ Aguardando sua resposta: "],
    ["⚠ Approval needed: ", "⚠ É necessária aprovação: "],
    ["✗ Not applied: ", "✗ Não aplicado: "],
    ["⚠ May have been applied, please check: ", "⚠ Pode ter sido aplicado, verifique: "],
    ["✓ Done: ", "✓ Concluído: "],
    ["✓ Reply finished: ", "✓ Resposta concluída: "],
    ["✓ A reply you asked for has finished", "✓ Uma resposta que você pediu foi concluída"],
    ["✗ Patrol failed: ", "✗ Falha na patrulha: "],
    ["⚠ Patrol needs attention: ", "⚠ A patrulha precisa de atenção: "],
    ["⏸ Patrol paused after repeated failures: ", "⏸ Patrulha pausada após falhas repetidas: "],
    ["✗ Timer failed: ", "✗ Falha no temporizador: "],
    ["⚠ Timer needs attention: ", "⚠ O temporizador precisa de atenção: "],
    ["⏸ Waiting for you: ", "⏸ Aguardando sua resposta: "],
    ["⏸ Waiting for you: the chat did not continue on its own", "⏸ Aguardando sua resposta: a conversa não continuou automaticamente"],
  ];

  it("pins every Portuguese prefix sw.js has", () => {
    expect(loadWorker("pt-BR").prefixes.pt).toEqual(Object.fromEntries(PT_PREFIXES));
  });

  it.each(PT_PREFIXES)("shows %j in Brazilian Portuguese", async (english, portuguese) => {
    // A prefix is followed by a name; the others are whole titles.
    const name = english.endsWith(": ") ? "report" : "";
    const [title] = await push({ json: () => ({ title: english + name }) }, loadWorker("pt-BR", undefined, true));
    expect(title).toBe(portuguese + name);
  });

  it.each(["https://untrusted.example", "https://fleet.example.com.untrusted.example", "null", "", undefined])(
    "ignores a language message from untrusted origin %s",
    async (origin) => {
      const worker = loadWorker("en", "es");
      const waitUntil = vi.fn();
      worker.listeners.message({ origin, data: { type: "fleet-language", language: "pt" }, waitUntil });
      expect(waitUntil).not.toHaveBeenCalled();
      const [title] = await push({ json: () => ({ title: "✓ Done: Save" }) }, worker);
      expect(title).toBe("✓ Hecho: Save");
    },
  );

  it("leaves unknown notification titles unchanged", async () => {
    const [title] = await push({ json: () => ({ title: "Save" }) }, loadWorker("es"));
    expect(title).toBe("Save");
  });

  it("shows the payload's title and body, with the app icon and the link to open", async () => {
    const [title, options] = await push({
      json: () => ({
        title: "✓ Task complete: nightly report (1m30s)",
        body: "short body",
        url: `${ORIGIN}/orchestrator/tasks/t-1`,
      }),
    });
    expect(title).toBe("✓ Task complete: nightly report (1m30s)");
    expect(options).toEqual({
      body: "short body",
      icon: "/app-icons/icon-192.png",
      data: { url: `${ORIGIN}/orchestrator/tasks/t-1` },
    });
  });

  it("links to the app when the payload names no link", async () => {
    const [, options] = await push({ json: () => ({ title: "⚠ Approval needed: send_email" }) });
    expect(options.data).toEqual({ url: ORIGIN });
    expect(options.body).toBe("");
  });

  it("renders nothing but title, body and link, whatever else a payload carries", async () => {
    const [title, options] = await push({
      json: () => ({ title: "t", url: `${ORIGIN}/chat?c=1`, message: "model output", tag: "x" }),
    });
    expect(title).toBe("t");
    expect(options).toEqual({
      body: "",
      icon: "/app-icons/icon-192.png",
      data: { url: `${ORIGIN}/chat?c=1` },
    });
  });

  it("still shows a generic Fleet notification for a payload it cannot read", async () => {
    const [title, options] = await push({
      json: () => {
        throw new SyntaxError("not JSON");
      },
    });
    expect(title).toBe("Fleet");
    expect(options).toEqual({ body: "", icon: "/app-icons/icon-192.png", data: { url: ORIGIN } });
  });

  it("shows a generic Fleet notification for a push with no data", async () => {
    const [title, options] = await push(undefined);
    expect(title).toBe("Fleet");
    expect(options).toEqual({ body: "", icon: "/app-icons/icon-192.png", data: { url: ORIGIN } });
  });
});
