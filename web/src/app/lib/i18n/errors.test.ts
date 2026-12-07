import { expect, it } from "vitest";
import { localizeError, localizeServerMessage } from "./errors";

it("localizes known HTTP errors and preserves unknown diagnostic content", () => {
  expect(localizeError("File not found", "es")).toBe("No se encontró el archivo");
  expect(localizeError("Invalid task ID", "pt")).toBe("Identificador de tarefa inválido");
  expect(localizeError("Save", "es")).toBe("Save");
  expect(localizeError("File not found", "en")).toBe("File not found");
});

it("preserves captured filenames, markup and slot-looking values without recursion", () => {
  const value = "<img src=x>{1}.csv";
  expect(localizeError(`${value} is over this server's 10 MB upload limit`, "es"))
    .toBe(`${value} supera el límite de subida de 10 MB de este servidor`);
  expect(localizeError("3 items, over the 2-item limit", "pt"))
    .toBe("3 elementos; excede o limite de 2 elementos");
  expect(localizeError("many items, over the two-item limit", "es"))
    .toBe("many items, over the two-item limit");
});

it("bounds matching and leaves a long unknown server response unchanged", () => {
  const diagnostic = "A".repeat(5000) + " is required";
  expect(localizeError(diagnostic, "es")).toBe(diagnostic);
});

it("localizes owned diagnostics separately from arbitrary error or user content", () => {
  expect(localizeServerMessage("unit fleet", "pt")).toBe("unidade fleet");
  expect(localizeServerMessage("run on the box: journalctl -u fleet -n 100", "es"))
    .toBe("ejecuta en el servidor: journalctl -u fleet -n 100");
  expect(localizeServerMessage("pricing for model my/model is unknown; cost fields are null. Add the slug to agentcore.KnownModelPricing to get a cost estimate.", "es"))
    .toContain("modelo my/model");
  expect(localizeError("unit fleet", "pt")).toBe("unit fleet");
  expect(localizeError("my task is active", "es")).toBe("my task is active");
});

it("translates an account deletion's refusals and its warnings of steps left", () => {
  expect(
    localizeError("some of the account's requests or turns are still running; nothing was deleted; try again", "es"),
  ).toBe("algunas solicitudes o turnos de la cuenta siguen en curso; no se eliminó nada; inténtalo de nuevo");
  expect(localizeError("a deletion of this account is already running", "pt")).toBe(
    "já está em curso uma eliminação desta conta",
  );
  expect(
    localizeError("removing the account's uploads failed: disk full; the server's hourly maintenance pass tries again", "pt"),
  ).toBe("não foi possível eliminar os ficheiros carregados da conta: disk full; a manutenção horária do servidor volta a tentar");
});

it("translates the archived chat refusals of starting, resuming and running a patrol", () => {
  expect(localizeError("this chat is archived; unarchive it before starting a patrol or timer", "es"))
    .toBe("este chat está archivado; desarchívalo antes de iniciar una patrulla o un temporizador");
  expect(localizeError("this chat is archived; unarchive it before starting a patrol or timer", "pt"))
    .toBe("este chat está arquivado; desarquive-o antes de iniciar uma patrulha ou um temporizador");
  expect(localizeError("this chat is archived; unarchive it before running a patrol or timer", "es"))
    .toBe("este chat está archivado; desarchívalo antes de ejecutar una patrulla o un temporizador");
});

// A patrol form now refuses these before sending; a refusal that still gets
// through (a zone only the browser knows, a clock change since) is shown in
// the person's language, after the Launchpad's "Could not arm the patrol:".
it("translates the chat-schedule store's refusals", () => {
  expect(localizeError("invalid chat schedule: patrol cadence must be at least 5m0s between runs", "es")).toBe(
    "programación de chat no válida: la patrulla debe dejar al menos 5m0s entre ejecuciones",
  );
  expect(localizeError('invalid chat schedule: invalid timezone "Mars/Olympus"', "pt")).toBe(
    'agendamento de chat inválido: fuso horário "Mars/Olympus" inválido',
  );
  expect(localizeError('invalid chat schedule: cron expression "0 9 30 2 *" never fires', "es")).toBe(
    'programación de chat no válida: la expresión cron "0 9 30 2 *" nunca se activa',
  );
  expect(localizeError("invalid chat schedule: duration_seconds must be between 10 and 2592000", "pt")).toBe(
    "agendamento de chat inválido: duration_seconds tem de estar entre 10 e 2592000",
  );
});

// Saving a persona checks its suggested patrols with the same rules, and puts
// the schedule's refusal inside the persona's; the persona store's own
// refusals reach Settings → Personas as they are too.
it("translates the persona store's refusals, a patrol's schedule included", () => {
  expect(
    localizeError('invalid persona: patrol "Morning sweep": patrol cadence must be at least 5m0s between runs', "es"),
  ).toBe('perfil no válido: patrulla "Morning sweep": la patrulla debe dejar al menos 5m0s entre ejecuciones');
  expect(localizeError('invalid persona: patrol "Desk: EU": invalid timezone "Mars/Olympus"', "pt")).toBe(
    'perfil inválido: patrulha "Desk: EU": fuso horário "Mars/Olympus" inválido',
  );
  expect(localizeError("invalid persona: patrol 2 needs a title", "es")).toBe(
    "perfil no válido: la patrulla 2 necesita un título",
  );
  expect(localizeError("invalid persona: you can keep at most 20 personas; delete one first", "pt")).toBe(
    "perfil inválido: pode ter no máximo 20 perfis; elimine um primeiro",
  );
});
