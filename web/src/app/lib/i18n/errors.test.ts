import { readFileSync } from "node:fs";
import path from "node:path";
import { expect, it } from "vitest";
import { localizeError, localizeProbeDetail, localizeServerMessage } from "./errors";
import { LANGUAGES } from "./index";

it("localizes known HTTP errors and preserves unknown diagnostic content", () => {
  expect(localizeError("File not found", "es")).toBe("No se encontró el archivo");
  expect(localizeError("Invalid task ID", "pt")).toBe("Identificador de tarefa inválido");
  expect(localizeError("Save", "es")).toBe("Save");
  expect(localizeError("File not found", "en")).toBe("File not found");
});

it("preserves captured filenames, markup and slot-looking values without recursion", () => {
  // The handler formats the filename with %q, so it arrives quoted; Spanish
  // quotes it « » (requote, errors.ts), still without reading {1} as a slot.
  const value = '"<img src=x>{1}.csv"';
  expect(localizeError(`${value} is over this server's 10 MB upload limit`, "es"))
    .toBe("«<img src=x>{1}.csv» supera el límite de subida de 10 MB de este servidor");
  expect(localizeError("3 items, over the 2-item limit", "pt"))
    .toBe("3 elementos; excede o limite de 2 elementos");
  expect(localizeError("many items, over the two-item limit", "es"))
    .toBe("many items, over the two-item limit");
});

it("translates why a chosen model cannot run a chat, in every language", () => {
  const messages = [
    "This model can't use tools, and every chat here needs them. Pick a different model.",
    "This is a batch-only variant of the model and can't answer in chat. Pick a different model.",
    "The selected model can't use tools, and every chat here needs them. Pick a different model to continue.",
  ];
  for (const { value } of LANGUAGES) {
    for (const message of messages) {
      if (value === "en") expect(localizeError(message, value)).toBe(message);
      else expect(localizeError(message, value), value).not.toBe(message);
    }
  }
  expect(localizeError(messages[0], "es")).toBe("Este modelo no puede usar herramientas y todos los chats aquí las necesitan. Elige otro modelo.");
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
    "já está em andamento uma exclusão desta conta",
  );
  expect(
    localizeError("removing the account's uploads failed: disk full; the server's hourly maintenance pass tries again", "pt"),
  ).toBe("não foi possível excluir os arquivos carregados da conta: disk full; a manutenção horária do servidor volta a tentar");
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
    'agendamento de chat inválido: fuso horário «Mars/Olympus» inválido',
  );
  expect(localizeError('invalid chat schedule: cron expression "0 9 30 2 *" never fires', "es")).toBe(
    'programación de chat no válida: la expresión cron «0 9 30 2 *» nunca se activa',
  );
  expect(localizeError("invalid chat schedule: duration_seconds must be between 10 and 2592000", "pt")).toBe(
    "agendamento de chat inválido: duration_seconds precisa estar entre 10 e 2592000",
  );
});

// Saving a persona checks its suggested patrols with the same rules, and puts
// the schedule's refusal inside the persona's; the persona store's own
// refusals reach Settings → Personas as they are too.
it("translates the persona store's refusals, a patrol's schedule included", () => {
  expect(
    localizeError('invalid persona: patrol "Morning sweep": patrol cadence must be at least 5m0s between runs', "es"),
  ).toBe('perfil no válido: patrulla «Morning sweep»: la patrulla debe dejar al menos 5m0s entre ejecuciones');
  expect(localizeError('invalid persona: patrol "Desk: EU": invalid timezone "Mars/Olympus"', "pt")).toBe(
    'perfil inválido: patrulha «Desk: EU»: fuso horário «Mars/Olympus» inválido',
  );
  expect(localizeError("invalid persona: patrol 2 needs a title", "es")).toBe(
    "perfil no válido: la patrulla 2 necesita un título",
  );
  expect(localizeError("invalid persona: you can keep at most 20 personas; delete one first", "pt")).toBe(
    "perfil inválido: pode ter no máximo 20 perfis; exclua um primeiro",
  );
});

// QA #2102 follow-up: a cron expression the server refused read in English
// inside the translated sentence, in the parser's own words ("end of range
// (61) above maximum (59): 61", "failed to parse int from a: strconv.Atoi:
// …"). The server now says what is wrong in its own words, a whole sentence
// for each problem and field, the way the forms' own check does.
it("translates a cron expression the server refuses, the field and the problem included", () => {
  expect(
    localizeError('invalid chat schedule: invalid cron expression "61 * * * *": the minute field allows 0 to 59; 61 is out of range\n', "es"),
  ).toBe('programación de chat no válida: expresión cron «61 * * * *» no válida: el campo de minutos admite valores de 0 a 59; 61 está fuera de rango');
  expect(
    localizeError('invalid chat schedule: invalid cron expression "0 9 * * FOO": the day-of-week field has a value the scheduler can\'t read: "FOO"', "pt"),
  ).toBe('agendamento de chat inválido: expressão cron «0 9 * * FOO» inválida: o campo do dia da semana tem um valor que o agendador não consegue ler: «FOO»');
  expect(
    localizeError(
      'invalid chat schedule: invalid cron expression "0 9 * *": a cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has 4',
      "es",
    ),
  ).toBe(
    'programación de chat no válida: expresión cron «0 9 * *» no válida: una expresión cron tiene 5 campos (minuto, hora, día del mes, mes y día de la semana); esta tiene 4',
  );
  expect(
    localizeError(
      'invalid chat schedule: invalid cron expression "@reboot": it isn\'t a schedule the server knows; use 5 fields, or @hourly, @daily, @weekly, @monthly, @yearly, or @every with a duration such as @every 30m',
      "pt",
    ),
  ).toBe(
    'agendamento de chat inválido: expressão cron «@reboot» inválida: não é um agendamento que o servidor conheça; use 5 campos, ou @hourly, @daily, @weekly, @monthly, @yearly, ou @every com uma duração como @every 30m',
  );
  // A persona's suggested patrol, whose title may hold ": ".
  expect(
    localizeError('invalid persona: patrol "Desk: EU": invalid cron expression "0 24 * * *": the hour field allows 0 to 23; 24 is out of range', "pt"),
  ).toBe('perfil inválido: patrulha «Desk: EU»: expressão cron «0 24 * * *» inválida: o campo das horas aceita valores de 0 a 23; 24 está fora do intervalo');
  expect(
    localizeError('invalid persona: patrol "Desk: EU": invalid cron expression "5-1 * * * *": the minute field has a value the scheduler can\'t read: "5-1"', "es"),
  ).toBe('perfil no válido: patrulla «Desk: EU»: expresión cron «5-1 * * * *» no válida: el campo de minutos tiene un valor que el programador no puede leer: «5-1»');
});

// Every refusal the server records for the patrol schedule contract
// (internal/store TestPatrolScheduleRulesContract writes, and checks, its
// exact message) must read wholly in Spanish and Portuguese: only the values
// it quotes stay as they are.
it("translates every schedule refusal the server records, leaving no English", () => {
  const recording = path.resolve(__dirname, "../../../../../testdata/contracts/patrol-schedule-rules.json");
  const { cases } = JSON.parse(readFileSync(recording, "utf8")) as { cases: { name: string; error?: string }[] };
  const refusals = cases.filter((c) => c.error);
  expect(refusals.length).toBeGreaterThan(40);
  const english = /\b(?:invalid|field|allows|out of range|scheduler|can't|expected|found|beginning|end of range|failed|parse|provided|location|descriptor|knows|never fires|must|between runs|cannot be empty)\b/i;
  for (const { name, error } of refusals) {
    for (const lang of ["es", "pt"] as const) {
      const shown = localizeError(error!, lang);
      expect(shown, `${name} (${lang})`).not.toBe(error);
      expect(shown.replace(/"(?:[^"\\]|\\.)*"|«[^«»]*»/g, '""'), `${name} (${lang}): ${shown}`).not.toMatch(english);
    }
  }
});

// The same for a background task's recurrence (internal/sched/handlers
// TestTaskRecurrenceRulesContract records the task server's exact message):
// it used to be "recurrence must be a standard 5-field cron expression" for
// every mistake, minute 61 included.
it("translates every task recurrence refusal the server records, leaving no English", () => {
  const recording = path.resolve(__dirname, "../../../../../testdata/contracts/task-recurrence-rules.json");
  const { cases } = JSON.parse(readFileSync(recording, "utf8")) as { cases: { name: string; error?: string }[] };
  const refusals = cases.filter((c) => c.error);
  expect(refusals.length).toBeGreaterThan(30);
  const english = /\b(?:invalid|recurrence|field|allows|out of range|scheduler|can't|knows|never fires|must|needs|unknown|timezone|prefix)\b/i;
  for (const { name, error } of refusals) {
    for (const lang of ["es", "pt"] as const) {
      const shown = localizeError(error!, lang);
      expect(shown, `${name} (${lang})`).not.toBe(error);
      expect(shown.replace(/"(?:[^"\\]|\\.)*"|«[^«»]*»/g, '""').replace(/\bCRON_TZ=/g, ""), `${name} (${lang}): ${shown}`).not.toMatch(english);
    }
  }
  expect(localizeError('invalid recurrence "0 0 9 * * *": a cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has 6', "es")).toBe(
    'recurrencia «0 0 9 * * *» no válida: una expresión cron tiene 5 campos (minuto, hora, día del mes, mes y día de la semana); esta tiene 6',
  );
  expect(localizeError('invalid recurrence "61 * * * *": the minute field allows 0 to 59; 61 is out of range', "pt")).toBe(
    'recorrência «61 * * * *» inválida: o campo dos minutos aceita valores de 0 a 59; 61 está fora do intervalo',
  );
});

// Settings → Admin → Chats answers a store refusal of the administrator's
// change as it is (isAdminChatRefusal); those were no known message.
it("translates the refusals of an administrator's chat and patrol changes", () => {
  expect(localizeError("chat schedule id prefix matches more than one schedule", "es")).toBe(
    "el prefijo de id de la programación del chat coincide con más de una programación",
  );
  expect(localizeError("not allowed on this chat: a Lockdown chat keeps its model\n", "pt")).toBe(
    "não é permitido neste chat: um chat em modo Isolado mantém o seu modelo",
  );
  expect(localizeError("the note's text is required", "es")).toBe("el texto de la nota es obligatorio");
});

// #2105 QA: saving the monthly spend limit (Analytics) or a setting on
// Settings → Admin → Features showed the server's refusal in English. It is
// http.Error's body, so it ends with a newline, and it is two messages in
// one: the settings service's "invalid setting value: %w" around the
// registry's own refusal.
it("translates a settings refusal, its trailing newline and the refusal it wraps", () => {
  expect(localizeError('invalid setting value: monthly_soft_spend_limit_usd: invalid number "abc"\n', "es")).toBe(
    'valor de configuración no válido: monthly_soft_spend_limit_usd: número «abc» no válido',
  );
  expect(
    localizeError(
      "invalid setting value: monthly_soft_spend_limit_usd: -5 is out of range (must be between 1 and 1000000 (or exactly 0))\n",
      "pt",
    ),
  ).toBe(
    "valor de configuração inválido: monthly_soft_spend_limit_usd: -5 está fora do intervalo (precisa estar entre 1 e 1000000, ou ser exatamente 0)",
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
    'el ámbito debe ser user|key (se recibió «team»)',
  );
  expect(
    localizeError(
      'no account with email "ghost@example.com": a user budget\'s principal_id is an existing account\'s email (Settings → Admin → Users)',
      "pt",
    ),
  ).toBe(
    'não existe nenhuma conta com o email «ghost@example.com»: o principal_id do orçamento de um usuário é o email de uma conta existente (Configurações → Administração → Usuários)',
  );
  expect(localizeError("team name must not contain control characters", "es")).toBe(
    "el nombre del equipo no puede contener caracteres de control",
  );
  // Go prints the character as a rune (%q of r), which keeps Go's quotes.
  expect(localizeError(`tag "A B" contains invalid character ' ' (allowed: a-z, 0-9, '-', '.')`, "pt")).toBe(
    `a etiqueta «A B» contém o caractere inválido ' ' (são permitidos: a-z, 0-9, '-', '.')`,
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
    'não foi possível resolver o modelo: nenhum fornecedor configurado disponibiliza o modelo «acme/x1»; escolha um modelo da área de trabalho com <provider-name>/<model> ou peça a um administrador para configurar o respectivo fornecedor em Configurações → Administração → Fornecedores de modelos',
  );
  expect(localizeError('model "gpt-x" not allowed in lockdown mode', "es")).toBe('modelo «gpt-x» no permitido en modo de bloqueo');
});

it("lets a quoted value hold the words that follow it, and reads a refusal four levels deep", () => {
  // %q is the filename, and the name itself holds " is ".
  expect(localizeError('"what is new.pdf" is 12 MB — over this server\'s 10 MB per-file upload limit', "es")).toBe(
    '«what is new.pdf» ocupa 12 MB; supera el límite de subida por archivo de 10 MB de este servidor',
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

// QA #2102 follow-up: the server's 413 for a file over the upload limit
// quoted its name "big.mov" inside a Spanish or Portuguese sentence, where
// the browser's own check for the same file wrote «big.mov». A plain %q value
// now takes the language's quote marks; one Go escaped keeps Go's form, whose
// escapes show what the string holds, and English keeps the server's text.
it("quotes a server message's plain %q value the way the language does", () => {
  const over = "is 30.0 MB — over this server's 25.0 MB per-file upload limit";
  expect(localizeError(`"big.mov" ${over}\n`, "es")).toBe(
    "«big.mov» ocupa 30.0 MB; supera el límite de subida por archivo de 25.0 MB de este servidor",
  );
  expect(localizeError(`"big.mov" ${over}\n`, "pt")).toBe(
    "«big.mov» ocupa 30.0 MB; excede o limite de envio por arquivo de 25.0 MB deste servidor",
  );
  expect(localizeError(`"big.mov" ${over}\n`, "en")).toBe(`"big.mov" ${over}\n`);
  // An escaped quote, or a character Go spells out, stays as Go wrote it.
  expect(localizeError(`"say \\"hi\\".mov" ${over}`, "es")).toBe(
    '"say \\"hi\\".mov" ocupa 30.0 MB; supera el límite de subida por archivo de 25.0 MB de este servidor',
  );
  expect(localizeError(`"tab\\there.mov" ${over}`, "pt")).toBe(
    '"tab\\there.mov" ocupa 30.0 MB; excede o limite de envio por arquivo de 25.0 MB deste servidor',
  );
  // A doctor detail's %q (a unit's state) is quoted the same way.
  expect(localizeServerMessage('fleet.service is "failed"', "es")).toBe("fleet.service está «failed»");
  expect(localizeServerMessage('fleet.service is "failed"', "pt")).toBe("fleet.service está «failed»");
  // A value that already holds « or » keeps Go's quotes rather than reading
  // ««x»», and so does one the server writes as key=value, which is code.
  expect(localizeError('approval "«x»" is not in this approval group', "es")).toBe(
    'La aprobación "«x»" no pertenece a este grupo de aprobaciones',
  );
  expect(localizeError('invalid connector preference: kind="remote" connector_id="gmail"', "pt")).toBe(
    'preferência de conector inválida: kind="remote" connector_id="gmail"',
  );
});

// The approval refusals quote the client's value with %q now (it was quoted
// by hand and printed with %s, so the catalog field was %s and its value kept
// Go's quotes): one sentence read «recipients» beside "to".
it("quotes every value of an approval refusal the same way, a cut one included", () => {
  expect(
    localizeError(
      'this card now narrows "recipients", not "to" (fleet\'s policy changed after it was shown): reload it and decide again',
      "es",
    ),
  ).toBe("Esta tarjeta ahora limita «recipients», no «to» (la política de Fleet cambió después de mostrarse): vuelve a cargarla y decide de nuevo");
  const cut = `${"a".repeat(80)}…`;
  expect(localizeError(`approval "${cut}" is not in this approval group`, "pt")).toBe(
    `A aprovação «${cut}» não pertence a este grupo de aprovações`,
  );
  // A group decision names the card, then the narrowing's own refusal.
  expect(localizeError('approval "ap-1": approved_values names "bob@example.com" more than once\n', "es")).toBe(
    "Aprobación «ap-1»: approved_values contiene «bob@example.com» más de una vez",
  );
});

it("knows a refusal whose reason is a constant passed as a value", () => {
  expect(
    localizeError(
      'participant "bad\\@x": a participant may not hold a control or format character, a backslash, or a look-alike of an ASCII letter',
      "pt",
    ),
  ).toBe(
    'participante "bad\\@x": um participante não pode conter um caractere de controle ou de formatação, uma barra invertida nem um caractere que imite uma letra ASCII',
  );
  expect(
    localizeError("email has a character an address may not hold: a control or format character, or a look-alike of an ASCII letter", "es"),
  ).not.toMatch(/^email has/);
});

// QA #2102: a server message with a count is one message for 1 and one for
// more, so Spanish and Portuguese agree with it ("Ya existe 1 tarea", never
// "Ya existen 1 tareas" or "1 vez/veces").
it("translates each count's server message in words that agree with it", () => {
  expect(localizeError("1 task already exists: nightly-report", "es")).toBe("Ya existe 1 tarea: nightly-report");
  expect(localizeError("1 task already exists: nightly-report", "pt")).toBe("Já existe 1 tarefa: nightly-report");
  expect(localizeError("2 tasks already exist: alpha, beta", "es")).toBe("Ya existen 2 tareas: alpha, beta");
  expect(localizeError("2 tasks already exist: alpha, beta", "pt")).toBe("Já existem 2 tarefas: alpha, beta");

  expect(localizeError("the chat rollout failed after 1 scheduled task was updated; run the rollout again", "es"))
    .toBe("la actualización de modelo en los chats falló después de actualizar 1 tarea programada; vuelve a ejecutarla");
  expect(localizeError("the chat rollout failed after 1 scheduled task was updated; run the rollout again", "pt"))
    .toBe("a atualização de modelo nas conversas falhou depois de ser atualizada 1 tarefa agendada; execute-a novamente");
  expect(localizeError("the chat rollout failed after 2 scheduled tasks were updated; run the rollout again", "es"))
    .toBe("la actualización de modelo en los chats falló después de actualizar 2 tareas programadas; vuelve a ejecutarla");
  expect(localizeError("the chat rollout failed after 2 scheduled tasks were updated; run the rollout again", "pt"))
    .toBe("a atualização de modelo nas conversas falhou depois de serem atualizadas 2 tarefas agendadas; execute-a novamente");

  expect(localizeError("the only listed group is not valid", "es")).toBe("El único grupo indicado no es válido");
  expect(localizeError("the only listed group is not valid", "pt")).toBe("O único grupo indicado não é válido");
  expect(localizeError("none of the 2 listed groups is valid", "es")).toBe("Ninguno de los 2 grupos indicados es válido");
  expect(localizeError("none of the 2 listed groups is valid", "pt")).toBe("Nenhum dos 2 grupos indicados é válido");

  expect(localizeServerMessage("fleet has restarted itself once since the last manual start", "es"))
    .toBe("fleet se ha reiniciado automáticamente una vez desde el último inicio manual");
  expect(localizeServerMessage("fleet has restarted itself once since the last manual start", "pt"))
    .toBe("fleet reiniciou-se automaticamente uma vez desde o último início manual");
  expect(localizeServerMessage("fleet has restarted itself 2 times since the last manual start; last run ended with Result=signal", "es"))
    .toBe("fleet se ha reiniciado automáticamente 2 veces desde el último inicio manual; last run ended with Result=signal");
  expect(localizeServerMessage("fleet has restarted itself 2 times since the last manual start; last run ended with Result=signal", "pt"))
    .toBe("fleet reiniciou-se automaticamente 2 vezes desde o último início manual; last run ended with Result=signal");
});

// QA #2102 (FU-67): a connection test's detail is the server's display
// message, or a refusal it passes on as it is (a provider row's region); a
// library's error stays as sent inside fleet's words.
it("reads a connection test's detail as a display message, then as a known refusal", () => {
  expect(localizeProbeDetail("no API key is stored — type bedrock requires one", "es")).toBe("no hay ninguna clave de API guardada; el tipo bedrock la necesita");
  expect(localizeProbeDetail('region "mars-1" is not an AWS Region name, such as us-east-1', "pt")).toBe("a região «mars-1» não é um nome de região AWS, como us-east-1");
  expect(localizeProbeDetail("endpoint unreachable: dial tcp: i/o timeout", "es")).toBe("no se puede acceder al punto de conexión: dial tcp: i/o timeout");
  expect(localizeProbeDetail("a detail from a newer server", "es")).toBe("a detail from a newer server");
  expect(localizeProbeDetail("connected — key accepted", "en")).toBe("connected — key accepted");
});

// A unit's state was "fleet.service active", which matched the browser's
// count of a chat's patrols ("{0} active", "{0} activos") and read
// "fleet.service activos". It is a sentence of its own.
it("says a system unit is active in words of its own", () => {
  expect(localizeServerMessage("fleet.service is active", "es")).toBe("fleet.service está activo");
  expect(localizeServerMessage("fleet.service is active", "pt")).toBe("fleet.service está ativo");
});
