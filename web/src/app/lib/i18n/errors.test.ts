import { expect, it } from "vitest";
import { localizeError, localizeServerMessage } from "./errors";

it("localizes known HTTP errors and preserves unknown diagnostic content", () => {
  expect(localizeError("File not found", "es")).toBe("No se encontró el archivo");
  expect(localizeError("Invalid task ID", "pt")).toBe("Identificador de tarefa inválido");
  expect(localizeError("Save", "es")).toBe("Save");
  expect(localizeError("File not found", "en")).toBe("File not found");
});

it("preserves captured filenames, markup and slot-looking values without recursion", () => {
  // The handler formats the filename with %q, so it arrives quoted.
  const value = '"<img src=x>{1}.csv"';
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

// #2105 QA: saving the monthly spend limit (Analytics) or a setting on
// Settings → Admin → Features showed the server's refusal in English. It is
// http.Error's body, so it ends with a newline, and it is two messages in
// one: the settings service's "invalid setting value: %w" around the
// registry's own refusal.
it("translates a settings refusal, its trailing newline and the refusal it wraps", () => {
  expect(localizeError('invalid setting value: monthly_soft_spend_limit_usd: invalid number "abc"\n', "es")).toBe(
    'valor de configuración no válido: monthly_soft_spend_limit_usd: número "abc" no válido',
  );
  expect(
    localizeError(
      "invalid setting value: monthly_soft_spend_limit_usd: -5 is out of range (must be between 1 and 1000000 (or exactly 0))\n",
      "pt",
    ),
  ).toBe(
    "valor de definição inválido: monthly_soft_spend_limit_usd: -5 está fora do intervalo (tem de estar entre 1 e 1000000, ou ser exatamente 0)",
  );
  expect(localizeError("invalid setting value: approval_timeout_seconds: 5 is out of range (must be between 60 and 604800)", "es")).toBe(
    "valor de configuración no válido: approval_timeout_seconds: 5 está fuera del intervalo (debe estar entre 60 y 604800)",
  );
  expect(localizeError("Admin access required\n", "pt")).toBe(localizeError("Admin access required", "pt"));
  expect(localizeError("Admin access required\n", "pt")).not.toBe("Admin access required");
  // English, and an unknown message, are left exactly as they came.
  expect(localizeError("invalid setting value: x: invalid number \"1\"\n", "en")).toBe("invalid setting value: x: invalid number \"1\"\n");
  expect(localizeError("something else entirely\n", "es")).toBe("something else entirely\n");
});

it("translates a refusal wrapped three deep, and leaves an unknown inner error literal", () => {
  expect(
    localizeError(
      "apply guardrail_mode: guardrail mode block requires guardrail_url: guardrail detector URL is required",
      "es",
    ),
  ).toBe(
    "no se pudo aplicar guardrail_mode: el modo de protección block requiere guardrail_url: se requiere la URL del detector de protección",
  );
  expect(localizeError("apply guardrail_url: dial tcp: connection refused", "pt")).toBe(
    "não foi possível aplicar guardrail_url: dial tcp: connection refused",
  );
});

it("translates budget and admin user refusals from outside the handlers", () => {
  expect(localizeError('scope must be one of user|key (got "team")', "es")).toBe(
    'el ámbito debe ser user|key (se recibió "team")',
  );
  expect(
    localizeError(
      'no account with email "ghost@example.com": a user budget\'s principal_id is an existing account\'s email (Settings → Admin → Users)',
      "pt",
    ),
  ).toBe(
    'não existe nenhuma conta com o email "ghost@example.com": o principal_id do orçamento de um utilizador é o email de uma conta existente (Definições → Administração → Utilizadores)',
  );
  expect(localizeError("team name must not contain control characters", "es")).toBe(
    "el nombre del equipo no puede contener caracteres de control",
  );
  expect(localizeError('tag "A B" contains invalid character " " (allowed: a-z, 0-9, \'-\', \'.\')', "pt")).toBe(
    'a etiqueta "A B" contém o caráter inválido " " (são permitidos: a-z, 0-9, \'-\', \'.\')',
  );
});

it("translates inside a wrapped error only what is Fleet's own, not a tool's text that ends the same way", () => {
  // "%s is required" would match the identity provider's own words here.
  const oidc = localizeError("OIDC discovery failed: 400 Bad Request: issuer is required", "es");
  expect(oidc).not.toMatch(/^OIDC discovery failed/);
  expect(oidc).toMatch(/: 400 Bad Request: issuer is required$/);
  // A doctor detail carries podman's output, never translated.
  const podman = "Error: crun: the requested cgroup controller `pids` is not available: OCI runtime error";
  expect(localizeServerMessage(`fleet-sandbox:latest not runnable: ${podman}`, "es")).toContain(podman);
});

it("translates the Users delete refusal and a chat turn refused for its model", () => {
  expect(
    localizeError(
      "this account still owns team-shared projects (Q3 plan, Ops) — transfer them to another member first, then delete the account",
      "es",
    ),
  ).toBe(
    "esta cuenta aún es propietaria de proyectos compartidos con el equipo (Q3 plan, Ops): transfiérelos primero a otro miembro y después elimina la cuenta",
  );
  expect(
    localizeError(
      'resolve model: no configured provider serves model "acme/x1"; choose a workspace model using <provider-name>/<model>, or ask an admin to configure its provider in Settings → Admin → Model providers',
      "pt",
    ),
  ).toBe(
    'não foi possível resolver o modelo: nenhum fornecedor configurado disponibiliza o modelo "acme/x1"; escolha um modelo da área de trabalho com <provider-name>/<model> ou peça a um administrador para configurar o respetivo fornecedor em Definições → Administração → Fornecedores de modelos',
  );
  expect(localizeError('model "gpt-x" not allowed in lockdown mode', "es")).toBe('modelo "gpt-x" no permitido en modo de bloqueo');
});

it("lets a quoted value hold the words that follow it, and reads a refusal four levels deep", () => {
  // %q is the filename, and the name itself holds " is ".
  expect(localizeError('"what is new.pdf" is 12 MB — over this server\'s 10 MB per-file upload limit', "es")).toBe(
    '"what is new.pdf" ocupa 12 MB; supera el límite de subida por archivo de 10 MB de este servidor',
  );
  expect(localizeError('item 3: item "chat-1": invalid sidebar layout: label is longer than 60 characters', "pt")).not.toMatch(
    /invalid sidebar layout|label is longer/,
  );
  // A name in a refusal is the person's own words, never a message.
  expect(localizeError("this account still owns team-shared projects (not found) — transfer them to another member first, then delete the account", "es")).toBe(
    "esta cuenta aún es propietaria de proyectos compartidos con el equipo (not found): transfiérelos primero a otro miembro y después elimina la cuenta",
  );
  // What a teammate sees of someone else's failed turn.
  expect(localizeError("Turn failed.", "pt")).not.toBe("Turn failed.");
});

it("knows a refusal whose reason is a constant passed as a value", () => {
  expect(
    localizeError(
      'participant "bad\\@x": a participant may not hold a control or format character, a backslash, or a look-alike of an ASCII letter',
      "pt",
    ),
  ).toBe(
    'participante "bad\\@x": um participante não pode conter um caráter de controlo ou de formatação, uma barra invertida nem um caráter que imite uma letra ASCII',
  );
  expect(
    localizeError("email has a character an address may not hold: a control or format character, or a look-alike of an ASCII letter", "es"),
  ).not.toMatch(/^email has/);
});
