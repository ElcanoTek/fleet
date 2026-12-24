# fleet

<div align="center">

[English](../../README.md) | **Español** | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Una flota de agentes de propósito general que usted mismo opera: cualquier
modelo, en un sandbox, dentro de un presupuesto y conectada a sus datos.**

fleet es la forma en que todo un departamento adopta agentes de IA sin perder el
sueño: ejecución local aislada en sandbox, cada turno medido contra un
presupuesto, cada credencial resguardada en el servidor y cada configuración
operativa versionada para que vuelva a ejecutarse mañana —para la siguiente
persona, de forma programada—. Con licencia MIT, sobre su propia infraestructura:
su cómputo, sus datos, su conocimiento operativo. Usted es dueño de los medios de
producción.

## Véalo en acción

Una sola historia, cuatro superficies: **converse y planifique en Chat, configure
Patrols que revisan de forma programada, ejecute Background tasks desatendidas y
opere la misma flota desde su terminal.** Estas capturas automatizadas renderizan
la aplicación web y el cliente de terminal incluidos contra datos de prueba
deterministas ([cómo se generan](../generating-demo-gif.md)).

**Chat — converse y planifique el trabajo** _(captura automatizada)_

![Interfaz de chat de Fleet — plan de lanzamiento de seis semanas para un cliente con responsables y cálculo de ingresos](../screenshots/web/chat.png)

**Patrols — chats que se activan de forma programada** _(captura automatizada)_

![Fleet Patrols — patrulla recurrente en el chat que revisa el ritmo de acuerdos y el gasto en un horario de días laborables](../screenshots/web/patrols.png)

**Background tasks — ejecución desatendida, sin chat** _(captura automatizada)_

![Fleet Background tasks — ranuras de agentes, conteos de tareas, temporizadores en espera y ejecuciones programadas](../screenshots/web/orchestrator.png)

**Chat de terminal (`fleet chat`) — la misma flota, desde su shell** _(captura automatizada)_

![Chat de terminal de Fleet — diagnóstico de fallos de tareas programadas renderizado en la TUI](../screenshots/tui/chat.png)

Más: [todas las capturas automatizadas](../screenshots/).

## Contenido

- [Véalo en acción](#véalo-en-acción) · [Por qué fleet](#por-qué-fleet) · [Todo incluido](#todo-incluido) · [Diseñado para generar confianza](#diseñado-para-generar-confianza-delegación-gobernada-y-auditable) · [Arquitectura de un vistazo](#arquitectura-de-un-vistazo) · [Estándares](#estándares)
- [El paquete client-config](#el-paquete-client-config-la-propiedad-intelectual-de-sus-agentes-es-portátil) · [Desarrollo](#desarrollo) · [Despliegue](#despliegue) · [Operación de fleet](#operación-de-fleet) · [Documentación](#documentación)
- [Desarrollado por Elcano](#desarrollado-por-elcano-soporte-comercial) · [Contribuir](#contribuir) · [Agradecimientos](#agradecimientos) · [Licencia](#licencia)

## Por qué fleet

Si su equipo recurre una y otra vez a las mismas recetas de agentes —los mismos
prompts, las mismas herramientas conectadas, las mismas salvaguardas—, fleet es
el lugar para estandarizarlas.

- **Cualquier modelo.** fleet ejecuta su propio bucle nativo de agentes y le
  permite elegir el **mejor modelo para cada tarea** en lugar de atarse a un
  solo proveedor. Usted decide, **en la capa del modelo**, quién ve sus datos —tarea
  por tarea—, y puede cambiar de opinión mañana.

- **Aislado en sandbox por defecto.** La ejecución local generada por el modelo
  —bash, Python y E/S de archivos— se ejecuta en un sandbox: Podman sin root por
  defecto o un pod efímero de Kubernetes. **No existe ningún atajo para
  esquivarlo.** Las llamadas MCP constituyen una excepción documentada de broker
  en el host, ejecutada por un subproceso broker dedicado, de modo que sus
  credenciales nunca ingresan al sandbox ni al contexto del modelo
  ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Dos niveles de aislamiento, una sola línea de configuración.** Establezca
  `sandbox.runtime: kata` (o `libkrun`) y cada contenedor de sandbox pasa a ser
  una **microVM KVM dedicada** (una por turno / ejecución programada /
  conversación con REPL persistente): escapar ahora requiere una vulnerabilidad
  CVE del hipervisor, no una fuga de contenedor; con comprobación previa
  fail-closed al arrancar. [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Costos controlados.** **Topes** de costo y de tokens por turno, límite de
  iteraciones y tiempo máximo de ejecución —aplicados de forma estricta, no solo
  informativa—. Un bucle descontrolado cuesta un turno acotado, no una factura
  abierta.

- **Conectado a sus datos.** fleet habla [MCP](#estándares): un catálogo de
  conectores por despliegue con credenciales multicuenta intermediadas en el
  host, selección de herramientas por tarea y conexiones MCP alojadas por
  usuario.

- **Sus configuraciones, empaquetadas.** Personas, playbooks, skills, conectores,
  identidad visual y valores predeterminados de modelos viven en un **paquete
  client-config** versionado (véase más abajo): estandarice una vez, reutilice
  en todas partes.

- **Licencia MIT y observable.** Eventos de observador estructurados para cada
  turno —cada llamada a herramienta, resultado, conteo de tokens y costo—, para
  que siempre sepa qué hizo un agente y cuánto costó.

## Todo incluido

fleet es utilizable desde el primer día: las piezas de plataforma que de otro
modo tendría que ensamblar por su cuenta ya vienen incluidas, probadas y
gobernadas por el mismo núcleo:

- **Biblioteca de conectores MCP con dos clases de confianza.** Los conectores
  propios de su paquete se ejecutan como operaciones fijas de broker en el host
  (no como código en sandbox generado por el modelo), y un directorio curado de
  **cientos de servidores MCP verificados alojados por proveedores** (GitHub,
  Google, Notion, Slack, Stripe, X, OpenRouter, Hugging Face, AWS, …) está a un
  clic de OAuth —cada uno etiquetado explícitamente como *Bundled* frente a
  *Third-party* para que los usuarios sepan qué están habilitando
  ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). Las `http_tools` en línea cubren
  los casos de «solo llamar a este endpoint REST» sin necesidad de un subproceso
  MCP.
- **Un planificador real, no un envoltorio de cron.** Colas de prioridad con
  prevención de inanición, reintentos solo para errores transitorios con backoff,
  seguimiento de SLA, cola de mensajes fallidos (dead-letter) + reejecución,
  límites de sandbox por tarea, salida JSON estructurada (`output_schema`),
  flujos SSE de ejecución en vivo, operaciones por lotes/importación/exportación
  y vista de próximas ejecuciones. Todos los parámetros y valores por defecto:
  [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Superficie de automatización para su propio ecosistema.** Claves de API
  tipadas + una API HTTP especificada con OpenAPI para encolar y consumir
  trabajos de agentes gobernados desde CI, cron, bots u otras tareas
  ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)); webhooks HMAC
  entrantes y disparadores por correo electrónico para iniciar trabajo;
  notificaciones salientes por webhook firmado, correo electrónico o push del
  navegador al finalizar.
- **Memoria en la que se puede confiar.** Memoria de usuario tipada y con
  procedencia verificable, escrituras sujetas a aprobación, ciclo de vida de
  fijación/retiro y sustitución confirmada por humanos
  ([`docs/MEMORY.md`](../MEMORY.md)).
- **Superficies de equipo.** Proyectos/espacios con instrucciones compartidas +
  conectores curados + memoria compartida, RBAC de equipo, enlaces compartidos
  de solo lectura, ramificación de conversaciones y etiquetas de conversación.
- **Controles de calidad para sus agentes.** Un verificador opcional al final de
  la ejecución que vuelve a comprobar el trabajo de una ejecución programada
  frente a su tarea antes de considerarla exitosa (activo cuando se configura un
  modelo de respaldo o verificador,
  [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)); análisis de errores por
  ejecución; redacción opcional de PII.
- **Tres formas de trabajar, más un cliente de terminal.** **Chat** (*Converse y
  resuelva*), **Patrols** (*Chats que revisan de forma programada* mediante el
  Patrol Launchpad guiado o `chat_patrol`), **Background tasks** (*Ejecuciones
  sin chat*) y un cliente de terminal completo (`fleet chat`): todas son vistas
  ligeras sobre la misma API gobernada.
- **18 idiomas de interfaz integrados, incluido soporte RTL completo.** La
  interfaz web incluye localización en 18 idiomas —inglés, español, portugués,
  alemán, francés, italiano, neerlandés, polaco, turco, ruso, ucraniano, hindi,
  bengalí, chino simplificado, japonés, coreano, árabe y hebreo— con soporte
  completo de diseño de derecha a izquierda (RTL) para árabe y hebreo de forma
  nativa.

## Diseñado para generar confianza: delegación gobernada y auditable

La parte difícil de adoptar agentes ya no es técnica; las verdaderas barreras son
humanas: *¿funciona?, ¿puedo confiar en él? y ¿estoy dispuesto a ceder el
control?* fleet se gana cada «sí» con ingeniería, no con promesas: sandboxes,
presupuestos, aprobaciones y registros verificables.

**¿Puede hacer el trabajo de forma reproducible?** Toda la configuración del
agente —prompts, personas, playbooks, skills, conectores y modelos
predeterminados— es un **paquete versionado** (un repositorio git estándar), de
modo que la configuración que funcionó vuelve a ejecutarse la próxima vez, para
la siguiente persona y de forma programada. Cada turno transmite **eventos de
observador** estructurados (cada llamada a herramienta, resultado, tokens y
costo), para que evalúe el trabajo por su traza y no solo por su respuesta final.

**¿Debo confiarle esta tarea?** Límites que realmente se disparan —tope de costo,
tope de tokens, límite de iteraciones, tiempo de espera— y un registro de
auditoría persistente por turno. fleet controla la ejecución de extremo a
extremo: no existe ningún agente autoejecutable al que solo pueda observar, por
lo que el registro refleja lo que realmente se ejecutó.

**¿Me siento cómodo cediendo el control?** El agente no tiene poder directo: cada
llamada local a herramienta generada por el modelo pasa por el sandbox bajo la
política del host (opcionalmente una microVM KVM), las credenciales permanecen en
el host y las acciones sensibles muestran una **tarjeta de permiso/denegación con
denegación por defecto** con reglas de sesión acotadas (por herramienta o patrón
de argumentos), aprobaciones agrupadas con restricción de argumentos de lista y
un interruptor explícito de **Auto-approve** (`⚡`) activado manualmente por
conversación (nunca a nivel de espacio de trabajo ni elevado por el modelo; los
correos salientes a terceros, las aprobaciones exclusivas del manejador y las
herramientas `critical_tool_no_session_approval` siguen exigiendo una tarjeta
explícita). Los **Patrols** (`chat_patrol` —chats que revisan según una
programación recurrente o un temporizador único mediante el Patrol Launchpad o la
barra Patrol en el chat—) conservan la transcripción del chat, los archivos del
espacio de trabajo, el estado de Python y los conectores, aprueban previamente
los correos de resumen dirigidos únicamente al propietario de la conversación y
retienen las acciones sensibles no aprobadas en tarjetas de 24 horas que reanudan
automáticamente el turno de la patrulla una vez aprobadas
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)). Las
tareas desatendidas en segundo plano siguen siendo fail-closed —sin acceso a red
por defecto y con un verificador al final de la ejecución
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md))—. La frontera de espacio de
direcciones MCP fuera de proceso está activa para los servidores MCP del paquete,
las herramientas HTTP en línea y los clientes MCP alojados por ejecución. Los
endpoints HTTP explícitos de OAuth/conectores de MCP remoto siguen residiendo en
el código del plano de control del proceso padre
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Una advertencia
importante: los servidores MCP propios del paquete en el host *sí* reciben
credenciales intermediadas por diseño, así que trate el acceso de escritura al
paquete como acceso de producción ([`SECURITY.md`](../../SECURITY.md)).

## Arquitectura de un vistazo

Un único proceso `fleet` ejecuta **chat interactivo en tiempo real** (transmitido
por SSE) y un **motor de planificación** para tareas recurrentes de agentes en
segundo plano —ambos impulsados por **un** único entorno de ejecución de agentes
unificado (`internal/agentcore`), y ambos ejecutando sus llamadas a herramientas
en el **mismo** sandbox: Podman sin root en el equipo por defecto, o pods
efímeros con `FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Estándares

fleet está construido sobre protocolos abiertos:

- **[MCP](https://modelcontextprotocol.io)** — el catálogo de conectores (stdio +
  HTTP), además de OAuth por usuario hacia servidores MCP alojados
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** y
  **[Agent Plugins](https://agent-plugins.org)** — capacidades empaquetadas
  cargadas desde `skills/` y `plugins/` del paquete
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — invoque fleet como agente o delegue en
  agentes A2A remotos. Desactivado por defecto (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp` permite a clientes ACP
  (Zed, JetBrains, Neovim, Emacs) dirigir turnos gobernados de fleet, y a Buzz
  mediante [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge),
  un adaptador independiente que no forma parte de fleet
  ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — la API HTTP del orquestador
  ([`docs/openapi.yaml`](../openapi.yaml)), generada a partir del enrutador y de
  un catálogo de rutas, con los tipos de la aplicación web generados a partir de
  ella; CI falla ante cualquier desviación
  ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). Las rutas de chat están
  documentadas en [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md).

## El paquete client-config: la propiedad intelectual de sus agentes es portátil

fleet **no** incluye contenido específico de ningún cliente. Todo lo que define
cómo se comportan sus agentes vive en un **paquete client-config** —un
repositorio git estándar o directorio de su propiedad (`FLEET_CLIENT_CONFIG_DIR`),
no dentro de la base de datos ni del binario de fleet:

- **`manifest.yaml`** — identidad visual, modelos predeterminados, catálogo MCP, política de herramientas y bloque de sandbox
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — prompts base, perfiles de agentes y playbooks
- **`skills/`** y **`plugins/`** — [Agent Skills y Agent Plugins](#estándares)
- **`mcp/`** — sus conectores MCP (+ `requirements.txt`)
- **`sandbox/Containerfile`** — la imagen exacta en la que se ejecutan sus llamadas a herramientas

Estos archivos codifican cómo funciona realmente su negocio, por lo que poseerlos
por completo importa. Versionada y sobre protocolos abiertos, su configuración
viaja con usted: bifúrquela por equipo, compártala entre organizaciones o
apúntela a otra plataforma compatible con MCP. Contrato:
[`config/default/README.md`](../../config/default/README.md).

Tres formas de empezar: **ejecutar sin paquete externo** (el paquete genérico
incluido en el repositorio —ideal para una primera prueba—), **bifurcar una
plantilla pública**
([`example-config`](https://github.com/ElcanoTek/example-config) para un solo
servidor, [`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
para un clúster —son equivalentes entre sí, no padre e hijo—), o **apuntar a su
propio repositorio privado** (el servidor necesita un PAT granular de solo
lectura para clonarlo). `bootstrap --client-config <git-url[#sha-or-tag]|path>`
lo deja configurado; **fije la referencia en producción** —el paquete se ejecuta
en el host bajo la identidad del servicio ([`SECURITY.md`](../../SECURITY.md)),
por lo que un cambio de paquete debe ser una acción deliberada del operador y no
un pull silencioso.

## Desarrollo

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Para el flujo completo de compilación y pruebas (las suites de Go con Postgres,
la aplicación web, las suites e2e con Playwright) y un mapa del repositorio,
consulte [`AGENTS.md`](../../AGENTS.md); [`ONBOARDING.md`](../../ONBOARDING.md)
cubre el recorrido desde clonar el repositorio hasta el primer turno.

### Ejecutar una sola tarea en local (`fleet task run`)

`fleet task run` ejecuta un **único archivo YAML de tarea** hasta completarlo en
local —sin servidor ni base de datos— a través del **mismo entorno gobernado**
que usa el planificador en producción (sandbox e intermediación de credenciales
incluidos). Es un punto de entrada de depuración, no una segunda ruta de
ejecución.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Consulte [`docs/examples/local-task.yaml`](../examples/local-task.yaml) para ver
el esquema de tarea (un reflejo directo del formato de creación de tareas
programadas).

## Despliegue

fleet se ejecuta como **un** único proceso `fleet` en un **único servidor
escalado verticalmente**: el mismo proceso sirve la interfaz web —una SPA de
React compilada dentro del binario— y sus rutas `/api/*`, que invocan en proceso
los backends de chat y del orquestador
([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)); Caddy se sitúa delante
con TLS y enruta la API pública `/v1` (además de `/api-info`, la tarjeta de
agente A2A, `/triggers/*` y `/webhooks/*`) directamente a esos backends. El
modelo de host único es intencional: la recuperación ante caídas utiliza leases de
base de datos de propietario único y el límite de workers es un semáforo por
proceso, por lo que fleet escala pasando a un servidor más grande, no añadiendo
más réplicas.

En un servidor Fedora recién instalado, una sola línea —descarga la última
versión firmada, la verifica y ejecuta el bootstrap interactivo (servicio, interfaz web +
dominio TLS, clave de OpenRouter, clave de SSO, administradores)—:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

En modo desatendido, pase directamente las banderas de bootstrap:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Para automatización, descargue primero el script de modo que una descarga fallida
falle el paso (una tubería hacia `bash` termina con código 0 ante una descarga
vacía) y redirija stdin desde `/dev/null` para que un runner con TTY asignado no
deje el bootstrap esperando una respuesta interactiva:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

A partir de ahí use `fleet status`, `sudo fleet doctor` y `sudo fleet update` (el
repositorio clonado y los binarios instalados pertenecen a root). Nota de diseño:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Guía completa de despliegue** — dimensionamiento del servidor, la pila de
web + Caddy/TLS en un solo comando, el archivo de entorno y todas las opciones:
**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**¿Trabaja con Kubernetes?** fleet también incluye una ruta de clúster de primer
nivel ([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): un
chart de Helm (`deploy/helm/fleet`) para el plano de control de réplica única,
con sandboxes de agentes ejecutándose como **pods efímeros** mediante
`FLEET_SANDBOX_BACKEND=kubernetes` —el mismo bucle, el mismo modelo de seguridad,
un solo cambio de backend—. Consulte
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## Operación de fleet

El ciclo de vida operativo es **bootstrap → update → status**, en un solo
servidor. El servidor se ejecuta mediante `fleet serve`; todos los demás verbos
son parte de la CLI operativa idempotente (cada uno es un script de shell en
`scripts/` envuelto por un subcomando de `fleet`). Cada servicio ejecuta sus
propias migraciones al iniciar.

| Verbo | Qué hace |
|---|---|
| `fleet bootstrap` | aprovisiona un servidor (Postgres, binario firmado de la versión, systemd, web + TLS opcional) — sin Go ni Node |
| `fleet update` | instala la última versión firmada: verifica, intercambia atómicamente, reinicia, comprueba salud y revierte automáticamente si falla |
| `fleet release rollback` | restaura el binario anterior (`fleet.prev`), reinicia y comprueba salud |
| `fleet status` / `fleet diagnose` | informe rápido de estado / paquete de soporte anonimizado |
| `fleet doctor` | diagnostica **y repara** desviaciones a nivel de servidor (paquetes, prerrequisitos de podman, unidades systemd; también visible en solo lectura en Settings → Admin → System checks) |
| `fleet restart` · `stop` · `logs` | ciclo de vida del servicio |
| `fleet chat [--email you@org]` | TUI de terminal para el agente (el token se lee automáticamente en el servidor) |
| `fleet backup` / `fleet restore` | recuperación ante desastres ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | instala y habilita los temporizadores systemd diarios de respaldo y mantenimiento en un servidor existente ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | identidad de compilación — versión basada en fecha + revisión, p. ej. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Manual operativo completo** — el archivo de entorno, el checkout de
client-config, cada verbo en detalle, registros de procesos y respaldo/restauración:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Documentación

Las referencias en profundidad viven en [`docs/`](../) para que este README siga
siendo una guía de orientación y no un manual extenso:

| Documento | Qué cubre |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Guía completa de despliegue — dimensionamiento del servidor, pila web + Caddy/TLS en un comando, opciones |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Versiones: basadas en fecha (`vYYYY.MM.DD.N`), etiquetadas automáticamente en cada push en verde a `main`, nadie escribe versiones a mano |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes como ruta de primer nivel — chart de Helm, backend de sandbox `kubernetes` (sandboxes de agentes como pods efímeros), guía con kind + lista de verificación de producción |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Manual operativo — archivo de entorno, checkout de client-config, cada verbo del ciclo de vida |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Cada variable de entorno — tipo, valor por defecto, si es secreta o no — generada desde el registro de configuración; `fleet config explain` muestra los valores de un servidor |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Mecánica del runtime de agentes — sandbox por turno, topes, compactación, verificador, artefactos |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Runtimes OCI de sandbox — niveles de aislamiento `runc` / Kata / libkrun |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Recuperación ante desastres — respaldo y restauración de ambos almacenes |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Firma HMAC de webhooks · suite de pruebas + capa de LLM simulado |
| [`docs/SCANNING.md`](../SCANNING.md) | Pila de escaneo — qué escáner controla qué, y qué bloquea realmente un merge |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | La API HTTP como sustrato de automatización — claves, lanzamiento de trabajos, consumo de salida estructurada |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | El catálogo de conectores — clases de confianza Bundled frente a Third-party |
| [`docs/README.md`](../README.md) | Índice completo de documentación — cada nota de diseño, manual operativo y ADR, organizados por pregunta |
| [`docs/adr/`](../adr/) | Registros de Decisiones de Arquitectura (ADR) — el *porqué* detrás de los invariantes no negociables |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Cómo reportar una vulnerabilidad · flujo de colaboración y puertas de CI |

## Desarrollado por Elcano (soporte comercial)

fleet es desarrollado por **ElcanoTek**. Todo lo que contiene este repositorio es
la plataforma completa con licencia MIT —no existe una edición empresarial
recortada ni funciones reservadas—. Lo que añade un **acompañamiento de Elcano**
es el equipo que la construyó trabajando dentro de su infraestructura:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Todo en este repositorio es la plataforma fleet completa de código abierto; un acompañamiento de Elcano añade conectores MCP a medida, integraciones de datos, capacidades adicionales, ingeniería desplegada en campo, flujos de trabajo listos para producción y soporte" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Ingeniería desplegada en campo.** Los ingenieros de Elcano se integran con su
  equipo, toman los flujos de trabajo que su gente ya ejecuta en el chat y los
  llevan a producción: programados, monitorizados, con presupuesto y verificados.
- **Conectores MCP a medida e integraciones de datos.** Conectores hechos a
  medida para los sistemas donde realmente ocurre su trabajo —construidos, con
  intermediación de credenciales y mantenidos para su despliegue—.
- **Capacidades adicionales.** Agentes y servicios que Elcano construye y opera
  más allá de este repositorio —agentes nativos de correo electrónico,
  herramientas de monitorización y análisis, y otras piezas específicas de
  dominio— empaquetados en su paquete client-config.
- **Despliegue, soporte y operaciones.** Flotas puestas en marcha sobre su
  infraestructura y mantenidas en estado óptimo —actualizaciones, imágenes de
  sandbox y cambios de modelos validados mediante evaluaciones antes de salir a
  producción—.

Los proyectos con clientes no reducen el repositorio: el trabajo específico de
cada cliente vive en su paquete de configuración, y las mejoras de la plataforma
llegan aquí, en abierto.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Contribuir

Las contribuciones son bienvenidas: consulte [`CONTRIBUTING.md`](../../CONTRIBUTING.md)
para ver el flujo de compilación/pruebas, las convenciones de ramas/PR y las
puertas de CI. Lea también el [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md).
Para reportar un problema de seguridad de forma privada, consulte
[`SECURITY.md`](../../SECURITY.md).

## Agradecimientos

fleet se apoya en excelentes proyectos de código abierto y estándares abiertos.
Nuestro agradecimiento a los equipos y comunidades detrás de ellos:

- **[Podman](https://github.com/containers/podman)** — contenedores sin root y
  sin demonio: el backend de sandbox predeterminado en el que se ejecuta cada
  llamada `bash`, `run_python` y de E/S de archivos generada por el modelo.
- **[Kata Containers](https://katacontainers.io)** y
  **[libkrun](https://github.com/containers/libkrun)** — los runtimes OCI detrás
  del nivel opcional de aislamiento por hipervisor de fleet: establezca
  `sandbox.runtime` y cada contenedor de sandbox pasa a ser una microVM KVM
  dedicada con su propio kernel invitado, conectándose sin cambios a la misma
  invocación de Podman.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal` es la imagen base
  del sandbox predeterminado y consideramos que es la base más segura para este
  trabajo: una imagen deliberadamente reducida (menor superficie de ataque),
  respaldada por uno de los pipelines de respuesta a CVE más rápidos de cualquier
  distribución, con toda la pila de datos de Python instalada como **RPMs
  firmados de Fedora** en lugar de `pip` en tiempo de ejecución —una sola cadena
  de suministro auditada, no mil archivos tar de PyPI—. fleet sigue la etiqueta
  rolling para que cada reconstrucción en el servidor incorpore los parches
  actuales, y los escaneos con Grype mantienen verificable esa garantía.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** y
  **[Agent Plugins](https://agent-plugins.org)** — los estándares abiertos para
  herramientas, capacidades empaquetadas y los paquetes portátiles que las
  transportan. fleet habla MCP (stdio + HTTP) mediante un catálogo con
  intermediación de credenciales y carga skills y plugins directamente desde el
  paquete client-config.
- **[A2A](https://a2a-protocol.org)** y
  **[ACP](https://agentclientprotocol.com)** — las especificaciones abiertas de
  agente a agente y de agente a cliente que fleet utiliza para comunicarse con
  otros agentes y con los clientes en los que las personas ya trabajan.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet se apoya de
  extremo a extremo en el ecosistema charm:
  **[Fantasy](https://github.com/charmbracelet/fantasy)** es el framework de Go
  bajo el bucle de ejecución multi-proveedor de agentes, y el cliente de terminal
  `fleet chat` está construido sobre
  **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** y
  **[Glamour](https://github.com/charmbracelet/glamour)** —con
  **[vhs](https://github.com/charmbracelet/vhs)** grabando la demostración de la
  TUI del README y **[freeze](https://github.com/charmbracelet/freeze)**
  renderizando sus capturas estáticas—.
- **[OpenRouter](https://openrouter.ai)** — enrutamiento de modelos unificado e
  independiente del proveedor que respalda el diseño de fleet de «cualquier
  modelo, el adecuado para cada tarea».

## Licencia

fleet se distribuye bajo la [Licencia MIT](../../LICENSE).

La interfaz web incluye archivos del **sistema de diseño Flag** —Copyright (c)
2026 ElcanoTek, Inc.— bajo licencia MIT, listados con sus hashes en
[`flag.lock`](../../flag.lock); el texto de la licencia se incluye junto a ellos
en [`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). Sus fuentes
conservan sus propias licencias (Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream
Vera), que acompañan a los archivos de fuentes en `web/src/app/fonts/`.

Iconos: algunos glifos en `core-icons.svg` de Flag están basados en Lucide
(https://lucide.dev), Licencia ISC —el aviso completo se conserva al inicio del
sprite incluido (`web/public/icons/core-icons.svg`).
